package nativeui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	myterminal "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/acphost"
	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/files"
	"tangbao/internal/git"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/provider"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

func newTestApp(t *testing.T) (*App, *ui.Tester) {
	t.Helper()
	return newTestAppInDir(t, t.TempDir())
}

func newTestAppInDir(t *testing.T, dir string) (*App, *ui.Tester) {
	t.Helper()
	db, err := indexdb.Open(context.Background(), filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	mem, err := memory.Open(dir, db, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := mem.Close(); err != nil {
			t.Error(err)
		}
	})
	bus := &EventBus{}
	approvals := &approval.Service{Timeout: time.Minute}
	codeDB, err := codedb.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := codeDB.Close(); err != nil {
			t.Error(err)
		}
	})
	codeHost, err := codehost.NewService(codehost.Config{DB: codeDB, Approvals: approvals, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	svc := tangma.NewService(tangma.Deps{Memory: mem, Index: db, StateDir: dir, Emit: func(_ string, ev events.Event) { bus.Emit(ev) }})
	var mu sync.Mutex
	settings := make(map[string]any)
	deps := Deps{
		Dir: dir, StateDir: dir, DB: db, Memory: mem, Approval: approvals, Tangma: svc, CodeHost: codeHost,
		Files: files.NewService(nil), Git: &git.Service{}, Events: bus,
		CompanionDir:     func() string { return filepath.Join(dir, "companions") },
		Projects:     func() ([]ProjectInfo, error) { return nil, nil },
		PickSavePath: func(name string) (string, error) { return filepath.Join(t.TempDir(), name), nil },
		LoadSettings: func() (map[string]any, error) {
			mu.Lock()
			defer mu.Unlock()
			copy := make(map[string]any, len(settings))
			for k, v := range settings {
				copy[k] = v
			}
			return copy, nil
		},
		SaveSetting: func(k string, v any) error { mu.Lock(); defer mu.Unlock(); settings[k] = v; return nil },
	}
	app := NewApp(deps)
	// MyGo SetSource waits for the native main loop, which a headless tester does not run.
	app.started = true
	bus.SetSink(app.onEvent)
	t.Cleanup(app.Close)
	return app, ui.NewTester(app.View, 1280, 820)
}

func click(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		r, _ := tt.Find(label)
		t.Fatalf("click %q: %v; rect=%+v; texts=%v", label, err, r, tt.Texts())
	}
}

func has(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	if !tt.HasText(text) {
		t.Fatalf("missing %q; texts=%v", text, tt.Texts())
	}
}

func near(a, b float32) bool { return math.Abs(float64(a-b)) <= 0.5 }

func findRect(t *testing.T, tt *ui.Tester, label string) ui.Rect {
	t.Helper()
	r, ok := tt.Find(label)
	if !ok {
		t.Fatalf("missing %q: rect=%+v; texts=%v", label, r, tt.Texts())
	}
	return r
}

func TestSidebarAndIconSwitcherGeometry(t *testing.T) {
	_, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	sidebar := findRect(t, tt, "侧栏")
	switcher := findRect(t, tt, "工作区切换")
	chat := findRect(t, tt, "糖包")
	if !near(sidebar.W, 288) || switcher.W > 76 || !near(chat.W, 32) || !near(chat.H, 32) {
		t.Fatalf("expanded geometry: sidebar=%+v switcher=%+v chat=%+v; texts=%v", sidebar, switcher, chat, tt.Texts())
	}
	click(t, tt, "折叠侧栏")
	sidebar = findRect(t, tt, "侧栏")
	if !near(sidebar.W, 56) {
		t.Fatalf("collapsed sidebar=%+v, want width 56; texts=%v", sidebar, tt.Texts())
	}
}

func TestBuiltinDefaultCompanionOnFirstScreen(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestAppInDir(t, dir)
	if !tt.HasText("糖包") || tt.HasText("还没有伙伴") || app.bot.activeCompanion != "tangbao" || app.activeThread() == nil {
		r, _ := tt.Find("糖包")
		t.Fatalf("default companion=%q thread=%v 糖包 rect=%+v; texts=%v", app.bot.activeCompanion, app.activeThread() != nil, r, tt.Texts())
	}
}

func TestSettingsContentGeometry(t *testing.T) {
	_, tt := newTestApp(t)
	click(t, tt, "设置")
	nav := findRect(t, tt, "设置分类")
	general := findRect(t, tt, "通用与外观")
	models := findRect(t, tt, "模型与供应商")
	if general.X != models.X || general.X < nav.X || general.X >= nav.X+40 {
		t.Fatalf("settings navigation: nav=%+v general=%+v models=%+v; texts=%v", nav, general, models, tt.Texts())
	}
	for _, category := range []string{"指令与快捷键", "模型与供应商"} {
		click(t, tt, category)
		content := findRect(t, tt, "设置内容")
		if content.W <= 500 || content.H <= 120 {
			t.Errorf("%s content=%+v, want width > 500 and height > 120; texts=%v", category, content, tt.Texts())
		}
	}
}

func TestCodeDockCardsAndDiffGeometry(t *testing.T) {
	app, tt := setupCode(t)
	app.code.newTerm = func(string) (*myterminal.Terminal, error) { return nil, errors.New("测试终端不可用") }
	click(t, tt, "终端")
	click(t, tt, "文件")
	term := findRect(t, tt, "终端卡片")
	files := findRect(t, tt, "文件卡片")
	if term.Y >= files.Y || term.W <= 0 || files.W <= 0 || term.H <= 80 || files.H <= 80 {
		t.Fatalf("dock geometry: terminal=%+v files=%+v; texts=%v", term, files, tt.Texts())
	}
	click(t, tt, "变更")
	term = findRect(t, tt, "终端卡片")
	files = findRect(t, tt, "文件卡片")
	diffButton := findRect(t, tt, "变更")
	termButton := findRect(t, tt, "终端")
	filesButton := findRect(t, tt, "文件")
	if !app.code.showDiff || !(diffButton.X < termButton.X && termButton.X < filesButton.X) {
		t.Fatalf("diff=%v buttons: diff=%+v terminal=%+v files=%+v; cards: terminal=%+v files=%+v; texts=%v", app.code.showDiff, diffButton, termButton, filesButton, term, files, tt.Texts())
	}
	click(t, tt, "终端")
	findRect(t, tt, "文件卡片")
	if r, ok := tt.Find("终端卡片"); ok {
		t.Fatalf("terminal card remains: rect=%+v; texts=%v", r, tt.Texts())
	}
	click(t, tt, "文件")
	if r, ok := tt.Find("文件卡片"); ok {
		t.Fatalf("file card remains: rect=%+v; texts=%v", r, tt.Texts())
	}
}

func TestChatMarkdownAndPushedMemoryDrawer(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestAppInDir(t, dir)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	thread := app.activeThread()
	if thread == nil {
		t.Fatalf("no active thread; rect=%+v; texts=%v", ui.Rect{}, tt.Texts())
	}
	thread.messages = append(thread.messages, botMessage{Role: "assistant", Content: "**加粗** 与 `代码`"})
	tt.Frame()
	if !tt.HasText("加粗") || tt.HasText("**加粗**") {
		r, _ := tt.Find("加粗")
		t.Fatalf("markdown: rect=%+v; texts=%v", r, tt.Texts())
	}
	before := findRect(t, tt, "对话主区")
	click(t, tt, "伙伴详情")
	drawer := findRect(t, tt, "伙伴详情抽屉")
	has(t, tt, "会话")
	has(t, tt, "人设记忆")
	has(t, tt, "权限")
	has(t, tt, "上下文")
	open := findRect(t, tt, "对话主区")
	if open.W >= before.W {
		t.Fatalf("drawer did not push chat: before=%+v open=%+v drawer=%+v; texts=%v", before, open, drawer, tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	closedDrawer, exists := tt.Find("伙伴详情抽屉")
	after := findRect(t, tt, "对话主区")
	if exists || !near(after.W, before.W) {
		t.Fatalf("drawer after Escape: drawer=%+v exists=%v before=%+v after=%+v; texts=%v", closedDrawer, exists, before, after, tt.Texts())
	}
}

func addDemo(t *testing.T, app *App, tt *ui.Tester) {
	t.Helper()
	dir := filepath.Join(app.deps.CompanionDir(), "demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "persona.md"), []byte("---\nname: 演示伙伴\npermission_mode: ask\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app.reloadCompanions()
	tt.Frame()
}

func TestShellChineseAndWorkspaceSwitch(t *testing.T) {
	app, tt := newTestApp(t)
	has(t, tt, "糖包")
	for _, text := range []string{"Approval Demo", "Stream Demo", "Allow once", "Send", "ACP:", "Permission: ask", "COMPANION", "SESSIONS"} {
		if tt.HasText(text) {
			t.Errorf("unexpected debug text %q", text)
		}
	}
	click(t, tt, "糖码")
	if app.workspace != cds.WorkspaceCode {
		t.Fatal("did not switch to code")
	}
	has(t, tt, "打开项目")
	has(t, tt, "糖码工作区")
	click(t, tt, "糖包")
	if app.workspace != cds.WorkspaceChat {
		t.Fatal("did not switch to chat")
	}
	click(t, tt, "折叠侧栏")
	if !app.sidebarCollapsed {
		t.Fatal("sidebar did not collapse")
	}
	click(t, tt, "展开侧栏")
	if app.sidebarCollapsed {
		t.Fatal("sidebar did not expand")
	}
}

func TestSettingsCategories(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "设置")
	for _, tc := range []struct{ category, field string }{
		{"通用与外观", "主题模式"}, {"通用与外观", "数据目录"},
		{"模型与供应商", "OAuth 登录"}, {"模型与供应商", "API Key 供应商"},
		{"编程引擎", "默认引擎"}, {"编程引擎", "本机 ACP 引擎"},
		{"指令与快捷键", "全局指令"}, {"指令与快捷键", "快捷键参考"},
		{"关于", "关于糖包"},
	} {
		click(t, tt, tc.category)
		has(t, tt, tc.field)
	}
	tt.Key(0, ui.KeyEscape)
	if app.settingsOpen {
		t.Fatal("Escape did not close settings")
	}
	has(t, tt, "对话主区")
	has(t, tt, "输入")
	if tt.HasText("今天有什么想探讨的") {
		t.Fatalf("removed filler headline still rendered: %v", tt.Texts())
	}
}

func TestCommandPaletteCtrlK(t *testing.T) {
	app, tt := newTestApp(t)
	tt.Key(ui.Ctrl, ui.KeyK)
	if !app.commandOpen {
		t.Fatal("Ctrl+K did not open palette")
	}
	tt.Type("设置")
	has(t, tt, "打开设置")
	tt.Key(0, ui.KeyEnter)
	if !app.settingsOpen || app.commandOpen {
		t.Fatal("Enter did not open settings and close palette")
	}
	tt.Key(0, ui.KeyEscape)
	if app.settingsOpen {
		t.Fatal("Escape did not close settings")
	}
}

func waitFrame(t *testing.T, tt *ui.Tester, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for UI state")
		}
		runtime.Gosched()
		tt.Frame()
	}
}

func TestCompanionMainSideAndFork(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	has(t, tt, "演示伙伴")
	click(t, tt, "演示伙伴")
	tt.Advance(250 * time.Millisecond)
	click(t, tt, "主会话")
	has(t, tt, "对话主区")
	has(t, tt, "输入")
	mainID := app.bot.activeTabID
	app.activeThread().messages = append(app.activeThread().messages, botMessage{Role: "user", Content: "主会话独有消息"})
	tt.Frame()
	click(t, tt, "新建会话 演示伙伴")
	waitFrame(t, tt, func() bool { return app.bot.activeTabID != mainID })
	sideID := app.bot.activeTabID
	mainPane := findRect(t, tt, "对话主区")
	if r, ok := tt.Find("主会话独有消息"); ok && r.X >= mainPane.X {
		t.Fatalf("main message leaked into side conversation area: rect=%+v mainPane=%+v", r, mainPane)
	}
	app.activeThread().messages = append(app.activeThread().messages, botMessage{Role: "user", Content: "侧边会话独有消息"})
	app.refreshCompanionLastMessage("demo")
	tt.Frame()
	click(t, tt, "主会话")
	has(t, tt, "主会话独有消息")
	if r, ok := tt.Find("侧边会话独有消息"); ok && r.X >= mainPane.X {
		t.Fatalf("side message leaked into main conversation area: rect=%+v mainPane=%+v", r, mainPane)
	}
	var sideTitle string
	for _, ch := range app.bot.chatsBySlug["demo"] {
		if ch.TabID == sideID {
			sideTitle = ch.Title
		}
	}
	if sideTitle == "" {
		t.Fatal("side session missing")
	}
	click(t, tt, sideTitle)
	has(t, tt, "侧边会话独有消息")
}

func TestApprovalLifecycleAndReduceMotion(t *testing.T) {
	for _, reduce := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "reduce-motion"}[reduce], func(t *testing.T) {
			app, tt := newTestApp(t)
			app.bot.showProcess = true
			addDemo(t, app, tt)
			if reduce {
				tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			ids := make(chan string, 1)
			type result struct {
				decision string
				err      error
			}
			resultCh := make(chan result, 1)
			go func() {
				decision, err := app.deps.Approval.RequestPermission(ctx, map[string]string{"allow_once": "allow_once"}, func(id string) { ids <- id })
				resultCh <- result{decision, err}
			}()
			var id string
			select {
			case id = <-ids:
			case <-time.After(5 * time.Second):
				t.Fatal("approval not registered")
			}
			mainID, err := tangma.MainTabID("demo")
			if err != nil {
				t.Fatal(err)
			}
			app.deps.Events.Emit(events.Event{Envelope: events.Envelope{SessionID: mainID}, Type: events.EventApprovalRequested, Payload: events.ApprovalRequested{ApprovalID: id, ToolName: "read", Title: "读取文件"}})
			tt.Frame()
			if !reduce {
				tt.Advance(500 * time.Millisecond)
			}
			has(t, tt, "待审批")
			click(t, tt, "单次批准")
			if n := app.deps.Approval.PendingCount(); n != 0 {
				t.Fatalf("pending approvals: %d", n)
			}
			select {
			case got := <-resultCh:
				if got.err != nil || got.decision != "allow_once" {
					t.Fatalf("approval result: %+v", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("approval did not resolve")
			}
			has(t, tt, "已批准")
		})
	}
}

func seedCodeWorkspace(t *testing.T, app *App, path, title string) {
	t.Helper()
	ctx := context.Background()
	proj, err := app.deps.CodeHost.OpenProject(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.deps.CodeHost.CreateTask(ctx, codehost.CreateTaskReq{ProjectID: proj.ID, Title: title}); err != nil {
		t.Fatal(err)
	}
}

func setupCode(t *testing.T) (*App, *ui.Tester) {
	t.Helper()
	app, tt := newTestApp(t)
	project := t.TempDir()
	seedCodeWorkspace(t, app, project, "测试任务")
	// Never launch Git; the layout test does not need repository contents.
	app.deps.Git = nil
	click(t, tt, "糖码")
	if app.activeCodeTask() == nil {
		t.Fatal("task was not loaded")
	}
	return app, tt
}

func TestDiffNarrowAutoUnified(t *testing.T) {
	app, tt := setupCode(t)
	app.code.splitPercent = 30
	tt.SetSize(1000, 820)
	click(t, tt, "变更")
	if app.code.diffState.Layout != editor.DiffUnified {
		t.Fatalf("narrow layout = %v", app.code.diffState.Layout)
	}
	tt.SetSize(1400, 820)
	tt.Frame()
	if app.code.diffState.Layout != editor.DiffSplit {
		t.Fatalf("wide layout = %v", app.code.diffState.Layout)
	}
}

func TestTerminalAsyncFallback(t *testing.T) {
	app, tt := setupCode(t)
	calls := 0
	app.code.newTerm = func(string) (*myterminal.Terminal, error) { calls++; return nil, errors.New("测试终端不可用") }
	click(t, tt, "终端")
	has(t, tt, "终端暂不可用")
	if calls != 1 || app.code.termState != codeTermFailed {
		t.Fatalf("terminal calls=%d state=%v", calls, app.code.termState)
	}
}

func TestComposerIMM32(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	click(t, tt, "输入")
	active, noIME := tt.TextInputActive()
	if !active || noIME {
		t.Fatalf("IME active=%v disabled=%v", active, noIME)
	}
	thread := app.activeThread()
	tt.Compose("zhongwen", 8)
	tt.Key(0, ui.KeyEnter)
	if len(thread.messages) != 0 {
		t.Fatal("composition Enter sent a message")
	}
	tt.Compose("", 0)
	tt.Type("你好糖包")
	// No provider is configured: sending must fail with a Chinese explanation
	// and retain the user's draft rather than falsely reporting success.
	tt.Key(0, ui.KeyEnter)
	if len(thread.messages) != 0 || thread.draft != "你好糖包" {
		t.Fatalf("unconfigured provider lost draft: %q", thread.draft)
	}
	has(t, tt, "尚未配置可用的模型服务商")
}

func TestNoCrossFrameElements(t *testing.T) {
	t.TempDir()
	elem := reflect.TypeOf(ui.Element{})
	ctx := reflect.TypeOf((*ui.Context)(nil))
	for _, value := range []any{App{}, botState{}, codeState{}, settingsState{}, botThread{}, botMessage{}, codeTask{}, codeSession{}, codeChatItem{}} {
		typ := reflect.TypeOf(value)
		for i := range typ.NumField() {
			field := typ.Field(i)
			if field.Type == elem || field.Type == ctx {
				t.Errorf("%s.%s retains %v", typ.Name(), field.Name, field.Type)
			}
		}
	}
}

type testProviderStore struct {
	mu    sync.Mutex
	keyMu sync.Mutex
	state provider.State
	keys  map[string]string
	sets  int
}

func (s *testProviderStore) Load() (provider.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, nil
}
func (s *testProviderStore) Update(f func(*provider.State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return f(&s.state)
}
func (s *testProviderStore) Lookup(id string) (string, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	return s.keys[id], nil
}
func (s *testProviderStore) LookupAll() (map[string]string, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	m := map[string]string{}
	for k, v := range s.keys {
		m[k] = v
	}
	return m, nil
}
func (s *testProviderStore) Set(id, key string) error {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	s.keys[id] = key
	s.sets++
	return nil
}
func (s *testProviderStore) Delete(id string) error {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	delete(s.keys, id)
	return nil
}

func testProviderService() *provider.ProviderService {
	s := &testProviderStore{state: provider.State{Settings: map[string]any{}}, keys: map[string]string{}}
	return provider.NewProviderService(s, s, &http.Client{Transport: http.DefaultTransport})
}

func TestS3PSettingsPanel(t *testing.T) {
	_, tt := newTestApp(t)
	click(t, tt, "设置")
	panel, close := findRect(t, tt, "偏好与密钥设置"), findRect(t, tt, "关闭设置")
	if close.X < panel.X || close.Y < panel.Y+8 || close.X+close.W > panel.X+panel.W || close.Y+close.H > panel.Y+panel.H || close.X > panel.X+panel.W-8 {
		t.Fatalf("close outside panel: panel=%+v close=%+v", panel, close)
	}
	for _, name := range []string{"通用与外观", "模型与供应商", "指令与快捷键"} {
		click(t, tt, name)
		content := findRect(t, tt, "设置内容")
		if content.W < 500 || content.H <= 120 {
			t.Errorf("%s content collapsed: %+v", name, content)
		}
		if name == "通用与外观" {
			has(t, tt, "更改位置并迁移")
			if tt.HasText("减少动态效果") {
				t.Error("obsolete motion setting rendered")
			}
		}
	}
}

func TestS3PProviderFormAndDraftActions(t *testing.T) {
	for _, action := range []string{"测试连接", "拉取模型"} {
		t.Run(action, func(t *testing.T) {
			requests := make(chan string, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"data":[{"id":"found-model"}]}`))
				} else {
					_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
				}
			}))
			defer server.Close()
			app, _ := newTestApp(t)
			app.deps.Providers = testProviderService()
			app.settingsInit()
			app.startNewProvider()
			s := &app.settings
			s.providerDraft.ID = "draft"
			s.providerDraft.Name = "Draft"
			s.providerDraft.BaseURL = server.URL
			s.keyDraft = "test-key"
			s.modelRows = []providerModelDraft{{ID: "model-a", ContextWindow: "32000", MaxOutput: "1000", Images: true}}
			view := func(c *ui.Context) {
				pal, _, dark := cds.Resolve(c, cds.ThemeLight)
				c.SetTheme(cds.Theme(dark))
				app.settingsDrain()
				app.renderProviderModal(c, pal)
			}
			tt := ui.NewTester(view, 1280, 820)
			if !tt.HasText("协议") {
				t.Fatal("protocol selector should render in provider modal")
			}
			for _, label := range []string{"模型 ID", "上下文", "最大输出", "图像", "删除", "添加模型"} {
				findRect(t, tt, label)
			}
			click(t, tt, "添加模型")
			if len(s.modelRows) != 2 {
				t.Fatalf("model rows after add: %+v", s.modelRows)
			}
			for _, label := range []string{"模型 ID", "上下文", "最大输出", "图像", "删除"} {
				count := 0
				for _, text := range tt.Texts() {
					if text == label {
						count++
					}
				}
				if count < 2 {
					t.Errorf("each model row needs %q; count=%d", label, count)
				}
			}
			click(t, tt, "删除")
			if len(s.modelRows) != 1 {
				t.Fatalf("model rows after delete: %+v", s.modelRows)
			}
			s.modelRows[0] = providerModelDraft{ID: "model-a", ContextWindow: "32000", MaxOutput: "1000", Images: true}
			tt.Frame()
			click(t, tt, action)
			waitFrame(t, tt, func() bool {
				return !s.busy[map[string]string{"测试连接": "test", "拉取模型": "discover"}[action]]
			})
			select {
			case path := <-requests:
				if !strings.Contains(path, "models") && action == "拉取模型" {
					t.Errorf("discovery path %q", path)
				}
			case <-time.After(time.Second):
				t.Fatalf("%s made no request: %s", action, s.errorText)
			}
			if strings.Contains(strings.ToLower(s.errorText), "unknown provider") {
				t.Fatalf("draft was not upserted: %s", s.errorText)
			}
			list, err := app.deps.Providers.List()
			if err != nil || len(list) != 1 || !list[0].Configured || len(list[0].Models) != 1 || list[0].Models[0].ContextWindow != 32000 || list[0].Models[0].MaxOutput != 1000 || list[0].Models[0].Images == nil || !*list[0].Models[0].Images {
				t.Fatalf("saved draft: %+v err=%v", list, err)
			}
		})
	}
}

func TestS3PACPEngineControls(t *testing.T) {
	for _, tc := range []struct {
		name, kind         string
		available, install bool
	}{{"available-acp", "acp", true, false}, {"missing-acp", "acp", false, true}, {"native", "native", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := newTestApp(t)
			app.settingsInit()
			app.deps.ACP = acphost.NewService(acphost.Deps{})
			s := &app.settings
			s.acpLoaded = true
			s.engines = []acphost.EngineInfo{{ID: "engine", Label: "测试引擎", Kind: tc.kind, Enabled: true, Available: tc.available}}
			s.acpManaged = map[string]bool{"install:engine": true, "update:engine": true, "uninstall:engine": true, "reason:engine:测试来源": true}
			s.acpUpdates = map[string]acphost.EngineUpdateStatus{"engine": {ID: "engine", Status: "update-available", Message: "有更新"}}
			view := func(c *ui.Context) {
				pal, _, dark := cds.Resolve(c, cds.ThemeLight)
				c.SetTheme(cds.Theme(dark))
				ui.Scroll(c).Fill().Children(func() { app.settingsEngines(c, pal) })
			}
			tt := ui.NewTester(view, 1280, 820)
			_, installBtnFound := tt.Find("安装 测试引擎")
			if tc.name == "missing-acp" && !installBtnFound {
				t.Fatalf("expected direct install button for missing-acp: %v", tt.Texts())
			}
			if tc.name == "available-acp" && installBtnFound {
				t.Fatalf("unexpected install button for available-acp: %v", tt.Texts())
			}
			for _, label := range []string{"测试引擎", "空闲回收", "5 分钟", "10 分钟", "30 分钟"} {
				has(t, tt, label)
			}
			if tc.name == "available-acp" {
				has(t, tt, "测试来源")
				click(t, tt, "操作 测试引擎")
				for _, label := range []string{"设为默认引擎", "更新", "卸载"} {
					has(t, tt, label)
				}
			}
			if tc.name == "native" {
				click(t, tt, "操作 测试引擎")
				has(t, tt, "安装 ACP 适配器")
			}
		})
	}
}

func TestS3PBotModelDrawerAndHeadless(t *testing.T) {
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestAppInDir(t, dir)
	addDemo(t, app, tt)
	app.deps.Providers = testProviderService()
	for _, p := range []provider.ProviderConfig{{ID: "one", Name: "供应商甲", Kind: provider.ProviderKindChatCompletions, BaseURL: "http://127.0.0.1", Enabled: true, Models: []provider.ProviderModel{{ID: "model-one"}, {ID: "model-two"}}}, {ID: "two", Name: "供应商乙", Kind: provider.ProviderKindChatCompletions, BaseURL: "http://127.0.0.1", Enabled: true, Models: []provider.ProviderModel{{ID: "model-three"}}}} {
		if _, err := app.deps.Providers.Upsert(p); err != nil {
			t.Fatal(err)
		}
	}
	app.refreshProviders()
	tt.Frame()
	click(t, tt, "模型 默认模型")
	for _, label := range []string{"供应商甲", "供应商乙", "model-two", "model-three"} {
		has(t, tt, label)
	}
	click(t, tt, "model-two")
	data, err := os.ReadFile(filepath.Join(dir, "companions", "tangbao", "persona.md"))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := tangma.LoadCompanionSpec("tangbao", string(data))
	if err != nil || spec.ProviderID != "one" || spec.Model != "model-two" || app.activeThread().activeModel != "model-two" {
		t.Fatalf("model roundtrip spec=%+v active=%q err=%v", spec, app.activeThread().activeModel, err)
	}
	if tt.HasText("删除伙伴 糖包") {
		t.Fatal("built-in delete action rendered")
	}
	app.deleteCompanion("tangbao")
	if _, err := os.Stat(filepath.Join(dir, "companions", "tangbao", "persona.md")); err != nil {
		t.Fatalf("built-in deleted: %v", err)
	}
	click(t, tt, "终端")
	has(t, tt, "终端需在桌面窗口中使用")
	if app.win != nil || app.bot.term != nil || app.bot.termLoading {
		t.Fatalf("headless terminal started: term=%v loading=%v", app.bot.term, app.bot.termLoading)
	}
}

func TestS3PBotSettingsRoundTrip(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.deps.Providers = testProviderService()
	_, err := app.deps.Providers.Upsert(provider.ProviderConfig{ID: "provider-x", Name: "供应商 X", Kind: provider.ProviderKindChatCompletions, BaseURL: "http://127.0.0.1", Enabled: true, Models: []provider.ProviderModel{{ID: "model-x"}}})
	if err != nil {
		t.Fatal(err)
	}
	app.refreshProviders()
	click(t, tt, "演示伙伴")
	tt.Frame()
	click(t, tt, "伙伴详情")
	has(t, tt, "人设记忆")
	has(t, tt, "技能")
	has(t, tt, "权限")
	has(t, tt, "上下文")
	click(t, tt, "权限")
	for _, label := range []string{"伙伴名称", "独立模型", "人设正文", "切换到设定抽屉"} {
		if tt.HasText(label) {
			t.Fatalf("permissions drawer contains %q: %v", label, tt.Texts())
		}
	}
	if !app.isBotInspectorDrawerOpen() {
		t.Fatal("expected topbar fingerprint drawer state to remain active when switching to 权限 tab")
	}
	click(t, tt, "上下文")
	has(t, tt, "上下文健康度")
	has(t, tt, "分层上下文构成")
	click(t, tt, "人设记忆")
	click(t, tt, "人设正文")
	click(t, tt, "编辑伙伴身份")
	for _, label := range []string{"编辑伙伴", "伙伴名称", "人设正文"} {
		has(t, tt, label)
	}
	if tt.HasText("独立模型") {
		t.Fatalf("decoupled persona editor should not contain 独立模型: %v", tt.Texts())
	}
	app.bot.personaName = "新名字"
	tt.Frame()
	click(t, tt, "完成")
	app.bot.personaText = "新的角色正文"
	tt.Frame()
	click(t, tt, "保存人设")

	click(t, tt, "模型 默认模型")
	click(t, tt, "model-x")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	data, err := os.ReadFile(filepath.Join(app.deps.CompanionDir(), "demo", "persona.md"))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := tangma.LoadCompanionSpec("demo", string(data))
	if err != nil || spec.Name != "新名字" || spec.ProviderID != "provider-x" || spec.Model != "model-x" || strings.TrimSpace(spec.Persona) != "新的角色正文" {
		t.Fatalf("settings roundtrip spec=%+v err=%v", spec, err)
	}

	// Editing persona again takes effect immediately and preserves the capsule-selected model.
	click(t, tt, "编辑伙伴身份")
	app.bot.personaName = "再次改名"
	tt.Frame()
	click(t, tt, "完成")
	data2, err := os.ReadFile(filepath.Join(app.deps.CompanionDir(), "demo", "persona.md"))
	if err != nil {
		t.Fatal(err)
	}
	spec2, err := tangma.LoadCompanionSpec("demo", string(data2))
	if err != nil || spec2.Name != "再次改名" || spec2.ProviderID != "provider-x" || spec2.Model != "model-x" {
		t.Fatalf("persona save clobbered model: spec=%+v err=%v", spec2, err)
	}
}

func TestS3PNoManualCompactAndTerminalPlugin(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	tt.Key(ui.Ctrl, ui.KeyK)
	for _, text := range tt.Texts() {
		if strings.Contains(text, "压缩上下文") {
			t.Fatalf("manual compact UI text: %q", text)
		}
	}
	for _, item := range app.botPaletteItems() {
		if strings.Contains(item.Title+item.Subtitle, "压缩上下文") {
			t.Fatalf("manual compact command: %+v", item)
		}
	}
	for _, name := range []string{"bot_view.go", "bot_sidebar.go", "bot_drawer.go", "bot_terminal.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && (id.Name == "cmdBotCompact" || id.Name == "compacting") {
				t.Errorf("%s contains %s", name, id.Name)
			}
			return true
		})
		if name == "bot_terminal.go" {
			found := false
			for _, imp := range f.Imports {
				if imp.Path.Value == `"github.com/egoist/mygo/plugins/terminal"` {
					found = true
				}
			}
			if !found {
				t.Error("bot drawer does not import terminal plugin")
			}
		}
	}
}

func TestS3PNoManualProtocolInputOrCompactCopy(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "settings_view.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "TextInput" {
			return true
		}
		for _, arg := range call.Args {
			if u, ok := arg.(*ast.UnaryExpr); ok {
				if field, ok := u.X.(*ast.SelectorExpr); ok && field.Sel.Name == "Kind" {
					t.Error("protocol kind is exposed as a manual text input")
				}
			}
		}
		return true
	})
	for _, pattern := range []string{"*.go", "cds/*.go"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "压缩上下文") {
				t.Errorf("%s contains removed UI copy", name)
			}
		}
	}
}

func TestS3P2ProviderDiscoveryAndSave(t *testing.T) {
	requests := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"found-model"}]}`))
	}))
	defer server.Close()
	app, _ := newTestApp(t)
	store := &testProviderStore{state: provider.State{Settings: map[string]any{}}, keys: map[string]string{}}
	app.deps.Providers = provider.NewProviderService(store, store, server.Client())
	app.settingsInit()
	app.startNewProvider()
	s := &app.settings
	s.providerDraft.ID = "draft"
	s.providerDraft.BaseURL = server.URL
	s.keyDraft = "secret"
	s.modelRows = nil
	view := func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.settingsDrain()
		app.renderProviderModal(c, pal)
	}
	tt := ui.NewTester(view, 1280, 820)
	click(t, tt, "拉取模型")
	waitFrame(t, tt, func() bool { return !s.busy["discover"] })
	select {
	case path := <-requests:
		if !strings.Contains(path, "models") {
			t.Fatalf("discovery path %q", path)
		}
	case <-time.After(time.Second):
		t.Fatalf("no discovery request: %s", s.errorText)
	}
	if strings.Contains(s.errorText, "请至少填写一条模型") || len(s.discoveredModels) != 1 || s.discoveredModels[0] != "found-model" {
		t.Fatalf("discovery=%v error=%q", s.discoveredModels, s.errorText)
	}
	s.modelRows = []providerModelDraft{{}}
	tt.Frame()
	click(t, tt, "返回")
	click(t, tt, "从已拉取模型选择")
	click(t, tt, "found-model")
	if s.modelRows[0].ID != "found-model" {
		t.Fatalf("model row=%+v", s.modelRows[0])
	}
	s.keyDraft = "another-secret"
	tt.Frame()
	click(t, tt, "显示密钥")
	if !s.keyVisible {
		t.Fatal("key remained hidden")
	}
	click(t, tt, "隐藏密钥")
	if s.keyVisible {
		t.Fatal("key remained visible")
	}
	store.sets = 0
	click(t, tt, "保存")
	waitFrame(t, tt, func() bool { return !s.editing })
	if s.editing || store.sets != 1 || store.keys["draft"] != "another-secret" {
		t.Fatalf("editing=%v key writes=%d key=%q error=%q", s.editing, store.sets, store.keys["draft"], s.errorText)
	}
	list, err := app.deps.Providers.List()
	if err != nil || len(list) != 1 || len(list[0].Models) != 1 || list[0].Models[0].ID != "found-model" {
		t.Fatalf("providers=%+v error=%v", list, err)
	}
}

func TestS3P2ProviderDraftNavigationAndReopen(t *testing.T) {
	app, tt := newTestApp(t)
	app.deps.Providers = testProviderService()
	click(t, tt, "设置")
	click(t, tt, "模型与供应商")
	app.startNewProvider()
	s := &app.settings
	s.providerDraft.ID = "unfinished"
	s.keyDraft = "draft key"
	tt.Frame()
	click(t, tt, "通用与外观")
	click(t, tt, "模型与供应商")
	for _, label := range []string{"存在未保存草稿", "继续编辑", "丢弃"} {
		has(t, tt, label)
	}
	click(t, tt, "继续编辑")
	if !s.editing || s.providerDraft.ID != "unfinished" || s.keyDraft != "draft key" {
		t.Fatalf("draft not restored: %+v", s.providerDraft)
	}
	click(t, tt, "关闭")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	click(t, tt, "设置")
	if s.editing || !s.draftPending {
		t.Fatalf("reopen editing=%v pending=%v", s.editing, s.draftPending)
	}
	has(t, tt, "存在未保存草稿")
	click(t, tt, "丢弃")
	if s.editing || s.draftPending || s.providerDraft.ID != "" || s.keyDraft != "" {
		t.Fatalf("draft not discarded: %+v key=%q", s.providerDraft, s.keyDraft)
	}
}

func TestS3P2ACPModelBoundary(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{{ID: "acp-test", Label: "ACP", Kind: "acp", Available: true}, {ID: "native-test", Label: "Native", Kind: "native", Available: true}}
	app.code.tasks = []codeTask{{ID: "task", TabID: "tab", EngineID: "acp-test", ProviderID: "local", Model: "deepseek-v4-flash"}}
	app.code.activeTaskID = "task"
	sess := &codeSession{tabID: "tab"}
	app.code.sessions["tab"] = sess
	view := func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Children(func() { app.codeTopbarStatus(c); app.codeComposerControls(c, pal) })
	}
	tt := ui.NewTester(view, 1280, 820)
	has(t, tt, "引擎模型")
	if tt.HasText("deepseek-v4-flash") {
		t.Fatalf("local model leaked into ACP: %v", tt.Texts())
	}
	click(t, tt, "选择模型")
	if tt.HasText("deepseek-v4-flash") {
		t.Fatalf("local model leaked into ACP menu: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	sess.acpModels = &events.ACPModels{CurrentModelID: "remote", AvailableModels: []events.ACPModel{{ModelID: "remote", Name: "远程模型"}}}
	tt.Frame()
	count := 0
	for _, x := range tt.Texts() {
		if x == "远程模型" {
			count++
		}
	}
	if count != 1 || tt.HasText("deepseek-v4-flash") {
		t.Fatalf("ACP model should appear once in status bar (no duplicate in topbar): %v", tt.Texts())
	}
	sess.acpModels = nil
	app.code.tasks[0].EngineID = "native-test"
	tt.Frame()
	if tt.HasText("选择模型") || tt.HasText("deepseek-v4-flash") {
		t.Fatal("non-ACP tab exposed Bot models")
	}
}

func TestS3P2BotDrawersAndMessagePresentation(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	for _, obsolete := range []string{"记忆", "人设", "权限"} {
		if _, exists := tt.Find(obsolete); exists {
			t.Fatalf("obsolete separate topbar button %q still rendered", obsolete)
		}
	}
	soulBtn := findRect(t, tt, "伙伴详情")
	lastX := soulBtn.X
	click(t, tt, "伙伴详情")
	findRect(t, tt, "伙伴详情抽屉")
	click(t, tt, "权限")
	findRect(t, tt, "伙伴详情抽屉")
	if !app.isBotInspectorDrawerOpen() {
		t.Fatal("topbar fingerprint button lost active state when switching to 权限")
	}
	for _, x := range tt.Texts() {
		if x == "异步终端" || x == "切换到设定抽屉" {
			t.Fatalf("obsolete drawer text %q", x)
		}
	}
	click(t, tt, "关闭抽屉")
	// Bot terminal & file dock toggles align with Code workspace.
	termBtn := findRect(t, tt, "终端")
	fileBtn := findRect(t, tt, "文件")
	if termBtn.X <= lastX || fileBtn.X <= termBtn.X {
		t.Fatalf("bot dock button order: prev=%v term=%+v file=%+v", lastX, termBtn, fileBtn)
	}
	click(t, tt, "终端")
	click(t, tt, "文件")
	termCard := findRect(t, tt, "终端卡片")
	fileCard := findRect(t, tt, "文件卡片")
	if termCard.Y >= fileCard.Y {
		t.Fatalf("bot dock cards should stack vertically like Code: term=%+v file=%+v", termCard, fileCard)
	}
	click(t, tt, "关闭终端")
	click(t, tt, "关闭文件")
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "反射补充") {
			t.Errorf("%s contains obsolete copy", name)
		}
	}
	tt.Key(ui.Ctrl, ui.KeyK)
	for _, text := range tt.Texts() {
		if strings.Contains(text, "反射补充") {
			t.Fatalf("obsolete command %q", text)
		}
	}
	tt.Key(0, ui.KeyEscape)
	th := app.activeThread()
	th.messages = []botMessage{{Role: "user", Content: "普通补充内容", MsgID: "u", Lane: events.LaneReflex}, {Role: "assistant", Content: "回答内容", Model: "hidden-model-id"}}
	tt.Frame()
	has(t, tt, "普通补充内容")
	for _, label := range []string{"撤回并编辑", "复制消息", "从此分支"} {
		findRect(t, tt, label)
	}
	for _, text := range []string{"撤回编辑"} {
		if tt.HasText(text) {
			t.Fatalf("text action %q: %v", text, tt.Texts())
		}
	}
	for _, icon := range []string{"copy", "undo", "branch"} {
		if cds.Icon(icon) == nil {
			t.Fatalf("missing icon %q", icon)
		}
	}
	source, err := os.ReadFile("bot_sidebar.go")
	if err != nil {
		t.Fatal(err)
	}
	mini := strings.SplitN(strings.SplitN(string(source), "func (a *App) miniIconAction", 2)[1], "// --- Modals", 2)[0]
	if !strings.Contains(mini, "Tooltip(label)") || !strings.Contains(mini, "cds.IconView") || strings.Contains(mini, "ui.Text(") {
		t.Fatal("user actions must be icon-only with tooltips")
	}
	click(t, tt, "复制消息")
	if tt.Clipboard() != "普通补充内容" {
		t.Fatalf("clipboard=%q", tt.Clipboard())
	}
	if tt.HasText("hidden-model-id") {
		t.Fatalf("assistant model chip rendered: %v", tt.Texts())
	}
	bz, _ := app.activeCompanionEntry()
	bz.Spec.Model = "side-hidden-model"
	view := func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Children(func() { app.renderBotComposer(c, pal, bz, th, 1280) })
	}
	isolated := ui.NewTester(view, 1280, 820)
	if isolated.HasText("side-hidden-model") {
		t.Fatalf("composer footer must stay pure without duplicate model capsule: %v", isolated.Texts())
	}
}

func TestS3P2RetractUserMessage(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	th := app.activeThread()
	path, err := app.resolveSessionPath(th.tabID)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	records := []agent.Message{{Role: "assistant", Content: "earlier", MsgID: "a"}, {Role: "user", Content: "edit this", MsgID: "u"}, {Role: "assistant", Content: "later", MsgID: "b"}}
	for _, m := range records {
		if err := sessionlog.Append(path, m); err != nil {
			t.Fatal(err)
		}
	}
	th.messages = []botMessage{{Role: "assistant", Content: "earlier", MsgID: "a"}, {Role: "user", Content: "edit this", MsgID: "u"}, {Role: "assistant", Content: "later", MsgID: "b"}}
	tt.Frame()
	click(t, tt, "撤回并编辑")
	waitFrame(t, tt, func() bool { return !th.retracting })
	persisted, malformed, err := sessionlog.Read(path)
	if err != nil || malformed != 0 || len(persisted) != 1 || persisted[0].Content != "earlier" || len(th.messages) != 1 || th.messages[0].Content != "earlier" || th.draft != "edit this" {
		t.Fatalf("journal=%+v malformed=%d error=%v messages=%+v draft=%q", persisted, malformed, err, th.messages, th.draft)
	}
}

type s3p2BlockingProvider struct {
	entered chan struct{}
	release chan struct{}
}

func (p *s3p2BlockingProvider) Complete(ctx context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	select {
	case p.entered <- struct{}{}:
	default:
	}
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
}

func TestS3P2RunningComposerSteers(t *testing.T) {
	for _, method := range []string{"Enter", "发送"} {
		t.Run(method, func(t *testing.T) {
			app, tt := newTestApp(t)
			app.bot.showProcess = true
			addDemo(t, app, tt)
			app.selectCompanion("demo")
			tt.Frame()
			th := app.activeThread()
			p := &s3p2BlockingProvider{entered: make(chan struct{}, 1), release: make(chan struct{})}
			svc := app.deps.Tangma
			if err := svc.Register(th.tabID, tangma.StartedSession{Agent: &agent.Session{Provider: p, Tools: &agent.Registry{}}}); err != nil {
				t.Fatal(err)
			}
			evs := make(chan events.RunSteered, 2)
			done := make(chan error, 1)
			go func() {
				done <- svc.Send(th.tabID, "initial", nil, tangma.Deps{StateDir: app.deps.StateDir, Emit: func(_ string, e events.Event) {
					if v, ok := e.Payload.(events.RunSteered); ok {
						evs <- v
					}
				}})
			}()
			select {
			case <-p.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("turn did not start")
			}
			defer func() {
				select {
				case <-p.release:
				default:
					close(p.release)
				}
				<-done
			}()
			th.running = true
			tt.Frame()
			click(t, tt, "输入")
			tt.Type("steer text")
			if method == "Enter" {
				tt.Key(0, ui.KeyEnter)
			} else {
				click(t, tt, "发送")
			}
			if th.draft != "" {
				t.Fatalf("draft not sent: %q", th.draft)
			}
			// Steer runs asynchronously; allow it to reach the coordinator before the safe point.
			time.Sleep(100 * time.Millisecond)
			close(p.release)
			select {
			case ev := <-evs:
				if ev.Mode != events.SteerInject || ev.Text != "steer text" {
					t.Fatalf("steer=%+v", ev)
				}
				if !app.onBotEvent(events.Event{SessionID: th.tabID, Payload: ev}) || len(th.messages) == 0 || th.messages[len(th.messages)-1].Role != "user" {
					t.Fatalf("steer was not recorded as a user message: %+v", th.messages)
				}
				tt.Frame()
				has(t, tt, "steer text")
			case <-time.After(5 * time.Second):
				t.Fatalf("no steer event; draft=%q", th.draft)
			}
		})
	}
}

func TestBotFollowupMessageOrderDuringStreaming(t *testing.T) {
	app, tt := newTestApp(t)
	app.bot.showProcess = true
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	th := app.activeThread()
	p := &s3p2BlockingProvider{entered: make(chan struct{}, 1), release: make(chan struct{})}
	svc := app.deps.Tangma
	if err := svc.Register(th.tabID, tangma.StartedSession{Agent: &agent.Session{Provider: p, Tools: &agent.Registry{}}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- svc.Send(th.tabID, "initial", nil, tangma.Deps{StateDir: app.deps.StateDir, Emit: func(string, events.Event) {}})
	}()
	<-p.entered
	defer func() {
		select {
		case <-p.release:
		default:
			close(p.release)
		}
		<-done
	}()

	th.messages = []botMessage{{Role: "user", Content: "first question", MsgID: "u1", Lane: events.LaneDeep}}
	th.running = true
	th.streamTools = []botToolCall{{ID: "call-1", Name: "web_search", Status: events.ToolStatusRunning, Args: `{"query":"test"}`}}
	th.streamText = "正在整理的回答"
	tt.Frame()

	click(t, tt, "输入")
	tt.Type("后发追问消息")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()

	streamRect := findRect(t, tt, "正在整理的回答")
	followupRect := findRect(t, tt, "后发追问消息")
	if followupRect.Y <= streamRect.Y {
		t.Fatalf("follow-up message appeared above streaming reply: stream=%+v followup=%+v", streamRect, followupRect)
	}

	app.onBotEvent(events.Event{
		SessionID: th.tabID,
		Payload:   events.RunSteered{Mode: events.SteerInject, Text: "后发追问消息", MessageID: "u2"},
	})
	app.onBotEvent(events.Event{
		SessionID: th.tabID,
		Payload:   events.TextDelta{Text: "追问后的新回复"},
	})
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	firstReplyRect := findRect(t, tt, "调用 1 项工具")
	followupRect = findRect(t, tt, "后发追问消息")
	secondReplyRect := findRect(t, tt, "追问后的新回复")
	if !(firstReplyRect.Y < followupRect.Y && followupRect.Y < secondReplyRect.Y) {
		t.Fatalf("expected chronological Y order (first < followup < second), got %+v / %+v / %+v", firstReplyRect, followupRect, secondReplyRect)
	}
}

func TestBotRetractWhileRunningAndUnpersisted(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	th := app.activeThread()

	// 1. Active run in progress: user message just sent must show retract button and stop+retract cleanly.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	p := &s3p2BlockingProvider{entered: entered, release: release}
	svc := app.deps.Tangma
	if err := svc.Register(th.tabID, tangma.StartedSession{Agent: &agent.Session{Provider: p, Tools: &agent.Registry{}}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- svc.Send(th.tabID, "just sent msg", nil, tangma.Deps{StateDir: app.deps.StateDir, Emit: func(string, events.Event) {}})
	}()
	<-entered
	th.messages = []botMessage{{Role: "user", Content: "just sent msg", MsgID: "optimistic-u1", Lane: events.LaneDeep}}
	th.running = true
	tt.Frame()

	findRect(t, tt, "撤回并编辑")
	click(t, tt, "撤回并编辑")
	waitFrame(t, tt, func() bool { return !th.retracting })
	if len(th.messages) != 0 || th.draft != "just sent msg" {
		t.Fatalf("running retract failed: messages=%+v draft=%q", th.messages, th.draft)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked turn did not exit after retract")
	}

	// 2. Unpersisted failed message (journal missing) still retracts cleanly into draft.
	th.draft = ""
	th.running = false
	th.turnDone = nil
	th.messages = []botMessage{{Role: "user", Content: "failed msg", MsgID: "unpersisted-u2", Lane: events.LaneDeep}}
	tt.Frame()
	click(t, tt, "撤回并编辑")
	waitFrame(t, tt, func() bool { return !th.retracting })
	if len(th.messages) != 0 || th.draft != "failed msg" {
		t.Fatalf("unpersisted retract failed: messages=%+v draft=%q", th.messages, th.draft)
	}
}

type s3p3ReasoningProvider struct{ fail bool }

func (p s3p3ReasoningProvider) Complete(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	for _, frame := range []agent.Frame{{Type: agent.FrameReasoning, Text: "thinking"}, {Type: agent.FrameDelta, Text: "answer"}, {Type: agent.FrameDone}} {
		if err := emit(frame); err != nil {
			return nil, err
		}
	}
	if p.fail {
		return nil, errors.New("provider failed")
	}
	return nil, nil
}

func TestS3P3ReasoningJournalAndRestore(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("error=%v", fail), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			s := agent.Session{Provider: s3p3ReasoningProvider{fail: fail}, Tools: &agent.Registry{}, Append: func(m agent.Message) error { return tangma.AppendMessage(path, m) }}
			err := s.Run(context.Background(), "hello", func(agent.Frame) error { return nil })
			if (err != nil) != fail {
				t.Fatalf("Run: %v", err)
			}
			messages, err := tangma.LoadSession(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(messages) != 2 || messages[1].Reasoning != "thinking" || messages[1].Content != "answer" {
				t.Fatalf("journal: %+v", messages)
			}
			converted := convertAgentMessages(messages)
			if len(converted) != 2 || converted[1].Reasoning != "thinking" {
				t.Fatalf("converted: %+v", converted)
			}
			reloaded := agent.Session{Messages: messages}
			for _, m := range reloaded.ContextSnapshot() {
				if m.Reasoning != "" {
					t.Fatalf("reasoning leaked: %+v", m)
				}
			}
		})
	}
}

func TestS3P3WindowAndTheme(t *testing.T) {
	_, tt := newTestApp(t)
	for _, label := range []string{"最小化", "最大化", "还原", "关闭"} {
		if _, ok := tt.Find(label); ok {
			t.Fatalf("headless window control %q", label)
		}
	}
	for _, maximized := range []bool{false, true} {
		var called int
		view := ui.NewTester(func(c *ui.Context) {
			pal, _, _ := cds.Resolve(c, cds.ThemeLight)
			cds.WindowControls(c, pal, maximized, func() { called++ }, func() { called++ }, func() { called++ })
		}, 400, 100)
		middle := "最大化"
		if maximized {
			middle = "还原"
		}
		for _, label := range []string{"最小化", middle, "关闭"} {
			click(t, view, label)
		}
		if called != 3 {
			t.Fatalf("window callbacks=%d", called)
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "../../main_nativeui.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		typ, ok := lit.Type.(*ast.SelectorExpr)
		if !ok || typ.Sel.Name != "WindowOptions" {
			return true
		}
		values := map[string]string{}
		for _, elt := range lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok {
					switch v := kv.Value.(type) {
					case *ast.Ident:
						values[key.Name] = v.Name
					case *ast.BasicLit:
						values[key.Name] = v.Value
					}
				}
			}
		}
		if values["Frameless"] != "true" || values["CornerRadius"] != "12" || values["TitleBarStyle"] != "" || values["TitleBarHeight"] != "" {
			t.Fatalf("window options: %v", values)
		}
		found = true
		return true
	})
	if !found {
		t.Fatal("WindowOptions missing")
	}
	mainSource, err := os.ReadFile("../../main_nativeui.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainSource), "applyWindowCornerPreference") {
		t.Fatal("obsolete corner preference call")
	}
	src, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(string(src), "func (a *App) setThemeMode", 2)
	if len(parts) != 2 {
		t.Fatal("setThemeMode missing")
	}
	body := strings.SplitN(parts[1], "func parseThemeMode", 2)[0]
	if !strings.Contains(body, "mygo.Theme.SetSource") || !strings.Contains(body, "a.themeObserver") || !strings.Contains(body, "obs(val)") {
		t.Fatal("theme source or observer call missing")
	}

}

func TestS3P3SettingsDraftAndCloseHooks(t *testing.T) {
	src, err := os.ReadFile("settings_providers.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, icon := range []string{`eyeIcon := "eye"`, `eyeIcon = "eye-off"`, `cds.IconButton(c, pal, eyeIcon, eyeTip`} {
		if !strings.Contains(string(src), icon) {
			t.Fatalf("key icon missing %s", icon)
		}
	}
	for _, icon := range []string{"eye", "eye-off"} {
		if cds.Icon(icon) == nil {
			t.Fatalf("icon %s missing", icon)
		}
	}
	for _, method := range []string{"escape", "close"} {
		t.Run(method, func(t *testing.T) {
			app, tt := newTestApp(t)
			app.deps.Providers = testProviderService()
			click(t, tt, "设置")
			click(t, tt, "模型与供应商")
			app.startNewProvider()
			s := &app.settings
			s.providerDraft.ID = "draft"
			s.keyDraft = "secret"
			tt.Frame()
			tt.Advance(400 * time.Millisecond)
			tt.Frame()
			if !s.editing {
				t.Fatal("draft collapsed while idle")
			}
			click(t, tt, "通用与外观")
			if s.editing || !s.draftPending {
				t.Fatalf("navigation editing=%v pending=%v", s.editing, s.draftPending)
			}
			click(t, tt, "模型与供应商")
			has(t, tt, "存在未保存草稿")
			click(t, tt, "继续编辑")
			if !s.editing || s.providerDraft.ID != "draft" || s.keyDraft != "secret" {
				t.Fatalf("draft lost: %+v", s.providerDraft)
			}
			click(t, tt, "关闭")
			if s.editing || !s.draftPending {
				t.Fatalf("cancel editing=%v pending=%v", s.editing, s.draftPending)
			}
			count := 0
			app.AddSettingsCloseHook(func() { count++ })
			if method == "escape" {
				tt.Key(0, ui.KeyEscape)
			} else {
				click(t, tt, "关闭设置")
			}
			if app.settingsOpen || s.editing || !s.draftPending || count != 1 {
				t.Fatalf("close open=%v editing=%v pending=%v hooks=%d", app.settingsOpen, s.editing, s.draftPending, count)
			}
			click(t, tt, "设置")
			has(t, tt, "存在未保存草稿")
		})
	}
}

func TestS3P3MemoryDocuments(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	bz, ok := app.activeCompanionEntry()
	if !ok {
		t.Fatal("no companion")
	}
	paths := []string{filepath.Join(app.deps.Dir, "USER.md"), filepath.Join(filepath.Dir(bz.PersonaPath), "MEMORY.md"), filepath.Join(filepath.Dir(bz.PersonaPath), "topics", "topic.md")}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			view := ui.NewTester(func(c *ui.Context) {
				pal, _, _ := cds.Resolve(c, cds.ThemeLight)
				ui.Column(c).Fill().Children(func() {
					app.renderMemorySectionCard(c, pal, "打开文档", "old", "empty", path, filepath.Base(path), true)
				})
				app.renderBotDocModal(c, pal)
			}, 1000, 900)
			click(t, view, "打开文档")
			if !app.bot.docOpen || app.bot.docPath != path || app.bot.docContent != "old" {
				t.Fatalf("document: docOpen=%v docPath=%q docContent=%q", app.bot.docOpen, app.bot.docPath, app.bot.docContent)
			}
			app.bot.docContent = "# saved"
			view.Frame()
			click(t, view, "保存")
			data, err := os.ReadFile(path)
			if err != nil || string(data) != "# saved" {
				t.Fatalf("file=%q error=%v", data, err)
			}
		})
	}
	hit := indexdb.Hit{Title: "匹配条目", Path: paths[2]}
	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Children(func() { app.renderMemoryHitCard(c, pal, hit, true) })
		app.renderBotDocModal(c, pal)
	}, 1000, 900)
	click(t, view, "匹配条目")
	if !app.bot.docOpen || app.bot.docPath != paths[2] || app.bot.docContent != "# saved" {
		t.Fatalf("hit document path=%q content=%q", app.bot.docPath, app.bot.docContent)
	}
}

func TestS3P3ACPPowerAndModelEvent(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	called := make(chan string, 1)
	app.deps.ACP = acphost.NewService(acphost.Deps{ResolveProjectPath: func(path string) (string, error) { called <- path; return "", errors.New("test startup stopped") }})
	app.code.engines = []acphost.EngineInfo{{ID: "acp-test", Label: "ACP", Kind: "acp", Available: true}}
	app.code.tasks = []codeTask{{ID: "task", TabID: "tab", ProjectPath: "test-project", EngineID: "acp-test"}}
	app.code.activeTaskID = "task"
	sess := &codeSession{tabID: "tab"}
	app.code.sessions["tab"] = sess
	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Column(c).Fill().Children(func() { app.codeTopbarStatus(c); app.codeComposerControls(c, pal) })
	}, 1280, 820)
	has(t, view, "引擎模型")
	app.startCodeACPSession(app.activeCodeTask(), app.code.engines[0])
	select {
	case got := <-called:
		if got != "test-project" {
			t.Fatalf("project %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("StartSession was not called")
	}
	waitFrame(t, view, func() bool { return !sess.starting })
	if !strings.Contains(sess.lastError, "test startup stopped") {
		t.Fatalf("startup error=%q", sess.lastError)
	}
	models := &events.ACPModels{CurrentModelID: "remote", AvailableModels: []events.ACPModel{{ModelID: "remote", Name: "远程模型"}}}
	ev := events.Event{Envelope: events.Envelope{SessionID: "tab"}, Payload: events.ModelsUpdated{Models: models}}
	if !app.onCodeEvent(ev) || sess.acpModels != models {
		t.Fatalf("models event not applied: %+v", sess.acpModels)
	}
	view.Frame()
	click(t, view, "选择模型")
	has(t, view, "远程模型")
}

func TestS3P3MemoryDrawerWiring(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	bz, ok := app.activeCompanionEntry()
	if !ok {
		t.Fatal("missing companion")
	}
	base := filepath.Dir(bz.PersonaPath)
	app.bot.memCompanion = bz.Spec.Slug
	app.bot.memDirty = false
	app.bot.memLoading = false
	app.bot.memTopics = []botTopicFile{{Name: "topic.md", Content: "topic"}}
	for _, tc := range []struct{ label, path string }{
		{"伙伴长期记忆", filepath.Join(base, "MEMORY.md")},
		{"预览或编辑 topic.md", filepath.Join(base, "topics", "topic.md")},
		{"编辑全局用户偏好", filepath.Join(app.deps.Dir, "USER.md")},
	} {
		if err := os.MkdirAll(filepath.Dir(tc.path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tc.path, []byte("document"), 0600); err != nil {
			t.Fatal(err)
		}
		view := ui.NewTester(func(c *ui.Context) {
			pal, _, _ := cds.Resolve(c, cds.ThemeLight)
			ui.Column(c).Fill().Children(func() { app.renderMemoryDrawerBody(c, pal) })
			app.renderBotDocModal(c, pal)
		}, 1200, 1600)
		click(t, view, tc.label)
		if !app.bot.docOpen || app.bot.docPath != tc.path || app.bot.docContent != "document" {
			t.Fatalf("%s: path=%q content=%q", tc.label, app.bot.docPath, app.bot.docContent)
		}
		if filepath.Base(tc.path) == "USER.md" {
			app.settingsInit()
			app.bot.docContent = "全局偏好已修改"
			view.Frame()
			click(t, view, "保存")
			if app.settings.instructions != "全局偏好已修改" || app.settings.savedInstructions != app.settings.instructions {
				t.Fatal("settings still show the previous global instructions")
			}
		}
		app.bot.docOpen = false
	}
}

func TestCodeACPModelCascadeAndConfigModels(t *testing.T) {
	// 1. Codex-style model[effort] grouping & cascade menu.
	codexModels := []events.ACPModel{
		{ModelID: "gpt-6.2-sol[low]", Name: "6.2 Sol (low)"},
		{ModelID: "gpt-6.2-sol[medium]", Name: "6.2 Sol (medium)"},
		{ModelID: "gpt-6.2-sol[xhigh]", Name: "6.2 Sol (xhigh)"},
		{ModelID: "gpt-6.2-astra[low]", Name: "6.2 Astra (low)"},
		{ModelID: "gpt-6.2-astra[high]", Name: "6.2 Astra (high)"},
	}
	groups := groupACPModels(codexModels)
	if len(groups) != 2 {
		t.Fatalf("unexpected grouping: groups=%d", len(groups))
	}
	if groups[0].BaseName != "6.2 Sol" || len(groups[0].Variants) != 3 {
		t.Fatalf("unexpected first group: %+v", groups[0])
	}

	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{{ID: "codex-acp", Label: "Codex", Kind: "acp", Available: true}}
	app.code.tasks = []codeTask{{ID: "task", TabID: "tab", EngineID: "codex-acp"}}
	app.code.activeTaskID = "task"
	sess := &codeSession{
		tabID: "tab",
		acpModels: &events.ACPModels{
			CurrentModelID:  "gpt-6.2-sol[medium]",
			AvailableModels: codexModels,
		},
		configOptions: []events.ACPConfigOption{{
			ID:           "thought_level",
			Name:         "Thinking Level",
			Category:     "thought_level",
			Type:         "select",
			CurrentValue: "high",
			Options:      json.RawMessage(`[{"value":"low","name":"low"},{"value":"high","name":"high"}]`),
		}},
	}
	app.code.sessions["tab"] = sess
	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			app.codeComposerControls(c, pal)
		})
	}, 960, 640)
	has(t, view, "6.2 Sol · Medium")
	findRect(t, view, "选择模型")

	// 2. Claude Code configOptions-only fallback populates available ACP models.
	claudeSess := &codeSession{
		tabID: "claude-tab",
		configOptions: []events.ACPConfigOption{{
			ID:           "model",
			Category:     "model",
			Type:         "select",
			CurrentValue: "default",
			Options: json.RawMessage(`[
				{"value":"default","name":"Default (Sonnet 4.7)"},
				{"value":"opus","name":"Opus 4.7"}
			]`),
		}},
	}
	models, currentID := codeAvailableACPModels(claudeSess)
	if currentID != "default" || len(models) != 2 || models[1].ModelID != "opus" {
		t.Fatalf("claude configOptions models not parsed: current=%q models=%+v", currentID, models)
	}
}

func TestCodeConversationMinWidth(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.activeProject = app.deps.Dir
	app.code.engines = []acphost.EngineInfo{{ID: "native-test", Label: "Native", Kind: "native", Available: true}}
	app.code.tasks = []codeTask{{
		ID:          "task",
		TabID:       "tab",
		ProjectPath: app.deps.Dir,
		EngineID:    "native-test",
		Sessions:    []codedb.TaskSession{{ID: "tab", TaskID: "task", EngineID: "native-test"}},
	}}
	app.code.activeTaskID = "task"
	app.code.sessions["tab"] = &codeSession{tabID: "tab"}
	app.code.dockTerminal = true
	app.code.splitPercent = 20 // try to crush main conversation pane below minimum

	view := ui.NewTester(func(c *ui.Context) {
		_, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Box(c).Fill().Children(func() {
			app.codeMain(c)
		})
	}, 900, 720)
	pane := findRect(t, view, "代码对话区")
	if pane.W < codeMinMainWidthDIP {
		t.Fatalf("conversation pane width=%v < min %v", pane.W, codeMinMainWidthDIP)
	}
}

func TestAssistantBubbleAndSVGActions(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	th := app.activeThread()
	th.messages = []botMessage{
		{Role: "user", Content: "用户问题", MsgID: "u1"},
		{Role: "assistant", Content: "助手回复内容"},
	}
	tt.Frame()
	for _, x := range tt.Texts() {
		if x == "复制" {
			t.Fatalf("plain text copy button should be replaced by SVG icon: %v", tt.Texts())
		}
	}
	click(t, tt, "复制回复")
	if tt.Clipboard() != "助手回复内容" {
		t.Fatalf("bot reply clipboard=%q", tt.Clipboard())
	}
	findRect(t, tt, "从此分支")

	// Code view assistant reply bubble & SVG copy button.
	app.ensureCodeInit()
	app.code.activeProject = app.deps.Dir
	app.code.engines = []acphost.EngineInfo{{ID: "native-test", Label: "Native", Kind: "native", Available: true}}
	app.code.tasks = []codeTask{{
		ID:          "task",
		TabID:       "tab",
		ProjectPath: app.deps.Dir,
		EngineID:    "native-test",
		Sessions:    []codedb.TaskSession{{ID: "tab", TaskID: "task", EngineID: "native-test"}},
	}}
	app.code.activeTaskID = "task"
	sess := &codeSession{
		tabID: "tab",
		items: []*codeChatItem{
			{id: 1, kind: codeItemUser, text: "代码问题", done: true},
			{id: 2, kind: codeItemAssistant, text: "代码回复结论", done: true},
		},
	}
	app.code.sessions["tab"] = sess
	codeView := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Column(c).Fill().Children(func() {
			app.renderCodeTurn(c, pal, sess, sess.items[1:], 1, true)
		})
	}, 900, 500)
	has(t, codeView, "代码回复结论")
	click(t, codeView, "复制回复")
	if codeView.Clipboard() != "代码回复结论" {
		t.Fatalf("code reply clipboard=%q", codeView.Clipboard())
	}
}

func TestMemoryDrawerScopeSwitch(t *testing.T) {
	app, tt := newTestApp(t)
	alphaBase := filepath.Join(app.deps.CompanionDir(), "alpha")
	betaBase := filepath.Join(app.deps.CompanionDir(), "beta")
	for _, spec := range []struct {
		base, name, mem, topicName, topicBody string
	}{
		{alphaBase, "阿尔法", "alpha memory", "alpha-topic.md", "a"},
		{betaBase, "贝塔", "beta memory", "beta-topic.md", "b"},
	} {
		if err := os.MkdirAll(filepath.Join(spec.base, "topics"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.base, "persona.md"), []byte("---\nname: "+spec.name+"\npermission_mode: ask\n---\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.base, "MEMORY.md"), []byte(spec.mem), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.base, "topics", spec.topicName), []byte(spec.topicBody), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.base, "topics", "epoch-171df23e93ad01f6.md"), []byte("# main · Epoch 13"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	app.reloadCompanions()
	tt.Frame()
	click(t, tt, "阿尔法")
	tt.Frame()
	click(t, tt, "伙伴详情")
	click(t, tt, "人设记忆")
	waitFrame(t, tt, func() bool { return !app.bot.memLoading })

	has(t, tt, "alpha-topic.md")
	if tt.HasText("epoch-171df23e93ad01f6.md") {
		t.Fatalf("compaction epoch file leaked into memory topics: %v", tt.Texts())
	}
	if tt.HasText("beta-topic.md") || tt.HasText("beta memory") {
		t.Fatalf("current-companion scope leaked beta docs: %v", tt.Texts())
	}

	if tt.HasText("当前伙伴") || tt.HasText("全部伙伴") {
		t.Fatalf("removed scope toggle buttons still visible: %v", tt.Texts())
	}

	click(t, tt, "贝塔")
	tt.Frame()
	waitFrame(t, tt, func() bool { return !app.bot.memLoading && app.bot.memCompanion == "beta" })
	has(t, tt, "beta-topic.md")
	if tt.HasText("beta memory") {
		t.Fatalf("collapsed 长期记忆 should not render an extra preview line: %v", tt.Texts())
	}
	click(t, tt, "长期记忆")
	has(t, tt, "beta memory")
	if tt.HasText("alpha-topic.md") {
		t.Fatalf("switching to beta kept alpha docs: %v", tt.Texts())
	}
}

func TestAppearanceAccentSettingsAndCustomPalette(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "设置")
	click(t, tt, "通用与外观")
	has(t, tt, "主题色")
	click(t, tt, "主题色 深海蓝")
	if app.accentColorHex() != "#2563eb" {
		t.Fatalf("accentHex=%q, want #2563eb", app.accentColorHex())
	}
	click(t, tt, "自定义调色板")
	has(t, tt, "自定义主题色")
	// Switching settings category auto-collapses custom palette popover.
	click(t, tt, "关于")
	if app.accentCustomOpen || tt.HasText("自定义主题色") {
		t.Fatalf("custom palette did not auto-collapse on category switch: open=%v", app.accentCustomOpen)
	}
	click(t, tt, "通用与外观")
	click(t, tt, "自定义调色板")
	has(t, tt, "自定义主题色")
	app.SetSettingsOpen(false)
	tt.Frame()
	if app.accentCustomOpen {
		t.Fatal("custom palette remained open after closing settings")
	}
}

func TestProviderInlineErrorAndChevronOnlyPicker(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Providers = testProviderService()
	app.startNewProvider()
	s := &app.settings
	s.providerDraft.ID = ""
	s.discoveredModels = []string{"model-a", "model-b"}
	s.modelRows = []providerModelDraft{{ID: "model-a"}}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.settingsDrain()
		app.renderProviderModal(c, pal)
	}, 1280, 820)

	click(t, view, "拉取模型")
	has(t, view, "供应商标识需为")
	for _, txt := range view.Texts() {
		if txt == "选择" {
			t.Fatalf("discovered model picker should be icon-only chevron, found text %q", txt)
		}
	}
	click(t, view, "从已拉取模型选择")
	has(t, view, "model-b")
}

func TestStopButtonIconOnlyAndTopbarModelSteadyWhileRunning(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	th := app.activeThread()
	th.running = true
	th.activeModel = "deepseek-v4-flash"
	tt.Frame()

	for _, x := range tt.Texts() {
		if x == "停止" || x == "正在停止" {
			t.Fatalf("stop button rendered redundant text %q: %v", x, tt.Texts())
		}
	}
	findRect(t, tt, "停止生成")
	// Model chip should keep its label in topbar without greyed replacement.
	has(t, tt, "deepseek-v4-flash")
}

func TestToolCallsDefaultCollapsedWithConciseSummary(t *testing.T) {
	app, tt := newTestApp(t)
	app.bot.showProcess = true
	addDemo(t, app, tt)
	app.selectCompanion("demo")
	tt.Frame()
	th := app.activeThread()
	th.messages = []botMessage{{
		Role: "assistant",
		Tools: []botToolCall{{
			ID:     "t1",
			Name:   "write",
			Status: events.ToolStatusSuccess,
			Args:   `{"path":"pelican.html","content":"<!DOCTYPE html>SECRET_RAW_BODY"}`,
			Output: "FILE_WRITTEN_DETAIL",
		}},
	}}
	tt.Frame()
	if tt.HasText("SECRET_RAW_BODY") || tt.HasText("FILE_WRITTEN_DETAIL") || tt.HasText("pelican.html") {
		t.Fatalf("completed tool turn should start collapsed: %v", tt.Texts())
	}
	click(t, tt, "调用 1 项工具")
	tt.Advance(250 * time.Millisecond)
	if tt.HasText("SECRET_RAW_BODY") || tt.HasText("FILE_WRITTEN_DETAIL") {
		t.Fatalf("tool call details should stay collapsed until clicked: %v", tt.Texts())
	}
	has(t, tt, "pelican.html")
	click(t, tt, "写入文件 write")
	tt.Advance(250 * time.Millisecond)
	has(t, tt, "FILE_WRITTEN_DETAIL")
	click(t, tt, "写入文件 write")
	tt.Advance(250 * time.Millisecond)
	if tt.HasText("FILE_WRITTEN_DETAIL") {
		t.Fatal("tool details stayed expanded")
	}
}

func TestBotSocialCardFullAreaClickAndNestedActionIsolation(t *testing.T) {
	app, tt := newTestApp(t)
	addDemo(t, app, tt)
	if app.bot.activeCompanion != "tangbao" {
		app.selectCompanion("tangbao")
	}
	tt.Frame()
	if app.bot.activeCompanion != "tangbao" {
		t.Fatalf("activeCompanion = %q, want tangbao", app.bot.activeCompanion)
	}

	// Hovering inactive Companion keeps its model logo and stationary "+" button
	// with zero hover-swapped delete button; clicking "+" creates a side chat cleanly.
	demoRow := findRect(t, tt, "演示伙伴")
	tt.Move(demoRow.X+12, demoRow.Y+demoRow.H/2)
	tt.Frame()
	if _, ok := tt.Find("删除伙伴 演示伙伴"); ok {
		t.Fatal("hovering companion card must not reveal swapped 删除伙伴 button")
	}
	newChatRect := findRect(t, tt, "新建会话 演示伙伴")
	tt.Press(newChatRect.X+newChatRect.W/2, newChatRect.Y+newChatRect.H/2)
	tt.Release(newChatRect.X+newChatRect.W/2, newChatRect.Y+newChatRect.H/2)
	tt.Frame()
	waitFrame(t, tt, func() bool { return len(app.bot.chatsBySlug["demo"]) >= 2 })
	if app.bot.activeCompanion != "demo" {
		t.Fatalf("expected clicking stationary 新建会话 演示伙伴 to select demo, got %q", app.bot.activeCompanion)
	}
	app.selectCompanion("tangbao")
	tt.Frame()

	// Click demo row directly in sidebar to switch cleanly.
	click(t, tt, "演示伙伴")
	tt.Frame()
	if app.bot.activeCompanion != "demo" {
		t.Fatalf("clicking demo in sidebar did not select demo: activeCompanion=%q", app.bot.activeCompanion)
	}

	// Switch back to tangbao cleanly via direct sidebar card (below the section header, distinct from top workspace switcher).
	newCompanionRect := findRect(t, tt, "新建伙伴")
	tt.ClickAt(newCompanionRect.X-40, newCompanionRect.Y+newCompanionRect.H+22)
	tt.Frame()
	if app.bot.activeCompanion != "tangbao" {
		t.Fatalf("clicking tangbao in sidebar did not select tangbao: activeCompanion=%q", app.bot.activeCompanion)
	}
}

func TestGlobalModelPickerAndRemovedModel(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Providers = testProviderService()
	cfg := provider.ProviderConfig{ID: "catalog", Name: "本地模型", Kind: provider.ProviderKindChatCompletions, BaseURL: "http://127.0.0.1", Enabled: true, Models: []provider.ProviderModel{{ID: "first"}, {ID: "second"}}}
	if _, err := app.deps.Providers.Upsert(cfg); err != nil {
		t.Fatal(err)
	}
	if err := app.deps.Providers.SetKey(cfg.ID, "test"); err != nil {
		t.Fatal(err)
	}
	app.settingsInit()
	app.settingsProviders()
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := app.resolvePalette(c)
		ui.Column(c).Fill().Children(func() { app.settingsModels(c, pal) })
	}, 800, 640)
	click(t, tt, "选择全局默认模型")
	click(t, tt, "second")
	settings, err := app.deps.LoadSettings()
	if err != nil || settings[provider.DefaultModelSetting] != "catalog\x00second" {
		t.Fatalf("setting %v %v", settings, err)
	}
	app.refreshProviders()
	p, m := app.botRunModel(tangma.CompanionSpec{})
	if p != "catalog" || m != "second" {
		t.Fatalf("resolved %q %q", p, m)
	}
	cfg.Models = cfg.Models[:1]
	if _, err := app.deps.Providers.Upsert(cfg); err != nil {
		t.Fatal(err)
	}
	app.refreshProviders()
	if _, _, err := provider.ResolveModel(app.bot.providers, app.settings.defaultModel, "catalog", "second"); err == nil {
		t.Fatal("removed override accepted")
	}
	if p, m := app.botRunModel(tangma.CompanionSpec{}); p != "catalog" || m != "first" {
		t.Fatal("obsolete default", p, m)
	}
}

func TestProviderModalImageModelsAndFlatDiscoverModal(t *testing.T) {
	app, _ := newTestApp(t)
	app.deps.Providers = testProviderService()
	app.startNewProvider()
	s := &app.settings
	s.providerDraft.ID = "openai"
	s.discoveredProviderID = "openai"
	s.hasDiscovered = true
	s.discoveredModels = []string{"gpt-5", "gpt-image-1"}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		app.settingsDrain()
		app.renderProviderModal(c, pal)
	}, 1280, 820)

	has(t, view, "生图模型")
	click(t, view, "添加生图模型")
	has(t, view, "从拉取列表导入")

	// Open discover sub-view and verify it is flat (no outer 保存/删除 buttons).
	s.discoverModalOpen = true
	view.Frame()
	has(t, view, "拉取模型")
	has(t, view, "返回")
	has(t, view, "导入所选")
	if view.HasText("保存") || view.HasText("删除") {
		t.Fatalf("discover modal must not nest outer 保存/删除 actions: texts=%v", view.Texts())
	}
}

func TestAppCachesPaletteAndThemeByDarkAndAccent(t *testing.T) {
	app := NewApp(Deps{})
	app.themeMode = int(cds.ThemeLight)

	var th1, th2, th3, th4 *ui.Theme
	tt := ui.NewTester(func(c *ui.Context) {
		_, th1, _, _ = app.resolvePaletteAndTheme(c)
		_, th2, _, _ = app.resolvePaletteAndTheme(c)
	}, 400, 300)
	tt.Frame()
	if th1 == nil || th1 != th2 {
		t.Fatal("expected resolvePaletteAndTheme to return the cached *ui.Theme pointer")
	}

	app.themeMode = int(cds.ThemeDark)
	ttDark := ui.NewTester(func(c *ui.Context) {
		_, th3, _, _ = app.resolvePaletteAndTheme(c)
	}, 400, 300)
	ttDark.Frame()
	if th3 == nil || th3 == th1 || !th3.Dark {
		t.Fatal("expected dark mode switch to invalidate and rebuild cached *ui.Theme")
	}

	_ = app.applyAccentHex("#2563eb", false)
	ttAccent := ui.NewTester(func(c *ui.Context) {
		_, th4, _, _ = app.resolvePaletteAndTheme(c)
	}, 400, 300)
	ttAccent.Frame()
	if th4 == nil || th4 == th3 {
		t.Fatal("expected accent change to invalidate and rebuild cached *ui.Theme")
	}
}

func TestAppDebouncedSaveCoalescesAndFlushesOnClose(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	saved := make(map[string]any)
	app := NewApp(Deps{
		SaveSetting: func(key string, value any) error {
			mu.Lock()
			calls++
			saved[key] = value
			mu.Unlock()
			return nil
		},
	})
	app.settingDebounceWindow = 5 * time.Second

	app.saveSettingDebounced("native.ui.sidebarWidth", float64(240))
	app.saveSettingDebounced("native.ui.sidebarWidth", float64(280))
	app.saveSettingDebounced("native.ui.sidebarWidth", float64(312))

	mu.Lock()
	if calls != 0 {
		mu.Unlock()
		t.Fatalf("expected 0 writes before debounce/flush, got %d", calls)
	}
	mu.Unlock()

	app.Close()

	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected 1 coalesced write on Close, got %d", calls)
	}
	if got := saved["native.ui.sidebarWidth"]; got != float64(312) {
		t.Fatalf("expected final coalesced value 312, got %v", got)
	}
}
