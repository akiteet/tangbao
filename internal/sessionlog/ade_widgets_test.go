package sessionlog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangbao/agent"
	"tangbao/internal/events"
)

func TestWidgetsAndADEActionAppendOnlyRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.jsonl")
	if err := os.WriteFile(path, []byte(`{"role":"user","content":"legacy line"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := AppendRecord(path, Record{
		Message: agent.Message{Role: "tool", ToolCallID: "c1", ToolName: "ade_send", Content: "ok"},
		Widgets: []events.WidgetRef{{Kind: events.WidgetKindADETask, TaskID: "task-1", SessionID: "sess-1"}},
	}); err != nil {
		t.Fatalf("AppendRecord(widgets) failed: %v", err)
	}

	action := &events.ADEActionRecord{
		Actor:     "mobile:iphone",
		Kind:      "approve",
		TaskID:    "task-1",
		SessionID: "sess-1",
		Brief:     "批准执行 go test",
		At:        1700000000000,
	}
	if err := AppendRecord(path, Record{ADEAction: action}); err != nil {
		t.Fatalf("AppendRecord(ADEAction) failed: %v", err)
	}

	records, malformed, err := Read(path)
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	if malformed != 0 {
		t.Fatalf("expected 0 malformed records, got %d", malformed)
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 records, got %d", len(records))
	}
	if len(records[1].Widgets) != 1 || records[1].Widgets[0].TaskID != "task-1" || records[1].Widgets[0].SessionID != "sess-1" {
		t.Fatalf("unexpected widgets: %+v", records[1].Widgets)
	}
	if records[2].ADEAction == nil || records[2].ADEAction.Actor != "mobile:iphone" || records[2].ADEAction.Kind != "approve" {
		t.Fatalf("unexpected ADEAction: %+v", records[2].ADEAction)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "frozen") {
		t.Fatalf("JSONL must not persist frozen snapshots: %s", string(raw))
	}
}
