package codediff

import (
	"context"
	"io/fs"
	"os/exec"
	"path/filepath"
	"testing"
)

func countDirFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return n
}

func TestComputeDiffSHA256UnbornAndZeroObjectPollution(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	cmd := exec.Command("git", "-C", repo, "init", "--object-format=sha256")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("git sha256 object format unsupported: %v\n%s", err, string(out))
	}
	mustGit(t, repo, "config", "user.email", "test@example.com")
	mustGit(t, repo, "config", "user.name", "Test User")

	// Unborn SHA-256 repository with an untracked file must resolve the 64-char SHA-256
	// empty tree dynamically instead of failing on the hardcoded SHA-1 empty tree hash.
	writeFile(t, filepath.Join(repo, "hello.txt"), "sha256-unborn\n")
	objectsDir := filepath.Join(repo, ".git", "objects")
	beforeObjects := countDirFiles(t, objectsDir)

	res, err := ComputeDiff(ctx, DiffRequest{
		Cwd:   repo,
		Scope: ScopeWorkingTree,
	})
	if err != nil {
		t.Fatalf("ComputeDiff SHA-256 unborn: %v", err)
	}
	if len(res.BaseRef) != 64 {
		t.Fatalf("expected 64-char SHA-256 empty tree BaseRef, got %q (len=%d)", res.BaseRef, len(res.BaseRef))
	}
	if len(res.Files) != 1 || res.Files[0].Path != "hello.txt" || res.Files[0].Status != "added" {
		t.Fatalf("unexpected SHA-256 unborn diff files: %+v", res.Files)
	}
	if afterObjects := countDirFiles(t, objectsDir); afterObjects != beforeObjects {
		t.Fatalf(".git/objects polluted by ComputeDiff: before=%d after=%d", beforeObjects, afterObjects)
	}

	// Also verify ScopeTurnAttributed works under localized env without polluting .git/objects.
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	t.Setenv("LANG", "zh_CN.UTF-8")
	t.Setenv("LANGUAGE", "zh_CN:zh")

	mustGit(t, repo, "add", "hello.txt")
	mustGit(t, repo, "commit", "-m", "initial sha256")
	beforeCommitObjects := countDirFiles(t, objectsDir)

	before, err := CaptureTurnBoundary(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureTurnBoundary before: %v", err)
	}
	writeFile(t, filepath.Join(repo, "hello.txt"), "sha256-edited\n")
	after, err := CaptureTurnBoundary(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureTurnBoundary after: %v", err)
	}

	turnRes, err := ComputeDiff(ctx, DiffRequest{
		Cwd:   repo,
		Scope: ScopeTurnAttributed,
		Turn: &TurnAttributionInput{
			Cwd:              repo,
			Before:           before,
			After:            after,
			IsolatedWorktree: true,
		},
	})
	if err != nil {
		t.Fatalf("ComputeDiff SHA-256 turn attributed: %v", err)
	}
	if len(turnRes.Files) != 1 || turnRes.Files[0].Path != "hello.txt" || turnRes.Files[0].Status != "modified" {
		t.Fatalf("unexpected SHA-256 turn diff files: %+v", turnRes.Files)
	}
	if afterTurnObjects := countDirFiles(t, objectsDir); afterTurnObjects != beforeCommitObjects {
		t.Fatalf(".git/objects polluted by turn ComputeDiff: before=%d after=%d", beforeCommitObjects, afterTurnObjects)
	}
}
