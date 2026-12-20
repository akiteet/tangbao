package nativeui

import (
	"github.com/egoist/mygo/ui"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
)

// ---------- Main Workspace ----------

func (a *App) codeAvailableWorkWidth(c *ui.Context) float32 {
	winW, _ := c.Size()
	if winW <= 0 {
		return 0
	}
	sideW := a.effectiveSidebarWidth()
	avail := winW - sideW - 1
	if avail <= 0 {
		return 0
	}
	return avail
}

func (a *App) codeMainMinWidth(c *ui.Context) float32 {
	avail := a.codeAvailableWorkWidth(c)
	if avail <= 0 {
		return 0
	}
	if !a.code.dockTerminal && !a.code.dockFiles {
		return 0
	}
	minMain := codeMinMainWidthDIP
	if avail*0.55 < minMain {
		minMain = avail * 0.55
	}
	return minMain
}

func (a *App) clampCodeSplitPercent(c *ui.Context, pct float32) float32 {
	if pct <= 0 || pct >= 100 {
		pct = codeDefaultSplitPct
	}
	avail := a.codeAvailableWorkWidth(c)
	if avail <= 0 {
		return pct
	}
	minMain := codeMinMainWidthDIP
	minDock := codeMinDockWidthDIP
	if minMain+minDock > avail {
		minMain = avail * 0.55
		minDock = avail - minMain
	}
	minPct := (minMain / avail) * 100
	maxPct := ((avail - minDock) / avail) * 100
	if maxPct < minPct {
		return minPct
	}
	if pct < minPct {
		return minPct
	}
	if pct > maxPct {
		return maxPct
	}
	return pct
}

func (a *App) codeMain(c *ui.Context) {
	a.ensureCodeInit()
	a.syncCodeCapabilities()
	pal, _, _ := a.resolvePalette(c)

	ui.Column(c).
		Fill().
		MinWidth(0).
		MinHeight(0).
		Children(func() {
			ui.Box(c).
				FillWidth().
				Grow(1).
				MinHeight(0).
				MinWidth(0).
				Children(func() {
					if a.code.dockTerminal || a.code.dockFiles {
						a.code.splitPercent = a.clampCodeSplitPercent(c, a.code.splitPercent)
						cds.FloatingSplitWithCommit(c, pal, &a.code.splitPercent, false,
							func() {
								a.codeMainPane(c, pal)
							},
							func() {
								a.codeDockPane(c, pal)
							},
							func(pct float32) {
								clamped := a.clampCodeSplitPercent(c, pct)
								a.code.splitPercent = clamped
								a.saveSettingDebounced("native.ui.codeRightPercent", float64(100-clamped))
							},
						)
						a.code.splitPercent = a.clampCodeSplitPercent(c, a.code.splitPercent)
					} else {
						a.codeMainPane(c, pal)
					}
				})

		})
	a.renderCodeTaskModal(c, pal)
	a.renderTabLauncherModal(c, pal)
}

func (a *App) codeMainPane(c *ui.Context, pal cds.Palette) {
	task := a.activeCodeTask()
	ui.Column(c).Fill().MinWidth(0).MinHeight(0).Children(func() {
		if task == nil {
			cds.FloatingSheet(c, pal).Children(func() {
				if a.code.hasMainOverlay(&a.code.files) {
					a.codeDiffPane(c, pal)
					return
				}
				a.codeConversationPane(c, pal)
			})
			return
		}
		a.reconcilePaneTree(task)
		if a.code.hasMainOverlay(&a.code.files) {
			cds.FloatingSheet(c, pal).Children(func() {
				if activePane := findPaneByID(task.paneRoot, task.activePaneID); activePane != nil {
					a.renderWorkspacePaneTabBar(c, pal, task, activePane, paneLeafCount(task.paneRoot) > 1, true)
				}
				ui.Box(c).FillWidth().Grow(1).MinWidth(0).MinHeight(0).Children(func() {
					a.codeDiffPane(c, pal)
				})
			})
			return
		}
		a.code.isDraggingTab = a.renderWorkspacePaneTree(c, pal, task, task.paneRoot, paneLeafCount(task.paneRoot) > 1)
	})
	// Finish rendering both panes before transferring or closing their tabs. A
	// terminal's handle must belong to exactly one rendered view in each build pass.
	if task != nil && task.mergePaneID != "" {
		id := task.mergePaneID
		task.mergePaneID = ""
		a.mergePaneIntoSibling(task, id)
	}
	if task != nil && task.closePaneID != "" {
		id := task.closePaneID
		task.closePaneID = ""
		a.closePane(task, id)
	}
}

func (a *App) codeComposerControls(c *ui.Context, pal cds.Palette) {
	task := a.activeCodeTask()
	if task == nil || task.ActiveTermTabID != "" {
		return
	}
	sess := a.code.sessions[task.TabID]
	a.codeComposerControlsForSession(c, pal, task, sess)
}

func (a *App) codeComposerControlsForSession(c *ui.Context, pal cds.Palette, task *codeTask, sess *codeSession) {
	eng, ok := a.codeSessionEngine(task, sess)
	if !ok || !eng.SupportsChatUI() {
		return
	}
	openPtr := &a.code.modelMenuOpen
	if sess != nil {
		openPtr = &sess.modelMenuOpen
	}
	busy := sess != nil && (sess.running || sess.applyingChoices)
	btn := cds.WorkspaceModelButton(c, pal, a.codeModelSelectorLabelForSession(task, sess), busy, codeActiveModelBrandHints(sess)...)
	if btn.Clicked() {
		next := !*openPtr
		for _, other := range a.code.sessions {
			if other != nil && other != sess {
				other.modelMenuOpen = false
			}
		}
		*openPtr = next
		a.code.modelMenuOpen = next
	}
	if *openPtr {
		a.renderCodeModelSelectorPopover(c, pal, btn, task, sess, eng.ID, true, busy)
		a.code.modelMenuOpen = *openPtr
	}
}

func (a *App) codeStatusChipButton(c *ui.Context, pal cds.Palette, label, text, icon string, width float32, disabled bool, tip string) ui.Element {
	return a.codeStatusChipButtonWithBrand(c, pal, label, text, icon, width, disabled, tip)
}

func (a *App) codeStatusChipButtonWithBrand(c *ui.Context, pal cds.Palette, label, text, icon string, width float32, disabled bool, tip string, brandHints ...string) ui.Element {
	btn := ui.ButtonBase(c).
		Width(width).
		Height(cds.ButtonHeightXS).
		Shrink(0).
		Padding(0, 8).
		Radius(cds.RadiusBtn).
		Justify(ui.SpaceBetween).
		AlignItems(ui.Center).
		Gap(6).
		Clip().
		Label(label).
		Tooltip(tip).
		Disabled(disabled)

	bg := pal.Surface2
	border := pal.Border
	fg := pal.TextPrimary
	iconFg := pal.TextMuted
	switch {
	case disabled:
		bg = pal.Surface1
		fg = pal.TextMuted
	case btn.Pressed():
		bg = pal.SurfacePressed
		border = pal.BorderStrong
	case btn.Hovered():
		bg = pal.SurfaceHover
		border = pal.BorderStrong
	}
	btn.Background(bg).Border(1, border)
	btn.Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(6).Grow(1).MinWidth(0).Clip().Children(func() {
			if len(brandHints) > 0 && cds.HasBrandIcon(brandHints...) {
				cds.BrandIconWithFallback(c, pal, cds.IconSizeXS, icon, iconFg, fg, brandHints...)
			} else if icon != "" {
				cds.IconView(c, icon, cds.IconSizeXS, iconFg)
			}
			ui.Text(c, text).
				FontSize(cds.TextCaption).
				FontWeight(500).
				TextColor(fg).
				SingleLine().
				MinWidth(0).
				Grow(1)
		})
		cds.IconView(c, "chevron-down", cds.IconSizeXS, pal.TextMuted)
	})
	return btn
}

func (a *App) codeWorkspaceStatusKind(sess *codeSession, engineID string) cds.StatusKind {
	if a.code.files.treeLoading || a.code.enginesLoading || a.code.installingID != "" {
		return cds.StatusRunning
	}
	if a.code.files.treeErr != "" {
		return cds.StatusError
	}
	if task := a.activeCodeTask(); task != nil {
		return a.resolveCodeTaskStatus(*task, sess).Dot
	}
	if engineID != "" {
		if eng, ok := a.codeEngineByID(engineID); ok && !eng.Available {
			return cds.StatusError
		}
	}
	return cds.StatusReady
}

func (a *App) codeTurnStatusText(sess *codeSession) string {
	if a.code.activeProject == "" && a.activeCodeTask() == nil {
		return "未打开项目"
	}
	if task := a.activeCodeTask(); task != nil {
		return a.resolveCodeTaskStatus(*task, sess).Label
	}
	if sess == nil {
		return "已就绪"
	}
	return a.resolveCodeTaskStatus(codeTask{}, sess).Label
}

func (a *App) codeEngineSelectorLabel(engineID string) string {
	if engineID == "" {
		return "选择引擎"
	}
	if eng, ok := a.codeEngineByID(engineID); ok && strings.TrimSpace(eng.Label) != "" {
		return eng.Label
	}
	return engineID
}

func (a *App) codeSessionEngine(task *codeTask, sess *codeSession) (acphost.EngineInfo, bool) {
	if sess != nil && strings.TrimSpace(sess.engineID) != "" {
		if eng, ok := a.codeEngineByID(sess.engineID); ok {
			return eng, true
		}
	}
	return a.codeActiveEngine(task)
}

func codeActiveModelBrandHints(sess *codeSession) []string {
	models, currentID := codeAvailableACPModels(sess)
	currentID = strings.TrimSpace(currentID)
	if currentID == "" {
		return nil
	}
	rawName := ""
	for _, m := range models {
		if m.ModelID == currentID {
			rawName = strings.TrimSpace(m.Name)
			break
		}
	}
	provider, displayName := splitModelProvider(currentID, rawName)
	return modelBrandHints(currentID, displayName, provider)
}

func (a *App) codeModelSelectorLabel(task *codeTask, sess *codeSession) string {
	return a.codeModelSelectorLabelForSession(task, sess)
}

func (a *App) codeModelSelectorLabelForSession(task *codeTask, sess *codeSession) string {
	if eng, ok := a.codeSessionEngine(task, sess); ok && eng.Kind == "acp" {
		if active := a.codeActiveModelLabel(task, sess); active != "" {
			return active
		}
		if models, _ := codeAvailableACPModels(sess); len(models) > 0 {
			return "选择模型"
		}
		return "引擎模型"
	}
	return "选择模型"
}

func (a *App) renderACPPowerButton(c *ui.Context, pal cds.Palette, task *codeTask, sess *codeSession, eng acphost.EngineInfo) {
	if eng.Kind != "acp" || !eng.SupportsChatUI() {
		return
	}
	tabID := ""
	if sess != nil {
		tabID = sess.tabID
	} else if task != nil {
		tabID = task.TabID
	}
	hasSession := a.deps.ACP != nil && tabID != "" && a.deps.ACP.HasSession(tabID)
	starting := sess != nil && sess.starting
	tip := "启动引擎会话并加载模型"
	if hasSession {
		tip = "停止引擎会话"
	} else if starting {
		tip = "正在启动引擎会话…"
	}
	btn := cds.IconButton(c, pal, "power", tip, hasSession).Disabled(a.deps.ACP == nil || starting)
	if !btn.Clicked() {
		return
	}
	if hasSession {
		a.closeCodeSession(tabID)
		if sess != nil {
			sess.acpModels = nil
			sess.acpModes = nil
			sess.configOptions = nil
		}
		return
	}
	if task == nil {
		if a.code.activeProject == "" {
			a.Notify("请先添加并选择项目目录")
			return
		}
		a.createCodeTask(a.code.activeProject)
		task = a.activeCodeTask()
	}
	if task != nil {
		if tabID != "" {
			task.TabID = tabID
		}
		a.startCodeACPSession(task, eng)
	}
}
