package nativeui

import (
	"bytes"
	"embed"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/tangma"
)

//go:embed assets/companion/*.png
var companionAssetsFS embed.FS

// CompanionState represents the live visual state of the Sugar Bot mascot.
type CompanionState string

const (
	CompanionStateIdle      CompanionState = "idle"
	CompanionStateThinking  CompanionState = "thinking"
	CompanionStateWorking   CompanionState = "working"
	CompanionStateSearching CompanionState = "searching"
	CompanionStateHappy     CompanionState = "happy"
	CompanionStateConfused  CompanionState = "confused"
	CompanionStateFailed    CompanionState = "failed"
	CompanionStateSleeping  CompanionState = "sleeping"
	CompanionStateDone      CompanionState = "done"
)

var allCompanionStates = []CompanionState{
	CompanionStateIdle,
	CompanionStateThinking,
	CompanionStateWorking,
	CompanionStateSearching,
	CompanionStateHappy,
	CompanionStateConfused,
	CompanionStateFailed,
	CompanionStateSleeping,
	CompanionStateDone,
}

func companionStateAssetPath(state CompanionState) string {
	switch state {
	case CompanionStateThinking:
		return "assets/companion/sugar_thinking.png"
	case CompanionStateWorking:
		return "assets/companion/sugar_working.png"
	case CompanionStateSearching:
		return "assets/companion/sugar_searching.png"
	case CompanionStateHappy:
		return "assets/companion/sugar_happy.png"
	case CompanionStateConfused:
		return "assets/companion/sugar_confused.png"
	case CompanionStateFailed:
		return "assets/companion/sugar_failed.png"
	case CompanionStateSleeping:
		return "assets/companion/sugar_sleeping.png"
	case CompanionStateDone:
		return "assets/companion/sugar_done.png"
	default:
		return "assets/companion/sugar_idle.png"
	}
}

type companionColorPreset struct {
	name string
	rgb  color.NRGBA
}

// companionColorPresets lists "默认" (empty value, preserving each shape's signature
// color) plus 11 curated candy body hues including all 5 legacy color keys.
var companionColorPresets = []companionColorPreset{
	{name: "默认"},
	{name: "蜜糖橙", rgb: color.NRGBA{R: 255, G: 155, B: 61, A: 255}},
	{name: "薄荷青", rgb: color.NRGBA{R: 140, G: 229, B: 196, A: 255}},
	{name: "海蓝", rgb: color.NRGBA{R: 126, G: 160, B: 251, A: 255}},
	{name: "薰衣草紫", rgb: color.NRGBA{R: 188, G: 157, B: 244, A: 255}},
	{name: "草莓粉", rgb: color.NRGBA{R: 255, G: 168, B: 190, A: 255}},
	{name: "陶红", rgb: color.NRGBA{R: 230, G: 110, B: 90, A: 255}},
	{name: "松绿", rgb: color.NRGBA{R: 115, G: 214, B: 145, A: 255}},
	{name: "琥珀", rgb: color.NRGBA{R: 251, G: 195, B: 79, A: 255}},
	{name: "玫红", rgb: color.NRGBA{R: 247, G: 140, B: 167, A: 255}},
	{name: "奶油白", rgb: color.NRGBA{R: 242, G: 235, B: 224, A: 255}},
	{name: "星夜灰", rgb: color.NRGBA{R: 158, G: 166, B: 184, A: 255}},
}

func resolveBodyColorPreset(value string) (string, color.NRGBA, bool) {
	if value == "" || value == "自动" || value == "默认" {
		return "", color.NRGBA{}, false
	}
	for _, p := range companionColorPresets[1:] {
		if p.name == value {
			return p.name, p.rgb, true
		}
	}
	return "", color.NRGBA{}, false
}

type companionPortrait struct {
	id, name, legacy, alias string
	asset                   string
	cleanAsset              string
	supportsBespokeStates   bool
	eyeCX, eyeCY, eyeSep    float64
	eyeScale                float64
	badgeX, badgeY          float64
	defaultAccent           color.NRGBA
}

// portraits maps all 12 Sugar Bot shapes while preserving legacy persisted Glyph
// IDs ("bun", "panda", "cat", "fox", "robot", "moon") and emoji fallbacks.
var portraits = []companionPortrait{
	{
		id: "bun", name: "蜜糖", legacy: "", alias: "sugar",
		asset: "assets/companion/sugar_idle.png", supportsBespokeStates: true,
		defaultAccent: color.NRGBA{R: 255, G: 155, B: 61, A: 255},
	},
	{
		id: "panda", name: "薄荷", legacy: "🐼", alias: "mint",
		asset: "assets/companion/family_mint.png", cleanAsset: "assets/companion/family_mint_clean.png",
		eyeCX: 127.0, eyeCY: 140.5, eyeSep: 40.0, eyeScale: 1.0, badgeX: 215, badgeY: 45,
		defaultAccent: color.NRGBA{R: 124, G: 227, B: 176, A: 255},
	},
	{
		id: "cat", name: "蓝莓", legacy: "🐱", alias: "blueberry",
		asset: "assets/companion/family_blueberry.png", cleanAsset: "assets/companion/family_blueberry_clean.png",
		eyeCX: 118.5, eyeCY: 157.0, eyeSep: 43.5, eyeScale: 1.0, badgeX: 214, badgeY: 46,
		defaultAccent: color.NRGBA{R: 143, G: 168, B: 250, A: 255},
	},
	{
		id: "fox", name: "薰衣草", legacy: "🦊", alias: "lavender",
		asset: "assets/companion/family_lavender.png", cleanAsset: "assets/companion/family_lavender_clean.png",
		eyeCX: 135.5, eyeCY: 145.5, eyeSep: 36.0, eyeScale: 0.92, badgeX: 214, badgeY: 46,
		defaultAccent: color.NRGBA{R: 185, G: 157, B: 243, A: 255},
	},
	{
		id: "robot", name: "覆盆子", legacy: "🤖", alias: "raspberry",
		asset: "assets/companion/family_raspberry.png", cleanAsset: "assets/companion/family_raspberry_clean.png",
		eyeCX: 119.5, eyeCY: 139.5, eyeSep: 40.0, eyeScale: 0.96, badgeX: 216, badgeY: 44,
		defaultAccent: color.NRGBA{R: 250, G: 152, B: 172, A: 255},
	},
	{
		id: "moon", name: "蜂蜜", legacy: "🌙", alias: "honey",
		asset: "assets/companion/family_honey.png", cleanAsset: "assets/companion/family_honey_clean.png",
		eyeCX: 115.5, eyeCY: 147.5, eyeSep: 36.0, eyeScale: 0.92, badgeX: 214, badgeY: 46,
		defaultAccent: color.NRGBA{R: 250, G: 211, B: 99, A: 255},
	},
	{
		id: "mochi", name: "麻薯", alias: "mochi",
		asset: "assets/companion/family_mochi.png", cleanAsset: "assets/companion/family_mochi_clean.png",
		eyeCX: 116.0, eyeCY: 135.5, eyeSep: 45.0, eyeScale: 1.0, badgeX: 214, badgeY: 46,
		defaultAccent: color.NRGBA{R: 251, G: 165, B: 190, A: 255},
	},
	{
		id: "star", name: "星糖", alias: "star",
		asset: "assets/companion/family_star.png", cleanAsset: "assets/companion/family_star_clean.png",
		eyeCX: 116.0, eyeCY: 142.0, eyeSep: 40.5, eyeScale: 0.90, badgeX: 216, badgeY: 44,
		defaultAccent: color.NRGBA{R: 251, G: 195, B: 81, A: 255},
	},
	{
		id: "pudding", name: "布丁", alias: "pudding",
		asset: "assets/companion/family_pudding.png", cleanAsset: "assets/companion/family_pudding_clean.png",
		eyeCX: 116.5, eyeCY: 155.5, eyeSep: 50.5, eyeScale: 1.0, badgeX: 214, badgeY: 45,
		defaultAccent: color.NRGBA{R: 251, G: 183, B: 91, A: 255},
	},
	{
		id: "peach", name: "蜜桃", alias: "peach",
		asset: "assets/companion/family_peach.png", cleanAsset: "assets/companion/family_peach_clean.png",
		eyeCX: 118.0, eyeCY: 132.5, eyeSep: 40.0, eyeScale: 0.96, badgeX: 216, badgeY: 44,
		defaultAccent: color.NRGBA{R: 249, G: 137, B: 117, A: 255},
	},
	{
		id: "clover", name: "四叶", alias: "clover",
		asset: "assets/companion/family_clover.png", cleanAsset: "assets/companion/family_clover_clean.png",
		eyeCX: 117.5, eyeCY: 129.5, eyeSep: 51.0, eyeScale: 1.0, badgeX: 216, badgeY: 44,
		defaultAccent: color.NRGBA{R: 127, G: 209, B: 145, A: 255},
	},
	{
		id: "macaron", name: "马卡龙", alias: "macaron",
		asset: "assets/companion/family_macaron.png", cleanAsset: "assets/companion/family_macaron_clean.png",
		eyeCX: 116.5, eyeCY: 119.5, eyeSep: 42.0, eyeScale: 0.96, badgeX: 214, badgeY: 45,
		defaultAccent: color.NRGBA{R: 106, G: 199, B: 230, A: 255},
	},
}

func resolvePortrait(glyph string) companionPortrait {
	if glyph == "sprout" || glyph == "🌱" {
		return portraits[10] // clover
	}
	for _, p := range portraits {
		if p.id == glyph || (p.legacy != "" && p.legacy == glyph) || p.alias == glyph || p.name == glyph {
			return p
		}
	}
	return portraits[0]
}

func normalizeCompanionState(state CompanionState) CompanionState {
	for _, st := range allCompanionStates {
		if st == state {
			return st
		}
	}
	return CompanionStateIdle
}

type decodedAsset struct {
	img  *image.NRGBA
	refL float64
}

var (
	rawAssetMu    sync.RWMutex
	rawAssetCache = map[string]decodedAsset{}

	companionBitmapMu    sync.RWMutex
	companionBitmapCache = map[string]*ui.Bitmap{}
)

func loadRawAsset(assetPath string) decodedAsset {
	rawAssetMu.RLock()
	if cached, ok := rawAssetCache[assetPath]; ok {
		rawAssetMu.RUnlock()
		return cached
	}
	rawAssetMu.RUnlock()

	data, err := companionAssetsFS.ReadFile(assetPath)
	if err != nil {
		panic(fmt.Sprintf("companion_avatar: missing embedded asset %q: %v", assetPath, err))
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		panic(fmt.Sprintf("companion_avatar: decode embedded asset %q: %v", assetPath, err))
	}
	nrgba := toNRGBA(decoded)
	refL := computeMedianBodyLightness(nrgba)
	entry := decodedAsset{img: nrgba, refL: refL}

	rawAssetMu.Lock()
	if existing, ok := rawAssetCache[assetPath]; ok {
		rawAssetMu.Unlock()
		return existing
	}
	rawAssetCache[assetPath] = entry
	rawAssetMu.Unlock()
	return entry
}

func toNRGBA(src image.Image) *image.NRGBA {
	if n, ok := src.(*image.NRGBA); ok {
		return n
	}
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			dst.Set(x, y, color.NRGBAModel.Convert(src.At(b.Min.X+x, b.Min.Y+y)))
		}
	}
	return dst
}

func cloneNRGBA(src *image.NRGBA) *image.NRGBA {
	dst := image.NewNRGBA(src.Bounds())
	copy(dst.Pix, src.Pix)
	return dst
}

func computeMedianBodyLightness(img *image.NRGBA) float64 {
	b := img.Bounds()
	ls := make([]float64, 0, (b.Dx()*b.Dy())/16)
	for y := b.Min.Y; y < b.Max.Y; y += 2 {
		for x := b.Min.X; x < b.Max.X; x += 2 {
			c := img.NRGBAAt(x, y)
			if c.A < 200 {
				continue
			}
			mx := max(c.R, max(c.G, c.B))
			mn := min(c.R, min(c.G, c.B))
			if mx < 105 || (mn >= 242 && mx-mn <= 22) {
				continue
			}
			_, _, l := rgbToHSL(c.R, c.G, c.B)
			ls = append(ls, l)
		}
	}
	if len(ls) == 0 {
		return 0.65
	}
	sort.Float64s(ls)
	return ls[len(ls)/2]
}

// buildCompanionNRGBA produces the 256x256 straight-alpha NRGBA image for any
// combination of shape, state, and body color preset.
func buildCompanionNRGBA(avatar tangma.CompanionAvatar, state CompanionState) *image.NRGBA {
	p := resolvePortrait(avatar.Glyph)
	st := normalizeCompanionState(state)
	colorKey, targetRGB, hasCustomColor := resolveBodyColorPreset(avatar.Color)
	_ = colorKey

	if p.supportsBespokeStates {
		base := loadRawAsset(companionStateAssetPath(st))
		if !hasCustomColor {
			return cloneNRGBA(base.img)
		}
		return recolorCandyBody(base.img, base.refL, targetRGB, st == CompanionStateFailed || st == CompanionStateHappy)
	}

	// Non-sugar shapes: idle uses the bespoke Codex PNG; non-idle states
	// composite crisp SDF state eyes and corner badges over the eyeless base.
	assetPath := p.asset
	if st != CompanionStateIdle {
		assetPath = p.cleanAsset
	}
	base := loadRawAsset(assetPath)
	out := cloneNRGBA(base.img)
	if hasCustomColor {
		out = recolorCandyBody(out, base.refL, targetRGB, false)
	}
	if st != CompanionStateIdle {
		accent := p.defaultAccent
		if hasCustomColor {
			accent = targetRGB
		}
		drawMascotStateOverlay(out, p, st, accent)
	}
	return out
}

func resolveAvatarBitmap(avatar tangma.CompanionAvatar, state CompanionState) *ui.Bitmap {
	p := resolvePortrait(avatar.Glyph)
	st := normalizeCompanionState(state)
	colorKey, _, _ := resolveBodyColorPreset(avatar.Color)
	cacheKey := p.id + "|" + string(st) + "|" + colorKey

	companionBitmapMu.RLock()
	if bmp, ok := companionBitmapCache[cacheKey]; ok {
		companionBitmapMu.RUnlock()
		return bmp
	}
	companionBitmapMu.RUnlock()

	img := buildCompanionNRGBA(avatar, st)
	bmp := ui.NewBitmap(img)

	companionBitmapMu.Lock()
	if existing, ok := companionBitmapCache[cacheKey]; ok {
		companionBitmapMu.Unlock()
		return existing
	}
	companionBitmapCache[cacheKey] = bmp
	companionBitmapMu.Unlock()
	return bmp
}

// recolorCandyBody shifts candy body hues toward targetRGB while preserving
// alpha, specular highlights, dark espresso eyes/strokes, white glossy spots,
// and semantic red/coral state accents (failed bubble / happy blush).
func recolorCandyBody(src *image.NRGBA, refL float64, target color.NRGBA, preserveSemanticRed bool) *image.NRGBA {
	dst := cloneNRGBA(src)
	ht, st, lt := rgbToHSL(target.R, target.G, target.B)
	b := dst.Bounds()

	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := dst.NRGBAAt(x, y)
			if c.A == 0 {
				continue
			}
			mx := max(c.R, max(c.G, c.B))
			mn := min(c.R, min(c.G, c.B))

			// Preserve dark espresso eyes, strokes, ?, and rim.
			if mx <= 95 {
				continue
			}
			// Preserve pure white / pale-ice highlights (Blueberry shine, lens, !).
			if mn >= 242 && mx-mn <= 22 {
				continue
			}
			// Preserve semantic coral-red alert bubble & happy cheek blush on Sugar.
			if preserveSemanticRed && int(c.R)-int(c.G) > 70 && absInt(int(c.G)-int(c.B)) <= 34 {
				continue
			}

			_, sp, lp := rgbToHSL(c.R, c.G, c.B)
			dL := lp - refL
			var lNew, sNew float64
			if dL >= 0 {
				if lt > 0.85 {
					lNew = min(0.99, lt+dL*0.45)
					sNew = st * max(0.20, 1.0-dL*2.0)
				} else {
					lNew = min(0.96, lt+dL*0.85)
					sNew = st * max(0.32, 1.0-dL*1.45)
				}
			} else {
				lNew = max(0.26, lt+dL*0.90)
				if lt > 0.85 && dL < -0.05 {
					lNew = min(lNew, lt-0.11)
				}
				sNew = min(0.92, st*(1.0+(-dL)*0.55))
			}

			nr, ng, nb := hslToRGB(ht, sNew, lNew)

			// Smoothly blend anti-aliased fringe between dark eyes and body.
			if mx < 165 && sp > 0.12 {
				t := float64(mx-95) / 70.0
				nr = uint8(math.Round(float64(c.R)*(1-t) + float64(nr)*t))
				ng = uint8(math.Round(float64(c.G)*(1-t) + float64(ng)*t))
				nb = uint8(math.Round(float64(c.B)*(1-t) + float64(nb)*t))
			}
			dst.SetNRGBA(x, y, color.NRGBA{R: nr, G: ng, B: nb, A: c.A})
		}
	}
	return dst
}

// --- Anti-aliased SDF state overlay renderer for non-sugar shapes ---

var (
	espressoEye = color.NRGBA{R: 51, G: 30, B: 21, A: 255}
	blushPink   = color.NRGBA{R: 247, G: 107, B: 107, A: 245}
	alertCoral  = color.NRGBA{R: 217, G: 91, B: 91, A: 255}
	pureWhite   = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	lensTint    = color.NRGBA{R: 235, G: 244, B: 255, A: 255}
	sleepAmber  = color.NRGBA{R: 245, G: 158, B: 66, A: 255}
	starGold    = color.NRGBA{R: 250, G: 162, B: 32, A: 255}
)

func drawMascotStateOverlay(img *image.NRGBA, p companionPortrait, state CompanionState, bodyAccent color.NRGBA) {
	cx, cy := p.eyeCX, p.eyeCY
	half := p.eyeSep / 2.0
	sc := p.eyeScale
	if sc <= 0 {
		sc = 1.0
	}
	lx, rx := cx-half, cx+half

	// Ensure badge accent remains visible on light cream-white bodies.
	_, _, al := rgbToHSL(bodyAccent.R, bodyAccent.G, bodyAccent.B)
	badgeAccent := bodyAccent
	if al > 0.84 {
		badgeAccent = color.NRGBA{R: 214, G: 166, B: 108, A: 255}
	}

	switch state {
	case CompanionStateThinking:
		// Thoughtful tilted dash eyes
		drawCapsule(img, lx-8*sc, cy+1*sc, lx+7*sc, cy-3*sc, 3.6*sc, espressoEye)
		drawCapsule(img, rx-7*sc, cy-3*sc, rx+8*sc, cy+1*sc, 3.6*sc, espressoEye)
		// Rising thought bubbles
		drawCircle(img, p.badgeX-8, p.badgeY+11, 5.2, badgeAccent)
		drawCircle(img, p.badgeX+8, p.badgeY-7, 9.2, badgeAccent)

	case CompanionStateWorking:
		// Alert forward-slanted pill eyes looking right
		drawCapsule(img, lx+2*sc, cy-10*sc, lx-2*sc, cy+10*sc, 4.6*sc, espressoEye)
		drawCapsule(img, rx+2*sc, cy-10*sc, rx-2*sc, cy+10*sc, 4.6*sc, espressoEye)
		// Crisp diagonal action spark bars
		drawCapsule(img, p.badgeX-6, p.badgeY+5, p.badgeX+10, p.badgeY-11, 3.1, badgeAccent)
		drawCapsule(img, p.badgeX+2, p.badgeY+15, p.badgeX+15, p.badgeY+3, 2.8, badgeAccent)

	case CompanionStateSearching:
		// Curious eyes shifted slightly toward top-right
		drawCapsule(img, lx+3*sc, cy-11*sc, lx+3*sc, cy+7*sc, 4.5*sc, espressoEye)
		drawCapsule(img, rx+3*sc, cy-11*sc, rx+3*sc, cy+7*sc, 4.5*sc, espressoEye)
		// Bold magnifying glass in top-right corner
		mx, my := p.badgeX, p.badgeY-3
		drawCapsule(img, mx+9, my+9, mx+23, my+23, 5.0, espressoEye)
		drawCircle(img, mx, my, 17.0, espressoEye)
		drawCircle(img, mx, my, 11.2, lensTint)

	case CompanionStateHappy:
		// Joyful upward smile arcs (^ ^) + coral cheek blush
		drawOval(img, lx-9*sc, cy+10*sc, 6.2*sc, 3.6*sc, blushPink)
		drawOval(img, rx+9*sc, cy+10*sc, 6.2*sc, 3.6*sc, blushPink)
		drawArc(img, lx, cy+4*sc, 10.0*sc, math.Pi*1.12, math.Pi*1.88, 3.5*sc, espressoEye)
		drawArc(img, rx, cy+4*sc, 10.0*sc, math.Pi*1.12, math.Pi*1.88, 3.5*sc, espressoEye)

	case CompanionStateConfused:
		// Asymmetrical puzzled eyes: short horizontal left, taller tilted right
		drawCapsule(img, lx-7*sc, cy+1*sc, lx+6*sc, cy+1*sc, 4.0*sc, espressoEye)
		drawCapsule(img, rx+2*sc, cy-11*sc, rx-2*sc, cy+10*sc, 4.5*sc, espressoEye)
		// Bold '?' badge in top-right
		qx, qy := p.badgeX+4, p.badgeY-5
		drawArc(img, qx, qy-7, 10.5, math.Pi*0.95, math.Pi*2.22, 4.1, badgeAccent)
		drawCapsule(img, qx+7.2, qy+1, qx+1, qy+8, 4.0, badgeAccent)
		drawCircle(img, qx+1, qy+18, 4.2, badgeAccent)

	case CompanionStateFailed:
		// Squeezed chevron eyes (> <)
		drawCapsule(img, lx-8*sc, cy-8*sc, lx+6*sc, cy, 3.5*sc, espressoEye)
		drawCapsule(img, lx-8*sc, cy+8*sc, lx+6*sc, cy, 3.5*sc, espressoEye)
		drawCapsule(img, rx+8*sc, cy-8*sc, rx-6*sc, cy, 3.5*sc, espressoEye)
		drawCapsule(img, rx+8*sc, cy+8*sc, rx-6*sc, cy, 3.5*sc, espressoEye)
		// Coral-red alert speech bubble with crisp white '!'
		bx, by := p.badgeX+4, p.badgeY-6
		drawTriangle(img, bx-14, by+9, bx-18, by+22, bx-4, by+13, alertCoral)
		drawRoundRect(img, bx-21, by-17, bx+21, by+15, 11.5, alertCoral)
		drawCapsule(img, bx, by-9, bx, by+1, 2.7, pureWhite)
		drawCircle(img, bx, by+8.5, 2.8, pureWhite)

	case CompanionStateSleeping:
		// Peaceful closed resting arcs (u u)
		drawArc(img, lx, cy-2*sc, 9.5*sc, math.Pi*0.12, math.Pi*0.88, 3.4*sc, espressoEye)
		drawArc(img, rx, cy-2*sc, 9.5*sc, math.Pi*0.12, math.Pi*0.88, 3.4*sc, espressoEye)
		// Floating 'z Z'
		drawZ(img, p.badgeX-6, p.badgeY+8, 10.5, 2.2, sleepAmber)
		drawZ(img, p.badgeX+12, p.badgeY-9, 15.0, 2.8, sleepAmber)

	case CompanionStateDone:
		// Cheerful happy arcs (^ ^)
		drawArc(img, lx, cy+4*sc, 10.0*sc, math.Pi*1.12, math.Pi*1.88, 3.5*sc, espressoEye)
		drawArc(img, rx, cy+4*sc, 10.0*sc, math.Pi*1.12, math.Pi*1.88, 3.5*sc, espressoEye)
		// Celebratory burst rays
		drawCapsule(img, p.badgeX-10, p.badgeY+1, p.badgeX-6, p.badgeY-14, 2.8, badgeAccent)
		drawCapsule(img, p.badgeX+1, p.badgeY+6, p.badgeX+12, p.badgeY-6, 2.8, badgeAccent)
		drawCapsule(img, p.badgeX+8, p.badgeY+15, p.badgeX+21, p.badgeY+9, 2.6, badgeAccent)
	}
}

func blendPixel(img *image.NRGBA, x, y int, col color.NRGBA, cov float64) {
	if cov <= 0 {
		return
	}
	b := img.Bounds()
	if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y {
		return
	}
	if cov > 1 {
		cov = 1
	}
	sa := (float64(col.A) / 255.0) * cov
	dst := img.NRGBAAt(x, y)
	da := float64(dst.A) / 255.0
	outA := sa + da*(1-sa)
	if outA <= 0 {
		return
	}
	r := (float64(col.R)*sa + float64(dst.R)*da*(1-sa)) / outA
	g := (float64(col.G)*sa + float64(dst.G)*da*(1-sa)) / outA
	bl := (float64(col.B)*sa + float64(dst.B)*da*(1-sa)) / outA
	img.SetNRGBA(x, y, color.NRGBA{
		R: uint8(math.Round(r)),
		G: uint8(math.Round(g)),
		B: uint8(math.Round(bl)),
		A: uint8(math.Round(outA * 255.0)),
	})
}

func drawCircle(img *image.NRGBA, cx, cy, r float64, col color.NRGBA) {
	x0, x1 := int(math.Floor(cx-r-1.5)), int(math.Ceil(cx+r+1.5))
	y0, y1 := int(math.Floor(cy-r-1.5)), int(math.Ceil(cy+r+1.5))
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			d := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy) - r
			if d < 0.75 {
				blendPixel(img, x, y, col, clamp01(0.75-d))
			}
		}
	}
}

func drawOval(img *image.NRGBA, cx, cy, rx, ry float64, col color.NRGBA) {
	x0, x1 := int(math.Floor(cx-rx-1.5)), int(math.Ceil(cx+rx+1.5))
	y0, y1 := int(math.Floor(cy-ry-1.5)), int(math.Ceil(cy+ry+1.5))
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			nx := (float64(x) + 0.5 - cx) / rx
			ny := (float64(y) + 0.5 - cy) / ry
			d := (math.Hypot(nx, ny) - 1.0) * min(rx, ry)
			if d < 0.75 {
				blendPixel(img, x, y, col, clamp01(0.75-d))
			}
		}
	}
}

func drawCapsule(img *image.NRGBA, x1, y1, x2, y2, r float64, col color.NRGBA) {
	minX := int(math.Floor(min(x1, x2) - r - 1.5))
	maxX := int(math.Ceil(max(x1, x2) + r + 1.5))
	minY := int(math.Floor(min(y1, y2) - r - 1.5))
	maxY := int(math.Ceil(max(y1, y2) + r + 1.5))
	vx, vy := x2-x1, y2-y1
	lenSq := vx*vx + vy*vy
	for y := minY; y <= maxY; y++ {
		py := float64(y) + 0.5
		for x := minX; x <= maxX; x++ {
			px := float64(x) + 0.5
			var t float64
			if lenSq > 0 {
				t = ((px-x1)*vx + (py-y1)*vy) / lenSq
				if t < 0 {
					t = 0
				} else if t > 1 {
					t = 1
				}
			}
			d := math.Hypot(px-(x1+t*vx), py-(y1+t*vy)) - r
			if d < 0.75 {
				blendPixel(img, x, y, col, clamp01(0.75-d))
			}
		}
	}
}

func drawArc(img *image.NRGBA, cx, cy, r, aStart, aEnd, strokeR float64, col color.NRGBA) {
	pad := r + strokeR + 2
	x0, x1 := int(math.Floor(cx-pad)), int(math.Ceil(cx+pad))
	y0, y1 := int(math.Floor(cy-pad)), int(math.Ceil(cy+pad))
	mid := (aStart + aEnd) / 2
	halfSpan := (aEnd - aStart) / 2
	ex1, ey1 := cx+r*math.Cos(aStart), cy+r*math.Sin(aStart)
	ex2, ey2 := cx+r*math.Cos(aEnd), cy+r*math.Sin(aEnd)

	for y := y0; y <= y1; y++ {
		py := float64(y) + 0.5
		for x := x0; x <= x1; x++ {
			px := float64(x) + 0.5
			ang := math.Atan2(py-cy, px-cx)
			diff := math.Mod(ang-mid+3*math.Pi, 2*math.Pi) - math.Pi
			var d float64
			if math.Abs(diff) <= halfSpan {
				d = math.Abs(math.Hypot(px-cx, py-cy)-r) - strokeR
			} else {
				d = min(math.Hypot(px-ex1, py-ey1), math.Hypot(px-ex2, py-ey2)) - strokeR
			}
			if d < 0.75 {
				blendPixel(img, x, y, col, clamp01(0.75-d))
			}
		}
	}
}

func drawRoundRect(img *image.NRGBA, x0, y0, x1, y1, radius float64, col color.NRGBA) {
	cx, cy := (x0+x1)/2, (y0+y1)/2
	hw, hh := (x1-x0)/2-radius, (y1-y0)/2-radius
	ix0, ix1 := int(math.Floor(x0-1.5)), int(math.Ceil(x1+1.5))
	iy0, iy1 := int(math.Floor(y0-1.5)), int(math.Ceil(y1+1.5))
	for y := iy0; y <= iy1; y++ {
		dy := math.Abs(float64(y)+0.5-cy) - hh
		for x := ix0; x <= ix1; x++ {
			dx := math.Abs(float64(x)+0.5-cx) - hw
			d := math.Hypot(max(dx, 0), max(dy, 0)) + min(max(dx, dy), 0) - radius
			if d < 0.75 {
				blendPixel(img, x, y, col, clamp01(0.75-d))
			}
		}
	}
}

func drawTriangle(img *image.NRGBA, x0, y0, x1, y1, x2, y2 float64, col color.NRGBA) {
	minX := int(math.Floor(min(x0, min(x1, x2)) - 1.5))
	maxX := int(math.Ceil(max(x0, max(x1, x2)) + 1.5))
	minY := int(math.Floor(min(y0, min(y1, y2)) - 1.5))
	maxY := int(math.Ceil(max(y0, max(y1, y2)) + 1.5))
	area := (x1-x0)*(y2-y0) - (y1-y0)*(x2-x0)
	if math.Abs(area) < 1e-6 {
		return
	}
	sign := 1.0
	if area < 0 {
		sign = -1.0
	}
	for y := minY; y <= maxY; y++ {
		py := float64(y) + 0.5
		for x := minX; x <= maxX; x++ {
			px := float64(x) + 0.5
			e0 := distToEdge(px, py, x0, y0, x1, y1, sign)
			e1 := distToEdge(px, py, x1, y1, x2, y2, sign)
			e2 := distToEdge(px, py, x2, y2, x0, y0, sign)
			d := max(e0, max(e1, e2))
			if d < 0.75 {
				blendPixel(img, x, y, col, clamp01(0.75-d))
			}
		}
	}
}

func distToEdge(px, py, ax, ay, bx, by, sign float64) float64 {
	ex, ey := bx-ax, by-ay
	elen := math.Hypot(ex, ey)
	return -sign * ((px-ax)*ey - (py-ay)*ex) / elen
}

func drawZ(img *image.NRGBA, cx, cy, size, strokeR float64, col color.NRGBA) {
	h := size * 0.55
	drawCapsule(img, cx-h, cy-h, cx+h, cy-h, strokeR, col)
	drawCapsule(img, cx+h, cy-h, cx-h, cy+h, strokeR, col)
	drawCapsule(img, cx-h, cy+h, cx+h, cy+h, strokeR, col)
}

func rgbToHSL(r8, g8, b8 uint8) (h, s, l float64) {
	r, g, b := float64(r8)/255.0, float64(g8)/255.0, float64(b8)/255.0
	mx := max(r, max(g, b))
	mn := min(r, min(g, b))
	l = (mx + mn) / 2.0
	d := mx - mn
	if d < 1e-6 {
		return 0, 0, l
	}
	if l < 0.5 {
		s = d / (mx + mn)
	} else {
		s = d / (2.0 - mx - mn)
	}
	switch mx {
	case r:
		h = (g - b) / d
		if g < b {
			h += 6
		}
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	h /= 6.0
	return h, s, l
}

func hslToRGB(h, s, l float64) (uint8, uint8, uint8) {
	if s <= 1e-5 {
		v := uint8(math.Round(clamp01(l) * 255.0))
		return v, v, v
	}
	var q float64
	if l < 0.5 {
		q = l * (1 + s)
	} else {
		q = l + s - l*s
	}
	p := 2*l - q
	r := hue2rgb(p, q, h+1.0/3.0)
	g := hue2rgb(p, q, h)
	b := hue2rgb(p, q, h-1.0/3.0)
	return uint8(math.Round(clamp01(r) * 255.0)),
		uint8(math.Round(clamp01(g) * 255.0)),
		uint8(math.Round(clamp01(b) * 255.0))
}

func hue2rgb(p, q, t float64) float64 {
	if t < 0 {
		t++
	}
	if t > 1 {
		t--
	}
	switch {
	case t < 1.0/6.0:
		return p + (q-p)*6*t
	case t < 1.0/2.0:
		return q
	case t < 2.0/3.0:
		return p + (q-p)*(2.0/3.0-t)*6
	default:
		return p
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func companionAvatar(c *ui.Context, pal cds.Palette, avatar tangma.CompanionAvatar, slug, name string) ui.Element {
	return companionAvatarStateSized(c, pal, avatar, CompanionStateIdle, slug, name, 24)
}

func companionAvatarSized(c *ui.Context, pal cds.Palette, avatar tangma.CompanionAvatar, slug, name string, size float32) ui.Element {
	return companionAvatarStateSized(c, pal, avatar, CompanionStateIdle, slug, name, size)
}

// companionAvatarStateSized renders the Sugar Bot mascot directly on a 100%
// transparent background (no colored circle/square background or border).
func companionAvatarStateSized(c *ui.Context, pal cds.Palette, avatar tangma.CompanionAvatar, state CompanionState, slug, name string, size float32) ui.Element {
	if size <= 0 {
		size = 24
	}
	bmp := resolveAvatarBitmap(avatar, state)
	box := ui.Box(c).Size(size, size).Shrink(0).Center()
	box.Children(func() {
		ui.Image(c, bmp).Size(size, size)
	})
	return box
}

var companionAnimEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

type companionMotion struct {
	dx, dy, scaleX, scaleY, rotateDeg, glowAlpha float32
}

// companionMotionSample computes smooth, state-reactive breathing, bobbing, and
// squash-and-stretch parameters at elapsed time tSec.
func companionMotionSample(state CompanionState, tSec float64, hovered bool) companionMotion {
	st := normalizeCompanionState(state)
	m := companionMotion{scaleX: 1, scaleY: 1}
	switch st {
	case CompanionStateWorking:
		phase := tSec * (2 * math.Pi / 0.95)
		hop := max(0.0, math.Sin(phase))
		squish := math.Sin(phase * 2)
		m.dy = float32(-2.2 * hop)
		m.scaleX = float32(1.0 + 0.036*(1-hop) - 0.018*squish)
		m.scaleY = float32(1.0 - 0.036*(1-hop) + 0.022*squish)
		m.rotateDeg = float32(2.6 * math.Sin(phase*0.5))
		m.glowAlpha = float32(0.11 + 0.06*(0.5+0.5*math.Sin(phase)))
	case CompanionStateThinking:
		phase := tSec * (2 * math.Pi / 1.9)
		sway := math.Sin(phase)
		pulse := 0.5 + 0.5*math.Sin(phase*2)
		m.dy = float32(-1.4 * (0.5 + 0.5*math.Sin(phase-math.Pi/2)))
		m.scaleX = float32(1.0 + 0.02*math.Sin(phase))
		m.scaleY = float32(1.0 - 0.02*math.Sin(phase))
		m.rotateDeg = float32(3.2 * sway)
		m.glowAlpha = float32(0.09 + 0.07*pulse)
	case CompanionStateSearching:
		phase := tSec * (2 * math.Pi / 1.55)
		scan := math.Sin(phase)
		m.dx = float32(1.8 * scan)
		m.dy = float32(-1.3 * math.Abs(math.Cos(phase)))
		m.scaleX = float32(1.0 + 0.02*math.Cos(phase*2))
		m.scaleY = float32(1.0 - 0.02*math.Cos(phase*2))
		m.rotateDeg = float32(3.8 * scan)
		m.glowAlpha = float32(0.10 + 0.05*(0.5+0.5*math.Cos(phase)))
	case CompanionStateHappy, CompanionStateDone:
		phase := tSec * (2 * math.Pi / 1.25)
		bounce := math.Abs(math.Sin(phase))
		m.dy = float32(-2.1 * bounce)
		m.scaleX = float32(1.0 + 0.035*(1-bounce))
		m.scaleY = float32(1.0 - 0.028*(1-bounce) + 0.02*bounce)
		m.rotateDeg = float32(3.0 * math.Sin(phase))
		if st == CompanionStateDone {
			m.glowAlpha = float32(0.08 + 0.05*(0.5+0.5*math.Sin(phase)))
		}
	case CompanionStateConfused:
		phase := tSec * (2 * math.Pi / 1.7)
		m.dy = float32(-0.9 * (0.5 + 0.5*math.Sin(phase)))
		m.rotateDeg = float32(4.2 * math.Sin(phase))
		m.scaleX = float32(1.0 + 0.015*math.Cos(phase))
		m.scaleY = float32(1.0 - 0.015*math.Cos(phase))
		m.glowAlpha = 0.09
	case CompanionStateFailed:
		phase := tSec * (2 * math.Pi / 1.4)
		shiver := math.Sin(tSec*18.0) * math.Max(0, math.Sin(phase))
		m.dx = float32(1.2 * shiver)
		m.rotateDeg = float32(2.4 * shiver)
		m.glowAlpha = float32(0.12 + 0.06*(0.5+0.5*math.Sin(phase)))
	case CompanionStateSleeping:
		phase := tSec * (2 * math.Pi / 3.8)
		breath := math.Sin(phase)
		m.dy = float32(-0.5 * (0.5 + 0.5*breath))
		m.scaleX = float32(1.0 + 0.03*breath)
		m.scaleY = float32(1.0 - 0.03*breath)
		m.rotateDeg = float32(-1.8 + 0.6*breath)
	default: // CompanionStateIdle
		phase := tSec * (2 * math.Pi / 2.8)
		breath := math.Sin(phase)
		sway := math.Sin(tSec * (2 * math.Pi / 5.6))
		m.dy = float32(-1.1 * (0.5 + 0.5*math.Sin(phase-math.Pi/2)))
		m.scaleX = float32(1.0 + 0.024*breath)
		m.scaleY = float32(1.0 - 0.024*breath)
		m.rotateDeg = float32(1.3 * sway)
	}
	if hovered {
		m.scaleX *= 1.06
		m.scaleY *= 1.06
		m.dy -= 1.0
	}
	return m
}

func resolveMascotGlowColor(pal cds.Palette, avatar tangma.CompanionAvatar, state CompanionState) ui.Color {
	switch normalizeCompanionState(state) {
	case CompanionStateFailed:
		return pal.Danger
	case CompanionStateConfused:
		return pal.Warning
	case CompanionStateDone, CompanionStateHappy:
		return pal.Success
	}
	if _, rgb, ok := resolveBodyColorPreset(avatar.Color); ok {
		return ui.RGB(rgb.R, rgb.G, rgb.B)
	}
	return pal.Brand
}

// resolveCompanionBodyAccent returns the signature candy hue of avatar for
// coordinating desktop-pet vector accessories (scarf/collar/sparkles) with the
// Companion PNG head.
func resolveCompanionBodyAccent(pal cds.Palette, avatar tangma.CompanionAvatar) ui.Color {
	if _, rgb, ok := resolveBodyColorPreset(avatar.Color); ok {
		return ui.RGB(rgb.R, rgb.G, rgb.B)
	}
	p := resolvePortrait(avatar.Glyph)
	if p.defaultAccent.A > 0 {
		return ui.RGB(p.defaultAccent.R, p.defaultAccent.G, p.defaultAccent.B)
	}
	return pal.Brand
}

// drawCompanionHeadFrameless draws the transparent Companion PNG head directly with
// zero circular well or background plate, for compositing seamlessly onto the
// frameless desktop-pet stick-figure body.
func drawCompanionHeadFrameless(p *ui.Painter, bmp *ui.Bitmap, dst ui.Rect, pivotX, pivotY, scaleX, scaleY, rotateDeg, dx, dy float32) {
	if p == nil || bmp == nil || dst.W <= 0 || dst.H <= 0 {
		return
	}
	tr := ui.Scaling(scaleX, scaleY).
		Then(ui.Rotation(rotateDeg)).
		Then(ui.Translation(dx, dy))
	p.Transform(tr, pivotX, pivotY, func() {
		p.ImageRegion(bmp, ui.Rect{}, dst, ui.ImageOptions{})
	})
}

// shouldAnimateCompanionState returns true only for active, interactive, or brief
// transition states so idle/sleeping/resting avatars do not spin GPU frames.
func shouldAnimateCompanionState(state CompanionState, hovered bool) bool {
	if hovered {
		return true
	}
	switch normalizeCompanionState(state) {
	case CompanionStateThinking, CompanionStateWorking, CompanionStateSearching, CompanionStateConfused, CompanionStateHappy:
		return true
	default:
		return false
	}
}

// companionAvatarAnimated renders the Sugar Bot mascot in a fixed layout box with
// smooth GPU-accelerated state-reactive motion driven by MyGo's
// Painter.AnimationFrame only during active/hover states (never spinning at idle).
func companionAvatarAnimated(c *ui.Context, pal cds.Palette, avatar tangma.CompanionAvatar, state CompanionState, slug, name string, boxSize, spriteSize float32, hovered bool) ui.Element {
	return companionAvatarAnimatedOpts(c, pal, avatar, state, slug, name, boxSize, spriteSize, hovered, true)
}

// companionAvatarAnimatedFrameless renders the animated mascot directly on a
// transparent canvas with zero circular backdrop well, ideal for sidebar rows
// and custom pedestal stages.
func companionAvatarAnimatedFrameless(c *ui.Context, pal cds.Palette, avatar tangma.CompanionAvatar, state CompanionState, slug, name string, boxSize, spriteSize float32, hovered bool) ui.Element {
	return companionAvatarAnimatedOpts(c, pal, avatar, state, slug, name, boxSize, spriteSize, hovered, false)
}

func companionAvatarAnimatedOpts(c *ui.Context, pal cds.Palette, avatar tangma.CompanionAvatar, state CompanionState, slug, name string, boxSize, spriteSize float32, hovered, showWell bool) ui.Element {
	if boxSize <= 0 {
		boxSize = 48
	}
	if spriteSize <= 0 || spriteSize > boxSize {
		spriteSize = boxSize
	}
	bmp := resolveAvatarBitmap(avatar, state)
	glowColor := resolveMascotGlowColor(pal, avatar, state)
	reduceMotion := c != nil && c.Preferences().ReduceMotion
	animate := !reduceMotion && shouldAnimateCompanionState(state, hovered)
	label := name
	if label == "" {
		label = slug
	}

	box := ui.Box(c).Size(boxSize, boxSize).Shrink(0)
	if label != "" {
		box.Label(label)
	}
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		var motion companionMotion
		if !animate {
			motion = companionMotion{scaleX: 1, scaleY: 1}
			if hovered {
				motion.scaleX, motion.scaleY = 1.05, 1.05
			}
		} else {
			p.AnimationFrame()
			t := p.Now().Sub(companionAnimEpoch).Seconds()
			motion = companionMotionSample(state, t, hovered)
		}

		if showWell && !pal.Dark {
			wellInset := max(float32(1), (r.W-spriteSize)*0.10)
			well := ui.Rect{
				X: r.X + wellInset,
				Y: r.Y + wellInset,
				W: r.W - wellInset*2,
				H: r.H - wellInset*2,
			}
			wellRadius := well.W / 2
			p.Fill(well, pal.Border, wellRadius)
			inner := ui.Rect{X: well.X + 1, Y: well.Y + 1, W: max(0, well.W-2), H: max(0, well.H-2)}
			p.Fill(inner, pal.Surface0.Mix(cds.Gray900, 0.05), inner.W/2)
		}

		if motion.glowAlpha > 0 {
			ringInset := max(float32(1), (r.W-spriteSize)*0.25)
			ring := ui.Rect{
				X: r.X + ringInset,
				Y: r.Y + ringInset,
				W: r.W - ringInset*2,
				H: r.H - ringInset*2,
			}
			p.Fill(ring, glowColor.Alpha(motion.glowAlpha), ring.W/2)
		}

		padX := (r.W - spriteSize) / 2
		padY := (r.H - spriteSize) / 2
		dst := ui.Rect{X: r.X + padX, Y: r.Y + padY, W: spriteSize, H: spriteSize}
		pivotX := r.X + r.W*0.5
		pivotY := r.Y + padY + spriteSize*0.84
		tr := ui.Scaling(motion.scaleX, motion.scaleY).
			Then(ui.Rotation(motion.rotateDeg)).
			Then(ui.Translation(motion.dx, motion.dy))
		p.Transform(tr, pivotX, pivotY, func() {
			p.ImageRegion(bmp, ui.Rect{}, dst, ui.ImageOptions{})
		})
	})
	return box
}

const (
	inlineAvatarShapeTileSize float32 = 44
	inlineAvatarShapeIconSize float32 = 34
	inlineAvatarColorBtnH     float32 = 28
	inlineAvatarSwatchSize    float32 = 16
)

// renderInlineAvatarPicker renders the 12 Sugar Bot shapes (6x2) and 12 candy
// color swatches directly inside a modal card with zero nested popovers and no
// redundant "形象" or "配色" section headings.
func renderInlineAvatarPicker(c *ui.Context, pal cds.Palette, draft *tangma.CompanionAvatar) {
	ui.Column(c).
		FillWidth().
		Padding(cds.Space3).
		Gap(cds.Space2).
		Radius(cds.RadiusPanel).
		Background(pal.Surface0).
		Border(1, pal.Border.Alpha(0.75)).
		AlignItems(ui.Center).
		Children(func() {
			activePortrait := resolvePortrait(draft.Glyph)
			for row := 0; row < 2; row++ {
				c.Key(fmt.Sprintf("shape-row-%d", row))
				ui.Row(c).Justify(ui.Center).Gap(6).Children(func() {
					start := row * 6
					end := min(len(portraits), start+6)
					for _, portrait := range portraits[start:end] {
						c.Key(portrait.id)
						active := activePortrait.id == portrait.id
						b := ui.ButtonBase(c).
							Size(inlineAvatarShapeTileSize, inlineAvatarShapeTileSize).
							Center().
							Radius(cds.RadiusPanel).
							Checked(active).
							Label("形象 " + portrait.name).
							Tooltip(portrait.name)
						cds.InteractiveCursor(b)
						if active {
							b.Background(pal.BrandSubtle).Border(1.5, pal.Brand)
						} else if b.Pressed() {
							b.Background(pal.SurfacePressed)
						} else if b.Hovered() {
							b.Background(pal.SurfaceHover)
						}
						b.Transition(cds.ColorTransition(c))
						previewAvatar := tangma.CompanionAvatar{Glyph: portrait.id, Color: draft.Color}
						b.Children(func() {
							ui.Image(c, resolveAvatarBitmap(previewAvatar, CompanionStateIdle)).Size(inlineAvatarShapeIconSize, inlineAvatarShapeIconSize)
						})
						if b.Clicked() {
							draft.Glyph = portrait.id
						}
					}
				})
			}

			cds.Divider(c, pal)
			activeColorKey, _, _ := resolveBodyColorPreset(draft.Color)
			for row := 0; row < 2; row++ {
				c.Key(fmt.Sprintf("color-row-%d", row))
				ui.Row(c).Justify(ui.Center).Gap(6).Children(func() {
					start := row * 6
					end := min(len(companionColorPresets), start+6)
					for idx := start; idx < end; idx++ {
						preset := companionColorPresets[idx]
						c.Key(preset.name)
						value := preset.name
						if idx == 0 {
							value = ""
						}
						active := activeColorKey == value
						b := ui.ButtonBase(c).
							Size(inlineAvatarShapeTileSize, inlineAvatarColorBtnH).
							Center().
							Radius(cds.RadiusBtnXS).
							Checked(active).
							Label("颜色 " + preset.name).
							Tooltip(preset.name)
						cds.InteractiveCursor(b)
						if active {
							b.Background(pal.BrandSubtle).Border(1.5, pal.Brand)
						} else if b.Pressed() {
							b.Background(pal.SurfacePressed)
						} else if b.Hovered() {
							b.Background(pal.SurfaceHover)
						}
						b.Transition(cds.ColorTransition(c))
						b.Children(func() {
							if idx == 0 {
								ui.Text(c, "默认").
									FontSize(cds.TextMicro).
									FontWeight(cds.UIWeight(cds.WeightMedium)).
									TextColor(pal.TextPrimary).
									SingleLine().
									Top(cds.OpticalTextOffset(cds.TextMicro))
								return
							}
							swatch := ui.RGB(preset.rgb.R, preset.rgb.G, preset.rgb.B)
							ui.Box(c).Size(inlineAvatarSwatchSize, inlineAvatarSwatchSize).Radius(inlineAvatarSwatchSize / 2).Background(swatch).Border(1, pal.Border)
						})
						if b.Clicked() {
							draft.Color = value
						}
					}
				})
			}
		})
}
