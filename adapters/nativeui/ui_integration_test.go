package nativeui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/resources"
	"tangbao/internal/tangma"
)

func TestBotBypassRunSteeredPreservesAsideConfirmationAndIgnoresAsideReasoning(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}
	tabID := th.tabID

	// Start main Deep run and stream initial output.
	app.onBotEvent(events.Event{
		SessionID: tabID,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload:   events.RunStarted{Model: "mock-model"},
	})
	app.onBotEvent(events.Event{
		SessionID: tabID,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload:   events.TextDelta{Text: "正在分析主任务…", MessageID: "m-deep-1"},
	})

	// User sends a mid-turn follow-up while Deep is running (starts silent: done=true).
	th.pendingAsides = append(th.pendingAsides, botPendingAside{
		userMsg: botMessage{
			Role:    "user",
			Content: "顺便改用 Go 1.24",
			MsgID:   "u-aside-1",
			Lane:    events.LaneReflex,
		},
		done: true,
	})
	if rows := th.renderRowsFor(false); len(rows) != 2 || rows[1].kind != botRowAsideUser {
		t.Fatalf("expected silent pending aside without phantom reply spinner, got %+v", rows)
	}

	// Aside run starts (transitions done=false), emits reasoning (must be ignored by Deep UI!), streams confirmation, and finishes.
	app.onBotEvent(events.Event{
		SessionID:    tabID,
		RunID:        "aside-1",
		Lane:         events.LaneReflex,
		ReplyToMsgID: "u-aside-1",
		Payload:      events.RunStarted{Model: "mock-model"},
	})
	if th.pendingAsides[0].done {
		t.Fatal("expected aside RunStarted to mark pending aside as streaming (done=false)")
	}
	app.onBotEvent(events.Event{
		SessionID:    tabID,
		RunID:        "aside-1",
		Lane:         events.LaneReflex,
		ReplyToMsgID: "u-aside-1",
		Payload:      events.ReasoningDelta{Text: "aside internal thought must not leak", MessageID: "r-aside-1"},
	})
	if th.streamReasoning != "" {
		t.Fatalf("expected aside ReasoningDelta to be ignored, got %q", th.streamReasoning)
	}
	app.onBotEvent(events.Event{
		SessionID:    tabID,
		RunID:        "aside-1",
		Lane:         events.LaneReflex,
		ReplyToMsgID: "u-aside-1",
		Payload:      events.TextDelta{Text: "收到，正在切换方向处理", MessageID: "m-aside-1"},
	})
	app.onBotEvent(events.Event{
		SessionID:    tabID,
		RunID:        "aside-1",
		Lane:         events.LaneReflex,
		ReplyToMsgID: "u-aside-1",
		Payload:      events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop},
	})

	// Deep receives RunSteered with SteerPivot and MessageID.
	app.onBotEvent(events.Event{
		SessionID: tabID,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload: events.RunSteered{
			Mode:      events.SteerPivot,
			MessageID: "u-aside-1",
			Text:      "顺便改用 Go 1.24",
		},
	})

	if len(th.pendingAsides) != 0 {
		t.Fatalf("expected pendingAsides to be settled, got %d", len(th.pendingAsides))
	}
	if len(th.messages) != 3 {
		t.Fatalf("expected 3 settled messages (prior Deep, user, Reflex confirmation), got %d: %+v", len(th.messages), th.messages)
	}
	if th.messages[0].Role != "assistant" || th.messages[0].Content != "正在分析主任务…" || th.messages[0].StopReason != string(events.StopReasonAborted) {
		t.Fatalf("unexpected msg[0] (prior Deep): %+v", th.messages[0])
	}
	if th.messages[1].Role != "user" || th.messages[1].MsgID != "u-aside-1" || th.messages[1].Content != "顺便改用 Go 1.24" {
		t.Fatalf("unexpected msg[1] (user): %+v", th.messages[1])
	}
	if th.messages[2].Role != "assistant" || th.messages[2].Lane != events.LaneReflex || th.messages[2].Content != "收到，正在切换方向处理" || th.messages[2].SteerMode != events.SteerPivot {
		t.Fatalf("unexpected msg[2] (settled Reflex confirmation): %+v", th.messages[2])
	}

	// Next Deep output streams cleanly without overwriting the Reflex aside confirmation.
	app.onBotEvent(events.Event{
		SessionID: tabID,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload:   events.TextDelta{Text: "已切换到 Go 1.24 方案", MessageID: "m-deep-2"},
	})
	app.onBotEvent(events.Event{
		SessionID: tabID,
		RunID:     "deep-1",
		Lane:      events.LaneDeep,
		Payload:   events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop},
	})
	tt.Frame()

	has(t, tt, "正在分析主任务…")
	has(t, tt, "顺便改用 Go 1.24")
	has(t, tt, "收到，正在切换方向处理")
	has(t, tt, "已切换主任务方向")
	has(t, tt, "已切换到 Go 1.24 方案")
}

func TestBotInlineSlashSkillComposerSendAndBackspace(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	skillSvc := &resources.Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return map[string]any{}, nil },
	}
	if _, err := skillSvc.SaveSkill("global", "", "code-review", "代码审查技能", "# Review\nInspect carefully.", false); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.deps.Skills = skillSvc
	app.invalidateSkillCaches()
	tt.Frame()
	waitBotCondition(t, tt, func() bool { return !app.bot.skillsLoading && !app.bot.skillsDirty && len(app.bot.cachedSkills) == 1 })

	th := app.activeThread()
	if th == nil {
		t.Fatal("expected active thread")
	}

	// Verify real Bot composer: typing "/code" opens picker, Enter inserts an inline Skill card
	// with caret right after it, typing appends after the card, and Backspace removes the card atomically.
	click(t, tt, "输入")
	tt.Type("/code")
	tt.Frame()
	has(t, tt, "code-review")
	if tt.HasText("/code-review") {
		t.Fatalf("Bot slash picker must strip ugly '/' prefix, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if th.draft != string(botInlineObjectRune) || len(th.inlineTokens) != 1 || th.inlineTokens[0].Kind != botInlineSkill || th.inlineTokens[0].Name != "code-review" {
		t.Fatalf("expected Enter in Bot slash picker to insert inline Skill card, got draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}
	tt.Type("hi")
	tt.Frame()
	if th.draft != string(botInlineObjectRune)+"hi" {
		t.Fatalf("expected caret after inline Skill card on Enter completion, got %q", th.draft)
	}
	tt.Key(0, ui.KeyBackspace)
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if th.draft != string(botInlineObjectRune) || len(th.inlineTokens) != 1 {
		t.Fatalf("expected deleting 'hi' to leave inline Skill card, got draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if th.draft != "" || len(th.inlineTokens) != 0 {
		t.Fatalf("expected Backspace on inline Skill card to clear atomically, got draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}

	// Also verify Tab completion inserts the inline Skill card with caret right after it.
	tt.Type("/code")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if th.draft != string(botInlineObjectRune) || len(th.inlineTokens) != 1 || th.inlineTokens[0].Name != "code-review" {
		t.Fatalf("expected Tab in Bot slash picker to insert inline Skill card, got draft=%q tokens=%+v", th.draft, th.inlineTokens)
	}
	tt.Type("tab")
	tt.Frame()
	if th.draft != string(botInlineObjectRune)+"tab" {
		t.Fatalf("expected caret after inline Skill card on Tab completion, got %q", th.draft)
	}
	th.clearComposerDraft()
	tt.Frame()

	// Verify sendBotInput keeps Content as "/code-review 检查 main.go" and puts load_skill in AttachmentText.
	sentCh := make(chan agent.Message, 1)
	if err := app.deps.Tangma.Register(th.tabID, tangma.StartedSession{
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
	if !app.sendBotInput(th.tabID, "/code-review 检查 main.go", &cds.ComposerAttachments{}) {
		t.Fatal("expected sendBotInput to succeed")
	}
	if len(th.messages) == 0 || th.messages[len(th.messages)-1].Content != "/code-review 检查 main.go" {
		t.Fatalf("expected optimistic user message to keep /code-review display text, got %+v", th.messages)
	}
	var sentMsg agent.Message
	select {
	case sentMsg = <-sentCh:
	case <-time.After(3 * time.Second):
		tt.Frame()
		t.Fatalf("timed out waiting for provider call (lastError=%q, running=%v)", th.lastError, th.running)
	}
	if sentMsg.Content != "/code-review 检查 main.go" {
		t.Fatalf("expected sent Content to stay '/code-review 检查 main.go', got %q", sentMsg.Content)
	}
	if !strings.Contains(sentMsg.AttachmentText, "load_skill") || !strings.Contains(sentMsg.AttachmentText, "code-review") {
		t.Fatalf("expected AttachmentText to carry load_skill instruction, got %q", sentMsg.AttachmentText)
	}
}

type mockTurnProvider struct {
	onChat func([]agent.Message)
}

func (m mockTurnProvider) Complete(_ context.Context, messages []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	if m.onChat != nil {
		m.onChat(messages)
	}
	if emit != nil {
		_ = emit(agent.Frame{Text: "ok"})
	}
	return nil, nil
}

func TestSettingsOpenAndReloadCompanionsInvalidateSkillCaches(t *testing.T) {
	app, _ := newTestApp(t)
	app.settings.pluginSkillsLoaded = true
	app.bot.skillsDirty = false
	app.bot.drawerPluginsDirty = false

	app.SetSettingsOpen(true)
	if app.settings.pluginSkillsLoaded || !app.bot.skillsDirty || !app.bot.drawerPluginsDirty {
		t.Fatalf("expected SetSettingsOpen(true) to invalidate skill caches: loaded=%v skillsDirty=%v drawerDirty=%v",
			app.settings.pluginSkillsLoaded, app.bot.skillsDirty, app.bot.drawerPluginsDirty)
	}

	app.settings.pluginSkillsLoaded = true
	app.bot.skillsDirty = false
	app.bot.drawerPluginsDirty = false

	app.reloadCompanions()
	if app.settings.pluginSkillsLoaded || !app.bot.skillsDirty || !app.bot.drawerPluginsDirty {
		t.Fatalf("expected reloadCompanions() to invalidate skill caches: loaded=%v skillsDirty=%v drawerDirty=%v",
			app.settings.pluginSkillsLoaded, app.bot.skillsDirty, app.bot.drawerPluginsDirty)
	}
}
