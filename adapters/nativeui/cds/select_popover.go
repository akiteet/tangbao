package cds

import (
	"github.com/egoist/mygo/ui"
	"strings"
	"time"
)

// SelectOption describes one selectable item in a SelectPopover menu.
type SelectOption struct {
	Value       string
	Label       string
	Description string
	Group       string
	BrandHint   string
	Disabled    bool
}

// SelectPopoverConfig configures the trigger and popup menu behavior of SelectPopover.
type SelectPopoverConfig struct {
	TriggerLabel     string
	Placeholder      string
	Compact          bool // true = pill/chip trigger (topbar), false = full-width form trigger
	ShowBrand        bool
	Width            float32 // popover panel width (0 = default 280 or match trigger)
	MaxHeight        float32 // default 320
	FooterLabel      string
	OnFooter         func()
	AnchorLabel      string // accessibility label
	AnchorTarget     ui.Element
	CenterAnchor     bool
	KeepOpenOnSelect bool
	EffortLabel      string
	EffortOptions    []SelectOption
	EffortValue      string
	OnEffortSelect   func(string)
}

// CenterPopoverHorizontally keeps panel vertically anchored below/above anchor
// while centering it horizontally within target (when target bounds are available).
func CenterPopoverHorizontally(c *ui.Context, panel, anchor, target ui.Element, panelW float32) {
	panel.AttachTo(anchor, ui.AnchorBottom, ui.AnchorTop)
	tr := target.Bounds()
	ar := anchor.Bounds()
	if tr.W <= 0 || ar.W <= 0 {
		return
	}
	winW, _ := c.Size()
	const margin = float32(4)
	attachX := ar.X + ar.W/2 - panelW/2
	if winW > 0 {
		if attachX < margin {
			attachX = margin
		}
		if attachX+panelW > winW-margin {
			attachX = winW - margin - panelW
		}
	}
	desiredX := tr.X + (tr.W-panelW)/2
	minX, maxX := tr.X+margin, tr.X+tr.W-margin-panelW
	if winW > 0 {
		if minX < margin {
			minX = margin
		}
		if maxX > winW-margin-panelW {
			maxX = winW - margin - panelW
		}
	}
	if desiredX > maxX {
		desiredX = maxX
	}
	if desiredX < minX {
		desiredX = minX
	}
	if dx := desiredX - attachX; dx != 0 {
		panel.Left(dx)
	}
}

// SelectPopover renders a CDS-styled dropdown trigger and floating popover menu.
// Returns the chosen option and true on the frame an enabled option is clicked.
func SelectPopover(c *ui.Context, pal Palette, open *bool, selected string, options []SelectOption, cfg SelectPopoverConfig) (chosen SelectOption, changed bool) {
	displayLabel := cfg.Placeholder
	if displayLabel == "" {
		displayLabel = "请选择"
	}
	brandHint := ""
	hasSelection := false
	for _, opt := range options {
		if opt.Value == selected {
			hasSelection = true
			if opt.Label != "" {
				displayLabel = opt.Label
			} else if opt.Value != "" {
				displayLabel = opt.Value
			}
			brandHint = opt.BrandHint
			if brandHint == "" {
				brandHint = displayLabel + " " + opt.Value
			}
			break
		}
	}
	if !hasSelection && selected != "" {
		if _, model, ok := strings.Cut(selected, "\x00"); ok {
			displayLabel = model + "（已失效）"
		} else {
			displayLabel = selected
		}
	}
	if cfg.TriggerLabel != "" {
		displayLabel = cfg.TriggerLabel
	}

	a11yLabel := cfg.AnchorLabel
	if a11yLabel == "" {
		a11yLabel = displayLabel
	}

	trigger := ui.ButtonBase(c).
		Label(a11yLabel).
		AlignItems(ui.Center)

	if cfg.Compact {
		trigger.
			Tooltip(displayLabel).
			Height(ButtonHeightSM).
			MaxWidth(198).
			Padding(0, 10).
			Gap(6).
			Radius(RadiusPill).
			Shrink(0).
			Justify(ui.Center)
	} else {
		trigger.
			FillWidth().
			MinWidth(160).
			Height(36).
			Padding(0, 12).
			Gap(Space2).
			Radius(RadiusBtn).
			Justify(ui.SpaceBetween)
	}

	if open == nil {
		open = ui.Local(trigger, "open", func() bool { return false })
	}
	trigger.Expanded(*open)

	hovered := trigger.Hovered() && !trigger.IsDisabled()
	pressed := trigger.Pressed() && !trigger.IsDisabled()

	bg := pal.Surface2
	border := pal.Border
	switch {
	case pressed:
		bg = pal.SurfacePressed
		border = pal.BorderStrong
	case *open || hovered:
		bg = pal.SurfaceHover
		border = pal.BorderStrong
	}
	trigger.Background(bg).Border(1, border).Shadow(0, 1, 2, 0, pal.ShadowSM)
	trigger.FocusRing(true)

	fg := pal.TextPrimary
	if !hasSelection {
		fg = pal.TextMuted
	}
	textSize := TextFootnote
	if cfg.Compact {
		textSize = TextCaption
	}

	trigger.Children(func() {
		if cfg.Compact {
			if cfg.ShowBrand && hasSelection {
				BrandIcon(c, pal, IconSizeSM, brandHint)
			}
			ui.Text(c, displayLabel).MinWidth(0).
				FontSize(textSize).
				FontWeight(500).
				TextColor(fg).
				SingleLine()
			IconView(c, "chevron-down", IconSizeXS, pal.TextMuted)
			return
		}

		ui.Row(c).AlignItems(ui.Center).Gap(Space2).Grow(1).MinWidth(0).Children(func() {
			if cfg.ShowBrand && hasSelection {
				BrandIcon(c, pal, IconSizeMD, brandHint)
			}
			ui.Text(c, displayLabel).
				FontSize(textSize).
				FontWeight(500).
				TextColor(fg).
				SingleLine()
		})
		IconView(c, "chevron-down", IconSizeSM, pal.TextMuted)
	})

	if trigger.Clicked() {
		*open = !*open
	}

	wasOpen := ui.Local(trigger, "wasOpen", func() bool { return false })
	needReveal := ui.Local(trigger, "needReveal", func() bool { return false })
	if *open && !*wasOpen {
		*needReveal = true
	}
	*wasOpen = *open

	if *open {
		winW, winH := c.Size()
		panelW := cfg.Width
		if panelW <= 0 {
			anchorW := trigger.Bounds().W
			if !cfg.Compact && anchorW >= 200 {
				panelW = anchorW
			} else {
				panelW = 280
			}
		}
		if winW > 0 {
			maxAvailW := winW - Space4
			if maxAvailW < 200 {
				maxAvailW = 200
			}
			if panelW > maxAvailW {
				panelW = maxAvailW
			}
		}

		if cfg.CenterAnchor {
			if targetRect := cfg.AnchorTarget.Bounds(); targetRect.W > 0 {
				maxTargetW := max(float32(200), targetRect.W-Space6)
				if panelW > maxTargetW {
					panelW = maxTargetW
				}
			}
		}

		maxH := cfg.MaxHeight
		if maxH <= 0 {
			maxH = 320
		}
		if winH > 0 {
			maxAvailH := winH - Space8
			if maxAvailH < 160 {
				maxAvailH = 160
			}
			if maxH > maxAvailH {
				maxH = maxAvailH
			}
		}

		ui.PopoverBase(c, trigger, open, func(panel ui.Element) {
			if cfg.CenterAnchor {
				CenterPopoverHorizontally(c, panel, trigger, cfg.AnchorTarget, panelW)
			}
			panel.Width(panelW).
				MaxHeight(maxH).
				Margin(4, 0, 4, 0).
				Radius(12).
				Background(pal.Surface3).
				Border(1, pal.BorderStrong).
				Shadow(0, 12, 32, 0, pal.ShadowLG).
				Transition(EnterPop(c)).
				Clip()

			ui.Scroll(c).
				FillWidth().
				Grow(1).
				MinHeight(0).
				Padding(6).
				Gap(2).
				Children(func() {
					if len(options) == 0 {
						ui.Box(c).FillWidth().Padding(Space4).Center().Children(func() {
							ui.Text(c, "暂无可选项").
								FontSize(TextCaption).
								TextColor(pal.TextMuted)
						})
						return
					}

					lastGroup := ""
					for i, opt := range options {
						c.Key(i)
						if opt.Group != lastGroup {
							lastGroup = opt.Group
							if opt.Group != "" {
								topPad := float32(4)
								if i > 0 {
									topPad = 10
								}
								ui.Row(c).
									FillWidth().
									Padding(topPad, 8, 4, 8).
									AlignItems(ui.Center).
									Children(func() {
										ui.Text(c, opt.Group).
											FontSize(TextMicro).
											FontWeight(600).
											TextColor(pal.TextMuted).
											SingleLine()
									})
							}
						}

						rowLabel := opt.Label
						if rowLabel == "" {
							rowLabel = opt.Value
						}
						isSelected := opt.Value == selected

						row := ui.ButtonBase(c).
							FillWidth().
							Radius(RadiusBtn).
							Justify(ui.SpaceBetween).
							AlignItems(ui.Center).
							Gap(Space2).
							Label(rowLabel).
							Checked(isSelected).
							Disabled(opt.Disabled)
						if opt.Description == "" {
							row.Height(34).Padding(0, 10)
						} else {
							row.Padding(8, 10)
						}
						row.FocusRing(true)

						rowBg := ui.Transparent
						switch {
						case opt.Disabled:
							row.Opacity(0.45)
						case row.Pressed():
							rowBg = pal.SurfacePressed
						case row.Hovered():
							rowBg = pal.SurfaceHover
						case isSelected:
							rowBg = pal.BrandSubtle
						}
						row.Background(rowBg)

						labelWeight := 400
						if isSelected {
							labelWeight = 600
						}

						row.Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(Space2).Grow(1).MinWidth(0).Children(func() {
								if cfg.ShowBrand {
									BrandIcon(c, pal, IconSizeMD, opt.BrandHint, opt.Label, opt.Value)
								}
								ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
									ui.Text(c, rowLabel).
										FontSize(TextFootnote).
										FontWeight(labelWeight).
										TextColor(pal.TextPrimary).
										SingleLine().
										MinWidth(0).
										Shrink(1)
									if opt.Description != "" {
										ui.Text(c, opt.Description).
											FontSize(TextCaption).
											TextColor(pal.TextMuted).
											SingleLine().
											MinWidth(0).
											Shrink(1)
									}
								})
							})
							if isSelected {
								IconView(c, "check", IconSizeSM, pal.Brand)
							}
						})

						if *needReveal && isSelected {
							row.ScrollIntoView()
							*needReveal = false
						}

						if !opt.Disabled && row.Clicked() {
							if !cfg.KeepOpenOnSelect {
								*open = false
							}
							chosen = opt
							changed = true
						}
					}
				})

			if len(cfg.EffortOptions) > 0 {
				Divider(c, pal)
				effLabel := cfg.EffortLabel
				if effLabel == "" {
					effLabel = "思考强度"
				}
				renderEffortSlider(c, pal, effLabel, cfg)
			}

			if cfg.FooterLabel != "" {
				Divider(c, pal)
				ui.Row(c).
					FillWidth().
					Shrink(0).
					Padding(Space1).
					Children(func() {
						fBtn := ui.ButtonBase(c).
							FillWidth().
							Padding(8, 10).
							Radius(RadiusBtn).
							Justify(ui.Start).
							AlignItems(ui.Center).
							Gap(Space2).
							Label(cfg.FooterLabel)
						fBtn.FocusRing(true)
						if fBtn.Pressed() {
							fBtn.Background(pal.SurfacePressed)
						} else if fBtn.Hovered() {
							fBtn.Background(pal.SurfaceHover)
						}
						fBtn.Children(func() {
							IconView(c, "settings", IconSizeSM, pal.TextSecondary)
							ui.Text(c, cfg.FooterLabel).
								FontSize(TextCaption).
								FontWeight(500).
								TextColor(pal.TextSecondary).
								SingleLine()
						})
						if fBtn.Clicked() {
							*open = false
							if cfg.OnFooter != nil {
								cfg.OnFooter()
							}
						}
					})
			}
		})
	}

	return chosen, changed
}

func renderEffortSlider(c *ui.Context, pal Palette, label string, cfg SelectPopoverConfig) {
	index := 0
	for i, opt := range cfg.EffortOptions {
		if opt.Value == cfg.EffortValue {
			index = i
			break
		}
	}
	ui.Column(c).FillWidth().Shrink(0).Padding(Space2).Children(func() {
		ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, label).FontSize(TextCaption).TextColor(pal.TextSecondary)
			ui.Text(c, cfg.EffortOptions[index].Label).FontSize(TextCaption).FontWeight(600).TextColor(pal.Brand)
		})
		last := len(cfg.EffortOptions) - 1
		if last == 0 {
			return
		}
		value := float64(index)
		slider := ui.SliderBase(c, &value, 0, float64(last)).Step(1).FillWidth().Height(30).PaddingX(8).Label(label + "滑杆")
		slider.OnChange(func() {
			if cfg.OnEffortSelect != nil {
				cfg.OnEffortSelect(cfg.EffortOptions[int(value)].Value)
			}
		})
		fraction := float32(index) / float32(last)
		if !c.Preferences().ReduceMotion {
			fraction = slider.Animate("effort-position", fraction, 140*time.Millisecond)
		}
		rtl := c.Direction() == ui.RightToLeft
		slider.Draw(func(p *ui.Painter, r ui.Rect) {
			track := ui.Rect{X: r.X + 8, Y: r.Y + r.H/2 - 2, W: max(0, r.W-16), H: 4}
			p.Fill(track, pal.BorderStrong, 2)
			progress := track
			progress.W *= fraction
			x := track.X + progress.W
			if rtl {
				progress.X = track.X + track.W - progress.W
				x = progress.X
			}
			p.FillGradient(progress, ui.LinearGradient{From: pal.Brand.Alpha(0.38), To: pal.Brand, Angle: 90}, 2)
			p.Fill(ui.Rect{X: x - 8, Y: track.Y - 6, W: 16, H: 16}, pal.Brand.Alpha(0.22), 8)
			p.Fill(ui.Rect{X: x - 5, Y: track.Y - 3, W: 10, H: 10}, pal.Brand, 5)
		})
	})
}
