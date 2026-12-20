package cds

import (
	"math"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestThemeAndPreferences(t *testing.T) {
	var (
		gotDark         bool
		gotReduceMotion bool
		clicked         int
	)

	view := func(c *ui.Context) {
		pal, motion, dark := Resolve(c, ThemeAuto)
		gotDark = dark
		gotReduceMotion = motion.ReduceMotion
		ApplyMotion(c, motion)
		c.SetTheme(Theme(dark))

		SurfaceCard(c, pal, RadiusCard).Padding(12).Gap(8).Children(func() {
			Badge(c, pal, "已就绪", ToneNeutral)
			if Button(c, pal, "确认执行", ButtonPrimary).Clicked() {
				clicked++
			}
		})
	}

	tt := ui.NewTester(view, 400, 300)
	if gotDark {
		t.Fatal("expected initial theme to be light")
	}
	if gotReduceMotion {
		t.Fatal("expected ReduceMotion to start false")
	}

	if err := tt.Click("确认执行"); err != nil {
		t.Fatalf("click 确认执行: %v", err)
	}
	if clicked != 1 {
		t.Fatalf("expected clicked=1, got %d", clicked)
	}

	tt.SetDark(true)
	if !gotDark {
		t.Fatal("expected dark palette after SetDark(true)")
	}

	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	if !gotReduceMotion {
		t.Fatal("expected ReduceMotion=true after SetPreferences")
	}
	if !tt.HasText("已就绪") {
		t.Fatal("expected 已就绪 badge text")
	}
}

func TestTokenMetrics(t *testing.T) {
	// Shell and page layout dimensions.
	if HeaderHeight != 45 {
		t.Fatalf("HeaderHeight = %v, want 45", HeaderHeight)
	}
	if SidebarWidth != 288 {
		t.Fatalf("SidebarWidth = %v, want 288", SidebarWidth)
	}
	if SidebarRailWidth != 56 {
		t.Fatalf("SidebarRailWidth = %v, want 56", SidebarRailWidth)
	}
	if ContentMaxWidth != 768 {
		t.Fatalf("ContentMaxWidth = %v, want 768", ContentMaxWidth)
	}
	if PagePadding != 32 {
		t.Fatalf("PagePadding = %v, want 32", PagePadding)
	}
	if DrawerWidth != 360 {
		t.Fatalf("DrawerWidth = %v, want 360", DrawerWidth)
	}
	if RadiusComposer != 20 {
		t.Fatalf("RadiusComposer = %v, want 20", RadiusComposer)
	}
	if TextDisplay != 38 {
		t.Fatalf("TextDisplay = %v, want 38", TextDisplay)
	}

	// Button height and corner-radius ladder: XS 24/r6, SM 28/r8, MD 32/r8, LG 40/r12.
	ladder := []struct {
		size  ButtonSize
		wantH float32
		wantR float32
		name  string
	}{
		{ButtonXS, 24, 6, "XS"},
		{ButtonSM, 28, 8, "SM"},
		{ButtonMD, 32, 8, "MD"},
		{ButtonLG, 40, 12, "LG"},
	}
	for _, tc := range ladder {
		h, r, _, _ := ButtonMetrics(tc.size)
		if h != tc.wantH || r != tc.wantR {
			t.Fatalf("ButtonMetrics(%s) = (h=%v, r=%v), want (h=%v, r=%v)", tc.name, h, r, tc.wantH, tc.wantR)
		}
	}

	// Typography and user-bubble geometry.
	if TextBody != 15 || LineHeightBody != 1.60 {
		t.Fatalf("body typography = (%v, %v), want (15, 1.60)", TextBody, LineHeightBody)
	}
	if TextBadge != 11 || TextCode != 13 {
		t.Fatalf("compact typography = (badge=%v, code=%v), want (11, 13)", TextBadge, TextCode)
	}
	if WeightRegular != 400 || WeightMedium != 500 || WeightSemibold != 600 {
		t.Fatalf("weights = (%d, %d, %d), want (400, 500, 600)", WeightRegular, WeightMedium, WeightSemibold)
	}
	if LineHeightTight != 1.35 || LineHeightUI != 1.45 || LineHeightCode != 1.55 {
		t.Fatalf("line heights = (tight=%v, ui=%v, code=%v), want (1.35, 1.45, 1.55)", LineHeightTight, LineHeightUI, LineHeightCode)
	}
	if WorkspaceTabHeight != 32 {
		t.Fatalf("WorkspaceTabHeight = %v, want 32", WorkspaceTabHeight)
	}
	if TextUserBubble != 14 || math.Abs(float64(RadiusUserBubble-11.29)) > 1e-4 {
		t.Fatalf("user bubble = (font=%v, r=%v), want (14, 11.29)", TextUserBubble, RadiusUserBubble)
	}
	if Theme(false).Font != FontSans || Theme(true).Font != FontSans {
		t.Fatalf("expected sans-serif FontSans %q on light and dark themes", FontSans)
	}
	if strings.Contains(FontSans, "AnthropicSans") || strings.Contains(FontSans, "Inter") || !strings.Contains(FontSans, "Segoe UI Variable Text") {
		t.Fatalf("expected OS-native FontSans stack without missing/unbundled fonts, got %q", FontSans)
	}
	if FontMono == FontSans || !strings.Contains(FontMono, "Cascadia Mono") || !strings.Contains(FontMono, "Sarasa Mono SC") || !strings.Contains(FontMono, "monospace") {
		t.Fatalf("expected crisp monospace FontMono stack with CJK fallback, got %q", FontMono)
	}

	// Primary clay button contrast >= 3:1 against white text/icon.
	light := LightPalette()
	if light.Brand != ClayEmphasized {
		t.Fatalf("Brand = %+v, want ClayEmphasized (#c6613f)", light.Brand)
	}
	if ratio := contrastRatio(light.Brand, light.BrandText); ratio < 3.0 {
		t.Fatalf("primary button contrast = %.2f, want >= 3.0", ratio)
	}

	// Semantic status dot colors: ready/active must be neutral (never orange/brand).
	if StatusColor(light, StatusActive) != light.TextMuted {
		t.Fatal("StatusActive must use neutral color")
	}
	if StatusColor(light, StatusReady) == light.Brand || StatusColor(light, StatusReady) == Clay {
		t.Fatal("StatusReady must not use orange/clay accent")
	}
	if StatusColor(light, StatusPending) != light.Warning {
		t.Fatal("StatusPending must use warning color")
	}
	if StatusColor(light, StatusRunning) != light.Brand {
		t.Fatal("StatusRunning must use brand accent color")
	}
	if StatusColor(light, StatusSuccess) != light.Success {
		t.Fatal("StatusSuccess must use success color")
	}
	if StatusColor(light, StatusError) != light.Danger {
		t.Fatal("StatusError must use danger color")
	}

	// Custom accent pressed state must use pal.BrandPressed, never revert to ClayHoverLight.
	ocean := ui.Hex("#2563eb")
	oceanLight := LightPaletteWithAccent(ocean)
	if oceanLight.BrandPressed == ClayHoverLight || oceanLight.BrandPressed == oceanLight.Brand {
		t.Fatalf("oceanLight.BrandPressed = %+v, must derive from ocean accent rather than ClayHoverLight", oceanLight.BrandPressed)
	}
	bg, border, fg := buttonStateColors(oceanLight, ButtonPrimary, false, true)
	if bg != oceanLight.BrandPressed || border != oceanLight.BrandPressed || fg != oceanLight.BrandText {
		t.Fatalf("ButtonPrimary pressed = (%+v, %+v, %+v), want (%+v, %+v, %+v)", bg, border, fg, oceanLight.BrandPressed, oceanLight.BrandPressed, oceanLight.BrandText)
	}
	if th := ThemeWithAccent(false, ocean); th.AccentPressed != oceanLight.BrandPressed {
		t.Fatalf("ThemeWithAccent.AccentPressed = %+v, want %+v", th.AccentPressed, oceanLight.BrandPressed)
	}
}

func TestReduceMotionDisablesFollow(t *testing.T) {
	var gotMotion Motion
	view := func(c *ui.Context) {
		_, motion, _ := Resolve(c, ThemeLight)
		gotMotion = motion
		ApplyMotion(c, motion)
		ui.Box(c).Size(10, 10)
	}

	tt := ui.NewTester(view, 200, 120)
	if gotMotion.ReduceMotion {
		t.Fatal("expected ReduceMotion=false initially")
	}
	if !gotMotion.FollowAllowed() {
		t.Fatal("expected follow animation allowed when ReduceMotion=false")
	}
	if gotMotion.Snap.Spring.Duration <= 0 || gotMotion.Base.Spring.Duration <= 0 ||
		gotMotion.Sheet.Spring.Duration <= 0 || gotMotion.Follow.Spring.Duration <= 0 {
		t.Fatalf("expected all 4 springs to have positive duration when ReduceMotion=false: %+v", gotMotion)
	}
	if gotMotion.FollowTransition("tab").Match == nil {
		t.Fatal("expected FollowTransition to set Match when ReduceMotion=false")
	}

	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	if !gotMotion.ReduceMotion {
		t.Fatal("expected ReduceMotion=true after SetPreferences")
	}
	if gotMotion.FollowEnabled || gotMotion.FollowAllowed() {
		t.Fatal("expected follow animation disabled under ReduceMotion")
	}
	if gotMotion.Snap.Spring.Duration != 0 || gotMotion.Base.Spring.Duration != 0 ||
		gotMotion.Sheet.Spring.Duration != 0 || gotMotion.Follow.Spring.Duration != 0 {
		t.Fatalf("expected all 4 springs to have Duration=0 under ReduceMotion: %+v", gotMotion)
	}
	if tr := gotMotion.FollowTransition("tab"); tr.Match != nil || tr.Animation != nil {
		t.Fatalf("expected empty FollowTransition under ReduceMotion, got %+v", tr)
	}
}

func contrastRatio(a, b ui.Color) float64 {
	l1 := relLuminance(a)
	l2 := relLuminance(b)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func relLuminance(c ui.Color) float64 {
	lin := func(v uint8) float64 {
		s := float64(v) / 255.0
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

func TestThemeAccentPresetsAndMicroInjection(t *testing.T) {
	if len(AccentPresets) < 5 {
		t.Fatalf("expected built-in presets, got %d", len(AccentPresets))
	}
	for _, hex := range []string{"#2563eb", "#059669", "#7c3aed", "#facc15"} {
		col, norm, ok := ParseAccentHex(hex)
		if !ok || norm != hex {
			t.Fatalf("ParseAccentHex(%q) = (%+v, %q, %v)", hex, col, norm, ok)
		}
		lp := LightPaletteWithAccent(col)
		dp := DarkPaletteWithAccent(col)
		if ratio := contrastRatio(lp.Brand, lp.BrandText); ratio < 3.0 {
			t.Fatalf("%s light BrandText contrast=%.2f < 3.0", hex, ratio)
		}
		if ratio := contrastRatio(dp.Brand, dp.BrandText); ratio < 3.0 {
			t.Fatalf("%s dark BrandText contrast=%.2f < 3.0", hex, ratio)
		}
		if lp.Surface0 == ui.Hex("#f3f3f3") || lp.UserBubble == ui.Hex("#eeeeec") || lp.AssistantBubble == ui.Hex("#f4f3ef") {
			t.Fatalf("%s light surface did not micro-inject accent: Surface0=%+v UserBubble=%+v AssistantBubble=%+v", hex, lp.Surface0, lp.UserBubble, lp.AssistantBubble)
		}
		if dp.Surface0 == ui.Hex("#0b0b0c") || dp.UserBubble == ui.Hex("#232325") || dp.AssistantBubble == ui.Hex("#1d1d20") {
			t.Fatalf("%s dark surface did not micro-inject accent: Surface0=%+v UserBubble=%+v AssistantBubble=%+v", hex, dp.Surface0, dp.UserBubble, dp.AssistantBubble)
		}
	}
	if ChatWidthCompact.AssistantBubbleMaxWidth() != 760 || ChatWidthMedium.AssistantBubbleMaxWidth() != 880 || ChatWidthWide.AssistantBubbleMaxWidth() != 1040 {
		t.Fatalf("unexpected AssistantBubbleMaxWidth ladder: %v/%v/%v",
			ChatWidthCompact.AssistantBubbleMaxWidth(), ChatWidthMedium.AssistantBubbleMaxWidth(), ChatWidthWide.AssistantBubbleMaxWidth())
	}
}
