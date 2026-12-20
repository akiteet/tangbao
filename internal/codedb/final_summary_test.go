package codedb_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"tangbao/internal/codedb"
)

func TestTaskFinalSummaryReadWriteAndMigrationFromV6(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)

	ver, err := db.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if ver < 7 {
		t.Fatalf("SchemaVersion = %d, want >= 7", ver)
	}

	proj, err := db.UpsertProject(ctx, codedb.Project{
		RootPath: filepath.Join(t.TempDir(), "proj"),
		Name:     "proj",
	})
	if err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	ws, err := db.CreateWorkspace(ctx, codedb.Workspace{
		ProjectID: proj.ID,
		Cwd:       proj.RootPath,
		Kind:      codedb.WorkspaceKindPlainDir,
		Ownership: codedb.WorkspaceOwnershipUser,
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	task, err := db.CreateTask(ctx, codedb.Task{
		ProjectID:   proj.ID,
		WorkspaceID: ws.ID,
		Title:       "Summary Task",
		Status:      "idle",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	if raw, err := db.GetTaskFinalSummary(ctx, task.ID); err != nil || raw != "" {
		t.Fatalf("initial GetTaskFinalSummary = (%q, %v), want empty", raw, err)
	}

	wantJSON := `{"taskId":"` + task.ID + `","state":"completed","latestExcerpt":"all tests passed"}`
	if err := db.SetTaskFinalSummary(ctx, task.ID, wantJSON); err != nil {
		t.Fatalf("SetTaskFinalSummary: %v", err)
	}

	got, err := db.GetTaskFinalSummary(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTaskFinalSummary: %v", err)
	}
	if got != wantJSON {
		t.Fatalf("GetTaskFinalSummary = %q, want %q", got, wantJSON)
	}

	// Verify TaskDetail & GetTask surface FinalSummaryJSON and UpdateTask preserves it.
	loaded, err := db.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if loaded.FinalSummaryJSON != wantJSON {
		t.Fatalf("GetTask.FinalSummaryJSON = %q, want %q", loaded.FinalSummaryJSON, wantJSON)
	}
	loaded.Title = "Renamed Task"
	if err := db.UpdateTask(ctx, loaded); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	detail, err := db.TaskDetail(ctx, task.ID)
	if err != nil {
		t.Fatalf("TaskDetail: %v", err)
	}
	if detail.Task.FinalSummaryJSON != wantJSON {
		t.Fatalf("TaskDetail.Task.FinalSummaryJSON = %q, want %q", detail.Task.FinalSummaryJSON, wantJSON)
	}

	if err := db.SetTaskFinalSummary(ctx, "non-existent", "{}"); !errors.Is(err, codedb.ErrNotFound) {
		t.Fatalf("SetTaskFinalSummary(missing) err = %v, want ErrNotFound", err)
	}
	if _, err := db.GetTaskFinalSummary(ctx, "non-existent"); !errors.Is(err, codedb.ErrNotFound) {
		t.Fatalf("GetTaskFinalSummary(missing) err = %v, want ErrNotFound", err)
	}

	// Simulate an existing v6 database without final_summary_json and reopen to verify v7 migration.
	legacyDir := t.TempDir()
	legacyDB, err := codedb.Open(ctx, legacyDir)
	if err != nil {
		t.Fatalf("Open legacy seed: %v", err)
	}
	lProj, err := legacyDB.UpsertProject(ctx, codedb.Project{RootPath: filepath.Join(t.TempDir(), "legacy"), Name: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	lWS, err := legacyDB.CreateWorkspace(ctx, codedb.Workspace{
		ProjectID: lProj.ID, Cwd: lProj.RootPath, Kind: codedb.WorkspaceKindPlainDir, Ownership: codedb.WorkspaceOwnershipUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	lTask, err := legacyDB.CreateTask(ctx, codedb.Task{ProjectID: lProj.ID, WorkspaceID: lWS.ID, Title: "Legacy v6"})
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}

	rawSQL, err := sql.Open("sqlite", filepath.Join(legacyDir, "code.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawSQL.ExecContext(ctx, "ALTER TABLE tasks DROP COLUMN final_summary_json;"); err != nil {
		t.Fatalf("drop column to simulate v6: %v", err)
	}
	if _, err := rawSQL.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version = 7;"); err != nil {
		t.Fatalf("delete v7 marker: %v", err)
	}
	if err := rawSQL.Close(); err != nil {
		t.Fatal(err)
	}

	migrated, err := codedb.Open(ctx, legacyDir)
	if err != nil {
		t.Fatalf("reopen v6 db for migration: %v", err)
	}
	defer migrated.Close()

	if ver, err := migrated.SchemaVersion(ctx); err != nil || ver < 7 {
		t.Fatalf("migrated SchemaVersion = %d, %v; want >= 7", ver, err)
	}
	if s, err := migrated.GetTaskFinalSummary(ctx, lTask.ID); err != nil || s != "" {
		t.Fatalf("migrated task final_summary_json = (%q, %v), want empty", s, err)
	}
}
