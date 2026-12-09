package nativeui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/provider"
)

func TestSettingsEngineEnableDisableToggleAndDefaultFallback(t *testing.T) {
	app, _ := newTestApp(t)
	saved := map[string]any{"native.code.engine": "codex"}
	app.deps.LoadSettings = func() (map[string]any, error) { return saved, nil }
	app.deps.SaveSetting = func(key string, value any) error {
		saved[key] = value
		return nil
	}
	acpSvc := acphost.NewService(acphost.Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]acphost.DetectedAgent) []acphost.DetectedAgent {
			return []acphost.DetectedAgent{
				{ID: "codex", Label: "Codex", Kind: "acp", Available: true, Path: `C:\tools\codex-acp.cmd`},
				{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true, Path: `C:\tools\claude-agent-acp.cmd`},
				{ID: "opencode", Label: "OpenCode", Kind: "acp", Available: false},
			}
		},
	})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.engines = acpSvc.ListAll()
	app.settings.engine = "codex"
	app.code.engines = acpSvc.List()
	app.code.selectedEngine = "codex"

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsEngines(c, pal)
		})
	}, 1000, 1100)
	tt.Frame()

	// Both enabled installed engines appear in default engine picker initially.
	opts := app.defaultEngineOptions()
	if len(opts) != 2 {
		t.Fatalf("expected 2 enabled default engine options, got %+v", opts)
	}

	// Toggle Codex OFF via its row switch.
	click(t, tt, "启用引擎 Codex")
	tt.Frame()

	// Codex stays visible in Settings (ListAll) with "已停用" badge, while hidden from ADE List().
	has(t, tt, "Codex")
	has(t, tt, "已停用")
	for _, eng := range acpSvc.List() {
		if eng.ID == "codex" {
			t.Fatal("disabled engine codex must be excluded from acpSvc.List()")
		}
	}
	// Default engine gracefully fell back to claude-code and persisted.
	if app.settings.engine != "claude-code" {
		t.Fatalf("expected default engine fallback to claude-code, got %q", app.settings.engine)
	}
	if app.code.selectedEngine != "claude-code" {
		t.Fatalf("expected active code selectedEngine fallback to claude-code, got %q", app.code.selectedEngine)
	}
	if got, _ := saved["native.code.engine"].(string); got != "claude-code" {
		t.Fatalf("expected saved native.code.engine=claude-code, got %q", got)
	}
	opts = app.defaultEngineOptions()
	if len(opts) != 1 || opts[0].Value != "claude-code" {
		t.Fatalf("expected only enabled claude-code in defaultEngineOptions, got %+v", opts)
	}

	// Overflow menu disables "设为默认引擎" for the disabled engine (clicking does not change default).
	click(t, tt, "操作 Codex")
	tt.Frame()
	has(t, tt, "设为默认引擎")
	click(t, tt, "设为默认引擎")
	tt.Frame()
	if app.settings.engine != "claude-code" {
		t.Fatalf("disabled engine must not become default engine on click, got %q", app.settings.engine)
	}

	// Re-enable Codex via the row switch.
	click(t, tt, "启用引擎 Codex")
	tt.Frame()
	if len(app.defaultEngineOptions()) != 2 {
		t.Fatalf("expected codex back in defaultEngineOptions after re-enabling, got %+v", app.defaultEngineOptions())
	}

	// Uninstalled engine row also has a working enable/disable switch.
	click(t, tt, "启用引擎 OpenCode")
	tt.Frame()
	foundDisabledOpenCode := false
	for _, eng := range acpSvc.ListAll() {
		if eng.ID == "opencode" && !eng.Enabled {
			foundDisabledOpenCode = true
		}
	}
	if !foundDisabledOpenCode {
		t.Fatal("expected uninstalled opencode to persist Enabled=false after toggling row switch")
	}
}

func TestSettingsBuiltinEngineModalEnableSwitchAndCanonicalDefaults(t *testing.T) {
	app, _ := newTestApp(t)
	acpSvc := acphost.NewService(acphost.Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]acphost.DetectedAgent) []acphost.DetectedAgent {
			return []acphost.DetectedAgent{
				{ID: "antigravity", Label: "Antigravity", Kind: "acp", Available: true, Path: `C:\tools\agy.exe`, LaunchArgs: []string{"acp"}},
			}
		},
	})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.engines = acpSvc.ListAll()
	app.settings.engine = "antigravity"

	var agy acphost.EngineInfo
	for _, eng := range app.settings.engines {
		if eng.ID == "antigravity" {
			agy = eng
			break
		}
	}
	if agy.DefaultPath == "" || agy.DefaultTUICommand == "" {
		t.Fatalf("expected canonical non-blank defaults on antigravity, got %+v", agy)
	}

	app.startEditBuiltinACPEngine(agy)
	if !app.settings.acpCustomEnabled {
		t.Fatal("expected built-in modal switch to default to enabled")
	}
	if app.settings.acpCustomCommand != agy.DefaultPath || app.settings.acpCustomTUICommand != agy.DefaultTUICommand {
		t.Fatalf("expected modal fields pre-filled with canonical defaults, cmd=%q tui=%q", app.settings.acpCustomCommand, app.settings.acpCustomTUICommand)
	}

	modal := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.renderEngineModal(c, pal)
	}, 960, 820)
	modal.Frame()

	// Text-only handshake button (no play SVG) and built-in enable switch are present.
	has(t, modal, "测试握手")
	click(t, modal, "启用内置引擎")
	modal.Frame()
	if app.settings.acpCustomEnabled {
		t.Fatal("expected clicking 启用内置引擎 to turn switch off")
	}
	click(t, modal, "保存配置")
	modal.Frame()

	if app.settings.engine != "" {
		t.Fatalf("expected default engine cleared when sole enabled engine disabled via modal, got %q", app.settings.engine)
	}
	for _, eng := range acpSvc.ListAll() {
		if eng.ID == "antigravity" && eng.Enabled {
			t.Fatal("expected antigravity persisted as disabled")
		}
	}
}

func TestSettingsOAuthMultiAccountNamingAndCodexImageGenBoundary(t *testing.T) {
	app, _ := newTestApp(t)
	app.settingsInit()

	// Seed an existing Codex and Copilot account so adding new ones allocates -2 IDs.
	app.settings.providers = []provider.ProviderInfo{
		{
			ID:           provider.DefaultCodexProviderID,
			Name:         "OpenAI Codex (alice@example.com)",
			Kind:         provider.ProviderKindCodexOAuth,
			AuthMode:     provider.AuthModeOAuthCodex,
			AccountLabel: "alice@example.com",
			Enabled:      true,
			Configured:   true,
			Models:       []provider.ProviderModel{{ID: "gpt-image-1"}, {ID: "gpt-5"}},
			ImageModels:  []string{"gpt-image-1"},
		},
		{
			ID:           "openai-codex-2",
			Name:         "OpenAI Codex (openai-codex-2)", // legacy stale name should upgrade when AccountLabel exists
			Kind:         provider.ProviderKindCodexOAuth,
			AuthMode:     provider.AuthModeOAuthCodex,
			AccountLabel: "bob@example.com",
			Enabled:      true,
			Configured:   true,
			Models:       []provider.ProviderModel{{ID: "gpt-5"}},
		},
		{
			ID:          "openai-api",
			Name:        "OpenAI API",
			Kind:        provider.ProviderKindChatCompletions,
			Enabled:     true,
			Configured:  true,
			Models:      []provider.ProviderModel{{ID: "gpt-4o"}},
			ImageModels: []string{"gpt-image-1"},
		},
	}

	// 1. New multi-account OAuth drafts must use DefaultOAuthBaseName, never hardcoded "(openai-codex-2)".
	app.startNewCodexOAuthProvider()
	if app.settings.providerDraft.Name != "OpenAI Codex" {
		t.Fatalf("expected clean default base name 'OpenAI Codex', got %q", app.settings.providerDraft.Name)
	}
	app.syncDraftOAuthDisplayName("carol@example.com")
	if app.settings.providerDraft.Name != "OpenAI Codex (carol@example.com)" {
		t.Fatalf("expected synced account display name, got %q", app.settings.providerDraft.Name)
	}
	app.collapseProviderDraft()

	// 2. OAuth manager and pickers never show opaque "(openai-codex-2)" when AccountLabel exists.
	app.settings.oauthManager = "OpenAI Codex"
	mgr := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.renderOAuthManager(c, pal)
	}, 800, 600)
	mgr.Frame()
	has(t, mgr, "OpenAI Codex (alice@example.com)")
	has(t, mgr, "OpenAI Codex (bob@example.com)")
	if mgr.HasText("OpenAI Codex (openai-codex-2)") {
		t.Fatalf("opaque provider ID leaked into OAuth manager despite AccountLabel: %v", mgr.Texts())
	}

	// Default model options also use real account label instead of opaque ID.
	defaultOpts := collectDefaultModelOptions(app.settings.providers)
	for _, opt := range defaultOpts {
		if strings.Contains(opt.ProviderName, "openai-codex-2") {
			t.Fatalf("opaque ID leaked into default model options: %+v", opt)
		}
	}

	// 3. Default image model options exclude OAuth providers where !SupportsImageGeneration().
	imgOpts := collectDefaultImageModelOptions(app.settings.providers)
	if len(imgOpts) != 1 || imgOpts[0].ProviderID != "openai-api" || imgOpts[0].ModelID != "gpt-image-1" {
		t.Fatalf("expected only API Key provider in image model options, got %+v", imgOpts)
	}

	// Default image model heading has a '?' HelpTipButton explaining the OAuth boundary.
	imgRow := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Padding(24).Children(func() {
			app.renderDefaultImageModelSetting(c, pal)
		})
	}, 960, 400)
	imgRow.Frame()
	has(t, imgRow, "默认生图模型")
	if imgRow.HasText("不支持生图模型拉取") {
		t.Fatal("OAuth image-gen explanation should stay hidden inside '?' HelpTipButton until clicked")
	}
	click(t, imgRow, "说明")
	imgRow.Frame()
	has(t, imgRow, "不支持生图模型拉取")

	// 4. Editing Codex OAuth omits the image-generation model section and blocks discoverTarget=1.
	app.startEditProvider(app.settings.providers[0])
	modal := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.renderProviderModal(c, pal)
	}, 960, 820)
	modal.Frame()
	if modal.HasText("生图模型") || modal.HasText("添加生图模型") {
		t.Fatalf("Codex OAuth provider modal must omit image-gen section, texts=%v", modal.Texts())
	}
}

func TestSettingsMovedHelpTipsAndNoPlayTestButtons(t *testing.T) {
	// 1. Vision model inline comment moved to '?' HelpTipButton.
	app, _ := newTestApp(t)
	app.settingsInit()
	visionView := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Padding(24).Children(func() {
			app.renderDefaultVisionModelSetting(c, pal)
		})
	}, 960, 400)
	visionView.Frame()
	has(t, visionView, "视觉模型")
	if visionView.HasText("包子模型仅支持文本输入时") {
		t.Fatal("vision model explanatory note must be hidden inside '?' HelpTipButton by default")
	}
	click(t, visionView, "说明")
	visionView.Frame()
	has(t, visionView, "包子模型仅支持文本输入时")

	// 2. API Key provider modal moves "未单独配置生图模型，将在调用时自动匹配。" into '?' HelpTipButton.
	app.startNewProvider()
	provModal := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.renderProviderModal(c, pal)
	}, 960, 820)
	provModal.Frame()
	has(t, provModal, "生图模型")
	if provModal.HasText("未单独配置生图模型") {
		t.Fatal("empty image model note must be hidden behind '?' HelpTipButton by default")
	}
	app.collapseProviderDraft()

	// 3. Static guard: zero triangle "play" SVG buttons remain in any settings_*.go file.
	matches, err := filepath.Glob("settings_*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range matches {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"play"`) {
			t.Fatalf("found forbidden triangle \"play\" icon usage in %s", path)
		}
	}
}
