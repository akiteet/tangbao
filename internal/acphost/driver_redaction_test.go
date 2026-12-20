package acphost

import (
	"encoding/json"
	"strings"
	"testing"

	"tangbao/internal/events"
)

func TestStreamingSlidingWindowRedaction(t *testing.T) {
	const secret = "sk-super-secret-1234"
	var emitted []events.Event
	svc := &Service{
		Sink: func(ev events.Event) error {
			emitted = append(emitted, ev)
			return nil
		},
	}
	session := &acpSession{
		engineID: "codex",
		session:  "s1",
		secret:   secret,
	}

	// Split the secret across arbitrary 1-to-several byte chunks, including Content JSON.
	stream := "prefix " + secret + " middle " + "sk-sup" + " end"
	chunks := []string{
		"prefix sk-sup",
		"er-sec",
		"ret-1",
		"234 middle sk-",
		"sup",
		" end",
	}
	for _, chunk := range chunks {
		content, _ := json.Marshal(map[string]string{"type": "text", "text": chunk})
		svc.emitSessionFrame(session, events.Runtime(events.TextDelta{
			Text:      chunk,
			MessageID: "m1",
			Content:   content,
		}))
	}

	// Non-delta frame flushes any remaining buffered tail before emitting the non-delta frame.
	svc.emitSessionFrame(session, events.Runtime(events.ToolStarted{
		ToolCallID: "t1",
		ToolName:   "bash",
		Status:     events.ToolStatusRunning,
		Title:      "Run with " + secret,
		Output:     "using " + secret,
	}))

	// Now flush again at turn-end (no-op when already flushed).
	svc.flushSessionStreamRedactors(session)

	var combined strings.Builder
	sawTool := false
	for _, ev := range emitted {
		rawBytes, _ := json.Marshal(ev)
		if strings.Contains(string(rawBytes), secret) {
			t.Fatalf("raw secret leaked in emitted event: %s", string(rawBytes))
		}
		if td, ok := ev.Payload.(events.TextDelta); ok {
			if sawTool {
				t.Fatalf("TextDelta emitted after ToolStarted: %+v", td)
			}
			combined.WriteString(td.Text)
			if len(td.Content) > 0 && strings.Contains(string(td.Content), "sk-super") {
				t.Fatalf("Content leaked partial/full secret: %s", string(td.Content))
			}
		}
		if ts, ok := ev.Payload.(events.ToolStarted); ok {
			sawTool = true
			if strings.Contains(ts.Title, secret) || !strings.Contains(ts.Title, "[redacted]") {
				t.Fatalf("ToolStarted.Title not redacted: %q", ts.Title)
			}
		}
	}

	want := "prefix [redacted] middle sk-sup end"
	if got := combined.String(); got != want {
		t.Fatalf("reconstructed streamed text = %q, want %q (from %q)", got, want, stream)
	}
	if !sawTool {
		t.Fatal("expected ToolStarted event after flushed TextDelta")
	}

	// Also verify end-of-turn flush releases a held prefix when no non-delta arrives.
	emitted = nil
	svc.emitSessionFrame(session, events.Runtime(events.ReasoningDelta{Text: "thinking sk-sup", MessageID: "r1"}))
	if len(emitted) != 1 || emitted[0].Payload.(events.ReasoningDelta).Text != "thinking " {
		t.Fatalf("expected prefix held in sliding window, got %+v", emitted)
	}
	svc.flushSessionStreamRedactors(session)
	if len(emitted) != 2 || emitted[1].Payload.(events.ReasoningDelta).Text != "sk-sup" {
		t.Fatalf("expected turn-end flush to emit held tail, got %+v", emitted)
	}
}

func TestRedactEngineFrameAllSensitiveFields(t *testing.T) {
	const secret = "tok-very-secret-999"

	started := redactEngineFrame(events.Runtime(events.ToolStarted{
		ToolCallID: "c1",
		ToolName:   "exec",
		Title:      "cmd " + secret,
		Status:     events.ToolStatusRunning,
		Arguments:  json.RawMessage(`{"cmd":"echo ` + secret + `"}`),
		Output:     "out " + secret,
		Details: events.ToolDetails{
			Title:     "detail " + secret,
			Path:      "/tmp/" + secret,
			Unified:   "+ " + secret,
			Arguments: json.RawMessage(`{"arg":"` + secret + `"}`),
			Fields: map[string]json.RawMessage{
				"rawInput": json.RawMessage(`{"token":"` + secret + `"}`),
			},
		},
	}), secret).Payload.(events.ToolStarted)

	for _, field := range []string{
		started.Title,
		string(started.Arguments),
		started.Output,
		started.Details.Title,
		started.Details.Path,
		started.Details.Unified,
		string(started.Details.Arguments),
		string(started.Details.Fields["rawInput"]),
	} {
		if strings.Contains(field, secret) || !strings.Contains(field, "[redacted]") {
			t.Fatalf("ToolStarted field not redacted: %q", field)
		}
	}

	toolOut := redactEngineFrame(events.Runtime(events.ToolOutput{
		ToolCallID: "c1",
		ToolName:   "exec-" + secret,
		Chunk:      "chunk " + secret,
	}), secret).Payload.(events.ToolOutput)
	if strings.Contains(toolOut.Chunk, secret) || strings.Contains(toolOut.ToolName, secret) {
		t.Fatalf("ToolOutput not redacted: %+v", toolOut)
	}

	finished := redactEngineFrame(events.Runtime(events.ToolFinished{
		ToolCallID: "c1",
		ToolName:   "exec",
		Status:     events.ToolStatusError,
		Output:     "out " + secret,
		Error:      "err " + secret,
		Diff: &events.ToolDiff{
			Path:    "/path/" + secret,
			Unified: "+ " + secret,
			Before:  "old " + secret,
			After:   "new " + secret,
		},
		Details: events.ToolDetails{
			Title:     "fin " + secret,
			Path:      "/path/" + secret,
			Unified:   "+ " + secret,
			Arguments: json.RawMessage(`{"k":"` + secret + `"}`),
			Fields: map[string]json.RawMessage{
				"rawOutput": json.RawMessage(`"` + secret + `"`),
			},
		},
	}), secret).Payload.(events.ToolFinished)
	for _, field := range []string{
		finished.Output,
		finished.Error,
		finished.Diff.Path,
		finished.Diff.Unified,
		finished.Diff.Before,
		finished.Diff.After,
		finished.Details.Title,
		finished.Details.Path,
		finished.Details.Unified,
		string(finished.Details.Arguments),
		string(finished.Details.Fields["rawOutput"]),
	} {
		if strings.Contains(field, secret) || !strings.Contains(field, "[redacted]") {
			t.Fatalf("ToolFinished field not redacted: %q", field)
		}
	}

	approval := redactEngineFrame(events.Runtime(events.ApprovalRequested{
		ApprovalID: "a1",
		ToolCallID: "c1",
		ToolName:   "tool-" + secret,
		Title:      "Approve " + secret,
		Payload:    "payload " + secret,
		Path:       "/dir/" + secret,
		Arguments:  json.RawMessage(`{"secret":"` + secret + `"}`),
		ToolInput:  json.RawMessage(`{"input":"` + secret + `"}`),
		Options:    []events.ApprovalOption{{ID: "allow", Label: "Allow " + secret, Kind: events.ApprovalAllowOnce}},
	}), secret).Payload.(events.ApprovalRequested)
	for _, field := range []string{
		approval.ToolName,
		approval.Title,
		approval.Payload,
		approval.Path,
		string(approval.Arguments),
		string(approval.ToolInput),
		approval.Options[0].Label,
	} {
		if strings.Contains(field, secret) || !strings.Contains(field, "[redacted]") {
			t.Fatalf("ApprovalRequested field not redacted: %q", field)
		}
	}
}
