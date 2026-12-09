package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"tangbao/internal/events"
)

type richFakeADE struct{}

func (richFakeADE) Overview(context.Context) (string, error) {
	return `{"projects":[]}`, nil
}
func (richFakeADE) Inspect(_ context.Context, id string) (string, error) {
	return `{"task":{"id":"task-inspect"},"session":{"id":"sess-inspect"}}`, nil
}
func (richFakeADE) CreateTask(context.Context, string, string, string, string) (string, error) {
	return `{"task":{"id":"task-new","activeSessionId":"sess-new"},"sessions":[{"id":"sess-new"}]}`, nil
}
func (richFakeADE) Send(_ context.Context, sessionID, _ string) (string, error) {
	return `{"sent":true,"taskId":"task-send","sessionId":"` + sessionID + `","message":"已发送"}`, nil
}
func (richFakeADE) Stop(context.Context, string) (string, error) {
	return "已停止", nil
}
func (richFakeADE) Verify(_ context.Context, taskID, _ string) (string, error) {
	return `{"id":"run-1","taskId":"` + taskID + `","status":"passed"}`, nil
}

type autoApprove struct{}

func (autoApprove) PermissionTimeout() time.Duration { return time.Minute }
func (autoApprove) RequestPermission(_ context.Context, _ map[string]string, emit func(string)) (string, error) {
	if emit != nil {
		emit("ap-1")
	}
	return "allow_once", nil
}
func (autoApprove) RequestContext(context.Context, string) (string, error) { return "ap-1", nil }

func TestADEToolsEmitWidgetsAndFreshnessHint(t *testing.T) {
	reg, err := NewWorkspaceRegistry(t.TempDir(), Workspace{ADE: richFakeADE{}}, nil, nil, autoApprove{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	var emitted []events.WidgetRef
	ts := &TurnToolState{
		EmitWidget: func(ref events.WidgetRef) {
			emitted = append(emitted, ref)
		},
	}
	ctx := WithToolState(context.Background(), ts)

	runTool := func(name, input string) string {
		t.Helper()
		tool, ok := reg.Get(name)
		if !ok {
			t.Fatalf("missing tool %s", name)
		}
		out, err := tool.Run(ctx, json.RawMessage(input))
		if err != nil {
			t.Fatalf("%s failed: %v", name, err)
		}
		if !strings.Contains(out, "as_of") || !strings.Contains(out, "<ade_status>") {
			t.Fatalf("%s output missing as_of or <ade_status> hint: %s", name, out)
		}
		return out
	}

	runTool("ade_overview", `{}`)
	runTool("ade_inspect", `{"id":"sess-inspect"}`)
	runTool("ade_create_task", `{"projectId":"p1","title":"fix bug"}`)
	runTool("ade_send", `{"sessionId":"sess-send","text":"please fix"}`)
	runTool("ade_verify", `{"taskId":"task-verify","command":"go test ./..."}`)
	runTool("ade_stop", `{"sessionId":"sess-send"}`)

	want := []events.WidgetRef{
		{Kind: events.WidgetKindADETask, TaskID: "task-inspect", SessionID: "sess-inspect"},
		{Kind: events.WidgetKindADETask, TaskID: "task-new", SessionID: "sess-new"},
		{Kind: events.WidgetKindADETask, TaskID: "task-send", SessionID: "sess-send"},
		{Kind: events.WidgetKindADETask, TaskID: "task-verify", SessionID: ""},
	}
	if len(emitted) != len(want) {
		t.Fatalf("emitted %d widgets (%+v), want %d (%+v)", len(emitted), emitted, len(want), want)
	}
	for i := range want {
		if emitted[i] != want[i] {
			t.Fatalf("widget[%d] = %+v, want %+v", i, emitted[i], want[i])
		}
	}

	// Verify ADE tool descriptions accurately reflect Project/Workspace/Session model without stale TUI/MCP wording.
	for _, spec := range reg.Specs() {
		if !strings.HasPrefix(spec.Name, "ade_") {
			continue
		}
		if strings.Contains(spec.Description, "TUI") || strings.Contains(spec.Description, "MCP") {
			t.Fatalf("%s description contains stale wording: %q", spec.Name, spec.Description)
		}
	}
	if ov, ok := reg.Get("ade_overview"); !ok || !strings.Contains(ov.Description(), "chat/cli/shell") {
		t.Fatalf("ade_overview description should mention chat/cli/shell session kinds")
	}
}
