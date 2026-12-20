package codedb_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
)

func openTestDB(t *testing.T) *codedb.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := codedb.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("Open(%q): %v", dir, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestOpenWALPragmasAndSchemaMigrations(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	db, err := codedb.Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	var journalMode string
	if err := db.SQLDB().QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}

	var busyTimeout int
	if err := db.SQLDB().QueryRowContext(ctx, "PRAGMA busy_timeout;").Scan(&busyTimeout); err != nil {
		t.Fatalf("PRAGMA busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", busyTimeout)
	}

	var synchronous int
	if err := db.SQLDB().QueryRowContext(ctx, "PRAGMA synchronous;").Scan(&synchronous); err != nil {
		t.Fatalf("PRAGMA synchronous: %v", err)
	}
	if synchronous != 1 {
		t.Fatalf("synchronous = %d, want 1 (NORMAL)", synchronous)
	}

	var foreignKeys int
	if err := db.SQLDB().QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&foreignKeys); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("foreign_keys = %d, want 1", foreignKeys)
	}

	ver, err := db.SchemaVersion(ctx)
	if err != nil || ver < 1 {
		t.Fatalf("SchemaVersion = %d, %v; want >= 1", ver, err)
	}

	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopening the same directory must be idempotent and keep the same schema version.
	db2, err := codedb.Open(ctx, dir)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	defer db2.Close()

	ver2, err := db2.SchemaVersion(ctx)
	if err != nil || ver2 != ver {
		t.Fatalf("re-Open SchemaVersion = %d, %v; want %d", ver2, err, ver)
	}
}

func TestLargePayloadsExceeding128KiB(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	// 256 KiB payload — well above the old 64 KiB indexdb CHECK limit.
	largeText := strings.Repeat("A", 256*1024)
	largeJSON, err := json.Marshal(map[string]string{"blob": largeText})
	if err != nil {
		t.Fatal(err)
	}
	if len(largeJSON) <= 128*1024 {
		t.Fatalf("expected payload > 128 KiB, got %d", len(largeJSON))
	}

	proj, err := db.UpsertProject(ctx, codedb.Project{
		RootPath:       filepath.Join(t.TempDir(), "repo"),
		Name:           "large-repo",
		VerifyCommands: []string{"go test ./...", largeText[:130*1024]},
	})
	if err != nil {
		t.Fatalf("UpsertProject large verify commands: %v", err)
	}
	gotProj, err := db.GetProject(ctx, proj.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if len(gotProj.VerifyCommandsJSON) <= 128*1024 {
		t.Fatalf("VerifyCommandsJSON truncated: len=%d", len(gotProj.VerifyCommandsJSON))
	}

	ws, err := db.CreateWorkspace(ctx, codedb.Workspace{
		ProjectID: proj.ID,
		Cwd:       proj.RootPath,
		Kind:      codedb.WorkspaceKindMainDir,
		Ownership: codedb.WorkspaceOwnershipUser,
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	task, err := db.CreateTask(ctx, codedb.Task{
		ProjectID:   proj.ID,
		WorkspaceID: ws.ID,
		Title:       "Large goal task",
		Goal:        largeText,
	})
	if err != nil {
		t.Fatalf("CreateTask large goal: %v", err)
	}
	gotTask, err := db.GetTask(ctx, task.ID)
	if err != nil || len(gotTask.Goal) != len(largeText) {
		t.Fatalf("GetTask goal len = %d, err = %v; want %d", len(gotTask.Goal), err, len(largeText))
	}

	appr, err := db.InsertApproval(ctx, codedb.Approval{
		TaskID:      task.ID,
		ToolName:    "write_file",
		Title:       "Write large file",
		PayloadJSON: string(largeJSON),
	})
	if err != nil {
		t.Fatalf("InsertApproval large payload: %v", err)
	}
	gotAppr, err := db.GetApproval(ctx, appr.ID)
	if err != nil || len(gotAppr.PayloadJSON) != len(largeJSON) {
		t.Fatalf("GetApproval payload len = %d, err = %v; want %d", len(gotAppr.PayloadJSON), err, len(largeJSON))
	}
}

func TestOneToManyTaskSessionsAndFullCRUD(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	proj, err := db.UpsertProject(ctx, codedb.Project{
		RootPath: filepath.Join(t.TempDir(), "app"),
		Name:     "app",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveProjectVerifyCommands(ctx, proj.ID, []string{"go test ./...", "go vet ./..."}); err != nil {
		t.Fatal(err)
	}
	projects, err := db.ListProjects(ctx)
	if err != nil || len(projects) != 1 || len(projects[0].VerifyCommands) != 2 {
		t.Fatalf("ListProjects = %+v, %v", projects, err)
	}

	ws, err := db.CreateWorkspace(ctx, codedb.Workspace{
		ProjectID:  proj.ID,
		Cwd:        filepath.Join(proj.RootPath, ".worktrees", "wt-1"),
		Kind:       codedb.WorkspaceKindManagedWorktree,
		Ownership:  codedb.WorkspaceOwnershipManaged,
		GitBranch:  "feat/r1a",
		BaseCommit: "abc1234",
	})
	if err != nil {
		t.Fatal(err)
	}

	task, err := db.CreateTask(ctx, codedb.Task{
		ProjectID:   proj.ID,
		WorkspaceID: ws.ID,
		Title:       "Dual-engine feature",
		Goal:        "Implement and review",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create 3 distinct sessions for the SAME task (1:N).
	implSess, err := db.CreateSession(ctx, codedb.TaskSession{
		TaskID:     task.ID,
		Role:       codedb.SessionRoleImplementer,
		EngineID:   "tangma",
		ProviderID: "openai",
		Model:      "gpt-5",
		CanResume:  true,
		Status:     "running",
		CreatedAt:  1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	revSess, err := db.CreateSession(ctx, codedb.TaskSession{
		TaskID:             task.ID,
		Role:               codedb.SessionRoleReviewer,
		EngineID:           "claude-code",
		ExternalSessionRef: "ext-rev-1",
		CanResume:          true,
		Status:             "idle",
		Unread:             true,
		CreatedAt:          2000,
	})
	if err != nil {
		t.Fatal(err)
	}
	subSess, err := db.CreateSession(ctx, codedb.TaskSession{
		TaskID:    task.ID,
		Role:      codedb.SessionRoleSubtask,
		EngineID:  "codex",
		Status:    "completed",
		CreatedAt: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Update session and task active_session_id.
	revSess.Unread = false
	revSess.StopReason = "end_turn"
	if err := db.UpdateSession(ctx, revSess); err != nil {
		t.Fatal(err)
	}
	task.ActiveSessionID = revSess.ID
	if err := db.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}

	sessions, err := db.ListSessionsByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 3 {
		t.Fatalf("ListSessionsByTask len = %d, want 3", len(sessions))
	}
	if sessions[0].ID != implSess.ID || sessions[1].ID != revSess.ID || sessions[2].ID != subSess.ID {
		t.Fatalf("unexpected session order/IDs: %+v", sessions)
	}
	if sessions[1].Unread || sessions[1].StopReason != "end_turn" {
		t.Fatalf("reviewer session update not persisted: %+v", sessions[1])
	}

	// Verification runs CRUD.
	vrun, err := db.CreateVerificationRun(ctx, codedb.VerificationRun{
		TaskID:               task.ID,
		WorkspaceID:          ws.ID,
		Command:              "go test ./...",
		Cwd:                  ws.Cwd,
		StartFingerprintJSON: `{"head":"abc1234"}`,
		LogPath:              "/tmp/run1.log",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishVerificationRun(ctx, vrun.ID, codedb.VerificationPassed, 0, 0, `{"head":"abc1234"}`, false); err != nil {
		t.Fatal(err)
	}
	runs, err := db.ListVerificationRunsByTask(ctx, task.ID)
	if err != nil || len(runs) != 1 || runs[0].Status != codedb.VerificationPassed {
		t.Fatalf("ListVerificationRunsByTask = %+v, %v", runs, err)
	}

	// Review comments CRUD.
	rc, err := db.CreateReviewComment(ctx, codedb.ReviewComment{
		TaskID:      task.ID,
		SessionID:   revSess.ID,
		FilePath:    "internal/codedb/db.go",
		Side:        "right",
		StartLine:   10,
		EndLine:     15,
		Snippet:     "func Open(...)",
		SnippetHash: "sha256:deadbeef",
		Body:        "Check error wrap",
		Source:      codedb.ReviewCommentSourceUser,
		Status:      codedb.ReviewCommentStatusDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	rc.Status = codedb.ReviewCommentStatusSent
	if err := db.UpdateReviewComment(ctx, rc); err != nil {
		t.Fatal(err)
	}
	comments, err := db.ListReviewCommentsByTask(ctx, task.ID)
	if err != nil || len(comments) != 1 || comments[0].Status != codedb.ReviewCommentStatusSent {
		t.Fatalf("ListReviewCommentsByTask = %+v, %v", comments, err)
	}
}

func TestWorkspaceReferenceCounting(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	proj, err := db.UpsertProject(ctx, codedb.Project{RootPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := db.CreateWorkspace(ctx, codedb.Workspace{
		ProjectID: proj.ID,
		Cwd:       filepath.Join(proj.RootPath, ".wt"),
		Kind:      codedb.WorkspaceKindManagedWorktree,
		Ownership: codedb.WorkspaceOwnershipManaged,
	})
	if err != nil {
		t.Fatal(err)
	}

	cnt, err := db.CountActiveTasksUsingWorkspace(ctx, ws.ID)
	if err != nil || cnt != 0 {
		t.Fatalf("initial count = %d, %v; want 0", cnt, err)
	}

	t1, err := db.CreateTask(ctx, codedb.Task{ProjectID: proj.ID, WorkspaceID: ws.ID, Title: "T1"})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := db.CreateTask(ctx, codedb.Task{ProjectID: proj.ID, WorkspaceID: ws.ID, Title: "T2"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.CreateTask(ctx, codedb.Task{ProjectID: proj.ID, WorkspaceID: ws.ID, Title: "T3", Archived: true})
	if err != nil {
		t.Fatal(err)
	}

	cnt, err = db.CountActiveTasksUsingWorkspace(ctx, ws.ID)
	if err != nil || cnt != 2 {
		t.Fatalf("count with 2 active + 1 archived = %d, %v; want 2", cnt, err)
	}

	// Archive t1 -> active count should drop to 1.
	t1.Archived = true
	if err := db.UpdateTask(ctx, t1); err != nil {
		t.Fatal(err)
	}
	cnt, err = db.CountActiveTasksUsingWorkspace(ctx, ws.ID)
	if err != nil || cnt != 1 {
		t.Fatalf("count after archiving T1 = %d, %v; want 1", cnt, err)
	}

	// Archive t2 -> active count should drop to 0 (safe to clean managed worktree).
	t2.Archived = true
	if err := db.UpdateTask(ctx, t2); err != nil {
		t.Fatal(err)
	}
	cnt, err = db.CountActiveTasksUsingWorkspace(ctx, ws.ID)
	if err != nil || cnt != 0 {
		t.Fatalf("count after archiving T2 = %d, %v; want 0", cnt, err)
	}
}

func TestMigrateLegacyNativeTasksIdempotent(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	rootA := filepath.Join(t.TempDir(), "projA")
	rootB := filepath.Join(t.TempDir(), "projB")

	legacyProjects := []codedb.LegacyProject{
		{RootPath: rootA, Name: "Project Alpha", LastOpenedAt: 1700000001000, CreatedAt: 1700000000000},
	}

	legacyTasks := []codedb.LegacyTask{
		{
			ID:          "task-1",
			Title:       "Fix bug",
			ProjectPath: rootA,
			EngineID:    "tangma",
			ProviderID:  "openai",
			Model:       "gpt-5",
			Archived:    false,
			CreatedAt:   1700000010000,
			TabID:       "code:task-1",
		},
		{
			ID:          "task-2",
			Title:       "", // should default to "未命名任务"
			ProjectPath: rootB,
			EngineID:    "claude-code",
			Archived:    true,
			CreatedAt:   1700000020000,
			TabID:       "", // should default to "code:task-2"
		},
		// Duplicate ID in legacy JSON must be deduplicated.
		{
			ID:          "task-1",
			Title:       "Duplicate should be ignored",
			ProjectPath: rootA,
			EngineID:    "tangma",
			TabID:       "code:task-1",
		},
	}
	rawJSON, err := json.Marshal(legacyTasks)
	if err != nil {
		t.Fatal(err)
	}

	// First run.
	rep1, err := db.MigrateLegacyNativeTasks(ctx, string(rawJSON), legacyProjects)
	if err != nil {
		t.Fatalf("first migration: %v", err)
	}
	if rep1.ProjectsCreated != 2 || rep1.WorkspacesCreated != 2 || rep1.TasksMigrated != 2 || rep1.TasksSkipped != 0 || rep1.SessionsCreated != 2 {
		t.Fatalf("unexpected first report: %+v", rep1)
	}

	// Verify migrated data fidelity.
	allTasks, err := db.ListAllTasks(ctx, true)
	if err != nil || len(allTasks) != 2 {
		t.Fatalf("ListAllTasks = %d, %v; want 2", len(allTasks), err)
	}
	t1, err := db.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if t1.Title != "Fix bug" || t1.Archived || t1.ActiveSessionID != "code:task-1" {
		t.Fatalf("task-1 mismatch: %+v", t1)
	}
	ws1, err := db.GetWorkspace(ctx, t1.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if ws1.Kind != codedb.WorkspaceKindMainDir || ws1.Ownership != codedb.WorkspaceOwnershipUser || ws1.Cwd != filepath.Clean(rootA) {
		t.Fatalf("workspace-1 mismatch: %+v", ws1)
	}
	s1, err := db.ListSessionsByTask(ctx, "task-1")
	if err != nil || len(s1) != 1 || s1[0].ID != "code:task-1" || s1[0].EngineID != "tangma" || s1[0].ProviderID != "openai" || s1[0].Model != "gpt-5" {
		t.Fatalf("task-1 sessions mismatch: %+v, %v", s1, err)
	}

	t2, err := db.GetTask(ctx, "task-2")
	if err != nil {
		t.Fatal(err)
	}
	if t2.Title != "未命名任务" || !t2.Archived || t2.ActiveSessionID != "code:task-2" {
		t.Fatalf("task-2 mismatch: %+v", t2)
	}

	// Second run: 100% idempotent — zero new projects/workspaces/tasks/sessions.
	rep2, err := db.MigrateLegacyNativeTasks(ctx, string(rawJSON), legacyProjects)
	if err != nil {
		t.Fatalf("second migration: %v", err)
	}
	if rep2.ProjectsCreated != 0 || rep2.WorkspacesCreated != 0 || rep2.TasksMigrated != 0 || rep2.TasksSkipped != 2 || rep2.SessionsCreated != 0 {
		t.Fatalf("unexpected second report (not idempotent): %+v", rep2)
	}
}

func TestResolveApprovalAtomicSingleWinnerConcurrency(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	appr, err := db.InsertApproval(ctx, codedb.Approval{
		TaskID:   "task-race",
		ToolName: "bash",
		Title:    "Run rm",
	})
	if err != nil {
		t.Fatal(err)
	}

	const workers = 32
	var wins atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]codedb.Approval, workers)
	errs := make([]error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			state := codedb.ApprovalApproved
			decision := "allow_once"
			if idx%2 == 1 {
				state = codedb.ApprovalRejected
				decision = "deny"
			}
			got, won, err := db.ResolveApprovalAtomic(ctx, appr.ID, state, decision, fmt.Sprintf("client-%d", idx), 0)
			results[idx] = got
			errs[idx] = err
			if won {
				wins.Add(1)
			}
		}(i)
	}

	close(start)
	wg.Wait()

	if gotWins := wins.Load(); gotWins != 1 {
		t.Fatalf("single-winner violated: got %d winners, want 1", gotWins)
	}

	final, err := db.GetApproval(ctx, appr.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d error: %v", i, errs[i])
		}
		if results[i].State != final.State || results[i].ResolvedBy != final.ResolvedBy || results[i].Decision != final.Decision {
			t.Fatalf("worker %d saw inconsistent record %+v vs final %+v", i, results[i], final)
		}
	}
}

func TestApprovalServiceWithCodeDBStoreRoundtrip(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	svc := &approval.Service{}
	svc.SetStore(db)

	// 1. WaitWithTimeout -> approved -> persisted in code.db.
	idCh := make(chan string, 1)
	doneCh := make(chan struct {
		id       string
		decision string
		err      error
	}, 1)

	go func() {
		id, dec, err := svc.WaitWithTimeout(ctx, approval.RequestOptions{
			TaskID:     "task-1",
			SessionID:  "sess-1",
			RunID:      "run-1",
			ToolCallID: "tc-1",
			ToolName:   "bash",
			Title:      "Run tests",
			Payload:    `{"cmd":"go test"}`,
			Options:    map[string]string{"allow_once": "opt-allow", "reject_once": "opt-deny"},
			Emit:       func(id string) { idCh <- id },
		}, 0) // indefinite long-wait
		doneCh <- struct {
			id       string
			decision string
			err      error
		}{id, dec, err}
	}()

	apprID := <-idCh
	pending, err := db.ListPendingApprovals(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != apprID {
		t.Fatalf("ListPendingApprovals = %+v, %v", pending, err)
	}

	rec, err := svc.ResolveWithActor(apprID, "allow_once", "desktop-user")
	if err != nil {
		t.Fatalf("ResolveWithActor: %v", err)
	}
	if rec.State != approval.StateApproved || rec.ResolvedBy != "desktop-user" {
		t.Fatalf("unexpected resolved record: %+v", rec)
	}

	res := <-doneCh
	if res.err != nil || res.decision != "opt-allow" {
		t.Fatalf("WaitWithTimeout result = %+v", res)
	}

	// Duplicate resolve on a fresh Service instance (simulating restart/replay) must fail with ErrAlreadyResolved.
	svc2 := &approval.Service{}
	svc2.SetStore(db)
	_, err = svc2.ResolveWithActor(apprID, "deny", "mobile-replay")
	if !errors.Is(err, approval.ErrAlreadyResolved) {
		t.Fatalf("replay after restart err = %v, want ErrAlreadyResolved", err)
	}

	// 2. Timeout expiry persists StateExpired and blocks replay.
	var expiredID string
	_, _, err = svc.WaitWithTimeout(ctx, approval.RequestOptions{
		TaskID:   "task-1",
		ToolName: "bash",
		Options:  map[string]string{"allow_once": "opt-allow"},
		Emit:     func(id string) { expiredID = id },
	}, 15*time.Millisecond)
	if !errors.Is(err, approval.ErrApprovalExpired) {
		t.Fatalf("expected ErrApprovalExpired, got %v", err)
	}

	persisted, err := db.GetApproval(ctx, expiredID)
	if err != nil || persisted.State != codedb.ApprovalExpired {
		t.Fatalf("persisted expired approval = %+v, %v", persisted, err)
	}
	if _, err := svc2.ResolveWithActor(expiredID, "allow_once", "late-click"); !errors.Is(err, approval.ErrApprovalExpired) {
		t.Fatalf("late replay on expired approval err = %v, want ErrApprovalExpired", err)
	}

	// 3. MarkExpiredApprovals marks orphaned pending approvals expired.
	orphaned, err := db.InsertApproval(ctx, codedb.Approval{
		TaskID:   "task-1",
		ToolName: "bash",
	})
	if err != nil {
		t.Fatal(err)
	}
	n, err := db.MarkExpiredApprovals(ctx, 0, "restart_cleanup")
	if err != nil || n != 1 {
		t.Fatalf("MarkExpiredApprovals = %d, %v; want 1", n, err)
	}
	gotOrphaned, err := db.GetApproval(ctx, orphaned.ID)
	if err != nil || gotOrphaned.State != codedb.ApprovalExpired {
		t.Fatalf("orphaned approval state = %+v, %v", gotOrphaned, err)
	}
}

func TestDeleteTaskTombstonesLegacyMigrationAndDeleteSessionAndTitle(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	projDir := filepath.Join(t.TempDir(), "proj")
	rawJSON, err := json.Marshal([]codedb.LegacyTask{
		{
			ID:          "legacy-del-1",
			Title:       "To Be Deleted",
			ProjectPath: projDir,
			EngineID:    "claude-code",
			TabID:       "sess-legacy-1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rep1, err := db.MigrateLegacyNativeTasks(ctx, string(rawJSON), nil)
	if err != nil || rep1.TasksMigrated != 1 {
		t.Fatalf("initial migrate = %+v, %v", rep1, err)
	}

	// Persist custom title on session.
	sess, err := db.GetSession(ctx, "sess-legacy-1")
	if err != nil {
		t.Fatal(err)
	}
	sess.Title = "重构路由"
	if err := db.UpdateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	gotSess, err := db.GetSession(ctx, "sess-legacy-1")
	if err != nil || gotSess.Title != "重构路由" {
		t.Fatalf("persisted session title = %+v, %v", gotSess, err)
	}

	// DeleteSession deletes the session and clears task.ActiveSessionID.
	if err := db.DeleteSession(ctx, "sess-legacy-1"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := db.GetSession(ctx, "sess-legacy-1"); !errors.Is(err, codedb.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for deleted session, got %v", err)
	}
	taskAfterSessDel, err := db.GetTask(ctx, "legacy-del-1")
	if err != nil || taskAfterSessDel.ActiveSessionID != "" {
		t.Fatalf("expected cleared ActiveSessionID after DeleteSession, got %+v, %v", taskAfterSessDel, err)
	}

	// DeleteTask hard-deletes task and tombstones its ID so legacy migration never resurrects it.
	if err := db.DeleteTask(ctx, "legacy-del-1"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if _, err := db.GetTask(ctx, "legacy-del-1"); !errors.Is(err, codedb.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for deleted task, got %v", err)
	}
	rep2, err := db.MigrateLegacyNativeTasks(ctx, string(rawJSON), nil)
	if err != nil || rep2.TasksMigrated != 0 || rep2.TasksSkipped != 1 {
		t.Fatalf("tombstoned legacy task resurrected! report=%+v, err=%v", rep2, err)
	}
	remaining, err := db.ListAllTasks(ctx, true)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected 0 tasks after tombstone re-migration, got %d (%v)", len(remaining), err)
	}
}

func TestProjectDisplayBadgeMigrationAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	ver, err := db.SchemaVersion(ctx)
	if err != nil || ver < 8 {
		t.Fatalf("SchemaVersion = %d, %v; want >= 8", ver, err)
	}
	for _, col := range []string{"badge_text", "badge_color"} {
		var n int
		if err := db.SQLDB().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM pragma_table_info('projects') WHERE name = ?", col,
		).Scan(&n); err != nil || n != 1 {
			t.Fatalf("projects.%s column count = %d, %v; want 1", col, n, err)
		}
	}

	root := filepath.Join(t.TempDir(), "demo")
	p, err := db.UpsertProject(ctx, codedb.Project{RootPath: root})
	if err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	if p.BadgeText != "" || p.BadgeColor != "" {
		t.Fatalf("fresh project badge = %q/%q, want empty defaults", p.BadgeText, p.BadgeColor)
	}

	if err := db.UpdateProjectDisplay(ctx, p.ID, " 糖 ", "#3B82F6"); err != nil {
		t.Fatalf("UpdateProjectDisplay: %v", err)
	}
	got, err := db.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.BadgeText != "糖" || got.BadgeColor != "#3B82F6" {
		t.Fatalf("GetProject badge = %q/%q, want 糖/#3B82F6", got.BadgeText, got.BadgeColor)
	}

	// Re-opening (upsert) the same root must preserve the custom display settings.
	again, err := db.UpsertProject(ctx, codedb.Project{RootPath: root})
	if err != nil {
		t.Fatalf("UpsertProject again: %v", err)
	}
	if again.BadgeText != "糖" || again.BadgeColor != "#3B82F6" {
		t.Fatalf("upsert clobbered badge = %q/%q", again.BadgeText, again.BadgeColor)
	}
	list, err := db.ListProjects(ctx)
	if err != nil || len(list) != 1 || list[0].BadgeText != "糖" {
		t.Fatalf("ListProjects = %+v, %v", list, err)
	}
	byRoot, err := db.GetProjectByRootPath(ctx, root)
	if err != nil || byRoot.BadgeColor != "#3B82F6" {
		t.Fatalf("GetProjectByRootPath = %+v, %v", byRoot, err)
	}

	// Empty values restore automatic defaults.
	if err := db.UpdateProjectDisplay(ctx, p.ID, "", ""); err != nil {
		t.Fatalf("UpdateProjectDisplay reset: %v", err)
	}
	reset, _ := db.GetProject(ctx, p.ID)
	if reset.BadgeText != "" || reset.BadgeColor != "" {
		t.Fatalf("reset badge = %q/%q, want empty", reset.BadgeText, reset.BadgeColor)
	}

	if err := db.UpdateProjectDisplay(ctx, "missing", "X", ""); !errors.Is(err, codedb.ErrNotFound) {
		t.Fatalf("UpdateProjectDisplay(missing) err = %v, want ErrNotFound", err)
	}
	if err := db.UpdateProjectDisplay(ctx, " ", "X", ""); err == nil {
		t.Fatal("UpdateProjectDisplay(empty id) err = nil, want error")
	}
}
