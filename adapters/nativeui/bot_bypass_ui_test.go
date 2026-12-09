package nativeui

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/group"
	"tangbao/internal/provider"
	"tangbao/internal/tangma"
)

type mockAsideCapableProvider struct {
	blockCh chan struct{}
	onChat  func([]agent.Message)
}

func (m *mockAsideCapableProvider) AsideCapable() bool { return true }

func (m *mockAsideCapableProvider) Complete(ctx context.Context, messages []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	if m.onChat != nil {
		m.onChat(messages)
	}
	if m.blockCh != nil {
		select {
		case <-m.blockCh:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if emit != nil {
		_ = emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"STEER_INJECT","reply":""}`})
	}
	return nil, nil
}

func TestBotBypassSilentSteerInitializationAndExplicitBTW(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	tabID := th.tabID

	gate := make(chan struct{})
	defer close(gate)
	prov := &mockAsideCapableProvider{blockCh: gate}
	if err := app.deps.Tangma.Register(tabID, tangma.StartedSession{
		Agent:      &agent.Session{Tools: &agent.Registry{}, Provider: prov},
		ProviderID: "p1",
		Model:      "m1",
	}); err != nil {
		t.Fatal(err)
	}

	turnStarted := make(chan struct{})
	prov.onChat = func([]agent.Message) {
		select {
		case <-turnStarted:
		default:
			close(turnStarted)
		}
	}
	if !app.sendBotInput(tabID, "开始主任务", &cds.ComposerAttachments{}) {
		t.Fatal("expected sendBotInput to start run")
	}
	select {
	case <-turnStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Deep turn to start")
	}
	if !app.deps.Tangma.SupportsAside(tabID) {
		t.Fatal("expected SupportsAside=true while Deep is running")
	}

	// Normal mid-run steer: starts silent (done=true), zero phantom spinner or ack bubble.
	if !app.steerBotRun(tabID, "顺便改成深色主题", &cds.ComposerAttachments{}) {
		t.Fatal("expected steerBotRun to succeed")
	}
	if len(th.pendingAsides) != 1 {
		t.Fatalf("expected 1 pending aside, got %d", len(th.pendingAsides))
	}
	if !th.pendingAsides[0].done {
		t.Fatal("expected normal mid-run steer pendingAside to initialize with done=true (silent)")
	}
	rows := th.renderRowsFor(false)
	for _, r := range rows {
		if r.kind == botRowAsideReply {
			t.Fatalf("expected NO botRowAsideReply for silent mid-run steer, got rows=%+v", rows)
		}
	}

	// Explicit /btw: starts with done=false so streaming reply row appears immediately.
	if !app.steerBotRun(tabID, "/btw 现在进行到哪一步了", &cds.ComposerAttachments{}) {
		t.Fatal("expected /btw steerBotRun to succeed")
	}
	if len(th.pendingAsides) != 2 {
		t.Fatalf("expected 2 pending asides, got %d", len(th.pendingAsides))
	}
	if th.pendingAsides[1].done {
		t.Fatal("expected explicit /btw pendingAside to initialize with done=false")
	}
	rows = th.renderRowsFor(false)
	foundStreamingAside := false
	for _, r := range rows {
		if r.kind == botRowAsideReply && r.asideIdx == 1 && r.streaming {
			foundStreamingAside = true
		}
	}
	if !foundStreamingAside {
		t.Fatalf("expected streaming botRowAsideReply for explicit /btw, got rows=%+v", rows)
	}
}

func TestBotBypassRenderRowsSuppressesEmptyDeepAboveAsideReply(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.bot.showProcess = false
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	th.messages = []botMessage{{Role: "user", Content: "帮我调研一下方案", MsgID: "u-1"}}
	th.running = true
	th.deepActive = true
	th.streamLane = events.LaneDeep
	// Reasoning exists, but with showProcess=false Deep has zero visible content.
	th.streamReasoning = "internal deep reasoning"
	th.pendingAsides = []botPendingAside{{
		userMsg: botMessage{Role: "user", Content: "/btw 现在进度怎样", MsgID: "u-btw-1", Lane: events.LaneReflex},
		reply:   "目前正在整理资料。",
		replyID: "a-btw-1",
		done:    true,
	}}

	rows := th.renderRowsFor(false)
	for _, r := range rows {
		if r.kind == botRowAssistantTurn {
			t.Fatalf("expected empty Deep row to be omitted above completed ANSWER_READONLY aside, got rows=%+v", rows)
		}
	}
	tt.Frame()
	has(t, tt, "目前正在整理资料。")
	// The transcript must not show a frozen "正在输入…" bubble above the aside reply.
	// Note: topbar still shows "正在输入…", so verify there is at most one occurrence (topbar only).
	typingCount := 0
	for _, txt := range tt.Texts() {
		if strings.TrimSpace(txt) == "正在输入…" {
			typingCount++
		}
	}
	if typingCount > 1 {
		t.Fatalf("expected no frozen '正在输入…' bubble in transcript above aside reply, found %d occurrences in %v", typingCount, tt.Texts())
	}

	// With showProcess=true and literally zero Deep content, empty Deep row is still suppressed.
	th.streamReasoning = ""
	if rows := th.renderRowsFor(true); len(rows) != 3 || rows[1].kind != botRowAsideUser || rows[2].kind != botRowAsideReply {
		t.Fatalf("expected empty Deep row suppressed when showProcess=true and zero process/prose, got %+v", rows)
	}

	// Once Deep produces visible prose, the Deep row appears normally.
	th.streamText = "主任务结果已出"
	rows = th.renderRowsFor(false)
	foundDeep := false
	for _, r := range rows {
		if r.kind == botRowAssistantTurn && r.streaming {
			foundDeep = true
		}
	}
	if !foundDeep {
		t.Fatalf("expected Deep row once prose is non-empty, got %+v", rows)
	}
}

func TestBotBypassTopbarStoppingStatusWithoutProcess(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.bot.showProcess = false
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	th.running = true
	th.stopping = true
	tt.Frame()

	has(t, tt, "正在停止…")
	if tt.HasText("正在输入…") {
		t.Fatalf("expected topbar to show '正在停止…' instead of '正在输入…', texts=%v", tt.Texts())
	}
}

func TestBotBypassRunSteeredStrictMessageIDAndFinishDedup(t *testing.T) {
	app, _ := newTestApp(t)
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	tabID := th.tabID
	th.running = true
	th.deepActive = true
	th.activeRunID = "deep-1"
	th.pendingAsides = []botPendingAside{
		{userMsg: botMessage{Role: "user", Content: "继续", MsgID: "u-first", Lane: events.LaneReflex}, done: true},
		{userMsg: botMessage{Role: "user", Content: "继续", MsgID: "u-second", Lane: events.LaneReflex}, done: true},
	}

	// RunSteered with MessageID="u-second" must match strictly by MessageID, NOT u-first by content!
	app.onBotEvent(events.Event{
		SessionID: tabID,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload: events.RunSteered{
			Mode:      events.SteerInject,
			MessageID: "u-second",
			Text:      "继续",
		},
	})

	if len(th.pendingAsides) != 1 || th.pendingAsides[0].userMsg.MsgID != "u-first" {
		t.Fatalf("expected only u-second to be removed, remaining pendingAsides=%+v", th.pendingAsides)
	}
	if len(th.messages) != 1 || th.messages[0].MsgID != "u-second" {
		t.Fatalf("expected settled message u-second, got %+v", th.messages)
	}

	// Duplicate u-second in pendingAsides must be deduplicated by MsgID in finishBotRun.
	th.pendingAsides = append(th.pendingAsides, botPendingAside{
		userMsg: botMessage{Role: "user", Content: "继续", MsgID: "u-second", Lane: events.LaneReflex},
		done:    true,
	})
	app.finishBotRun(th, string(events.StopReasonStop))

	countSecond := 0
	countFirst := 0
	for _, m := range th.messages {
		if m.Role == "user" && m.MsgID == "u-second" {
			countSecond++
		}
		if m.Role == "user" && m.MsgID == "u-first" {
			countFirst++
		}
	}
	if countSecond != 1 || countFirst != 1 {
		t.Fatalf("expected deduplicated MsgIDs (u-first=1, u-second=1), got first=%d second=%d messages=%+v", countFirst, countSecond, th.messages)
	}
}

func TestBotBypassAsyncTurnEndedFallbackPreservesMsgIDOnInactiveTab(t *testing.T) {
	if !isTurnEndedSteerError(tangma.ErrTurnNotAccepting) {
		t.Fatal("expected isTurnEndedSteerError(tangma.ErrTurnNotAccepting) == true")
	}

	app, _ := newTestApp(t)
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	tab1 := th.tabID

	// Register a mock provider on tab1 to capture the fallback turn's user message.
	sentCh := make(chan agent.Message, 1)
	if err := app.deps.Tangma.Register(tab1, tangma.StartedSession{
		Agent: &agent.Session{
			Tools: &agent.Registry{},
			Provider: mockTurnProvider{onChat: func(msgs []agent.Message) {
				for i := len(msgs) - 1; i >= 0; i-- {
					if msgs[i].Role == "user" {
						select {
						case sentCh <- msgs[i]:
						default:
						}
						break
					}
				}
			}},
		},
		ProviderID: "p1",
		Model:      "m1",
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate tab1 running Deep with a pending aside, then user switches to a different active tab.
	th.running = true
	th.deepActive = true
	th.activeRunID = "deep-1"
	th.pendingAsides = []botPendingAside{{
		userMsg: botMessage{Role: "user", Content: "补充一条要求", MsgID: "u-orig-42", Lane: events.LaneReflex},
		rawText: "补充一条要求",
		done:    true,
	}}
	app.bot.activeTabID = "baozi:tangbao:side-other"

	// Async triage hits turn-end before admitting -> emits aside RunFinished(turn_ended).
	app.onBotEvent(events.Event{
		SessionID:    tab1,
		RunID:        "aside-99",
		Lane:         events.LaneReflex,
		ReplyToMsgID: "u-orig-42",
		Payload: events.RunFinished{
			Status:      events.RunStatusCancelled,
			StopReason:  events.StopReasonAborted,
			ErrorCode:   events.ErrorCodeCancelled,
			Termination: "turn_ended",
		},
	})
	if len(th.pendingAsides) != 0 {
		t.Fatalf("expected turn_ended aside to be removed from pendingAsides, got %+v", th.pendingAsides)
	}

	// Deep finishes -> deferred fallback immediately sends on inactive tab1 with original MsgID!
	app.onBotEvent(events.Event{
		SessionID: tab1,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload:   events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop},
	})

	select {
	case msg := <-sentCh:
		if msg.MsgID != "u-orig-42" {
			t.Fatalf("expected fallback send to preserve original MsgID 'u-orig-42', got %q", msg.MsgID)
		}
		if msg.Content != "补充一条要求" {
			t.Fatalf("expected fallback content '补充一条要求', got %q", msg.Content)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for inactive-tab fallback send (lastError=%q)", th.lastError)
	}
}

func TestBotBypassApprovalCancelledSetsCancelledState(t *testing.T) {
	app, _ := newTestApp(t)
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	tabID := th.tabID

	app.onBotEvent(events.Event{
		SessionID: tabID,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload:   events.ToolStarted{ToolCallID: "tc-1", ToolName: "bash", Status: events.ToolStatusPending},
	})
	app.onBotEvent(events.Event{
		SessionID: tabID,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload:   events.ApprovalRequested{ApprovalID: "ap-1", ToolCallID: "tc-1", ToolName: "bash", Title: "执行命令"},
	})
	app.onBotEvent(events.Event{
		SessionID: tabID,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload: events.ApprovalResolved{
			ApprovalID: "ap-1",
			ToolCallID: "tc-1",
			Status:     events.ApprovalCancelled,
			Reason:     "用户已更新要求，原审批已失效",
		},
	})

	if len(th.liveApprovals) != 1 || th.liveApprovals[0].State != cds.ApprovalCancelled {
		t.Fatalf("expected approval state 'cancelled', got %+v", th.liveApprovals)
	}
	if len(th.streamTools) != 1 || th.streamTools[0].Status != events.ToolStatusCancelled {
		t.Fatalf("expected stream tool status cancelled, got %+v", th.streamTools)
	}
}

func TestBotGroupSteerActiveSpeakerImagesNoToastAndMentionCursor(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var nonAdmin string

	runner := group.TurnRunnerFunc(func(ctx context.Context, req group.TurnRequest, _ func(string)) (group.TurnResult, error) {
		if nonAdmin != "" && req.TargetBaozi == nonAdmin {
			select {
			case <-started:
			default:
				close(started)
			}
			select {
			case <-release:
			case <-ctx.Done():
				return group.TurnResult{}, ctx.Err()
			}
			return group.TurnResult{Content: "member finished"}, nil
		}
		return group.TurnResult{Content: "admin reply"}, nil
	})

	app, tt := setupS3P6Group(t, runner)
	room := createS3P6Group(t, app, tt)
	for _, m := range room.Members {
		if m != room.AdminID {
			nonAdmin = m
			break
		}
	}
	if nonAdmin == "" {
		t.Fatalf("expected a non-admin member in %+v", room.Members)
	}

	// Configure providers: admin model does NOT support images, non-admin speaker DOES support images.
	noImg, yesImg := false, true
	app.bot.providersLoaded = true
	app.bot.providers = []provider.ProviderInfo{{
		ID:         "p1",
		Name:       "Mock",
		Enabled:    true,
		Configured: true,
		Model:      "text-only",
		Models: []provider.ProviderModel{
			{ID: "text-only", Images: &noImg},
			{ID: "vision-pro", Images: &yesImg},
		},
	}}
	for i := range app.bot.baozis {
		if app.bot.baozis[i].Spec.Slug == room.AdminID {
			app.bot.baozis[i].Spec.ProviderID = "p1"
			app.bot.baozis[i].Spec.Model = "text-only"
		} else {
			app.bot.baozis[i].Spec.ProviderID = "p1"
			app.bot.baozis[i].Spec.Model = "vision-pro"
		}
	}

	// Create a valid tiny PNG attachment.
	imgPath := filepath.Join(t.TempDir(), "sample.png")
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgPath, pngBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	th := app.bot.groups.threads[room.ID]
	if th == nil {
		t.Fatal("expected group thread")
	}

	// Start a run addressed to @nonAdmin so nonAdmin becomes ActiveSpeaker(room.ID).
	if !app.sendBotGroup(room, th, "@"+nonAdmin+" 开始工作") {
		t.Fatal("expected initial non-admin group send to start")
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %q to become active speaker", nonAdmin)
	}
	if got := app.deps.Groups.ActiveSpeaker(room.ID); got != nonAdmin {
		t.Fatalf("expected ActiveSpeaker=%q, got %q", nonAdmin, got)
	}

	// Steer without @mention while attaching an image: must check ActiveSpeaker (vision-pro), NOT AdminID (text-only)!
	app.mu.Lock()
	app.pendingToasts = nil
	app.mu.Unlock()
	th.attachments.AddPaths(imgPath)
	if !app.sendBotGroup(room, th, "看这张图") {
		t.Fatalf("expected un-mentioned group steer with image to succeed for vision-capable ActiveSpeaker, err=%q", th.attachments.Error)
	}
	app.mu.Lock()
	toasts := append([]string(nil), app.pendingToasts...)
	app.mu.Unlock()
	for _, msg := range toasts {
		if strings.Contains(msg, "已插话补充给群内成员") {
			t.Fatalf("expected noisy steer toast to be removed, got toasts=%v", toasts)
		}
	}
	close(release)
	if th.runDone != nil {
		select {
		case <-th.runDone:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for group run to finish")
		}
	}
	app.drainBotUI()
	tt.Frame()

	// Verify @mention Tab completion puts caret at the end so subsequent typing appends after "@<name> ".
	click(t, tt, "输入")
	tt.Type("@")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if !strings.HasPrefix(th.draft, "@") || !strings.HasSuffix(th.draft, " ") {
		t.Fatalf("expected @mention Tab completion to end with space, got %q", th.draft)
	}
	beforeType := th.draft
	tt.Type("hi")
	tt.Frame()
	if th.draft != beforeType+"hi" {
		t.Fatalf("expected caret at end after @mention Tab completion, got %q want %q", th.draft, beforeType+"hi")
	}
}

func TestBotModelCapsuleOmitsOAuthAccountLabel(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.bot.providersLoaded = true
	app.bot.providers = []provider.ProviderInfo{
		{
			ID:           "codex-1",
			Kind:         provider.ProviderKindCodexOAuth,
			Name:         "OpenAI Codex",
			AccountLabel: "personal@example.com",
			Enabled:      true,
			Configured:   true,
			Model:        "gpt-5",
			Models:       []provider.ProviderModel{{ID: "gpt-5"}},
		},
		{
			ID:           "codex-2",
			Kind:         provider.ProviderKindCodexOAuth,
			Name:         "OpenAI Codex",
			AccountLabel: "work@example.com",
			Enabled:      true,
			Configured:   true,
			Model:        "gpt-5",
			Models:       []provider.ProviderModel{{ID: "gpt-5"}},
		},
	}
	for i := range app.bot.baozis {
		if app.bot.baozis[i].Spec.Slug == app.bot.activeBaozi {
			app.bot.baozis[i].Spec.ProviderID = "codex-1"
			app.bot.baozis[i].Spec.Model = "gpt-5"
		}
	}
	tt.Frame()

	has(t, tt, "gpt-5")
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "personal@example.com") || strings.Contains(txt, "work@example.com") || strings.Contains(txt, "codex-1") {
			t.Fatalf("expected model capsule to omit OAuth account label/provider ID, got text %q in %v", txt, tt.Texts())
		}
	}
}

func TestMarkdownFileSchemeAndWindowsPathResolution(t *testing.T) {
	if runtime.GOOS == "windows" {
		want := `C:\Users\tester\.answer-me-with-html\pages\p.html`
		for _, raw := range []string{
			`file://C:\Users\tester\.answer-me-with-html\pages\p.html`,
			`file:///C:\Users\tester\.answer-me-with-html\pages\p.html`,
			`FILE://C:\Users\tester\.answer-me-with-html\pages\p.html`,
			`file:///C:/Users/18860/.answer-me-with-html/pages/p.html`,
		} {
			got, ok := parseFileSchemePath(raw)
			if !ok || got != want {
				t.Fatalf("parseFileSchemePath(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
			}
		}
		if _, ok := parseFileSchemePath(want); ok {
			t.Fatalf("expected plain Windows path %q not to match file: scheme", want)
		}
	}

	app, _ := newTestApp(t)
	dir := t.TempDir()
	pageDir := filepath.Join(dir, ".answer-me-with-html", "pages")
	if err := os.MkdirAll(pageDir, 0755); err != nil {
		t.Fatal(err)
	}
	pagePath := filepath.Join(pageDir, "p.html")
	if err := os.WriteFile(pagePath, []byte("<html>ok</html>"), 0600); err != nil {
		t.Fatal(err)
	}

	// Plain absolute path
	if resolved, ok := app.resolveMarkdownFileTarget(pagePath); !ok || resolved != filepath.Clean(pagePath) {
		t.Fatalf("resolveMarkdownFileTarget(%q) = (%q, %v), want (%q, true)", pagePath, resolved, ok, filepath.Clean(pagePath))
	}
	// file:// URL with Windows backslashes (file://C:\...\p.html)
	fileURLBackslash := "file://" + pagePath
	if resolved, ok := app.resolveMarkdownFileTarget(fileURLBackslash); !ok || resolved != filepath.Clean(pagePath) {
		t.Fatalf("resolveMarkdownFileTarget(%q) = (%q, %v), want (%q, true)", fileURLBackslash, resolved, ok, filepath.Clean(pagePath))
	}
	// file:/// URL with backslashes
	fileURLTriple := "file:///" + pagePath
	if resolved, ok := app.resolveMarkdownFileTarget(fileURLTriple); !ok || resolved != filepath.Clean(pagePath) {
		t.Fatalf("resolveMarkdownFileTarget(%q) = (%q, %v), want (%q, true)", fileURLTriple, resolved, ok, filepath.Clean(pagePath))
	}
}

func TestWriteFileAtomic0600ClearsDisabledSkillsAndPreservesUnknownFrontmatter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "persona.md")
	initial := strings.Join([]string{
		"---",
		"custom_note: \"keep-me\"",
		"name: \"测试包子\"",
		"reasoning_effort: \"high\"",
		"permission_mode: ask",
		"disabled_skills:",
		"  - \"code-review\"",
		"---",
		"hello persona",
		"",
	}, "\n")
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}

	updatedSpec := tangma.BaoziSpec{
		Slug:    "test-baozi",
		Name:    "测试包子",
		Persona: "hello persona\n",
		// DisabledSkills and ReasoningEffort intentionally cleared.
	}
	serialized, err := serializeBaoziPersona(updatedSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic0600(path, []byte(serialized)); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, `custom_note: "keep-me"`) {
		t.Fatalf("expected unknown frontmatter key to be preserved, got:\n%s", content)
	}
	for _, forbidden := range []string{"disabled_skills:", "reasoning_effort:"} {
		if strings.Contains(content, forbidden) {
			t.Fatalf("expected cleared frontmatter key %q not to resurrect on disk, got:\n%s", forbidden, content)
		}
	}
	reloaded, err := tangma.LoadBaoziSpec("test-baozi", content)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.DisabledSkills) != 0 || reloaded.ReasoningEffort != "" {
		t.Fatalf("expected reloaded spec to have cleared skills/effort, got %+v", reloaded)
	}
}
