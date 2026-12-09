package nativeui

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	myterminal "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/tangma"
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
	case botDrawerSessions, botDrawerSoulMemory, botDrawerPlugins, botDrawerPermissions:
	default:
		target = botDrawerSessions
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
	if kind != botDrawerGroup && (a.bot.activeBaozi == "" || a.bot.deletingBaozis[a.bot.activeBaozi]) {
		return
	}
	if a.bot.dockTerminal {
		a.stopBotTerminal()
	}
	a.bot.dockTerminal = false
	a.bot.dockFiles = false
	a.bot.drawer, a.bot.drawerOpen = kind, true
	a.bot.drawerModelMenuOpen = false
	switch kind {
	case botDrawerSessions, botDrawerSoulMemory, botDrawerPlugins, botDrawerPermissions:
		a.bot.lastInspectorTab = kind
	}
	switch kind {
	case botDrawerSessions:
		a.reloadChatsForBaozi(a.bot.activeBaozi)
	case botDrawerSoulMemory:
		a.syncPersonaDraftFromActiveBaozi()
		a.loadMemoryOverview(a.bot.activeBaozi)
	case botDrawerPlugins:
		a.bot.drawerPluginsDirty = true
	case botDrawerPermissions:
		a.syncSettingsDraftFromActiveBaozi()
	}
}

func (a *App) toggleBotTerminal() {
	slug := a.bot.activeBaozi
	if room, ok := a.activeBotGroup(); ok {
		slug = room.AdminID
	}
	if slug == "" || a.bot.deletingBaozis[slug] {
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
	slug := a.bot.activeBaozi
	if room, ok := a.activeBotGroup(); ok {
		slug = room.AdminID
	}
	if slug == "" || a.bot.deletingBaozis[slug] {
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
	title := "包子详情"
	panelLabel := "包子详情抽屉"
	switch a.bot.drawer {
	case botDrawerGroup:
		title, panelLabel = "群组设置", "群组设置右栏"
	}

	var drawerPanel ui.Element
	drawerPanel = cds.FloatingSheet(c, pal).
		Label(panelLabel).
		OnShortcut(0, ui.KeyEscape, func() {
			if !a.shortcutsOpen && !a.commandOpen && !a.settingsOpen && !a.bot.drawerModelMenuOpen && a.bot.drawer != botDrawerNone {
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
				if a.bot.drawer == botDrawerGroup {
					if rm, ok := a.activeBotGroupRoom(); ok {
						ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
							a.renderGroupCollageAvatar(c, pal, rm, 28)
							ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
								ui.Text(c, title).FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary).SingleLine()
								sub := fmt.Sprintf("%d 位成员 · %s", len(rm.Members), routingModeShortLabel(rm.RoutingMode))
								ui.Text(c, sub).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
							})
						})
					} else {
						ui.Text(c, title).Grow(1).MinWidth(0).FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary).SingleLine()
					}
				} else {
					ui.Text(c, title).Grow(1).MinWidth(0).FontSize(cds.TextFootnote).FontWeight(600).TextColor(pal.TextPrimary).SingleLine()
				}
				if cds.IconButton(c, pal, "close", "关闭抽屉", false).Clicked() {
					a.closeBotDrawer()
				}
			})
		cds.Divider(c, pal)

		ui.Scroll(c).Label("右栏内容").FillWidth().Grow(1).MinHeight(0).Clip().Padding(cds.Space3, cds.Space4, cds.Space4, cds.Space4).Gap(cds.Space3).
			Children(func() {
				switch a.bot.drawer {
				case botDrawerGroup:
					a.renderBotGroupFormFields(c, pal)
				case botDrawerSessions, botDrawerSoulMemory, botDrawerPlugins, botDrawerPermissions:
					a.renderSoulMemoryDrawerBody(c, pal, drawerPanel)
				}
			})
		if a.bot.drawer == botDrawerGroup {
			ui.Box(c).
				FillWidth().
				Shrink(0).
				Padding(cds.Space2, cds.Space4).
				BorderWidth(1, 0, 0, 0).
				BorderColor(pal.Border).
				Background(pal.Surface1).
				Children(func() {
					a.renderBotGroupFormFooter(c, pal, "保存群组")
				})
		}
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

func isEpochMemoryFile(name string) bool {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(name)))
	return strings.HasPrefix(base, "epoch-") || strings.HasPrefix(base, ".epoch")
}

func filterNonEpochHits(hits []indexdb.Hit) []indexdb.Hit {
	if len(hits) == 0 {
		return nil
	}
	out := make([]indexdb.Hit, 0, len(hits))
	for _, h := range hits {
		if isEpochMemoryFile(h.Path) || isEpochMemoryFile(h.Title) {
			continue
		}
		out = append(out, h)
	}
	return out
}

func (a *App) renderSoulMemoryDrawerBody(c *ui.Context, pal cds.Palette, drawerPanel ui.Element) {
	bz, ok := a.activeBaoziEntry()
	if !ok {
		ui.Text(c, "请先选择一个包子。").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
		return
	}
	if a.bot.personaBaozi != bz.Spec.Slug {
		a.syncPersonaDraftFromActiveBaozi()
	}
	if a.bot.drawer == botDrawerSoulMemory && a.deps.Memory != nil && (a.bot.memBaozi != bz.Spec.Slug || a.bot.memScopeLoaded != a.bot.memScopeAll || a.bot.memDirty) {
		a.loadMemoryOverview(bz.Spec.Slug)
	}

	heroAvatar := bz.Spec.Avatar
	heroName := bz.DisplayName
	if a.bot.identityEditOpen {
		heroAvatar = a.bot.personaAvatar
		if trimmed := strings.TrimSpace(a.bot.personaName); trimmed != "" {
			heroName = trimmed
		}
	}

	var editBtn ui.Element
	cds.SurfaceCard(c, pal, cds.RadiusCard).
		FillWidth().
		Padding(cds.Space3).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space3).Children(func() {
				editBtn = ui.ButtonBase(c).Size(72, 72).Shrink(0).Center().
					Checked(a.bot.identityEditOpen).Label("编辑包子身份").Tooltip("配置包子信息与形象")
				editBtn.Children(func() {
					baoziAvatarAnimated(c, pal, heroAvatar, a.deriveBaoziMascotState(bz.Spec.Slug), bz.Spec.Slug, heroName, 72, 64, editBtn.Hovered())
					badge := ui.Box(c).Absolute().Right(0).Bottom(0).Size(24, 24).Radius(12).Center()
					bg := pal.Surface2
					border := pal.BorderStrong
					fg := pal.TextSecondary
					if a.bot.identityEditOpen {
						bg = pal.BrandSubtle
						border = pal.Brand
						fg = pal.Brand
					} else if editBtn.Hovered() {
						bg = pal.SurfaceHover
						fg = pal.TextPrimary
					}
					badge.Background(bg).Border(1, border).Shadow(0, 2, 6, 0, pal.ShadowSM).Children(func() {
						cds.IconView(c, "edit", cds.IconSizeXS, fg)
					})
				})
				if editBtn.Clicked() {
					if !a.bot.identityEditOpen {
						a.syncPersonaDraftFromActiveBaozi()
					}
					a.bot.identityEditOpen = !a.bot.identityEditOpen
				}

				ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
					ui.Text(c, heroName).
						FontSize(cds.TextBody).
						FontWeight(600).
						TextColor(pal.TextPrimary).
						SingleLine()
					ui.Text(c, bz.Spec.Slug).
						Font(cds.FontMono).
						FontSize(cds.TextMicro).
						TextColor(pal.TextMuted).
						SingleLine()
					thread := a.activeThread()
					running := thread != nil && thread.running
					a.renderModelCapsule(c, pal, bz, thread, running, &a.bot.drawerModelMenuOpen, "跟随全局默认", "抽屉模型 ", 280, drawerPanel, true)
				})
			})
		})

	if a.bot.identityEditOpen {
		a.renderCompactBaoziEditPopover(c, pal, editBtn, drawerPanel, bz)
	}

	sessionsActive := a.bot.drawer == botDrawerSessions
	soulMemActive := a.bot.drawer == botDrawerSoulMemory
	pluginsActive := a.bot.drawer == botDrawerPlugins
	permActive := a.bot.drawer == botDrawerPermissions

	cds.SegmentedTrack(c, pal, func() {
		renderDrawerSegmentTab(c, pal, "会话", sessionsActive, func() {
			a.bot.drawer = botDrawerSessions
			a.bot.lastInspectorTab = botDrawerSessions
			a.reloadChatsForBaozi(bz.Spec.Slug)
		})
		renderDrawerSegmentTab(c, pal, "人设记忆", soulMemActive, func() {
			if a.bot.personaBaozi != bz.Spec.Slug {
				a.syncPersonaDraftFromActiveBaozi()
			}
			a.bot.drawer = botDrawerSoulMemory
			a.bot.lastInspectorTab = botDrawerSoulMemory
			a.loadMemoryOverview(bz.Spec.Slug)
		})
		renderDrawerSegmentTab(c, pal, "技能", pluginsActive, func() {
			a.bot.drawer = botDrawerPlugins
			a.bot.lastInspectorTab = botDrawerPlugins
			a.bot.drawerPluginsDirty = true
		})
		renderDrawerSegmentTab(c, pal, "权限", permActive, func() {
			a.syncSettingsDraftFromActiveBaozi()
			a.bot.drawer = botDrawerPermissions
			a.bot.lastInspectorTab = botDrawerPermissions
		})
	}).FillWidth()

	c.Key(a.bot.drawer)
	bodyCol := ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
		switch {
		case sessionsActive:
			a.renderSessionsDrawerBody(c, pal, bz)
			if a.deps.Tangma != nil && a.bot.activeTabID != "" {
				cds.SurfaceCard(c, pal, cds.RadiusPanel).FillWidth().Padding(cds.Space3).Gap(cds.Space2).Children(func() {
					renderDrawerDisclosure(c, pal, "session-context", "上下文", "", &a.bot.contextExpanded, nil, func() {
						a.renderContextDrawerBody(c, pal, bz)
					})
				})
			}
		case pluginsActive:
			a.renderPluginsDrawerBody(c, pal, bz)
		case permActive:
			a.renderPermissionDrawerBody(c, pal)
		default:
			a.renderSoulAndMemoryDrawerBody(c, pal, bz)
		}
	})
	cds.ApplyEnter(c, bodyCol, cds.MotionView)
}

func (a *App) renderSessionsDrawerBody(c *ui.Context, pal cds.Palette, bz botBaoziEntry) {
	chats := a.bot.chatsBySlug[bz.Spec.Slug]
	cds.SurfaceCard(c, pal, cds.RadiusPanel).FillWidth().Padding(cds.Space3).Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, fmt.Sprintf("会话（%d）", len(chats))).
				FontSize(cds.TextCaption).
				FontWeight(600).
				TextColor(pal.TextPrimary)
			if cds.IconButtonSized(c, pal, "plus", "新建侧边会话", cds.ButtonHeightXS, false).Clicked() {
				a.createSideChat(bz.Spec.Slug, "", "")
			}
		})
		if len(chats) == 0 {
			ui.Text(c, "暂无侧边会话").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
			return
		}
		ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
			for _, ch := range chats {
				c.Key("drawer-chat:" + ch.TabID)
				a.renderChatSidebarRow(c, pal, ch)
			}
		})
	})
}

func (a *App) renderSoulAndMemoryDrawerBody(c *ui.Context, pal cds.Palette, _ botBaoziEntry) {
	if a.bot.personaErr != "" && !a.bot.identityEditOpen {
		cds.BoundedStatusBanner(c, pal, a.bot.personaErr, cds.ToneDanger, 100)
	}
	a.renderMemoryDrawerBody(c, pal)
}

func renderDrawerSegmentTab(c *ui.Context, pal cds.Palette, label string, active bool, onClick func()) {
	btn := cds.SegmentedOption(c, pal, label, active, false).Grow(1).MinWidth(0).Padding(0, 4)
	if btn.Clicked() && !active && onClick != nil {
		onClick()
	}
}

func (a *App) renderCompactBaoziEditPopover(c *ui.Context, pal cds.Palette, anchor, drawerPanel ui.Element, bz botBaoziEntry) {
	_, winH := c.Size()
	popMaxH := float32(480)
	if winH > 0 {
		popMaxH = max(200, winH-2*cds.Space6)
	}
	ui.PopoverBase(c, anchor, &a.bot.identityEditOpen, func(panel ui.Element) {
		panelW := float32(296)
		if dw := drawerPanel.Bounds().W; dw > 0 {
			panelW = min(panelW, max(float32(220), dw-cds.Space6))
		}
		cds.CenterPopoverHorizontally(c, panel, anchor, drawerPanel, panelW)
		panel.
			Width(panelW).
			MaxHeight(popMaxH).
			Margin(4, 0, 4, 0).
			Padding(cds.Space3).
			Gap(cds.Space2).
			Radius(cds.RadiusPanel).
			Background(pal.Surface3).
			Border(1, pal.BorderStrong).
			Shadow(0, 8, 24, 0, pal.ShadowLG)

		c.Key("identity-hdr")
		ui.Row(c).FillWidth().Shrink(0).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Text(c, "身份设置").
					FontSize(cds.TextCaption).
					FontWeight(600).
					TextColor(pal.TextPrimary)
				ui.Text(c, bz.Spec.Slug).
					Font(cds.FontMono).
					FontSize(cds.TextMicro).
					TextColor(pal.TextMuted)
			})
			if a.miniIconAction(c, pal, "close", "关闭配置", false).Clicked() {
				a.bot.identityEditOpen = false
			}
		})

		if a.bot.personaErr != "" {
			c.Key("identity-err")
			cds.BoundedStatusBanner(c, pal, a.bot.personaErr, cds.ToneDanger, 90)
		}

		nameIn := a.renderModalInputField(c, pal, "包子名称", &a.bot.personaName, "输入显示名称", false)

		c.Key("identity-avatar")
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "形象与配色").
				FontSize(cds.TextMicro).
				TextColor(pal.TextSecondary)
			avatarPicker(c, pal, &a.bot.personaAvatar, bz.Spec.Slug, a.bot.personaName)
		})

		if !nameIn.Composing() {
			a.applyImmediateBaoziIdentity(bz)
		}
	})
}

func (a *App) applyImmediateBaoziIdentity(bz botBaoziEntry) {
	if a.bot.deletingBaozis[bz.Spec.Slug] || bz.PersonaPath == "" {
		return
	}
	curName := strings.TrimSpace(bz.Spec.Name)
	if curName == "" {
		curName = strings.TrimSpace(bz.DisplayName)
	}
	wantName := strings.TrimSpace(a.bot.personaName)
	avatarChanged := a.bot.personaAvatar != bz.Spec.Avatar
	nameChanged := wantName != curName

	if !avatarChanged && !nameChanged {
		if wantName != "" && a.bot.personaErr != "" {
			a.bot.personaErr = ""
		}
		return
	}

	saveName := curName
	if nameChanged {
		if wantName == "" {
			a.bot.personaErr = "包子名称不能为空"
			if !avatarChanged {
				return
			}
		} else {
			duplicate := false
			for i := range a.bot.baozis {
				if a.bot.baozis[i].Spec.Slug != bz.Spec.Slug && a.bot.baozis[i].DisplayName == wantName {
					duplicate = true
					break
				}
			}
			if duplicate {
				a.bot.personaErr = "已存在同名的包子，请换一个名称"
				if !avatarChanged {
					return
				}
			} else {
				saveName = wantName
				a.bot.personaErr = ""
			}
		}
	} else {
		a.bot.personaErr = ""
	}

	updated := bz.Spec
	updated.Name = saveName
	updated.Avatar = a.bot.personaAvatar
	content, err := tangma.FormatBaoziPersona(updated)
	if err != nil {
		a.bot.personaErr = "人设格式校验失败：" + err.Error()
		return
	}
	if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
		a.bot.personaErr = "保存身份失败：" + err.Error()
		return
	}
	a.updateBaoziEntry(updated)
}

func (a *App) renderSoulWorkspaceCard(c *ui.Context, pal cds.Palette, bz botBaoziEntry) {
	ui.Column(c).
		FillWidth().
		Gap(cds.Space2).
		Children(func() {
			ui.Column(c).
				FillWidth().
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusBtn).
				Background(pal.Surface0).
				Border(1, pal.Border).
				Children(func() {
					ui.TextAreaBase(c, &a.bot.personaText).
						Label("包子人设正文").
						Placeholder("编写角色设定、语气与工作准则...").
						PlaceholderColor(pal.TextMuted).
						FillWidth().
						Lines(6, 12).
						FontSize(cds.TextCaption).
						TextColor(pal.TextPrimary).
						FocusRing(false)
				})
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				if a.miniIconAction(c, pal, "undo", "还原修改", false).Clicked() {
					a.syncPersonaDraftFromActiveBaozi()
				}
				if cds.IconAction(c, pal, "save", "保存人设", cds.ButtonPrimary, cds.ButtonSM).Clicked() {
					a.savePersonaDrawer(bz)
				}
			})
		})
}

func (a *App) renderMemoryDrawerBody(c *ui.Context, pal cds.Palette) {
	bz, ok := a.activeBaoziEntry()
	if !ok {
		return
	}
	memAvailable := a.deps.Memory != nil
	if memAvailable && (a.bot.memBaozi != bz.Spec.Slug || a.bot.memScopeLoaded != a.bot.memScopeAll || a.bot.memDirty) {
		a.loadMemoryOverview(bz.Spec.Slug)
	}

	// Unified compact top toolbar: search + icon-only memory actions on one clean row.
	if memAvailable {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
			inBox := ui.Row(c).
				Grow(1).
				MinWidth(0).
				Height(cds.ButtonHeightSM).
				PaddingX(8).
				AlignItems(ui.Center).
				Gap(6).
				Radius(cds.RadiusBtn).
				Background(pal.Surface2).
				Border(1, pal.Border)
			var searchIn ui.Element
			inBox.Children(func() {
				cds.IconView(c, "search", cds.IconSizeXS, pal.TextMuted)
				searchIn = ui.TextInputBase(c, &a.bot.memQuery).
					Label("检索记忆关键词").
					Placeholder("搜索记忆…").
					PlaceholderColor(pal.TextMuted).
					FontSize(cds.TextCaption).
					TextColor(pal.TextPrimary).
					Grow(1).
					FocusRing(false)
				if a.bot.memQuery != "" || a.bot.memSearched {
					if a.miniIconAction(c, pal, "close", "清除搜索", false).Clicked() {
						a.clearBotRecall()
					}
				}
			})
			if searchIn.Submitted() && !a.bot.memSearching {
				a.runMemoryRecall(bz.Spec.Slug)
			}
			ui.Row(c).AlignItems(ui.Center).Gap(2).Shrink(0).Children(func() {
				if a.miniIconAction(c, pal, "refresh", "刷新记忆", false).Clicked() {
					a.loadMemoryOverview(bz.Spec.Slug)
				}
				if a.miniIconAction(c, pal, "sliders", "整理去重", false).Clicked() {
					a.pruneBaoziMemory(bz.Spec.Slug)
				}
				expBtn := a.miniIconAction(c, pal, "download", "导出记忆 ZIP", false).Disabled(a.bot.memExporting)
				if !a.bot.memExporting && expBtn.Clicked() {
					a.exportMemoryZIP(bz.Spec.Slug)
				}
			})
		})
	}

	if a.bot.memErr != "" {
		cds.BoundedStatusBanner(c, pal, a.bot.memErr, cds.ToneDanger, 100)
	}

	// Recall results (shown only when user searched)
	if memAvailable && a.bot.memSearched {
		cds.Divider(c, pal)
		topics := filterNonEpochHits(a.bot.memRecall.Topics)
		messages := a.bot.memRecall.Messages
		if a.bot.memSearching {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				cds.Spinner(c, pal, cds.IconSizeXS, pal.Brand)
				ui.Text(c, "检索中…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
			})
		} else if len(topics) == 0 && len(messages) == 0 {
			ui.Text(c, "无匹配条目").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
		} else {
			ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
				if len(topics) > 0 {
					ui.Text(c, fmt.Sprintf("主题 · %d", len(topics))).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
					for i, hit := range topics {
						c.Key("mem-topic:" + strconv.Itoa(i))
						a.renderMemoryHitCard(c, pal, hit, true)
					}
				}
				if len(messages) > 0 {
					ui.Text(c, fmt.Sprintf("消息 · %d", len(messages))).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
					for i, hit := range messages {
						c.Key("mem-msg:" + strconv.Itoa(i))
						a.renderMemoryHitCard(c, pal, hit, false)
					}
				}
			})
		}
		return
	}

	// Uniform accordion stack inside a single CDS card: 人设正文 + 长期记忆 + 主题文件 + 全局用户偏好 + 统计与近期变更
	cds.SettingsTableCard(c, pal, func() {
		soulMeta := "未设定"
		if strings.TrimSpace(a.bot.personaText) != "" {
			soulMeta = "已设定"
		}
		renderDrawerDisclosure(c, pal, "soul-editor", "人设正文", soulMeta, &a.bot.soulEditorExpanded, nil, func() {
			a.renderSoulWorkspaceCard(c, pal, bz)
		})

		if !memAvailable {
			return
		}

		if a.bot.memLoading {
			ui.Row(c).Padding(8, 0).AlignItems(ui.Center).Gap(6).Children(func() {
				cds.Spinner(c, pal, cds.IconSizeXS, pal.Brand)
				ui.Text(c, "加载中…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
			})
			return
		}

		baoziDir := ""
		if bz.PersonaPath != "" {
			baoziDir = filepath.Dir(bz.PersonaPath)
		} else if root := a.baoziRootDir(); root != "" {
			baoziDir = filepath.Join(root, bz.Spec.Slug)
		}
		memPath := ""
		if baoziDir != "" {
			memPath = filepath.Join(baoziDir, "MEMORY.md")
		}
		userPath := ""
		if a.deps.Dir != "" {
			userPath = filepath.Join(a.deps.Dir, "USER.md")
		}

		memTrim := strings.TrimSpace(a.bot.memSnapshot.Memory)
		memMeta := "空"
		if a.bot.memStats.MemoryEntries > 0 {
			memMeta = fmt.Sprintf("%d 条", a.bot.memStats.MemoryEntries)
		} else if memTrim != "" {
			memMeta = "已记录"
		}
		renderDrawerDisclosure(c, pal, "mem-long", "长期记忆", memMeta, &a.bot.memBodyExpanded, func() {
			if memPath != "" {
				if a.miniIconAction(c, pal, "edit", "包子长期记忆", false).Clicked() {
					a.openMemoryDoc(memPath, "MEMORY.md", true)
				}
			}
		}, func() {
			a.renderMemorySnippetBox(c, pal, memTrim, "空")
		})

		visibleIdx := make([]int, 0, len(a.bot.memTopics))
		for i := range a.bot.memTopics {
			if !isEpochMemoryFile(a.bot.memTopics[i].Name) && !isEpochMemoryFile(a.bot.memTopics[i].Path) {
				visibleIdx = append(visibleIdx, i)
			}
		}
		topicMeta := "0 个"
		if len(visibleIdx) > 0 {
			topicMeta = fmt.Sprintf("%d 个", len(visibleIdx))
		}
		topicsOpen := a.isDrawerTopicsExpanded(bz.Spec.Slug, len(visibleIdx) > 0)
		renderDrawerDisclosure(c, pal, "mem-topics", "主题文件", topicMeta, &topicsOpen, nil, func() {
			if len(visibleIdx) == 0 {
				a.renderMemorySnippetBox(c, pal, "", "暂无主题文件。")
			} else {
				ui.Column(c).FillWidth().Gap(4).Padding(2, 0, 2, 8).Children(func() {
					for _, i := range visibleIdx {
						tf := &a.bot.memTopics[i]
						topicPath := tf.Path
						if topicPath == "" && baoziDir != "" {
							topicPath = filepath.Join(baoziDir, "topics", tf.Name)
						}
						displayLabel := tf.Name
						c.Key("topic-file:" + tf.BaoziSlug + ":" + tf.Name)
						ui.Column(c).FillWidth().Gap(4).Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(2).Children(func() {
								hdr := ui.ButtonBase(c).
									Grow(1).
									MinWidth(0).
									Height(26).
									Padding(0, 4).
									Radius(cds.RadiusBtnXS).
									Justify(ui.Start).
									AlignItems(ui.Center).
									Gap(6).
									Label(displayLabel)
								bg := ui.Transparent
								if hdr.Hovered() {
									bg = pal.SurfaceHover
								}
								hdr.Background(bg).Children(func() {
									chev := "chevron-right"
									if tf.Expanded {
										chev = "chevron-down"
									}
									cds.IconView(c, chev, cds.IconSizeXS, pal.TextMuted)
									ui.Text(c, displayLabel).
										FontSize(cds.TextCaption).
										FontWeight(500).
										TextColor(pal.TextPrimary).
										SingleLine().
										Grow(1).
										MinWidth(0)
								})
								if hdr.Clicked() {
									tf.Expanded = !tf.Expanded
								}
								if topicPath != "" && a.miniIconAction(c, pal, "edit", "预览或编辑 "+tf.Name, false).Clicked() {
									a.openMemoryDoc(topicPath, displayLabel, true)
								}
								slug := strings.TrimSuffix(tf.Name, filepath.Ext(tf.Name))
								if a.miniIconAction(c, pal, "trash", "删除主题 "+tf.Name, true).Clicked() {
									a.deleteBaoziTopic(bz.Spec.Slug, slug, tf.Name)
								}
							})
							if tf.Expanded {
								a.renderMemorySnippetBox(c, pal, strings.TrimSpace(tf.Content), "（空文件）")
							}
						})
					}
				})
			}
		})
		a.setDrawerTopicsExpanded(bz.Spec.Slug, topicsOpen)

		userTrim := strings.TrimSpace(a.bot.memSnapshot.User)
		userMeta := "空"
		if a.bot.memStats.UserEntries > 0 {
			userMeta = fmt.Sprintf("%d 条", a.bot.memStats.UserEntries)
		} else if userTrim != "" {
			userMeta = "已记录"
		}
		renderDrawerDisclosure(c, pal, "mem-user", "全局用户偏好", userMeta, &a.bot.memUserExpanded, func() {
			if userPath != "" {
				if a.miniIconAction(c, pal, "edit", "编辑全局用户偏好", false).Clicked() {
					a.openMemoryDoc(userPath, "USER.md", true)
				}
			}
		}, func() {
			a.renderMemorySnippetBox(c, pal, userTrim, "尚未记录全局用户偏好。")
		})

		hasStats := a.bot.memStats.Baozi != "" || a.bot.memStats.MemoryBytes > 0 || a.bot.memStats.UserBytes > 0 || a.bot.memStats.TopicCount > 0
		metaLabel := "空"
		if len(a.bot.memChanges) > 0 {
			metaLabel = fmt.Sprintf("%d 条变更", len(a.bot.memChanges))
		} else if hasStats {
			metaLabel = "已记录"
		}
		renderDrawerDisclosure(c, pal, "mem-meta", "统计与近期变更", metaLabel, &a.bot.memMetaExpanded, nil, func() {
			ui.Column(c).FillWidth().Gap(cds.Space2).Padding(cds.Space1, 0, 0, 0).Children(func() {
				if hasStats {
					a.renderMemoryStatsStrip(c, pal, a.bot.memStats)
				}
				if len(a.bot.memChanges) > 0 {
					a.renderRecentMemoryChanges(c, pal, a.bot.memChanges)
				}
				if !hasStats && len(a.bot.memChanges) == 0 {
					a.renderMemorySnippetBox(c, pal, "", "暂无统计与近期变更记录。")
				}
			})
		})
	})
}

func (a *App) renderMemorySnippetBox(c *ui.Context, pal cds.Palette, text, emptyHint string) {
	ui.Box(c).
		FillWidth().
		Padding(cds.Space2, cds.Space3).
		Radius(cds.RadiusBtn).
		Background(pal.Surface0).
		Border(1, pal.Border).
		Children(func() {
			if text == "" {
				ui.Text(c, emptyHint).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
				return
			}
			ui.Text(c, text).
				FontSize(cds.TextCaption).
				LineHeight(cds.LineHeightBody).
				TextColor(pal.TextSecondary).
				Selectable()
		})
}

func (a *App) renderMemoryStatsStrip(c *ui.Context, pal cds.Palette, st memory.BaoziStats) {
	if st.Baozi == "" && st.MemoryBytes == 0 && st.UserBytes == 0 && st.TopicCount == 0 {
		return
	}
	cds.SurfaceCard(c, pal, cds.RadiusPanel).
		FillWidth().
		Padding(cds.Space2, cds.Space3).
		Gap(cds.Space2).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
				renderMemoryMetric(c, pal, "长期记忆", fmt.Sprintf("%d 条 · %s", st.MemoryEntries, formatByteSize(st.MemoryBytes)))
				renderMemoryMetric(c, pal, "用户偏好", fmt.Sprintf("%d 条 · %s", st.UserEntries, formatByteSize(st.UserBytes)))
				renderMemoryMetric(c, pal, "主题档案", fmt.Sprintf("%d 个", st.TopicCount))
			})
		})
}

func renderMemoryMetric(c *ui.Context, pal cds.Palette, label, val string) {
	ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
		ui.Text(c, label).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
		ui.Text(c, val).Font(cds.FontMono).FontSize(cds.TextMicro).FontWeight(600).TextColor(pal.TextPrimary).SingleLine()
	})
}

func formatByteSize(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	return fmt.Sprintf("%.1fKB", float64(n)/1024)
}

func (a *App) renderRecentMemoryChanges(c *ui.Context, pal cds.Palette, changes []memory.ChangeRecord) {
	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "近期记忆变更").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextSecondary)
			cds.Badge(c, pal, strconv.Itoa(len(changes)), cds.ToneNeutral)
		})
		cds.SurfaceCard(c, pal, cds.RadiusPanel).
			FillWidth().
			Padding(cds.Space2, cds.Space3).
			Gap(6).
			Children(func() {
				for i, ch := range changes {
					c.Key("mem-chg:" + strconv.Itoa(i))
					if i > 0 {
						cds.Divider(c, pal)
					}
					actionLabel := "写入"
					tone := cds.ToneBrand
					switch ch.Action {
					case "forget":
						actionLabel = "遗忘"
						tone = cds.ToneWarning
					case "prune":
						actionLabel = "整理"
						tone = cds.ToneNeutral
					}
					srcLabel := "手动"
					switch ch.Source {
					case "auto_flush":
						srcLabel = "自动沉淀"
					case "tool":
						srcLabel = "工具写入"
					}
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							cds.Badge(c, pal, actionLabel, tone)
							ui.Text(c, srcLabel).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
						})
						if !ch.At.IsZero() {
							ui.Text(c, ch.At.Local().Format("01-02 15:04")).Font(cds.FontMono).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
						}
					})
					if preview := strings.TrimSpace(ch.Preview); preview != "" {
						ui.Text(c, firstLinePreview(preview, 96)).FontSize(cds.TextMicro).TextColor(pal.TextSecondary).SingleLine()
					}
				}
			})
	})
}

func (a *App) renderContextDrawerBody(c *ui.Context, pal cds.Palette, bz botBaoziEntry) {
	if a.deps.Tangma == nil || a.bot.activeTabID == "" {
		return
	}
	health := a.deps.Tangma.ContextHealth(a.bot.activeTabID)
	bd := health.Breakdown
	if bd.Window <= 0 {
		bd.Window = a.resolveBaoziContextWindow(bz.Spec)
	}

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "上下文健康度").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
			pct := 0
			if bd.Window > 0 {
				pct = (bd.TotalTokens * 100) / bd.Window
				if pct > 100 {
					pct = 100
				}
			}
			ui.Text(c, fmt.Sprintf("%d%% · %d / %d", pct, bd.TotalTokens, bd.Window)).
				Font(cds.FontMono).
				FontSize(cds.TextMicro).
				TextColor(pal.TextMuted)
		})
		cds.ContextMeter(c, pal, bd.TotalTokens, bd.Window)
		summaryParts := []string{
			fmt.Sprintf("活跃 %d 条", bd.LiveMessages),
			fmt.Sprintf("已压缩 %d 次", bd.CompactionCount),
		}
		if bd.PinnedFactCount > 0 {
			summaryParts = append(summaryParts, fmt.Sprintf("置顶 %d", bd.PinnedFactCount))
		}
		if health.LastFlushCount > 0 {
			summaryParts = append(summaryParts, fmt.Sprintf("已沉淀 %d 条", health.LastFlushCount))
		}
		ui.Text(c, strings.Join(summaryParts, " · ")).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
	})

	cds.Divider(c, pal)

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Text(c, "分层上下文构成").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
		renderContextLayerRow(c, pal, "系统与人设", bd.SystemTokens, bd.TotalTokens, pal.Brand)
		renderContextLayerRow(c, pal, "冻结记忆", bd.MemoryTokens, bd.TotalTokens, pal.Brand.Alpha(0.65))
		renderContextLayerRow(c, pal, "滚动摘要", bd.SummaryTokens, bd.TotalTokens, pal.Warning)
		renderContextLayerRow(c, pal, "近期对话", bd.LiveMessageTokens, bd.TotalTokens, pal.Success)
		renderContextLayerRow(c, pal, "工具输出", bd.LiveToolTokens, bd.TotalTokens, pal.TextMuted)
	})

	if len(health.RecalledTopics) > 0 {
		cds.Divider(c, pal)
		renderDrawerDisclosure(c, pal, "ctx-topics", "本轮动态召回主题", strconv.Itoa(len(health.RecalledTopics)), &a.bot.ctxTopicExpanded, nil, func() {
			ui.Row(c).FillWidth().MinWidth(0).Wrap().Gap(6).Padding(4, 0, 0, 0).Children(func() {
				for i, topic := range health.RecalledTopics {
					c.Key("recalled-topic:" + strconv.Itoa(i))
					cds.Chip(c, pal, formatRecalledTopicLabel(topic), cds.ToneNeutral)
				}
			})
		})
	}

	cds.Divider(c, pal)

	ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
		ui.Text(c, "整理与沉淀").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary).Grow(1).MinWidth(0)
		canCompact := health.Active && !health.Busy && !a.bot.memCompacting && bd.TotalMessages > 0
		label := "立即整理"
		if a.bot.memCompacting {
			label = "整理中…"
		}
		if cds.IconButtonSized(c, pal, "sliders", label, cds.ButtonHeightXS, a.bot.memCompacting).Disabled(!canCompact).Clicked() {
			a.compactActiveSession(bz.Spec.Slug, a.bot.activeTabID)
		}
	})
}

func renderContextLayerRow(c *ui.Context, pal cds.Palette, label string, tokens, total int, dotColor ui.Color) {
	pct := 0
	if total > 0 && tokens > 0 {
		pct = (tokens * 100) / total
	}
	ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(6).Grow(1).MinWidth(0).Children(func() {
			ui.Box(c).Size(7, 7).Radius(4).Background(dotColor)
			ui.Text(c, label).FontSize(cds.TextMicro).TextColor(pal.TextSecondary).SingleLine()
		})
		ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Shrink(0).Children(func() {
			ui.Row(c).Width(72).Justify(ui.End).Children(func() {
				ui.Text(c, fmt.Sprintf("%d 词元", tokens)).
					Font(cds.FontMono).
					FontSize(cds.TextMicro).
					TextColor(pal.TextPrimary).
					SingleLine()
			})
			ui.Row(c).Width(44).Justify(ui.End).Children(func() {
				ui.Text(c, fmt.Sprintf("(%d%%)", pct)).
					Font(cds.FontMono).
					FontSize(cds.TextMicro).
					TextColor(pal.TextMuted).
					SingleLine()
			})
		})
	})
}

func (a *App) pruneBaoziMemory(slug string) {
	if slug == "" || a.deps.Memory == nil {
		return
	}
	removed, err := a.deps.Memory.PruneMemory(slug, memory.TargetBaozi)
	if err != nil {
		a.Notify("整理记忆失败：" + localizeBackendError(err))
		return
	}
	a.bot.memDirty = true
	a.loadMemoryOverview(slug)
	if removed > 0 {
		a.Notify(fmt.Sprintf("已整理记忆，清理 %d 条重复项", removed))
	} else {
		a.Notify("长期记忆已整洁，无需清理")
	}
}

func (a *App) deleteBaoziTopic(baoziSlug, topicSlug, fileName string) {
	if baoziSlug == "" || topicSlug == "" || a.deps.Memory == nil {
		return
	}
	if err := a.deps.Memory.DeleteTopic(baoziSlug, topicSlug); err != nil {
		a.Notify("删除主题失败：" + localizeBackendError(err))
		return
	}
	a.bot.memDirty = true
	a.loadMemoryOverview(baoziSlug)
	a.Notify("已删除主题「" + fileName + "」")
}

func formatRecalledTopicLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "未命名主题"
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "epoch-") {
		rest := strings.TrimPrefix(s[len("epoch-"):], "-")
		runes := []rune(rest)
		if len(runes) > 8 {
			rest = string(runes[:8])
		}
		if rest != "" {
			return "历史归档 · " + rest
		}
		return "历史归档"
	}
	return firstLinePreview(s, 22)
}

func (a *App) compactActiveSession(slug, tabID string) {
	if a.deps.Tangma == nil || tabID == "" || a.bot.memCompacting {
		return
	}
	a.bot.memCompacting = true
	svc := a.deps.Tangma
	go func() {
		err := svc.CompactSession(context.Background(), tabID, nil)
		flushed := svc.ContextHealth(tabID).LastFlushCount
		a.postBotUI(func() {
			a.bot.memCompacting = false
			if err != nil {
				a.Notify("整理上下文失败：" + localizeBackendError(err))
				return
			}
			a.bot.memDirty = true
			a.loadMemoryOverview(slug)
			if flushed > 0 {
				a.Notify(fmt.Sprintf("已整理上下文并沉淀 %d 条长期记忆", flushed))
			} else {
				a.Notify("上下文已整理完成")
			}
		})
	}()
}

func (a *App) renderMemoryHitCard(c *ui.Context, pal cds.Palette, hit indexdb.Hit, isTopic bool) {
	title := hit.Title
	if title == "" {
		if isTopic {
			title = filepath.Base(hit.Path)
		} else {
			title = localizeRole(hit.Role)
		}
	}
	editable := strings.EqualFold(filepath.Ext(hit.Path), ".md")
	icon := "external"
	if editable {
		icon = "edit"
	}
	cds.SurfaceCard(c, pal, cds.RadiusPanel).
		FillWidth().
		Padding(cds.Space2, cds.Space3).
		Gap(cds.Space1).
		Children(func() {
			hdr := ui.ButtonBase(c).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(cds.Space1).
				Radius(cds.RadiusBtnXS).
				Padding(2, 4).
				Label(title)
			bg := ui.Transparent
			if hit.Path != "" && hdr.Hovered() {
				bg = pal.SurfaceHover
			}
			hdr.Background(bg)
			hdr.Children(func() {
				ui.Text(c, title).
					FontSize(cds.TextCaption).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					SingleLine().
					Grow(1).
					MinWidth(0)
				if hit.BaoziID != "" {
					cds.Chip(c, pal, hit.BaoziID, cds.ToneNeutral)
				}
				if hit.Path != "" {
					cds.IconView(c, icon, cds.IconSizeXS, pal.TextMuted)
				}
			})
			if hit.Path != "" && hdr.Clicked() {
				a.openMemoryDoc(hit.Path, title, editable)
			}
			if hit.Preview != "" {
				ui.Text(c, hit.Preview).
					FontSize(cds.TextCaption).
					LineHeight(cds.LineHeightTight).
					TextColor(pal.TextSecondary).
					Selectable()
			}
		})
}

func (a *App) renderMemorySectionCard(c *ui.Context, pal cds.Palette, title, content, emptyHint, docPath, docTitle string, editable bool) {
	cds.SurfaceCard(c, pal, cds.RadiusPanel).
		FillWidth().
		Padding(cds.Space3).
		Gap(cds.Space2).
		Children(func() {
			hdr := ui.ButtonBase(c).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(cds.Space1).
				Radius(cds.RadiusBtnXS).
				Padding(2, 4).
				Label(title)
			bg := ui.Transparent
			if docPath != "" && hdr.Hovered() {
				bg = pal.SurfaceHover
			}
			hdr.Background(bg)
			hdr.Children(func() {
				ui.Text(c, title).
					FontSize(cds.TextCaption).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					SingleLine().
					Grow(1).
					MinWidth(0)
				if docPath != "" {
					cds.IconView(c, "edit", cds.IconSizeXS, pal.TextMuted)
				}
			})
			if docPath != "" && hdr.Clicked() {
				a.openMemoryDoc(docPath, docTitle, editable)
			}
			trimmed := strings.TrimSpace(content)
			if trimmed == "" {
				ui.Text(c, emptyHint).
					FontSize(cds.TextCaption).
					TextColor(pal.TextMuted)
			} else {
				ui.Text(c, trimmed).
					FontSize(cds.TextCaption).
					LineHeight(cds.LineHeightBody).
					TextColor(pal.TextSecondary).
					Selectable()
			}
		})
}

func (a *App) openMemoryDoc(path, title string, editable bool) {
	a.bot.docTitle = title
	a.bot.docPath = path
	a.bot.docEditable = editable && strings.EqualFold(filepath.Ext(path), ".md")
	a.bot.docErr = ""
	if path == "" {
		a.bot.docContent = ""
		a.bot.docErr = "文档路径不可用"
		a.bot.docOpen = true
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) && a.bot.docEditable {
			a.bot.docContent = ""
		} else {
			a.bot.docContent = ""
			a.bot.docErr = "读取文档失败：" + err.Error()
		}
	} else {
		a.bot.docContent = string(data)
	}
	a.bot.docOpen = true
}

func (a *App) renderBotDocModal(c *ui.Context, pal cds.Palette) {
	if !a.bot.docOpen {
		return
	}
	title := a.bot.docTitle
	if title == "" {
		title = filepath.Base(a.bot.docPath)
	}
	if title == "" {
		title = "记忆文档"
	}
	cds.ModalShellSized(c, pal, &a.bot.docOpen, title, 640, 0, func() {
		if a.bot.docPath != "" {
			ui.Text(c, a.bot.docPath).
				Font(cds.FontMono).
				FontSize(cds.TextMicro).
				TextColor(pal.TextMuted).
				FillWidth().
				MinWidth(0).
				Selectable()
		}
		if a.bot.docErr != "" {
			cds.BoundedStatusBanner(c, pal, a.bot.docErr, cds.ToneDanger, 100)
		}
		if a.bot.docEditable {
			_, winH := c.Size()
			editMaxH := float32(420)
			if winH > 0 {
				editMaxH = max(140, winH-240)
			}
			ui.Scroll(c).
				FillWidth().
				MaxHeight(editMaxH).
				Shrink(1).
				MinHeight(0).
				MinWidth(0).
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusBtn).
				Background(pal.Surface0).
				Border(1, pal.Border).
				Children(func() {
					ui.TextAreaBase(c, &a.bot.docContent).
						Label("文档正文").
						Placeholder("输入 Markdown 内容...").
						PlaceholderColor(pal.TextMuted).
						FillWidth().
						Lines(14, 22).
						Font(cds.FontMono).
						FontSize(cds.TextCaption).
						TextColor(pal.TextPrimary).
						FocusRing(false)
				})
		} else {
			_, winH := c.Size()
			maxH := float32(420)
			if winH > 0 {
				maxH = min(float32(420), max(160, winH-240))
			}
			ui.Scroll(c).
				FillWidth().
				MaxHeight(maxH).
				Shrink(1).
				MinHeight(0).
				MinWidth(0).
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusBtn).
				Background(pal.Surface0).
				Border(1, pal.Border).
				Children(func() {
					text := a.bot.docContent
					if strings.TrimSpace(text) == "" {
						text = "（空文件）"
					}
					ui.Text(c, text).
						Font(cds.FontMono).
						FontSize(cds.TextCaption).
						LineHeight(cds.LineHeightBody).
						TextColor(pal.TextSecondary).
						FillWidth().
						MinWidth(0).
						Selectable()
				})
		}

		ui.Row(c).FillWidth().Shrink(0).Justify(ui.End).Gap(cds.Space2).Margin(cds.Space2, 0, 0, 0).Children(func() {
			if cds.IconAction(c, pal, "copy", "复制", cds.ButtonSecondary, cds.ButtonMD).Clicked() {
				c.WriteClipboard(a.bot.docContent)
				a.Notify("已复制到剪贴板")
			}
			if a.bot.docEditable {
				if cds.IconAction(c, pal, "save", "保存", cds.ButtonPrimary, cds.ButtonMD).Clicked() {
					if a.bot.docPath == "" {
						a.bot.docErr = "文档路径不可用"
						return
					}
					if err := os.MkdirAll(filepath.Dir(a.bot.docPath), 0o700); err != nil {
						a.bot.docErr = "创建目录失败：" + err.Error()
						return
					}
					var err error
					if a.bot.docPath == filepath.Join(a.deps.Dir, "USER.md") {
						err = a.saveGlobalInstructions(a.bot.docContent)
					} else {
						err = writeFileAtomic0600(a.bot.docPath, []byte(a.bot.docContent))
					}
					if err != nil {
						a.bot.docErr = "保存文档失败：" + err.Error()
						return
					}
					a.bot.docErr = ""
					a.bot.docOpen = false
					a.Notify("已保存文档：" + title)
					if a.bot.activeBaozi != "" {
						a.loadMemoryOverview(a.bot.activeBaozi)
						if a.bot.memSearched && strings.TrimSpace(a.bot.memQuery) != "" {
							a.runMemoryRecall(a.bot.activeBaozi)
						}
					}
				}
			}
			if cds.IconAction(c, pal, "close", "关闭", cds.ButtonGhost, cds.ButtonMD).Clicked() {
				a.bot.docOpen = false
			}
		})
	})
}

func (a *App) syncPersonaDraftFromActiveBaozi() {
	bz, ok := a.activeBaoziEntry()
	if !ok {
		a.bot.personaBaozi = ""
		a.bot.personaName = ""
		a.bot.personaText = ""
		a.bot.personaErr = ""
		return
	}
	a.bot.personaBaozi = bz.Spec.Slug
	a.bot.personaName = bz.Spec.Name
	if a.bot.personaName == "" {
		a.bot.personaName = bz.DisplayName
	}
	a.bot.personaAvatar = bz.Spec.Avatar
	a.bot.personaText = bz.Spec.Persona
	a.bot.personaErr = ""
}

func (a *App) savePersonaDrawer(bz botBaoziEntry) {
	name := strings.TrimSpace(a.bot.personaName)
	if name == "" {
		a.bot.personaErr = "包子名称不能为空"
		return
	}
	if a.bot.deletingBaozis[bz.Spec.Slug] {
		a.bot.personaErr = "当前包子正在删除中"
		return
	}
	for i := range a.bot.baozis {
		if a.bot.baozis[i].Spec.Slug != bz.Spec.Slug && a.bot.baozis[i].DisplayName == name {
			a.bot.personaErr = "已存在同名的包子，请换一个名称"
			return
		}
	}
	if bz.PersonaPath == "" {
		a.bot.personaErr = "未找到 persona.md，无法保存"
		return
	}
	updated := bz.Spec
	updated.Name = name
	updated.Avatar = a.bot.personaAvatar
	updated.Persona = a.bot.personaText

	content, err := tangma.FormatBaoziPersona(updated)
	if err != nil {
		a.bot.personaErr = "人设格式校验失败：" + err.Error()
		return
	}
	if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
		a.bot.personaErr = "保存人设失败：" + err.Error()
		return
	}
	a.bot.personaErr = ""
	if updated.Persona != bz.Spec.Persona {
		a.invalidateBotSessions(updated.Slug)
	}
	if a.deps.Tangma != nil && a.bot.activeTabID != "" {
		_ = a.deps.Tangma.RefreshSessionMemory(a.bot.activeTabID)
	}
	a.updateBaoziEntry(updated)
	a.syncPersonaDraftFromActiveBaozi()
	a.Notify("已保存人设「" + name + "」")
}

func (a *App) syncSettingsDraftFromActiveBaozi() {
	bz, ok := a.activeBaoziEntry()
	if !ok {
		a.bot.permBaozi = ""
		a.bot.permNewRoot = ""
		a.bot.permErr = ""
		return
	}
	a.bot.permBaozi = bz.Spec.Slug
	a.bot.permNewRoot = ""
	a.bot.permErr = ""
}

func (a *App) renderPermissionDrawerBody(c *ui.Context, pal cds.Palette) {
	bz, ok := a.activeBaoziEntry()
	if !ok {
		ui.Text(c, "请先选择一个包子。").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
		return
	}
	if a.bot.permBaozi != bz.Spec.Slug {
		a.syncSettingsDraftFromActiveBaozi()
	}

	if a.bot.permErr != "" {
		cds.BoundedStatusBanner(c, pal, a.bot.permErr, cds.ToneDanger, 100)
	}

	cds.SurfaceCard(c, pal, cds.RadiusPanel).FillWidth().Padding(cds.Space3).Gap(cds.Space2).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
			ui.Text(c, "工具权限模式").
				FontSize(cds.TextCaption).
				FontWeight(600).
				TextColor(pal.TextPrimary)
			cds.HelpTipButton(c, pal, "逐次确认：高风险工具调用前暂停并请求确认\n允许编辑：自动允许工作区内文件修改，其余命令询问\n全部允许：自动允许所有工具调用（仅限受控目录）")
		})

		modes := [3]struct {
			mode  indexdb.PermissionMode
			label string
		}{
			{indexdb.Ask, "逐次确认"},
			{indexdb.AcceptEdits, "允许编辑"},
			{indexdb.BypassPermissions, "全部允许"},
		}
		cds.SegmentedTrack(c, pal, func() {
			for _, m := range modes {
				if cds.SegmentedOption(c, pal, m.label, bz.Spec.PermissionMode == m.mode, false).Grow(1).MinWidth(0).Clicked() && bz.Spec.PermissionMode != m.mode {
					a.updateBaoziPermissionMode(bz, m.mode)
				}
			}
		}).FillWidth()
	})

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Text(c, "能力开关").
			FontSize(cds.TextCaption).
			FontWeight(600).
			TextColor(pal.TextPrimary)

		caps := bz.Spec.Capabilities
		webEnabled := caps.AllowWebAccess()
		shellEnabled := caps.AllowShellExec()
		localEnabled := caps.AllowLocalOpen()
		type capItem struct {
			key   string
			title string
			desc  string
			val   *bool
			apply func(bool)
		}
		capItems := []capItem{
			{"computer", "电脑操控", "允许截屏、键鼠模拟与桌面窗口操控", &caps.ComputerControl, func(v bool) { caps.ComputerControl = v }},
			{"web", "联网检索", "允许访问网页、抓取内容与在线检索", &webEnabled, func(v bool) { caps.DisableWebAccess = !v }},
			{"shell", "终端执行", "允许在工作区内运行本地终端命令", &shellEnabled, func(v bool) { caps.DisableShellExec = !v }},
			{"local", "外部打开", "允许调用系统默认应用打开文件或目录", &localEnabled, func(v bool) { caps.DisableLocalOpen = !v }},
		}
		cds.SettingsTableCard(c, pal, func() {
			for _, item := range capItems {
				it := item
				c.Key("cap:" + it.key)
				ui.Row(c).
					FillWidth().
					Padding(10, 0).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(cds.Space3).
					Children(func() {
						ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Text(c, it.title).
								FontSize(cds.TextCaption).
								FontWeight(500).
								TextColor(pal.TextPrimary).
								SingleLine()
							ui.Text(c, it.desc).
								FontSize(11).
								LineHeight(1.38).
								TextColor(pal.TextMuted)
						})
						if ui.Switch(c, it.val).Label(it.title + "开关").Changed() {
							it.apply(*it.val)
							a.updateBaoziCapabilities(bz, caps, it.title)
						}
					})
			}
		})
	})

	cds.SurfaceCard(c, pal, cds.RadiusPanel).FillWidth().Padding(cds.Space3).Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "工作区目录").
				FontSize(cds.TextCaption).
				FontWeight(600).
				TextColor(pal.TextPrimary)
			ui.Row(c).AlignItems(ui.Center).Gap(2).Children(func() {
				if a.deps.PickProjectDir != nil {
					if a.miniIconAction(c, pal, "folder", "选择目录", false).Clicked() {
						a.pickWorkspaceRootForBaozi(bz)
					}
				}
				if a.miniIconAction(c, pal, "plus", "手动输入路径", false).Clicked() {
					a.bot.permManualRootOpen = !a.bot.permManualRootOpen
				}
			})
		})

		if len(bz.Spec.WorkspaceRoots) == 0 {
			ui.Text(c, "尚未配置工作区目录").
				FontSize(cds.TextMicro).
				TextColor(pal.TextMuted)
		} else {
			for i, root := range bz.Spec.WorkspaceRoots {
				c.Key("root:" + strconv.Itoa(i))
				ui.Row(c).
					FillWidth().
					Padding(6, 8).
					Radius(cds.RadiusBtn).
					Background(pal.Surface0).
					Border(1, pal.Border).
					AlignItems(ui.Center).
					Gap(cds.Space2).
					Children(func() {
						cds.IconView(c, "folder", cds.IconSizeXS, pal.TextMuted)
						ui.Text(c, root).
							Font(cds.FontMono).
							FontSize(cds.TextMicro).
							TextColor(pal.TextPrimary).
							Grow(1).
							MinWidth(0).
							Selectable()
						if a.miniIconAction(c, pal, "x", "移除目录 "+root, true).Clicked() {
							a.removeBaoziWorkspaceRoot(bz, i)
						}
					})
			}
		}

		if a.bot.permManualRootOpen || a.bot.permNewRoot != "" {
			ui.Row(c).FillWidth().Gap(cds.Space2).AlignItems(ui.Center).Children(func() {
				var rootIn ui.Element
				ui.Row(c).
					Grow(1).
					MinWidth(0).
					Height(cds.ButtonHeightSM).
					PaddingX(8).
					AlignItems(ui.Center).
					Radius(cds.RadiusBtn).
					Background(pal.Surface0).
					Border(1, pal.Border).
					Children(func() {
						rootIn = ui.TextInputBase(c, &a.bot.permNewRoot).
							Label("新增工作区目录").
							Placeholder("输入目录绝对路径（回车添加）").
							PlaceholderColor(pal.TextMuted).
							Font(cds.FontMono).
							FontSize(cds.TextMicro).
							TextColor(pal.TextPrimary).
							Grow(1).
							FocusRing(false)
					})
				if a.miniIconAction(c, pal, "check", "添加目录", false).Clicked() || rootIn.Submitted() {
					a.addBaoziWorkspaceRoot(bz, a.bot.permNewRoot)
					if a.bot.permErr == "" {
						a.bot.permManualRootOpen = false
					}
				}
			})
		}
	})
}

func (a *App) renderBotTerminalCard(c *ui.Context, pal cds.Palette) {
	cwd := a.resolveTerminalCwd()
	if a.bot.termCwd != "" && cwd != "" && a.bot.termCwd != cwd && !a.bot.termLoading {
		a.startBotTerminal()
	}
	title := "本地终端"
	if cwd != "" {
		title = "终端 · " + a.projectDisplayName(cwd)
	}
	a.mu.RLock()
	headless := a.win == nil
	a.mu.RUnlock()

	ready := !a.bot.termLoading && a.bot.term != nil
	if ready {
		syncTerminalTheme(a.bot.term, pal, &a.bot.termTheme)
	}
	a.renderTerminalDockCardBody(
		c,
		pal,
		title,
		a.bot.termLoading,
		ready,
		a.bot.term,
		&a.bot.dockTerminalHandle,
		a.bot.termErr,
		headless,
		"终端需在桌面窗口中使用",
		func() {
			a.startBotTerminal()
			a.bot.dockTerminalHandle.Focus()
		},
		func() {
			a.bot.dockTerminal = false
			a.stopBotTerminal()
		},
	)
}

func (a *App) clearBotRecall() {
	a.bot.memRecallGen++
	a.bot.memSearching, a.bot.memSearched = false, false
	a.bot.memRecall = memory.RecallResult{}
	a.bot.memQuery, a.bot.memErr = "", ""
}

func (a *App) loadMemoryOverview(slug string) {
	if slug == "" || a.deps.Memory == nil || a.bot.deletingBaozis[slug] {
		return
	}
	scopeAll := a.bot.memScopeAll
	if a.bot.memBaozi != slug {
		a.clearBotRecall()
		a.bot.memSnapshot = memory.Snapshot{}
		a.bot.memAllDocs = nil
		a.bot.memTopics = nil
	}
	a.bot.memBaozi = slug
	a.bot.memScopeLoaded = scopeAll
	a.bot.memDirty = false
	a.bot.memLoading = true
	a.bot.memErr = ""
	a.bot.memOverviewGen++
	gen := a.bot.memOverviewGen
	a.bot.pendingBaozis[slug]++
	memSvc := a.deps.Memory
	root := a.baoziRootDir()
	type baoziRef struct {
		slug string
		name string
		dir  string
	}
	var refs []baoziRef
	if scopeAll {
		for _, bz := range a.bot.baozis {
			dir := ""
			if bz.PersonaPath != "" {
				dir = filepath.Dir(bz.PersonaPath)
			} else if root != "" {
				dir = filepath.Join(root, bz.Spec.Slug)
			}
			refs = append(refs, baoziRef{slug: bz.Spec.Slug, name: bz.DisplayName, dir: dir})
		}
	} else if root != "" {
		refs = append(refs, baoziRef{slug: slug, dir: filepath.Join(root, slug)})
	}

	readTopics := func(ref baoziRef) []botTopicFile {
		if ref.dir == "" {
			return nil
		}
		topicDir := filepath.Join(ref.dir, "topics")
		entries, readErr := os.ReadDir(topicDir)
		if readErr != nil {
			return nil
		}
		var out []botTopicFile
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") || isEpochMemoryFile(e.Name()) {
				continue
			}
			full := filepath.Join(topicDir, e.Name())
			data, fErr := os.ReadFile(full)
			if fErr != nil {
				continue
			}
			out = append(out, botTopicFile{
				BaoziSlug: ref.slug,
				BaoziName: ref.name,
				Path:      full,
				Name:      e.Name(),
				Content:   string(data),
			})
		}
		return out
	}

	go func() {
		sess, err := memSvc.StartSession(slug, memory.SessionKindBaozi, "main.jsonl")
		if err != nil {
			a.postBotUI(func() {
				a.bot.pendingBaozis[slug]--
				if a.bot.memOverviewGen != gen {
					return
				}
				a.bot.memLoading = false
				a.bot.memErr = "加载记忆快照失败：" + localizeBackendError(err)
			})
			return
		}
		snap := sess.FrozenSnapshot()
		stats, _ := memSvc.Stats(slug)
		changes, _ := memSvc.RecentChanges(slug, 6)
		var allDocs []botMemoryDoc
		var topics []botTopicFile
		for _, ref := range refs {
			if scopeAll && ref.dir != "" {
				memPath := filepath.Join(ref.dir, "MEMORY.md")
				content := ""
				if data, rErr := os.ReadFile(memPath); rErr == nil {
					content = string(data)
				}
				allDocs = append(allDocs, botMemoryDoc{
					BaoziSlug:   ref.slug,
					DisplayName: ref.name,
					Path:        memPath,
					Content:     content,
				})
			}
			topics = append(topics, readTopics(ref)...)
		}
		sort.Slice(topics, func(i, j int) bool {
			if topics[i].BaoziSlug != topics[j].BaoziSlug {
				return topics[i].BaoziSlug < topics[j].BaoziSlug
			}
			return topics[i].Name < topics[j].Name
		})

		a.postBotUI(func() {
			a.bot.pendingBaozis[slug]--
			if a.bot.memOverviewGen != gen {
				return
			}
			a.bot.memLoading = false
			a.bot.memSnapshot = snap
			a.bot.memStats = stats
			a.bot.memChanges = changes
			a.bot.memAllDocs = allDocs
			a.bot.memTopics = topics
		})
	}()
}

func (a *App) runMemoryRecall(slug string) {
	if slug == "" || a.deps.Memory == nil || a.bot.deletingBaozis[slug] {
		return
	}
	keyword := strings.TrimSpace(a.bot.memQuery)
	if keyword == "" {
		a.bot.memErr = "请输入检索关键词"
		return
	}
	scope := memory.ScopeCurrentBaozi
	if a.bot.memScopeAll {
		scope = memory.ScopeAll
	}

	a.bot.memSearching = true
	a.bot.memSearched = true
	a.bot.memErr = ""
	a.bot.memRecall = memory.RecallResult{}
	a.bot.memRecallGen++
	gen := a.bot.memRecallGen
	a.bot.pendingBaozis[slug]++
	memSvc := a.deps.Memory

	go func() {
		sess, err := memSvc.StartSession(slug, memory.SessionKindBaozi, "main.jsonl")
		if err != nil {
			a.postBotUI(func() {
				a.bot.pendingBaozis[slug]--
				if a.bot.memRecallGen != gen {
					return
				}
				a.bot.memSearching = false
				a.bot.memErr = "打开记忆会话失败：" + localizeBackendError(err)
			})
			return
		}
		res, recallErr := sess.Recall(context.Background(), memory.RecallRequest{
			Keyword: keyword,
			Scope:   scope,
			Limit:   20,
		})
		a.postBotUI(func() {
			a.bot.pendingBaozis[slug]--
			if a.bot.memRecallGen != gen {
				return
			}
			a.bot.memSearching = false
			if recallErr != nil {
				a.bot.memErr = "记忆检索失败：" + localizeBackendError(recallErr)
				return
			}
			a.bot.memRecall = res
		})
	}()
}

func (a *App) exportMemoryZIP(slug string) {
	if slug == "" || a.deps.Memory == nil || a.bot.memExporting || a.bot.deletingBaozis[slug] {
		return
	}
	if a.deps.PickSavePath == nil {
		a.Notify("当前环境不支持文件保存对话框")
		return
	}
	a.bot.memExporting = true
	memSvc := a.deps.Memory
	pick := a.deps.PickSavePath
	defaultName := fmt.Sprintf("糖包记忆-%s.zip", slug)

	go func() {
		savePath, err := pick(defaultName)
		if err != nil {
			a.postBotUI(func() {
				a.bot.memExporting = false
				a.Notify("选择导出路径失败：" + err.Error())
			})
			return
		}
		savePath = strings.TrimSpace(savePath)
		if savePath == "" {
			a.postBotUI(func() {
				a.bot.memExporting = false
			})
			return
		}

		err = writeBotFileAtomic(savePath, func(w io.Writer) error {
			return memSvc.ExportZIP(w, slug)
		})
		a.postBotUI(func() {
			a.bot.memExporting = false
			if err != nil {
				a.Notify("导出记忆压缩包失败：" + localizeBackendError(err))
				return
			}
			a.Notify("已导出记忆包：" + filepath.Base(savePath))
		})
	}()
}

func (a *App) updateBaoziCapabilities(bz botBaoziEntry, caps tangma.BaoziCapabilities, label string) {
	if bz.PersonaPath == "" {
		a.bot.permErr = "未找到 persona.md，无法保存能力配置"
		return
	}
	updated := bz.Spec
	updated.Capabilities = caps
	content, err := tangma.FormatBaoziPersona(updated)
	if err != nil {
		a.bot.permErr = "能力配置校验失败：" + err.Error()
		return
	}
	if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
		a.bot.permErr = "写入 persona.md 失败：" + err.Error()
		return
	}
	a.bot.permErr = ""
	a.updateBaoziEntry(updated)
	a.Notify("已更新能力开关：" + label)
}

func (a *App) updateBaoziPermissionMode(bz botBaoziEntry, mode indexdb.PermissionMode) {
	updated := bz.Spec
	updated.PermissionMode = mode
	content, err := tangma.FormatBaoziPersona(updated)
	if err != nil {
		a.bot.permErr = "权限模式校验失败：" + err.Error()
		return
	}
	if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
		a.bot.permErr = "写入 persona.md 失败：" + err.Error()
		return
	}
	a.bot.permErr = ""
	if err := a.applyBotPermissionMode(bz.Spec.Slug, mode); err != nil {
		a.bot.permErr = "已保存人设，但同步权限失败：" + localizeBackendError(err)
	}
	a.updateBaoziEntry(updated)
	if a.bot.permErr == "" {
		a.Notify("已更新权限模式")
	}
}

func (a *App) applyBotPermissionMode(slug string, mode indexdb.PermissionMode) error {
	svc := a.deps.Tangma
	if svc == nil {
		return nil
	}
	if a.bot.activeTabID != "" && svc.HasSession(a.bot.activeTabID) {
		if err := svc.SetPermissionMode(a.bot.activeTabID, string(mode)); err != nil || svc.Deps.Index != nil {
			return err
		}
	}
	if svc.Deps.Index != nil {
		grant, err := svc.Deps.Index.GetGrant(context.Background(), slug)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // With no stored grant, the engine reads the persona default.
		}
		if err != nil {
			return err
		}
		grant.Mode = mode
		return svc.SetBaoziGrant(slug, grant)
	}
	prefix := "baozi:" + slug + ":"
	for _, tabID := range svc.Tabs() {
		if tabID != a.bot.activeTabID && strings.HasPrefix(tabID, prefix) {
			if err := svc.SetPermissionMode(tabID, string(mode)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) addBaoziWorkspaceRoot(bz botBaoziEntry, rawPath string) {
	cleaned := strings.TrimSpace(rawPath)
	if cleaned == "" {
		a.bot.permErr = "请输入目录路径"
		return
	}
	cleaned = filepath.Clean(cleaned)
	if !filepath.IsAbs(cleaned) {
		a.bot.permErr = "请输入目录的绝对路径"
		return
	}
	if info, err := os.Stat(cleaned); err != nil || !info.IsDir() {
		a.bot.permErr = "请选择一个已存在的工作区目录"
		return
	}
	for _, existing := range bz.Spec.WorkspaceRoots {
		if strings.EqualFold(filepath.Clean(existing), cleaned) {
			a.bot.permErr = "该工作区目录已存在"
			return
		}
	}
	updated := bz.Spec
	updated.WorkspaceRoots = append(append([]string(nil), bz.Spec.WorkspaceRoots...), cleaned)
	content, err := tangma.FormatBaoziPersona(updated)
	if err != nil {
		a.bot.permErr = "工作区路径校验失败：" + err.Error()
		return
	}
	if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
		a.bot.permErr = "写入 persona.md 失败：" + err.Error()
		return
	}
	a.bot.permNewRoot = ""
	a.bot.permErr = ""
	a.bot.invalidateDiffCheck()
	a.invalidateBotSessions(bz.Spec.Slug)
	a.updateBaoziEntry(updated)
	a.Notify("已添加工作区目录")
}

func (a *App) pickWorkspaceRootForBaozi(bz botBaoziEntry) {
	if a.deps.PickProjectDir == nil {
		return
	}
	pick := a.deps.PickProjectDir
	slug := bz.Spec.Slug
	go func() {
		dir, err := pick()
		a.postBotUI(func() {
			if err != nil {
				a.bot.permErr = "选择目录失败：" + err.Error()
				return
			}
			dir = strings.TrimSpace(dir)
			if dir == "" {
				return
			}
			if cur, ok := a.activeBaoziEntry(); ok && cur.Spec.Slug == slug {
				a.addBaoziWorkspaceRoot(cur, dir)
			}
		})
	}()
}

func (a *App) removeBaoziWorkspaceRoot(bz botBaoziEntry, idx int) {
	if idx < 0 || idx >= len(bz.Spec.WorkspaceRoots) {
		return
	}
	updated := bz.Spec
	roots := make([]string, 0, len(bz.Spec.WorkspaceRoots)-1)
	roots = append(roots, bz.Spec.WorkspaceRoots[:idx]...)
	roots = append(roots, bz.Spec.WorkspaceRoots[idx+1:]...)
	updated.WorkspaceRoots = roots
	content, err := tangma.FormatBaoziPersona(updated)
	if err != nil {
		a.bot.permErr = "保存工作区目录失败：" + err.Error()
		return
	}
	if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
		a.bot.permErr = "写入 persona.md 失败：" + err.Error()
		return
	}
	a.bot.permErr = ""
	a.bot.invalidateDiffCheck()
	a.invalidateBotSessions(bz.Spec.Slug)
	a.updateBaoziEntry(updated)
	a.Notify("已移除工作区目录")
}

func (a *App) resolveTerminalCwd() string {
	slug := a.bot.activeBaozi
	room, groupActive := a.activeBotGroup()
	if groupActive {
		if wd := strings.TrimSpace(room.WorkingDir); wd != "" {
			if info, err := os.Stat(wd); err == nil && info.IsDir() {
				return wd
			}
		}
		slug = room.AdminID
	}
	for _, bz := range a.bot.baozis {
		if bz.Spec.Slug != slug {
			continue
		}
		for _, r := range bz.Spec.WorkspaceRoots {
			if !filepath.IsAbs(r) {
				r = filepath.Join(filepath.Dir(bz.PersonaPath), r)
			}
			if info, err := os.Stat(r); err == nil && info.IsDir() {
				return r
			}
		}
		break
	}
	if groupActive {
		return ""
	}
	if d := strings.TrimSpace(a.deps.Dir); d != "" {
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			return d
		}
	}
	if d := a.baoziRootDir(); d != "" && a.bot.activeBaozi != "" {
		return filepath.Join(d, a.bot.activeBaozi)
	}
	return ""
}

func (a *App) startBotTerminal() {
	a.stopBotTerminal()
	a.mu.RLock()
	win := a.win
	closed := a.closed
	a.mu.RUnlock()
	if win == nil || closed {
		return
	}
	cwd := a.resolveTerminalCwd()
	if cwd == "" {
		a.bot.termErr = "未找到可用的终端工作目录，请先配置工作区目录。"
		return
	}
	gen := a.bot.termGen
	a.bot.termCwd = cwd
	a.bot.termLoading = true
	a.bot.termErr = ""
	isDark := a.effectiveDark()
	accent := a.accentColorValue()
	lightTheme, darkTheme := terminalThemePair(accent)
	env := terminalThemeEnv(isDark)
	go func() {
		term, err := myterminal.New(myterminal.Options{
			Dir:       cwd,
			Env:       env,
			Font:      myterminal.Font{Family: cds.FontMono, Size: cds.TextCaption},
			Theme:     lightTheme,
			DarkTheme: darkTheme,
			Cursor:    myterminal.CursorBar,
		})
		a.mu.RLock()
		closed := a.closed
		a.mu.RUnlock()
		if closed {
			if term != nil {
				_ = term.Close()
			}
			return
		}
		win.Update(func() {
			a.mu.RLock()
			closed := a.closed
			a.mu.RUnlock()
			if closed || a.bot.termGen != gen {
				if term != nil {
					_ = term.Close()
				}
				return
			}
			a.bot.termLoading = false
			if err != nil {
				a.bot.termErr = "Ghostty/终端库不可用：" + err.Error()
			} else {
				if isDark {
					term.UseTheme(darkTheme)
					a.bot.termTheme = newTerminalThemeStamp(cds.DarkPaletteWithAccent(accent))
				} else {
					term.UseTheme(lightTheme)
					a.bot.termTheme = newTerminalThemeStamp(cds.LightPaletteWithAccent(accent))
				}
				a.bot.term = term
			}
			win.Invalidate()
		})
	}()
}

func (a *App) stopBotTerminal() {
	a.bot.dockTerminalHandle.CancelFocus()
	a.bot.termGen++
	a.bot.termLoading = false
	a.bot.termTheme = terminalThemeStamp{}
	a.bot.termErr = ""
	a.bot.termCwd = ""
	if term := a.bot.term; term != nil {
		a.bot.term = nil
		if a.win == nil {
			_ = term.Close()
		} else {
			go func(t *myterminal.Terminal) { _ = t.Close() }(term)
		}
	}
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
