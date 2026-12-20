package nativeui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/events"
	"tangbao/internal/indexdb"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

// --- Left Sidebar (Direct Instance List + Inline Expanded Sessions) ---

const (
	sidebarCompanionCardHeight float32 = 54
	sidebarCompanionAvatarBox  float32 = 38
	sidebarCompanionAvatarSize float32 = 34
	sidebarCompanionTitleRowH  float32 = 22
	sidebarCompanionModelIcon  float32 = 15
	sidebarSessionRowHeight    float32 = 30
	sidebarMicroActionSize     float32 = 22
	sidebarActiveBarWidth      float32 = 3
	sidebarActiveBarHeight     float32 = 16
	companionModalHeroStage    float32 = 108
	companionModalHeroAvatar   float32 = 92
	companionModalHeroSprite   float32 = 84
	companionCreateModalWidth  float32 = 460
	companionEditModalWidth    float32 = 440
)

func (a *App) companionModelHints(bz botCompanionEntry) (display string, hints []string) {
	effProv, effModel := a.activeCompanionEffectiveProviderAndModel(bz)
	mod := strings.TrimSpace(effModel)
	if mod == "" {
		mod = strings.TrimSpace(bz.Spec.Model)
	}
	provName := strings.TrimSpace(effProv.Name)
	provID := strings.TrimSpace(effProv.ID)
	if mod != "" {
		hints = append(hints, mod)
	}
	if provName != "" {
		hints = append(hints, provName)
	}
	if provID != "" {
		hints = append(hints, provID)
	}
	short := mod
	if short == "" {
		short = "默认模型"
	} else if idx := strings.LastIndex(short, "/"); idx >= 0 && idx+1 < len(short) {
		short = short[idx+1:]
	}
	return short, hints
}

func (a *App) botSidebar(c *ui.Context) {
	a.ensureBotInit()
	pal, _, _ := a.resolvePalette(c)

	ui.Column(c).
		FillWidth().
		Grow(1).
		MinHeight(0).
		Padding(cds.Space1, cds.Space2, cds.Space2, cds.Space2).
		Gap(cds.Space1).
		Children(func() {
			companions := a.bot.companions
			ui.Row(c).
				FillWidth().
				Shrink(0).
				Padding(2, 4, 2, 8).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Text(c, "伙伴").
							Font(cds.FontSans).
							FontSize(cds.TextMicro).
							FontWeight(cds.WeightSemibold).
							TextColor(pal.TextMuted).
							SingleLine()
						ui.Text(c, fmt.Sprint(len(companions))).
							FontSize(cds.TextMicro).
							TextColor(pal.TextMuted).
							SingleLine()
					})
					if cds.IconButtonSized(c, pal, "plus", "新建伙伴", cds.ButtonHeightSM, false).Clicked() {
						a.openCreateCompanionModal()
					}
				})

			if len(companions) == 0 {
				ui.Box(c).FillWidth().Padding(cds.Space3, cds.Space2).Children(func() {
					ui.Text(c, "暂无伙伴").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
				})
				return
			}

			a.bot.companionList.Key = func(i int) any { return companions[i].Spec.Slug }
			if len(companions) > 1 {
				a.bot.companionList.Reorder = a.reorderCompanions
			} else {
				a.bot.companionList.Reorder = nil
			}
			ui.List(c, &a.bot.companionList, len(companions), func(i int) {
				bz := companions[i]
				slug := bz.Spec.Slug
				c.Key("companion:" + slug)
				ui.Column(c).FillWidth().Padding(1, 2, 2, 2).Gap(2).Children(func() {
					a.renderCompanionSidebarRow(c, pal, bz)
					if a.bot.activeCompanion == slug {
						a.renderCompanionSessionTree(c, pal, slug)
					}
				})
			}).FillWidth().Grow(1).MinHeight(0)
		})
}

func (a *App) renderCompanionSidebarRow(c *ui.Context, pal cds.Palette, bz botCompanionEntry) {
	slug := bz.Spec.Slug
	active := a.bot.activeCompanion == slug
	mascotState := a.deriveCompanionMascotState(slug)
	status := cds.StatusReady
	switch mascotState {
	case CompanionStateWorking, CompanionStateThinking, CompanionStateSearching:
		status = cds.StatusRunning
	case CompanionStateConfused:
		status = cds.StatusPending
	}
	preview := a.bot.lastMessageBySlug[slug]
	if preview == "" {
		preview = "暂无消息"
	}
	modelLabel, modelHints := a.companionModelHints(bz)

	card := ui.ButtonBase(c).
		FillWidth().
		Height(sidebarCompanionCardHeight).
		Padding(0, 8).
		Radius(10).
		Justify(ui.Start).
		AlignItems(ui.Center).
		Checked(active).
		Label(bz.DisplayName)
	cds.InteractiveCursor(card)
	hovered := card.Hovered()
	pressed := card.Pressed()
	bg, border := ui.Transparent, ui.Transparent
	weight := cds.WeightMedium
	switch {
	case active:
		bg, border, weight = pal.SheetBg, pal.SheetBorder, cds.WeightSemibold
	case pressed:
		bg = pal.SurfacePressed
	case hovered:
		bg = pal.SurfaceHover
	}
	card.Background(bg).Border(1, border).Transition(cds.ColorTransition(c)).FocusRing(true)
	if active {
		card.Shadow(0, 1, 3, 0, pal.ShadowSM)
	}

	actionClicked := false
	card.Children(func() {
		wrap := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Box(c).Size(sidebarCompanionAvatarBox, sidebarCompanionAvatarBox).Shrink(0).Center().Children(func() {
				companionAvatarAnimatedFrameless(c, pal, bz.Spec.Avatar, mascotState, slug, bz.DisplayName, sidebarCompanionAvatarBox, sidebarCompanionAvatarSize, hovered)
				if status == cds.StatusRunning || status == cds.StatusPending {
					_ = ui.Box(c).
						Absolute().
						Right(0).
						Bottom(0).
						Size(9, 9).
						Radius(5).
						Background(cds.StatusColor(pal, status)).
						Border(1.5, pal.CanvasBg)
				}
			})

			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Justify(ui.Center).Children(func() {
				// Fixed-height Row 1 keeps both the model logo and the subtle fork
				// side-chat action permanently stationary with zero hover-swapping.
				ui.Row(c).FillWidth().Height(sidebarCompanionTitleRowH).AlignItems(ui.Center).Gap(4).Children(func() {
					ui.Text(c, bz.DisplayName).
						Grow(1).
						MinWidth(0).
						Font(cds.FontSans).
						FontSize(cds.TextFootnote).
						FontWeight(cds.UIWeight(weight)).
						TextColor(pal.TextPrimary).
						SingleLine().
						Top(cds.OpticalTextOffset(cds.TextFootnote))
					ui.Row(c).Shrink(0).Height(sidebarCompanionTitleRowH).AlignItems(ui.Center).Gap(2).Children(func() {
						ui.Box(c).
							Size(sidebarCompanionTitleRowH, sidebarCompanionTitleRowH).
							Shrink(0).
							Center().
							Label("模型图标 " + bz.DisplayName).
							Tooltip("模型：" + modelLabel).
							Children(func() {
								cds.BrandIconWithFallback(c, pal, sidebarCompanionModelIcon, "model", pal.TextMuted, pal.TextPrimary, modelHints...)
							})
						if a.sidebarMicroAction(c, pal, "fork", "新建会话 "+bz.DisplayName, false).Tooltip("新建侧边会话").Clicked() {
							actionClicked = true
							a.selectCompanion(slug)
							a.createSideChat(slug, "", "")
						}
					})
				})
				ui.Text(c, preview).
					FillWidth().
					MinWidth(0).
					Font(cds.FontSans).
					FontSize(cds.TextMicro).
					TextColor(pal.TextMuted).
					SingleLine()
			})
		})
		cds.ApplyPressVisual(c, wrap, pressed)
	})

	card.ContextMenu(func(m *ui.Menu) {
		if m.Item("新建侧边会话").Chosen() {
			a.selectCompanion(slug)
			a.createSideChat(slug, "", "")
		}
		if m.Item("人设与记忆").Chosen() {
			a.selectCompanion(slug)
			a.openBotDrawer(botDrawerSoulMemory)
		}
		if m.Item("管理权限").Chosen() {
			a.selectCompanion(slug)
			a.openBotDrawer(botDrawerPermissions)
		}
		if !tangma.IsBuiltinCompanion(slug) && len(a.bot.companions) > 1 && m.Item("删除伙伴…").Chosen() {
			a.bot.deleteCompanionSlug, a.bot.deleteCompanionName, a.bot.deleteCompanionOpen = slug, bz.DisplayName, true
		}
		if m.Item("复制伙伴标识").Chosen() {
			c.WriteClipboard(slug)
		}
	})

	if card.Clicked() && !actionClicked {
		a.selectCompanion(slug)
	}
}

func (a *App) renderCompanionSessionTree(c *ui.Context, pal cds.Palette, slug string) {
	chats := a.bot.chatsBySlug[slug]
	if len(chats) == 0 {
		return
	}
	ui.Box(c).FillWidth().Padding(2, 2, 4, 18).Children(func() {
		ui.Column(c).
			FillWidth().
			MinWidth(0).
			Padding(2, 0, 2, 8).
			Gap(2).
			BorderWidth(0, 0, 0, 1.5).
			BorderColor(pal.Border.Alpha(0.75)).
			Transition(cds.EnterAccordion(c)).
			Children(func() {
				for _, ch := range chats {
					c.Key("chat:" + ch.TabID)
					a.renderChatSidebarRow(c, pal, ch)
				}
			})
	})
}

func botSidebarRow(c *ui.Context, pal cds.Palette, icon, title, subtitle string, avatar func(), active bool, status cds.StatusKind, selectRow func(), actions func()) ui.Element {
	_ = subtitle
	row := ui.ButtonBase(c).
		FillWidth().
		Height(sidebarSessionRowHeight).
		Padding(0, 8).
		Radius(cds.RadiusBtnSM).
		Justify(ui.Start).
		AlignItems(ui.Center).
		Checked(active).
		Label(title)
	cds.InteractiveCursor(row)
	hover := row.Hovered()
	pressed := row.Pressed()
	bg, border := ui.Transparent, ui.Transparent
	fg, glyph, weight := pal.TextSecondary, pal.TextMuted, cds.WeightRegular
	switch {
	case active:
		bg, border, fg, glyph, weight = pal.Surface2, pal.Border.Alpha(0.70), pal.TextPrimary, pal.Brand, cds.WeightMedium
	case pressed:
		bg, fg, glyph = pal.SurfacePressed, pal.TextPrimary, pal.TextPrimary
	case hover:
		bg, fg, glyph = pal.SurfaceHover, pal.TextPrimary, pal.TextPrimary
	}
	row.Background(bg).Border(1, border).Transition(cds.ColorTransition(c))
	row.FocusRing(true).Children(func() {
		if active {
			_ = ui.Box(c).
				Absolute().
				Left(2).
				Top((sidebarSessionRowHeight - sidebarActiveBarHeight) / 2).
				Size(sidebarActiveBarWidth, sidebarActiveBarHeight).
				Radius(cds.RadiusPill).
				Background(pal.Brand).
				Transition(cds.SlideMatch(c, "bot-sidebar-session-active"))
		}
		wrap := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
			if avatar != nil {
				avatar()
			} else {
				cds.IconView(c, icon, cds.IconSizeXS, glyph)
			}
			ui.Text(c, title).
				Grow(1).
				MinWidth(0).
				Font(cds.FontSans).
				FontSize(cds.TextCaption).
				FontWeight(cds.UIWeight(weight)).
				TextColor(fg).
				SingleLine().
				Top(cds.OpticalTextOffset(cds.TextCaption))
			if status == cds.StatusRunning || status == cds.StatusPending {
				cds.StatusIndicator(c, pal, status)
			}
			if hover && actions != nil {
				ui.Row(c).Shrink(0).Padding(0, 0, 0, 2).Gap(2).AlignItems(ui.Center).Children(actions)
			}
		})
		cds.ApplyPressVisual(c, wrap, pressed)
	})
	if row.Clicked() && selectRow != nil {
		selectRow()
	}
	return row
}

func (a *App) renderChatSidebarRow(c *ui.Context, pal cds.Palette, ch botChatEntry) {
	icon, meta := "chat", "主会话"
	if ch.Kind == events.SessionKindSide {
		icon, meta = "branch", "侧边分支"
	}
	status := cds.StatusReady
	if th := a.bot.threads[ch.TabID]; th != nil {
		if hasPendingApprovals(th) {
			status = cds.StatusPending
		} else if th.running {
			status = cds.StatusRunning
		}
	}
	botSidebarRow(c, pal, icon, ch.Title, meta, nil, a.bot.activeTabID == ch.TabID, status, func() { a.selectChat(ch.TabID) }, func() {
		if a.sidebarMicroAction(c, pal, "edit", "重命名会话 "+ch.Title, false).Clicked() {
			a.bot.renameChatTabID = ch.TabID
			a.bot.renameChatTitle = ch.Title
			a.bot.renameChatErr = ""
			a.bot.renameChatOpen = true
		}
		delLabel := "删除会话 " + ch.Title
		if ch.Kind == events.SessionKindMain {
			delLabel = "清空主会话 " + ch.Title
		}
		if a.sidebarMicroAction(c, pal, "trash", delLabel, true).Clicked() {
			a.bot.deleteChatTabID = ch.TabID
			a.bot.deleteChatTitle = ch.Title
			a.bot.deleteChatMain = ch.Kind == events.SessionKindMain
			a.bot.deleteChatOpen = true
		}
	}).ContextMenu(func(m *ui.Menu) {
		if m.Item("重命名会话").Chosen() {
			a.bot.renameChatTabID, a.bot.renameChatTitle, a.bot.renameChatErr, a.bot.renameChatOpen = ch.TabID, ch.Title, "", true
		}
		if m.Item("从此会话分支").Chosen() {
			a.selectChat(ch.TabID)
			th := a.activeThread()
			if th != nil {
				last := ""
				for i := len(th.messages) - 1; i >= 0; i-- {
					if id := th.messages[i].MsgID; id != "" {
						last = id
						break
					}
				}
				if last != "" {
					a.createSideChat(a.bot.activeCompanion, ch.TabID, last)
				} else if len(th.messages) == 0 {
					a.createSideChat(a.bot.activeCompanion, "", "")
				} else {
					a.Notify("会话记录缺少可分支的消息标识")
				}
			}
		}
		isMain := ch.Kind == events.SessionKindMain
		action := "删除会话…"
		if isMain {
			action = "清空主会话…"
		}
		if m.Item(action).Chosen() {
			a.bot.deleteChatTabID, a.bot.deleteChatTitle, a.bot.deleteChatMain, a.bot.deleteChatOpen = ch.TabID, ch.Title, isMain, true
		}
		if m.Item("复制会话名称").Chosen() {
			c.WriteClipboard(ch.Title)
		}
	})
}

func (a *App) miniIconAction(c *ui.Context, pal cds.Palette, icon, label string, danger bool) ui.Element {
	return a.sizedMiniIconAction(c, pal, icon, label, cds.ButtonHeightSM, danger)
}

func (a *App) sidebarMicroAction(c *ui.Context, pal cds.Palette, icon, label string, danger bool) ui.Element {
	return a.sizedMiniIconAction(c, pal, icon, label, sidebarMicroActionSize, danger)
}

func (a *App) sizedMiniIconAction(c *ui.Context, pal cds.Palette, icon, label string, size float32, danger bool) ui.Element {
	btn := ui.ButtonBase(c).
		Size(size, size).
		Radius(cds.RadiusBtnXS).
		Shrink(0).
		Center().
		Label(label).
		Tooltip(label)

	cds.InteractiveCursor(btn)
	pressed := btn.Pressed()
	bg := ui.Transparent
	fg := pal.TextMuted
	if pressed {
		if danger {
			bg = pal.DangerSubtle
			fg = pal.Danger
		} else {
			bg = pal.SurfacePressed
			fg = pal.TextPrimary
		}
	} else if btn.Hovered() {
		if danger {
			bg = pal.DangerSubtle
			fg = pal.Danger
		} else {
			bg = pal.SurfaceHover
			fg = pal.TextPrimary
		}
	}
	btn.Background(bg).Transition(cds.ColorTransition(c))
	btn.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			cds.IconView(c, icon, cds.IconSizeXS, fg)
		})
		cds.ApplyPressVisual(c, wrap, pressed)
	})
	return btn
}

// --- Modals (Create/Edit/Delete Companion, Rename/Delete Session, Model Menu) ---

// renderCompanionIdentityHeroAndPicker renders the shared top enlarged animated
// mascot stage, live display name / slug preview, and inline shape & color grid
// used by both Create Companion and Edit Companion modals.
func renderCompanionIdentityHeroAndPicker(
	c *ui.Context,
	pal cds.Palette,
	avatar *tangma.CompanionAvatar,
	state CompanionState,
	slug, name string,
) {
	previewName := strings.TrimSpace(name)
	if previewName == "" {
		previewName = "未命名伙伴"
	}
	previewSlug := strings.TrimSpace(slug)

	ui.Column(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
		stage := ui.Box(c).
			Size(companionModalHeroStage, companionModalHeroStage).
			Radius(companionModalHeroStage / 2).
			Background(pal.Surface0).
			Border(1, pal.Border.Alpha(0.75)).
			Center().
			Shrink(0).
			Label("伙伴形象预览")
		stage.Children(func() {
			companionAvatarAnimatedFrameless(
				c, pal, *avatar, state, previewSlug, previewName,
				companionModalHeroAvatar, companionModalHeroSprite, stage.Hovered(),
			)
		})
		ui.Column(c).FillWidth().AlignItems(ui.Center).Gap(2).Children(func() {
			ui.Text(c, previewName).
				Font(cds.FontSans).
				FontSize(cds.TextHeading).
				FontWeight(cds.UIWeight(cds.WeightSemibold)).
				TextColor(pal.TextPrimary).
				SingleLine()
			if previewSlug != "" {
				ui.Text(c, previewSlug).
					Font(cds.FontMono).
					FontSize(cds.TextMicro).
					TextColor(pal.TextMuted).
					SingleLine()
			}
		})
	})

	renderInlineAvatarPicker(c, pal, avatar)
}

func (a *App) openCreateCompanionModal() {
	a.bot.createAvatar = tangma.CompanionAvatar{}
	a.bot.createName = ""
	a.bot.createSlug = ""
	a.bot.createErr = ""
	a.bot.createModalOpen = true
}

func (a *App) renderBotModals(c *ui.Context, pal cds.Palette) {
	if a.bot.createModalOpen {
		_, winH := c.Size()
		cds.ModalShellSized(c, pal, &a.bot.createModalOpen, "新建伙伴", companionCreateModalWidth, 0, func() {
			bannerBudget := float32(0)
			if a.bot.createErr != "" {
				bannerBudget = 124
			}
			maxBody := float32(560)
			if winH > 0 {
				maxBody = max(160, winH-2*cds.Space6-128-bannerBudget)
			}
			var slugIn ui.Element
			ui.Scroll(c).FillWidth().MaxHeight(maxBody).Shrink(1).MinHeight(0).MinWidth(0).Gap(cds.Space3).Children(func() {
				renderCompanionIdentityHeroAndPicker(c, pal, &a.bot.createAvatar, CompanionStateIdle, a.bot.createSlug, a.bot.createName)
				a.renderModalInputField(c, pal, "伙伴名称", &a.bot.createName, "例如：研发搭档", false)
				slugIn = a.renderModalInputField(c, pal, "伙伴标识", &a.bot.createSlug, "例如：dev-helper（小写字母、数字、-、_）", true)
			})
			if a.bot.createErr != "" {
				cds.BoundedStatusBanner(c, pal, a.bot.createErr, cds.ToneDanger, 110)
			}

			ui.Row(c).FillWidth().Shrink(0).Justify(ui.End).Gap(cds.Space2).Margin(cds.Space2, 0, 0, 0).Children(func() {
				if cds.ButtonSized(c, pal, "取消", cds.ButtonSecondary, cds.ButtonMD).Clicked() {
					a.bot.createModalOpen = false
				}
				if cds.ButtonSized(c, pal, "创建伙伴", cds.ButtonPrimary, cds.ButtonMD).Clicked() || slugIn.Submitted() {
					a.submitCreateCompanion()
				}
			})
		})
	}

	if a.bot.deleteCompanionOpen {
		slug := a.bot.deleteCompanionSlug
		name := a.bot.deleteCompanionName
		cds.ConfirmDialog(
			c,
			pal,
			&a.bot.deleteCompanionOpen,
			"删除伙伴",
			fmt.Sprintf("确定删除伙伴「%s」（%s）及其所有本地会话与记忆文件吗？此操作无法撤销。", name, slug),
			"确认删除",
			"取消",
			true,
			func() {
				a.deleteCompanion(slug)
			},
		)
	}

	if a.bot.renameChatOpen {
		cds.ModalShellSized(c, pal, &a.bot.renameChatOpen, "重命名会话", 420, 0, func() {
			in := a.renderModalInputField(c, pal, "会话名称", &a.bot.renameChatTitle, "输入新的会话名称", false)
			if a.bot.renameChatErr != "" {
				cds.BoundedStatusBanner(c, pal, a.bot.renameChatErr, cds.ToneDanger, 110)
			}
			ui.Row(c).FillWidth().Shrink(0).Justify(ui.End).Gap(cds.Space2).Margin(cds.Space2, 0, 0, 0).Children(func() {
				if cds.IconAction(c, pal, "close", "取消", cds.ButtonSecondary, cds.ButtonMD).Clicked() {
					a.bot.renameChatOpen = false
				}
				if cds.IconAction(c, pal, "save", "保存", cds.ButtonPrimary, cds.ButtonMD).Clicked() || in.Submitted() {
					a.submitRenameChat()
				}
			})
		})
	}

	// 5. Delete / Clear Session confirmation
	if a.bot.deleteChatOpen {
		tabID := a.bot.deleteChatTabID
		title := a.bot.deleteChatTitle
		isMain := a.bot.deleteChatMain
		dialogTitle := "删除会话"
		dialogMsg := fmt.Sprintf("确定删除侧边会话「%s」吗？正在运行的任务会被停止，且聊天记录无法恢复。", title)
		confirmLbl := "确认删除"
		if isMain {
			dialogTitle = "清空主会话"
			dialogMsg = fmt.Sprintf("确定清空主会话「%s」的全部历史记录吗？正在运行的任务会被停止。", title)
			confirmLbl = "确认清空"
		}
		cds.ConfirmDialog(
			c,
			pal,
			&a.bot.deleteChatOpen,
			dialogTitle,
			dialogMsg,
			confirmLbl,
			"取消",
			true,
			func() {
				a.deleteOrClearChat(tabID, isMain)
			},
		)
	}

	a.renderBotDocModal(c, pal)
	a.renderBotImageLightbox(c, pal)
}

func (a *App) renderModalInputField(c *ui.Context, pal cds.Palette, label string, value *string, placeholder string, mono bool) ui.Element {
	var in ui.Element
	c.Key("field:" + label)
	ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
		ui.Text(c, label).
			FontSize(cds.TextCaption).
			FontWeight(500).
			TextColor(pal.TextSecondary)
		ui.Row(c).
			FillWidth().
			Height(cds.ButtonHeightMD).
			PaddingX(10).
			AlignItems(ui.Center).
			Radius(cds.RadiusBtn).
			Background(pal.Surface2).
			Border(1, pal.Border).
			Children(func() {
				in = ui.TextInputBase(c, value).
					Label(label).
					Placeholder(placeholder).
					PlaceholderColor(pal.TextMuted).
					FontSize(cds.TextFootnote).
					TextColor(pal.TextPrimary).
					Grow(1).
					FocusRing(false)
				if mono {
					in.Font(cds.FontMono).FontSize(cds.TextCode)
				}
			})
	})
	return in
}

// --- Companion & Session List Management ---

// A successful edit changes one profile. Its slug, order, and chat journals
// are independent of its display name, model, and permissions.
func (a *App) updateCompanionEntry(spec tangma.CompanionSpec) {
	for i := range a.bot.companions {
		entry := &a.bot.companions[i]
		if entry.Spec.Slug == spec.Slug {
			entry.Spec = spec
			entry.DisplayName = strings.TrimSpace(spec.Name)
			if entry.DisplayName == "" {
				entry.DisplayName = spec.Slug
			}
			return
		}
	}
}

func (a *App) reloadCompanions() {
	root := a.companionRootDir()
	list := make([]botCompanionEntry, 0, 4)
	hasBuiltin := false

	if root != "" {
		matches, err := filepath.Glob(filepath.Join(root, "*", "persona.md"))
		if err == nil {
			for _, p := range matches {
				slug := filepath.Base(filepath.Dir(p))
				raw, readErr := os.ReadFile(p)
				if readErr != nil {
					continue
				}
				spec, parseErr := tangma.LoadCompanionSpec(slug, string(raw))
				if parseErr != nil {
					continue
				}
				name := strings.TrimSpace(spec.Name)
				if name == "" {
					name = spec.Slug
				}
				if tangma.IsBuiltinCompanion(spec.Slug) {
					hasBuiltin = true
				}
				list = append(list, botCompanionEntry{
					Spec:        spec,
					DisplayName: name,
					PersonaPath: p,
				})
			}
		}

		if !hasBuiltin {
			builtinSpec := tangma.CompanionSpec{
				Slug:           "tangbao",
				Name:           "糖包",
				PermissionMode: indexdb.Ask,
			}
			personaPath := filepath.Join(root, builtinSpec.Slug, "persona.md")
			if content, serErr := tangma.FormatCompanionPersona(builtinSpec); serErr == nil {
				if writeErr := writeFileAtomic0600(personaPath, []byte(content)); writeErr == nil {
					list = append(list, botCompanionEntry{
						Spec:        builtinSpec,
						DisplayName: builtinSpec.Name,
						PersonaPath: personaPath,
					})
					hasBuiltin = true
				}
			}
		}
	}

	if len(list) == 0 {
		list = append(list, botCompanionEntry{
			Spec: tangma.CompanionSpec{
				Slug:           "tangbao",
				Name:           "糖包",
				PermissionMode: indexdb.Ask,
			},
			DisplayName: "糖包",
		})
	}

	sort.Slice(list, func(i, j int) bool {
		bi := tangma.IsBuiltinCompanion(list[i].Spec.Slug)
		bj := tangma.IsBuiltinCompanion(list[j].Spec.Slug)
		if bi != bj {
			return bi
		}
		return list[i].Spec.Slug < list[j].Spec.Slug
	})
	a.bot.companions = list
	a.invalidateSkillCaches()
	a.applyCompanionOrder()

	foundActive := false
	for _, bz := range a.bot.companions {
		if bz.Spec.Slug == a.bot.activeCompanion {
			foundActive = true
			break
		}
	}
	if !foundActive {
		firstSlug := a.bot.companions[0].Spec.Slug
		a.selectCompanion(firstSlug)
		for _, bz := range a.bot.companions {
			if bz.Spec.Slug != firstSlug {
				a.refreshCompanionLastMessage(bz.Spec.Slug)
			}
		}
		return
	}
	for _, bz := range a.bot.companions {
		a.refreshCompanionLastMessage(bz.Spec.Slug)
	}
	a.reloadChatsForCompanion(a.bot.activeCompanion)
}

func sortByKeyOrder[T any](items []T, order []string, key func(T) string) {
	if len(items) < 2 || len(order) == 0 {
		return
	}
	rank := make(map[string]int, len(order))
	for i, k := range order {
		if _, exists := rank[k]; !exists {
			rank[k] = i
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		ri, oki := rank[key(items[i])]
		rj, okj := rank[key(items[j])]
		if oki != okj {
			return oki
		}
		if oki {
			return ri < rj
		}
		return false
	})
}

func reorderItems[T any](items []T, movedRows []int, to int) []T {
	if len(items) < 2 || len(movedRows) == 0 {
		return items
	}
	moved := make([]T, 0, len(movedRows))
	for _, r := range movedRows {
		if r >= 0 && r < len(items) {
			moved = append(moved, items[r])
		}
	}
	if len(moved) == 0 {
		return items
	}
	rest := make([]T, 0, len(items)-len(moved))
	at := 0
	for i, it := range items {
		if i == to {
			at = len(rest)
		}
		if !slices.Contains(movedRows, i) {
			rest = append(rest, it)
		}
	}
	if to >= len(items) {
		at = len(rest)
	}
	return slices.Insert(rest, at, moved...)
}

func (a *App) applyCompanionOrder() {
	sortByKeyOrder(a.bot.companions, a.bot.companionOrder, func(b botCompanionEntry) string {
		return b.Spec.Slug
	})
}

func (a *App) reorderCompanions(rows []int, to int) {
	a.bot.companions = reorderItems(a.bot.companions, rows, to)
	order := make([]string, len(a.bot.companions))
	for i, bz := range a.bot.companions {
		order[i] = bz.Spec.Slug
	}
	a.bot.companionOrder = order
	_ = a.settingsSave("native.ui.companionOrder", order)
	if a.win != nil {
		a.win.Invalidate()
	}
}

func formatSocialPreview(raw string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var bodyLines []string
	var quoteLines []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			q := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			if q != "" {
				quoteLines = append(quoteLines, q)
			}
			continue
		}
		bodyLines = append(bodyLines, trimmed)
	}
	if len(bodyLines) > 0 {
		return firstLinePreview(strings.Join(bodyLines, " "), 36)
	}
	if len(quoteLines) > 0 {
		return firstLinePreview(strings.Join(quoteLines, " "), 36)
	}
	return firstLinePreview(raw, 36)
}

func (a *App) refreshCompanionLastMessageForTab(tabID string) {
	if slug, _, ok := parseCompanionTabID(tabID); ok {
		a.refreshCompanionLastMessage(slug)
	}
}

func extractLastBotMessagePreview(msgs []botMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if p := formatSocialPreview(msgs[i].Content); p != "" {
			return p
		}
		if len(msgs[i].Attachments) > 0 {
			return "[附件] " + filepath.Base(msgs[i].Attachments[0].Path)
		}
	}
	return ""
}

func readLastJournalPreview(path string) string {
	if path == "" {
		return ""
	}
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	var preview string
	_, err := sessionlog.Visit(path, func(record sessionlog.Record) error {
		m := record.Message
		if m.Role == "system" || (record.ADEAction != nil && !m.IsConversation()) {
			return nil
		}
		if p := formatSocialPreview(m.Content); p != "" {
			preview = p
		} else if len(m.Attachments) > 0 {
			preview = "[附件] " + filepath.Base(m.Attachments[0].Path)
		}
		return nil
	})
	if err != nil {
		return ""
	}
	return preview
}

func (a *App) refreshCompanionLastMessage(slug string) {
	if slug == "" {
		return
	}
	if a.bot.lastMessageBySlug == nil {
		a.bot.lastMessageBySlug = make(map[string]string)
	}

	if a.bot.activeCompanion == slug && a.bot.activeTabID != "" {
		if th := a.bot.threads[a.bot.activeTabID]; th != nil && len(th.messages) > 0 {
			if p := extractLastBotMessagePreview(th.messages); p != "" {
				a.bot.lastMessageBySlug[slug] = p
				return
			}
		}
	}

	mainID, err := tangma.MainTabID(slug)
	if err != nil {
		delete(a.bot.lastMessageBySlug, slug)
		return
	}
	mainTh := a.bot.threads[mainID]
	if mainTh != nil {
		if len(mainTh.messages) > 0 {
			if p := extractLastBotMessagePreview(mainTh.messages); p != "" {
				a.bot.lastMessageBySlug[slug] = p
				return
			}
		}
		// Avoid duplicating or racing the async loadThreadMessages goroutine;
		// applyLoadedThreadJournal refreshes the preview upon completion.
		if mainTh.loading {
			return
		}
		if mainTh.loaded {
			delete(a.bot.lastMessageBySlug, slug)
			return
		}
	}

	path, perr := a.resolveSessionPath(mainID)
	if perr != nil || path == "" {
		delete(a.bot.lastMessageBySlug, slug)
		return
	}

	if !a.hasLiveWindow() {
		if p := readLastJournalPreview(path); p != "" {
			a.bot.lastMessageBySlug[slug] = p
		} else {
			delete(a.bot.lastMessageBySlug, slug)
		}
		return
	}

	// Never block the UI thread reading/parsing session journals. Keep any
	// cached preview visible while a read-only background scan refreshes it.
	go func() {
		preview := readLastJournalPreview(path)
		a.postBotUI(func() {
			if a.bot.deletingCompanions[slug] {
				return
			}
			// Defer to in-memory state if a thread finished loading in the meantime.
			if a.bot.activeCompanion == slug && a.bot.activeTabID != "" {
				if activeTh := a.bot.threads[a.bot.activeTabID]; activeTh != nil && activeTh.loaded && !activeTh.loading {
					a.refreshCompanionLastMessage(slug)
					return
				}
			}
			if th := a.bot.threads[mainID]; th != nil && th.loaded && !th.loading {
				a.refreshCompanionLastMessage(slug)
				return
			}
			if a.bot.lastMessageBySlug == nil {
				a.bot.lastMessageBySlug = make(map[string]string)
			}
			if preview != "" {
				a.bot.lastMessageBySlug[slug] = preview
			} else {
				delete(a.bot.lastMessageBySlug, slug)
			}
		})
	}()
}

func (a *App) selectCompanion(slug string) {
	if slug == "" || a.bot.deletingCompanions[slug] {
		return
	}
	changed := a.bot.activeCompanion != slug
	if changed && a.bot.dockTerminal {
		a.stopBotTerminal()
	}
	a.bot.activeCompanion = slug
	a.reloadChatsForCompanion(slug)

	chats := a.bot.chatsBySlug[slug]
	keepTab := false
	for _, ch := range chats {
		if ch.TabID == a.bot.activeTabID {
			keepTab = true
			break
		}
	}
	if !keepTab {
		if len(chats) > 0 {
			a.selectChat(chats[0].TabID)
		} else if mainID, err := tangma.MainTabID(slug); err == nil {
			a.selectChat(mainID)
		} else {
			a.bot.activeTabID = ""
		}
	}
	a.refreshCompanionLastMessage(slug)

	if changed {
		a.bot.memDirty = true
		switch a.bot.drawer {
		case botDrawerSoulMemory:
			a.loadMemoryOverview(slug)
		case botDrawerPlugins:
			a.bot.drawerPluginsDirty = true
		case botDrawerPermissions:
			a.syncSettingsDraftFromActiveCompanion()
		}
		if a.bot.dockTerminal {
			a.startBotTerminal()
		}
		if a.bot.dockFiles {
			if cwd := a.resolveTerminalCwd(); cwd != "" {
				a.bot.files.loadTree(a, cwd, func(dir string) bool { return a.resolveTerminalCwd() == dir })
			}
		}
	}
}

func (a *App) reloadChatsForCompanion(slug string) {
	if slug == "" || a.bot.deletingCompanions[slug] {
		return
	}
	metaRoot := a.sessionStateRoot()
	tangmaSvc := a.deps.Tangma
	companionRoot := a.companionRootDir()

	if !a.hasLiveWindow() {
		a.bot.chatsBySlug[slug] = loadCompanionChatEntries(tangmaSvc, companionRoot, metaRoot, slug)
		return
	}

	// Keep companion switching instantaneous on live windows by seeding the
	// main chat row immediately when uncached and scanning disk off-thread.
	if len(a.bot.chatsBySlug[slug]) == 0 {
		if mainID, err := tangma.MainTabID(slug); err == nil {
			a.bot.chatsBySlug[slug] = []botChatEntry{{
				TabID:       mainID,
				CompanionID: slug,
				Kind:        events.SessionKindMain,
				Title:       "主会话",
			}}
		}
	}
	go func() {
		entries := loadCompanionChatEntries(tangmaSvc, companionRoot, metaRoot, slug)
		a.postBotUI(func() {
			if a.bot.deletingCompanions[slug] {
				return
			}
			a.bot.chatsBySlug[slug] = entries
		})
	}()
}

func loadCompanionChatEntries(svc *tangma.Service, companionRoot, metaRoot, slug string) []botChatEntry {
	var rawChats []tangma.CompanionChat
	if svc != nil {
		if list, err := svc.ListCompanionChats(slug); err == nil && len(list) > 0 {
			rawChats = list
		}
	}
	if len(rawChats) == 0 {
		rawChats = listFallbackCompanionChats(companionRoot, slug)
	}

	var metaMap map[string]tangma.SessionEntry
	if metaRoot != "" && len(rawChats) > 0 {
		tabIDs := make([]string, len(rawChats))
		for i, rc := range rawChats {
			tabIDs[i] = rc.TabID
		}
		metaMap = tangma.AllSessionMetadata(metaRoot, tabIDs)
	}

	entries := make([]botChatEntry, 0, len(rawChats))
	for _, rc := range rawChats {
		title := ""
		if meta, ok := metaMap[rc.TabID]; ok {
			title = strings.TrimSpace(meta.Title)
		}
		if title == "" {
			if rc.Kind == events.SessionKindMain {
				title = "主会话"
			} else {
				title = defaultSideChatTitle(rc.TabID)
			}
		}
		entries = append(entries, botChatEntry{
			TabID:       rc.TabID,
			CompanionID: rc.CompanionID,
			Kind:        rc.Kind,
			Title:       title,
		})
	}
	// Keep Main first, then side chats in stable order.
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind == events.SessionKindMain
		}
		return entries[i].TabID < entries[j].TabID
	})
	return entries
}

func listFallbackCompanionChats(companionRoot, slug string) []tangma.CompanionChat {
	mainID, err := tangma.MainTabID(slug)
	if err != nil {
		return nil
	}
	chats := []tangma.CompanionChat{
		{TabID: mainID, CompanionID: slug, Kind: events.SessionKindMain},
	}
	if companionRoot == "" {
		return chats
	}
	dirEntries, err := os.ReadDir(filepath.Join(companionRoot, slug, "sessions"))
	if err != nil {
		return chats
	}
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name, ok := strings.CutSuffix(de.Name(), ".jsonl")
		if !ok || !strings.HasPrefix(name, "side-") || name == "side-" {
			continue
		}
		chats = append(chats, tangma.CompanionChat{
			TabID:       "companion:" + slug + ":" + name,
			CompanionID: slug,
			Kind:        events.SessionKindSide,
		})
	}
	return chats
}

func (a *App) selectChat(tabID string) {
	if tabID == "" {
		return
	}
	if a.bot.activeTabID != tabID && a.bot.dockTerminal && a.bot.termCwd != "" {
		a.startBotTerminal()
	}
	a.bot.activeTabID = tabID
	th := a.ensureThread(tabID)
	if !th.loaded {
		a.loadThreadMessages(th)
	}
	th.pinToBottom = true
	th.list.ScrollToEnd()
}

func (a *App) submitCreateCompanion() {
	name := strings.TrimSpace(a.bot.createName)
	slug := strings.TrimSpace(a.bot.createSlug)
	if name == "" {
		a.bot.createErr = "请输入伙伴名称"
		return
	}
	if slug == "" {
		a.bot.createErr = "请输入伙伴标识"
		return
	}
	if !botSlugRe.MatchString(slug) || !filepath.IsLocal(slug) {
		a.bot.createErr = "标识只能包含小写字母、数字、连字符和下划线，且须以字母或数字开头（最多 64 字符）"
		return
	}
	root := a.companionRootDir()
	if root == "" {
		a.bot.createErr = "未配置数据目录，无法创建伙伴"
		return
	}
	if a.bot.deletingCompanions[slug] {
		a.bot.createErr = "同标识的伙伴正在删除"
		return
	}
	for _, bz := range a.bot.companions {
		if bz.DisplayName == name {
			a.bot.createErr = "已存在同名的伙伴，请换一个名称"
			return
		}
	}
	personaPath := filepath.Join(root, slug, "persona.md")
	if _, err := os.Lstat(personaPath); !errors.Is(err, os.ErrNotExist) {
		a.bot.createErr = "已存在同标识的伙伴，请换一个标识"
		if err != nil {
			a.bot.createErr = "无法检查伙伴标识：" + localizeBackendError(err)
		}
		return
	}
	if err := os.MkdirAll(filepath.Join(root, slug, "workspace"), 0700); err != nil {
		a.bot.createErr = "创建工作区目录失败：" + localizeBackendError(err)
		return
	}
	spec := tangma.CompanionSpec{
		Avatar:         a.bot.createAvatar,
		Slug:           slug,
		Name:           name,
		PermissionMode: indexdb.Ask,
		WorkspaceRoots: []string{"workspace"},
	}
	content, err := tangma.FormatCompanionPersona(spec)
	if err != nil {
		a.bot.createErr = "生成人设文件失败：" + err.Error()
		return
	}
	if err := writeFileAtomic0600(personaPath, []byte(content)); err != nil {
		a.bot.createErr = "写入人设文件失败：" + err.Error()
		return
	}
	a.bot.createModalOpen = false
	a.bot.createErr = ""
	a.reloadCompanions()
	a.selectCompanion(slug)
	a.Notify("已创建伙伴「" + name + "」")
}

func pathWithinRoot(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (a *App) deleteCompanion(slug string) {
	if tangma.IsBuiltinCompanion(slug) {
		a.Notify("内置糖包不可删除")
		return
	}
	if len(a.bot.companions) <= 1 {
		a.Notify("至少需要保留一个伙伴")
		return
	}
	root := a.companionRootDir()
	if root == "" || !botSlugRe.MatchString(slug) || !filepath.IsLocal(slug) || a.bot.deletingCompanions[slug] {
		return
	}
	if a.bot.pendingCompanions[slug] > 0 {
		a.Notify("正在读取记忆或创建会话，请等待完成后再删除伙伴")
		return
	}
	prefix := "companion:" + slug + ":"
	for tabID, th := range a.bot.threads {
		if strings.HasPrefix(tabID, prefix) && (th.deleting || th.retracting) {
			a.Notify("该伙伴正在清理会话，请等待完成后再删除")
			return
		}
	}
	a.bot.deletingCompanions[slug] = true
	tabs := make(map[string]<-chan struct{})
	svc := a.deps.Tangma
	if svc != nil {
		for _, tabID := range svc.Tabs() {
			if strings.HasPrefix(tabID, prefix) {
				tabs[tabID] = nil
			}
		}
	}
	for tabID, th := range a.bot.threads {
		if strings.HasPrefix(tabID, prefix) {
			tabs[tabID] = th.turnDone
			if th.stopTurn != nil {
				th.stopTurn()
			}
		}
	}
	companionDir := filepath.Join(root, slug)
	if a.bot.activeCompanion == slug {
		a.closeBotDrawer()
	}
	if pathWithinRoot(a.bot.termCwd, companionDir) {
		a.stopBotTerminal()
	}
	if pathWithinRoot(a.bot.files.projectDir, companionDir) {
		a.bot.files.closePreview()
		a.bot.files.projectDir = ""
		a.bot.files.treeLoading = false
	}
	db := a.deps.DB
	go func() {
		var err error
		for tabID, done := range tabs {
			if done != nil {
				<-done
			}
			err = errors.Join(err, stopAndCloseBotSession(svc, tabID, "delete"))
		}
		if err == nil && db != nil {
			err = db.DeleteGrant(context.Background(), slug)
		}
		if err == nil {
			var rmErr error
			for attempt := 0; attempt < 3; attempt++ {
				rmErr = os.RemoveAll(companionDir)
				if rmErr == nil {
					break
				}
				time.Sleep(30 * time.Millisecond)
			}
			err = rmErr
		}
		removed := err == nil
		a.postBotUI(func() {
			delete(a.bot.deletingCompanions, slug)
			for tabID := range tabs {
				delete(a.bot.threads, tabID)
			}
			if removed {
				delete(a.bot.chatsBySlug, slug)
				if a.bot.activeCompanion == slug {
					a.bot.activeCompanion, a.bot.activeTabID = "", ""
				}
			}
			a.reloadCompanions()
			if err != nil {
				a.Notify("删除伙伴时未能完成清理：" + localizeBackendError(err))
			} else {
				a.Notify("已删除伙伴")
			}
		})
	}()
}

func (a *App) createSideChat(slug, sourceTabID, throughMsgID string) {
	if slug == "" || a.bot.deletingCompanions[slug] {
		return
	}
	if a.deps.Tangma == nil {
		a.Notify("对话引擎不可用，无法创建侧边会话")
		return
	}
	svc := a.deps.Tangma
	if th := a.bot.threads[sourceTabID]; th != nil && (th.running || th.turnDone != nil || th.deleting || th.retracting) {
		a.Notify("请等待源会话操作完成后再创建分支")
		return
	}
	a.bot.pendingCompanions[slug]++
	go func() {
		chat, err := svc.CreateSideChat(slug, sourceTabID, throughMsgID)
		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			if err != nil {
				a.Notify("创建侧边会话失败：" + localizeBackendError(err))
				return
			}
			a.reloadChatsForCompanion(slug)
			if a.bot.activeCompanion == slug {
				a.selectChat(chat.TabID)
			}
			if sourceTabID != "" {
				a.Notify("已从所选消息创建侧边分支")
			} else {
				a.Notify("已创建空白侧边会话")
			}
		})
	}()
}

func (a *App) submitRenameChat() {
	title := strings.TrimSpace(a.bot.renameChatTitle)
	if title == "" {
		a.bot.renameChatErr = "会话名称不能为空"
		return
	}
	tabID := a.bot.renameChatTabID
	slug, _, ok := parseCompanionTabID(tabID)
	if !ok || a.bot.deletingCompanions[slug] || (a.bot.threads[tabID] != nil && a.bot.threads[tabID].deleting) {
		a.bot.renameChatErr = "会话正在删除或不可用"
		return
	}
	root := a.sessionStateRoot()
	var providerID, model string
	if bz, ok := a.activeCompanionEntry(); ok {
		providerID = bz.Spec.ProviderID
		model = bz.Spec.Model
	}
	if root == "" {
		a.bot.renameChatErr = "未配置会话数据目录"
		return
	}
	if err := tangma.UpdateSessionMetadata(root, tabID, "", title, providerID, model); err != nil {
		a.bot.renameChatErr = "保存会话名称失败：" + localizeBackendError(err)
		return
	}
	if chats, ok := a.bot.chatsBySlug[slug]; ok {
		for i := range chats {
			if chats[i].TabID == tabID {
				chats[i].Title = title
				break
			}
		}
		a.bot.chatsBySlug[slug] = chats
	}
	a.bot.renameChatOpen = false
	a.bot.renameChatErr = ""
	a.Notify("已重命名会话")
}

func (a *App) deleteOrClearChat(tabID string, isMain bool) {
	slug, _, ok := parseCompanionTabID(tabID)
	if !ok || a.bot.deletingCompanions[slug] {
		return
	}
	th := a.ensureThread(tabID)
	if th.deleting || th.retracting || a.bot.pendingCompanions[slug] > 0 {
		a.Notify("请等待当前会话或记忆操作完成后再清理")
		return
	}
	path, err := a.resolveSessionPath(tabID)
	if err != nil {
		a.Notify("无法定位会话文件：" + localizeBackendError(err))
		return
	}
	th.deleting = true
	if th.stopTurn != nil {
		th.stopTurn()
	}
	done, svc := th.turnDone, a.deps.Tangma
	go func() {
		if done != nil {
			<-done
		}
		err := stopAndCloseBotSession(svc, tabID, "delete")
		if err == nil {
			err = tangma.ClearJournal(path, false)
		}
		a.postBotUI(func() {
			delete(a.bot.threads, tabID)
			a.reloadChatsForCompanion(slug)
			if a.bot.activeTabID == tabID && !isMain && err == nil {
				if chats := a.bot.chatsBySlug[slug]; len(chats) > 0 {
					a.selectChat(chats[0].TabID)
				} else {
					a.bot.activeTabID = ""
				}
			}
			a.refreshCompanionLastMessage(slug)
			if err != nil {
				a.Notify("清理会话失败：" + localizeBackendError(err))
			} else if isMain {
				a.Notify("已清空主会话记录")
			} else {
				a.Notify("已删除侧边会话")
			}
		})
	}()
}
