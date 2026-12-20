package nativeui

import (
	"bytes"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/tangma"
)

func assertFinitePoint(t *testing.T, label string, pt petPoint) {
	t.Helper()
	if math.IsNaN(float64(pt.x)) || math.IsInf(float64(pt.x), 0) ||
		math.IsNaN(float64(pt.y)) || math.IsInf(float64(pt.y), 0) {
		t.Fatalf("%s has non-finite point: %+v", label, pt)
	}
}

func TestDesktopPetPoseChoreographyAllStates(t *testing.T) {
	for _, st := range allCompanionStates {
		p0 := sampleDesktopPetPose(st, 0.25, false, 0)
		p1 := sampleDesktopPetPose(st, 0.85, false, 0)
		if p0 == p1 {
			t.Fatalf("state %s pose did not animate over time: %+v", st, p0)
		}
		for _, pt := range []petPoint{
			p0.shadow, p0.hip, p0.torso, p0.neck, p0.head,
			p0.backArm.tip, p0.frontArm.tip, p0.backLeg.tip, p0.frontLeg.tip,
			p0.scarfTip, p0.cueAt,
		} {
			assertFinitePoint(t, string(st), pt)
		}
		if p0.headSX < 0.9 || p0.headSX > 1.15 || p0.headSY < 0.9 || p0.headSY > 1.15 {
			t.Fatalf("state %s head scale out of range: sx=%v sy=%v", st, p0.headSX, p0.headSY)
		}
		if p0.shadowWidth <= 0 || p0.shadowOpacity <= 0 {
			t.Fatalf("state %s invalid shadow: w=%v a=%v", st, p0.shadowWidth, p0.shadowOpacity)
		}
	}

	// NaN/Inf time inputs must safely produce finite poses.
	nanPose := sampleDesktopPetPose(CompanionStateIdle, math.NaN(), false, 0)
	assertFinitePoint(t, "nan-head", nanPose.head)

	// Idle must be calm and grounded: ZERO vertical hop/lift and ZERO foot-tapping lift across a full 15s cycle.
	for i := 0; i <= 150; i++ {
		tSec := float64(i) * 0.1
		p := sampleDesktopPetPose(CompanionStateIdle, tSec, false, 0)
		if p.lift != 0 {
			t.Fatalf("idle pose at t=%.1fs unexpectedly lifted off ground: lift=%v", tSec, p.lift)
		}
		if p.backLeg.tip.y != -2.0 || p.frontLeg.tip.y != -2.0 {
			t.Fatalf("idle pose at t=%.1fs lifted feet (no toe-tapping allowed): back=%+v front=%+v", tSec, p.backLeg.tip, p.frontLeg.tip)
		}
	}

	// Natural blink triggers around t=4.21s and stays zero during rest (t=1.0s).
	restIdle := sampleDesktopPetPose(CompanionStateIdle, 1.0, false, 0)
	blinkIdle := sampleDesktopPetPose(CompanionStateIdle, 4.21, false, 0)
	if restIdle.blink != 0 {
		t.Fatalf("expected blink=0 during rest, got %v", restIdle.blink)
	}
	if blinkIdle.blink <= 0.5 {
		t.Fatalf("expected natural blink peak around t=4.21s, got %v", blinkIdle.blink)
	}

	// Rare curiosity micro-gesture wakes gently around t=10.7s and stays calm at t=3.0s.
	if idleCuriosity(3.0) != 0 {
		t.Fatalf("expected idle curiosity quiet at t=3.0s, got %v", idleCuriosity(3.0))
	}
	if math.Abs(float64(idleCuriosity(10.7))) < 0.7 {
		t.Fatalf("expected idle curiosity micro-gesture near t=10.7s, got %v", idleCuriosity(10.7))
	}

	// Distinct state cues and poses.
	idle := staticDesktopPetPose(CompanionStateIdle, false, 0)
	work := sampleDesktopPetPose(CompanionStateWorking, 0.2, false, 0)
	think := sampleDesktopPetPose(CompanionStateThinking, 0.2, false, 0)
	search := sampleDesktopPetPose(CompanionStateSearching, 0.5, false, 0)
	happyApex := sampleDesktopPetPose(CompanionStateHappy, 0.21, false, 0) // sin(2pi*1.2*0.21) ~ 1
	sleep := sampleDesktopPetPose(CompanionStateSleeping, 0.5, false, 0)

	if work.cue != petTap {
		t.Fatalf("expected working pose to emit petTap cue, got %v", work.cue)
	}
	if think.cue != petThink || !think.handOverHead {
		t.Fatalf("expected thinking pose to emit petThink with handOverHead, got cue=%v handOverHead=%v", think.cue, think.handOverHead)
	}
	if !search.handOverHead || search.head.x == idle.head.x {
		t.Fatalf("expected searching pose to peer with handOverHead and scan shift, got %+v", search)
	}
	if happyApex.lift <= 0 || happyApex.hip.y >= idle.hip.y || happyApex.cue != petSparkle {
		t.Fatalf("expected happy pose to hop with petSparkle: happy=%+v idle=%+v", happyApex, idle)
	}
	if happyApex.shadowWidth >= idle.shadowWidth {
		t.Fatalf("expected happy jump shadow width (%v) smaller than idle (%v)", happyApex.shadowWidth, idle.shadowWidth)
	}
	if sleep.cue != petSleep {
		t.Fatalf("expected sleeping pose to emit petSleep cue, got %v", sleep.cue)
	}

	// Pending approval switches idle pet into attentive alert pose.
	alert := sampleDesktopPetPose(CompanionStateIdle, 0.2, false, 2)
	if !alert.alert || alert.cue != petWave {
		t.Fatalf("expected pendingCount > 0 to set alert wave pose, got alert=%v cue=%v", alert.alert, alert.cue)
	}

	// Hover perks up the pet and triggers greeting wave.
	hovered := sampleDesktopPetPose(CompanionStateIdle, 0.2, true, 0)
	if hovered.hip.y >= idle.hip.y {
		t.Fatalf("expected hovered pet to stand perkier than idle: hovered=%v idle=%v", hovered.hip.y, idle.hip.y)
	}
	if hovered.cue != petWave {
		t.Fatalf("expected hovered pet to show wave cue, got %v", hovered.cue)
	}

	// Click squash-and-stretch responds immediately and settles after 0.35s.
	noClick := composeDesktopPetPose(CompanionStateIdle, 1.0, false, 0, -1, true)
	clicked := composeDesktopPetPose(CompanionStateIdle, 1.0, false, 0, 0.05, true)
	settledClick := composeDesktopPetPose(CompanionStateIdle, 1.0, false, 0, 0.40, true)
	if clicked.headSY == noClick.headSY {
		t.Fatalf("expected click feedback to apply squash-and-stretch, got clicked=%v base=%v", clicked.headSY, noClick.headSY)
	}
	if settledClick.headSY != noClick.headSY {
		t.Fatalf("expected click spring to settle after 0.35s, got settled=%v base=%v", settledClick.headSY, noClick.headSY)
	}

	// Static pose for ReduceMotion omits dynamic motion cues.
	still := staticDesktopPetPose(CompanionStateWorking, false, 0)
	if still.cue != petNoCue {
		t.Fatalf("expected static ReduceMotion pose to suppress motion cue, got %v", still.cue)
	}
}

func TestDesktopPetDoneCelebrationSettlesToCalmIdle(t *testing.T) {
	var state botADEState
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Opening an already-completed historical conversation starts calmly in Idle (no endless bounce).
	if got := state.resolveMascotState(CompanionStateDone, 0, 0, t0); got != CompanionStateIdle {
		t.Fatalf("expected initial historical Done state to stay calm Idle, got %q", got)
	}

	// Active ADE work switches mascot to Working.
	if got := state.resolveMascotState(CompanionStateIdle, 1, 0, t0.Add(time.Second)); got != CompanionStateWorking {
		t.Fatalf("expected active ADE task to show Working, got %q", got)
	}

	// Pending approval overrides to Confused/alert.
	if got := state.resolveMascotState(CompanionStateIdle, 1, 1, t0.Add(2*time.Second)); got != CompanionStateConfused {
		t.Fatalf("expected pending approval to show Confused, got %q", got)
	}

	// When work finishes, mascot celebrates briefly (~3.5s) in Happy state...
	finishAt := t0.Add(3 * time.Second)
	if got := state.resolveMascotState(CompanionStateDone, 0, 0, finishAt); got != CompanionStateHappy {
		t.Fatalf("expected brief Happy celebration right after completion, got %q", got)
	}
	if got := state.resolveMascotState(CompanionStateDone, 0, 0, finishAt.Add(2*time.Second)); got != CompanionStateHappy {
		t.Fatalf("expected Happy celebration still active at +2s, got %q", got)
	}

	// ...then automatically settles back into calm Idle after 3.5s!
	if got := state.resolveMascotState(CompanionStateDone, 0, 0, finishAt.Add(3600*time.Millisecond)); got != CompanionStateIdle {
		t.Fatalf("expected mascot to settle back to calm Idle after celebration window, got %q", got)
	}
}

func TestDesktopPetRendersLightDarkAnimatedAndReduceMotion(t *testing.T) {
	for _, tc := range []struct {
		name string
		pal  cds.Palette
	}{
		{"light", cds.LightPalette()},
		{"dark", cds.DarkPalette()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clicked := false
			tt := ui.NewTester(func(c *ui.Context) {
				ui.Box(c).Fill().Background(tc.pal.CanvasBg).Center().Children(func() {
					btn := renderDesktopPetMascot(c, tc.pal, desktopPetOptions{
						Avatar:       tangma.CompanionAvatar{Glyph: "bun", Color: "薄荷青"},
						State:        CompanionStateWorking,
						Slug:         "tangbao",
						Name:         "糖包",
						Label:        "测试桌宠",
						AvatarLabel:  "测试桌宠形象",
						Tooltip:      "糖包 · 工作中",
						ActiveCount:  2,
						PendingCount: 1,
					})
					if btn.Clicked() {
						clicked = true
					}
				})
			}, 160, 160)

			r0 := findRect(t, tt, "测试桌宠")
			if r0.W < 54 || r0.H < 54 {
				t.Fatalf("expected compact desktop-pet hit-box >= 54x54, got %+v", r0)
			}
			img0 := tt.Image()
			tt.Advance(250 * time.Millisecond)
			r1 := findRect(t, tt, "测试桌宠")
			img1 := tt.Image()
			if r0 != r1 {
				t.Fatalf("desktop-pet animation caused layout jitter: r0=%+v r1=%+v", r0, r1)
			}
			if bytes.Equal(img0.Pix, img1.Pix) {
				t.Fatal("desktop-pet rendered identical pixels across time advance")
			}

			// Verify frameless background: corner pixel of the pet box matches CanvasBg (zero outer box/pill!).
			cx := int(r0.X) + 1
			cy := int(r0.Y) + 1
			gotCorner := img0.RGBAAt(cx, cy)
			wantBg := tc.pal.CanvasBg
			if absInt(int(gotCorner.R)-int(wantBg.R)) > 2 ||
				absInt(int(gotCorner.G)-int(wantBg.G)) > 2 ||
				absInt(int(gotCorner.B)-int(wantBg.B)) > 2 {
				t.Fatalf("expected frameless transparent corner matching CanvasBg %+v, got %+v", wantBg, gotCorner)
			}

			// Clicking the frameless hit-box triggers click handler cleanly.
			click(t, tt, "测试桌宠")
			if !clicked {
				t.Fatal("clicking desktop-pet did not fire Clicked()")
			}

			// ReduceMotion freezes pixels while preserving layout.
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			still0 := tt.Image()
			tt.Advance(250 * time.Millisecond)
			still1 := tt.Image()
			if !bytes.Equal(still0.Pix, still1.Pix) {
				t.Fatal("ReduceMotion should freeze desktop-pet animation")
			}
		})
	}
}

func TestADEWorkspaceHasNoDesktopPetAndSidebarFooterSettingsOnly(t *testing.T) {
	dir := t.TempDir()
	setupTestBotCompanion(t, dir)
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	// Bot mode: left sidebar footer has Settings only, ADE pet is NOT rendered.
	findRect(t, tt, "设置")
	if _, ok := tt.Find("主助手形象"); ok {
		t.Fatal("expected no ADE desktop-pet in WorkspaceChat")
	}

	// Switch to ADE mode: left sidebar footer STILL has Settings only, and ADE workspace has NO Bot desktop-pet.
	click(t, tt, "糖码")
	if app.workspace != cds.WorkspaceCode {
		t.Fatal("expected WorkspaceCode")
	}
	settingsRect := findRect(t, tt, "设置")
	if settingsRect.X >= app.effectiveSidebarWidth() {
		t.Fatalf("expected Settings button inside left sidebar, got %+v", settingsRect)
	}
	for _, forbidden := range []string{"主助手形象", "主助手 糖包", "助手形象", "ADE 任务入口"} {
		if _, ok := tt.Find(forbidden); ok {
			t.Fatalf("expected ADE workspace to completely remove Bot mascot %q", forbidden)
		}
	}

	// Collapsed sidebar in ADE also has Settings only and zero Bot mascot.
	click(t, tt, "折叠侧栏")
	findRect(t, tt, "设置")
	for _, forbidden := range []string{"主助手形象", "主助手 糖包", "助手形象", "ADE 任务入口"} {
		if _, ok := tt.Find(forbidden); ok {
			t.Fatalf("expected collapsed ADE workspace to have no Bot mascot %q", forbidden)
		}
	}
}
