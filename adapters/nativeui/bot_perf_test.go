package nativeui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

func TestBotPerfLoadThreadMessagesSinglePassAndParity(t *testing.T) {
	app, th, _ := setupS3P5BotThread(t)
	path, err := app.resolveSessionPath(th.tabID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	todoEntries, err := json.Marshal([]map[string]string{
		{"text": "step 1", "status": "completed"},
		{"text": "step 2", "status": "in_progress"},
	})
	if err != nil {
		t.Fatal(err)
	}

	records := []sessionlog.Record{
		{
			Message: agent.Message{Role: "user", Content: "请排查性能问题", MsgID: "u-1"},
		},
		{
			Message: agent.Message{
				Role:      "assistant",
				Content:   "我先检查下状态。",
				Reasoning: "先看会话读取路径",
				MsgID:     "a-1",
				ToolCalls: []agent.ToolCall{{ID: "tc-1", Name: "todo", Input: json.RawMessage(`{"items":[]}`)}},
			},
			InputTokens:  120,
			OutputTokens: 30,
			Usage: &sessionlog.UsageDetail{
				CacheRead:     90,
				CacheWrite:    10,
				ContextUsed:   640,
				ContextWindow: 128000,
			},
			Widgets: []events.WidgetRef{{Kind: events.WidgetKindADETask, TaskID: "task-1", SessionID: "code-1"}},
		},
		{
			Message: agent.Message{Role: "tool", ToolCallID: "tc-1", ToolName: "todo", Content: string(todoEntries), MsgID: "t-1"},
		},
		{
			Message: agent.Message{Role: "system", Name: agent.ContextSummaryName, Content: "此前对话已压缩为上下文摘要"},
		},
		{
			ADEAction: &events.ADEActionRecord{
				Actor:     "demo",
				Kind:      "started",
				TaskID:    "task-1",
				SessionID: "code-1",
				Brief:     "任务已启动",
				At:        1700000000,
			},
		},
	}
	for _, rec := range records {
		if _, err := sessionlog.AppendRecordIndexed(path, rec); err != nil {
			t.Fatal(err)
		}
	}

	// Reference output from tangma.LoadSessionWithUsage + sessionlog.Read.
	refMsgs, refUsage, err := tangma.LoadSessionWithUsage(path)
	if err != nil {
		t.Fatal(err)
	}
	refRecords, _, err := sessionlog.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	refBotMsgs := convertSessionRecords(refRecords)

	th.loaded = false
	th.messages = nil
	th.plan = nil
	th.compactCount = 0
	th.contextTokens = 0
	th.contextWindow = 0
	th.inputTokens, th.cacheReadTokens, th.cacheWriteTokens, th.turnTokens = 0, 0, 0, 0
	app.loadThreadMessages(th)

	if !th.loaded || th.loading {
		t.Fatalf("expected loaded=true loading=false in headless mode, got loaded=%v loading=%v", th.loaded, th.loading)
	}
	if len(th.messages) != len(refBotMsgs) {
		t.Fatalf("messages len=%d, want %d", len(th.messages), len(refBotMsgs))
	}
	for i := range refBotMsgs {
		if th.messages[i].Role != refBotMsgs[i].Role || th.messages[i].Content != refBotMsgs[i].Content || th.messages[i].MsgID != refBotMsgs[i].MsgID {
			t.Fatalf("msg[%d] = %+v, want %+v", i, th.messages[i], refBotMsgs[i])
		}
	}
	if th.inputTokens != refUsage.InputTokens ||
		th.cacheReadTokens != refUsage.CacheReadTokens ||
		th.cacheWriteTokens != refUsage.CacheWriteTokens ||
		th.lastInputTokens != refUsage.LastInputTokens ||
		th.lastCacheReadTokens != refUsage.LastCacheReadTokens ||
		th.lastCacheWriteTokens != refUsage.LastCacheWriteTokens ||
		th.hasLastCache != refUsage.HasLastCacheData ||
		th.turnTokens != refUsage.TurnTokens ||
		th.contextTokens != refUsage.ContextUsed ||
		th.contextWindow != refUsage.ContextWindow {
		t.Fatalf("usage mismatch: got in=%d cr=%d cw=%d turn=%d ctx=%d/%d, ref=%+v",
			th.inputTokens, th.cacheReadTokens, th.cacheWriteTokens, th.turnTokens, th.contextTokens, th.contextWindow, refUsage)
	}
	if len(th.plan) != 2 || th.plan[0].Text != "step 1" || th.plan[1].Status != "in_progress" {
		t.Fatalf("unexpected restored plan: %+v", th.plan)
	}
	if th.compactCount != 1 {
		t.Fatalf("compactCount=%d, want 1 (refMsgs=%d)", th.compactCount, len(refMsgs))
	}

	// Verify malformed journal handling matches LoadSessionWithUsage (compact marker skipped when malformed > 0).
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{corrupt json line\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	thMalformed := &botThread{tabID: th.tabID}
	app.loadThreadMessages(thMalformed)
	if thMalformed.compactCount != 0 {
		t.Fatalf("expected compactCount=0 when malformed records exist (matching LoadSessionWithUsage), got %d", thMalformed.compactCount)
	}
	if len(thMalformed.messages) != len(refBotMsgs) {
		t.Fatalf("expected valid messages preserved despite malformed line: got %d, want %d", len(thMalformed.messages), len(refBotMsgs))
	}
}

func TestBotPerfRenderRowsCacheHitAndInvalidation(t *testing.T) {
	th := &botThread{
		tabID: "companion:demo:main",
		messages: []botMessage{
			{Role: "user", Content: "hi", MsgID: "u-1"},
			{Role: "assistant", Content: "round 1", MsgID: "a-1", Lane: events.LaneDeep},
			{Role: "assistant", Content: "round 2", MsgID: "a-2", Lane: events.LaneDeep},
		},
	}

	// Repeated frames without state changes reuse the exact cached slice (zero rebuild).
	rows1 := th.renderRowsFor(false)
	rows2 := th.renderRowsFor(false)
	if len(rows1) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(rows1))
	}
	if &rows1[0] != &rows2[0] {
		t.Fatal("expected repeated renderRowsFor calls to hit cache and return identical backing slice")
	}
	base1 := th.baseRenderRows()
	base2 := th.baseRenderRows()
	if &base1[0] != &base2[0] {
		t.Fatal("expected repeated baseRenderRows calls to reuse cached slice")
	}

	// Direct message append invalidates cache immediately even without manual rev bump.
	th.messages = append(th.messages, botMessage{Role: "user", Content: "next", MsgID: "u-2"})
	rows3 := th.renderRowsFor(false)
	if len(rows3) != 3 || rows3[2].kind != botRowUser {
		t.Fatalf("expected cache invalidation on message append, got %+v", rows3)
	}

	// Streaming state transition invalidates cache.
	th.running = true
	rows4 := th.renderRowsFor(false)
	if len(rows4) != 4 || !rows4[3].streaming {
		t.Fatalf("expected streaming row when running=true, got %+v", rows4)
	}
	rows5 := th.renderRowsFor(false)
	if &rows4[0] != &rows5[0] {
		t.Fatal("expected repeated streaming renderRowsFor calls to hit cache")
	}

	// Toggling showProcess when reasoning is paired with an aside reply flips Deep row visibility.
	th.appendStreamReasoning("hidden thoughts")
	th.pendingAsides = []botPendingAside{{
		userMsg: botMessage{Role: "user", Content: "/btw?", MsgID: "aside-1", Lane: events.LaneReflex},
		reply:   "answer",
		done:    true,
	}}
	rowsHidden := th.renderRowsFor(false)
	rowsShown := th.renderRowsFor(true)
	if len(rowsHidden) != 5 { // 3 base + 2 aside (Deep hidden)
		t.Fatalf("expected Deep streaming row suppressed with showProcess=false, got %d rows: %+v", len(rowsHidden), rowsHidden)
	}
	if len(rowsShown) != 6 { // 3 base + 1 Deep streaming + 2 aside
		t.Fatalf("expected Deep streaming row shown with showProcess=true, got %d rows: %+v", len(rowsShown), rowsShown)
	}

	// Modifying pendingAside state invalidates cache.
	th.pendingAsides[0].done = false
	rowsAsideStream := th.renderRowsFor(true)
	lastAside := rowsAsideStream[len(rowsAsideStream)-1]
	if lastAside.kind != botRowAsideReply || !lastAside.streaming {
		t.Fatalf("expected aside reply row streaming=true after mutation, got %+v", lastAside)
	}

	// Truncating messages invalidates cache.
	th.running = false
	th.resetStreamBuffers()
	th.pendingAsides = nil
	th.messages = th.messages[:1]
	rowsTrunc := th.renderRowsFor(false)
	if len(rowsTrunc) != 1 || rowsTrunc[0].kind != botRowUser {
		t.Fatalf("expected 1 user row after truncation, got %+v", rowsTrunc)
	}
}

func TestBotPerfStreamingBuilderO1AndReset(t *testing.T) {
	app, th, _ := setupS3P5BotThread(t)
	tabID := th.tabID

	// Turn 1: stream many reasoning and text deltas plus an aside reply (including slice growth).
	startEv := events.Runtime(events.RunStarted{Model: "m1"})
	startEv.SessionID = tabID
	startEv.RunID = "run-1"
	app.onBotEvent(startEv)

	var wantReasoning, wantText, wantAside strings.Builder
	for i := 0; i < 1200; i++ {
		chunk := fmt.Sprintf("r%d ", i)
		wantReasoning.WriteString(chunk)
		ev := events.Runtime(events.ReasoningDelta{Text: chunk, MessageID: "msg-1"})
		ev.SessionID = tabID
		ev.RunID = "run-1"
		app.onBotEvent(ev)
	}
	for i := 0; i < 2000; i++ {
		chunk := fmt.Sprintf("t%d ", i)
		wantText.WriteString(chunk)
		ev := events.Runtime(events.TextDelta{Text: chunk, MessageID: "msg-1"})
		ev.SessionID = tabID
		ev.RunID = "run-1"
		app.onBotEvent(ev)
	}

	// Add 2 pending asides so appending triggers slice copy/growth, verifying no Builder copy panic.
	th.pendingAsides = append(th.pendingAsides, botPendingAside{
		userMsg: botMessage{Role: "user", Content: "/btw 1", MsgID: "u-aside-1", Lane: events.LaneReflex},
		done:    false,
	})
	for i := 0; i < 600; i++ {
		chunk := fmt.Sprintf("a%d ", i)
		wantAside.WriteString(chunk)
		ev := events.Runtime(events.TextDelta{Text: chunk, MessageID: "a-aside-1"})
		ev.SessionID = tabID
		ev.Lane = events.LaneReflex
		ev.RunID = "aside-1"
		ev.ReplyToMsgID = "u-aside-1"
		app.onBotEvent(ev)
	}
	// Grow pendingAsides slice and remove first element via slice shift while builder was used.
	th.pendingAsides = append(th.pendingAsides, botPendingAside{
		userMsg: botMessage{Role: "user", Content: "/btw 2", MsgID: "u-aside-2", Lane: events.LaneReflex},
		done:    false,
	})
	evSecond := events.Runtime(events.TextDelta{Text: "second", MessageID: "a-aside-2"})
	evSecond.SessionID = tabID
	evSecond.Lane = events.LaneReflex
	evSecond.RunID = "aside-2"
	evSecond.ReplyToMsgID = "u-aside-2"
	app.onBotEvent(evSecond)

	if th.streamReasoning != wantReasoning.String() {
		t.Fatalf("streamReasoning len=%d, want %d", len(th.streamReasoning), wantReasoning.Len())
	}
	if th.streamText != wantText.String() {
		t.Fatalf("streamText len=%d, want %d", len(th.streamText), wantText.Len())
	}
	if th.pendingAsides[0].reply != wantAside.String() {
		t.Fatalf("aside.reply len=%d, want %d", len(th.pendingAsides[0].reply), wantAside.Len())
	}

	// Finish turn 1 and verify committed messages & clean buffer reset.
	finEv := events.Runtime(events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop})
	finEv.SessionID = tabID
	finEv.RunID = "run-1"
	app.onBotEvent(finEv)

	if th.streamText != "" || th.streamReasoning != "" {
		t.Fatalf("expected stream buffers reset after RunFinished, got text=%q reasoning=%q", th.streamText, th.streamReasoning)
	}
	if len(th.messages) == 0 || th.messages[0].Content != wantText.String() || th.messages[0].Reasoning != wantReasoning.String() {
		t.Fatalf("committed message did not preserve exact streamed content/reasoning")
	}

	// Turn 2: ensure no bleed-over from Turn 1 and verify direct assignment sync works.
	startEv2 := events.Runtime(events.RunStarted{Model: "m1"})
	startEv2.SessionID = tabID
	startEv2.RunID = "run-2"
	app.onBotEvent(startEv2)

	th.streamText = "seed-"
	ev2 := events.Runtime(events.TextDelta{Text: "turn2", MessageID: "msg-2"})
	ev2.SessionID = tabID
	ev2.RunID = "run-2"
	app.onBotEvent(ev2)
	if th.streamText != "seed-turn2" {
		t.Fatalf("expected direct-seed + delta = %q, got %q", "seed-turn2", th.streamText)
	}
}

func TestBotPerfDrawerSyncHeadlessAndMemService(t *testing.T) {
	app, _ := newTestApp(t)
	bz, ok := app.activeCompanionEntry()
	if !ok {
		t.Fatal("missing active companion")
	}
	if app.deps.Memory == nil {
		t.Fatal("expected app.deps.Memory initialized in newTestApp")
	}

	base := filepath.Dir(bz.PersonaPath)
	topicPath := filepath.Join(base, "topics", "perf-topic.md")
	if err := os.MkdirAll(filepath.Dir(topicPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(topicPath, []byte("# topic"), 0o600); err != nil {
		t.Fatal(err)
	}

	app.openMemoryDoc(topicPath, "perf-topic.md", true)
	if !app.bot.docOpen || app.bot.docLoading || app.bot.docContent != "# topic" {
		t.Fatalf("unexpected openMemoryDoc state: open=%v loading=%v content=%q err=%q", app.bot.docOpen, app.bot.docLoading, app.bot.docContent, app.bot.docErr)
	}
	app.bot.docContent = "# updated topic"
	app.saveBotDocModal("perf-topic.md")
	if app.bot.docOpen || app.bot.docErr != "" {
		t.Fatalf("expected modal closed without err after save, open=%v err=%q", app.bot.docOpen, app.bot.docErr)
	}
	got, err := os.ReadFile(topicPath)
	if err != nil || string(got) != "# updated topic" {
		t.Fatalf("topic file=%q err=%v", got, err)
	}

	app.pruneCompanionMemory(bz.Spec.Slug)
	app.deleteCompanionTopic(bz.Spec.Slug, "perf-topic", "perf-topic.md")
	if _, statErr := os.Stat(topicPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected topic file deleted, statErr=%v", statErr)
	}

	app.bot.personaName = bz.DisplayName
	app.bot.personaText = "你是性能测试助手。"
	app.savePersonaDrawer(bz)
	if app.bot.personaErr != "" {
		t.Fatalf("unexpected personaErr: %q", app.bot.personaErr)
	}
	updatedBz, ok := app.activeCompanionEntry()
	if !ok || !strings.Contains(updatedBz.Spec.Persona, "性能测试助手") {
		t.Fatalf("expected updated persona, got %+v", updatedBz.Spec)
	}
}
