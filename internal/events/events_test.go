package events

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"
)

func validEnvelope() Envelope {
	return Envelope{
		SessionID:    "sess-001",
		SessionKind:  SessionKindMain,
		RunID:        "run-001",
		Lane:         LaneDeep,
		ReplyToMsgID: "msg-000",
		CompanionID:      "companion-tangbao",
		Mentions:     []string{"companion-helper"},
		Seq:          1,
	}
}

func assertDiscriminatedType(t *testing.T, wantType EventType, p Payload) {
	t.Helper()
	switch v := p.(type) {
	case RunStarted:
		if wantType != EventRunStarted {
			t.Fatalf("got RunStarted for %s", wantType)
		}
	case TextDelta:
		if wantType != EventTextDelta {
			t.Fatalf("got TextDelta for %s", wantType)
		}
	case ReasoningDelta:
		if wantType != EventReasoningDelta {
			t.Fatalf("got ReasoningDelta for %s", wantType)
		}
	case ToolStarted:
		if wantType != EventToolStarted {
			t.Fatalf("got ToolStarted for %s", wantType)
		}
	case ToolOutput:
		if wantType != EventToolOutput {
			t.Fatalf("got ToolOutput for %s", wantType)
		}
	case ToolFinished:
		if wantType != EventToolFinished {
			t.Fatalf("got ToolFinished for %s", wantType)
		}
	case ApprovalRequested:
		if wantType != EventApprovalRequested {
			t.Fatalf("got ApprovalRequested for %s", wantType)
		}
	case ApprovalResolved:
		if wantType != EventApprovalResolved {
			t.Fatalf("got ApprovalResolved for %s", wantType)
		}
	case RunSteered:
		if wantType != EventRunSteered {
			t.Fatalf("got RunSteered for %s", wantType)
		}
	case MemoryChanged:
		if wantType != EventMemoryChanged {
			t.Fatalf("got MemoryChanged for %s", wantType)
		}
	case UsageUpdated:
		if wantType != EventUsageUpdated {
			t.Fatalf("got UsageUpdated for %s", wantType)
		}
	case ContextEstimated:
		if wantType != EventContextEstimated {
			t.Fatalf("got ContextEstimated for %s", wantType)
		}
	case RunFinished:
		if wantType != EventRunFinished {
			t.Fatalf("got RunFinished for %s", wantType)
		}
	case CodeWorkspaceChanged:
		if wantType != EventCodeWorkspaceChanged {
			t.Fatalf("got CodeWorkspaceChanged for %s", wantType)
		}
	default:
		t.Fatalf("unexpected payload type %T for %s", v, wantType)
	}
}

func TestAllEventsJSONRoundTripAndEnvelopeKeys(t *testing.T) {
	cases := []struct {
		name     string
		env      Envelope
		payload  Payload
		wantType EventType
	}{
		{
			name:     "run_started",
			env:      validEnvelope(),
			wantType: EventRunStarted,
			payload: RunStarted{
				EngineID:   "tangma",
				ProviderID: "prov-1",
				Model:      "model-x",
				Mode:       "agent",
			},
		},
		{
			name:     "text_delta",
			env:      validEnvelope(),
			wantType: EventTextDelta,
			payload:  TextDelta{Text: "hello world", MessageID: "m1"},
		},
		{
			name:     "reasoning_delta",
			env:      validEnvelope(),
			wantType: EventReasoningDelta,
			payload:  ReasoningDelta{Text: "thinking...", MessageID: "m2"},
		},
		{
			name:     "tool_started",
			env:      validEnvelope(),
			wantType: EventToolStarted,
			payload: ToolStarted{
				ToolCallID: "call-1",
				ToolName:   "edit_file",
				Title:      "Edit README",
				Kind:       "edit",
				Status:     ToolStatusRunning,
				Arguments:  json.RawMessage(`{"path":"README.md"}`),
			},
		},
		{
			name:     "tool_output",
			env:      validEnvelope(),
			wantType: EventToolOutput,
			payload: ToolOutput{
				ToolCallID: "call-1",
				ToolName:   "exec",
				Stream:     ToolOutputStdout,
				Chunk:      "line 1\n",
			},
		},
		{
			name:     "tool_finished_success_with_diff",
			env:      validEnvelope(),
			wantType: EventToolFinished,
			payload: ToolFinished{
				ToolCallID: "call-1",
				ToolName:   "edit_file",
				Status:     ToolStatusSuccess,
				Output:     "updated",
				Diff: &ToolDiff{
					Path:    "README.md",
					Unified: "--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-old\n+new\n",
					Before:  "old\n",
					After:   "new\n",
				},
			},
		},
		{
			name:     "tool_finished_error",
			env:      validEnvelope(),
			wantType: EventToolFinished,
			payload: ToolFinished{
				ToolCallID: "call-2",
				ToolName:   "exec",
				Status:     ToolStatusError,
				ErrorCode:  ErrorCodePermissionDenied,
				Error:      "denied by policy",
			},
		},
		{
			name:     "approval_requested",
			env:      validEnvelope(),
			wantType: EventApprovalRequested,
			payload: ApprovalRequested{
				ApprovalID: "apr-1",
				ToolCallID: "call-2",
				ToolName:   "exec",
				Title:      "Run shell command",
				Payload:    "rm -rf build",
				Options: []ApprovalOption{
					{ID: "opt-allow", Label: "Allow once", Kind: ApprovalAllowOnce},
					{ID: "opt-deny", Label: "Deny", Kind: ApprovalRejectOnce},
				},
			},
		},
		{
			name:     "approval_resolved",
			env:      validEnvelope(),
			wantType: EventApprovalResolved,
			payload: ApprovalResolved{
				ApprovalID: "apr-1",
				ToolCallID: "call-2",
				Status:     ApprovalApproved,
				Decision:   ApprovalAllowOnce,
				Reason:     "user approved",
			},
		},
		{
			name:     "run_steered_inject",
			env:      validEnvelope(),
			wantType: EventRunSteered,
			payload: RunSteered{
				Mode:      SteerInject,
				Text:      "focus on tests",
				MessageID: "msg-steer-1",
				Source:    "user",
			},
		},
		{
			name:     "run_steered_pivot",
			env:      validEnvelope(),
			wantType: EventRunSteered,
			payload: RunSteered{
				Mode: SteerPivot,
				Text: "switch to branch B",
			},
		},
		{
			name:     "run_steered_followup",
			env:      validEnvelope(),
			wantType: EventRunSteered,
			payload: RunSteered{
				Mode: SteerFollowup,
				Text: "summarize changes next",
			},
		},
		{
			name:     "memory_changed",
			env:      validEnvelope(),
			wantType: EventMemoryChanged,
			payload: MemoryChanged{
				Scope:   MemoryScopeCompanion,
				Key:     "preferences/style",
				Op:      MemoryOpUpdated,
				Summary: "prefer concise answers",
			},
		},
		{
			name:     "usage_updated",
			env:      validEnvelope(),
			wantType: EventUsageUpdated,
			payload: UsageUpdated{
				InputTokens:      1200,
				OutputTokens:     350,
				CacheReadTokens:  800,
				CacheWriteTokens: 0,
				Cost: &UsageCost{
					Amount:   0.0125,
					Currency: "USD",
				},
			},
		},
		{
			name:     "usage_updated_unknown_sentinel",
			env:      validEnvelope(),
			wantType: EventUsageUpdated,
			payload: UsageUpdated{
				InputTokens:      -1,
				OutputTokens:     -1,
				CacheReadTokens:  -1,
				CacheWriteTokens: -1,
			},
		},
		{
			name:     "context_estimated",
			env:      validEnvelope(),
			wantType: EventContextEstimated,
			payload: ContextEstimated{
				Tokens:        4200,
				MessageTokens: 3000,
				ToolTokens:    1200,
				Window:        128000,
				Messages:      14,
			},
		},
		{
			name:     "run_finished_completed",
			env:      validEnvelope(),
			wantType: EventRunFinished,
			payload: RunFinished{
				Status:        RunStatusCompleted,
				StopReason:    StopReasonStop,
				RawStopReason: "end_turn",
			},
		},
		{
			name:     "run_finished_failed",
			env:      validEnvelope(),
			wantType: EventRunFinished,
			payload: RunFinished{
				Status:     RunStatusFailed,
				StopReason: StopReasonError,
				ErrorCode:  ErrorCodeProviderError,
				Error:      "upstream 502",
			},
		},
		{
			name:     "code_workspace_changed",
			env:      validEnvelope(),
			wantType: EventCodeWorkspaceChanged,
			payload: CodeWorkspaceChanged{
				ProjectID: "proj-1",
				TaskID:    "task-1",
				SessionID: "sess-1",
			},
		},
	}

	requiredWireKeys := []string{
		"type",
		"sessionId",
		"sessionKind",
		"runId",
		"lane",
		"replyToMsgId",
		"companionId",
		"mentions",
		"seq",
		"payload",
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := New(tc.env, tc.payload)
			if err != nil {
				t.Fatalf("New() failed: %v", err)
			}
			if ev.Type != tc.wantType {
				t.Fatalf("Type = %q, want %q", ev.Type, tc.wantType)
			}

			raw, err := json.Marshal(ev)
			if err != nil {
				t.Fatalf("json.Marshal() failed: %v", err)
			}

			var wireKeys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wireKeys); err != nil {
				t.Fatalf("unmarshal keys failed: %v", err)
			}
			for _, key := range requiredWireKeys {
				if _, ok := wireKeys[key]; !ok {
					t.Fatalf("missing required wire key %q in %s", key, string(raw))
				}
			}

			var decoded Event
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("json.Unmarshal() failed: %v", err)
			}
			if !reflect.DeepEqual(decoded, ev) {
				t.Fatalf("round-trip mismatch:\n got: %#v\nwant: %#v", decoded, ev)
			}
			assertDiscriminatedType(t, tc.wantType, decoded.Payload)
		})
	}
}

func TestEnvelopeRequiredFieldsAndNormalization(t *testing.T) {
	// Empty ReplyToMsgID and nil Mentions are allowed and normalized cleanly.
	env := validEnvelope()
	env.ReplyToMsgID = ""
	env.Mentions = nil
	ev, err := New(env, TextDelta{Text: " "})
	if err != nil {
		t.Fatalf("expected valid event with empty replyToMsgId and nil mentions: %v", err)
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"mentions":[]`)) {
		t.Fatalf("expected mentions to serialize as [], got %s", string(raw))
	}
	if !bytes.Contains(raw, []byte(`"replyToMsgId":""`)) {
		t.Fatalf("expected replyToMsgId key to always serialize, got %s", string(raw))
	}

	var decoded Event
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}
	if !reflect.DeepEqual(decoded, ev) {
		t.Fatalf("round-trip mismatch:\n got: %#v\nwant: %#v", decoded, ev)
	}

	badCases := []struct {
		name   string
		mutate func(*Envelope)
	}{
		{"missing_session_id", func(e *Envelope) { e.SessionID = "" }},
		{"blank_session_id", func(e *Envelope) { e.SessionID = "   " }},
		{"invalid_session_kind", func(e *Envelope) { e.SessionKind = SessionKind("group") }},
		{"missing_run_id", func(e *Envelope) { e.RunID = "" }},
		{"invalid_lane", func(e *Envelope) { e.Lane = Lane("fast") }},
		{"missing_companion_id", func(e *Envelope) { e.CompanionID = "" }},
		{"blank_mention_entry", func(e *Envelope) { e.Mentions = []string{"b1", "  "} }},
		{"zero_seq", func(e *Envelope) { e.Seq = 0 }},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			bad := validEnvelope()
			tc.mutate(&bad)
			if _, err := New(bad, TextDelta{Text: "hi"}); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestAllPayloadsRequiredFieldsAndValidationErrors(t *testing.T) {
	env := validEnvelope()

	badPayloads := []struct {
		name    string
		payload Payload
	}{
		{"run_started_missing_engine", RunStarted{}},
		{"text_delta_empty", TextDelta{Text: ""}},
		{"reasoning_delta_empty", ReasoningDelta{Text: ""}},
		{"tool_started_missing_call_id", ToolStarted{ToolName: "read", Status: ToolStatusRunning}},
		{"tool_started_missing_name", ToolStarted{ToolCallID: "c1", Status: ToolStatusRunning}},
		{"tool_started_terminal_status", ToolStarted{ToolCallID: "c1", ToolName: "read", Status: ToolStatusSuccess}},
		{"tool_started_invalid_status", ToolStarted{ToolCallID: "c1", ToolName: "read", Status: ToolStatus("bad")}},
		{"tool_started_invalid_json_args", ToolStarted{ToolCallID: "c1", ToolName: "read", Status: ToolStatusPending, Arguments: json.RawMessage(`{bad`)}},
		{"tool_output_missing_call_id", ToolOutput{Chunk: "out"}},
		{"tool_output_empty_chunk", ToolOutput{ToolCallID: "c1", Chunk: ""}},
		{"tool_output_invalid_stream", ToolOutput{ToolCallID: "c1", Stream: ToolOutputStream("tty"), Chunk: "x"}},
		{"tool_finished_missing_call_id", ToolFinished{ToolName: "read", Status: ToolStatusSuccess}},
		{"tool_finished_missing_name", ToolFinished{ToolCallID: "c1", Status: ToolStatusSuccess}},
		{"tool_finished_non_terminal", ToolFinished{ToolCallID: "c1", ToolName: "read", Status: ToolStatusRunning}},
		{"tool_finished_error_without_code", ToolFinished{ToolCallID: "c1", ToolName: "read", Status: ToolStatusError}},
		{"tool_finished_error_invalid_code", ToolFinished{ToolCallID: "c1", ToolName: "read", Status: ToolStatusError, ErrorCode: ErrorCode("nope")}},
		{"tool_finished_success_with_error_code", ToolFinished{ToolCallID: "c1", ToolName: "read", Status: ToolStatusSuccess, ErrorCode: ErrorCodeToolFailed}},
		{"tool_finished_diff_missing_path", ToolFinished{ToolCallID: "c1", ToolName: "edit", Status: ToolStatusSuccess, Diff: &ToolDiff{Unified: "@@"}}},
		{"tool_finished_diff_empty_content", ToolFinished{ToolCallID: "c1", ToolName: "edit", Status: ToolStatusSuccess, Diff: &ToolDiff{Path: "a.go"}}},
		{"approval_requested_missing_id", ApprovalRequested{ToolName: "exec"}},
		{"approval_requested_missing_tool", ApprovalRequested{ApprovalID: "a1"}},
		{"approval_requested_bad_option_id", ApprovalRequested{ApprovalID: "a1", ToolName: "exec", Options: []ApprovalOption{{Label: "Allow", Kind: ApprovalAllowOnce}}}},
		{"approval_requested_bad_option_label", ApprovalRequested{ApprovalID: "a1", ToolName: "exec", Options: []ApprovalOption{{ID: "o1", Kind: ApprovalAllowOnce}}}},
		{"approval_requested_bad_option_kind", ApprovalRequested{ApprovalID: "a1", ToolName: "exec", Options: []ApprovalOption{{ID: "o1", Label: "Allow", Kind: ApprovalDecision("maybe")}}}},
		{"approval_resolved_missing_id", ApprovalResolved{Status: ApprovalApproved}},
		{"approval_resolved_invalid_status", ApprovalResolved{ApprovalID: "a1", Status: ApprovalResolution("pending")}},
		{"approval_resolved_invalid_decision", ApprovalResolved{ApprovalID: "a1", Status: ApprovalApproved, Decision: ApprovalDecision("yes")}},
		{"approval_resolved_approved_with_reject", ApprovalResolved{ApprovalID: "a1", Status: ApprovalApproved, Decision: ApprovalRejectOnce}},
		{"approval_resolved_rejected_with_allow", ApprovalResolved{ApprovalID: "a1", Status: ApprovalRejected, Decision: ApprovalAllowAlways}},
		{"approval_resolved_timeout_with_decision", ApprovalResolved{ApprovalID: "a1", Status: ApprovalTimedOut, Decision: ApprovalAllowOnce}},
		{"run_steered_invalid_mode", RunSteered{Mode: SteerMode("pause"), Text: "hi"}},
		{"run_steered_empty_text", RunSteered{Mode: SteerInject, Text: "   "}},
		{"memory_changed_invalid_scope", MemoryChanged{Scope: MemoryScope("disk"), Key: "k", Op: MemoryOpCreated}},
		{"memory_changed_missing_key", MemoryChanged{Scope: MemoryScopeSession, Key: "", Op: MemoryOpCreated}},
		{"memory_changed_invalid_op", MemoryChanged{Scope: MemoryScopeSession, Key: "k", Op: MemoryOp("wiped")}},
		{"usage_updated_below_sentinel", UsageUpdated{InputTokens: -2}},
		{"usage_updated_negative_cost", UsageUpdated{InputTokens: 1, Cost: &UsageCost{Amount: -0.1, Currency: "USD"}}},
		{"usage_updated_missing_currency", UsageUpdated{InputTokens: 1, Cost: &UsageCost{Amount: 0.1, Currency: ""}}},
		{"context_estimated_negative", ContextEstimated{Tokens: -1}},
		{"context_estimated_negative_window", ContextEstimated{Window: -1}},
		{"run_finished_invalid_status", RunFinished{Status: RunStatus("running")}},
		{"run_finished_invalid_stop_reason", RunFinished{Status: RunStatusCompleted, StopReason: StopReason("done")}},
		{"run_finished_failed_missing_error_code", RunFinished{Status: RunStatusFailed}},
		{"run_finished_completed_with_error_code", RunFinished{Status: RunStatusCompleted, ErrorCode: ErrorCodeInternal}},
	}

	for _, tc := range badPayloads {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(env, tc.payload); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestEnumValidationCoverage(t *testing.T) {
	for _, k := range []SessionKind{SessionKindMain, SessionKindSide, SessionKindRoom} {
		if err := k.Validate(); err != nil {
			t.Fatalf("SessionKind %q should be valid: %v", k, err)
		}
	}
	if err := SessionKind("MAIN").Validate(); err == nil {
		t.Fatal("expected uppercase SessionKind to be invalid")
	}

	for _, l := range []Lane{LaneDeep, LaneReflex} {
		if err := l.Validate(); err != nil {
			t.Fatalf("Lane %q should be valid: %v", l, err)
		}
	}
	if err := Lane("").Validate(); err == nil {
		t.Fatal("expected empty Lane to be invalid")
	}

	for _, et := range []EventType{
		EventRunStarted, EventTextDelta, EventReasoningDelta,
		EventToolStarted, EventToolOutput, EventToolFinished,
		EventApprovalRequested, EventApprovalResolved, EventRunSteered,
		EventMemoryChanged, EventUsageUpdated, EventContextEstimated, EventRunFinished,
	} {
		if err := et.Validate(); err != nil {
			t.Fatalf("EventType %q should be valid: %v", et, err)
		}
	}
	if err := EventType("unknown").Validate(); err == nil {
		t.Fatal("expected unknown EventType to be invalid")
	}

	for _, ts := range []ToolStatus{ToolStatusPending, ToolStatusRunning, ToolStatusSuccess, ToolStatusError, ToolStatusCancelled} {
		if err := ts.Validate(); err != nil {
			t.Fatalf("ToolStatus %q should be valid: %v", ts, err)
		}
	}
	if ToolStatusPending.IsTerminal() || ToolStatusRunning.IsTerminal() {
		t.Fatal("pending/running must not be terminal")
	}
	if !ToolStatusSuccess.IsTerminal() || !ToolStatusError.IsTerminal() || !ToolStatusCancelled.IsTerminal() {
		t.Fatal("success/error/cancelled must be terminal")
	}
	if err := ToolStatus("in_progress").Validate(); err == nil {
		t.Fatal("expected unnormalized ACP status to be invalid")
	}

	for _, ec := range []ErrorCode{
		ErrorCodeUnknown, ErrorCodeInvalidArgs, ErrorCodePermissionDenied,
		ErrorCodeApprovalTimeout, ErrorCodeToolFailed, ErrorCodeToolNotFound,
		ErrorCodeProviderError, ErrorCodeRateLimited, ErrorCodeContextExceeded,
		ErrorCodeOutputLimit, ErrorCodeNetworkError, ErrorCodeCancelled, ErrorCodeInternal,
	} {
		if err := ec.Validate(); err != nil {
			t.Fatalf("ErrorCode %q should be valid: %v", ec, err)
		}
	}
	if err := ErrorCode("").Validate(); err == nil {
		t.Fatal("expected empty ErrorCode to be invalid")
	}

	for _, sm := range []SteerMode{SteerInject, SteerPivot, SteerFollowup} {
		if err := sm.Validate(); err != nil {
			t.Fatalf("SteerMode %q should be valid: %v", sm, err)
		}
	}
	for _, ad := range []ApprovalDecision{ApprovalAllowOnce, ApprovalAllowAlways, ApprovalRejectOnce, ApprovalRejectAlways} {
		if err := ad.Validate(); err != nil {
			t.Fatalf("ApprovalDecision %q should be valid: %v", ad, err)
		}
	}
	for _, ar := range []ApprovalResolution{ApprovalApproved, ApprovalRejected, ApprovalTimedOut, ApprovalCancelled} {
		if err := ar.Validate(); err != nil {
			t.Fatalf("ApprovalResolution %q should be valid: %v", ar, err)
		}
	}
	for _, op := range []MemoryOp{MemoryOpCreated, MemoryOpUpdated, MemoryOpDeleted} {
		if err := op.Validate(); err != nil {
			t.Fatalf("MemoryOp %q should be valid: %v", op, err)
		}
	}
	for _, sc := range []MemoryScope{MemoryScopeSession, MemoryScopeCompanion, MemoryScopeWorkspace, MemoryScopeGlobal} {
		if err := sc.Validate(); err != nil {
			t.Fatalf("MemoryScope %q should be valid: %v", sc, err)
		}
	}
	for _, sr := range []StopReason{
		StopReasonStop, StopReasonLength, StopReasonToolUse,
		StopReasonError, StopReasonAborted, StopReasonContentFilter, StopReasonUnknown,
	} {
		if err := sr.Validate(); err != nil {
			t.Fatalf("StopReason %q should be valid: %v", sr, err)
		}
	}
}

func TestWireEdgeCasesAndTypeMismatch(t *testing.T) {
	if _, err := New(validEnvelope(), nil); err == nil {
		t.Fatal("expected error for nil payload")
	}

	mismatched := Event{
		Envelope: validEnvelope(),
		Type:     EventRunStarted,
		Payload:  TextDelta{Text: "hi"},
	}
	if err := mismatched.Validate(); err == nil {
		t.Fatal("expected error for mismatched Type and Payload")
	}
	if _, err := json.Marshal(mismatched); err == nil {
		t.Fatal("expected MarshalJSON to reject mismatched event")
	}

	badWires := []string{
		`{}`,
		`{"type":"unknown","sessionId":"s","sessionKind":"main","runId":"r","lane":"deep","replyToMsgId":"","companionId":"b","mentions":[],"seq":1,"payload":{}}`,
		`{"type":"text_delta","sessionId":"s","sessionKind":"main","runId":"r","lane":"deep","replyToMsgId":"","companionId":"b","mentions":[],"seq":1,"payload":null}`,
		`{"type":"text_delta","sessionId":"s","sessionKind":"main","runId":"r","lane":"deep","replyToMsgId":"","companionId":"b","mentions":[],"seq":1,"payload":"hello"}`,
		`{"type":"text_delta","sessionId":"s","sessionKind":"main","runId":"r","lane":"deep","replyToMsgId":"","companionId":"b","mentions":[],"seq":1,"payload":{}}`,
		`{"type":"text_delta","sessionId":"","sessionKind":"main","runId":"r","lane":"deep","replyToMsgId":"","companionId":"b","mentions":[],"seq":1,"payload":{"text":"hi"}}`,
	}
	for i, raw := range badWires {
		var ev Event
		if err := json.Unmarshal([]byte(raw), &ev); err == nil {
			t.Fatalf("case %d: expected UnmarshalJSON error for %s", i, raw)
		}
	}
}

func TestPackageConstraintsNoAnyAndNoForbiddenImports(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", nil, 0)
	if err != nil {
		t.Fatalf("ParseDir failed: %v", err)
	}

	forbiddenImportSubstrings := []string{"mygo", "main", "engine", "acphost", "tangma"}
	for _, pkg := range pkgs {
		for filename, file := range pkg.Files {
			for _, imp := range file.Imports {
				path := strings.Trim(imp.Path.Value, `"`)
				for _, bad := range forbiddenImportSubstrings {
					if strings.Contains(path, bad) {
						t.Fatalf("%s imports forbidden package %q", filename, path)
					}
				}
			}

			ast.Inspect(file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.Ident:
					if node.Name == "any" {
						t.Fatalf("%s contains forbidden identifier `any` at %s", filename, fset.Position(node.Pos()))
					}
				case *ast.InterfaceType:
					if node.Methods == nil || len(node.Methods.List) == 0 {
						t.Fatalf("%s contains forbidden empty interface{} at %s", filename, fset.Position(node.Pos()))
					}
				}
				return true
			})
		}
	}
}

func TestTaskSnapshotPreservesTaskRoleAndReadOnly(t *testing.T) {
	snap := TaskSnapshot{
		TabID:    "tab-rev",
		TaskID:   "task-42",
		Role:     "reviewer",
		ReadOnly: true,
		StreamID: NextID(),
	}
	snap.Apply(Runtime(RunStarted{EngineID: "codex"}))
	copied := snap.Copy()
	if copied.TaskID != "task-42" || copied.Role != "reviewer" || !copied.ReadOnly {
		t.Fatalf("copied snapshot lost metadata: %+v", copied)
	}
	cp := snap.Checkpoint()
	payload, ok := cp.Payload.(TaskCheckpoint)
	if !ok || payload.Snapshot == nil {
		t.Fatalf("expected TaskCheckpoint, got %#v", cp.Payload)
	}
	if payload.Snapshot.TaskID != "task-42" || payload.Snapshot.Role != "reviewer" || !payload.Snapshot.ReadOnly {
		t.Fatalf("checkpoint snapshot lost metadata: %+v", payload.Snapshot)
	}
}
