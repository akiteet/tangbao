package git

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"tangbao/internal/winproc"
)

// WorktreeInfo describes a Git worktree returned by `git worktree list`.
type WorktreeInfo struct {
	Path     string `json:"path"`
	Head     string `json:"head"`
	Branch   string `json:"branch"`
	Bare     bool   `json:"bare"`
	Detached bool   `json:"detached"`
	IsMain   bool   `json:"isMain"`
}

// WorktreeSafety summarizes uncommitted or unmerged state before removing a worktree.
type WorktreeSafety struct {
	Dirty           bool   `json:"dirty"`
	UnmergedCommits int    `json:"unmergedCommits"`
	UntrackedCount  int    `json:"untrackedCount"`
	CurrentBranch   string `json:"currentBranch"`
}

func gitLocaleEnv(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	env = withEnv(env, "LC_ALL", "C")
	env = withEnv(env, "LANG", "C")
	env = withEnv(env, "LANGUAGE", "C")
	return env
}

func runGit(ctx context.Context, root string, env []string, input []byte, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	winproc.Hide(cmd)
	cmd.Env = gitLocaleEnv(env)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && len(exit.Stderr) == 0 {
			exit.Stderr = stderr.Bytes()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git %s in %q: %w: %s", strings.Join(args, " "), root, err, msg)
		}
		return nil, fmt.Errorf("git %s in %q: %w", strings.Join(args, " "), root, err)
	}
	return out, nil
}

func hasControlOrNul(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func validateGitBranchName(branch string) error {
	if branch == "" || strings.HasPrefix(branch, "-") || hasControlOrNul(branch) {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	if strings.ContainsAny(branch, " \t~^:?*[\\") ||
		branch == "." || branch == ".." || branch == "@" || strings.EqualFold(branch, "HEAD") ||
		strings.Contains(branch, "..") || strings.Contains(branch, "@{") ||
		strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") ||
		strings.Contains(branch, "//") || strings.HasSuffix(branch, ".") ||
		strings.HasSuffix(branch, ".lock") {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	return nil
}

func validateGitCommitish(ref string) error {
	if ref == "" || strings.HasPrefix(ref, "-") || hasControlOrNul(ref) ||
		strings.ContainsAny(ref, " \t") || strings.Contains(ref, "..") {
		return fmt.Errorf("invalid base commit %q", ref)
	}
	return nil
}

func validateWorktreeTargetPath(p, label string) error {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" || strings.HasPrefix(trimmed, "-") || hasControlOrNul(trimmed) {
		return fmt.Errorf("invalid %s %q", label, p)
	}
	return nil
}

// ProjectWorktrees returns an empty list for an ordinary directory. Git launch,
// permission and repository errors are reported to the caller.
func ProjectWorktrees(ctx context.Context, root string) ([]WorktreeInfo, error) {
	list, err := ListWorktrees(ctx, root)
	if err != nil && strings.Contains(err.Error(), "not a git repository") {
		return nil, nil
	}
	return list, err
}

// ListWorktrees parses `git worktree list --porcelain` for repoRoot.
func ListWorktrees(ctx context.Context, repoRoot string) ([]WorktreeInfo, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return nil, fmt.Errorf("repo root required")
	}
	out, err := runGit(ctx, repoRoot, nil, nil, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return parseWorktreePorcelain(string(out)), nil
}

func parseWorktreePorcelain(raw string) []WorktreeInfo {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var list []WorktreeInfo
	var cur *WorktreeInfo
	flush := func() {
		if cur != nil && cur.Path != "" {
			if len(list) == 0 {
				cur.IsMain = true
			}
			list = append(list, *cur)
		}
		cur = nil
	}

	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			p := strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			cur = &WorktreeInfo{Path: filepath.Clean(filepath.FromSlash(p))}
		case cur == nil:
			continue
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "bare":
			cur.Bare = true
		case line == "detached":
			cur.Detached = true
		}
	}
	flush()
	return list
}

// CreateWorktree creates a new isolated worktree at targetDir starting from
// baseCommit (defaults to HEAD) without touching the main worktree's index or
// working tree files.
func CreateWorktree(ctx context.Context, repoRoot, targetDir, branchName, baseCommit string) (WorktreeInfo, error) {
	if strings.TrimSpace(repoRoot) == "" || hasControlOrNul(repoRoot) {
		return WorktreeInfo{}, fmt.Errorf("repo root required")
	}
	if err := validateWorktreeTargetPath(targetDir, "target dir"); err != nil {
		return WorktreeInfo{}, err
	}
	absTarget, err := filepath.Abs(strings.TrimSpace(targetDir))
	if err != nil {
		return WorktreeInfo{}, fmt.Errorf("resolve target dir: %w", err)
	}
	base := strings.TrimSpace(baseCommit)
	if base == "" {
		base = "HEAD"
	}
	if err := validateGitCommitish(base); err != nil {
		return WorktreeInfo{}, err
	}

	args := []string{"worktree", "add"}
	branch := strings.TrimSpace(branchName)
	if branch != "" {
		if err := validateGitBranchName(branch); err != nil {
			return WorktreeInfo{}, err
		}
		args = append(args, "-b", branch, "--", absTarget, base)
	} else {
		args = append(args, "--detach", "--", absTarget, base)
	}
	if _, err := runGit(ctx, repoRoot, nil, nil, args...); err != nil {
		return WorktreeInfo{}, err
	}

	list, err := ListWorktrees(ctx, repoRoot)
	if err == nil {
		for _, wt := range list {
			if samePath(wt.Path, absTarget) {
				return wt, nil
			}
		}
	}

	// Fallback if symlink resolution differed from absTarget.
	headOut, _ := runGit(ctx, absTarget, nil, nil, "rev-parse", "HEAD")
	return WorktreeInfo{
		Path:     filepath.Clean(absTarget),
		Head:     strings.TrimSpace(string(headOut)),
		Branch:   branch,
		Detached: branch == "",
		IsMain:   false,
	}, nil
}

// WorktreeSafetyCheck inspects a worktree for uncommitted changes, untracked
// files, current branch, and unmerged commits relative to upstream or main.
func WorktreeSafetyCheck(ctx context.Context, worktreePath string) (WorktreeSafety, error) {
	if strings.TrimSpace(worktreePath) == "" {
		return WorktreeSafety{}, fmt.Errorf("worktree path required")
	}
	statusOut, err := runGit(ctx, worktreePath, nil, nil, "status", "--porcelain=v1", "-z")
	if err != nil {
		return WorktreeSafety{}, err
	}

	var safety WorktreeSafety
	parts := bytes.Split(statusOut, []byte{0})
	for i := 0; i < len(parts); i++ {
		p := string(parts[i])
		if len(p) < 4 {
			continue
		}
		safety.Dirty = true
		code := p[:2]
		if code == "??" {
			safety.UntrackedCount++
		}
		if code[0] == 'R' || code[0] == 'C' || code[1] == 'R' || code[1] == 'C' {
			i++
		}
	}

	if branchOut, err := runGit(ctx, worktreePath, nil, nil, "symbolic-ref", "--short", "HEAD"); err == nil {
		safety.CurrentBranch = strings.TrimSpace(string(branchOut))
	}

	// Count unmerged commits: prefer @{u}..HEAD; otherwise compare against main worktree's HEAD.
	if out, err := runGit(ctx, worktreePath, nil, nil, "rev-list", "--count", "@{u}..HEAD"); err == nil {
		if n, convErr := strconv.Atoi(strings.TrimSpace(string(out))); convErr == nil {
			safety.UnmergedCommits = n
		}
	} else if list, listErr := ListWorktrees(ctx, worktreePath); listErr == nil && len(list) > 0 {
		mainWT := list[0]
		if mainWT.Head != "" && !strings.HasPrefix(mainWT.Head, "-") && !samePath(mainWT.Path, worktreePath) {
			if out, revErr := runGit(ctx, worktreePath, nil, nil, "rev-list", "--count", mainWT.Head+"..HEAD"); revErr == nil {
				if n, convErr := strconv.Atoi(strings.TrimSpace(string(out))); convErr == nil {
					safety.UnmergedCommits = n
				}
			}
		}
	}

	return safety, nil
}

// RemoveWorktree removes a linked worktree from repoRoot.
func RemoveWorktree(ctx context.Context, repoRoot, worktreePath string, force bool) error {
	if strings.TrimSpace(repoRoot) == "" || hasControlOrNul(repoRoot) {
		return fmt.Errorf("repo root required")
	}
	if err := validateWorktreeTargetPath(worktreePath, "worktree path"); err != nil {
		return err
	}
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--", strings.TrimSpace(worktreePath))
	_, err := runGit(ctx, repoRoot, nil, nil, args...)
	return err
}

func samePath(a, b string) bool {
	ca := canonicalPath(a)
	cb := canonicalPath(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}
