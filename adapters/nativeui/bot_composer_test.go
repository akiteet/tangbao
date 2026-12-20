package nativeui

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/acphost"
	"tangbao/internal/provider"
	"tangbao/internal/resources"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

func waitBotCondition(t *testing.T, tt *ui.Tester, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for bot condition")
}

func TestS3P6ComposerPickDropPasteAndRemove(t *testing.T) {
	dir := t.TempDir()
	textPath := filepath.Join(dir, "说明.txt")
	if err := os.WriteFile(textPath, []byte("测试附件"), 0600); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(dir, "large.txt")
	if err := os.WriteFile(filePath, bytes.Repeat([]byte("x"), 256*1024+1), 0600); err != nil {
		t.Fatal(err)
	}
	var clip bytes.Buffer
	if err := png.Encode(&clip, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	pal := cds.LightPalette()
	var draft string
	var attachments cds.ComposerAttachments
	tt := ui.NewTester(func(c *ui.Context) {
		card := cds.ComposerCard(c, pal, cds.RadiusComposer, func() ui.Element {
			cds.ComposerAttachmentBar(c, pal, &attachments)
			services := c.Services()
			input := cds.ComposerInput(c, pal, &draft, "").OnPaste(func(string) bool {
				return attachments.AcceptClipboardImage(services, dir)
			})
			cds.ComposerPickAttachment(c, pal, &attachments, func() ([]string, error) { return []string{textPath}, nil })
			return input
		})
		attachments.AcceptDrop(card)
	}, 700, 300)

	click(t, tt, "添加附件")
	has(t, tt, "说明.txt")
	input := findRect(t, tt, "输入")
	if !tt.DropFiles(input.X+5, input.Y+5, filePath) {
		t.Fatal("composer did not accept a native dropped file")
	}
	has(t, tt, "large.txt")
	click(t, tt, "输入")
	tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, clip.Bytes()))))
	tt.Key(ui.Cmd, ui.KeyV)
	if len(attachments.Files) != 3 || attachments.Files[2].Preview == nil {
		t.Fatalf("clipboard image or thumbnail missing: %+v", attachments.Files)
	}
	if _, err := attachments.Message("", false); err == nil || !strings.Contains(err.Error(), "不支持图像") {
		t.Fatalf("unsupported image was not blocked: %v", err)
	}
	msg, err := attachments.Message("", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Images) != 1 || !strings.HasPrefix(msg.Images[0], "data:image/png;base64,") ||
		len(msg.Attachments) != 3 || len(msg.Attachments[0].SHA256) != 64 ||
		!strings.Contains(msg.ModelText(), "测试附件") || !strings.Contains(msg.ModelText(), "read") ||
		strings.Contains(msg.ModelText(), strings.Repeat("x", 50)) {
		t.Fatalf("unexpected attachment payload: %+v", msg.Attachments)
	}
	journal := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(journal, nil, 0600); err != nil {
		t.Fatal(err)
	}
	msg.Role = "user"
	if err := sessionlog.Append(journal, msg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("base64")) || bytes.Contains(data, []byte("测试附件")) || !bytes.Contains(data, []byte(msg.Attachments[0].SHA256)) {
		t.Fatalf("journal persisted an attachment body or lost the hash: %s", data)
	}
	click(t, tt, "移除附件 large.txt")
	if len(attachments.Files) != 2 {
		t.Fatal("remove did not update the draft")
	}

	// Pasted image renders as a minimalist thumbnail (no filename text) with lightbox preview and top-right delete.
	if tt.HasText("粘贴图片") || tt.HasText(".png") {
		t.Fatalf("pasted image should not show filename text in composer, texts=%v", tt.Texts())
	}
	click(t, tt, "预览图片 1")
	findRect(t, tt, "图片预览")
	findRect(t, tt, "关闭预览")
	// Escape closes lightbox.
	tt.Key(0, ui.KeyEscape)
	if _, ok := tt.Find("图片预览"); ok {
		t.Fatal("Escape did not dismiss image preview lightbox")
	}
	// Reopen and close via close button.
	click(t, tt, "预览图片 1")
	findRect(t, tt, "图片预览")
	click(t, tt, "关闭预览")
	if _, ok := tt.Find("图片预览"); ok {
		t.Fatal("close button did not dismiss image preview lightbox")
	}
	// Clicking top-right remove button removes the image WITHOUT opening the preview lightbox.
	click(t, tt, "移除图片 1")
	if _, ok := tt.Find("图片预览"); ok {
		t.Fatal("clicking top-right remove button must not open preview lightbox")
	}
	if len(attachments.Files) != 1 {
		t.Fatalf("expected pasted image removed, remaining=%+v", attachments.Files)
	}
}

type s3p6ImageRejectingProvider struct {
	requests [][]agent.Message
}

func (p *s3p6ImageRejectingProvider) Complete(_ context.Context, messages []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	p.requests = append(p.requests, messages)
	for _, msg := range messages {
		if len(msg.Images) != 0 {
			return nil, errors.New("provider HTTP 400: this model does not support image inputs")
		}
	}
	return nil, emit(agent.Frame{Type: agent.FrameDelta, Text: "ok"})
}

func TestS3P6ComposerRejectedImageDoesNotPoisonNextTurn(t *testing.T) {
	p := &s3p6ImageRejectingProvider{}
	s := &agent.Session{Provider: p, Tools: &agent.Registry{}}
	var systems []string
	emit := func(f agent.Frame) error {
		if f.Type == agent.FrameSystem {
			systems = append(systems, f.Text)
		}
		return nil
	}
	ctx := context.Background()
	if err := s.RunWithImages(ctx, "", []string{"data:image/png;base64,Zm9v"}, emit); err != nil {
		t.Fatalf("image rejection did not self-heal: %v", err)
	}
	if len(systems) == 0 || !strings.Contains(systems[0], "移除图片") {
		t.Fatalf("expected system notice about image fallback, got %+v", systems)
	}
	if len(p.requests) != 2 || len(p.requests[1][0].Images) != 0 || p.requests[1][0].Content != agent.ImagePlaceholder {
		t.Fatalf("retried request did not strip images cleanly: %+v", p.requests)
	}
	if err := s.Run(ctx, "纯文本", emit); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 4 || len(p.requests[3][0].Images) != 0 {
		t.Fatalf("next turn did not succeed cleanly: %+v", p.requests)
	}
}

type s3p6CaptureAttachmentProvider struct {
	requests chan []agent.Message
}

func (p s3p6CaptureAttachmentProvider) Complete(_ context.Context, messages []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	p.requests <- messages
	return nil, emit(agent.Frame{Type: agent.FrameDelta, Text: "received"})
}

func TestS3P6ComposerBotAndCodeSendThroughNativeRuntime(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestAppInDir(t, dir)
	vision := true
	providers := testProviderService()
	_, err := providers.Upsert(provider.ProviderConfig{
		ID: "vision-provider", Name: "视觉测试", Kind: provider.ProviderKindResponses,
		BaseURL: "https://example.invalid", Enabled: true,
		Models: []provider.ProviderModel{{ID: "image-model", Images: &vision}, {ID: "text-model"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := providers.SetKey("vision-provider", "test-key"); err != nil {
		t.Fatal(err)
	}
	app.deps.Providers = providers
	requests := make(chan []agent.Message, 2)
	capture := s3p6CaptureAttachmentProvider{requests: requests}
	svc := app.deps.Tangma
	svc.Deps.Emit = nil
	svc.Deps.Start = tangma.StartDeps{
		StateDir: dir, SettingsAvailable: true,
		RestoreProvider: func() string { return "vision-provider" },
		Provider: func(string) (tangma.ProviderConfig, error) {
			return tangma.ProviderConfig{Model: "image-model", APIKey: "test-key"}, nil
		},
		ResolveProjectPath:  func(path string) (string, error) { return path, nil },
		ProjectInstructions: func(string) (string, error) { return "", nil },
		GlobalInstructions:  func() (string, error) { return "", nil },
		Resources:           func(string) (any, error) { return nil, nil },
		ComposePrompt:       func(_, _ string, _ []string, _ any) string { return "" },
		Tools:               func(string) (*agent.Registry, error) { return &agent.Registry{}, nil },
		NewProvider:         func(tangma.ProviderConfig, string) agent.Provider { return capture },
	}
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sample.png")
	if err := os.WriteFile(path, imageData.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	files := func() cds.ComposerAttachments {
		return cds.ComposerAttachments{Files: []cds.ComposerAttachment{{Path: path}}}
	}
	check := func(label string) {
		t.Helper()
		select {
		case messages := <-requests:
			last := messages[len(messages)-1]
			if last.Role != "user" || len(last.Images) != 1 || len(last.Attachments) != 1 || last.Attachments[0].Path != path {
				t.Fatalf("%s did not forward the image and attachment metadata: %+v", label, last.Attachments)
			}
		default:
			t.Fatalf("%s did not reach the native provider", label)
		}
	}
	app.refreshProviders()
	thread := app.activeThread()
	thread.attachments = files()
	if !app.sendBotInput(thread.tabID, "", &thread.attachments) {
		t.Fatalf("bot refused the configured vision model: %s", thread.attachments.Error)
	}
	waitBotCondition(t, tt, func() bool { return thread.turnDone == nil })
	if thread.lastError != "" {
		t.Fatal(thread.lastError)
	}
	check("Bot")
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{
		{ID: "native-test", Label: "Native", Kind: "native", Available: true},
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true},
	}
	app.code.activeProject = dir
	app.createCodeTask(dir)
	task := app.activeCodeTask()
	// ACP engines now support forwarding image attachments via SendWithImages without frontend vision rejection.
	if _, err := app.addWorkspaceAgentTab(task, "claude-code"); err != nil {
		t.Fatalf("addWorkspaceAgentTab(acp): %v", err)
	}
	acpSess := app.ensureCodeSession(task.TabID)
	acpSess.attachments = files()
	msg, err := acpSess.attachments.Message("检查截图", true)
	if err != nil || len(msg.Images) != 1 || len(msg.Attachments) != 1 {
		t.Fatalf("ACP attachment encoding failed: err=%v images=%d attachments=%d", err, len(msg.Images), len(msg.Attachments))
	}
	app.sendCodeInput("检查截图", &acpSess.attachments)
	if acpSess.attachments.Error != "" {
		t.Fatalf("ACP engine must allow image attachments cleanly, got error=%q", acpSess.attachments.Error)
	}
}

func TestQuotedMessagePreservedAndRenderedAfterSend(t *testing.T) {
	quotes, body := cds.ParseUserMessageQuotes("> 第一句引用\n> \n> 第二行\n\n> 第二条引用\n\n我的回复内容")
	if len(quotes) != 2 || quotes[0] != "第一句引用\n\n第二行" || quotes[1] != "第二条引用" || body != "我的回复内容" {
		t.Fatalf("ParseUserMessageQuotes mismatch: quotes=%+v body=%q", quotes, body)
	}

	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestAppInDir(t, dir)
	providers := testProviderService()
	if _, err := providers.Upsert(provider.ProviderConfig{
		ID: "p1", Name: "P1", Kind: provider.ProviderKindResponses,
		BaseURL: "https://example.invalid", Enabled: true,
		Models: []provider.ProviderModel{{ID: "m1"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := providers.SetKey("p1", "k1"); err != nil {
		t.Fatal(err)
	}
	app.deps.Providers = providers
	requests := make(chan []agent.Message, 1)
	svc := app.deps.Tangma
	svc.Deps.Emit = nil
	svc.Deps.Start = tangma.StartDeps{
		StateDir: dir, SettingsAvailable: true,
		RestoreProvider: func() string { return "p1" },
		Provider: func(string) (tangma.ProviderConfig, error) {
			return tangma.ProviderConfig{Model: "m1", APIKey: "k1"}, nil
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
	app.refreshProviders()

	th := app.activeThread()
	th.messages = []botMessage{
		{Role: "assistant", MsgID: "a1", Content: "请确认这段关键方案"},
	}
	tt.Frame()

	// Select passage on assistant reply and click floating "引用选中文本" button.
	r := findRect(t, tt, "请确认这段关键方案")
	y := r.Y + r.H/2
	tt.Press(r.X+10, y)
	tt.Move(r.X+120, y)
	tt.Release(r.X+120, y)
	tt.Key(ui.Ctrl, ui.KeyC)
	quoted := tt.Clipboard()
	if quoted == "" {
		t.Fatal("failed to select passage from assistant message")
	}
	for _, txt := range tt.Texts() {
		if txt == "引用" {
			t.Fatalf("floating quote overlay should be icon-only without standalone '引用' text: %v", tt.Texts())
		}
	}
	if qr := findRect(t, tt, "引用选中文本"); qr.W > 32 || qr.H > 32 {
		t.Fatalf("expected compact square quote icon button, got %+v", qr)
	}
	click(t, tt, "引用选中文本")
	tt.Frame()
	if tt.HasText("移除引用") {
		t.Fatalf("old top-docked quote bar must not render in Bot Composer, texts=%v", tt.Texts())
	}
	if len(th.inlineTokens) != 1 || th.inlineTokens[0].Kind != botInlineQuote || th.inlineTokens[0].Text != quoted || !strings.ContainsRune(th.draft, botInlineObjectRune) {
		t.Fatalf("expected inline Quote card in composer stream: draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}

	// Type reply after the inline Quote card and click send.
	tt.Type("同意并继续")
	tt.Frame()
	click(t, tt, "发送")
	waitBotCondition(t, tt, func() bool { return th.turnDone == nil })
	tt.Frame()

	if len(th.inlineTokens) != 0 || th.draft != "" {
		t.Fatalf("expected composer inline tokens and draft cleared after send, got draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}
	// Sent user bubble must render the parsed quoted passage cleanly (without raw '>' prefix) plus body.
	has(t, tt, quoted)
	has(t, tt, "同意并继续")
	if tt.HasText("> " + quoted) {
		t.Fatalf("user bubble rendered raw '>' instead of structured quote block, texts=%v", tt.Texts())
	}
	// Ensure message persisted to provider also preserved quote formatting.
	select {
	case sent := <-requests:
		last := sent[len(sent)-1]
		if last.Content != "> "+quoted+"\n\n同意并继续" {
			t.Fatalf("provider received unexpected content: %q", last.Content)
		}
	default:
		t.Fatal("expected request sent to provider")
	}

	// Verify UserBubbleWidth renders quote-only and multi-quote messages cleanly inline (no raw '>', same line for compact quotes).
	bubbleTT := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Padding(12).Children(func() {
			app.userBubble(c, pal, "> 单独引用一条消息")
			app.userBubble(c, pal, "> 引用A\n\n> 引用B\n\n群聊和ADE共用渲染")
		})
	}, 640, 260)
	has(t, bubbleTT, "单独引用一条消息")
	has(t, bubbleTT, "引用A")
	has(t, bubbleTT, "引用B")
	has(t, bubbleTT, "群聊和ADE共用渲染")
	if bubbleTT.HasText("> 单独引用一条消息") || bubbleTT.HasText("> 引用A") {
		t.Fatalf("expected structured quote rendering without raw '>', texts=%v", bubbleTT.Texts())
	}
	qARect := findRect(t, bubbleTT, "引用A")
	qBRect := findRect(t, bubbleTT, "引用B")
	if qBRect.X <= qARect.X || qBRect.Y != qARect.Y {
		t.Fatalf("expected compact multi-quote items in sent bubble to flow inline on one row: A=%+v B=%+v", qARect, qBRect)
	}

	// Verify draftQuotes renders multiple quotes inline on one compact row without stacked capsule boxes.
	multiQuotes := draftQuotes{"草稿引用一", "草稿引用二"}
	draftTT := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Padding(12).Children(func() {
			multiQuotes.render(c, pal)
		})
	}, 640, 120)
	d1 := findRect(t, draftTT, "草稿引用一")
	d2 := findRect(t, draftTT, "草稿引用二")
	if d2.X <= d1.X || d2.Y != d1.Y {
		t.Fatalf("expected compact draft quotes to flow inline on one row: d1=%+v d2=%+v", d1, d2)
	}
}

func TestSentAttachmentsSurviveHistoryReload(t *testing.T) {
	app, tt := newTestApp(t)
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "shot.png")
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	txtPath := filepath.Join(dir, "spec.txt")
	if err := os.WriteFile(txtPath, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Bot session persistence & reload.
	th := app.activeThread()
	path, err := app.resolveSessionPath(th.tabID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var att cds.ComposerAttachments
	att.AddPaths(imgPath, txtPath)
	msg, err := att.Message("", true)
	if err != nil {
		t.Fatal(err)
	}
	msg.Role = "user"
	msg.MsgID = "u-att"
	if err := sessionlog.Append(path, msg); err != nil {
		t.Fatal(err)
	}
	reloaded := &botThread{tabID: th.tabID}
	app.loadThreadMessages(reloaded)
	if len(reloaded.messages) != 1 || len(reloaded.messages[0].Attachments) != 2 {
		t.Fatalf("bot reload dropped attachments: %+v", reloaded.messages)
	}
	app.bot.threads[th.tabID] = reloaded
	tt.Frame()
	if _, ok := tt.Find("预览图片 1"); !ok {
		t.Fatalf("reloaded bot image thumbnail missing: %v", tt.Texts())
	}
	has(t, tt, "spec.txt")
}

func TestBotComposerInlineCardsSlashPaletteAndRetract(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	skillSvc := &resources.Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return map[string]any{}, nil },
	}
	if _, err := skillSvc.SaveSkill("global", "", "alpha-plan", "规划拆解技能", "# Alpha\nPlan step by step.", false); err != nil {
		t.Fatal(err)
	}
	if _, err := skillSvc.SaveSkill("global", "", "beta-review", "代码审查技能", "# Beta\nReview carefully.", false); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestAppInDir(t, dir)
	app.deps.Skills = skillSvc
	providers := testProviderService()
	if _, err := providers.Upsert(provider.ProviderConfig{
		ID: "p1", Name: "P1", Kind: provider.ProviderKindResponses,
		BaseURL: "https://example.invalid", Enabled: true,
		Models: []provider.ProviderModel{{ID: "m1"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := providers.SetKey("p1", "k1"); err != nil {
		t.Fatal(err)
	}
	app.deps.Providers = providers
	requests := make(chan []agent.Message, 2)
	svc := app.deps.Tangma
	svc.Deps.Emit = nil
	svc.Deps.Start = tangma.StartDeps{
		StateDir: dir, SettingsAvailable: true,
		RestoreProvider: func() string { return "p1" },
		Provider: func(string) (tangma.ProviderConfig, error) {
			return tangma.ProviderConfig{Model: "m1", APIKey: "k1"}, nil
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
	app.refreshProviders()
	app.bot.skillsDirty = true
	tt.Frame()
	waitBotCondition(t, tt, func() bool { return !app.bot.skillsLoading && !app.bot.skillsDirty && len(app.bot.cachedSkills) == 2 })

	// 1. Unit-verify findSlashQueryAtCaret trigger boundaries.
	cases := []struct {
		draft  string
		caret  int
		wantOK bool
		wantQ  string
		wantS  int
	}{
		{"/", 1, true, "", 0},
		{"/alp", 4, true, "alp", 0},
		{"请帮我 /bet", 8, true, "bet", 4},
		{"第一行\n/alp", 8, true, "alp", 4},
		{string(botInlineObjectRune) + "/alp", 5, true, "alp", 1},
		{"https://example.com", 8, false, "", 0},
		{"foo/bar", 7, false, "", 0},
		{"/usr/bin", 8, false, "", 0},
		{"先用 /alp 再说", 7, true, "alp", 3},
	}
	for _, tc := range cases {
		s, e, q, ok := findSlashQueryAtCaret(tc.draft, tc.caret)
		if ok != tc.wantOK || (ok && (q != tc.wantQ || s != tc.wantS || e != tc.caret)) {
			t.Fatalf("findSlashQueryAtCaret(%q, %d) = (%d,%d,%q,%v), want (%d,%d,%q,%v)",
				tc.draft, tc.caret, s, e, q, ok, tc.wantS, tc.caret, tc.wantQ, tc.wantOK)
		}
	}

	th := app.activeThread()
	bz, _ := app.activeCompanionEntry()

	// 2. Insert quote card, type BEFORE and AFTER it, insert second quote, delete first atomically, Undo restores it.
	th.insertInlineToken(0, 0, botInlineToken{Kind: botInlineQuote, Text: "第一段引用"})
	th.pendingCaret = 1
	th.hasPendingCaret = true
	tt.Frame()

	// Move caret left of Quote card and type before it.
	tt.Key(0, ui.KeyLeft)
	tt.Frame()
	tt.Type("前文 ")
	tt.Frame()
	// Move caret right past Quote card and type after it.
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	tt.Type(" 后文")
	tt.Frame()
	wantDraft := "前文 " + string(botInlineObjectRune) + " 后文"
	if th.draft != wantDraft || len(th.inlineTokens) != 1 || th.inlineTokens[0].Text != "第一段引用" {
		t.Fatalf("typing before/after inline Quote failed: draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}

	// Insert second Quote card right at end, then trigger `/` directly after the inline object!
	endIdx := len([]rune(th.draft))
	th.insertInlineToken(endIdx, endIdx, botInlineToken{Kind: botInlineQuote, Text: "第二段引用"})
	th.pendingCaret = endIdx + 1
	th.hasPendingCaret = true
	tt.Frame()

	tt.Type("/alp")
	tt.Frame()
	has(t, tt, "alpha-plan")

	// Select alpha-plan with Tab: replaces ONLY `/alp`, preserving all text and both Quote cards.
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if len(th.inlineTokens) != 3 || th.inlineTokens[0].Text != "第一段引用" || th.inlineTokens[1].Text != "第二段引用" || th.inlineTokens[2].Name != "alpha-plan" {
		t.Fatalf("expected 2 quotes + alpha-plan inline card, got draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}
	if strings.Contains(th.draft, "/alp") {
		t.Fatalf("/alp query was not replaced cleanly: draft=%q", th.draft)
	}

	// Type space + `/bet` and pick beta-review via Enter (second inline skill in same message!).
	tt.Type(" /bet")
	tt.Frame()
	has(t, tt, "beta-review")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(th.inlineTokens) != 4 || th.inlineTokens[3].Name != "beta-review" {
		t.Fatalf("expected 2nd inline skill beta-review, got draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}

	// Delete the 2nd skill with Backspace and verify Undo restores it!
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if len(th.inlineTokens) != 3 {
		t.Fatalf("Backspace should atomically delete inline skill card, got %+v", th.inlineTokens)
	}
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Frame()
	if len(th.inlineTokens) != 4 || th.inlineTokens[3].Name != "beta-review" {
		t.Fatalf("Undo should restore deleted inline skill card, got %+v", th.inlineTokens)
	}

	// Append trailing instruction and send via Enter.
	tt.Type(" 请综合输出")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	waitBotCondition(t, tt, func() bool { return th.turnDone == nil })
	tt.Frame()

	select {
	case sent := <-requests:
		last := sent[len(sent)-1]
		if strings.ContainsRune(last.Content, botInlineObjectRune) {
			t.Fatalf("sent message leaked U+FFFC: %q", last.Content)
		}
		if !strings.HasPrefix(last.Content, "> 第一段引用\n\n> 第二段引用\n\n") {
			t.Fatalf("sent message missing preserved quotes: %q", last.Content)
		}
		if !strings.Contains(last.Content, "前文") || !strings.Contains(last.Content, "后文") || !strings.Contains(last.Content, "请综合输出") {
			t.Fatalf("sent message lost body text: %q", last.Content)
		}
		alphaIdx := strings.Index(last.AttachmentText, "alpha-plan")
		betaIdx := strings.Index(last.AttachmentText, "beta-review")
		if alphaIdx < 0 || betaIdx < 0 || alphaIdx >= betaIdx || !strings.Contains(last.AttachmentText, "load_skill") {
			t.Fatalf("expected ordered multi-skill load_skill instructions in AttachmentText, got %q", last.AttachmentText)
		}
	default:
		t.Fatal("expected request sent to provider")
	}

	// 3. Verify retractBotMessage restores inline quotes & skills cleanly into composer stream.
	if len(th.messages) == 0 || th.messages[0].MsgID == "" {
		t.Fatalf("expected committed user message to retract, got %+v", th.messages)
	}
	app.retractBotMessage(th, th.messages[0].MsgID)
	waitBotCondition(t, tt, func() bool { return !th.retracting && len(th.inlineTokens) >= 2 })
	var restoredQuotes, restoredSkills []string
	for _, tok := range th.inlineTokens {
		if tok.Kind == botInlineQuote {
			restoredQuotes = append(restoredQuotes, tok.Text)
		} else if tok.Kind == botInlineSkill {
			restoredSkills = append(restoredSkills, tok.Name)
		}
	}
	if len(restoredQuotes) != 2 || restoredQuotes[0] != "第一段引用" || restoredQuotes[1] != "第二段引用" {
		t.Fatalf("retract did not restore inline quote cards: quotes=%+v draft=%q", restoredQuotes, th.draft)
	}
	if len(restoredSkills) != 2 || restoredSkills[0] != "alpha-plan" || restoredSkills[1] != "beta-review" {
		t.Fatalf("retract did not restore inline skill cards: skills=%+v draft=%q", restoredSkills, th.draft)
	}
	_ = bz
}

func TestEnsureBotSkillsLoadsAsyncWithoutBlockingUI(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	skillSvc := &resources.Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return map[string]any{}, nil },
	}
	if _, err := skillSvc.SaveSkill("global", "", "async-skill", "异步加载测试", "# Async\nOK", false); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestAppInDir(t, dir)
	app.deps.Skills = skillSvc
	app.bot.skillsDirty = true
	app.bot.skillsCompanion = ""
	app.bot.cachedSkills = nil

	// First call must NOT populate synchronously on the UI thread; it schedules async loading.
	slug := app.bot.companions[0].Spec.Slug
	immediate := app.ensureBotSkills(slug)
	if len(immediate) != 0 || !app.bot.skillsLoading {
		t.Fatalf("ensureBotSkills must load asynchronously off UI thread: immediate=%+v loading=%v", immediate, app.bot.skillsLoading)
	}

	// Next frames drain postBotUI completion and populate cachedSkills.
	waitBotCondition(t, tt, func() bool {
		return !app.bot.skillsLoading && !app.bot.skillsDirty && app.bot.skillsCompanion == slug && len(app.bot.cachedSkills) == 1
	})
	if app.bot.cachedSkills[0].Name != "async-skill" {
		t.Fatalf("unexpected async loaded skill: %+v", app.bot.cachedSkills)
	}
}

func TestBotComposerFocusIMEQuoteTypographyAndNoBoltIcon(t *testing.T) {
	// 1. Verify no production file under adapters/nativeui references the "bolt" icon.
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		norm := filepath.ToSlash(path)
		data, rErr := os.ReadFile(path)
		if rErr != nil {
			return rErr
		}
		if strings.Contains(string(data), `"bolt"`) {
			t.Errorf("unexpected \"bolt\" icon reference in %s", norm)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk adapters/nativeui: %v", err)
	}

	// 2. Verify inline Quote & Skill typography matches TextConversation (14px) and Skill omits any icon slot.
	var quoteMetrics, skillMetrics cds.ComposerInlineCardMetrics
	var text14W, text12W float32
	metricsTT := ui.NewTester(func(c *ui.Context) {
		pal := cds.LightPalette()
		sample := "引用与技能宽度对比"
		text14W, _ = c.MeasureText(0, ui.Span{Text: sample, Font: cds.FontSans, Size: cds.TextConversation, Weight: cds.WeightRegular})
		text12W, _ = c.MeasureText(0, ui.Span{Text: sample, Font: cds.FontSans, Size: cds.TextMicro, Weight: cds.WeightRegular})
		quoteMetrics = cds.MeasureComposerInlineCard(c, pal, cds.ComposerInlineCard{Kind: cds.ComposerInlineQuote, Label: sample}, 320)
		skillMetrics = cds.MeasureComposerInlineCard(c, pal, cds.ComposerInlineCard{Kind: cds.ComposerInlineSkill, Label: sample}, 320)
	}, 480, 120)
	metricsTT.Frame()
	if quoteMetrics.Height+quoteMetrics.Descent < cds.TextConversation+6 {
		t.Fatalf("inline quote card box too short for TextConversation (%v): metrics=%+v", cds.TextConversation, quoteMetrics)
	}
	if quoteMetrics.Width <= text12W+36 {
		t.Fatalf("inline quote card width=%v looks sized for TextMicro (12px=%v) rather than TextConversation (14px=%v)", quoteMetrics.Width, text12W, text14W)
	}
	// Skill pill has no icon slot, so it should be narrower than Quote card for identical text.
	if skillMetrics.Width >= quoteMetrics.Width {
		t.Fatalf("expected icon-free Skill pill (%v) to be narrower than Quote card (%v)", skillMetrics.Width, quoteMetrics.Width)
	}

	// 3. Verify sent bubble quotes and draftQuotes meet readability scale (>= TextConversation line height).
	const sentQuote = "这是一段需要清晰阅读的引用文字"
	bubbleTT := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Padding(12).Children(func() {
			cds.UserBubbleWidth(c, pal, "> "+sentQuote+"\n\n收到", cds.ChatWidthMedium)
		})
	}, 640, 200)
	bubbleTT.Frame()
	if qr := findRect(t, bubbleTT, sentQuote); qr.H < cds.TextConversation*1.25 {
		t.Fatalf("sent bubble quote height=%v too small for TextConversation (%v)", qr.H, cds.TextConversation)
	}

	dq := draftQuotes{sentQuote}
	draftTT := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Padding(12).Children(func() {
			dq.render(c, pal)
		})
	}, 640, 120)
	draftTT.Frame()
	if dr := findRect(t, draftTT, sentQuote); dr.H < cds.TextConversation*1.25 {
		t.Fatalf("draftQuotes text height=%v too small for TextConversation (%v)", dr.H, cds.TextConversation)
	}

	// 4. Verify focus/unfocus, empty-area click, card-padding click, and IME before/between/after preserve inline cards.
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	skillSvc := &resources.Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return map[string]any{}, nil },
	}
	if _, err := skillSvc.SaveSkill("global", "", "alpha-plan", "规划拆解技能", "# Alpha", false); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.deps.Skills = skillSvc
	app.bot.skillsDirty = true
	tt.Frame()
	waitBotCondition(t, tt, func() bool { return !app.bot.skillsLoading && !app.bot.skillsDirty && len(app.bot.cachedSkills) == 1 })

	th := app.activeThread()
	th.insertInlineToken(0, 0, botInlineToken{Kind: botInlineQuote, Text: "关键方案内容"})
	th.insertInlineToken(1, 1, botInlineToken{Kind: botInlineSkill, Name: "alpha-plan", Path: app.bot.cachedSkills[0].Path})
	th.pendingCaret = 2
	th.hasPendingCaret = true
	tt.Frame()

	ir := findRect(t, tt, "输入")
	// Unfocus then click empty area right of inline cards and type.
	tt.Advance(1 * time.Second)
	tt.ClickAt(100, 100)
	tt.Frame()
	tt.Advance(1 * time.Second)
	tt.ClickAt(ir.X+ir.W-40, ir.Y+ir.H/2)
	tt.Frame()
	tt.Type("尾")
	tt.Frame()

	// Unfocus then click ComposerCard padding below input and type.
	tt.Advance(1 * time.Second)
	tt.ClickAt(100, 100)
	tt.Frame()
	tt.Advance(1 * time.Second)
	tt.ClickAt(ir.X+ir.W-40, ir.Y+ir.H+10)
	tt.Frame()
	tt.Type("！")
	tt.Frame()

	// IME composition after, between, and before the inline cards preserves both tokens.
	tt.Compose("ni", 2)
	tt.Frame()
	tt.Type("你")
	tt.Frame()
	tt.Key(0, ui.KeyHome)
	tt.Frame()
	tt.Compose("hao", 3)
	tt.Frame()
	tt.Type("好")
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	tt.Compose("zhong", 5)
	tt.Frame()
	tt.Type("中")
	tt.Frame()

	wantDraft := "好" + string(botInlineObjectRune) + "中" + string(botInlineObjectRune) + "尾！你"
	if th.draft != wantDraft || len(th.inlineTokens) != 2 || th.inlineTokens[0].Kind != botInlineQuote || th.inlineTokens[1].Kind != botInlineSkill {
		t.Fatalf("inline cards lost during focus/IME flow: draft=%q tokens=%+v (want %q)", th.draft, th.inlineTokens, wantDraft)
	}
}

func TestBotComposerClickDirectlyOnInlineQuoteAndSkillCardsPreservesTokens(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	skillSvc := &resources.Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return map[string]any{}, nil },
	}
	if _, err := skillSvc.SaveSkill("global", "", "alpha-plan", "规划拆解技能", "# Alpha", false); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.deps.Skills = skillSvc
	app.bot.skillsDirty = true
	tt.Frame()
	waitBotCondition(t, tt, func() bool { return !app.bot.skillsLoading && !app.bot.skillsDirty && len(app.bot.cachedSkills) == 1 })

	th := app.activeThread()
	skillPath := app.bot.cachedSkills[0].Path

	cases := []struct {
		name  string
		dx    float32
		typed string
	}{
		{name: "click-quote-card-dx40", dx: 40, typed: "你好"},
		{name: "click-quote-card-dx80", dx: 80, typed: "你好"},
		{name: "click-skill-card-dx145", dx: 145, typed: "世界"},
	}

	for _, tc := range cases {
		th.draft = ""
		th.inlineTokens = nil
		th.insertInlineToken(0, 0, botInlineToken{Kind: botInlineQuote, Text: "关键方案内容"})
		th.insertInlineToken(1, 1, botInlineToken{Kind: botInlineSkill, Name: "alpha-plan", Path: skillPath})
		th.pendingCaret = 2
		th.hasPendingCaret = true
		tt.Frame()

		ir := findRect(t, tt, "输入")
		// Unfocus composer, then click directly on the inline card and type.
		tt.Advance(1 * time.Second)
		tt.ClickAt(100, 100)
		tt.Frame()
		tt.Advance(1 * time.Second)
		tt.ClickAt(ir.X+tc.dx, ir.Y+ir.H/2)
		tt.Frame()
		tt.Type(tc.typed)
		tt.Frame()

		if len(th.inlineTokens) != 2 ||
			th.inlineTokens[0].Kind != botInlineQuote || th.inlineTokens[0].Text != "关键方案内容" ||
			th.inlineTokens[1].Kind != botInlineSkill || th.inlineTokens[1].Name != "alpha-plan" ||
			strings.Count(th.draft, string(botInlineObjectRune)) != 2 ||
			!strings.Contains(th.draft, tc.typed) {
			t.Fatalf("%s: clicking directly on inline card lost tokens: draft=%q tokens=%+v", tc.name, th.draft, th.inlineTokens)
		}
	}
}
