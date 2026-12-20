package tangma

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/files"
	"tangbao/internal/memory"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tools"
)

type scriptedTool struct {
	name string
	run  func(context.Context, json.RawMessage) (string, error)
}

func (t scriptedTool) Name() string            { return t.name }
func (t scriptedTool) Description() string     { return t.name }
func (t scriptedTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t scriptedTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	return t.run(ctx, input)
}

type scriptedProvider struct {
	mu     sync.Mutex
	calls  [][]agent.Message
	rounds []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error)
}

func (p *scriptedProvider) Complete(ctx context.Context, messages []agent.Message, specs []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	p.mu.Lock()
	idx := len(p.calls)
	cp := append([]agent.Message(nil), messages...)
	p.calls = append(p.calls, cp)
	fn := p.rounds[idx]
	p.mu.Unlock()
	return fn(ctx, cp, specs, emit)
}

// TestDualTrackLiveContextAndInject verifies LiveWorkingContext read-only sensing
// and SteerInject at the safe point after tool results.
func TestDualTrackLiveContextAndInject(t *testing.T) {
	dir := t.TempDir()
	inTool := make(chan struct{})
	releaseTool := make(chan struct{})

	reg := &agent.Registry{}
	if err := reg.Register(scriptedTool{
		name: "work",
		run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			close(inTool)
			select {
			case <-releaseTool:
				return "tool-ok", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		},
	}); err != nil {
		t.Fatal(err)
	}

	provider := &scriptedProvider{
		rounds: []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error){
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "working"})
				return []agent.ToolCall{{ID: "call-1", Name: "work", Input: json.RawMessage(`{}`)}}, nil
			},
			func(_ context.Context, msgs []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "after-inject"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
		},
	}

	svc := NewService(Deps{StateDir: dir})
	a := &agent.Session{Provider: provider, Tools: reg}
	if err := svc.Register("tab-inject", StartedSession{Agent: a}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var steered []events.RunSteered
	done := make(chan error, 1)
	go func() {
		done <- svc.Send("tab-inject", "initial goal", nil, Deps{
			StateDir: dir,
			Emit: func(_ string, ev events.Event) {
				if s, ok := ev.Payload.(events.RunSteered); ok {
					mu.Lock()
					steered = append(steered, s)
					mu.Unlock()
				}
			},
		})
	}()

	<-inTool
	live, err := svc.LiveContext("tab-inject")
	if err != nil {
		t.Fatal(err)
	}
	if live.Phase != "deep" || live.Goal != "initial goal" || live.AssistantText != "working" || live.ToolName != "work" || live.RunID == "" {
		t.Fatalf("unexpected LiveWorkingContext = %+v", live)
	}
	// Mutating the returned copy must not affect the coordinator.
	live.Phase = "corrupted"
	if check, _ := svc.LiveContext("tab-inject"); check.Phase != "deep" {
		t.Fatalf("LiveContext not detached: %+v", check)
	}

	if err := svc.Steer("tab-inject", events.SteerInject, "injected note", nil); err != nil {
		t.Fatal(err)
	}
	close(releaseTool)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(steered) != 1 || steered[0].Mode != events.SteerInject || steered[0].Text != "injected note" {
		t.Fatalf("steered events = %+v", steered)
	}
	if len(provider.calls) != 2 {
		t.Fatalf("rounds = %d, want 2", len(provider.calls))
	}
	second := provider.calls[1]
	// Safe point: injected user message must appear AFTER the tool result.
	if len(second) < 4 || second[len(second)-2].Role != "tool" || second[len(second)-1].Role != "user" || second[len(second)-1].Content != "injected note" {
		t.Fatalf("injected message placed before tool result: %+v", second)
	}
}

// TestDualTrackPivotClosesInterruptedAndContinues verifies SteerPivot cancels
// the active Deep step via stepCancel(errPivot), lets completeInterrupted close
// the orphaned tool call legally, and runs the replacement step.
func TestDualTrackPivotClosesInterruptedAndContinues(t *testing.T) {
	dir := t.TempDir()
	path, err := SessionPath(dir, "tab-pivot")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}

	inTool := make(chan struct{})
	reg := &agent.Registry{}
	if err := reg.Register(scriptedTool{
		name: "slow",
		run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			close(inTool)
			<-ctx.Done()
			return "", ctx.Err()
		},
	}); err != nil {
		t.Fatal(err)
	}

	provider := &scriptedProvider{
		rounds: []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error){
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, _ func(agent.Frame) error) ([]agent.ToolCall, error) {
				return []agent.ToolCall{{ID: "call-slow", Name: "slow", Input: json.RawMessage(`{}`)}}, nil
			},
			func(_ context.Context, msgs []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "pivoted ok"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
		},
	}

	svc := NewService(Deps{StateDir: dir})
	a := &agent.Session{
		Provider: provider,
		Tools:    reg,
		Append:   func(m agent.Message) error { return AppendMessage(path, m) },
	}
	if err := svc.Register("tab-pivot", StartedSession{Agent: a, path: path}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var evs []events.Event
	done := make(chan error, 1)
	go func() {
		done <- svc.Send("tab-pivot", "old goal", nil, Deps{
			StateDir: dir,
			Emit: func(_ string, ev events.Event) {
				mu.Lock()
				evs = append(evs, ev)
				mu.Unlock()
			},
		})
	}()

	<-inTool
	if err := svc.SteerMessage("tab-pivot", events.SteerPivot, agent.Message{Content: "new pivot goal", MsgID: "pivot-msg-id"}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("pivot send err = %v", err)
	}

	if len(provider.calls) != 2 {
		t.Fatalf("rounds = %d, want 2", len(provider.calls))
	}
	// Interrupted tool call must be legally closed with "Tool interrupted:" before the pivot user turn.
	second := provider.calls[1]
	var closedTool, pivotUser bool
	for _, m := range second {
		if m.Role == "tool" && m.ToolCallID == "call-slow" && strings.HasPrefix(m.Content, "Tool interrupted:") {
			closedTool = true
		}
		if m.Role == "user" && m.Content == "new pivot goal" {
			pivotUser = true
		}
	}
	if !closedTool || !pivotUser {
		t.Fatalf("pivot history missing closed tool or pivot prompt: %+v", second)
	}

	records, malformed, err := sessionlog.Read(path)
	if err != nil || malformed != 0 {
		t.Fatalf("journal read: %v, malformed=%d", err, malformed)
	}
	if len(records) < 5 {
		t.Fatalf("expected persisted interrupted closure + pivot turn, got %d records", len(records))
	}

	mu.Lock()
	defer mu.Unlock()
	last := evs[len(evs)-1]
	finished, ok := last.Payload.(events.RunFinished)
	if !ok || finished.Status != events.RunStatusCompleted {
		t.Fatalf("terminal event = %+v, want completed", last)
	}
	sawPivot := false
	for _, ev := range evs {
		if s, ok := ev.Payload.(events.RunSteered); ok && s.Mode == events.SteerPivot && s.Text == "new pivot goal" && s.MessageID == "pivot-msg-id" {
			sawPivot = true
		}
	}
	if !sawPivot {
		t.Fatalf("missing RunSteered pivot event with MessageID: %+v", evs)
	}
}

// TestDualTrackFinishingFollowup verifies that during the finishing phase
// (after PendingMessages(true) returns empty), SteerInject/SteerPivot safely
// degrades to SteerFollowup and executes as the next step without message loss.
func TestDualTrackFinishingFollowup(t *testing.T) {
	dir := t.TempDir()
	inFinish := make(chan struct{})
	releaseFinish := make(chan struct{})

	var round atomic.Int32
	provider := &scriptedProvider{
		rounds: []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error){
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
			func(_ context.Context, msgs []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "followup-reply"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
		},
	}

	svc := NewService(Deps{StateDir: dir})
	a := &agent.Session{Provider: provider, Tools: &agent.Registry{}}
	if err := svc.Register("tab-finish", StartedSession{Agent: a}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var steered []events.RunSteered
	done := make(chan error, 1)
	go func() {
		done <- svc.Send("tab-finish", "first", nil, Deps{
			StateDir: dir,
			Emit: func(_ string, ev events.Event) {
				if _, ok := ev.Payload.(events.ContextEstimated); ok && round.Add(1) == 1 {
					// At this point agent.Run has returned FrameDone -> PendingMessages(true)
					// has already transitioned Coordinator.live.Phase to "finishing", while
					// accepting is still true until turn.go locks and checks session.next!
					close(inFinish)
					<-releaseFinish
				}
				if s, ok := ev.Payload.(events.RunSteered); ok {
					mu.Lock()
					steered = append(steered, s)
					mu.Unlock()
				}
			},
		})
	}()

	select {
	case <-inFinish:
	case <-time.After(5 * time.Second):
		t.Fatal("did not reach finishing window")
	}

	live, err := svc.LiveContext("tab-finish")
	if err != nil || live.Phase != "finishing" {
		close(releaseFinish)
		t.Fatalf("expected finishing phase, got %+v, %v", live, err)
	}
	// Inject during finishing must degrade to SteerFollowup and keep MessageID.
	if err := svc.SteerMessage("tab-finish", events.SteerInject, agent.Message{Content: "late followup", MsgID: "followup-msg-id"}); err != nil {
		close(releaseFinish)
		t.Fatal(err)
	}
	close(releaseFinish)

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(steered) != 1 || steered[0].Mode != events.SteerFollowup || steered[0].Text != "late followup" || steered[0].MessageID != "followup-msg-id" {
		t.Fatalf("expected degraded SteerFollowup with MessageID, got %+v", steered)
	}
	if len(provider.calls) != 2 || provider.calls[1][len(provider.calls[1])-1].Content != "late followup" {
		t.Fatalf("followup step not executed: %+v", provider.calls)
	}
}

type blockingWriteFiles struct {
	files.Service
	active  atomic.Int32
	overlap atomic.Bool
	entered chan struct{}
	once    sync.Once
	release chan struct{}
}

func (b *blockingWriteFiles) WriteFileText(path, content string) error {
	if b.active.Add(1) > 1 {
		b.overlap.Store(true)
	}
	b.once.Do(func() {
		close(b.entered)
		<-b.release
	})
	defer b.active.Add(-1)
	return b.Service.WriteFileText(path, content)
}

// TestSharedWorkspaceWriteLockSerializesCompanionWrites verifies that two concurrent
// Companion sessions sharing a workspace root serialize their write mutations through
// Service.writes.
func TestSharedWorkspaceWriteLockSerializesCompanionWrites(t *testing.T) {
	dir := t.TempDir()
	workspaceRoot := t.TempDir()
	mem, err := memory.Open(dir, nil, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()

	for _, slug := range []string{"companion-a", "companion-b"} {
		if err := os.MkdirAll(filepath.Join(dir, "companions", slug), 0700); err != nil {
			t.Fatal(err)
		}
		persona := "---\nname: " + slug + "\npermission_mode: bypassPermissions\nworkspace_roots: [" + workspaceRoot + "]\n---\n"
		if err := os.WriteFile(filepath.Join(dir, "companions", slug, "persona.md"), []byte(persona), 0600); err != nil {
			t.Fatal(err)
		}
	}

	bwf := &blockingWriteFiles{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}

	svc := NewService(Deps{StateDir: dir, Memory: mem})
	makeStartDeps := func(filename, content string) StartDeps {
		return StartDeps{
			StateDir:            dir,
			SettingsAvailable:   true,
			ResolveProjectPath:  func(string) (string, error) { return "", nil },
			ProjectInstructions: func(string) (string, error) { return "", nil },
			GlobalInstructions:  func() (string, error) { return "", nil },
			Resources:           func(string) (any, error) { return nil, nil },
			ComposePrompt:       func(_, _ string, _ []string, _ any) string { return "prompt" },
			Provider: func(string) (ProviderConfig, error) {
				return ProviderConfig{Kind: "custom", BaseURL: "https://x.invalid", APIKey: "k", Model: "m"}, nil
			},
			WorkspaceTools: func(root string, ws tools.Workspace) (*agent.Registry, error) {
				return tools.NewWorkspaceRegistry(root, ws, bwf, nil, nil, nil, nil, nil)
			},
			NewProvider: func(_ ProviderConfig, _ string) agent.Provider {
				input, _ := json.Marshal(map[string]string{"path": filename, "content": content})
				return &scriptedProvider{
					rounds: []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error){
						func(_ context.Context, _ []agent.Message, _ []agent.Spec, _ func(agent.Frame) error) ([]agent.ToolCall, error) {
							return []agent.ToolCall{{ID: "w1", Name: "write", Input: input}}, nil
						},
						func(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
							_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "done"})
							return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
						},
					},
				}
			},
		}
	}

	tabA, err := MainTabID("companion-a")
	if err != nil {
		t.Fatal(err)
	}
	tabB, err := MainTabID("companion-b")
	if err != nil {
		t.Fatal(err)
	}
	startedA, err := svc.StartWithDeps(tabA, "", "p1", "m", makeStartDeps("a.txt", "from-a"))
	if err != nil {
		t.Fatal(err)
	}
	startedB, err := svc.StartWithDeps(tabB, "", "p1", "m", makeStartDeps("b.txt", "from-b"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Register(tabA, startedA); err != nil {
		t.Fatal(err)
	}
	if err := svc.Register(tabB, startedB); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs <- svc.Send(tabA, "write a", nil, Deps{StateDir: dir})
	}()
	<-bwf.entered
	go func() {
		defer wg.Done()
		errs <- svc.Send(tabB, "write b", nil, Deps{StateDir: dir})
	}()

	time.Sleep(40 * time.Millisecond)
	close(bwf.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if bwf.overlap.Load() {
		t.Fatal("concurrent workspace writes were not serialized by WorkspaceWrites")
	}
	for name, want := range map[string]string{"a.txt": "from-a", "b.txt": "from-b"} {
		data, err := os.ReadFile(filepath.Join(workspaceRoot, name))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v", name, data, err)
		}
	}
	_ = reflect.DeepEqual // keep import parity if needed
}

func TestNextTurnRunIDUniqueness(t *testing.T) {
	fixed := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	const workers = 32
	const perWorker = 64
	ids := make(chan string, workers*perWorker)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				ids <- nextTurnRunID(fixed)
			}
		}()
	}
	wg.Wait()
	close(ids)

	seen := make(map[string]struct{}, workers*perWorker)
	for id := range ids {
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate turn runID generated: %q", id)
		}
		seen[id] = struct{}{}
	}
	if len(seen) != workers*perWorker {
		t.Fatalf("got %d unique IDs, want %d", len(seen), workers*perWorker)
	}
}

func TestWaitForTriageHonorsContextCancellation(t *testing.T) {
	c := &Coordinator{}
	c.mu.Lock()
	_, done := c.enterTriageLocked()
	c.mu.Unlock()
	defer c.leaveTriage(done)

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- c.waitForTriage(ctx)
	}()

	time.Sleep(10 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waitForTriage error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitForTriage hung after context cancellation")
	}
}

func TestCoordinatorSeenMsgIDsBounded(t *testing.T) {
	c := &Coordinator{}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetSeenMsgIDsLocked("initial")

	total := maxSeenMsgIDs + 150
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("msg-%d", i)
		if dup := c.markMsgIDSeenLocked(id); dup {
			t.Fatalf("unexpected duplicate for %q", id)
		}
		if len(c.seenMsgIDs) > maxSeenMsgIDs {
			t.Fatalf("seenMsgIDs grew to %d > cap %d", len(c.seenMsgIDs), maxSeenMsgIDs)
		}
	}
	if !c.markMsgIDSeenLocked(fmt.Sprintf("msg-%d", total-1)) {
		t.Fatal("expected recent msgID to still be deduplicated")
	}
	if dup := c.markMsgIDSeenLocked("initial"); dup {
		t.Fatal("expected evicted oldest msgID no longer retained")
	}
}
