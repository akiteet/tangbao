package tangma

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tools"
)

func TestWidgetEmissionADEActionAndEphemeralADEStatusInjection(t *testing.T) {
	dir := t.TempDir()
	tabID := "tab-ade-flow"
	path, err := SessionPath(dir, tabID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}

	reg := &agent.Registry{}
	if err := reg.Register(scriptedTool{
		name: "ade_send",
		run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			// Emit the same widget twice in one turn to verify deduplication.
			ref := events.WidgetRef{Kind: events.WidgetKindADETask, TaskID: "task-42", SessionID: "sess-99"}
			tools.EmitWidget(ctx, ref)
			tools.EmitWidget(ctx, ref)
			return `{"sent":true,"taskId":"task-42","sessionId":"sess-99"}`, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	provider := &scriptedProvider{
		rounds: []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error){
			// Turn 1 round 1: invoke ade_send
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				return []agent.ToolCall{{ID: "call-ade-1", Name: "ade_send", Input: json.RawMessage(`{}`)}}, nil
			},
			// Turn 1 round 2: final reply
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "已派发任务"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
			// Turn 2: user asks about progress after clicking approve on card
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "任务已完成"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
			// Turn 3: follow-up turn with no new card actions
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "好的"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
		},
	}

	var mu sync.Mutex
	var formatCalls []struct {
		tabID   string
		taskIDs []string
		actions []events.ADEActionRecord
	}

	svc := NewService(Deps{
		StateDir: dir,
		FormatADEStatus: func(_ context.Context, gotTab string, taskIDs []string, actions []events.ADEActionRecord) string {
			mu.Lock()
			formatCalls = append(formatCalls, struct {
				tabID   string
				taskIDs []string
				actions []events.ADEActionRecord
			}{
				tabID:   gotTab,
				taskIDs: append([]string(nil), taskIDs...),
				actions: append([]events.ADEActionRecord(nil), actions...),
			})
			mu.Unlock()
			if len(taskIDs) == 0 {
				return ""
			}
			var b strings.Builder
			b.WriteString("task=task-42 state=completed")
			for _, a := range actions {
				b.WriteString(" action=" + a.Actor + ":" + a.Kind + ":" + a.Brief)
			}
			return b.String()
		},
	})

	a := &agent.Session{
		Provider: provider,
		Tools:    reg,
		Append:   func(m agent.Message) error { return AppendMessage(path, m) },
	}
	if err := svc.Register(tabID, StartedSession{Agent: a, path: path}); err != nil {
		t.Fatal(err)
	}

	var attached []events.WidgetAttached
	deps := svc.Deps
	deps.Emit = func(_ string, ev events.Event) {
		if w, ok := ev.Payload.(events.WidgetAttached); ok {
			attached = append(attached, w)
		}
	}

	// Turn 1: triggers ade_send -> WidgetAttached + persisted WidgetRef.
	if err := svc.Send(tabID, "让 ADE 修 bug", nil, deps); err != nil {
		t.Fatalf("Turn 1 failed: %v", err)
	}
	if len(attached) != 1 {
		t.Fatalf("expected 1 deduplicated WidgetAttached event, got %+v", attached)
	}
	if attached[0].TabID != tabID || attached[0].MsgID != "call-ade-1" || attached[0].Widget.TaskID != "task-42" || attached[0].Widget.SessionID != "sess-99" {
		t.Fatalf("unexpected WidgetAttached: %+v", attached[0])
	}

	// User clicks Approve directly on the ADE card between Turn 1 and Turn 2.
	if err := svc.AppendADEAction(tabID, events.ADEActionRecord{
		Actor:     "desktop",
		Kind:      "approve",
		TaskID:    "task-42",
		SessionID: "sess-99",
		Brief:     "批准执行 go test",
	}); err != nil {
		t.Fatalf("AppendADEAction failed: %v", err)
	}

	// Reloading conversation messages must exclude standalone ADEAction records.
	loadedMsgs, err := LoadSession(path)
	if err != nil {
		t.Fatalf("LoadSession failed: %v", err)
	}
	for _, m := range loadedMsgs {
		if strings.Contains(m.Content, "批准执行 go test") {
			t.Fatalf("LoadSession must not inject standalone ADEAction into agent.Messages: %+v", m)
		}
	}

	// Turn 2: model must receive ephemeral <ade_status> with task-42 and the approve action.
	if err := svc.Send(tabID, "刚才那个任务怎样了？", nil, deps); err != nil {
		t.Fatalf("Turn 2 failed: %v", err)
	}
	if len(formatCalls) != 2 {
		t.Fatalf("expected 2 FormatADEStatus calls, got %d", len(formatCalls))
	}
	if !slices.Equal(formatCalls[1].taskIDs, []string{"task-42"}) {
		t.Fatalf("Turn 2 referencedTaskIDs = %v, want [task-42]", formatCalls[1].taskIDs)
	}
	if len(formatCalls[1].actions) != 1 || formatCalls[1].actions[0].Kind != "approve" || formatCalls[1].actions[0].Actor != "desktop" {
		t.Fatalf("Turn 2 recentActions = %+v", formatCalls[1].actions)
	}

	// Verify model provider call for Turn 2 (index 2) received <ade_status> ephemerally.
	turn2Msgs := provider.calls[2]
	foundADEStatus := false
	for _, m := range turn2Msgs {
		if strings.Contains(m.Content, "<ade_status>") && strings.Contains(m.Content, "task=task-42 state=completed") && strings.Contains(m.Content, "action=desktop:approve:批准执行 go test") {
			foundADEStatus = true
			if !m.Ephemeral {
				t.Fatalf("expected <ade_status> message to be Ephemeral, got %+v", m)
			}
		}
	}
	if !foundADEStatus {
		t.Fatalf("Turn 2 provider messages did not include live <ade_status>: %+v", turn2Msgs)
	}

	// Verify <ade_status> was NEVER persisted to sessionlog.
	rawJournal, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJournal), "<ade_status>") || strings.Contains(string(rawJournal), "task=task-42 state=completed") {
		t.Fatalf("ephemeral <ade_status> leaked into sessionlog: %s", string(rawJournal))
	}
	records, malformed, err := sessionlog.Read(path)
	if err != nil || malformed != 0 {
		t.Fatalf("sessionlog.Read failed: err=%v malformed=%d", err, malformed)
	}
	foundWidgetRecord := false
	foundActionRecord := false
	for _, r := range records {
		if len(r.Widgets) == 1 && r.Widgets[0].TaskID == "task-42" && r.Widgets[0].SessionID == "sess-99" {
			foundWidgetRecord = true
		}
		if r.ADEAction != nil && r.ADEAction.Kind == "approve" && r.ADEAction.TaskID == "task-42" {
			foundActionRecord = true
		}
	}
	if !foundWidgetRecord || !foundActionRecord {
		t.Fatalf("expected persisted widget (%v) and action (%v) records in sessionlog", foundWidgetRecord, foundActionRecord)
	}

	// Turn 3: no new actions after Turn 2 -> recentActions must be empty while referencedTaskIDs persists.
	if err := svc.Send(tabID, "继续", nil, deps); err != nil {
		t.Fatalf("Turn 3 failed: %v", err)
	}
	if len(formatCalls) != 3 {
		t.Fatalf("expected 3 FormatADEStatus calls, got %d", len(formatCalls))
	}
	if !slices.Equal(formatCalls[2].taskIDs, []string{"task-42"}) {
		t.Fatalf("Turn 3 referencedTaskIDs = %v, want [task-42]", formatCalls[2].taskIDs)
	}
	if len(formatCalls[2].actions) != 0 {
		t.Fatalf("Turn 3 recentActions = %+v, want empty", formatCalls[2].actions)
	}
}
