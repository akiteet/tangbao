package codehost_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
)

func initDirtyGitRepo(t *testing.T) string {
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

	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("baseline\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "initial commit")

	// Create all 3 kinds of dirty state in main worktree:
	// 1. Staged modification
	if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("staged-change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "staged.txt")
	// 2. Unstaged modification
	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("main-dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 3. Untracked file
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("untracked-content\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	return dir
}

func newTestService(t *testing.T) (*codehost.Service, *codedb.DB, *approval.Service) {
	t.Helper()
	dataDir := t.TempDir()
	db, err := codedb.Open(context.Background(), dataDir)
	if err != nil {
		t.Fatalf("codedb.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	apprSvc := &approval.Service{}
	svc, err := codehost.NewService(codehost.Config{
		DB:        db,
		Approvals: apprSvc,
		DataDir:   dataDir,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, db, apprSvc
}

func TestDirtyRepoTwoTasksIsolationAndVerificationCwd(t *testing.T) {
	ctx := context.Background()
	repo := initDirtyGitRepo(t)
	svc, _, _ := newTestService(t)

	proj, err := svc.OpenProject(ctx, repo)
	if err != nil {
		t.Fatalf("OpenProject: %v", err)
	}

	// Task A: main_dir
	taskMain, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Main task",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
		EngineID:      "tangma",
	})
	if err != nil {
		t.Fatalf("CreateTask main_dir: %v", err)
	}

	// Task B: managed_worktree (from HEAD — must NOT disturb main dirty files!)
	taskWT, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Isolated worktree task",
		WorkspaceMode: codedb.WorkspaceKindManagedWorktree,
		BranchName:    "feat/isolated",
		BaseCommit:    "HEAD",
		EngineID:      "tangma",
	})
	if err != nil {
		t.Fatalf("CreateTask managed_worktree: %v", err)
	}

	if strings.EqualFold(taskMain.Workspace.Cwd, taskWT.Workspace.Cwd) {
		t.Fatalf("expected distinct cwds, both are %q", taskMain.Workspace.Cwd)
	}

	// Modify the SAME filename shared.txt inside the managed worktree.
	if err := os.WriteFile(filepath.Join(taskWT.Workspace.Cwd, "shared.txt"), []byte("wt-change\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Verify main repo dirty files are completely untouched.
	mainShared, _ := os.ReadFile(filepath.Join(repo, "shared.txt"))
	mainStaged, _ := os.ReadFile(filepath.Join(repo, "staged.txt"))
	mainUntracked, _ := os.ReadFile(filepath.Join(repo, "untracked.txt"))
	if string(mainShared) != "main-dirty\n" || string(mainStaged) != "staged-change\n" || string(mainUntracked) != "untracked-content\n" {
		t.Fatalf("main dirty state corrupted: shared=%q staged=%q untracked=%q", mainShared, mainStaged, mainUntracked)
	}

	// Run verification in each task and assert each reads its OWN shared.txt!
	var mainOut, wtOut strings.Builder
	runMain, err := svc.RunVerification(ctx, codehost.RunVerificationReq{
		TaskID:  taskMain.Task.ID,
		Command: "type shared.txt",
	}, func(chunk string) { mainOut.WriteString(chunk) })
	if err != nil {
		t.Fatalf("RunVerification main: %v", err)
	}
	if runMain.Status != codedb.VerificationPassed || !strings.Contains(mainOut.String(), "main-dirty") {
		t.Fatalf("main verification mismatch: status=%s cwd=%q out=%q", runMain.Status, runMain.Cwd, mainOut.String())
	}

	runWT, err := svc.RunVerification(ctx, codehost.RunVerificationReq{
		TaskID:  taskWT.Task.ID,
		Command: "type shared.txt",
	}, func(chunk string) { wtOut.WriteString(chunk) })
	if err != nil {
		t.Fatalf("RunVerification wt: %v", err)
	}
	if runWT.Status != codedb.VerificationPassed || !strings.Contains(wtOut.String(), "wt-change") {
		t.Fatalf("wt verification mismatch: status=%s cwd=%q out=%q", runWT.Status, runWT.Cwd, wtOut.String())
	}

	// Check worktree listing sees both main and managed worktree.
	wts, err := svc.ListWorktrees(ctx, proj.ID)
	if err != nil || len(wts) < 2 {
		t.Fatalf("ListWorktrees = %+v, %v; want >= 2", wts, err)
	}
}

func TestVerificationStaleDetectionAndFixPrompt(t *testing.T) {
	ctx := context.Background()
	repo := initDirtyGitRepo(t)
	svc, _, _ := newTestService(t)

	proj, err := svc.OpenProject(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	td, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Stale check task",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	run, err := svc.RunVerification(ctx, codehost.RunVerificationReq{
		TaskID:  td.Task.ID,
		Command: "echo verify-ok",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != codedb.VerificationPassed {
		t.Fatalf("expected passed, got %s", run.Status)
	}

	// Immediately after run -> NOT stale.
	check1, err := svc.CheckVerificationStale(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if check1.Stale {
		t.Fatalf("expected not stale immediately after passing run, got %+v", check1)
	}

	// Edit a file in the workspace -> MUST become stale!
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("edited-after-verify\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check2, err := svc.CheckVerificationStale(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !check2.Stale {
		t.Fatalf("expected Stale=true after editing file, got %+v", check2)
	}

	// BuildFixPrompt includes run ID, command, cwd, and selected excerpt.
	prompt, err := svc.BuildFixPrompt(ctx, run.ID, "FAIL TestFoo: expected 1 got 2")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{run.ID, "echo verify-ok", td.Workspace.Cwd, "FAIL TestFoo: expected 1 got 2"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("BuildFixPrompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestCleanupManagedWorkspaceSafetyGuards(t *testing.T) {
	ctx := context.Background()
	repo := initDirtyGitRepo(t)
	svc, _, _ := newTestService(t)

	proj, err := svc.OpenProject(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}

	mainTask, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Main",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Must refuse user-owned main_dir workspace even with force=true.
	if _, err := svc.CleanupManagedWorkspace(ctx, mainTask.Workspace.ID, true); !errors.Is(err, codehost.ErrWorkspaceUserOwned) {
		t.Fatalf("expected ErrWorkspaceUserOwned for user workspace, got %v", err)
	}

	// 2. Create managed worktree task.
	wtTask, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Managed WT",
		WorkspaceMode: codedb.WorkspaceKindManagedWorktree,
		BranchName:    "feat/cleanup-test",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Must refuse while active task still references it.
	if _, err := svc.CleanupManagedWorkspace(ctx, wtTask.Workspace.ID, true); !errors.Is(err, codehost.ErrWorkspaceInUse) {
		t.Fatalf("expected ErrWorkspaceInUse while task active, got %v", err)
	}

	// Dirty the managed worktree, then archive the task.
	if err := os.WriteFile(filepath.Join(wtTask.Workspace.Cwd, "dirty.txt"), []byte("uncommitted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ArchiveTask(ctx, wtTask.Task.ID, true); err != nil {
		t.Fatal(err)
	}

	// 3. With force=false, dirty managed worktree must refuse with ErrWorkspaceUnsafe + warnings.
	unsafeRes, err := svc.CleanupManagedWorkspace(ctx, wtTask.Workspace.ID, false)
	if !errors.Is(err, codehost.ErrWorkspaceUnsafe) {
		t.Fatalf("expected ErrWorkspaceUnsafe, got %v (res=%+v)", err, unsafeRes)
	}
	if unsafeRes.Removed || !unsafeRes.Safety.Dirty || len(unsafeRes.Warnings) == 0 {
		t.Fatalf("expected dirty safety warnings and Removed=false, got %+v", unsafeRes)
	}

	// 4. With force=true and zero active tasks, cleanup succeeds.
	okRes, err := svc.CleanupManagedWorkspace(ctx, wtTask.Workspace.ID, true)
	if err != nil {
		t.Fatalf("CleanupManagedWorkspace(force=true): %v", err)
	}
	if !okRes.Removed {
		t.Fatalf("expected Removed=true, got %+v", okRes)
	}
}

func TestMarkSessionReadNeverResolvesApprovalsAndSingleWinnerResolve(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	svc, _, apprSvc := newTestService(t)

	proj, err := svc.OpenProject(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	td, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID: proj.ID,
		Title:     "Approval guard task",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mark session unread=true.
	unreadTrue := true
	if _, err := svc.UpdateSessionStatus(ctx, codehost.UpdateSessionStatusReq{
		SessionID: td.Sessions[0].ID,
		Unread:    &unreadTrue,
	}); err != nil {
		t.Fatal(err)
	}

	// Start a pending approval bound to this task/session.
	idCh := make(chan string, 1)
	doneCh := make(chan string, 1)
	go func() {
		_, dec, err := apprSvc.WaitWithTimeout(ctx, approval.RequestOptions{
			TaskID:    td.Task.ID,
			SessionID: td.Sessions[0].ID,
			ToolName:  "bash",
			Title:     "Run command",
			Options:   map[string]string{"allow_once": "yes", "reject_once": "no"},
			Emit:      func(id string) { idCh <- id },
		}, 0)
		if err != nil {
			t.Errorf("WaitWithTimeout error: %v", err)
		}
		doneCh <- dec
	}()
	apprID := <-idCh

	// MarkSessionRead must clear unread on session, but approval MUST remain pending!
	if err := svc.MarkSessionRead(ctx, td.Sessions[0].ID); err != nil {
		t.Fatal(err)
	}
	sessions, err := svc.ListSessions(ctx, td.Task.ID)
	if err != nil || len(sessions) != 1 || sessions[0].Unread {
		t.Fatalf("expected unread=false, got %+v, %v", sessions, err)
	}
	pending, err := svc.ListPendingApprovals(ctx, td.Task.ID)
	if err != nil || len(pending) != 1 || pending[0].ID != apprID {
		t.Fatalf("MarkSessionRead unexpectedly cleared pending approval: %+v, %v", pending, err)
	}

	// First ResolveApproval wins.
	res1, err := svc.ResolveApproval(ctx, apprID, "allow_once", "desktop")
	if err != nil {
		t.Fatalf("first ResolveApproval failed: %v", err)
	}
	if res1.AlreadyResolved || res1.Record.State != approval.StateApproved {
		t.Fatalf("unexpected first result: %+v", res1)
	}
	if got := <-doneCh; got != "yes" {
		t.Fatalf("waiter got %q, want yes", got)
	}

	// Duplicate ResolveApproval must fail cleanly with ErrAlreadyResolved.
	res2, err := svc.ResolveApproval(ctx, apprID, "deny", "duplicate-click")
	if !errors.Is(err, approval.ErrAlreadyResolved) || !res2.AlreadyResolved {
		t.Fatalf("expected ErrAlreadyResolved on duplicate click, got res=%+v err=%v", res2, err)
	}
}

func TestLegacyMigrationIdempotencyOneToManySessionsAndReviewComments(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)

	projDir := t.TempDir()
	rawTasks, err := json.Marshal([]codedb.LegacyTask{
		{
			ID:          "legacy-1",
			Title:       "Legacy Task",
			ProjectPath: projDir,
			EngineID:    "tangma",
			TabID:       "code:legacy-1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	rep1, err := svc.MigrateLegacyTasks(ctx, string(rawTasks), nil)
	if err != nil || rep1.TasksMigrated != 1 {
		t.Fatalf("first MigrateLegacyTasks = %+v, %v", rep1, err)
	}
	rep2, err := svc.MigrateLegacyTasks(ctx, string(rawTasks), nil)
	if err != nil || rep2.TasksMigrated != 0 || rep2.TasksSkipped != 1 {
		t.Fatalf("second MigrateLegacyTasks (idempotency) = %+v, %v", rep2, err)
	}

	// Add a second session (reviewer) to the same task -> 1:N sessions.
	revSess, err := svc.CreateSession(ctx, codehost.CreateSessionReq{
		TaskID:   "legacy-1",
		Role:     codedb.SessionRoleReviewer,
		EngineID: "claude-code",
	})
	if err != nil {
		t.Fatal(err)
	}
	td, err := svc.GetTask(ctx, "legacy-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(td.Sessions) != 2 {
		t.Fatalf("expected 2 sessions (implementer + reviewer), got %d", len(td.Sessions))
	}

	// Review comments CRUD + MarkCommentsSent.
	c1, err := svc.CreateReviewComment(ctx, codehost.CreateReviewCommentReq{
		TaskID:    "legacy-1",
		SessionID: revSess.ID,
		FilePath:  "main.go",
		Side:      "right",
		StartLine: 12,
		EndLine:   14,
		Snippet:   "return nil",
		Body:      "Handle error here",
		Source:    codedb.ReviewCommentSourceUser,
		Status:    codedb.ReviewCommentStatusDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.MarkCommentsSent(ctx, []string{c1.ID}); err != nil {
		t.Fatal(err)
	}
	comments, err := svc.ListReviewComments(ctx, "legacy-1")
	if err != nil || len(comments) != 1 || comments[0].Status != codedb.ReviewCommentStatusSent {
		t.Fatalf("ListReviewComments = %+v, %v", comments, err)
	}
}

func TestTaskDeleteNoResurrectionSkipInitialSessionAndTabTitle(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)
	projDir := t.TempDir()

	proj, err := svc.OpenProject(ctx, projDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. SkipInitialSession creates a workspace with zero forced tabs.
	emptyWS, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:          proj.ID,
		Title:              "Clean Workspace",
		WorkspaceMode:      codedb.WorkspaceKindPlainDir,
		SkipInitialSession: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(emptyWS.Sessions) != 0 || emptyWS.Task.ActiveSessionID != "" {
		t.Fatalf("expected 0 initial sessions when SkipInitialSession=true, got %+v", emptyWS)
	}

	// 2. Add a session, rename it, verify persistence, then delete it cleanly.
	sess, err := svc.CreateSession(ctx, codehost.CreateSessionReq{
		TaskID:   emptyWS.Task.ID,
		Role:     codedb.SessionRoleImplementer,
		EngineID: "claude-code",
	})
	if err != nil {
		t.Fatal(err)
	}
	newTitle := "API 联调"
	updated, err := svc.UpdateSessionStatus(ctx, codehost.UpdateSessionStatusReq{
		SessionID: sess.ID,
		Title:     &newTitle,
	})
	if err != nil || updated.Title != newTitle {
		t.Fatalf("UpdateSessionStatus title = %+v, %v", updated, err)
	}
	if err := svc.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	gotAfterDel, err := svc.GetTask(ctx, emptyWS.Task.ID)
	if err != nil || len(gotAfterDel.Sessions) != 0 {
		t.Fatalf("expected 0 sessions after DeleteSession, got %+v, %v", gotAfterDel, err)
	}

	// 3. DeleteTask persists deletion so creating another task never resurrects deleted workspace.
	if err := svc.DeleteTask(ctx, emptyWS.Task.ID); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	secondWS, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:          proj.ID,
		Title:              "Second Workspace",
		WorkspaceMode:      codedb.WorkspaceKindPlainDir,
		SkipInitialSession: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	all, err := svc.ListTasks(ctx, proj.ID, true)
	if err != nil || len(all) != 1 || all[0].Task.ID != secondWS.Task.ID {
		t.Fatalf("deleted workspace resurrected! tasks=%+v err=%v", all, err)
	}
}
