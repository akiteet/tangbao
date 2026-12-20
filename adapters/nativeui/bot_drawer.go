package nativeui

import (
	"github.com/egoist/mygo/ui"
	"sync"
	"tangbao/adapters/nativeui/cds"
)

func (a *App) isBotInspectorDrawerOpen() bool {
	return a.bot.drawerOpen && (a.bot.drawer == botDrawerSessions || a.bot.drawer == botDrawerSoulMemory || a.bot.drawer == botDrawerPlugins || a.bot.drawer == botDrawerPermissions)
}

func (a *App) toggleSoulMemoryDrawer() {
	if a.isBotInspectorDrawerOpen() {
		a.closeBotDrawer()
		return
	}
	a.bot.identityEditOpen = false
	target := a.bot.lastInspectorTab
	switch target {
	case botDrawerSoulMemory, botDrawerPlugins, botDrawerPermissions, botDrawerSessions:
	default:
		target = botDrawerSoulMemory
	}
	a.openBotDrawer(target)
}

func (a *App) toggleBotDrawer(kind botDrawerKind) {
	if a.bot.drawer == kind && a.bot.drawerOpen {
		a.closeBotDrawer()
		return
	}
	a.openBotDrawer(kind)
}

func (a *App) openBotDrawer(kind botDrawerKind) {
	if a.bot.activeCompanion == "" || a.bot.deletingCompanions[a.bot.activeCompanion] {
		return
	}
	if a.bot.dockTerminal {
		a.stopBotTerminal()
	}
	a.bot.dockTerminal = false
	a.bot.dockFiles = false
	a.bot.drawer, a.bot.drawerOpen = kind, true
	switch kind {
	case botDrawerSessions, botDrawerSoulMemory, botDrawerPlugins, botDrawerPermissions:
		a.bot.lastInspectorTab = kind
	}
	switch kind {
	case botDrawerSessions:
		a.reloadChatsForCompanion(a.bot.activeCompanion)
	case botDrawerSoulMemory:
		a.syncPersonaDraftFromActiveCompanion()
		a.loadMemoryOverview(a.bot.activeCompanion)
	case botDrawerPlugins:
		a.bot.drawerPluginsDirty = true
	case botDrawerPermissions:
		a.syncSettingsDraftFromActiveCompanion()
	}
}

func (a *App) toggleBotTerminal() {
	slug := a.bot.activeCompanion
	if slug == "" || a.bot.deletingCompanions[slug] {
		return
	}
	a.bot.drawer = botDrawerNone
	a.bot.drawerOpen = false
	a.bot.dockTerminal = !a.bot.dockTerminal
	if a.bot.dockTerminal {
		if a.bot.term == nil && !a.bot.termLoading {
			a.startBotTerminal()
		}
		a.bot.dockTerminalHandle.Focus()
		return
	}
	a.stopBotTerminal()
}

func (a *App) toggleBotFiles() {
	slug := a.bot.activeCompanion
	if slug == "" || a.bot.deletingCompanions[slug] {
		return
	}
	a.bot.drawer = botDrawerNone
	a.bot.drawerOpen = false
	a.bot.dockFiles = !a.bot.dockFiles
	if a.bot.dockFiles {
		cwd := a.resolveTerminalCwd()
		if cwd != "" && a.bot.files.projectDir != cwd {
			a.bot.files.loadTree(a, cwd, func(dir string) bool { return a.resolveTerminalCwd() == dir })
		}
	}
}

func (a *App) closeBotDrawer() {
	if a.bot.dockTerminal {
		a.stopBotTerminal()
	}
	a.bot.dockTerminal = false
	a.bot.dockFiles = false
	a.bot.identityEditOpen = false
	a.bot.drawerModelMenuOpen = false
	a.bot.drawer, a.bot.drawerOpen = botDrawerNone, false
}

func (a *App) renderBotWorkspaceWithDrawer(c *ui.Context, pal cds.Palette, winW float32, mainFn func()) {
	mainSheet := func() {
		cds.FloatingSheet(c, pal).Children(mainFn)
	}
	dockOpen := a.bot.dockTerminal || a.bot.dockFiles
	if a.bot.drawer == botDrawerNone && !dockOpen {
		mainSheet()
		return
	}
	if a.bot.drawer != botDrawerNone && !a.bot.drawerOpen {
		a.closeBotDrawer()
		mainSheet()
		return
	}

	if a.bot.drawerPercent <= 0 || a.bot.drawerPercent >= 100 {
		if dockOpen {
			a.bot.drawerPercent = 100 - dockDefaultMainSplitPct
		} else {
			a.bot.drawerPercent = 34
		}
	}
	effDrawerPct := a.bot.drawerPercent
	minDrawerWidth := float32(340)
	if dockOpen {
		minDrawerWidth = 260
	}
	if winW > 0 {
		availW := winW - a.effectiveSidebarWidth()
		if availW < 400 {
			availW = winW
		}
		if availW > minDrawerWidth {
			minPct := (minDrawerWidth / availW) * 100
			if minPct > 65 {
				minPct = 65
			}
			if effDrawerPct < minPct {
				effDrawerPct = minPct
			}
			maxPct := ((availW - dockMinMainWidthDIP) / availW) * 100
			if maxPct < minPct {
				maxPct = minPct
			}
			if effDrawerPct > maxPct {
				effDrawerPct = maxPct
			}
		}
	}
	a.bot.drawerMainPct = 100 - effDrawerPct
	splitChanged := cds.FloatingSplit(c, pal, &a.bot.drawerMainPct, false, mainSheet, func() {
		if dockOpen {
			renderWorkspaceDockPane(c, pal, a.bot.dockTerminal, a.bot.dockFiles, &a.bot.dockSplitPercent,
				func() { a.renderBotTerminalCard(c, pal) },
				func() {
					cwd := a.resolveTerminalCwd()
					if a.bot.files.selectedPath != "" && a.bot.files.projectDir != cwd {
						a.bot.files.closePreview()
					}
					a.bot.files.renderCard(a, c, pal, cwd, "请先在权限设置中配置工作区目录",
						func(dir string) bool { return a.resolveTerminalCwd() == dir },
						func() { a.bot.dockFiles = false },
					)
				},
			)
			return
		}
		a.renderBotDrawerPanel(c, pal)
	})

	if newDrawerPct := 100 - a.bot.drawerMainPct; newDrawerPct != effDrawerPct {
		if newDrawerPct < 15 {
			newDrawerPct = 15
		} else if newDrawerPct > 65 {
			newDrawerPct = 65
		}
		a.bot.drawerPercent = newDrawerPct
		if splitChanged && a.deps.SaveSetting != nil {
			_ = a.deps.SaveSetting("native.ui.botRightPercent", float64(a.bot.drawerPercent))
		}
	}
	if a.bot.drawer != botDrawerNone && !a.bot.drawerOpen {
		a.closeBotDrawer()
	}
}

func (a *App) renderBotDrawerPanel(c *ui.Context, pal cds.Palette) {
	title := "伙伴详情"
	panelLabel := "伙伴详情抽屉"

	var drawerPanel ui.Element
	drawerPanel = cds.FloatingSheet(c, pal).
		Label(panelLabel).
		OnShortcut(0, ui.KeyEscape, func() {
			if a.shortcutsOpen || a.commandOpen || a.settingsOpen {
				return
			}
			if a.bot.drawerModelMenuOpen {
				a.bot.drawerModelMenuOpen = false
				return
			}
			if a.bot.drawer != botDrawerNone {
				a.closeBotDrawer()
			}
		})
	drawerPanel.Children(func() {
		ui.Row(c).
			FillWidth().
			Height(cds.HeaderHeight).
			Shrink(0).
			PaddingX(cds.Space4).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(cds.Space2).
			Children(func() {
				ui.Text(c, title).Grow(1).MinWidth(0).FontSize(cds.TextFootnote).FontWeight(600).TextColor(pal.TextPrimary).SingleLine()
				if cds.IconButton(c, pal, "close", "关闭抽屉", false).Clicked() {
					a.closeBotDrawer()
				}
			})
		cds.Divider(c, pal)

		ui.Scroll(c).Label("右栏内容").FillWidth().Grow(1).MinHeight(0).Clip().Padding(cds.Space3, cds.Space4, cds.Space4, cds.Space4).Gap(cds.Space3).
			Children(func() {
				switch a.bot.drawer {
				case botDrawerSessions, botDrawerSoulMemory, botDrawerPlugins, botDrawerPermissions:
					a.renderSoulMemoryDrawerBody(c, pal, drawerPanel)
				}
			})
	})
	cds.ApplyEnter(c, drawerPanel, cds.MotionDrawer)
}

var (
	memTopicsExpandedMu sync.Mutex
	memTopicsExpanded   = map[*App]map[string]bool{}
)

func (a *App) isDrawerTopicsExpanded(slug string, defaultOpen bool) bool {
	memTopicsExpandedMu.Lock()
	defer memTopicsExpandedMu.Unlock()
	m, ok := memTopicsExpanded[a]
	if !ok {
		return defaultOpen
	}
	open, ok := m[slug]
	if !ok {
		return defaultOpen
	}
	return open
}

func (a *App) setDrawerTopicsExpanded(slug string, open bool) {
	memTopicsExpandedMu.Lock()
	defer memTopicsExpandedMu.Unlock()
	m, ok := memTopicsExpanded[a]
	if !ok {
		m = map[string]bool{}
		memTopicsExpanded[a] = m
	}
	m[slug] = open
}

func renderDrawerDisclosure(c *ui.Context, pal cds.Palette, key, title, meta string, open *bool, rightActions func(), body func()) {
	c.Key("disc:" + key)
	ui.Column(c).FillWidth().Padding(4, 0).Gap(cds.Space1).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
			hdr := ui.ButtonBase(c).
				Grow(1).
				MinWidth(0).
				Height(28).
				Padding(0, 4).
				Radius(cds.RadiusBtnXS).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(6).
				Expanded(*open).
				Label(title)
			bg := ui.Transparent
			if hdr.Hovered() {
				bg = pal.SurfaceHover
			}
			hdr.Background(bg).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Grow(1).MinWidth(0).Children(func() {
					chev := "chevron-right"
					if *open {
						chev = "chevron-down"
					}
					cds.IconView(c, chev, cds.IconSizeXS, pal.TextMuted)
					ui.Text(c, title).
						FontSize(cds.TextCaption).
						FontWeight(600).
						TextColor(pal.TextPrimary).
						SingleLine().
						Grow(1).
						MinWidth(0)
				})
				if meta != "" {
					ui.Text(c, meta).
						FontSize(cds.TextMicro).
						TextColor(pal.TextMuted).
						SingleLine()
				}
			})
			if hdr.Clicked() {
				*open = !*open
			}
			if rightActions != nil {
				ui.Box(c).Size(cds.ButtonHeightXS, cds.ButtonHeightXS).Center().Shrink(0).Children(rightActions)
			}
		})
		if *open && body != nil {
			body()
		}
	})
}

func (a *App) botDiffStillActive(dir string) bool {
	return a.resolveTerminalCwd() == dir
}

func (a *App) botMainWidth(c *ui.Context) float32 {
	winW, _ := c.Size()
	if winW <= 0 {
		return 0
	}
	sideW := a.effectiveSidebarWidth()
	workW := winW - sideW
	if workW <= 0 {
		return 0
	}
	dockOpen := a.bot.dockTerminal || a.bot.dockFiles
	if a.bot.drawer == botDrawerNone && !dockOpen {
		return workW
	}
	avail := workW - 1
	if avail <= 0 {
		return 0
	}
	pct := a.bot.drawerMainPct
	if pct <= 0 || pct >= 100 {
		pct = 70
	}
	return avail * pct / 100
}

func (a *App) toggleBotDiff() {
	cwd := a.resolveTerminalCwd()
	a.bot.toggle(a, &a.bot.files, cwd, a.botDiffStillActive)
}

func (a *App) refreshBotDiffStatus() {
	cwd := a.resolveTerminalCwd()
	a.bot.refreshStatus(a, cwd, a.botDiffStillActive)
}

func (a *App) renderBotTopbarDiffButton(c *ui.Context, pal cds.Palette) {
	cwd := a.resolveTerminalCwd()
	a.bot.renderTopbarButton(a, c, pal, cwd, a.botDiffStillActive, a.toggleBotDiff)
}

func (a *App) renderBotDiffOrPreviewPane(c *ui.Context, pal cds.Palette) {
	cwd := a.resolveTerminalCwd()
	a.bot.renderMainPane(
		a,
		c,
		pal,
		&a.bot.files,
		cwd,
		"请先在权限设置中配置工作区目录",
		0,
		a.botMainWidth(c),
		a.botDiffStillActive,
	)
}
