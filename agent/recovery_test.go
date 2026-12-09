package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"tangbao/agent/dialect"
	"testing"
)

func TestRegistrySpecsDeterministicOrder(t *testing.T) {
	orders := [][]string{
		{"zeta", "alpha", "mu", "beta", "gamma"},
		{"gamma", "beta", "zeta", "alpha", "mu"},
		{"alpha", "beta", "gamma", "mu", "zeta"},
	}
	want := []string{"alpha", "beta", "gamma", "mu", "zeta"}
	var baseline []Spec
	for idx, names := range orders {
		r := &Registry{}
		for _, name := range names {
			if err := r.Register(fakeTool{name: name, run: func(context.Context, json.RawMessage) (string, error) { return "", nil }}); err != nil {
				t.Fatal(err)
			}
		}
		for range 20 {
			specs := r.Specs()
			got := make([]string, len(specs))
			for i, s := range specs {
				got[i] = s.Name
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("order %d: got %v, want %v", idx, got, want)
			}
			if baseline == nil {
				baseline = specs
			} else if !reflect.DeepEqual(specs, baseline) {
				t.Fatalf("specs differed across registries: %#v vs %#v", specs, baseline)
			}
		}
	}
}

func TestConsecutiveTruncatedToolCallBreaker(t *testing.T) {
	t.Run("stops after two consecutive truncated tool call rounds", func(t *testing.T) {
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: "max_tokens"})
				return []ToolCall{{ID: "t1", Name: "echo", Input: json.RawMessage(`{"broken`)}}, nil
			},
			func(_ context.Context, history []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				last := history[len(history)-1]
				if last.Role != "tool" || !strings.Contains(last.Content, "append: true") || !strings.Contains(last.Content, "Do NOT resend") {
					t.Fatalf("missing chunking feedback on truncated tool call: %#v", last)
				}
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: "max_tokens"})
				return []ToolCall{{ID: "t2", Name: "echo", Input: json.RawMessage(`{"broken2`)}}, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.Run(context.Background(), "write big file", capture(&frames)); err != nil {
			t.Fatalf("Run error = %v", err)
		}
		if p.index != 2 {
			t.Fatalf("provider calls = %d, want 2", p.index)
		}
		hasNotice := false
		for _, f := range frames {
			if f.Type == FrameSystem && strings.Contains(f.Text, "截断") {
				hasNotice = true
			}
		}
		if !hasNotice {
			t.Fatalf("missing FrameSystem truncation breaker notice: %#v", frames)
		}
		last := frames[len(frames)-1]
		if last.Type != FrameDone || last.StopReason != dialect.StopLength || last.RawStopReason != "max_tokens" || last.Termination != "output_limit" {
			t.Fatalf("final frame = %#v, want FrameDone StopLength", last)
		}
		// Journal must stay balanced: every tool call has a matching tool result.
		toolResults := 0
		for _, m := range s.Messages {
			if m.Role == "tool" {
				toolResults++
			}
		}
		if toolResults != 2 {
			t.Fatalf("tool results in journal = %d, want 2", toolResults)
		}
	})

	t.Run("resets counter after a normal step", func(t *testing.T) {
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: "length"})
				return []ToolCall{{ID: "t1", Name: "echo", Input: json.RawMessage(`{`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopToolUse, RawStopReason: "tool_calls"})
				return []ToolCall{{ID: "t2", Name: "echo", Input: json.RawMessage(`{"ok":true}`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: "length"})
				return []ToolCall{{ID: "t3", Name: "echo", Input: json.RawMessage(`{`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDelta, Text: "recovered"})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopStop, RawStopReason: "stop"})
				return nil, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.Run(context.Background(), "work", capture(&frames)); err != nil {
			t.Fatalf("Run error = %v", err)
		}
		if p.index != 4 {
			t.Fatalf("provider calls = %d, want 4", p.index)
		}
		last := frames[len(frames)-1]
		if last.Type != FrameDone || last.StopReason != dialect.StopStop {
			t.Fatalf("final frame = %#v, want StopStop", last)
		}
	})
}

func TestPlainTextAutoContinuation(t *testing.T) {
	t.Run("merges two continuations into one assistant message with stable prefix", func(t *testing.T) {
		var basePrefix []Message
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, m []Message, specs []Spec, emit func(Frame) error) ([]ToolCall, error) {
				basePrefix = append([]Message(nil), m...)
				if len(specs) != 2 {
					t.Fatalf("initial specs = %d", len(specs))
				}
				_ = emit(Frame{Type: FrameDelta, Text: "Part 1. "})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: "max_tokens"})
				return nil, nil
			},
			func(_ context.Context, m []Message, specs []Spec, emit func(Frame) error) ([]ToolCall, error) {
				if len(specs) != 2 {
					t.Fatalf("continuation 1 dropped tool specs (breaks prompt cache)")
				}
				if len(m) != len(basePrefix)+2 || !reflect.DeepEqual(m[:len(basePrefix)], basePrefix) {
					t.Fatalf("continuation 1 broke prefix cache: %#v", m)
				}
				if m[len(basePrefix)].Role != "assistant" || m[len(basePrefix)].Content != "Part 1. " {
					t.Fatalf("continuation 1 partial assistant = %#v", m[len(basePrefix)])
				}
				if m[len(basePrefix)+1].Role != "user" {
					t.Fatalf("continuation 1 cue role = %#v", m[len(basePrefix)+1])
				}
				_ = emit(Frame{Type: FrameDelta, Text: "Part 2. "})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: "max_tokens"})
				return nil, nil
			},
			func(_ context.Context, m []Message, specs []Spec, emit func(Frame) error) ([]ToolCall, error) {
				if len(specs) != 2 {
					t.Fatalf("continuation 2 dropped tool specs")
				}
				if len(m) != len(basePrefix)+2 || !reflect.DeepEqual(m[:len(basePrefix)], basePrefix) {
					t.Fatalf("continuation 2 broke prefix cache: %#v", m)
				}
				if m[len(basePrefix)].Content != "Part 1. Part 2. " {
					t.Fatalf("continuation 2 partial assistant = %q", m[len(basePrefix)].Content)
				}
				_ = emit(Frame{Type: FrameDelta, Text: "Part 3."})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopStop, RawStopReason: "stop"})
				return nil, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.Run(context.Background(), "explain everything", capture(&frames)); err != nil {
			t.Fatalf("Run error = %v", err)
		}
		if p.index != 3 {
			t.Fatalf("provider calls = %d, want 3", p.index)
		}
		// Must persist ONE user message and ONE merged assistant message (zero fake user bubbles).
		if len(s.Messages) != 2 || s.Messages[0].Role != "user" || s.Messages[1].Role != "assistant" {
			t.Fatalf("unexpected journal messages: %#v", s.Messages)
		}
		if s.Messages[1].Content != "Part 1. Part 2. Part 3." || s.Messages[1].StopReason != dialect.StopStop {
			t.Fatalf("merged assistant = %#v", s.Messages[1])
		}
		var streamed strings.Builder
		doneCount := 0
		for _, f := range frames {
			if f.Type == FrameDelta {
				streamed.WriteString(f.Text)
			}
			if f.Type == FrameDone {
				doneCount++
			}
		}
		if streamed.String() != "Part 1. Part 2. Part 3." || doneCount != 1 {
			t.Fatalf("streamed=%q doneCount=%d", streamed.String(), doneCount)
		}
		last := frames[len(frames)-1]
		if last.StopReason != dialect.StopStop || last.Termination != "completed" {
			t.Fatalf("final frame = %#v", last)
		}
	})

	t.Run("stops after two continuations if still truncated", func(t *testing.T) {
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDelta, Text: "A"})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: "length"})
				return nil, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDelta, Text: "B"})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: "length"})
				return nil, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDelta, Text: "C"})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: "length"})
				return nil, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.Run(context.Background(), "long output", capture(&frames)); err != nil {
			t.Fatalf("Run error = %v", err)
		}
		if p.index != 3 || len(s.Messages) != 2 || s.Messages[1].Content != "ABC" || s.Messages[1].StopReason != dialect.StopLength {
			t.Fatalf("calls=%d messages=%#v", p.index, s.Messages)
		}
		last := frames[len(frames)-1]
		if last.Type != FrameDone || last.StopReason != dialect.StopLength || last.Termination != "output_limit" {
			t.Fatalf("final frame = %#v", last)
		}
	})
}

func TestEmptyBodyAfterToolNudgeRetry(t *testing.T) {
	t.Run("ErrEmptyResponse recovers on nudge retry without polluting journal", func(t *testing.T) {
		var postToolPrefix []Message
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopToolUse})
				return []ToolCall{{ID: "c1", Name: "echo", Input: json.RawMessage(`{"k":"v"}`)}}, nil
			},
			func(_ context.Context, m []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				postToolPrefix = append([]Message(nil), m...)
				_ = emit(Frame{Type: FrameReasoning, Text: "thinking"})
				return nil, ErrEmptyResponse
			},
			func(_ context.Context, m []Message, specs []Spec, emit func(Frame) error) ([]ToolCall, error) {
				if len(specs) != 2 {
					t.Fatalf("nudge retry dropped tool specs")
				}
				if len(m) != len(postToolPrefix)+1 || !reflect.DeepEqual(m[:len(postToolPrefix)], postToolPrefix) {
					t.Fatalf("nudge retry broke prefix cache: %#v", m)
				}
				if m[len(postToolPrefix)].Role != "user" {
					t.Fatalf("expected trailing nudge user message, got %#v", m[len(postToolPrefix)])
				}
				_ = emit(Frame{Type: FrameDelta, Text: "Recovered answer"})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopStop})
				return nil, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.Run(context.Background(), "run tool", capture(&frames)); err != nil {
			t.Fatalf("Run error = %v", err)
		}
		if p.index != 3 {
			t.Fatalf("provider calls = %d, want 3", p.index)
		}
		// Journal: user, assistant(tool_call), tool, assistant(final). No fake nudge user message!
		if len(s.Messages) != 4 || s.Messages[3].Role != "assistant" || s.Messages[3].Content != "Recovered answer" || s.Messages[3].Reasoning != "thinking" {
			t.Fatalf("unexpected journal: %#v", s.Messages)
		}
		if last := frames[len(frames)-1]; last.Type != FrameDone || last.StopReason != dialect.StopStop {
			t.Fatalf("final frame = %#v", last)
		}
	})

	t.Run("wrapped ErrEmptyResponse fails if nudge retry is also empty", func(t *testing.T) {
		wrapped := fmt.Errorf("工具执行后未产生助手回复: %w", ErrEmptyResponse)
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return []ToolCall{{ID: "c1", Name: "echo", Input: json.RawMessage(`{}`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return nil, wrapped
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopStop})
				return nil, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		err := s.Run(context.Background(), "run tool", capture(&frames))
		if !errors.Is(err, ErrEmptyResponse) {
			t.Fatalf("Run error = %v, want wrapped ErrEmptyResponse", err)
		}
		if p.index != 3 {
			t.Fatalf("provider calls = %d, want 3", p.index)
		}
		if last := frames[len(frames)-1]; last.Type != FrameError {
			t.Fatalf("final frame = %#v, want FrameError", last)
		}
	})

	t.Run("silent empty stop after tool recovers on nudge retry", func(t *testing.T) {
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return []ToolCall{{ID: "c1", Name: "echo", Input: json.RawMessage(`{}`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopStop})
				return nil, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDelta, Text: "Fixed after nudge"})
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopStop})
				return nil, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.Run(context.Background(), "run tool", capture(&frames)); err != nil {
			t.Fatalf("Run error = %v", err)
		}
		if p.index != 3 || len(s.Messages) != 4 || s.Messages[3].Content != "Fixed after nudge" {
			t.Fatalf("calls=%d messages=%#v", p.index, s.Messages)
		}
	})

	t.Run("silent empty stop after tool stops after one empty retry", func(t *testing.T) {
		p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
			func(_ context.Context, _ []Message, _ []Spec, _ func(Frame) error) ([]ToolCall, error) {
				return []ToolCall{{ID: "c1", Name: "echo", Input: json.RawMessage(`{}`)}}, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopStop})
				return nil, nil
			},
			func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
				_ = emit(Frame{Type: FrameDone, StopReason: dialect.StopStop})
				return nil, nil
			},
		}}
		var frames []Frame
		s := Session{Provider: p, Tools: setupTools(t)}
		if err := s.Run(context.Background(), "run tool", capture(&frames)); err != nil {
			t.Fatalf("Run error = %v", err)
		}
		if p.index != 3 {
			t.Fatalf("provider calls = %d, want 3", p.index)
		}
		if last := frames[len(frames)-1]; last.Type != FrameDone || last.StopReason != dialect.StopStop {
			t.Fatalf("final frame = %#v", last)
		}
	})
}
