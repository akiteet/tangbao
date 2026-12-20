package cds

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

const DefaultAccentHex = "#c6613f"

// AccentPreset defines a built-in accent color option shown in Appearance settings.
type AccentPreset struct {
	ID    string
	Label string
	Hex   string
}

var AccentPresets = []AccentPreset{
	{ID: "clay", Label: "陶土橙", Hex: "#c6613f"},
	{ID: "ocean", Label: "深海蓝", Hex: "#2563eb"},
	{ID: "emerald", Label: "翡翠绿", Hex: "#059669"},
	{ID: "violet", Label: "鸢尾紫", Hex: "#7c3aed"},
	{ID: "rose", Label: "玫瑰红", Hex: "#e11d48"},
	{ID: "amber", Label: "琥珀金", Hex: "#d97706"},
}

// ParseAccentHex normalizes a #rgb or #rrggbb hex string into an opaque color.
func ParseAccentHex(raw string) (ui.Color, string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ClayEmphasized, DefaultAccentHex, false
	}
	if !strings.HasPrefix(s, "#") {
		s = "#" + s
	}
	h := s[1:]
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	if len(h) != 6 {
		return ClayEmphasized, DefaultAccentHex, false
	}
	var r, g, b uint8
	if _, err := fmt.Sscanf(h, "%02x%02x%02x", &r, &g, &b); err != nil {
		return ClayEmphasized, DefaultAccentHex, false
	}
	return ui.RGB(r, g, b), fmt.Sprintf("#%02x%02x%02x", r, g, b), true
}

func ColorHex(c ui.Color) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

// ThemeMode selects how the CDS palette resolves light vs dark appearance.
type ThemeMode uint8

const (
	ThemeAuto ThemeMode = iota
	ThemeLight
	ThemeDark
)

// Warm grayscale and terracotta color constants from Tangbao's CDS specification.
var (
	Clay           = ui.Hex("#d97757")
	ClayEmphasized = ui.Hex("#c6613f")
	ClayHoverLight = ui.Hex("#cc5a36")
	ClayHoverDark  = ui.Hex("#e08264")
	ClayLightBg    = ui.Hex("#fbf3ef")

	Gray0   = ui.Hex("#ffffff")
	Gray10  = ui.Hex("#fcfcfb")
	Gray20  = ui.Hex("#f9f9f7")
	Gray30  = ui.Hex("#f6f6f4")
	Gray40  = ui.Hex("#f3f3f0")
	Gray50  = ui.Hex("#f0efec")
	Gray100 = ui.Hex("#e1e0d9")
	Gray200 = ui.Hex("#c3c2b7")
	Gray400 = ui.Hex("#898781")
	Gray600 = ui.Hex("#52514e")
	Gray750 = ui.Hex("#2c2c2a")
	Gray800 = ui.Hex("#20201f")
	Gray830 = ui.Hex("#1a1a19")
	Gray850 = ui.Hex("#151515")
	Gray900 = ui.Hex("#0b0b0b")
)

// CDS shell and page layout dimensions (DIPs).
const (
	HeaderHeight           float32 = 45
	SidebarWidth           float32 = 288
	SidebarRailWidth       float32 = 56
	ShellInset             float32 = 8
	SheetRadius            float32 = 12
	SplitGap               float32 = 6
	ContentMaxWidth        float32 = 768
	PagePadding            float32 = 32
	DrawerWidth            float32 = 360
	ModalMaxWidth          float32 = 560
	SettingsModalMaxWidth  float32 = 1152
	SettingsModalMaxHeight float32 = 720
)

// ChatWidth selects one of the three fixed conversation column widths.
type ChatWidth uint8

const (
	ChatWidthMedium  ChatWidth = iota // 960px reading column / 700px user bubble (default)
	ChatWidthCompact                  // 768px reading column / 580px user bubble
	ChatWidthWide                     // 1160px reading column / 820px user bubble
)

// MaxWidth returns the reading column max width in DIPs.
func (w ChatWidth) MaxWidth() float32 {
	switch w {
	case ChatWidthCompact:
		return ContentMaxWidth
	case ChatWidthWide:
		return 1160
	default:
		return 960
	}
}

// UserBubbleMaxWidth returns the maximum user bubble width in DIPs.
func (w ChatWidth) UserBubbleMaxWidth() float32 {
	switch w {
	case ChatWidthCompact:
		return 580
	case ChatWidthWide:
		return 820
	default:
		return 700
	}
}

// AssistantBubbleMaxWidth returns the maximum assistant reply bubble width in DIPs.
func (w ChatWidth) AssistantBubbleMaxWidth() float32 {
	switch w {
	case ChatWidthCompact:
		return 760
	case ChatWidthWide:
		return 1040
	default:
		return 880
	}
}

// String returns the canonical persisted setting key for w.
func (w ChatWidth) String() string {
	switch w {
	case ChatWidthCompact:
		return "compact"
	case ChatWidthWide:
		return "wide"
	default:
		return "medium"
	}
}

// ParseChatWidth maps persisted "chatWidth" values to ChatWidth, migrating
// legacy "fill" to ChatWidthWide and defaulting unset values to ChatWidthMedium.
func ParseChatWidth(raw any) ChatWidth {
	s, ok := raw.(string)
	if !ok {
		return ChatWidthMedium
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "compact":
		return ChatWidthCompact
	case "wide", "fill":
		return ChatWidthWide
	default:
		return ChatWidthMedium
	}
}

// CDS button height ladder (DIPs): XS 24/r6, SM 28/r8, MD 32/r8, LG 40/r12.
const (
	ButtonHeightXS float32 = 24
	ButtonHeightSM float32 = 28
	ButtonHeightMD float32 = 32
	ButtonHeightLG float32 = 40
)

// CDS icon size ladder (DIPs): 12 / 14 / 16 / 20 / 24.
const (
	IconSizeXS float32 = 12
	IconSizeSM float32 = 14
	IconSizeMD float32 = 16
	IconSizeLG float32 = 20
	IconSizeXL float32 = 24
)

// CDS corner radius matrix (DIPs).
const (
	RadiusPill       float32 = 999
	RadiusBubble     float32 = 20
	RadiusModal      float32 = 18
	RadiusCard       float32 = 16
	RadiusComposer   float32 = 20
	RadiusUserBubble float32 = 11.29
	RadiusPanel      float32 = 10
	RadiusBtn        float32 = 8
	RadiusBtnXS      float32 = 6
	RadiusBtnSM      float32 = 8
	RadiusBtnMD      float32 = 8
	RadiusBtnLG      float32 = 12
)

// CDS typography scale, line-height ratios, weight tokens, and font families.
const (
	TextBadge              float32 = 11
	TextMicro              float32 = 12
	TextCaption            float32 = 13
	TextCode               float32 = 13
	TextFootnote           float32 = 14
	TextNav                float32 = 15
	TextConversation       float32 = 14
	LineHeightConversation float32 = 1.48
	TextUserBubble         float32 = TextConversation
	TextBody               float32 = 15
	TextHeading            float32 = 16
	TextTitle              float32 = 20
	TextDisplay            float32 = 38

	WeightRegular  = 400
	WeightMedium   = 500
	WeightSemibold = 600

	LineHeightTight float32 = 1.35
	LineHeightUI    float32 = 1.45
	LineHeightCode  float32 = 1.55
	LineHeightBody  float32 = 1.60
)

// preferredCJKSansFamilies lists modern multi-weight Simplified Chinese sans-serif
// fonts in priority order. On Windows, DirectWrite probes each candidate at startup
// to verify it ships real Regular (400) + Medium/Semibold (500/600) faces without
// synthetic bold before promoting it ahead of Microsoft YaHei UI.
var preferredCJKSansFamilies = []string{
	"HarmonyOS Sans SC",
	"MiSans",
	"PingFang SC",
	"HONOR Sans Design",
	"Noto Sans SC",
	"Source Han Sans SC",
	"Sarasa UI SC",
}

type fontProbeResult struct {
	cjkFamilies     []string
	cjkHasMedium    bool
	cjkHasSemibold  bool
	primaryCapRatio float32
}

var (
	typographyProbe = probeSystemTypography()
	FontSans        = buildFontSans(typographyProbe.cjkFamilies)
	FontSerif       = FontSans
	FontMono        = buildFontMono(typographyProbe.cjkFamilies)
)

func buildFontSans(cjk []string) string {
	parts := make([]string, 0, len(cjk)+4)
	parts = append(parts, `"Segoe UI Variable Text"`)
	for _, fam := range cjk {
		parts = append(parts, `"`+fam+`"`)
	}
	parts = append(parts, `"Microsoft YaHei UI"`, `"Segoe UI"`, `sans-serif`)
	return strings.Join(parts, ", ")
}

func buildFontMono(cjk []string) string {
	parts := make([]string, 0, len(cjk)+5)
	parts = append(parts, `"Cascadia Mono"`, `"Consolas"`, `"Sarasa Mono SC"`)
	for _, fam := range cjk {
		parts = append(parts, `"`+fam+`"`)
	}
	parts = append(parts, `"Microsoft YaHei UI"`, `monospace`)
	return strings.Join(parts, ", ")
}

// UIWeight resolves a requested CDS font weight for the active system CJK font
// stack. When the active CJK fallback lacks a true Semibold (500..650) face
// (e.g. Windows stock Microsoft YaHei UI with 290/400/700 only, or static Noto
// Sans SC lacking 600), DirectWrite jumps 600 straight to chunky 700 bold;
// mapping semibold UI labels to 500 keeps Latin crisp on Segoe UI Variable Text
// while preventing bloated 700 Chinese strokes.
func UIWeight(weight int) int {
	if weight >= 550 && weight <= 650 && !typographyProbe.cjkHasSemibold {
		return WeightMedium
	}
	return weight
}

// PrimaryCapHeightRatio returns the cap-height / em ratio of the active primary
// sans-serif UI font (probed from DirectWrite on Windows, 0.70 fallback).
func PrimaryCapHeightRatio() float32 {
	if typographyProbe.primaryCapRatio > 0.5 && typographyProbe.primaryCapRatio < 0.95 {
		return typographyProbe.primaryCapRatio
	}
	return 0.70
}

// CDS 4px spacing grid (DIPs).
const (
	Space1 float32 = 4
	Space2 float32 = 8
	Space3 float32 = 12
	Space4 float32 = 16
	Space5 float32 = 20
	Space6 float32 = 24
	Space8 float32 = 32
)

// StatusKind identifies semantic dot and badge states.
// Ready/Active states always use neutral tones, never orange/brand.
type StatusKind uint8

const (
	StatusActive StatusKind = iota
	StatusReady
	StatusPending
	StatusRunning
	StatusSuccess
	StatusError
)

// Palette holds resolved semantic CDS colors for one appearance mode.
type Palette struct {
	Dark           bool
	CanvasBg       ui.Color
	SheetBg        ui.Color
	SheetBorder    ui.Color
	Surface0       ui.Color
	Surface1       ui.Color
	Surface2       ui.Color
	Surface3       ui.Color
	SurfaceHover   ui.Color
	SurfacePressed  ui.Color
	UserBubble      ui.Color
	AssistantBubble ui.Color
	Backdrop        ui.Color
	Border         ui.Color
	BorderStrong   ui.Color
	TextPrimary    ui.Color
	TextSecondary  ui.Color
	TextMuted      ui.Color
	Brand          ui.Color
	BrandHover     ui.Color
	BrandPressed   ui.Color
	BrandSubtle    ui.Color
	BrandText      ui.Color
	AccentBlue     ui.Color
	Danger         ui.Color
	DangerSubtle   ui.Color
	Warning        ui.Color
	WarningSubtle  ui.Color
	Success        ui.Color
	SuccessSubtle  ui.Color
	FocusRing      ui.Color
	ShadowSM       ui.Color
	ShadowMD       ui.Color
	ShadowLG       ui.Color
}

// LightPalette returns the warm-gray & terracotta CDS light palette.
func LightPalette() Palette {
	return LightPaletteWithAccent(ClayEmphasized)
}

// DarkPalette returns the warm-gray & terracotta CDS dark palette.
func DarkPalette() Palette {
	return DarkPaletteWithAccent(ClayEmphasized)
}

func relativeLuminance(c ui.Color) float64 {
	ch := func(v uint8) float64 {
		s := float64(v) / 255.0
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c.R) + 0.7152*ch(c.G) + 0.0722*ch(c.B)
}

func contrastTextOnAccent(brand ui.Color) ui.Color {
	if relativeLuminance(brand) > 0.42 {
		return Gray900
	}
	return Gray0
}

// LightPaletteWithAccent returns a light CDS palette with subtle accent background micro-injection.
func LightPaletteWithAccent(accent ui.Color) Palette {
	if accent.A == 0 {
		accent = ClayEmphasized
	}
	accent.A = 255
	isDefault := accent == ClayEmphasized
	base := Palette{
		Dark:           false,
		CanvasBg:       ui.Hex("#f2f0ec").Mix(accent, 0.03),
		SheetBg:        ui.Hex("#ffffff"),
		SheetBorder:    ui.RGBA(11, 11, 11, 0.075),
		Surface0:       ui.Hex("#f3f2ee"),
		Surface1:       ui.Hex("#faf9f6"),
		Surface2:       ui.Hex("#ffffff"),
		Surface3:       ui.Hex("#ffffff"),
		SurfaceHover:   Gray40,
		SurfacePressed:  Gray100,
		UserBubble:      Gray50,
		AssistantBubble: ui.Hex("#f5f4f0"),
		Backdrop:        ui.RGBA(11, 11, 11, 0.36),
		Border:         ui.RGBA(11, 11, 11, 0.10),
		BorderStrong:   ui.RGBA(11, 11, 11, 0.20),
		TextPrimary:    Gray900,
		TextSecondary:  Gray600,
		TextMuted:      Gray400,
		Brand:          accent,
		BrandHover:     accent.Mix(Gray900, 0.12),
		BrandPressed:   accent.Mix(Gray900, 0.22),
		BrandSubtle:    accent.Alpha(0.11),
		BrandText:      contrastTextOnAccent(accent),
		AccentBlue:     ui.Hex("#184f95"),
		Danger:         ui.Hex("#dc2626"),
		DangerSubtle:   ui.RGBA(220, 38, 38, 0.10),
		Warning:        ui.Hex("#d97706"),
		WarningSubtle:  ui.RGBA(245, 158, 11, 0.14),
		Success:        ui.Hex("#10b981"),
		SuccessSubtle:  ui.RGBA(16, 185, 129, 0.12),
		FocusRing:      accent.Alpha(0.55),
		ShadowSM:       ui.RGBA(11, 11, 11, 0.06),
		ShadowMD:       ui.RGBA(11, 11, 11, 0.11),
		ShadowLG:       ui.RGBA(11, 11, 11, 0.18),
	}
	if isDefault {
		base.BrandHover = ClayHoverLight
		base.BrandSubtle = ClayLightBg
		return base
	}
	// Soft accent micro-injection across light neutral surfaces.
	base.CanvasBg = ui.Hex("#efefed").Mix(accent, 0.06)
	base.SheetBg = ui.Hex("#ffffff").Mix(accent, 0.008)
	base.Surface0 = ui.Hex("#f3f3f3").Mix(accent, 0.04)
	base.Surface1 = ui.Hex("#fafaf9").Mix(accent, 0.025)
	base.Surface2 = ui.Hex("#ffffff").Mix(accent, 0.012)
	base.Surface3 = ui.Hex("#ffffff").Mix(accent, 0.018)
	base.SurfaceHover = ui.Hex("#f0f0ef").Mix(accent, 0.055)
	base.SurfacePressed = ui.Hex("#e3e3e1").Mix(accent, 0.085)
	base.UserBubble = ui.Hex("#eeeeec").Mix(accent, 0.06)
	base.AssistantBubble = ui.Hex("#f4f3ef").Mix(accent, 0.03)
	borderInk := Gray900.Mix(accent, 0.25)
	base.SheetBorder = borderInk.Alpha(0.08)
	base.Border = borderInk.Alpha(0.11)
	base.BorderStrong = borderInk.Alpha(0.22)
	return base
}

// DarkPaletteWithAccent returns a dark CDS palette with subtle accent background micro-injection.
func DarkPaletteWithAccent(accent ui.Color) Palette {
	if accent.A == 0 {
		accent = ClayEmphasized
	}
	accent.A = 255
	isDefault := accent == ClayEmphasized
	base := Palette{
		Dark:           true,
		CanvasBg:       ui.Hex("#0a0a0b").Mix(accent, 0.035),
		SheetBg:        ui.Hex("#141416"),
		SheetBorder:    ui.RGBA(255, 255, 255, 0.085),
		Surface0:       ui.Hex("#0b0b0b"),
		Surface1:       ui.Hex("#141413"),
		Surface2:       ui.Hex("#1c1c1a"),
		Surface3:       ui.Hex("#252523"),
		SurfaceHover:   Gray750,
		SurfacePressed:  ui.Hex("#363633"),
		UserBubble:      ui.Hex("#262624"),
		AssistantBubble: ui.Hex("#1e1e21"),
		Backdrop:        ui.RGBA(0, 0, 0, 0.58),
		Border:         ui.RGBA(255, 255, 255, 0.10),
		BorderStrong:   ui.RGBA(255, 255, 255, 0.22),
		TextPrimary:    Gray50,
		TextSecondary:  Gray200,
		TextMuted:      Gray400,
		Brand:          accent,
		BrandHover:     accent.Mix(Gray0, 0.14),
		BrandPressed:   accent.Mix(Gray900, 0.15),
		BrandSubtle:    accent.Alpha(0.16),
		BrandText:      contrastTextOnAccent(accent),
		AccentBlue:     ui.Hex("#6da7ec"),
		Danger:         ui.Hex("#f87171"),
		DangerSubtle:   ui.RGBA(248, 113, 113, 0.14),
		Warning:        ui.Hex("#fbbf24"),
		WarningSubtle:  ui.RGBA(251, 191, 36, 0.14),
		Success:        ui.Hex("#34d399"),
		SuccessSubtle:  ui.RGBA(52, 211, 153, 0.14),
		FocusRing:      accent.Alpha(0.65),
		ShadowSM:       ui.RGBA(0, 0, 0, 0.28),
		ShadowMD:       ui.RGBA(0, 0, 0, 0.42),
		ShadowLG:       ui.RGBA(0, 0, 0, 0.56),
	}
	if isDefault {
		base.BrandHover = ClayHoverDark
		return base
	}
	// Soft accent micro-injection across dark obsidian surfaces.
	base.CanvasBg = ui.Hex("#09090b").Mix(accent, 0.055)
	base.SheetBg = ui.Hex("#141416").Mix(accent, 0.025)
	base.Surface0 = ui.Hex("#0b0b0c").Mix(accent, 0.05)
	base.Surface1 = ui.Hex("#131314").Mix(accent, 0.035)
	base.Surface2 = ui.Hex("#1c1c1d").Mix(accent, 0.04)
	base.Surface3 = ui.Hex("#242426").Mix(accent, 0.05)
	base.SurfaceHover = ui.Hex("#2b2b2d").Mix(accent, 0.07)
	base.SurfacePressed = ui.Hex("#353538").Mix(accent, 0.10)
	base.UserBubble = ui.Hex("#232325").Mix(accent, 0.075)
	base.AssistantBubble = ui.Hex("#1d1d20").Mix(accent, 0.045)
	borderInk := Gray0.Mix(accent, 0.18)
	base.SheetBorder = borderInk.Alpha(0.09)
	base.Border = borderInk.Alpha(0.11)
	base.BorderStrong = borderInk.Alpha(0.22)
	return base
}

// StatusColor maps a semantic StatusKind to its CDS dot/indicator color:
// active/ready=neutral, pending=warning, running=accent, success=success, error=danger.
func StatusColor(pal Palette, status StatusKind) ui.Color {
	switch status {
	case StatusPending:
		return pal.Warning
	case StatusRunning:
		return pal.Brand
	case StatusSuccess:
		return pal.Success
	case StatusError:
		return pal.Danger
	default:
		return pal.TextMuted
	}
}

// ParseStatus normalizes Chinese or internal status strings into StatusKind.
func ParseStatus(s string) StatusKind {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "running", "in_progress", "executing", "streaming", "运行中":
		return StatusRunning
	case "success", "succeeded", "done", "completed", "ok", "成功", "已完成", "完成":
		return StatusSuccess
	case "error", "failed", "fail", "denied", "rejected", "错误", "失败", "已拒绝":
		return StatusError
	case "pending", "approval", "waiting", "awaiting_approval", "needs_approval", "待审批":
		return StatusPending
	case "ready", "idle", "已就绪":
		return StatusReady
	default:
		return StatusActive
	}
}

// Motion holds the four CDS spring presets honoring desktop ReduceMotion.
// Under ReduceMotion, all springs have Duration=0 and FollowEnabled is false.
type Motion struct {
	ReduceMotion  bool
	FollowEnabled bool
	Snap          ui.Animation
	Base          ui.Animation
	Sheet         ui.Animation
	Follow        ui.Animation
}

// EffectiveMotion resolves CDS motion curves for the current context.
func EffectiveMotion(c *ui.Context) Motion {
	if c != nil && c.Preferences().ReduceMotion {
		zero := ui.Animation{Spring: ui.SpringOptions{Duration: 0}}
		return Motion{
			ReduceMotion:  true,
			FollowEnabled: false,
			Snap:          zero,
			Base:          zero,
			Sheet:         zero,
			Follow:        zero,
		}
	}
	return Motion{
		ReduceMotion:  false,
		FollowEnabled: true,
		Snap:          ui.Animation{Spring: ui.SpringOptions{Duration: 180 * time.Millisecond, Bounce: 0.0}},
		Base:          ui.Animation{Spring: ui.SpringOptions{Duration: 260 * time.Millisecond, Bounce: 0.1}},
		Sheet:         ui.Animation{Spring: ui.SpringOptions{Duration: 320 * time.Millisecond, Bounce: 0.05}},
		Follow:        ui.Animation{Spring: ui.SpringOptions{Duration: 220 * time.Millisecond, Bounce: 0.08}},
	}
}

// FollowAllowed reports whether sliding/matched follow animations may run.
func (m Motion) FollowAllowed() bool {
	return !m.ReduceMotion && m.FollowEnabled && m.Follow.Spring.Duration > 0
}

// FollowTransition returns a matched-geometry transition when follow motion is
// allowed, or an empty no-op transition when ReduceMotion disables follow.
func (m Motion) FollowTransition(match any) ui.ElementTransition {
	if !m.FollowAllowed() {
		return ui.ElementTransition{}
	}
	anim := m.Follow
	return ui.ElementTransition{
		Animation: &anim,
		Position:  true,
		Size:      true,
		Match:     match,
	}
}

// ApplyMotion suppresses animations for the current frame when ReduceMotion is active.
func ApplyMotion(c *ui.Context, m Motion) {
	if c != nil && m.ReduceMotion {
		c.DisableAnimations()
	}
}

// Theme returns a MyGo ui.Theme configured with CDS warm gray, terracotta, and sans-serif tokens.
func Theme(dark bool) *ui.Theme {
	return ThemeWithAccent(dark, ClayEmphasized)
}

// ThemeWithAccent returns a MyGo ui.Theme resolved for dark mode and the active accent color.
func ThemeWithAccent(dark bool, accent ui.Color) *ui.Theme {
	p := LightPaletteWithAccent(accent)
	if dark {
		p = DarkPaletteWithAccent(accent)
	}
	return &ui.Theme{
		Dark:           p.Dark,
		Background:     p.Surface1,
		Surface:        p.Surface2,
		SurfaceHover:   p.SurfaceHover,
		SurfacePressed: p.SurfacePressed,
		Border:         p.Border,
		Text:           p.TextPrimary,
		TextMuted:      p.TextMuted,
		Accent:         p.Brand,
		AccentHover:    p.BrandHover,
		AccentPressed:  p.BrandPressed,
		AccentText:     p.BrandText,
		Danger:         p.Danger,
		Warning:        p.Warning,
		Success:        p.Success,
		Selection:      p.Brand.Alpha(0.25),
		Focus:          p.FocusRing,
		Inverse:        p.TextPrimary,
		InverseText:    p.Surface1,
		Scrollbar:      p.BorderStrong,
		ScrollbarWidth: 6,
		Radius:         RadiusBtn,
		Spacing:        Space1,
		FontSize:       TextFootnote,
		Font:           FontSans,
	}
}

// Resolve computes the active CDS Palette, Motion, and dark flag from Context and ThemeMode.
func Resolve(c *ui.Context, mode ThemeMode) (Palette, Motion, bool) {
	return ResolveWithAccent(c, mode, ClayEmphasized)
}

// ResolveWithAccent computes the active CDS Palette, Motion, and dark flag with custom accent micro-injection.
func ResolveWithAccent(c *ui.Context, mode ThemeMode, accent ui.Color) (Palette, Motion, bool) {
	dark := false
	if c != nil {
		switch mode {
		case ThemeLight:
			dark = false
		case ThemeDark:
			dark = true
		default:
			dark = c.Theme().Dark
		}
	} else {
		dark = mode == ThemeDark
	}
	pal := LightPaletteWithAccent(accent)
	if dark {
		pal = DarkPaletteWithAccent(accent)
	}
	return pal, EffectiveMotion(c), dark
}

// Compact metrics for the desktop programming workspace.
const (
	WorkspaceTabHeight float32 = 32
	WorkspaceRowHeight float32 = 26
	WorkspaceRadius    float32 = 6
)
