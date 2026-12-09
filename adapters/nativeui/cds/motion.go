package cds

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

// EaseOutQuart provides a fast, decisive deceleration curve (1 - (1-t)^4)
// ideal for desktop UI entrances, drawers, and layout glides.
func EaseOutQuart(t float32) float32 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	u := 1 - t
	return 1 - u*u*u*u
}

// EaseOutBack provides a restrained overshoot curve for crisp pop-in toasts and pills.
func EaseOutBack(t float32) float32 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	const c1 = 1.15
	const c3 = c1 + 1
	u := t - 1
	return 1 + c3*u*u*u + c1*u*u
}

// EnsureOverlayHost keeps MyGo's persistent overlay root alive across idle frames.
// Without this, overlayRoot is recreated on the exact frame a modal/popover opens
// (born == currentFrame), which suppresses ElementTransition.Enter and drops Exit
// ghosts when the overlay closes. Call once per frame at the top of App.View.
func EnsureOverlayHost(c *ui.Context) {
	if c == nil {
		return
	}
	ui.Overlay(c, func() {})
}

// MotionPreset identifies a named CDS mount-entrance motion profile.
type MotionPreset uint8

const (
	MotionModal   MotionPreset = iota // centered modal/sheet: fade + Y 18->0 + scale 0.94->1
	MotionDrawer                      // right-edge drawer: fade + X 84->0
	MotionPalette                     // top command palette: fade + Y -14->0 + scale 0.96->1
	MotionPop                         // popover/dropdown: fade + Y 10->0 + scale 0.95->1
	MotionView                        // workspace/tab/diff pane switch: fade + Y 10->0
)

// ApplyEnter attaches a mount-enter animation to el via Keyframes.
// Unlike ElementTransition.Enter, this always runs on first mount even when el's
// parent was born on the same frame (e.g. DialogBase panel inside backdrop, or
// freshly mounted tab/view panes). Respects ReduceMotion automatically.
func ApplyEnter(c *ui.Context, el ui.Element, preset MotionPreset) ui.Element {
	if c == nil || c.Preferences().ReduceMotion {
		return el
	}
	var dur time.Duration
	var ease ui.Easing = EaseOutQuart
	switch preset {
	case MotionModal:
		dur = 175 * time.Millisecond
	case MotionDrawer:
		dur = 200 * time.Millisecond
	case MotionPalette:
		dur = 160 * time.Millisecond
		ease = ui.EaseOut
	case MotionPop:
		dur = 150 * time.Millisecond
		ease = ui.EaseOut
	case MotionView:
		dur = 160 * time.Millisecond
		ease = ui.EaseOut
	default:
		dur = 175 * time.Millisecond
	}

	p := el.Keyframes("cds-enter", []ui.Keyframe{
		{At: 0, Value: 0},
		{At: dur, Value: 1, Ease: ease},
	})
	if p >= 0.999 {
		return el
	}
	if p < 0 {
		p = 0
	}
	inv := 1 - p
	alpha := p * 1.35
	if alpha > 1 {
		alpha = 1
	}
	el.Opacity(alpha)
	switch preset {
	case MotionModal:
		sc := 0.98 + 0.02*p
		el.Translate(0, inv*8).Scale(sc, sc)
	case MotionDrawer:
		el.Translate(inv*14, 0)
	case MotionPalette:
		sc := 0.98 + 0.02*p
		el.Translate(0, -inv*8).Scale(sc, sc)
	case MotionPop:
		sc := 0.97 + 0.03*p
		el.Translate(0, inv*6).Scale(sc, sc)
	case MotionView:
		el.Translate(0, inv*8)
	}
	return el
}

// SmoothWidth animates an element's width (e.g. collapsible sidebar or split pane)
// smoothly when targetW changes, falling back to immediate width under ReduceMotion.
func SmoothWidth(c *ui.Context, el ui.Element, key any, targetW float32) float32 {
	if c == nil || c.Preferences().ReduceMotion {
		return targetW
	}
	return el.AnimateTo(key, targetW, ui.Animation{
		Duration: 220 * time.Millisecond,
		Ease:     EaseOutQuart,
	})
}

func buildArcPath(cx, cy, r, startRad, sweepRad float32) ui.Path {
	var p ui.Path
	if r <= 0 || sweepRad <= 0.001 {
		return p
	}
	const maxSteps = 48
	steps := max(8, int(math.Ceil(float64(sweepRad)/(math.Pi*2)*maxSteps)))
	for i := 0; i <= steps; i++ {
		ang := float64(startRad) + float64(sweepRad)*float64(i)/float64(steps)
		x := cx + r*float32(math.Cos(ang))
		y := cy + r*float32(math.Sin(ang))
		if i == 0 {
			p.MoveTo(x, y)
		} else {
			p.LineTo(x, y)
		}
	}
	return p
}

// paintPhase advances a repeating drawing at display refresh without rebuilding its view.
func paintPhase(p *ui.Painter, period time.Duration) float32 {
	p.AnimationFrame()
	return float32(p.Now().UnixNano()%int64(period)) / float32(period)
}

// Spinner renders a compact continuously rotating arc indicator for running/loading states.
// Under ReduceMotion, it renders a clean static partial ring.
func Spinner(c *ui.Context, pal Palette, size float32, color ui.Color) ui.Element {
	if size <= 0 {
		size = IconSizeXS
	}
	if color.A == 0 {
		color = pal.Brand
	}
	stroke := max(float32(1.5), size*0.14)
	el := ui.Box(c).Size(size, size).Shrink(0)
	animated := !c.Preferences().ReduceMotion
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		angle := -float32(math.Pi / 2)
		if animated {
			angle += paintPhase(p, 850*time.Millisecond) * 2 * math.Pi
		}
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		rad := min(r.W, r.H)/2 - stroke
		if rad <= 0 {
			return
		}
		var track ui.Path
		track.Circle(cx, cy, rad)
		p.StrokePath(&track, stroke, color.Alpha(0.18))

		arc := buildArcPath(cx, cy, rad, angle, float32(math.Pi*1.15))
		p.StrokePath(&arc, stroke, color)
	})
	return el
}

// ThinkingWave renders three subtle staggered-wave dots for active thinking/streaming states.
func ThinkingWave(c *ui.Context, pal Palette, color ui.Color) ui.Element {
	if color.A == 0 {
		color = pal.Brand
	}
	el := ui.Box(c).Size(20, 12).Shrink(0)
	animated := !c.Preferences().ReduceMotion
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		var phase float32
		if animated {
			phase = paintPhase(p, 1050*time.Millisecond)
		}
		cy := r.Y + r.H/2
		const dotR float32 = 2.0
		const gap float32 = 6.0
		startX := r.X + r.W/2 - gap
		for i := 0; i < 3; i++ {
			offsetY := float32(0)
			alpha := float32(0.75)
			if animated {
				rad := float64(phase)*2*math.Pi - float64(i)*0.9
				s := math.Sin(rad)
				if s > 0 {
					offsetY = -float32(s) * 2.2
				}
				alpha = float32(0.38 + 0.62*(0.5+0.5*s))
			}
			var dot ui.Path
			dot.Circle(startX+float32(i)*gap, cy+offsetY, dotR)
			p.FillPath(&dot, color.Alpha(alpha))
		}
	})
	return el
}

// ProgressRing renders a smooth anti-aliased circular progress ring (0..1)
// starting from 12 o'clock clockwise, animating value changes cleanly.
func ProgressRing(c *ui.Context, pal Palette, size, stroke, progress float32, fg, track ui.Color) ui.Element {
	if size <= 0 {
		size = 15
	}
	if stroke <= 0 {
		stroke = 2
	}
	if progress < 0 {
		progress = 0
	} else if progress > 1 {
		progress = 1
	}
	if fg.A == 0 {
		fg = pal.Brand
	}
	if track.A == 0 {
		track = pal.BorderStrong.Alpha(0.55)
	}
	el := ui.Box(c).Size(size, size).Shrink(0)
	shown := progress
	if c != nil && !c.Preferences().ReduceMotion {
		shown = el.Animate("cds-ring-progress", progress, 240*time.Millisecond)
		if shown < 0 {
			shown = 0
		} else if shown > 1 {
			shown = 1
		}
	}
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		rad := min(r.W, r.H)/2 - stroke/2 - 0.5
		if rad <= 0 {
			return
		}
		var bgPath ui.Path
		bgPath.Circle(cx, cy, rad)
		p.StrokePath(&bgPath, stroke, track)

		if shown >= 0.999 {
			var full ui.Path
			full.Circle(cx, cy, rad)
			p.StrokePath(&full, stroke, fg)
		} else if shown > 0.005 {
			arc := buildArcPath(cx, cy, rad, -float32(math.Pi/2), shown*float32(2*math.Pi))
			p.StrokePath(&arc, stroke, fg)
		}
	})
	return el
}

// StatusIndicator renders a cohesive semantic status indicator:
// a smooth rotating Spinner for StatusRunning, a crisp ringed dot for StatusPending,
// and clean solid dots for ready/success/error states (avoiding repetitive breathing dots).
func StatusIndicator(c *ui.Context, pal Palette, status StatusKind) ui.Element {
	switch status {
	case StatusRunning:
		return Spinner(c, pal, 11, pal.Brand)
	case StatusPending:
		col := pal.Warning
		el := ui.Box(c).Size(10, 10).Shrink(0)
		el.Draw(func(p *ui.Painter, r ui.Rect) {
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			var ring ui.Path
			ring.Circle(cx, cy, 4)
			p.StrokePath(&ring, 1.3, col.Alpha(0.5))
			var core ui.Path
			core.Circle(cx, cy, 2.2)
			p.FillPath(&core, col)
		})
		return el
	default:
		return StatusDot(c, pal, status)
	}
}

// EnterPop builds a snappy pop-in and fade-out transition for popovers, menus, and pills.
func EnterPop(c *ui.Context) ui.ElementTransition {
	m := EffectiveMotion(c)
	if m.ReduceMotion {
		return ui.ElementTransition{}
	}
	anim := ui.Animation{Duration: 190 * time.Millisecond, Ease: EaseOutQuart}
	return ui.ElementTransition{
		Animation: &anim,
		Enter:     &ui.Motion{Opacity: 0, Y: 10, Scale: 0.94},
		Exit:      &ui.Motion{Opacity: 0, Y: 6, Scale: 0.96},
	}
}

// EnterSheet builds a crisp modal/sheet entrance and exit transition.
func EnterSheet(c *ui.Context) ui.ElementTransition {
	m := EffectiveMotion(c)
	if m.ReduceMotion {
		return ui.ElementTransition{}
	}
	anim := ui.Animation{Duration: 230 * time.Millisecond, Ease: EaseOutQuart}
	return ui.ElementTransition{
		Animation: &anim,
		Enter:     &ui.Motion{Opacity: 0, Y: 18, Scale: 0.94},
		Exit:      &ui.Motion{Opacity: 0, Y: 12, Scale: 0.96},
	}
}

// EnterDrawer builds a right-edge slide-in and slide-out transition for drawers.
func EnterDrawer(c *ui.Context) ui.ElementTransition {
	m := EffectiveMotion(c)
	if m.ReduceMotion {
		return ui.ElementTransition{}
	}
	anim := ui.Animation{Duration: 240 * time.Millisecond, Ease: EaseOutQuart}
	return ui.ElementTransition{
		Animation: &anim,
		Enter:     &ui.Motion{Opacity: 0, X: 84},
		Exit:      &ui.Motion{Opacity: 0, X: 72},
	}
}

// EnterBackdrop builds a smooth backdrop fade-in and subtle modal exit transition
// for DialogBase backdrops (which sit directly under the persistent overlay root).
func EnterBackdrop(c *ui.Context) ui.ElementTransition {
	m := EffectiveMotion(c)
	if m.ReduceMotion {
		return ui.ElementTransition{}
	}
	anim := ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut}
	return ui.ElementTransition{
		Animation: &anim,
		Enter:     &ui.Motion{Opacity: 0},
		Exit:      &ui.Motion{Opacity: 0},
	}
}

// EnterToast builds a crisp toast enter/exit transition with subtle pop.
func EnterToast(c *ui.Context) ui.ElementTransition {
	m := EffectiveMotion(c)
	if m.ReduceMotion {
		return ui.ElementTransition{}
	}
	anim := ui.Animation{Duration: 220 * time.Millisecond, Ease: EaseOutBack}
	return ui.ElementTransition{
		Animation: &anim,
		Enter:     &ui.Motion{Opacity: 0, Y: 16, Scale: 0.94},
		Exit:      &ui.Motion{Opacity: 0, Y: -10, Scale: 0.95},
	}
}

// EnterAccordion builds a smooth height-collapsing reveal/hide for expanded sections.
func EnterAccordion(c *ui.Context) ui.ElementTransition {
	m := EffectiveMotion(c)
	if m.ReduceMotion {
		return ui.ElementTransition{}
	}
	anim := ui.Animation{Duration: 210 * time.Millisecond, Ease: EaseOutQuart}
	return ui.ElementTransition{
		Animation: &anim,
		Enter:     &ui.Motion{Opacity: 0, Y: -6, Collapse: true},
		Exit:      &ui.Motion{Opacity: 0, Y: -4, Collapse: true},
	}
}

// LayoutTransition builds a smooth position & size transition for collapsible panels.
func LayoutTransition(c *ui.Context) ui.ElementTransition {
	m := EffectiveMotion(c)
	if m.ReduceMotion {
		return ui.ElementTransition{}
	}
	anim := ui.Animation{Duration: 220 * time.Millisecond, Ease: EaseOutQuart}
	return ui.ElementTransition{
		Animation: &anim,
		Position:  true,
		Size:      true,
	}
}

// ColorTransition builds a smooth color interpolation transition for hover/active states.
func ColorTransition(c *ui.Context) ui.ElementTransition {
	m := EffectiveMotion(c)
	if m.ReduceMotion {
		return ui.ElementTransition{}
	}
	anim := ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}
	return ui.ElementTransition{
		Animation: &anim,
		Colors:    true,
	}
}

// SlideMatch builds a shared-element follow transition for active indicators.
func SlideMatch(c *ui.Context, match any) ui.ElementTransition {
	return EffectiveMotion(c).FollowTransition(match)
}

// ApplyPressVisual applies a spring micro-compression on an inner visual wrapper
// while leaving the outer interactive hit-test box unscaled.
func ApplyPressVisual(c *ui.Context, el ui.Element, pressed bool) ui.Element {
	if c == nil || c.Preferences().ReduceMotion {
		return el
	}
	target := float32(1.0)
	if pressed {
		target = 0.96
	}
	sc := el.AnimateTo("cds-press", target, ui.Animation{
		Spring: ui.SpringOptions{
			Duration: 150 * time.Millisecond,
			Bounce:   0.14,
		},
	})
	if sc < 0.999 {
		el.Scale(sc, sc)
	}
	return el
}

// InteractiveCursor sets a pointer cursor on enabled interactive elements.
func InteractiveCursor(el ui.Element) ui.Element {
	if !el.IsDisabled() {
		el.Cursor(ui.CursorPointer)
	}
	return el
}
