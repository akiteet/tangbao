package nativeui

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/tangma"
)

const (
	desktopPetDefaultW float32 = 58
	desktopPetDefaultH float32 = 58
)

// desktopPetOptions configures the frameless entrance Bot mascot perched on the
// top-right edge of the Bot chat composer.
type desktopPetOptions struct {
	Avatar       tangma.CompanionAvatar
	State        CompanionState
	Slug         string
	Name         string
	Label        string // interactive hit-box accessibility label
	AvatarLabel  string // mascot canvas accessibility label
	Tooltip      string
	ActiveCount  int
	PendingCount int
	Expanded     bool
	Width        float32
	Height       float32
}

// Local coordinates are DIPs relative to ground center; negative Y points up.
type petPoint struct{ x, y float32 }

func (a petPoint) add(x, y float32) petPoint { return petPoint{a.x + x, a.y + y} }

type petLimb struct {
	root, bend, tip petPoint // shoulder->elbow->hand or hip->knee->foot
}

type petCue uint8

const (
	petNoCue petCue = iota
	petWave
	petTap
	petThink
	petSparkle
	petSleep
)

type petPose struct {
	shadow                     petPoint
	shadowWidth, shadowOpacity float32
	hip, torso, neck, head     petPoint
	headTilt, headSX, headSY   float32
	backArm, frontArm          petLimb
	backLeg, frontLeg          petLimb
	scarfTip, cueAt            petPoint
	cueStrength                float32
	cue                        petCue
	pulse                      float32
	blink                      float32
	lift                       float32
	handOverHead, alert        bool
}

type petMetrics struct{ cx, groundY, scale float32 }

func (m petMetrics) point(v petPoint) [2]float32 {
	return [2]float32{m.cx + v.x*m.scale, m.groundY + v.y*m.scale}
}

func (m petMetrics) oval(at petPoint, w, h float32) ui.Rect {
	v := m.point(at)
	return ui.Rect{
		X: v[0] - w*m.scale/2,
		Y: v[1] - h*m.scale/2,
		W: w * m.scale,
		H: h * m.scale,
	}
}

// sampleDesktopPetPose returns the animated pose at tSec for state.
func sampleDesktopPetPose(state CompanionState, tSec float64, hovered bool, pendingCount int) petPose {
	return composeDesktopPetPose(state, tSec, hovered, pendingCount, -1, true)
}

// staticDesktopPetPose returns the ReduceMotion static pose for state.
func staticDesktopPetPose(state CompanionState, hovered bool, pendingCount int) petPose {
	return composeDesktopPetPose(state, 0, hovered, pendingCount, -1, false)
}

// naturalBlink returns a smooth [0, 1] blink envelope every ~4.6s with an
// occasional playful double-blink on every third cycle.
func naturalBlink(t float64) float32 {
	if t < 0 {
		t = -t
	}
	const period = 4.6
	u := math.Mod(t, period)
	if u >= 4.12 && u <= 4.30 {
		return float32(math.Sin(math.Pi * (u - 4.12) / 0.18))
	}
	if math.Mod(t, period*3) >= period*2 && u >= 4.36 && u <= 4.52 {
		return float32(math.Sin(math.Pi * (u - 4.36) / 0.16))
	}
	return 0
}

// idleCuriosity returns a gentle [-1, 1] micro-gesture curve that wakes once
// every 12 seconds for ~2.6 seconds (alternating left/right) and rests quietly
// at 0 the rest of the time.
func idleCuriosity(t float64) float32 {
	if t < 0 {
		t = -t
	}
	const cycle = 12.0
	u := math.Mod(t, cycle)
	if u < 9.4 {
		return 0
	}
	env := math.Sin(math.Pi * (u - 9.4) / 2.6)
	dir := 1.0
	if int(math.Floor(t/cycle))%2 == 1 {
		dir = -1.0
	}
	return float32(dir * env)
}

func composeDesktopPetPose(state CompanionState, t float64, hovered bool, pending int, clickAge float64, moving bool) petPose {
	if math.IsNaN(t) || math.IsInf(t, 0) {
		t = 0
	}
	state = normalizeCompanionState(state)
	// Wrap phase cleanly at 1000s so frequencies stay numerically stable.
	phase := math.Mod(t, 1000) * (2 * math.Pi)
	wave := func(hz float64) float32 {
		if !moving {
			return 0
		}
		return float32(math.Sin(phase * hz))
	}
	if pending > 0 {
		state = CompanionStateConfused
	}

	// Calm, natural base rhythm (slow 0.22Hz breathing, grounded stance).
	breath := wave(0.22)
	sway := wave(0.18)
	blink := float32(0)
	if moving && state != CompanionStateSleeping {
		blink = naturalBlink(t)
	}

	dx, dy, lean := float32(0), -0.55*breath, float32(0)
	tilt, stretch, lift := 1.1*sway, 0.011*breath, float32(0)
	lookX := float32(0)
	scarfWave := float32(0.35 * wave(0.45))

	p := petPose{
		alert: state == CompanionStateConfused,
		pulse: 0.5 + 0.5*wave(0.9),
		blink: blink,
	}

	// Arms are offsets from their shoulders; knees and soles are ground-relative
	// so breathing and crouching flex the knees while soles stay grounded.
	be, bh := petPoint{-3.2, 4.0}, petPoint{-4.2, 7.6}
	fe, fh := petPoint{3.2, 4.0}, petPoint{4.2, 7.6}
	bk, bf := petPoint{-3.8, -5.0}, petPoint{-5.2, -2.0}
	fk, ff := petPoint{3.8, -5.0}, petPoint{5.2, -2.0}

	switch state {
	case CompanionStateIdle:
		// Calm and grounded: gentle breathing + natural blink + rare curiosity tilt.
		// Strictly zero vertical lift and zero repetitive toe-tapping.
		cur := float32(0)
		if moving {
			cur = idleCuriosity(t)
		}
		dx = 0.25*sway + 0.55*cur
		tilt = 1.0*sway + 4.8*cur
		lookX = 0.9 * cur
		scarfWave = 0.25*wave(0.35) + 0.85*cur
		if cur > 0 {
			fe = petPoint{4.4, 3.2 - 1.2*cur}
			fh = petPoint{6.0 + 1.0*cur, 5.5 - 2.6*cur}
		} else if cur < 0 {
			ac := -cur
			be = petPoint{-4.4, 3.2 - 1.2*ac}
			bh = petPoint{-6.0 - 1.0*ac, 5.5 - 2.6*ac}
		}

	case CompanionStateWorking:
		beat, bounce := wave(2.6), wave(5.2)
		dy, lean, tilt = 0.8+0.55*bounce, 2.4, 6.5+1.8*bounce
		be, bh = petPoint{1.2, 3.8}, petPoint{7.5, 3.4 - 2.3*beat}
		fe, fh = petPoint{3.8, 3.8}, petPoint{10.5, 3.4 + 2.3*beat}
		bk.x, fk.x = -4.6-0.5*bounce, 5.2+0.5*bounce
		scarfWave = 0.75 * wave(1.4)
		p.cue, p.cueStrength = petTap, 0.45+0.35*beat

	case CompanionStateThinking:
		lean, tilt = -0.8, -7.2+3.2*sway
		dy = -0.35 * breath
		be, bh = petPoint{-4.5, 4.2}, petPoint{-1.8, 6.8}
		fe, fh = petPoint{7.2, 1.5}, petPoint{4.6, -4.4 + 0.4*breath}
		p.handOverHead = true
		p.cue, p.cueStrength = petThink, 0.45+0.3*wave(0.55)

	case CompanionStateSearching:
		scan := wave(0.45)
		lean, tilt, dx = 3.2, 7.5+3.5*scan, 1.3*scan
		lookX = scan
		be, bh = petPoint{-4.6, 2.8}, petPoint{-7.0, 2.2}
		fe, fh = petPoint{11.0, -7.2}, petPoint{8.5 + 1.2*scan, -18.5}
		bk.x, fk.x = -4.4+0.9*scan, 4.8+0.9*scan
		p.handOverHead = true

	case CompanionStateConfused:
		wiggle := wave(1.6)
		dy, lean, tilt = -0.6-0.5*wave(1.6), -0.6, -5.5+2.2*wiggle
		be, bh = petPoint{-4.5, 2.8}, petPoint{-6.5, 1.4}
		fe, fh = petPoint{11.0, -7.2}, petPoint{14.5 + 2.0*wiggle, -19.5}
		scarfWave = 0.65 * wiggle
		p.cue, p.cueStrength = petWave, 0.55+0.25*wiggle

	case CompanionStateHappy, CompanionStateDone:
		// Celebratory brief hop (entry mascot settles back to Idle after ~3.5s).
		apex := (1 + wave(1.2)) * 0.5
		lift = 3.8 * apex * apex
		dy, tilt, stretch = 0.8-1.2*apex, 4.0*wave(0.6), 0.028*(2*apex-1)
		be, bh = petPoint{-9.0, -5.0}, petPoint{-14.2, -11.5 - 1.8*apex}
		fe, fh = petPoint{9.0, -5.0}, petPoint{14.2, -11.5 - 1.8*apex}
		bk, bf = petPoint{-5.2, -5.2}, petPoint{-6.8 - 1.4*apex, -2.0 - 0.8*apex}
		fk, ff = petPoint{5.2, -5.2}, petPoint{6.8 + 1.4*apex, -2.0 - 0.8*apex}
		scarfWave = 1.1 * apex
		p.cue, p.cueStrength = petSparkle, 0.5+0.4*apex

	case CompanionStateFailed:
		sigh := wave(0.32)
		dy, lean, tilt = 2.4-0.45*sigh, -1.6, -10.8+1.6*sigh
		be, bh = petPoint{-2.4, 4.8}, petPoint{-1.8, 8.8}
		fe, fh = petPoint{2.4, 5.2}, petPoint{1.8, 9.2}
		bk.x, fk.x = -5.0, 5.0

	case CompanionStateSleeping:
		slow := wave(0.16)
		dx, dy, lean = 0.3*slow, 4.2-0.55*slow, -1.5
		tilt, stretch = -10.5+2.0*slow, 0.016*slow
		be, bh = petPoint{-3.0, 4.2}, petPoint{-2.0, 7.0}
		fe, fh = petPoint{3.4, 3.6}, petPoint{2.6, 6.4}
		bk, bf = petPoint{-5.2, -4.4}, petPoint{-6.8, -2.0}
		fk, ff = petPoint{5.8, -4.4}, petPoint{7.4, -2.0}
		p.cue, p.cueStrength = petSleep, 0.35+0.35*(0.5+0.5*slow)
	}

	// Natural subtle blink squash + micro-nod (works harmoniously on all portraits).
	if blink > 0 {
		dy += 0.35 * blink
		stretch -= 0.036 * blink
	}

	// Friendly responsive hover perk-up + greeting wave.
	if hovered {
		dy -= 1.3
		stretch += 0.016
		tilt = tilt*0.5 - 3.5
		wiggle := wave(2.0)
		fe, fh = petPoint{11.2, -6.5}, petPoint{14.5 + 2.0*wiggle, -15.5 - wiggle}
		p.handOverHead = false
		p.cue, p.cueStrength = petWave, 0.65+0.2*wiggle
	}

	// Soft squash-and-stretch spring feedback on click.
	if moving && clickAge >= 0 && clickAge < 0.35 {
		spring := float32(math.Exp(-8.5*clickAge) * math.Sin(clickAge*22.0))
		stretch += 0.065 * spring
		dy += 1.4 * (-spring)
	}

	if stretch < -0.08 {
		stretch = -0.08
	} else if stretch > 0.09 {
		stretch = 0.09
	}

	p.lift = lift
	p.shadow = petPoint{dx * 0.4, -1.2}
	p.shadowWidth = 24 - 1.35*lift
	p.shadowOpacity = 0.18 - 0.016*lift
	p.hip = petPoint{dx, -9.5 + dy - lift}
	p.neck = p.hip.add(lean, -8.5)
	p.torso = p.hip.add(lean*0.5, -4.4)
	p.head = p.neck.add(0.28*lean+lookX*1.2, -16.0)
	p.headTilt, p.headSX, p.headSY = tilt, 1-stretch, 1+stretch

	arm := func(side float32, elbow, hand petPoint) petLimb {
		s := p.neck.add(4.4*side, 2.2)
		return petLimb{s, s.add(elbow.x, elbow.y), s.add(hand.x, hand.y)}
	}
	p.backArm, p.frontArm = arm(-1, be, bh), arm(1, fe, fh)
	p.backLeg = petLimb{p.hip.add(-2.6, 0.5), bk.add(0, -lift), bf.add(0, -lift)}
	p.frontLeg = petLimb{p.hip.add(2.6, 0.5), fk.add(0, -lift), ff.add(0, -lift)}
	p.scarfTip = p.neck.add(-8.2-0.3*lift, 3.8+scarfWave)

	switch p.cue {
	case petThink, petSleep:
		p.cueAt = p.head.add(16.5, -13.5)
	case petSparkle:
		p.cueAt = p.head.add(17.5, -14.5)
	default:
		p.cueAt = p.frontArm.tip.add(2.0, -1.0)
	}

	if p.cueStrength < 0.15 {
		p.cueStrength = 0.15
	} else if p.cueStrength > 0.9 {
		p.cueStrength = 0.9
	}
	if !moving {
		p.cue = petNoCue
	}
	return p
}

func drawDesktopPetFigure(
	p *ui.Painter,
	r ui.Rect,
	pal cds.Palette,
	bmp *ui.Bitmap,
	accent ui.Color,
	state CompanionState,
	pose petPose,
	activeCount, pendingCount int,
) {
	if p == nil || !(r.W > 0 && r.H > 0) {
		return
	}
	scale := r.W / desktopPetDefaultW
	if h := r.H / desktopPetDefaultH; h < scale {
		scale = h
	}
	m := petMetrics{
		cx:      r.X + r.W/2,
		groundY: r.Y + r.H - 2.5*scale,
		scale:   scale,
	}

	ink, shade := ui.RGB(56, 39, 31), ui.RGB(67, 46, 38)
	if pal.Dark {
		ink, shade = ui.RGB(234, 226, 217), ui.RGB(0, 0, 0)
	}
	// Mix opaque far-limb ink toward canvas bg so StrokePolyline stays on the
	// GPU capsule path while preserving subtle front/back limb depth.
	far := ink.Mix(pal.CanvasBg, 0.24)
	far.A = 255
	tunic := ink.Mix(accent, 0.14)
	tunic.A = 255

	line := func(a, b, c petPoint, width float32, col ui.Color) {
		pts := [3][2]float32{m.point(a), m.point(b), m.point(c)}
		p.StrokePolyline(pts[:], width*scale, col)
	}
	dot := func(at petPoint, diameter float32, col ui.Color) {
		rect := m.oval(at, diameter, diameter)
		p.Fill(rect, col, rect.W/2)
	}
	ellipse := func(at petPoint, w, h float32, col ui.Color) {
		var path ui.Path
		center := m.point(at)
		path.Circle(center[0], center[1], w*scale/2)
		p.Transform(ui.Scaling(1, h/w), center[0], center[1], func() {
			p.FillPath(&path, col)
		})
	}
	limb := func(j petLimb, col ui.Color, foot bool) {
		w := float32(2.5)
		if foot {
			w = 2.8
		}
		line(j.root, j.bend, j.tip, w, col)
		if foot {
			ellipse(j.tip, 6.0, 3.2, col)
		} else {
			dot(j.tip, 4.4, col)
		}
	}

	// Ground contact shadow shrinks gently only when hopping.
	ellipse(pose.shadow, pose.shadowWidth, 3.6, shade.Alpha(pose.shadowOpacity))

	// Back limbs -> rounded chibi torso -> front leg -> cozy scarf -> front arm.
	limb(pose.backLeg, far, true)
	limb(pose.backArm, far, false)

	// Plump chibi body capsule (replaces stiff stick line).
	ellipse(pose.torso, 11.4, 11.2, tunic)

	limb(pose.frontLeg, ink, true)
	// Cozy scarf tail + collar wrap in Companion's accent color.
	line(pose.neck.add(-2.0, 1.4), pose.neck.add(-5.2, 2.8), pose.scarfTip, 2.8, accent)
	line(pose.neck.add(-4.4, 1.4), pose.neck.add(0, 2.6), pose.neck.add(4.4, 1.2), 3.0, accent)
	limb(pose.frontArm, ink, false)

	// Enlarged frameless Companion PNG head pivoted at the neck.
	if bmp != nil {
		pivot := m.point(pose.head.add(0, 15.5))
		drawCompanionHeadFrameless(p, bmp, m.oval(pose.head, 38, 38), pivot[0], pivot[1], pose.headSX, pose.headSY, pose.headTilt, 0, 0)
		if pose.handOverHead {
			j := pose.frontArm
			pts := [2][2]float32{m.point(j.bend), m.point(j.tip)}
			p.StrokePolyline(pts[:], 2.5*scale, ink)
			dot(j.tip, 4.4, ink)
		}
	}

	// Subtle state-aware motion cues.
	cue := pose.cueAt
	cueInk := ink.Alpha(pose.cueStrength)
	switch pose.cue {
	case petWave:
		line(cue.add(1.0, -4.5), cue.add(2.6, -2.2), cue.add(3.2, 0.2), 1.2, cueInk)
		line(cue.add(3.5, -5.0), cue.add(4.9, -2.6), cue.add(5.3, -0.3), 1.0, cueInk.Alpha(pose.cueStrength*0.65))
	case petTap:
		dot(cue.add(1.8, -1.5), 2.5, accent.Alpha(pose.cueStrength))
		dot(cue.add(-1.8, -3.2), 1.9, accent.Alpha(pose.cueStrength*0.72))
	case petThink:
		dot(cue.add(-3.0, 2.8), 2.0, cueInk.Alpha(pose.cueStrength*0.65))
		dot(cue.add(-0.6, 0.4), 2.8, cueInk.Alpha(pose.cueStrength*0.85))
		dot(cue.add(2.2, -2.6), 3.4, cueInk)
	case petSparkle:
		dot(cue, 3.0, accent.Alpha(pose.cueStrength))
		dot(cue.add(-3.4, -2.4), 2.0, pal.Warning.Alpha(pose.cueStrength*0.85))
		dot(cue.add(2.6, 2.8), 1.8, accent.Alpha(pose.cueStrength*0.75))
	case petSleep:
		dot(cue.add(-1.5, 1.8), 2.0, cueInk.Alpha(pose.cueStrength*0.65))
		dot(cue.add(1.4, -1.2), 2.7, cueInk.Alpha(pose.cueStrength*0.85))
	}

	// Minimal frameless floating status cue (NO boxed pill or frame).
	badge := petPoint{-18.5, -43.5}
	if pendingCount > 0 || pose.alert || state == CompanionStateConfused {
		dot(badge, 13.0+1.4*pose.pulse, pal.Warning.Alpha(0.22+0.12*pose.pulse))
		dot(badge, 10.0, ui.RGB(255, 193, 87))
		mark := ui.RGB(75, 45, 25)
		p.Fill(m.oval(badge.add(0, -1.1), 1.5, 3.7), mark, 0.8*scale)
		dot(badge.add(0, 2.1), 1.6, mark)
	} else if activeCount > 0 {
		dot(badge, 8.2+1.4*pose.pulse, accent.Alpha(0.22+0.12*pose.pulse))
		dot(badge, 5.0, accent)
	}
}

// renderDesktopPetMascot renders the frameless entrance Bot mascot (transparent
// hit-box, zero outer pill/box frame, enlarged chibi proportions paired with
// the frameless Companion PNG head).
func renderDesktopPetMascot(c *ui.Context, pal cds.Palette, opts desktopPetOptions) ui.Element {
	w := opts.Width
	if w <= 0 {
		w = desktopPetDefaultW
	}
	h := opts.Height
	if h <= 0 {
		h = desktopPetDefaultH
	}
	state := normalizeCompanionState(opts.State)
	if opts.PendingCount > 0 {
		state = CompanionStateConfused
	}
	bmp := resolveAvatarBitmap(opts.Avatar, state)
	accent := resolveCompanionBodyAccent(pal, opts.Avatar)
	reduceMotion := c != nil && c.Preferences().ReduceMotion

	label := opts.Label
	if label == "" {
		label = opts.Name
	}
	if label == "" {
		label = opts.Slug
	}
	avatarLabel := opts.AvatarLabel
	if avatarLabel == "" {
		avatarLabel = label
	}

	btn := ui.ButtonBase(c).
		Size(w, h).
		Shrink(0).
		Center().
		Expanded(opts.Expanded).
		Label(label)
	if opts.Tooltip != "" {
		btn.Tooltip(opts.Tooltip)
	}
	cds.InteractiveCursor(btn)
	btn.FocusRing(true)

	lastClick := ui.Local(btn, "petLastClick", func() time.Time { return time.Time{} })
	clickPending := ui.Local(btn, "petClickPending", func() bool { return false })
	if btn.Clicked() {
		*clickPending = true
	}

	hovered := btn.Hovered()
	btn.Children(func() {
		canvas := ui.Box(c).Size(w, h).Shrink(0)
		if avatarLabel != "" {
			canvas.Label(avatarLabel)
		}
		canvas.Draw(func(p *ui.Painter, r ui.Rect) {
			var pose petPose
			if reduceMotion {
				*clickPending = false
				pose = staticDesktopPetPose(state, hovered, opts.PendingCount)
			} else {
				now := p.Now()
				if *clickPending {
					*lastClick = now
					*clickPending = false
				}
				clickAge := -1.0
				if !lastClick.IsZero() {
					clickAge = now.Sub(*lastClick).Seconds()
				}
				clickAnimating := clickAge >= 0 && clickAge < 0.35
				activeAnim := shouldAnimateCompanionState(state, hovered) || opts.ActiveCount > 0 || opts.PendingCount > 0 || clickAnimating
				if activeAnim {
					p.AnimationFrame()
					t := now.Sub(companionAnimEpoch).Seconds()
					pose = composeDesktopPetPose(state, t, hovered, opts.PendingCount, clickAge, true)
				} else {
					pose = staticDesktopPetPose(state, hovered, opts.PendingCount)
				}
			}
			drawDesktopPetFigure(p, r, pal, bmp, accent, state, pose, opts.ActiveCount, opts.PendingCount)
		})
	})

	return btn
}
