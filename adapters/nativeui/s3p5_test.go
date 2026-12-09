package nativeui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/group"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

type s3p5OkProvider struct{}

func (s3p5OkProvider) Complete(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
}

func setupS3P5BotThread(t *testing.T) (*App, *botThread, string) {
	t.Helper()
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	click(t, tt, "演示包子")
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active bot thread")
	}
	if err := app.deps.Tangma.Register(th.tabID, tangma.StartedSession{
		Agent: &agent.Session{Provider: s3p5OkProvider{}, Tools: &agent.Registry{}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if th.turnDone != nil {
			<-th.turnDone
		}
	})
	return app, th, app.bot.activeBaozi
}

func TestBotTurnStopReasonLengthContinueAction(t *testing.T) {
	app, th, slug := setupS3P5BotThread(t)
	th.messages = []botMessage{
		{Role: "user", Content: "写一段长文"},
		{Role: "assistant", Content: "前半段内容…", StopReason: string(events.StopReasonLength)},
	}
	rows := buildBotRenderRows(th.messages)

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Children(func() {
			app.renderAssistantTurn(c, pal, slug, th, rows[1], true)
		})
	}, 900, 500)

	has(t, tt, "达到长度上限")
	has(t, tt, "继续")

	click(t, tt, "继续")
	if th.turnDone != nil {
		<-th.turnDone
	}
	if len(th.messages) < 3 {
		t.Fatalf("expected continuation user message appended, got %d messages", len(th.messages))
	}
	got := th.messages[2]
	if got.Role != "user" || got.Content != continueTruncatedPrompt {
		t.Fatalf("unexpected continuation message: %+v", got)
	}
}

func TestBotTurnStopReasonErrorRetryAction(t *testing.T) {
	app, th, slug := setupS3P5BotThread(t)
	th.messages = []botMessage{
		{Role: "user", Content: "请帮我检查这段代码"},
		{Role: "assistant", Content: "", StopReason: string(events.StopReasonError)},
	}
	rows := buildBotRenderRows(th.messages)

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Children(func() {
			app.renderAssistantTurn(c, pal, slug, th, rows[1], true)
		})
	}, 900, 500)

	has(t, tt, "执行异常")
	has(t, tt, "重试本轮")

	click(t, tt, "重试本轮")
	if th.turnDone != nil {
		<-th.turnDone
	}
	if len(th.messages) < 3 {
		t.Fatalf("expected retried user message appended, got %d messages", len(th.messages))
	}
	got := th.messages[2]
	if got.Role != "user" || got.Content != "请帮我检查这段代码" {
		t.Fatalf("unexpected retried message: %+v", got)
	}
}

func TestBotTurnStopReasonErrorRetryWithoutUserPromptNotifies(t *testing.T) {
	app, th, slug := setupS3P5BotThread(t)
	th.messages = []botMessage{
		{Role: "assistant", Content: "", StopReason: string(events.StopReasonError)},
	}
	rows := buildBotRenderRows(th.messages)

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Children(func() {
			app.renderAssistantTurn(c, pal, slug, th, rows[0], true)
		})
	}, 900, 500)

	click(t, tt, "重试本轮")
	if len(th.messages) != 1 {
		t.Fatalf("expected no message sent without user prompt, got %d", len(th.messages))
	}
	toasts := app.takePendingToasts()
	if len(toasts) == 0 || !strings.Contains(toasts[len(toasts)-1], "未找到可重试的用户消息") {
		t.Fatalf("expected missing user prompt toast, got %v", toasts)
	}
}

func TestCodeTurnStopReasonRecoveryActions(t *testing.T) {
	app, _ := newTestApp(t)
	app.code.tasks = []codeTask{{ID: "task", TabID: "tab", ProjectPath: app.deps.Dir, EngineID: "native-test"}}
	app.code.activeTaskID = "task"
	sess := app.ensureCodeSession("tab")
	sess.stopReason = string(events.StopReasonLength)
	sess.items = []*codeChatItem{
		{id: 1, kind: codeItemUser, text: "生成完整实现", done: true},
		{id: 2, kind: codeItemAssistant, text: "部分实现…", done: true, stopReason: string(events.StopReasonLength)},
	}

	ttLen := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Children(func() {
			app.renderCodeTurn(c, pal, sess, sess.items[1:], 1, true)
		})
	}, 900, 500)

	has(t, ttLen, "达到长度上限")
	has(t, ttLen, "继续")
	click(t, ttLen, "继续")
	if len(sess.items) < 3 || sess.items[2].kind != codeItemUser || sess.items[2].text != continueTruncatedPrompt {
		t.Fatalf("expected code continuation user item, got %+v", sess.items)
	}

	sessErr := &codeSession{
		tabID:      "tab",
		stopReason: string(events.StopReasonError),
		items: []*codeChatItem{
			{id: 1, kind: codeItemUser, text: "修复构建失败", done: true},
			{id: 2, kind: codeItemAssistant, text: "", done: true, stopReason: string(events.StopReasonError)},
		},
	}
	app.code.sessions["tab"] = sessErr

	ttErr := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Children(func() {
			app.renderCodeTurn(c, pal, sessErr, sessErr.items[1:], 1, true)
		})
	}, 900, 500)

	has(t, ttErr, "执行异常")
	has(t, ttErr, "重试本轮")
	click(t, ttErr, "重试本轮")
	if len(sessErr.items) < 3 || sessErr.items[2].kind != codeItemUser || sessErr.items[2].text != "修复构建失败" {
		t.Fatalf("expected code retried user item, got %+v", sessErr.items)
	}
}

func TestCacheHitRatioFormattingAndTracking(t *testing.T) {
	cases := []struct {
		name                    string
		input, cacheRead, write int
		wantSummary             string
	}{
		{name: "zero_tokens", input: 0, cacheRead: 0, write: 0, wantSummary: "未上报"},
		{name: "acp_unknown_sentinels", input: -1, cacheRead: -1, write: -1, wantSummary: "未上报"},
		{name: "openai_cache_read_only", input: 200, cacheRead: 800, write: 0, wantSummary: "80%"},
		{name: "anthropic_cache_read_and_write", input: 100, cacheRead: 700, write: 200, wantSummary: "70%"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, got := cds.FormatCacheHitRate(tc.input, tc.cacheRead, tc.write, true); got != tc.wantSummary {
				t.Fatalf("formatCacheHitSummary(%d, %d, %d) = %q, want %q",
					tc.input, tc.cacheRead, tc.write, got, tc.wantSummary)
			}
		})
	}

	app, th, _ := setupS3P5BotThread(t)
	sendUsage := func(sessionID string, p events.UsageUpdated) events.Event {
		return events.Event{
			Type:      events.EventUsageUpdated,
			SessionID: sessionID,
			Payload:   p,
		}
	}

	// Ignore -1 sentinels and accumulate valid counts across turns.
	if !app.onBotEvent(sendUsage(th.tabID, events.UsageUpdated{
		InputTokens:      -1,
		OutputTokens:     -1,
		CacheReadTokens:  -1,
		CacheWriteTokens: -1,
	})) {
		t.Fatal("expected bot UsageUpdated to be handled")
	}
	if th.inputTokens != 0 || th.cacheReadTokens != 0 || th.cacheWriteTokens != 0 {
		t.Fatalf("expected -1 sentinels clamped to 0, got in=%d cr=%d cw=%d",
			th.inputTokens, th.cacheReadTokens, th.cacheWriteTokens)
	}

	win := 128000
	used := 12000
	app.onBotEvent(sendUsage(th.tabID, events.UsageUpdated{
		InputTokens:      100,
		OutputTokens:     50,
		CacheReadTokens:  700,
		CacheWriteTokens: 200,
		ContextUsed:      &used,
		ContextWindow:    &win,
	}))
	if _, _, got := cds.FormatCacheHitRate(th.inputTokens, th.cacheReadTokens, th.cacheWriteTokens, true); got != "70%" {
		t.Fatalf("bot cache summary = %q, want %q", got, "70%")
	}

	app.code.tasks = []codeTask{{ID: "code-task", TabID: "code-tab", ProjectPath: app.deps.Dir, EngineID: "native-test"}}
	app.code.activeTaskID = "code-task"
	cs := app.ensureCodeSession("code-tab")
	if !app.onCodeEvent(sendUsage("code-tab", events.UsageUpdated{
		InputTokens:      200,
		OutputTokens:     40,
		CacheReadTokens:  800,
		CacheWriteTokens: 0,
		ContextUsed:      &used,
		ContextWindow:    &win,
	})) {
		t.Fatal("expected code UsageUpdated to be handled")
	}
	if _, _, got := cds.FormatCacheHitRate(cs.inputTokens, cs.cacheReadTokens, cs.cacheWriteTokens, true); got != "80%" {
		t.Fatalf("code cache summary = %q, want %q", got, "80%")
	}

	// Verify ContextMeterWithDetail renders cleanly with cache summary tooltip.
	ttMeter := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Row(c).Fill().Children(func() {
			cds.ContextMeterWithDetail(c, pal, used, win, "80%")
		})
	}, 400, 100)
	has(t, ttMeter, "9%")
}

func TestLiveContextEstimateOnThreadLoad(t *testing.T) {
	app, th, _ := setupS3P5BotThread(t)
	path, err := app.resolveSessionPath(th.tabID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, m := range []agent.Message{
		{Role: "user", Content: "请帮我分析整个仓库的上下文管理实现细节", MsgID: "u1"},
		{Role: "assistant", Content: "好的，我们先检查 agent/context.go 中的核心分层逻辑。", MsgID: "a1"},
	} {
		if err := sessionlog.Append(path, m); err != nil {
			t.Fatal(err)
		}
	}
	th.loaded = false
	th.contextTokens = 0
	th.contextWindow = 0
	app.loadThreadMessages(th)
	if th.contextWindow != 128000 || th.contextTokens <= 0 {
		t.Fatalf("expected immediate context estimate on load, got tokens=%d window=%d", th.contextTokens, th.contextWindow)
	}
}

func TestBotUsagePersistenceAndGroupLiveDeduplication(t *testing.T) {
	// 1. Journal persistence + hydration for 1-on-1 bot sessions.
	app, th, _ := setupS3P5BotThread(t)
	path, err := app.resolveSessionPath(th.tabID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionlog.AppendRecordIndexed(path, sessionlog.Record{
		Message: agent.Message{Role: "user", Content: "hi", MsgID: "u1"},
	}); err != nil {
		t.Fatal(err)
	}
	// OpenAI-style normalized record: uncached input=20, cache_read=80 -> total InputTokens=100, output=15.
	if _, err := sessionlog.AppendRecordIndexed(path, sessionlog.Record{
		Message:      agent.Message{Role: "assistant", Content: "ok", MsgID: "a1"},
		InputTokens:  100,
		OutputTokens: 15,
		Usage: &sessionlog.UsageDetail{
			CacheRead:     80,
			CacheWrite:    0,
			ContextUsed:   400,
			ContextWindow: 128000,
		},
	}); err != nil {
		t.Fatal(err)
	}

	th.loaded = false
	th.inputTokens, th.cacheReadTokens, th.cacheWriteTokens, th.turnTokens = 0, 0, 0, 0
	app.loadThreadMessages(th)
	if th.inputTokens != 20 || th.cacheReadTokens != 80 || th.cacheWriteTokens != 0 || th.turnTokens != 115 {
		t.Fatalf("hydrated bot usage = in:%d cr:%d cw:%d turn:%d, want in:20 cr:80 cw:0 turn:115",
			th.inputTokens, th.cacheReadTokens, th.cacheWriteTokens, th.turnTokens)
	}
	if _, _, got := cds.FormatCacheHitRate(th.inputTokens, th.cacheReadTokens, th.cacheWriteTokens, true); got != "80%" {
		t.Fatalf("hydrated bot cache summary = %q, want %q", got, "80%")
	}

	// 2. Group chat live UsageUpdated updates stats without double-counting when recordUsage commits.
	gth := &botGroupThread{}
	app.bot.groups.threads = map[string]*botGroupThread{"g1": gth}
	if !app.onBotGroupEvent(events.Event{
		Type:      events.EventUsageUpdated,
		SessionID: "group:g1",
		Payload: events.UsageUpdated{
			InputTokens:     20,
			OutputTokens:    15,
			CacheReadTokens: 80,
		},
	}) {
		t.Fatal("expected group UsageUpdated to be handled")
	}
	if gth.liveInput != 20 || gth.liveCacheRead != 80 || gth.stats.TurnTokens != 115 {
		t.Fatalf("live group usage = in:%d cr:%d turn:%d, want in:20 cr:80 turn:115",
			gth.liveInput, gth.liveCacheRead, gth.stats.TurnTokens)
	}
	gth.recordUsage(group.GroupMessage{
		Role:         "assistant",
		InputTokens:  100,
		OutputTokens: 15,
		Usage: &sessionlog.UsageDetail{
			CacheRead:     80,
			ContextUsed:   500,
			ContextWindow: 128000,
		},
	})
	if gth.liveInput != 0 || gth.liveCacheRead != 0 {
		t.Fatalf("expected live counters reset after recordUsage, got in:%d cr:%d", gth.liveInput, gth.liveCacheRead)
	}
	if gth.stats.InputTokens != 20 || gth.stats.CacheReadTokens != 80 || gth.stats.TurnTokens != 115 {
		t.Fatalf("committed group stats = in:%d cr:%d turn:%d, want in:20 cr:80 turn:115",
			gth.stats.InputTokens, gth.stats.CacheReadTokens, gth.stats.TurnTokens)
	}
}
