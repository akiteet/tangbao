package gpu

import (
	"image"
	"math"
	"testing"

	"github.com/egoist/mygo/internal/raster"
	"github.com/egoist/mygo/internal/scene"
)

// TestNestedUnroundedClipsPreserveAncestorRoundedCorners models Tangbao's
// FloatingSheet layout (1px border, 11px inner clip radius) containing nested
// unrounded clips: tab bar scroll + first tab chip at top-left, workspace
// body + terminal view at the bottom, and an inset chat scroll list.
func TestNestedUnroundedClipsPreserveAncestorRoundedCorners(t *testing.T) {
	r4 := func(r float32) [4]float32 { return [4]float32{r, r, r, r} }
	black := scene.Color{A: 255}
	s := &scene.Scene{Width: 800, Height: 600, Ops: []scene.Op{
		// FloatingSheet inner clip: [1, 1, 798, 598], radius 11.
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 1, Y: 1, W: 798, H: 598}, Radii: r4(11)},
		// 0: Tab scroll unrounded clip at top-left: [1, 1, 500, 34].
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 1, Y: 1, W: 500, H: 34}},
		// 1: First tab chip unrounded clip: [1, 1, 150, 34].
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 1, Y: 1, W: 150, H: 34}},
		{Kind: scene.OpFill, Rect: scene.Rect{X: 1, Y: 1, W: 150, H: 34}, Color: black}, // inst 0: TL=11
		{Kind: scene.OpPopClip},
		// 2: Second tab chip away from corners: [151, 1, 150, 34].
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 151, Y: 1, W: 150, H: 34}},
		{Kind: scene.OpFill, Rect: scene.Rect{X: 151, Y: 1, W: 150, H: 34}, Color: black}, // inst 1: all 0
		{Kind: scene.OpPopClip},
		{Kind: scene.OpPopClip},
		// 3: Full-width top strip touching both TL and TR corners: [1, 1, 798, 34].
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 1, Y: 1, W: 798, H: 34}},
		{Kind: scene.OpFill, Rect: scene.Rect{X: 1, Y: 1, W: 798, H: 34}, Color: black}, // inst 2: TL=11, TR=11
		{Kind: scene.OpPopClip},
		// 4: Workspace body + nested Terminal unrounded clip at bottom: [1, 35, 798, 564].
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 1, Y: 35, W: 798, H: 564}},
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 1, Y: 35, W: 798, H: 564}},
		{Kind: scene.OpFill, Rect: scene.Rect{X: 1, Y: 35, W: 798, H: 564}, Color: black}, // inst 3: BR=11, BL=11
		// 5: Inset chat list clip inside body: [1, 35, 798, 480] (above bottom corners).
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 1, Y: 35, W: 798, H: 480}},
		{Kind: scene.OpFill, Rect: scene.Rect{X: 1, Y: 35, W: 798, H: 480}, Color: black}, // inst 4: all 0
		{Kind: scene.OpPopClip},
		{Kind: scene.OpPopClip},
		{Kind: scene.OpPopClip},
		{Kind: scene.OpPopClip},
	}}

	b := Builder{NoCull: true, ClipSkip: true}
	defer b.Release()
	masks := 0
	b.Build(s, func(*scene.Image) uintptr { masks++; return 1 })

	if masks != 0 || len(b.maskSlots) != 0 {
		t.Fatalf("rasterized %d masks for exact-mergeable nested clips, want 0", masks)
	}
	if len(b.Instances) != 5 {
		t.Fatalf("got %d instances, want 5", len(b.Instances))
	}
	wantRadii := [][4]float32{
		{11, 0, 0, 0},  // first tab chip keeps TL
		{0, 0, 0, 0},   // middle tab chip clears all corners
		{11, 11, 0, 0}, // full top bar keeps TL + TR
		{0, 0, 11, 11}, // body + terminal keeps BR + BL
		{0, 0, 0, 0},   // inset chat list above composer clears all corners
	}
	for i, want := range wantRadii {
		in := b.Instances[i]
		if in.Transform1[3] != 0 && !(want == [4]float32{} && in.Transform1[3] == 3) {
			t.Errorf("inst %d: mask mode %v, want shader clip (0)", i, in.Transform1[3])
		}
		if in.ClipRadii != want {
			t.Errorf("inst %d: ClipRadii = %v, want %v", i, in.ClipRadii, want)
		}
	}
}

// TestNonMergeableNestedClipsUseCachedMask verifies that partial corner cuts,
// too-thin strips along rounded corners, and overlapping rounded corners all
// fall back to a cached clip mask instead of dropping ancestor corner curves.
func TestNonMergeableNestedClipsUseCachedMask(t *testing.T) {
	r4 := func(r float32) [4]float32 { return [4]float32{r, r, r, r} }
	black := scene.Color{A: 255}
	cases := []struct {
		name string
		ops  []scene.Op
	}{
		{
			name: "partial X cut across ancestor corner",
			ops: []scene.Op{
				{Kind: scene.OpPushClip, Rect: scene.Rect{X: 0, Y: 0, W: 200, H: 200}, Radii: r4(12)},
				{Kind: scene.OpPushClip, Rect: scene.Rect{X: 5, Y: 0, W: 190, H: 200}},
				{Kind: scene.OpFill, Rect: scene.Rect{X: 0, Y: 0, W: 200, H: 200}, Color: black},
				{Kind: scene.OpPopClip},
				{Kind: scene.OpPopClip},
			},
		},
		{
			name: "strip thinner than 2*radius at ancestor corner",
			ops: []scene.Op{
				{Kind: scene.OpPushClip, Rect: scene.Rect{X: 0, Y: 0, W: 200, H: 200}, Radii: r4(12)},
				{Kind: scene.OpPushClip, Rect: scene.Rect{X: 0, Y: 0, W: 200, H: 18}},
				{Kind: scene.OpFill, Rect: scene.Rect{X: 0, Y: 0, W: 200, H: 18}, Color: black},
				{Kind: scene.OpPopClip},
				{Kind: scene.OpPopClip},
			},
		},
		{
			name: "nested rounded clips sharing same corner",
			ops: []scene.Op{
				{Kind: scene.OpPushClip, Rect: scene.Rect{X: 0, Y: 0, W: 200, H: 200}, Radii: r4(12)},
				{Kind: scene.OpPushClip, Rect: scene.Rect{X: 0, Y: 0, W: 120, H: 120}, Radii: r4(8)},
				{Kind: scene.OpFill, Rect: scene.Rect{X: 0, Y: 0, W: 120, H: 120}, Color: black},
				{Kind: scene.OpPopClip},
				{Kind: scene.OpPopClip},
			},
		},
		{
			name: "mixed continuous and circular nested clips",
			ops: []scene.Op{
				{Kind: scene.OpPushClip, Rect: scene.Rect{X: 0, Y: 0, W: 200, H: 200}, Radii: r4(12), Continuous: true},
				{Kind: scene.OpPushClip, Rect: scene.Rect{X: 0, Y: 40, W: 200, H: 160}, Radii: [4]float32{8, 8, 0, 0}},
				{Kind: scene.OpFill, Rect: scene.Rect{X: 0, Y: 40, W: 200, H: 160}, Color: black},
				{Kind: scene.OpPopClip},
				{Kind: scene.OpPopClip},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &scene.Scene{Width: 200, Height: 200, Ops: tc.ops}
			var b Builder
			defer b.Release()
			versions := map[uint64]uint64{}
			rasterized := 0
			tex := func(m *scene.Image) uintptr {
				if v, ok := versions[m.ID()]; !ok || v != m.Version() {
					rasterized++
					versions[m.ID()] = m.Version()
				}
				return uintptr(m.ID())
			}
			b.Build(s, tex)
			if len(b.Instances) != 1 || b.Instances[0].Transform1[3] != 1 || b.Batches[0].ClipMask == 0 {
				t.Fatalf("expected cached clip mask (mode=1, mask!=0), got mode=%v mask=%v", b.Instances[0].Transform1[3], b.Batches[0].ClipMask)
			}
			if rasterized != 1 {
				t.Fatalf("frame 1 rasterized %d masks, want 1", rasterized)
			}
			// Frame 2 with unchanged clip must reuse the cached mask without rasterizing again.
			b.Build(s, tex)
			if rasterized != 1 {
				t.Fatalf("frame 2 re-rasterized stationary mask (%d total, want 1)", rasterized)
			}
		})
	}
}

// TestInsetRoundedClipInsideRoundedClipStaysInShader verifies that a rounded
// child clip (e.g., card/button/avatar) positioned away from an ancestor
// rounded clip's corners stays in the shader with zero mask.
func TestInsetRoundedClipInsideRoundedClipStaysInShader(t *testing.T) {
	r4 := func(r float32) [4]float32 { return [4]float32{r, r, r, r} }
	s := &scene.Scene{Width: 400, Height: 300, Ops: []scene.Op{
		{Kind: scene.OpPushClip, Rect: scene.Rect{W: 400, H: 300}, Radii: r4(12)},
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 40, Y: 40, W: 200, H: 100}, Radii: r4(8)},
		{Kind: scene.OpFill, Rect: scene.Rect{X: 40, Y: 40, W: 200, H: 100}, Color: scene.Color{R: 255, A: 255}},
		{Kind: scene.OpPopClip},
		{Kind: scene.OpPopClip},
	}}
	var b Builder
	defer b.Release()
	masks := 0
	b.Build(s, func(*scene.Image) uintptr { masks++; return 1 })
	if masks != 0 {
		t.Fatalf("rasterized %d masks for inset rounded child, want 0", masks)
	}
	in := b.Instances[0]
	if in.Transform1[3] != 0 || in.Clip != [4]float32{40, 40, 200, 100} || in.ClipRadii != r4(8) {
		t.Fatalf("got mode=%v clip=%v radii=%v", in.Transform1[3], in.Clip, in.ClipRadii)
	}
}

// TestContinuousNestedClipsPreserveContinuousFlag checks macOS continuous
// corners (negative radii) when merged into an unrounded child clip.
func TestContinuousNestedClipsPreserveContinuousFlag(t *testing.T) {
	r4 := func(r float32) [4]float32 { return [4]float32{r, r, r, r} }
	s := &scene.Scene{Width: 800, Height: 600, Ops: []scene.Op{
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 1, Y: 1, W: 798, H: 598}, Radii: r4(11), Continuous: true},
		{Kind: scene.OpPushClip, Rect: scene.Rect{X: 1, Y: 35, W: 798, H: 564}},
		{Kind: scene.OpFill, Rect: scene.Rect{X: 1, Y: 35, W: 798, H: 564}, Color: scene.Color{A: 255}},
		{Kind: scene.OpPopClip},
		{Kind: scene.OpPopClip},
	}}
	b := Builder{Classes: true}
	defer b.Release()
	masks := 0
	b.Build(s, func(*scene.Image) uintptr { masks++; return 1 })
	if masks != 0 {
		t.Fatalf("rasterized %d masks for unclamped continuous merge, want 0", masks)
	}
	if in := b.Instances[0]; in.Transform1[3] != 0 || in.ClipRadii != [4]float32{0, 0, -11, -11} {
		t.Fatalf("got mode=%v ClipRadii=%v, want mode=0 [0 0 -11 -11]", in.Transform1[3], in.ClipRadii)
	}
	if !b.Batches[0].Continuous {
		t.Fatal("batch lost Continuous flag for merged continuous clip radii")
	}
}

// TestNestedRoundedClipBlocksFalseCullingAndOpaqueCore verifies that an opaque
// fill inside an unrounded child clip beneath a rounded ancestor does NOT
// falsely cull earlier draws under the ancestor's rounded corners, nor emit an
// unblended opaque core or ClipSkip across those corners.
func TestNestedRoundedClipBlocksFalseCullingAndOpaqueCore(t *testing.T) {
	r4 := func(r float32) [4]float32 { return [4]float32{r, r, r, r} }
	s := &scene.Scene{Width: 400, Height: 300, Ops: []scene.Op{
		// Background canvas beneath FloatingSheet.
		{Kind: scene.OpFill, Rect: scene.Rect{W: 400, H: 300}, Color: scene.Color{R: 230, G: 230, B: 230, A: 255}},
		// Small marker right in the bottom-left corner outside the 12px curve.
		{Kind: scene.OpFill, Rect: scene.Rect{X: 0, Y: 296, W: 4, H: 4}, Color: scene.Color{R: 255, A: 255}},
		// FloatingSheet clip + nested unrounded body clip + opaque fill.
		{Kind: scene.OpPushClip, Rect: scene.Rect{W: 400, H: 300}, Radii: r4(12)},
		{Kind: scene.OpPushClip, Rect: scene.Rect{Y: 34, W: 400, H: 266}},
		{Kind: scene.OpFill, Rect: scene.Rect{Y: 34, W: 400, H: 266}, Color: scene.Color{R: 20, G: 20, B: 20, A: 255}},
		{Kind: scene.OpPopClip},
		{Kind: scene.OpPopClip},
	}}
	b := Builder{Opaque: true, ClipSkip: true}
	defer b.Release()
	b.Build(s, func(*scene.Image) uintptr { return 1 })
	if b.Culled != 0 {
		t.Fatalf("culled %d ops under nested rounded clip, want 0", b.Culled)
	}
	last := b.Instances[len(b.Instances)-1]
	if last.Transform1[3] == 3 {
		t.Fatal("nested fill under rounded ancestor wrongly got ClipSkip")
	}
	if last.ClipRadii != [4]float32{0, 0, 12, 12} {
		t.Fatalf("nested fill ClipRadii = %v, want [0 0 12 12]", last.ClipRadii)
	}
	if b.Batches[len(b.Batches)-1].Opaque {
		t.Fatal("nested fill under rounded ancestor wrongly emitted Opaque batch")
	}
}

// TestMergeClipsMatchesRasterClipMaskPixelByPixel is a pixel-level oracle: for
// every pair of clips that mergeClips accepts, rasterizing the single merged
// clip must match raster.ClipMask of both clips to within 1/255 at every pixel.
func TestMergeClipsMatchesRasterClipMaskPixelByPixel(t *testing.T) {
	r4 := func(r float32) [4]float32 { return [4]float32{r, r, r, r} }
	type pair struct {
		name         string
		ra, rb       scene.Rect
		radA, radB   [4]float32
		contA, contB bool
	}
	pairs := []pair{
		{"sheet+top-bar", scene.Rect{X: 1, Y: 1, W: 198, H: 158}, scene.Rect{X: 1, Y: 1, W: 198, H: 34}, r4(11), [4]float32{}, false, false},
		{"sheet+first-tab", scene.Rect{X: 1, Y: 1, W: 198, H: 158}, scene.Rect{X: 1, Y: 1, W: 90, H: 34}, r4(11), [4]float32{}, false, false},
		{"sheet+mid-tab", scene.Rect{X: 1, Y: 1, W: 198, H: 158}, scene.Rect{X: 60, Y: 1, W: 70, H: 34}, r4(11), [4]float32{}, false, false},
		{"sheet+body", scene.Rect{X: 1, Y: 1, W: 198, H: 158}, scene.Rect{X: 1, Y: 35, W: 198, H: 124}, r4(11), [4]float32{}, false, false},
		{"sheet+inset-rounded", scene.Rect{X: 0, Y: 0, W: 200, H: 160}, scene.Rect{X: 20, Y: 20, W: 120, H: 80}, r4(12), r4(8), false, false},
		{"sheet+exact-tangent-x", scene.Rect{X: 0, Y: 0, W: 200, H: 160}, scene.Rect{X: 12, Y: 0, W: 176, H: 160}, r4(12), [4]float32{}, false, false},
		{"sheet+exact-2r-height", scene.Rect{X: 0, Y: 0, W: 200, H: 160}, scene.Rect{X: 0, Y: 0, W: 200, H: 24}, r4(12), [4]float32{}, false, false},
		{"sheet+partial-x", scene.Rect{X: 0, Y: 0, W: 200, H: 160}, scene.Rect{X: 5, Y: 0, W: 190, H: 160}, r4(12), [4]float32{}, false, false},
		{"sheet+thin-strip", scene.Rect{X: 0, Y: 0, W: 200, H: 160}, scene.Rect{X: 0, Y: 0, W: 200, H: 18}, r4(12), [4]float32{}, false, false},
		{"sheet+fractional-partial", scene.Rect{X: 0, Y: 0, W: 200, H: 160}, scene.Rect{X: 11.5, Y: 0, W: 180, H: 160}, r4(12), [4]float32{}, false, false},
		{"continuous-sheet+body", scene.Rect{X: 1, Y: 1, W: 198, H: 158}, scene.Rect{X: 1, Y: 35, W: 198, H: 124}, r4(11), [4]float32{}, true, false},
		{"continuous-sheet+tab", scene.Rect{X: 1, Y: 1, W: 198, H: 158}, scene.Rect{X: 1, Y: 1, W: 198, H: 34}, r4(11), [4]float32{}, true, false},
		{"continuous-thin-strip", scene.Rect{X: 0, Y: 0, W: 200, H: 160}, scene.Rect{X: 0, Y: 0, W: 200, H: 16}, r4(11), [4]float32{}, true, false},
		{"unrounded+unrounded", scene.Rect{X: 10, Y: 10, W: 150, H: 120}, scene.Rect{X: 30, Y: 20, W: 160, H: 130}, [4]float32{}, [4]float32{}, false, false},
	}

	area := image.Rect(0, 0, 200, 160)
	for _, tc := range pairs {
		t.Run(tc.name, func(t *testing.T) {
			cA := scene.Corners(tc.ra, tc.radA, tc.contA)
			cB := scene.Corners(tc.rb, tc.radB, tc.contB)
			inter, merged, ok := mergeClips(tc.ra, cA, tc.rb, cB)
			if !ok {
				return // rejected cases fall back to raster.ClipMask, which is exact by definition
			}
			var absMerged [4]float32
			cont := false
			for i, v := range merged {
				if v < 0 {
					cont = true
					absMerged[i] = -v
				} else {
					absMerged[i] = v
				}
			}
			want := raster.ClipMask(nil, []scene.ClipShape{
				{Rect: tc.ra, Radii: tc.radA, Continuous: tc.contA},
				{Rect: tc.rb, Radii: tc.radB, Continuous: tc.contB},
			}, area)
			got := raster.ClipMask(nil, []scene.ClipShape{
				{Rect: inter, Radii: absMerged, Continuous: cont},
			}, area)
			// Compare inside inter's scissor rectangle (GPU hardware scissor
			// discards everything outside it).
			sc := image.Rect(
				int(math.Floor(float64(inter.X))),
				int(math.Floor(float64(inter.Y))),
				int(math.Ceil(float64(inter.X+inter.W))),
				int(math.Ceil(float64(inter.Y+inter.H))),
			).Intersect(area)
			maxDiff := 0
			var badX, badY int
			for y := area.Min.Y; y < area.Max.Y; y++ {
				for x := area.Min.X; x < area.Max.X; x++ {
					i := (y*area.Dx() + x) * 4
					wa := int(want.Pix[i+3])
					ga := 0
					if image.Pt(x, y).In(sc) {
						ga = int(got.Pix[i+3])
					}
					d := wa - ga
					if d < 0 {
						d = -d
					}
					if d > maxDiff {
						maxDiff, badX, badY = d, x, y
					}
				}
			}
			if maxDiff > 1 {
				t.Fatalf("merged clip (%v, %v) differs from raster intersection by %d/255 at (%d,%d)", inter, merged, maxDiff, badX, badY)
			}
		})
	}
}
