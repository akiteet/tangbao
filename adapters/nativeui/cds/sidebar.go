package cds

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

// Workspace identifies the active top-level Tangbao workspace.
type Workspace uint8

const (
	WorkspaceChat Workspace = iota
	WorkspaceCode
)

// WorkspaceSwitcher renders the compact two-icon workspace toggle (糖包 / 糖码)
// enclosed in a crisp outer bordered segmented track. The labels parameter is
// preserved for accessibility labels/tooltips and is never rendered as visible text.
func WorkspaceSwitcher(c *ui.Context, pal Palette, active *Workspace, labels []string) ui.Element {
	chatLabel := "糖包"
	codeLabel := "糖码"
	if len(labels) > 0 && labels[0] != "" {
		chatLabel = labels[0]
	}
	if len(labels) > 1 && labels[1] != "" {
		codeLabel = labels[1]
	}

	cur := WorkspaceChat
	if active != nil {
		cur = *active
	}

	group := ui.Row(c).
		Shrink(0).
		AlignItems(ui.Center).
		Padding(2).
		Gap(2).
		Radius(RadiusBtn).
		Background(pal.Surface0).
		Border(1, pal.Border).
		Role(ui.RoleGroup).
		Label("工作区切换")

	items := [2]struct {
		ws    Workspace
		label string
		icon  string
	}{
		{WorkspaceChat, chatLabel, "tangbao"},
		{WorkspaceCode, codeLabel, "code"},
	}

	group.Children(func() {
		for _, item := range items {
			c.Key(item.label)
			isActive := cur == item.ws
			btn := ui.ButtonBase(c).
				Size(32, 32).
				Radius(RadiusBtnSM).
				Center().
				Checked(isActive).
				Label(item.label).
				Tooltip(item.label)
			bg := ui.Transparent
			border := ui.Transparent
			fg := pal.TextMuted
			switch {
			case isActive:
				bg, border, fg = ActiveToggleColors(pal)
			case btn.Pressed():
				bg = pal.SurfacePressed
				fg = pal.TextPrimary
			case btn.Hovered():
				bg = pal.SurfaceHover
				fg = pal.TextPrimary
			}
			InteractiveCursor(btn)
			btn.Background(bg).Border(1, border).Transition(ColorTransition(c)).FocusRing(true)
			btn.Children(func() {
				IconView(c, item.icon, IconSizeMD, fg)
			})
			if btn.Clicked() && active != nil && *active != item.ws {
				*active = item.ws
				group.SetChanged()
			}
		}
	})
	return group
}

// SidebarShell renders the collapsible 288px / 56px navigation sidebar with a
// 1px right border, 45px top tool bar with a continuous 1px bottom divider,
// flexible body region, and bottom brand/settings footer.
func SidebarShell(c *ui.Context, pal Palette, collapsed bool, header, body, footer func()) ui.Element {
	w := SidebarWidth
	if collapsed {
		w = SidebarRailWidth
	}
	return SidebarShellWidth(c, pal, collapsed, w, header, body, footer)
}

// SidebarShellWidth renders the borderless Arc-style navigation sidebar
// sitting directly on pal.CanvasBg with explicit width.
func SidebarShellWidth(c *ui.Context, pal Palette, collapsed bool, width float32, header, body, footer func()) ui.Element {
	shell := ui.Column(c).Font(FontSans).
		FillHeight().
		Shrink(0).
		Clip().
		Background(pal.CanvasBg).
		Label("侧栏")
	if width > 0 {
		shell.Width(width)
	} else if collapsed {
		shell.Width(SidebarRailWidth)
	} else {
		shell.FillWidth()
	}

	shell.Children(func() {
		if header != nil {
			hRow := ui.Row(c).
				FillWidth().
				Height(HeaderHeight).
				Shrink(0).
				AlignItems(ui.Center).
				Gap(Space1)
			if collapsed {
				hRow.Justify(ui.Center).PaddingX(Space1)
			} else {
				hRow.PaddingX(10)
			}
			hRow.Children(header)
		}

		bodyCol := ui.Column(c).
			FillWidth().
			Grow(1).
			MinHeight(0).
			Clip()
		if body != nil {
			bodyCol.Children(body)
		}

		if footer != nil {
			ui.Box(c).FillWidth().Shrink(0).Padding(Space1, 0, Space1, 0).Children(footer)
		}
	})
	return shell
}

// NavSectionHeader renders the sidebar group header.
func NavSectionHeader(c *ui.Context, pal Palette, title string) ui.Element {
	return ui.Row(c).
		FillWidth().
		Shrink(0).
		Padding(8, 10, 4, 10).
		Children(func() {
			ui.Text(c, strings.ToUpper(title)).Font(FontSans).
				FontSize(TextNav).
				FontWeight(600).
				LetterSpacing(0.6).
				TextColor(pal.TextMuted).
				SingleLine()
		})
}

// NavRow renders a sidebar navigation row (px-2.5/10px py-2/8px, 14px text,
// hover surface-2, optional 14px leading vector icon).
func NavRow(c *ui.Context, pal Palette, title, meta string, active bool, icon string) ui.Element {
	btn := ui.ButtonBase(c).
		Label(title).
		FillWidth().
		Padding(8, 10).
		Radius(RadiusBtn).
		Justify(ui.Start).
		AlignItems(ui.Center).
		Gap(Space2).
		Checked(active)

	hovered := btn.Hovered() && !btn.IsDisabled()
	pressed := btn.Pressed() && !btn.IsDisabled()

	bg := ui.Transparent
	border := ui.Transparent
	titleColor := pal.TextSecondary
	iconColor := pal.TextMuted
	weight := 400
	switch {
	case active:
		bg = pal.SheetBg
		border = pal.SheetBorder
		titleColor = pal.TextPrimary
		iconColor = pal.Brand
		weight = 600
	case pressed:
		bg = pal.SurfacePressed
		titleColor = pal.TextPrimary
		iconColor = pal.TextPrimary
	case hovered:
		bg = pal.SurfaceHover
		titleColor = pal.TextPrimary
		iconColor = pal.TextPrimary
	}
	InteractiveCursor(btn)
	btn.Background(bg).Border(1, border).Transition(ColorTransition(c))
	btn.FocusRing(true)

	btn.Children(func() {
		wrap := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(Space2).Children(func() {
			if icon != "" && Icon(icon) != nil {
				IconView(c, icon, IconSizeSM, iconColor)
			}
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, title).FontSize(TextFootnote).FontWeight(weight).TextColor(titleColor).SingleLine()
				if meta != "" {
					ui.Text(c, meta).FontSize(TextMicro).TextColor(pal.TextMuted).SingleLine()
				}
			})
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	return btn
}

// RailButton renders a 32x32 (MD/r8) icon button for the 56px collapsed sidebar rail.
func RailButton(c *ui.Context, pal Palette, icon, tooltip string, active bool) ui.Element {
	btn := ui.ButtonBase(c).
		Size(ButtonHeightMD, ButtonHeightMD).
		Center().
		Radius(RadiusBtnMD).
		Shrink(0).
		Checked(active)
	if tooltip != "" {
		btn.Label(tooltip).Tooltip(tooltip)
	} else {
		btn.Label(icon)
	}

	hovered := btn.Hovered() && !btn.IsDisabled()
	pressed := btn.Pressed() && !btn.IsDisabled()

	bg := ui.Transparent
	border := ui.Transparent
	fg := pal.TextSecondary
	switch {
	case active:
		bg, border, fg = ActiveToggleColors(pal)
	case pressed:
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
	case hovered:
		bg = pal.SurfaceHover
		fg = pal.TextPrimary
	}
	InteractiveCursor(btn)
	btn.Background(bg).Border(1, border).Transition(ColorTransition(c))
	btn.FocusRing(true)
	btn.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			IconView(c, icon, IconSizeMD, fg)
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	return btn
}

// BrandFooter renders the single-line sidebar bottom footer with the 20px
// “糖包” brand emblem and the settings gear action (gear-only when collapsed).
func BrandFooter(c *ui.Context, pal Palette, collapsed bool, onSettings func()) ui.Element {
	if collapsed {
		return ui.Column(c).
			FillWidth().
			Padding(6, 0).
			AlignItems(ui.Center).
			Children(func() {
				if RailButton(c, pal, "settings", "设置", false).Clicked() && onSettings != nil {
					onSettings()
				}
			})
	}

	return ui.Row(c).
		FillWidth().
		Padding(8, 10).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(Space2).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(Space2).Shrink(0).Children(func() {
				ui.Box(c).
					Size(IconSizeLG, IconSizeLG).
					Radius(RadiusBtnXS).
					Background(pal.BrandSubtle).
					Center().
					Shrink(0).
					Children(func() {
						IconView(c, "tangbao", IconSizeSM, pal.Brand)
					})
				ui.Text(c, "糖包").Font(FontSans).
					FontSize(TextNav).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					SingleLine()
			})
			if IconButton(c, pal, "settings", "设置", false).Clicked() && onSettings != nil {
				onSettings()
			}
		})
}
