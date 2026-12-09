package cds

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestApplyEnterAnimatesAndRespectsReduceMotion(t *testing.T) {
	open := false
	view := func(c *ui.Context) {
		pal, motion, dark := Resolve(c, ThemeLight)
		ApplyMotion(c, motion)
		EnsureOverlayHost(c)
		c.SetTheme(Theme(dark))

		ui.Column(c).Fill().Children(func() {
			if Button(c, pal, "打开弹窗", ButtonPrimary).Clicked() {
				open = true
			}
		})
		ModalShell(c, pal, &open, "测试弹窗", func() {
			ui.Text(c, "弹窗正文")
		})
	}

	tt := ui.NewTester(view, 800, 500)
	if err := tt.Click("打开弹窗"); err != nil {
		t.Fatalf("click 打开弹窗: %v", err)
	}
	if !open {
		t.Fatal("expected modal open")
	}

	// Frame 0 right after opening: ApplyEnter must have queued an animation frame
	// and offset the dialog panel downward (Y > settled Y).
	if !tt.FramePending() {
		t.Fatal("expected animation frame pending immediately after modal opens")
	}
	r0, ok := tt.Find("测试弹窗")
	if !ok {
		t.Fatal("expected modal title on frame 0")
	}

	// Mid-flight (~100ms): panel should have moved upward toward its settled position.
	tt.Advance(100 * time.Millisecond)
	rMid, ok := tt.Find("测试弹窗")
	if !ok {
		t.Fatal("expected modal title mid-flight")
	}
	if rMid.Y >= r0.Y {
		t.Fatalf("expected modal panel to glide upward during enter: frame0 Y=%v, mid Y=%v", r0.Y, rMid.Y)
	}

	// Settled (~400ms): panel should be at final rest with Y <= rMid.Y and no pending frames.
	tt.Advance(400 * time.Millisecond)
	rEnd, ok := tt.Find("测试弹窗")
	if !ok {
		t.Fatal("expected modal title at rest")
	}
	if rEnd.Y > rMid.Y {
		t.Fatalf("expected modal settled Y <= mid Y: mid=%v end=%v", rMid.Y, rEnd.Y)
	}

	// Under ReduceMotion, opening should settle immediately without offset.
	open = false
	tt.Advance(400 * time.Millisecond)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	if err := tt.Click("打开弹窗"); err != nil {
		t.Fatalf("re-open under ReduceMotion: %v", err)
	}
	rReduced, ok := tt.Find("测试弹窗")
	if !ok {
		t.Fatal("expected modal under ReduceMotion")
	}
	if rReduced.Y != rEnd.Y {
		t.Fatalf("expected immediate settled position under ReduceMotion: got Y=%v want %v", rReduced.Y, rEnd.Y)
	}
}

func TestEnsureOverlayHostEnablesPopoverEnterAndExit(t *testing.T) {
	open := false
	selected := "a"
	opts := []SelectOption{
		{Value: "a", Label: "选项 A"},
		{Value: "b", Label: "选项 B"},
	}

	view := func(c *ui.Context) {
		pal, motion, dark := Resolve(c, ThemeLight)
		ApplyMotion(c, motion)
		EnsureOverlayHost(c)
		c.SetTheme(Theme(dark))

		ui.Column(c).Fill().Padding(24).Children(func() {
			SelectPopover(c, pal, &open, selected, opts, SelectPopoverConfig{
				AnchorLabel: "选择器",
				Compact:     true,
			})
		})
	}

	tt := ui.NewTester(view, 600, 400)
	// Open popover on a subsequent frame (overlayRoot is already alive from frame 1).
	if err := tt.Click("选择器"); err != nil {
		t.Fatalf("click 选择器: %v", err)
	}
	if !open {
		t.Fatal("expected popover open")
	}
	if !tt.FramePending() {
		t.Fatal("expected EnterPop transition to schedule animation frames when EnsureOverlayHost is active")
	}

	tt.Advance(300 * time.Millisecond)
	// Close popover -> Exit transition must schedule animation frames (ghost fading out).
	open = false
	tt.Frame()
	if !tt.FramePending() {
		t.Fatal("expected EnterPop Exit transition to schedule animation frames on close")
	}
	tt.Advance(300 * time.Millisecond)
}

func TestSmoothWidthInterpolates(t *testing.T) {
	collapsed := false
	var observedW float32

	view := func(c *ui.Context) {
		_, motion, dark := Resolve(c, ThemeLight)
		ApplyMotion(c, motion)
		c.SetTheme(Theme(dark))

		target := float32(288)
		if collapsed {
			target = 56
		}
		el := ui.Box(c).Key("sidebar").FillHeight()
		observedW = SmoothWidth(c, el, "sidebar-w", target)
		el.Width(observedW)
	}

	tt := ui.NewTester(view, 800, 500)
	if observedW != 288 {
		t.Fatalf("initial width = %v, want 288", observedW)
	}

	collapsed = true
	tt.Frame()
	tt.Advance(100 * time.Millisecond)
	if observedW <= 56 || observedW >= 288 {
		t.Fatalf("expected SmoothWidth to be mid-interpolation at 100ms, got %v", observedW)
	}

	tt.Advance(300 * time.Millisecond)
	if observedW != 56 {
		t.Fatalf("expected SmoothWidth to settle at 56, got %v", observedW)
	}
}
