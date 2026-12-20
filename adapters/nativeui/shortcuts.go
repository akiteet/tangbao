package nativeui

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
)

// ShortcutScope identifies which workspace or context a shortcut applies to.
type ShortcutScope string

const (
	ShortcutScopeGlobal ShortcutScope = "全局"
	ShortcutScopeBot    ShortcutScope = "Bot"
	ShortcutScopeADE    ShortcutScope = "ADE"
)

// ShortcutSpec describes a conflict-free keyboard shortcut exposed in the
// cheatsheet overlay and Settings reference table.
type ShortcutSpec struct {
	ID          string
	Category    ShortcutScope
	Keys        string
	AltKeys     string
	Title       string
	Mods        ui.Modifiers `json:"-"`
	Key         ui.Key       `json:"-"`
	AltMods     ui.Modifiers `json:"-"`
	AltKey      ui.Key       `json:"-"`
	AllowRepeat bool         `json:"-"`
}

// GlobalShortcutCatalog returns all conflict-free application shortcuts
// grouped in display order: 全局, Bot, ADE.
func GlobalShortcutCatalog() []ShortcutSpec {
	return []ShortcutSpec{
		{
			ID:       "global.command-palette",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyK),
			Title:    "命令面板 / 快速跳转",
			Mods:     ui.Cmd,
			Key:      ui.KeyK,
		},
		{
			ID:       "global.toggle-sidebar",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyB),
			Title:    "折叠 / 展开侧栏",
			Mods:     ui.Cmd,
			Key:      ui.KeyB,
		},
		{
			ID:       "global.toggle-settings",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyComma),
			Title:    "打开 / 关闭设置",
			Mods:     ui.Cmd,
			Key:      ui.KeyComma,
		},
		{
			ID:       "global.switch-workspace",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyM),
			Title:    "切换 Bot / ADE 模式",
			Mods:     ui.Cmd | ui.Shift,
			Key:      ui.KeyM,
		},
		{
			ID:       "global.toggle-drawer",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyD),
			Title:    "切换右侧抽屉 / 变更面板",
			Mods:     ui.Cmd | ui.Shift,
			Key:      ui.KeyD,
		},
		{
			ID:       "global.focus-composer",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyL),
			Title:    "聚焦输入框",
			Mods:     ui.Cmd,
			Key:      ui.KeyL,
		},
		{
			ID:       "global.shortcuts-help",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeySlash),
			AltKeys:  "F1",
			Title:    "快捷键一览",
			Mods:     ui.Cmd,
			Key:      ui.KeySlash,
			AltMods:  0,
			AltKey:   ui.KeyF1,
		},
		{
			ID:       "global.escape",
			Category: ShortcutScopeGlobal,
			Keys:     "Esc",
			Title:    "关闭浮层 / 抽屉",
			Mods:     0,
			Key:      ui.KeyEscape,
		},
		{
			ID:       "global.zoom-in",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyEqual),
			Title:    "放大界面",
			Mods:     ui.Cmd,
			Key:      ui.KeyEqual,
		},
		{
			ID:       "global.zoom-out",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyMinus),
			Title:    "缩小界面",
			Mods:     ui.Cmd,
			Key:      ui.KeyMinus,
		},
		{
			ID:       "global.zoom-reset",
			Category: ShortcutScopeGlobal,
			Keys:     formatShortcutCombo(ui.Cmd, ui.Key0),
			Title:    "重置缩放",
			Mods:     ui.Cmd,
			Key:      ui.Key0,
		},
		{
			ID:       "bot.new-session",
			Category: ShortcutScopeBot,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyN),
			Title:    "新建侧边会话",
			Mods:     ui.Cmd,
			Key:      ui.KeyN,
		},
		{
			ID:       "bot.new-companion",
			Category: ShortcutScopeBot,
			Keys:     formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyN),
			Title:    "新建伙伴",
			Mods:     ui.Cmd | ui.Shift,
			Key:      ui.KeyN,
		},
		{
			ID:       "ade.new-agent-tab",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyN),
			Title:    "新建会话",
			Mods:     ui.Cmd,
			Key:      ui.KeyN,
		},
		{
			ID:       "ade.new-terminal-tab",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyT),
			Title:    "新建终端标签",
			Mods:     ui.Cmd | ui.Shift,
			Key:      ui.KeyT,
		},
		{
			ID:       "ade.close-tab",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyW),
			Title:    "关闭当前标签",
			Mods:     ui.Cmd,
			Key:      ui.KeyW,
		},
		{
			ID:       "ade.split-right",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Cmd, ui.KeyBackslash),
			Title:    "向右分屏",
			Mods:     ui.Cmd,
			Key:      ui.KeyBackslash,
		},
		{
			ID:       "ade.split-down",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyBackslash),
			Title:    "向下分屏",
			Mods:     ui.Cmd | ui.Shift,
			Key:      ui.KeyBackslash,
		},
		{
			ID:       "ade.next-pane",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyBracketRight),
			Title:    "切换到下一个分屏",
			Mods:     ui.Cmd | ui.Shift,
			Key:      ui.KeyBracketRight,
		},
		{
			ID:       "ade.prev-pane",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyBracketLeft),
			Title:    "切换到上一个分屏",
			Mods:     ui.Cmd | ui.Shift,
			Key:      ui.KeyBracketLeft,
		},
		{
			ID:       "ade.next-tab",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Ctrl, ui.KeyTab),
			Title:    "下一个标签",
			Mods:     ui.Ctrl,
			Key:      ui.KeyTab,
		},
		{
			ID:       "ade.prev-tab",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Ctrl|ui.Shift, ui.KeyTab),
			Title:    "上一个标签",
			Mods:     ui.Ctrl | ui.Shift,
			Key:      ui.KeyTab,
		},
		{
			ID:       "ade.jump-tab",
			Category: ShortcutScopeADE,
			Keys:     "Alt+1~9",
			Title:    "切换到第 1~9 个标签",
			Mods:     ui.Alt,
			Key:      ui.Key1,
		},
		{
			ID:       "ade.new-workspace",
			Category: ShortcutScopeADE,
			Keys:     formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyN),
			Title:    "新建会话 / 工作区",
			Mods:     ui.Cmd | ui.Shift,
			Key:      ui.KeyN,
		},
	}
}

func formatShortcutCombo(mods ui.Modifiers, key ui.Key) string {
	var parts []string
	if runtime.GOOS == "darwin" {
		if mods&ui.Ctrl != 0 {
			parts = append(parts, "Ctrl")
		}
		if mods&ui.Alt != 0 {
			parts = append(parts, "Option")
		}
		if mods&ui.Shift != 0 {
			parts = append(parts, "Shift")
		}
		if mods&ui.Super != 0 {
			parts = append(parts, "Cmd")
		}
	} else {
		if mods&ui.Ctrl != 0 {
			parts = append(parts, "Ctrl")
		}
		if mods&ui.Alt != 0 {
			parts = append(parts, "Alt")
		}
		if mods&ui.Shift != 0 {
			parts = append(parts, "Shift")
		}
		if mods&ui.Super != 0 {
			parts = append(parts, "Win")
		}
	}
	parts = append(parts, shortcutKeyName(key))
	return strings.Join(parts, "+")
}

func shortcutKeyName(key ui.Key) string {
	switch key {
	case ui.KeyEscape:
		return "Esc"
	case ui.KeyTab:
		return "Tab"
	case ui.KeyComma:
		return ","
	case ui.KeySlash:
		return "/"
	case ui.KeyEqual:
		return "="
	case ui.KeyMinus:
		return "-"
	case ui.KeyBackslash:
		return "\\"
	case ui.KeyBracketLeft:
		return "["
	case ui.KeyBracketRight:
		return "]"
	case ui.KeyF1:
		return "F1"
	}
	if key >= ui.KeyA && key <= ui.KeyZ {
		return string(rune('A' + (key - ui.KeyA)))
	}
	if key >= ui.Key0 && key <= ui.Key9 {
		return string(rune('0' + (key - ui.Key0)))
	}
	return fmt.Sprintf("Key(%d)", key)
}

// ValidateShortcutCatalog verifies that no entry collides within or across
// active scopes and that no OS/Windows/text-editing reserved shortcut is bound.
func ValidateShortcutCatalog(specs []ShortcutSpec) error {
	type bindingKey struct {
		scope ShortcutScope
		mods  ui.Modifiers
		key   ui.Key
	}
	seen := make(map[bindingKey]string, len(specs)*2)

	checkBinding := func(id string, scope ShortcutScope, mods ui.Modifiers, key ui.Key) error {
		if key == 0 {
			return nil
		}
		if isReservedOSShortcut(mods, key) {
			return fmt.Errorf("shortcut %s (%s) conflicts with OS/text-editing reserved binding", id, formatShortcutCombo(mods, key))
		}
		bk := bindingKey{scope: scope, mods: mods, key: key}
		if prev, exists := seen[bk]; exists {
			return fmt.Errorf("shortcut %s duplicates (%s, %s) already used by %s", id, scope, formatShortcutCombo(mods, key), prev)
		}
		seen[bk] = id

		if scope != ShortcutScopeGlobal {
			if prev, exists := seen[bindingKey{scope: ShortcutScopeGlobal, mods: mods, key: key}]; exists {
				return fmt.Errorf("shortcut %s (%s) shadows global shortcut %s", id, scope, prev)
			}
		} else {
			for _, other := range []ShortcutScope{ShortcutScopeBot, ShortcutScopeADE} {
				if prev, exists := seen[bindingKey{scope: other, mods: mods, key: key}]; exists {
					return fmt.Errorf("global shortcut %s shadows %s shortcut %s", id, other, prev)
				}
			}
		}
		return nil
	}

	for _, sp := range specs {
		if sp.ID == "" {
			return fmt.Errorf("shortcut spec missing ID")
		}
		if err := checkBinding(sp.ID, sp.Category, sp.Mods, sp.Key); err != nil {
			return err
		}
		if sp.AltKey != 0 {
			if err := checkBinding(sp.ID+"#alt", sp.Category, sp.AltMods, sp.AltKey); err != nil {
				return err
			}
		}
	}
	return nil
}

func isReservedOSShortcut(mods ui.Modifiers, key ui.Key) bool {
	if runtime.GOOS != "darwin" && mods&ui.Super != 0 {
		return true
	}
	// Bare single keys (without Ctrl/Alt/Super) are forbidden except Esc and F1..F12
	// so typing in text fields never triggers app shortcuts.
	if mods&(ui.Ctrl|ui.Alt|ui.Super) == 0 {
		if key != ui.KeyEscape && (key < ui.KeyF1 || key > ui.KeyF12) {
			return true
		}
	}
	// Standard text-editing chords (Ctrl+C/V/X/Z/Y/A/S/F/P).
	if mods == ui.Ctrl || mods == ui.Cmd {
		switch key {
		case ui.KeyC, ui.KeyV, ui.KeyX, ui.KeyZ, ui.KeyY, ui.KeyA, ui.KeyS, ui.KeyF, ui.KeyP:
			return true
		}
	}
	// OS / Windows reserved chords.
	if mods == ui.Alt && (key == ui.KeyF4 || key == ui.KeyTab) {
		return true
	}
	if mods == (ui.Ctrl|ui.Shift) && key == ui.KeyEscape {
		return true
	}
	if mods == (ui.Ctrl|ui.Alt) && key == ui.KeyDelete {
		return true
	}
	return false
}

// bindCodeComposer binds the ADE composer TextArea element to App's handle so
// Ctrl+L can focus the active ADE composer input without editing code_view.go.
func (a *App) bindCodeComposer(el ui.Element) ui.Element {
	return el.Bind(&a.codeComposerHandle)
}

func (a *App) registerGlobalShortcuts(c *ui.Context) {
	c.SetZoom(a.uiZoom())

	bindOnce := func(mods ui.Modifiers, key ui.Key, fn func()) {
		if fn == nil {
			return
		}
		c.OnShortcut(mods, key, fn)
	}
	bindPrimary := func(mods ui.Modifiers, key ui.Key, fn func()) {
		bindOnce(mods, key, fn)
		if mods&ui.Cmd != 0 && ui.Cmd != ui.Ctrl {
			bindOnce((mods&^ui.Cmd)|ui.Ctrl, key, fn)
		}
	}

	// Global shortcuts
	bindPrimary(ui.Cmd, ui.KeyK, a.toggleCommandPalette)
	bindPrimary(ui.Cmd, ui.KeyB, a.toggleSidebar)
	bindPrimary(ui.Cmd, ui.KeyComma, a.toggleSettings)
	bindPrimary(ui.Cmd|ui.Shift, ui.KeyM, a.toggleWorkspaceMode)
	bindPrimary(ui.Cmd|ui.Shift, ui.KeyD, a.toggleActiveDrawer)
	bindPrimary(ui.Cmd, ui.KeyL, func() { a.focusActiveComposer(c) })
	bindPrimary(ui.Cmd, ui.KeySlash, a.toggleShortcutsOverlay)
	bindOnce(0, ui.KeyF1, a.toggleShortcutsOverlay)
	// Global shortcuts are dispatched before the focused terminal encodes keys.
	if a.shortcutsOpen || a.commandOpen || a.settingsOpen || !a.terminalHasFocus(c) {
		bindOnce(0, ui.KeyEscape, a.handleEscape)
	}
	bindPrimary(ui.Cmd, ui.KeyEqual, func() { a.stepUIZoom(+1) })
	bindPrimary(ui.Cmd, ui.KeyMinus, func() { a.stepUIZoom(-1) })
	bindPrimary(ui.Cmd, ui.Key0, a.resetUIZoom)

	// Mode-scoped shortcuts (Bot / ADE)
	bindPrimary(ui.Cmd, ui.KeyN, a.shortcutNewSessionOrTab)
	bindPrimary(ui.Cmd|ui.Shift, ui.KeyN, a.shortcutNewCompanionOrWorkspace)
	bindPrimary(ui.Cmd|ui.Shift, ui.KeyT, a.shortcutNewTerminalTab)
	bindPrimary(ui.Cmd, ui.KeyW, a.shortcutCloseActiveTab)
	bindPrimary(ui.Cmd, ui.KeyBackslash, func() { a.shortcutSplitPane(splitHorizontal) })
	bindPrimary(ui.Cmd|ui.Shift, ui.KeyBackslash, func() { a.shortcutSplitPane(splitVertical) })
	bindPrimary(ui.Cmd|ui.Shift, ui.KeyBracketRight, func() { a.shortcutCyclePane(1) })
	bindPrimary(ui.Cmd|ui.Shift, ui.KeyBracketLeft, func() { a.shortcutCyclePane(-1) })

	// Tab switching (ADE)
	bindOnce(ui.Ctrl, ui.KeyTab, func() { a.shortcutCycleADETab(1) })
	bindOnce(ui.Ctrl|ui.Shift, ui.KeyTab, func() { a.shortcutCycleADETab(-1) })
	for i := 0; i < 9; i++ {
		idx := i
		bindOnce(ui.Alt, ui.Key1+ui.Key(idx), func() { a.shortcutJumpADETab(idx) })
	}
}

func (a *App) terminalHasFocus(c *ui.Context) bool {
	if a.bot.dockTerminalHandle.FocusWithin(c) || a.code.dockTerminalHandle.FocusWithin(c) {
		return true
	}
	for _, tab := range a.code.termTabsByTask[a.code.activeTaskID] {
		if tab.handle.FocusWithin(c) {
			return true
		}
	}
	return false
}

func (a *App) toggleSidebar() {
	a.sidebarCollapsed = !a.sidebarCollapsed
}

func (a *App) toggleSettings() {
	a.commandOpen = false
	a.shortcutsOpen = false
	a.SetSettingsOpen(!a.settingsOpen)
}

func (a *App) toggleWorkspaceMode() {
	a.SetSettingsOpen(false)
	a.commandOpen = false
	a.shortcutsOpen = false
	if a.workspace == cds.WorkspaceCode {
		a.workspace = cds.WorkspaceChat
	} else {
		a.workspace = cds.WorkspaceCode
	}
}

func (a *App) toggleShortcutsOverlay() {
	a.commandOpen = false
	a.shortcutsOpen = !a.shortcutsOpen
}

func (a *App) toggleActiveDrawer() {
	if a.workspace == cds.WorkspaceCode {
		a.ensureCodeInit()
		a.toggleCodeDiff()
		return
	}
	a.ensureBotInit()
	if a.bot.drawerOpen || a.bot.dockTerminal || a.bot.dockFiles {
		a.closeBotDrawer()
		return
	}
	a.toggleSoulMemoryDrawer()
}

func (a *App) focusActiveComposer(c *ui.Context) {
	if a.workspace == cds.WorkspaceCode {
		a.codeComposerHandle.Focus(c)
		return
	}
	a.botComposerHandle.Focus(c)
}

func (a *App) shortcutNewSessionOrTab() {
	if a.workspace == cds.WorkspaceCode {
		a.ensureCodeInit()
		task := a.activeCodeTask()
		if task == nil {
			if a.code.activeProject != "" {
				a.openNewCodeTaskModal(a.code.activeProject)
			}
			return
		}
		a.openLauncherForPane(task, task.activePaneID)
		return
	}
	a.ensureBotInit()
	if a.bot.activeCompanion != "" {
		a.createSideChat(a.bot.activeCompanion, "", "")
		return
	}
	a.openCreateCompanionModal()
}

func (a *App) shortcutNewCompanionOrWorkspace() {
	if a.workspace == cds.WorkspaceCode {
		a.ensureCodeInit()
		if a.code.activeProject != "" {
			a.openNewCodeTaskModal(a.code.activeProject)
		} else {
			a.addCodeProject()
		}
		return
	}
	a.ensureBotInit()
	a.openCreateCompanionModal()
}

func (a *App) shortcutNewTerminalTab() {
	if a.workspace != cds.WorkspaceCode {
		return
	}
	a.ensureCodeInit()
	task := a.activeCodeTask()
	if task == nil && a.code.activeProject != "" {
		task = a.ensureMainWorkspaceForProject(a.code.activeProject)
	}
	if task != nil {
		a.addWorkspaceTerminalTabToPane(task, task.activePaneID)
	}
}

func (a *App) shortcutSplitPane(axis splitAxis) {
	if a.workspace != cds.WorkspaceCode {
		return
	}
	a.ensureCodeInit()
	if task := a.activeCodeTask(); task != nil {
		a.splitPane(task, task.activePaneID, axis, false, "")
	}
}

func (a *App) shortcutCyclePane(delta int) {
	if a.workspace != cds.WorkspaceCode {
		return
	}
	a.ensureCodeInit()
	if task := a.activeCodeTask(); task != nil {
		a.focusAdjacentWorkspacePane(task, delta)
	}
}

func (a *App) shortcutCloseActiveTab() {
	if a.workspace != cds.WorkspaceCode {
		return
	}
	a.ensureCodeInit()
	task := a.activeCodeTask()
	if task == nil {
		return
	}
	a.reconcilePaneTree(task)
	if activePane := findPaneByID(task.paneRoot, task.activePaneID); activePane != nil && activePane.ActiveTabID != "" {
		tabID := activePane.ActiveTabID
		if tt := a.findWorkspaceTermTab(task.ID, tabID); tt != nil {
			a.closeWorkspaceTermTab(task, tt.ID)
			return
		}
		a.closeWorkspaceAgentTab(task, tabID)
		return
	}
	if task.ActiveTermTabID != "" {
		a.closeWorkspaceTermTab(task, task.ActiveTermTabID)
		return
	}
	agentTabs := a.workspaceAgentTabs(task)
	if len(agentTabs) == 0 {
		return
	}
	activeID := ""
	for _, ts := range agentTabs {
		if ts.ID == task.ActiveSessionID || ts.ID == task.TabID {
			activeID = ts.ID
			break
		}
	}
	if activeID == "" {
		activeID = agentTabs[0].ID
	}
	a.closeWorkspaceAgentTab(task, activeID)
}

type adeTabTarget struct {
	id     string
	isTerm bool
	active bool
}

func (a *App) adeTabTargets(task *codeTask) ([]adeTabTarget, int) {
	if task == nil {
		return nil, -1
	}
	a.reconcilePaneTree(task)
	agentTabs := a.workspaceAgentTabs(task)
	termTabs := a.code.termTabsByTask[task.ID]
	byID := make(map[string]adeTabTarget, len(agentTabs)+len(termTabs))
	curActive := totalActiveTab(task)
	for _, ts := range agentTabs {
		byID[ts.ID] = adeTabTarget{id: ts.ID, isTerm: false, active: ts.ID == curActive}
	}
	for _, tt := range termTabs {
		byID[tt.ID] = adeTabTarget{id: tt.ID, isTerm: true, active: tt.ID == curActive}
	}

	targets := make([]adeTabTarget, 0, len(byID))
	for _, leaf := range collectPaneLeaves(task.paneRoot) {
		for _, id := range leaf.TabIDs {
			if t, ok := byID[id]; ok {
				targets = append(targets, t)
				delete(byID, id)
			}
		}
	}
	for _, ts := range agentTabs {
		if t, ok := byID[ts.ID]; ok {
			targets = append(targets, t)
			delete(byID, ts.ID)
		}
	}
	for _, tt := range termTabs {
		if t, ok := byID[tt.ID]; ok {
			targets = append(targets, t)
			delete(byID, tt.ID)
		}
	}
	activeIdx := -1
	for i, t := range targets {
		if t.active {
			activeIdx = i
			break
		}
	}
	return targets, activeIdx
}

func (a *App) selectADETabTarget(task *codeTask, target adeTabTarget) {
	if task == nil || target.id == "" {
		return
	}
	a.code.scrollTabIntoViewID = target.id
	if target.isTerm {
		a.selectWorkspaceTermTab(task, target.id)
		return
	}
	a.selectWorkspaceAgentTab(task, target.id)
}

func (a *App) shortcutCycleADETab(delta int) {
	if a.workspace != cds.WorkspaceCode {
		return
	}
	a.ensureCodeInit()
	task := a.activeCodeTask()
	targets, activeIdx := a.adeTabTargets(task)
	if len(targets) <= 1 {
		return
	}
	next := 0
	if activeIdx >= 0 {
		next = (activeIdx + delta + len(targets)) % len(targets)
	} else if delta < 0 {
		next = len(targets) - 1
	}
	a.selectADETabTarget(task, targets[next])
}

func (a *App) shortcutJumpADETab(idx int) {
	if a.workspace != cds.WorkspaceCode || idx < 0 {
		return
	}
	a.ensureCodeInit()
	task := a.activeCodeTask()
	targets, _ := a.adeTabTargets(task)
	if idx >= len(targets) {
		return
	}
	a.selectADETabTarget(task, targets[idx])
}

func (a *App) renderShortcutsOverlay(c *ui.Context, pal cds.Palette) {
	if !a.shortcutsOpen {
		return
	}
	panel := cds.ModalShellSized(c, pal, &a.shortcutsOpen, "快捷键一览", 640, 560, func() {
		specs := GlobalShortcutCatalog()
		scopes := []ShortcutScope{ShortcutScopeGlobal, ShortcutScopeBot, ShortcutScopeADE}

		ui.Scroll(c).FillWidth().Grow(1).MinHeight(0).Gap(cds.Space3).Children(func() {
			for _, scope := range scopes {
				var group []ShortcutSpec
				for _, sp := range specs {
					if sp.Category == scope {
						group = append(group, sp)
					}
				}
				if len(group) == 0 {
					continue
				}
				c.Key("scope:" + string(scope))
				ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
					ui.Text(c, string(scope)).
						FontSize(cds.TextCaption).
						FontWeight(600).
						TextColor(pal.TextMuted)
					cds.SurfaceCard(c, pal, cds.RadiusPanel).
						FillWidth().
						Padding(cds.Space1, cds.Space3).
						Children(func() {
							for idx, sp := range group {
								c.Key(sp.ID)
								if idx > 0 {
									cds.Divider(c, pal)
								}
								ui.Row(c).
									FillWidth().
									Padding(cds.Space2, 0).
									AlignItems(ui.Center).
									Justify(ui.SpaceBetween).
									Gap(cds.Space3).
									Children(func() {
										ui.Text(c, sp.Title).
											FontSize(cds.TextFootnote).
											FontWeight(500).
											TextColor(pal.TextPrimary).
											SingleLine().
											Grow(1).
											MinWidth(0)
										ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(4).Children(func() {
											renderShortcutKeycaps(c, pal, sp.Keys)
											if sp.AltKeys != "" {
												ui.Text(c, "/").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
												renderShortcutKeycaps(c, pal, sp.AltKeys)
											}
										})
									})
							}
						})
				})
			}
		})
	})

	if panel.OverlayShortcut(ui.Cmd, ui.KeySlash) ||
		(ui.Cmd != ui.Ctrl && panel.OverlayShortcut(ui.Ctrl, ui.KeySlash)) ||
		panel.OverlayShortcut(0, ui.KeyF1) {
		a.shortcutsOpen = false
	}
}

func renderShortcutKeycaps(c *ui.Context, pal cds.Palette, combo string) {
	parts := strings.Split(combo, "+")
	ui.Row(c).AlignItems(ui.Center).Gap(3).Shrink(0).Children(func() {
		for i, part := range parts {
			c.Key(i)
			ui.Box(c).
				Height(22).
				Padding(0, 7).
				Radius(cds.RadiusBtnXS).
				Center().
				Background(pal.Surface2).
				Border(1, pal.BorderStrong).
				Children(func() {
					ui.Text(c, part).
						Font(cds.FontMono).
						FontSize(cds.TextMicro).
						FontWeight(500).
						TextColor(pal.TextPrimary).
						SingleLine()
				})
		}
	})
}
