package nativeui

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/git"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

func TestS3P6TopbarContextStatsAndToggles(t *testing.T) {
	assertNoDash := func(t *testing.T, tt *ui.Tester) {
		t.Helper()
		for _, txt := range tt.Texts() {
			if strings.Contains(txt, "—") {
				t.Fatalf("unexpected placeholder dash in topbar text %q (all=%v)", txt, tt.Texts())
			}
		}
	}

	t.Run("NoDataMountedConcreteZeroes", func(t *testing.T) {
		stats := cds.ContextStats{
			AutoCompactThreshold: 80,
			HasContextData:       false,
			HasCacheData:         false,
			HasUsageData:         false,
		}
		toggles := cds.TopbarStatToggles{
			ShowContext:  true,
			ShowCacheHit: true,
			ShowUsage:    true,
		}
		view := func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			cds.TopBar(c, pal, nil, func() {
				cds.TopbarStatsBar(c, pal, stats, toggles)
			})
		}

		tt := ui.NewTester(view, 900, 120)
		r := findRect(t, tt, "上下文用量")
		assertNoDash(t, tt)
		if !tt.HasText("0%") || tt.HasText("上下文 —") {
			t.Fatalf("expected clean '0%%' summary on fresh chat, got %v", tt.Texts())
		}
		for _, txt := range tt.Texts() {
			if txt == "上下文" {
				t.Fatalf("unexpected bare '上下文' pill text, got %v", tt.Texts())
			}
		}
		tt.Move(r.X+r.W/2, r.Y+r.H/2)
		tt.Advance(time.Second)
		assertNoDash(t, tt)
		for _, label := range []string{"最近用量", "缓存命中率", "已用 / 窗口", "0 / 128,000（0%）", "自动整理（80%）", "0 次"} {
			has(t, tt, label)
		}
		tt.Move(1, 100)
		tt.Frame()
		if tt.HasText("已用 / 窗口") {
			t.Fatal("hover details did not close")
		}
	})

	t.Run("ToggleCombinations", func(t *testing.T) {
		stats := cds.ContextStats{
			Used:                 17389,
			Window:               128000,
			AutoCompactThreshold: 80,
			CompactCount:         2,
			HasContextData:       true,
			InputTokens:          1000,
			CacheReadTokens:      300,
			CacheWriteTokens:     200,
			HasCacheData:         true,
			TurnTokens:           4200,
			HasUsageData:         true,
		}
		toggles := cds.TopbarStatToggles{
			ShowContext:  true,
			ShowCacheHit: false,
			ShowUsage:    false,
		}
		view := func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			cds.TopBar(c, pal, nil, func() {
				cds.TopbarStatsBar(c, pal, stats, toggles)
			})
		}

		tt := ui.NewTester(view, 900, 120)
		assertNoDash(t, tt)
		if !tt.HasText("14%") {
			t.Fatalf("expected compact context percentage '14%%', texts=%v", tt.Texts())
		}
		if tt.HasText("缓存 20%") || tt.HasText("用量 4,200") {
			t.Fatalf("expected disabled cache/usage slots hidden, texts=%v", tt.Texts())
		}

		toggles.ShowCacheHit = true
		toggles.ShowUsage = true
		tt.Frame()
		if tt.HasText("缓存 20%") || tt.HasText("用量 4,200") {
			t.Fatal("multiple permanent stat entries")
		}
		// Click context pill to inspect full stats popover.
		if err := tt.Click("上下文用量"); err != nil {
			t.Fatalf("click 上下文用量: %v", err)
		}
		assertNoDash(t, tt)
		if !tt.HasText("4,200") || !tt.HasText("17,389 / 128,000（14%）") || !tt.HasText("自动整理（80%）") || !tt.HasText("2 次") || !tt.HasText("20%") {
			t.Fatalf("expected full stats in clickable popover, texts=%v", tt.Texts())
		}
	})

	t.Run("CompactingTransientAndAutoCollapse", func(t *testing.T) {
		stats := cds.ContextStats{
			Used:                 40000,
			Window:               128000,
			AutoCompactThreshold: 80,
			HasContextData:       true,
		}
		view := func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			cds.TopBar(c, pal, nil, func() {
				cds.TopbarStatsBar(c, pal, stats, cds.TopbarStatToggles{ShowContext: true})
			})
		}
		tt := ui.NewTester(view, 900, 120)
		if !tt.HasText("32%") || tt.HasText("整理中") {
			t.Fatalf("expected compact '32%%' pill below threshold, texts=%v", tt.Texts())
		}
		// Approaching threshold -> transiently show 整理中
		stats.Used = 100000 // ~78% >= 75% (80-5)
		tt.Frame()
		if !tt.HasText("整理中") {
			t.Fatalf("expected '整理中' when approaching threshold, texts=%v", tt.Texts())
		}
		// Compaction finishes -> returns to concrete post-compaction percentage.
		stats.Used = 25000
		stats.CompactCount = 1
		stats.Compacting = false
		tt.Frame()
		if tt.HasText("整理中") || !tt.HasText("20%") {
			t.Fatalf("expected post-compaction percentage '20%%' after compaction, texts=%v", tt.Texts())
		}
	})

	t.Run("ThresholdZeroFallbackProgressBar", func(t *testing.T) {
		stats := cds.ContextStats{
			Used:                 7200,
			Window:               10000,
			AutoCompactThreshold: 0,
			HasContextData:       true,
		}
		view := func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			cds.TopBar(c, pal, nil, func() {
				cds.TopbarStatsBar(c, pal, stats, cds.TopbarStatToggles{ShowContext: true})
			})
		}
		tt := ui.NewTester(view, 900, 120)
		if !tt.HasText("72%") {
			t.Fatalf("expected progress bar '72%%' when AutoCompactThreshold==0, texts=%v", tt.Texts())
		}
		// No data with threshold=0 keeps slot mounted with concrete 0% and zero dashes.
		stats.HasContextData = false
		stats.Window = 0
		tt.Frame()
		assertNoDash(t, tt)
		if !tt.HasText("0%") {
			t.Fatalf("expected '0%%' when threshold==0 and no data, texts=%v", tt.Texts())
		}
	})

	t.Run("CeilingPercentageAndWidePopover", func(t *testing.T) {
		stats := cds.ContextStats{
			Used:                 2220,
			Window:               500000,
			AutoCompactThreshold: 80,
			HasContextData:       true,
			InputTokens:          8800,
			CacheReadTokens:      1200,
			HasCacheData:         true,
			TurnTokens:           23489,
			HasUsageData:         true,
		}
		toggles := cds.TopbarStatToggles{
			ShowContext:  true,
			ShowCacheHit: true,
			ShowUsage:    true,
		}
		view := func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			cds.TopBar(c, pal, nil, func() {
				cds.TopbarStatsBar(c, pal, stats, toggles)
			})
		}
		tt := ui.NewTester(view, 900, 320)
		if !tt.HasText("1%") {
			t.Fatalf("expected ceiling percentage '1%%' for 2220/500000, texts=%v", tt.Texts())
		}
		if err := tt.Click("上下文用量"); err != nil {
			t.Fatalf("click 上下文用量: %v", err)
		}
		panel := findRect(t, tt, "统计详情")
		if panel.W < 300 {
			t.Fatalf("expected widened popover >= 300px, got %+v", panel)
		}
		lbl := findRect(t, tt, "已用 / 窗口")
		val := findRect(t, tt, "2,220 / 500,000（1%）")
		if lbl.X+lbl.W > val.X {
			t.Fatalf("label overlaps value: lbl=%+v val=%+v", lbl, val)
		}
		if val.X+val.W > panel.X+panel.W {
			t.Fatalf("value overflows popover: val=%+v panel=%+v", val, panel)
		}
	})
}

func TestS3P6TurnProcessNormalizationNoEmptyGaps(t *testing.T) {
	raw := []cds.ProcessItem{
		{Kind: cds.ProcessTool, Key: "t1", ToolIndex: 0},
		{Kind: cds.ProcessText, Key: "m1", Text: "\n\n"},
		{Kind: cds.ProcessTool, Key: "t2", ToolIndex: 1},
		{Kind: cds.ProcessText, Key: "m2", Text: ""},
		{Kind: cds.ProcessThinking, Key: "th-empty", Text: "   \n\t "},
		{Kind: cds.ProcessThinking, Key: "th-real", Text: "\n  PowerShell quoting issue.  \n"},
		{Kind: cds.ProcessText, Key: "m3", Text: "\n\n第一段\n\n"},
		{Kind: cds.ProcessText, Key: "m4", Text: "  \n第二段  \n"},
		{Kind: cds.ProcessTool, Key: "t3", ToolIndex: 2},
	}

	got := cds.NormalizeProcessItems(raw)
	if len(got) != 5 {
		t.Fatalf("NormalizeProcessItems len = %d, want 5; got=%+v", len(got), got)
	}
	if got[0].Kind != cds.ProcessTool || got[0].Key != "t1" {
		t.Fatalf("got[0] = %+v, want tool t1", got[0])
	}
	if got[1].Kind != cds.ProcessTool || got[1].Key != "t2" {
		t.Fatalf("got[1] = %+v, want tool t2", got[1])
	}
	if got[2].Kind != cds.ProcessThinking || got[2].Text != "PowerShell quoting issue." {
		t.Fatalf("got[2] = %+v, want trimmed thinking", got[2])
	}
	if got[3].Kind != cds.ProcessText || got[3].Text != "第一段\n\n第二段" {
		t.Fatalf("got[3] = %+v, want merged trimmed text '第一段\\n\\n第二段'", got[3])
	}
	if got[4].Kind != cds.ProcessTool || got[4].Key != "t3" {
		t.Fatalf("got[4] = %+v, want tool t3", got[4])
	}

	// Render normalized process items inside TurnProcess and verify no empty gaps between tool cards.
	open := true
	thinkOpen := false
	view := func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Padding(16).Children(func() {
			cds.AssistantBubble(c, pal, func() {
				cds.TurnProcess(c, pal, &open, 1, 3, false, func() {
					for _, item := range got {
						switch item.Kind {
						case cds.ProcessThinking:
							cds.ThinkingAccordion(c, pal, &thinkOpen, false, item.Text)
						case cds.ProcessTool:
							cds.ToolRow(c, pal, "tool-"+item.Key, "success", "done").Label("card-" + item.Key)
						case cds.ProcessText:
							ui.Text(c, item.Text).FontSize(cds.TextCaption).LineHeight(cds.LineHeightBody).TextColor(pal.TextSecondary)
						}
					}
				})
			})
		})
	}
	tt := ui.NewTester(view, 720, 600)
	r1, ok1 := tt.Find("card-t1")
	r2, ok2 := tt.Find("card-t2")
	if !ok1 || !ok2 {
		t.Fatalf("expected tool-t1 and tool-t2 visible, texts=%v", tt.Texts())
	}
	// Measure the space between cards independently of their interior text padding.
	gap := r2.Y - (r1.Y + r1.H)
	if gap < 0 || gap > 3 || r1.H > 24 || r2.H > 24 {
		t.Fatalf("unexpected blank gap between tool-t1 and tool-t2: gap=%.1f (r1=%+v r2=%+v)", gap, r1, r2)
	}
}

func TestS3P6WorkspaceSwitcherTangbaoIcon(t *testing.T) {
	// Verify "tangbao", "chat", and "code" icons all parse and have valid 24x24 dimensions.
	for _, name := range []string{"tangbao", "chat", "code"} {
		svg := cds.Icon(name)
		if svg == nil {
			t.Fatalf("icon %q missing or failed to parse", name)
		}
		w, h := svg.Size()
		if w != 24 || h != 24 {
			t.Fatalf("icon %q size = (%v, %v), want (24, 24)", name, w, h)
		}
	}

	// Verify WorkspaceSwitcher source binds WorkspaceChat -> "tangbao" and WorkspaceCode -> "code".
	sidebarSrc, err := os.ReadFile(filepath.Join("cds", "sidebar.go"))
	if err != nil {
		t.Fatalf("read cds/sidebar.go: %v", err)
	}
	src := string(sidebarSrc)
	if !strings.Contains(src, `{WorkspaceChat, chatLabel, "tangbao"}`) {
		t.Fatal(`WorkspaceSwitcher must use "tangbao" icon for WorkspaceChat`)
	}
	if !strings.Contains(src, `{WorkspaceCode, codeLabel, "code"}`) {
		t.Fatal(`WorkspaceSwitcher must keep "code" icon unchanged for WorkspaceCode`)
	}

	// Render selected & unselected states and export PNG previews for visual verification.
	renderPreview := func(ws cds.Workspace, outPath string) {
		view := func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			ui.Box(c).Fill().Background(pal.Surface1).Center().Children(func() {
				cds.WorkspaceSwitcher(c, pal, &ws, nil)
			})
		}
		tt := ui.NewTester(view, 120, 72)
		tt.SetScale(2)
		tt.Frame()
		img := tt.Image()
		if img == nil || img.Bounds().Empty() {
			t.Fatalf("rendered empty image for ws=%v", ws)
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(outPath), err)
		}
		f, err := os.Create(outPath)
		if err != nil {
			t.Fatalf("create %s: %v", outPath, err)
		}
		defer f.Close()
		if err := png.Encode(f, img); err != nil {
			t.Fatalf("encode png %s: %v", outPath, err)
		}
		// Verify non-empty image with non-uniform pixels.
		b := img.Bounds()
		first := img.RGBAAt(b.Min.X, b.Min.Y)
		diff := 0
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				if img.RGBAAt(x, y) != first {
					diff++
				}
			}
		}
		if diff < 50 {
			t.Fatalf("rendered image %s looks blank (diff pixels=%d)", outPath, diff)
		}
		_ = image.Rect(0, 0, 0, 0)
	}

	outDir := filepath.Join("..", "..", ".orch", "assets", "polish6")
	renderPreview(cds.WorkspaceChat, filepath.Join(outDir, "switch-icon-selected.png"))
	renderPreview(cds.WorkspaceCode, filepath.Join(outDir, "switch-icon-unselected.png"))
}

func TestMemoryDrawerNoScopeToggleAndBoundedChips(t *testing.T) {
	_, tt := newTestApp(t)
	click(t, tt, "包子详情")
	click(t, tt, "人设记忆")
	for _, removed := range []string{"当前包子", "全部包子"} {
		if tt.HasText(removed) {
			t.Fatalf("removed scope button %q still visible: %v", removed, tt.Texts())
		}
	}

	// Render a long epoch topic and long regular topic inside ChipWithIcon and verify strict bounding.
	if got := formatRecalledTopicLabel("epoch-a4055ebf821533ef9516d949a1409b84"); !strings.HasPrefix(got, "历史归档") || len([]rune(got)) > 20 {
		t.Fatalf("unexpected epoch topic label: %q", got)
	}
	longLabel := "这是一个非常非常长的主题名称用于测试气泡不会超出抽屉右边界"
	chipTT := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Width(280).Padding(12).Label("测试容器").Children(func() {
			cds.Chip(c, pal, longLabel, cds.ToneNeutral)
		})
	}, 360, 120)
	chipTT.Frame()
	boxRect := findRect(t, chipTT, "测试容器")
	var chipRect ui.Rect
	if r, ok := chipTT.Find(longLabel); ok {
		chipRect = r
	} else {
		for _, txt := range chipTT.Texts() {
			if strings.Contains(txt, "非常") {
				chipRect, _ = chipTT.Find(txt)
			}
		}
	}
	if chipRect.W > 0 && boxRect.W > 0 && chipRect.X+chipRect.W > boxRect.X+boxRect.W {
		t.Fatalf("chip overflowed container: chip=%+v box=%+v", chipRect, boxRect)
	}
}

func TestSidebarWidthDragClampAndPersist(t *testing.T) {
	saved := make(map[string]any)
	app := NewApp(Deps{
		LoadSettings: func() (map[string]any, error) {
			return map[string]any{"native.ui.sidebarWidth": float64(236)}, nil
		},
		SaveSetting: func(key string, val any) error {
			saved[key] = val
			return nil
		},
	})
	tt := ui.NewTester(app.View, 1200, 800)
	app.loadShellSettings(false)
	tt.Frame()
	if app.effectiveSidebarWidth() != 236 {
		t.Fatalf("expected restored sidebarWidth=236, got %v", app.effectiveSidebarWidth())
	}

	// Drag sidebar split divider to the right
	sideRect := findRect(t, tt, "侧栏")
	splitX := sideRect.X + sideRect.W
	splitY := sideRect.Y + sideRect.H/2
	tt.Move(splitX, splitY)
	tt.Press(splitX, splitY)
	tt.Move(splitX+64, splitY)
	tt.Release(splitX+64, splitY)
	tt.Frame()

	newRect := findRect(t, tt, "侧栏")
	if newRect.W <= sideRect.W {
		t.Fatalf("expected sidebar width to grow after drag: before=%v after=%v", sideRect.W, newRect.W)
	}
	if _, ok := saved["native.ui.sidebarWidth"]; !ok {
		t.Fatalf("expected native.ui.sidebarWidth to be persisted, saved=%v", saved)
	}
	if clampSidebarWidth(90) != sidebarMinWidth || clampSidebarWidth(900) != sidebarMaxWidth {
		t.Fatalf("clampSidebarWidth out of bounds: min=%v max=%v", clampSidebarWidth(90), clampSidebarWidth(900))
	}
}

func TestDiffPanelFileTreeCollapseToggle(t *testing.T) {
	dir := t.TempDir()
	var ds workspaceDiffState
	ds.showDiff = true
	ds.diffProject = dir
	ds.diffCheckedDir = dir
	ds.diffActivePath = "a.go"
	ds.diffHasPatch = true
	ds.diffRaw = "@@ -1 +1 @@\n-old\n+new\n"
	ds.diffEntries = []git.Entry{
		{Path: "a.go", Status: "M"},
		{Path: "b.go", Status: "M"},
	}

	app := NewApp(Deps{})
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := app.resolvePalette(c)
		c.SetTheme(cds.Theme(dark))
		ds.renderMainPane(app, c, pal, nil, dir, "empty", 320, 900, func(string) bool { return true })
	}, 960, 600)
	tt.Frame()

	has(t, tt, "a.go")
	has(t, tt, "b.go")
	click(t, tt, "折叠文件列表")
	if !ds.fileTreeCollapsed {
		t.Fatal("expected fileTreeCollapsed=true")
	}
	if ds.diffActivePath != "a.go" {
		t.Fatalf("expected diffActivePath preserved, got %q", ds.diffActivePath)
	}
	if tt.HasText("b.go") {
		t.Fatalf("expected file tree hidden when collapsed, texts=%v", tt.Texts())
	}
	click(t, tt, "展开文件列表")
	if ds.fileTreeCollapsed {
		t.Fatal("expected fileTreeCollapsed=false after expand")
	}
	has(t, tt, "b.go")
}

func TestBotErrorBannerCollapsibleAndScrollable(t *testing.T) {
	cloudflare520 := "provider HTTP 520: <!DOCTYPE html>\n<!--[if lt IE 7]> <html class=\"no-js ie6 oldie\"> <![endif]-->\n<head>\n<title>cun.ai | 520: Web server is returning an unknown error</title>\n</head>\n<body>\n<div id=\"cf-wrapper\">\n" + strings.Repeat("<p>Cloudflare edge error details line</p>\n", 40) + "</div>\n</body></html>"
	summary, hasDetail := cds.SummarizeError(cloudflare520)
	if !hasDetail || summary != "provider HTTP 520: Web server is returning an unknown error" {
		t.Fatalf("unexpected SummarizeError: summary=%q hasDetail=%v", summary, hasDetail)
	}

	app, tt := newTestApp(t)
	th := app.activeThread()
	th.messages = []botMessage{
		{Role: "user", Content: "你好"},
		{Role: "assistant", Content: "前面的历史对话仍然可见"},
	}
	th.lastError = cloudflare520
	tt.Frame()

	has(t, tt, "provider HTTP 520: Web server is returning an unknown error")
	has(t, tt, "前面的历史对话仍然可见")
	if tt.HasText("Cloudflare edge error details line") {
		t.Fatalf("expected long HTML error collapsed by default, texts=%v", tt.Texts())
	}
	toggleRect := findRect(t, tt, "展开错误详情")
	if toggleRect.H > 56 {
		t.Fatalf("collapsed error toggle too tall: %+v", toggleRect)
	}

	click(t, tt, "展开错误详情")
	detailBox := findRect(t, tt, "错误详情框")
	if detailBox.H > 190 {
		t.Fatalf("expanded error scroll container exceeded max height: %+v", detailBox)
	}
	has(t, tt, "前面的历史对话仍然可见")

	click(t, tt, "收起错误详情")
	if _, ok := tt.Find("错误详情框"); ok {
		t.Fatal("expected error detail box collapsed after clicking 收起错误详情")
	}
}

func TestTodoListCollapseNoAccumulationAndPlanClip(t *testing.T) {
	app, tt := newTestApp(t)
	app.bot.showProcess = true
	th := app.activeThread()

	entries1 := `[{"text":"旧任务一","status":"completed"},{"text":"旧任务二","status":"completed"}]`
	entries2 := `[{"text":"创建独立 HTML","status":"completed"},{"text":"验证 SVG 结构","status":"in_progress"}]`
	th.messages = []botMessage{
		{Role: "user", MsgID: "u1", Content: "画个鹈鹕骑自行车"},
		{
			Role:  "assistant",
			MsgID: "a1",
			Tools: []botToolCall{
				{ID: "t1", Name: "todo", Status: events.ToolStatusSuccess, Args: `{"items":` + entries1 + `}`, Output: entries1},
				{ID: "t2", Name: "write", Status: events.ToolStatusSuccess, Args: `{"path":"pelican-bike.html"}`, Output: "ok"},
				{ID: "t3", Name: "todo", Status: events.ToolStatusSuccess, Args: `{"items":` + entries2 + `}`, Output: entries2},
			},
			Content: "画好了",
		},
	}
	ev1 := events.Runtime(events.PlanUpdated{Entries: []byte(entries1)})
	ev1.SessionID = th.tabID
	app.onBotEvent(ev1)
	ev2 := events.Runtime(events.PlanUpdated{Entries: []byte(entries2)})
	ev2.SessionID = th.tabID
	app.onBotEvent(ev2)
	tt.Frame()

	// Pinned todo bar replaces old items instead of accumulating them.
	if len(th.plan) != 2 || tt.HasText("旧任务一") || !tt.HasText("创建独立 HTML") || !tt.HasText("验证 SVG 结构") {
		t.Fatalf("expected pinned todo list replaced cleanly without accumulation, plan=%+v texts=%v", th.plan, tt.Texts())
	}

	// Multiple tool calls in one turn fold cleanly by default; expanding reveals the folded todo group.
	has(t, tt, "过程 · 工具 3 次")
	if tt.HasText("旧任务二") {
		t.Fatalf("expected todo update steps folded by default, texts=%v", tt.Texts())
	}
	click(t, tt, "过程 · 工具 3 次")
	tt.Advance(250 * time.Millisecond)
	has(t, tt, "共 2 次更新 · 2 项任务")
	click(t, tt, "任务清单更新记录")
	tt.Advance(250 * time.Millisecond)
	if !tt.HasText("2 项任务") {
		t.Fatalf("expected expanded todo update group steps, texts=%v", tt.Texts())
	}
	// Clicking the first folded todo step reveals its checklist items cleanly (not raw JSON).
	click(t, tt, "更新任务清单 todo")
	tt.Advance(250 * time.Millisecond)
	has(t, tt, "旧任务一")
	click(t, tt, "更新任务清单 todo")
	tt.Advance(250 * time.Millisecond)
	if tt.HasText("旧任务一") {
		t.Fatalf("expected todo step items hidden after collapse, texts=%v", tt.Texts())
	}

	// Verify PlanChecklist card uses Clip() so header highlight cannot overflow rounded corners.
	turnSrc, err := os.ReadFile(filepath.Join("cds", "turn.go"))
	if err != nil {
		t.Fatalf("read cds/turn.go: %v", err)
	}
	if !strings.Contains(string(turnSrc), "Panel(c, pal, RadiusPanel).FillWidth().Clip()") {
		t.Fatal("PlanChecklist card must call .Clip() so hover highlights fit inside rounded corners")
	}

	// Starting a new run clears the previous pinned plan; loading from journal resets on user messages.
	evStart := events.Runtime(events.RunStarted{})
	evStart.SessionID = th.tabID
	app.onBotEvent(evStart)
	if len(th.plan) != 0 {
		t.Fatalf("expected RunStarted to clear previous plan, got %+v", th.plan)
	}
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
		{Role: "user", MsgID: "u1", Content: "task 1"},
		{Role: "assistant", MsgID: "a1", ToolCalls: []agent.ToolCall{{ID: "c1", Name: "todo"}}},
		{Role: "tool", MsgID: "t1", ToolCallID: "c1", ToolName: "todo", Content: entries1},
		{Role: "user", MsgID: "u2", Content: "task 2"},
	} {
		if err := sessionlog.Append(path, m); err != nil {
			t.Fatal(err)
		}
	}
	app.loadThreadMessages(th)
	if len(th.plan) != 0 {
		t.Fatalf("expected new user message in journal to clear old plan, got %+v", th.plan)
	}
	// Ensure fmt import is used for any formatting checks.
	_ = fmt.Sprintf("%d", len(th.plan))
}

func TestMarkdownReplyLinksOpenURLAndLocalFiles(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultBaozi(dir); err != nil {
		t.Fatal(err)
	}
	wsDir := filepath.Join(dir, "baozis", tangma.DefaultBaoziSlug, "workspace")
	if err := os.MkdirAll(wsDir, 0700); err != nil {
		t.Fatal(err)
	}
	htmlPath := filepath.Join(wsDir, "pelican-bike.html")
	if err := os.WriteFile(htmlPath, []byte("<html><body>ok</body></html>"), 0600); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestAppInDir(t, dir)
	var openedURLs []string
	var openedPaths []string
	app.deps.OpenURL = func(u string) error {
		openedURLs = append(openedURLs, u)
		return nil
	}
	app.deps.OpenPath = func(p string) error {
		openedPaths = append(openedPaths, p)
		return nil
	}
	th := app.activeThread()
	th.messages = []botMessage{
		{Role: "user", Content: "画个鹈鹕"},
		{Role: "assistant", Content: "画好了：[pelican-bike.html](pelican-bike.html)，或访问 [在线文档](https://example.com/docs)。"},
	}
	tt.Frame()

	click(t, tt, "pelican-bike.html")
	click(t, tt, "在线文档")
	if len(openedPaths) != 1 || filepath.Clean(openedPaths[0]) != filepath.Clean(htmlPath) {
		t.Fatalf("expected OpenPath(%q), got %+v (toasts=%v rect=%+v)", htmlPath, openedPaths, app.pendingToasts, findRect(t, tt, "pelican-bike.html"))
	}
	if len(openedURLs) != 1 || openedURLs[0] != "https://example.com/docs" {
		t.Fatalf("expected OpenURL('https://example.com/docs'), got %+v", openedURLs)
	}
}

func TestTurnProcessCapsHeightAndCollapses(t *testing.T) {
	open := true
	view := func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Padding(16).Children(func() {
			cds.AssistantBubble(c, pal, func() {
				cds.TurnProcess(c, pal, &open, 0, 35, true, func() {
					for i := 0; i < 35; i++ {
						c.Key(i)
						cds.ToolRow(c, pal, "web_search", "success", fmt.Sprintf("query %d", i))
					}
				})
			})
		})
	}
	tt := ui.NewTester(view, 720, 720)
	body := findRect(t, tt, "过程内容")
	if body.H <= 0 || body.H > 230 {
		t.Fatalf("TurnProcess body height = %.1f, want capped <= 230", body.H)
	}
	click(t, tt, "过程 · 工具 35 次")
	if open {
		t.Fatal("expected TurnProcess to collapse on header click")
	}
	if _, ok := tt.Find("过程内容"); ok {
		t.Fatal("expected 过程内容 to hide when collapsed")
	}
}

func TestBotHidesProcessByDefaultLikeTelegramAndTogglesInSettings(t *testing.T) {
	app, tt := newTestApp(t)
	if app.bot.showProcess {
		t.Fatal("expected bot.showProcess to default to false")
	}
	th := app.activeThread()
	th.running = true
	th.streamReasoning = "secret chain of thought"
	th.streamTools = []botToolCall{{ID: "tc1", Name: "web_search", Status: events.ToolStatusRunning, Args: `{"query":"weather"}`}}
	th.liveApprovals = []botApprovalItem{{ID: "ap-pending", Title: "允许执行", ToolName: "bash", ArgsJSON: `{"command":"ls"}`, State: cds.ApprovalPending}}
	th.messages = []botMessage{
		{Role: "user", MsgID: "u1", Content: "查一下天气"},
		{
			Role:      "assistant",
			MsgID:     "a1",
			Reasoning: "past reasoning",
			Tools:     []botToolCall{{ID: "tc0", Name: "read", Status: events.ToolStatusSuccess, Args: `{"path":"a.txt"}`}},
			Approvals: []botApprovalItem{{ID: "ap-done", Title: "历史审批", ToolName: "write", State: cds.ApprovalApproved}},
		},
		{
			Role:    "assistant",
			MsgID:   "a2",
			Content: "今天晴朗",
		},
		{Role: "user", MsgID: "u2", Content: "再查明天"},
	}
	tt.Frame()

	if tt.HasText("过程") || tt.HasText("思考过程") || tt.HasText("past reasoning") || tt.HasText("历史审批") {
		t.Fatalf("expected thinking/tools/resolved approvals hidden by default, texts=%v", tt.Texts())
	}
	has(t, tt, "今天晴朗")
	has(t, tt, "允许执行")

	// Live run without pending approval shows natural "正在输入…" both in topbar and chat.
	th.liveApprovals = nil
	tt.Frame()
	has(t, tt, "正在输入…")

	// Toggle on via Settings -> 通用与外观 -> 显示思考与工具过程开关.
	click(t, tt, "设置")
	tt.Frame()
	click(t, tt, "显示思考与工具过程开关")
	tt.Frame()
	if !app.bot.showProcess {
		t.Fatal("expected bot.showProcess=true after toggling switch")
	}
	app.SetSettingsOpen(false)
	tt.Frame()
	has(t, tt, "过程")
}
