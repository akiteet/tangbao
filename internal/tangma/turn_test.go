package tangma

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/tools"
)

func TestTurnToolStatusRunningAndDynamicContextClearedAcrossToolLoopAndExit(t *testing.T) {
	reg := &agent.Registry{}
	if err := reg.Register(scriptedTool{
		name: "web_search",
		run: func(_ context.Context, _ json.RawMessage) (string, error) {
			return `{"hits":["go 1.24"]}`, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var roundSnapshots [][]agent.Message
	prov := &scriptedProvider{
		rounds: []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error){
			// Round 1: initial user turn -> calls web_search
			func(_ context.Context, msgs []agent.Message, _ []agent.Spec, _ func(agent.Frame) error) ([]agent.ToolCall, error) {
				mu.Lock()
				roundSnapshots = append(roundSnapshots, append([]agent.Message(nil), msgs...))
				mu.Unlock()
				return []agent.ToolCall{{ID: "call-ws-1", Name: "web_search", Input: json.RawMessage(`{"q":"go"}`)}}, nil
			},
			// Round 2: tool_result continuation -> final answer
			func(_ context.Context, msgs []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				mu.Lock()
				roundSnapshots = append(roundSnapshots, append([]agent.Message(nil), msgs...))
				mu.Unlock()
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "found go 1.24"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
		},
	}

	var emitted []events.Event
	svc := NewService(Deps{
		StateDir: t.TempDir(),
		FormatADEStatus: func(_ context.Context, _ string, _ []string, _ []events.ADEActionRecord) string {
			return "task=aaa-study state=running"
		},
		Emit: func(_ string, ev events.Event) {
			emitted = append(emitted, ev)
		},
	})
	a := &agent.Session{Provider: prov, Tools: reg}
	tabID := "tab-tool-status-and-l4"
	if err := svc.Register(tabID, StartedSession{Agent: a}); err != nil {
		t.Fatal(err)
	}

	if err := svc.Send(tabID, "查一下 Go 版本", nil, svc.Deps); err != nil {
		t.Fatalf("Send: %v", err)
	}

	// 1. FrameToolCall start must emit ToolStatusRunning (never ToolStatusPending).
	var sawRunning, sawFinished bool
	for _, ev := range emitted {
		switch p := ev.Payload.(type) {
		case events.ToolStarted:
			if p.ToolCallID == "call-ws-1" {
				if p.Status != events.ToolStatusRunning {
					t.Fatalf("ToolStarted status = %q, want %q", p.Status, events.ToolStatusRunning)
				}
				sawRunning = true
			}
		case events.ToolFinished:
			if p.ToolCallID == "call-ws-1" && p.Status == events.ToolStatusSuccess {
				sawFinished = true
			}
		}
	}
	if !sawRunning || !sawFinished {
		t.Fatalf("expected ToolStarted(running) and ToolFinished(success), sawRunning=%v sawFinished=%v events=%+v", sawRunning, sawFinished, emitted)
	}

	// 2. Round 1 receives ephemeral <ade_status>; Round 2 (after tool_result) must NOT append <ade_status>.
	if len(roundSnapshots) != 2 {
		t.Fatalf("rounds = %d, want 2", len(roundSnapshots))
	}
	hasADE := func(msgs []agent.Message) bool {
		for _, m := range msgs {
			if strings.Contains(m.Content, "<ade_status>") {
				return true
			}
		}
		return false
	}
	if !hasADE(roundSnapshots[0]) {
		t.Fatalf("Round 1 must receive <ade_status>, got %+v", roundSnapshots[0])
	}
	if hasADE(roundSnapshots[1]) {
		t.Fatalf("Round 2 after tool_result must not append unrelated <ade_status>, got %+v", roundSnapshots[1])
	}
	if last := roundSnapshots[1][len(roundSnapshots[1])-1]; last.Role != "tool" || last.ToolCallID != "call-ws-1" {
		t.Fatalf("Round 2 should end cleanly on tool_result, got %+v", last)
	}

	// 3. DynamicContext must be cleared on turn exit.
	if a.DynamicContext != "" {
		t.Fatalf("DynamicContext leaked after turn exit: %q", a.DynamicContext)
	}
}

func TestTurnDynamicContextClearedOnErrorExitAndApprovalEvents(t *testing.T) {
	reg := &agent.Registry{}
	if err := reg.Register(scriptedTool{
		name: "bash",
		run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			if st := tools.ToolState(ctx); st != nil && st.EmitPermission != nil {
				st.EmitPermission("appr-1", tools.ToolApprovalPayload{Tool: "bash", Command: "rm -rf /tmp/x"})
			}
			return "ok", nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	prov := &scriptedProvider{
		rounds: []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error){
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, _ func(agent.Frame) error) ([]agent.ToolCall, error) {
				return []agent.ToolCall{{ID: "call-bash-1", Name: "bash", Input: json.RawMessage(`{"command":"echo hi"}`)}}, nil
			},
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, _ func(agent.Frame) error) ([]agent.ToolCall, error) {
				return nil, errors.New("upstream error")
			},
		},
	}

	var emitted []events.Event
	svc := NewService(Deps{
		StateDir: t.TempDir(),
		FormatADEStatus: func(_ context.Context, _ string, _ []string, _ []events.ADEActionRecord) string {
			return "task=t1 state=running"
		},
		Emit: func(_ string, ev events.Event) {
			emitted = append(emitted, ev)
		},
	})
	a := &agent.Session{Provider: prov, Tools: reg}
	tabID := "tab-approval-and-err"
	if err := svc.Register(tabID, StartedSession{Agent: a}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Send(tabID, "run bash", nil, svc.Deps); err == nil {
		t.Fatal("expected error from Round 2")
	}
	if a.DynamicContext != "" {
		t.Fatalf("DynamicContext must be cleared even when turn exits with error: %q", a.DynamicContext)
	}

	var toolStartStatus events.ToolStatus
	var sawApproval bool
	for _, ev := range emitted {
		switch p := ev.Payload.(type) {
		case events.ToolStarted:
			if p.ToolCallID == "call-bash-1" {
				toolStartStatus = p.Status
			}
		case events.ApprovalRequested:
			if p.ApprovalID == "appr-1" && p.ToolCallID == "call-bash-1" {
				sawApproval = true
			}
		}
	}
	if toolStartStatus != events.ToolStatusRunning {
		t.Fatalf("ToolStarted status = %q, want %q", toolStartStatus, events.ToolStatusRunning)
	}
	if !sawApproval {
		t.Fatal("expected ApprovalRequested event to carry approval state separately from ToolStarted")
	}
}

func TestSessionRestoreEmitsRunningForToolCalls(t *testing.T) {
	restore := SessionRestore{
		Messages: []agent.Message{
			{Role: "user", Content: "check"},
			{Role: "assistant", ToolCalls: []agent.ToolCall{{ID: "c1", Name: "web_search", Input: json.RawMessage(`{}`)}}},
			{Role: "tool", ToolCallID: "c1", ToolName: "web_search", Content: "ok"},
		},
	}
	task := restore.TaskRestore()
	var started *events.ToolStarted
	task.History(func(p events.Payload) bool {
		if ts, ok := p.(events.ToolStarted); ok {
			cp := ts
			started = &cp
		}
		return true
	})
	if started == nil || started.Status != events.ToolStatusRunning {
		t.Fatalf("restored ToolStarted = %+v, want status=%q", started, events.ToolStatusRunning)
	}
}
