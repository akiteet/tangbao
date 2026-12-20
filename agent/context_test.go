package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"reflect"
	"strings"
	"tangbao/agent/dialect"
	"testing"
)

func compactHistory() []Message {
	messages := []Message{{Role: "system", Content: "Keep project constraints."}}
	for i := range 8 {
		id := fmt.Sprintf("read-%d", i)
		messages = append(messages,
			Message{Role: "user", Content: fmt.Sprintf("task %d", i)},
			Message{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "read", Input: json.RawMessage(`{"path":"file.go"}`)}}},
			Message{Role: "tool", ToolCallID: id, Content: strings.Repeat("工具输出😀", 80)},
			Message{Role: "assistant", Content: fmt.Sprintf("completed %d", i)},
		)
	}
	return messages
}

func TestCompactPreservesJournalAndToolPairs(t *testing.T) {
	history := compactHistory()
	before := append([]Message(nil), history...)
	provider := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(_ context.Context, messages []Message, tools []Spec, emit func(Frame) error) ([]ToolCall, error) {
			if len(tools) != 0 || len(messages) != 2 {
				t.Fatalf("summary must be one tool-free request: %#v", tools)
			}
			return nil, emit(Frame{Type: FrameDelta, Text: "Completed the first two tasks."})
		},
	}}
	session := &Session{Messages: history, Provider: provider, ContextWindow: 200000}
	count, err := session.Compact(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if count != 8 {
		t.Fatalf("compacted %d messages, want 8", count)
	}
	if !reflect.DeepEqual(session.Messages, before) {
		t.Fatal("compaction rewrote the journal")
	}
	contextMessages := session.ContextSnapshot()
	if !reflect.DeepEqual(contextMessages[0], history[0]) {
		t.Fatal("original system instruction changed")
	}
	if contextMessages[1].Role != "system" || contextMessages[1].Name != ContextSummaryName {
		t.Fatal("missing system summary")
	}
	if !reflect.DeepEqual(contextMessages[2:], history[9:]) {
		t.Fatal("did not retain six complete tool rounds")
	}
	for range 3 {
		if count, err := session.Compact(context.Background(), nil); err != nil || count != 0 {
			t.Fatalf("recompacted the same six turns: %d %v", count, err)
		}
	}
	session.Messages = append(session.Messages, Message{Role: "user", Content: "new task"})
	if last := session.ContextSnapshot(); last[len(last)-1].Content != "new task" {
		t.Fatal("new journal messages missing after compaction")
	}
	if provider.index != 1 {
		t.Fatal("unexpected extra summary request")
	}
}

func TestCompactFailureFallsBackAndCancellationKeepsContext(t *testing.T) {
	provider := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error) {
			return nil, errors.New("offline")
		},
	}}
	session := &Session{Messages: compactHistory(), Provider: provider}
	before := session.ContextSnapshot()
	if _, err := session.Compact(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("summary failure: %v", err)
	}
	if !reflect.DeepEqual(before, session.ContextSnapshot()) {
		t.Fatal("summary failure mutated context")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	snapshot := session.ContextSnapshot()
	if _, err := session.Compact(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	if !reflect.DeepEqual(snapshot, session.ContextSnapshot()) {
		t.Fatal("cancellation mutated context")
	}
}

func TestAutoCompactThresholdAndUnicodeEstimate(t *testing.T) {
	estimate := EstimateContext([]Message{{Role: "user", Content: "😀中文abcd"}, {Role: "tool", Content: "😀中文abcd"}}, 200000)
	if estimate.Tokens != 11 || estimate.MessageTokens != 6 || estimate.ToolTokens != 6 {
		t.Fatalf("mixed estimate: %#v", estimate)
	}
	for _, threshold := range []int{0, 60, 80, 90} {
		session := &Session{Messages: compactHistory(), AutoCompactThreshold: threshold}
		session.ContextWindow = session.EstimateContext().Tokens * 100 / 80
		var notices int
		if err := session.prepareContext(context.Background(), func(frame Frame) error {
			if frame.Type == FrameSystem {
				notices++
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		want := 0
		if threshold == 60 || threshold == 80 {
			want = 1
		}
		if notices != want {
			t.Fatalf("threshold %d: %d notices, want %d", threshold, notices, want)
		}
	}
}

func TestContextEstimateCJKHistory(t *testing.T) {
	var messages []Message
	for range 200 {
		messages = append(messages, Message{Role: "user", Content: "你好かなカナ한글😀 English"}, Message{Role: "assistant", Content: "回答"})
	}
	estimate := EstimateContext(messages, 128000)
	if estimate.Tokens < 200*(8+2+2) {
		t.Fatalf("underestimated 200 CJK turns: %#v", estimate)
	}
}

func TestCompactTwicePreservesJournalSuffix(t *testing.T) {
	session := &Session{Messages: compactHistory()}
	if _, err := session.Compact(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		id := fmt.Sprintf("new-%d", i)
		session.Messages = append(session.Messages,
			Message{Role: "user", Content: id},
			Message{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "read"}}},
			Message{Role: "tool", ToolCallID: id, Content: id},
			Message{Role: "assistant", Content: "done " + id},
		)
		_ = session.ContextSnapshot()
	}
	if _, err := session.Compact(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	got := session.ContextSnapshot()
	if len(got) != 27 || !reflect.DeepEqual(got[3:], session.Messages[21:]) {
		t.Fatalf("second compaction lost or duplicated journal messages: %#v", got)
	}
	if !reflect.DeepEqual(got[0], session.Messages[0]) || got[1].Epoch != 1 || got[2].Epoch != 2 {
		t.Fatal("system prefix corrupted")
	}
}

func TestContextAutoCompactOncePerJournalLength(t *testing.T) {
	session := &Session{Messages: compactHistory(), AutoCompactThreshold: 1, ContextWindow: 1}
	notices := 0
	emit := func(frame Frame) error {
		if frame.Type == FrameSystem {
			notices++
		}
		return nil
	}
	for range 5 {
		if err := session.prepareContext(context.Background(), emit); err != nil {
			t.Fatal(err)
		}
	}
	if notices != 1 {
		t.Fatalf("got %d summaries at one journal length", notices)
	}
	// Hysteresis: adding a single small turn immediately after compaction must NOT re-compact.
	session.Messages = append(session.Messages, Message{Role: "user", Content: "another"}, Message{Role: "assistant", Content: "done"})
	if err := session.prepareContext(context.Background(), emit); err != nil {
		t.Fatal(err)
	}
	if notices != 1 {
		t.Fatalf("hysteresis failed: recompacted immediately after 1 turn (%d notices)", notices)
	}
	// Once enough live turns accumulate again (>= 4 completed live turns), auto-compaction fires cleanly.
	for i := range 3 {
		session.Messages = append(session.Messages,
			Message{Role: "user", Content: fmt.Sprintf("more-%d", i)},
			Message{Role: "assistant", Content: fmt.Sprintf("done-%d", i)},
		)
	}
	if err := session.prepareContext(context.Background(), emit); err != nil {
		t.Fatal(err)
	}
	if notices != 2 {
		t.Fatalf("got %d summaries after accumulating sufficient turns, want 2", notices)
	}
}

func TestCompactRetainsToolDeclarationAcrossInjectedUser(t *testing.T) {
	messages := []Message{{Role: "user", Content: "old"}, {Role: "assistant", Content: "done"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "pending", Name: "read"}}}}
	messages = append(messages, Message{Role: "user", Content: "injected"}, Message{Role: "tool", ToolCallID: "pending", Content: "result"}, Message{Role: "assistant", Content: "done"})
	for i := range 5 {
		messages = append(messages, Message{Role: "user", Content: fmt.Sprint(i)}, Message{Role: "assistant", Content: "done"})
	}
	session := &Session{Messages: messages}
	if _, err := session.Compact(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	got := session.ContextSnapshot()
	want := append([]Message{messages[2], messages[4], messages[3]}, messages[5:]...)
	if len(got) != 1+len(want) || !reflect.DeepEqual(got[1:], want) {
		t.Fatalf("tool boundary split: %#v", got)
	}
}

func TestEpochChainAndPinnedFactsRestore(t *testing.T) {
	ctx := context.Background()
	var journal []Message
	var provider scriptedProvider
	for i := 1; i <= 4; i++ {
		provider.rounds = append(provider.rounds, func(_ context.Context, messages []Message, tools []Spec, emit func(Frame) error) ([]ToolCall, error) {
			wantTurns := 1
			if i == 1 {
				wantTurns = 2
			}
			var segment []Message
			if len(tools) > 0 || len(messages) != 2 || json.Unmarshal([]byte(messages[1].Content), &segment) != nil || len(segment) != wantTurns*4 {
				t.Fatalf("epoch %d received more than the new segment: %#v", i, messages)
			}
			data, err := json.Marshal(map[string]any{
				"summary":      fmt.Sprintf("segment %d", i),
				"pinned_facts": []string{fmt.Sprintf("精确保留 %d\n%s", i, strings.Repeat("字", 520))},
			})
			if err != nil {
				t.Fatal(err)
			}
			return nil, emit(Frame{Type: FrameDelta, Text: string(data)})
		})
	}
	session := &Session{Provider: &provider, StaticContext: "static", FrozenMemory: "frozen",
		DynamicContext: "dynamic", PinnedFacts: []string{"explicit \n fact"},
		Append: func(m Message) error { journal = append(journal, m); return nil }}
	for _, m := range compactHistory()[1:] {
		if err := session.append(m); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 3; i++ {
		if count, err := session.Compact(ctx, nil); err != nil || count == 0 {
			t.Fatalf("epoch %d: %d, %v", i, count, err)
		}
		if i < 3 {
			for _, m := range compactHistory()[1:5] {
				if err := session.append(m); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	resume := func() *Session {
		return &Session{Messages: journal, StaticContext: "static", FrozenMemory: "frozen", DynamicContext: "dynamic"}
	}
	got := session.ContextSnapshot()
	if got[0].Content != "static" || got[1].Content != "frozen" || got[len(got)-1].Content != "dynamic" {
		t.Fatal("context layers are out of order")
	}
	for i, bounds := range [][2]int{{1, 8}, {9, 12}, {13, 16}} {
		m := got[i+2]
		header := fmt.Sprintf("Epoch #%d [msg #%d..#%d]", i+1, bounds[0], bounds[1])
		if m.Epoch != i+1 || m.RangeStart != bounds[0] || m.RangeEnd != bounds[1] || !strings.HasPrefix(m.Content, header) {
			t.Fatalf("epoch %d: %+v", i+1, m)
		}
	}
	wantFacts := []string{"explicit \n fact"}
	for i := 1; i <= 3; i++ {
		wantFacts = append(wantFacts, fmt.Sprintf("精确保留 %d\n%s", i, strings.Repeat("字", 520)))
	}
	if got[5].Name != PinnedFactsName || !reflect.DeepEqual(got[5].PinnedFacts, wantFacts) {
		t.Fatal("pinned facts changed")
	}
	if !reflect.DeepEqual(got, resume().ContextSnapshot()) {
		t.Fatal("restored model view differs from the active view")
	}
	for _, m := range compactHistory()[1:5] {
		if err := session.append(m); err != nil {
			t.Fatal(err)
		}
	}
	var archived []int
	session.MaxEpochs = 3
	session.ArchiveEpoch = func(_ context.Context, epoch Message) error {
		archived = append(archived, epoch.Epoch)
		epoch.PinnedFacts[0] = "mutated callback copy"
		return nil
	}
	if _, err := session.Compact(ctx, nil); err != nil {
		t.Fatal(err)
	}
	got = session.ContextSnapshot()
	if !reflect.DeepEqual(archived, []int{1}) || got[2].Epoch != 2 || got[4].Epoch != 4 ||
		!reflect.DeepEqual(got[5].PinnedFacts[:3], wantFacts[:3]) || !reflect.DeepEqual(got, resume().ContextSnapshot()) {
		t.Fatal("archiving changed pinned facts or lost resume state")
	}
}

func TestForcedCompactKeepsOpenTurnAndCompletesModelPair(t *testing.T) {
	session := &Session{Messages: []Message{
		{Role: "user", Content: "closed"}, {Role: "assistant", Content: "done"},
		{Role: "user", Content: "active"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "same", Name: "read"}, {ID: "other", Name: "read"}}},
		{Role: "tool", ToolCallID: "same", Content: "saved"},
	}}
	count, err := session.compact(context.Background(), nil, true)
	if err != nil || count != 2 {
		t.Fatalf("forced compact: %d, %v", count, err)
	}
	got := session.ContextSnapshot()
	if len(got) != 5 || got[0].RangeEnd != 2 || got[1].Content != "active" ||
		got[3].ToolCallID != "same" || got[4].ToolCallID != "other" || len(session.Messages) != 5 {
		t.Fatalf("open exchange corrupted: %#v", got)
	}
	count, err = session.compact(context.Background(), nil, true)
	if err != nil || count != 0 {
		t.Fatalf("compacted an open turn: %d, %v", count, err)
	}
}

func TestCompactionContinuesFromLastLegacyMarker(t *testing.T) {
	first, second := 2, 4
	session := &Session{ContextWindow: 1, Messages: []Message{
		{Role: "user", Content: "one"}, {Role: "assistant", Content: "done"},
		{Role: "system", Name: ContextSummaryName, Content: "old rolling summary", SummaryAt: &first},
		{Role: "user", Content: "two"}, {Role: "assistant", Content: "done"},
		{Role: "system", Name: ContextSummaryName, Content: "latest rolling summary", SummaryAt: &second},
		{Role: "user", Content: "three"}, {Role: "assistant", Content: "done"},
		{Role: "user", Content: "active"},
	}}
	count, err := session.Compact(context.Background(), nil)
	if err != nil || count != 2 {
		t.Fatalf("compact: %d, %v", count, err)
	}
	got := session.ContextSnapshot()
	if len(got) != 3 || got[0].Content != "latest rolling summary" || got[1].Epoch != 1 ||
		got[1].RangeStart != 7 || got[1].RangeEnd != 8 || got[2].Content != "active" {
		t.Fatalf("legacy marker restore: %#v", got)
	}
}

func TestCloneMessageCopiesMetadata(t *testing.T) {
	cut := 4
	original := Message{SummaryAt: &cut, Mentions: []string{"mention"}, PinnedFacts: []string{"pin"},
		Images: []string{"image"}, ToolCalls: []ToolCall{{Input: json.RawMessage("{}")}}}
	copy := cloneMessage(original)
	*copy.SummaryAt, copy.Mentions[0], copy.PinnedFacts[0], copy.Images[0], copy.ToolCalls[0].Input[0] = 0, "", "", "", '['
	if cut != 4 || original.Mentions[0] != "mention" || original.PinnedFacts[0] != "pin" ||
		original.Images[0] != "image" || string(original.ToolCalls[0].Input) != "{}" {
		t.Fatal("cloned metadata aliases original message")
	}
}

func TestObservationMaskingQuantizedPrefixStability(t *testing.T) {
	large := strings.Repeat("x", maskObservationBytes+64)
	marshal := func(msgs []Message) string {
		data, err := json.Marshal(msgs)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	countMasked := func(msgs []Message) int {
		n := 0
		for _, m := range msgs {
			if m.Role == "tool" && strings.HasPrefix(m.Content, "[Tool output omitted, msg_id=") {
				n++
			}
		}
		return n
	}

	// Live session starting from 0 tool rounds.
	s := &Session{Messages: []Message{{Role: "user", Content: "long task"}}}
	prevSnap := s.ContextSnapshot()
	totalTestRounds := retainedToolRounds + 2*maskQuantumRounds + 1
	for round := 1; round <= totalTestRounds; round++ {
		id := fmt.Sprintf("call-%d", round)
		s.Messages = append(s.Messages,
			Message{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "read", Input: json.RawMessage(`{}`)}}},
			Message{Role: "tool", ToolCallID: id, MsgID: fmt.Sprintf("msg-%d", round), Content: large},
		)
		snap := s.ContextSnapshot()
		masked := countMasked(snap)
		switch {
		case round < retainedToolRounds+maskQuantumRounds:
			if masked != 0 {
				t.Fatalf("round %d: masked=%d, want 0", round, masked)
			}
			if got, want := marshal(snap[:len(prevSnap)]), marshal(prevSnap); got != want {
				t.Fatalf("round %d: prefix mutated inside first quantum", round)
			}
		case round == retainedToolRounds+maskQuantumRounds:
			if masked != maskQuantumRounds {
				t.Fatalf("round %d: masked=%d, want %d", round, masked, maskQuantumRounds)
			}
		case round < retainedToolRounds+2*maskQuantumRounds:
			if masked != maskQuantumRounds {
				t.Fatalf("round %d: masked=%d, want %d", round, masked, maskQuantumRounds)
			}
			if got, want := marshal(snap[:len(prevSnap)]), marshal(prevSnap); got != want {
				t.Fatalf("round %d: prefix mutated inside second quantum", round)
			}
		case round == retainedToolRounds+2*maskQuantumRounds:
			if masked != 2*maskQuantumRounds {
				t.Fatalf("round %d: masked=%d, want %d", round, masked, 2*maskQuantumRounds)
			}
		case round == totalTestRounds:
			if masked != 2*maskQuantumRounds {
				t.Fatalf("round %d: masked=%d, want %d", round, masked, 2*maskQuantumRounds)
			}
			if got, want := marshal(snap[:len(prevSnap)]), marshal(prevSnap); got != want {
				t.Fatalf("round %d: prefix mutated inside third quantum", round)
			}
		}
		prevSnap = snap
	}

	resumedMsgs := []Message{{Role: "user", Content: "resumed task"}}
	for round := 1; round <= 7; round++ {
		id := fmt.Sprintf("r-%d", round)
		resumedMsgs = append(resumedMsgs,
			Message{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "read", Input: json.RawMessage(`{}`)}}},
			Message{Role: "tool", ToolCallID: id, MsgID: fmt.Sprintf("rmsg-%d", round), Content: large},
		)
	}
	resumed := &Session{Messages: resumedMsgs}
	prevSnap = resumed.ContextSnapshot()
	initialMasked := 0
	if got := countMasked(prevSnap); got != initialMasked {
		t.Fatalf("resumed cold start masked=%d, want %d", got, initialMasked)
	}
	advanceAt := initialMasked + retainedToolRounds + maskQuantumRounds
	for round := 8; round <= advanceAt; round++ {
		id := fmt.Sprintf("r-%d", round)
		resumed.Messages = append(resumed.Messages,
			Message{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "read", Input: json.RawMessage(`{}`)}}},
			Message{Role: "tool", ToolCallID: id, MsgID: fmt.Sprintf("rmsg-%d", round), Content: large},
		)
		snap := resumed.ContextSnapshot()
		if round < advanceAt {
			if got := countMasked(snap); got != initialMasked {
				t.Fatalf("resumed round %d: masked=%d, want %d", round, got, initialMasked)
			}
			if got, want := marshal(snap[:len(prevSnap)]), marshal(prevSnap); got != want {
				t.Fatalf("resumed round %d: prefix mutated inside quantum", round)
			}
		} else if want := advanceAt - retainedToolRounds; countMasked(snap) != want {
			t.Fatalf("resumed round %d: masked=%d, want %d", round, countMasked(snap), want)
		}
		prevSnap = snap
	}
}

func TestIntraTurnBatchCompactionAndRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	const goal = "Implement OAuth2 with PKCE and unit tests"
	var journal []Message
	var capturedPrompts []string
	provider := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(_ context.Context, messages []Message, tools []Spec, emit func(Frame) error) ([]ToolCall, error) {
			if len(tools) != 0 || len(messages) != 2 {
				t.Fatalf("unexpected summary request: %#v", messages)
			}
			capturedPrompts = append(capturedPrompts, messages[0].Content)
			data, _ := json.Marshal(map[string]any{
				"summary":      "Investigated auth files in batches 1..N.",
				"pinned_facts": []string{"auth package is internal/auth"},
			})
			return nil, emit(Frame{Type: FrameDelta, Text: string(data)})
		},
		func(_ context.Context, messages []Message, tools []Spec, emit func(Frame) error) ([]ToolCall, error) {
			capturedPrompts = append(capturedPrompts, messages[0].Content)
			data, _ := json.Marshal(map[string]any{
				"summary":      "Completed second wave of tool batches.",
				"pinned_facts": []string{"PKCE verifier uses S256"},
			})
			return nil, emit(Frame{Type: FrameDelta, Text: string(data)})
		},
	}}

	s := &Session{
		Provider:             provider,
		ContextWindow:        1600,
		AutoCompactThreshold: 50,
		Append: func(m Message) error {
			journal = append(journal, m)
			return nil
		},
	}
	if err := s.append(Message{Role: "user", Content: goal}); err != nil {
		t.Fatal(err)
	}
	// Append 8 completed tool batches in a single open turn (no terminal assistant).
	// Include a multi-tool batch at index 3 to verify multi-call batches stay atomic.
	for i := range 8 {
		if i == 3 {
			c1, c2 := fmt.Sprintf("b%d-a", i), fmt.Sprintf("b%d-b", i)
			for _, m := range []Message{
				{Role: "assistant", ToolCalls: []ToolCall{{ID: c1, Name: "read", Input: json.RawMessage(`{}`)}, {ID: c2, Name: "read", Input: json.RawMessage(`{}`)}}},
				{Role: "tool", ToolCallID: c1, Content: strings.Repeat("batch-a ", 60)},
				{Role: "tool", ToolCallID: c2, Content: strings.Repeat("batch-b ", 60)},
			} {
				if err := s.append(m); err != nil {
					t.Fatal(err)
				}
			}
			continue
		}
		id := fmt.Sprintf("b%d", i)
		for _, m := range []Message{
			{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "read", Input: json.RawMessage(`{}`)}}},
			{Role: "tool", ToolCallID: id, Content: strings.Repeat("output ", 80)},
		} {
			if err := s.append(m); err != nil {
				t.Fatal(err)
			}
		}
	}

	if ends := turnEnds(s.Messages); len(ends) != 0 {
		t.Fatalf("expected single open turn, got turnEnds=%v", ends)
	}
	if batches := safeBatchEnds(s.Messages); len(batches) != 8 {
		t.Fatalf("safeBatchEnds = %v, want 8 batches", batches)
	}

	// Compact via normal over-budget path (forced=false).
	count, err := s.Compact(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("expected intra-turn compaction to cut earlier tool batches")
	}
	if len(capturedPrompts) != 1 || !strings.Contains(capturedPrompts[0], goal) {
		t.Fatalf("summary prompt did not preserve active user goal: %#v", capturedPrompts)
	}

	snap := s.ContextSnapshot()
	// Verify at least 2 completed tool batches remain intact and no orphaned tool calls exist.
	remainingBatches := safeBatchEnds(snap)
	if len(remainingBatches) < 2 {
		t.Fatalf("expected >= 2 retained batches after compaction, got %d", len(remainingBatches))
	}
	// Verify active user goal is pinned in L2.
	foundGoalPin := false
	for _, m := range snap {
		if m.Role == "system" && m.Name == PinnedFactsName {
			for _, f := range m.PinnedFacts {
				if strings.Contains(f, goal) {
					foundGoalPin = true
				}
			}
		}
	}
	if !foundGoalPin {
		t.Fatalf("active user goal missing from pinned facts: %#v", snap)
	}

	// Verify restart roundtrip restores the tool-boundary epoch marker cleanly.
	restored := &Session{Messages: append([]Message(nil), journal...)}
	if !reflect.DeepEqual(snap, restored.ContextSnapshot()) {
		t.Fatalf("restored intra-turn context differs from live view:\nlive:     %#v\nrestored: %#v", snap, restored.ContextSnapshot())
	}

	// Append 4 more batches and perform a second forced intra-turn compaction (Epoch #2).
	for i := 8; i < 12; i++ {
		id := fmt.Sprintf("b%d", i)
		for _, m := range []Message{
			{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "read", Input: json.RawMessage(`{}`)}}},
			{Role: "tool", ToolCallID: id, Content: strings.Repeat("more-output ", 80)},
		} {
			if err := s.append(m); err != nil {
				t.Fatal(err)
			}
		}
	}
	count2, err := s.compact(ctx, nil, true)
	if err != nil || count2 == 0 {
		t.Fatalf("second intra-turn compact: count=%d err=%v", count2, err)
	}
	snap2 := s.ContextSnapshot()
	restored2 := &Session{Messages: append([]Message(nil), journal...)}
	if !reflect.DeepEqual(snap2, restored2.ContextSnapshot()) {
		t.Fatalf("restored multi-epoch intra-turn context differs from live view")
	}

	// Verify restoreContext rejects a corrupted marker cutting mid-batch (missing tool result).
	cut := 3
	corrupted := &Session{Messages: []Message{
		{Role: "user", Content: "goal"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "read"}, {ID: "c2", Name: "read"}}},
		{Role: "tool", ToolCallID: "c1", Content: "r1"},
		{Role: "system", Name: ContextSummaryName, Epoch: 1, RangeStart: 1, RangeEnd: 3, SummaryAt: &cut, Content: "Epoch #1\nbad cut"},
		{Role: "tool", ToolCallID: "c2", Content: "r2"},
	}}
	corruptedSnap := corrupted.ContextSnapshot()
	for _, m := range corruptedSnap {
		if m.Role == "system" && m.Name == ContextSummaryName {
			t.Fatalf("restoreContext accepted mid-batch split marker: %#v", corruptedSnap)
		}
	}
}

func TestDefaultContextWindowAndLoadedJournalEstimate(t *testing.T) {
	est := EstimateContext([]Message{{Role: "user", Content: "hello"}}, 0)
	if est.Window != DefaultContextWindow {
		t.Fatalf("EstimateContext window=%d, want %d", est.Window, DefaultContextWindow)
	}
	sess := &Session{Messages: []Message{{Role: "user", Content: "hello"}}}
	if got := sess.EstimateContext().Window; got != DefaultContextWindow {
		t.Fatalf("Session.EstimateContext window=%d, want %d", got, DefaultContextWindow)
	}

	// Persisted journal with an epoch marker should project live model view in EstimateContext.
	var persisted []Message
	s := &Session{ContextWindow: 0, Append: func(m Message) error {
		persisted = append(persisted, m)
		return nil
	}}
	for _, m := range compactHistory()[1:] {
		if err := s.append(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Compact(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	fromJournal := EstimateContext(persisted, 0)
	fromLive := s.EstimateContext()
	if fromJournal.Tokens != fromLive.Tokens || fromJournal.Window != DefaultContextWindow {
		t.Fatalf("loaded journal estimate=%+v, want %+v", fromJournal, fromLive)
	}
}

func TestToolAgingAvoidsPrematureCompactionAndHysteresisDropsToTarget(t *testing.T) {
	ctx := context.Background()
	s := &Session{
		ContextWindow:        4000,
		MaxOutput:            65536, // Huge MaxOutput must NOT prematurely trigger auto-compaction.
		AutoCompactThreshold: 80,
	}
	compactions := 0
	emit := func(f Frame) error {
		if f.Type == FrameSystem && strings.HasPrefix(f.Text, "已压缩 ") {
			compactions++
		}
		return nil
	}

	// Simulate 7 rounds of bulky bash_output polling inside quantum; flushToolMask should trim
	// old outputs without triggering full LLM compaction.
	for i := range 7 {
		id := fmt.Sprintf("poll-%d", i)
		s.Messages = append(s.Messages,
			Message{Role: "user", Content: fmt.Sprintf("check status %d", i)},
			Message{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "bash_output", Input: json.RawMessage(`{"shell_id":"s1"}`)}}},
			Message{Role: "tool", ToolCallID: id, ToolName: "bash_output", Content: strings.Repeat("build progress line...\n", 120)},
			Message{Role: "assistant", Content: "still running"},
		)
		// Prime watermark slowly by snapshotting each step.
		_ = s.ContextSnapshot()
	}
	if err := s.prepareContext(ctx, emit); err != nil {
		t.Fatal(err)
	}
	if compactions != 0 {
		t.Fatalf("expected L3 tool aging flush to avoid compaction, got %d compactions", compactions)
	}

	// Now accumulate genuinely large prose turns exceeding 80% of 4000 tokens.
	for i := range 10 {
		s.Messages = append(s.Messages,
			Message{Role: "user", Content: fmt.Sprintf("design section %d: %s", i, strings.Repeat("详细架构说明与约束条件 ", 45))},
			Message{Role: "assistant", Content: fmt.Sprintf("analysis %d: %s", i, strings.Repeat("模块职责边界与实现方案 ", 45))},
		)
	}
	beforePct := s.EstimateContext().Tokens * 100 / s.contextWindow()
	if beforePct < 80 {
		t.Fatalf("expected >=80%% before compaction, got %d%%", beforePct)
	}
	if err := s.prepareContext(ctx, emit); err != nil {
		t.Fatal(err)
	}
	if compactions != 1 {
		t.Fatalf("expected exactly 1 compaction, got %d", compactions)
	}
	afterPct := s.EstimateContext().Tokens * 100 / s.contextWindow()
	if afterPct > 45 {
		t.Fatalf("expected post-compaction usage to drop near ~30-35%%, got %d%%", afterPct)
	}

	// Next 2 normal turns must not re-compact.
	for i := range 2 {
		s.Messages = append(s.Messages,
			Message{Role: "user", Content: fmt.Sprintf("follow-up %d", i)},
			Message{Role: "assistant", Content: "short answer"},
		)
		if err := s.prepareContext(ctx, emit); err != nil {
			t.Fatal(err)
		}
	}
	if compactions != 1 {
		t.Fatalf("expected no repeated compaction on subsequent turns, got %d", compactions)
	}
}

func TestSummarizeEpochRepairsMalformedJSONAndFallsBackGracefully(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		truncated bool
		wantText  string
		wantPins  []string
	}{
		{
			name:     "stray brace closing array at end",
			raw:      `{"summary": "Completed build and tests", "pinned_facts": ["go 1.24", "windows target"}}`,
			wantText: "Completed build and tests",
			wantPins: []string{"go 1.24", "windows target"},
		},
		{
			name:     "missing array close bracket before final brace",
			raw:      `{"summary": "Fixed memory drawer", "pinned_facts": ["epochs hidden", "topics clean"}`,
			wantText: "Fixed memory drawer",
			wantPins: []string{"epochs hidden", "topics clean"},
		},
		{
			name:     "stray brace closing array before next field plus fences and trailing comma",
			raw:      "Here is the JSON:\n```JSON\n{\"pinned_facts\": [\"fact A\", \"fact B\",}, \"summary\": \"Refactored C:\\\\Users\\\\dev\\\\repo\",\n}\n```\nDone.",
			wantText: `Refactored C:\Users\dev\repo`,
			wantPins: []string{"fact A", "fact B"},
		},
		{
			name:     "unescaped literal newline and Windows backslash",
			raw:      "{\"summary\": \"Line 1\nPath C:\\Users\\dev\", \"pinned_facts\": [\"pin1\"]}",
			wantText: "Line 1\nPath C:\\Users\\dev",
			wantPins: []string{"pin1"},
		},
		{
			name:      "truncated StopLength JSON mid-array",
			raw:       `{"summary": "Partial summary salvaged cleanly", "pinned_facts": ["durable-1`,
			truncated: true,
			wantText:  "Partial summary salvaged cleanly",
			wantPins:  []string{"durable-1"},
		},
		{
			name:     "plain markdown fallback when model ignores JSON",
			raw:      "## Progress\n- Implemented L3 tool aging\n- Verified unit tests",
			wantText: "## Progress\n- Implemented L3 tool aging\n- Verified unit tests",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
				func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
					if err := emit(Frame{Type: FrameDelta, Text: tc.raw}); err != nil {
						return nil, err
					}
					reason := dialect.StopStop
					if tc.truncated {
						reason = dialect.StopLength
					}
					return nil, emit(Frame{Type: FrameDone, StopReason: reason})
				},
			}}
			s := &Session{Messages: compactHistory(), Provider: p, ContextWindow: 128000}
			count, err := s.Compact(context.Background(), nil)
			if err != nil || count == 0 {
				t.Fatalf("Compact failed for %s: count=%d err=%v", tc.name, count, err)
			}
			snap := s.ContextSnapshot()
			if !strings.Contains(snap[1].Content, tc.wantText) {
				t.Fatalf("summary = %q, want substring %q", snap[1].Content, tc.wantText)
			}
			if len(tc.wantPins) > 0 && !reflect.DeepEqual(s.pinnedFacts(), tc.wantPins) {
				t.Fatalf("pinnedFacts = %#v, want %#v", s.pinnedFacts(), tc.wantPins)
			}
		})
	}
}

func TestPreCompactionDurableMemoryFlushAndNonBlockingFailure(t *testing.T) {
	var flushed []DurableMemory
	provider := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
			payload := `{"summary":"Refactored auth module.","pinned_facts":["keep PKCE"],"durable_memories":[{"text":"User prefers concise Chinese responses","target":"user"},{"text":"Always run go test -mod=vendor","target":"companion","topic":"workflow"},{"text":"bad epoch topic","target":"companion","topic":"epoch-99"}]}`
			if err := emit(Frame{Type: FrameDelta, Text: payload}); err != nil {
				return nil, err
			}
			return nil, emit(Frame{Type: FrameDone, StopReason: dialect.StopStop})
		},
	}}
	s := &Session{
		Messages:      compactHistory(),
		Provider:      provider,
		ContextWindow: 128000,
		OnMemoryFlush: func(_ context.Context, items []DurableMemory) error {
			flushed = append(flushed, items...)
			return errors.New("simulated flush failure must not break compaction")
		},
	}
	count, err := s.Compact(context.Background(), nil)
	if err != nil || count == 0 {
		t.Fatalf("Compact failed despite non-blocking OnMemoryFlush: count=%d err=%v", count, err)
	}
	if len(flushed) != 3 {
		t.Fatalf("expected 3 durable memories flushed, got %+v", flushed)
	}
	if flushed[0].Target != "user" || flushed[1].Topic != "workflow" || flushed[2].Topic != "" {
		t.Fatalf("unexpected normalized durable memories: %+v", flushed)
	}
}

func TestContextBreakdownAndToolMaskBreadcrumbs(t *testing.T) {
	large := strings.Repeat("line of code\n", 200)
	s := &Session{
		StaticContext:        "You are a helpful coding assistant.",
		FrozenMemory:         "## SOUL\nWarm assistant\n\n## MEMORY\n- [B1] Go 1.24",
		DynamicContext:       "[Recalled Memory]\n- [topic/arch]: Layered context",
		ContextWindow:        64000,
		AutoCompactThreshold: 80,
		Messages:             []Message{{Role: "user", Content: "inspect files"}},
	}
	for i := range retainedToolRounds + maskQuantumRounds {
		id := fmt.Sprintf("c-%d", i)
		s.Messages = append(s.Messages,
			Message{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "read", Input: json.RawMessage(`{"path":"internal/memory/recall.go"}`)}}},
			Message{Role: "tool", ToolCallID: id, ToolName: "read", MsgID: fmt.Sprintf("m-%d", i), Content: large},
		)
	}
	snap := s.ContextSnapshot()
	foundBreadcrumb := false
	for _, m := range snap {
		if m.Role == "tool" && strings.HasPrefix(m.Content, "[Tool output omitted, msg_id=") {
			if strings.Contains(m.Content, "tool=read") && strings.Contains(m.Content, `target="internal/memory/recall.go"`) {
				foundBreadcrumb = true
				break
			}
		}
	}
	if !foundBreadcrumb {
		t.Fatalf("expected masked tool output to retain tool & file breadcrumbs, got %#v", snap)
	}

	bd := s.ContextBreakdown()
	if bd.Window != 64000 || bd.ThresholdPercent != 80 {
		t.Fatalf("unexpected window/threshold: %+v", bd)
	}
	if bd.SystemTokens == 0 || bd.MemoryTokens == 0 || bd.DynamicTokens == 0 || bd.LiveToolTokens == 0 {
		t.Fatalf("expected non-zero layer token breakdown, got %+v", bd)
	}
	if bd.MaskedToolRounds == 0 || bd.LiveMessages == 0 {
		t.Fatalf("expected masked tool rounds & live messages, got %+v", bd)
	}
}

func TestCompactPromotesPinsWhenDurableMemoriesOmittedAndDistillMemories(t *testing.T) {
	var flushed []DurableMemory
	provider := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(_ context.Context, _ []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
			// Model omits durable_memories completely, returning only summary + pinned_facts.
			payload := `{"summary":"Finished setup.","pinned_facts":["Active user goal: build app","User prefers Go 1.24 with vendor mode","Workspace root is E:\\tangbao"]}`
			if err := emit(Frame{Type: FrameDelta, Text: payload}); err != nil {
				return nil, err
			}
			return nil, emit(Frame{Type: FrameDone, StopReason: dialect.StopStop})
		},
	}}
	s := &Session{
		Messages:      compactHistory(),
		Provider:      provider,
		ContextWindow: 128000,
		OnMemoryFlush: func(_ context.Context, items []DurableMemory) error {
			flushed = append(flushed, items...)
			return nil
		},
	}
	if _, err := s.Compact(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(flushed) != 2 {
		t.Fatalf("expected 2 promoted durable memories from pinned_facts (excluding Active user goal), got %+v", flushed)
	}

	// DistillMemories on a session with existing pinned facts and no provider falls back cleanly.
	var distilledFlushed []DurableMemory
	cold := &Session{
		PinnedFacts: []string{"用户偏好深色极简界面", "项目构建脚本是 scripts/build-native.ps1"},
		OnMemoryFlush: func(_ context.Context, items []DurableMemory) error {
			distilledFlushed = append(distilledFlushed, items...)
			return nil
		},
	}
	got, err := cold.DistillMemories(context.Background())
	if err != nil || len(got) != 2 || len(distilledFlushed) != 2 {
		t.Fatalf("DistillMemories = %+v, flushed=%+v, err=%v", got, distilledFlushed, err)
	}
}

func TestPollingToolsStayPrefixStableInsideMaskQuantum(t *testing.T) {
	pollOut := strings.Repeat("build running...\n", 60) // > maskCommandObservationBytes (512B)
	marshal := func(msgs []Message) string {
		data, err := json.Marshal(msgs)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	s := &Session{Messages: []Message{{Role: "user", Content: "watch build"}}}
	prev := s.ContextSnapshot()
	// Every polling round before the quantum boundary must keep the existing prefix byte-identical.
	for round := 1; round < retainedToolRounds+maskQuantumRounds; round++ {
		id := fmt.Sprintf("poll-%d", round)
		s.Messages = append(s.Messages,
			Message{Role: "assistant", ToolCalls: []ToolCall{{ID: id, Name: "bash_output", Input: json.RawMessage(`{"shell_id":"s1"}`)}}},
			Message{Role: "tool", ToolCallID: id, ToolName: "bash_output", MsgID: fmt.Sprintf("pm-%d", round), Content: pollOut},
		)
		snap := s.ContextSnapshot()
		if got, want := marshal(snap[:len(prev)]), marshal(prev); got != want {
			t.Fatalf("polling round %d mutated historical prefix mid-quantum", round)
		}
		prev = snap
	}
	// Explicit flushToolMask still reclaims old polling outputs immediately when pressure hits.
	if !s.flushToolMask() {
		t.Fatal("expected flushToolMask to advance watermark")
	}
	flushed := s.ContextSnapshot()
	omitted := 0
	for _, m := range flushed {
		if m.Role == "tool" && strings.HasPrefix(m.Content, "[Tool output omitted, msg_id=") {
			omitted++
		}
	}
	wantOmitted := (retainedToolRounds + maskQuantumRounds - 1) - retainedPollingRounds
	if omitted != wantOmitted {
		t.Fatalf("omitted polling outputs after flush = %d, want %d", omitted, wantOmitted)
	}
}

func makePNGDataURL(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestImageTokenBudgetingAndCompactionTrigger(t *testing.T) {
	// 1920x1080 PNG header (via IHDR) should yield realistic vision token budget, neither 0 nor base64 byte count.
	var pngHeader [24]byte
	copy(pngHeader[:8], "\x89PNG\r\n\x1a\n")
	binary.BigEndian.PutUint32(pngHeader[8:12], 13)
	copy(pngHeader[12:16], "IHDR")
	binary.BigEndian.PutUint32(pngHeader[16:20], 1920)
	binary.BigEndian.PutUint32(pngHeader[20:24], 1080)
	hdPNG := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngHeader[:])
	hdEst := EstimateContext([]Message{{Role: "user", Content: "check", Images: []string{hdPNG}}}, 128000)
	if hdEst.Tokens < 1000 || hdEst.Tokens > 2500 {
		t.Fatalf("1920x1080 PNG token estimate = %d, want realistic 1000..2500", hdEst.Tokens)
	}

	// Real 64x64 PNG should estimate near small tile budget (~256) rather than raw base64 size.
	smallPNG := makePNGDataURL(t, 64, 64)
	smallEst := EstimateContext([]Message{{Role: "user", Images: []string{smallPNG}}}, 128000)
	if smallEst.Tokens < 200 || smallEst.Tokens > 400 {
		t.Fatalf("64x64 PNG token estimate = %d, want 200..400", smallEst.Tokens)
	}

	// JPEG SOF0 (1280x720) header decoding.
	jpegBytes := []byte{
		0xff, 0xd8,
		0xff, 0xe0, 0x00, 0x04, 0x00, 0x00, // APP0
		0xff, 0xc0, 0x00, 0x0b, 0x08, 0x02, 0xd0, 0x05, 0x00, 0x03, 0x01, 0x11, 0x00, // SOF0: 720h x 1280w
	}
	jpegURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpegBytes)
	jpegEst := EstimateContext([]Message{{Role: "user", Images: []string{jpegURL}}}, 128000)
	if jpegEst.Tokens < 900 || jpegEst.Tokens > 2000 {
		t.Fatalf("1280x720 JPEG token estimate = %d, want 900..2000", jpegEst.Tokens)
	}

	// GIF89a (800x600) header decoding.
	var gifBytes [10]byte
	copy(gifBytes[:6], "GIF89a")
	binary.LittleEndian.PutUint16(gifBytes[6:8], 800)
	binary.LittleEndian.PutUint16(gifBytes[8:10], 600)
	gifURL := "data:image/gif;base64," + base64.StdEncoding.EncodeToString(gifBytes[:])
	gifEst := EstimateContext([]Message{{Role: "user", Images: []string{gifURL}}}, 128000)
	if gifEst.Tokens < 500 || gifEst.Tokens > 1200 {
		t.Fatalf("800x600 GIF token estimate = %d, want 500..1200", gifEst.Tokens)
	}

	// WebP VP8X (1600x900) header decoding.
	var webpBytes [30]byte
	copy(webpBytes[0:4], "RIFF")
	copy(webpBytes[8:12], "WEBP")
	copy(webpBytes[12:16], "VP8X")
	// width-1 = 1599 (0x063f), height-1 = 899 (0x0383)
	webpBytes[24], webpBytes[25], webpBytes[26] = 0x3f, 0x06, 0x00
	webpBytes[27], webpBytes[28], webpBytes[29] = 0x83, 0x03, 0x00
	webpURL := "data:image/webp;base64," + base64.StdEncoding.EncodeToString(webpBytes[:])
	webpEst := EstimateContext([]Message{{Role: "user", Images: []string{webpURL}}}, 128000)
	if webpEst.Tokens < 1000 || webpEst.Tokens > 2500 {
		t.Fatalf("1600x900 WebP token estimate = %d, want 1000..2500", webpEst.Tokens)
	}

	// Undecodable image falls back to conservative defaultImageTokenEstimate (1400).
	unknownEst := EstimateContext([]Message{{Role: "user", Images: []string{"https://example.com/screen.png"}}}, 128000)
	if unknownEst.Tokens != defaultImageTokenEstimate {
		t.Fatalf("fallback image estimate = %d, want %d", unknownEst.Tokens, defaultImageTokenEstimate)
	}

	// Multi-image desktop screenshot turns must trigger auto-compaction and strip raw image blobs from summary input.
	var sawRawBase64InSummary bool
	provider := &scriptedProvider{rounds: []func(context.Context, []Message, []Spec, func(Frame) error) ([]ToolCall, error){
		func(_ context.Context, msgs []Message, _ []Spec, emit func(Frame) error) ([]ToolCall, error) {
			if len(msgs) == 2 && strings.Contains(msgs[1].Content, "data:image/png;base64,") {
				sawRawBase64InSummary = true
			}
			return nil, emit(Frame{Type: FrameDelta, Text: `{"summary":"Reviewed desktop screenshots."}`})
		},
	}}
	s := &Session{
		Provider:             provider,
		ContextWindow:        6000,
		AutoCompactThreshold: 75,
	}
	for i := range 4 {
		s.Messages = append(s.Messages,
			Message{Role: "user", Content: fmt.Sprintf("step %d", i), Images: []string{hdPNG}},
			Message{Role: "assistant", Content: "ok"},
		)
	}
	compacted := false
	if err := s.prepareContext(context.Background(), func(f Frame) error {
		if f.Type == FrameSystem && strings.HasPrefix(f.Text, "已压缩 ") {
			compacted = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !compacted {
		t.Fatal("expected multi-image session to trigger auto-compaction")
	}
	if sawRawBase64InSummary {
		t.Fatal("summarization transcript must not embed raw image base64 payloads")
	}
}

func TestContextSnapshotPreservesThinkingBlocksAndSkipsEmptyErrorStubs(t *testing.T) {
	validBlocks := []dialect.ThinkingBlock{
		{Type: "thinking", Thinking: "need web search", Signature: "sig_abc"},
		{Type: "redacted_thinking", Data: "redacted_payload"},
	}
	invalidBlock := dialect.ThinkingBlock{Type: "thinking", Thinking: "unsigned"}

	s := &Session{
		Messages: []Message{
			{Role: "user", Content: "first"},
			// Empty failed/aborted stubs from legacy sessions must self-heal.
			{Role: "assistant", Content: "", StopReason: dialect.StopError},
			{Role: "assistant", Content: "   ", StopReason: dialect.StopAborted},
			{Role: "assistant", Content: "", Reasoning: "only plain reasoning", StopReason: dialect.StopError},
			// Non-empty StopError partial text must still be kept.
			{Role: "assistant", Content: "partial answer", StopReason: dialect.StopError},
			{Role: "user", Content: "search now"},
			{
				Role:           "assistant",
				Reasoning:      "need web search",
				ThinkingBlocks: append(append([]dialect.ThinkingBlock(nil), validBlocks...), invalidBlock),
				ToolCalls:      []ToolCall{{ID: "tc1", Name: "web_search", Input: json.RawMessage(`{"q":"go"}`)}},
			},
			{Role: "tool", ToolCallID: "tc1", ToolName: "web_search", Content: "go 1.24"},
		},
	}

	snap := s.ContextSnapshot()
	if len(snap) != 5 {
		t.Fatalf("snapshot len = %d, want 5 (empty StopError/StopAborted stubs skipped): %+v", len(snap), snap)
	}
	if snap[0].Content != "first" || snap[1].Content != "partial answer" || snap[2].Content != "search now" {
		t.Fatalf("unexpected message order: %+v", snap)
	}
	asst := snap[3]
	if asst.Reasoning != "" {
		t.Fatalf("expected plain Reasoning cleared in snapshot, got %q", asst.Reasoning)
	}
	if !reflect.DeepEqual(asst.ThinkingBlocks, validBlocks) {
		t.Fatalf("ThinkingBlocks = %+v, want %+v", asst.ThinkingBlocks, validBlocks)
	}
	// Mutating snapshot must not alias session history.
	snap[3].ThinkingBlocks[0].Signature = "mutated"
	if s.Messages[6].ThinkingBlocks[0].Signature != "sig_abc" {
		t.Fatal("ContextSnapshot ThinkingBlocks aliased session history")
	}
}
