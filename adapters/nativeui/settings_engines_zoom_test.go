package nativeui

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/provider"
)

func TestGlobalUIZoomFiveStepsAndShortcuts(t *testing.T) {
	wantPresets := []float32{0.80, 0.90, 1.00, 1.10, 1.20}
	if len(uiZoomPresets) != len(wantPresets) {
		t.Fatalf("uiZoomPresets len = %d, want %d (%v)", len(uiZoomPresets), len(wantPresets), uiZoomPresets)
	}
	for i, want := range wantPresets {
		if math.Abs(float64(uiZoomPresets[i]-want)) > 0.001 {
			t.Fatalf("uiZoomPresets[%d] = %v, want %v", i, uiZoomPresets[i], want)
		}
	}

	if got := clampUIZoom(0.50); math.Abs(float64(got-0.80)) > 0.001 {
		t.Fatalf("clampUIZoom(0.50) = %v, want 0.80", got)
	}
	if got := clampUIZoom(1.50); math.Abs(float64(got-1.20)) > 0.001 {
		t.Fatalf("clampUIZoom(1.50) = %v, want 1.20", got)
	}
	if z, ok := parseUIZoom("200%"); !ok || math.Abs(float64(z-1.20)) > 0.001 {
		t.Fatalf("parseUIZoom(\"200%%\") = (%v, %v), want (1.20, true)", z, ok)
	}

	app, _ := newTestApp(t)
	app.resetUIZoom()
	if math.Abs(float64(app.uiZoom()-1.00)) > 0.001 {
		t.Fatalf("resetUIZoom = %v, want 1.00", app.uiZoom())
	}
	app.stepUIZoom(+1)
	if math.Abs(float64(app.uiZoom()-1.10)) > 0.001 {
		t.Fatalf("stepUIZoom(+1) from 1.00 = %v, want 1.10", app.uiZoom())
	}
	app.stepUIZoom(+1)
	if math.Abs(float64(app.uiZoom()-1.20)) > 0.001 {
		t.Fatalf("stepUIZoom(+1) from 1.10 = %v, want 1.20", app.uiZoom())
	}
	app.stepUIZoom(+1)
	if math.Abs(float64(app.uiZoom()-1.20)) > 0.001 {
		t.Fatalf("stepUIZoom(+1) clamped = %v, want 1.20", app.uiZoom())
	}
	app.stepUIZoom(-1)
	app.stepUIZoom(-1)
	app.stepUIZoom(-1)
	app.stepUIZoom(-1)
	if math.Abs(float64(app.uiZoom()-0.80)) > 0.001 {
		t.Fatalf("stepUIZoom(-1) to min = %v, want 0.80", app.uiZoom())
	}

	foundZoomIn := false
	for _, sp := range GlobalShortcutCatalog() {
		if sp.ID == "global.zoom-in" {
			foundZoomIn = true
			if sp.Title == "" || sp.Keys == "" {
				t.Fatalf("incomplete global.zoom-in shortcut spec: %+v", sp)
			}
		}
	}
	if !foundZoomIn {
		t.Fatal("missing global.zoom-in in GlobalShortcutCatalog")
	}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsGeneralAppearance(c, pal)
		})
	}, 1000, 900)
	view.Frame()
	for _, label := range []string{"80%", "90%", "100%", "110%", "120%"} {
		has(t, view, label)
	}
	for _, removed := range []string{"125%", "150%", "175%", "200%"} {
		if view.HasText(removed) {
			t.Fatalf("unexpected removed zoom preset %q in settings UI", removed)
		}
	}
}

func TestBrandCatalogAndSearchableIconPickerAndBuiltinOverrideModal(t *testing.T) {
	catalog := cds.AllSelectableIcons()
	if len(catalog) < 1000 {
		t.Fatalf("expected full ai-logo + cds icon catalog, got %d items", len(catalog))
	}
	hasCDS, hasNvidia := false, false
	for _, item := range catalog {
		if item.ID == "cds:terminal" {
			hasCDS = true
		}
		if item.ID == "nvidia" {
			hasNvidia = true
		}
	}
	if !hasCDS || !hasNvidia {
		t.Fatalf("expected both cds:terminal (%v) and nvidia (%v) in AllSelectableIcons", hasCDS, hasNvidia)
	}
	if !cds.HasBrandIcon("cds:terminal") || !cds.HasBrandIcon("nvidia") {
		t.Fatal("expected HasBrandIcon true for cds:terminal and nvidia")
	}

	app, _ := newTestApp(t)
	acpSvc := acphost.NewService(acphost.Deps{DataDir: t.TempDir()})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.engines = []acphost.EngineInfo{
		{
			ID:          "codex",
			Label:       "Codex",
			Kind:        "acp",
			Enabled:     true,
			Available:   true,
			Path:        `C:\tools\codex-acp.cmd`,
			DefaultPath: `C:\tools\codex-acp.cmd`,
			Command:     `C:\Windows\System32\cmd.exe`,
			Args:        []string{"/d", "/c", `C:\tools\codex-acp.cmd`},
			LaunchArgs:  []string{},
			DefaultArgs: []string{},
		},
	}

	listView := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsEngines(c, pal)
		})
	}, 1000, 820)
	listView.Frame()

	// Built-in engine supports "编辑配置" and pre-fills unwrapped DefaultPath (not cmd.exe).
	click(t, listView, "操作 Codex")
	click(t, listView, "编辑配置")
	if !app.settings.acpCustomEditing || !app.settings.acpEngineIsBuiltin {
		t.Fatalf("expected built-in edit modal open, got editing=%v builtin=%v", app.settings.acpCustomEditing, app.settings.acpEngineIsBuiltin)
	}
	if app.settings.acpCustomCommand != `C:\tools\codex-acp.cmd` {
		t.Fatalf("expected unwrapped DefaultPath pre-filled, got %q", app.settings.acpCustomCommand)
	}

	modalView := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.renderEngineModal(c, pal)
	}, 1000, 860)
	modalView.Frame()
	has(t, modalView, "编辑内置引擎启动配置")
	has(t, modalView, "内置引擎")

	// Command and Args inputs are on separate full-width rows (stacked vertically).
	builtinCmdRect := findRect(t, modalView, "内置引擎启动命令")
	builtinArgsRect := findRect(t, modalView, "内置引擎命令参数")
	if builtinArgsRect.Y <= builtinCmdRect.Y || math.Abs(float64(builtinArgsRect.X-builtinCmdRect.X)) > 2 || math.Abs(float64(builtinArgsRect.W-builtinCmdRect.W)) > 2 {
		t.Fatalf("expected built-in command & args on separate full-width rows, cmd=%+v args=%+v", builtinCmdRect, builtinArgsRect)
	}
	builtinTUICmdRect := findRect(t, modalView, "内置引擎终端启动命令")
	builtinTUIArgsRect := findRect(t, modalView, "内置引擎终端启动参数")
	if builtinTUIArgsRect.Y <= builtinTUICmdRect.Y ||
		math.Abs(float64(builtinTUICmdRect.X-builtinCmdRect.X)) > 2 ||
		math.Abs(float64(builtinTUICmdRect.W-builtinCmdRect.W)) > 2 ||
		math.Abs(float64(builtinTUIArgsRect.X-builtinCmdRect.X)) > 2 ||
		math.Abs(float64(builtinTUIArgsRect.W-builtinCmdRect.W)) > 2 {
		t.Fatalf("expected built-in TUI command & args vertically stacked matching ACP width, acp=%+v tuiCmd=%+v tuiArgs=%+v", builtinCmdRect, builtinTUICmdRect, builtinTUIArgsRect)
	}

	app.settings.acpCustomArgs = "--dangerously-skip-permissions"
	modalView.Frame()
	click(t, modalView, "保存配置")

	ov, ok, err := acpSvc.GetBuiltinOverride("codex")
	if err != nil || !ok {
		t.Fatalf("expected saved built-in override, ok=%v err=%v", ok, err)
	}
	if ov.Command != "" {t.Fatal("saving arguments pinned the detected machine path")}
	if ov.Args == nil || len(*ov.Args) != 1 || (*ov.Args)[0] != "--dangerously-skip-permissions" {
		t.Fatalf("unexpected override args: %+v", ov)
	}

	// Re-open built-in edit modal and reset to default.
	app.startEditBuiltinACPEngine(acphost.EngineInfo{
		ID:          "codex",
		Label:       "Codex",
		Kind:        "acp",
		Enabled:     true,
		Available:   true,
		HasOverride: true,
		DefaultPath: `C:\tools\codex-acp.cmd`,
	})
	modalView.Frame()
	has(t, modalView, "恢复默认")
	click(t, modalView, "恢复默认")
	if _, ok, err := acpSvc.GetBuiltinOverride("codex"); err != nil || ok {
		t.Fatalf("expected override cleared after reset, ok=%v err=%v", ok, err)
	}

	// Custom engine modal: separate full-width command/args rows, searchable icon picker, update config.
	app.startNewCustomACPEngine()
	modalView.Frame()
	customCmdRect := findRect(t, modalView, "自定义引擎命令")
	customArgsRect := findRect(t, modalView, "自定义引擎参数")
	if customArgsRect.Y <= customCmdRect.Y || math.Abs(float64(customArgsRect.X-customCmdRect.X)) > 2 || math.Abs(float64(customArgsRect.W-customCmdRect.W)) > 2 {
		t.Fatalf("expected custom command & args on separate full-width rows, cmd=%+v args=%+v", customCmdRect, customArgsRect)
	}
	customTUICmdRect := findRect(t, modalView, "自定义引擎终端启动命令")
	customTUIArgsRect := findRect(t, modalView, "自定义引擎终端启动参数")
	if customTUIArgsRect.Y <= customTUICmdRect.Y ||
		math.Abs(float64(customTUICmdRect.X-customCmdRect.X)) > 2 ||
		math.Abs(float64(customTUICmdRect.W-customCmdRect.W)) > 2 ||
		math.Abs(float64(customTUIArgsRect.X-customCmdRect.X)) > 2 ||
		math.Abs(float64(customTUIArgsRect.W-customCmdRect.W)) > 2 {
		t.Fatalf("expected custom TUI command & args vertically stacked matching ACP width, acp=%+v tuiCmd=%+v tuiArgs=%+v", customCmdRect, customTUICmdRect, customTUIArgsRect)
	}
	click(t, modalView, "选择图标")
	has(t, modalView, "搜索图标")
	app.settings.acpIconQuery = "terminal"
	modalView.Frame()
	click(t, modalView, "terminal")
	if app.settings.acpCustomIcon != "cds:terminal" {
		t.Fatalf("expected cds:terminal selected, got %q", app.settings.acpCustomIcon)
	}

	app.settings.acpCustomID = "my-npm-agent"
	app.settings.acpCustomLabel = "My NPM Agent"
	app.settings.acpCustomCommand = "my-npm-agent"
	app.settings.acpCustomUpdateOpen = true
	app.settings.acpCustomUpdateSrc = "npm"
	app.settings.acpCustomPkgName = "@org/my-npm-agent"
	modalView.Frame()
	click(t, modalView, "保存引擎")

	specs := acpSvc.ListCustomEngines()
	if len(specs) != 1 || specs[0].Icon != "cds:terminal" || specs[0].UpdateSource != "npm" || specs[0].PackageName != "@org/my-npm-agent" {
		t.Fatalf("unexpected custom engine spec: %+v", specs)
	}
}

func TestRefreshEngineStatusToastWhenUpToDate(t *testing.T) {
	app, _ := newTestApp(t)
	acpSvc := acphost.NewService(acphost.Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]acphost.DetectedAgent) []acphost.DetectedAgent {
			return nil
		},
	})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.category = settingsCatEngines

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.settingsDrain()
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsEngines(c, pal)
		})
	}, 1000, 820)
	view.Frame()
	_ = app.takePendingToasts()

	click(t, view, "检查更新")
	deadline := time.Now().Add(15 * time.Second)
	var toasts []string
	for time.Now().Before(deadline) {
		view.Frame()
		toasts = append(toasts, app.takePendingToasts()...)
		if len(toasts) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(toasts) == 0 {
		t.Fatalf("expected toast notification after manual engine refresh (busy=%v)", app.settings.busy["acp-refresh"])
	}
	joined := strings.Join(toasts, " | ")
	if !strings.Contains(joined, "已刷新：所有引擎均已是最新版本") {
		t.Fatalf("expected all-up-to-date refresh toast, got %q", joined)
	}

	if got := formatACPRefreshToast([]acphost.EngineUpdateStatus{
		{ID: "codex", Status: "update-available"},
		{ID: "claude-code", Status: "up-to-date"},
	}, nil, nil); got != "已刷新：发现 1 个引擎可更新" {
		t.Fatalf("formatACPRefreshToast(update-available) = %q", got)
	}
	if got := formatACPRefreshToast([]acphost.EngineUpdateStatus{
		{ID: "codex", Status: "up-to-date"},
		{ID: "qodercn", Status: "unavailable"},
	}, nil, nil); got != "已刷新：当前可检查的引擎均为最新版本" {
		t.Fatalf("formatACPRefreshToast(unavailable) = %q", got)
	}
}

func TestLoneProviderCardWidthMatchesPairedCards(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Providers = testProviderService()
	for _, id := range []string{"prov-a", "prov-b", "prov-c"} {
		if _, err := app.deps.Providers.Upsert(provider.ProviderConfig{
			ID:      id,
			Name:    "Provider " + id,
			BaseURL: "https://api.example.com/v1",
			Enabled: true,
			Models:  []provider.ProviderModel{{ID: "model-1"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	app.settingsInit()
	app.settingsProviders()

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsModels(c, pal)
		})
	}, 1000, 900)
	view.Frame()

	rA := findRect(t, view, "编辑 Provider prov-a")
	rB := findRect(t, view, "编辑 Provider prov-b")
	rC := findRect(t, view, "编辑 Provider prov-c")

	// In a 2-column grid, prov-c sits in column 1 directly below prov-a with identical X!
	if math.Abs(float64(rC.X-rA.X)) > 2 {
		t.Fatalf("expected lone card prov-c X (%v) to match paired card prov-a X (%v) instead of stretching (prov-b X=%v)", rC.X, rA.X, rB.X)
	}
	if rC.Y <= rA.Y {
		t.Fatalf("expected lone card prov-c (%+v) on row below prov-a (%+v)", rC, rA)
	}
}

func TestEngineVisibilitySyncsToCodeWorkspaceImmediately(t *testing.T) {
	app, _ := newTestApp(t)
	acpSvc := acphost.NewService(acphost.Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]acphost.DetectedAgent) []acphost.DetectedAgent {
			return []acphost.DetectedAgent{
				{ID: "codex", Label: "Codex", Kind: "acp", Available: true, Path: "codex-acp"},
				{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true, Path: "claude-agent-acp"},
			}
		},
	})
	t.Cleanup(func() { _ = acpSvc.Close() })
	if err := acpSvc.SaveCustomEngine(acphost.CustomEngineSpec{
		ID:      "my-custom",
		Label:   "My Custom",
		Command: "my-custom-acp",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.acpCustom = acpSvc.ListCustomEngines()
	app.settings.engines = acpSvc.Detect()
	app.refreshCodeEngines(false)
	app.code.selectedEngine = "codex"

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsEngines(c, pal)
		})
	}, 1000, 900)
	view.Frame()

	if view.HasText("显示 Codex") {
		t.Fatal("obsolete visibility switch")
	}

}

func TestEngineUninstallConfirmationDistinguishesAdapterVsCLI(t *testing.T) {
	app, _ := newTestApp(t)
	app.settingsInit()
	app.settings.acpManaged = map[string]bool{
		"uninstall:codex": true,
		"plan:codex:npm uninstall -g @agentclientprotocol/codex-acp": true,
		"scope:codex:adapter": true,
		"uninstall:codebuddy": true,
		"plan:codebuddy:npm uninstall -g @tencent-ai/codebuddy-code": true,
		"scope:codebuddy:engine": true,
	}
	if got := engineUninstallScope(app.settings.acpManaged, "codex"); got != "adapter" {
		t.Fatalf("codex uninstall scope = %q, want adapter", got)
	}
	if got := engineUninstallScope(app.settings.acpManaged, "codebuddy"); got != "engine" {
		t.Fatalf("codebuddy uninstall scope = %q, want engine", got)
	}

	app.settings.confirm = "uninstall-acp"
	app.settings.confirmID = "codebuddy"
	app.settings.confirmLabel = "WorkBuddy"
	app.settings.confirmPlan = "npm uninstall -g @tencent-ai/codebuddy-code"
	app.settings.confirmScope = "engine"

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.settingsConfirmModal(c, pal)
	}, 900, 700)
	has(t, view, "卸载引擎 CLI")
	has(t, view, "npm uninstall -g @tencent-ai/codebuddy-code")

	app.settings.confirmID = "codex"
	app.settings.confirmLabel = "Codex"
	app.settings.confirmPlan = "npm uninstall -g @agentclientprotocol/codex-acp"
	app.settings.confirmScope = "adapter"
	view.Frame()
	has(t, view, "卸载 ACP 适配器")
	has(t, view, "不会删除本机原生 CLI 主程序")
}
