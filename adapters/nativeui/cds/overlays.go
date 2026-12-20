package cds

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// CommandItem describes one executable entry in CommandPalette.
type CommandItem struct {
	ID       string
	Title    string
	Subtitle string
	Category string
	Shortcut string
	Icon     string
}

// Drawer renders a 360px right-side overlay drawer while *open is true
// (collapsed by default). Clicking the backdrop, pressing Escape, or clicking
// the header close button sets *open to false.
func Drawer(c *ui.Context, pal Palette, open *bool, title string, body func()) ui.Element {
	if open == nil || !*open {
		return ui.Element{}
	}
	return ui.DialogBase(c, open, func(backdrop, panel ui.Element) {
		backdrop.Row().
			Justify(ui.End).
			AlignItems(ui.Stretch).
			Background(pal.Backdrop).
			Transition(EnterBackdrop(c))

		w, _ := c.Size()
		drawerW := DrawerWidth
		if w > 0 && w < drawerW {
			drawerW = w
		}

		panel.Width(drawerW).
			FillHeight().
			Background(pal.SheetBg).
			BorderWidth(0, 0, 0, 1).
			BorderColor(pal.SheetBorder).
			Shadow(-8, 0, 28, 0, pal.ShadowLG).
			Label(title)
		ApplyEnter(c, panel, MotionDrawer)

		ui.Row(c).
			FillWidth().
			Height(HeaderHeight).
			Shrink(0).
			PaddingX(Space4).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(Space2).
			Children(func() {
				ui.Text(c, title).
					FontSize(TextFootnote).
					FontWeight(WeightSemibold).
					TextColor(pal.TextPrimary).
					SingleLine()
				if IconButton(c, pal, "close", "关闭", false).Clicked() {
					*open = false
				}
			})

		sc := ui.Scroll(c).
			FillWidth().
			Grow(1).
			MinHeight(0).
			Padding(Space4).
			Gap(Space3)
		if body != nil {
			sc.Children(body)
		}
	})
}

// ModalShell renders a centered CDS modal dialog (default width 560px) while *open is true.
func ModalShell(c *ui.Context, pal Palette, open *bool, title string, body func()) ui.Element {
	return ModalShellSized(c, pal, open, title, ModalMaxWidth, 0, body)
}

// ModalShellSized renders a centered CDS modal dialog with explicit target width and maxHeight.
func ModalShellSized(c *ui.Context, pal Palette, open *bool, title string, width, maxHeight float32, body func()) ui.Element {
	if open == nil || !*open {
		return ui.Element{}
	}
	if width <= 0 {
		width = ModalMaxWidth
	}
	return ui.DialogBase(c, open, func(backdrop, panel ui.Element) {
		backdrop.Background(pal.Backdrop).Padding(Space6).Transition(EnterBackdrop(c))

		winW, winH := c.Size()
		maxW := width
		if winW > 0 {
			availW := winW - Space6*2
			if availW < 280 {
				availW = 280
			}
			if maxW > availW {
				maxW = availW
			}
		}

		panel.Width(maxW).
			Background(pal.SheetBg).
			Radius(SheetRadius).
			Border(1, pal.SheetBorder).
			Clip().
			Shadow(0, 14, 36, 0, pal.ShadowLG).
			Label(title)
		ApplyEnter(c, panel, MotionModal)

		if winH > 0 {
			availH := winH - Space6*2
			if availH < 200 {
				availH = 200
			}
			if maxHeight > 0 && maxHeight < availH {
				panel.MaxHeight(maxHeight)
			} else {
				panel.MaxHeight(availH)
			}
		} else if maxHeight > 0 {
			panel.MaxHeight(maxHeight)
		}

		if title != "" {
			ui.Row(c).
				FillWidth().
				Height(HeaderHeight+Space1).
				Shrink(0).
				PaddingX(Space4).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(Space2).
				BorderWidth(0, 0, 1, 0).
				BorderColor(pal.Border).
				Children(func() {
					ui.Text(c, title).
						FontSize(TextHeading).
						FontWeight(WeightSemibold).
						TextColor(pal.TextPrimary).
						Grow(1).
						MinWidth(0).
						SingleLine()
					if IconButton(c, pal, "close", "关闭", false).Clicked() {
						*open = false
					}
				})
		}

		content := ui.Column(c).FillWidth().Grow(1).MinHeight(0).MinWidth(0).Padding(Space4).Gap(Space3)
		if body != nil {
			content.Children(body)
		}
	})
}

// BoundedStatusBanner renders a single-tone status/error banner whose height is
// bounded by maxHeight via an internal scroll viewport so long messages never
// clip sibling footer actions out of dialogs or panels.
func BoundedStatusBanner(c *ui.Context, pal Palette, text string, tone Tone, maxHeight float32) ui.Element {
	if strings.TrimSpace(text) == "" {
		return ui.Element{}
	}
	if maxHeight <= 0 {
		maxHeight = 120
	}
	bg, border, fg, icon := pal.Surface2, pal.BorderStrong, pal.TextSecondary, "info"
	switch tone {
	case ToneDanger:
		bg, border, fg, icon = pal.DangerSubtle, pal.Danger, pal.Danger, "warning"
	case ToneSuccess:
		bg, border, fg, icon = pal.SuccessSubtle, pal.Success.Alpha(0.45), pal.Success, "check"
	case ToneWarning:
		bg, border, fg, icon = pal.WarningSubtle, pal.Warning.Alpha(0.5), pal.Warning, "warning"
	}
	return ui.Row(c).
		FillWidth().
		Shrink(0).
		Padding(Space2, Space3).
		Radius(RadiusBtn).
		Background(bg).
		Border(1, border).
		AlignItems(ui.Start).
		Gap(Space2).
		Children(func() {
			ui.Box(c).Padding(2, 0, 0, 0).Shrink(0).Children(func() {
				IconView(c, icon, IconSizeSM, fg)
			})
			ui.Scroll(c).
				Grow(1).
				MinWidth(0).
				MaxHeight(maxHeight).
				Children(func() {
					ui.Text(c, text).
						FontSize(TextCaption).
						LineHeight(LineHeightUI).
						TextColor(fg).
						FillWidth().
						MinWidth(0).
						Selectable()
				})
		})
}

// SettingsModal renders the centered floating Settings card (max 1152x720)
// with safe clearance below native OS title-bar controls and a top-right close button.
func SettingsModal(c *ui.Context, pal Palette, open *bool, body func()) ui.Element {
	if open == nil || !*open {
		return ui.Element{}
	}
	return ui.DialogBase(c, open, func(backdrop, panel ui.Element) {
		winW, winH := c.Size()
		bar := c.TitleBar()
		topPad := Space6
		if bar.Height > 0 {
			topPad = bar.Height + 8
		}
		cardW := SettingsModalMaxWidth
		if winW > 0 {
			cardW = min(SettingsModalMaxWidth, max(320, winW-48))
		}
		cardH := SettingsModalMaxHeight
		if winH > 0 {
			cardH = min(SettingsModalMaxHeight, max(300, winH-topPad-Space6))
		}

		backdrop.Background(pal.Backdrop).Padding(topPad, Space6, Space6, Space6).Transition(EnterBackdrop(c))
		panel.Size(cardW, cardH).
			Background(pal.SheetBg).
			Radius(SheetRadius).
			Border(1, pal.SheetBorder).
			Clip().
			Shadow(0, 20, 48, 0, pal.ShadowLG).
			Label("偏好与密钥设置")
		ApplyEnter(c, panel, MotionModal)

		content := ui.Column(c).Fill().MinHeight(0).MinWidth(0)
		if body != nil {
			content.Children(body)
		}

		closeBtn := IconButton(c, pal, "close", "关闭设置", false).
			Absolute().
			Top(14).
			Right(14)
		if closeBtn.Clicked() {
			*open = false
		}
	})
}

// CommandPalette renders a searchable command launcher overlay while *open is true.
func CommandPalette(c *ui.Context, pal Palette, open *bool, query *string, items []CommandItem, onRun func(id string)) ui.Element {
	if open == nil || !*open {
		return ui.Element{}
	}
	return ui.DialogBase(c, open, func(backdrop, panel ui.Element) {
		backdrop.Justify(ui.Start).
			AlignItems(ui.Center).
			Padding(72, Space4, Space4, Space4).
			Background(pal.Backdrop).
			Transition(EnterBackdrop(c))

		winW, _ := c.Size()
		panelW := ModalMaxWidth
		if winW > 0 && winW-Space8 < panelW {
			panelW = winW - Space8
			if panelW < 280 {
				panelW = 280
			}
		}

		panel.Width(panelW).
			MaxHeight(460).
			Background(pal.Surface3).
			Radius(RadiusCard).
			Border(1, pal.BorderStrong).
			Clip().
			Shadow(0, 16, 40, 0, pal.ShadowLG).
			Label("命令面板")
		ApplyEnter(c, panel, MotionPalette)

		q := query
		if q == nil {
			q = ui.Local(panel, "query", func() string { return "" })
		}
		activeIdx := ui.Local(panel, "activeIdx", func() int { return 0 })
		lastQuery := ui.Local(panel, "lastQuery", func() string { return "" })
		reveal := ui.Local(panel, "reveal", func() bool { return false })

		var in ui.Element
		ui.Row(c).
			FillWidth().
			Height(48).
			Shrink(0).
			PaddingX(Space4).
			AlignItems(ui.Center).
			Gap(Space2).
			BorderWidth(0, 0, 1, 0).
			BorderColor(pal.Border).
			Children(func() {
				IconView(c, "search", IconSizeMD, pal.TextMuted)
				in = ui.TextInputBase(c, q).
					Label("搜索命令").
					Placeholder("搜索会话、任务或命令...").
					PlaceholderColor(pal.TextMuted).
					FontSize(TextFootnote).
					TextColor(pal.TextPrimary).
					Grow(1).
					AutoFocus().
					FocusRing(false)
				Chip(c, pal, "ESC", ToneNeutral)
			})

		filtered := filterCommandItems(items, *q)
		// A new query starts at the top of the list and brings it into view.
		if *lastQuery != *q {
			*lastQuery = *q
			*activeIdx = 0
			*reveal = true
		}
		if activeIdx != nil {
			if len(filtered) == 0 {
				*activeIdx = 0
			} else if *activeIdx >= len(filtered) {
				*activeIdx = len(filtered) - 1
			} else if *activeIdx < 0 {
				*activeIdx = 0
			}
		}

		if in.Shortcut(0, ui.KeyEscape) {
			*open = false
		}
		if len(filtered) > 0 && activeIdx != nil {
			switch {
			case in.Shortcut(0, ui.KeyDown) || panel.OverlayShortcut(0, ui.KeyDown):
				*activeIdx = (*activeIdx + 1) % len(filtered)
				*reveal = true
			case in.Shortcut(0, ui.KeyUp) || panel.OverlayShortcut(0, ui.KeyUp):
				*activeIdx = (*activeIdx - 1 + len(filtered)) % len(filtered)
				*reveal = true
			case in.Submitted():
				chosen := filtered[*activeIdx]
				*open = false
				if onRun != nil {
					onRun(chosen.ID)
				}
			}
		}

		ui.Scroll(c).
			FillWidth().
			Grow(1).
			MinHeight(0).
			Padding(Space2).
			Gap(2).
			Children(func() {
				if len(filtered) == 0 {
					ui.Box(c).FillWidth().Padding(Space6).Center().Children(func() {
						ui.Text(c, "没有匹配的命令").FontSize(TextCaption).TextColor(pal.TextMuted)
					})
					return
				}
				revealed := false
				defer func() {
					if revealed {
						*reveal = false
					}
				}()
				for i, item := range filtered {
					c.Key(i)
					row := ui.ButtonBase(c).
						FillWidth().
						Padding(8, 10).
						Radius(RadiusBtn).
						Justify(ui.SpaceBetween).
						AlignItems(ui.Center).
						Gap(Space2).
						Label(item.Title)
					row.FocusRing(true)

					isActive := activeIdx != nil && *activeIdx == i
					switch {
					case isActive:
						row.Background(pal.BrandSubtle)
					case row.Hovered():
						row.Background(pal.SurfaceHover)
					default:
						row.Background(ui.Transparent)
					}
					row.Transition(ColorTransition(c))
					if isActive && *reveal {
						row.ScrollIntoView()
						revealed = true
					}

					row.Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(Space2).Grow(1).MinWidth(0).Children(func() {
							if item.Icon != "" && Icon(item.Icon) != nil {
								IconView(c, item.Icon, IconSizeSM, pal.TextSecondary)
							}
							ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
								ui.Text(c, item.Title).FontSize(TextFootnote).FontWeight(WeightMedium).TextColor(pal.TextPrimary).SingleLine()
								if item.Subtitle != "" {
									ui.Text(c, item.Subtitle).FontSize(TextCaption).TextColor(pal.TextMuted).SingleLine()
								}
							})
						})
						ui.Row(c).AlignItems(ui.Center).Gap(Space1).Shrink(0).Children(func() {
							if item.Category != "" {
								ui.Text(c, item.Category).FontSize(TextMicro).TextColor(pal.TextMuted).SingleLine()
							}
							if item.Shortcut != "" {
								Chip(c, pal, item.Shortcut, ToneNeutral)
							}
						})
					})

					if row.Clicked() {
						*open = false
						if onRun != nil {
							onRun(item.ID)
						}
					}
				}
			})
	})
}

// ConfirmDialog renders a modal confirmation dialog with Chinese defaults and
// optional destructive danger button styling.
func ConfirmDialog(c *ui.Context, pal Palette, open *bool, title, message, confirmLabel, cancelLabel string, danger bool, onConfirm func()) ui.Element {
	if confirmLabel == "" {
		confirmLabel = "确认"
	}
	if cancelLabel == "" {
		cancelLabel = "取消"
	}
	return ModalShellSized(c, pal, open, title, 420, 0, func() {
		if message != "" {
			ui.Scroll(c).FillWidth().MaxHeight(260).MinWidth(0).Children(func() {
				ui.Text(c, message).
					FontSize(TextFootnote).
					LineHeight(LineHeightBody).
					TextColor(pal.TextSecondary).
					FillWidth().
					MinWidth(0)
			})
		}
		ui.Row(c).
			FillWidth().
			Shrink(0).
			Justify(ui.End).
			AlignItems(ui.Center).
			Gap(Space2).
			Margin(Space2, 0, 0, 0).
			Children(func() {
				if Button(c, pal, cancelLabel, ButtonSecondary).Clicked() && open != nil {
					*open = false
				}
				var confirmBtn ui.Element
				if danger {
					confirmBtn = DangerButton(c, pal, confirmLabel)
				} else {
					confirmBtn = Button(c, pal, confirmLabel, ButtonPrimary)
				}
				if confirmBtn.Clicked() {
					if open != nil {
						*open = false
					}
					if onConfirm != nil {
						onConfirm()
					}
				}
			})
	})
}

// ImageLightbox renders a centered enlarged image preview modal over a dark
// backdrop while *open is true. Clicking the backdrop, clicking the close
// button, or pressing Escape sets *open to false.
func ImageLightbox(c *ui.Context, pal Palette, open *bool, img *ui.Bitmap) ui.Element {
	return ImageLightboxWithPath(c, pal, open, img, "")
}

// ImageLightboxWithPath renders a centered enlarged image preview modal with copy-to-clipboard support.
func ImageLightboxWithPath(c *ui.Context, pal Palette, open *bool, img *ui.Bitmap, path string) ui.Element {
	if img == nil {
		return ui.Element{}
	}
	return ImageSourceLightboxWithPath(c, pal, open, img, path)
}

// ImageSourceLightboxWithPath renders a centered enlarged preview modal for any
// ui.ImageSource (*ui.Bitmap or *ui.SVG) with copy-to-clipboard support.
func ImageSourceLightboxWithPath(c *ui.Context, pal Palette, open *bool, src ui.ImageSource, path string) ui.Element {
	if open == nil || !*open || src == nil {
		return ui.Element{}
	}
	return ui.DialogBase(c, open, func(backdrop, panel ui.Element) {
		backdrop.Background(pal.Backdrop).Padding(Space6).Transition(EnterBackdrop(c))

		winW, winH := c.Size()
		if winW <= 0 {
			winW = 960
		}
		if winH <= 0 {
			winH = 720
		}
		maxW := min(float32(920), max(float32(240), winW-Space8*2))
		maxH := min(float32(680), max(float32(180), winH-Space8*2))

		var w, h float32
		switch s := src.(type) {
		case *ui.Bitmap:
			iw, ih := s.Size()
			w, h = float32(iw), float32(ih)
		case *ui.SVG:
			w, h = s.Size()
		}
		dispW, dispH := maxW-Space6, maxH-Space6
		if w > 0 && h > 0 {
			availW := max(float32(160), maxW-Space6)
			availH := max(float32(120), maxH-Space6)
			if max(w, h) < 220 {
				up := min(availW/w, availH/h, 320/max(w, h))
				if up > 1 {
					w *= up
					h *= up
				}
			}
			scale := min(availW/w, availH/h, 1)
			dispW = w * scale
			dispH = h * scale
		}

		copiedUntil := ui.Local(panel, "lightbox-copied", func() time.Time { return time.Time{} })
		copyCurrent := func() {
			if path == "" {
				return
			}
			if err := CopyImageFileToClipboard(path); err == nil {
				*copiedUntil = time.Now().Add(1800 * time.Millisecond)
				c.Invalidate()
			}
		}

		panel.Background(pal.Surface1).
			Radius(RadiusModal).
			Border(1, pal.BorderStrong).
			Clip().
			Shadow(0, 16, 44, 0, pal.ShadowLG).
			Padding(Space3).
			Label("图片预览")
		ApplyEnter(c, panel, MotionModal)

		if path != "" && panel.OverlayShortcut(ui.Cmd, ui.KeyC) {
			copyCurrent()
		}

		imgBox := ui.Box(c).
			MinWidth(max(dispW, 180)).
			MinHeight(max(dispH, 120)).
			Center().
			Children(func() {
				ui.Image(c, src).Size(dispW, dispH).Fit(ui.Contain).Radius(RadiusPanel)
			})
		if path != "" {
			imgBox.ContextMenu(func(m *ui.Menu) {
				if m.Item("复制图片").Chosen() {
					copyCurrent()
				}
				if m.Item("复制文件路径").Chosen() {
					c.WriteClipboard(path)
				}
			})
		}

		ui.Row(c).
			Absolute().
			Top(Space2).
			Right(Space2).
			AlignItems(ui.Center).
			Gap(Space1).
			Children(func() {
				if path != "" {
					justCopied := !copiedUntil.IsZero() && time.Now().Before(*copiedUntil)
					copyTip := "复制图片到剪贴板 (Ctrl+C)"
					if justCopied {
						copyTip = "已复制图片"
					}
					copyBtn := ui.ButtonBase(c).
						Size(ButtonHeightSM, ButtonHeightSM).
						Radius(RadiusPill).
						Center().
						Background(pal.Surface2.Alpha(0.92)).
						Border(1, pal.BorderStrong).
						Label("复制图片").
						Tooltip(copyTip)
					if copyBtn.Pressed() {
						copyBtn.Background(pal.SurfacePressed)
					} else if copyBtn.Hovered() {
						copyBtn.Background(pal.SurfaceHover)
					}
					copyBtn.Children(func() {
						icon := "copy"
						fg := pal.TextPrimary
						if justCopied {
							icon = "check"
							fg = pal.Success
						}
						IconView(c, icon, IconSizeSM, fg)
					})
					if copyBtn.Clicked() {
						copyCurrent()
					}
				}

				closeBtn := ui.ButtonBase(c).
					Size(ButtonHeightSM, ButtonHeightSM).
					Radius(RadiusPill).
					Center().
					Background(pal.Surface2.Alpha(0.92)).
					Border(1, pal.BorderStrong).
					Label("关闭预览").
					Tooltip("关闭预览")
				if closeBtn.Pressed() {
					closeBtn.Background(pal.SurfacePressed)
				} else if closeBtn.Hovered() {
					closeBtn.Background(pal.SurfaceHover)
				}
				closeBtn.Children(func() {
					IconView(c, "close", IconSizeSM, pal.TextPrimary)
				})
				if closeBtn.Clicked() {
					*open = false
				}
			})
	})
}

func filterCommandItems(items []CommandItem, query string) []CommandItem {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return items
	}
	out := make([]CommandItem, 0, len(items))
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Title), q) ||
			strings.Contains(strings.ToLower(it.Subtitle), q) ||
			strings.Contains(strings.ToLower(it.Category), q) ||
			strings.Contains(strings.ToLower(it.ID), q) {
			out = append(out, it)
		}
	}
	return out
}
