package nativeui

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/group"
	"tangbao/internal/provider"
	"tangbao/internal/tangma"
)

func boolPtrVision(v bool) *bool { return &v }

func writeNativeVisionTestPNG(t *testing.T, dir, name string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRenderDefaultVisionModelSettingSelectAndDisable(t *testing.T) {
	list := []provider.ProviderInfo{
		{
			ID:           "codex-1",
			Kind:         provider.ProviderKindCodexOAuth,
			Name:         "OpenAI Codex",
			AccountLabel: "personal@example.com",
			Enabled:      true,
			Configured:   true,
			Models: []provider.ProviderModel{
				{ID: "gpt-4o", Images: boolPtrVision(true)},
				{ID: "o3-text-only", Images: boolPtrVision(false)},
			},
		},
		{
			ID:           "codex-2",
			Kind:         provider.ProviderKindCodexOAuth,
			Name:         "OpenAI Codex",
			AccountLabel: "work@example.com",
			Enabled:      true,
			Configured:   true,
			Models: []provider.ProviderModel{
				{ID: "gpt-5-vision", Images: boolPtrVision(true)},
			},
		},
		{
			ID:         "no-vision",
			Kind:       provider.ProviderKindChatCompletions,
			Name:       "DeepSeek",
			Enabled:    true,
			Configured: true,
			Models: []provider.ProviderModel{
				{ID: "deepseek-chat", Images: boolPtrVision(false)},
				{ID: "deepseek-reasoner"},
			},
		},
	}

	opts := collectDefaultVisionModelOptions(list)
	if len(opts) != 2 || opts[0].ModelID != "gpt-4o" || opts[1].ModelID != "gpt-5-vision" {
		t.Fatalf("expected only Images==true models in vision options, got %+v", opts)
	}

	app, _ := newTestApp(t)
	app.settings.providers = list
	app.bot.providers = list

	// Defaults to unconfigured/disabled.
	if _, _, ok := app.configuredVisionModel(); ok {
		t.Fatal("expected Vision Model to default to unconfigured")
	}

	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Padding(24).Gap(16).Children(func() {
			app.renderDefaultVisionModelSetting(c, pal)
		})
	}, 960, 720)
	tt.Frame()

	has(t, tt, "视觉模型")
	has(t, tt, "未配置（关闭）")

	// Open dropdown: shows disambiguated OAuth headers and only vision-capable models.
	click(t, tt, "选择视觉模型")
	tt.Frame()
	has(t, tt, "OpenAI Codex · personal@example.com")
	has(t, tt, "OpenAI Codex · work@example.com")
	has(t, tt, "gpt-4o")
	has(t, tt, "gpt-5-vision")
	if tt.HasText("o3-text-only") || tt.HasText("deepseek-chat") {
		t.Fatalf("text-only models leaked into vision dropdown: %v", tt.Texts())
	}

	// Select gpt-4o -> persisted under DefaultVisionModelSetting and active immediately.
	click(t, tt, "gpt-4o")
	tt.Frame()
	pid, mid, ok := app.configuredVisionModel()
	if !ok || pid != "codex-1" || mid != "gpt-4o" {
		t.Fatalf("configuredVisionModel after select = (%q, %q, %v)", pid, mid, ok)
	}
	cfg, err := app.deps.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := cfg[provider.DefaultVisionModelSetting].(string); got != "codex-1\x00gpt-4o" {
		t.Fatalf("persisted DefaultVisionModelSetting = %q", got)
	}
	// Trigger badge stays clean without OAuth account label.
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "personal@example.com") {
			t.Fatalf("trigger badge leaked OAuth account label: %v", tt.Texts())
		}
	}

	// Re-open and switch back to "未配置（关闭）".
	click(t, tt, "选择视觉模型")
	tt.Frame()
	click(t, tt, "未配置（关闭）")
	tt.Frame()
	if _, _, ok := app.configuredVisionModel(); ok {
		t.Fatal("expected Vision Model disabled after selecting 未配置（关闭）")
	}
	cfg, _ = app.deps.LoadSettings()
	if got, _ := cfg[provider.DefaultVisionModelSetting].(string); got != "" {
		t.Fatalf("expected cleared setting, got %q", got)
	}
}

func TestRenderDefaultVisionModelSettingEmptyState(t *testing.T) {
	app, _ := newTestApp(t)
	app.settings.providers = []provider.ProviderInfo{
		{
			ID:         "text-only",
			Name:       "TextOnly",
			Enabled:    true,
			Configured: true,
			Models:     []provider.ProviderModel{{ID: "m-text", Images: boolPtrVision(false)}},
		},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Padding(24).Children(func() {
			app.renderDefaultVisionModelSetting(c, pal)
		})
	}, 960, 400)
	tt.Frame()
	has(t, tt, "视觉模型")
	has(t, tt, "在下方供应商中开启模型的视觉能力")
}

func TestComposerGatingSingleChatAndHeterogeneousGroupVisionFallback(t *testing.T) {
	dir := t.TempDir()
	imgPath := writeNativeVisionTestPNG(t, dir, "bug.png")
	if err := tangma.EnsureDefaultBaozi(dir); err != nil {
		t.Fatal(err)
	}
	// Add a second vision-capable Baozi for heterogeneous group testing.
	visionDir := filepath.Join(dir, "baozis", "vision-mate")
	if err := os.MkdirAll(visionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(visionDir, "persona.md"), []byte("---\nname: 视觉搭档\nprovider: p1\nmodel: vision-model\n---\n视觉助手。\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestAppInDir(t, dir)
	providers := testProviderService()
	if _, err := providers.Upsert(provider.ProviderConfig{
		ID: "p1", Name: "P1", Kind: provider.ProviderKindChatCompletions,
		BaseURL: "https://example.invalid/v1", Enabled: true,
		Models: []provider.ProviderModel{
			{ID: "text-model", Images: boolPtrVision(false)},
			{ID: "vision-model", Images: boolPtrVision(true)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := providers.SetKey("p1", "sk-test"); err != nil {
		t.Fatal(err)
	}
	app.deps.Providers = providers

	requests := make(chan []agent.Message, 2)
	svc := app.deps.Tangma
	svc.Deps.Emit = nil
	svc.Deps.Start = tangma.StartDeps{
		StateDir: dir, SettingsAvailable: true,
		ResolveModel: func(pid, model string) (string, string, error) {
			if pid == "" {
				pid = "p1"
			}
			if model == "" {
				model = "text-model"
			}
			return pid, model, nil
		},
		Provider: func(string) (tangma.ProviderConfig, error) {
			return tangma.ProviderConfig{Model: "text-model", APIKey: "sk-test"}, nil
		},
		ResolveProjectPath:  func(path string) (string, error) { return path, nil },
		ProjectInstructions: func(string) (string, error) { return "", nil },
		GlobalInstructions:  func() (string, error) { return "", nil },
		Resources:           func(string) (any, error) { return nil, nil },
		ComposePrompt:       func(_, _ string, _ []string, _ any) string { return "" },
		Tools:               func(string) (*agent.Registry, error) { return &agent.Registry{}, nil },
		NewProvider: func(tangma.ProviderConfig, string) agent.Provider {
			return s3p6CaptureAttachmentProvider{requests: requests}
		},
	}

	var groupInputs []agent.Message
	app.deps.Groups = group.NewService(
		group.NewStore(dir),
		group.TurnRunnerFunc(func(_ context.Context, req group.TurnRequest, _ func(string)) (group.TurnResult, error) {
			groupInputs = append(groupInputs, req.Input)
			return group.TurnResult{Content: "ok", StopReason: "stop"}, nil
		}),
		nil, nil, group.DefaultConfig(),
	)

	app.ensureBotInit()
	app.refreshProviders()
	app.reloadBaozis()
	tt.Frame()

	// 1. Single-chat text-only Baozi WITHOUT Vision Model -> blocked with actionable Settings message.
	th := app.activeThread()
	th.attachments = cds.ComposerAttachments{Files: []cds.ComposerAttachment{{Path: imgPath}}}
	if app.sendBotInput(th.tabID, "帮我看看图", &th.attachments) {
		t.Fatal("expected text-only Baozi without Vision Model to reject image attachment")
	}
	if !strings.Contains(th.attachments.Error, "设置 → 模型与供应商 → 视觉模型") {
		t.Fatalf("expected actionable Vision Model hint, got %q", th.attachments.Error)
	}

	// 2. Enable Vision Model in Settings dynamically -> single-chat text-only Baozi now accepts image,
	// omits raw Images, records Attachment MediaType/SHA256, and surfaces inspect_image hint.
	if err := app.deps.SaveSetting(provider.DefaultVisionModelSetting, "p1\x00vision-model"); err != nil {
		t.Fatal(err)
	}
	th.attachments = cds.ComposerAttachments{Files: []cds.ComposerAttachment{{Path: imgPath}}}
	if !app.sendBotInput(th.tabID, "帮我看看图", &th.attachments) {
		t.Fatalf("expected text-only Baozi with Vision Model to accept image, got err=%q", th.attachments.Error)
	}
	waitS3P6Group(t, tt, func() bool { return th.turnDone == nil })
	select {
	case sent := <-requests:
		last := sent[len(sent)-1]
		if len(last.Images) != 0 {
			t.Fatalf("text-only single chat should not send raw base64 Images, got %d", len(last.Images))
		}
		if len(last.Attachments) != 1 || last.Attachments[0].Path != imgPath || last.Attachments[0].MediaType != "image/png" || len(last.Attachments[0].SHA256) != 64 {
			t.Fatalf("unexpected attachment metadata: %+v", last.Attachments)
		}
		mt := last.ModelText()
		if strings.Count(mt, "inspect_image") != 1 || (!strings.Contains(mt, imgPath) && !strings.Contains(mt, fmt.Sprintf("%q", imgPath))) {
			t.Fatalf("expected single inspect_image guidance in ModelText, got %q", mt)
		}
	default:
		t.Fatal("expected request to reach provider")
	}

	// 3. Heterogeneous Group Chat (RoutingAllMembers: text-only default Baozi + vision-mate).
	room := group.Group{
		ID:          "mixed-room",
		Name:        "混合群",
		AdminID:     tangma.DefaultBaoziSlug,
		Members:     []group.BaoziID{tangma.DefaultBaoziSlug, "vision-mate"},
		RoutingMode: group.RoutingAllMembers,
	}
	if err := app.deps.Groups.Store().Create(room); err != nil {
		t.Fatal(err)
	}
	app.reloadBotGroups()
	app.selectBotGroup(room.ID)
	gth := app.bot.groups.threads[room.ID]

	// 3a. With Vision Model disabled, RoutingAllMembers includes text-only member -> rejected cleanly.
	if err := app.deps.SaveSetting(provider.DefaultVisionModelSetting, ""); err != nil {
		t.Fatal(err)
	}
	gth.attachments = cds.ComposerAttachments{Files: []cds.ComposerAttachment{{Path: imgPath}}}
	if app.sendBotGroup(room, gth, "大家看看截图") {
		t.Fatal("expected heterogeneous RoutingAllMembers group without Vision Model to reject image")
	}
	if !strings.Contains(gth.attachments.Error, "视觉模型") {
		t.Fatalf("expected Vision Model error, got %q", gth.attachments.Error)
	}

	// 3b. With Vision Model enabled, heterogeneous group allows send and carries both native Images (for vision-mate) and Attachments (for text-only member).
	if err := app.deps.SaveSetting(provider.DefaultVisionModelSetting, "p1\x00vision-model"); err != nil {
		t.Fatal(err)
	}
	gth.attachments = cds.ComposerAttachments{Files: []cds.ComposerAttachment{{Path: imgPath}}}
	if !app.sendBotGroup(room, gth, "大家看看截图") {
		t.Fatalf("expected heterogeneous group with Vision Model to allow image, err=%q", gth.attachments.Error)
	}
	waitS3P6Group(t, tt, func() bool { return gth.cancel == nil })
	if len(groupInputs) != 2 {
		t.Fatalf("expected 2 group member turns, got %d", len(groupInputs))
	}
	if len(groupInputs[0].Images) != 1 || len(groupInputs[0].Attachments) != 1 || groupInputs[0].Attachments[0].MediaType != "image/png" {
		t.Fatalf("expected heterogeneous group input to preserve Images and MediaType attachment: %+v", groupInputs[0])
	}
}

func TestSettingsModelsPageRendersVisionModelRow(t *testing.T) {
	app, tt := newTestApp(t)
	providers := testProviderService()
	if _, err := providers.Upsert(provider.ProviderConfig{
		ID: "p1", Name: "P1", Kind: provider.ProviderKindChatCompletions,
		BaseURL: "https://example.invalid/v1", Enabled: true,
		Models: []provider.ProviderModel{
			{ID: "text-model", Images: boolPtrVision(false)},
			{ID: "vision-model", Images: boolPtrVision(true)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := providers.SetKey("p1", "sk-test"); err != nil {
		t.Fatal(err)
	}
	app.deps.Providers = providers
	if err := app.deps.SaveSetting(provider.DefaultVisionModelSetting, "p1\x00vision-model"); err != nil {
		t.Fatal(err)
	}

	click(t, tt, "设置")
	click(t, tt, "模型与供应商")
	tt.Frame()

	has(t, tt, "全局默认模型")
	has(t, tt, "默认生图模型")
	has(t, tt, "视觉模型")
	has(t, tt, "vision-model")
	if app.settingsVision.defaultVisionModel != "p1\x00vision-model" {
		t.Fatalf("expected settingsInitVision to load DefaultVisionModelSetting, got %q", app.settingsVision.defaultVisionModel)
	}
}
