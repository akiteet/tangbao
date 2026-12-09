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

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/acphost"
	"tangbao/internal/group"
	"tangbao/internal/provider"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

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
			return nil, errors.New("provider HTTP 400: invalid request")
		}
	}
	return nil, emit(agent.Frame{Type: agent.FrameDelta, Text: "ok"})
}

func TestS3P6ComposerRejectedImageDoesNotPoisonNextTurn(t *testing.T) {
	p := &s3p6ImageRejectingProvider{}
	s := &agent.Session{Provider: p, Tools: &agent.Registry{}}
	emit := func(agent.Frame) error { return nil }
	ctx := context.Background()
	if err := s.RunWithImages(ctx, "", []string{"data:image/png;base64,Zm9v"}, emit); err == nil || !strings.Contains(err.Error(), "移除图片") {
		t.Fatalf("image rejection did not self-heal: %v", err)
	}
	if err := s.Run(ctx, "纯文本", emit); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 2 || len(p.requests[1][0].Images) != 0 || p.requests[1][0].Content != agent.ImagePlaceholder {
		t.Fatalf("next turn sent invalid history: %+v", p.requests)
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
	if err := tangma.EnsureDefaultBaozi(dir); err != nil {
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
	waitS3P6Group(t, tt, func() bool { return thread.turnDone == nil })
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
	if err := tangma.EnsureDefaultBaozi(dir); err != nil {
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
	has(t, tt, "移除引用")

	// Type reply and click send.
	click(t, tt, "输入")
	tt.Type("同意并继续")
	click(t, tt, "发送")
	waitS3P6Group(t, tt, func() bool { return th.turnDone == nil })
	tt.Frame()

	if len(th.quotes) != 0 {
		t.Fatalf("expected composer quotes cleared after send, got %+v", th.quotes)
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

	// Verify UserBubbleWidth renders quote-only and multi-quote messages cleanly without raw '>'.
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
}

func TestSentAttachmentsSurviveHistoryReload(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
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

	// 2. Group session persistence & reload.
	room := createS3P6Group(t, app, tt)
	if err := app.deps.Groups.Store().AppendMessage(group.GroupMessage{
		GroupID:     room.ID,
		MsgID:       "g-att",
		Role:        "user",
		Sender:      "user",
		Content:     "附带图片和文档",
		Attachments: msg.Attachments,
	}); err != nil {
		t.Fatal(err)
	}
	delete(app.bot.groups.threads, room.ID)
	app.selectBotGroup(room.ID)
	tt.Frame()
	if _, ok := tt.Find("预览图片 1"); !ok {
		t.Fatalf("reloaded group image thumbnail missing: %v", tt.Texts())
	}
	has(t, tt, "spec.txt")
}
