package codeverify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	filepkg "tangbao/internal/files"
	"tangbao/internal/git"
)

const (
	plainHashLimit = 1 << 20 // 1 MiB per file content hash limit
	plainMaxItems  = 200     // max regular files scanned in a plain non-Git directory
)

// CaptureFingerprint captures a code state fingerprint for cwd. For Git
// repositories it delegates to git.CaptureCodeFingerprint; for plain non-Git
// directories it performs a bounded, deterministic directory scan (hashing
// files <= 1 MiB and using size+mtime above 1 MiB, up to 200 items).
func CaptureFingerprint(ctx context.Context, cwd string) (git.CodeFingerprint, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	fp, err := git.CaptureCodeFingerprint(ctx, cwd)
	if err != nil {
		return git.CodeFingerprint{}, err
	}
	if fp.IsGit {
		return fp, nil
	}
	return capturePlainDirFingerprint(ctx, cwd)
}

func capturePlainDirFingerprint(ctx context.Context, cwd string) (git.CodeFingerprint, error) {
	now := time.Now().UTC()
	root, err := filepath.Abs(cwd)
	if err != nil {
		return git.CodeFingerprint{}, fmt.Errorf("resolve cwd: %w", err)
	}

	h := sha256.New()
	count := 0
	truncated := false
	hasLargeFiles := false

	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		if path != root && filepkg.Ignored(entry.Name()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if count >= plainMaxItems {
			truncated = true
			return fs.SkipAll
		}
		count++

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		size := info.Size()

		if size > plainHashLimit {
			hasLargeFiles = true
			fmt.Fprintf(h, "L\x00%s\x00%d\x00%d\n", relSlash, size, info.ModTime().UnixNano())
			return nil
		}

		digest := hashSmallFile(path, size)
		if digest != "" {
			fmt.Fprintf(h, "H\x00%s\x00%d\x00%s\n", relSlash, size, digest)
		} else {
			fmt.Fprintf(h, "M\x00%s\x00%d\x00%d\n", relSlash, size, info.ModTime().UnixNano())
		}
		return nil
	})
	if walkErr != nil {
		return git.CodeFingerprint{}, fmt.Errorf("scan plain directory %q: %w", cwd, walkErr)
	}

	treeHash := hex.EncodeToString(h.Sum(nil))
	short := treeHash
	if len(short) > 12 {
		short = short[:12]
	}

	summary := fmt.Sprintf("dir:%s", short)
	if truncated {
		summary += ":truncated"
	}

	var notes []string
	if truncated {
		notes = append(notes, fmt.Sprintf("Truncated at %d items", plainMaxItems))
	}
	if hasLargeFiles {
		notes = append(notes, "Files > 1 MiB fingerprinted by size+mtime")
	}

	return git.CodeFingerprint{
		IsGit:        false,
		TreeHash:     treeHash,
		Summary:      summary,
		Complete:     !truncated,
		CoverageNote: strings.Join(notes, "; "),
		CapturedAt:   now,
	}, nil
}

func hashSmallFile(path string, size int64) string {
	if size < 0 || size > plainHashLimit {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sum := sha256.New()
	written, err := io.Copy(sum, io.LimitReader(f, plainHashLimit+1))
	if err != nil || written != size {
		return ""
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// FingerprintsEqual reports whether two fingerprints represent the same code state.
func FingerprintsEqual(a, b git.CodeFingerprint) bool {
	return a.IsGit == b.IsGit &&
		a.HeadCommit == b.HeadCommit &&
		a.TreeHash == b.TreeHash &&
		a.UntrackedHash == b.UntrackedHash &&
		a.Summary == b.Summary &&
		a.Complete == b.Complete
}

// IsResultStale checks whether cwd has changed since recorded was captured.
func IsResultStale(ctx context.Context, cwd string, recorded git.CodeFingerprint) (bool, git.CodeFingerprint, error) {
	current, err := CaptureFingerprint(ctx, cwd)
	if err != nil {
		return false, git.CodeFingerprint{}, err
	}
	return !FingerprintsEqual(recorded, current), current, nil
}
