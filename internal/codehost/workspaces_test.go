package codehost

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
)

func initWorkspaceTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Tester")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "initial")
	return dir
}

func TestWorkspaceWorktreePathBoundaryAndPrivateDefaultBase(t *testing.T) {
	ctx := context.Background()
	repo := initWorkspaceTestRepo(t)
	plainDir := t.TempDir()

	dataDir := t.TempDir()
	db, err := codedb.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	svc, err := NewService(Config{
		DB:        db,
		Approvals: &approval.Service{},
		DataDir:   dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	gitProj, err := svc.OpenProject(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	plainProj, err := svc.OpenProject(ctx, plainDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. PlainDir allows legitimate project subdirectory, rejects escape paths and symlink escapes.
	subDir := filepath.Join(plainDir, "packages", "app")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	okPlain, err := svc.CreateTask(ctx, CreateTaskReq{
		ProjectID:     plainProj.ID,
		Title:         "Valid Subdir",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		WorktreePath:  subDir,
	})
	if err != nil {
		t.Fatalf("expected valid project subdir for PlainDir to succeed, got %v", err)
	}
	if !strings.EqualFold(filepath.Clean(okPlain.Workspace.Cwd), filepath.Clean(subDir)) {
		t.Fatalf("PlainDir cwd = %q, want %q", okPlain.Workspace.Cwd, subDir)
	}

	outsideDir := t.TempDir()
	for _, badPath := range []string{outsideDir, filepath.Join(plainDir, "..", "escape"), `C:\Windows\System32`} {
		if _, err := svc.CreateTask(ctx, CreateTaskReq{
			ProjectID:     plainProj.ID,
			Title:         "Escape PlainDir",
			WorkspaceMode: codedb.WorkspaceKindPlainDir,
			WorktreePath:  badPath,
		}); err == nil {
			t.Fatalf("PlainDir unexpectedly accepted escape path %q", badPath)
		}
	}

	symlinkInPlain := filepath.Join(plainDir, "link-out")
	if err := os.Symlink(outsideDir, symlinkInPlain); err == nil {
		if _, err := svc.CreateTask(ctx, CreateTaskReq{
			ProjectID:     plainProj.ID,
			Title:         "Symlink Escape PlainDir",
			WorkspaceMode: codedb.WorkspaceKindPlainDir,
			WorktreePath:  filepath.Join(symlinkInPlain, "nested"),
		}); err == nil {
			t.Fatalf("PlainDir unexpectedly accepted symlink escaping project root")
		}
	}

	// 2. ManagedWorktree rejects arbitrary paths outside project/worktree base, accepts project subdir.
	for _, badPath := range []string{outsideDir, filepath.Join(repo, "..", "outside-wt"), repo} {
		if _, err := svc.CreateTask(ctx, CreateTaskReq{
			ProjectID:     gitProj.ID,
			Title:         "Escape ManagedWorktree",
			WorkspaceMode: codedb.WorkspaceKindManagedWorktree,
			BranchName:    "feat/escape-test",
			WorktreePath:  badPath,
		}); err == nil {
			t.Fatalf("ManagedWorktree unexpectedly accepted disallowed path %q", badPath)
		}
	}

	wtInsideProject := filepath.Join(repo, ".worktrees", "wt-local")
	okWT, err := svc.CreateTask(ctx, CreateTaskReq{
		ProjectID:     gitProj.ID,
		Title:         "Project Subdir ManagedWorktree",
		WorkspaceMode: codedb.WorkspaceKindManagedWorktree,
		BranchName:    "feat/local-subdir",
		WorktreePath:  wtInsideProject,
	})
	if err != nil {
		t.Fatalf("expected valid project subdir for ManagedWorktree to succeed, got %v", err)
	}
	if !strings.EqualFold(filepath.Clean(okWT.Workspace.Cwd), filepath.Clean(wtInsideProject)) {
		t.Fatalf("ManagedWorktree cwd = %q, want %q", okWT.Workspace.Cwd, wtInsideProject)
	}

	// 3. Fallback default managed worktree base (when worktreeBaseDir is unset)
	// must NOT live in shared os.TempDir()/tangbao-worktrees and must use 0700 on Unix.
	bareSvc := &Service{
		db:        db,
		approvals: &approval.Service{},
	}
	cacheRoot := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("LocalAppData", cacheRoot)
	} else {
		t.Setenv("XDG_CACHE_HOME", cacheRoot)
		t.Setenv("HOME", cacheRoot)
	}
	privWT, err := bareSvc.CreateTask(ctx, CreateTaskReq{
		ProjectID:     gitProj.ID,
		Title:         "Private Default Worktree",
		WorkspaceMode: codedb.WorkspaceKindManagedWorktree,
		BranchName:    "feat/private-base",
	})
	if err != nil {
		t.Fatalf("bareSvc CreateTask managed_worktree: %v", err)
	}
	if strings.Contains(strings.ToLower(privWT.Workspace.Cwd), strings.ToLower(filepath.Join(os.TempDir(), "tangbao-worktrees"))) {
		t.Fatalf("worktree created in shared temp dir: %q", privWT.Workspace.Cwd)
	}
	expectedBase := filepath.Join(cacheRoot, "tangbao", "worktrees")
	if runtime.GOOS != "darwin" && !strings.HasPrefix(strings.ToLower(filepath.Clean(privWT.Workspace.Cwd)), strings.ToLower(filepath.Clean(expectedBase))) {
		t.Fatalf("worktree cwd = %q, expected under %q", privWT.Workspace.Cwd, expectedBase)
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(expectedBase)
		if statErr != nil {
			t.Fatalf("stat %s: %v", expectedBase, statErr)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Fatalf("expected 0700 permissions on %s, got %o", expectedBase, perm)
		}
	}
}
