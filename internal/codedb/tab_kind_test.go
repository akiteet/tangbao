package codedb_test

import (
	"context"
	"testing"

	"tangbao/internal/codedb"
)

func TestRestoreLegacyTabKindsAndSelection(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	db, err := codedb.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, err := db.UpsertProject(ctx, codedb.Project{RootPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	w, err := db.CreateWorkspace(ctx, codedb.Workspace{ProjectID: p.ID, Cwd: dir, Kind: codedb.WorkspaceKindPlainDir, Ownership: codedb.WorkspaceOwnershipUser})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateTask(ctx, codedb.Task{ProjectID: p.ID, WorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		if _, err := db.CreateTaskTab(ctx, codedb.TaskSession{ID: id, TaskID: task.ID, EngineID: "installed"}, true); err != nil {
			t.Fatal(err)
		}
	}
	_, err = db.SQLDB().ExecContext(ctx, `ALTER TABLE task_sessions DROP COLUMN tab_kind;
ALTER TABLE task_sessions ADD COLUMN ui_mode TEXT NOT NULL DEFAULT 'acp';
UPDATE task_sessions SET ui_mode='tui' WHERE id='second';
DELETE FROM schema_migrations WHERE version=5;`)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := codedb.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	detail, err := reopened.TaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.ActiveSessionID != "second" || len(detail.Sessions) != 2 || detail.Sessions[0].Kind != codedb.ChatTab || detail.Sessions[1].Kind != codedb.CLITab {
		t.Fatalf("migrated task %+v", detail)
	}
	shell, err := reopened.CreateTaskTab(ctx, codedb.TaskSession{TaskID: task.ID, Kind: codedb.ShellTab}, true)
	if err != nil {
		t.Fatal(err)
	}
	detail, err = reopened.TaskDetail(ctx, task.ID)
	if err != nil || detail.Task.ActiveSessionID != shell.ID || shell.Kind != codedb.ShellTab {
		t.Fatalf("shell %+v task %+v err %v", shell, detail.Task, err)
	}
}
