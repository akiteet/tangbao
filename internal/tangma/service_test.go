package tangma

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/memory"
	"tangbao/internal/sessionlog"
	"testing"
	"time"
)

type testProvider struct{}
func (testProvider) Complete(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
    if err := emit(agent.Frame{Type:agent.FrameDelta, Text:"answer"}); err != nil { return nil, err }
    return nil, emit(agent.Frame{Type:agent.FrameDone, StopReason:"stop"})
}

func TestTurnPersistsTerminalStateAndEmitsDone(t *testing.T) {
    dir := t.TempDir()
    a := &agent.Session{Provider:testProvider{}, Tools:&agent.Registry{}}
    var received []events.Event
    svc := &Service{Deps: Deps{StateDir: dir, Emit: func(_ string, event events.Event) {
        received = append(received, event)
    }}}
    if err := svc.Register("tab", StartedSession{Agent:a}); err != nil { t.Fatal(err) }
    if err := svc.Send("tab", "hello", nil, svc.Deps); err != nil { t.Fatal(err) }
    if svc.Busy("tab") { t.Fatal("turn remains busy") }
    if len(received) == 0 { t.Fatal("missing terminal event") }
    ended, ok := received[len(received)-1].Payload.(events.RunFinished)
    if !ok || ended.Status != events.RunStatusCompleted || ended.StopReason != events.StopReasonStop {
        t.Fatalf("terminal event = %+v", received[len(received)-1])
    }
    path, err := SessionPath(dir, "tab"); if err != nil { t.Fatal(err) }
    data, err := os.ReadFile(path+".run.json"); if err != nil { t.Fatal(err) }
    run, err := DecodeRunState(data); if err != nil || run.Status != "completed" { t.Fatalf("run=%#v err=%v", run, err) }
}

func TestConfigureContextSettings(t *testing.T) {
    session := &agent.Session{}
    svc := &Service{Deps:Deps{LoadContextSettings:func(_, _ string)(ContextSettings,error){ return ContextSettings{Values:map[string]any{"maxToolIterations":float64(12), "autoCompactEnabled":false, "reasoningEffort":"medium"}, ContextWindow:200000}, nil }}}
    var effort string
    if err := svc.ConfigureContext(session,"p","m",func(s string){effort=s}); err != nil { t.Fatal(err) }
    if session.ContextWindow != 200000 || session.MaxToolIterations != 12 || session.AutoCompactThreshold != 0 || effort != "medium" { t.Fatalf("session=%#v effort=%q",session,effort) }
}
func TestInjectionAndCancellation(t *testing.T) {
    a := &agent.Session{}
    svc := NewService(Deps{})
    if err := svc.Register("tab", StartedSession{Agent:a}); err != nil { t.Fatal(err) }
    state, err := svc.session("tab"); if err != nil { t.Fatal(err) }
    if err := svc.Inject("tab","hello",nil); err == nil { t.Fatal("injection accepted outside a turn") }
    ctx, cancelFunc := context.WithCancel(context.Background())
    state.cancel, state.running, state.accepting = cancelFunc, true, true
    images := []string{"image"}
    if err := svc.Inject("tab","hello",images); err != nil { t.Fatal(err) }
    images[0] = "changed"
    if len(state.pending) != 1 || state.pending[0].Images[0] != "image" { t.Fatalf("pending=%#v",state.pending) }
    if err := svc.Cancel("tab"); err != nil { t.Fatal(err) }
    if ctx.Err() == nil || state.accepting || state.cancelSource != "user" { t.Fatalf("cancel did not settle admission: %v %v %q",ctx.Err(),state.accepting,state.cancelSource) }
    if err := svc.Inject("tab","later",nil); err == nil { t.Fatal("injection accepted after cancellation") }
}

type captureProvider struct {
	lastMessages []agent.Message
	summaryJSON  string
}

func (p *captureProvider) Complete(_ context.Context, messages []agent.Message, tools []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	if len(tools) == 0 && p.summaryJSON != "" && len(messages) == 2 && strings.Contains(messages[0].Content, "durable_memories") {
		if err := emit(agent.Frame{Type: agent.FrameDelta, Text: p.summaryJSON}); err != nil {
			return nil, err
		}
		return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
	}
	p.lastMessages = append([]agent.Message(nil), messages...)
	if err := emit(agent.Frame{Type: agent.FrameDelta, Text: "ok"}); err != nil {
		return nil, err
	}
	return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
}

func TestMuseMemoryPipelineAutoRecallFlushAndContextHealth(t *testing.T) {
	dir := t.TempDir()
	eng, err := memory.Open(dir, nil, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	memSess, err := eng.StartSession("tangbao", memory.SessionKindCompanion, "main.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memSess.LogPath(), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := memSess.Remember(memory.RememberRequest{Target: memory.TargetUser, Text: "Likes minimal UI"}); err != nil {
		t.Fatal(err)
	}
	if _, err := memSess.Remember(memory.RememberRequest{Topic: "release-checklist", Text: "# Release Checklist\n\nAlways verify Windows MSI signing before tagging."}); err != nil {
		t.Fatal(err)
	}
	if err := memSess.RefreshSnapshot(); err != nil {
		t.Fatal(err)
	}

	prov := &captureProvider{
		summaryJSON: `{"summary":"Discussed MSI release steps.","pinned_facts":["sign MSI"],"durable_memories":[{"text":"Use signtool for Windows MSI builds","target":"companion","topic":"release-checklist"},{"text":"User prefers terse status updates","target":"user"}]}`,
	}
	a := &agent.Session{Provider: prov, Tools: &agent.Registry{}, ContextWindow: 128000}
	svc := NewService(Deps{StateDir: dir, Memory: eng})
	tabID := "companion:tangbao:main"
	if err := svc.Register(tabID, StartedSession{
		Agent: a, Prompt: "You are Tangbao, a helpful coding assistant.", companion: "tangbao", chat: "main", memory: memSess, path: memSess.LogPath(),
	}); err != nil {
		t.Fatal(err)
	}

	// L1 FrozenMemory should expose USER.md and the clean Available Memory Topics index.
	if !strings.Contains(a.FrozenMemory, "## USER (USER.md)") || !strings.Contains(a.FrozenMemory, "release-checklist") {
		t.Fatalf("unexpected L1 FrozenMemory: %q", a.FrozenMemory)
	}

	// Sending a turn should auto-recall the relevant topic into L4 DynamicContext.
	if err := svc.Send(tabID, "What is our Windows MSI signing checklist?", nil, svc.Deps); err != nil {
		t.Fatal(err)
	}
	if len(prov.lastMessages) == 0 || !strings.Contains(prov.lastMessages[len(prov.lastMessages)-1].Content, "Always verify Windows MSI signing") {
		t.Fatalf("expected L4 auto-recalled topic at tail of model request, got %+v", prov.lastMessages)
	}

	health := svc.ContextHealth(tabID)
	if !health.Active || health.CompanionSlug != "tangbao" || len(health.RecalledTopics) != 1 || health.RecalledTopics[0] != "Release Checklist" {
		t.Fatalf("unexpected ContextHealth after recall: %+v", health)
	}
	if health.Breakdown.SystemTokens == 0 || health.Breakdown.MemoryTokens == 0 || health.Breakdown.DynamicTokens == 0 {
		t.Fatalf("expected non-zero system, memory and dynamic tokens in breakdown: %+v", health.Breakdown)
	}

	// Accumulate 7 completed turns so manual CompactSession(ctx, tabID, nil) compacts & flushes durable memories.
	for i := range 7 {
		a.Messages = append(a.Messages,
			agent.Message{Role: "user", Content: "turn " + string(rune('a'+i))},
			agent.Message{Role: "assistant", Content: "reply " + string(rune('a'+i))},
		)
	}
	if err := svc.CompactSession(context.Background(), tabID, nil); err != nil {
		t.Fatal(err)
	}

	healthAfter := svc.ContextHealth(tabID)
	if healthAfter.LastFlushCount != 2 || healthAfter.LastCompactedAt.IsZero() || healthAfter.Breakdown.CompactionCount != 1 {
		t.Fatalf("unexpected ContextHealth after compact+flush: %+v", healthAfter)
	}
	if !strings.Contains(a.FrozenMemory, "User prefers terse status updates") {
		t.Fatalf("expected flushed USER.md memory to refresh into L1 FrozenMemory: %q", a.FrozenMemory)
	}

	// Manual disk edit followed by RefreshSessionMemory updates L1 FrozenMemory.
	memFile := filepath.Join(dir, "companions", "tangbao", "MEMORY.md")
	if err := os.WriteFile(memFile, []byte("- [B9] Manually edited core memory\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := svc.RefreshSessionMemory(tabID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.FrozenMemory, "Manually edited core memory") {
		t.Fatalf("RefreshSessionMemory did not reload MEMORY.md: %q", a.FrozenMemory)
	}
}

func TestColdContextHealthAndColdCompactConsolidation(t *testing.T) {
	dir := t.TempDir()
	eng, err := memory.Open(dir, nil, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	memSess, err := eng.StartSession("tangbao", memory.SessionKindCompanion, "main.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memSess.LogPath(), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "companions", "tangbao", "persona.md"), []byte("---\nname: 糖包\n---\n你是糖包，温暖简洁。\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Persist a prior compacted session journal with 1 epoch and pinned facts, WITHOUT registering it.
	cut := 2
	for _, msg := range []agent.Message{
		{Role: "user", Content: "old question"},
		{Role: "assistant", Content: "old answer"},
		{Role: "system", Name: agent.ContextSummaryName, Epoch: 1, RangeStart: 1, RangeEnd: 2, SummaryAt: &cut,
			Content: "Epoch #1 [msg #1..#2]\nBuilt pelican SVG animation.", PinnedFacts: []string{"用户偏好简洁中文回答", "输出目录在 E:\\Tang"}},
		{Role: "user", Content: "export as gif"},
		{Role: "assistant", Content: "done exporting pelican-bike.gif"},
	} {
		if err := AppendMessage(memSess.LogPath(), msg); err != nil {
			t.Fatal(err)
		}
	}

	svc := NewService(Deps{
		StateDir: dir,
		Memory:   eng,
		Start: StartDeps{
			// Default install has empty GlobalInstructions; SOUL persona alone must still populate SystemTokens!
			GlobalInstructions: func() (string, error) { return "", nil },
		},
		LoadContextSettings: func(_, _ string) (ContextSettings, error) {
			return ContextSettings{ContextWindow: 1000000}, nil
		},
	})
	tabID := "companion:tangbao:main"

	// Cold ContextHealth must hydrate real counts & tokens from disk instead of all 0s,
	// and attribute SOUL persona tokens to SystemTokens even with empty GlobalInstructions.
	health := svc.ContextHealth(tabID)
	if health.Breakdown.Window != 1000000 {
		t.Fatalf("expected cold Window=1000000, got %+v", health.Breakdown)
	}
	if health.Breakdown.SystemTokens == 0 || health.Breakdown.SummaryTokens == 0 || health.Breakdown.LiveMessageTokens == 0 {
		t.Fatalf("expected non-zero cold system/summary/live tokens, got %+v", health.Breakdown)
	}
	if health.Breakdown.MemoryTokens != 0 {
		t.Fatalf("expected empty USER.md/MEMORY.md to yield 0 MemoryTokens before distillation, got %+v", health.Breakdown)
	}
	if health.Breakdown.CompactionCount != 1 || health.Breakdown.PinnedFactCount != 2 || health.Breakdown.LiveMessages != 2 {
		t.Fatalf("unexpected cold compaction/message counts: %+v", health.Breakdown)
	}

	// Clicking CompactSession on a cold session must still distill durable memories into MEMORY.md / USER.md!
	if err := svc.CompactSession(context.Background(), tabID, nil); err != nil {
		t.Fatalf("cold CompactSession failed: %v", err)
	}
	stats, err := eng.Stats("tangbao")
	if err != nil {
		t.Fatal(err)
	}
	if stats.UserEntries+stats.MemoryEntries < 2 {
		t.Fatalf("expected cold CompactSession to distill pinned facts into USER.md/MEMORY.md, got stats=%+v", stats)
	}
}

type blockingCompactProvider struct {
	entered chan struct{}
	release chan struct{}
}

func (p *blockingCompactProvider) Complete(ctx context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	select {
	case <-p.entered:
	default:
		close(p.entered)
	}
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := emit(agent.Frame{Type: agent.FrameDelta, Text: `{"summary":"compacted","pinned_facts":[],"durable_memories":[]}`}); err != nil {
		return nil, err
	}
	return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
}

func TestContextHealthDoesNotBlockDuringCompactSession(t *testing.T) {
	prov := &blockingCompactProvider{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	a := &agent.Session{Provider: prov, Tools: &agent.Registry{}, ContextWindow: 128000}
	for i := range 7 {
		a.Messages = append(a.Messages,
			agent.Message{Role: "user", Content: "question " + string(rune('a'+i))},
			agent.Message{Role: "assistant", Content: "answer " + string(rune('a'+i))},
		)
	}
	svc := NewService(Deps{StateDir: t.TempDir()})
	tabID := "companion:tangbao:main"
	if err := svc.Register(tabID, StartedSession{
		Agent: a, Prompt: "You are Tangbao.", companion: "tangbao", chat: "main",
	}); err != nil {
		t.Fatal(err)
	}

	before := svc.ContextHealth(tabID)
	if before.Busy || before.Breakdown.TotalTokens == 0 {
		t.Fatalf("expected idle non-zero baseline health, got %+v", before)
	}

	compactDone := make(chan error, 1)
	go func() {
		compactDone <- svc.CompactSession(context.Background(), tabID, nil)
	}()

	select {
	case <-prov.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("CompactSession never entered provider")
	}

	// ContextHealth must return immediately without blocking on session.mu or racing agent slices.
	healthCh := make(chan SessionContextHealth, 1)
	go func() {
		healthCh <- svc.ContextHealth(tabID)
	}()
	select {
	case during := <-healthCh:
		if !during.Busy || !during.Active {
			t.Fatalf("expected Busy=true Active=true during compaction, got %+v", during)
		}
		if during.Breakdown.TotalTokens != before.Breakdown.TotalTokens {
			t.Fatalf("expected cached breakdown during compaction (%d), got %d", before.Breakdown.TotalTokens, during.Breakdown.TotalTokens)
		}
	case <-time.After(500 * time.Millisecond):
		close(prov.release)
		t.Fatal("ContextHealth deadlocked/blocked while CompactSession was running")
	}

	if !svc.Busy(tabID) {
		close(prov.release)
		t.Fatal("expected Busy(tabID) == true during CompactSession")
	}
	if err := svc.CompactSession(context.Background(), tabID, nil); err == nil {
		close(prov.release)
		t.Fatal("expected concurrent CompactSession to fail with busy error")
	}

	close(prov.release)
	select {
	case err := <-compactDone:
		if err != nil {
			t.Fatalf("CompactSession failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("CompactSession did not finish after release")
	}

	after := svc.ContextHealth(tabID)
	if after.Busy || after.Breakdown.CompactionCount != 1 {
		t.Fatalf("unexpected health after compaction: %+v", after)
	}
}

func TestServiceReasoningEffortSetterAndConfigureTurn(t *testing.T) {
	svc := NewService(Deps{
		LoadContextSettings: func(_, _ string) (ContextSettings, error) {
			return ContextSettings{
				Values:        map[string]any{"reasoningEffort": "low"},
				ContextWindow: 128000,
			}, nil
		},
	})
	if got := svc.ReasoningEffort(); got != "" {
		t.Fatalf("initial ReasoningEffort() = %q, want empty", got)
	}
	prov := &Provider{Model: "m"}
	a := &agent.Session{Provider: prov, Tools: &agent.Registry{}}
	if err := svc.Register("tab-1", StartedSession{Agent: a, ProviderID: "p", Model: "m"}); err != nil {
		t.Fatal(err)
	}

	// Before SetReasoningEffort is called, ConfigureTurn falls back to settings ("low").
	if err := svc.ConfigureTurn("tab-1", svc.Deps); err != nil {
		t.Fatal(err)
	}
	if prov.ReasoningEffort != "low" {
		t.Fatalf("fallback ReasoningEffort = %q, want low", prov.ReasoningEffort)
	}

	// Explicit SetReasoningEffort takes effect on subsequent ConfigureTurn calls and overrides fallback.
	svc.SetReasoningEffort("HIGH")
	if got := svc.ReasoningEffort(); got != "high" {
		t.Fatalf("ReasoningEffort() = %q, want high", got)
	}
	if err := svc.ConfigureTurn("tab-1", svc.Deps); err != nil {
		t.Fatal(err)
	}
	if prov.ReasoningEffort != "high" {
		t.Fatalf("provider ReasoningEffort = %q, want high", prov.ReasoningEffort)
	}

	// Invalid value normalizes to "" (default) and clears effort.
	svc.SetReasoningEffort("ultra")
	if got := svc.ReasoningEffort(); got != "" {
		t.Fatalf("ReasoningEffort(invalid) = %q, want empty", got)
	}
	if err := svc.ConfigureTurn("tab-1", svc.Deps); err != nil {
		t.Fatal(err)
	}
	if prov.ReasoningEffort != "" {
		t.Fatalf("provider ReasoningEffort after reset = %q, want empty", prov.ReasoningEffort)
	}

	svc.SetReasoningEffort("medium")
	if got := svc.ReasoningEffort(); got != "medium" {
		t.Fatalf("ReasoningEffort() = %q, want medium", got)
	}

	// Per-Companion override isolates effort per Companion and respects model capabilities.
	provA := &Provider{Kind: "codex-oauth", Model: "gpt-6.2-sol"}
	provB := &Provider{Kind: "chat-completions", Model: "gpt-4o"}
	if err := svc.Register("companion:alpha:main", StartedSession{
		Agent: &agent.Session{Provider: provA, Tools: &agent.Registry{}},
		companion: "alpha", ProviderID: "codex", Model: "gpt-6.2-sol", reasoningEffort: "xhigh",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Register("companion:beta:main", StartedSession{
		Agent: &agent.Session{Provider: provB, Tools: &agent.Registry{}},
		companion: "beta", ProviderID: "openai", Model: "gpt-4o",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfigureTurn("companion:alpha:main", svc.Deps); err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfigureTurn("companion:beta:main", svc.Deps); err != nil {
		t.Fatal(err)
	}
	if provA.ReasoningEffort != "xhigh" {
		t.Fatalf("alpha ReasoningEffort = %q, want xhigh", provA.ReasoningEffort)
	}
	if provB.ReasoningEffort != "" {
		t.Fatalf("beta (gpt-4o) ReasoningEffort = %q, want empty", provB.ReasoningEffort)
	}
	svc.SetCompanionReasoningEffort("alpha", "minimal")
	if provA.ReasoningEffort != "low" {
		t.Fatalf("alpha after SetCompanionReasoningEffort(minimal) = %q, want low", provA.ReasoningEffort)
	}
	svc.SetCompanionReasoningEffort("alpha", "medium")
	if provA.ReasoningEffort != "medium" {
		t.Fatalf("alpha after SetCompanionReasoningEffort(medium) = %q, want medium", provA.ReasoningEffort)
	}
}

func TestAccumulateSessionUsageLastTurnAndSetPendingRoundUsage(t *testing.T) {
	records := []sessionlog.Record{
		{Message: agent.Message{Role: "user", Content: "turn 1"}},
		{
			Message:      agent.Message{Role: "assistant", Content: "ok 1"},
			InputTokens:  1000,
			OutputTokens: 100,
			Usage:        &sessionlog.UsageDetail{CacheRead: 200, CacheWrite: 500, ContextUsed: 1000, ContextWindow: 128000},
		},
		{Message: agent.Message{Role: "user", Content: "turn 2"}},
		{
			Message:      agent.Message{Role: "assistant", Content: "step 2a"},
			InputTokens:  1100,
			OutputTokens: 50,
			Usage:        &sessionlog.UsageDetail{CacheRead: 950, CacheWrite: 50, ContextUsed: 1100, ContextWindow: 128000},
		},
		{
			Message:      agent.Message{Role: "assistant", Content: "step 2b"},
			InputTokens:  1200,
			OutputTokens: 80,
			Usage:        &sessionlog.UsageDetail{CacheRead: 1100, CacheWrite: 20, ContextUsed: 1200, ContextWindow: 128000},
		},
	}
	stats := AccumulateSessionUsage(records)
	if !stats.HasLastCacheData {
		t.Fatal("expected HasLastCacheData to be true")
	}
	// Turn 2 sums two assistant rounds: uncached=(1100-1000)+(1200-1120)=180, cr=950+1100=2050, cw=50+20=70.
	if stats.LastInputTokens != 180 || stats.LastCacheReadTokens != 2050 || stats.LastCacheWriteTokens != 70 {
		t.Fatalf("unexpected last turn stats: %+v", stats)
	}
	// Cumulative includes turn 1 (300/200/500) + turn 2 (180/2050/70) = 480/2250/570.
	if stats.InputTokens != 480 || stats.CacheReadTokens != 2250 || stats.CacheWriteTokens != 570 {
		t.Fatalf("unexpected cumulative stats: %+v", stats)
	}

	svc := NewService(Deps{})
	a := &agent.Session{Provider: testProvider{}, Tools: &agent.Registry{}}
	if err := svc.Register("tab-usage", StartedSession{Agent: a, ProviderID: "p", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	sess := svc.sessions["tab-usage"]
	sess.setPendingRoundUsage(&agent.Usage{InputTokens: 100, CacheReadTokens: 80, CacheWriteTokens: 10})
	sess.setPendingRoundUsage(&agent.Usage{InputTokens: 120, CacheReadTokens: 100, CacheWriteTokens: 5})
	u := sess.pendingUsage
	if u == nil || u.CacheReadTokens != 180 || u.CacheWriteTokens != 15 {
		t.Fatalf("expected accumulated pendingUsage cr=180 cw=15, got %+v", u)
	}
}

func TestSessionCacheCoverageAndTotalUsage(t *testing.T) {
 unknown,zero:=90,0
 records:=[]sessionlog.Record{
  {Message:agent.Message{Role:"assistant"},InputTokens:100,Usage:&sessionlog.UsageDetail{CacheRead:75}},
  {Message:agent.Message{Role:"assistant"},InputTokens:30,Usage:&sessionlog.UsageDetail{UnreportedInput:&zero}},
  {Message:agent.Message{Role:"assistant"},InputTokens:100,Usage:&sessionlog.UsageDetail{CacheRead:5,UnreportedInput:&unknown}},
  {Message:agent.Message{Role:"user"}},
  {Message:agent.Message{Role:"assistant"},InputTokens:200,OutputTokens:10,Usage:&sessionlog.UsageDetail{}},
 }
 stats:=AccumulateSessionUsage(records)
 if stats.InputTokens!=60 || stats.CacheReadTokens!=80 || stats.TurnTokens!=210 || stats.HasLastCacheData{t.Fatalf("coverage=%+v",stats)}
}
