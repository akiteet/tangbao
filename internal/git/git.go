package git

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"tangbao/internal/winproc"
)

type Entry struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}
type Service struct{}

func gitRoot(root string) error {
	cmd := exec.Command("git", "-C", root, "rev-parse", "--show-toplevel")
	winproc.Hide(cmd)
	info, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && strings.Contains(string(exit.Stderr), "not a git repository") {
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
	cmd := exec.Command("git", "-C", root, "status", "--porcelain=v1", "-z")
	winproc.Hide(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	parts := bytes.Split(out.Bytes(), []byte{0})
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
	return entries, nil
}
// Diff combines tracked changes with additions from a disposable index. The
// batch of untracked paths never changes the repository's real index, and Git
// supplies native text, binary, symlink, and empty-file patch formatting.
func (Service) Diff(root, path string) (string, error) {
	if err := gitRoot(root); err != nil {
		return "", err
	}
	pathspec := path
	if pathspec == "" {
		pathspec = "."
	}
	args := []string{"diff", "--no-ext-diff"}
	head := exec.Command("git", "-C", root, "rev-parse", "--verify", "HEAD")
	winproc.Hide(head)
	hasHead := head.Run() == nil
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
		out, err = gitDiffOutput(root, nil, nil, "diff", "--cached", "--no-ext-diff", "--", pathspec)
		if err != nil {
			return "", err
		}
		diff.Write(out)
	}
	paths, err := gitDiffOutput(root, nil, nil, "ls-files", "--others", "--exclude-standard", "-z", "--", pathspec)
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
	env := append(os.Environ(), "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))
	if _, err := gitDiffOutput(root, env, nil, "read-tree", "--empty"); err != nil {
		return "", err
	}
	if _, err := gitDiffOutput(root, env, paths, "--literal-pathspecs", "add", "--intent-to-add", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		return "", err
	}
	patch, err := gitDiffOutput(root, env, nil, "diff", "--no-ext-diff", "--", pathspec)
	if err != nil {
		return "", err
	}
	diff.Write(patch)
	return diff.String(), nil
}

func gitDiffOutput(root string, env []string, input []byte, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	winproc.Hide(cmd)
	cmd.Env = env
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s in %q: %w: %s", strings.Join(args, " "), root, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
