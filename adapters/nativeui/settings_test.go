package nativeui

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/provider"
	"tangbao/internal/storage"
)

func saveTestProviderDraft(t *testing.T, app *App) bool {
	t.Helper()
	saved := false
	started := false
	tt := ui.NewTester(func(c *ui.Context) {
		app.settingsDrain()
		if !started {
			started = true
			app.saveProviderDraft(c, true, func() { saved = true })
		}
	}, 600, 400)
	waitFrame(t, tt, func() bool { return started && !app.settings.busy["save-provider"] })
	return saved
}

func TestS3P6TopbarPreferencesPersist(t *testing.T) {
	app, tt := newTestApp(t)
	if app.TopbarMetric() != "context" {
		t.Fatalf("expected default topbar metric 'context', got %q", app.TopbarMetric())
	}
	click(t, tt, "设置")
	click(t, tt, "通用与外观")
	has(t, tt, "顶栏")
	has(t, tt, "顶栏显示指标")
	click(t, tt, "缓存命中率")
	if app.TopbarMetric() != "cacheHit" || app.TopbarShowContext() || !app.TopbarShowCacheHit() || app.TopbarShowUsage() {
		t.Fatalf("expected exclusive cacheHit metric, got metric=%q ctx=%v cache=%v usage=%v",
			app.TopbarMetric(), app.TopbarShowContext(), app.TopbarShowCacheHit(), app.TopbarShowUsage())
	}
	click(t, tt, "用量")
	if app.TopbarMetric() != "usage" || app.TopbarShowContext() || app.TopbarShowCacheHit() || !app.TopbarShowUsage() {
		t.Fatalf("expected exclusive usage metric, got metric=%q", app.TopbarMetric())
	}
	reloaded := NewApp(app.deps)
	if reloaded.TopbarMetric() != "usage" || reloaded.TopbarShowContext() || reloaded.TopbarShowCacheHit() || !reloaded.TopbarShowUsage() {
		t.Fatal("topbar settings did not survive application reload")
	}
}

func TestS3P6ProviderKeyRevealCopyAndCleanup(t *testing.T) {
	const secret = "sk-test-reveal-only-6c2f"
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(old) })

	app := NewApp(Deps{})
	calls := 0
	app.deps.GetSecret = func(id string) (string, error) {
		calls++
		if id != "test" {
			t.Errorf("read secret from wrong provider %q", id)
		}
		return secret, nil
	}
	app.startEditProvider(provider.ProviderInfo{ID: "test", Configured: true, Enabled: true})
	view := func(c *ui.Context) { app.renderProviderModal(c, cds.LightPalette()) }
	tt := ui.NewTester(view, 940, 820)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	panel := findRect(t, tt, "编辑供应商")
	if panel.W < 740 || panel.W > 760 {
		t.Fatalf("wide editor width = %v", panel.W)
	}
	if calls != 0 || app.settings.keyDraft != "" || tt.HasText(secret) {
		t.Fatal("the editor loaded a stored key before a reveal")
	}
	click(t, tt, "显示密钥")
	if calls != 1 || app.settings.keyReveal != secret || app.settings.keyDraft != "" {
		t.Fatal("eye did not load a transient view of the stored key")
	}
	click(t, tt, "复制密钥")
	if tt.Clipboard() != secret {
		t.Fatal("copy did not put the revealed key on the clipboard")
	}
	click(t, tt, "隐藏密钥")
	if app.settings.keyVisible || app.settings.keyReveal != "" {
		t.Fatal("hide did not clear reveal state")
	}
	click(t, tt, "显示密钥")
	app.startEditProvider(provider.ProviderInfo{ID: "other", Configured: true, Enabled: true})
	if app.settings.keyVisible || app.settings.keyReveal != "" {
		t.Fatal("switching providers retained the previous key")
	}
	app.deps.GetSecret = func(string) (string, error) { return "", errors.New("test error includes " + secret) }
	app.toggleProviderKey()
	if app.settings.keyVisible || strings.Contains(app.settings.errorText, secret) || strings.Contains(output.String(), secret) {
		t.Fatal("error path exposed plaintext")
	}

	app.settings.keyDraft = secret
	app.collapseProviderDraft()
	if app.settings.keyDraft != "" || app.settings.keyReveal != "" || app.settings.keyVisible {
		t.Fatal("closing edit retained secret state")
	}

	app.startEditProvider(provider.ProviderInfo{ID: "test", Configured: true, Enabled: true})
	narrow := ui.NewTester(view, 490, 740)
	rect := findRect(t, narrow, "编辑供应商")
	context := findRect(t, narrow, "上下文")
	maxOutput := findRect(t, narrow, "最大输出")
	if rect.W > 490 || context.W < 96 || maxOutput.W < 96 {
		t.Fatalf("narrow editor geometry failed: modal=%+v context=%+v output=%+v", rect, context, maxOutput)
	}
}

func TestS3P6GlobalDefaultModelNoAutoAndCleanGroups(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Providers = testProviderService()
	app.settingsInit()
	app.settingsProviders()

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := app.resolvePalette(c)
		ui.Column(c).Fill().Padding(24).Gap(20).Children(func() {
			app.settingsModels(c, pal)
		})
	}, 900, 640)

	if tt.HasText("自动选择可用模型") {
		t.Fatalf("forbidden 自动选择可用模型 rendered when empty: %v", tt.Texts())
	}
	has(t, tt, "请先在下方添加供应商与模型")

	for _, cfg := range []provider.ProviderConfig{
		{
			ID:      "apizh",
			Name:    "Apizh",
			Kind:    provider.ProviderKindChatCompletions,
			BaseURL: "https://api.example.com/v1",
			Enabled: true,
			Models:  []provider.ProviderModel{{ID: "gpt-6.1-terra"}},
		},
		{
			ID:      "cun",
			Name:    "Cun",
			Kind:    provider.ProviderKindChatCompletions,
			BaseURL: "https://cun.example.com/v1",
			Enabled: true,
			Models:  []provider.ProviderModel{{ID: "deepseek-v4.1-flash"}, {ID: "glm-5.3-flash"}},
		},
	} {
		if _, err := app.deps.Providers.Upsert(cfg); err != nil {
			t.Fatal(err)
		}
		if err := app.deps.Providers.SetKey(cfg.ID, "sk-test"); err != nil {
			t.Fatal(err)
		}
	}
	app.settingsProviders()
	tt.Frame()

	if tt.HasText("自动选择可用模型") {
		t.Fatalf("forbidden 自动选择可用模型 rendered with providers: %v", tt.Texts())
	}
	has(t, tt, "gpt-6.1-terra")

	click(t, tt, "选择全局默认模型")
	if tt.HasText("自动选择可用模型") {
		t.Fatalf("forbidden 自动选择可用模型 rendered inside dropdown: %v", tt.Texts())
	}
	// Provider "Cun" appears in the provider list (1) and once as the dropdown group header (1),
	// never repeated as a subtitle beneath every model option.
	cunCount := 0
	for _, txt := range tt.Texts() {
		if txt == "Cun" {
			cunCount++
		}
	}
	if cunCount != 2 {
		t.Fatalf("expected 'Cun' exactly twice (provider row + 1 group header), got %d in %v", cunCount, tt.Texts())
	}

	click(t, tt, "deepseek-v4.1-flash")
	saved, err := app.deps.LoadSettings()
	if err != nil || saved[provider.DefaultModelSetting] != "cun\x00deepseek-v4.1-flash" {
		t.Fatalf("unexpected saved defaultModel: %v (err=%v)", saved, err)
	}
}

func dragBetween(tt *ui.Tester, x1, y1, x2, y2 float32) {
	tt.Press(x1, y1)
	tt.Move(x1, y1+6)
	tt.Move(x2, y2)
	tt.Release(x2, y2)
}

func TestS3P6ProviderDragReorderAndDropdownOrder(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Providers = testProviderService()
	for _, cfg := range []provider.ProviderConfig{
		{
			ID:      "alpha",
			Name:    "Alpha",
			Kind:    provider.ProviderKindChatCompletions,
			BaseURL: "https://alpha.example.com/v1",
			Enabled: true,
			Models:  []provider.ProviderModel{{ID: "a-1"}},
		},
		{
			ID:      "beta",
			Name:    "Beta",
			Kind:    provider.ProviderKindChatCompletions,
			BaseURL: "https://beta.example.com/v1",
			Enabled: true,
			Models:  []provider.ProviderModel{{ID: "b-1"}},
		},
		{
			ID:      "gamma",
			Name:    "Gamma",
			Kind:    provider.ProviderKindChatCompletions,
			BaseURL: "https://gamma.example.com/v1",
			Enabled: true,
			Models:  []provider.ProviderModel{{ID: "g-1"}},
		},
	} {
		if _, err := app.deps.Providers.Upsert(cfg); err != nil {
			t.Fatal(err)
		}
		if err := app.deps.Providers.SetKey(cfg.ID, "sk-test"); err != nil {
			t.Fatal(err)
		}
	}
	app.settingsInit()
	app.settingsProviders()
	app.refreshProviders()

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := app.resolvePalette(c)
		ui.Column(c).Fill().Padding(24).Gap(20).Children(func() {
			app.settingsModels(c, pal)
		})
	}, 900, 720)
	tt.Frame()

	firstGrip := findRect(t, tt, "拖拽调整供应商顺序：Alpha")
	gammaRect := findRect(t, tt, "Gamma")
	// Drag Alpha (first row) onto the bottom half of Gamma (third row).
	dragBetween(tt, firstGrip.X+firstGrip.W/2, firstGrip.Y+firstGrip.H/2, gammaRect.X+gammaRect.W/2, gammaRect.Y+gammaRect.H+8)

	if len(app.settings.providers) != 3 ||
		app.settings.providers[0].ID != "beta" ||
		app.settings.providers[1].ID != "gamma" ||
		app.settings.providers[2].ID != "alpha" {
		t.Fatalf("unexpected provider order after drag: %+v", app.settings.providers)
	}

	// Verify persistence across reload.
	reloaded := NewApp(app.deps)
	reloaded.settingsInit()
	reloaded.settingsProviders()
	if len(reloaded.settings.providers) != 3 ||
		reloaded.settings.providers[0].ID != "beta" ||
		reloaded.settings.providers[1].ID != "gamma" ||
		reloaded.settings.providers[2].ID != "alpha" {
		t.Fatalf("provider order did not persist across reload: %+v", reloaded.settings.providers)
	}

	// Verify global default model dropdown and topbar model options honor custom provider order.
	opts := collectDefaultModelOptions(reloaded.settings.providers)
	if len(opts) != 3 || opts[0].ProviderID != "beta" || opts[1].ProviderID != "gamma" || opts[2].ProviderID != "alpha" {
		t.Fatalf("collectDefaultModelOptions did not honor provider order: %+v", opts)
	}
	botOpts := modelOptions(app.bot.providers)
	if len(botOpts) != 4 ||
		botOpts[1].Value != "beta\x00b-1" ||
		botOpts[2].Value != "gamma\x00g-1" ||
		botOpts[3].Value != "alpha\x00a-1" {
		t.Fatalf("topbar modelOptions did not honor provider order: %+v", botOpts)
	}
}

func TestS3P6ModelDragReorderAndPersistence(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Providers = testProviderService()
	if _, err := app.deps.Providers.Upsert(provider.ProviderConfig{
		ID:      "alpha",
		Name:    "Alpha",
		Kind:    provider.ProviderKindChatCompletions,
		BaseURL: "https://alpha.example.com/v1",
		Enabled: true,
		Models: []provider.ProviderModel{
			{ID: "model-z"},
			{ID: "model-a"},
			{ID: "model-m"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.deps.Providers.SetKey("alpha", "sk-test"); err != nil {
		t.Fatal(err)
	}
	app.settingsInit()
	app.settingsProviders()
	app.startEditProvider(app.settings.providers[0])

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := app.resolvePalette(c)
		app.renderProviderModal(c, pal)
	}, 940, 820)
	tt.Frame()

	firstGrip := findRect(t, tt, "拖拽调整模型顺序：model-z")
	lastGrip := findRect(t, tt, "拖拽调整模型顺序：model-m")
	dragBetween(tt, lastGrip.X+lastGrip.W/2, lastGrip.Y+lastGrip.H/2, firstGrip.X+firstGrip.W/2, firstGrip.Y+2)

	if len(app.settings.modelRows) != 3 ||
		app.settings.modelRows[0].ID != "model-m" ||
		app.settings.modelRows[1].ID != "model-z" ||
		app.settings.modelRows[2].ID != "model-a" {
		t.Fatalf("unexpected modelRows order after drag: %+v", app.settings.modelRows)
	}

	click(t, tt, "保存")
	waitFrame(t, tt, func() bool { app.settingsDrain(); return !app.settings.editing })

	reloaded := NewApp(app.deps)
	reloaded.settingsInit()
	reloaded.settingsProviders()
	if len(reloaded.settings.providers) != 1 {
		t.Fatalf("expected 1 provider, got %d", len(reloaded.settings.providers))
	}
	gotModels := reloaded.settings.providers[0].Models
	if len(gotModels) != 3 ||
		gotModels[0].ID != "model-m" ||
		gotModels[1].ID != "model-z" ||
		gotModels[2].ID != "model-a" {
		t.Fatalf("reordered models did not persist: %+v", gotModels)
	}
	if reloaded.settings.providers[0].Model != "model-m" {
		t.Fatalf("expected primary Model to update to model-m, got %q", reloaded.settings.providers[0].Model)
	}

	opts := collectDefaultModelOptions(reloaded.settings.providers)
	if len(opts) != 3 || opts[0].ModelID != "model-m" || opts[1].ModelID != "model-z" || opts[2].ModelID != "model-a" {
		t.Fatalf("collectDefaultModelOptions did not honor model order: %+v", opts)
	}
	botOpts := modelOptions(app.bot.providers)
	if len(botOpts) != 4 ||
		botOpts[1].Value != "alpha\x00model-m" ||
		botOpts[2].Value != "alpha\x00model-z" ||
		botOpts[3].Value != "alpha\x00model-a" {
		t.Fatalf("topbar modelOptions did not honor model order: %+v", botOpts)
	}
}

func TestS3P6ProviderModalPhase1UXAndErrorScoping(t *testing.T) {
	app, _ := newTestApp(t)
	store := &testProviderStore{
		state: provider.State{Settings: map[string]any{}},
		keys:  map[string]string{"apizh": "sk-real-secret-value"},
	}
	app.deps.Providers = provider.NewProviderService(store, store, nil)
	app.deps.GetSecret = func(id string) (string, error) { return store.keys[id], nil }
	app.deps.DeleteSecret = func(id string) error { delete(store.keys, id); return nil }
	if _, err := app.deps.Providers.Upsert(provider.ProviderConfig{
		ID:      "apizh",
		Name:    "Apizh",
		Kind:    provider.ProviderKindChatCompletions,
		BaseURL: "http://127.0.0.1:1",
		Enabled: true,
		Models:  []provider.ProviderModel{{ID: "gpt-4o"}},
	}); err != nil {
		t.Fatal(err)
	}
	app.settingsInit()
	app.settingsProviders()
	app.startEditProvider(app.settings.providers[0])

	modalView := func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.settingsDrain()
		app.renderProviderModal(c, pal)
	}
	tt := ui.NewTester(modalView, 960, 820)
	tt.Frame()

	// 1. Required field labels, SelectPopover protocol selector, and visible '*' markers (显示名称 and 协议 are optional).
	for _, label := range []string{"ID", "显示名称", "接口地址", "协议", "OpenAI Chat Completions", "模型", "API Key"} {
		has(t, tt, label)
	}
	click(t, tt, "OpenAI Chat Completions")
	for _, protoLabel := range []string{"OpenAI Responses", "Anthropic Messages"} {
		has(t, tt, protoLabel)
	}
	click(t, tt, "OpenAI Responses")
	if app.settings.providerDraft.Kind != provider.ProviderKindResponses {
		t.Fatalf("expected protocol SelectPopover to select %q, got %q", provider.ProviderKindResponses, app.settings.providerDraft.Kind)
	}
	click(t, tt, "OpenAI Responses")
	click(t, tt, "OpenAI Chat Completions")
	starCount := 0
	for _, txt := range tt.Texts() {
		if txt == "*" {
			starCount++
		}
	}
	if starCount != 4 {
		t.Fatalf("expected exactly 4 required '*' markers (ID, 接口地址, 模型列表, API Key), got %d in %v", starCount, tt.Texts())
	}

	// 2. Compact layout: '添加模型' sits inline on the same header row as '模型列表',
	//    and '启用' sits on the top row with 'ID'/'显示名称' (above '接口地址').
	modelHeader := findRect(t, tt, "模型")
	addModelBtn := findRect(t, tt, "添加模型")
	if addModelBtn.Y < modelHeader.Y-16 || addModelBtn.Y > modelHeader.Y+36 {
		t.Fatalf("expected '添加模型' inline with '模型列表' header: header=%+v btn=%+v", modelHeader, addModelBtn)
	}
	if addModelBtn.X <= modelHeader.X+modelHeader.W {
		t.Fatalf("expected '添加模型' to the right of '模型列表': header=%+v btn=%+v", modelHeader, addModelBtn)
	}
	keyRect := findRect(t, tt, "API Key")
	probeRect := findRect(t, tt, "测试连接")
	discoverRect := findRect(t, tt, "拉取模型")
	if keyRect.Y >= probeRect.Y || probeRect.X >= discoverRect.X || discoverRect.X >= addModelBtn.X || probeRect.Y != addModelBtn.Y || discoverRect.Y != probeRect.Y {
		t.Fatalf("key=%+v probe=%+v discover=%+v add=%+v", keyRect, probeRect, discoverRect, addModelBtn)
	}
	idLabel := findRect(t, tt, "ID")
	enabledLabel := findRect(t, tt, "启用")
	baseURLLabel := findRect(t, tt, "接口地址")
	if enabledLabel.Y >= baseURLLabel.Y {
		t.Fatalf("expected '启用' on the top row with ID/显示名称, not standalone below: id=%+v enabled=%+v baseURL=%+v", idLabel, enabledLabel, baseURLLabel)
	}

	// 3. Remove dangerous '清空' / '清空密钥库' buttons.
	for _, forbidden := range []string{"清空", "清空密钥库"} {
		if _, found := tt.Find(forbidden); found {
			t.Fatalf("forbidden dangerous button %q still rendered in provider modal", forbidden)
		}
	}

	// 4. API Key masked placeholder never overwrites stored key on save, and empty Name defaults to ID.
	if !isMaskedAPIKey(apiKeyMaskedPlaceholder) || !isMaskedAPIKey("************") || isMaskedAPIKey("sk-real") {
		t.Fatal("isMaskedAPIKey classification failed")
	}
	app.settings.providerDraft.Name = "   "
	app.settings.keyDraft = apiKeyMaskedPlaceholder
	store.sets = 0
	if !saveTestProviderDraft(t, app) {
		t.Fatalf("saveProviderDraft failed: %q", app.settings.providerModalError)
	}
	if store.sets != 0 || store.keys["apizh"] != "sk-real-secret-value" {
		t.Fatalf("masked placeholder overwrote stored key: sets=%d key=%q", store.sets, store.keys["apizh"])
	}
	if list, err := app.deps.Providers.List(); err != nil || len(list) == 0 || list[0].Name != "apizh" {
		t.Fatalf("expected blank Name to auto-fill from ID 'apizh', got %+v (err=%v)", list, err)
	}

	// 5. Pull-models error is scoped to provider modal and NEVER leaks across Settings tabs.
	app.startEditProvider(app.settings.providers[0])
	app.settings.setProviderModalError("拉取模型失败：连接被拒绝")
	tt.Frame()
	has(t, tt, "拉取模型失败：连接被拒绝")

	// Render full settings modal on other tabs (Plan A) — error must NOT appear.
	app.settings.category = settingsCatModels
	settingsTester := ui.NewTester(func(c *ui.Context) {
		app.settingsModal(c)
	}, 1100, 720)
	for _, tab := range []string{"通用与外观", "编程引擎", "指令与快捷键", "关于"} {
		click(t, settingsTester, tab)
		if settingsTester.HasText("拉取模型失败：连接被拒绝") {
			t.Fatalf("provider pull-models error leaked into tab %q", tab)
		}
	}
	if app.settings.providerModalError != "" {
		t.Fatalf("expected stale providerModalError to clear on tab switch, got %q", app.settings.providerModalError)
	}
}

func TestS3P6StorageLocationCardAndMigrationConfirm(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Dir = `C:\Users\demo\AppData\Roaming\糖包`
	var openedDir string
	app.deps.ShowInFolder = func(dir string) error { openedDir = dir; return nil }
	app.deps.PickStorageDir = func() (string, error) { return `D:\TangbaoData`, nil }
	var migratedTarget string
	app.deps.MigrateDataDir = func(_ context.Context, target string) error {
		migratedTarget = target
		return nil
	}
	app.deps.StorageStatus = func() (storage.StorageInfo, error) {
		return storage.StorageInfo{
			CurrentDir: `C:\Users\demo\AppData\Roaming\糖包`,
			DefaultDir: `C:\Users\demo\AppData\Roaming\糖包`,
			IsCustom:   false,
			TotalBytes: 2 * 1024 * 1024,
		}, nil
	}
	app.settingsInit()
	app.settings.category = 0

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.settingsModal(c)
		app.settingsConfirmModal(c, pal)
	}, 1100, 720)
	waitFrame(t, tt, func() bool { return app.settings.storageLoaded })

	has(t, tt, "数据与文档存储位置")
	has(t, tt, "数据目录")
	has(t, tt, "打开目录")
	has(t, tt, "更改位置并迁移...")

	tt.Scroll(600, 400, 0, 400)
	tt.Frame()
	click(t, tt, "打开目录")
	if openedDir != `C:\Users\demo\AppData\Roaming\糖包` {
		t.Fatalf("ShowInFolder called with %q", openedDir)
	}

	click(t, tt, "更改位置并迁移...")
	has(t, tt, `D:\TangbaoData`)
	has(t, tt, "自动重启")
	click(t, tt, "确认")
	waitFrame(t, tt, func() bool { return !app.settings.busy["migrate"] })
	if migratedTarget != `D:\TangbaoData` {
		t.Fatalf("MigrateDataDir target = %q", migratedTarget)
	}
}

func TestS3P6ACPEngineQueueClickableAndCustomEngineCRUD(t *testing.T) {
	app, _ := newTestApp(t)
	dataDir := t.TempDir()
	acpSvc := acphost.NewService(acphost.Deps{
		DataDir: dataDir,
		Discover: func(map[string]acphost.DetectedAgent) []acphost.DetectedAgent {
			return []acphost.DetectedAgent{
				{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
				{ID: "qoder", Label: "Qoder CLI", Kind: "acp", Available: true},
				{ID: "opencode", Label: "OpenCode", Kind: "acp", Available: false},
			}
		},
	})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.engines = acpSvc.List()
	app.settings.acpManaged = map[string]bool{
		"update:codex":      true,
		"update:qoder":     true,
		"install:opencode":  true,
	}
	app.settings.acpUpdates = map[string]acphost.EngineUpdateStatus{
		"codex":      {ID: "codex", Status: "update-available", Message: "可更新至 1.2.0"},
		"qoder": {ID: "qoder", Status: "update-available", Message: "可更新至 0.5.0"},
	}

	// Simulate an active running queue item for codex and verify qoder's update button stays CLICKABLE!
	app.settings.acpQueueSubscribed = true
	app.settings.acpQueue = acphost.EngineQueueSnapshot{
		Running: &acphost.EngineQueueItem{EngineID: "codex", Action: "update"},
		Queued:  []acphost.EngineQueueItem{{EngineID: "opencode", Action: "install"}},
	}

	// Render Engines settings section directly with ample height for the inline custom editor.
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsEngines(c, pal)
		})
	}, 1000, 1200)
	tt.Frame()

	has(t, tt, "糖码工作方式")
	has(t, tt, "本机 ACP 引擎")
	has(t, tt, "已安装 · 2")
	has(t, tt, "未安装 · 1")
	has(t, tt, "Qoder CLI")
	has(t, tt, "OpenCode")
	// While codex is upgrading and opencode is queued (#1), codex shows 正在更新… and opencode shows 排队中 (#1).
	has(t, tt, "正在更新…")
	has(t, tt, "排队中 (#1)")
	// Open overflow menu on qoder to confirm 更新 stays clickable while codex is updating!
	click(t, tt, "操作 Qoder CLI")
	has(t, tt, "更新")
	click(t, tt, "设为默认引擎")
	if app.settings.engine != "qoder" {
		t.Fatalf("expected default engine to switch to qoder, got %q", app.settings.engine)
	}

	// Verify custom ACP engine modal opens, saves, and displays on list.
	click(t, tt, "添加自定义引擎")
	if !app.settings.acpCustomEditing {
		t.Fatal("expected 添加自定义引擎 to open engine modal")
	}
	modalView := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.renderEngineModal(c, pal)
	}, 1000, 860)
	modalView.Frame()
	has(t, modalView, "添加自定义 ACP 引擎")
	has(t, modalView, "测试握手")
	app.settings.acpCustomID = "my-custom-acp"
	app.settings.acpCustomLabel = "My Custom ACP"
	app.settings.acpCustomCommand = "my-acp-bin"
	app.settings.acpCustomArgs = "--acp --verbose"
	app.settings.acpCustomEnv = "FOO=bar\nBAZ=qux"
	app.settings.acpCustomEnabled = true
	modalView.Frame()
	click(t, modalView, "保存引擎")

	saved := acpSvc.ListCustomEngines()
	if len(saved) != 1 || saved[0].ID != "my-custom-acp" || saved[0].Label != "My Custom ACP" || saved[0].Env["FOO"] != "bar" {
		t.Fatalf("unexpected saved custom engines: %+v", saved)
	}
	tt.Frame()
	has(t, tt, "My Custom ACP")
}

func TestS3P6ShortcutsCatalogInSettings(t *testing.T) {
	app, _ := newTestApp(t)
	app.settingsInit()
	app.settings.category = settingsCatInstructions

	tt := ui.NewTester(func(c *ui.Context) {
		app.settingsModal(c)
	}, 1100, 960)
	tt.Frame()

	has(t, tt, "快捷键参考")
	catalog := GlobalShortcutCatalog()
	if len(catalog) == 0 {
		t.Fatal("GlobalShortcutCatalog returned empty slice")
	}
	for _, sp := range catalog {
		has(t, tt, sp.Title)
		has(t, tt, sp.Keys)
	}
	has(t, tt, "全局")
	has(t, tt, "Bot")
	has(t, tt, "ADE")
	for _, redundant := range []string{
		"搜索并执行全局命令",
		"切换左侧导航栏展开与收起状态",
		"打开或关闭偏好与密钥设置窗口",
		"打开或关闭全局快捷键速查浮层",
		"在当前项目中新建工作区",
	} {
		if tt.HasText(redundant) {
			t.Fatalf("unexpected redundant shortcut description %q in Settings -> Shortcuts", redundant)
		}
	}

	// Verify shortcuts are NOT duplicated in 通用与外观 or 关于.
	click(t, tt, "通用与外观")
	if tt.HasText("快捷键参考") {
		t.Fatal("shortcuts duplicated in 通用与外观")
	}
	click(t, tt, "关于")
	if tt.HasText("快捷键参考") {
		t.Fatal("shortcuts duplicated in 关于")
	}
}

func TestSettingsNavCategoryIcons(t *testing.T) {
	if len(settingsNavItems) != len(settingsCategories) || len(settingsNavItems) != 6 {
		t.Fatalf("expected 6 settings nav items, got nav=%d cats=%d", len(settingsNavItems), len(settingsCategories))
	}
	seenIcons := make(map[string]bool, len(settingsNavItems))
	for i, item := range settingsNavItems {
		if item.Label == "" || item.Label != settingsCategories[i].label {
			t.Fatalf("nav item %d label mismatch: %+v vs %+v", i, item, settingsCategories[i])
		}
		if item.Icon == "" {
			t.Fatalf("nav item %q missing icon name", item.Label)
		}
		if seenIcons[item.Icon] {
			t.Fatalf("duplicate nav icon %q on %q", item.Icon, item.Label)
		}
		seenIcons[item.Icon] = true
		svg := cds.Icon(item.Icon)
		if svg == nil {
			t.Fatalf("nav item %q references unregistered CDS icon %q", item.Label, item.Icon)
		}
		w, h := svg.Size()
		if w != 24 || h != 24 {
			t.Fatalf("nav icon %q size = (%v, %v), want (24, 24)", item.Icon, w, h)
		}
	}

	for _, mode := range []cds.ThemeMode{cds.ThemeLight, cds.ThemeDark} {
		app, _ := newTestApp(t)
		app.settingsInit()
		app.themeMode = int(mode)
		tt := ui.NewTester(func(c *ui.Context) {
			app.settingsModal(c)
		}, 1100, 960)
		tt.Frame()

		nav := findRect(t, tt, "设置分类")
		first := findRect(t, tt, settingsNavItems[0].Label)
		for i, item := range settingsNavItems {
			rect := findRect(t, tt, item.Label)
			if rect.X != first.X || rect.X < nav.X || rect.X >= nav.X+40 {
				t.Fatalf("mode %v nav item %q misaligned: nav=%+v first=%+v got=%+v", mode, item.Label, nav, first, rect)
			}
			click(t, tt, item.Label)
			if app.settings.category != i {
				t.Fatalf("mode %v clicking %q selected category %d, want %d", mode, item.Label, app.settings.category, i)
			}
		}
	}
}

func TestS3P6CodexOAuthProviderModalUI(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Providers = testProviderService()
	app.settingsInit()
	app.startNewCodexOAuthProvider()

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.settingsDrain()
		app.renderProviderModal(c, pal)
	}, 960, 860)
	tt.Frame()

	// Codex OAuth mode hides raw API Key input and displays OAuth controls + status badge.
	if tt.HasText("API Key") {
		t.Fatalf("raw API Key input should be hidden in Codex OAuth mode: %v", tt.Texts())
	}
	has(t, tt, "OpenAI Codex 账号认证")
	has(t, tt, "未登录")
	has(t, tt, "使用 Codex 设备码登录")

	// Simulate connected state with local auth available -> shows logged-in badge, import button, and logout button.
	waitFrame(t, tt, func() bool { return !app.settings.busy["oauth-status:"+app.settings.providerDraft.ID] })
	app.settings.setCodexOAuthStatus(app.settings.providerDraft.ID, provider.CodexOAuthStatus{
		Connected:          true,
		Email:              "dev@example.com",
		AccountID:          "acct_123",
		Source:             "oauth",
		LocalAuthAvailable: true,
	})
	tt.Frame()
	has(t, tt, "已登录 · dev@example.com")
	has(t, tt, "导入本地 ~/.codex/auth.json")
	has(t, tt, "退出登录")

	// Saving a Codex OAuth provider succeeds without requiring a raw API Key.
	if !saveTestProviderDraft(t, app) {
		t.Fatalf("saveProviderDraft for Codex OAuth failed: %q", app.settings.providerModalError)
	}
	list, err := app.deps.Providers.List()
	if err != nil || len(list) != 1 || !list[0].IsCodexOAuth() {
		t.Fatalf("expected persisted Codex OAuth provider, got %+v (err=%v)", list, err)
	}
}

func TestS3P6DefaultEngineNoOverflowAndVisibilityToggle(t *testing.T) {
	app, _ := newTestApp(t)
	app.settingsInit()
	app.deps.ACP = acphost.NewService(acphost.Deps{})
	app.settings.acpLoaded = true
	app.settings.engine = "claude-code"
	app.settings.engines = []acphost.EngineInfo{
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Enabled: true, Available: true, Path: `C:\npm\claude.cmd`},
		{ID: "codex", Label: "Codex", Kind: "acp", Enabled: true, Available: true, Path: `C:\npm\codex.cmd`},
		{ID: "antigravity", Label: "Antigravity", Kind: "acp", Enabled: true, Available: true, Path: `C:\agy\agy.exe`},
		{ID: "omp", Label: "Oh My Pi", Kind: "acp", Enabled: true, Available: true, Path: `C:\omp\omp.exe`},
		{ID: "pi", Label: "Pi", Kind: "acp", Enabled: true, Available: true, Path: `C:\npm\pi.cmd`},
		{ID: "codebuddy", Label: "WorkBuddy", Kind: "acp", Enabled: true, Available: true, Path: `C:\npm\codebuddy.cmd`},
		{ID: "qoder", Label: "Qoder CLI", Kind: "acp", Enabled: true, Available: true, Path: `C:\npm\qodercli.cmd`},
		{ID: "qodercn", Label: "QoderCN", Kind: "acp", Enabled: true, Available: true, Path: `C:\npm\qodercn.cmd`},
		{ID: "kimi-cli", Label: "Kimi Code", Kind: "acp", Enabled: true, Available: true, Path: `C:\bin\kimi.exe`},
		{ID: "opencode", Label: "OpenCode", Kind: "acp", Enabled: true, Available: false},
	}

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsEngines(c, pal)
		})
	}, 900, 1000)
	tt.Frame()

	// Default engine dropdown stays compact inside 900px viewport (never overflows right).
	trig := findRect(t, tt, "Claude Code")
	if trig.X+trig.W > 900 || trig.W > 260 {
		t.Fatalf("default engine trigger overflowed: %+v", trig)
	}
	has(t, tt, "已安装 · 9")
	has(t, tt, "未安装 · 1")

	if tt.HasText("显示 Codex") {
		t.Fatal("obsolete visibility switch")
	}

}

func TestS3P6ModelsCodexOAuthMultiAccount(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Providers = testProviderService()
	if _, err := app.deps.Providers.Upsert(provider.ProviderConfig{
		ID:      "my-api",
		Name:    "My API",
		BaseURL: "https://api.example.com/v1",
		Enabled: true,
		Models:  []provider.ProviderModel{{ID: "gpt-5"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.deps.Providers.SetKey("my-api", "sk-test"); err != nil {
		t.Fatal(err)
	}
	app.settingsInit()
	app.settingsProviders()

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsModels(c, pal)
		})
	}, 1000, 900)
	tt.Frame()

	for _, expected := range []string{
		"OAuth 登录",
		"OpenAI Codex",
		"API Key 供应商",
		"My API",
		"编辑 OpenAI Codex",
		"编辑 My API",
		"删除 My API",
	} {
		has(t, tt, expected)
	}
	if tt.HasText("GitHub Copilot") {
		t.Fatal("GitHub Copilot login must not appear in settings")
	}
	// Verify OAuth card remains compact without leaking protocol/login details.
	codexRect := findRect(t, tt, "OpenAI Codex")
	if tt.HasText("协议") || tt.HasText("ABCD-1234") {
		t.Fatal("unexpected verbose OAuth/protocol details on compact list card")
	}

	manager := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		if app.settings.oauthManager != "" {
			app.renderOAuthManager(c, pal)
		}
	}, 1000, 900)

	// Multi-account OAuth: adding multiple Codex accounts creates unique IDs and shows all accounts.
	app.startNewCodexOAuthProvider()
	if !saveTestProviderDraft(t, app) {
		t.Fatalf("save first Codex OAuth account failed: %q", app.settings.providerModalError)
	}
	app.startNewCodexOAuthProvider()
	if app.settings.providerDraft.ID != "openai-codex-2" {
		t.Fatalf("expected second Codex ID 'openai-codex-2', got %q", app.settings.providerDraft.ID)
	}
	if !saveTestProviderDraft(t, app) {
		t.Fatalf("save second Codex OAuth account failed: %q", app.settings.providerModalError)
	}
	tt.Frame()
	if tt.HasText("添加账号") || tt.HasText("openai-codex-2") {
		t.Fatal("account management leaked onto overview")
	}
	next := findRect(t, tt, "OpenAI Codex")
	if next.Y != codexRect.Y || next.H != codexRect.H {
		t.Fatal("card geometry changed with account count")
	}
	click(t, tt, "编辑 OpenAI Codex")
	manager.Frame()
	has(t, manager, "OpenAI Codex (openai-codex-2)")
	click(t, manager, "添加账号")
	if !app.settings.editing || !app.settings.providerDraft.IsCodexOAuth() || app.settings.providerDraft.ID != "openai-codex-3" {
		t.Fatalf("expected per-card add button to open new Codex OAuth draft 'openai-codex-3', got editing=%v id=%q", app.settings.editing, app.settings.providerDraft.ID)
	}
	app.collapseProviderDraft()
}

func TestS3P6DeleteCustomEngineBumpsRefreshGenAndPrunesCodeEngines(t *testing.T) {
	app, _ := newTestApp(t)
	acpSvc := acphost.NewService(acphost.Deps{DataDir: t.TempDir()})
	if err := acpSvc.SaveCustomEngine(acphost.CustomEngineSpec{
		ID:      "my-custom-acp",
		Label:   "My Custom ACP",
		Command: "cmd.exe",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.acpCustom = acpSvc.ListCustomEngines()
	app.settings.engines = acpSvc.List()
	app.settings.engine = "my-custom-acp"
	if app.settings.acpUpdates == nil {
		app.settings.acpUpdates = map[string]acphost.EngineUpdateStatus{}
	}
	app.settings.acpUpdates["my-custom-acp"] = acphost.EngineUpdateStatus{ID: "my-custom-acp", Status: "up-to-date"}
	app.refreshCodeEngines(false)

	hasCustomInCode := func() bool {
		for _, eng := range app.code.engines {
			if eng.ID == "my-custom-acp" {
				return true
			}
		}
		return false
	}
	if !hasCustomInCode() {
		t.Fatal("expected custom engine in a.code.engines before deletion")
	}

	genBefore := app.settings.acpRefreshGen
	app.settings.confirm = "delete-custom-acp"
	app.settings.confirmID = "my-custom-acp"
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.settingsConfirmModal(c, pal)
	}, 900, 700)
	tt.Frame()
	click(t, tt, "确认")

	if app.settings.acpRefreshGen == genBefore {
		t.Fatal("expected delete-custom-acp to bump acpRefreshGen")
	}
	if app.settings.engine != "" {
		t.Fatalf("expected s.engine cleared after deleting active custom engine, got %q", app.settings.engine)
	}
	if _, ok := app.settings.acpUpdates["my-custom-acp"]; ok {
		t.Fatal("expected s.acpUpdates entry pruned after deletion")
	}
	if hasCustomInCode() {
		t.Fatal("expected deleted custom engine pruned from a.code.engines immediately")
	}
	for _, eng := range app.settings.engines {
		if eng.ID == "my-custom-acp" {
			t.Fatal("expected deleted custom engine pruned from s.engines")
		}
	}
}

func TestS3P6HelpTipButtonsHideVerboseHintsUntilClicked(t *testing.T) {
	app, _ := newTestApp(t)
	app.settingsInit()
	app.settings.acpCustomEditing = true
	app.settings.acpEngineIsBuiltin = true
	app.settings.acpCustomID = "codex"
	app.settings.acpCustomLabel = "Codex"
	app.settings.engines = []acphost.EngineInfo{
		{
			ID:                "codex",
			Label:             "Codex",
			Kind:              "acp",
			Enabled:           true,
			Available:         true,
			DefaultPath:       `C:\tools\codex-acp.cmd`,
			DefaultTUICommand: `C:\nodejs\node.exe`,
			DefaultTUIArgs:    []string{`C:\npm\codex.js`},
		},
	}

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.renderEngineModal(c, pal)
	}, 960, 820)
	tt.Frame()

	for _, hiddenHint := range []string{
		"ACP Chat 入口，留空将使用自动检测路径",
		"默认 ACP：",
		"默认 CLI：",
		"每行一条，格式为 KEY=VALUE",
	} {
		if tt.HasText(hiddenHint) {
			t.Fatalf("verbose hint %q should be hidden behind '?' HelpTipButton by default", hiddenHint)
		}
	}

	click(t, tt, "说明")
	has(t, tt, "每行一条，格式为 KEY=VALUE。")
}

func TestAccountEditorStaysInteractiveWhileVaultIsLocked(t *testing.T) {
	app, _ := newTestApp(t)
	store := &testProviderStore{keys: map[string]string{}}
	app.deps.Providers = provider.NewProviderService(store, store, nil)
	app.settingsInit()
	app.startNewCodexOAuthProvider()

	// Hold the store through the first frame. A synchronous status lookup
	// would block the renderer until the watchdog releases the store.
	store.keyMu.Lock()
	release := time.AfterFunc(4*time.Second, store.keyMu.Unlock)
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.settingsDrain()
		app.renderProviderModal(c, pal)
	}, 960, 820)
	tt.Frame()
	if !release.Stop() {
		t.Fatal("account editor blocked on the credential store")
	}
	store.keyMu.Unlock()
	waitFrame(t, tt, func() bool {
		_, loaded := app.settings.codexOAuthStatus(app.settings.providerDraft.ID)
		return loaded
	})
}

func TestOAuthModelChoicesRetainAccountIdentity(t *testing.T) {
	list := []provider.ProviderInfo{
		{ID: "one", Kind: provider.ProviderKindCodexOAuth, Name: "OpenAI Codex", AccountLabel: "personal@example.com", Enabled: true, Configured: true, Model: "shared", ImageModels: []string{"img-shared"}},
		{ID: "two", Kind: provider.ProviderKindCodexOAuth, Name: "OpenAI Codex", AccountLabel: "work@example.com", Enabled: true, Configured: true, Model: "shared", ImageModels: []string{"img-shared"}},
		{ID: "offline", Kind: provider.ProviderKindCodexOAuth, Name: "OpenAI Codex", Enabled: true, Model: "shared", ImageModels: []string{"img-shared"}},
	}
	defOpts := collectDefaultModelOptions(list)
	imgOpts := collectDefaultImageModelOptions(list)
	if len(imgOpts) != 0 {
		t.Fatalf("expected Codex OAuth providers excluded from image model options, got %+v", imgOpts)
	}
	opts := modelOptions(list)
	if len(opts) != 4 || opts[1].Group == opts[2].Group || !strings.Contains(opts[2].Group, "work@example.com") || defOpts[2].Usable {
		t.Fatalf("choices=%+v", opts)
	}
	// Multi-account OAuth still disambiguates dropdown group headers, while BadgeName and ModelID never contain account labels.
	for _, opt := range defOpts {
		if opt.BadgeName != "OpenAI Codex" {
			t.Fatalf("expected clean BadgeName without account identity, got %q (%+v)", opt.BadgeName, opt)
		}
		if strings.Contains(opt.ModelID, "@") {
			t.Fatalf("expected clean ModelID without account identity, got %q", opt.ModelID)
		}
	}
	for i, p := range list[:2] {
		id, model, err := provider.ResolveModel(list, opts[i+1].Value, "", "")
		if err != nil || id != p.ID || model != p.Model {
			t.Fatalf("selected %q resolved to %q/%q: %v", opts[i+1].Value, id, model, err)
		}
	}

	// Render Settings default model & image model selectors: trigger badge stays clean ("OpenAI Codex"),
	// dropdown group headers show disambiguated account identity, and Codex OAuth is excluded from image-gen options.
	app, _ := newTestApp(t)
	app.settings.providers = list
	app.settings.defaultModel = "one\x00shared"
	app.settings.defaultImageModel = "one\x00img-shared"
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Padding(24).Gap(16).Children(func() {
			app.renderDefaultModelSetting(c, pal)
			app.renderDefaultImageModelSetting(c, pal)
		})
	}, 960, 720)
	tt.Frame()
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "personal@example.com") || strings.Contains(txt, "work@example.com") {
			t.Fatalf("trigger badge must not show OAuth account info, texts=%v", tt.Texts())
		}
	}
	has(t, tt, "OpenAI Codex")
	has(t, tt, "在下方供应商中配置生图模型")

	click(t, tt, "选择全局默认模型")
	tt.Frame()
	has(t, tt, "OpenAI Codex · personal@example.com")
	has(t, tt, "OpenAI Codex · work@example.com")
	click(t, tt, "选择全局默认模型")
	tt.Frame()
}

func TestSingleOAuthAccountHidesAccountIdentityEverywhere(t *testing.T) {
	list := []provider.ProviderInfo{
		{
			ID:           "codex-main",
			Kind:         provider.ProviderKindCodexOAuth,
			Name:         "OpenAI Codex",
			AccountLabel: "solo@example.com",
			Enabled:      true,
			Configured:   true,
			Model:        "gpt-5.4",
			ImageModels:  []string{"gpt-image-1"},
		},
		// Disabled duplicate OAuth provider must not trigger multi-account disambiguation.
		{
			ID:           "codex-disabled",
			Kind:         provider.ProviderKindCodexOAuth,
			Name:         "OpenAI Codex",
			AccountLabel: "disabled@example.com",
			Enabled:      false,
			Configured:   true,
			Model:        "gpt-5.4",
		},
	}

	for _, opt := range collectDefaultModelOptions(list) {
		if strings.Contains(opt.ProviderName, "solo@example.com") ||
			strings.Contains(opt.BadgeName, "solo@example.com") {
			t.Fatalf("single-account OAuth option leaked account label: %+v", opt)
		}
	}
	for _, opt := range collectDefaultImageModelOptions(list) {
		if strings.Contains(opt.ProviderName, "solo@example.com") || strings.Contains(opt.BadgeName, "solo@example.com") {
			t.Fatalf("single-account OAuth image option leaked account label: %+v", opt)
		}
	}
	for _, opt := range modelOptions(list) {
		if strings.Contains(opt.Group, "solo@example.com") ||
			strings.Contains(opt.Label, "solo@example.com") {
			t.Fatalf("single-account modelOptions leaked account label: %+v", opt)
		}
	}

	app, _ := newTestApp(t)
	app.settings.providers = list
	app.settings.defaultModel = "codex-main\x00gpt-5.4"
	app.settings.defaultImageModel = "codex-main\x00gpt-image-1"
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Padding(24).Gap(16).Children(func() {
			app.renderDefaultModelSetting(c, pal)
			app.renderDefaultImageModelSetting(c, pal)
		})
	}, 960, 720)
	tt.Frame()
	click(t, tt, "选择全局默认模型")
	tt.Frame()
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "solo@example.com") || strings.Contains(txt, "octocat") {
			t.Fatalf("single OAuth account leaked account info in default model selector: %v", tt.Texts())
		}
	}
	click(t, tt, "选择全局默认模型")
	tt.Frame()
	click(t, tt, "选择默认生图模型")
	tt.Frame()
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "solo@example.com") || strings.Contains(txt, "octocat") {
			t.Fatalf("single OAuth account leaked account info in image model selector: %v", tt.Texts())
		}
	}
}

func TestSettingsAppearanceRemovesUIScaleResetButton(t *testing.T) {
	app, _ := newTestApp(t)
	app.setUIZoom(1.10)

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsAppearance(c, pal)
		})
	}, 960, 720)
	tt.Frame()

	has(t, tt, "界面缩放")
	has(t, tt, "110%")
	if tt.HasText("重置") {
		t.Fatalf("expected UI scale reset button to be removed from settingsAppearance, texts=%v", tt.Texts())
	}
}

func TestSettingsEnginesStrictBucketsTwoLayerSummaryAndOrphanedAdapter(t *testing.T) {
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
	app.settings.acpQueueSubscribed = true
	app.settings.engines = []acphost.EngineInfo{
		{
			ID:           "codex",
			Label:        "Codex",
			Kind:         "acp",
			Enabled:      true,
			Available:    true,
			Path:         `C:\Users\me\AppData\Roaming\npm\codex-acp.cmd`,
			SupportsACP:  true,
			SupportsTUI:  true,
			CLIInstalled: true,
			CLIPath:      `C:\Users\me\AppData\Roaming\npm\codex.cmd`,
			CLIVersion:   "2.1.7",
			ACPMode:      acphost.ACPModeAdapter,
			ACPInstalled: true,
			ACPPath:      `C:\Users\me\AppData\Roaming\npm\codex-acp.cmd`,
			ACPVersion:   "0.118.1",
			Version:      "2.1.7",
		},
		{
			ID:           "omp",
			Label:        "Oh My Pi",
			Kind:         "acp",
			Enabled:      true,
			Available:    true,
			Path:         `C:\omp\omp.exe`,
			LaunchArgs:   []string{"acp"},
			SupportsACP:  true,
			SupportsTUI:  true,
			CLIInstalled: true,
			CLIPath:      `C:\omp\omp.exe`,
			CLIVersion:   "19.4.9",
			ACPMode:      acphost.ACPModeBuiltin,
			ACPInstalled: true,
			ACPPath:      `C:\omp\omp.exe`,
			ACPVersion:   "19.4.9",
			Version:      "19.4.9",
		},
		{
			ID:              "pi",
			Label:           "Pi",
			Kind:            "interactive",
			Enabled:         false, // stale disabled flag must not put Pi in 已安装
			Available:       false,
			ACPMode:         acphost.ACPModeAdapter,
			ACPInstalled:    true,
			ACPPath:         `C:\Users\me\AppData\Roaming\npm\pi-acp.cmd`,
			ACPVersion:      "0.0.35",
			AdapterOrphaned: true,
			CanInstall:      true,
		},
		{
			ID:          "qodercn",
			Label:       "QoderCN",
			Kind:        "interactive",
			Enabled:     false,
			Available:   false,
			HasOverride: true, // broken override must NOT put QoderCN in 已安装
		},
	}
	app.settings.acpManaged = map[string]bool{
		"uninstall:pi":                         true,
		"plan:pi:执行命令：npm uninstall -g pi-acp": true,
		"scope:pi:adapter":                     true,
	}

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsEngines(c, pal)
		})
	}, 1000, 1200)
	tt.Frame()

	// Strict bucket counts: only codex & omp are Available (2 installed, 2 uninstalled).
	has(t, tt, "已安装 · 2")
	has(t, tt, "未安装 · 2")

	// Two-layer labeled versions and crisp capability badges shown; raw .cmd path hidden from primary subtitle.
	has(t, tt, "Agent v2.1.7")
	has(t, tt, "ACP v0.118.1")
	has(t, tt, "Agent v19.4.9")
	has(t, tt, "内置 ACP")
	if tt.HasText("Agent v19.4.9 · 内置 ACP") {
		t.Fatalf("built-in ACP engine must render uniform 2-line version layout, texts=%v", tt.Texts())
	}
	has(t, tt, "对话")
	has(t, tt, "终端")
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, `codex-acp.cmd`) || strings.Contains(txt, `omp.exe`) {
			t.Fatalf("raw executable path leaked into primary engine row text: %q", txt)
		}
	}

	// AdapterOnly (orphaned adapter) offers BOTH 安装主程序 and 清理适配器; broken override shows calm badges in 未安装 (no 已停用).
	has(t, tt, "缺少主程序")
	has(t, tt, "安装主程序")
	has(t, tt, "清理适配器")
	has(t, tt, "配置失效")
	has(t, tt, "恢复默认")
	if tt.HasText("已停用") {
		t.Fatalf("uninstalled engines with stale disabled flag must not show 已停用 badge: %v", tt.Texts())
	}

	// Clicking 清理适配器 opens adapter uninstall confirmation dialog.
	click(t, tt, "清理适配器")
	if app.settings.confirm != "uninstall-acp" || app.settings.confirmID != "pi" || app.settings.confirmScope != "adapter" {
		t.Fatalf("unexpected cleanup confirm state: confirm=%q id=%q scope=%q", app.settings.confirm, app.settings.confirmID, app.settings.confirmScope)
	}
}
