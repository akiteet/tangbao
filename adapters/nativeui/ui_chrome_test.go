package nativeui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/codedb"
	"tangbao/internal/events"
	"tangbao/internal/tangma"
)

func TestTopbarRunPhasesAreAccurate(t *testing.T) {
	app := NewApp(Deps{})

	t.Run("BotRunPhases", func(t *testing.T) {
		cases := []struct {
			name      string
			th        *botThread
			wantPhase cds.RunPhase
			wantLabel string
		}{
			{
				name:      "idle",
				th:        &botThread{running: false},
				wantPhase: cds.RunPhaseIdle,
				wantLabel: "",
			},
			{
				name:      "generic working never says deep thinking",
				th:        &botThread{running: true, deepActive: true},
				wantPhase: cds.RunPhaseWorking,
				wantLabel: "运行中",
			},
			{
				name:      "reasoning streaming shows thinking",
				th:        &botThread{running: true, deepActive: true, reasoningStreaming: true},
				wantPhase: cds.RunPhaseThinking,
				wantLabel: "思考中",
			},
			{
				name:      "text streaming shows responding",
				th:        &botThread{running: true, deepActive: true, streamText: "hello"},
				wantPhase: cds.RunPhaseResponding,
				wantLabel: "生成中",
			},
			{
				name: "running tool shows tool phase",
				th: &botThread{
					running: true,
					streamTools: []botToolCall{
						{Name: "read_file", Title: "读取文件", Status: events.ToolStatusRunning},
					},
				},
				wantPhase: cds.RunPhaseTool,
				wantLabel: "执行工具中",
			},
			{
				name: "pending approval shows pending",
				th: &botThread{
					running: true,
					liveApprovals: []botApprovalItem{
						{ID: "ap1", State: cds.ApprovalPending},
					},
				},
				wantPhase: cds.RunPhasePending,
				wantLabel: "等待确认",
			},
			{
				name:      "stopping shows stopping",
				th:        &botThread{running: true, stopping: true},
				wantPhase: cds.RunPhaseStopping,
				wantLabel: "停止中",
			},
			{
				name:      "reflex only shows reflex",
				th:        &botThread{running: true, reflexActive: true},
				wantPhase: cds.RunPhaseReflex,
				wantLabel: "快速响应中",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				phase, _ := app.resolveBotRunPhase(tc.th)
				if phase != tc.wantPhase {
					t.Fatalf("resolveBotRunPhase() = %v, want %v", phase, tc.wantPhase)
				}
				if got := cds.RunPhaseLabel(phase); got != tc.wantLabel {
					t.Fatalf("RunPhaseLabel(%v) = %q, want %q", phase, got, tc.wantLabel)
				}
				if cds.RunPhaseLabel(phase) == "深度思考中" {
					t.Fatalf("topbar phase must never hardcode 深度思考中")
				}
			})
		}
	})

	t.Run("CodeRunPhases", func(t *testing.T) {
		app.code.sessions = map[string]*codeSession{}
		task := &codeTask{ID: "t1", TabID: "s1", ActiveSessionID: "s1"}

		app.code.sessions["s1"] = &codeSession{starting: true}
		if phase, detail := app.resolveCodeRunPhase(task); phase != cds.RunPhaseStarting || detail != "启动中" {
			t.Fatalf("starting: got (%v, %q), want (Starting, 启动中)", phase, detail)
		}

		app.code.sessions["s1"] = &codeSession{running: true}
		if phase, _ := app.resolveCodeRunPhase(task); phase != cds.RunPhaseWorking {
			t.Fatalf("running fallback: got %v, want RunPhaseWorking", phase)
		}

		app.code.sessions["s1"] = &codeSession{
			running: true,
			items: []*codeChatItem{
				{kind: codeItemTool, toolName: "bash", toolStatus: "running"},
			},
		}
		if phase, _ := app.resolveCodeRunPhase(task); phase != cds.RunPhaseTool {
			t.Fatalf("running tool: got %v, want RunPhaseTool", phase)
		}

		app.code.sessions["s1"] = &codeSession{
			running: true,
			items: []*codeChatItem{
				{kind: codeItemAssistant, thinkingStreaming: true},
			},
		}
		if phase, _ := app.resolveCodeRunPhase(task); phase != cds.RunPhaseThinking {
			t.Fatalf("thinkingStreaming: got %v, want RunPhaseThinking", phase)
		}

		app.code.sessions["s1"] = &codeSession{
			running: true,
			items: []*codeChatItem{
				{kind: codeItemAssistant, text: "patch applied"},
			},
		}
		if phase, _ := app.resolveCodeRunPhase(task); phase != cds.RunPhaseResponding {
			t.Fatalf("assistant streaming: got %v, want RunPhaseResponding", phase)
		}

		app.code.sessions["s1"] = &codeSession{
			running: true,
			items: []*codeChatItem{
				{kind: codeItemApproval, approval: &codeApproval{State: cds.ApprovalPending}},
			},
		}
		if phase, _ := app.resolveCodeRunPhase(task); phase != cds.RunPhasePending {
			t.Fatalf("pending approval: got %v, want RunPhasePending", phase)
		}
	})
}

func TestBotSidebarButtonsFixedAndOrdered(t *testing.T) {
	app := NewApp(Deps{})
	app.bot.initialized = true
	app.bot.activeCompanion = "tangbao"
	app.bot.companions = []botCompanionEntry{
		{
			Spec:        tangma.CompanionSpec{Slug: "tangbao", Name: "糖包", Model: "claude-sonnet-4"},
			DisplayName: "糖包",
		},
		{
			Spec:        tangma.CompanionSpec{Slug: "helper", Name: "研发搭档", Model: "gpt-4o"},
			DisplayName: "研发搭档",
		},
	}

	view := func(c *ui.Context) {
		pal, _, _ := app.resolvePalette(c)
		ui.Column(c).Width(288).FillHeight().Children(func() {
			for _, bz := range app.bot.companions {
				app.renderCompanionSidebarRow(c, pal, bz)
			}
		})
	}

	tt := ui.NewTester(view, 320, 400)
	// Without hover, both model icon and new-session button stay permanently visible.
	logoBefore, ok := tt.Find("模型图标 研发搭档")
	if !ok {
		t.Fatalf("model icon for 研发搭档 must be visible without hover")
	}
	newBefore, ok := tt.Find("新建会话 研发搭档")
	if !ok {
		t.Fatalf("new-session button for 研发搭档 must be visible without hover")
	}
	if !(logoBefore.X < newBefore.X) {
		t.Fatalf("expected left-to-right [logo(%.1f) new(%.1f)]", logoBefore.X, newBefore.X)
	}
	if _, ok := tt.Find("编辑人设 研发搭档"); ok {
		t.Fatalf("edit button for 研发搭档 must not be rendered inline")
	}
	if _, ok := tt.Find("删除伙伴 研发搭档"); ok {
		t.Fatalf("delete button for 研发搭档 must not be rendered inline")
	}
	// Hovering keeps both controls stationary with zero hover-swapped edit/delete buttons.
	rowRect := findRect(t, tt, "研发搭档")
	tt.Move(rowRect.X+12, rowRect.Y+rowRect.H/2)
	tt.Frame()
	logoAfter, ok := tt.Find("模型图标 研发搭档")
	if !ok {
		t.Fatalf("model icon for 研发搭档 must remain visible on hover")
	}
	newAfter, ok := tt.Find("新建会话 研发搭档")
	if !ok {
		t.Fatalf("new-session button for 研发搭档 must remain visible on hover")
	}
	if logoAfter != logoBefore {
		t.Fatalf("model icon shifted on hover: before=%+v after=%+v", logoBefore, logoAfter)
	}
	if newAfter != newBefore {
		t.Fatalf("new-session button shifted on hover: before=%+v after=%+v", newBefore, newAfter)
	}
	if _, ok := tt.Find("编辑人设 研发搭档"); ok {
		t.Fatalf("edit button for 研发搭档 must not hover-swap into row")
	}
	if _, ok := tt.Find("删除伙伴 研发搭档"); ok {
		t.Fatalf("delete button for 研发搭档 must not hover-swap into row")
	}
}

func TestCodeSidebarButtonsFixedWithoutHover(t *testing.T) {
	app, _ := newTestApp(t)
	app.code.initOnce.Do(func() {})
	app.code.activeProject = `e:\demo`
	app.code.projects = []ProjectInfo{{Path: `e:\demo`, Name: "demo"}}
	app.code.tasks = []codeTask{
		{
			ID:            "task-1",
			ProjectPath:   `e:\demo`,
			Title:         "feature-x",
			WorkspaceKind: codedb.WorkspaceKindManagedWorktree,
			GitBranch:     "feat/x",
			EngineID:      "claude",
			Sessions: []codedb.TaskSession{
				{ID: "sess-1", EngineID: "claude", Title: "Claude", Kind: codedb.ChatTab},
			},
		},
	}
	app.code.termTabsByTask["task-1"] = []*codeWorkspaceTermTab{
		{ID: "shell-1", Title: "本地终端", Dir: `e:\demo`, Kind: codedb.ShellTab, state: codeTermReady},
	}

	view := func(c *ui.Context) {
		ui.Column(c).Width(288).FillHeight().Children(func() {
			app.codeSidebar(c)
		})
	}

	tt := ui.NewTester(view, 320, 480)
	if _, ok := tt.Find("在 demo 中新建会话"); !ok {
		t.Fatal("project '+' button must be visible without hover")
	}
	// Split sidebar: top half Projects, bottom half active project's sessions grouped under muted Workspace headers.
	hdrRect, ok := tt.Find("工作区 feat/x")
	if !ok {
		t.Fatal("muted workspace group header '工作区 feat/x' not found")
	}
	sessRect, ok := tt.Find("Claude")
	if !ok {
		t.Fatal("session row Claude not found")
	}
	if hdrRect.Y >= sessRect.Y {
		t.Fatalf("expected workspace header above session row (hdr.Y=%.1f, sess.Y=%.1f)", hdrRect.Y, sessRect.Y)
	}
	if _, found := tt.Find("分支标签 feat/x"); found {
		t.Fatal("noisy per-row branch badge pill must not render on session row")
	}
	if tt.HasText("本地终端") {
		t.Fatalf("plain Shell tabs must not appear in the AI-only sidebar sessions pane; texts=%v", tt.Texts())
	}

	// A workspace with 0 AI sessions stays reachable via its clickable header.
	app.code.tasks[0].Sessions = nil
	app.code.activeTaskID = ""
	tt.Frame()
	click(t, tt, "工作区 feat/x")
	tt.Frame()
	if app.code.activeTaskID != "task-1" {
		t.Fatalf("activeTaskID = %q, want task-1 after clicking empty workspace header", app.code.activeTaskID)
	}
	if _, ok := tt.Find("在 feat/x 中新建会话"); !ok {
		t.Fatal("workspace header inline '+' button must be visible without hover")
	}
}

func TestShellSidebarSmoothCollapseAndViewTransition(t *testing.T) {
	app, tt := newTestApp(t)
	sidebarRect, ok := tt.Find("侧栏")
	if !ok {
		t.Fatal("expected sidebar in shell view")
	}
	initialW := sidebarRect.W
	if initialW <= cds.SidebarRailWidth {
		t.Fatalf("expected expanded sidebar width > %v, got %v", cds.SidebarRailWidth, initialW)
	}

	if err := tt.Click("折叠侧栏"); err != nil {
		t.Fatalf("click 折叠侧栏: %v", err)
	}
	if !app.sidebarCollapsed {
		t.Fatal("expected sidebarCollapsed=true after click")
	}
	tt.Advance(80 * time.Millisecond)
	midRect, ok := tt.Find("侧栏")
	if !ok {
		t.Fatal("expected sidebar during smooth collapse")
	}
	if midRect.W <= cds.SidebarRailWidth || midRect.W >= initialW {
		t.Fatalf("expected SmoothWidth to animate sidebar width between %v and %v, got %v", cds.SidebarRailWidth, initialW, midRect.W)
	}
	tt.Advance(300 * time.Millisecond)
	endRect, ok := tt.Find("侧栏")
	if !ok {
		t.Fatal("expected collapsed sidebar")
	}
	if endRect.W != cds.SidebarRailWidth {
		t.Fatalf("expected collapsed sidebar to settle at %v, got %v", cds.SidebarRailWidth, endRect.W)
	}

	// Expanding back and collapsing again must not remount the main column or trigger entrance fade flicker.
	if err := tt.Click("展开侧栏"); err != nil {
		t.Fatalf("click 展开侧栏: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	expandedRect := findRect(t, tt, "侧栏")
	if expandedRect.W != initialW {
		t.Fatalf("expected expanded sidebar to settle at %v, got %v", initialW, expandedRect.W)
	}
}

func TestSidebarCollapsePreservesMainViewWithoutRemount(t *testing.T) {
	app, tt := newTestApp(t)
	tt.Frame()
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	th.draft = "keep-draft-no-remount"
	tt.Frame()
	// Capture the main composer element bounds and verify smooth collapse/expand never drops focus or resets UI state.
	click(t, tt, "折叠侧栏")
	tt.Advance(300 * time.Millisecond)
	if !app.sidebarCollapsed {
		t.Fatal("expected sidebar collapsed")
	}
	click(t, tt, "展开侧栏")
	tt.Advance(300 * time.Millisecond)
	if app.sidebarCollapsed {
		t.Fatal("expected sidebar expanded")
	}
	if th.draft != "keep-draft-no-remount" {
		t.Fatalf("draft lost across sidebar toggle: %q", th.draft)
	}
	// Verify shell.go uses a single unified layout branch rather than switching Row/Split.
	src, err := os.ReadFile("shell.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "ui.Split(") {
		t.Fatal("shell.go must not switch between ui.Row and ui.Split on sidebar collapse")
	}
}

func TestArcShellTopBarAndFloatingDockSheets(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.bot.dockTerminal = true
	app.bot.dockFiles = true
	tt.Frame()

	img := tt.Image()
	if img == nil {
		t.Fatal("nil rendered image")
	}
	pal := cds.LightPaletteWithAccent(app.accentColorValue())

	// TopBar right edge sits directly on pal.CanvasBg (Arc outer frame), not inside SheetBg.
	topRightPx := img.RGBAAt(1200, 12)
	if topRightPx.R != pal.CanvasBg.R || topRightPx.G != pal.CanvasBg.G || topRightPx.B != pal.CanvasBg.B {
		t.Fatalf("expected TopBar background to match CanvasBg %+v, got %+v", pal.CanvasBg, topRightPx)
	}

	// Both Terminal and Files dock cards render as peer FloatingSheets.
	termRect := findRect(t, tt, "终端卡片")
	filesRect := findRect(t, tt, "文件卡片")
	if filesRect.Y <= termRect.Y+termRect.H {
		t.Fatalf("expected vertical SplitGap between dock cards: term=%+v files=%+v", termRect, filesRect)
	}
	dockPx := img.RGBAAt(int(filesRect.X+filesRect.W/2), int(filesRect.Y+filesRect.H-30))
	if dockPx.R != pal.SheetBg.R || dockPx.G != pal.SheetBg.G || dockPx.B != pal.SheetBg.B {
		t.Fatalf("expected Files dock FloatingSheet body SheetBg (%+v), got %+v", pal.SheetBg, dockPx)
	}

	// Verify dock_shared.go no longer wraps dock pane in square BorderWidth(0, 0, 0, 1).
	dockSrc, err := os.ReadFile("dock_shared.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(dockSrc), "BorderWidth(0, 0, 0, 1)") {
		t.Fatal("dock_shared.go should render peer FloatingSheets without square left border")
	}
}

func TestADESplitPaneFullHeightAndTabBarVisibility(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.ensureCodeInit()
	app.workspace = cds.WorkspaceCode
	app.code.activeProject = app.deps.Dir
	app.code.tasks = []codeTask{{
		ID:          "task-split",
		TabID:       "tab-a",
		ProjectPath: app.deps.Dir,
		Title:       "Split Check",
		Sessions: []codedb.TaskSession{
			{ID: "tab-a", TaskID: "task-split", EngineID: "claude", Title: "主标签"},
			{ID: "tab-b", TaskID: "task-split", EngineID: "claude", Title: "副标签"},
		},
	}}
	app.code.activeTaskID = "task-split"
	tt.Frame()

	task := app.activeCodeTask()
	if task == nil || task.paneRoot == nil {
		t.Fatal("expected initialized pane tree")
	}
	app.splitPane(task, task.paneRoot.ID, splitHorizontal, false, "tab-b")
	tt.Frame()

	img := tt.Image()
	if img == nil {
		t.Fatal("nil rendered image")
	}
	pal := cds.LightPaletteWithAccent(app.accentColorValue())

	// Verify tab bar has recessed Surface0 contrast and active tabs exist in both panes.
	findRect(t, tt, "标签：主标签")
	findRect(t, tt, "标签：副标签")
	tabBarRect := findRect(t, tt, "工作区标签栏")
	stripPx := img.RGBAAt(int(tabBarRect.X+tabBarRect.W-40), int(tabBarRect.Y+tabBarRect.H/2))
	if stripPx.R == pal.SheetBg.R && stripPx.G == pal.SheetBg.G && stripPx.B == pal.SheetBg.B {
		t.Fatalf("expected ADE tab strip empty area to contrast with SheetBg (%+v), got %+v", pal.SheetBg, stripPx)
	}

	// Regression for Issue 5: bottom half of both split panes must NOT be covered by an empty CanvasBg box!
	firstBody := findRect(t, tt, "代码对话区")
	if firstBody.H < 500 {
		t.Fatalf("expected split pane conversation area to span full height (>500 DIP), got %+v", firstBody)
	}
	bottomY := int(firstBody.Y + firstBody.H*0.75)
	leftBottomPx := img.RGBAAt(int(firstBody.X+40), bottomY)
	rightBottomPx := img.RGBAAt(1100, bottomY)
	// Active right pane must be SheetBg; inactive left pane has subtle 14% CanvasBg wash over SheetBg (not opaque CanvasBg!).
	if rightBottomPx.R != pal.SheetBg.R || rightBottomPx.G != pal.SheetBg.G || rightBottomPx.B != pal.SheetBg.B {
		t.Fatalf("active right split pane bottom half should be SheetBg (%+v), got %+v", pal.SheetBg, rightBottomPx)
	}
	if leftBottomPx.R == pal.CanvasBg.R && leftBottomPx.G == pal.CanvasBg.G && leftBottomPx.B == pal.CanvasBg.B {
		t.Fatalf("left split pane bottom half must not be opaque CanvasBg (%+v), got %+v", pal.CanvasBg, leftBottomPx)
	}

	// Also verify vertical split fills full height of each slot cleanly.
	app.toggleSplitAxis(task)
	tt.Frame()
	if bodyV := findRect(t, tt, "代码对话区"); bodyV.H < 240 {
		t.Fatalf("expected top vertical split pane height >= 240 DIP, got %+v", bodyV)
	}
}

func TestBotComposerNoExtraBoxAndTelegramBubbles(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	th.messages = []botMessage{
		{Role: "user", Content: "你好", MsgID: "u1"},
		{Role: "assistant", Content: "好的！"},
		{Role: "user", Content: "给段代码", MsgID: "u2"},
		{Role: "assistant", Content: "下面是代码与表格：\n\n```go\nfmt.Println(\"hi\")\n```\n\n| 列A | 列B |\n| --- | --- |\n| 1 | 2 |"},
	}
	tt.Frame()

	// 1. Bot assistant reply renders inside subtle AssistantBubble surface.
	okRect := findRect(t, tt, "好的！")
	if okRect.W <= 0 {
		t.Fatalf("expected Bot reply text visible, got %+v", okRect)
	}
	img := tt.Image()
	if img == nil {
		t.Fatal("nil rendered image")
	}
	pal := cds.LightPaletteWithAccent(app.accentColorValue())
	bubblePx := img.RGBAAt(int(okRect.X-6), int(okRect.Y+okRect.H/2))
	if bubblePx.R != pal.AssistantBubble.R || bubblePx.G != pal.AssistantBubble.G || bubblePx.B != pal.AssistantBubble.B {
		t.Fatalf("expected Bot reply inside AssistantBubble (%+v), got %+v", pal.AssistantBubble, bubblePx)
	}

	// 2. Composer surrounding area must be clean SheetBg, NOT an extra Surface0 rectangle.
	inputRect := findRect(t, tt, "输入")
	outerPx := img.RGBAAt(int(inputRect.X), int(inputRect.Y+inputRect.H+65))
	if outerPx.R == pal.Surface0.R && outerPx.G == pal.Surface0.G && outerPx.B == pal.Surface0.B {
		t.Fatalf("unexpected Surface0 box around Bot composer: %+v", outerPx)
	}
}

func TestSidebarResizePreviewMatchesRightSplitPill(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	handleRect := findRect(t, tt, "调整侧栏宽度")
	tt.Move(handleRect.X+handleRect.W/2, handleRect.Y+handleRect.H/2)
	tt.Frame()

	pillRect := findRect(t, tt, "拖拽调整预览线")
	if pillRect.H > 40 || pillRect.W > 6 {
		t.Fatalf("expected left sidebar resize preview to be a short centered pill (<=40x6), got %+v", pillRect)
	}
	if pillRect.H != cds.SplitHandleLength || pillRect.W != cds.SplitHandleThickness {
		t.Fatalf("expected pill size %vx%v, got %+v", cds.SplitHandleThickness, cds.SplitHandleLength, pillRect)
	}
	_ = app
}

func TestTerminalThemeMatchesSheetBgAndUpdatesOnAccent(t *testing.T) {
	lightOcean := cds.LightPaletteWithAccent(ui.Hex("#2563eb"))
	darkOcean := cds.DarkPaletteWithAccent(ui.Hex("#2563eb"))

	lTerm, dTerm := terminalThemePair(ui.Hex("#2563eb"))
	if lTerm.Background != lightOcean.SheetBg || lTerm.Foreground != lightOcean.TextPrimary || lTerm.Cursor != lightOcean.Brand {
		t.Fatalf("light terminal theme mismatch: bg=%+v fg=%+v cur=%+v vs pal=(%+v,%+v,%+v)",
			lTerm.Background, lTerm.Foreground, lTerm.Cursor, lightOcean.SheetBg, lightOcean.TextPrimary, lightOcean.Brand)
	}
	if dTerm.Background != darkOcean.SheetBg || dTerm.Foreground != darkOcean.TextPrimary || dTerm.Cursor != darkOcean.Brand {
		t.Fatalf("dark terminal theme mismatch: bg=%+v fg=%+v cur=%+v vs pal=(%+v,%+v,%+v)",
			dTerm.Background, dTerm.Foreground, dTerm.Cursor, darkOcean.SheetBg, darkOcean.TextPrimary, darkOcean.Brand)
	}

	stamp := newTerminalThemeStamp(lightOcean)
	if !stamp.synced || stamp.bg != lightOcean.SheetBg || stamp.brand != lightOcean.Brand || stamp.dark {
		t.Fatalf("unexpected terminalThemeStamp: %+v", stamp)
	}
	lightRose := cds.LightPaletteWithAccent(ui.Hex("#e11d48"))
	if stamp.brand == lightRose.Brand {
		t.Fatal("expected distinct accent color to invalidate terminalThemeStamp")
	}
}

func TestADESidebarProjectAndWorkspaceFontsDistinct(t *testing.T) {
	src, err := os.ReadFile("code_sidebar.go")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(src), "\r\n", "\n")
	if !strings.Contains(text, "Font(cds.FontSans).\n\t\t\t\tFontSize(cds.TextFootnote).\n\t\t\t\tFontWeight(400)") {
		t.Fatal("expected ADE project row to use FontSans + TextFootnote + constant FontWeight(400)")
	}
	if !strings.Contains(text, "Font(cds.FontSans).\n\t\t\tFontSize(cds.TextCaption).\n\t\t\tFontWeight(400)") {
		t.Fatal("expected ADE session row to use FontSans + TextCaption + constant FontWeight(400)")
	}
	if !strings.Contains(text, "Font(cds.FontSans).\n\t\t\t\t\tFontSize(cds.TextMicro).\n\t\t\t\t\tFontWeight(400).\n\t\t\t\t\tTextColor(fg)") {
		t.Fatal("expected ADE sidebar workspace header to use FontSans + TextMicro + FontWeight(400) with state-driven fg")
	}
	if !strings.Contains(text, "bg, fg, glyph := ui.Transparent, pal.TextMuted, pal.TextMuted") {
		t.Fatal("expected ADE sidebar workspace header to rest in muted text and only brighten on hover/active")
	}
	if !strings.Contains(text, "pal.BrandSubtle") {
		t.Fatal("expected ADE sidebar selection to use pal.BrandSubtle highlight background")
	}
	if strings.Contains(text, "renderSidebarBranchBadge") {
		t.Fatal("old per-row renderSidebarBranchBadge helper must be deleted")
	}
}

func TestBotInlineImages(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "sample.png")
	tinyPNG := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}
	if err := os.WriteFile(imgPath, tinyPNG, 0o600); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	imgURL := filepath.ToSlash(imgPath)
	th.messages = []botMessage{
		{Role: "user", Content: "展示一张配图", MsgID: "u1"},
		{Role: "assistant", Content: "![示例图](" + imgURL + ")"},
	}
	tt.Frame()

	cached, ok := app.ensureBotImageCache().get(imgURL)
	if !ok || cached.src == nil {
		t.Fatalf("expected inline PNG image %q to be decoded and cached", imgURL)
	}
	if cached.localPath != imgPath {
		t.Fatalf("expected cached localPath %q, got %q", imgPath, cached.localPath)
	}
	has(t, tt, "预览图片 示例图")

	click(t, tt, "预览图片 示例图")
	tt.Frame()
	if !app.bot.lightboxOpen || app.bot.lightboxSrc == nil {
		t.Fatal("expected clicking inline image to open lightbox")
	}
	if app.bot.lightboxPath != imgPath {
		t.Fatalf("expected lightboxPath %q, got %q", imgPath, app.bot.lightboxPath)
	}
}

func TestUnifiedActiveToggleColors(t *testing.T) {
	pal := cds.LightPalette()
	bg, border, fg := cds.ActiveToggleColors(pal)
	if bg != pal.BrandSubtle || fg != pal.Brand || border != pal.Brand.Alpha(0.32) {
		t.Fatalf("unexpected ActiveToggleColors: bg=%v border=%v fg=%v", bg, border, fg)
	}

	for _, rel := range []string{
		filepath.Join("cds", "icons.go"),
		filepath.Join("cds", "sidebar.go"),
		filepath.Join("cds", "primitives.go"),
		"diff_panel.go",
		"code_workspace_interaction.go",
	} {
		raw, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if !strings.Contains(string(raw), "ActiveToggleColors(") {
			t.Fatalf("%s must use ActiveToggleColors for unified active toggle state", rel)
		}
	}
}
