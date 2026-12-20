package nativeui

import (
	"math"
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/tangma"
)

const (
	cmdWorkspaceChat = "shell:workspace-chat"
	cmdWorkspaceCode = "shell:workspace-code"
	cmdToggleSidebar = "shell:toggle-sidebar"
	cmdOpenSettings  = "shell:open-settings"
	cmdShortcutsHelp = "shell:shortcuts-help"
)

const (
	sidebarMinWidth        float32 = 180
	sidebarMaxWidth        float32 = 420
	topbarNavControlsWidth float32 = 106 // 74(WorkspaceSwitcher) + 4(gap) + 28(search)
)

func clampSidebarWidth(w float32) float32 {
	if w <= 0 {
		return cds.SidebarWidth
	}
	if w < sidebarMinWidth {
		return sidebarMinWidth
	}
	if w > sidebarMaxWidth {
		return sidebarMaxWidth
	}
	return w
}

func parseSidebarWidth(raw any) float32 {
	var v float32
	switch n := raw.(type) {
	case float64:
		v = float32(n)
	case float32:
		v = n
	case int:
		v = float32(n)
	case int64:
		v = float32(n)
	default:
		return 0
	}
	if v <= 0 {
		return 0
	}
	return clampSidebarWidth(v)
}

func (a *App) effectiveSidebarWidth() float32 {
	if a.sidebarCollapsed {
		return cds.SidebarRailWidth
	}
	return clampSidebarWidth(a.sidebarWidth)
}

// View renders the three-pane Tangbao native shell (left sidebar, top bar,
// main content column) together with the centered floating settings modal,
// command palette, and floating notifications.
func (a *App) View(c *ui.Context) {
	a.settingsDrain()
	a.drainBotUI()
	a.maybeStartSilentUpdateCheck(c)

	pal, uiTheme, motion, dark := a.resolvePaletteAndTheme(c)
	if a.lastDarkValid && a.lastDark != dark && cds.ThemeMode(a.themeMode) == cds.ThemeAuto {
		a.mu.RLock()
		obs := a.themeObserver
		a.mu.RUnlock()
		if obs != nil {
			obs("system")
		}
	}
	a.lastDark = dark
	a.lastDarkValid = true
	cds.ApplyMotion(c, motion)
	cds.EnsureOverlayHost(c)
	c.SetTheme(uiTheme)
	a.syncAllTerminalThemes(pal)

	a.registerGlobalShortcuts(c)

	renderMainColumn := func(wrapTools bool, status func()) {
		ui.Column(c).
			Grow(1).
			MinWidth(0).
			FillHeight().
			Background(pal.CanvasBg).
			Children(func() {
				if wrapTools {
					ui.Row(c).
						FillWidth().
						Shrink(0).
						Wrap().
						Padding(0, cds.Space3, cds.Space1, cds.Space2).
						Gap(cds.Space1).
						AlignItems(ui.Center).
						Children(status)
				}

				c.Key(a.workspace)
				mainView := ui.Column(c).
					FillWidth().
					Grow(1).
					MinHeight(0).
					MinWidth(0).
					Padding(0, cds.ShellInset, cds.ShellInset, 0).
					Background(pal.CanvasBg)
				cds.ApplyEnter(c, mainView, cds.MotionView)
				mainView.Children(func() {
					if a.workspace == cds.WorkspaceCode {
						a.codeMain(c)
					} else {
						a.botMain(c)
					}
				})
			})
	}

	a.sidebarWidth = clampSidebarWidth(a.sidebarWidth)
	shellBody := ui.Box(c).Fill().Background(pal.CanvasBg)
	lastCollapsed := ui.Local(shellBody, "lastSidebarCollapsed", func() bool { return a.sidebarCollapsed })
	sidebarAnimating := ui.Local(shellBody, "sidebarAnimating", func() bool { return false })
	if *lastCollapsed != a.sidebarCollapsed {
		*lastCollapsed = a.sidebarCollapsed
		*sidebarAnimating = !c.Preferences().ReduceMotion
	}
	targetSidebarW := a.effectiveSidebarWidth()
	animSidebarW := cds.SmoothWidth(c, shellBody, "sidebar-width", targetSidebarW)
	if *sidebarAnimating && math.Abs(float64(animSidebarW-targetSidebarW)) <= 0.5 {
		*sidebarAnimating = false
		animSidebarW = targetSidebarW
	}
	displayW := targetSidebarW
	if *sidebarAnimating {
		displayW = animSidebarW
	}

	collapseLabel := "折叠侧栏"
	if a.sidebarCollapsed {
		collapseLabel = "展开侧栏"
	}

	shellBody.Children(func() {
		winW, _ := c.Size()
		leftChromeW := max(displayW, cds.SidebarRailWidth+topbarNavControlsWidth+cds.Space2)
		available := winW - leftChromeW
		wrapTools := available < 620
		status := func() {
			if a.workspace == cds.WorkspaceCode {
				a.codeTopbarStatus(c)
			} else {
				a.botTopbarStatus(c)
			}
		}

		ui.Column(c).
			Fill().
			Background(pal.CanvasBg).
			Children(func() {
				cds.TopBarFullWidth(c, pal,
					func() {
						ui.Box(c).
							Width(cds.SidebarRailWidth).
							Height(cds.HeaderHeight).
							Shrink(0).
							Center().
							Children(func() {
								if cds.IconButton(c, pal, "sidebar", collapseLabel, false).Clicked() {
									a.sidebarCollapsed = !a.sidebarCollapsed
								}
							})
						navSpacerW := max(float32(0), displayW-cds.SidebarRailWidth-topbarNavControlsWidth-cds.Space2)
						ui.Box(c).Width(navSpacerW).Shrink(0)
						ui.Row(c).
							Shrink(0).
							AlignItems(ui.Center).
							Gap(cds.Space1).
							Label("顶栏导航控制").
							Children(func() {
								if cds.WorkspaceSwitcher(c, pal, &a.workspace, nil).Changed() {
									a.SetSettingsOpen(false)
								}
								if cds.IconButton(c, pal, "search", "搜索与命令 Ctrl+K", a.commandOpen).Clicked() {
									a.openCommandPalette()
								}
							})
						ui.Box(c).Width(cds.Space2).Shrink(0)
						ui.Text(c, a.activeTopbarTitle()).MinWidth(0).
							FontSize(cds.TextBody).
							FontWeight(cds.WeightSemibold).
							TextColor(pal.TextPrimary).
							SingleLine()
					},
					func() {
						if !wrapTools {
							status()
						}
						if a.win != nil {
							cds.WindowControls(c, pal, a.win.IsMaximized(), a.win.Minimize, func() {
								if a.win.IsMaximized() {
									a.win.Unmaximize()
								} else {
									a.win.Maximize()
								}
							}, a.win.Close)
						}
					},
				)

				ui.Row(c).
					FillWidth().
					Grow(1).
					MinHeight(0).
					AlignItems(ui.Stretch).
					Background(pal.CanvasBg).
					Children(func() {
						a.renderSidebar(c, pal, displayW)
						renderMainColumn(wrapTools, status)
					})
			})
		if !a.sidebarCollapsed && !*sidebarAnimating {
			maxDragW := sidebarMaxWidth
			if winW > 0 {
				maxDragW = min(sidebarMaxWidth, max(sidebarMinWidth, winW-cds.Space6))
			}
			handle := ui.Box(c).
				Absolute().
				Top(cds.HeaderHeight).
				Bottom(0).
				Left(displayW - 3).
				Width(7).
				Center().
				Cursor(ui.CursorResizeEW).
				Label("调整侧栏宽度")
			wasHeld := ui.Local(handle, "sidebarWasHeld", func() bool { return false })
			dragDirty := ui.Local(handle, "sidebarDragDirty", func() bool { return false })
			dx, _, held := handle.Dragged()
			if held || handle.Hovered() {
				handle.Children(func() {
					cds.SplitHandlePill(c, pal, false)
				})
			}
			if held && dx != 0 {
				next := clampSidebarWidth(a.sidebarWidth + dx)
				if next > maxDragW {
					next = maxDragW
				}
				if next != a.sidebarWidth {
					a.sidebarWidth = next
					*dragDirty = true
				}
			}
			if held {
				*wasHeld = true
			} else if *wasHeld {
				*wasHeld = false
				if *dragDirty {
					*dragDirty = false
					a.saveSettingDebounced("native.ui.sidebarWidth", float64(a.sidebarWidth))
				}
			}
		}
	})

	if a.settingsOpen {
		open := true
		settingsPanel := cds.SettingsModal(c, pal, &open, func() {
			a.settingsModal(c)
		})
		if settingsPanel.OverlayShortcut(ui.Cmd, ui.KeyComma) || (ui.Cmd != ui.Ctrl && settingsPanel.OverlayShortcut(ui.Ctrl, ui.KeyComma)) {
			open = false
		}
		if !open {
			a.SetSettingsOpen(false)
		}
	}
	if a.settingsOpen && a.settings.oauthManager != "" && !a.settings.editing {
		a.renderOAuthManager(c, pal)
	}
	if a.settingsOpen && a.settings.editing {
		a.renderProviderModal(c, pal)
	}
	if a.settingsOpen && a.settings.acpCustomEditing {
		a.renderEngineModal(c, pal)
	}
	if a.settingsOpen {
		a.settingsConfirmModal(c, pal)
	}
	if a.commandOpen {
		a.renderCommandPalette(c, pal)
	}
	if a.shortcutsOpen {
		a.renderShortcutsOverlay(c, pal)
	}
	if a.code.displayModal.open {
		a.renderProjectDisplayModal(c, pal)
	}
	a.renderNotifications(c, pal)
}

func (a *App) renderSidebar(c *ui.Context, pal cds.Palette, width float32) {
	cds.SidebarShellWidth(c, pal, a.sidebarCollapsed, width,
		nil,
		func() {
			if a.sidebarCollapsed {
				if a.workspace == cds.WorkspaceCode {
					a.codeSidebarCollapsedRail(c, pal)
				} else {
					a.botSidebarCollapsedRail(c, pal)
				}
				return
			}
			if a.workspace == cds.WorkspaceCode {
				a.codeSidebar(c)
			} else {
				a.botSidebar(c)
			}
		},
		func() {
			a.renderMainBotFooter(c, pal)
		},
	)
}

func isWorkingCompanionState(state CompanionState) bool {
	switch normalizeCompanionState(state) {
	case CompanionStateThinking, CompanionStateWorking, CompanionStateSearching, CompanionStateConfused, CompanionStateFailed:
		return true
	default:
		return false
	}
}

func isActiveWorkingCompanionState(state CompanionState) bool {
	switch normalizeCompanionState(state) {
	case CompanionStateThinking, CompanionStateWorking, CompanionStateSearching, CompanionStateConfused:
		return true
	default:
		return false
	}
}

func (a *App) mainBotEntry() (botCompanionEntry, CompanionState) {
	if !a.bot.initialized && (a.deps.Tangma != nil || a.deps.CompanionDir != nil || a.deps.Dir != "") {
		a.ensureBotInit()
	}

	var entry botCompanionEntry
	var state CompanionState
	found := false

	// 1. Prefer the currently active companion if it is working/failing.
	if a.bot.activeCompanion != "" {
		for _, bz := range a.bot.companions {
			if bz.Spec.Slug == a.bot.activeCompanion {
				st := a.deriveCompanionMascotState(bz.Spec.Slug)
				if isWorkingCompanionState(st) {
					entry, state, found = bz, st, true
				}
				break
			}
		}
	}

	// 2. Otherwise pick any companion currently actively working (thinking/working/searching/confused).
	if !found {
		for _, bz := range a.bot.companions {
			st := a.deriveCompanionMascotState(bz.Spec.Slug)
			if isActiveWorkingCompanionState(st) {
				entry, state, found = bz, st, true
				break
			}
		}
	}

	// 3. Otherwise pick any companion in failed state.
	if !found {
		for _, bz := range a.bot.companions {
			st := a.deriveCompanionMascotState(bz.Spec.Slug)
			if normalizeCompanionState(st) == CompanionStateFailed {
				entry, state, found = bz, st, true
				break
			}
		}
	}

	// 4. Fall back to currently active/selected companion.
	if !found && a.bot.activeCompanion != "" {
		for _, bz := range a.bot.companions {
			if bz.Spec.Slug == a.bot.activeCompanion {
				entry, state, found = bz, a.deriveCompanionMascotState(bz.Spec.Slug), true
				break
			}
		}
	}

	// 5. Fall back to primary builtin companion, then first companion, then default.
	if !found {
		for _, bz := range a.bot.companions {
			if tangma.IsBuiltinCompanion(bz.Spec.Slug) {
				entry, state, found = bz, a.deriveCompanionMascotState(bz.Spec.Slug), true
				break
			}
		}
	}
	if !found && len(a.bot.companions) > 0 {
		entry = a.bot.companions[0]
		state = a.deriveCompanionMascotState(entry.Spec.Slug)
		found = true
	}
	if !found {
		entry = botCompanionEntry{
			Spec: tangma.CompanionSpec{
				Slug: tangma.DefaultCompanionSlug,
				Name: "糖包",
			},
			DisplayName: "糖包",
		}
		state = a.deriveCompanionMascotState(entry.Spec.Slug)
	}

	if a.bot.identityEditOpen && a.bot.activeCompanion == entry.Spec.Slug {
		entry.Spec.Avatar = a.bot.personaAvatar
		if trimmed := strings.TrimSpace(a.bot.personaName); trimmed != "" {
			entry.DisplayName = trimmed
		}
	}
	if strings.TrimSpace(entry.DisplayName) == "" {
		entry.DisplayName = "糖包"
	}
	return entry, state
}

// renderMainBotFooter renders the left sidebar footer (Settings button and optional update pill to its left).
func (a *App) renderMainBotFooter(c *ui.Context, pal cds.Palette) ui.Element {
	updateReady := a.settings.appUpdateReady
	updateAvail := !updateReady && a.settings.appUpdate != nil && a.settings.appUpdate.Available && strings.TrimSpace(a.settings.appUpdate.Version) != ""
	hasUpdate := updateReady || updateAvail

	if a.sidebarCollapsed {
		return ui.Column(c).
			FillWidth().
			Padding(cds.Space2, 0).
			AlignItems(ui.Center).
			Children(func() {
				tip := "设置"
				if updateReady {
					tip = "设置 · 更新已就绪，点击重启"
				} else if updateAvail {
					tip = "设置 · 发现新版本 " + appUpdateVersionLabel(a.settings.appUpdate.Version)
				}
				if hasUpdate {
					ui.Box(c).Size(cds.ButtonHeightMD, cds.ButtonHeightMD).Center().Children(func() {
						if cds.RailButton(c, pal, "settings", tip, false).Clicked() {
							a.openSettingsAbout()
						}
						ui.Box(c).
							Absolute().
							Top(3).
							Right(3).
							Size(7, 7).
							Radius(4).
							Background(pal.Brand).
							Border(1, pal.CanvasBg).
							PassThrough()
					})
					return
				}
				if cds.RailButton(c, pal, "settings", tip, false).Clicked() {
					a.openSettings()
				}
			})
	}
	return ui.Row(c).
		FillWidth().
		Padding(8, 10).
		AlignItems(ui.Center).
		Justify(ui.End).
		Gap(cds.Space2).
		Children(func() {
			if hasUpdate {
				pillLabel := "重启更新"
				pillTip := "更新已就绪，点击立即重启"
				pillIcon := "rotate-ccw"
				if updateAvail {
					ver := appUpdateVersionLabel(a.settings.appUpdate.Version)
					pillLabel = "新版本 " + ver
					pillTip = "发现新版本 " + ver + "，点击前往更新"
					pillIcon = "send"
				}
				pill := ui.ButtonBase(c).
					Height(26).
					Padding(0, 10).
					Radius(cds.RadiusPill).
					AlignItems(ui.Center).
					Gap(5).
					MinWidth(0).
					Shrink(1).
					Label(pillLabel).
					Tooltip(pillTip)
				bg := pal.BrandSubtle
				if pill.Pressed() {
					bg = pal.Brand.Alpha(0.22)
				} else if pill.Hovered() {
					bg = pal.Brand.Alpha(0.16)
				}
				cds.InteractiveCursor(pill)
				pill.Background(bg).Border(1, pal.Brand.Alpha(0.28)).Transition(cds.ColorTransition(c)).Children(func() {
					cds.IconView(c, pillIcon, cds.IconSizeXS, pal.Brand)
					ui.Text(c, pillLabel).
						FontSize(cds.TextMicro).
						FontWeight(600).
						TextColor(pal.Brand).
						SingleLine()
				})
				if pill.Clicked() {
					if updateReady && a.deps.RelaunchApp != nil {
						a.relaunchForUpdate()
					} else {
						a.openSettingsAbout()
					}
				}
			}
			if cds.IconButton(c, pal, "settings", "设置", false).Shrink(0).Clicked() {
				a.openSettings()
			}
		})
}

func (a *App) renderCommandPalette(c *ui.Context, pal cds.Palette) {
	items := a.paletteItems()
	panel := cds.CommandPalette(c, pal, &a.commandOpen, &a.commandQuery, items, a.runCommand)
	if panel.OverlayShortcut(ui.Cmd, ui.KeyK) || (ui.Cmd != ui.Ctrl && panel.OverlayShortcut(ui.Ctrl, ui.KeyK)) {
		a.commandOpen = false
	}
}

func isErrorToastMessage(msg string) bool {
	return strings.Contains(msg, "失败") ||
		strings.Contains(msg, "错误") ||
		strings.Contains(msg, "异常") ||
		strings.Contains(msg, "无法") ||
		strings.Contains(msg, "不可用") ||
		strings.Contains(msg, "未找到") ||
		strings.Contains(msg, "无效")
}

func (a *App) renderNotifications(c *ui.Context, pal cds.Palette) {
	for _, msg := range a.takePendingToasts() {
		c.AddToast(ui.Toast{
			ID:      msg,
			Title:   msg,
			Timeout: notifyDuration,
		})
	}
	ui.ToastViewportBase(c, func(viewport ui.Element, toasts []ui.Toast) {
		viewport.Padding(cds.Space4).AlignItems(ui.Center).Gap(cds.Space2)
		for _, t := range toasts {
			winW, _ := c.Size()
			toastMaxW := float32(460)
			if winW > 0 {
				toastMaxW = min(toastMaxW, max(float32(240), winW-cds.Space6))
			}
			isErr := isErrorToastMessage(t.Title)
			borderCol := pal.BorderStrong
			if isErr {
				borderCol = pal.Danger.Alpha(0.45)
			}
			tp := ui.ToastBase(c, t)
			tp.Root.
				Row().
				MaxWidth(toastMaxW).
				AlignItems(ui.Center).
				Gap(cds.Space2).
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusPanel).
				Background(pal.Surface2).
				Border(1, borderCol).
				Shadow(0, 8, 24, 0, pal.ShadowLG).
				Transition(cds.EnterToast(c))
			tp.Root.Children(func() {
				if isErr {
					cds.IconView(c, "warning", cds.IconSizeSM, pal.Danger)
				} else {
					ui.Box(c).Size(7, 7).Radius(4).Background(pal.Brand).Shrink(0)
				}
				ui.Text(c, t.Title).
					FontSize(cds.TextCaption).
					FontWeight(500).
					TextColor(pal.TextPrimary).
					MinWidth(0).
					Shrink(1).
					SingleLine()
				closeBtn := tp.CloseButton().
					Size(cds.ButtonHeightXS, cds.ButtonHeightXS).
					Radius(cds.RadiusBtnXS).
					Center().
					Label("关闭提示")
				if closeBtn.Hovered() {
					closeBtn.Background(pal.SurfaceHover)
				}
				closeBtn.Children(func() {
					cds.IconView(c, "close", cds.IconSizeXS, pal.TextSecondary)
				})
			})
		}
	})
}

func (a *App) activeTopbarTitle() string {
	if a.workspace == cds.WorkspaceCode {
		if title := a.codeTopbarTitle(); title != "" {
			return title
		}
		return "工作区"
	}
	if title := a.botTopbarTitle(); title != "" {
		return title
	}
	return "新对话"
}

func (a *App) openSettings() {
	a.commandOpen = false
	a.shortcutsOpen = false
	a.bot.ade.panelOpen = false
	a.SetSettingsOpen(true)
}

func (a *App) openSettingsAbout() {
	a.settings.category = settingsCatAbout
	a.openSettings()
}

func (a *App) openCommandPalette() {
	a.shortcutsOpen = false
	a.bot.ade.panelOpen = false
	a.commandQuery = ""
	a.commandOpen = true
}

func (a *App) toggleCommandPalette() {
	a.shortcutsOpen = false
	if a.commandOpen {
		a.commandOpen = false
		return
	}
	a.openCommandPalette()
}

func (a *App) handleEscape() {
	if a.shortcutsOpen {
		a.shortcutsOpen = false
		return
	}
	if a.commandOpen {
		a.commandOpen = false
		return
	}
	if a.settingsOpen {
		a.SetSettingsOpen(false)
		return
	}
	if a.workspace == cds.WorkspaceChat {
		if a.bot.ade.panelOpen {
			a.bot.ade.panelOpen = false
			return
		}
		if a.bot.drawerOpen || a.bot.drawer != botDrawerNone || a.bot.dockTerminal || a.bot.dockFiles {
			a.closeBotDrawer()
		}
		return
	}
	if a.workspace == cds.WorkspaceCode {
		if a.code.renamingTabID != "" {
			a.cancelRenameWorkspaceTab()
			return
		}
		if a.code.showDiff || a.code.files.selectedPath != "" {
			a.code.showDiff = false
			a.code.files.closePreview()
			return
		}
		if a.code.dockTerminal {
			a.toggleCodeTerminal()
			return
		}
		if a.code.dockFiles {
			a.toggleCodeFiles()
		}
	}
}

func (a *App) paletteItems() []cds.CommandItem {
	sidebarTitle := "折叠侧栏"
	if a.sidebarCollapsed {
		sidebarTitle = "展开侧栏"
	}
	items := []cds.CommandItem{
		{
			ID:       cmdWorkspaceChat,
			Title:    "切换到糖包",
			Subtitle: "打开对话与伙伴工作区",
			Category: "工作区",
			Shortcut: formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyM),
			Icon:     "chat",
		},
		{
			ID:       cmdWorkspaceCode,
			Title:    "切换到糖码",
			Subtitle: "打开项目与代码工作区",
			Category: "工作区",
			Shortcut: formatShortcutCombo(ui.Cmd|ui.Shift, ui.KeyM),
			Icon:     "code",
		},
		{
			ID:       cmdToggleSidebar,
			Title:    sidebarTitle,
			Subtitle: "切换左侧导航栏宽度",
			Category: "界面",
			Shortcut: formatShortcutCombo(ui.Cmd, ui.KeyB),
			Icon:     "sidebar",
		},
		{
			ID:       cmdOpenSettings,
			Title:    "打开设置",
			Subtitle: "外观、模型与偏好设置",
			Category: "系统",
			Shortcut: formatShortcutCombo(ui.Cmd, ui.KeyComma),
			Icon:     "settings",
		},
		{
			ID:       cmdShortcutsHelp,
			Title:    "查看快捷键一览",
			Subtitle: "查看全局、Bot 与 ADE 快捷键参考",
			Category: "系统",
			Shortcut: formatShortcutCombo(ui.Cmd, ui.KeySlash),
			Icon:     "sliders",
		},
	}

	var extra []cds.CommandItem
	if a.workspace == cds.WorkspaceCode {
		extra = a.codePaletteItems()
	} else {
		extra = a.botPaletteItems()
	}
	if len(extra) > 0 {
		items = append(items, extra...)
	}
	return items
}

func (a *App) runCommand(id string) {
	a.commandQuery = ""
	switch id {
	case cmdWorkspaceChat:
		a.workspace = cds.WorkspaceChat
		a.SetSettingsOpen(false)
		return
	case cmdWorkspaceCode:
		a.workspace = cds.WorkspaceCode
		a.SetSettingsOpen(false)
		return
	case cmdToggleSidebar:
		a.sidebarCollapsed = !a.sidebarCollapsed
		return
	case cmdOpenSettings:
		a.openSettings()
		return
	case cmdShortcutsHelp:
		a.shortcutsOpen = true
		return
	}

	a.mu.RLock()
	if a.closed || len(a.commandHandlers) == 0 {
		a.mu.RUnlock()
		return
	}
	handlers := make([]func(id string) bool, len(a.commandHandlers))
	copy(handlers, a.commandHandlers)
	a.mu.RUnlock()

	for _, h := range handlers {
		if h(id) {
			return
		}
	}
}
