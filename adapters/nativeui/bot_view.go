package nativeui

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/provider"
	"time"
)

// --- Initialization & UI-thread marshaling ---

func (a *App) ensureBotInit() {
	if a.bot.initialized {
		return
	}
	a.bot.initialized = true
	if a.deps.LoadSettings != nil {
		if cfg, err := a.deps.LoadSettings(); err == nil {
			a.settings.defaultModel, _ = cfg[provider.DefaultModelSetting].(string)
			a.settingsInitVision(cfg)
			if rawEffort, ok := cfg["bot.reasoningEffort"].(string); ok {
				a.bot.reasoningEffort = normalizeBotReasoningEffort(rawEffort)
			}
			if rawShow, ok := cfg["bot.showProcess"].(bool); ok {
				a.bot.showProcess = rawShow
			}
		}
	}
	if a.deps.Tangma != nil {
		a.deps.Tangma.SetReasoningEffort(a.bot.reasoningEffort)
	}
	a.bot.chatsBySlug = make(map[string][]botChatEntry)
	a.bot.deletingCompanions = make(map[string]bool)
	a.bot.pendingCompanions = make(map[string]int)
	a.bot.threads = make(map[string]*botThread)
	if a.bot.drawerPercent <= 0 || a.bot.drawerPercent >= 100 {
		a.bot.drawerPercent = 30
	}
	a.bot.drawerMainPct = 100 - a.bot.drawerPercent
	a.bot.dockSplitPercent = dockDefaultVertSplitPct
	a.bot.files.ensureInit()
	a.bot.mdOpts = &markdown.Options{
		Reveal:    &markdown.Reveal{Unit: markdown.ByWord},
		OnLink:    a.openMarkdownLink,
		LoadImage: a.loadBotMarkdownImage,
		Block:     a.renderBotMarkdownBlock,
		CodeBlock: a.renderBotCodeBlock,
	}

	a.AddEventHandler(a.onBotEvent)
	a.AddCommandHandler(a.onBotCommand)
	a.AddCloser(a.closeBotView)

	a.refreshProviders()
	a.reloadCompanions()
}

func (a *App) closeBotView() {
	a.stopBotTerminal()
}

func (a *App) hasLiveWindow() bool {
	a.mu.RLock()
	hasWin := a.win != nil && !a.closed
	a.mu.RUnlock()
	return hasWin
}

// postBotUI delivers background goroutine mutations onto the UI thread when a
// live window is attached, or into a mutex-protected queue drained at frame
// boundaries in headless mode so concurrent goroutines never race with View.
func (a *App) postBotUI(fn func()) bool {
	if fn == nil {
		return false
	}
	a.mu.RLock()
	hasWin := a.win != nil
	closed := a.closed
	a.mu.RUnlock()
	if closed {
		return false
	}
	if hasWin {
		a.runOnUI(fn)
		return true
	}
	a.bot.pendingMu.Lock()
	a.bot.pendingUI = append(a.bot.pendingUI, fn)
	a.bot.pendingMu.Unlock()
	return true
}

func (a *App) drainBotUI() {
	a.bot.pendingMu.Lock()
	if len(a.bot.pendingUI) == 0 {
		a.bot.pendingMu.Unlock()
		return
	}
	fns := a.bot.pendingUI
	a.bot.pendingUI = nil
	a.bot.pendingMu.Unlock()
	for _, fn := range fns {
		if fn != nil {
			fn()
		}
	}
}

// --- Shell contract methods ---

func (a *App) botTopbarTitle() string {
	a.ensureBotInit()
	bz, ok := a.activeCompanionEntry()
	if !ok {
		return "糖包"
	}
	if ch, ok := a.activeChatEntry(); ok && ch.Title != "" {
		return bz.DisplayName + " · " + ch.Title
	}
	return bz.DisplayName
}

func (a *App) botTopbarStatus(c *ui.Context) {
	a.ensureBotInit()
	c.OnShortcut(0, ui.KeyEscape, func() {
		if a.shortcutsOpen || a.commandOpen || a.settingsOpen {
			return
		}
		if a.bot.ade.panelOpen {
			a.bot.ade.panelOpen = false
			return
		}
		if a.bot.modelMenuOpen || a.bot.drawerModelMenuOpen {
			a.bot.modelMenuOpen = false
			a.bot.drawerModelMenuOpen = false
			return
		}
		if a.bot.drawer != botDrawerNone || a.bot.dockTerminal || a.bot.dockFiles {
			a.closeBotDrawer()
		}
	})
	pal, _, _ := a.resolvePalette(c)
	winW, _ := c.Size()
	compact := winW > 0 && winW < 1450

	bz, hasCompanion := a.activeCompanionEntry()
	thread := a.activeThread()
	running := thread != nil && thread.running

	if running {
		phase, toolName := a.resolveBotRunPhase(thread)
		if a.bot.showProcess {
			cds.RunStatusCapsule(c, pal, phase, "")
			if toolName != "" && !compact {
				cds.ChipWithIcon(c, pal, "terminal", toolName, cds.ToneNeutral).MaxWidth(130).Clip()
			}
		} else {
			detail := a.resolveBotWaitingLabel(thread)
			if phase == cds.RunPhasePending {
				detail = ""
			}
			cds.RunStatusCapsule(c, pal, phase, detail)
		}
	}

	if hasCompanion {
		a.renderTopbarModelChip(c, pal, bz, thread, running)
	}

	if thread != nil {
		if thread.contextWindow <= 0 {
			thread.contextWindow = a.resolveThreadContextWindow(thread.tabID)
		}
		if thread.contextTokens == 0 && len(thread.messages) > 0 {
			thread.contextTokens = estimateBotMessages(thread.messages, thread.contextWindow)
		}
		if botThreadHasUsage(thread) {
			stats := cds.ContextStats{
				AutoCompactThreshold: a.autoCompactThreshold(),
				Used:                 thread.contextTokens,
				Window:               thread.contextWindow,
				HasContextData:       thread.contextWindow > 0,
				InputTokens:          thread.inputTokens,
				CacheReadTokens:      thread.cacheReadTokens,
				CacheWriteTokens:     thread.cacheWriteTokens,
				LastInputTokens:      thread.lastInputTokens,
				LastCacheReadTokens:  thread.lastCacheReadTokens,
				LastCacheWriteTokens: thread.lastCacheWriteTokens,
				HasLastCacheData:     thread.hasLastCache,
				TurnTokens:           thread.turnTokens,
				HasUsageData:         thread.turnTokens > 0,
				HasCacheData:         thread.inputTokens+thread.cacheReadTokens+thread.cacheWriteTokens > 0,
				CompactCount:         thread.compactCount,
			}
			c.Key("topbar-stats:" + thread.tabID)
			cds.TopbarStatsBar(c, pal, stats, a.topbarToggles())
		}
	}

	statusKind := cds.StatusReady
	switch {
	case running:
		statusKind = cds.StatusRunning
	case thread != nil && thread.lastError != "":
		statusKind = cds.StatusError
	}
	c.Key("bot-topbar-status-dot")
	cds.StatusDot(c, pal, statusKind)

	if a.bot.activeCompanion == "" {
		return
	}

	soulActive := a.isBotInspectorDrawerOpen()
	c.Key("bot-topbar-inspector")
	if cds.IconButton(c, pal, soulIconName(), "伙伴详情", soulActive).Clicked() {
		a.toggleSoulMemoryDrawer()
	}
	c.Key("bot-topbar-tools")
	a.botWorkspaceTools(c, pal)
}

func botThreadHasUsage(th *botThread) bool {
	if th == nil {
		return false
	}
	return th.contextTokens > 0 || th.turnTokens > 0 || th.inputTokens > 0 || th.cacheReadTokens > 0 || th.cacheWriteTokens > 0
}

func (a *App) botWorkspaceTools(c *ui.Context, pal cds.Palette) {
	ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Label("工作区工具栏").Children(func() {
		a.renderBotTopbarDiffButton(c, pal)
		ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Shrink(0).Children(func() {
			if cds.IconButton(c, pal, "terminal", "终端", a.bot.dockTerminal).Clicked() {
				a.toggleBotTerminal()
			}
			if cds.IconButton(c, pal, "folder", "文件", a.bot.dockFiles).Clicked() {
				a.toggleBotFiles()
			}
		})
	})
}

// --- Main Workspace ---

func resolveProcessOpen[K comparable](overrides map[K]bool, key K, live bool) bool {
	if overrides != nil {
		if v, ok := overrides[key]; ok {
			return v
		}
	}
	return live
}

func (a *App) botMain(c *ui.Context) {
	a.ensureBotInit()
	c.OnShortcut(0, ui.KeyEscape, func() {
		if a.shortcutsOpen || a.commandOpen || a.settingsOpen {
			return
		}
		if a.bot.ade.panelOpen {
			a.bot.ade.panelOpen = false
			return
		}
		if a.bot.modelMenuOpen || a.bot.drawerModelMenuOpen {
			a.bot.modelMenuOpen = false
			a.bot.drawerModelMenuOpen = false
			return
		}
		if a.bot.drawer != botDrawerNone {
			a.closeBotDrawer()
		}
	})
	pal, _, _ := a.resolvePalette(c)
	winW, _ := c.Size()
	padX := cds.PagePadding
	if winW > 0 && winW < 760 {
		padX = cds.Space5
	}
	padX = a.chatPadX(padX)

	bz, hasCompanion := a.activeCompanionEntry()
	if !hasCompanion {
		cds.FloatingSheet(c, pal).
			Justify(ui.Center).
			AlignItems(ui.Center).
			Padding(padX).
			Gap(cds.Space3).
			Label("对话主区").
			Children(func() {
				a.chatColumn(c, func() {
					cds.EmptyState(c, pal, "还没有伙伴", "")
					ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
						if cds.IconAction(c, pal, "plus", "新建伙伴", cds.ButtonPrimary, cds.ButtonLG).Clicked() {
							a.openCreateCompanionModal()
						}
					})
				})
			})
		a.renderBotModals(c, pal)
		return
	}

	thread := a.activeThread()
	if thread == nil {
		a.renderBotWorkspaceWithDrawer(c, pal, winW, func() {
			if a.bot.hasMainOverlay(&a.bot.files) {
				a.renderBotDiffOrPreviewPane(c, pal)
				return
			}
			ui.Column(c).
				Fill().
				MinWidth(0).
				MinHeight(0).
				Justify(ui.Center).
				AlignItems(ui.Center).
				Padding(padX).
				Label("对话主区").
				Children(func() {
					a.chatColumn(c, func() {
						cds.EmptyState(c, pal, "未选择会话", "")
					})
				})
		})
		a.renderBotModals(c, pal)
		return
	}

	hasContent := len(thread.messages) > 0 ||
		thread.running ||
		thread.streamText != "" ||
		len(thread.pendingAsides) > 0 ||
		thread.streamReasoning != "" ||
		len(thread.streamTools) > 0 ||
		len(thread.liveApprovals) > 0 ||
		len(thread.streamWidgets) > 0

	a.renderBotWorkspaceWithDrawer(c, pal, winW, func() {
		if a.bot.hasMainOverlay(&a.bot.files) {
			a.renderBotDiffOrPreviewPane(c, pal)
			return
		}
		ui.Column(c).
			Fill().
			MinWidth(0).
			MinHeight(0).
			Label("对话主区").
			Children(func() {
				// Inline error or notice banners
				a.renderBotBanners(c, pal, thread, padX)

				// Optional active plan summary strip
				if a.bot.showProcess && len(thread.plan) > 0 {
					a.renderBotPlanBar(c, pal, thread.plan, padX)
				}

				if !hasContent {
					if thread.loading {
						ui.Column(c).
							FillWidth().
							Grow(1).
							MinHeight(0).
							Justify(ui.Center).
							AlignItems(ui.Center).
							Padding(cds.Space6, padX).
							Children(func() {
								ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
									cds.Spinner(c, pal, cds.IconSizeSM, pal.Brand)
									ui.Text(c, "正在加载对话记录…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
								})
							})
					} else {
						a.renderBotEmptyState(c, pal, bz, thread, padX, winW)
					}
				} else {
					rows := thread.renderRowsFor(a.bot.showProcess)
					a.bot.ade.frameWidgetOwners = computeBotThreadWidgetOwnership(rows, thread.messages, thread.streamWidgets)
					defer func() { a.bot.ade.frameWidgetOwners = nil }()
					thread.list.FollowEnd = true
					thread.list.Key = func(row int) any { return rows[row].key }
					if thread.pinToBottom {
						thread.list.ScrollToEnd()
						thread.pinToBottom = false
					}

					ui.List(c, &thread.list, len(rows), func(i int) {
						ui.Box(c).FillWidth().Padding(cds.Space2, padX).Children(func() {
							a.chatColumn(c, func() {
								a.renderBotRow(c, pal, bz.Spec.Slug, thread, rows, i)
							})
						})
					}).Grow(1).FillWidth().MinHeight(0)

					if len(rows) > 0 && !thread.list.AtEnd() {
						cds.JumpToLatest(c, pal, padX, func() {
							thread.pinToBottom = true
							thread.list.ScrollToEnd()
						})
					}

					// Bottom pinned composer
					ui.Column(c).
						FillWidth().
						Shrink(0).
						Padding(cds.Space2, padX, cds.Space4, padX).
						Children(func() {
							a.chatColumn(c, func() {
								a.renderBotComposer(c, pal, bz, thread, winW)
							})
						})
				}
			})
	})

	a.renderBotModals(c, pal)
}

func (a *App) renderBotEmptyState(c *ui.Context, pal cds.Palette, bz botCompanionEntry, thread *botThread, padX, winW float32) {
	ui.Column(c).
		FillWidth().
		Grow(1).
		MinHeight(0).
		Justify(ui.Center).
		AlignItems(ui.Center).
		Padding(cds.Space6, padX).
		Children(func() {
			a.chatColumn(c, func() {
				ui.Column(c).
					FillWidth().
					AlignItems(ui.Center).
					Gap(cds.Space6).
					Children(func() {
						ui.Column(c).
							AlignItems(ui.Center).
							Gap(cds.Space3).
							Children(func() {
								state := a.deriveBotThreadMascotState(thread)
								companionAvatarStateSized(c, pal, bz.Spec.Avatar, state, bz.Spec.Slug, bz.DisplayName, 60)
								greeting := "你好，我是" + bz.DisplayName
								ui.Text(c, greeting).
									Font(cds.FontSans).
									FontSize(cds.TextTitle).
									FontWeight(cds.UIWeight(cds.WeightSemibold)).
									TextColor(pal.TextPrimary).
									TextAlign(ui.Center)
							})

						if a.isProviderUnconfigured(bz.Spec) {
							a.renderUnconfiguredProviderNotice(c, pal)
						}

						a.renderBotComposer(c, pal, bz, thread, winW)
					})
			})
		})
}

func (a *App) renderBotBanners(c *ui.Context, pal cds.Palette, thread *botThread, padX float32) {
	if thread.lastError != "" {
		ui.Box(c).
			FillWidth().
			Shrink(0).
			Padding(cds.Space2, padX, 0, padX).
			Children(func() {
				a.chatColumn(c, func() {
					cds.ErrorBanner(c, pal, thread.lastError, func() {
						switch thread.lastErrAction {
						case "settings":
							if cds.IconButtonSized(c, pal, "settings", "前往设置", cds.ButtonHeightXS, false).Clicked() {
								a.openSettings()
							}
						case "workspace":
							if cds.IconButtonSized(c, pal, "folder", "配置工作区", cds.ButtonHeightXS, false).Clicked() {
								a.openBotDrawer(botDrawerPermissions)
							}
						}
					}, func() {
						thread.lastError = ""
						thread.lastErrAction = ""
					})
				})
			})
	}
	if thread.lastNotice != "" {
		ui.Box(c).
			FillWidth().
			Shrink(0).
			Padding(cds.Space2, padX, 0, padX).
			Children(func() {
				a.chatColumn(c, func() {
					ui.Row(c).
						FillWidth().
						Padding(cds.Space2, cds.Space3).
						Radius(cds.RadiusPanel).
						Background(pal.Surface1).
						Border(1, pal.Border).
						AlignItems(ui.Center).
						Gap(cds.Space2).
						Children(func() {
							cds.IconView(c, "chat", cds.IconSizeXS, pal.TextMuted)
							ui.Text(c, thread.lastNotice).
								FontSize(cds.TextCaption).
								TextColor(pal.TextSecondary).
								Grow(1).
								MinWidth(0)
							if a.miniIconAction(c, pal, "close", "关闭提示", false).Clicked() {
								thread.lastNotice = ""
							}
						})
				})
			})
	}
}

func (a *App) renderUnconfiguredProviderNotice(c *ui.Context, pal cds.Palette) {
	ui.Row(c).
		FillWidth().
		Padding(cds.Space2, cds.Space3).
		Radius(cds.RadiusPanel).
		Background(pal.WarningSubtle).
		Border(1, pal.Warning.Alpha(0.35)).
		AlignItems(ui.Center).
		Gap(cds.Space2).
		Wrap().
		Children(func() {
			cds.IconView(c, "warning", cds.IconSizeSM, pal.Warning)
			ui.Text(c, "尚未配置模型服务商").
				FontSize(cds.TextCaption).
				TextColor(pal.TextPrimary).
				Grow(1).
				MinWidth(0)
			if cds.IconButtonSized(c, pal, "settings", "前往设置", cds.ButtonHeightXS, false).Clicked() {
				a.openSettings()
			}
		})
}

func (a *App) renderBotPlanBar(c *ui.Context, pal cds.Palette, plan []botPlanItem, padX float32) {
	if len(plan) == 0 {
		return
	}
	entries := make([]cds.PlanEntry, 0, len(plan))
	for _, it := range plan {
		entries = append(entries, cds.PlanEntry{
			Text:   it.Text,
			Status: planStatusKind(it.Status),
		})
	}
	ui.Column(c).FillWidth().Shrink(0).Padding(cds.Space1, padX).Children(func() {
		a.chatColumn(c, func() {
			cds.PlanChecklist(c, pal, entries)
		})
	})
}

func (a *App) renderBotRow(c *ui.Context, pal cds.Palette, slug string, thread *botThread, rows []botRenderRow, rowIdx int) {
	a.bot.ade.frameRowIdx = rowIdx
	row := rows[rowIdx]
	switch row.kind {
	case botRowUser, botRowSystem:
		a.renderCommittedMessage(c, pal, slug, thread, &thread.messages[row.startIdx])
	case botRowADEAction:
		if row.startIdx >= 0 && row.startIdx < len(thread.messages) && thread.messages[row.startIdx].ADEAction != nil {
			a.renderADEActionNotice(c, pal, *thread.messages[row.startIdx].ADEAction)
		}
	case botRowAsideUser:
		if row.asideIdx >= 0 && row.asideIdx < len(thread.pendingAsides) {
			a.renderBotUserMessage(c, pal, slug, thread, &thread.pendingAsides[row.asideIdx].userMsg, false)
		}
	case botRowAsideReply:
		if row.asideIdx >= 0 && row.asideIdx < len(thread.pendingAsides) {
			aside := &thread.pendingAsides[row.asideIdx]
			isLastRow := rowIdx == len(rows)-1
			col := ui.Column(c).FillWidth().MinWidth(0).Gap(cds.Space1)
			hovered := col.Hovered()
			col.Children(func() {
				if strings.TrimSpace(aside.reply) != "" {
					cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
						a.chatMarkdownInBubble(c, pal, aside.reply, row.streaming)
					})
					if row.streaming {
						cds.TurnStatusRow(c, pal, cds.TurnStatus{
							Phase: cds.TurnPhaseResponding,
							Label: "正在生成回复…",
						})
					} else {
						a.renderBotTurnFooter(c, pal, aside.stop, false, aside.reply, false, isLastRow, hovered, nil, nil, nil)
					}
				} else if row.streaming {
					cds.TurnStatusRow(c, pal, cds.TurnStatus{
						Phase: cds.TurnPhaseWaiting,
						Label: "正在组织回复…",
					})
				}
			})
			if !row.streaming && strings.TrimSpace(aside.reply) != "" {
				col.ContextMenu(func(m *ui.Menu) {
					a.messageMenu(c, m, aside.reply)
				})
			}
		}
	case botRowAssistantTurn:
		a.renderAssistantTurn(c, pal, slug, thread, row, rowIdx == len(rows)-1)
	}
}

func (a *App) renderBotUserMessage(c *ui.Context, pal cds.Palette, slug string, thread *botThread, msg *botMessage, canBranch bool) {
	col := ui.Column(c).FillWidth().Gap(cds.Space1)
	hovered := col.Hovered()
	col.Children(func() {
		a.userBubbleWithAttachments(c, pal, msg.Content, msg.Attachments)
		if !thread.deleting && !thread.retracting {
			actionRow := ui.Row(c).
				FillWidth().
				Height(cds.ButtonHeightXS).
				Justify(ui.End).
				AlignItems(ui.Center).
				Gap(cds.Space1)
			if !hovered {
				actionRow.Opacity(0)
			}
			actionRow.Children(func() {
				if a.miniIconAction(c, pal, "copy", "复制消息", false).Clicked() {
					c.WriteClipboard(msg.Content)
					a.Notify("已复制到剪贴板")
				}
				if msg.MsgID != "" && a.miniIconAction(c, pal, "undo", "撤回并编辑", false).Clicked() {
					a.retractBotMessage(thread, msg.MsgID)
				}
				if canBranch && msg.MsgID != "" && !thread.running && thread.turnDone == nil && a.miniIconAction(c, pal, "branch", "从此分支", false).Clicked() {
					a.createSideChat(slug, thread.tabID, msg.MsgID)
				}
			})
		}
	})
}

func (a *App) renderCommittedMessage(c *ui.Context, pal cds.Palette, slug string, thread *botThread, msg *botMessage) {
	switch msg.Role {
	case "user":
		a.renderBotUserMessage(c, pal, slug, thread, msg, true)
	case "system":
		ui.Row(c).FillWidth().Justify(ui.Center).Padding(cds.Space1, 0).Children(func() {
			cds.Chip(c, pal, msg.Content, cds.ToneNeutral)
		})
	}
}

func (a *App) renderBotCodeBlock(c *ui.Context, b *markdown.CodeBlockView) {
	pal := a.bot.mdPal
	lang := strings.TrimSpace(b.Language)
	if lang == "" {
		lang = "text"
	}

	card := ui.Column(c).
		FillWidth().
		MinWidth(0).
		Radius(10).
		Background(pal.Surface0).
		Border(1, pal.Border).
		Clip()
	copiedUntil := ui.Local(card, "copiedUntil", func() time.Time { return time.Time{} })
	copied := !copiedUntil.IsZero() && time.Now().Before(*copiedUntil)

	card.Children(func() {
		// Distinct 32px header bar with monospace language tag and clean Copy action.
		ui.Row(c).
			FillWidth().
			Height(32).
			Padding(0, 10, 0, 12).
			Background(pal.Surface1).
			BorderWidth(0, 0, 1, 0).
			BorderColor(pal.Border).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(cds.Space2).
			Children(func() {
				ui.Text(c, lang).
					Font(cds.FontMono).
					FontSize(cds.TextMicro).
					FontWeight(500).
					TextColor(pal.TextMuted).
					SingleLine()

				copyText := "复制"
				copyIcon := "copy"
				copyColor := pal.TextMuted
				if copied {
					copyText = "已复制"
					copyIcon = "check"
					copyColor = pal.Success
				}
				btn := ui.ButtonBase(c).
					Height(22).
					Padding(0, 8).
					Radius(6).
					AlignItems(ui.Center).
					Gap(4).
					Label("复制代码").
					Tooltip("复制代码")
				cds.InteractiveCursor(btn)
				if btn.Pressed() {
					btn.Background(pal.SurfacePressed)
					if !copied {
						copyColor = pal.TextPrimary
					}
				} else if btn.Hovered() {
					btn.Background(pal.SurfaceHover)
					if !copied {
						copyColor = pal.TextPrimary
					}
				}
				btn.Transition(cds.ColorTransition(c)).Children(func() {
					cds.IconView(c, copyIcon, cds.IconSizeXS, copyColor)
					ui.Text(c, copyText).
						Font(cds.FontSans).
						FontSize(cds.TextMicro).
						FontWeight(500).
						TextColor(copyColor).
						SingleLine()
				})
				if btn.Clicked() {
					c.WriteClipboard(b.Code())
					*copiedUntil = time.Now().Add(1500 * time.Millisecond)
					a.Notify("已复制代码")
				}
			})

		ui.Box(c).
			FillWidth().
			MinWidth(0).
			Padding(12, 14).
			Children(func() {
				b.Body(c)
			})
	})
}

func (a *App) ensureBotMarkdownOpts(pal cds.Palette) *markdown.Options {
	a.bot.mdPal = pal
	if a.bot.mdOpts == nil {
		a.bot.mdOpts = &markdown.Options{
			Reveal:    &markdown.Reveal{Unit: markdown.ByWord},
			OnLink:    a.openMarkdownLink,
			LoadImage: a.loadBotMarkdownImage,
			Block:     a.renderBotMarkdownBlock,
			CodeBlock: a.renderBotCodeBlock,
		}
	} else {
		if a.bot.mdOpts.OnLink == nil {
			a.bot.mdOpts.OnLink = a.openMarkdownLink
		}
		if a.bot.mdOpts.LoadImage == nil {
			a.bot.mdOpts.LoadImage = a.loadBotMarkdownImage
		}
		if a.bot.mdOpts.Block == nil {
			a.bot.mdOpts.Block = a.renderBotMarkdownBlock
		}
		if a.bot.mdOpts.CodeBlock == nil {
			a.bot.mdOpts.CodeBlock = a.renderBotCodeBlock
		}
	}
	if !a.bot.mdThemed || a.bot.mdDarkMode != pal.Dark || a.bot.mdSurface != pal.Surface0 || a.bot.mdAccent != pal.Brand || a.bot.mdOpts.Theme == nil {
		a.bot.mdOpts.Theme = &markdown.Theme{
			FontSize:            15,
			CodeSize:            0.875,
			BlockSpacing:        0.85,
			ItemSpacing:         0.30,
			Font:                cds.FontSans,
			CodeFont:            cds.FontMono,
			LineHeight:          1.6,
			CodeLineHeight:      1.55,
			Text:                pal.TextPrimary,
			Muted:               pal.TextMuted,
			Link:                pal.AccentBlue,
			Strong:              pal.TextPrimary,
			StrongWeight:        cds.UIWeight(cds.WeightSemibold),
			Code:                pal.TextPrimary,
			CodeBackground:      pal.SurfaceHover,
			QuoteBar:            pal.BorderStrong,
			QuoteText:           pal.TextSecondary,
			Rule:                pal.Border,
			CodeBlockBackground: pal.Surface0,
			CodeBlockBorder:     pal.Border,
			CodeBlockRadius:     10,
			TableBorder:         pal.Border.Alpha(0.70),
			TableHeader:         pal.Surface0,
			TableStripe:         pal.Surface1.Alpha(0.55),
			TableCellPadding:    [2]float32{0.75, 0.50},
			Checkbox:            pal.Brand,
			Headings: [6]markdown.HeadingStyle{
				{Size: 1.42, Weight: cds.UIWeight(cds.WeightSemibold), Top: 1.15, Bottom: 0.42},
				{Size: 1.24, Weight: cds.UIWeight(cds.WeightSemibold), Top: 1.00, Bottom: 0.35},
				{Size: 1.10, Weight: cds.UIWeight(cds.WeightSemibold), Top: 0.80, Bottom: 0.25},
				{Size: 1.00, Weight: cds.UIWeight(cds.WeightSemibold), Top: 0.65, Bottom: 0.20},
				{Size: 1.00, Weight: cds.UIWeight(cds.WeightSemibold), Top: 0.60, Bottom: 0.20},
				{Size: 1.00, Weight: cds.UIWeight(cds.WeightSemibold), Top: 0.60, Bottom: 0.20},
			},
		}
		a.bot.mdDarkMode = pal.Dark
		a.bot.mdSurface = pal.Surface0
		a.bot.mdAccent = pal.Brand
		a.bot.mdThemed = true
	}
	return a.bot.mdOpts
}
