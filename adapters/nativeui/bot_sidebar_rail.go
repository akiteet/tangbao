package nativeui

import (
	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/tangma"
)

const (
	botRailAvatarBox    float32 = 36
	botRailAvatarSprite float32 = 28
)

// botSidebarCollapsedRail renders the 56px Bot mode collapsed rail with each
// companion's lively avatar, active highlight ring, status dot, right-click
// context menu, and a compact '+' action to create a new companion.
func (a *App) botSidebarCollapsedRail(c *ui.Context, pal cds.Palette) {
	a.ensureBotInit()

	ui.Column(c).
		FillWidth().
		Grow(1).
		MinHeight(0).
		Padding(cds.Space1, 0, cds.Space1, 0).
		AlignItems(ui.Center).
		Gap(cds.Space1).
		Label("伙伴窄栏").
		Children(func() {
			ui.Scroll(c).
				FillWidth().
				Grow(1).
				MinHeight(0).
				AlignItems(ui.Center).
				Gap(cds.Space1).
				Padding(cds.Space1, 0).
				Children(func() {
					for _, bz := range a.bot.companions {
						slug := bz.Spec.Slug
						c.Key("rail-companion:" + slug)
						a.renderCompanionRailItem(c, pal, bz)
					}
					if cds.RailButton(c, pal, "plus", "新建伙伴", false).Clicked() {
						a.openCreateCompanionModal()
					}
				})
		})
}

func (a *App) renderCompanionRailItem(c *ui.Context, pal cds.Palette, bz botCompanionEntry) {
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

	btn := ui.ButtonBase(c).
		Size(botRailAvatarBox, botRailAvatarBox).
		Radius(cds.RadiusBtn).
		Shrink(0).
		Center().
		Checked(active).
		Label(bz.DisplayName).
		Tooltip(bz.DisplayName)
	cds.InteractiveCursor(btn)
	hovered := btn.Hovered()
	pressed := btn.Pressed()

	bg, border := ui.Transparent, ui.Transparent
	switch {
	case active:
		bg, border = pal.SheetBg, pal.SheetBorder
	case pressed:
		bg = pal.SurfacePressed
	case hovered:
		bg = pal.SurfaceHover
	}
	btn.Background(bg).Border(1, border).Transition(cds.ColorTransition(c)).FocusRing(true)
	if active {
		btn.Shadow(0, 1, 3, 0, pal.ShadowSM)
	}

	btn.Children(func() {
		companionAvatarAnimatedFrameless(c, pal, bz.Spec.Avatar, mascotState, slug, bz.DisplayName, botRailAvatarBox-4, botRailAvatarSprite, hovered)
		if status == cds.StatusRunning || status == cds.StatusPending {
			_ = ui.Box(c).
				Absolute().
				Right(1).
				Bottom(1).
				Size(8, 8).
				Radius(4).
				Background(cds.StatusColor(pal, status)).
				Border(1.5, pal.CanvasBg)
		}
	})

	btn.ContextMenu(func(m *ui.Menu) {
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

	if btn.Clicked() {
		a.selectCompanion(slug)
	}
}
