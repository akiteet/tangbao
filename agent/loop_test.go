package agent

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"tangbao/agent/dialect"
	"testing"
)

type scriptedProvider struct {
	rounds []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error)
	index  int
}

func (p *scriptedProvider) Complete(ctx context.Context, m []Message, s []Spec, emit func(Frame) error) ([]ToolCall, error) {
	if p.index >= len(p.rounds) {
		return nil, errors.New("unexpected provider call")
	}
	f := p.rounds[p.index]
	p.index++
	return f(ctx, m, s, emit)
}

type fakeTool struct {
	name string
	run  func(context.Context, json.RawMessage) (string, error)
}

func (t fakeTool) Name() string            { return t.name }
func (t fakeTool) Description() string     { return "fake " + t.name }
func (t fakeTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t fakeTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	return t.run(ctx, input)
}
func setupTools(t *testing.T) *Registry {
	t.Helper()
	r := &Registry{}
	for _, tool := range []Tool{fakeTool{"echo", func(_ context.Context, in json.RawMessage) (string, error) { return string(in), nil }}, fakeTool{"upper", func(_ context.Context, in json.RawMessage) (string, error) { return strings.ToUpper(string(in)), nil }}} {
		if err := r.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	return r
}
func capture(frames *[]Frame) func(Frame) error {
	return func(f Frame) error { *frames = append(*frames, f); return nil }
}
func types(frames []Frame) []string {
	var out []string
	for _, f := range frames {
		out = append(out, f.Type)
	}
	return out
}
func TestImagesSurviveAgentRounds(t *testing.T) {
	image := "data:image/png;base64,aGVsbG8="
	p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(_ context.Context, m []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
			if len(m) != 1 || !reflect.DeepEqual(m[0].Images, []string{image}) {
				t.Fatalf("first round images: %#v", m)
			}
			return []ToolCall{{ID: "1", Name: "echo", Input: json.RawMessage(`{}`)}}, nil
		},
		func(_ context.Context, m []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
			if !reflect.DeepEqual(m[0].Images, []string{image}) {
				t.Fatalf("later round images: %#v", m)
			}
			return nil, emit(Frame{Type: FrameDelta, Text: "done"})
		},
	}}
	s := Session{Provider: p, Tools: setupTools(t)}
	images := []string{image}
	if err := s.RunWithImages(context.Background(), "", images, func(Frame) error { return nil }); err != nil {
		t.Fatal(err)
	}
	images[0] = "changed"
	if s.Messages[0].Images[0] != image {
		t.Fatal("image history aliases caller")
	}
}

func TestTextOnly(t *testing.T) {
	p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){func(_ context.Context, m []Message, s []Spec, emit func(Frame) error) ([]ToolCall, error) {
		if len(m) != 1 || m[0].Content != "hello" || len(s) != 2 {
			t.Fatalf("unexpected request: %#v %#v", m, s)
		}
		for _, f := range []Frame{{Type: FrameReasoning, Text: "think"}, {Type: FrameDelta, Text: "answer"}, {Type: FrameUsage, Usage: &Usage{OutputTokens: 3}}} {
			if err := emit(f); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}}}
	var frames []Frame
	session := Session{Provider: p, Tools: setupTools(t)}
	if err := session.Run(context.Background(), "hello", capture(&frames)); err != nil {
		t.Fatal(err)
	}
	if want := []string{FrameStart, FrameReasoning, FrameDelta, FrameUsage, FrameDone}; !reflect.DeepEqual(types(frames), want) {
		t.Fatalf("frames %v", types(frames))
	}
	if session.Messages[1].Content != "answer" || frames[3].Usage.OutputTokens != 3 {
		t.Fatal("text or usage lost")
	}
}
func TestToolRoundTrip(t *testing.T) {
	p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
		if err := emit(Frame{Type: FrameDelta, Text: "working"}); err != nil {
			return nil, err
		}
		return []ToolCall{{ID: "1", Name: "echo", Input: json.RawMessage(`{"x":1}`)}, {ID: "2", Name: "upper", Input: json.RawMessage(`{"x":"a"}`)}}, nil
	}, func(_ context.Context, m []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
		if len(m) != 4 || m[1].Content != "working" || len(m[1].ToolCalls) != 2 || m[2].ToolCallID != "1" || m[2].Content != `{"x":1}` || m[3].Content != `{"X":"A"}` {
			t.Fatalf("bad history: %#v", m)
		}
		return nil, emit(Frame{Type: FrameDelta, Text: "finished"})
	}}}
	var frames []Frame
	session := Session{Provider: p, Tools: setupTools(t)}
	if err := session.Run(context.Background(), "run", capture(&frames)); err != nil {
		t.Fatal(err)
	}
	if want := []string{FrameStart, FrameDelta, FrameToolCall, FrameToolCall, FrameToolCall, FrameToolCall, FrameDelta, FrameDone}; !reflect.DeepEqual(types(frames), want) {
		t.Fatalf("frames %v", types(frames))
	}
	if frames[2].ToolInput != `{"x":1}` || frames[3].Output != `{"x":1}` {
		t.Fatalf("frames %#v", frames)
	}
}
func TestCancelMidStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){func(ctx context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
		if err := emit(Frame{Type: FrameDelta, Text: "partial"}); err != nil {
			return nil, err
		}
		cancel()
		return nil, ctx.Err()
	}}}
	var frames []Frame
	session := Session{Provider: p, Tools: setupTools(t)}
	err := session.Run(ctx, "run", capture(&frames))
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if want := []string{FrameStart, FrameDelta, FrameError}; !reflect.DeepEqual(types(frames), want) {
		t.Fatal(types(frames))
	}
	if session.Messages[1].Content != "partial" {
		t.Fatal("partial text lost")
	}
}
func TestIterationCap(t *testing.T) {
	for _, tc := range []struct {
		name       string
		summaryErr error
		limit      int
		toolRounds int
	}{
		{name: "summary succeeds", limit: 2, toolRounds: 2},
		{name: "summary fails", summaryErr: ErrIterationLimit, limit: 2, toolRounds: 2},
		{name: "zero uses safety ceiling", toolRounds: DefaultMaxToolIterations},
		{name: "negative uses safety ceiling", limit: -1, toolRounds: DefaultMaxToolIterations},
		{name: "positive overrides safety ceiling", limit: DefaultMaxToolIterations + 1, toolRounds: DefaultMaxToolIterations + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			round := func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return []ToolCall{{ID: "x", Name: "echo", Input: json.RawMessage(`{}`)}}, nil
			}
			summary := func(_ context.Context, _ []Message, tools []Spec, emit func(Frame) error) ([]ToolCall, error) {
				if len(tools) != 0 {
					t.Fatal("summary request still permits tool calls")
				}
				if tc.summaryErr != nil {
					return nil, tc.summaryErr
				}
				return nil, emit(Frame{Type: FrameDelta, Text: "completed tool rounds"})
			}
			rounds := make([]func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error), tc.toolRounds+2)
			for i := range rounds[:len(rounds)-1] {
				rounds[i] = round
			}
			rounds[len(rounds)-1] = summary
			p := &scriptedProvider{rounds: rounds}
			var frames []Frame
			session := Session{Provider: p, Tools: setupTools(t), MaxToolIterations: tc.limit}
			if err := session.Run(context.Background(), "run", capture(&frames)); !errors.Is(err, tc.summaryErr) {
				t.Fatalf("Run error = %v, want %v", err, tc.summaryErr)
			}
			toolResults := 0
			for _, message := range session.Messages {
				if message.Role == "tool" {
					toolResults++
				}
			}
			if p.index != tc.toolRounds+2 || toolResults != tc.toolRounds {
				t.Fatalf("provider calls=%d tool results=%d", p.index, toolResults)
			}
			if tc.summaryErr != nil {
				if frames[len(frames)-1].Type != FrameError {
					t.Fatalf("frames=%v", types(frames))
				}
				for _, f := range frames {
					if f.Type == FrameDone {
						t.Fatal("done on error")
					}
				}
			} else if frames[len(frames)-1].Type != FrameDone {
				t.Fatalf("frames=%v", types(frames))
			}
		})
	}
}
func TestErrorNeverDone(t *testing.T) {
	cases := []struct {
		name      string
		p         *scriptedProvider
		emitError bool
	}{{"provider", &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error) {
		return nil, errors.New("provider failed")
	}}}, false}, {"consumer", &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
		return nil, emit(Frame{Type: FrameDelta, Text: "x"})
	}}}, true}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var frames []Frame
			session := Session{Provider: tc.p, Tools: setupTools(t)}
			err := session.Run(context.Background(), "run", func(f Frame) error {
				frames = append(frames, f)
				if tc.emitError && f.Type == FrameDelta {
					return errors.New("consumer failed")
				}
				return nil
			})
			if err == nil {
				t.Fatal("expected error")
			}
			for _, f := range frames {
				if f.Type == FrameDone {
					t.Fatal("done on failure")
				}
			}
			if !tc.emitError && frames[len(frames)-1].Type != FrameError {
				t.Fatal(types(frames))
			}
		})
	}
}
func TestInterruptedToolBatchRecovery(t *testing.T) {
	for _, mode := range []string{"cancel", "error", "panic", "emit-start", "emit-result", "persistence"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tools := setupTools(t)
			if err := tools.Register(fakeTool{"fail", func(context.Context, json.RawMessage) (string, error) {
				switch mode {
				case "cancel":
					cancel()
					return "", ctx.Err()
				case "panic":
					panic("broken")
				default:
					return "", errors.New("broken")
				}
			}}); err != nil {
				t.Fatal(err)
			}
			calls := []ToolCall{{ID: "1", Name: "echo", Input: json.RawMessage(`{}`)}, {ID: "2", Name: "fail", Input: json.RawMessage(`{}`)}, {ID: "3", Name: "upper", Input: json.RawMessage(`{}`)}}
			p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
				func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error) { return calls, nil },
				func(_ context.Context, history []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
					counts := map[string]int{}
					for _, m := range history {
						if m.Role == "tool" {
							counts[m.ToolCallID]++
						}
					}
					for _, call := range calls {
						if counts[call.ID] != 1 {
							t.Fatalf("invalid resumed history: %#v", history)
						}
					}
					return nil, nil
				},
			}}
			var journal []Message
			s := Session{Provider: p, Tools: tools, Append: func(m Message) error {
				if mode == "persistence" && m.Role == "tool" && m.ToolCallID == "2" {
					return errors.New("disk failed")
				}
				journal = append(journal, m)
				return nil
			}}
			var frames []Frame
			rejected := false
			err := s.Run(ctx, "run", func(f Frame) error {
				if rejected {
					t.Fatal("emitter called after rejection")
				}
				frames = append(frames, f)
				if f.Type == FrameToolCall && f.ToolCallID == "1" && ((mode == "emit-start" && f.ToolInput != "") || (mode == "emit-result" && f.ToolInput == "")) {
					rejected = true
					return errors.New("emit failed")
				}
				return nil
			})
			if err == nil {
				t.Fatal("expected turn failure")
			}
			if mode == "persistence" {
				if !strings.Contains(err.Error(), "disk failed") {
					t.Fatalf("lost persistence error: %v", err)
				}
				if err := s.Run(context.Background(), "retry", capture(&frames)); err == nil || p.index != 1 {
					t.Fatalf("provider called with incomplete history: %v", err)
				}
				return
			}
			counts := map[string]int{}
			for _, m := range journal {
				if m.Role == "tool" {
					counts[m.ToolCallID]++
					if m.ToolCallID != "1" && !strings.HasPrefix(m.Content, "Tool interrupted:") {
						t.Fatalf("unexpected result: %#v", m)
					}
				}
			}
			for _, call := range calls {
				if counts[call.ID] != 1 {
					t.Fatalf("results: %#v", journal)
				}
			}
			if mode != "emit-start" {
				for _, m := range journal {
					if m.Role == "tool" && m.ToolCallID == "1" && m.Content != `{}` {
						t.Fatalf("successful result overwritten: %#v", journal)
					}
				}
			}
			if !rejected && frames[len(frames)-1].Type != FrameError {
				t.Fatalf("missing error frame: %#v", frames)
			}
			if err := s.Run(context.Background(), "retry", capture(&frames)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnknownToolResultContinues(t *testing.T) {
	p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error) {
			return []ToolCall{{ID: "missing", Name: "absent", Input: json.RawMessage(`{}`)}}, nil
		},
		func(_ context.Context, history []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
			if got := history[len(history)-1]; got.Role != "tool" || got.ToolCallID != "missing" || got.Content != "unknown tool: absent; available: echo, upper" {
				t.Fatalf("result: %#v", got)
			}
			return nil, emit(Frame{Type: FrameDelta, Text: "done"})
		},
	}}
	var frames []Frame
	s := Session{Provider: p, Tools: setupTools(t)}
	if err := s.Run(context.Background(), "run", capture(&frames)); err != nil {
		t.Fatal(err)
	}
	if frames[len(frames)-1].Type != FrameDone {
		t.Fatalf("frames: %#v", frames)
	}
}

func TestS3P3ReasoningJSONAndClone(t *testing.T) {
	original := Message{Role: "assistant", Content: "answer", Reasoning: "private reasoning"}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"reasoning":"private reasoning"`) {
		t.Fatalf("JSON: %s", data)
	}
	var restored Message
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Reasoning != original.Reasoning || cloneMessage(restored).Reasoning != original.Reasoning {
		t.Fatalf("restored: %#v", restored)
	}
}

func TestBeforeToolStartSkipsUnstartedAndBalancesBatch(t *testing.T) {
	secondCalled := false
	reg := &Registry{}
	_ = reg.Register(fakeTool{name: "first", run: func(_ context.Context, _ json.RawMessage) (string, error) { return "first-ok", nil }})
	_ = reg.Register(fakeTool{name: "second", run: func(_ context.Context, _ json.RawMessage) (string, error) {
		secondCalled = true
		return "second-ok", nil
	}})

	var ledgerRecords []ToolLedgerRecord
	var injectedDelivered bool
	p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(_ context.Context, history []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
			// Verify pre-round-0 drainPending(false) already appended startup supplement.
			if len(history) != 2 || history[1].Content != "startup-note" {
				t.Fatalf("expected startup-note drained before round 0, got %+v", history)
			}
			return []ToolCall{
				{ID: "c1", Name: "first", Input: json.RawMessage(`{}`)},
				{ID: "c2", Name: "second", Input: json.RawMessage(`{}`)},
			}, nil
		},
		func(_ context.Context, history []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
			n := len(history)
			if n < 3 || history[n-3].ToolCallID != "c1" || history[n-2].ToolCallID != "c2" || !strings.Contains(history[n-2].Content, "skipped") || history[n-1].Content != "hold-second" {
				t.Fatalf("expected balanced skipped c2 before hold-second, got %+v", history)
			}
			return nil, emit(Frame{Type: FrameDelta, Text: "draft-only"})
		},
	}}

	startupDrained := false
	afterFirst := false
	var frames []Frame
	s := Session{
		Provider: p,
		Tools:    reg,
		Append: func(m Message) error {
			if m.Name == LedgerMarker {
				var rec ToolLedgerRecord
				if err := json.Unmarshal([]byte(m.Content), &rec); err == nil {
					ledgerRecords = append(ledgerRecords, rec)
				}
			}
			return nil
		},
		BeforeToolStart: func(call ToolCall, _ string) (bool, string) {
			if call.ID == "c2" && afterFirst {
				return false, "Tool skipped before execution: user steered"
			}
			return true, ""
		},
		AfterToolRun: func(call ToolCall, _ string) {
			if call.ID == "c1" {
				afterFirst = true
			}
		},
		PendingMessages: func(finishing bool) []Message {
			if !startupDrained {
				startupDrained = true
				return []Message{{Role: "user", Content: "startup-note"}}
			}
			if afterFirst && !injectedDelivered {
				injectedDelivered = true
				return []Message{{Role: "user", Content: "hold-second"}}
			}
			return nil
		},
	}
	if err := s.Run(context.Background(), "start", capture(&frames)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if secondCalled {
		t.Fatal("skipped tool 'second' must not execute")
	}
	sawSkippedLedger := false
	for _, r := range ledgerRecords {
		if r.ToolCallID == "c2" && r.Status == "skipped" {
			sawSkippedLedger = true
		}
	}
	if !sawSkippedLedger {
		t.Fatalf("expected skipped ledger entry for c2, got %+v", ledgerRecords)
	}
}

func TestCancelBeforeTTFTDoesNotAppendEmptyAbortedAssistant(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(callCtx context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
			cancel()
			<-callCtx.Done()
			return nil, callCtx.Err()
		},
	}}
	s := Session{Provider: p, Tools: setupTools(t)}
	var frames []Frame
	if err := s.Run(ctx, "draw spiderman", capture(&frames)); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(s.Messages) != 1 || s.Messages[0].Role != "user" {
		t.Fatalf("expected no empty aborted assistant message, got %+v", s.Messages)
	}
}

func TestConsecutiveIdenticalToolFailureCircuitBreaker(t *testing.T) {
	t.Run("trips on 3 consecutive identical tool failures without burning extra quota", func(t *testing.T) {
		reg := &Registry{}
		_ = reg.Register(fakeTool{name: "read", run: func(_ context.Context, _ json.RawMessage) (string, error) {
			return "Error: file not found", nil
		}})
		inputs := []string{`{"path":"missing.txt"}`, `{ "path" : "missing.txt" }`, `{"path":"missing.txt"}`}
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return []ToolCall{{ID: "c1", Name: "read", Input: json.RawMessage(inputs[0])}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return []ToolCall{{ID: "c2", Name: "read", Input: json.RawMessage(inputs[1])}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return []ToolCall{{ID: "c3", Name: "read", Input: json.RawMessage(inputs[2])}}, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: reg}
		err := s.Run(context.Background(), "read missing", capture(&frames))
		if !errors.Is(err, ErrToolCircuitBreaker) {
			t.Fatalf("Run err = %v, want ErrToolCircuitBreaker", err)
		}
		if p.index != 3 {
			t.Fatalf("provider calls = %d, want 3 (must not burn a 4th call)", p.index)
		}
		hasNotice := false
		for _, f := range frames {
			if f.Type == FrameSystem && strings.Contains(f.Text, "熔断") {
				hasNotice = true
			}
			if f.Type == FrameDone {
				t.Fatal("must not emit FrameDone when circuit breaker fails")
			}
		}
		if !hasNotice {
			t.Fatalf("missing FrameSystem circuit breaker notice: %#v", frames)
		}
		last := s.Messages[len(s.Messages)-1]
		if last.Role != "tool" || !strings.Contains(last.Content, "Circuit breaker") {
			t.Fatalf("expected balanced tool result with circuit breaker notice, got %#v", last)
		}
	})

	t.Run("resets streak on different args, different error, or success", func(t *testing.T) {
		reg := &Registry{}
		attempt := 0
		_ = reg.Register(fakeTool{name: "probe", run: func(_ context.Context, in json.RawMessage) (string, error) {
			attempt++
			if strings.Contains(string(in), `"ok":true`) {
				return "ok", nil
			}
			if attempt == 3 {
				return "Error: permission denied", nil
			}
			return "Error: transient failure", nil
		}})
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return []ToolCall{{ID: "1", Name: "probe", Input: json.RawMessage(`{"k":1}`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return []ToolCall{{ID: "2", Name: "probe", Input: json.RawMessage(`{"k":1}`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				// Different error resets streak to 1.
				return []ToolCall{{ID: "3", Name: "probe", Input: json.RawMessage(`{"k":1}`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				// Success resets streak to 0.
				return []ToolCall{{ID: "4", Name: "probe", Input: json.RawMessage(`{"ok":true}`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				return nil, emit(Frame{Type: FrameDelta, Text: "done"})
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: reg}
		if err := s.Run(context.Background(), "run", capture(&frames)); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestImageRequestRejectedScopedFallback(t *testing.T) {
	img := "data:image/png;base64,aGVsbG8="

	t.Run("non-vision HTTP 400 does NOT strip or drop session images", func(t *testing.T) {
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return nil, errors.New("provider HTTP 400: invalid request: tool_call_id mismatch")
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		err := s.RunWithImages(context.Background(), "inspect", []string{img}, capture(&frames))
		if err == nil || !strings.Contains(err.Error(), "tool_call_id mismatch") {
			t.Fatalf("expected original HTTP 400 error, got %v", err)
		}
		if len(s.Messages[0].Images) != 1 || s.Messages[0].Images[0] != img {
			t.Fatalf("session history images were mutated on non-vision HTTP 400: %#v", s.Messages[0].Images)
		}
	})

	t.Run("vision-rejected HTTP 400 retries without images in request copy only while preserving session history", func(t *testing.T) {
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, req []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				if len(req[0].Images) != 1 {
					t.Fatalf("first attempt should include image, got %#v", req[0].Images)
				}
				return nil, errors.New("provider HTTP 400: this model does not support image inputs")
			},
			func(_ context.Context, req []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				if len(req[0].Images) != 0 {
					t.Fatalf("retried request copy must strip images, got %#v", req[0].Images)
				}
				return nil, emit(Frame{Type: FrameDelta, Text: "text-only fallback answer"})
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.RunWithImages(context.Background(), "describe", []string{img}, capture(&frames)); err != nil {
			t.Fatalf("RunWithImages failed: %v", err)
		}
		if p.index != 2 {
			t.Fatalf("provider calls = %d, want 2", p.index)
		}
		if len(s.Messages[0].Images) != 1 || s.Messages[0].Images[0] != img {
			t.Fatalf("session history images must be preserved after request-scoped fallback: %#v", s.Messages[0].Images)
		}
		if frames[len(frames)-1].Type != FrameDone {
			t.Fatalf("final frame = %#v, want FrameDone", frames[len(frames)-1])
		}
	})
}

func TestLoopSkipsEmptyStopErrorStubAndPreservesThinkingBlocks(t *testing.T) {
	t.Run("provider error before output does not persist empty StopError stub", func(t *testing.T) {
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return nil, errors.New("provider HTTP 500")
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.Run(context.Background(), "hello", capture(&frames)); err == nil {
			t.Fatal("expected provider error")
		}
		if len(s.Messages) != 1 || s.Messages[0].Role != "user" {
			t.Fatalf("empty StopError stub must not be persisted, got %+v", s.Messages)
		}
	})

	t.Run("multi-round tool call preserves ThinkingBlocks without leaking internal frame", func(t *testing.T) {
		tb1 := dialect.ThinkingBlock{Type: "thinking", Thinking: "plan", Signature: "sig_round1"}
		tb2 := dialect.ThinkingBlock{Type: "redacted_thinking", Data: "redacted_1"}
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameReasoning, Text: "plan"})
				_ = emit(Frame{Type: FrameThinkingBlock, ThinkingBlock: &tb1})
				_ = emit(Frame{Type: FrameThinkingBlock, ThinkingBlock: &tb2})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopToolUse})
				return []ToolCall{{ID: "c1", Name: "echo", Input: json.RawMessage(`{"x":1}`)}}, nil
			},
			func(_ context.Context, history []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				if len(history) != 3 || history[1].Role != "assistant" {
					t.Fatalf("unexpected round 2 history: %+v", history)
				}
				want := []dialect.ThinkingBlock{tb1, tb2}
				if !reflect.DeepEqual(history[1].ThinkingBlocks, want) {
					t.Fatalf("round 2 assistant ThinkingBlocks = %+v, want %+v", history[1].ThinkingBlocks, want)
				}
				_ = emit(Frame{Type: FrameDelta, Text: "done"})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopStop})
				return nil, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.Run(context.Background(), "run", capture(&frames)); err != nil {
			t.Fatalf("Run: %v", err)
		}
		for _, f := range frames {
			if f.Type == FrameThinkingBlock {
				t.Fatalf("internal FrameThinkingBlock must not be forwarded to UI emitter: %+v", f)
			}
		}
		want := []dialect.ThinkingBlock{tb1, tb2}
		if len(s.Messages) != 4 || !reflect.DeepEqual(s.Messages[1].ThinkingBlocks, want) {
			t.Fatalf("persisted assistant ThinkingBlocks = %+v, want %+v", s.Messages[1].ThinkingBlocks, want)
		}
	})
}
