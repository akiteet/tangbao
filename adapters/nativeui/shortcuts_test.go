package nativeui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/codehost"
)

func TestGlobalShortcutCatalogConflictFree(t *testing.T) {
	specs := GlobalShortcutCatalog()
	if len(specs) == 0 {
		t.Fatal("GlobalShortcutCatalog returned empty slice")
	}
	if err := ValidateShortcutCatalog(specs); err != nil {
		t.Fatalf("ValidateShortcutCatalog failed: %v", err)
	}

	seenScopes := map[ShortcutScope]int{}
	for _, sp := range specs {
		seenScopes[sp.Category]++
		if sp.Keys == "" || sp.Title == "" {
			t.Fatalf("incomplete shortcut spec: %+v", sp)
		}
	}
	for _, scope := range []ShortcutScope{ShortcutScopeGlobal, ShortcutScopeBot, ShortcutScopeADE} {
		if seenScopes[scope] == 0 {
			t.Fatalf("missing shortcuts for scope %q", scope)
		}
	}

	reserved := []struct {
		mods ui.Modifiers
		key  ui.Key
	}{
		{ui.Ctrl, ui.KeyC},
		{ui.Ctrl, ui.KeyV},
		{ui.Ctrl, ui.KeyX},
		{ui.Ctrl, ui.KeyZ},
		{ui.Ctrl, ui.KeyY},
		{ui.Ctrl, ui.KeyA},
		{ui.Ctrl, ui.KeyS},
		{ui.Ctrl, ui.KeyF},
		{ui.Ctrl, ui.KeyP},
		{ui.Alt, ui.KeyF4},
		{ui.Alt, ui.KeyTab},
		{ui.Ctrl | ui.Shift, ui.KeyEscape},
		{ui.Ctrl | ui.Alt, ui.KeyDelete},
		{ui.Super, ui.KeyL},
		{0, ui.KeyK},
		{0, ui.KeySlash},
	}
	for _, r := range reserved {
		if !isReservedOSShortcut(r.mods, r.key) {
			t.Fatalf("expected (%v, %v) to be flagged as reserved", r.mods, r.key)
		}
	}
}

func TestGlobalShortcutsAndOverlays(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()

	// Ctrl+B toggles sidebar.
	if app.sidebarCollapsed {
		t.Fatal("sidebar should start expanded")
	}
	tt.Key(ui.Cmd, ui.KeyB)
	if !app.sidebarCollapsed {
		t.Fatal("Ctrl+B should collapse sidebar")
	}
	tt.Key(ui.Cmd, ui.KeyB)
	if app.sidebarCollapsed {
		t.Fatal("second Ctrl+B should expand sidebar")
	}

	// Ctrl+, opens and closes Settings modal.
	tt.Key(ui.Cmd, ui.KeyComma)
	if !app.settingsOpen {
		t.Fatal("Ctrl+, should open settings")
	}
	tt.Key(ui.Cmd, ui.KeyComma)
	if app.settingsOpen {
		t.Fatal("Ctrl+, while settings is open should close settings")
	}

	// Ctrl+/ and F1 toggle the Shortcuts Cheatsheet overlay; Esc closes it.
	tt.Key(ui.Cmd, ui.KeySlash)
	if !app.shortcutsOpen {
		t.Fatal("Ctrl+/ should open shortcuts cheatsheet")
	}
	has(t, tt, "快捷键一览")
	has(t, tt, "命令面板 / 快速跳转")
	if tt.HasText("搜索并执行全局命令、切换伙伴或工作区操作") {
		t.Fatal("shortcuts overlay should not render redundant secondary descriptions")
	}
	tt.Key(0, ui.KeyEscape)
	if app.shortcutsOpen {
		t.Fatal("Esc should close shortcuts cheatsheet")
	}
	tt.Key(0, ui.KeyF1)
	if !app.shortcutsOpen {
		t.Fatal("F1 should open shortcuts cheatsheet")
	}
	tt.Key(0, ui.KeyF1)
	if app.shortcutsOpen {
		t.Fatal("F1 should toggle shortcuts cheatsheet closed")
	}

	// Ctrl+Shift+D toggles Bot drawer (default 人设记忆 tab), Esc closes it.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyD)
	if !app.bot.drawerOpen || app.bot.drawer != botDrawerSoulMemory {
		t.Fatalf("Ctrl+Shift+D should open bot inspector drawer, open=%v drawer=%v", app.bot.drawerOpen, app.bot.drawer)
	}
	tt.Key(0, ui.KeyEscape)
	if app.bot.drawerOpen {
		t.Fatal("Esc should close bot drawer")
	}

	// Ctrl+N in Bot mode creates a new side chat.
	beforeChats := len(app.bot.chatsBySlug[app.bot.activeCompanion])
	tt.Key(ui.Cmd, ui.KeyN)
	deadline := tt
	_ = deadline
	for i := 0; i < 20 && len(app.bot.chatsBySlug[app.bot.activeCompanion]) == beforeChats; i++ {
		tt.Frame()
	}
	if len(app.bot.chatsBySlug[app.bot.activeCompanion]) != beforeChats+1 {
		t.Fatalf("Ctrl+N in Bot mode should create a side chat: before=%d after=%d", beforeChats, len(app.bot.chatsBySlug[app.bot.activeCompanion]))
	}

	// Ctrl+L focuses Bot composer input, and typing bare keys does not trigger shortcuts.
	tt.Key(ui.Cmd, ui.KeyL)
	tt.Type("k/b")
	th := app.activeThread()
	if th == nil || th.draft != "k/b" {
		t.Fatalf("expected focused composer to receive 'k/b', got thread=%+v", th)
	}
	if app.commandOpen || app.shortcutsOpen || app.sidebarCollapsed {
		t.Fatalf("bare keys while typing triggered shortcuts: cmd=%v help=%v sidebar=%v", app.commandOpen, app.shortcutsOpen, app.sidebarCollapsed)
	}

	// Ctrl+Shift+M switches between Bot and ADE mode.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyM)
	if app.workspace != cds.WorkspaceCode {
		t.Fatalf("Ctrl+Shift+M should switch to ADE mode, got %v", app.workspace)
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyM)
	if app.workspace != cds.WorkspaceChat {
		t.Fatalf("second Ctrl+Shift+M should switch back to Bot mode, got %v", app.workspace)
	}
}

func TestADEShortcutsTabsAndDiff(t *testing.T) {
	app, tt := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
	}
	app.code.selectedEngine = "codex"

	projDir := t.TempDir()
	app.code.activeProject = projDir
	task, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:    "测试工作区",
		EngineID: "codex",
	})
	if err != nil {
		t.Fatalf("createCodeTaskWithRequest: %v", err)
	}
	app.code.activeTaskID = task.ID
	app.workspace = cds.WorkspaceCode
	tt.Frame()

	// Ctrl+N opens Orca launcher and launches a new Agent Chat tab in ADE mode.
	tt.Key(ui.Cmd, ui.KeyN)
	click(t, tt, "启动聊天")
	activeTask := app.activeCodeTask()
	if activeTask == nil || len(app.workspaceAgentTabs(activeTask)) != 2 {
		t.Fatalf("Ctrl+N in ADE mode should add agent tab, got %+v", activeTask)
	}
	tab1ID := activeTask.Sessions[0].ID
	tab2ID := activeTask.Sessions[1].ID
	if activeTask.ActiveSessionID != tab2ID {
		t.Fatalf("expected new tab %q active, got %q", tab2ID, activeTask.ActiveSessionID)
	}

	tt.Type("draft two")
	if app.code.draft != "draft two" {
		t.Fatalf("new tab lost keyboard focus: %q", app.code.draft)
	}
	click(t, tt, "向右分屏 (Ctrl+\\)")
	has(t, tt, "关闭此分屏")
	// Right pane is empty; click its "关闭此分屏" button at its top-right edge rather than Pane 1's.
	leftClose := findRect(t, tt, "关闭此分屏")
	emptyPane := findRect(t, tt, "空工作区")
	rightCloseX := emptyPane.X + emptyPane.W - leftClose.W/2 - 6
	rightCloseY := leftClose.Y + leftClose.H/2
	tt.Move(rightCloseX, rightCloseY)
	tt.Press(rightCloseX, rightCloseY)
	tt.Release(rightCloseX, rightCloseY)
	tt.Frame()
	first := findRect(t, tt, "标签：Codex 1")
	second := findRect(t, tt, "标签：Codex 2")
	x, y := first.X+first.W/2, first.Y+first.H/2
	tt.Move(x, y)
	tt.Press(x, y)
	tt.Move(second.X+second.W/2, y)
	tt.Frame()
	tt.Release(second.X+second.W/2, y)
	tt.Frame()
	pane := findPaneByID(activeTask.paneRoot, activeTask.activePaneID)
	if pane == nil || len(pane.TabIDs) < 2 || pane.TabIDs[0] != tab2ID {
		t.Fatalf("drag did not reorder tabs: pane=%+v", pane)
	}
	first = findRect(t, tt, "标签：Codex 1")
	second = findRect(t, tt, "标签：Codex 2")
	x, y = first.X+first.W/2, first.Y+first.H/2
	tt.Move(x, y)
	tt.Press(x, y)
	tt.Move(second.X+second.W/2, y)
	tt.Frame()
	tt.Release(second.X+second.W/2, y)
	tt.Frame()
	// Ctrl+Shift+T adds a new Terminal tab.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyT)
	termTabs := app.code.termTabsByTask[activeTask.ID]
	if len(termTabs) != 1 || activeTask.ActiveTermTabID != termTabs[0].ID {
		t.Fatalf("Ctrl+Shift+T should add terminal tab, termTabs=%+v active=%q", termTabs, activeTask.ActiveTermTabID)
	}

	// Ctrl+Tab cycles back to first tab, Ctrl+Shift+Tab cycles to previous (terminal tab).
	tt.Key(ui.Ctrl, ui.KeyTab)
	if activeTask.ActiveTermTabID != "" || activeTask.ActiveSessionID != tab1ID {
		t.Fatalf("Ctrl+Tab should cycle to tab 1 (%q), got session=%q term=%q", tab1ID, activeTask.ActiveSessionID, activeTask.ActiveTermTabID)
	}
	tt.Key(ui.Ctrl|ui.Shift, ui.KeyTab)
	if activeTask.ActiveTermTabID != termTabs[0].ID {
		t.Fatalf("Ctrl+Shift+Tab should cycle back to terminal tab %q, got %q", termTabs[0].ID, activeTask.ActiveTermTabID)
	}

	// Alt+2 jumps to tab 2, Alt+9 is a safe no-op.
	tt.Key(ui.Alt, ui.Key2)
	if activeTask.ActiveTermTabID != "" || activeTask.ActiveSessionID != tab2ID {
		t.Fatalf("Alt+2 should jump to tab 2 (%q), got session=%q term=%q", tab2ID, activeTask.ActiveSessionID, activeTask.ActiveTermTabID)
	}
	tt.Key(ui.Alt, ui.Key9)
	if activeTask.ActiveSessionID != tab2ID {
		t.Fatalf("Alt+9 out of range should be no-op, got %q", activeTask.ActiveSessionID)
	}

	// Ctrl+Shift+D toggles Diff panel in ADE mode, Esc closes it.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyD)
	if !app.code.showDiff {
		t.Fatal("Ctrl+Shift+D in ADE mode should toggle diff panel on")
	}
	tt.Key(0, ui.KeyEscape)
	if app.code.showDiff {
		t.Fatal("Esc should close diff panel in ADE mode")
	}

	// Ctrl+L focuses ADE composer input.
	tt.Key(ui.Cmd, ui.KeyL)
	tt.Type("fix bug")
	if app.code.draft != "draft twofix bug" {
		t.Fatalf("Ctrl+L in ADE mode should focus composer, got draft=%q", app.code.draft)
	}

	// Ctrl+W closes active tab (tab 2).
	tt.Key(ui.Cmd, ui.KeyW)
	if len(app.workspaceAgentTabs(activeTask)) != 1 {
		t.Fatalf("Ctrl+W should close active agent tab, remaining=%d", len(app.workspaceAgentTabs(activeTask)))
	}
}
