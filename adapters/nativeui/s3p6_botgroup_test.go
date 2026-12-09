package nativeui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/sessionlog"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/internal/group"
	"tangbao/internal/tangma"
)

func setupS3P6Group(t *testing.T, runner group.TurnRunner) (*App, *ui.Tester) {
	t.Helper()
	app, tt := newTestApp(t)
	app.deps.Groups = group.NewService(group.NewStore(app.deps.StateDir), runner, nil, nil, group.DefaultConfig())
	dir := filepath.Join(app.deps.BaoziDir(), "reviewer")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "persona.md"), []byte("---\nname: 研发搭档\n---\n审查记录。\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app.ensureBotInit()
	app.reloadBaozis()
	app.reloadBotGroups()
	tt.Frame()
	return app, tt
}

func createS3P6Group(t *testing.T, app *App, tt *ui.Tester) group.Group {
	t.Helper()
	has(t, tt, "群组")
	click(t, tt, "新建群组")
	tt.Frame()
	if !app.bot.groups.createOpen {
		t.Fatalf("new group control did not open the creation dialog: %+v", findRect(t, tt, "新建群组"))
	}
	click(t, tt, "群组名称")
	tt.Type("联调群")
	click(t, tt, "选择成员 研发搭档")
	click(t, tt, "设为主理 研发搭档")
	click(t, tt, "创建群组")
	room, ok := app.activeBotGroup()
	if !ok || room.Name != "联调群" || room.AdminID != "reviewer" || len(room.Members) != 2 {
		t.Fatalf("unexpected active group: %+v", room)
	}
	has(t, tt, "联调群 · 2 成员")
	return room
}

func waitS3P6Group(t *testing.T, tt *ui.Tester, predicate func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !predicate() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	if !predicate() {
		t.Fatalf("group state did not settle, visible text=%v", tt.Texts())
	}
}

func TestS3P6BotGroupSidebarCreationAndMentions(t *testing.T) {
	app, tt := setupS3P6Group(t, group.TurnRunnerFunc(func(_ context.Context, req group.TurnRequest, _ func(string)) (group.TurnResult, error) {
		text := "接手处理。"
		if req.TargetBaozi == "reviewer" {
			text = "请 @" + tangma.DefaultBaoziSlug + " 接手。"
		}
		return group.TurnResult{Content: text, Reasoning: "检查上下文", StopReason: "stop"}, nil
	}))
	room := createS3P6Group(t, app, tt)
	thread := app.bot.groups.threads[room.ID]

	click(t, tt, "输入")
	tt.Type("@研发")
	has(t, tt, "@提及群成员")
	click(t, tt, "@研发搭档")
	if thread.draft != "@研发搭档 " {
		t.Fatalf("unexpected mention completion %q", thread.draft)
	}
	click(t, tt, "输入")
	tt.Key(0, ui.KeyEnd)
	tt.Type("请审查")
	click(t, tt, "发送")
	waitS3P6Group(t, tt, func() bool { return thread.cancel == nil })
	if len(thread.messages) != 3 || thread.messages[1].Sender != "reviewer" || thread.messages[2].Sender != tangma.DefaultBaoziSlug {
		t.Fatalf("unexpected relay transcript: %+v", thread.messages)
	}
	for _, text := range tt.Texts() {
		if text == "@reviewer" || text == "未产生正文" {
			t.Fatalf("group reply leaked inline sender label or empty placeholder: %v", tt.Texts())
		}
	}
	has(t, tt, "委派 @糖包")
	has(t, tt, "接手处理。")
}

func TestS3P6BotGroupActiveSpeakerAndStopAll(t *testing.T) {
	entered, stopped := make(chan struct{}), make(chan struct{})
	app, tt := setupS3P6Group(t, group.TurnRunnerFunc(func(ctx context.Context, _ group.TurnRequest, delta func(string)) (group.TurnResult, error) {
		close(entered)
		delta("正在检查")
		<-ctx.Done()
		close(stopped)
		return group.TurnResult{}, ctx.Err()
	}))
	room := createS3P6Group(t, app, tt)
	thread := app.bot.groups.threads[room.ID]
	click(t, tt, "输入")
	tt.Type("开始")
	click(t, tt, "发送")
	waitS3P6Group(t, tt, func() bool {
		select {
		case <-entered:
			return tt.HasText("发言中") && thread.stream == "正在检查" && tt.HasText("正在")
		default:
			return false
		}
	})
	click(t, tt, "停止全群")
	waitS3P6Group(t, tt, func() bool { return thread.cancel == nil })
	select {
	case <-stopped:
	default:
		t.Fatal("stop did not cancel the active member")
	}
	if app.deps.Groups.IsRunning(room.ID) || tt.HasText("发言中") || len(thread.messages) != 1 {
		t.Fatalf("cancel left an active speaker or a spurious reply: %+v", thread.messages)
	}
}

func TestGroupComposerKeyboardAndFileDelivery(t *testing.T) {
	requests := make(chan group.TurnRequest, 1)
	app, tt := setupS3P6Group(t, group.TurnRunnerFunc(func(_ context.Context, req group.TurnRequest, _ func(string)) (group.TurnResult, error) {
		requests <- req
		return group.TurnResult{Content: "已读", InputTokens: 100, OutputTokens: 12, Usage: &sessionlog.UsageDetail{CacheRead: 40, ContextUsed: 100, ContextWindow: 4096}}, nil
	}))
	room := createS3P6Group(t, app, tt)
	th := app.bot.groups.threads[room.ID]
	click(t, tt, "输入")
	tt.Type("请检查")
	tt.Key(0, ui.KeyHome)
	tt.Key(0, ui.KeyRight)
	click(t, tt, "提及成员")
	has(t, tt, "@提及群成员")
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	expected := app.groupMemberName(room.Members[1])
	tt.Type("先")
	if want := "请 @" + expected + " 先检查"; th.draft != want {
		t.Fatalf("completion/caret: got %q want %q", th.draft, want)
	}
	if len(th.messages) != 0 {
		t.Fatal("choosing a member sent the draft")
	}
	tt.Key(ui.Ctrl, ui.KeyA)
	tt.Type("@")
	tt.Key(0, ui.KeyEscape)
	if _, ok := tt.Find("@提及群成员"); ok {
		t.Fatal("Escape did not dismiss suggestions")
	}
	tt.Key(ui.Ctrl, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)

	path := filepath.Join(t.TempDir(), "需求.txt")
	if err := os.WriteFile(path, []byte("需求内容 @tangbao"), 0600); err != nil {
		t.Fatal(err)
	}
	app.deps.PickFiles = func() ([]string, error) { return []string{path}, nil }
	tt.Frame()
	click(t, tt, "添加附件")
	has(t, tt, "需求.txt")
	click(t, tt, "发送")
	waitS3P6Group(t, tt, func() bool { return th.cancel == nil && len(th.messages) == 2 })
	req := <-requests
	if req.TargetBaozi != room.AdminID || !strings.Contains(req.Input.ModelText(), "需求内容 @tangbao") || len(req.Input.Attachments) != 1 {
		t.Fatalf("wrong recipient or missing attachment: %+v", req)
	}
	delete(app.bot.groups.threads, room.ID)
	app.selectBotGroup(room.ID)
	tt.Frame()
	has(t, tt, "需求.txt")
	click(t, tt, "上下文用量")
	has(t, tt, "112")
	has(t, tt, "40%")
}

func TestStatsStayInsideWindowAcrossWorkspaces(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
	room := createS3P6Group(t, app, tt)

	// Fresh 0-usage group, fresh 0-usage single session, and Code mode must hide the usage capsule.
	for _, mode := range []string{"group", "single", "code"} {
		app.workspace = cds.WorkspaceChat
		switch mode {
		case "group":
			app.selectBotGroup(room.ID)
		case "single":
			app.selectChat(app.bot.activeTabID)
		case "code":
			app.workspace = cds.WorkspaceCode
		}
		tt.Frame()
		if _, found := tt.Find("上下文用量"); found {
			t.Fatalf("%s with 0 usage must hide 上下文用量 capsule", mode)
		}
	}

	// Once a single session and a group each have real session usage, their capsule stays inside the window.
	app.workspace = cds.WorkspaceChat
	app.selectChat(app.bot.activeTabID)
	usedSingle, win := 12800, 128000
	evSingle := events.Runtime(events.UsageUpdated{InputTokens: 200, OutputTokens: 50, ContextUsed: &usedSingle, ContextWindow: &win})
	evSingle.SessionID = app.bot.activeTabID
	app.onBotEvent(evSingle)

	thGroup := app.bot.groups.threads[room.ID]
	thGroup.recordUsage(group.GroupMessage{
		Role: "assistant", InputTokens: 150, OutputTokens: 50,
		Usage: &sessionlog.UsageDetail{ContextUsed: 25600, ContextWindow: 128000},
	})

	for _, width := range []int{1360, 960, 720, 480} {
		tt.SetSize(width, 820)
		for _, mode := range []string{"group", "single"} {
			app.workspace = cds.WorkspaceChat
			if mode == "group" {
				app.selectBotGroup(room.ID)
			} else {
				app.selectChat(app.bot.activeTabID)
			}
			tt.Frame()
			r := findRect(t, tt, "上下文用量")
			if r.X < 0 || r.W <= 0 || r.X+r.W > float32(width)+1 || r.Y > 160 {
				t.Fatalf("%s %d: 上下文用量 %+v", mode, width, r)
			}
		}
	}
}

func TestTopbarUsageCapsuleScopedPerSessionAndHiddenInFreshAndCode(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)

	// Baozi 1 (tangbao): record 10% context usage and 400 turn tokens.
	app.selectBaozi(tangma.DefaultBaoziSlug)
	tabA := app.bot.activeTabID
	usedA, win := 12800, 128000
	evA := events.Runtime(events.UsageUpdated{InputTokens: 320, OutputTokens: 80, ContextUsed: &usedA, ContextWindow: &win})
	evA.SessionID = tabA
	if !app.onBotEvent(evA) {
		t.Fatal("tangbao usage event ignored")
	}

	// Baozi 2 (reviewer): record 40% context usage and 1,200 turn tokens.
	app.selectBaozi("reviewer")
	tabB := app.bot.activeTabID
	if tabB == tabA {
		t.Fatalf("expected distinct tab IDs, both %q", tabA)
	}
	usedB := 51200
	evB := events.Runtime(events.UsageUpdated{InputTokens: 900, OutputTokens: 300, ContextUsed: &usedB, ContextWindow: &win})
	evB.SessionID = tabB
	if !app.onBotEvent(evB) {
		t.Fatal("reviewer usage event ignored")
	}

	// Verify Baozi 1 shows 10% and 400 (never Baozi 2's 40% / 1,200).
	app.selectBaozi(tangma.DefaultBaoziSlug)
	tt.Frame()
	has(t, tt, "10%")
	if tt.HasText("40%") {
		t.Fatalf("tangbao leaked reviewer's 40%% usage: %v", tt.Texts())
	}
	click(t, tt, "上下文用量")
	has(t, tt, "400")
	if tt.HasText("1,200") {
		t.Fatalf("tangbao popover leaked reviewer's 1,200 usage: %v", tt.Texts())
	}

	// Switching to Baozi 2 shows 40% and does NOT inherit Baozi 1's open popover or 10% usage.
	app.selectBaozi("reviewer")
	tt.Frame()
	has(t, tt, "40%")
	if tt.HasText("10%") {
		t.Fatalf("reviewer leaked tangbao's 10%% usage: %v", tt.Texts())
	}
	if tt.HasText("最近用量") {
		t.Fatalf("switching sessions leaked open stats popover: %v", tt.Texts())
	}
	click(t, tt, "上下文用量")
	has(t, tt, "1,200")

	// Switching to a fresh 0-usage side session hides the capsule completely.
	freshTab := "baozi:reviewer:side-fresh01"
	app.selectChat(freshTab)
	tt.Frame()
	if _, found := tt.Find("上下文用量"); found {
		t.Fatalf("fresh 0-usage session must hide topbar usage capsule: %v", tt.Texts())
	}

	// Switching to a fresh 0-usage group hides the capsule completely.
	app.selectBaozi(tangma.DefaultBaoziSlug)
	tt.Frame()
	room := createS3P6Group(t, app, tt)
	app.selectBotGroup(room.ID)
	tt.Frame()
	if _, found := tt.Find("上下文用量"); found {
		t.Fatalf("fresh 0-usage group must hide topbar usage capsule: %v", tt.Texts())
	}

	// Switching to Code mode hides the usage capsule.
	app.workspace = cds.WorkspaceCode
	tt.Frame()
	if _, found := tt.Find("上下文用量"); found {
		t.Fatalf("Code mode must hide Bot topbar usage capsule: %v", tt.Texts())
	}
}

func TestTopbarUsageBetweenProviderReports(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
	app.SetTopbarShowContext(false)
	report := events.Runtime(events.UsageUpdated{InputTokens: 80, OutputTokens: 15})
	report.SessionID = app.bot.activeTabID
	if !app.onBotEvent(report) {
		t.Fatal("single chat did not receive usage")
	}
	start := events.Runtime(events.RunStarted{})
	start.SessionID = report.SessionID
	app.onBotEvent(start)
	tt.Frame()
	has(t, tt, "用量 95")

	room := createS3P6Group(t, app, tt)
	th := app.bot.groups.threads[room.ID]
	th.recordUsage(group.GroupMessage{Role: "assistant", InputTokens: 12, OutputTokens: 8})
	th.recordUsage(group.GroupMessage{Role: "user"})
	tt.Frame()
	has(t, tt, "用量 20")
	report.SessionID = "group:" + room.ID
	app.onBotEvent(report)
	tt.Frame()
	has(t, tt, "用量 95")
	th.recordUsage(group.GroupMessage{Role: "assistant", InputTokens: 80, OutputTokens: 15})
	tt.Frame()
	has(t, tt, "用量 95")
}

func TestGroupToolsAndFileMenuUseAdminWorkspace(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
	room := createS3P6Group(t, app, tt)
	repo := initTestGitRepo(t)
	persona := filepath.Join(app.deps.BaoziDir(), "reviewer", "persona.md")
	raw := "---\nname: 研发搭档\nworkspace_roots:\n  - " + filepath.ToSlash(repo) + "\n---\n"
	if err := os.WriteFile(persona, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "稿件 1.md")
	if err := os.WriteFile(path, []byte("# 群组"), 0600); err != nil {
		t.Fatal(err)
	}
	app.reloadBaozis()
	app.selectBotGroup(room.ID)
	tt.Frame()
	click(t, tt, "变更")
	findRect(t, tt, "变更视图")
	click(t, tt, "返回对话")
	click(t, tt, "终端")
	has(t, tt, "终端需在桌面窗口中使用")
	click(t, tt, "终端")
	click(t, tt, "文件")
	var revealed string
	app.deps.ShowInFolder = func(p string) error { revealed = p; return nil }
	filename := filepath.Base(path)
	choose := func(action string) {
		t.Helper()
		if err := tt.RightClick(filename); err != nil {
			t.Fatal(err)
		}
		if err := tt.ChooseMenuItem(action); err != nil {
			t.Fatal(err)
		}
	}
	choose("复制路径")
	if tt.Clipboard() != path {
		t.Fatalf("absolute path: %q", tt.Clipboard())
	}
	choose("复制相对路径")
	if tt.Clipboard() != filename {
		t.Fatalf("relative path: %q", tt.Clipboard())
	}
	choose("复制")
	copied, err := tt.ClipboardData().Files()
	if err != nil || len(copied) != 1 || filepath.Clean(copied[0]) != path {
		t.Fatalf("file clipboard: %v %v", copied, err)
	}
	choose("在资源管理器中显示")
	if revealed != path {
		t.Fatalf("revealed %q", revealed)
	}
	r := findRect(t, tt, filename)
	click(t, tt, filename)
	findRect(t, tt, "文件预览")
	tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
	if app.bot.files.selectedPath != "" {
		t.Fatal("second click left preview open")
	}
	click(t, tt, filename)
	waitS3P6Group(t, tt, func() bool { return !app.bot.files.previewLoading && app.bot.files.selectedPath != "" })
	app.bot.files.previewEditor.Select(0, 1)
	tt.Frame()
	click(t, tt, "引用所选文件文本")
	if draft := app.bot.groups.threads[room.ID].quotes.message(""); draft != "> #" || app.bot.files.selectedPath != "" {
		t.Fatalf("file quote did not return to group draft: %q", draft)
	}
	click(t, tt, "群组设置")
	panel := findRect(t, tt, "群组设置右栏")
	if input := findRect(t, tt, "输入"); panel.X < input.X+input.W-1 || panel.X+panel.W > 1281 || app.bot.groups.createOpen {
		t.Fatalf("group settings did not dock alongside chat: panel=%+v input=%+v", panel, input)
	}
	if _, found := tt.Find("群组成员"); found {
		t.Fatal("duplicate group toolbar control")
	}
	click(t, tt, "群组名称")
	tt.Key(ui.Ctrl, ui.KeyA)
	tt.Type("审稿群")
	click(t, tt, "保存群组")
	g, err := app.deps.Groups.Store().Get(room.ID)
	if err != nil || g.Name != "审稿群" || len(g.Members) != 2 {
		t.Fatalf("edit did not persist: %+v %v", g, err)
	}
	editGroupRect := findRect(t, tt, "编辑群组 审稿群")
	delGroupRect := findRect(t, tt, "删除群组 审稿群")
	if !(editGroupRect.X < delGroupRect.X) {
		t.Fatalf("expected fixed group sidebar actions [edit(%.1f) delete(%.1f)]", editGroupRect.X, delGroupRect.X)
	}
	click(t, tt, "编辑群组 审稿群")
	has(t, tt, "保存群组")
}

func TestSidebarLargeSectionsAndMentionCardGeometry(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
	room := createS3P6Group(t, app, tt)
	for i := 0; i < 100; i++ {
		slug := fmt.Sprintf("helper-%03d", i)
		app.bot.baozis = append(app.bot.baozis, botBaoziEntry{Spec: tangma.BaoziSpec{Slug: slug}, DisplayName: slug})
		app.bot.groups.rooms = append(app.bot.groups.rooms, group.Group{ID: slug, Name: "群-" + slug, Members: room.Members, AdminID: room.AdminID})
		ch := botChatEntry{TabID: slug, Title: "会话-" + slug}
		app.bot.chatsBySlug[app.bot.activeBaozi] = append(app.bot.chatsBySlug[app.bot.activeBaozi], ch)
	}
	tt.SetSize(1120, 680)
	tt.Frame()
	for _, label := range []string{"新建包子", "新建群组"} {
		r := findRect(t, tt, label)
		if r.Y < 0 || r.Y+r.H > 640 {
			t.Fatalf("section header %q outside sidebar %+v", label, r)
		}
	}
	if _, ok := tt.Find("筛选侧栏"); ok {
		t.Fatal("Bot sidebar must not render search box")
	}
	for _, label := range []string{"helper-000", "群-helper-000"} {
		findRect(t, tt, label)
	}
	click(t, tt, "群组")
	if _, ok := tt.Find("群-helper-000"); ok {
		t.Fatal("section failed to collapse")
	}
	click(t, tt, "群组")
	app.workspace = cds.WorkspaceCode
	tt.Frame()
	if _, ok := tt.Find("搜索工作区"); ok {
		t.Fatal("ADE sidebar must not render search box")
	}
	app.workspace = cds.WorkspaceChat
	tt.Frame()
	before := findRect(t, tt, "输入")
	send := findRect(t, tt, "发送")
	click(t, tt, "输入")
	tt.Type("@")
	card := findRect(t, tt, "@提及群成员")
	if after := findRect(t, tt, "输入"); !near(before.Y, after.Y) || !near(before.H, after.H) || !near(findRect(t, tt, "发送").Y, send.Y) || card.W > 180 || card.Y+card.H > after.Y+1 {
		t.Fatalf("mention card moved or covered input: before=%+v after=%+v card=%+v", before, after, card)
	}
}

func TestBaoziAvatarPickerPersistsAndPreservesIdentity(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
	click(t, tt, "研发搭档")
	click(t, tt, "编辑人设 研发搭档")
	click(t, tt, "编辑包子身份")
	click(t, tt, "选择包子形象")
	click(t, tt, "形象 薰衣草")
	click(t, tt, "颜色 海蓝")
	tt.Key(0, ui.KeyEscape)
	raw, err := os.ReadFile(filepath.Join(app.deps.BaoziDir(), "reviewer", "persona.md"))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := tangma.LoadBaoziSpec("reviewer", string(raw))
	if err != nil || spec.Avatar != (tangma.BaoziAvatar{Glyph: "fox", Color: "海蓝"}) || strings.TrimSpace(spec.Persona) != "审查记录。" {
		t.Fatalf("avatar save: %+v %v", spec, err)
	}
}

func TestSelectedMessageQuotePreservesDraft(t *testing.T) {
	for _, role := range []string{"user", "assistant"} {
		t.Run(role, func(t *testing.T) {
			app, tt := setupS3P6Group(t, nil)
			room := createS3P6Group(t, app, tt)
			th := app.bot.groups.threads[room.ID]
			const body = "选择这段文字并保留其余草稿"
			th.messages = append(th.messages, group.GroupMessage{Role: role, Sender: room.AdminID, MsgID: "q1", Content: body})
			th.draft = "已有草稿"
			tt.Frame()
			r := findRect(t, tt, body)
			y := r.Y + r.H/2
			tt.Press(r.X+14, y)
			tt.Move(r.X+64, y)
			tt.Release(r.X+64, y)
			tt.Key(ui.Ctrl, ui.KeyC)
			selected := tt.Clipboard()
			if selected == "" || selected == body || !strings.Contains(body, selected) {
				t.Fatalf("partial selection %q from %+v", selected, r)
			}
			if role == "user" {
				tt.RightClickAt(r.X+31, y)
				if err := tt.ChooseMenuItem("引用选中文本"); err != nil {
					t.Fatal(err)
				}
			} else {
				click(t, tt, "引用选中文本")
			}
			if got := th.quotes.message(th.draft); got != "> "+selected+"\n\n已有草稿" {
				t.Fatalf("serialized quote: %q", got)
			}
			findRect(t, tt, "移除引用")
			want := "已有草稿"
			if th.draft != want {
				t.Fatalf("draft %q want %q", th.draft, want)
			}
			tt.Type("继续")
			if _, ok := tt.Find("引用选中文本"); ok {
				t.Fatal("quote action stayed over the message after returning to the draft")
			}
			if th.draft != want+"继续" {
				t.Fatalf("typing after quote: %q", th.draft)
			}
		})
	}
}

func TestSelectedPassageRuneOffsetsAcrossParagraphs(t *testing.T) {
	got := selectedPassage([]ui.SelectedText{{Text: "开头🌱第一段", Start: 2, End: 6}, {Text: "第二段结尾", Start: 0, End: 3}})
	if got != "🌱第一段\n第二段" {
		t.Fatalf("passage %q", got)
	}
}

func TestGroupWorkflowSettingsAndPlan(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
	room := createS3P6Group(t, app, tt)
	groupWorkDir := t.TempDir()
	click(t, tt, "群组设置")
	for _, label := range []string{"名称", "成员"} {
		has(t, tt, label)
	}
	findRect(t, tt, "删除群组")
	first := findRect(t, tt, "拖动排序 糖包")
	second := findRect(t, tt, "拖动排序 研发搭档")
	dragBetween(tt, first.X+first.W/2, first.Y+first.H/2, second.X+second.W/2, second.Y+second.H-2)
	if app.bot.groups.memberOrder[0] == room.Members[0] {
		t.Fatalf("drag failed to change order: %v", app.bot.groups.memberOrder)
	}
	click(t, tt, "设为主理 糖包")
	if app.bot.groups.admin != tangma.DefaultBaoziSlug {
		t.Fatalf("host selection did not take effect: %q", app.bot.groups.admin)
	}
	click(t, tt, "协作")
	for _, label := range []string{"发言模式", "单轮最多回复数", "自动接力上限", "单轮词元预算"} {
		has(t, tt, label)
	}
	click(t, tt, "仅 @直达")
	click(t, tt, "2 次")
	app.bot.groups.workingDir = groupWorkDir
	viewport := findRect(t, tt, "右栏内容")
	clickField := func(label string) {
		t.Helper()
		r := findRect(t, tt, label)
		center := viewport.Y + viewport.H/2
		tt.Scroll(viewport.X+viewport.W/2, center, 0, r.Y+r.H/2-center)
		click(t, tt, label)
	}
	clickField("6.4 万")
	clickField("上下文")
	for _, label := range []string{"群组上下文", "协作目标", "共享上下文窗口", "聊天记录维护"} {
		has(t, tt, label)
	}
	app.bot.groups.sharedContext = "技术栈：Go 1.24 + MyGo\n规则：保持接口克制"
	app.bot.groups.instructions = "先对齐接口再写实现"
	clickField("48 条")
	click(t, tt, "保存群组")
	g, err := app.deps.Groups.Store().Get(room.ID)
	if err != nil || g.AdminID != tangma.DefaultBaoziSlug || len(g.Members) != 2 {
		t.Fatalf("saved %+v, %v", g, err)
	}
	if g.SharedContext != "技术栈：Go 1.24 + MyGo\n规则：保持接口克制" ||
		g.Instructions != "先对齐接口再写实现" ||
		g.WorkingDir != groupWorkDir ||
		g.RoutingMode != group.RoutingMentionOnly ||
		g.RecentWindow != 48 ||
		g.MaxRespondersPerTurn != 2 ||
		g.MaxTurnTokens != 64000 {
		t.Fatalf("expected upgraded group settings persisted, got %+v", g)
	}
	if cwd := app.resolveTerminalCwd(); cwd != groupWorkDir {
		t.Fatalf("expected resolveTerminalCwd to honor group WorkingDir %q, got %q", groupWorkDir, cwd)
	}
	prompt := group.BuildTrailingUserPrompt(g, tangma.DefaultBaoziSlug, nil, group.GroupMessage{Sender: group.SenderUser, Content: "开始"}, nil, "")
	if !strings.Contains(prompt, "[群组共享上下文]") || !strings.Contains(prompt, "保持接口克制") || !strings.Contains(prompt, groupWorkDir) {
		t.Fatalf("expected persisted group shared context & working dir in prompt, got:\n%s", prompt)
	}
	// Verify clear chat history with inline confirmation
	if err := app.deps.Groups.Store().AppendMessage(group.GroupMessage{
		MsgID: "m1", GroupID: room.ID, Sender: group.SenderUser, Role: "user", Content: "hi",
	}); err != nil {
		t.Fatal(err)
	}
	app.selectBotGroup(room.ID)
	tt.Frame()
	click(t, tt, "群组设置")
	click(t, tt, "上下文")
	click(t, tt, "清空记录")
	click(t, tt, "确认清空")
	msgs, err := app.deps.Groups.Store().ListMessages(room.ID)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("expected cleared messages, got %v, err=%v", msgs, err)
	}
	click(t, tt, "关闭抽屉")

	raw := []byte(`[{"text":"核对实现","status":"in_progress"}]`)
	ev := events.Runtime(events.PlanUpdated{Entries: raw})
	ev.SessionID = "group:" + room.ID
	app.onBotGroupEvent(ev)
	tt.Frame()
	has(t, tt, "核对实现")
	click(t, tt, "任务清单")
	th := app.bot.groups.threads[room.ID]
	th.plan = nil
	th.restorePlan(group.GroupMessage{Tools: []sessionlog.ToolActivity{{Name: "todo", Output: string(raw)}}})
	if len(th.plan) != 1 || th.plan[0].Text != "核对实现" {
		t.Fatal(th.plan)
	}
}

func TestBotInspectorDrawerRestraintAndProgressiveDisclosure(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
	if err := os.WriteFile(filepath.Join(app.deps.Dir, "USER.md"), []byte("用户隐藏偏好内容_SECRET"), 0600); err != nil {
		t.Fatal(err)
	}
	click(t, tt, "包子详情")
	click(t, tt, "人设记忆")
	waitS3P6Group(t, tt, func() bool { return !app.bot.memLoading })

	// No noisy text-button cluster in memory drawer (actions are compact icon buttons).
	for _, txt := range tt.Texts() {
		switch txt {
		case "检索", "导出 ZIP", "刷新":
			t.Fatalf("expected restrained icon button instead of visible text button %q; texts=%v", txt, tt.Texts())
		}
	}
	// Icon buttons remain accessible by label and stay compact icon-sized.
	for _, iconLabel := range []string{"刷新记忆", "整理去重", "导出记忆 ZIP"} {
		r := findRect(t, tt, iconLabel)
		if r.W > cds.ButtonHeightSM+2 {
			t.Fatalf("expected compact icon button for %q, got width %.1f", iconLabel, r.W)
		}
	}
	// Global user preferences body is collapsed by default and expands on disclosure click.
	if tt.HasText("用户隐藏偏好内容_SECRET") {
		t.Fatalf("USER.md content should be collapsed by default: %v", tt.Texts())
	}
	click(t, tt, "全局用户偏好")
	has(t, tt, "用户隐藏偏好内容_SECRET")

	// Permissions drawer collapses manual workspace path input by default.
	click(t, tt, "权限")
	if _, found := tt.Find("新增工作区目录"); found {
		t.Fatal("manual workspace path input should be collapsed by default")
	}
	click(t, tt, "手动输入路径")
	findRect(t, tt, "新增工作区目录")
}

func TestBotMascotLiveStateDerivation(t *testing.T) {
	app, _ := setupS3P6Group(t, nil)
	th := &botThread{tabID: "baozi:tangbao:main"}
	if got := app.deriveBotThreadMascotState(th); got != BaoziStateIdle {
		t.Fatalf("empty thread state = %q, want idle", got)
	}
	th.running = true
	th.reasoningStreaming = true
	if got := app.deriveBotThreadMascotState(th); got != BaoziStateThinking {
		t.Fatalf("reasoning thread state = %q, want thinking", got)
	}
	th.reasoningStreaming = false
	th.streamTools = []botToolCall{{ID: "t1", Name: "grep", Status: events.ToolStatusRunning}}
	if got := app.deriveBotThreadMascotState(th); got != BaoziStateSearching {
		t.Fatalf("grep tool state = %q, want searching", got)
	}
	th.streamTools = []botToolCall{{ID: "t2", Name: "bash", Status: events.ToolStatusRunning}}
	if got := app.deriveBotThreadMascotState(th); got != BaoziStateWorking {
		t.Fatalf("bash tool state = %q, want working", got)
	}
	th.liveApprovals = []botApprovalItem{{ID: "a1", State: cds.ApprovalPending}}
	if got := app.deriveBotThreadMascotState(th); got != BaoziStateConfused {
		t.Fatalf("pending approval state = %q, want confused", got)
	}
	th.running = false
	th.liveApprovals = nil
	th.streamTools = nil
	th.lastError = "network timeout"
	if got := app.deriveBotThreadMascotState(th); got != BaoziStateFailed {
		t.Fatalf("error thread state = %q, want failed", got)
	}
	th.lastError = ""
	th.messages = []botMessage{{Role: "assistant", Content: "全部完成", StopReason: "stop"}}
	if got := app.deriveBotThreadMascotState(th); got != BaoziStateDone {
		t.Fatalf("completed thread state = %q, want done", got)
	}
}

func TestDeleteUserCreatedBotWithConfirmationAndGroupCleanup(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)

	// Built-in tangbao must never expose a delete button.
	if tt.HasText("删除包子 糖包") {
		t.Fatalf("built-in tangbao should not have delete button: %v", tt.Texts())
	}

	// Create a new user Bot via UI modal.
	click(t, tt, "新建包子")
	has(t, tt, "新建包子")
	nameLbl := findRect(t, tt, "包子名称")
	tt.ClickAt(nameLbl.X+20, nameLbl.Y+nameLbl.H+16)
	tt.Type("临时助手")
	slugLbl := findRect(t, tt, "包子标识")
	tt.ClickAt(slugLbl.X+20, slugLbl.Y+slugLbl.H+16)
	tt.Type("temp-helper")
	click(t, tt, "创建")
	if app.bot.activeBaozi != "temp-helper" {
		t.Fatalf("expected activeBaozi=temp-helper after creation, got %q (err=%q)", app.bot.activeBaozi, app.bot.createErr)
	}
	helperDir := filepath.Join(app.baoziRootDir(), "temp-helper")
	if _, err := os.Stat(filepath.Join(helperDir, "persona.md")); err != nil {
		t.Fatalf("expected persona.md created: %v", err)
	}

	// Add temp-helper as admin of a group, then switch back to temp-helper.
	room := group.Group{
		ID:      "cleanup-room",
		Name:    "清理验证群",
		AdminID: "temp-helper",
		Members: []string{"temp-helper", tangma.DefaultBaoziSlug},
	}
	if err := app.deps.Groups.Store().Create(room); err != nil {
		t.Fatal(err)
	}
	app.reloadBotGroups()
	app.selectBaozi("temp-helper")
	tt.Frame()

	// Fixed sidebar controls without hover: left-to-right [model logo] [edit] [delete] (right-to-left: delete, edit, logo).
	logoRect := findRect(t, tt, "模型图标 临时助手")
	editRect := findRect(t, tt, "编辑人设 临时助手")
	delRect := findRect(t, tt, "删除包子 临时助手")
	if !(logoRect.X < editRect.X && editRect.X < delRect.X) {
		t.Fatalf("expected [logo(%.1f) edit(%.1f) delete(%.1f)] without hover", logoRect.X, editRect.X, delRect.X)
	}

	// Delete button is fixed on user-created Bot row and opens confirmation dialog.
	click(t, tt, "删除包子 临时助手")
	has(t, tt, "确定删除包子「临时助手」（temp-helper）及其所有本地会话与记忆文件吗？此操作无法撤销。")
	click(t, tt, "确认删除")
	waitS3P6Group(t, tt, func() bool {
		return !app.bot.deletingBaozis["temp-helper"] && app.bot.activeBaozi == tangma.DefaultBaoziSlug
	})

	if _, err := os.Stat(helperDir); !os.IsNotExist(err) {
		t.Fatalf("expected helper dir removed, err=%v", err)
	}
	for _, bz := range app.bot.baozis {
		if bz.Spec.Slug == "temp-helper" {
			t.Fatalf("deleted baozi still in list: %+v", app.bot.baozis)
		}
	}
	updatedRoom, err := app.deps.Groups.Store().Get(room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updatedRoom.AdminID != tangma.DefaultBaoziSlug || len(updatedRoom.Members) != 1 || updatedRoom.Members[0] != tangma.DefaultBaoziSlug {
		t.Fatalf("expected group admin/members cleaned up, got %+v", updatedRoom)
	}
}

func TestTodoListChecklistUIAndRestore(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
	app.bot.showProcess = true
	app.selectBaozi(tangma.DefaultBaoziSlug)
	tt.Frame()

	entries := []byte(`[
		{"text":"收集上下文","status":"completed"},
		{"text":"实现待办清单卡片","status":"in_progress"},
		{"text":"运行测试验证","status":"pending"}
	]`)
	ev := events.Runtime(events.PlanUpdated{Entries: entries})
	ev.SessionID = app.bot.activeTabID
	if !app.onBotEvent(ev) {
		t.Fatal("PlanUpdated event ignored")
	}
	tt.Frame()
	has(t, tt, "任务清单")
	has(t, tt, "1/3")
	has(t, tt, "收集上下文")
	has(t, tt, "实现待办清单卡片")
	has(t, tt, "运行测试验证")

	// Clicking header toggles collapse/expand.
	click(t, tt, "任务清单")
	if tt.HasText("运行测试验证") {
		t.Fatalf("expected checklist items hidden after collapsing, texts=%v", tt.Texts())
	}
	click(t, tt, "任务清单")
	has(t, tt, "运行测试验证")

	// Persisted todo tool result is restored when loading thread messages.
	path, err := app.resolveSessionPath(app.bot.activeTabID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, m := range []agent.Message{
		{Role: "user", MsgID: "u1", Content: "做复杂任务"},
		{Role: "assistant", MsgID: "a1", ToolCalls: []agent.ToolCall{{ID: "c1", Name: "todo"}}},
		{Role: "tool", MsgID: "t1", ToolCallID: "c1", ToolName: "todo", Content: string(entries)},
	} {
		if err := sessionlog.Append(path, m); err != nil {
			t.Fatal(err)
		}
	}
	th := app.activeThread()
	th.plan = nil
	app.loadThreadMessages(th)
	if len(th.plan) != 3 || th.plan[1].Text != "实现待办清单卡片" || th.plan[1].Status != "in_progress" {
		t.Fatalf("expected restored plan from journal, got %+v", th.plan)
	}
}

func TestRightPanelWidthsPersistAcrossRestart(t *testing.T) {
	base, _ := newTestApp(t)
	stored := map[string]any{
		"native.ui.botRightPercent":  float64(42),
		"native.ui.codeRightPercent": float64(36),
	}
	deps := base.deps
	deps.LoadSettings = func() (map[string]any, error) {
		return stored, nil
	}
	deps.SaveSetting = func(key string, val any) error {
		stored[key] = val
		return nil
	}
	app := NewApp(deps)
	app.loadShellSettings(false)
	app.ensureBotInit()
	app.ensureCodeInit()

	if app.bot.drawerPercent != 42 || app.bot.drawerMainPct != 58 {
		t.Fatalf("expected bot right percent restored to 42/58, got drawer=%v main=%v", app.bot.drawerPercent, app.bot.drawerMainPct)
	}
	if app.code.splitPercent != 64 {
		t.Fatalf("expected code splitPercent restored to 64 (100-36), got %v", app.code.splitPercent)
	}
}

func TestBotGroupSwitchPreservesDrawerAndCollageOrder(t *testing.T) {
	app, tt := setupS3P6Group(t, nil)
	store := app.deps.Groups.Store()
	now := time.Now().UTC()
	g1 := group.Group{
		ID:        "g1",
		Name:      "群一",
		AdminID:   "tangbao",
		Members:   []string{"tangbao", "reviewer"},
		CreatedAt: now,
	}
	g2 := group.Group{
		ID:        "g2",
		Name:      "群二",
		AdminID:   "reviewer",
		Members:   []string{"reviewer", "tangbao"},
		CreatedAt: now.Add(time.Second),
	}
	if err := store.Create(g1); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(g2); err != nil {
		t.Fatal(err)
	}
	app.reloadBotGroups()
	app.editBotGroup(g1)
	tt.Frame()

	if !app.bot.drawerOpen || app.bot.drawer != botDrawerGroup || app.bot.groups.editingID != "g1" {
		t.Fatalf("expected group drawer open for g1: open=%v drawer=%v editing=%q", app.bot.drawerOpen, app.bot.drawer, app.bot.groups.editingID)
	}

	// Switch to group 2: group settings drawer must stay open and sync to group 2.
	click(t, tt, "群二")
	if !app.bot.drawerOpen || app.bot.drawer != botDrawerGroup {
		t.Fatalf("expected group drawer to remain open on group switch: open=%v drawer=%v", app.bot.drawerOpen, app.bot.drawer)
	}
	if app.bot.groups.editingID != "g2" || app.bot.groups.name != "群二" || app.bot.groups.admin != "reviewer" {
		t.Fatalf("expected drawer synced to g2, got editing=%q name=%q admin=%q", app.bot.groups.editingID, app.bot.groups.name, app.bot.groups.admin)
	}

	// Render collage avatars for 0..4 members without panic.
	collageView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Row(c).Gap(4).Children(func() {
			for n := 0; n <= 4; n++ {
				var mems []string
				for i := 0; i < n; i++ {
					mems = append(mems, fmt.Sprintf("m%d", i))
				}
				app.renderGroupCollageAvatar(c, pal, group.Group{ID: fmt.Sprintf("c%d", n), Members: mems}, 40)
			}
		})
	}, 320, 80)
	collageView.Frame()
}
