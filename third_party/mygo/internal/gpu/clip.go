package gpu

import (
	"math"

	"github.com/egoist/mygo/internal/scene"
)

// mergeClips intersects two untransformed axis-aligned rounded clips
// (ra, radA) and (rb, radB), where radA and radB are already fitted to
// ra and rb (as scene.Corners returns: non-negative for circular corners,
// negative for continuous corners).
//
// It returns (inter, merged, true) when the intersection is identically
// represented by the single rounded rectangle (inter, merged) in all GPU
// shaders without needing a rasterized clip mask. Otherwise ok is false,
// and the builder evaluates the clip stack through a cached clip mask.
func mergeClips(ra scene.Rect, radA [4]float32, rb scene.Rect, radB [4]float32) (inter scene.Rect, merged [4]float32, ok bool) {
	inter = ra.Intersect(rb)
	if inter.Empty() {
		return inter, [4]float32{}, true
	}
	ca, okA := cornerContrib(ra, radA, inter)
	if !okA {
		return scene.Rect{}, [4]float32{}, false
	}
	cb, okB := cornerContrib(rb, radB, inter)
	if !okB {
		return scene.Rect{}, [4]float32{}, false
	}
	var hasPos, hasNeg bool
	for i := range 4 {
		a, b := ca[i], cb[i]
		if a != 0 && b != 0 {
			// Both clips round the same corner of inter: multiplying their
			// antialiased coverages along the curve differs from a single
			// rounded rectangle, so evaluate through a clip mask.
			return scene.Rect{}, [4]float32{}, false
		}
		r := a + b
		merged[i] = r
		if r > 0 {
			hasPos = true
		} else if r < 0 {
			hasNeg = true
		}
	}
	if hasPos && hasNeg {
		// Shaders evaluate all four corners as either circular or continuous.
		return scene.Rect{}, [4]float32{}, false
	}
	if hasNeg {
		if !(inter == ra && merged == radA) && !(inter == rb && merged == radB) {
			if !contUnclamped(inter, merged) {
				return scene.Rect{}, [4]float32{}, false
			}
		}
	} else if hasPos {
		if !(inter == ra && merged == radA) && !(inter == rb && merged == radB) {
			for _, r := range merged {
				if r > 0 && (2*r > inter.W || 2*r > inter.H) {
					return scene.Rect{}, [4]float32{}, false
				}
			}
		}
	}
	return inter, merged, true
}

// cornerContrib returns how each corner of (src, rad) contributes to
// inter (a non-empty subset of src), or ok=false when a corner curve of
// src partially slices across inter in a way no single rounded rectangle
// on inter can represent.
func cornerContrib(src scene.Rect, rad [4]float32, inter scene.Rect) (out [4]float32, ok bool) {
	srcR, srcB := src.X+src.W, src.Y+src.H
	intR, intB := inter.X+inter.W, inter.Y+inter.H
	// Pixel centers of the outermost pixels in inter's scissor rectangle.
	pxL := float32(math.Floor(float64(inter.X))) + 0.5
	pxT := float32(math.Floor(float64(inter.Y))) + 0.5
	pxR := float32(math.Ceil(float64(intR))) - 0.5
	pxB := float32(math.Ceil(float64(intB))) - 0.5

	for i, r := range rad {
		if r == 0 {
			continue
		}
		mag := abs32(r)
		cont := r < 0
		reach := mag
		if cont {
			// Continuous corner curves extend contExtent*r from the corner;
			// +1 covers finite-difference sampling and AA reach.
			reach = contExtent*mag + 1
		}
		var dx, dy, uMin, vMin float32
		switch i {
		case 0: // top-left
			dx, dy = inter.X-src.X, inter.Y-src.Y
			uMin, vMin = pxL-src.X, pxT-src.Y
		case 1: // top-right
			dx, dy = srcR-intR, inter.Y-src.Y
			uMin, vMin = srcR-pxR, pxT-src.Y
		case 2: // bottom-right
			dx, dy = srcR-intR, srcB-intB
			uMin, vMin = srcR-pxR, srcB-pxB
		case 3: // bottom-left
			dx, dy = inter.X-src.X, srcB-intB
			uMin, vMin = pxL-src.X, srcB-pxB
		}
		// If every pixel in inter's scissor lies outside this corner's curve
		// box along either axis, the corner has no effect on inter.
		if uMin >= reach || vMin >= reach {
			continue
		}
		// Otherwise inter can preserve this corner only if it coincides
		// exactly with src at corner i.
		if dx != 0 || dy != 0 {
			return [4]float32{}, false
		}
		if inter != src {
			if cont {
				if !contCornerUnclamped(src, rad, i) {
					return [4]float32{}, false
				}
			} else if 2*mag > src.W || 2*mag > src.H {
				return [4]float32{}, false
			}
		}
		out[i] = r
	}
	return out, true
}

// contCornerUnclamped reports whether continuous corner i of (r, rad) has
// zero blending clamp (cx == 0 && cy == 0 in contCorner), so its curve
// depends only on rad[i] and not on r's dimensions or neighboring radii.
func contCornerUnclamped(r scene.Rect, rad [4]float32, i int) bool {
	h := [4]int{1, 0, 3, 2}[i]
	v := [4]int{3, 2, 1, 0}[i]
	mag := abs32(rad[i])
	return r.W >= contExtent*(mag+abs32(rad[h])) && r.H >= contExtent*(mag+abs32(rad[v]))
}

// contUnclamped reports whether every non-zero continuous corner of (r, rad)
// is unclamped.
func contUnclamped(r scene.Rect, rad [4]float32) bool {
	for i, v := range rad {
		if v < 0 && !contCornerUnclamped(r, rad, i) {
			return false
		}
	}
	return true
}
