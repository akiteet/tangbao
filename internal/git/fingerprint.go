package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// CodeFingerprint captures a trustworthy snapshot of a directory's code state.
type CodeFingerprint struct {
	IsGit         bool      `json:"isGit"`
	HeadCommit    string    `json:"headCommit,omitempty"`
	TreeHash      string    `json:"treeHash,omitempty"`
	UntrackedHash string    `json:"untrackedHash,omitempty"`
	Summary       string    `json:"summary"`
	Complete      bool      `json:"complete"`
	CoverageNote  string    `json:"coverageNote,omitempty"`
	CapturedAt    time.Time `json:"capturedAt"`
}

// CaptureCodeFingerprint captures a Git working-tree content fingerprint using
// a disposable GIT_INDEX_FILE so the repository's real .git/index is never
// mutated. For non-Git directories, it returns IsGit=false without error so
// callers (such as internal/codeverify) can apply a plain-directory fallback.
func CaptureCodeFingerprint(ctx context.Context, cwd string) (CodeFingerprint, error) {
	now := time.Now().UTC()
	if strings.TrimSpace(cwd) == "" {
		return CodeFingerprint{}, fmt.Errorf("cwd required")
	}
	if _, err := os.Stat(cwd); err != nil {
		return CodeFingerprint{}, fmt.Errorf("stat cwd %q: %w", cwd, err)
	}

	topOut, err := runGit(ctx, cwd, nil, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not a git repository") {
			return CodeFingerprint{
				IsGit:      false,
				CapturedAt: now,
			}, nil
		}
		return CodeFingerprint{}, err
	}
	repoTop := filepath.Clean(filepath.FromSlash(strings.TrimSpace(string(topOut))))

	objOut, err := runGit(ctx, repoTop, nil, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return CodeFingerprint{}, err
	}
	realObjectsDir := filepath.Clean(filepath.FromSlash(strings.TrimSpace(string(objOut))))

	headCommit := ""
	if headOut, err := runGit(ctx, repoTop, nil, nil, "rev-parse", "--verify", "HEAD"); err == nil {
		headCommit = strings.TrimSpace(string(headOut))
	}

	tmpDir, err := os.MkdirTemp("", "tangbao-git-fp-*")
	if err != nil {
		return CodeFingerprint{}, fmt.Errorf("create temp index dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	tmpIndex := filepath.Join(tmpDir, "index")
	tmpObjects := filepath.Join(tmpDir, "objects")
	if err := os.MkdirAll(tmpObjects, 0o700); err != nil {
		return CodeFingerprint{}, fmt.Errorf("create temp objects dir: %w", err)
	}

	// Isolate index and object writes into temp directories so real .git/index
	// and .git/objects never accumulate dangling blobs or trees.
	env := withEnv(os.Environ(), "GIT_INDEX_FILE", tmpIndex)
	env = withEnv(env, "GIT_OBJECT_DIRECTORY", tmpObjects)
	env = withEnv(env, "GIT_ALTERNATE_OBJECT_DIRECTORIES", joinAlternateObjectDirs(os.Getenv("GIT_ALTERNATE_OBJECT_DIRECTORIES"), realObjectsDir))

	if headCommit != "" {
		if _, err := runGit(ctx, repoTop, env, nil, "read-tree", headCommit); err != nil {
			return CodeFingerprint{}, err
		}
	} else {
		if _, err := runGit(ctx, repoTop, env, nil, "read-tree", "--empty"); err != nil {
			return CodeFingerprint{}, err
		}
	}

	if _, err := runGit(ctx, repoTop, env, nil, "add", "-A"); err != nil {
		return CodeFingerprint{}, err
	}

	treeOut, err := runGit(ctx, repoTop, env, nil, "write-tree")
	if err != nil {
		return CodeFingerprint{}, err
	}
	treeHash := strings.TrimSpace(string(treeOut))

	untrackedHash, err := hashUntrackedFiles(ctx, repoTop)
	if err != nil {
		return CodeFingerprint{}, err
	}

	headLabel := "unborn"
	if headCommit != "" {
		headLabel = shortHash(headCommit, 12)
	}
	summary := fmt.Sprintf("git:%s:%s", headLabel, shortHash(treeHash, 12))

	return CodeFingerprint{
		IsGit:         true,
		HeadCommit:    headCommit,
		TreeHash:      treeHash,
		UntrackedHash: untrackedHash,
		Summary:       summary,
		Complete:      true,
		CapturedAt:    now,
	}, nil
}

func hashUntrackedFiles(ctx context.Context, repoTop string) (string, error) {
	out, err := runGit(ctx, repoTop, nil, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	if len(out) == 0 {
		return "", nil
	}
	rawPaths := bytes.Split(out, []byte{0})
	paths := make([]string, 0, len(rawPaths))
	for _, p := range rawPaths {
		if len(p) > 0 {
			paths = append(paths, string(p))
		}
	}
	if len(paths) == 0 {
		return "", nil
	}
	sort.Strings(paths)

	h := sha256.New()
	for _, rel := range paths {
		h.Write([]byte(rel))
		h.Write([]byte{0})
		full := filepath.Join(repoTop, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			h.Write([]byte("missing\n"))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(full)
			h.Write([]byte("symlink:"))
			h.Write([]byte(target))
			h.Write([]byte{0})
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(full)
		if err != nil {
			fmt.Fprintf(h, "stat:%d:%d\n", info.Size(), info.ModTime().UnixNano())
			continue
		}
		_, _ = io.Copy(h, f)
		_ = f.Close()
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func withEnv(base []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if runtime.GOOS == "windows" {
			if len(kv) >= len(prefix) && strings.EqualFold(kv[:len(prefix)], prefix) {
				continue
			}
		} else if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, prefix+value)
}

func joinAlternateObjectDirs(existing, primary string) string {
	primary = filepath.Clean(primary)
	if strings.TrimSpace(existing) == "" {
		return primary
	}
	return primary + string(os.PathListSeparator) + existing
}

func shortHash(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
