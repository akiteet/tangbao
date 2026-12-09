package nativeui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/adeview"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/group"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

func setupTestBotBaozi(t *testing.T, dir string) string {
	t.Helper()
	if err := tangma.EnsureDefaultBaozi(dir); err != nil {
		t.Fatal(err)
	}
	tabID, err := tangma.MainTabID("tangbao")
	if err != nil {
		t.Fatal(err)
	}
	return tabID
}

func emitADECardEvent(bus *EventBus, snap adeview.ADECardSnapshot) {
	raw, _ := json.Marshal(snap)
	ev := events.Runtime(events.ADECardUpdated{
		CardID:       snap.CardID,
		TaskID:       snap.TaskID,
		SessionID:    snap.SessionID,
		Version:      snap.Version,
		State:        string(snap.State),
		SnapshotJSON: string(raw),
	})
	ev.SessionID = events.ADECardSessionNamespace
	bus.Emit(ev)
}

func TestADECardUpdatedNotSwallowedByOnCodeEvent(t *testing.T) {
	dir := t.TempDir()
	tabID := setupTestBotBaozi(t, dir)
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	// Seed a matching code task so onCodeEvent would normally match its SessionID if not guarded.
	app.code.tasks = append(app.code.tasks, codeTask{
		ID:              "task-live-1",
		Title:           "重构路由层",
		TabID:           "sess-live-1",
		ActiveSessionID: "sess-live-1",
		Sessions:        []codedb.TaskSession{{ID: "sess-live-1", TaskID: "task-live-1", Kind: codedb.ChatTab}},
	})

	// Explicit guard check: onCodeEvent MUST return false for EventADECardUpdated even with a known session ID.
	guardedEv := events.Runtime(events.ADECardUpdated{
		CardID:    "task-live-1:sess-live-1",
		TaskID:    "task-live-1",
		SessionID: "sess-live-1",
		Version:   1,
		State:     string(adeview.StateRunning),
	})
	guardedEv.SessionID = "sess-live-1"
	if app.onCodeEvent(guardedEv) {
		t.Fatal("onCodeEvent must explicitly return false for EventADECardUpdated")
	}

	th := app.ensureThread(tabID)
	th.messages = []botMessage{
		{Role: "user", Content: "帮我启动代码任务", MsgID: "u-1"},
		{
			Role:    "assistant",
			Content: "已发起代码任务。",
			MsgID:   "a-1",
			Widgets: []events.WidgetRef{{Kind: events.WidgetKindADETask, TaskID: "task-live-1", SessionID: "sess-live-1"}},
		},
	}

	// Emit v1 running snapshot on ADECardSessionNamespace.
	emitADECardEvent(app.deps.Events, adeview.ADECardSnapshot{
		CardID:       "task-live-1:sess-live-1",
		ProjectID:    "proj-1",
		ProjectName:  "tangbao",
		TaskID:       "task-live-1",
		TaskTitle:    "重构路由层",
		SessionID:    "sess-live-1",
		SessionTitle: "路由改造",
		EngineID:     "codex",
		State:        adeview.StateRunning,
		Version:      1,
		CurrentStep:  "正在修改 router.go",
	})
	tt.Frame()
	findRect(t, tt, "ADE 会话状态卡")
	has(t, tt, "tangbao")
	has(t, tt, "路由改造")
	has(t, tt, "正在修改 router.go")
	rowRect := findRect(t, tt, "打开 ADE 会话 路由改造")
	if rowRect.H > 36 {
		t.Fatalf("expected strictly single-line session row height <= 36, got %+v", rowRect)
	}

	// Emit v2 completed+unread snapshot: shows "待查看".
	emitADECardEvent(app.deps.Events, adeview.ADECardSnapshot{
		CardID:       "task-live-1:sess-live-1",
		ProjectID:    "proj-1",
		ProjectName:  "tangbao",
		TaskID:       "task-live-1",
		TaskTitle:    "重构路由层",
		SessionID:    "sess-live-1",
		SessionTitle: "路由改造",
		EngineID:     "codex",
		State:        adeview.StateCompleted,
		Unread:       true,
		Version:      2,
	})
	tt.Frame()
	has(t, tt, "待查看")

	// Emit v3 completed+read snapshot: disappears from Bot ADE card!
	emitADECardEvent(app.deps.Events, adeview.ADECardSnapshot{
		CardID:       "task-live-1:sess-live-1",
		ProjectID:    "proj-1",
		ProjectName:  "tangbao",
		TaskID:       "task-live-1",
		TaskTitle:    "重构路由层",
		SessionID:    "sess-live-1",
		SessionTitle: "路由改造",
		EngineID:     "codex",
		State:        adeview.StateCompleted,
		Unread:       false,
		Version:      3,
	})
	tt.Frame()
	if _, ok := tt.Find("打开 ADE 会话 路由改造"); ok {
		t.Fatalf("already-viewed session must hide from Bot ADE card; texts=%v", tt.Texts())
	}
}

func TestBotADECardVisibleWhenShowProcessFalse(t *testing.T) {
	dir := t.TempDir()
	tabID := setupTestBotBaozi(t, dir)
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.bot.showProcess = false
	tt.Frame()

	th := app.ensureThread(tabID)
	th.messages = []botMessage{{Role: "user", Content: "请修复构建错误", MsgID: "u-1"}}
	th.running = true
	th.deepActive = true
	th.streamTools = []botToolCall{{ID: "tc-1", Name: "ade_create_task", Status: events.ToolStatusSuccess}}

	ev := events.Runtime(events.WidgetAttached{
		TabID:  tabID,
		MsgID:  "tc-1",
		Widget: events.WidgetRef{Kind: events.WidgetKindADETask, TaskID: "task-sp-1", SessionID: "sess-sp-1"},
	})
	ev.SessionID = tabID
	app.deps.Events.Emit(ev)

	emitADECardEvent(app.deps.Events, adeview.ADECardSnapshot{
		CardID:      "task-sp-1:sess-sp-1",
		ProjectName: "tangbao",
		TaskID:      "task-sp-1",
		SessionID:   "sess-sp-1",
		TaskTitle:   "修复 Windows 编译",
		State:       adeview.StateRunning,
		Version:     1,
		CurrentStep: "正在思考…",
	})
	tt.Frame()

	has(t, tt, "修复 Windows 编译")
	has(t, tt, "思考中")
	if tt.HasText("ade_create_task") {
		t.Fatalf("expected tool calls to remain hidden when showProcess=false; texts=%v", tt.Texts())
	}

	app.finishBotRun(th, string(events.StopReasonStop))
	tt.Frame()
	has(t, tt, "修复 Windows 编译")
}

func TestBotADECardDeduplicationSingleAndGroup(t *testing.T) {
	dir := t.TempDir()
	tabID := setupTestBotBaozi(t, dir)
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	emitADECardEvent(app.deps.Events, adeview.ADECardSnapshot{
		CardID:      "task-dup-1:sess-dup-1",
		ProjectName: "tangbao",
		TaskID:      "task-dup-1",
		SessionID:   "sess-dup-1",
		TaskTitle:   "去重验证任务",
		State:       adeview.StateRunning,
		Version:     1,
		CurrentStep: "正在执行…",
	})

	th := app.ensureThread(tabID)
	th.messages = []botMessage{
		{Role: "user", Content: "启动任务", MsgID: "u-1"},
		{
			Role:    "assistant",
			Content: "第一轮引用",
			MsgID:   "a-1",
			Widgets: []events.WidgetRef{{Kind: events.WidgetKindADETask, TaskID: "task-dup-1", SessionID: "sess-dup-1"}},
		},
		{Role: "user", Content: "再查一下进度", MsgID: "u-2"},
		{
			Role:    "assistant",
			Content: "第二轮再次引用同一任务",
			MsgID:   "a-2",
			Widgets: []events.WidgetRef{{Kind: events.WidgetKindADETask, TaskID: "task-dup-1", SessionID: "sess-dup-1"}},
		},
	}
	tt.Frame()

	cardCount := 0
	anchorCount := 0
	for _, txt := range tt.Texts() {
		if txt == "去重验证任务" {
			cardCount++
		}
		if txt == "↑ 去重验证任务" {
			anchorCount++
		}
	}
	if cardCount != 1 || anchorCount != 1 {
		t.Fatalf("expected 1 inline session row and 1 anchor in single chat, got cardCount=%d anchorCount=%d; texts=%v", cardCount, anchorCount, tt.Texts())
	}

	groupSvc := group.NewService(group.NewStore(dir), nil, nil, func() map[group.BaoziID]string {
		return map[group.BaoziID]string{"tangbao": "糖包"}
	}, group.DefaultConfig())
	app.deps.Groups = groupSvc
	room := group.Group{ID: "g-dedup", Name: "研发群", AdminID: "tangbao", Members: []string{"tangbao"}, CreatedAt: time.Now()}
	if err := groupSvc.Store().Create(room); err != nil {
		t.Fatal(err)
	}
	app.reloadBotGroups()
	app.selectBotGroup(room.ID)
	gth := app.bot.groups.threads[room.ID]
	gth.messages = []group.GroupMessage{
		{
			MsgID:   "gm-1",
			GroupID: room.ID,
			Sender:  "tangbao",
			Role:    "assistant",
			Content: "群聊首次引用",
			Widgets: []events.WidgetRef{{Kind: events.WidgetKindADETask, TaskID: "task-dup-1", SessionID: "sess-dup-1"}},
		},
		{
			MsgID:   "gm-2",
			GroupID: room.ID,
			Sender:  "tangbao",
			Role:    "assistant",
			Content: "群聊第二次引用",
			Widgets: []events.WidgetRef{{Kind: events.WidgetKindADETask, TaskID: "task-dup-1", SessionID: "sess-dup-1"}},
		},
	}
	tt.Frame()

	cardCount = 0
	anchorCount = 0
	for _, txt := range tt.Texts() {
		if txt == "去重验证任务" {
			cardCount++
		}
		if txt == "↑ 去重验证任务" {
			anchorCount++
		}
	}
	if cardCount != 1 || anchorCount != 1 {
		t.Fatalf("expected 1 inline session row and 1 anchor in group chat, got cardCount=%d anchorCount=%d; texts=%v", cardCount, anchorCount, tt.Texts())
	}
}

func TestBotADECardRestartFinalSummaryFallbackAndMarkRead(t *testing.T) {
	dir := t.TempDir()
	tabID := setupTestBotBaozi(t, dir)
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})

	projDir := t.TempDir()
	proj, err := app.deps.CodeHost.OpenProject(context.Background(), projDir)
	if err != nil {
		t.Fatal(err)
	}
	detail, err := app.deps.CodeHost.CreateTask(context.Background(), codehost.CreateTaskReq{
		ProjectID: proj.ID,
		Title:     "重启后可恢复任务",
		EngineID:  "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mark the session unread so it appears as "completed awaiting review" after restart.
	unreadTrue := true
	doneStatus := "completed"
	if _, err := app.deps.CodeHost.UpdateSessionStatus(context.Background(), codehost.UpdateSessionStatusReq{
		SessionID: detail.Task.ActiveSessionID,
		Status:    &doneStatus,
		Unread:    &unreadTrue,
	}); err != nil {
		t.Fatal(err)
	}
	finalSnap := adeview.ADECardSnapshot{
		CardID:        adeview.CardIDFor(detail.Task.ID, detail.Task.ActiveSessionID),
		ProjectID:     proj.ID,
		ProjectName:   proj.Name,
		TaskID:        detail.Task.ID,
		TaskTitle:     "重启后可恢复任务",
		SessionID:     detail.Task.ActiveSessionID,
		EngineID:      "codex",
		State:         adeview.StateCompleted,
		Unread:        true,
		Version:       7,
		LatestExcerpt: "已完成终态摘要落盘，重启可见。",
	}
	rawSummary, err := adeview.MarshalFinalSummary(finalSnap)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.deps.CodeHost.(codehost.TaskSummaryClient).SetTaskFinalSummary(context.Background(), detail.Task.ID, rawSummary); err != nil {
		t.Fatal(err)
	}

	adeSvc := adeview.NewService(adeview.Config{Tasks: app.deps.CodeHost})
	t.Cleanup(adeSvc.Close)
	app.deps.ADEView = adeSvc

	sessPath, err := tangma.SessionPath(dir, tabID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(sessPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := sessionlog.AppendRecord(sessPath, sessionlog.Record{
		Message: agent.Message{Role: "user", Content: "请执行这个任务", MsgID: "u-r1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sessionlog.AppendRecord(sessPath, sessionlog.Record{
		Message: agent.Message{Role: "assistant", Content: "任务已创建。", MsgID: "a-r1"},
		Widgets: []events.WidgetRef{
			{Kind: events.WidgetKindADETask, TaskID: detail.Task.ID, SessionID: detail.Task.ActiveSessionID},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sessionlog.AppendRecord(sessPath, sessionlog.Record{
		ADEAction: &events.ADEActionRecord{
			Actor:  "desktop",
			Kind:   "approve",
			TaskID: detail.Task.ID,
			Brief:  "重启前批准过一次命令",
			At:     time.Now().UnixMilli(),
		},
	}); err != nil {
		t.Fatal(err)
	}

	delete(app.bot.threads, tabID)
	tt.Frame()
	has(t, tt, "重启后可恢复任务")
	has(t, tt, "待查看")
	has(t, tt, "重启前批准过一次命令")

	// Clicking the completed-unread session row switches to ADE, focuses session, and marks it read.
	click(t, tt, "打开 ADE 会话 重启后可恢复任务")
	tt.Frame()
	if app.workspace != cds.WorkspaceCode || app.code.activeTaskID != detail.Task.ID {
		t.Fatalf("expected WorkspaceCode + activeTaskID=%q, got ws=%v task=%q", detail.Task.ID, app.workspace, app.code.activeTaskID)
	}

	// Verify session is marked read in CodeHost and disappears from Bot ADE card upon returning.
	updated, err := app.deps.CodeHost.GetTask(context.Background(), detail.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Sessions) == 0 || updated.Sessions[0].Unread {
		t.Fatalf("expected session Unread=false after clicking from Bot, got %+v", updated.Sessions)
	}
	app.workspace = cds.WorkspaceChat
	tt.Frame()
	if _, ok := tt.Find("打开 ADE 会话 重启后可恢复任务"); ok {
		t.Fatalf("viewed completed session must disappear from Bot ADE card; texts=%v", tt.Texts())
	}
}

func TestSidebarFooterSettingsOnlyAndNoMascotInCodeWorkspace(t *testing.T) {
	dir := t.TempDir()
	setupTestBotBaozi(t, dir)
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	findRect(t, tt, "设置")
	if _, ok := tt.Find("主助手形象"); ok {
		t.Fatal("expected bottom-left Bot mascot hidden in expanded WorkspaceChat")
	}
	if _, ok := tt.Find("主助手 糖包"); ok {
		t.Fatal("expected bottom-left Bot button hidden in expanded WorkspaceChat")
	}

	click(t, tt, "折叠侧栏")
	findRect(t, tt, "设置")
	if _, ok := tt.Find("主助手形象"); ok {
		t.Fatal("expected bottom-left Bot mascot hidden in collapsed WorkspaceChat")
	}

	click(t, tt, "糖码")
	if app.workspace != cds.WorkspaceCode {
		t.Fatal("expected WorkspaceCode")
	}
	findRect(t, tt, "设置")
	if _, ok := tt.Find("主助手形象"); ok {
		t.Fatal("expected ADE desktop-pet completely removed in collapsed WorkspaceCode")
	}

	click(t, tt, "展开侧栏")
	findRect(t, tt, "设置")
	if _, ok := tt.Find("主助手形象"); ok {
		t.Fatal("expected ADE desktop-pet completely removed in expanded WorkspaceCode")
	}
	if _, ok := tt.Find("主助手 糖包"); ok {
		t.Fatal("expected ADE desktop-pet button completely removed in expanded WorkspaceCode")
	}
}

func TestBotComposerADEEntryModelSelectorPopoverAndFiltering(t *testing.T) {
	dir := t.TempDir()
	tabID := setupTestBotBaozi(t, dir)
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})

	// 1. Zero visible ADE sessions: persistent entry is still visible above composer's right edge.
	app.deps.ListADECards = func(_ context.Context, _ bool) ([]adeview.ADECardSnapshot, error) {
		return nil, nil
	}
	tt.Frame()

	entryRect := findRect(t, tt, "ADE 任务入口")
	findRect(t, tt, "ADE 助手形象")
	if entryRect.W < 54 || entryRect.H < 54 {
		t.Fatalf("expected compact frameless desktop-pet ADE entry >= 54x54, got %+v", entryRect)
	}
	inputRect := findRect(t, tt, "输入")
	if entryRect.Y+entryRect.H > inputRect.Y+2 {
		t.Fatalf("expected floating ADE entry perched cleanly above composer input without overlapping, entry=%+v input=%+v", entryRect, inputRect)
	}
	if entryRect.X < inputRect.X+inputRect.W/2 {
		t.Fatalf("expected ADE entry right-aligned on composer top-right edge, entry=%+v input=%+v", entryRect, inputRect)
	}

	// Click entry -> opens Model-Selector-style popover with clean empty state.
	click(t, tt, "ADE 任务入口")
	tt.Frame()
	if !app.bot.ade.panelOpen {
		t.Fatal("expected ADE panel to open on entry click")
	}
	findRect(t, tt, "ADE 任务面板")
	has(t, tt, "暂无进行中或待查看的会话")
	has(t, tt, "打开糖码工作区")

	// Click entry again -> closes popover cleanly.
	click(t, tt, "ADE 任务入口")
	tt.Frame()
	if app.bot.ade.panelOpen {
		t.Fatal("expected clicking ADE entry again to close panel")
	}

	// Esc and outside click both close popover.
	click(t, tt, "ADE 任务入口")
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if app.bot.ade.panelOpen {
		t.Fatal("expected Esc to close ADE panel")
	}

	click(t, tt, "ADE 任务入口")
	tt.Frame()
	tt.ClickAt(12, 12)
	tt.Frame()
	if app.bot.ade.panelOpen {
		t.Fatal("expected outside click to close ADE panel")
	}

	// 2. Multi-project, multi-session projection + strict filtering:
	//    Shows ONLY in-progress and completed-unread sessions, grouped by Project, 1 line per session.
	app.deps.ListADECards = func(_ context.Context, _ bool) ([]adeview.ADECardSnapshot, error) {
		return []adeview.ADECardSnapshot{
			{
				CardID:       "t1:s1",
				ProjectID:    "p-alpha",
				ProjectName:  "Alpha",
				TaskID:       "t1",
				TaskTitle:    "Alpha Workspace",
				SessionID:    "s1",
				SessionTitle: "审批中的会话",
				SessionKind:  codedb.ChatTab,
				EngineID:     "codex",
				State:        adeview.StateWaitingApproval,
				Version:      2,
				UpdatedAt:    200,
				PendingApprovals: []adeview.ADEApprovalBrief{
					{ApprovalID: "ap-d1", TaskID: "t1", SessionID: "s1", ToolName: "bash", Title: "执行脚本"},
				},
			},
			{
				CardID:       "t1:s2",
				ProjectID:    "p-alpha",
				ProjectName:  "Alpha",
				TaskID:       "t1",
				TaskTitle:    "Alpha Workspace",
				SessionID:    "s2",
				SessionTitle: "正在思考的会话",
				SessionKind:  codedb.ChatTab,
				EngineID:     "claude",
				State:        adeview.StateRunning,
				Version:      1,
				UpdatedAt:    300,
				CurrentStep:  "正在思考…",
			},
			{
				CardID:       "t2:s3",
				ProjectID:    "p-beta",
				ProjectName:  "Beta",
				TaskID:       "t2",
				TaskTitle:    "Beta Workspace",
				SessionID:    "s3",
				SessionTitle: "已完成待查看",
				SessionKind:  codedb.ChatTab,
				EngineID:     "gemini",
				State:        adeview.StateCompleted,
				Unread:       true,
				Version:      5,
				UpdatedAt:    150,
			},
			{
				CardID:       "t2:s4",
				ProjectID:    "p-beta",
				ProjectName:  "Beta",
				TaskID:       "t2",
				TaskTitle:    "Beta Workspace",
				SessionID:    "s4",
				SessionTitle: "已读历史会话",
				SessionKind:  codedb.ChatTab,
				EngineID:     "codex",
				State:        adeview.StateCompleted,
				Unread:       false,
				Version:      6,
				UpdatedAt:    999,
			},
			{
				CardID:       "t2:s5",
				ProjectID:    "p-beta",
				ProjectName:  "Beta",
				TaskID:       "t2",
				TaskTitle:    "Beta Workspace",
				SessionID:    "s5",
				SessionTitle: "空闲 Shell",
				SessionKind:  codedb.ShellTab,
				State:        adeview.StateIdle,
				Version:      1,
				UpdatedAt:    999,
			},
		}, nil
	}
	app.bot.ade.cards = nil
	app.bot.ade.cardsLoaded = false
	th := app.ensureThread(tabID)
	th.messages = []botMessage{{Role: "user", Content: "看看会话", MsgID: "u-entry-1"}}
	tt.Frame()

	click(t, tt, "ADE 任务入口")
	tt.Frame()

	// Project headers and visible single-line sessions are present.
	has(t, tt, "Alpha")
	has(t, tt, "Beta")
	has(t, tt, "审批中的会话")
	has(t, tt, "待审批")
	has(t, tt, "正在思考的会话")
	has(t, tt, "思考中")
	has(t, tt, "已完成待查看")
	has(t, tt, "待查看")

	// Idle and already-viewed completed sessions MUST NOT render.
	if tt.HasText("已读历史会话") || tt.HasText("空闲 Shell") {
		t.Fatalf("idle/already-viewed sessions must be excluded; texts=%v", tt.Texts())
	}

	// Verify single-line row height (34px) and priority order inside Alpha (waiting_approval above running).
	rWait := findRect(t, tt, "打开 ADE 会话 审批中的会话")
	rThink := findRect(t, tt, "打开 ADE 会话 正在思考的会话")
	rUnread := findRect(t, tt, "打开 ADE 会话 已完成待查看")
	if rWait.H > 36 || rThink.H > 36 || rUnread.H > 36 {
		t.Fatalf("expected single-line session rows height <= 36, got wait=%+v think=%+v unread=%+v", rWait, rThink, rUnread)
	}
	if rWait.Y > rThink.Y {
		t.Fatalf("expected waiting_approval row above running row: wait=%+v think=%+v", rWait, rThink)
	}
	if rThink.Y > rUnread.Y {
		t.Fatalf("expected Alpha active group above Beta unread group: think=%+v unread=%+v", rThink, rUnread)
	}

	// Clicking completed-unread row marks it read so it disappears when reopening popover.
	click(t, tt, "打开 ADE 会话 已完成待查看")
	tt.Frame()
	if app.workspace != cds.WorkspaceCode || app.bot.ade.panelOpen {
		t.Fatalf("expected navigation to WorkspaceCode and panel closed, ws=%v open=%v", app.workspace, app.bot.ade.panelOpen)
	}
	// Simulate backend returning updated cards where s3 is now Unread=false (as MarkSessionRead did).
	app.deps.ListADECards = func(_ context.Context, _ bool) ([]adeview.ADECardSnapshot, error) {
		return []adeview.ADECardSnapshot{
			{CardID: "t1:s1", ProjectID: "p-alpha", ProjectName: "Alpha", TaskID: "t1", SessionID: "s1", SessionTitle: "审批中的会话", State: adeview.StateWaitingApproval, Version: 2, PendingApprovals: []adeview.ADEApprovalBrief{{ApprovalID: "ap-d1"}}},
			{CardID: "t1:s2", ProjectID: "p-alpha", ProjectName: "Alpha", TaskID: "t1", SessionID: "s2", SessionTitle: "正在思考的会话", State: adeview.StateRunning, Version: 1, CurrentStep: "正在思考…"},
			{CardID: "t2:s3", ProjectID: "p-beta", ProjectName: "Beta", TaskID: "t2", SessionID: "s3", SessionTitle: "已完成待查看", State: adeview.StateCompleted, Unread: false, Version: 6},
		}, nil
	}
	app.workspace = cds.WorkspaceChat
	tt.Frame()
	click(t, tt, "ADE 任务入口")
	tt.Frame()
	if tt.HasText("已完成待查看") || tt.HasText("Beta") {
		t.Fatalf("viewed session and empty project group must disappear from popover; texts=%v", tt.Texts())
	}

	click(t, tt, "ADE 任务入口")
	tt.Frame()

	// 3. Verify persistent composer-top-right entry also renders in group chat.
	app.bot.ade.cards = nil
	app.bot.ade.cardsLoaded = false
	app.deps.ListADECards = func(_ context.Context, _ bool) ([]adeview.ADECardSnapshot, error) {
		return nil, nil
	}
	groupSvc := group.NewService(group.NewStore(dir), nil, nil, func() map[group.BaoziID]string {
		return map[group.BaoziID]string{"tangbao": "糖包"}
	}, group.DefaultConfig())
	app.deps.Groups = groupSvc
	room := group.Group{ID: "g-ade-entry", Name: "ADE 联调群", AdminID: "tangbao", Members: []string{"tangbao"}, CreatedAt: time.Now()}
	if err := groupSvc.Store().Create(room); err != nil {
		t.Fatal(err)
	}
	app.reloadBotGroups()
	app.selectBotGroup(room.ID)
	tt.Frame()

	grpEntryRect := findRect(t, tt, "ADE 任务入口")
	grpInputRect := findRect(t, tt, "输入")
	if grpEntryRect.Y+grpEntryRect.H > grpInputRect.Y+2 {
		t.Fatalf("expected group ADE entry above composer input, entry=%+v input=%+v", grpEntryRect, grpInputRect)
	}
	click(t, tt, "ADE 任务入口")
	tt.Frame()
	has(t, tt, "暂无进行中或待查看的会话")
}

func TestBotADECardClickNavigatesToExactCodeTab(t *testing.T) {
	dir := t.TempDir()
	setupTestBotBaozi(t, dir)
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})

	projADir := t.TempDir()
	projBDir := t.TempDir()
	projA, err := app.deps.CodeHost.OpenProject(context.Background(), projADir)
	if err != nil {
		t.Fatal(err)
	}
	projB, err := app.deps.CodeHost.OpenProject(context.Background(), projBDir)
	if err != nil {
		t.Fatal(err)
	}
	detailA, err := app.deps.CodeHost.CreateTask(context.Background(), codehost.CreateTaskReq{
		ProjectID: projA.ID,
		Title:     "项目A默认任务",
		EngineID:  "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	detailB, err := app.deps.CodeHost.CreateTask(context.Background(), codehost.CreateTaskReq{
		ProjectID: projB.ID,
		Title:     "项目B目标任务",
		EngineID:  "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessB2, err := app.deps.CodeHost.CreateSession(context.Background(), codehost.CreateSessionReq{
		TaskID:   detailB.Task.ID,
		Kind:     codedb.ChatTab,
		Role:     codedb.SessionRoleImplementer,
		EngineID: "codex",
		Title:    "深度排查标签",
	})
	if err != nil {
		t.Fatal(err)
	}

	app.ensureCodeInit()
	app.code.activeProject = projA.RootPath
	app.code.activeTaskID = detailA.Task.ID
	app.workspace = cds.WorkspaceChat

	app.deps.ListADECards = func(_ context.Context, _ bool) ([]adeview.ADECardSnapshot, error) {
		return []adeview.ADECardSnapshot{
			{
				CardID:       adeview.CardIDFor(detailB.Task.ID, sessB2.ID),
				ProjectID:    projB.ID,
				ProjectName:  projB.Name,
				TaskID:       detailB.Task.ID,
				TaskTitle:    "项目B目标任务",
				SessionID:    sessB2.ID,
				SessionTitle: "深度排查标签",
				SessionKind:  codedb.ChatTab,
				EngineID:     "codex",
				State:        adeview.StateRunning,
				Version:      2,
				CurrentStep:  "正在定位并发问题",
			},
		}, nil
	}

	tt.Frame()
	click(t, tt, "ADE 任务入口")
	tt.Frame()
	has(t, tt, "深度排查标签")

	click(t, tt, "打开 ADE 会话 深度排查标签")
	tt.Frame()
	if app.workspace != cds.WorkspaceCode {
		t.Fatalf("expected WorkspaceCode after clicking session row, got %v", app.workspace)
	}
	if app.bot.ade.panelOpen {
		t.Fatal("expected ADE panel to close after jumping to ADE session")
	}
	if !sameCodePath(app.code.activeProject, projB.RootPath) {
		t.Fatalf("expected activeProject=%q, got %q", projB.RootPath, app.code.activeProject)
	}
	if app.code.activeTaskID != detailB.Task.ID {
		t.Fatalf("expected activeTaskID=%q, got %q", detailB.Task.ID, app.code.activeTaskID)
	}
	activeTask := app.activeCodeTask()
	if activeTask == nil || activeTask.ActiveSessionID != sessB2.ID {
		t.Fatalf("expected ActiveSessionID=%q, got task=%+v", sessB2.ID, activeTask)
	}
}
