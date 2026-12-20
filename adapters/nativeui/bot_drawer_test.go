package nativeui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/provider"
	"tangbao/internal/tangma"
)

func TestBotDrawerCenteredProfileHeader(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()

	bz, ok := app.activeCompanionEntry()
	if !ok {
		t.Fatal("missing active companion entry")
	}

	app.bot.drawer = botDrawerSoulMemory
	app.bot.drawerOpen = true

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		panel := ui.Column(c).Fill()
		panel.Children(func() {
			app.renderSoulMemoryDrawerBody(c, pal, panel)
		})
	}, 400, 800)
	view.Frame()

	// Verify centered header elements are present
	if !view.HasText("演示伙伴") {
		t.Fatalf("expected bot display name %q in drawer header, texts=%v", "演示伙伴", view.Texts())
	}
	if !view.HasText("编辑伙伴身份") {
		t.Fatalf("expected edit button '编辑伙伴身份' in centered profile block, texts=%v", view.Texts())
	}

	// Verify slug and synchronized drawer model selector are present in drawer header.
	if !view.HasText(bz.Spec.Slug) {
		t.Fatalf("expected slug %q in drawer header, texts=%v", bz.Spec.Slug, view.Texts())
	}
	findRect(t, view, "抽屉模型 跟随全局默认")

	// Click edit button and verify identityEditOpen toggles
	if app.bot.identityEditOpen {
		t.Fatal("identityEditOpen should be false initially")
	}
	click(t, view, "编辑伙伴身份")
	if !app.bot.identityEditOpen {
		t.Fatal("clicking edit button should toggle identityEditOpen to true")
	}
}

func TestBotDrawerContextLayerAlignment(t *testing.T) {
	rows := []struct {
		label  string
		tokens int
		total  int
		dotCol ui.Color
	}{
		{"系统与人设 (L1)", 432, 30353, ui.RGB(255, 120, 0)},
		{"冻结记忆 (L1)", 11, 30353, ui.RGB(200, 100, 0)},
		{"滚动摘要 (L3)", 0, 30353, ui.RGB(220, 150, 0)},
		{"近期对话 (L4)", 1745, 30353, ui.RGB(0, 180, 100)},
		{"工具输出", 27849, 30353, ui.RGB(150, 150, 150)},
	}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Width(320).Children(func() {
			for _, r := range rows {
				renderContextLayerRow(c, pal, r.label, r.tokens, r.total, r.dotCol)
			}
		})
	}, 340, 400)
	view.Frame()

	// Verify specific formatted strings for the test rows
	if !view.HasText("432 词元") || !view.HasText("(1%)") {
		t.Fatalf("expected '432 词元' and '(1%%)' in view, texts=%v", view.Texts())
	}
	if !view.HasText("11 词元") || !view.HasText("(0%)") {
		t.Fatalf("expected '11 词元' and '(0%%)' in view, texts=%v", view.Texts())
	}
	if !view.HasText("0 词元") {
		t.Fatalf("expected '0 词元' in view, texts=%v", view.Texts())
	}
	if !view.HasText("1745 词元") || !view.HasText("(5%)") {
		t.Fatalf("expected '1745 词元' and '(5%%)' in view, texts=%v", view.Texts())
	}
	if !view.HasText("27849 词元") || !view.HasText("(91%)") {
		t.Fatalf("expected '27849 词元' and '(91%%)' in view, texts=%v", view.Texts())
	}

	// Verify column alignment: 'tok' containers must have identical width
	r1 := findRect(t, view, "432 词元")
	r2 := findRect(t, view, "27849 词元")
	// Since both are inside Width(72) containers with Justify(ui.End),
	// their right edges (X + W) must align closely
	rightEdge1 := r1.X + r1.W
	rightEdge2 := r2.X + r2.W
	diff := rightEdge1 - rightEdge2
	if diff < -1 || diff > 1 {
		t.Fatalf("tok right edge misaligned: 432 词元 right=%.1f, 27849 词元 right=%.1f (diff=%.1f)",
			rightEdge1, rightEdge2, diff)
	}

	// Verify percentage closing parenthesis alignment
	p1 := findRect(t, view, "(1%)")
	p2 := findRect(t, view, "(91%)")
	pRight1 := p1.X + p1.W
	pRight2 := p2.X + p2.W
	pDiff := pRight1 - pRight2
	if pDiff < -1 || pDiff > 1 {
		t.Fatalf("percentage right edge misaligned: (1%%) right=%.1f, (91%%) right=%.1f (diff=%.1f)",
			pRight1, pRight2, pDiff)
	}
}

func TestBotDrawerMemorySectionsUniformStructure(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()

	bz, ok := app.activeCompanionEntry()
	if !ok {
		t.Fatal("missing active companion entry")
	}

	app.bot.memCompanion = bz.Spec.Slug
	app.bot.memLoading = false
	app.bot.memDirty = false
	app.bot.memTopics = nil // Empty topics

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Children(func() {
			app.renderMemoryDrawerBody(c, pal)
		})
	}, 400, 900)
	view.Frame()

	// Verify all 4 sections exist in 记忆档案
	sections := []string{"长期记忆", "主题文件", "全局用户偏好", "统计与近期变更"}
	for _, sec := range sections {
		if !view.HasText(sec) {
			t.Fatalf("expected section header %q in memory drawer, texts=%v", sec, view.Texts())
		}
	}

	// When collapsed with 0 topic files, "暂无主题文件。" should NOT be visible
	if view.HasText("暂无主题文件。") {
		t.Fatalf("'暂无主题文件。' should not leak when 主题文件 is collapsed: texts=%v", view.Texts())
	}
	// "0 个" meta should be visible for 主题文件
	if !view.HasText("0 个") {
		t.Fatalf("expected '0 个' meta for empty 主题文件, texts=%v", view.Texts())
	}

	// Expand 主题文件 by clicking it
	click(t, view, "主题文件")
	if !view.HasText("暂无主题文件。") {
		t.Fatalf("expected '暂无主题文件。' in expanded snippet box, texts=%v", view.Texts())
	}

	// Now add a topic file and re-render
	base := filepath.Dir(bz.PersonaPath)
	app.bot.memTopics = []botTopicFile{
		{
			CompanionSlug: bz.Spec.Slug,
			CompanionName: bz.DisplayName,
			Name:      "test_topic.md",
			Path:      filepath.Join(base, "topics", "test_topic.md"),
			Content:   "# Test Topic Content",
		},
	}
	// Reset expansion to test default open when files exist
	memTopicsExpandedMu.Lock()
	delete(memTopicsExpanded[app], bz.Spec.Slug)
	memTopicsExpandedMu.Unlock()

	view2 := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Children(func() {
			app.renderMemoryDrawerBody(c, pal)
		})
	}, 400, 900)
	view2.Frame()

	if !view2.HasText("1 个") {
		t.Fatalf("expected '1 个' meta for populated 主题文件, texts=%v", view2.Texts())
	}
	if !view2.HasText("test_topic.md") {
		t.Fatalf("expected 'test_topic.md' in expanded topic list, texts=%v", view2.Texts())
	}

	// Verify clicking collapses it
	click(t, view2, "主题文件")
	if view2.HasText("test_topic.md") {
		t.Fatalf("test_topic.md should be hidden after collapsing 主题文件: texts=%v", view2.Texts())
	}
}

func TestBotDrawerModelCapsuleSwitchAndEditDecoupling(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.deps.Providers = testProviderService()
	if _, err := app.deps.Providers.Upsert(provider.ProviderConfig{
		ID:      "deepseek",
		Name:    "DeepSeek",
		Kind:    provider.ProviderKindChatCompletions,
		BaseURL: "http://127.0.0.1",
		Enabled: true,
		Models: []provider.ProviderModel{
			{ID: "deepseek-v4.1-flash"},
			{ID: "deepseek-reasoner"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.deps.Providers.SetKey("deepseek", "sk-test-key"); err != nil {
		t.Fatal(err)
	}
	app.settings.defaultModel = "deepseek\x00deepseek-v4.1-flash"
	app.refreshProviders()
	app.selectCompanion("demo")
	tt.Frame()

	app.bot.drawer = botDrawerSoulMemory
	app.bot.drawerOpen = true
	tt.Frame()

	// Both topbar and right drawer show resolved default model capsules synchronized on a single source of truth.
	has(t, tt, "deepseek-v4.1-flash")
	findRect(t, tt, "模型 deepseek-v4.1-flash")
	findRect(t, tt, "抽屉模型 deepseek-v4.1-flash")

	// Clicking the topbar capsule opens the model picker popover and switches models directly without closing (KeepOpenOnSelect).
	click(t, tt, "模型 deepseek-v4.1-flash")
	if !app.bot.modelMenuOpen || app.bot.drawerModelMenuOpen {
		t.Fatalf("expected only topbar modelMenuOpen=true, got top=%v drawer=%v", app.bot.modelMenuOpen, app.bot.drawerModelMenuOpen)
	}
	// Unified 2-level style: provider header "DeepSeek" appears once (not repeated per model row).
	dsCount := 0
	for _, txt := range tt.Texts() {
		if txt == "DeepSeek" {
			dsCount++
		}
	}
	if dsCount != 1 {
		t.Fatalf("expected 'DeepSeek' provider group header exactly once, got %d in %v", dsCount, tt.Texts())
	}
	has(t, tt, "deepseek-reasoner")
	click(t, tt, "deepseek-reasoner")

	if !app.bot.modelMenuOpen {
		t.Fatal("expected modelMenuOpen to stay open after selecting a model so user can keep editing")
	}
	bz, ok := app.activeCompanionEntry()
	if !ok {
		t.Fatal("missing active companion")
	}
	if bz.Spec.ProviderID != "deepseek" || bz.Spec.Model != "deepseek-reasoner" {
		t.Fatalf("expected model switched to deepseek-reasoner, got provider=%q model=%q", bz.Spec.ProviderID, bz.Spec.Model)
	}
	// Clicking outside the popover dismisses it, and drawer capsule already reflects deepseek-reasoner.
	tt.ClickAt(12, 12)
	if app.bot.modelMenuOpen {
		t.Fatal("expected modelMenuOpen to dismiss when clicking outside the popover")
	}
	findRect(t, tt, "抽屉模型 deepseek-reasoner")

	// Switching from the right drawer model capsule keeps topbar synchronized too.
	click(t, tt, "抽屉模型 deepseek-reasoner")
	if !app.bot.drawerModelMenuOpen || app.bot.modelMenuOpen {
		t.Fatalf("expected only drawerModelMenuOpen=true, got top=%v drawer=%v", app.bot.modelMenuOpen, app.bot.drawerModelMenuOpen)
	}
	click(t, tt, "deepseek-v4.1-flash")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if app.bot.drawerModelMenuOpen {
		t.Fatal("expected Escape to dismiss drawer model popover")
	}
	findRect(t, tt, "模型 deepseek-v4.1-flash")
	// Switch back to deepseek-reasoner for downstream assertions.
	click(t, tt, "抽屉模型 deepseek-v4.1-flash")
	click(t, tt, "deepseek-reasoner")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Clicking edit button opens unified identity modal WITHOUT model selection.
	click(t, tt, "编辑伙伴身份")
	if !app.bot.identityEditOpen {
		t.Fatal("expected identityEditOpen to be true")
	}
	if tt.HasText("独立模型") {
		t.Fatalf("edit card must be decoupled from model selection, got texts=%v", tt.Texts())
	}

	// Updating identity name takes effect immediately without clicking Save and preserves the capsule-selected model.
	app.bot.personaName = "糖包改名"
	tt.Frame()
	data, err := os.ReadFile(filepath.Join(app.deps.CompanionDir(), "demo", "persona.md"))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := tangma.LoadCompanionSpec("demo", string(data))
	if err != nil || spec.Name != "糖包改名" || spec.Model != "deepseek-reasoner" {
		t.Fatalf("expected name updated and model preserved, got spec=%+v err=%v", spec, err)
	}
	click(t, tt, "完成")

	// While a turn is running, clicking the topbar model capsule allows switching and notifies "下轮对话后生效".
	th := app.activeThread()
	if th == nil {
		t.Fatal("missing active thread")
	}
	th.running = true
	th.restartSession = false
	th.activeModel = "deepseek-reasoner"
	tt.Frame()
	click(t, tt, "模型 deepseek-reasoner")
	if !app.bot.modelMenuOpen {
		t.Fatal("topbar model menu should open while thread is running")
	}
	click(t, tt, "deepseek-v4.1-flash")
	if th.activeModel != "deepseek-reasoner" {
		t.Fatalf("activeModel during running turn changed prematurely to %q", th.activeModel)
	}
	if !th.restartSession {
		t.Fatal("expected restartSession=true after live model switch")
	}
	has(t, tt, "下轮对话后生效")
}

func TestBotDrawerCornerEditBadgeAndCompactPopover(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()

	app.bot.drawer = botDrawerSoulMemory
	app.bot.drawerOpen = true

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		panel := ui.Column(c).Fill()
		panel.Children(func() {
			app.renderSoulMemoryDrawerBody(c, pal, panel)
		})
	}, 400, 800)
	view.Frame()

	avatarRect := findRect(t, view, "演示伙伴")
	editRect := findRect(t, view, "编辑伙伴身份")
	if editRect.X < avatarRect.X || editRect.Y < avatarRect.Y {
		t.Fatalf("expected corner edit badge inside/near avatar bounds, avatar=%+v edit=%+v", avatarRect, editRect)
	}

	// Clicking the corner edit badge opens the unified centered Edit Companion modal
	// with enlarged hero avatar on top, inline shape/color picker (no nested popover, no redundant "形象" header), and name input.
	click(t, view, "编辑伙伴身份")
	if !app.bot.identityEditOpen {
		t.Fatal("expected identityEditOpen to be true after clicking corner edit badge")
	}
	has(t, view, "编辑伙伴")
	has(t, view, "伙伴名称")
	heroRect := findRect(t, view, "伙伴形象预览")
	nameFieldRect := findRect(t, view, "伙伴名称")
	if heroRect.W < 96 || heroRect.H < 96 {
		t.Fatalf("expected enlarged top hero avatar stage (>=96px), got %+v", heroRect)
	}
	if heroRect.Y+heroRect.H >= nameFieldRect.Y {
		t.Fatalf("expected enlarged hero avatar above name field: hero=%+v name=%+v", heroRect, nameFieldRect)
	}
	if slices.Contains(view.Texts(), "形象") || view.HasText("角色描述") || view.HasText("保存人设") {
		t.Fatalf("edit companion modal must omit redundant '形象'/角色描述/保存人设 labels, texts=%v", view.Texts())
	}
	// Inline shape & color buttons work directly without opening a nested popover.
	click(t, view, "形象 麻薯")
	click(t, view, "颜色 薄荷青")
	if app.bot.personaAvatar.Glyph != "mochi" || app.bot.personaAvatar.Color != "薄荷青" {
		t.Fatalf("expected inline picker to update personaAvatar directly, got %+v", app.bot.personaAvatar)
	}

	// Update name and verify immediate persistence without clicking a Save button.
	app.bot.personaName = "糖包小助手"
	view.Frame()

	bz, ok := app.activeCompanionEntry()
	if !ok {
		t.Fatal("missing active companion after immediate save")
	}
	if bz.DisplayName != "糖包小助手" {
		t.Fatalf("expected updated name immediately, got name=%q", bz.DisplayName)
	}
}

func TestBotCreateCompanionModalHeroAvatarOnTopAndInlinePicker(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	click(t, tt, "新建伙伴")
	tt.Frame()
	if !app.bot.createModalOpen {
		t.Fatal("expected createModalOpen=true")
	}
	heroRect := findRect(t, tt, "伙伴形象预览")
	nameRect := findRect(t, tt, "伙伴名称")
	slugRect := findRect(t, tt, "伙伴标识")
	if heroRect.W < 96 || heroRect.H < 96 {
		t.Fatalf("expected enlarged hero avatar stage (>=96px), got %+v", heroRect)
	}
	if !(heroRect.Y+heroRect.H < nameRect.Y && nameRect.Y < slugRect.Y) {
		t.Fatalf("expected vertical order hero < name < slug: hero=%+v name=%+v slug=%+v", heroRect, nameRect, slugRect)
	}
	if slices.Contains(tt.Texts(), "形象") {
		t.Fatalf("create modal must omit redundant '形象' section header, texts=%v", tt.Texts())
	}
	click(t, tt, "形象 麻薯")
	click(t, tt, "颜色 薄荷青")
	if app.bot.createAvatar.Glyph != "mochi" || app.bot.createAvatar.Color != "薄荷青" {
		t.Fatalf("expected inline create picker to update createAvatar, got %+v", app.bot.createAvatar)
	}
	findRect(t, tt, "取消")
	findRect(t, tt, "创建伙伴")
	click(t, tt, "取消")
	if app.bot.createModalOpen {
		t.Fatal("expected 取消 to close create modal")
	}
}

func TestMainBotFooterFollowsWorkingOrActiveCompanion(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)

	// Select primary companion first.
	app.selectCompanion(tangma.DefaultCompanionSlug)
	tt.Frame()

	bz, st := app.mainBotEntry()
	if bz.Spec.Slug != tangma.DefaultCompanionSlug || st != CompanionStateIdle {
		t.Fatalf("expected active primary companion idle, got slug=%q state=%q", bz.Spec.Slug, st)
	}

	// Switch active selection to demo while idle -> footer should follow active companion.
	app.selectCompanion("demo")
	tt.Frame()
	bz, st = app.mainBotEntry()
	if bz.Spec.Slug != "demo" || st != CompanionStateIdle {
		t.Fatalf("expected footer to fall back to active demo companion, got slug=%q state=%q", bz.Spec.Slug, st)
	}

	// Switch active back to primary, but make demo actively working -> footer must show working demo companion!
	app.selectCompanion(tangma.DefaultCompanionSlug)
	demoTab := "companion:demo:main"
	th := app.bot.threads[demoTab]
	if th == nil {
		th = &botThread{}
		app.bot.threads[demoTab] = th
	}
	th.running = true
	tt.Frame()

	bz, st = app.mainBotEntry()
	if bz.Spec.Slug != "demo" {
		t.Fatalf("expected footer to prioritize working companion demo, got %q", bz.Spec.Slug)
	}
	if !isWorkingCompanionState(st) {
		t.Fatalf("expected working state for demo companion, got %q", st)
	}

	// In BOTH WorkspaceChat and WorkspaceCode, the left sidebar footer hides any Bot row and keeps only Settings.
	chatFooterView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderMainBotFooter(c, pal)
	}, 260, 80)
	chatFooterView.Frame()
	if chatFooterView.HasText("演示伙伴") {
		t.Fatal("expected WorkspaceChat bottom-left footer to hide Bot mascot")
	}
	findRect(t, chatFooterView, "设置")

	app.workspace = cds.WorkspaceCode
	codeFooterView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderMainBotFooter(c, pal)
	}, 260, 80)
	codeFooterView.Frame()
	if codeFooterView.HasText("演示伙伴") {
		t.Fatal("expected WorkspaceCode bottom-left footer to keep Settings only (no old Bot row)")
	}
	findRect(t, codeFooterView, "设置")

	// In WorkspaceCode, ADE renders zero Bot desktop-pet overlays.
	tt.Frame()
	for _, forbidden := range []string{"主助手形象", "助手形象", "助手 演示伙伴"} {
		if _, ok := tt.Find(forbidden); ok {
			t.Fatalf("expected no Bot desktop-pet %q in WorkspaceCode", forbidden)
		}
	}
}

func TestBotDrawerUnifiedTabsAndCapabilityToggles(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()

	app.bot.drawer = botDrawerSoulMemory
	app.bot.drawerOpen = true

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Children(func() {
			app.renderBotDrawerPanel(c, pal)
		})
	}, 400, 900)
	view.Frame()

	// Context belongs to the selected session.
	for _, tab := range []string{"人设记忆", "技能", "权限", "上下文"} {
		has(t, view, tab)
	}

	// Switch to 权限 tab -> shows 3 orthogonal sections: 审批策略, 能力开关, 工作区范围.
	click(t, view, "权限")
	if app.bot.drawer != botDrawerPermissions {
		t.Fatalf("expected drawer to switch to botDrawerPermissions, got %v", app.bot.drawer)
	}
	has(t, view, "工具权限模式")
	has(t, view, "能力开关")
	has(t, view, "电脑操控")
	has(t, view, "联网检索")
	has(t, view, "终端执行")
	has(t, view, "外部打开")
	has(t, view, "工作区目录")
	// Persistent secondary capability captions must be moved to hover tooltips/help tips.
	for _, caption := range []string{
		"允许截屏、键鼠模拟与桌面窗口操控",
		"允许访问网页、抓取内容与在线检索",
		"允许在工作区内运行本地终端命令",
		"允许调用系统默认应用打开文件或目录",
	} {
		if view.HasText(caption) {
			t.Fatalf("capability toggle must not show persistent secondary caption %q, texts=%v", caption, view.Texts())
		}
	}

	// Toggle 电脑操控 on and verify persistence without altering PermissionMode.
	click(t, view, "电脑操控开关")
	bz, ok := app.activeCompanionEntry()
	if !ok {
		t.Fatal("missing active companion")
	}
	if !bz.Spec.Capabilities.ComputerControl {
		t.Fatal("expected ComputerControl capability to be persisted as true")
	}
	if bz.Spec.PermissionMode != "ask" {
		t.Fatalf("toggling capability must not alter PermissionMode, got %q", bz.Spec.PermissionMode)
	}
}

func TestBotDrawerIdentityAndModelModalsCenteredAndEffortPersists(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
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
	app.selectCompanion("demo")
	tt.Frame()

	app.bot.drawer = botDrawerSoulMemory
	app.bot.drawerOpen = true
	tt.Frame()

	// Open unified Edit Companion modal and verify enlarged hero avatar sits above form fields.
	click(t, tt, "编辑伙伴身份")
	has(t, tt, "编辑伙伴")
	heroRect := findRect(t, tt, "伙伴形象预览")
	labelRect := findRect(t, tt, "伙伴名称")
	if heroRect.Y+heroRect.H >= labelRect.Y {
		t.Fatalf("expected hero avatar above name field in edit modal: hero=%+v label=%+v", heroRect, labelRect)
	}
	// Clearing the name triggers error banner without dropping focus from the name input.
	tt.ClickAt(labelRect.X+20, labelRect.Y+labelRect.H+16)
	tt.Key(ui.Ctrl, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	has(t, tt, "伙伴名称不能为空")
	if !tt.Focused("伙伴名称") {
		t.Fatal("expected name input to retain focus when error banner appeared")
	}
	tt.Type("新糖包")
	if !tt.Focused("伙伴名称") {
		t.Fatal("expected name input to retain focus when error banner cleared")
	}
	// Clicking 完成 dismisses the modal cleanly.
	click(t, tt, "完成")
	if app.bot.identityEditOpen {
		t.Fatal("expected identityEditOpen to dismiss on 完成 click")
	}

	// Open topbar model popover and verify per-Companion, model-aware thinking intensity works.
	click(t, tt, "模型 deepseek-v4.1-flash")
	has(t, tt, "思考强度")
	click(t, tt, "思考强度滑杆")
	tt.Key(0, ui.KeyEnd)
	if !app.bot.modelMenuOpen {
		t.Fatal("expected model popover to stay open after selecting effort")
	}
	bz, ok := app.activeCompanionEntry()
	if !ok || bz.Spec.ReasoningEffort != "high" {
		t.Fatalf("expected demo Spec.ReasoningEffort='high', got %+v (ok=%v)", bz.Spec, ok)
	}
	if app.deps.Tangma != nil {
		if eff, ok := app.deps.Tangma.CompanionReasoningEffort("demo"); !ok || eff != "high" {
			t.Fatalf("expected Tangma.CompanionReasoningEffort('demo')='high', got %q (ok=%v)", eff, ok)
		}
	}
	// Switching to another Companion does NOT inherit demo's 'high' effort.
	tt.ClickAt(12, 12)
	app.selectCompanion(tangma.DefaultCompanionSlug)
	tt.Frame()
	other, ok := app.activeCompanionEntry()
	if !ok || other.Spec.Slug != tangma.DefaultCompanionSlug || other.Spec.ReasoningEffort != "" {
		t.Fatalf("expected other companion (%s) Spec.ReasoningEffort='', got %+v", tangma.DefaultCompanionSlug, other.Spec)
	}

	// Switch back to demo and verify model-aware effort ladders (GPT-4o hides effort; Codex shows minimal/xhigh).
	app.selectCompanion("demo")
	tt.Frame()
	if _, err := app.deps.Providers.Upsert(provider.ProviderConfig{
		ID:      "openai",
		Name:    "OpenAI",
		Kind:    provider.ProviderKindResponses,
		BaseURL: "http://127.0.0.1",
		Enabled: true,
		Models:  []provider.ProviderModel{{ID: "gpt-4o"}, {ID: "gpt-6.2-sol"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.deps.Providers.SetKey("openai", "sk-openai-key"); err != nil {
		t.Fatal(err)
	}
	app.refreshProviders()
	tt.Frame()

	click(t, tt, "模型 deepseek-v4.1-flash")
	click(t, tt, "gpt-4o")
	if tt.HasText("思考强度") {
		t.Fatalf("gpt-4o (non-reasoning) should hide 思考强度, texts=%v", tt.Texts())
	}
	click(t, tt, "gpt-6.2-sol")
	has(t, tt, "思考强度")
	click(t, tt, "思考强度滑杆")
	tt.Key(0, ui.KeyEnd)
	has(t, tt, "XHigh")
	bz, _ = app.activeCompanionEntry()
	if bz.Spec.ReasoningEffort != "xhigh" {
		t.Fatalf("expected demo Spec.ReasoningEffort='xhigh' for gpt-6.2-sol, got %q", bz.Spec.ReasoningEffort)
	}
	// Selecting Default sets explicit default so legacy bot.reasoningEffort does not override it.
	app.bot.reasoningEffort = "medium"
	tt.Key(0, ui.KeyHome)
	has(t, tt, "Default")
	bz, _ = app.activeCompanionEntry()
	if bz.Spec.ReasoningEffort != "" || !bz.Spec.ReasoningEffortSet {
		t.Fatalf("expected explicit default effort, got %+v", bz.Spec)
	}
	effProv, effModel := app.activeCompanionEffectiveProviderAndModel(bz)
	if eff := app.effectiveBotReasoningEffort(bz, effProv.Kind, effModel); eff != "" {
		t.Fatalf("expected explicit default effort to stay empty despite legacy fallback, got %q", eff)
	}
}

func TestBotSelectPopoverScrollIntoView(t *testing.T) {
	opts := make([]cds.SelectOption, 0, 24)
	for i := 0; i < 24; i++ {
		opts = append(opts, cds.SelectOption{
			Value: fmt.Sprintf("m-%02d", i),
			Label: fmt.Sprintf("model-%02d", i),
			Group: "Demo",
		})
	}
	open := false
	selected := "m-23"
	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Padding(20).Children(func() {
			if chosen, changed := cds.SelectPopover(c, pal, &open, selected, opts, cds.SelectPopoverConfig{
				Width: 260, MaxHeight: 180, AnchorLabel: "选择模型",
			}); changed {
				selected = chosen.Value
			}
		})
	}, 400, 400)
	view.Frame()
	click(t, view, "选择模型")
	// Selected item at the end of a long list should be scrolled into view on open.
	r := findRect(t, view, "model-23")
	if r.Y+r.H > 400 {
		t.Fatalf("expected model-23 scrolled into view, rect=%+v", r)
	}
}

func TestBotSocialSidebarCardsAndDrawerThreeTabsTopbarHighlight(t *testing.T) {
	app, tt := newTestApp(t)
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
	click(t, tt, "演示伙伴")
	tt.Advance(250 * time.Millisecond)

	th := app.activeThread()
	if th == nil {
		t.Fatal("missing active thread")
	}
	th.messages = append(th.messages, botMessage{Role: "assistant", Content: "这是一条缓存的对话消息"})
	app.refreshCompanionLastMessage("demo")
	tt.Frame()

	// Direct left sidebar shows all Companions + expanded sessions directly underneath (no shortModel clutter in sidebar).
	has(t, tt, "deepseek-v4.1-flash")
	sidebarRect := findRect(t, tt, "侧栏")
	mainChatRect := findRect(t, tt, "主会话")
	if mainChatRect.X < sidebarRect.X || mainChatRect.X+mainChatRect.W > sidebarRect.X+sidebarRect.W-4 {
		t.Fatalf("expected 主会话 thread strictly inside left sidebar (sidebar=%+v rect=%+v)", sidebarRect, mainChatRect)
	}
	if slices.Contains(tt.Texts(), "新建会话") {
		t.Fatalf("expected standalone bottom 新建会话 button removed from session tree, texts=%v", tt.Texts())
	}
	findRect(t, tt, "新建会话 演示伙伴")

	// Create a side chat directly from the companion card's stationary "+" button.
	before := len(app.bot.chatsBySlug["demo"])
	click(t, tt, "新建会话 演示伙伴")
	waitFrame(t, tt, func() bool { return len(app.bot.chatsBySlug["demo"]) == before+1 })

	// Clicking topbar fingerprint button opens unified drawer to 人设记忆 by default.
	click(t, tt, "伙伴详情")
	findRect(t, tt, "伙伴详情抽屉")
	if app.bot.drawer != botDrawerSoulMemory {
		t.Fatalf("expected default inspector tab botDrawerSoulMemory, got %v", app.bot.drawer)
	}
	has(t, tt, "人设正文")
	waitFrame(t, tt, func() bool { return tt.HasText("长期记忆") })
	has(t, tt, "主题文件")

	// Context tab shows session context details directly.
	click(t, tt, "上下文")
	has(t, tt, "上下文健康度")

	// Switching to 权限 keeps the topbar fingerprint button active.
	click(t, tt, "权限")
	if app.bot.drawer != botDrawerPermissions || !app.isBotInspectorDrawerOpen() {
		t.Fatalf("expected botDrawerPermissions active and inspector open, drawer=%v open=%v", app.bot.drawer, app.bot.drawerOpen)
	}
	has(t, tt, "工具权限模式")

	// Closing and reopening topbar button remembers the last opened tab (权限).
	click(t, tt, "关闭抽屉")
	if app.isBotInspectorDrawerOpen() {
		t.Fatal("expected drawer closed")
	}
	click(t, tt, "伙伴详情")
	if app.bot.drawer != botDrawerPermissions {
		t.Fatalf("expected reopening inspector to remember last tab botDrawerPermissions, got %v", app.bot.drawer)
	}
}

func TestBotReasoningEffortRespectsProviderModelDeclaredEfforts(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.bot.providersLoaded = true
	app.bot.providers = []provider.ProviderInfo{
		{
			ID:         "custom-p",
			Name:       "Custom",
			Kind:       provider.ProviderKindResponses,
			Enabled:    true,
			Configured: true,
			Model:      "declared-thinking",
			Models: []provider.ProviderModel{
				{ID: "declared-thinking", ReasoningEfforts: []string{"low", "high"}},
				{ID: "gpt-4o"},
				{ID: "claude-sonnet-4"},
			},
		},
	}
	for i := range app.bot.companions {
		if app.bot.companions[i].Spec.Slug == app.bot.activeCompanion {
			app.bot.companions[i].Spec.ProviderID = "custom-p"
			app.bot.companions[i].Spec.Model = "declared-thinking"
			app.bot.companions[i].Spec.ReasoningEffort = "xhigh"
			app.bot.companions[i].Spec.ReasoningEffortSet = true
		}
	}
	tt.Frame()

	bz, _ := app.activeCompanionEntry()
	effProv, effModel := app.activeCompanionEffectiveProviderAndModel(bz)
	// Declared ReasoningEfforts=["low","high"] yields exactly Default/Low/High and degrades "xhigh" -> "high".
	opts := botEffortOptionsForModelSpec(effProv.Kind, providerModelSpec(effProv, effModel))
	if len(opts) != 3 || opts[0].Value != "" || opts[1].Value != "low" || opts[2].Value != "high" {
		t.Fatalf("expected declared [Default Low High], got %+v", opts)
	}
	if eff := app.effectiveBotReasoningEffort(bz, effProv.Kind, effModel); eff != "high" {
		t.Fatalf("expected xhigh degraded to 'high' for declared-thinking, got %q", eff)
	}

	// Open model capsule and verify Medium/XHigh/Max are not shown for declared-thinking, then switch to gpt-4o.
	click(t, tt, "模型 declared-thinking")
	has(t, tt, "思考强度")
	has(t, tt, "High")
	if tt.HasText("XHigh") || tt.HasText("Max") {
		t.Fatalf("declared-thinking should not show undeclared XHigh/Max, texts=%v", tt.Texts())
	}
	click(t, tt, "gpt-4o")
	if tt.HasText("思考强度") {
		t.Fatalf("switching to non-reasoning gpt-4o must hide 思考强度, texts=%v", tt.Texts())
	}
	click(t, tt, "claude-sonnet-4")
	has(t, tt, "思考强度")
	has(t, tt, "High")
	if tt.HasText("XHigh") || tt.HasText("Max") {
		t.Fatalf("claude-sonnet-4 must degrade xhigh -> High and hide XHigh/Max, texts=%v", tt.Texts())
	}
}
