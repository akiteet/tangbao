package cds

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

// Tone selects semantic status tinting for badges, chips, and callouts.
type Tone uint8

const (
	ToneNeutral Tone = iota
	ToneBrand
	ToneSuccess
	ToneWarning
	ToneDanger
)

// ButtonVariant selects the visual hierarchy of a CDS button.
type ButtonVariant uint8

const (
	ButtonPrimary ButtonVariant = iota
	ButtonSecondary
	ButtonGhost
	ButtonDanger
	ButtonGhostDanger
)

// ButtonSize selects a rung on the CDS button ladder:
// XS 24/r6, SM 28/r8, MD 32/r8, LG 40/r12.
type ButtonSize uint8

const (
	ButtonXS ButtonSize = iota
	ButtonSM
	ButtonMD
	ButtonLG
)

// ButtonMetrics returns (height, radius, horizontalPadding, fontSize) for size.
func ButtonMetrics(size ButtonSize) (height, radius, padX, fontSize float32) {
	switch size {
	case ButtonXS:
		return ButtonHeightXS, RadiusBtnXS, 8, TextCaption
	case ButtonSM:
		return ButtonHeightSM, RadiusBtnSM, 10, TextCaption
	case ButtonLG:
		return ButtonHeightLG, RadiusBtnLG, 16, TextBody
	default:
		return ButtonHeightMD, RadiusBtnMD, 12, TextFootnote
	}
}

// SurfaceCard builds a CDS card with a single closed 1px border (no double rings).
func SurfaceCard(c *ui.Context, pal Palette, radius float32) ui.Element {
	if radius <= 0 {
		radius = RadiusCard
	}
	return ui.Column(c).
		Background(pal.Surface2).
		Radius(radius).
		Border(1, pal.Border).
		Shadow(0, 1, 4, 0, pal.ShadowSM)
}

// FloatingSheet builds a top-level Arc floating workspace sheet sitting directly on pal.CanvasBg.
func FloatingSheet(c *ui.Context, pal Palette) ui.Element {
	return ui.Column(c).
		Fill().
		MinWidth(0).
		MinHeight(0).
		Background(pal.SheetBg).
		Radius(SheetRadius).
		Border(1, pal.SheetBorder).
		Shadow(0, 2, 12, 0, pal.ShadowSM).
		Clip()
}

// Split handle dimensions shared between FloatingSplit and the left sidebar resize handle.
const (
	SplitHandleThickness float32 = 3
	SplitHandleLength    float32 = 36
)

// SplitHandlePill renders the compact brand pill shown while hovering or dragging a split handle.
func SplitHandlePill(c *ui.Context, pal Palette, vertical bool) ui.Element {
	pill := ui.Box(c).
		Radius(2).
		Background(pal.Brand).
		Label("拖拽调整预览线").
		PassThrough()
	if vertical {
		return pill.Size(SplitHandleLength, SplitHandleThickness)
	}
	return pill.Size(SplitHandleThickness, SplitHandleLength)
}

// FloatingSplit arranges first and second across an Arc SplitGap gutter on pal.CanvasBg
// without a hard 1px full-height border line. The drag handle highlights with a subtle
// brand pill only while hovered or dragged. Returns true when *pct changed via drag.
func FloatingSplit(c *ui.Context, pal Palette, pct *float32, vertical bool, first, second func()) bool {
	return FloatingSplitWithCommit(c, pal, pct, vertical, first, second, nil)
}

// FloatingSplitWithCommit behaves like FloatingSplit and invokes onCommit once
// when a drag that modified *pct ends (pointer released), allowing callers to
// persist split ratios without writing to disk on every drag pixel.
func FloatingSplitWithCommit(c *ui.Context, pal Palette, pct *float32, vertical bool, first, second func(), onCommit func(float32)) bool {
	container := ui.Row(c)
	if vertical {
		container = ui.Column(c)
	}
	container.
		Fill().
		AlignItems(ui.Stretch).
		MinWidth(0).
		MinHeight(0)

	curPct := float32(50)
	if pct != nil {
		curPct = *pct
	}
	curPct = min(max(curPct, 5), 95)
	share := curPct / 100
	const minPanePx float32 = 40

	changed := false
	bounds := container.Bounds()
	total := bounds.W
	if vertical {
		total = bounds.H
	}

	container.Children(func() {
		slotA := ui.Box(c).Grow(share).Shrink(1)
		if vertical {
			slotA.FillWidth().MinWidth(0).MinHeight(minPanePx)
		} else {
			slotA.FillHeight().MinHeight(0).MinWidth(minPanePx)
		}
		if first != nil {
			slotA.Children(first)
		}

		gutter := ui.Box(c).
			Shrink(0).
			Center().
			Role(ui.RoleSplitter).
			Label("调整分栏大小")
		if vertical {
			gutter.FillWidth().Height(SplitGap).Cursor(ui.CursorResizeNS)
		} else {
			gutter.FillHeight().Width(SplitGap).Cursor(ui.CursorResizeEW)
		}
		wasHeld := ui.Local(gutter, "splitWasHeld", func() bool { return false })
		dragDirty := ui.Local(gutter, "splitDragDirty", func() bool { return false })
		dx, dy, held := gutter.Dragged()
		hovered := gutter.Hovered()
		if held || hovered {
			gutter.Children(func() {
				SplitHandlePill(c, pal, vertical)
			})
		}
		if held && pct != nil && total > SplitGap+minPanePx*2 {
			delta := dx
			if vertical {
				delta = dy
			}
			if delta != 0 {
				avail := total - SplitGap
				nextFirst := min(max(share*avail+delta, minPanePx), avail-minPanePx)
				nextPct := nextFirst * 100 / avail
				if nextPct != *pct {
					*pct = nextPct
					changed = true
					*dragDirty = true
					container.SetChanged()
				}
			}
		}
		if held {
			*wasHeld = true
		} else if *wasHeld {
			*wasHeld = false
			if *dragDirty {
				*dragDirty = false
				if onCommit != nil && pct != nil {
					onCommit(*pct)
				}
			}
		}

		slotB := ui.Box(c).Grow(1 - share).Shrink(1)
		if vertical {
			slotB.FillWidth().MinWidth(0).MinHeight(minPanePx)
		} else {
			slotB.FillHeight().MinHeight(0).MinWidth(minPanePx)
		}
		if second != nil {
			slotB.Children(second)
		}
	})
	return changed
}

// Panel builds a recessed CDS surface panel with a single closed 1px border.
func Panel(c *ui.Context, pal Palette, radius float32) ui.Element {
	if radius <= 0 {
		radius = RadiusPanel
	}
	return ui.Column(c).
		Background(pal.Surface0).
		Radius(radius).
		Border(1, pal.Border)
}

// Divider builds a crisp 1px horizontal separator.
func Divider(c *ui.Context, pal Palette) ui.Element {
	return ui.Box(c).Height(1).FillWidth().Background(pal.Border).Shrink(0)
}

// VerticalDivider builds a crisp 1px vertical separator.
func VerticalDivider(c *ui.Context, pal Palette) ui.Element {
	return ui.Box(c).Width(1).FillHeight().Background(pal.Border).Shrink(0)
}

// StatusDot builds a 7px semantic status indicator dot.
func StatusDot(c *ui.Context, pal Palette, status StatusKind) ui.Element {
	return ui.Box(c).
		Size(7, 7).
		Radius(RadiusPill).
		Background(StatusColor(pal, status)).
		Shrink(0)
}

// StatusDotAnimated renders a cohesive semantic status indicator: rotating
// spinner for running states, ringed dot for pending, solid dot otherwise.
func StatusDotAnimated(c *ui.Context, pal Palette, status StatusKind) ui.Element {
	return StatusIndicator(c, pal, status)
}

// OpticalTextOffset returns the vertical offset (in DIPs) that aligns a
// single-line UI label's visual cap/ideograph center with its flex line box
// center. On Windows, DirectWrite reports top-heavy OS/2 winAscent metrics
// (e.g. Segoe UI Ascent=1.079em, CapHeight=0.700em, Descent=0.251em), leaving
// extra headroom above glyphs compared to below the baseline.
func OpticalTextOffset(fontSize float32) float32 {
	if fontSize <= 0 {
		return 0
	}
	m := (ui.Font{Family: FontSans, Size: fontSize}).Metrics()
	if m.Ascent <= 0 {
		return 0
	}
	capH := fontSize * PrimaryCapHeightRatio()
	dy := (m.Descent - (m.Ascent - capH)) / 2
	limit := fontSize * 0.12
	if dy < -limit {
		return -limit
	}
	if dy > limit {
		return limit
	}
	return dy
}

func centeredLabel(c *ui.Context, label string, fontSize float32, weight int, fg ui.Color) ui.Element {
	return ui.Text(c, label).
		FontSize(fontSize).
		FontWeight(UIWeight(weight)).
		TextColor(fg).
		SingleLine().
		Top(OpticalTextOffset(fontSize))
}

// Badge builds a compact 22px pill badge with a single closed border and
// optically centered single-line label.
func Badge(c *ui.Context, pal Palette, label string, tone Tone) ui.Element {
	bg, border, fg := toneColors(pal, tone)
	return ui.Row(c).
		Height(22).
		Shrink(0).
		Center().
		Padding(0, 8).
		Radius(RadiusPill).
		Background(bg).
		Border(1, border).
		Children(func() {
			centeredLabel(c, label, TextMicro, WeightMedium, fg)
		})
}

// Button builds a medium (32/r8) CDS-styled button with a single closed border.
func Button(c *ui.Context, pal Palette, label string, variant ButtonVariant) ui.Element {
	return ButtonSized(c, pal, label, variant, ButtonMD)
}

// ButtonSized builds a CDS-styled button at the requested ladder size.
func ButtonSized(c *ui.Context, pal Palette, label string, variant ButtonVariant, size ButtonSize) ui.Element {
	h, rad, padX, fontSize := ButtonMetrics(size)
	b := ui.ButtonBase(c).
		Label(label).
		Height(h).
		PaddingX(padX).
		Radius(rad)
	hovered := b.Hovered() && !b.IsDisabled()
	pressed := b.Pressed() && !b.IsDisabled()
	bg, border, fg := buttonStateColors(pal, variant, hovered, pressed)
	b.Background(bg).Border(1, border).Transition(ColorTransition(c))
	InteractiveCursor(b)
	if (variant == ButtonPrimary || variant == ButtonSecondary) && !b.IsDisabled() {
		b.Shadow(0, 1, 3, 0, pal.ShadowSM)
	}
	b.FocusRing(true)
	b.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			centeredLabel(c, label, fontSize, WeightMedium, fg)
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	return b
}

// LabeledIconButton builds a CDS-styled button displaying both a leading icon and visible text label.
func LabeledIconButton(c *ui.Context, pal Palette, icon, text string, variant ButtonVariant, size ButtonSize) ui.Element {
	h, rad, padX, fontSize := ButtonMetrics(size)
	iconSz := IconSizeSM
	if size == ButtonXS {
		iconSz = IconSizeXS
	} else if size == ButtonLG {
		iconSz = IconSizeMD
	}
	b := ui.ButtonBase(c).
		Label(text).
		Height(h).
		PaddingX(padX).
		Radius(rad).
		Shrink(0)
	hovered := b.Hovered() && !b.IsDisabled()
	pressed := b.Pressed() && !b.IsDisabled()
	bg, border, fg := buttonStateColors(pal, variant, hovered, pressed)
	b.Background(bg).Border(1, border).Transition(ColorTransition(c))
	InteractiveCursor(b)
	if (variant == ButtonPrimary || variant == ButtonSecondary) && !b.IsDisabled() {
		b.Shadow(0, 1, 3, 0, pal.ShadowSM)
	}
	b.FocusRing(true)
	b.Children(func() {
		wrap := ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			if icon != "" {
				IconView(c, icon, iconSz, fg)
			}
			centeredLabel(c, text, fontSize, WeightMedium, fg)
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	return b
}

// HelpTipButton renders a compact circular "?" SVG button that opens a
// lightweight popover with help text when clicked, keeping forms and modals
// free of verbose inline explanations.
func HelpTipButton(c *ui.Context, pal Palette, text string) ui.Element {
	return HelpTipButtonWithTitle(c, pal, "", text)
}

// ActiveToggleColors returns the unified brand-tinted surface, border, and
// foreground colors for active/toggled icon buttons and toggle pills.
func ActiveToggleColors(pal Palette) (bg, border, fg ui.Color) {
	return pal.BrandSubtle, pal.Brand.Alpha(0.32), pal.Brand
}

// HelpTipButtonWithTitle renders a compact circular "?" SVG button that opens a
// lightweight popover with an optional title and help body when clicked.
func HelpTipButtonWithTitle(c *ui.Context, pal Palette, title, text string) ui.Element {
	body := strings.TrimSpace(text)
	head := strings.TrimSpace(title)
	if body == "" && head == "" {
		return ui.Element{}
	}
	btn := ui.ButtonBase(c).
		Size(20, 20).
		Radius(RadiusPill).
		Center().
		Shrink(0).
		Label("说明").
		Tooltip("查看说明")

	open := ui.Local(btn, "helpTipOpen", func() bool { return false })
	hovered := btn.Hovered() && !btn.IsDisabled()
	pressed := btn.Pressed() && !btn.IsDisabled()
	bg := ui.Transparent
	border := ui.Transparent
	fg := pal.TextMuted
	switch {
	case *open:
		bg, border, fg = ActiveToggleColors(pal)
	case pressed:
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
	case hovered:
		bg = pal.SurfaceHover
		fg = pal.TextPrimary
	}
	btn.Background(bg).Border(1, border).Transition(ColorTransition(c))
	InteractiveCursor(btn)
	btn.FocusRing(true)
	btn.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			IconView(c, "help", IconSizeSM, fg)
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	if btn.Clicked() {
		*open = !*open
	}
	if *open {
		ui.PopoverBase(c, btn, open, func(panel ui.Element) {
			panel.Column().
				Width(280).
				MaxWidth(320).
				Padding(Space3).
				Gap(Space1).
				Radius(RadiusPanel).
				Background(pal.Surface3).
				Border(1, pal.BorderStrong).
				Shadow(0, 6, 20, 0, pal.ShadowLG).
				Transition(EnterPop(c)).
				Label("说明")
			ApplyEnter(c, panel, MotionPop)
			if head != "" {
				ui.Text(c, head).
					FontSize(TextCaption).
					FontWeight(UIWeight(WeightSemibold)).
					TextColor(pal.TextPrimary).
					FillWidth().
					MinWidth(0)
			}
			if body != "" {
				ui.Text(c, body).
					FontSize(TextCaption).
					LineHeight(LineHeightUI).
					TextColor(pal.TextSecondary).
					FillWidth().
					MinWidth(0)
			}
		})
	}
	return btn
}

func toneColors(pal Palette, tone Tone) (bg, border, fg ui.Color) {
	switch tone {
	case ToneBrand:
		return pal.BrandSubtle, pal.Brand.Alpha(0.35), pal.Brand
	case ToneSuccess:
		return pal.SuccessSubtle, pal.Success.Alpha(0.35), pal.Success
	case ToneWarning:
		return pal.WarningSubtle, pal.Warning.Alpha(0.35), pal.Warning
	case ToneDanger:
		return pal.DangerSubtle, pal.Danger.Alpha(0.35), pal.Danger
	default:
		return pal.SurfaceHover, pal.Border, pal.TextSecondary
	}
}

func buttonStateColors(pal Palette, variant ButtonVariant, hovered, pressed bool) (bg, border, fg ui.Color) {
	switch variant {
	case ButtonPrimary:
		if pressed {
			return pal.BrandPressed, pal.BrandPressed, pal.BrandText
		}
		if hovered {
			return pal.BrandHover, pal.BrandHover, pal.BrandText
		}
		return pal.Brand, pal.Brand, pal.BrandText
	case ButtonDanger:
		if pressed {
			return pal.Danger.Alpha(0.88), pal.Danger, pal.BrandText
		}
		if hovered {
			return pal.Danger, pal.Danger, pal.BrandText
		}
		return pal.DangerSubtle, pal.Danger.Alpha(0.45), pal.Danger
	case ButtonGhostDanger:
		if pressed {
			return pal.DangerSubtle, pal.Danger.Alpha(0.65), pal.Danger
		}
		if hovered {
			return pal.DangerSubtle, pal.Danger.Alpha(0.45), pal.Danger
		}
		return ui.Transparent, ui.Transparent, pal.TextSecondary
	case ButtonGhost:
		if pressed {
			return pal.SurfacePressed, ui.Transparent, pal.TextPrimary
		}
		if hovered {
			return pal.SurfaceHover, ui.Transparent, pal.TextPrimary
		}
		return ui.Transparent, ui.Transparent, pal.TextSecondary
	default:
		if pressed {
			return pal.SurfacePressed, pal.BorderStrong, pal.TextPrimary
		}
		if hovered {
			return pal.SurfaceHover, pal.BorderStrong, pal.TextPrimary
		}
		return pal.Surface2, pal.Border, pal.TextPrimary
	}
}

// SegmentedTrack renders a single-bordered recessed track enclosing segmented options.
func SegmentedTrack(c *ui.Context, pal Palette, body func()) ui.Element {
	track := ui.Row(c).
		Shrink(0).
		Padding(2).
		Gap(2).
		Radius(RadiusBtn).
		Background(pal.Surface0).
		Border(1, pal.Border).
		AlignItems(ui.Center).
		Role(ui.RoleGroup)
	if body != nil {
		track.Children(body)
	}
	return track
}

// SegmentedOption renders one selectable segment inside a SegmentedTrack.
func SegmentedOption(c *ui.Context, pal Palette, label string, selected, disabled bool) ui.Element {
	btn := ui.ButtonBase(c).
		Height(ButtonHeightSM).
		Padding(0, 10).
		Radius(RadiusBtnXS).
		Center().
		Checked(selected).
		Disabled(disabled).
		Label(label)
	bg := ui.Transparent
	border := ui.Transparent
	fg := pal.TextSecondary
	weight := WeightMedium
	switch {
	case selected:
		bg = pal.SheetBg
		border = pal.Border
		fg = pal.TextPrimary
		weight = WeightSemibold
	case !disabled && btn.Pressed():
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
	case !disabled && btn.Hovered():
		bg = pal.SurfaceHover.Alpha(0.7)
		fg = pal.TextPrimary
	}
	if disabled {
		fg = pal.TextMuted
	}
	InteractiveCursor(btn)
	btn.Background(bg).Border(1, border).Transition(ColorTransition(c)).FocusRing(true)
	if selected && !disabled {
		btn.Shadow(0, 1, 2, 0, pal.ShadowSM)
	}
	btn.Children(func() {
		centeredLabel(c, label, TextCaption, weight, fg)
	})
	return btn
}

// ChoiceButton renders one standalone selectable text option with a crisp outer border.
func ChoiceButton(c *ui.Context, pal Palette, label string, selected, disabled bool) ui.Element {
	btn := ui.ButtonBase(c).
		Height(ButtonHeightSM).
		Padding(0, 10).
		Radius(RadiusBtnXS).
		Center().
		Checked(selected).
		Disabled(disabled).
		Label(label)
	bg := pal.Surface0
	border := pal.Border
	fg := pal.TextSecondary
	weight := WeightMedium
	switch {
	case selected:
		bg = pal.SheetBg
		border = pal.BorderStrong
		fg = pal.TextPrimary
		weight = WeightSemibold
	case !disabled && btn.Pressed():
		bg = pal.SurfacePressed
		border = pal.BorderStrong
		fg = pal.TextPrimary
	case !disabled && btn.Hovered():
		bg = pal.SurfaceHover
		border = pal.BorderStrong
		fg = pal.TextPrimary
	}
	if disabled {
		fg = pal.TextMuted
	}
	InteractiveCursor(btn)
	btn.Background(bg).Border(1, border).Transition(ColorTransition(c)).FocusRing(true)
	if selected && !disabled {
		btn.Shadow(0, 1, 2, 0, pal.ShadowSM)
	}
	btn.Children(func() {
		centeredLabel(c, label, TextCaption, weight, fg)
	})
	return btn
}
