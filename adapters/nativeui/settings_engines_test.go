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
	has(t, modal, "ACP 对话模式（Chat）")
	has(t, modal, "终端 CLI 模式（TUI）")
	has(t, modal, "独立 ACP 适配器")
	has(t, modal, "ACP 启动命令")
	has(t, modal, "ACP 启动参数")
	has(t, modal, "终端 CLI 命令")
	has(t, modal, "终端 CLI 参数")
	if app.settings.acpCustomCommand != `C:\tools\codex-acp.cmd` || app.settings.acpCustomArgs != "" {
		t.Fatalf("unexpected codex modal command/args: cmd=%q args=%q", app.settings.acpCustomCommand, app.settings.acpCustomArgs)
	}

	// 2. Antigravity (agy + acp vs agy) shows "CLI 内置 ACP 模式" badge and "acp" args.
	app.startEditBuiltinACPEngine(agyEng)
	modal.Frame()
	has(t, modal, "CLI 内置 ACP 模式")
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
		Label:       "CodeBuddy",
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
		ID:          "gemini",
		Kind:        "acp",
		Available:   true,
		SupportsACP: true,
		Path:        `C:\npm\gemini.cmd`,
		Command:     `C:\Windows\System32\cmd.exe`,
		Args:        []string{"/d", "/c", `C:\npm\gemini.cmd`, "--acp"},
		LaunchArgs:  []string{"--acp"},
	}, nil, "")
	if acpDisplay != `C:\npm\gemini.cmd --acp` {
		t.Fatalf("acpDisplay = %q, want C:\\npm\\gemini.cmd --acp", acpDisplay)
	}

	// TUI-only (e.g. claude / codex / pi CLI installed without ACP adapter) -> "仅终端 CLI：<path>"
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
	if tuiDisplay != `仅终端 CLI：C:\tools\pi.cmd` {
		t.Fatalf("tuiDisplay = %q, want 仅终端 CLI：C:\\tools\\pi.cmd", tuiDisplay)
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
