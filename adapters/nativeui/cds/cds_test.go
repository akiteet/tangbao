package cds

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/agent"
)

func TestAllIconsParse(t *testing.T) {
	required := []string{
		"chat", "code", "sidebar", "search", "settings", "plus", "close",
		"folder", "file", "diff", "terminal", "send", "stop", "check", "x",
		"warning", "chevron-down", "chevron-right", "memory", "shield", "shield-off", "lock",
		"shell-pwsh", "shell-powershell", "shell-cmd", "shell-git-bash", "shell-bash", "shell-zsh", "shell-fish", "shell-nu", "shell-msys2", "shell-cygwin", "shell-wsl", "shell-custom", "branch", "trash", "edit", "refresh", "download", "external",
		"model", "engine", "context", "fingerprint", "heart", "globe", "tangbao", "help", "info", "sliders", "puzzle", "keyboard",
	}

	for _, name := range required {
		svg := Icon(name)
		if svg == nil {
			t.Fatalf("required icon %q missing or failed to parse", name)
		}
		w, h := svg.Size()
		if w <= 0 || h <= 0 {
			t.Fatalf("icon %q has invalid size (%v, %v)", name, w, h)
		}
	}
	if len(IconNames()) < len(required) {
		t.Fatalf("IconNames() len = %d, want >= %d", len(IconNames()), len(required))
	}

	view := func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Row(c).Wrap().Gap(4).Padding(8).Children(func() {
			for _, name := range required {
				IconView(c, name, IconSizeMD, pal.TextPrimary)
			}
			IconButton(c, pal, "settings", "设置", true)
		})
	}
	tt := ui.NewTester(view, 480, 240)
	if _, ok := tt.Find("设置"); !ok {
		t.Fatal("expected IconButton labeled 设置 to render")
	}
}

func TestComposerSingleBorderAndInput(t *testing.T) {
	// Structural check: composer.go must call Border/BorderWidth exactly once
	// (on ComposerCard only) and must use ui.TextAreaBase, never ui.TextArea.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "composer.go", nil, 0)
	if err != nil {
		t.Fatalf("parse composer.go: %v", err)
	}
	borderCalls := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "Border", "BorderWidth":
			borderCalls++
		case "TextArea":
			t.Errorf("composer.go must use ui.TextAreaBase instead of ui.TextArea to avoid double borders")
		}
		return true
	})
	if borderCalls != 1 {
		t.Fatalf("expected exactly 1 Border call in composer.go, got %d", borderCalls)
	}

	// Render and verify click + type + send in headless Tester.
	var (
		draft string
		sent  string
	)
	view := func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Column(c).Fill().Padding(16).Children(func() {
			ComposerCard(c, pal, RadiusComposer, func() ui.Element {
				input := ComposerInput(c, pal, &draft, "")
				ComposerFooter(c, pal, nil, func() {
					ComposerActions(c, pal, false, strings.TrimSpace(draft) != "", func() {
						sent = draft
						draft = ""
					}, nil)
				})
				return input
			})
		})
	}

	tt := ui.NewTester(view, 600, 260)
	input, ok := tt.Find("输入")
	if !ok {
		t.Fatal("missing composer editor")
	}
	// The empty space between the editor and send button should focus the editor.
	tt.ClickAt(input.X+input.W/2, input.Y+input.H+Space2+4)
	tt.Type("你好糖包")
	if draft != "你好糖包" {
		t.Fatalf("draft = %q, want %q", draft, "你好糖包")
	}
	if err := tt.Click("发送"); err != nil {
		t.Fatalf("click 发送: %v", err)
	}
	if sent != "你好糖包" || draft != "" {
		t.Fatalf("after send: sent=%q draft=%q", sent, draft)
	}
}

func TestApprovalCardChineseButtonsAndOrder(t *testing.T) {
	state := ApprovalPending
	var decisions []string

	view := func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Column(c).Fill().Padding(16).Children(func() {
			ApprovalCard(c, pal, "执行终端命令", "bash", `{"cmd":"ls"}`, state, func(d string) {
				decisions = append(decisions, d)
			})
		})
	}

	tt := ui.NewTester(view, 720, 320)
	for _, forbidden := range []string{"Allow once", "Approval Demo", "Permission: ask", "Send"} {
		if tt.HasText(forbidden) {
			t.Fatalf("unexpected forbidden debug text %q in ApprovalCard", forbidden)
		}
	}

	rOnce, ok1 := tt.Find("单次批准")
	rAlways, ok2 := tt.Find("始终允许")
	rDeny, ok3 := tt.Find("拒绝")
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("missing Chinese approval buttons: once=%v always=%v deny=%v", ok1, ok2, ok3)
	}
	if !(rOnce.X < rAlways.X && rAlways.X < rDeny.X) {
		t.Fatalf("unexpected button order: once.X=%v always.X=%v deny.X=%v", rOnce.X, rAlways.X, rDeny.X)
	}
	if !tt.HasText("执行终端命令") || !tt.HasText("bash") || !tt.HasText("待审批") {
		t.Fatalf("expected simplified approval header with title, toolName, and single status badge, texts=%v", tt.Texts())
	}

	if err := tt.Click("单次批准"); err != nil {
		t.Fatalf("click 单次批准: %v", err)
	}
	if err := tt.Click("始终允许"); err != nil {
		t.Fatalf("click 始终允许: %v", err)
	}
	if err := tt.Click("拒绝"); err != nil {
		t.Fatalf("click 拒绝: %v", err)
	}
	want := []string{DecisionAllowOnce, DecisionAllowAlways, DecisionDeny}
	if len(decisions) != len(want) {
		t.Fatalf("decisions = %v, want %v", decisions, want)
	}
	for i := range want {
		if decisions[i] != want[i] {
			t.Fatalf("decisions[%d] = %q, want %q", i, decisions[i], want[i])
		}
	}

	state = ApprovalApproved
	tt.Frame()
	if !tt.HasText("已批准") || tt.HasText("单次批准") {
		t.Fatalf("expected resolved state 已批准 without action buttons, texts=%v", tt.Texts())
	}
}

func TestWorkspaceSwitcherToggle(t *testing.T) {
	ws := WorkspaceChat
	changed := 0

	view := func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Row(c).Padding(16).Children(func() {
			if WorkspaceSwitcher(c, pal, &ws, nil).Changed() {
				changed++
			}
		})
	}

	tt := ui.NewTester(view, 400, 160)
	if !tt.HasText("糖包") || !tt.HasText("糖码") {
		t.Fatalf("expected 糖包 and 糖码 labels, got %v", tt.Texts())
	}
	if err := tt.Click("糖码"); err != nil {
		t.Fatalf("click 糖码: %v", err)
	}
	if ws != WorkspaceCode {
		t.Fatalf("ws = %v, want WorkspaceCode", ws)
	}
	if changed != 1 {
		t.Fatalf("changed = %d, want 1", changed)
	}
	if err := tt.Click("糖包"); err != nil {
		t.Fatalf("click 糖包: %v", err)
	}
	if ws != WorkspaceChat {
		t.Fatalf("ws = %v, want WorkspaceChat", ws)
	}
	if changed != 2 {
		t.Fatalf("changed = %d, want 2", changed)
	}
}

func TestThinkingAccordionStreamAutoCollapse(t *testing.T) {
	open := true
	streaming := true
	longThinking := "正在分析依赖与接口设计" + "\n第一行\n第二行\n第三行\n第四行\n第五行\n第六行\n第七行\n第八行\n第九行\n第十行\n第十一行\n第十二行"

	view := func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Column(c).Fill().Padding(16).Children(func() {
			ThinkingAccordion(c, pal, &open, streaming, longThinking)
		})
	}

	tt := ui.NewTester(view, 560, 460)
	if !open {
		t.Fatal("expected ThinkingAccordion open while streaming=true")
	}
	if !tt.HasText("正在分析依赖与接口设计") {
		t.Fatal("expected thinking body visible while streaming")
	}
	boxRect, ok := tt.Find("思考内容框")
	if !ok || boxRect.H > 265 {
		t.Fatalf("expected thinking box height capped <= 265, got ok=%v rect=%+v", ok, boxRect)
	}

	streaming = false
	tt.Frame()
	if !open {
		t.Fatal("expected ThinkingAccordion to stay partially expanded when streaming ends")
	}
	if !tt.HasText("正在分析依赖与接口设计") {
		t.Fatal("expected thinking body still partially visible after streaming ends")
	}

	if err := tt.Click("思考过程"); err != nil {
		t.Fatalf("click 思考过程: %v", err)
	}
	if open || tt.HasText("正在分析依赖与接口设计") {
		t.Fatal("expected manual click to collapse ThinkingAccordion")
	}
	if err := tt.Click("思考过程"); err != nil {
		t.Fatalf("reclick 思考过程: %v", err)
	}
	if !open || !tt.HasText("正在分析依赖与接口设计") {
		t.Fatal("expected manual click to reopen ThinkingAccordion")
	}
}

func TestShellOverlaysAndSettingsPrimitives(t *testing.T) {
	t.Run("SidebarAndTopBar", func(t *testing.T) {
		collapsed := false
		settingsClicks := 0
		phase := RunPhaseIdle
		view := func(c *ui.Context) {
			pal, _, dark := Resolve(c, ThemeLight)
			c.SetTheme(Theme(dark))
			ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
				SidebarShell(c, pal, collapsed,
					func() {
						if IconButton(c, pal, "sidebar", "折叠侧栏", false).Clicked() {
							collapsed = !collapsed
						}
					},
					func() {
						if collapsed {
							RailButton(c, pal, "chat", "糖包", true)
						} else {
							NavSectionHeader(c, pal, "最近会话")
							NavRow(c, pal, "日常问答", "刚刚", true, "chat")
						}
					},
					func() {
						BrandFooter(c, pal, collapsed, func() { settingsClicks++ })
					},
				)
				ui.Column(c).Grow(1).MinWidth(0).Children(func() {
					TopBar(c, pal,
						func() {
							Chip(c, pal, "主模型", ToneNeutral)
							RunStatusCapsule(c, pal, phase, "")
							HelpTipButton(c, pal, "点击查看详细说明")
						},
						func() {
							ContextMeter(c, pal, 7200, 10000)
						},
					)
					MarkdownColumn(c, func() {
						ToolRow(c, pal, "read_file", "running", "读取配置文件")
						EmptyState(c, pal, "开始新对话", "输入你的问题即可开始")
						UserBubble(c, pal, "帮我整理需求")
					})
				})
			})
		}

		tt := ui.NewTester(view, 960, 540)
		tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72, Right: 120})
		if !tt.HasText("糖包") || !tt.HasText("72%") || !tt.HasText("运行中") {
			t.Fatalf("missing expected shell elements: %v", tt.Texts())
		}
		if tt.HasText("思考中") || tt.HasText("执行工具中") {
			t.Fatal("RunStatusCapsule must stay hidden when phase is RunPhaseIdle")
		}
		phase = RunPhaseTool
		tt.Frame()
		if !tt.HasText("执行工具中") {
			t.Fatal("RunStatusCapsule should display 执行工具中 when phase=RunPhaseTool")
		}
		phase = RunPhaseThinking
		tt.Frame()
		if !tt.HasText("思考中") {
			t.Fatal("RunStatusCapsule should display 思考中 when phase=RunPhaseThinking")
		}
		if tt.HasText("点击查看详细说明") {
			t.Fatal("HelpTipButton popover should stay closed before click")
		}
		if err := tt.Click("说明"); err != nil {
			t.Fatalf("click 说明: %v", err)
		}
		if !tt.HasText("点击查看详细说明") {
			t.Fatal("HelpTipButton popover should display help text after click")
		}
		if err := tt.Click("设置"); err != nil {
			t.Fatalf("click 设置: %v", err)
		}
		if settingsClicks != 1 {
			t.Fatalf("settingsClicks = %d, want 1", settingsClicks)
		}
	})

	t.Run("DrawerAndConfirmDialog", func(t *testing.T) {
		drawerOpen := false
		confirmOpen := false
		confirmed := false
		view := func(c *ui.Context) {
			pal, _, dark := Resolve(c, ThemeLight)
			c.SetTheme(Theme(dark))
			ui.Row(c).Padding(16).Gap(8).Children(func() {
				if Button(c, pal, "打开抽屉", ButtonSecondary).Clicked() {
					drawerOpen = true
				}
				if DangerButton(c, pal, "删除会话").Clicked() {
					confirmOpen = true
				}
			})
			Drawer(c, pal, &drawerOpen, "任务详情", func() {
				ui.Text(c, "抽屉正文")
			})
			ConfirmDialog(c, pal, &confirmOpen, "删除确认", "删除后不可恢复", "确认删除", "取消", true, func() {
				confirmed = true
			})
		}

		tt := ui.NewTester(view, 800, 500)
		if tt.HasText("抽屉正文") {
			t.Fatal("Drawer must be collapsed by default")
		}
		if err := tt.Click("打开抽屉"); err != nil {
			t.Fatalf("click 打开抽屉: %v", err)
		}
		if !drawerOpen || !tt.HasText("抽屉正文") {
			t.Fatal("expected Drawer open with 抽屉正文")
		}
		if err := tt.Click("关闭"); err != nil {
			t.Fatalf("click 关闭: %v", err)
		}
		if drawerOpen {
			t.Fatal("expected Drawer closed after clicking 关闭")
		}
		if err := tt.Click("删除会话"); err != nil {
			t.Fatalf("click 删除会话: %v", err)
		}
		if !confirmOpen || !tt.HasText("删除后不可恢复") {
			t.Fatal("expected ConfirmDialog open")
		}
		if err := tt.Click("确认删除"); err != nil {
			t.Fatalf("click 确认删除: %v", err)
		}
		if confirmOpen || !confirmed {
			t.Fatalf("expected ConfirmDialog confirmed and closed: open=%v confirmed=%v", confirmOpen, confirmed)
		}
	})

	t.Run("CommandPalette", func(t *testing.T) {
		open := true
		query := ""
		ranID := ""
		items := []CommandItem{
			{ID: "new-chat", Title: "新建对话", Subtitle: "开启新会话", Category: "会话", Icon: "plus"},
			{ID: "open-settings", Title: "打开设置", Subtitle: "偏好与模型密钥", Category: "系统", Icon: "settings"},
		}
		view := func(c *ui.Context) {
			pal, _, dark := Resolve(c, ThemeLight)
			c.SetTheme(Theme(dark))
			CommandPalette(c, pal, &open, &query, items, func(id string) { ranID = id })
		}
		tt := ui.NewTester(view, 800, 500)
		if !tt.HasText("新建对话") || !tt.HasText("打开设置") {
			t.Fatalf("expected command items visible, got %v", tt.Texts())
		}
		if err := tt.Click("打开设置"); err != nil {
			t.Fatalf("click 打开设置: %v", err)
		}
		if open || ranID != "open-settings" {
			t.Fatalf("expected open=false ranID=open-settings, got open=%v ranID=%q", open, ranID)
		}
	})

	t.Run("SettingsNav", func(t *testing.T) {
		selected := 0
		items := []SettingsNavItem{
			{Label: "通用", Icon: "sliders"},
			{Label: "模型", Icon: "model"},
			{Label: "安全", Icon: "shield"},
		}
		for _, mode := range []ThemeMode{ThemeLight, ThemeDark} {
			selected = 0
			view := func(c *ui.Context) {
				pal, _, dark := Resolve(c, mode)
				c.SetTheme(Theme(dark))
				ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
					SettingsNav(c, pal, items, &selected)
					ui.Column(c).Grow(1).Padding(PagePadding).Children(func() {
						SettingsSection(c, pal, "外观", "主题与动效偏好", func() {
							SettingRow(c, pal, "深色模式", "跟随系统或手动切换", func() {
								Chip(c, pal, "自动", ToneNeutral)
							})
						})
					})
				})
			}
			tt := ui.NewTester(view, 760, 400)
			if err := tt.Click("安全"); err != nil {
				t.Fatalf("mode %v click 安全: %v", mode, err)
			}
			if selected != 2 {
				t.Fatalf("mode %v selected = %d, want 2", mode, selected)
			}
		}
	})
}

func TestNoForbiddenDebugCopyInSources(t *testing.T) {
	files := []string{
		"tokens.go", "icons.go", "primitives.go", "sidebar.go",
		"topbar.go", "composer.go", "overlays.go", "chat.go", "settings.go",
	}
	forbidden := []string{
		"Approval Demo", "Stream Demo", "Permission: ask", "Allow once", "COMPANION/SESSIONS",
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(data)
		for _, bad := range forbidden {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains forbidden debug string %q", name, bad)
			}
		}
	}
}

func TestS3PSettingsModalTitleBarClearance(t *testing.T) {
	for _, bar := range []ui.TitleBar{{}, {Height: 44, Left: 72, Right: 120}} {
		open := true
		view := func(c *ui.Context) {
			pal, _, dark := Resolve(c, ThemeLight)
			c.SetTheme(Theme(dark))
			SettingsModal(c, pal, &open, func() { ui.Text(c, "内容") })
		}
		tt := ui.NewTester(view, 1280, 820)
		tt.SetTitleBar(bar)
		panel, ok := tt.Find("偏好与密钥设置")
		if !ok {
			t.Fatal("missing settings panel")
		}
		close, ok := tt.Find("关闭设置")
		if !ok {
			t.Fatal("missing close button")
		}
		if close.X < panel.X || close.Y < panel.Y+8 || close.X+close.W > panel.X+panel.W || close.Y+close.H > panel.Y+panel.H || close.X > panel.X+panel.W-8 {
			t.Fatalf("bar=%+v panel=%+v close=%+v", bar, panel, close)
		}
		if bar.Right > 0 && close.Y < bar.Height && close.X+close.W > 1280-bar.Right {
			t.Fatalf("close overlaps title controls: bar=%+v close=%+v", bar, close)
		}
		if err := tt.Click("关闭设置"); err != nil || open {
			t.Fatalf("close: open=%v err=%v", open, err)
		}
	}
}

func TestToolActionMetaAndCompactToolRow(t *testing.T) {
	cases := []struct {
		name string
		want string
		icon string
	}{
		{"bash", "运行命令", "terminal"},
		{"bash_output", "读取终端输出", "terminal"},
		{"kill_bash", "停止命令", "stop"},
		{"read", "读取文件", "file"},
		{"read_file", "读取文件", "file"},
		{"write", "写入文件", "file"},
		{"write_file", "写入文件", "file"},
		{"edit", "编辑文件", "file"},
		{"edit_file", "编辑文件", "file"},
		{"glob", "浏览目录", "folder"},
		{"list_dir", "浏览目录", "folder"},
		{"ls", "浏览目录", "folder"},
		{"grep", "搜索代码", "search"},
		{"search", "搜索代码", "search"},
		{"web_fetch", "读取网页", "globe"},
		{"web_search", "搜索网页", "search"},
		{"todo", "更新任务清单", "check"},
		{"memory_read", "检索记忆", "memory"},
		{"memory_search", "检索记忆", "memory"},
		{"memory_write", "更新记忆", "memory"},
		{"memory_save", "更新记忆", "memory"},
		{"mcp__github__inspect_pull_request", "Inspect Pull Request", "code"},
	}
	for _, tc := range cases {
		gotAction, gotIcon := ToolActionMeta(tc.name)
		if gotAction != tc.want || gotIcon != tc.icon {
			t.Fatalf("ToolActionMeta(%q) = (%q, %q), want (%q, %q)", tc.name, gotAction, gotIcon, tc.want, tc.icon)
		}
		if strings.Contains(gotAction, "_") {
			t.Fatalf("ToolActionMeta(%q) leaked snake_case %q", tc.name, gotAction)
		}
	}

	view := func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Column(c).Fill().Padding(16).Children(func() {
			ToolRow(c, pal, "bash_output", "success", "go test ./...").Label("bash-out-row")
			ToolRow(c, pal, "grep", "running", "TopbarStatsBar").Label("grep-row")
		})
	}
	tt := ui.NewTester(view, 640, 160)
	if tt.HasText("bash_output") {
		t.Fatalf("raw bash_output leaked into rendered texts: %v", tt.Texts())
	}
	if !tt.HasText("读取终端输出") || !tt.HasText("go test ./...") || !tt.HasText("搜索代码") || !tt.HasText("TopbarStatsBar") {
		t.Fatalf("expected Chinese labels and inline summaries for all tools, got %v", tt.Texts())
	}
	r, ok := tt.Find("bash-out-row")
	if !ok || r.H != 26 {
		t.Fatalf("expected refined 26px ToolRow height, got ok=%v rect=%+v", ok, r)
	}
}

func TestMotionPrimitivesAttachmentsAndTurnFolding(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "sample.png")
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 200, G: 100, B: 60, A: 255})
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	txtPath := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txtPath, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}

	open := false
	view := func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Column(c).Fill().Padding(16).Gap(8).Children(func() {
			Spinner(c, pal, 14, pal.Brand)
			ThinkingWave(c, pal, pal.Brand)
			ProgressRing(c, pal, 16, 2, 0.5, pal.Brand, pal.Border)
			StatusIndicator(c, pal, StatusRunning)
			PlanChecklist(c, pal, []PlanEntry{
				{Text: "Step 1", Status: StatusSuccess},
				{Text: "Step 2", Status: StatusRunning},
				{Text: "Step 3", Status: StatusPending},
			})
			TurnProcess(c, pal, &open, 0, 2, false, func() {
				ToolRow(c, pal, "web_fetch", "success", "https://example.com")
				ToolRow(c, pal, "web_search", "success", "tangbao")
			})
			UserBubbleWidthWithAttachments(c, pal, "> quoted line\n\nlook at these", []agent.Attachment{
				{Path: imgPath},
				{Path: txtPath},
			}, ChatWidthCompact)
		})
	}
	tt := ui.NewTester(view, 760, 600)
	if !tt.HasText("1/3") {
		t.Fatalf("expected compact 1/3 todo ratio, got %v", tt.Texts())
	}
	if !tt.HasText("调用 2 项工具") || tt.HasText("https://example.com") {
		t.Fatalf("expected 2-tool turn collapsed by default, got %v", tt.Texts())
	}
	if _, ok := tt.Find("预览图片 1"); !ok {
		t.Fatalf("expected sent image attachment rendered as clickable thumbnail, texts=%v", tt.Texts())
	}
	if !tt.HasText("notes.txt") || !tt.HasText("quoted line") || !tt.HasText("look at these") {
		t.Fatalf("expected file chip, quote, and body rendered, got %v", tt.Texts())
	}
	if err := tt.Click("调用 2 项工具"); err != nil {
		t.Fatalf("expand TurnProcess: %v", err)
	}
	if !tt.HasText("https://example.com") {
		t.Fatalf("expected expanded tool rows visible, got %v", tt.Texts())
	}
}

func TestTurnProcessSingleToolFoldsAndExpandsInTranscript(t *testing.T) {
	open := false
	view := func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Column(c).Fill().Padding(16).Children(func() {
			TurnProcess(c, pal, &open, 0, 1, false, func() {
				ToolRow(c, pal, "web_search", "success", "single query")
				for i := 0; i < 20; i++ {
					ui.Text(c, "extra search line").FontSize(TextCaption)
				}
			})
		})
	}
	tt := ui.NewTester(view, 760, 600)
	if !tt.HasText("调用 1 项工具") || tt.HasText("single query") {
		t.Fatalf("expected single tool turn collapsed by default, texts=%v", tt.Texts())
	}
	if err := tt.Click("调用 1 项工具"); err != nil {
		t.Fatalf("expand single-tool TurnProcess: %v", err)
	}
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("single query") {
		t.Fatalf("expected single tool row visible after expand, texts=%v", tt.Texts())
	}
	bodyRect, ok := tt.Find("过程内容")
	if !ok {
		t.Fatalf("expected expanded process column, texts=%v", tt.Texts())
	}
	if bodyRect.H <= 150 {
		t.Fatalf("expected expanded short process column without scroll trap, got %.1f", bodyRect.H)
	}
}

func TestBoundedAttachmentPreviewCacheLRU(t *testing.T) {
	cache := newBoundedAttachmentPreviewCache(3)
	cache.put("a", cachedAttachmentPreview{isImage: true})
	cache.put("b", cachedAttachmentPreview{isImage: true})
	cache.put("c", cachedAttachmentPreview{isImage: true})
	if cache.len() != 3 {
		t.Fatalf("len=%d want 3", cache.len())
	}
	// Promote "a" so "b" becomes least-recently used.
	if _, ok := cache.get("a"); !ok {
		t.Fatal("expected hit for a")
	}
	cache.put("d", cachedAttachmentPreview{isImage: true})
	if cache.len() != 3 {
		t.Fatalf("len=%d want 3 after eviction", cache.len())
	}
	if _, ok := cache.get("b"); ok {
		t.Fatal("expected LRU entry b to be evicted")
	}
	for _, k := range []string{"a", "c", "d"} {
		if _, ok := cache.get(k); !ok {
			t.Fatalf("expected entry %q retained", k)
		}
	}
}

func TestButtonReleaseAtPressedEdge(t *testing.T) {
	clicks := 0
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := Resolve(c, ThemeLight)
		ui.Column(c).Fill().Padding(16).Children(func() {
			if Button(c, pal, "test button", ButtonPrimary).Width(240).Clicked() {
				clicks++
			}
		})
	}, 400, 120)
	r, ok := tt.Find("test button")
	if !ok {
		t.Fatal("missing button")
	}
	x, y := r.X+r.W-1, r.Y+r.H/2
	tt.Press(x, y)
	tt.Advance(200 * time.Millisecond)
	tt.Release(x, y)
	if clicks != 1 {
		t.Fatalf("stationary edge click delivered %d times", clicks)
	}
}

func TestIconButtonReleaseAtPressedEdge(t *testing.T) {
	actionClicks, iconClicks := 0, 0
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := Resolve(c, ThemeLight)
		ui.Row(c).Fill().Padding(16).Gap(8).Children(func() {
			if IconAction(c, pal, "save", "保存", ButtonPrimary, ButtonMD).Clicked() {
				actionClicks++
			}
			if IconButton(c, pal, "copy", "复制", false).Clicked() {
				iconClicks++
			}
		})
	}, 320, 120)
	for _, tc := range []struct {
		label  string
		clicks *int
	}{
		{"保存", &actionClicks},
		{"复制", &iconClicks},
	} {
		r, ok := tt.Find(tc.label)
		if !ok {
			t.Fatalf("missing %s", tc.label)
		}
		x, y := r.X+r.W-1, r.Y+r.H/2
		tt.Press(x, y)
		tt.Advance(200 * time.Millisecond)
		tt.Release(x, y)
		if *tc.clicks != 1 {
			t.Fatalf("%s stationary edge click delivered %d times", tc.label, *tc.clicks)
		}
	}
}

func TestSegmentedTrackAndChoiceButtonBorders(t *testing.T) {
	selected := 0
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := Resolve(c, ThemeLight)
		ui.Column(c).Fill().Background(pal.Surface1).Padding(16).Gap(12).Children(func() {
			SegmentedTrack(c, pal, func() {
				if SegmentedOption(c, pal, "选项一", selected == 0, false).Clicked() {
					selected = 0
				}
				if SegmentedOption(c, pal, "选项二", selected == 1, false).Clicked() {
					selected = 1
				}
			}).Label("分段轨道")
			ChoiceButton(c, pal, "独立选项", false, false).Label("独立未选")
		})
	}, 320, 140)
	tt.Frame()
	trackRect, ok := tt.Find("分段轨道")
	if !ok || trackRect.W <= 0 || trackRect.H <= 0 {
		t.Fatalf("missing segmented track: %+v", trackRect)
	}
	img := tt.Image()
	if img == nil {
		t.Fatal("nil rendered image")
	}
	// Check that top border pixel of SegmentedTrack contrasts with Surface1 background.
	bg := img.RGBAAt(4, 4)
	borderPx := img.RGBAAt(int(trackRect.X+trackRect.W/2), int(trackRect.Y))
	if borderPx == bg {
		t.Fatalf("SegmentedTrack outer border invisible against Surface1: bg=%v border=%v", bg, borderPx)
	}
	choiceRect, ok := tt.Find("独立未选")
	if !ok {
		t.Fatal("missing ChoiceButton")
	}
	choiceBorder := img.RGBAAt(int(choiceRect.X+choiceRect.W/2), int(choiceRect.Y))
	if choiceBorder == bg {
		t.Fatalf("ChoiceButton outer border invisible against Surface1: bg=%v border=%v", bg, choiceBorder)
	}
	if err := tt.Click("选项二"); err != nil {
		t.Fatal(err)
	}
	if selected != 1 {
		t.Fatalf("selected=%d, want 1", selected)
	}
}

func TestArcFloatingPaletteTokensAndBorderlessSidebar(t *testing.T) {
	accent, _, ok := ParseAccentHex("#2563eb")
	if !ok {
		t.Fatal("failed to parse ocean accent")
	}
	light := LightPaletteWithAccent(accent)
	dark := DarkPaletteWithAccent(accent)
	if light.CanvasBg == light.SheetBg || dark.CanvasBg == dark.SheetBg {
		t.Fatal("expected Arc CanvasBg and SheetBg to stay distinct in both light and dark modes")
	}
	if light.CanvasBg.B <= light.CanvasBg.R || dark.CanvasBg.B <= dark.CanvasBg.R {
		t.Fatalf("expected blue accent micro-injection on CanvasBg, got light=%+v dark=%+v", light.CanvasBg, dark.CanvasBg)
	}
}

func TestWorkspaceSwitcherOuterBorderAndTypographyAndBubbles(t *testing.T) {
	ws := WorkspaceChat
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := Resolve(c, ThemeLight)
		ui.Column(c).Fill().Background(pal.CanvasBg).Padding(16).Gap(12).Children(func() {
			WorkspaceSwitcher(c, pal, &ws, nil)
			SegmentedTrack(c, pal, func() {
				SegmentedOption(c, pal, "分段项", true, false).Label("分段尺寸")
			})
			ChoiceButton(c, pal, "独立项", false, false).Label("独立尺寸")
			TurnStatusRow(c, pal, TurnStatus{
				Phase:     TurnPhaseThinking,
				Label:     "正在思考…",
				Detail:    "bot_sidebar.go",
				StepCount: 2,
				Elapsed:   3 * time.Second,
			}).Label("状态行")
			AssistantBubbleWidth(c, pal, ChatWidthMedium, func() {
				ui.Text(c, "短回复").FontSize(TextBody).TextColor(pal.TextPrimary)
			}).Label("助手气泡")
		})
	}, 480, 320)
	tt.Frame()

	// 1. WorkspaceSwitcher renders an outer border pixel contrasting with CanvasBg.
	swRect, ok := tt.Find("工作区切换")
	if !ok {
		t.Fatal("missing 工作区切换")
	}
	img := tt.Image()
	bg := img.RGBAAt(4, 4)
	borderPx := img.RGBAAt(int(swRect.X+swRect.W/2), int(swRect.Y))
	if borderPx == bg {
		t.Fatalf("WorkspaceSwitcher outer border invisible against CanvasBg: bg=%v border=%v", bg, borderPx)
	}

	// 2. SegmentedOption and ChoiceButton maintain unshrunk ButtonHeightSM (>= 28 DIP).
	segRect, ok := tt.Find("分段尺寸")
	if !ok || segRect.H < ButtonHeightSM {
		t.Fatalf("SegmentedOption height=%.1f, want >= %.1f", segRect.H, ButtonHeightSM)
	}
	choiceRect, ok := tt.Find("独立尺寸")
	if !ok || choiceRect.H < ButtonHeightSM {
		t.Fatalf("ChoiceButton height=%.1f, want >= %.1f", choiceRect.H, ButtonHeightSM)
	}

	// 3. TurnStatusRow renders borderless transparent compact left-aligned 26px status strip
	// with detail, steps, and elapsed time packed together instead of split across full width.
	statusRect, ok := tt.Find("状态行")
	if !ok {
		t.Fatal("missing 状态行")
	}
	if statusRect.H < 25 || statusRect.H > 27 {
		t.Fatalf("expected TurnStatusRow height == 26, got %.1f", statusRect.H)
	}
	if statusRect.W >= 360 {
		t.Fatalf("expected compact shrink-wrapped TurnStatusRow, got W=%.1f in 480px viewport", statusRect.W)
	}
	statusEdgePx := img.RGBAAt(int(statusRect.X+statusRect.W/2), int(statusRect.Y))
	if statusEdgePx != bg {
		t.Fatalf("expected borderless transparent TurnStatusRow matching CanvasBg (%v), got %v", bg, statusEdgePx)
	}
	for _, want := range []string{"正在思考…", "bot_sidebar.go", "2 步", "3s"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in TurnStatusRow, texts=%v", want, tt.Texts())
		}
	}
	detailRect, ok := tt.Find("bot_sidebar.go")
	if !ok {
		t.Fatal("missing detail rect")
	}
	elapsedRect, ok := tt.Find("3s")
	if !ok {
		t.Fatal("missing elapsed rect")
	}
	if elapsedRect.X <= detailRect.X+detailRect.W {
		t.Fatalf("expected elapsed time to the right of detail: detail=%+v elapsed=%+v", detailRect, elapsedRect)
	}
	if elapsedRect.X-(detailRect.X+detailRect.W) > 120 {
		t.Fatalf("expected elapsed time compactly next to detail/shimmer, not pinned far right: detail=%+v elapsed=%+v", detailRect, elapsedRect)
	}

	// 4. AssistantBubbleWidth shrink-wraps compact replies on AssistantBubble surface.
	bubbleRect, ok := tt.Find("助手气泡")
	if !ok {
		t.Fatal("missing 助手气泡")
	}
	if bubbleRect.W >= 260 {
		t.Fatalf("expected AssistantBubbleWidth to shrink-wrap compact reply, got W=%.1f", bubbleRect.W)
	}
}

func TestForkIconAndTurnStatusRowLongDetailTruncation(t *testing.T) {
	fork := Icon("fork")
	if fork == nil {
		t.Fatal("expected fork icon registered in iconRegistry")
	}
	if fork == Icon("plus") || fork == Icon("branch") {
		t.Fatal("expected fork icon to be distinct from plus and branch")
	}

	const vpW = 320
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := Resolve(c, ThemeLight)
		ui.Column(c).Fill().Background(pal.CanvasBg).Padding(12).Children(func() {
			TurnStatusRow(c, pal, TurnStatus{
				Phase:     TurnPhaseTool,
				Label:     "正在执行工具…",
				Detail:    "adapters/nativeui/very/deeply/nested/path/to/some/extremely/long/source/file.go",
				StepCount: 4,
				Elapsed:   12 * time.Second,
			}).Label("长状态行")
		})
	}, vpW, 100)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	rowRect, ok := tt.Find("长状态行")
	if !ok {
		t.Fatal("missing 长状态行")
	}
	if rowRect.X+rowRect.W > vpW {
		t.Fatalf("TurnStatusRow overflowed viewport: row=%+v vpW=%d", rowRect, vpW)
	}
	elapsedRect, ok := tt.Find("12s")
	if !ok {
		t.Fatalf("expected elapsed time visible with long detail, texts=%v", tt.Texts())
	}
	if elapsedRect.X+elapsedRect.W > vpW {
		t.Fatalf("elapsed time overflowed viewport: elapsed=%+v vpW=%d", elapsedRect, vpW)
	}
}

func TestFloatingSplitResizesAndUsesSplitGap(t *testing.T) {
	pct := float32(50)
	var pal Palette
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ = Resolve(c, ThemeLight)
		ui.Box(c).Fill().Background(pal.CanvasBg).Children(func() {
			FloatingSplit(c, pal, &pct, false,
				func() { FloatingSheet(c, pal).Label("左面板") },
				func() { FloatingSheet(c, pal).Label("右面板") },
			)
		})
	}, 606, 200)
	tt.Frame()

	leftRect, ok := tt.Find("左面板")
	if !ok {
		t.Fatal("missing 左面板")
	}
	rightRect, ok := tt.Find("右面板")
	if !ok {
		t.Fatal("missing 右面板")
	}
	gap := rightRect.X - (leftRect.X + leftRect.W)
	if gap < SplitGap-0.5 || gap > SplitGap+0.5 {
		t.Fatalf("expected SplitGap %.1f between peer sheets, got %.2f (left=%+v right=%+v)", SplitGap, gap, leftRect, rightRect)
	}
	if splitRect, ok := tt.Find("调整分栏大小"); !ok || splitRect.W < SplitGap-0.5 {
		t.Fatalf("missing FloatingSplit splitter handle: %+v", splitRect)
	} else {
		cx, cy := splitRect.X+splitRect.W/2, splitRect.Y+splitRect.H/2
		tt.Press(cx, cy)
		tt.Move(cx+60, cy)
		tt.Release(cx+60, cy)
		if pct <= 55 {
			t.Fatalf("expected FloatingSplit drag right to increase pct > 55, got %.2f", pct)
		}
	}
}

func TestFloatingSplitWithCommitFiresOnlyOnRelease(t *testing.T) {
	pct := float32(50)
	commits := 0
	lastCommitted := float32(0)
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := Resolve(c, ThemeLight)
		ui.Box(c).Fill().Background(pal.CanvasBg).Children(func() {
			FloatingSplitWithCommit(c, pal, &pct, false,
				func() { FloatingSheet(c, pal).Label("左面板") },
				func() { FloatingSheet(c, pal).Label("右面板") },
				func(v float32) {
					commits++
					lastCommitted = v
				},
			)
		})
	}, 606, 200)
	tt.Frame()

	splitRect, ok := tt.Find("调整分栏大小")
	if !ok {
		t.Fatal("missing FloatingSplit splitter handle")
	}
	cx, cy := splitRect.X+splitRect.W/2, splitRect.Y+splitRect.H/2
	tt.Press(cx, cy)
	tt.Move(cx+20, cy)
	tt.Move(cx+40, cy)
	tt.Move(cx+60, cy)
	if commits != 0 {
		t.Fatalf("expected 0 commits during drag, got %d", commits)
	}
	tt.Release(cx+60, cy)
	tt.Frame()
	if commits != 1 {
		t.Fatalf("expected exactly 1 commit on release, got %d", commits)
	}
	if lastCommitted <= 55 {
		t.Fatalf("expected committed pct > 55, got %.2f", lastCommitted)
	}
}

func TestParseLeadingSlashCommandAndBrands(t *testing.T) {
	cases := []struct {
		in       string
		wantCmd  string
		wantRest string
		wantSp   bool
		wantOK   bool
	}{
		{"/review", "review", "", false, true},
		{"/review ", "review", " ", true, true},
		{"/review src/main.go", "review", " src/main.go", true, true},
		{"/code-review\nline2", "code-review", "\nline2", true, true},
		{"/usr/bin/env", "", "", false, false},
		{"/", "", "", false, false},
		{"hello /review", "", "", false, false},
	}
	for _, tc := range cases {
		cmd, rest, hasSp, ok := ParseLeadingSlashCommand(tc.in)
		if cmd != tc.wantCmd || rest != tc.wantRest || hasSp != tc.wantSp || ok != tc.wantOK {
			t.Fatalf("ParseLeadingSlashCommand(%q) = (%q, %q, %v, %v), want (%q, %q, %v, %v)",
				tc.in, cmd, rest, hasSp, ok, tc.wantCmd, tc.wantRest, tc.wantSp, tc.wantOK)
		}
	}

	// Short model IDs must map to their model vendor brand, not fall back to engine logos.
	for _, tc := range []struct {
		hint, want string
	}{
		{"opus", "claude"},
		{"sonnet", "claude"},
		{"haiku", "claude"},
		{"fable", "claude"},
		{"claude-fable", "claude"},
		{"claude-fable-4", "claude"},
		{"hy4std", "hunyuan"},
		{"hy4flash-free", "hunyuan"},
	} {
		if got := DetectBrand(tc.hint); got != tc.want {
			t.Fatalf("DetectBrand(%q) = %q, want %q", tc.hint, got, tc.want)
		}
	}
}

func TestComposerSlashInlineBoldAndBackspaceAndUserBubbleRichText(t *testing.T) {
	draft := "/review "
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Column(c).Fill().Padding(16).Gap(12).Children(func() {
			UserBubbleWidthWithAttachments(c, pal, "/review src/main.go", nil, ChatWidthCompact)
			ComposerCard(c, pal, RadiusComposer, func() ui.Element {
				input := ComposerInput(c, pal, &draft, "")
				ApplyComposerSlashHighlight(input, pal, draft)
				return input
			})
		})
	}, 640, 320)
	tt.Frame()

	// Sent user bubble must render clean inline RichText 'review src/main.go' with '/' stripped and zero pill wrapper.
	if _, ok := tt.Find("技能 /review"); ok {
		t.Fatalf("expected sent user bubble to use inline RichText instead of boxed SlashSkillChip")
	}
	if !tt.HasText("review src/main.go") {
		t.Fatalf("expected sent user bubble inline text 'review src/main.go', got texts=%v", tt.Texts())
	}
	if tt.HasText("/review src/main.go") {
		t.Fatalf("expected sent user bubble to strip leading '/' from skill span, got texts=%v", tt.Texts())
	}

	// Focus input at end of "/review " and press Backspace once -> entire "/review " removed atomically by MyGo.
	tt.Click("输入")
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if draft != "" {
		t.Fatalf("Backspace on '/review ' left draft=%q, want empty", draft)
	}

	// Typing "/rev" without a trailing space must NOT be atomic: Backspace removes only 'v'.
	tt.Type("/rev")
	tt.Frame()
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if draft != "/re" {
		t.Fatalf("Backspace while typing mid-word '/rev' left draft=%q, want '/re'", draft)
	}

	// Finalized "/review ok" is atomic: Left from index 8 jumps straight to 0; Delete removes "/review ".
	draft = "/review ok"
	tt.Frame()
	tt.Click("输入")
	tt.Key(0, ui.KeyLeft) // from 10 -> 9
	tt.Key(0, ui.KeyLeft) // from 9 -> 8 (right after "/review ")
	tt.Key(0, ui.KeyLeft) // jumps atomically across "/review " -> 0
	tt.Key(0, ui.KeyDelete)
	tt.Frame()
	if draft != "ok" {
		t.Fatalf("atomic Left+Delete on '/review ok' left draft=%q, want 'ok'", draft)
	}
}

func TestImageLightboxCopyButtonIsIconOnlySquarePill(t *testing.T) {
	open := true
	bmp := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 32, 32)))
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Box(c).Fill().Children(func() {
			ImageLightboxWithPath(c, pal, &open, bmp, "C:\\tmp\\sample.png")
		})
	}, 640, 480)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	copyHit, ok := tt.Find("复制图片")
	if !ok {
		t.Fatalf("expected lightbox copy button with accessibility label '复制图片'")
	}
	closeHit, ok := tt.Find("关闭预览")
	if !ok {
		t.Fatalf("expected lightbox close button with accessibility label '关闭预览'")
	}
	if copyHit.W != ButtonHeightSM || copyHit.H != ButtonHeightSM {
		t.Fatalf("expected icon-only square copy button %vx%v, got %vx%v", ButtonHeightSM, ButtonHeightSM, copyHit.W, copyHit.H)
	}
	if copyHit.W != closeHit.W || copyHit.H != closeHit.H {
		t.Fatalf("expected copy button size %vx%v to match close button %vx%v", copyHit.W, copyHit.H, closeHit.W, closeHit.H)
	}
	copyTextCount := 0
	for _, txt := range tt.Texts() {
		if txt == "复制图片" {
			copyTextCount++
		}
		if txt == "已复制" {
			t.Fatalf("expected icon-only copy button with no '已复制' text, got texts=%v", tt.Texts())
		}
	}
	// tt.Texts() includes the button's accessibility Label("复制图片") once; a child ui.Text would appear twice.
	if copyTextCount != 1 {
		t.Fatalf("expected only accessibility label '复制图片' (count=1), got count=%d in texts=%v", copyTextCount, tt.Texts())
	}
}

func TestShellBrandIconsDistinctAndParse(t *testing.T) {
	keys := []string{
		"shell-pwsh",
		"shell-powershell",
		"shell-cmd",
		"shell-git-bash",
		"shell-bash",
		"shell-zsh",
		"shell-fish",
		"shell-nu",
		"shell-msys2",
		"shell-cygwin",
		"shell-wsl",
		"shell-custom",
	}
	seenSVG := make(map[string]string, len(keys))
	for _, k := range keys {
		if got := DetectBrand(k); got != k {
			t.Fatalf("DetectBrand(%q) = %q, want %q", k, got, k)
		}
		if !HasBrandIcon(k) {
			t.Fatalf("HasBrandIcon(%q) = false", k)
		}
		def, ok := customBrandSVGs[k]
		if !ok || strings.TrimSpace(def.svgXML) == "" {
			t.Fatalf("missing customBrandSVGs entry for %q", k)
		}
		if prev, dup := seenSVG[def.svgXML]; dup {
			t.Fatalf("shell icon %q duplicates SVG XML of %q", k, prev)
		}
		seenSVG[def.svgXML] = k
	}
	if DetectBrand("PowerShell 7") != "shell-pwsh" {
		t.Fatalf("expected PowerShell 7 -> shell-pwsh, got %q", DetectBrand("PowerShell 7"))
	}
	if DetectBrand("Windows PowerShell 5.1") != "shell-powershell" {
		t.Fatalf("expected Windows PowerShell 5.1 -> shell-powershell, got %q", DetectBrand("Windows PowerShell 5.1"))
	}
	if DetectBrand("Git Bash") != "shell-git-bash" {
		t.Fatalf("expected Git Bash -> shell-git-bash, got %q", DetectBrand("Git Bash"))
	}
	if DetectBrand("自定义路径…") != "shell-custom" {
		t.Fatalf("expected 自定义路径… -> shell-custom, got %q", DetectBrand("自定义路径…"))
	}
}
