package codehost_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
)

func initCleanGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "core.autocrlf", "false")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Tester")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("beta1\nbeta2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "init")
	return dir
}

func TestDelegationPolicySingleLevelAndConcurrencyCap(t *testing.T) {
	ctx := context.Background()
	repo := initCleanGitRepo(t)
	svc, _, _ := newTestService(t)

	proj, err := svc.OpenProject(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Parent Task",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
		EngineID:      "tangma",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Default policy is disabled -> must refuse.
	if _, err := svc.CreateSubTask(ctx, parent.Task.ID, codehost.CreateSubTaskReq{
		Title:    "Sub 1",
		EngineID: "tangma",
	}); !errors.Is(err, codehost.ErrDelegationDisabled) {
		t.Fatalf("expected ErrDelegationDisabled, got %v", err)
	}

	// Enable with AllowedEngines=["tangma", "codex"], MaxConcurrency=2.
	svc.SetDelegationPolicy(parent.Task.ID, codehost.DelegationPolicy{
		Enabled:        true,
		AllowedEngines: []string{"tangma", "codex"},
		MaxConcurrency: 2,
	})

	// 2. Disallowed engine must fail.
	if _, err := svc.CreateSubTask(ctx, parent.Task.ID, codehost.CreateSubTaskReq{
		Title:    "Sub Disallowed",
		EngineID: "unknown-engine",
	}); !errors.Is(err, codehost.ErrEngineNotAllowed) {
		t.Fatalf("expected ErrEngineNotAllowed, got %v", err)
	}

	// 3. Create 2 concurrent sub-tasks -> both get isolated managed worktrees.
	sub1, err := svc.CreateSubTask(ctx, parent.Task.ID, codehost.CreateSubTaskReq{
		Title:      "Sub 1",
		EngineID:   "tangma",
		BranchName: "sub/one",
	})
	if err != nil {
		t.Fatalf("CreateSubTask 1: %v", err)
	}
	sub2, err := svc.CreateSubTask(ctx, parent.Task.ID, codehost.CreateSubTaskReq{
		Title:      "Sub 2",
		EngineID:   "codex",
		BranchName: "sub/two",
	})
	if err != nil {
		t.Fatalf("CreateSubTask 2: %v", err)
	}

	if sub1.Workspace.Kind != codedb.WorkspaceKindManagedWorktree || sub1.Workspace.Ownership != codedb.WorkspaceOwnershipManaged {
		t.Fatalf("sub1 not isolated managed worktree: %+v", sub1.Workspace)
	}
	if strings.EqualFold(sub1.Workspace.Cwd, sub2.Workspace.Cwd) || strings.EqualFold(sub1.Workspace.Cwd, parent.Workspace.Cwd) {
		t.Fatalf("expected distinct cwds: parent=%q sub1=%q sub2=%q", parent.Workspace.Cwd, sub1.Workspace.Cwd, sub2.Workspace.Cwd)
	}

	// 4. Third concurrent sub-task hits MaxConcurrency=2.
	if _, err := svc.CreateSubTask(ctx, parent.Task.ID, codehost.CreateSubTaskReq{
		Title:    "Sub 3",
		EngineID: "tangma",
	}); !errors.Is(err, codehost.ErrConcurrencyLimitReached) {
		t.Fatalf("expected ErrConcurrencyLimitReached, got %v", err)
	}

	// 5. Nested delegation (sub1 spawning a grandchild) MUST be forbidden even if enabled!
	svc.SetDelegationPolicy(sub1.Task.ID, codehost.DelegationPolicy{Enabled: true, MaxConcurrency: 2})
	if _, err := svc.CreateSubTask(ctx, sub1.Task.ID, codehost.CreateSubTaskReq{
		Title:    "Grandchild",
		EngineID: "tangma",
	}); !errors.Is(err, codehost.ErrNestedDelegationForbidden) {
		t.Fatalf("expected ErrNestedDelegationForbidden, got %v", err)
	}

	// 6. StopSubTask frees a concurrency slot.
	if _, err := svc.StopSubTask(ctx, sub2.Task.ID); err != nil {
		t.Fatalf("StopSubTask: %v", err)
	}
	sub3, err := svc.CreateSubTask(ctx, parent.Task.ID, codehost.CreateSubTaskReq{
		Title:      "Sub 3 After Stop",
		EngineID:   "tangma",
		BranchName: "sub/three",
	})
	if err != nil {
		t.Fatalf("CreateSubTask after stop: %v", err)
	}
	subs, err := svc.ListSubTasks(ctx, parent.Task.ID)
	if err != nil || len(subs) != 3 {
		t.Fatalf("ListSubTasks = %d, %v; want 3 (sub3=%s)", len(subs), err, sub3.Task.ID)
	}
}

func TestDelegationPartialAdoptionAndConflictPreservation(t *testing.T) {
	ctx := context.Background()
	repo := initCleanGitRepo(t)
	svc, _, _ := newTestService(t)

	proj, err := svc.OpenProject(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Parent",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetDelegationPolicy(parent.Task.ID, codehost.DelegationPolicy{
		Enabled:        true,
		AllowedEngines: []string{"tangma"},
		MaxConcurrency: 2,
	})

	sub, err := svc.CreateSubTask(ctx, parent.Task.ID, codehost.CreateSubTaskReq{
		Title:      "Sub Partial",
		EngineID:   "tangma",
		BranchName: "sub/partial",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Sub-task edits BOTH a.txt and b.txt.
	if err := os.WriteFile(filepath.Join(sub.Workspace.Cwd, "a.txt"), []byte("line1-sub\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub.Workspace.Cwd, "b.txt"), []byte("beta1-sub\nbeta2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	preview, err := svc.PreviewIntegration(ctx, parent.Task.ID, sub.Task.ID)
	if err != nil {
		t.Fatalf("PreviewIntegration: %v", err)
	}
	if !preview.CanFastApply || len(preview.ChangedFiles) != 2 {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	// Partial adoption: adopt ONLY a.txt, leaving b.txt unchanged in parent!
	res, err := svc.IntegrateSubTask(ctx, codehost.IntegrateReq{
		ParentTaskID:  parent.Task.ID,
		SubTaskID:     sub.Task.ID,
		SelectedFiles: []string{"a.txt"},
	})
	if err != nil || !res.Applied {
		t.Fatalf("partial IntegrateSubTask: res=%+v err=%v", res, err)
	}
	parentA, _ := os.ReadFile(filepath.Join(parent.Workspace.Cwd, "a.txt"))
	parentB, _ := os.ReadFile(filepath.Join(parent.Workspace.Cwd, "b.txt"))
	if string(parentA) != "line1-sub\nline2\n" {
		t.Fatalf("parent a.txt = %q, want sub change", parentA)
	}
	if string(parentB) != "beta1\nbeta2\n" {
		t.Fatalf("parent b.txt = %q, want untouched baseline", parentB)
	}

	// Conflict test: commit a conflicting edit to b.txt in parent, then attempt to integrate b.txt.
	if err := os.WriteFile(filepath.Join(parent.Workspace.Cwd, "b.txt"), []byte("beta1-parent-conflict\nbeta2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "parent conflict"}} {
		cmd := exec.Command("git", append([]string{"-C", parent.Workspace.Cwd}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}

	conflictRes, err := svc.IntegrateSubTask(ctx, codehost.IntegrateReq{
		ParentTaskID:  parent.Task.ID,
		SubTaskID:     sub.Task.ID,
		SelectedFiles: []string{"b.txt"},
	})
	if !errors.Is(err, codehost.ErrIntegrationConflict) {
		t.Fatalf("expected ErrIntegrationConflict, got res=%+v err=%v", conflictRes, err)
	}
	if conflictRes.Applied || len(conflictRes.ConflictFiles) == 0 {
		t.Fatalf("expected conflict files and Applied=false, got %+v", conflictRes)
	}

	// Both parent and sub-task workspaces MUST remain completely untouched after conflict!
	parentBAfter, _ := os.ReadFile(filepath.Join(parent.Workspace.Cwd, "b.txt"))
	subBAfter, _ := os.ReadFile(filepath.Join(sub.Workspace.Cwd, "b.txt"))
	if string(parentBAfter) != "beta1-parent-conflict\nbeta2\n" {
		t.Fatalf("parent workspace mutated on conflict: %q", parentBAfter)
	}
	if string(subBAfter) != "beta1-sub\nbeta2\n" {
		t.Fatalf("sub workspace mutated on conflict: %q", subBAfter)
	}
}
