package git

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustGit(t, dir, "init")
	mustGit(t, dir, "config", "user.email", "test@example.com")
	mustGit(t, dir, "config", "user.name", "Test User")
	writeFile(t, filepath.Join(dir, "main.txt"), "initial\n")
	writeFile(t, filepath.Join(dir, "keep.txt"), "keep-v1\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-m", "initial commit")
	return dir
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestWorktreeLifecyclePreservesDirtyMainRepo(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)

	// Make main repo dirty with staged + unstaged + untracked changes.
	writeFile(t, filepath.Join(repo, "staged.txt"), "staged-content\n")
	mustGit(t, repo, "add", "staged.txt")
	writeFile(t, filepath.Join(repo, "main.txt"), "unstaged-edit\n")
	writeFile(t, filepath.Join(repo, "untracked.txt"), "untracked-content\n")

	statusBefore := mustGit(t, repo, "status", "--porcelain=v1")
	indexBefore, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatalf("read .git/index before: %v", err)
	}

	wtDir := filepath.Join(t.TempDir(), "wt-task-1")
	wt, err := CreateWorktree(ctx, repo, wtDir, "task/test-1", "HEAD")
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	if wt.IsMain {
		t.Fatalf("expected new worktree IsMain=false")
	}
	if wt.Branch != "task/test-1" {
		t.Fatalf("expected branch task/test-1, got %q", wt.Branch)
	}

	// Main repo's staged, unstaged, and untracked files must be 100% untouched.
	statusAfter := mustGit(t, repo, "status", "--porcelain=v1")
	if statusAfter != statusBefore {
		t.Fatalf("main repo status changed!\nbefore:\n%s\nafter:\n%s", statusBefore, statusAfter)
	}
	indexAfter, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatalf("read .git/index after: %v", err)
	}
	if !bytes.Equal(indexBefore, indexAfter) {
		t.Fatalf("main repo .git/index was mutated by CreateWorktree")
	}

	// ListWorktrees should include both main and linked worktree.
	list, err := ListWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("ListWorktrees: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 worktrees, got %d: %+v", len(list), list)
	}
	if !list[0].IsMain || list[1].IsMain {
		t.Fatalf("expected list[0].IsMain=true and list[1].IsMain=false, got %+v", list)
	}

	// Safety check on clean worktree.
	safety, err := WorktreeSafetyCheck(ctx, wtDir)
	if err != nil {
		t.Fatalf("WorktreeSafetyCheck clean: %v", err)
	}
	if safety.Dirty || safety.UntrackedCount != 0 || safety.UnmergedCommits != 0 || safety.CurrentBranch != "task/test-1" {
		t.Fatalf("unexpected clean safety: %+v", safety)
	}

	// Add a commit and an untracked file in the worktree.
	writeFile(t, filepath.Join(wtDir, "main.txt"), "worktree-commit\n")
	mustGit(t, wtDir, "add", "main.txt")
	mustGit(t, wtDir, "commit", "-m", "worktree change")
	writeFile(t, filepath.Join(wtDir, "extra.txt"), "extra\n")

	safetyDirty, err := WorktreeSafetyCheck(ctx, wtDir)
	if err != nil {
		t.Fatalf("WorktreeSafetyCheck dirty: %v", err)
	}
	if !safetyDirty.Dirty || safetyDirty.UntrackedCount != 1 || safetyDirty.UnmergedCommits != 1 {
		t.Fatalf("unexpected dirty safety: %+v", safetyDirty)
	}

	// Main repo must still have its own unstaged edit.
	mainContent, err := os.ReadFile(filepath.Join(repo, "main.txt"))
	if err != nil {
		t.Fatalf("read main.txt: %v", err)
	}
	if string(mainContent) != "unstaged-edit\n" {
		t.Fatalf("main repo main.txt was altered: %q", string(mainContent))
	}

	// Force remove the dirty worktree.
	if err := RemoveWorktree(ctx, repo, wtDir, true); err != nil {
		t.Fatalf("RemoveWorktree: %v", err)
	}
	listAfter, err := ListWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("ListWorktrees after remove: %v", err)
	}
	if len(listAfter) != 1 {
		t.Fatalf("expected 1 worktree after remove, got %d", len(listAfter))
	}
}

func TestCaptureCodeFingerprintDistinguishesUncommittedEditsAndPreservesIndex(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)

	// Stage one file so we can prove .git/index is untouched.
	writeFile(t, filepath.Join(repo, "staged.txt"), "staged\n")
	mustGit(t, repo, "add", "staged.txt")

	indexBefore, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatalf("read .git/index before: %v", err)
	}

	fp1, err := CaptureCodeFingerprint(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureCodeFingerprint 1: %v", err)
	}
	if !fp1.IsGit || !fp1.Complete || fp1.HeadCommit == "" || fp1.TreeHash == "" {
		t.Fatalf("unexpected fp1: %+v", fp1)
	}

	// Edit A on the SAME HEAD commit.
	writeFile(t, filepath.Join(repo, "main.txt"), "edit-A\n")
	fpA, err := CaptureCodeFingerprint(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureCodeFingerprint A: %v", err)
	}
	if fpA.HeadCommit != fp1.HeadCommit {
		t.Fatalf("HEAD should be identical")
	}
	if fpA.TreeHash == fp1.TreeHash || fpA.Summary == fp1.Summary {
		t.Fatalf("edit A should produce different TreeHash/Summary from baseline")
	}

	// Edit B on the SAME HEAD commit.
	writeFile(t, filepath.Join(repo, "main.txt"), "edit-B\n")
	fpB, err := CaptureCodeFingerprint(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureCodeFingerprint B: %v", err)
	}
	if fpB.HeadCommit != fpA.HeadCommit {
		t.Fatalf("HEAD should be identical")
	}
	if fpB.TreeHash == fpA.TreeHash || fpB.Summary == fpA.Summary {
		t.Fatalf("edit B should produce different TreeHash/Summary from edit A")
	}

	// Adding an untracked file also changes TreeHash and UntrackedHash.
	writeFile(t, filepath.Join(repo, "new_untracked.txt"), "hello\n")
	fpU, err := CaptureCodeFingerprint(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureCodeFingerprint untracked: %v", err)
	}
	if fpU.TreeHash == fpB.TreeHash || fpU.UntrackedHash == "" {
		t.Fatalf("untracked file should change TreeHash and set UntrackedHash: %+v", fpU)
	}

	// Revert back to state 1 -> must produce identical TreeHash & Summary!
	_ = os.Remove(filepath.Join(repo, "new_untracked.txt"))
	writeFile(t, filepath.Join(repo, "main.txt"), "initial\n")
	fpRevert, err := CaptureCodeFingerprint(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureCodeFingerprint revert: %v", err)
	}
	if fpRevert.TreeHash != fp1.TreeHash || fpRevert.Summary != fp1.Summary {
		t.Fatalf("reverted state should match baseline: got %+v, want %+v", fpRevert, fp1)
	}

	// Real .git/index must be byte-for-byte identical.
	indexAfter, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatalf("read .git/index after: %v", err)
	}
	if !bytes.Equal(indexBefore, indexAfter) {
		t.Fatalf("real .git/index was modified by CaptureCodeFingerprint")
	}
}

func TestCaptureCodeFingerprintNonGitDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "hello\n")

	fp, err := CaptureCodeFingerprint(context.Background(), dir)
	if err != nil {
		t.Fatalf("CaptureCodeFingerprint non-git: %v", err)
	}
	if fp.IsGit {
		t.Fatalf("expected IsGit=false for plain directory, got %+v", fp)
	}
}

func countObjectFiles(t *testing.T, objectsDir string) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(objectsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", objectsDir, err)
	}
	return count
}

func TestCaptureCodeFingerprintAndDiffZeroObjectPollution(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)
	objectsDir := filepath.Join(repo, ".git", "objects")
	beforeCount := countObjectFiles(t, objectsDir)

	// Make tracked and untracked edits; neither CaptureCodeFingerprint nor Service.Diff
	// may write any loose blobs/trees into the real .git/objects directory.
	writeFile(t, filepath.Join(repo, "main.txt"), "dirty-without-commit\n")
	writeFile(t, filepath.Join(repo, "untracked_secret.txt"), "dangling-candidate\n")

	fp, err := CaptureCodeFingerprint(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureCodeFingerprint: %v", err)
	}
	if fp.TreeHash == "" || fp.UntrackedHash == "" {
		t.Fatalf("expected non-empty hashes, got %+v", fp)
	}
	if afterFP := countObjectFiles(t, objectsDir); afterFP != beforeCount {
		t.Fatalf(".git/objects file count grew from %d to %d after CaptureCodeFingerprint", beforeCount, afterFP)
	}

	diffOut, err := (Service{}).Diff(repo, "")
	if err != nil {
		t.Fatalf("Service.Diff: %v", err)
	}
	if !strings.Contains(diffOut, "dirty-without-commit") || !strings.Contains(diffOut, "dangling-candidate") {
		t.Fatalf("Service.Diff missing expected changes:\n%s", diffOut)
	}
	if afterDiff := countObjectFiles(t, objectsDir); afterDiff != beforeCount {
		t.Fatalf(".git/objects file count grew from %d to %d after Service.Diff", beforeCount, afterDiff)
	}
}

func TestGitCommandsForceCLocaleAgainstLocalizedEnv(t *testing.T) {
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	t.Setenv("LANG", "zh_CN.UTF-8")
	t.Setenv("LANGUAGE", "zh_CN:zh")

	nonGit := t.TempDir()
	if _, err := (Service{}).Status(nonGit); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("expected English 'not a git repository' under zh_CN env, got: %v", err)
	}
	if list, err := ProjectWorktrees(context.Background(), nonGit); err != nil || len(list) != 0 {
		t.Fatalf("ProjectWorktrees under zh_CN env = %+v, %v; want nil, nil", list, err)
	}
	if fp, err := CaptureCodeFingerprint(context.Background(), nonGit); err != nil || fp.IsGit {
		t.Fatalf("CaptureCodeFingerprint under zh_CN env = %+v, %v; want IsGit=false, nil", fp, err)
	}
}

func TestGitArgumentAndPathspecInjectionRejected(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)

	for _, badBranch := range []string{"-evil", "--upload-pack=calc", "bad..branch", "bad branch"} {
		if _, err := CreateWorktree(ctx, repo, filepath.Join(t.TempDir(), "wt"), badBranch, "HEAD"); err == nil {
			t.Fatalf("CreateWorktree unexpectedly accepted branch %q", badBranch)
		}
	}
	for _, badBase := range []string{"-detach", "--orphan", "a..b"} {
		if _, err := CreateWorktree(ctx, repo, filepath.Join(t.TempDir(), "wt"), "good-branch", badBase); err == nil {
			t.Fatalf("CreateWorktree unexpectedly accepted baseCommit %q", badBase)
		}
	}
	if _, err := CreateWorktree(ctx, repo, "-evil-dir", "good-branch", "HEAD"); err == nil {
		t.Fatalf("CreateWorktree unexpectedly accepted -prefixed targetDir")
	}
	if err := RemoveWorktree(ctx, repo, "--force", false); err == nil {
		t.Fatalf("RemoveWorktree unexpectedly accepted -prefixed path")
	}

	for _, badPath := range []string{"-U999", "--exit-code", ":(glob)*.txt", ":(exclude)main.txt", "../outside", "/abs/path"} {
		if _, err := (Service{}).Diff(repo, badPath); err == nil {
			t.Fatalf("Service.Diff unexpectedly accepted pathspec %q", badPath)
		}
	}

	// Legitimate relative paths and ./-prefixed files must work cleanly.
	writeFile(t, filepath.Join(repo, "-dashed.txt"), "dash-v1\n")
	mustGit(t, repo, "add", "--", "-dashed.txt")
	mustGit(t, repo, "commit", "-m", "add dashed")
	writeFile(t, filepath.Join(repo, "-dashed.txt"), "dash-v2\n")
	out, err := (Service{}).Diff(repo, "./-dashed.txt")
	if err != nil {
		t.Fatalf("Service.Diff(./-dashed.txt) failed: %v", err)
	}
	if !strings.Contains(out, "+dash-v2") {
		t.Fatalf("Service.Diff(./-dashed.txt) missing diff:\n%s", out)
	}
}
