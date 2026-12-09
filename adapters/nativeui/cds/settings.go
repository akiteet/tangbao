package cds

import "github.com/egoist/mygo/ui"

// SettingsNavItem describes one category tab in SettingsNav.
type SettingsNavItem struct {
	Label string
	Icon  string
}

// SettingsNav renders the vertical category navigation rail for the Settings view.
func SettingsNav(c *ui.Context, pal Palette, items []SettingsNavItem, selected *int) ui.Element {
	cur := 0
	if selected != nil {
		if len(items) > 0 {
			if *selected < 0 {
				*selected = 0
			} else if *selected >= len(items) {
				*selected = len(items) - 1
			}
		}
		cur = *selected
	}

	nav := ui.Column(c).
		Width(208).
		FillHeight().
		Shrink(0).
		Background(pal.CanvasBg).
		Padding(Space4, Space2).
		Gap(4).
		Role(ui.RoleTabList).
		Label("设置分类")

	nav.Children(func() {
		for i, item := range items {
			active := i == cur
			btn := ui.ButtonBase(c).
				FillWidth().
				Padding(8, 12).
				Radius(RadiusBtn).
				Justify(ui.Start).
				AlignItems(ui.Center).
				Gap(Space2).
				Role(ui.RoleTab).
				Checked(active).
				Label(item.Label)

			hovered := btn.Hovered() && !btn.IsDisabled()
			pressed := btn.Pressed() && !btn.IsDisabled()

			bg := ui.Transparent
			border := ui.Transparent
			fg := pal.TextSecondary
			weight := 400
			switch {
			case active:
				bg = pal.SheetBg
				border = pal.SheetBorder
				fg = pal.TextPrimary
				weight = 600
			case pressed:
				bg = pal.SurfacePressed
				fg = pal.TextPrimary
			case hovered:
				bg = pal.SurfaceHover
				fg = pal.TextPrimary
			}
			InteractiveCursor(btn)
			btn.Background(bg).Border(1, border).Transition(ColorTransition(c))
			if active {
				btn.Shadow(0, 1, 3, 0, pal.ShadowSM)
			}
			btn.FocusRing(true)
			btn.Children(func() {
				if item.Icon != "" && Icon(item.Icon) != nil {
					IconView(c, item.Icon, IconSizeSM, fg)
				}
				ui.Text(c, item.Label).FontSize(TextFootnote).FontWeight(weight).TextColor(fg).SingleLine()
			})
			if btn.Clicked() && selected != nil && *selected != i {
				*selected = i
				nav.SetChanged()
			}
		}
	})
	return nav
}

// SettingRow renders one labeled settings row with optional description hint
// and a right-aligned interactive control slot.
func SettingRow(c *ui.Context, pal Palette, label, hint string, control func()) ui.Element {
	return SettingRowWithHelp(c, pal, label, hint, "", control)
}

// SettingRowWithHelp renders one labeled settings row with an optional "?" help popover
// next to the label, an optional data hint, and a right-aligned interactive control slot.
func SettingRowWithHelp(c *ui.Context, pal Palette, label, hint, helpText string, control func()) ui.Element {
	return ui.Row(c).
		FillWidth().
		Padding(12, 0).
		Gap(Space4).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(Space1).Children(func() {
					ui.Text(c, label).
						FontSize(TextFootnote).
						FontWeight(500).
						TextColor(pal.TextPrimary)
					if helpText != "" {
						HelpTipButton(c, pal, helpText)
					}
				})
				if hint != "" {
					ui.Text(c, hint).
						FontSize(TextCaption).
						LineHeight(1.45).
						TextColor(pal.TextMuted)
				}
			})
			if control != nil {
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(Space2).Children(control)
			}
		})
}

// SettingsSection groups related SettingRows under a heading inside a single-bordered card.
func SettingsSection(c *ui.Context, pal Palette, title, description string, body func()) ui.Element {
	return SettingsSectionWithAction(c, pal, title, description, nil, body)
}

// SettingsSectionWithAction groups related SettingRows under a heading with an optional
// right-aligned header action slot inside a single-bordered card.
func SettingsSectionWithAction(c *ui.Context, pal Palette, title, description string, action func(), body func()) ui.Element {
	return settingsSectionLayout(c, pal, title, description, "", action, body)
}

// SettingsSectionWithHelp groups related SettingRows under a heading with an optional
// "?" help popover and right-aligned header action slot inside a single-bordered card.
func SettingsSectionWithHelp(c *ui.Context, pal Palette, title, helpText string, action func(), body func()) ui.Element {
	return settingsSectionLayout(c, pal, title, "", helpText, action, body)
}

func settingsSectionLayout(c *ui.Context, pal Palette, title, description, helpText string, action func(), body func()) ui.Element {
	return ui.Column(c).
		FillWidth().
		Gap(Space2).
		Children(func() {
			if title != "" || description != "" || helpText != "" || action != nil {
				ui.Row(c).
					FillWidth().
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(Space3).
					Children(func() {
						ui.Column(c).Grow(1).MinWidth(0).Gap(Space1).Children(func() {
							if title != "" || helpText != "" {
								ui.Row(c).AlignItems(ui.Center).Gap(Space1).Children(func() {
									if title != "" {
										ui.Text(c, title).
											FontSize(TextHeading).
											FontWeight(600).
											TextColor(pal.TextPrimary).
											Role(ui.RoleHeading).
											Level(2)
									}
									if helpText != "" {
										HelpTipButton(c, pal, helpText)
									}
								})
							}
							if description != "" {
								ui.Text(c, description).
									FontSize(TextCaption).
									TextColor(pal.TextMuted)
							}
						})
						if action != nil {
							ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(Space2).Children(action)
						}
					})
			}
			card := SurfaceCard(c, pal, RadiusPanel).
				FillWidth().
				Padding(Space1, Space4).
				Dividers(1, pal.Border).
				Gap(Space1)
			if body != nil {
				card.Children(body)
			}
		})
}

// SettingsTableCard renders a crisp single-bordered card with hairline row dividers
// for minimalist list views.
func SettingsTableCard(c *ui.Context, pal Palette, body func()) ui.Element {
	card := SurfaceCard(c, pal, RadiusPanel).
		FillWidth().
		Padding(0, Space4).
		Dividers(1, pal.Border)
	if body != nil {
		card.Children(body)
	}
	return card
}

// DangerButton renders a medium (32/r8) destructive action button with danger styling.
func DangerButton(c *ui.Context, pal Palette, label string) ui.Element {
	return ButtonSized(c, pal, label, ButtonDanger, ButtonMD)
}
