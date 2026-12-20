package nativeui

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/tangma"
)

func TestCompanionAvatarAssetsValidTransparentPNGs(t *testing.T) {
	if len(portraits) != 12 {
		t.Fatalf("expected 12 Sugar Bot shapes, got %d", len(portraits))
	}
	if len(allCompanionStates) != 9 {
		t.Fatalf("expected 9 official states, got %d", len(allCompanionStates))
	}
	if len(companionColorPresets) < 11 {
		t.Fatalf("expected default + >=10 candy color presets, got %d", len(companionColorPresets))
	}

	paths := make([]string, 0, len(allCompanionStates)+len(portraits)*2)
	seen := map[string]bool{}
	addPath := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, st := range allCompanionStates {
		addPath(companionStateAssetPath(st))
	}
	for _, pr := range portraits {
		addPath(pr.asset)
		addPath(pr.cleanAsset)
	}

	for _, assetPath := range paths {
		t.Run(assetPath, func(t *testing.T) {
			data, err := companionAssetsFS.ReadFile(assetPath)
			if err != nil {
				t.Fatalf("read embedded asset %s: %v", assetPath, err)
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("decode png %s: %v", assetPath, err)
			}
			b := img.Bounds()
			if b.Dx() != 256 || b.Dy() != 256 {
				t.Fatalf("expected 256x256 PNG for %s, got %dx%d", assetPath, b.Dx(), b.Dy())
			}

			corners := [][2]int{
				{b.Min.X, b.Min.Y},
				{b.Max.X - 1, b.Min.Y},
				{b.Min.X, b.Max.Y - 1},
				{b.Max.X - 1, b.Max.Y - 1},
			}
			for _, pt := range corners {
				_, _, _, a := img.At(pt[0], pt[1]).RGBA()
				if a != 0 {
					t.Fatalf("%s corner (%d,%d) not transparent: alpha=%d", assetPath, pt[0], pt[1], a)
				}
			}

			var opaqueCount, transparentCount int
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					_, _, _, a := img.At(x, y).RGBA()
					if a == 0 {
						transparentCount++
					} else if a >= 0xF000 {
						opaqueCount++
					}
				}
			}
			total := b.Dx() * b.Dy()
			if opaqueCount < total/8 {
				t.Fatalf("%s has too few opaque pixels (%d / %d)", assetPath, opaqueCount, total)
			}
			if transparentCount < total/6 {
				t.Fatalf("%s has too few transparent pixels (%d / %d)", assetPath, transparentCount, total)
			}
		})
	}
}

func TestCompanionAvatarLegacyGlyphMapping(t *testing.T) {
	cases := []struct {
		glyph  string
		wantID string
	}{
		{"", "bun"},
		{"bun", "bun"},
		{"sugar", "bun"},
		{"蜜糖", "bun"},
		{"panda", "panda"},
		{"🐼", "panda"},
		{"mint", "panda"},
		{"薄荷", "panda"},
		{"cat", "cat"},
		{"🐱", "cat"},
		{"blueberry", "cat"},
		{"蓝莓", "cat"},
		{"fox", "fox"},
		{"🦊", "fox"},
		{"lavender", "fox"},
		{"薰衣草", "fox"},
		{"robot", "robot"},
		{"🤖", "robot"},
		{"raspberry", "robot"},
		{"覆盆子", "robot"},
		{"moon", "moon"},
		{"🌙", "moon"},
		{"honey", "moon"},
		{"蜂蜜", "moon"},
		{"mochi", "mochi"},
		{"麻薯", "mochi"},
		{"star", "star"},
		{"星糖", "star"},
		{"pudding", "pudding"},
		{"布丁", "pudding"},
		{"peach", "peach"},
		{"蜜桃", "peach"},
		{"clover", "clover"},
		{"四叶", "clover"},
		{"sprout", "clover"},
		{"🌱", "clover"},
		{"macaron", "macaron"},
		{"马卡龙", "macaron"},
		{"unknown-glyph", "bun"},
	}
	for _, tc := range cases {
		got := resolvePortrait(tc.glyph)
		if got.id != tc.wantID {
			t.Errorf("resolvePortrait(%q).id = %q, want %q", tc.glyph, got.id, tc.wantID)
		}
	}
}

func TestCompanionAvatarBodyRecoloringPreservesEyesAndTransparency(t *testing.T) {
	colorsToCheck := []struct {
		key       string
		checkBody func(r, g, b uint8) bool
	}{
		{"海蓝", func(r, g, b uint8) bool { return b > r+30 && b > g+15 }},
		{"薄荷青", func(r, g, b uint8) bool { return g > r+30 }},
		{"草莓粉", func(r, g, b uint8) bool { return r > g+25 }},
		{"蜜糖橙", func(r, g, b uint8) bool { return r > b+60 && g > b+20 }},
		{"薰衣草紫", func(r, g, b uint8) bool { return b > g+20 && r > g+5 }},
		{"奶油白", func(r, g, b uint8) bool { return r > 205 && g > 200 && b > 190 }},
	}

	for _, pr := range portraits {
		for _, tc := range colorsToCheck {
			t.Run(pr.id+"_"+tc.key, func(t *testing.T) {
				img := buildCompanionNRGBA(tangma.CompanionAvatar{Glyph: pr.id, Color: tc.key}, CompanionStateIdle)
				// Corners must stay 100% transparent.
				for _, pt := range [][2]int{{0, 0}, {255, 0}, {0, 255}, {255, 255}} {
					if c := img.NRGBAAt(pt[0], pt[1]); c.A != 0 {
						t.Fatalf("%s/%s corner (%d,%d) alpha=%d, want 0", pr.id, tc.key, pt[0], pt[1], c.A)
					}
				}
				var darkEyePixels, matchedBodyPixels int
				for y := 40; y < 220; y++ {
					for x := 30; x < 220; x++ {
						c := img.NRGBAAt(x, y)
						if c.A < 200 {
							continue
						}
						mx := max(c.R, max(c.G, c.B))
						if mx <= 90 {
							darkEyePixels++
						} else if tc.checkBody(c.R, c.G, c.B) {
							matchedBodyPixels++
						}
					}
				}
				if darkEyePixels < 40 {
					t.Fatalf("%s/%s lost dark eyes: count=%d", pr.id, tc.key, darkEyePixels)
				}
				if matchedBodyPixels < 1500 {
					t.Fatalf("%s/%s did not recolor body to %s: matched=%d", pr.id, tc.key, tc.key, matchedBodyPixels)
				}
			})
		}
	}

	// Verify Sugar failed state preserves semantic coral-red alert bubble even when body is recolored to 海蓝.
	failedBlue := buildCompanionNRGBA(tangma.CompanionAvatar{Glyph: "bun", Color: "海蓝"}, CompanionStateFailed)
	var redBadgePixels int
	for y := 10; y < 95; y++ {
		for x := 160; x < 250; x++ {
			c := failedBlue.NRGBAAt(x, y)
			if c.A > 200 && int(c.R)-int(c.G) > 70 {
				redBadgePixels++
			}
		}
	}
	if redBadgePixels < 100 {
		t.Fatalf("failed state lost semantic red alert badge when recolored: redBadgePixels=%d", redBadgePixels)
	}
}

func TestCompanionAvatarAllShapesSupportAllNineStates(t *testing.T) {
	for _, pr := range portraits {
		t.Run(pr.id, func(t *testing.T) {
			hashes := map[uint64]bool{}
			for _, st := range allCompanionStates {
				img := buildCompanionNRGBA(tangma.CompanionAvatar{Glyph: pr.id, Color: "海蓝"}, st)
				for _, pt := range [][2]int{{0, 0}, {255, 0}, {0, 255}, {255, 255}} {
					if c := img.NRGBAAt(pt[0], pt[1]); c.A != 0 {
						t.Fatalf("%s/%s corner (%d,%d) alpha=%d, want 0", pr.id, st, pt[0], pt[1], c.A)
					}
				}
				// Verify bitmap decoding succeeds and caches cleanly.
				bmp := resolveAvatarBitmap(tangma.CompanionAvatar{Glyph: pr.id, Color: "海蓝"}, st)
				w, h := bmp.Size()
				if w != 256 || h != 256 {
					t.Fatalf("%s/%s bitmap size=%dx%d, want 256x256", pr.id, st, w, h)
				}
				// Sample pixel digest across center + top-right badge to confirm distinct visual states.
				var sum uint64 = 14695981039346656037
				for y := 16; y < 220; y += 2 {
					for x := 40; x < 248; x += 2 {
						c := img.NRGBAAt(x, y)
						sum ^= uint64(c.R)
						sum *= 1099511628211
						sum ^= uint64(c.G)
						sum *= 1099511628211
						sum ^= uint64(c.B)
						sum *= 1099511628211
						sum ^= uint64(c.A)
						sum *= 1099511628211
					}
				}
				if hashes[sum] {
					t.Fatalf("%s/%s collided visually with another state", pr.id, st)
				}
				hashes[sum] = true
			}
		})
	}
}

func TestCompanionAvatarRendersAllShapesStatesAndPickerInMyGo(t *testing.T) {
	pal := cds.LightPalette()
	draft := tangma.CompanionAvatar{Glyph: "mochi", Color: "薄荷青"}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Gap(8).Padding(12).Children(func() {
			ui.Row(c).Gap(6).Children(func() {
				for _, pr := range portraits {
					c.Key(pr.id)
					companionAvatarStateSized(c, pal, tangma.CompanionAvatar{Glyph: pr.id, Color: "蜜糖橙"}, CompanionStateWorking, pr.id, pr.name, 28).Label("shape-" + pr.id)
				}
			})
			ui.Row(c).Gap(6).Children(func() {
				for _, st := range allCompanionStates {
					c.Key(string(st))
					companionAvatarStateSized(c, pal, tangma.CompanionAvatar{Glyph: "clover", Color: "薰衣草紫"}, st, "clover", "四叶", 44).Label("state-" + string(st))
				}
			})
			renderInlineAvatarPicker(c, pal, &draft)
		})
	}, 960, 480)
	tt.Frame()

	for _, pr := range portraits {
		r := findRect(t, tt, "shape-"+pr.id)
		if r.W < 27 || r.H < 27 {
			t.Fatalf("shape %s avatar not laid out cleanly: rect=%+v", pr.id, r)
		}
	}
	for _, st := range allCompanionStates {
		r := findRect(t, tt, "state-"+string(st))
		if r.W < 43 || r.H < 43 {
			t.Fatalf("state %s avatar not laid out cleanly: rect=%+v", st, r)
		}
	}

	// Verify inline picker exposes 12 shapes + 12 color presets, NO standalone "形象"/"配色" headings, and NO obsolete "形状 方形" control.
	for _, txt := range tt.Texts() {
		if txt == "形象" || txt == "配色" || txt == "伙伴形象" || txt == "选择伙伴形象" {
			t.Fatalf("inline avatar picker must not render redundant heading %q; texts=%v", txt, tt.Texts())
		}
	}
	if _, ok := tt.Find("形状 方形"); ok {
		t.Fatalf("obsolete shape frame selector should have been removed from inline avatar picker")
	}
	for _, pr := range portraits {
		if _, ok := tt.Find("形象 " + pr.name); !ok {
			t.Fatalf("missing shape button for %q", pr.name)
		}
	}
	for _, preset := range companionColorPresets {
		if _, ok := tt.Find("颜色 " + preset.name); !ok {
			t.Fatalf("missing color swatch for %q", preset.name)
		}
	}
	click(t, tt, "形象 麻薯")
	click(t, tt, "颜色 薄荷青")
	if draft.Glyph != "mochi" || draft.Color != "薄荷青" {
		t.Fatalf("unexpected draft after picker clicks: %+v", draft)
	}
}

// TestCompanionAvatarExportContactSheet builds a full visual verification PNG when
// TANGBAO_MASCOT_CONTACT_SHEET is set to an output file path.
func TestCompanionAvatarExportContactSheet(t *testing.T) {
	outPath := os.Getenv("TANGBAO_MASCOT_CONTACT_SHEET")
	if outPath == "" {
		return
	}

	const (
		cols   = 6
		tileW  = 150
		tileH  = 150
		pad    = 14
		labelH = 22
	)
	sec1Rows := 2 // 12 shapes (6x2)
	sec2Rows := 4 // 4 shapes x 6 colors
	sec3Rows := 2 // non-sugar shapes across states (6x2 = 12 tiles)
	totalW := pad + cols*(tileW+pad)
	totalH := 44 +
		28 + sec1Rows*(tileH+labelH+pad) + 12 +
		28 + sec2Rows*(tileH+labelH+pad) + 12 +
		28 + sec3Rows*(tileH+labelH+pad) + pad

	canvas := image.NewNRGBA(image.Rect(0, 0, totalW, totalH))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.NRGBA{R: 245, G: 243, B: 239, A: 255}}, image.Point{}, draw.Src)

	drawCheckerTile := func(tx, ty int) {
		sq := 10
		for y := 0; y < tileH; y++ {
			for x := 0; x < tileW; x++ {
				dark := x >= tileW/2
				odd := ((x/sq)+(y/sq))%2 == 1
				var col color.NRGBA
				if dark {
					if odd {
						col = color.NRGBA{R: 42, G: 45, B: 54, A: 255}
					} else {
						col = color.NRGBA{R: 54, G: 57, B: 68, A: 255}
					}
				} else {
					if odd {
						col = color.NRGBA{R: 236, G: 234, B: 230, A: 255}
					} else {
						col = color.NRGBA{R: 250, G: 249, B: 247, A: 255}
					}
				}
				canvas.SetNRGBA(tx+x, ty+y, col)
			}
		}
	}

	compositeScaled := func(tx, ty int, src *image.NRGBA, size int) {
		ox := tx + (tileW-size)/2
		oy := ty + (tileH-size)/2
		for y := 0; y < size; y++ {
			sy := (y * src.Bounds().Dy()) / size
			for x := 0; x < size; x++ {
				sx := (x * src.Bounds().Dx()) / size
				c := src.NRGBAAt(sx, sy)
				if c.A == 0 {
					continue
				}
				blendPixel(canvas, ox+x, oy+y, c, 1.0)
			}
		}
	}

	yCur := 44 + 28
	// Section 1: All 12 shapes in default signature colors (6x2)
	for i, pr := range portraits {
		r, c := i/cols, i%cols
		tx := pad + c*(tileW+pad)
		ty := yCur + r*(tileH+labelH+pad)
		drawCheckerTile(tx, ty)
		img := buildCompanionNRGBA(tangma.CompanionAvatar{Glyph: pr.id}, CompanionStateIdle)
		compositeScaled(tx, ty, img, 128)
	}

	yCur += sec1Rows*(tileH+labelH+pad) + 12 + 28
	// Section 2: Body recoloring matrix (4 shapes x 6 colors)
	matrixShapes := []string{"bun", "mochi", "pudding", "clover"}
	matrixColors := []string{"", "海蓝", "薄荷青", "薰衣草紫", "草莓粉", "奶油白"}
	for r, shp := range matrixShapes {
		for c, colKey := range matrixColors {
			tx := pad + c*(tileW+pad)
			ty := yCur + r*(tileH+labelH+pad)
			drawCheckerTile(tx, ty)
			img := buildCompanionNRGBA(tangma.CompanionAvatar{Glyph: shp, Color: colKey}, CompanionStateIdle)
			compositeScaled(tx, ty, img, 128)
		}
	}

	yCur += sec2Rows*(tileH+labelH+pad) + 12 + 28
	// Section 3: Non-sugar shapes across all states (12 tiles)
	stateSamples := []struct {
		glyph, color string
		state        CompanionState
	}{
		{"panda", "", CompanionStateThinking},
		{"cat", "", CompanionStateWorking},
		{"fox", "", CompanionStateSearching},
		{"robot", "", CompanionStateHappy},
		{"moon", "", CompanionStateConfused},
		{"mochi", "", CompanionStateFailed},
		{"star", "", CompanionStateSleeping},
		{"pudding", "", CompanionStateDone},
		{"peach", "海蓝", CompanionStateThinking},
		{"clover", "草莓粉", CompanionStateHappy},
		{"macaron", "薰衣草紫", CompanionStateSearching},
		{"bun", "薄荷青", CompanionStateDone},
	}
	for i, smp := range stateSamples {
		r, c := i/cols, i%cols
		tx := pad + c*(tileW+pad)
		ty := yCur + r*(tileH+labelH+pad)
		drawCheckerTile(tx, ty)
		img := buildCompanionNRGBA(tangma.CompanionAvatar{Glyph: smp.glyph, Color: smp.color}, smp.state)
		compositeScaled(tx, ty, img, 128)
	}

	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, canvas); err != nil {
		t.Fatal(err)
	}
}

func TestCompanionAvatarMotionCurveAndAnimatedRenderer(t *testing.T) {
	// Motion curve produces smooth, bounded, non-constant transforms across all states.
	for _, st := range allCompanionStates {
		m0 := companionMotionSample(st, 0.15, false)
		m1 := companionMotionSample(st, 0.70, false)
		if m0 == m1 {
			t.Fatalf("state %s motion sample did not vary over time: %+v", st, m0)
		}
		if m0.scaleX < 0.9 || m0.scaleX > 1.15 || m0.scaleY < 0.9 || m0.scaleY > 1.15 {
			t.Fatalf("state %s scale out of bounded range: %+v", st, m0)
		}
	}

	pal := cds.LightPalette()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Padding(12).Children(func() {
			companionAvatarAnimated(c, pal, tangma.CompanionAvatar{Glyph: "mochi", Color: "薄荷青"}, CompanionStateWorking, "tangbao", "糖包", 48, 42, false).Label("anim-mascot")
		})
	}, 160, 160)
	r0 := findRect(t, tt, "anim-mascot")
	img0 := tt.Image()
	tt.Advance(250 * time.Millisecond)
	r1 := findRect(t, tt, "anim-mascot")
	img1 := tt.Image()
	if r0 != r1 {
		t.Fatalf("animated mascot caused layout jitter: r0=%+v r1=%+v", r0, r1)
	}
	if bytes.Equal(img0.Pix, img1.Pix) {
		t.Fatal("animated mascot rendered identical pixels across time advance")
	}

	// ReduceMotion keeps layout intact and stops continuous frame requests.
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	imgStill0 := tt.Image()
	tt.Advance(250 * time.Millisecond)
	imgStill1 := tt.Image()
	if !bytes.Equal(imgStill0.Pix, imgStill1.Pix) {
		t.Fatal("ReduceMotion should freeze animated mascot pixels")
	}
}

func TestMainBotShellFooterSyncAndNoGoroutineLeak(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestAppInDir(t, dir)
	baseGoroutines := runtime.NumGoroutine()

	// Customize the Main Bot's avatar and verify footer reflects it and stays enlarged (>=44px).
	for i := range app.bot.companions {
		if tangma.IsBuiltinCompanion(app.bot.companions[i].Spec.Slug) {
			app.bot.companions[i].Spec.Avatar = tangma.CompanionAvatar{Glyph: "cat", Color: "海蓝"}
		}
	}
	// In Bot workspace, bottom-left sidebar hides the mascot (only Settings remains).
	tt.Frame()
	if _, ok := tt.Find("主助手形象"); ok {
		t.Fatal("expected bottom-left main bot mascot to be hidden in WorkspaceChat")
	}
	findRect(t, tt, "设置")

	// Switching to Code workspace keeps left sidebar footer Settings-only and renders NO ADE desktop-pet.
	click(t, tt, "糖码")
	if app.workspace != cds.WorkspaceCode {
		t.Fatal("expected WorkspaceCode")
	}
	if _, ok := tt.Find("主助手形象"); ok {
		t.Fatal("expected ADE desktop-pet removed in WorkspaceCode")
	}
	findRect(t, tt, "设置")

	// Live status updates the prioritized mainBotEntry state when working/thinking.
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active main bot thread")
	}
	th.running = true
	th.reasoningStreaming = true
	tt.Frame()
	if _, st := app.mainBotEntry(); st != CompanionStateThinking {
		t.Fatalf("expected mainBotEntry state Thinking, got %q", st)
	}

	// Collapsed rail in Code workspace also renders Settings only and zero ADE desktop-pet.
	click(t, tt, "折叠侧栏")
	if _, ok := tt.Find("主助手形象"); ok {
		t.Fatal("expected ADE desktop-pet removed with collapsed rail in WorkspaceCode")
	}
	findRect(t, tt, "设置")

	// Shutting down must not leak goroutines.
	th.running = false
	app.Close()
	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > baseGoroutines+4 {
		t.Fatalf("possible goroutine leak after App.Close: before=%d after=%d", baseGoroutines, afterGoroutines)
	}
}
