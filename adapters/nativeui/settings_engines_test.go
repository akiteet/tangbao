package nativeui

import (
	"reflect"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
)

func TestEngineModalGroupedCardsAndCommandArgsSeparation(t *testing.T) {
	app, _ := newTestApp(t)
	acpSvc := acphost.NewService(acphost.Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]acphost.DetectedAgent) []acphost.DetectedAgent {
			return []acphost.DetectedAgent{
				{
					ID:          "codex",
					Label:       "Codex",
					Kind:        "acp",
					Available:   true,
					Path:        `C:\tools\codex-acp.cmd`,
					Command:     `C:\tools\codex-acp.cmd`,
					SupportsACP: true,
					ACPCommand:  `C:\tools\codex-acp.cmd`,
					SupportsTUI: true,
					TUIPath:     `C:\tools\codex.exe`,
					TUICommand:  `C:\tools\codex.exe`,
				},
				{
					ID:          "antigravity",
					Label:       "Antigravity",
					Kind:        "acp",
					Available:   true,
					Path:        `C:\tools\agy.exe`,
					Command:     `C:\tools\agy.exe`,
					Args:        []string{"acp"},
					LaunchArgs:  []string{"acp"},
					SupportsACP: true,
					ACPCommand:  `C:\tools\agy.exe`,
					ACPArgs:     []string{"acp"},
					SupportsTUI: true,
					TUIPath:     `C:\tools\agy.exe`,
					TUICommand:  `C:\tools\agy.exe`,
				},
			}
		},
	})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.engines = acpSvc.ListAll()

	var codexEng, agyEng acphost.EngineInfo
	for _, e := range app.settings.engines {
		switch e.ID {
		case "codex":
			codexEng = e
		case "antigravity":
			agyEng = e
		}
	}

	// 1. Codex (codex-acp vs codex) shows "独立 ACP 适配器" badge and empty args.
	app.startEditBuiltinACPEngine(codexEng)
	modal := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.renderEngineModal(c, pal)
	}, 1000, 860)
	modal.Frame()
	has(t, modal, "ACP 对话模式")
	has(t, modal, "终端模式")
	has(t, modal, "独立 ACP 适配器")
	has(t, modal, "ACP 启动命令")
	has(t, modal, "ACP 启动参数")
	has(t, modal, "终端启动命令")
	has(t, modal, "终端启动参数")
	if app.settings.acpCustomCommand != `C:\tools\codex-acp.cmd` || app.settings.acpCustomArgs != "" {
		t.Fatalf("unexpected codex modal command/args: cmd=%q args=%q", app.settings.acpCustomCommand, app.settings.acpCustomArgs)
	}

	// 2. Antigravity (agy + acp vs agy) shows "内置 ACP 模式" badge and "acp" args.
	app.startEditBuiltinACPEngine(agyEng)
	modal.Frame()
	has(t, modal, "内置 ACP 模式")
	if app.settings.acpCustomCommand != `C:\tools\agy.exe` || app.settings.acpCustomArgs != "acp" {
		t.Fatalf("unexpected agy modal command/args: cmd=%q args=%q", app.settings.acpCustomCommand, app.settings.acpCustomArgs)
	}

	// 3. Even if user enters "agy acp --debug" in command box, buildBuiltinEngineOverride splits them cleanly.
	app.settings.acpCustomCommand = `agy acp`
	app.settings.acpCustomArgs = `--debug`
	ov, err := app.buildBuiltinEngineOverride()
	if err != nil {
		t.Fatalf("buildBuiltinEngineOverride: %v", err)
	}
	if ov.Command != "agy" || ov.Args == nil || !reflect.DeepEqual(*ov.Args, []string{"acp", "--debug"}) {
		t.Fatalf("buildBuiltinEngineOverride did not separate command vs args: %+v", ov)
	}

	// 4. Legacy inline-flag DefaultPath passed into startEditBuiltinACPEngine is normalized on load.
	app.startEditBuiltinACPEngine(acphost.EngineInfo{
		ID:          "codebuddy",
		Label:       "WorkBuddy",
		Enabled:     true,
		DefaultPath: "codebuddy --acp",
	})
	if app.settings.acpCustomCommand != "codebuddy" || app.settings.acpCustomArgs != "--acp" {
		t.Fatalf("startEditBuiltinACPEngine failed to normalize legacy inline flag: cmd=%q args=%q", app.settings.acpCustomCommand, app.settings.acpCustomArgs)
	}
}

func TestEnginePathDisplayConsistency(t *testing.T) {
	// ACP available -> pure path + args (never cmd.exe wrapper)
	acpDisplay := enginePathDisplay(acphost.EngineInfo{
		ID:          "qoder",
		Kind:        "acp",
		Available:   true,
		SupportsACP: true,
		Path:        `C:\npm\qodercli.cmd`,
		Command:     `C:\Windows\System32\cmd.exe`,
		Args:        []string{"/d", "/c", `C:\npm\qodercli.cmd`, "--acp"},
		LaunchArgs:  []string{"--acp"},
	}, nil, "")
	if acpDisplay != `C:\npm\qodercli.cmd --acp` {
		t.Fatalf("acpDisplay = %q, want C:\\npm\\qodercli.cmd --acp", acpDisplay)
	}

	// TUI-only (e.g. claude / codex / pi installed without ACP adapter) -> "仅终端：<path>"
	tuiDisplay := enginePathDisplay(acphost.EngineInfo{
		ID:                "pi",
		Kind:              "interactive",
		Available:         true,
		SupportsACP:       false,
		SupportsTUI:       true,
		DefaultPath:       "pi-acp",
		DefaultTUICommand: `C:\tools\pi.cmd`,
		TUICommand:        `C:\tools\pi.cmd`,
	}, nil, "")
	if tuiDisplay != `仅终端：C:\tools\pi.cmd` {
		t.Fatalf("tuiDisplay = %q, want 仅终端：C:\\tools\\pi.cmd", tuiDisplay)
	}

	// Custom engine with unresolved command -> command + args
	customDisplay := enginePathDisplay(acphost.EngineInfo{
		ID:     "my-custom",
		Custom: true,
	}, &acphost.CustomEngineSpec{
		Command: "npx",
		Args:    []string{"-y", "@org/acp"},
	}, "")
	if !strings.Contains(customDisplay, "npx -y @org/acp") {
		t.Fatalf("customDisplay = %q, want npx -y @org/acp", customDisplay)
	}
}

func TestSettingsEnginesAlignedCapabilityColumnAndPureChineseCopy(t *testing.T) {
	app, _ := newTestApp(t)
	acpSvc := acphost.NewService(acphost.Deps{DataDir: t.TempDir()})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.engine = "claude-code"
	app.settings.engines = []acphost.EngineInfo{
		{
			ID:           "pi",
			Label:        "Pi",
			Kind:         "interactive",
			Enabled:      true,
			Available:    true,
			CLIInstalled: true,
			CLIVersion:   "0.4.0",
			ACPMode:      acphost.ACPModeAdapter,
			CanInstall:   true,
			SupportsTUI:  true,
		},
		{
			ID:           "claude-code",
			Label:        "Claude Code",
			Kind:         "acp",
			Enabled:      true,
			Available:    true,
			CLIInstalled: true,
			CLIVersion:   "2.1.7",
			ACPMode:      acphost.ACPModeAdapter,
			ACPInstalled: true,
			ACPVersion:   "0.118.1",
			SupportsACP:  true,
			SupportsTUI:  true,
		},
		{
			ID:           "antigravity",
			Label:        "Antigravity",
			Kind:         "acp",
			Enabled:      true,
			Available:    true,
			CLIInstalled: true,
			CLIVersion:   "1.2.0",
			ACPMode:      acphost.ACPModeBuiltin,
			ACPInstalled: true,
			ACPVersion:   "1.2.0",
			SupportsACP:  true,
			SupportsTUI:  true,
		},
		{
			ID:           "copilot",
			Label:        "GitHub Copilot",
			Kind:         "acp",
			Enabled:      true,
			Available:    true,
			CLIInstalled: true,
			CLIVersion:   "",
			ACPMode:      acphost.ACPModeBuiltin,
			ACPInstalled: true,
			SupportsACP:  true,
			SupportsTUI:  true,
		},
	}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsEngines(c, pal)
		})
	}, 1000, 900)
	view.Frame()

	// Dedicated capability & version column headers and uniform 2-line Agent/ACP version labels must render cleanly.
	capHeader := findRect(t, view, "能力")
	verHeader := findRect(t, view, "版本")
	has(t, view, "对话")
	has(t, view, "终端")
	has(t, view, "Agent v2.1.7")
	has(t, view, "ACP v0.118.1")
	has(t, view, "Agent v1.2.0")
	has(t, view, "Agent 版本未知")
	has(t, view, "内置 ACP")
	has(t, view, "Agent v0.4.0")
	has(t, view, "ACP 未安装")
	has(t, view, "安装 ACP")
	for _, forbidden := range []string{"Chat", "CLI", "仅终端 CLI", "仅 CLI", "可用", "Agent v1.2.0 · 内置 ACP", "Agent 版本未知 · 内置 ACP"} {
		if view.HasText(forbidden) {
			t.Fatalf("unexpected label %q in settingsEngines: texts=%v", forbidden, view.Texts())
		}
	}

	// Verify capability columns start at the exact same X across rows with very different label lengths.
	piCap := findRect(t, view, "能力 Pi")
	claudeCap := findRect(t, view, "能力 Claude Code")
	agyCap := findRect(t, view, "能力 Antigravity")
	copilotCap := findRect(t, view, "能力 GitHub Copilot")
	for name, r := range map[string]ui.Rect{"Claude Code": claudeCap, "Antigravity": agyCap, "GitHub Copilot": copilotCap} {
		if d := r.X - piCap.X; d < -1.5 || d > 1.5 {
			t.Fatalf("capability column misaligned: Pi X=%.2f vs %s X=%.2f (header X=%.2f)", piCap.X, name, r.X, capHeader.X)
		}
		if d := r.W - piCap.W; d < -1.5 || d > 1.5 {
			t.Fatalf("capability column width mismatch: Pi W=%.2f vs %s W=%.2f", piCap.W, name, r.W)
		}
	}
	if d := piCap.X - capHeader.X; d < -2 || d > 2 {
		t.Fatalf("capability column misaligned with 能力 header: header X=%.2f vs column X=%.2f", capHeader.X, piCap.X)
	}
	// First rendered "终端" badge (on Pi) and first rendered "对话" badge (on Claude Code) must share the exact same left X.
	firstTerm := findRect(t, view, "终端")
	firstChat := findRect(t, view, "对话")
	if d := firstTerm.X - firstChat.X; d < -1.5 || d > 1.5 {
		t.Fatalf("leading capability badge misaligned: Pi 终端 X=%.2f vs Claude Code 对话 X=%.2f", firstTerm.X, firstChat.X)
	}

	// Verify version column right-edge aligns with the 版本 header and all installed rows share uniform height.
	claudeVer := findRect(t, view, "版本 Claude Code")
	agyVer := findRect(t, view, "版本 Antigravity")
	copilotVer := findRect(t, view, "版本 GitHub Copilot")
	piVer := findRect(t, view, "版本 Pi")
	verHeaderRight := verHeader.X + verHeader.W
	for name, r := range map[string]ui.Rect{
		"Claude Code":    claudeVer,
		"Antigravity":    agyVer,
		"GitHub Copilot": copilotVer,
		"Pi":             piVer,
	} {
		if d := (r.X + r.W) - verHeaderRight; d < -2 || d > 2 {
			t.Fatalf("version column right-edge misaligned for %s: colRight=%.2f vs headerRight=%.2f", name, r.X+r.W, verHeaderRight)
		}
		if d := r.W - claudeVer.W; d < -1.5 || d > 1.5 {
			t.Fatalf("version column width mismatch for %s: W=%.2f vs Claude Code W=%.2f", name, r.W, claudeVer.W)
		}
	}
	claudeRow := findRect(t, view, "引擎行 Claude Code")
	for _, name := range []string{"Antigravity", "GitHub Copilot", "Pi"} {
		rowRect := findRect(t, view, "引擎行 "+name)
		if d := rowRect.H - claudeRow.H; d < -1.5 || d > 1.5 {
			t.Fatalf("installed engine row height mismatch: Claude Code H=%.2f vs %s H=%.2f", claudeRow.H, name, rowRect.H)
		}
	}
}

func TestEngineModalTUIArgsDoesNotLeakInternalScriptAndSyncsCodeEngines(t *testing.T) {
	app, _ := newTestApp(t)
	acpSvc := acphost.NewService(acphost.Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]acphost.DetectedAgent) []acphost.DetectedAgent {
			return []acphost.DetectedAgent{{
				ID:            "codex",
				Label:         "Codex",
				Kind:          "acp",
				Available:     true,
				Path:          `C:\tools\codex-acp.cmd`,
				Command:       `C:\tools\codex-acp.cmd`,
				SupportsACP:   true,
				ACPCommand:    `C:\tools\codex-acp.cmd`,
				SupportsTUI:   true,
				CLIInstalled:  true,
				CLIPath:       `C:\tools\codex.cmd`,
				TUIPath:       `C:\tools\codex.cmd`,
				TUICommand:    `C:\nodejs\node.exe`,
				TUIArgs:       []string{`C:\tools\node_modules\@openai\codex\bin\codex.js`},
				TUILaunchArgs: nil,
			}}
		},
	})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.engines = acpSvc.ListAll()
	app.code.engines = append([]acphost.EngineInfo(nil), app.settings.engines...)

	// 1. Even if HasOverride=true and TUIArgs includes internal script path, startEditBuiltinACPEngine
	//    must read clean TUILaunchArgs and never leak codex.js into the modal input.
	app.startEditBuiltinACPEngine(acphost.EngineInfo{
		ID:                "codex",
		Label:             "Codex",
		Enabled:           true,
		HasOverride:       true,
		DefaultTUICommand: `C:\tools\codex.cmd`,
		CLIPath:           `C:\tools\codex.cmd`,
		TUICommand:        `C:\nodejs\node.exe`,
		TUIArgs:           []string{`C:\tools\node_modules\@openai\codex\bin\codex.js`, "--profile", "work"},
		TUILaunchArgs:     []string{"--profile", "work"},
	})
	if strings.Contains(app.settings.acpCustomTUIArgs, "codex.js") || app.settings.acpCustomTUIArgs != "--profile work" {
		t.Fatalf("acpCustomTUIArgs leaked internal script or lost user args: %q", app.settings.acpCustomTUIArgs)
	}

	// 2. Saving a builtin override in Settings must immediately propagate updated TUI args into app.code.engines.
	app.startEditBuiltinACPEngine(app.settings.engines[0])
	app.settings.acpCustomTUIArgs = "--sandbox workspace-write"
	app.saveEngineModal(nil)

	var synced acphost.EngineInfo
	for _, e := range app.code.engines {
		if e.ID == "codex" {
			synced = e
			break
		}
	}
	if !synced.HasOverride || !reflect.DeepEqual(synced.TUILaunchArgs, []string{"--sandbox", "workspace-write"}) {
		t.Fatalf("app.code.engines did not immediately receive saved override: %+v", synced)
	}
}

func TestCDSOpticalVerticalCenteringAndMeterSymmetry(t *testing.T) {
	// Verify Badge uses a consistent integer height across Latin and Chinese labels
	// and that Badge, TopbarStatsBar, and ContextMeter stay optically centered across
	// 100% and 150% DPI scales.
	for _, scale := range []float32{1.0, 1.5} {
		tt := ui.NewTester(func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			ui.Box(c).Fill().Background(ui.Hex("#ffffff")).Children(func() {
				ui.Box(c).Absolute().Left(20).Top(20).Children(func() {
					cds.Badge(c, pal, "对话", cds.ToneNeutral).Label("badge-zh")
				})
				ui.Box(c).Absolute().Left(100).Top(20).Children(func() {
					cds.Badge(c, pal, "ACP", cds.ToneNeutral).Label("badge-en")
				})
				ui.Box(c).Absolute().Left(20).Top(60).Children(func() {
					cds.TopbarStatsBar(c, pal, cds.ContextStats{
						Used: 50000, Window: 100000, HasContextData: true, AutoCompactThreshold: 80,
					}, cds.TopbarStatToggles{ShowContext: true})
				})
				ui.Box(c).Absolute().Left(20).Top(100).Children(func() {
					cds.ContextMeter(c, pal, 50000, 100000).Label("ctx-meter")
				})
			})
		}, 400, 160)
		tt.SetScale(scale)
		tt.SetPreferences(ui.Preferences{ReduceMotion: true})
		tt.Frame()

		bZh := findRect(t, tt, "badge-zh")
		bEn := findRect(t, tt, "badge-en")
		if bZh.H != 22 || bEn.H != 22 {
			t.Fatalf("scale=%.2f: expected uniform 22px Badge height, got zh=%.2f en=%.2f", scale, bZh.H, bEn.H)
		}

		img := tt.Image()
		checkInkCentered := func(name string, r ui.Rect) {
			t.Helper()
			x0, y0 := int(r.X*scale+0.5), int(r.Y*scale+0.5)
			w := int((r.X+r.W)*scale+0.5) - x0
			h := int((r.Y+r.H)*scale+0.5) - y0
			bdr := int(scale + 1.5)
			minY, maxY := 9999, -1
			for dy := bdr; dy < h-bdr; dy++ {
				for dx := bdr + 1; dx < w-bdr-1; dx++ {
					px := img.RGBAAt(x0+dx, y0+dy)
					lum := (int(px.R)*299 + int(px.G)*587 + int(px.B)*114) / 1000
					if lum < 200 {
						if dy < minY {
							minY = dy
						}
						if dy > maxY {
							maxY = dy
						}
					}
				}
			}
			if maxY < minY {
				t.Fatalf("scale=%.2f %s: no glyph ink found inside %+v", scale, name, r)
			}
			inkCenter := float64(minY+maxY) / 2.0
			boxCenter := float64(h-1) / 2.0
			if diff := inkCenter - boxCenter; diff < -1.0 || diff > 1.0 {
				t.Fatalf("scale=%.2f %s: vertical off-center %.1fpx (ink=[%d..%d] center=%.1f vs boxCenter=%.1f)",
					scale, name, diff, minY, maxY, inkCenter, boxCenter)
			}
		}
		checkInkCentered("badge-zh", bZh)
		checkInkCentered("badge-en", bEn)

		// Verify ContextMeter green fill is vertically symmetric inside the 24px row.
		cm := findRect(t, tt, "ctx-meter")
		x0, y0 := int(cm.X*scale+0.5), int(cm.Y*scale+0.5)
		h := int((cm.Y+cm.H)*scale+0.5) - y0
		minG, maxG := 9999, -1
		for dy := 0; dy < h; dy++ {
			px := img.RGBAAt(x0+int(35*scale), y0+dy)
			if px.G > 140 && px.R < 90 {
				if dy < minG {
					minG = dy
				}
				if dy > maxG {
					maxG = dy
				}
			}
		}
		if maxG < minG {
			t.Fatalf("scale=%.2f: missing ContextMeter fill pixels", scale)
		}
		if diff := float64(minG+maxG)/2.0 - float64(h-1)/2.0; diff < -0.6 || diff > 0.6 {
			t.Fatalf("scale=%.2f: ContextMeter fill off-center by %.1fpx (fill=[%d..%d] of 0..%d)", scale, diff, minG, maxG, h-1)
		}
	}
}
