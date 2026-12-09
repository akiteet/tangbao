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
	"tangbao/internal/group"
	"tangbao/internal/indexdb"
	"tangbao/internal/tangma"
)

// --- Left Sidebar ---

func (a *App) botSidebar(c *ui.Context) {
	a.ensureBotInit()
	a.drainBotUI()
	pal, _, _ := a.resolvePalette(c)

	ui.Column(c).
		FillWidth().
		Grow(1).
		MinHeight(0).
		Padding(cds.Space1, cds.Space2, cds.Space2, cds.Space2).
		Gap(cds.Space1).
		Children(func() {
			baozis := a.bot.baozis
			rooms := a.bot.groups.rooms
			var baoziKey func(int) any
			var baoziReorder func([]int, int)
			if len(baozis) > 1 {
				baoziKey = func(i int) any { return baozis[i].Spec.Slug }
				baoziReorder = a.reorderBaozis
			}
			a.navSection(c, pal, 0, "包子", "新建包子", len(baozis), len(baozis), a.openCreateBaoziModal, baoziKey, baoziReorder, func(i int) {
				bz := baozis[i]
				c.Key("baozi:" + bz.Spec.Slug)
				a.renderBaoziSidebarRow(c, pal, bz)
			})
			if a.deps.Groups != nil {
				var groupKey func(int) any
				var groupReorder func([]int, int)
				if len(rooms) > 1 {
					groupKey = func(i int) any { return rooms[i].ID }
					groupReorder = a.reorderBotGroups
				}
				a.navSection(c, pal, 1, "群组", "新建群组", len(rooms), len(rooms), a.openCreateBotGroup, groupKey, groupReorder, func(i int) {
					room := rooms[i]
					c.Key(room.ID)
					a.renderBotGroupSidebarRow(c, pal, room)
				})
			}
		})
}

func (a *App) navSection(c *ui.Context, pal cds.Palette, index int, title, action string, count, rows int, create func(), keyFn func(int) any, onReorder func([]int, int), render func(int)) {
	c.Key("section:" + title)
	collapsed := &a.bot.navCollapsed[index]
	ui.Row(c).FillWidth().Shrink(0).Padding(2, 4, 2, 0).AlignItems(ui.Center).Children(func() {
		btn := ui.ButtonBase(c).Grow(1).MinWidth(0).Height(cds.ButtonHeightSM).Padding(0, 6).Gap(5).AlignItems(ui.Center).Justify(ui.Start).Label(title).Expanded(!*collapsed)
		btn.Children(func() {
			icon := "chevron-down"
			if *collapsed {
				icon = "chevron-right"
			}
			cds.IconView(c, icon, cds.IconSizeXS, pal.TextMuted)
			ui.Text(c, title).Font(cds.FontSans).FontSize(cds.TextNav).FontWeight(600).TextColor(pal.TextSecondary)
			ui.Text(c, fmt.Sprint(count)).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
		})
		if btn.Clicked() {
			*collapsed = !*collapsed
		}
		if cds.IconButton(c, pal, "plus", action, false).Clicked() {
			*collapsed = false
			create()
		}
	})
	if !*collapsed && rows > 0 {
		c.Key("list:" + title)
		_, h := c.Size()
		a.bot.navLists[index].Key = keyFn
		a.bot.navLists[index].Reorder = onReorder
		ui.List(c, &a.bot.navLists[index], rows, render).FillWidth().Height(min(float32(rows)*60, max(float32(120), h-210))).Shrink(1).MinHeight(0)
	}
}

func botSidebarRow(c *ui.Context, pal cds.Palette, icon, title, subtitle string, avatar func(), active bool, status cds.StatusKind, selectRow func(), actions func()) ui.Element {
	_ = subtitle
	row := ui.ButtonBase(c).
		FillWidth().
		Height(32).
		Padding(0, 8).
		Radius(cds.RadiusBtn).
		Justify(ui.Start).
		AlignItems(ui.Center).
		Gap(cds.Space2).
		Checked(active).
		Label(title)
	cds.InteractiveCursor(row)
	hover := row.Hovered()
	pressed := row.Pressed()
	bg, border := ui.Transparent, ui.Transparent
	fg, glyph, weight := pal.TextSecondary, pal.TextMuted, 400
	switch {
	case active:
		bg, border, fg, glyph, weight = pal.SheetBg, pal.SheetBorder, pal.TextPrimary, pal.Brand, 600
	case pressed:
		bg, fg, glyph = pal.SurfacePressed, pal.TextPrimary, pal.TextPrimary
	case hover:
		bg, fg, glyph = pal.SurfaceHover, pal.TextPrimary, pal.TextPrimary
	}
	row.Background(bg).Border(1, border).Transition(cds.ColorTransition(c))
	if active {
		row.Shadow(0, 1, 3, 0, pal.ShadowSM)
	}
	row.FocusRing(true).Children(func() {
		if avatar != nil {
			avatar()
		} else {
			cds.IconView(c, icon, cds.IconSizeSM, glyph)
		}
		ui.Text(c, title).Grow(1).MinWidth(0).Font(cds.FontSans).FontSize(cds.TextCaption).FontWeight(weight).TextColor(fg).SingleLine()
		if status == cds.StatusRunning || status == cds.StatusPending {
			cds.StatusIndicator(c, pal, status)
		}
		if actions != nil {
			ui.Row(c).Shrink(0).Padding(0, 0, 0, 2).Gap(2).AlignItems(ui.Center).Children(actions)
		}
	})
	if row.Clicked() && selectRow != nil {
		selectRow()
	}
	return row
}

func botSocialCardRow(
	c *ui.Context,
	pal cds.Palette,
	title, modelBadge, preview, tooltip string,
	avatar func(),
	active bool,
	status cds.StatusKind,
	selectRow func(),
	actions func(),
	titleTrailing ...func(),
) ui.Element {
	_ = tooltip
	card := ui.ButtonBase(c).
		FillWidth().
		Height(56).
		Margin(2, 0).
		Padding(0, 8, 0, 8).
		Gap(8).
		Radius(10).
		Justify(ui.Start).
		AlignItems(ui.Center).
		Checked(active).
		Label(title)
	cds.InteractiveCursor(card)
	hover := card.Hovered()
	pressed := card.Pressed()
	bg := ui.Transparent
	fg, weight := pal.TextPrimary, 500
	pillBg := pal.Surface2
	switch {
	case active:
		bg = pal.Surface2
		weight = 600
		pillBg = pal.Surface1
	case pressed:
		bg = pal.SurfacePressed
	case hover:
		bg = pal.Surface2.Alpha(0.75)
	}
	if preview == "" {
		preview = "暂无消息"
	}

	var trailingFn func()
	if len(titleTrailing) > 0 {
		trailingFn = titleTrailing[0]
	}

	card.Background(bg).Transition(cds.ColorTransition(c)).FocusRing(true).Children(func() {
		ui.Box(c).
			Size(40, 40).
			Shrink(0).
			Center().
			Children(func() {
				if avatar != nil {
					avatar()
				}
				if status == cds.StatusRunning || status == cds.StatusPending {
					_ = ui.Box(c).Absolute().Right(0).Bottom(0).Size(10, 10).Radius(5).Background(cds.StatusColor(pal, status)).Border(1.5, pal.Surface1)
				}
			})

		ui.Column(c).Grow(1).MinWidth(0).FillHeight().Gap(3).Justify(ui.Center).Children(func() {
			// Row 1: Title on left; fixed trailing cluster ordered left-to-right as
			// [model logo / badge] [edit] [delete] (i.e. right-to-left: delete, edit, model logo).
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Text(c, title).
					Grow(1).
					MinWidth(0).
					Font(cds.FontSans).
					FontSize(cds.TextNav).
					FontWeight(weight).
					TextColor(fg).
					SingleLine()
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(2).Children(func() {
					if trailingFn != nil {
						trailingFn()
					} else if modelBadge != "" {
						ui.Box(c).
							MaxWidth(104).
							Padding(1, 5).
							Radius(4).
							Background(pillBg).
							Shrink(0).
							Children(func() {
								ui.Text(c, modelBadge).
									FontSize(10).
									TextColor(pal.TextMuted).
									SingleLine()
							})
					}
					if actions != nil {
						actions()
					}
				})
			})
			// Row 2: single-line preview
			ui.Text(c, preview).
				FillWidth().
				MinWidth(0).
				FontSize(cds.TextCaption).
				TextColor(pal.TextMuted).
				SingleLine()
		})
	})
	if card.Clicked() && selectRow != nil {
		selectRow()
	}
	return card
}

func (a *App) baoziModelHints(bz botBaoziEntry) (display string, hints []string) {
	prov, mod := a.botRunModel(bz.Spec)
	mod = strings.TrimSpace(mod)
	if mod == "" {
		mod = strings.TrimSpace(bz.Spec.Model)
	}
	prov = strings.TrimSpace(prov)
	if mod != "" {
		hints = append(hints, mod)
	}
	if prov != "" {
		hints = append(hints, prov)
	}
	short := mod
	if short == "" {
		short = "默认模型"
	} else if idx := strings.LastIndex(short, "/"); idx >= 0 && idx+1 < len(short) {
		short = short[idx+1:]
	}
	return short, hints
}

func (a *App) renderBaoziSidebarRow(c *ui.Context, pal cds.Palette, bz botBaoziEntry) {
	slug := bz.Spec.Slug
	selectRow := func() { a.selectBaozi(slug) }
	mascotState := a.deriveBaoziMascotState(slug)
	active := a.bot.groups.active == "" && a.bot.activeBaozi == slug
	status := cds.StatusReady
	if mascotState == BaoziStateWorking {
		status = cds.StatusRunning
	}
	_, modelHints := a.baoziModelHints(bz)
	preview := a.bot.lastMessageBySlug[slug]
	botSocialCardRow(c, pal, bz.DisplayName, "", preview, "", func() {
		baoziAvatarStateSized(c, pal, bz.Spec.Avatar, mascotState, slug, bz.DisplayName, 40)
	}, active, status, selectRow, func() {
		if a.miniIconAction(c, pal, "edit", "编辑人设 "+bz.DisplayName, false).Clicked() {
			selectRow()
			a.bot.soulEditorExpanded = true
			a.openBotDrawer(botDrawerSoulMemory)
		}
		if !tangma.IsBuiltinBaozi(slug) && len(a.bot.baozis) > 1 && a.miniIconAction(c, pal, "trash", "删除包子 "+bz.DisplayName, true).Clicked() {
			a.bot.deleteBaoziSlug, a.bot.deleteBaoziName, a.bot.deleteBaoziOpen = slug, bz.DisplayName, true
		}
	}, func() {
		ui.Box(c).Shrink(0).Label("模型图标 " + bz.DisplayName).Children(func() {
			cds.BrandIconWithFallback(c, pal, 16, "model", pal.TextMuted, pal.TextPrimary, modelHints...)
		})
	}).ContextMenu(func(m *ui.Menu) {
		if m.Item("管理会话").Chosen() {
			selectRow()
			a.openBotDrawer(botDrawerSessions)
		}
		if m.Item("人设与记忆").Chosen() {
			selectRow()
			a.openBotDrawer(botDrawerSoulMemory)
		}
		if m.Item("新建侧边会话").Chosen() {
			selectRow()
			a.createSideChat(slug, "", "")
		}
		if m.Item("管理权限").Chosen() {
			selectRow()
			a.openBotDrawer(botDrawerPermissions)
		}
		if !tangma.IsBuiltinBaozi(slug) && len(a.bot.baozis) > 1 && m.Item("删除包子…").Chosen() {
			a.bot.deleteBaoziSlug, a.bot.deleteBaoziName, a.bot.deleteBaoziOpen = slug, bz.DisplayName, true
		}
		if m.Item("复制包子标识").Chosen() {
			c.WriteClipboard(slug)
		}
	})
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
	botSidebarRow(c, pal, icon, ch.Title, meta, nil, a.bot.groups.active == "" && a.bot.activeTabID == ch.TabID, status, func() { a.selectChat(ch.TabID) }, func() {
		if a.miniIconAction(c, pal, "edit", "重命名会话 "+ch.Title, false).Clicked() {
			a.bot.renameChatTabID = ch.TabID
			a.bot.renameChatTitle = ch.Title
			a.bot.renameChatErr = ""
			a.bot.renameChatOpen = true
		}
		delLabel := "删除会话 " + ch.Title
		if ch.Kind == events.SessionKindMain {
			delLabel = "清空主会话 " + ch.Title
		}
		if a.miniIconAction(c, pal, "trash", delLabel, true).Clicked() {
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
					a.createSideChat(a.bot.activeBaozi, ch.TabID, last)
				} else if len(th.messages) == 0 {
					a.createSideChat(a.bot.activeBaozi, "", "")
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
	btn := ui.ButtonBase(c).
		Size(cds.ButtonHeightSM, cds.ButtonHeightSM).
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

// --- Modals (Create/Edit/Delete Baozi, Rename/Delete Session, Model Menu) ---

func (a *App) openCreateBaoziModal() {
	a.bot.createAvatar = tangma.BaoziAvatar{}
	a.bot.createName = ""
	a.bot.createSlug = ""
	a.bot.createErr = ""
	a.bot.createModalOpen = true
}

func (a *App) renderBotModals(c *ui.Context, pal cds.Palette) {
	a.renderBotGroupModals(c, pal)

	if a.bot.createModalOpen {
		_, winH := c.Size()
		cds.ModalShellSized(c, pal, &a.bot.createModalOpen, "新建包子", 460, 0, func() {
			bannerBudget := float32(0)
			if a.bot.createErr != "" {
				bannerBudget = 124
			}
			maxBody := float32(480)
			if winH > 0 {
				maxBody = max(120, winH-2*cds.Space6-128-bannerBudget)
			}
			var slugIn ui.Element
			ui.Scroll(c).FillWidth().MaxHeight(maxBody).Shrink(1).MinHeight(0).MinWidth(0).Gap(cds.Space3).Children(func() {
				a.renderModalInputField(c, pal, "包子名称", &a.bot.createName, "例如：研发搭档", false)
				slugIn = a.renderModalInputField(c, pal, "包子标识", &a.bot.createSlug, "例如：dev-helper（小写字母、数字、-、_）", true)
				avatarPicker(c, pal, &a.bot.createAvatar, a.bot.createSlug, a.bot.createName)
			})
			if a.bot.createErr != "" {
				cds.BoundedStatusBanner(c, pal, a.bot.createErr, cds.ToneDanger, 110)
			}

			ui.Row(c).FillWidth().Shrink(0).Justify(ui.End).Gap(cds.Space2).Margin(cds.Space2, 0, 0, 0).Children(func() {
				if cds.IconAction(c, pal, "close", "取消", cds.ButtonSecondary, cds.ButtonMD).Clicked() {
					a.bot.createModalOpen = false
				}
				if cds.IconAction(c, pal, "check", "创建", cds.ButtonPrimary, cds.ButtonMD).Clicked() || slugIn.Submitted() {
					a.submitCreateBaozi()
				}
			})
		})
	}

	if a.bot.deleteBaoziOpen {
		slug := a.bot.deleteBaoziSlug
		name := a.bot.deleteBaoziName
		cds.ConfirmDialog(
			c,
			pal,
			&a.bot.deleteBaoziOpen,
			"删除包子",
			fmt.Sprintf("确定删除包子「%s」（%s）及其所有本地会话与记忆文件吗？此操作无法撤销。", name, slug),
			"确认删除",
			"取消",
			true,
			func() {
				a.deleteBaozi(slug)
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

// --- Baozi & Session List Management ---

// A successful edit changes one profile. Its slug, order, and chat journals
// are independent of its display name, model, and permissions.
func (a *App) updateBaoziEntry(spec tangma.BaoziSpec) {
	for i := range a.bot.baozis {
		entry := &a.bot.baozis[i]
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

func (a *App) reloadBaozis() {
	root := a.baoziRootDir()
	list := make([]botBaoziEntry, 0, 4)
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
				spec, parseErr := tangma.LoadBaoziSpec(slug, string(raw))
				if parseErr != nil {
					continue
				}
				name := strings.TrimSpace(spec.Name)
				if name == "" {
					name = spec.Slug
				}
				if tangma.IsBuiltinBaozi(spec.Slug) {
					hasBuiltin = true
				}
				list = append(list, botBaoziEntry{
					Spec:        spec,
					DisplayName: name,
					PersonaPath: p,
				})
			}
		}

		if !hasBuiltin {
			builtinSpec := tangma.BaoziSpec{
				Slug:           "tangbao",
				Name:           "糖包",
				PermissionMode: indexdb.Ask,
			}
			personaPath := filepath.Join(root, builtinSpec.Slug, "persona.md")
			if content, serErr := tangma.FormatBaoziPersona(builtinSpec); serErr == nil {
				if writeErr := writeFileAtomic0600(personaPath, []byte(content)); writeErr == nil {
					list = append(list, botBaoziEntry{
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
		list = append(list, botBaoziEntry{
			Spec: tangma.BaoziSpec{
				Slug:           "tangbao",
				Name:           "糖包",
				PermissionMode: indexdb.Ask,
			},
			DisplayName: "糖包",
		})
	}

	sort.Slice(list, func(i, j int) bool {
		bi := tangma.IsBuiltinBaozi(list[i].Spec.Slug)
		bj := tangma.IsBuiltinBaozi(list[j].Spec.Slug)
		if bi != bj {
			return bi
		}
		return list[i].Spec.Slug < list[j].Spec.Slug
	})
	a.bot.baozis = list
	a.invalidateSkillCaches()
	a.applyBaoziOrder()
	for _, bz := range a.bot.baozis {
		a.refreshBaoziLastMessage(bz.Spec.Slug)
	}

	foundActive := false
	for _, bz := range a.bot.baozis {
		if bz.Spec.Slug == a.bot.activeBaozi {
			foundActive = true
			break
		}
	}
	if !foundActive {
		a.selectBaozi(a.bot.baozis[0].Spec.Slug)
		return
	}
	a.reloadChatsForBaozi(a.bot.activeBaozi)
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

func (a *App) applyBaoziOrder() {
	sortByKeyOrder(a.bot.baozis, a.bot.baoziOrder, func(b botBaoziEntry) string {
		return b.Spec.Slug
	})
}

func (a *App) reorderBaozis(rows []int, to int) {
	a.bot.baozis = reorderItems(a.bot.baozis, rows, to)
	order := make([]string, len(a.bot.baozis))
	for i, bz := range a.bot.baozis {
		order[i] = bz.Spec.Slug
	}
	a.bot.baoziOrder = order
	_ = a.settingsSave("native.ui.baoziOrder", order)
	if a.win != nil {
		a.win.Invalidate()
	}
}

func (a *App) applyGroupOrder() {
	sortByKeyOrder(a.bot.groups.rooms, a.bot.groupOrder, func(r group.Group) string {
		return r.ID
	})
}

func (a *App) reorderBotGroups(rows []int, to int) {
	a.bot.groups.rooms = reorderItems(a.bot.groups.rooms, rows, to)
	order := make([]string, len(a.bot.groups.rooms))
	for i, room := range a.bot.groups.rooms {
		order[i] = room.ID
	}
	a.bot.groupOrder = order
	_ = a.settingsSave("native.ui.groupOrder", order)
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

func (a *App) refreshBaoziLastMessageForTab(tabID string) {
	if slug, _, ok := parseBaoziTabID(tabID); ok {
		a.refreshBaoziLastMessage(slug)
	}
}

func (a *App) refreshBaoziLastMessage(slug string) {
	if slug == "" {
		return
	}
	if a.bot.lastMessageBySlug == nil {
		a.bot.lastMessageBySlug = make(map[string]string)
	}
	extractPreview := func(msgs []botMessage) string {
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

	if a.bot.activeBaozi == slug && a.bot.activeTabID != "" {
		if th := a.bot.threads[a.bot.activeTabID]; th != nil && len(th.messages) > 0 {
			if p := extractPreview(th.messages); p != "" {
				a.bot.lastMessageBySlug[slug] = p
				return
			}
		}
	}
	if mainID, err := tangma.MainTabID(slug); err == nil {
		if th := a.bot.threads[mainID]; th != nil && len(th.messages) > 0 {
			if p := extractPreview(th.messages); p != "" {
				a.bot.lastMessageBySlug[slug] = p
				return
			}
		}
		if path, perr := a.resolveSessionPath(mainID); perr == nil && path != "" {
			if _, stErr := os.Stat(path); stErr == nil {
				if msgs, _, lerr := tangma.LoadSessionWithUsage(path); lerr == nil {
					for i := len(msgs) - 1; i >= 0; i-- {
						if msgs[i].Role == "system" {
							continue
						}
						if p := formatSocialPreview(msgs[i].Content); p != "" {
							a.bot.lastMessageBySlug[slug] = p
							return
						}
						if len(msgs[i].Attachments) > 0 {
							a.bot.lastMessageBySlug[slug] = "[附件] " + filepath.Base(msgs[i].Attachments[0].Path)
							return
						}
					}
				}
			}
		}
	}
	delete(a.bot.lastMessageBySlug, slug)
}

func (a *App) selectBaozi(slug string) {
	if a.bot.groups.active != "" {
		a.resetBotWorkspaceTools()
		a.bot.groups.active = ""
	}
	if slug == "" || a.bot.deletingBaozis[slug] {
		return
	}
	changed := a.bot.activeBaozi != slug
	if changed && a.bot.dockTerminal {
		a.stopBotTerminal()
	}
	a.bot.activeBaozi = slug
	a.reloadChatsForBaozi(slug)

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
	a.refreshBaoziLastMessage(slug)

	if changed {
		a.bot.memDirty = true
		switch a.bot.drawer {
		case botDrawerSoulMemory:
			a.loadMemoryOverview(slug)
		case botDrawerPlugins:
			a.bot.drawerPluginsDirty = true
		case botDrawerPermissions:
			a.syncSettingsDraftFromActiveBaozi()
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

func (a *App) reloadChatsForBaozi(slug string) {
	if slug == "" || a.bot.deletingBaozis[slug] {
		return
	}
	var rawChats []tangma.BaoziChat
	if a.deps.Tangma != nil {
		if list, err := a.deps.Tangma.ListBaoziChats(slug); err == nil && len(list) > 0 {
			rawChats = list
		}
	}
	if len(rawChats) == 0 {
		rawChats = a.fallbackListBaoziChats(slug)
	}

	metaRoot := a.sessionStateRoot()
	entries := make([]botChatEntry, 0, len(rawChats))
	for _, rc := range rawChats {
		title := ""
		if metaRoot != "" {
			if meta, ok, err := tangma.SessionMetadata(metaRoot, rc.TabID); err == nil && ok {
				title = strings.TrimSpace(meta.Title)
			}
		}
		if title == "" {
			if rc.Kind == events.SessionKindMain {
				title = "主会话"
			} else {
				title = defaultSideChatTitle(rc.TabID)
			}
		}
		entries = append(entries, botChatEntry{
			TabID:   rc.TabID,
			BaoziID: rc.BaoziID,
			Kind:    rc.Kind,
			Title:   title,
		})
	}
	// Keep Main first, then side chats in stable order.
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind == events.SessionKindMain
		}
		return entries[i].TabID < entries[j].TabID
	})
	a.bot.chatsBySlug[slug] = entries
}

func (a *App) fallbackListBaoziChats(slug string) []tangma.BaoziChat {
	mainID, err := tangma.MainTabID(slug)
	if err != nil {
		return nil
	}
	chats := []tangma.BaoziChat{
		{TabID: mainID, BaoziID: slug, Kind: events.SessionKindMain},
	}
	root := a.baoziRootDir()
	if root == "" {
		return chats
	}
	dirEntries, err := os.ReadDir(filepath.Join(root, slug, "sessions"))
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
		chats = append(chats, tangma.BaoziChat{
			TabID:   "baozi:" + slug + ":" + name,
			BaoziID: slug,
			Kind:    events.SessionKindSide,
		})
	}
	return chats
}

func (a *App) selectChat(tabID string) {
	if a.bot.groups.active != "" {
		a.resetBotWorkspaceTools()
		a.bot.groups.active = ""
	}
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

func (a *App) submitCreateBaozi() {
	name := strings.TrimSpace(a.bot.createName)
	slug := strings.TrimSpace(a.bot.createSlug)
	if name == "" {
		a.bot.createErr = "请输入包子名称"
		return
	}
	if slug == "" {
		a.bot.createErr = "请输入包子标识"
		return
	}
	if !botSlugRe.MatchString(slug) || !filepath.IsLocal(slug) {
		a.bot.createErr = "标识只能包含小写字母、数字、连字符和下划线，且须以字母或数字开头（最多 64 字符）"
		return
	}
	root := a.baoziRootDir()
	if root == "" {
		a.bot.createErr = "未配置数据目录，无法创建包子"
		return
	}
	if a.bot.deletingBaozis[slug] {
		a.bot.createErr = "同标识的包子正在删除"
		return
	}
	for _, bz := range a.bot.baozis {
		if bz.DisplayName == name {
			a.bot.createErr = "已存在同名的包子，请换一个名称"
			return
		}
	}
	personaPath := filepath.Join(root, slug, "persona.md")
	if _, err := os.Lstat(personaPath); !errors.Is(err, os.ErrNotExist) {
		a.bot.createErr = "已存在同标识的包子，请换一个标识"
		if err != nil {
			a.bot.createErr = "无法检查包子标识：" + localizeBackendError(err)
		}
		return
	}
	if err := os.MkdirAll(filepath.Join(root, slug, "workspace"), 0700); err != nil {
		a.bot.createErr = "创建工作区目录失败：" + localizeBackendError(err)
		return
	}
	spec := tangma.BaoziSpec{
		Avatar:         a.bot.createAvatar,
		Slug:           slug,
		Name:           name,
		PermissionMode: indexdb.Ask,
		WorkspaceRoots: []string{"workspace"},
	}
	content, err := tangma.FormatBaoziPersona(spec)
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
	a.reloadBaozis()
	a.selectBaozi(slug)
	a.Notify("已创建包子「" + name + "」")
}

func pathWithinRoot(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (a *App) deleteBaozi(slug string) {
	if tangma.IsBuiltinBaozi(slug) {
		a.Notify("内置糖包不可删除")
		return
	}
	if len(a.bot.baozis) <= 1 {
		a.Notify("至少需要保留一个包子")
		return
	}
	root := a.baoziRootDir()
	if root == "" || !botSlugRe.MatchString(slug) || !filepath.IsLocal(slug) || a.bot.deletingBaozis[slug] {
		return
	}
	if a.bot.pendingBaozis[slug] > 0 {
		a.Notify("正在读取记忆或创建会话，请等待完成后再删除包子")
		return
	}
	prefix := "baozi:" + slug + ":"
	for tabID, th := range a.bot.threads {
		if strings.HasPrefix(tabID, prefix) && (th.deleting || th.retracting) {
			a.Notify("该包子正在清理会话，请等待完成后再删除")
			return
		}
	}
	a.bot.deletingBaozis[slug] = true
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
	baoziDir := filepath.Join(root, slug)
	if a.bot.activeBaozi == slug {
		a.closeBotDrawer()
	}
	if pathWithinRoot(a.bot.termCwd, baoziDir) {
		a.stopBotTerminal()
	}
	if pathWithinRoot(a.bot.files.projectDir, baoziDir) {
		a.bot.files.closePreview()
		a.bot.files.projectDir = ""
		a.bot.files.treeLoading = false
	}
	if a.deps.Groups != nil {
		for _, room := range a.bot.groups.rooms {
			if (room.AdminID == slug || slices.Contains(room.Members, slug)) && a.groupBusy(room.ID) {
				a.stopAllBotGroup(room.ID)
			}
		}
	}
	db := a.deps.DB
	groupsSvc := a.deps.Groups
	go func() {
		var err error
		for tabID, done := range tabs {
			if done != nil {
				<-done
			}
			err = errors.Join(err, stopAndCloseBotSession(svc, tabID, "delete"))
		}
		var deletedGroups []string
		if err == nil && groupsSvc != nil {
			store := groupsSvc.Store()
			if rooms, listErr := store.List(); listErr == nil {
				for _, room := range rooms {
					if room.AdminID != slug && !slices.Contains(room.Members, slug) {
						continue
					}
					filtered := make([]string, 0, len(room.Members))
					for _, m := range room.Members {
						if m != slug {
							filtered = append(filtered, m)
						}
					}
					if len(filtered) == 0 {
						err = errors.Join(err, store.Delete(room.ID))
						deletedGroups = append(deletedGroups, room.ID)
						continue
					}
					room.Members = filtered
					if room.AdminID == slug {
						if slices.Contains(filtered, tangma.DefaultBaoziSlug) {
							room.AdminID = tangma.DefaultBaoziSlug
						} else {
							room.AdminID = filtered[0]
						}
					}
					err = errors.Join(err, store.Update(room))
				}
			}
		}
		if err == nil {
			var rmErr error
			for attempt := 0; attempt < 3; attempt++ {
				rmErr = os.RemoveAll(baoziDir)
				if rmErr == nil {
					break
				}
				time.Sleep(30 * time.Millisecond)
			}
			err = rmErr
		}
		removed := err == nil
		if removed && db != nil {
			err = db.DeleteGrant(context.Background(), slug)
		}
		a.postBotUI(func() {
			delete(a.bot.deletingBaozis, slug)
			for tabID := range tabs {
				delete(a.bot.threads, tabID)
			}
			for _, gid := range deletedGroups {
				delete(a.bot.groups.threads, gid)
				if a.bot.groups.active == gid {
					a.bot.groups.active = ""
				}
			}
			if groupsSvc != nil {
				a.reloadBotGroups()
			}
			activeGroup := a.bot.groups.active
			if removed {
				delete(a.bot.chatsBySlug, slug)
				if a.bot.activeBaozi == slug {
					a.bot.activeBaozi, a.bot.activeTabID = "", ""
				}
			}
			a.reloadBaozis()
			if activeGroup != "" && a.bot.groups.active == "" {
				for _, room := range a.bot.groups.rooms {
					if room.ID == activeGroup {
						a.bot.groups.active = activeGroup
						break
					}
				}
			}
			if err != nil {
				a.Notify("删除包子时未能完成清理：" + localizeBackendError(err))
			} else {
				a.Notify("已删除包子")
			}
		})
	}()
}

func (a *App) createSideChat(slug, sourceTabID, throughMsgID string) {
	if slug == "" || a.bot.deletingBaozis[slug] {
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
	a.bot.pendingBaozis[slug]++
	go func() {
		chat, err := svc.CreateSideChat(slug, sourceTabID, throughMsgID)
		a.postBotUI(func() {
			a.bot.pendingBaozis[slug]--
			if err != nil {
				a.Notify("创建侧边会话失败：" + localizeBackendError(err))
				return
			}
			a.reloadChatsForBaozi(slug)
			if a.bot.activeBaozi == slug {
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
	slug, _, ok := parseBaoziTabID(tabID)
	if !ok || a.bot.deletingBaozis[slug] || (a.bot.threads[tabID] != nil && a.bot.threads[tabID].deleting) {
		a.bot.renameChatErr = "会话正在删除或不可用"
		return
	}
	root := a.sessionStateRoot()
	var providerID, model string
	if bz, ok := a.activeBaoziEntry(); ok {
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
	slug, _, ok := parseBaoziTabID(tabID)
	if !ok || a.bot.deletingBaozis[slug] {
		return
	}
	th := a.ensureThread(tabID)
	if th.deleting || th.retracting || a.bot.pendingBaozis[slug] > 0 {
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
			a.reloadChatsForBaozi(slug)
			if a.bot.activeTabID == tabID && !isMain && err == nil {
				if chats := a.bot.chatsBySlug[slug]; len(chats) > 0 {
					a.selectChat(chats[0].TabID)
				} else {
					a.bot.activeTabID = ""
				}
			}
			a.refreshBaoziLastMessage(slug)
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
