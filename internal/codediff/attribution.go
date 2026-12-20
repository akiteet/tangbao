package codediff

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	filepkg "tangbao/internal/files"
	"tangbao/internal/git"
	"tangbao/internal/winproc"
)

const (
	plainDiffFileLimit     = 1 << 20  // 1 MiB max per-file text snapshot size for non-Git diff
	plainDiffMaxFiles      = 4000     // cap scanned files to bound memory on large non-Git trees
	plainDiffMaxTotalBytes = 32 << 20 // 32 MiB aggregate snapshot content cap for non-Git diff
)

type plainScanStats struct {
	Skipped    int
	Truncated  bool
	TotalBytes int64
}

// CaptureTurnBoundary captures a Git temporary-index write-tree snapshot (or a
// plain-directory file snapshot for non-Git directories) without mutating .git/index.
func CaptureTurnBoundary(ctx context.Context, cwd string) (TurnBoundarySnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	fp, err := git.CaptureCodeFingerprint(ctx, cwd)
	if err != nil {
		return TurnBoundarySnapshot{}, err
	}
	if fp.IsGit {
		return TurnBoundarySnapshot{
			IsGit:      true,
			HeadCommit: fp.HeadCommit,
			TreeHash:   fp.TreeHash,
			CapturedAt: fp.CapturedAt,
		}, nil
	}
	files, err := scanPlainDir(ctx, cwd)
	if err != nil {
		return TurnBoundarySnapshot{}, err
	}
	return TurnBoundarySnapshot{
		IsGit:      false,
		PlainFiles: files,
		CapturedAt: time.Now().UTC(),
	}, nil
}

func scanPlainDir(ctx context.Context, cwd string) (map[string]PlainFileSnapshot, error) {
	files, _, err := scanPlainDirWithLimits(ctx, cwd, plainDiffMaxFiles, plainDiffMaxTotalBytes)
	return files, err
}

func scanPlainDirWithLimits(ctx context.Context, cwd string, maxFiles int, maxTotalBytes int64) (map[string]PlainFileSnapshot, plainScanStats, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	root, err := filepath.Abs(cwd)
	if err != nil {
		return nil, plainScanStats{}, fmt.Errorf("resolve cwd: %w", err)
	}
	files := make(map[string]PlainFileSnapshot)
	var stats plainScanStats
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			if path == root {
				return err
			}
			stats.Skipped++
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path != root && filepkg.Ignored(entry.Name()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if maxFiles > 0 && len(files) >= maxFiles {
			stats.Truncated = true
			return filepath.SkipAll
		}
		info, err := entry.Info()
		if err != nil {
			stats.Skipped++
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			stats.Skipped++
			return nil
		}
		snap := PlainFileSnapshot{Size: info.Size()}
		if info.Size() <= plainDiffFileLimit {
			if maxTotalBytes > 0 && stats.TotalBytes+info.Size() > maxTotalBytes {
				stats.Truncated = true
				return filepath.SkipAll
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				stats.Skipped++
				return nil
			}
			if maxTotalBytes > 0 && stats.TotalBytes+int64(len(data)) > maxTotalBytes {
				stats.Truncated = true
				return filepath.SkipAll
			}
			stats.TotalBytes += int64(len(data))
			sum := sha256.Sum256(data)
			snap.Hash = hex.EncodeToString(sum[:])
			if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
				snap.IsBinary = true
			} else {
				snap.Content = string(data)
			}
		} else {
			snap.IsBinary = true
			snap.Hash = fmt.Sprintf("size:%d:mtime:%d", info.Size(), info.ModTime().UnixNano())
		}
		files[filepath.ToSlash(rel)] = snap
		return nil
	})
	if walkErr != nil {
		return nil, stats, walkErr
	}
	return files, stats, nil
}

// normalizeToolPaths converts absolute or OS-slashed tool write paths into
// repo/cwd-relative forward-slashed paths for exact matching.
func normalizeToolPaths(cwd string, raw []string) map[string]bool {
	out := make(map[string]bool, len(raw))
	absCwd, _ := filepath.Abs(cwd)
	if resolved, err := filepath.EvalSymlinks(absCwd); err == nil {
		absCwd = resolved
	}
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if filepath.IsAbs(p) {
			cp := filepath.Clean(p)
			if resolved, err := filepath.EvalSymlinks(cp); err == nil {
				cp = resolved
			}
			if rel, err := filepath.Rel(absCwd, cp); err == nil && !strings.HasPrefix(rel, "..") {
				p = rel
			}
		}
		norm := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(p)), "./")
		if runtime.GOOS == "windows" {
			out[strings.ToLower(norm)] = true
		} else {
			out[norm] = true
		}
	}
	return out
}

func isToolWritten(toolSet map[string]bool, relPath string) bool {
	if len(toolSet) == 0 {
		return false
	}
	norm := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(relPath)), "./")
	if runtime.GOOS == "windows" {
		return toolSet[strings.ToLower(norm)]
	}
	return toolSet[norm]
}

// upstreamMergeOnlyFiles detects merge commits introduced between beforeHead
// and afterHead, returning the set of paths whose final state in afterTree is
// byte-for-byte identical to a non-first (upstream) merge parent. Such files
// were brought in solely by an upstream merge and must not be attributed as
// agent edits.
func upstreamMergeOnlyFiles(ctx context.Context, repoTop, beforeHead, afterHead, afterTree string, changedPaths []string) map[string]bool {
	result := make(map[string]bool)
	if beforeHead == "" || afterHead == "" || beforeHead == afterHead || afterTree == "" || len(changedPaths) == 0 {
		return result
	}
	out, err := gitExec(ctx, repoTop, "rev-list", "--merges", "--parents", beforeHead+".."+afterHead)
	if err != nil {
		return result
	}
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(string(out)), "\r\n", "\n"), "\n")
	var upstreamParents []string
	for _, line := range lines {
		fields := strings.Fields(line)
		// fields[0] = merge commit, fields[1] = first parent (ours), fields[2:] = merged upstream parents
		if len(fields) >= 3 {
			upstreamParents = append(upstreamParents, fields[2:]...)
		}
	}
	if len(upstreamParents) == 0 {
		return result
	}

	// For each upstream parent P, any path NOT in `git diff-tree -r P afterTree`
	// has identical content/mode (or identical absence) in afterTree as in P.
	for _, parent := range upstreamParents {
		diffOut, err := gitExec(ctx, repoTop, "diff-tree", "-r", "--no-commit-id", "--name-only", "-z", parent, afterTree)
		if err != nil {
			continue
		}
		differsFromParent := make(map[string]bool)
		for _, raw := range bytes.Split(diffOut, []byte{0}) {
			if len(raw) > 0 {
				differsFromParent[filepath.ToSlash(string(raw))] = true
			}
		}
		for _, p := range changedPaths {
			if !differsFromParent[p] {
				result[p] = true
			}
		}
	}
	return result
}

func gitExec(ctx context.Context, root string, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	winproc.Hide(cmd)
	env := os.Environ()
	env = setEnvVar(env, "LC_ALL", "C")
	env = setEnvVar(env, "LANG", "C")
	env = setEnvVar(env, "LANGUAGE", "C")
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}
