package codehost_test

import (
	"context"
	"path/filepath"
	"testing"

	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
)

func TestServiceTaskFinalSummaryPassthrough(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)

	var summaryClient codehost.TaskSummaryClient = svc

	proj, err := svc.OpenProject(ctx, filepath.Join(t.TempDir(), "repo"))
	if err != nil {
		t.Fatalf("OpenProject: %v", err)
	}
	detail, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Summary Passthrough",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	payload := `{"cardId":"x","state":"completed","latestExcerpt":"done"}`
	if err := summaryClient.SetTaskFinalSummary(ctx, detail.Task.ID, payload); err != nil {
		t.Fatalf("SetTaskFinalSummary: %v", err)
	}
	got, err := summaryClient.GetTaskFinalSummary(ctx, detail.Task.ID)
	if err != nil {
		t.Fatalf("GetTaskFinalSummary: %v", err)
	}
	if got != payload {
		t.Fatalf("GetTaskFinalSummary = %q, want %q", got, payload)
	}

	fetched, err := svc.GetTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if fetched.Task.FinalSummaryJSON != payload {
		t.Fatalf("GetTask.Task.FinalSummaryJSON = %q, want %q", fetched.Task.FinalSummaryJSON, payload)
	}
}
