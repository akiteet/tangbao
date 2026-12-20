package git

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type Entry struct {
	Path     string `json:"path"`
	Status   string `json:"status"`
	IsBinary bool   `json:"isBinary,omitempty"`
}
type Service struct{}

// ValidatePathspec validates a repo-relative git pathspec, rejecting magic
// pathspecs (e.g. :(glob)), unanchored flag-like prefixes (-...), absolute
// paths, and parent directory traversals while preserving normal relative paths
// and ./-anchored names.
func ValidatePathspec(raw string) (string, error) {
	p := filepath.ToSlash(strings.TrimSpace(raw))
	if p == "" {
		return "", nil
	}
	if hasControlOrNul(p) {
		return "", fmt.Errorf("invalid git pathspec %q", raw)
	}
	if strings.HasPrefix(p, "-") {
		return "", fmt.Errorf("invalid git pathspec %q: leading dash must be anchored with ./", raw)
	}
	if strings.HasPrefix(p, ":") {
		return "", fmt.Errorf("invalid git pathspec %q: magic pathspecs are not allowed", raw)
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") ||
		(len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z'))) {
		return "", fmt.Errorf("invalid git pathspec %q: must be repo-relative", raw)
	}
	if slices.Contains(strings.Split(p, "/"), "..") {
		return "", fmt.Errorf("invalid git pathspec %q: parent traversal not allowed", raw)
	}
	return p, nil
}

func gitRoot(root string) error {
	info, err := runGit(context.Background(), root, nil, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not a git repository") {
			return fmt.Errorf("not a git repository: %w", err)
		}
		return fmt.Errorf("git repository check failed: %w", err)
	}
	if strings.TrimSpace(string(info)) == "" {
		return fmt.Errorf("not a git repository")
	}
	return nil
}
func (Service) Status(root string) ([]Entry, error) {
	if err := gitRoot(root); err != nil {
		return nil, err
	}
	out, err := runGit(context.Background(), root, nil, nil, "status", "--porcelain=v1", "-z")
	if err != nil {
		return nil, err
	}
	parts := bytes.Split(out, []byte{0})
	entries := []Entry{}
	for i := 0; i < len(parts); i++ {
		p := string(parts[i])
		if len(p) < 4 {
			continue
		}
		status := strings.TrimSpace(p[:2])
		name := p[3:]
		if status == "R" || status == "C" {
			i++
		}
		entries = append(entries, Entry{Path: filepath.ToSlash(name), Status: status})
	}
	if len(entries) > 0 {
		if _, headErr := runGit(context.Background(), root, nil, nil, "rev-parse", "--verify", "HEAD"); headErr == nil {
			if numOut, numErr := runGit(context.Background(), root, nil, nil, "diff", "--numstat", "-z", "HEAD"); numErr == nil {
				markBinaryEntriesFromNumstat(entries, numOut)
			}
		}
	}
	return entries, nil
}

func markBinaryEntriesFromNumstat(entries []Entry, numstatOut []byte) {
	binaries := make(map[string]bool)
	parts := bytes.Split(numstatOut, []byte{0})
	for i := 0; i < len(parts); i++ {
		rec := string(parts[i])
		if rec == "" {
			continue
		}
		fields := strings.SplitN(rec, "\t", 3)
		if len(fields) < 3 {
			continue
		}
		path := filepath.ToSlash(fields[2])
		if path == "" && i+2 < len(parts) {
			path = filepath.ToSlash(string(parts[i+2]))
			i += 2
		}
		if fields[0] == "-" && fields[1] == "-" && path != "" {
			binaries[path] = true
		}
	}
	for i := range entries {
		if binaries[entries[i].Path] {
			entries[i].IsBinary = true
		}
	}
}

// Diff combines tracked changes with additions from a disposable index. The
// batch of untracked paths never changes the repository's real index, and Git
// supplies native text, binary, symlink, and empty-file patch formatting.
func (Service) Diff(root, path string) (string, error) {
	if err := gitRoot(root); err != nil {
		return "", err
	}
	pathspec, err := ValidatePathspec(path)
	if err != nil {
		return "", err
	}
	if pathspec == "" {
		pathspec = "."
	}
	args := []string{"--literal-pathspecs", "diff", "--no-ext-diff"}
	_, headErr := runGit(context.Background(), root, nil, nil, "rev-parse", "--verify", "HEAD")
	hasHead := headErr == nil
	if hasHead {
		args = append(args, "HEAD")
	}
	args = append(args, "--", pathspec)
	out, err := gitDiffOutput(root, nil, nil, args...)
	if err != nil {
		return "", err
	}
	var diff bytes.Buffer
	diff.Write(out)
	if !hasHead {
		out, err = gitDiffOutput(root, nil, nil, "--literal-pathspecs", "diff", "--cached", "--no-ext-diff", "--", pathspec)
		if err != nil {
			return "", err
		}
		diff.Write(out)
	}
	paths, err := gitDiffOutput(root, nil, nil, "--literal-pathspecs", "ls-files", "--others", "--exclude-standard", "-z", "--", pathspec)
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return diff.String(), nil
	}
	tmp, err := os.MkdirTemp("", "tangbao-git-diff-*")
	if err != nil {
		return "", fmt.Errorf("create temporary diff index: %w", err)
	}
	defer os.RemoveAll(tmp)
	tmpObj := filepath.Join(tmp, "objects")
	if err := os.MkdirAll(tmpObj, 0o700); err != nil {
		return "", fmt.Errorf("create temporary diff objects: %w", err)
	}
	realObjOut, err := runGit(context.Background(), root, nil, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", err
	}
	realObj := strings.TrimSpace(string(realObjOut))
	env := withEnv(os.Environ(), "GIT_INDEX_FILE", filepath.Join(tmp, "index"))
	env = withEnv(env, "GIT_OBJECT_DIRECTORY", tmpObj)
	env = withEnv(env, "GIT_ALTERNATE_OBJECT_DIRECTORIES", joinAlternateObjectDirs(os.Getenv("GIT_ALTERNATE_OBJECT_DIRECTORIES"), realObj))
	if _, err := gitDiffOutput(root, env, nil, "read-tree", "--empty"); err != nil {
		return "", err
	}
	if _, err := gitDiffOutput(root, env, paths, "--literal-pathspecs", "add", "--intent-to-add", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return "", err
	}
	patch, err := gitDiffOutput(root, env, nil, "--literal-pathspecs", "diff", "--no-ext-diff", "--", pathspec)
	if err != nil {
		return "", err
	}
	diff.Write(patch)
	return diff.String(), nil
}

func gitDiffOutput(root string, env []string, input []byte, args ...string) ([]byte, error) {
	return runGit(context.Background(), root, env, input, args...)
}
