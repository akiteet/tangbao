package nativeui

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/events"
	"tangbao/internal/provider"
)

func TestBotDirectSidebarListAndExpandedSessions(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	addDemo(t, app, tt)

	// Zero Group Chat remnants and zero dropdown switcher remnants in sidebar.
	for _, forbidden := range []string{"群组", "新建群组", "切换伙伴 糖包", "新建对话"} {
		if tt.HasText(forbidden) {
			t.Fatalf("unexpected removed UI remnant %q in sidebar: %v", forbidden, tt.Texts())
		}
		if _, ok := tt.Find(forbidden); ok {
			t.Fatalf("unexpected removed UI element %q in sidebar", forbidden)
		}
	}

	// Direct list shows all Companions directly in left sidebar with active Companion's sessions expanded underneath.
	// The bottom standalone "新建会话" button below sessions must be removed; stationary fork action lives on each companion card.
	if slices.Contains(tt.Texts(), "新建会话") {
		t.Fatalf("standalone bottom 新建会话 button must not exist under session tree, texts=%v", tt.Texts())
	}
	sidebarRect := findRect(t, tt, "侧栏")
	tangbaoRect := findRect(t, tt, "糖包")
	tangbaoNewRect := findRect(t, tt, "新建会话 糖包")
	mainThreadRect := findRect(t, tt, "主会话")
	demoRect := findRect(t, tt, "演示伙伴")
	demoNewRect := findRect(t, tt, "新建会话 演示伙伴")
	for name, r := range map[string]ui.Rect{
		"糖包":        tangbaoRect,
		"新建会话 糖包":   tangbaoNewRect,
		"主会话":       mainThreadRect,
		"演示伙伴":      demoRect,
		"新建会话 演示伙伴": demoNewRect,
	} {
		if r.X < sidebarRect.X || r.X+r.W > sidebarRect.X+sidebarRect.W-4 {
			t.Fatalf("expected %s strictly contained inside left sidebar (4px right inset): sidebar=%+v rect=%+v", name, sidebarRect, r)
		}
	}
	if !(tangbaoRect.Y < mainThreadRect.Y && mainThreadRect.Y < demoRect.Y) {
		t.Fatalf("expected vertical order tangbao < mainThread < demo: %+v %+v %+v",
			tangbaoRect, mainThreadRect, demoRect)
	}

	// Thread row actions stay hidden until hovered.
	if _, ok := tt.Find("重命名会话 主会话"); ok {
		t.Fatal("expected thread rename icon hidden until hovered")
	}
	tt.Move(mainThreadRect.X+16, mainThreadRect.Y+mainThreadRect.H/2)
	tt.Frame()
	findRect(t, tt, "重命名会话 主会话")
	findRect(t, tt, "清空主会话 主会话")

	// Clicking another Companion directly in the sidebar switches activeCompanion cleanly.
	click(t, tt, "演示伙伴")
	tt.Frame()
	if app.bot.activeCompanion != "demo" {
		t.Fatalf("expected activeCompanion=demo after clicking direct sidebar row, got %q", app.bot.activeCompanion)
	}
}

func TestBotSidebarHoverPreservesNamePreviewGapAndShowsModelLogo(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.deps.Providers = testProviderService()
	if _, err := app.deps.Providers.Upsert(provider.ProviderConfig{
		ID:      "deepseek",
		Name:    "DeepSeek",
		Kind:    provider.ProviderKindChatCompletions,
		BaseURL: "http://127.0.0.1",
		Enabled: true,
		Models:  []provider.ProviderModel{{ID: "deepseek-v4.1-flash"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.deps.Providers.SetKey("deepseek", "sk-test-key"); err != nil {
		t.Fatal(err)
	}
	app.settings.defaultModel = "deepseek\x00deepseek-v4.1-flash"
	app.refreshProviders()
	addDemo(t, app, tt)

	if app.bot.lastMessageBySlug == nil {
		app.bot.lastMessageBySlug = make(map[string]string)
	}
	app.bot.lastMessageBySlug["demo"] = "这是一条用于测量间距的预览消息"
	tt.Frame()

	// Idle state shows BOTH the stationary model logo AND the stationary fork side-chat button.
	logoIdle := findRect(t, tt, "模型图标 演示伙伴")
	newChatIdle := findRect(t, tt, "新建会话 演示伙伴")
	demoCard := findRect(t, tt, "演示伙伴")
	nameIdle := findRect(t, tt, "演示伙伴")
	previewIdle := findRect(t, tt, "这是一条用于测量间距的预览消息")
	idleDeltaY := previewIdle.Y - nameIdle.Y
	idleGap := previewIdle.Y - (nameIdle.Y + nameIdle.H)

	// Hover companion card: model logo & fork button stay stationary with zero hover-swapping
	// and zero edit/trash buttons appearing on card hover.
	tt.Move(demoCard.X+16, demoCard.Y+demoCard.H/2)
	tt.Frame()
	logoHover := findRect(t, tt, "模型图标 演示伙伴")
	newChatHover := findRect(t, tt, "新建会话 演示伙伴")
	if math.Abs(float64(logoHover.X-logoIdle.X)) > 0.5 || math.Abs(float64(logoHover.Y-logoIdle.Y)) > 0.5 {
		t.Fatalf("model logo shifted on card hover: idle=%+v hover=%+v", logoIdle, logoHover)
	}
	if math.Abs(float64(newChatHover.X-newChatIdle.X)) > 0.5 || math.Abs(float64(newChatHover.Y-newChatIdle.Y)) > 0.5 {
		t.Fatalf("stationary fork button shifted on card hover: idle=%+v hover=%+v", newChatIdle, newChatHover)
	}
	if _, ok := tt.Find("编辑人设 演示伙伴"); ok {
		t.Fatal("hovering companion card must not swap in 编辑人设 button")
	}
	if _, ok := tt.Find("删除伙伴 演示伙伴"); ok {
		t.Fatal("hovering companion card must not swap in 删除伙伴 button")
	}

	nameHover := findRect(t, tt, "演示伙伴")
	previewHover := findRect(t, tt, "这是一条用于测量间距的预览消息")
	hoverDeltaY := previewHover.Y - nameHover.Y
	hoverGap := previewHover.Y - (nameHover.Y + nameHover.H)

	if math.Abs(float64(hoverDeltaY-idleDeltaY)) > 0.5 || math.Abs(float64(hoverGap-idleGap)) > 0.5 {
		t.Fatalf("sidebar hover shifted companion name <-> preview spacing: idle(dy=%.2f,gap=%.2f) hover(dy=%.2f,gap=%.2f)",
			idleDeltaY, idleGap, hoverDeltaY, hoverGap)
	}
}

func TestBotDualSyncedModelSelectorAndAssistantBubble(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	// Warm editorial empty state greeting with zero redundant secondary caption.
	has(t, tt, "你好，我是糖包")
	if tt.HasText("随时开始对话，输入 / 呼出快捷技能，或拖入文件与图片") {
		t.Fatalf("empty state must not render redundant secondary caption, texts=%v", tt.Texts())
	}

	// Model selector lives in Topbar AND stays synced in Right Drawer companion details.
	inputRect := findRect(t, tt, "输入")
	modelRect := findRect(t, tt, "模型 默认模型")
	if modelRect.Y >= inputRect.Y {
		t.Fatalf("expected model capsule in topbar above input, model=%+v input=%+v", modelRect, inputRect)
	}
	app.openBotDrawer(botDrawerSoulMemory)
	tt.Frame()
	findRect(t, tt, "抽屉模型 跟随全局默认")
	app.closeBotDrawer()
	tt.Frame()

	// Render an assistant turn wrapped in AssistantBubble with headings and fenced code block.
	th := app.activeThread()
	th.messages = []botMessage{
		{Role: "user", Content: "请给一个 Go 示例", MsgID: "u-md-1"},
		{
			Role:    "assistant",
			MsgID:   "a-md-1",
			Content: "# 一级标题\n\n## 二级标题\n\n```go\npackage main\nfunc main() {}\n```\n",
		},
	}
	th.invalidateRenderRows()
	tt.Frame()

	has(t, tt, "一级标题")
	has(t, tt, "二级标题")
	has(t, tt, "go")
	has(t, tt, "复制")
	findRect(t, tt, "复制代码")

	h1Rect := findRect(t, tt, "一级标题")
	img := tt.Image()
	pal := cds.LightPaletteWithAccent(app.accentColorValue())
	bubbleBgPx := img.RGBAAt(int(h1Rect.X-8), int(h1Rect.Y+h1Rect.H/2))
	if bubbleBgPx.R != pal.AssistantBubble.R || bubbleBgPx.G != pal.AssistantBubble.G || bubbleBgPx.B != pal.AssistantBubble.B {
		t.Fatalf("expected Bot reply wrapped in AssistantBubble (%+v), got %+v", pal.AssistantBubble, bubbleBgPx)
	}

	// Verify editorial markdown theme metrics remain intact.
	opts := app.ensureBotMarkdownOpts(app.bot.mdPal)
	if opts.Theme.FontSize != 15 || opts.Theme.LineHeight != 1.6 || opts.Theme.CodeSize != 0.875 {
		t.Fatalf("unexpected editorial markdown theme metrics: size=%.1f lh=%.2f codeSize=%.3f",
			opts.Theme.FontSize, opts.Theme.LineHeight, opts.Theme.CodeSize)
	}
	if opts.Theme.Headings[0].Size <= opts.Theme.Headings[1].Size || opts.Theme.Headings[1].Size <= opts.Theme.Headings[2].Size {
		t.Fatalf("expected progressive heading scale H1 > H2 > H3, got %+v", opts.Theme.Headings[:3])
	}
}

func TestBotUnifiedTurnStatusRowAndStructuredToolArgs(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	th := app.activeThread()
	th.running = true
	th.turnStartedAt = time.Now().Add(-3500 * time.Millisecond)
	th.messages = []botMessage{{Role: "user", Content: "分析代码", MsgID: "u-wait-1"}}
	th.invalidateRenderRows()
	tt.Frame()

	// Waiting for first token renders the unified rich TurnStatusRow with elapsed time.
	has(t, tt, "正在思考…")
	has(t, tt, "3s")
	if tt.HasText("正在输入…") {
		t.Fatalf("expected raw '正在输入…' replaced by unified live phase label, texts=%v", tt.Texts())
	}

	// Active tool updates TurnStatusRow with action label, target detail, and step count.
	th.streamTools = []botToolCall{{ID: "tc-1", Name: "grep", Status: events.ToolStatusRunning, Args: `{"pattern":"TurnStatusRow","path":"adapters/nativeui"}`}}
	tt.Frame()
	has(t, tt, "正在搜索代码…")
	has(t, tt, "TurnStatusRow · adapters/nativeui")
	has(t, tt, "1 步")

	// Pending tool shows explicit approval-wait label instead of "正在搜索网页…".
	th.streamTools = []botToolCall{{ID: "tc-2", Name: "web_search", Status: events.ToolStatusPending, Args: `{"query":"golang"}`}}
	tt.Frame()
	has(t, tt, "等待工具审批…")
	if tt.HasText("正在搜索网页…") {
		t.Fatalf("pending tool must show 等待工具审批… instead of 正在搜索网页…, texts=%v", tt.Texts())
	}

	// Streaming prose keeps TurnStatusRow visible below the live AssistantBubble.
	th.streamTools = nil
	th.streamText = "正在输出分析结果"
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	has(t, tt, "正在输出分析结果")
	has(t, tt, "正在生成回复…")

	// Structured tool argument parsing extracts readable labels instead of raw JSON.
	kvs, ok := parseStructuredToolArgs(`{"path":"adapters/nativeui/bot_view.go","pattern":"renderBotCodeBlock"}`)
	if !ok || len(kvs) != 2 {
		t.Fatalf("expected 2 structured tool arg rows, got ok=%v kvs=%+v", ok, kvs)
	}
	if kvs[0].Label != "路径" || kvs[1].Label != "匹配" {
		t.Fatalf("unexpected structured tool arg labels: %+v", kvs)
	}
}

func TestBotRedesignIdleAvatarAnimationGating(t *testing.T) {
	// Idle, sleeping, done, and failed states must NOT spin animation frames when unhovered.
	for _, st := range []CompanionState{CompanionStateIdle, CompanionStateSleeping, CompanionStateDone, CompanionStateFailed} {
		if shouldAnimateCompanionState(st, false) {
			t.Fatalf("expected idle/resting state %q not to spin animation frames when unhovered", st)
		}
		if !shouldAnimateCompanionState(st, true) {
			t.Fatalf("expected state %q to animate on hover", st)
		}
	}
	// Active/working/thinking/searching/confused/happy states animate cleanly.
	for _, st := range []CompanionState{CompanionStateThinking, CompanionStateWorking, CompanionStateSearching, CompanionStateConfused, CompanionStateHappy} {
		if !shouldAnimateCompanionState(st, false) {
			t.Fatalf("expected active state %q to animate", st)
		}
	}
	// Ensure TurnStatusRow renders cleanly with ReduceMotion both on and off.
	for _, reduce := range []bool{true, false} {
		view := func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			cds.TurnStatusRow(c, pal, cds.TurnStatus{
				Phase:     cds.TurnPhaseWaiting,
				Label:     "正在组织回复…",
				Detail:    "bot_view.go",
				StepCount: 1,
				Elapsed:   2 * time.Second,
			})
		}
		tester := ui.NewTester(view, 420, 120)
		tester.SetPreferences(ui.Preferences{ReduceMotion: reduce})
		tester.Frame()
		has(t, tester, "正在组织回复…")
		has(t, tester, "bot_view.go")
		has(t, tester, "1 步")
		has(t, tester, "2s")
	}
}
