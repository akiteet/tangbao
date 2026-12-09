package codedb_test

import (
	"context"
	"errors"
	"testing"

	"tangbao/internal/codedb"
)

func TestTaskListingKeepsApprovalAndTabsWithTheirTask(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	p, err := db.UpsertProject(ctx, codedb.Project{RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	w, err := db.CreateWorkspace(ctx, codedb.Workspace{ProjectID: p.ID, Cwd: p.RootPath, Kind: codedb.WorkspaceKindPlainDir, Ownership: codedb.WorkspaceOwnershipUser})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"chat", "shell"} {
		_, err := db.CreateTask(ctx, codedb.Task{ID: id, ProjectID: p.ID, WorkspaceID: w.ID, Title: id, Archived: id == "shell"})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"tab-b", "tab-a"} {
		_, err := db.CreateSession(ctx, codedb.TaskSession{ID: id, TaskID: "chat", CreatedAt: 42, Role: codedb.SessionRoleImplementer})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.InsertApproval(ctx, codedb.Approval{TaskID: "chat", ToolName: "test"}); err != nil {
		t.Fatal(err)
	}
	list, err := db.ListTaskDetails(ctx, p.ID, false)
	if err != nil || len(list) != 1 {
		t.Fatalf("active tasks %v, error %v", list, err)
	}
	item := list[0]
	if item.Task.ID != "chat" || item.Workspace.ID != w.ID || !item.PendingApproval || len(item.Sessions) != 2 || item.Sessions[0].ID != "tab-a" || item.Sessions[1].ID != "tab-b" {
		t.Fatalf("chat listing %+v", item)
	}
	shell, err := db.TaskDetail(ctx, "shell")
	if err != nil || shell.PendingApproval || len(shell.Sessions) != 0 || !shell.Task.Archived {
		t.Fatalf("shell listing %+v, error %v", shell, err)
	}
	if _, err := db.TaskDetail(ctx, "missing"); !errors.Is(err, codedb.ErrNotFound) {
		t.Fatalf("missing task error %v", err)
	}
}
