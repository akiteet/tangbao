package nativeui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/events"
	"tangbao/internal/git"
)

func TestAppEventCoalescing16msAndImmediateFlush(t *testing.T) {
	app := NewApp(Deps{})
	defer app.Close()

	var uiDispatches atomic.Int32
	var receivedMu sync.Mutex
	var received []events.Event
	doneCh := make(chan struct{}, 4)

	app.eventCoalesceWindow = 16 * time.Millisecond
	app.dispatchUI = func(fn func()) {
		uiDispatches.Add(1)
		fn()
	}
	app.AddEventHandler(func(ev events.Event) bool {
		receivedMu.Lock()
		received = append(received, ev)
		count := len(received)
		receivedMu.Unlock()
		if count == 100 {
			doneCh <- struct{}{}
		}
		if _, ok := ev.Payload.(events.RunFinished); ok {
			doneCh <- struct{}{}
		}
		return true
	})

	// Burst 100 streaming deltas -> should coalesce into far fewer UI dispatches (ideally 1).
	for i := 0; i < 100; i++ {
		app.onEvent(events.Event{
			SessionID: "sess-1",
			Payload:   events.TextDelta{Text: fmt.Sprintf("%d,", i)},
		})
	}

	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for coalesced batch; got %d events", len(received))
	}

	if d := uiDispatches.Load(); d > 3 {
		t.Fatalf("expected 100 deltas to coalesce into <=3 UI dispatches, got %d", d)
	}
	receivedMu.Lock()
	if len(received) != 100 {
		receivedMu.Unlock()
		t.Fatalf("expected 100 events delivered in order, got %d", len(received))
	}
	for i := 0; i < 100; i++ {
		td, ok := received[i].Payload.(events.TextDelta)
		if !ok || td.Text != fmt.Sprintf("%d,", i) {
			receivedMu.Unlock()
			t.Fatalf("event %d out of order: %#v", i, received[i].Payload)
		}
	}
	receivedMu.Unlock()

	// Immediate flush test: use a long coalesce window, enqueue deltas + RunFinished,
	// and verify RunFinished flushes immediately without waiting for the window.
	app.mu.Lock()
	app.eventCoalesceWindow = 2 * time.Second
	app.mu.Unlock()

	beforeDispatches := uiDispatches.Load()
	start := time.Now()
	app.onEvent(events.Event{SessionID: "sess-1", Payload: events.TextDelta{Text: "tail"}})
	app.onEvent(events.Event{SessionID: "sess-1", Payload: events.RunFinished{Status: events.RunStatusCompleted}})

	select {
	case <-doneCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("RunFinished did not trigger immediate flush")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("expected immediate flush on RunFinished, took %v", elapsed)
	}
	if deltaDispatches := uiDispatches.Load() - beforeDispatches; deltaDispatches != 1 {
		t.Fatalf("expected delta+RunFinished to coalesce into 1 immediate UI dispatch, got %d", deltaDispatches)
	}
}

func TestAppEventCoalescingHeadlessSync(t *testing.T) {
	app := NewApp(Deps{})
	defer app.Close()

	got := 0
	app.AddEventHandler(func(ev events.Event) bool {
		got++
		return true
	})

	app.onEvent(events.Event{SessionID: "s1", Payload: events.TextDelta{Text: "a"}})
	app.onEvent(events.Event{SessionID: "s1", Payload: events.TextDelta{Text: "b"}})
	if got != 2 {
		t.Fatalf("headless mode must dispatch synchronously, got %d", got)
	}
}

func TestAppEventCoalescingCloseAndThreadSafetyNoRace(t *testing.T) {
	app := NewApp(Deps{})

	// Verify settings close hooks do not deadlock when re-entering App methods.
	hookRan := false
	app.AddSettingsCloseHook(func() {
		hookRan = true
		app.SetThemeObserver(func(string) {})
		_ = app.uiZoom()
	})
	app.SetSettingsOpen(true)
	app.SetSettingsOpen(false)
	if !hookRan {
		t.Fatal("expected settings close hook to run")
	}

	app.eventCoalesceWindow = 5 * time.Millisecond
	app.dispatchUI = func(fn func()) {
		go fn()
	}
	app.AddEventHandler(func(ev events.Event) bool { return true })

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				app.onEvent(events.Event{
					SessionID: "sess-race",
					Payload:   events.TextDelta{Text: "x"},
				})
				if i%10 == 0 {
					app.setUIZoom(1.1)
					_ = app.uiZoom()
					app.setChatWidth(cds.ChatWidthWide)
					_ = app.chatWidthMode()
					_ = app.applyAccentHex("#D97757", false)
					_ = app.accentColorValue()
					_ = app.accentColorHex()
					app.SetThemeObserver(func(string) {})
				}
			}
		}(g)
	}

	time.Sleep(10 * time.Millisecond)
	app.Close()
	app.Close() // idempotent
	wg.Wait()
}

func TestCodePerfStreamingBuilderAndToolOutputCap(t *testing.T) {
	app := NewApp(Deps{})
	defer app.Close()

	app.code.tasks = []codeTask{{
		ID:              "t1",
		TabID:           "s1",
		ActiveSessionID: "s1",
	}}
	sess := app.ensureCodeSession("s1")

	app.onCodeEvent(events.Event{SessionID: "s1", Payload: events.RunStarted{}})
	for i := 0; i < 2000; i++ {
		app.onCodeEvent(events.Event{SessionID: "s1", Payload: events.TextDelta{Text: "ab"}})
	}
	for i := 0; i < 1000; i++ {
		app.onCodeEvent(events.Event{SessionID: "s1", Payload: events.ReasoningDelta{Text: "r"}})
	}

	var assistant *codeChatItem
	for _, it := range sess.items {
		if it.kind == codeItemAssistant {
			assistant = it
			break
		}
	}
	if assistant == nil {
		t.Fatal("expected assistant item")
	}
	if len(assistant.text) != 4000 {
		t.Fatalf("expected 4000 bytes of streamed text, got %d", len(assistant.text))
	}
	if len(assistant.thinking) != 1000 {
		t.Fatalf("expected 1000 bytes of streamed thinking, got %d", len(assistant.thinking))
	}

	// Stream >600 KiB of multi-byte UTF-8 tool output to verify cap & valid UTF-8 boundary.
	app.onCodeEvent(events.Event{
		SessionID: "s1",
		Payload: events.ToolStarted{
			ToolCallID: "call-1",
			ToolName:   "bash",
		},
	})
	chunk := strings.Repeat("日志", 512) // 3072 bytes per chunk
	for i := 0; i < 220; i++ {         // ~675 KiB total
		app.onCodeEvent(events.Event{
			SessionID: "s1",
			Payload: events.ToolOutput{
				ToolCallID: "call-1",
				ToolName:   "bash",
				Chunk:      chunk,
			},
		})
	}
	toolIt := app.findToolItem(sess, "call-1")
	if toolIt == nil {
		t.Fatal("expected tool item")
	}
	if !toolIt.toolOutputTruncated {
		t.Fatal("expected toolOutputTruncated to be true")
	}
	if !strings.HasSuffix(toolIt.toolOutput, codeToolOutputTruncatedNote) {
		t.Fatalf("expected truncation marker suffix, got tail %q", toolIt.toolOutput[len(toolIt.toolOutput)-40:])
	}
	if !utf8.ValidString(toolIt.toolOutput) {
		t.Fatal("truncated toolOutput must remain valid UTF-8")
	}
	maxExpected := maxCodeToolOutputBytes + len(codeToolOutputTruncatedNote)
	if len(toolIt.toolOutput) > maxExpected {
		t.Fatalf("toolOutput length %d exceeded cap %d", len(toolIt.toolOutput), maxExpected)
	}

	// Subsequent chunks after truncation must be ignored.
	lenAfterTrunc := len(toolIt.toolOutput)
	toolIt.appendToolOutput("extra-ignored")
	if len(toolIt.toolOutput) != lenAfterTrunc {
		t.Fatalf("expected chunks after truncation to be ignored, len grew %d -> %d", lenAfterTrunc, len(toolIt.toolOutput))
	}

	// setToolOutput resets truncation flag for smaller final output.
	toolIt.setToolOutput("final short output")
	if toolIt.toolOutputTruncated || toolIt.toolOutput != "final short output" {
		t.Fatalf("unexpected state after setToolOutput: truncated=%v text=%q", toolIt.toolOutputTruncated, toolIt.toolOutput)
	}
}

func TestRawDiffVirtualizedLinesPreSplitAndRender(t *testing.T) {
	var b strings.Builder
	b.WriteString("--- a/big.txt\n+++ b/big.txt\n@@ -1,5000 +1,5000 @@\n")
	for i := 0; i < 5000; i++ {
		if i%2 == 0 {
			b.WriteString(fmt.Sprintf("+added line %05d with some sample payload\n", i))
		} else {
			b.WriteString(fmt.Sprintf("-removed line %05d with some sample payload\n", i))
		}
	}
	raw := b.String()

	ds := &workspaceDiffState{
		showDiff:       true,
		diffProject:    "/tmp/repo",
		diffCheckedDir: "/tmp/repo",
		diffEntries:    []git.Entry{{Path: "big.txt", Status: "M"}},
		diffActivePath: "big.txt",
	}
	ds.syncDiffRawLines(raw)
	if len(ds.diffRawLines) != 5003 {
		t.Fatalf("expected 5003 pre-split raw diff lines, got %d", len(ds.diffRawLines))
	}
	firstPtr := &ds.diffRawLines[0]
	// Second sync with the same string must be a zero-allocation no-op.
	ds.syncDiffRawLines(raw)
	if &ds.diffRawLines[0] != firstPtr {
		t.Fatal("expected syncDiffRawLines to reuse pre-split slice without re-splitting")
	}

	// Render the virtualized raw diff fallback path (Old/New buffers nil, diffRaw non-empty).
	app := NewApp(Deps{})
	defer app.Close()
	ds.diffRaw = raw
	ds.diffParsedRaw = raw
	ds.diffState.Old = nil
	ds.diffState.New = nil
	ds.diffHasPatch = false

	tester := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := app.resolvePalette(c)
		c.SetTheme(cds.Theme(dark))
		ds.renderMainPane(app, c, pal, nil, "/tmp/repo", "empty", 300, 900, func(string) bool { return true })
	}, 900, 600)
	tester.Frame()

	// Verify resetDiff clears pre-split lines cleanly.
	ds.resetDiff()
	if len(ds.diffRawLines) != 0 || ds.diffRawLinesSrc != "" {
		t.Fatalf("expected resetDiff to clear diffRawLines, got len=%d", len(ds.diffRawLines))
	}
}

func TestCodePerfRunCodeHostAsyncTimeoutAndMode(t *testing.T) {
	// 1. Headless mode runs synchronously with a bounded deadline.
	headless := NewApp(Deps{})
	defer headless.Close()

	var sawDeadline bool
	var doneCalled bool
	headless.runCodeHostAsync(200*time.Millisecond, func(ctx context.Context) error {
		_, sawDeadline = ctx.Deadline()
		return nil
	}, func(err error) {
		doneCalled = err == nil
	})
	if !sawDeadline || !doneCalled {
		t.Fatalf("expected synchronous execution with deadline; sawDeadline=%v doneCalled=%v", sawDeadline, doneCalled)
	}

	// 2. Live UI mode runs work off the caller goroutine, enforces timeout, and marshals onDone via UI dispatch.
	live := NewApp(Deps{})
	defer live.Close()

	var uiCalled atomic.Bool
	live.dispatchUI = func(fn func()) {
		uiCalled.Store(true)
		fn()
	}

	errCh := make(chan error, 1)
	live.runCodeHostAsync(30*time.Millisecond, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}, func(err error) {
		errCh <- err
	})

	select {
	case err := <-errCh:
		if err != context.DeadlineExceeded {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async CodeHost timeout callback")
	}
	if !uiCalled.Load() {
		t.Fatal("expected onDone to be marshaled through UI dispatcher")
	}
}
