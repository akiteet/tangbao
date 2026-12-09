package nativeui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/files"
	"tangbao/internal/group"
)

func s3p4Tester(view func(*ui.Context, cds.Palette)) *ui.Tester {
	return ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Children(func() { view(c, pal) })
	}, 1280, 820)
}

func s3p4Count(t *testing.T, tt *ui.Tester, label string, want int) {
	t.Helper()
	n := 0
	for _, text := range tt.Texts() {
		if text == label {
			n++
		}
	}
	if n != want {
		t.Errorf("%q count=%d want=%d; texts=%v", label, n, want, tt.Texts())
	}
}

func TestS3P4TurnActionsAndProcess(t *testing.T) {
	t.Parallel()
	t.Run("bot", func(t *testing.T) {
		a, _ := newTestApp(t)
		a.bot.showProcess = true
		thread := &botThread{messages: []botMessage{
			{Role: "user", Content: "question"},
			{Role: "assistant", Content: "intermediate", Reasoning: "bot reasoning", Tools: []botToolCall{{Name: "read"}}},
			{Role: "assistant", Content: "final", MsgID: "final-id"},
		}}
		tt := s3p4Tester(func(c *ui.Context, p cds.Palette) {
			rows := buildBotRenderRows(thread.messages)
			for i := range rows {
				c.Key(i)
				a.renderBotRow(c, p, "demo", thread, rows, i)
			}
		})
		s3p4Count(t, tt, "复制回复", 1)
		s3p4Count(t, tt, "从此分支", 1)
		if tt.HasText("读取文件 read") || tt.HasText("bot reasoning") {
			t.Fatalf("completed process initially open: %v", tt.Texts())
		}
		click(t, tt, "过程 · 思考 1 次 · 工具 1 次")
		tt.Advance(250 * time.Millisecond)
		findRect(t, tt, "读取文件 read")
		if tt.HasText("bot reasoning") {
			t.Error("thinking details initially open")
		}
		click(t, tt, "思考过程")
		tt.Advance(250 * time.Millisecond)
		has(t, tt, "bot reasoning")
		thread.processOpen = nil
		thread.running = true
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		findRect(t, tt, "读取文件 read")
		has(t, tt, "bot reasoning")
		// Transitioning from running to completed without manual toggle must auto-collapse cleanly.
		thread.running = false
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		if tt.HasText("读取文件 read") {
			t.Fatalf("completed turn latched open after running: %v", tt.Texts())
		}
	})
	t.Run("code", func(t *testing.T) {
		a, _ := newTestApp(t)
		sess := &codeSession{items: []*codeChatItem{
			{id: 1, kind: codeItemUser, text: "question"},
			{id: 2, kind: codeItemAssistant, text: "intermediate", thinking: "code reasoning", done: true},
			{id: 3, kind: codeItemTool, toolName: "read"},
			{id: 4, kind: codeItemAssistant, text: "final", done: true},
		}}
		tt := s3p4Tester(func(c *ui.Context, p cds.Palette) { a.renderCodeChatList(c, p, sess) })
		s3p4Count(t, tt, "复制回复", 1)
		if tt.HasText("读取文件 read") || tt.HasText("code reasoning") {
			t.Fatalf("completed process initially open: %v", tt.Texts())
		}
		click(t, tt, "过程 · 思考 1 次 · 工具 1 次")
		tt.Advance(250 * time.Millisecond)
		findRect(t, tt, "读取文件 read")
		if tt.HasText("code reasoning") {
			t.Error("thinking details initially open")
		}
		click(t, tt, "思考过程")
		tt.Advance(250 * time.Millisecond)
		has(t, tt, "code reasoning")
		sess.processOpen = nil
		sess.running = true
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		findRect(t, tt, "读取文件 read")
		has(t, tt, "code reasoning")
		// Transitioning from running to completed without manual toggle must auto-collapse cleanly.
		sess.running = false
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		if tt.HasText("读取文件 read") {
			t.Fatalf("completed code turn latched open after running: %v", tt.Texts())
		}
	})
	t.Run("group", func(t *testing.T) {
		a, _ := newTestApp(t)
		a.bot.showProcess = true
		room := group.Group{ID: "g1", Name: "群", AdminID: "tangbao", Members: []string{"tangbao"}}
		th := &botGroupThread{thinking: make(map[string]*bool)}
		msg := group.GroupMessage{MsgID: "m1", Role: "assistant", Sender: "tangbao", Content: "完成"}
		tools := []botToolCall{{ID: "t1", Name: "web_search", Status: events.ToolStatusSuccess, Args: `{"query":"go"}`}}
		openThink := false
		live := true
		tt := s3p4Tester(func(c *ui.Context, p cds.Palette) {
			a.renderGroupReply(c, p, room, th, msg, &openThink, tools, nil, live)
		})
		// Live turn auto-expands tool list.
		findRect(t, tt, "搜索网页 web_search")
		// Completing the turn auto-collapses without latching.
		live = false
		tt.Frame()
		if tt.HasText("搜索网页 web_search") {
			t.Fatalf("completed group turn should auto-collapse: %v", tt.Texts())
		}
		// Manual toggle persists across frames.
		click(t, tt, "过程 · 工具 1 次")
		findRect(t, tt, "搜索网页 web_search")
		tt.Frame()
		findRect(t, tt, "搜索网页 web_search")
	})
}

func TestS3P4JumpIcon(t *testing.T) {
	t.Parallel()
	t.TempDir()
	for _, path := range []string{"bot_view.go", "code_view.go"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `ButtonSized(c, pal, "跳至最新"`) {
			t.Errorf("%s still uses text button", path)
		}
	}
	tt := s3p4Tester(func(c *ui.Context, p cds.Palette) { cds.JumpToLatest(c, p, 16, nil) })
	findRect(t, tt, "跳至最新")
}

func TestS3P4Files(t *testing.T) {
	t.Parallel()
	a, _ := newTestApp(t)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "dir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dir", "inner.txt"), []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	a.deps.Files = files.NewService(s3p4Watcher{})
	fs := &workspaceFilesState{}
	fs.loadTree(a, root, nil)
	tt := s3p4Tester(func(c *ui.Context, p cds.Palette) { fs.renderCard(a, c, p, root, "", nil, nil) })
	if tt.HasText("inner.txt") {
		t.Error("folder initially expanded")
	}
	click(t, tt, "dir")
	has(t, tt, "inner.txt")
	click(t, tt, "inner.txt")
	selected := fs.selectedPath
	if selected == "" {
		t.Fatal("file was not selected")
	}
	fs.closePreview()
	if fs.selectedPath != "" {
		t.Fatalf("close: path=%q", fs.selectedPath)
	}
	tt.Frame()
	click(t, tt, "inner.txt")
	if fs.selectedPath != selected {
		t.Errorf("reopen path=%q want=%q", fs.selectedPath, selected)
	}
	click(t, tt, "dir")
	if tt.HasText("inner.txt") {
		t.Error("folder did not collapse")
	}
}

func TestS3P4Terminal(t *testing.T) {
	t.Parallel()
	t.TempDir()
	calls := 0
	var app App
	tt := s3p4Tester(func(c *ui.Context, p cds.Palette) {
		app.renderTerminalDockCardBody(c, p, "终端", false, false, nil, nil, "", true, "headless", func() { calls++ }, nil)
	})
	if tt.HasText("清屏") {
		t.Error("clear control remains")
	}
	findRect(t, tt, "重启终端")
	click(t, tt, "重启终端")
	if calls != 1 {
		t.Errorf("restart calls=%d", calls)
	}
}

func TestS3P4ChatWidth(t *testing.T) {
	t.Parallel()
	a, _ := newTestApp(t)
	if a.chatWidthMode() != cds.ChatWidthMedium {
		t.Fatalf("default chatWidth = %v, want ChatWidthMedium", a.chatWidthMode())
	}
	for _, tc := range []struct {
		width cds.ChatWidth
		key   string
		maxW  float32
		minPX float32
	}{
		{cds.ChatWidthCompact, "compact", 768, cds.Space6},
		{cds.ChatWidthMedium, "medium", 960, cds.Space6},
		{cds.ChatWidthWide, "wide", 1160, cds.Space8},
	} {
		a.setChatWidth(tc.width)
		cfg, err := a.deps.LoadSettings()
		if err != nil {
			t.Fatal(err)
		}
		if cfg["chatWidth"] != tc.key || a.chatWidthMode() != tc.width {
			t.Errorf("width=%v settings=%v mode=%v", tc.key, cfg, a.chatWidthMode())
		}
		if tc.width.MaxWidth() != tc.maxW {
			t.Errorf("%s MaxWidth=%v, want %v", tc.key, tc.width.MaxWidth(), tc.maxW)
		}
		if a.chatPadX(cds.Space4) != tc.minPX {
			t.Errorf("%s chatPadX(Space4)=%v, want %v", tc.key, a.chatPadX(cds.Space4), tc.minPX)
		}
	}
	if cds.ParseChatWidth("fill") != cds.ChatWidthWide {
		t.Error("legacy fill setting must migrate to ChatWidthWide")
	}
	if cds.ParseChatWidth("wide") != cds.ChatWidthWide || cds.ParseChatWidth("compact") != cds.ChatWidthCompact || cds.ParseChatWidth(nil) != cds.ChatWidthMedium {
		t.Error("ParseChatWidth mapping mismatch")
	}
}

func TestS3P4ProviderDraft(t *testing.T) {
	t.Parallel()
	a, _ := newTestApp(t)
	a.deps.Providers = testProviderService()
	a.settingsInit()
	a.startNewProvider()
	s := &a.settings
	s.providerDraft.Name = "draft name"
	s.errorText = "连接失败"
	if !a.draftDirty() {
		t.Fatal("draft should be dirty")
	}
	tt := s3p4Tester(func(c *ui.Context, p cds.Palette) {
		if s.editing {
			a.renderProviderModal(c, p)
		} else {
			a.settingsModels(c, p)
		}
	})
	findRect(t, tt, "添加供应商")
	has(t, tt, "连接失败")
	click(t, tt, "关闭")
	if s.editing || !s.draftPending {
		t.Fatalf("editing=%v pending=%v", s.editing, s.draftPending)
	}
	click(t, tt, "继续编辑")
	if !s.editing || s.providerDraft.Name != "draft name" {
		t.Fatalf("editing=%v name=%q", s.editing, s.providerDraft.Name)
	}
	s.editingNew = false
	tt.Frame()
	findRect(t, tt, "编辑供应商")
}

func TestS3P4SettingsCategories(t *testing.T) {
	t.Parallel()
	a, tt := newTestApp(t)
	a.deps.Providers = testProviderService()
	click(t, tt, "设置")
	for _, label := range []string{"通用与外观", "模型与供应商", "编程引擎", "指令与快捷键", "关于"} {
		findRect(t, tt, label)
	}
	click(t, tt, "模型与供应商")
	if tt.HasText("供应商配置") {
		t.Error("inline provider form remains")
	}
	if _, ok := tt.Find("删除"); ok {
		t.Error("delete button outside modal")
	}
}

type s3p4Watcher struct{}

func (s3p4Watcher) Watch(context.Context, string, func(string, bool) bool, func(files.FsEvent, error)) (func(), error) {
	return func() {}, nil
}

func TestS3P4FileReopen(t *testing.T) {
	t.Parallel()
	a, _ := newTestApp(t)
	a.deps.Files = files.NewService(s3p4Watcher{})
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	fs := &workspaceFilesState{}
	fs.loadTree(a, root, nil)
	tt := s3p4Tester(func(c *ui.Context, p cds.Palette) { fs.renderCard(a, c, p, root, "", nil, nil) })
	click(t, tt, "file.txt")
	selected := fs.selectedPath
	if selected == "" {
		t.Fatal("file was not selected")
	}
	fs.closePreview()
	if fs.selectedPath != "" {
		t.Fatalf("close: path=%q", fs.selectedPath)
	}
	tt.Frame()
	click(t, tt, "file.txt")
	if fs.selectedPath != selected {
		t.Errorf("reopen path=%q want=%q", fs.selectedPath, selected)
	}
}

func TestProselessTurnOutsideAvatarAndCompactionSilence(t *testing.T) {
	t.Parallel()
	a, _ := newTestApp(t)
	converted := convertAgentMessages([]agent.Message{
		{Role: "user", Content: "查看构建状态"},
		{Role: "system", Name: agent.ContextSummaryName, Content: "summary payload"},
		{Role: "assistant", Reasoning: "检查后台任务", MsgID: "m1"},
	})
	for _, m := range converted {
		if strings.Contains(m.Content, "此前对话已压缩") {
			t.Fatalf("compaction marker leaked into transcript: %+v", m)
		}
	}

	thread := &botThread{messages: []botMessage{
		{Role: "user", Content: "查看输出"},
		{
			Role:      "assistant",
			Reasoning: "检查后台命令",
			MsgID:     "proseless-id",
			Tools: []botToolCall{{
				ID:     "tc-1",
				Name:   "bash_output",
				Status: events.ToolStatusSuccess,
				Args:   `{"id":"1"}`,
				Output: `{"id":"1","running":false,"exitCode":0,"output":"BUILD SUCCESS"}`,
			}},
		},
	}}
	if got := summarizeToolCall(&thread.messages[1].Tools[0]); got != "#1 · BUILD SUCCESS" {
		t.Fatalf("unexpected bash_output summary: %q", got)
	}

	tt := s3p4Tester(func(c *ui.Context, p cds.Palette) {
		rows := buildBotRenderRows(thread.messages)
		for i := range rows {
			c.Key(i)
			a.renderBotRow(c, p, "tangbao", thread, rows, i)
		}
	})
	if tt.HasText("未产生正文") {
		t.Fatalf("proseless turn rendered forbidden placeholder: %v", tt.Texts())
	}
	if _, exists := tt.Find("复制回复"); exists {
		t.Fatalf("proseless turn rendered copy footer")
	}
	if _, exists := tt.Find("从此分支"); exists {
		t.Fatalf("proseless turn rendered branch footer")
	}
}

func TestBotLiveRoundsShareChronologicalProcess(t *testing.T) {
	a, _ := newTestApp(t)
	a.bot.showProcess = true
	thread := &botThread{
		messages: []botMessage{
			{Role: "user", Content: "inspect"},
			{Role: "assistant", Lane: events.LaneDeep, Content: "before tool", Tools: []botToolCall{{Name: "read", ID: "first"}}},
		},
		running: true, streamLane: events.LaneDeep, streamReasoning: "next round", reasoningStreaming: true,
	}
	tt := s3p4Tester(func(c *ui.Context, p cds.Palette) {
		rows := thread.renderRows()
		if len(rows) != 2 || !rows[1].streaming {
			t.Fatalf("split live turn: %+v", rows)
		}
		a.renderBotRow(c, p, "demo", thread, rows, 1)
	})
	before := findRect(t, tt, "before tool")
	tool := findRect(t, tt, "读取文件 read")
	after := findRect(t, tt, "正在思考…")
	if before.Y >= tool.Y || tool.Y >= after.Y {
		t.Fatalf("incorrect process order: %v %v %v", before, tool, after)
	}
	if tt.HasText("正在思考...") || tt.HasText("正在生成回复…") {
		t.Fatal("duplicate streaming indicator")
	}
}
