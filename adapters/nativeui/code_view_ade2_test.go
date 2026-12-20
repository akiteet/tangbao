package nativeui

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	myterminal "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/terminal"
)

func TestBrandDetectionExpandedModelsAndQoder(t *testing.T) {
	cases := []struct {
		hint string
		want string
	}{
		{"qfmodel", "qoder"},
		{"qodercn", "qoder"},
		{"llama-3.3-70b-instruct", "meta"},
		{"meta-llama/Llama-4-Maverick", "meta"},
		{"command-r-plus", "cohere"},
		{"doubao-1.5-pro", "doubao"},
		{"hunyuan-turbos-latest", "hunyuan"},
		{"step-2-16k", "stepfun"},
		{"yi-lightning", "yi"},
		{"baichuan4-turbo", "baichuan"},
		{"spark-max", "spark"},
		{"sonar-reasoning-pro", "perplexity"},
		{"huggingface-zephyr", "huggingface"},
	}
	for _, tc := range cases {
		if got := cds.DetectBrand(tc.hint); got != tc.want {
			t.Errorf("DetectBrand(%q) = %q, want %q", tc.hint, got, tc.want)
		}
		if !cds.HasBrandIcon(tc.hint) {
			t.Errorf("HasBrandIcon(%q) = false, want true", tc.hint)
		}
	}
}

func TestCodeADEQoderCNModelPopoverThoughtLevelAndCancelReset(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{{ID: "qodercn", Label: "QoderCN", Kind: "acp", Available: true}}
	app.code.tasks = []codeTask{{
		ID:       "task-qoder",
		TabID:    "tab-qoder",
		EngineID: "qodercn",
		Sessions: []codedb.TaskSession{{ID: "tab-qoder", TaskID: "task-qoder", EngineID: "qodercn"}},
	}}
	app.code.activeTaskID = "task-qoder"

	sess := &codeSession{
		tabID:      "tab-qoder",
		engineID:   "qodercn",
		stopReason: string(events.RunStatusCancelled),
		catalogResult: &codeCapabilityResult{
			choices: acphost.CapabilityChoices{
				Reasoning: map[string][]string{"qfmodel": {"low", "medium", "high", "xhigh"}},
			},
		},
		acpModels: &events.ACPModels{
			CurrentModelID:  "qfmodel",
			AvailableModels: nil,
		},
		configOptions: []events.ACPConfigOption{
			{
				ID:           "model",
				Name:         "Model",
				Category:     "model",
				Type:         "select",
				CurrentValue: "qfmodel",
			},
			{
				ID:           "reasoning_effort",
				Name:         "Reasoning Effort",
				Category:     "thought_level",
				Type:         "select",
				CurrentValue: "xhigh",
				Options: json.RawMessage(`[
					{"value":"none","name":"None"},
					{"value":"low","name":"Low"},
					{"value":"medium","name":"Medium"},
					{"value":"high","name":"High"},
					{"value":"xhigh","name":"Extra High"}
				]`),
			},
		},
	}
	app.code.sessions["tab-qoder"] = sess

	// Status chip includes thought_level suffix alongside model ID.
	if got := app.codeActiveModelLabel(&app.code.tasks[0], sess); got != "qfmodel · XHigh" {
		t.Fatalf("codeActiveModelLabel = %q, want %q", got, "qfmodel · XHigh")
	}

	// Render status bar and open model popover.
	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.codeComposerControls(c, pal)
	}, 980, 640)
	has(t, view, "qfmodel · XHigh")
	click(t, view, "选择模型")
	if _, ok := view.Find("模型"); !ok {
		t.Fatal("expected model popover a11y label \"模型\"")
	}
	if view.HasText("思考强度") {
		t.Fatal("reasoning selector appeared without selectable models")
	}

	// Clear stopReason on restart helper check.
	if st := app.resolveCodeTaskStatus(app.code.tasks[0], sess); st.Label != "已取消" {
		t.Fatalf("expected prior cancelled state, got %q", st.Label)
	}
	// Invoking startCodeACPSession without ACP service returns early, so simulate active start reset:
	acpSvc := acphost.NewService(acphost.Deps{})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.startCodeACPSession(&app.code.tasks[0], app.code.engines[0])
	if sess.stopReason != "" {
		t.Fatalf("expected stopReason cleared on startCodeACPSession, got %q", sess.stopReason)
	}
}

func TestUXSlashMenuFocusScrollAndEscape(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{{ID: "qodercn", Label: "QoderCN", Kind: "acp", Available: true}}
	app.code.tasks = []codeTask{{
		ID:       "ws-slash",
		TabID:    "tab-slash",
		EngineID: "qodercn",
		Sessions: []codedb.TaskSession{{ID: "tab-slash", TaskID: "ws-slash", EngineID: "qodercn"}},
	}}
	app.code.activeTaskID = "ws-slash"
	cmds := make([]codeSlashCommand, 0, 14)
	for i := 0; i < 14; i++ {
		cmds = append(cmds, codeSlashCommand{
			Name:        fmt.Sprintf("cmd-%02d", i),
			Description: fmt.Sprintf("命令说明 %02d", i),
		})
	}
	sess := &codeSession{
		tabID:             "tab-slash",
		engineID:          "qodercn",
		availableCommands: cmds,
	}
	app.code.sessions["tab-slash"] = sess
	app.code.showDiff = true

	view := ui.NewTester(func(c *ui.Context) {
		app.registerGlobalShortcuts(c)
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderCodeComposer(c, pal, &app.code.tasks[0], sess)
	}, 900, 620)

	// Click the composer input, type "/", and verify focus stays in the input.
	click(t, view, "输入")
	view.Type("/")
	if !view.Focused("输入") {
		t.Fatalf("typing '/' dropped focus from composer input")
	}
	has(t, view, "/cmd-00")

	// Navigate down past the 212px scroll viewport so the active row scrolls into view.
	r0, ok0 := view.Find("/cmd-00")
	if !ok0 {
		t.Fatalf("expected /cmd-00 visible initially")
	}
	for i := 0; i < 10; i++ {
		view.Key(0, ui.KeyDown)
	}
	if !view.Focused("输入") {
		t.Fatalf("KeyDown dropped focus from composer input")
	}
	if app.code.slashMenuIdx != 10 {
		t.Fatalf("slashMenuIdx = %d, want 10", app.code.slashMenuIdx)
	}
	r10, ok10 := view.Find("/cmd-10")
	if !ok10 {
		t.Fatalf("expected /cmd-10 scrolled into view after KeyDown")
	}
	if r10.Y < r0.Y || r10.Y+r10.H > 620 {
		t.Fatalf("expected /cmd-10 inside visible menu bounds (r0=%v r10=%v)", r0, r10)
	}

	// Esc dismisses the slash menu without triggering global handleEscape (showDiff stays true).
	view.Key(0, ui.KeyEscape)
	if view.HasText("/cmd-10") {
		t.Fatalf("Esc did not dismiss slash menu")
	}
	if !app.code.showDiff {
		t.Fatalf("Esc leaked to global handleEscape and closed diff dock")
	}
	if !view.Focused("输入") {
		t.Fatalf("Esc dropped focus from composer input")
	}
}

func TestUXComposerAttachmentBarPreservesFocusAndCommandPaletteScrolls(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.tasks = []codeTask{{
		ID:       "ws-att",
		TabID:    "tab-att",
		EngineID: "qodercn",
		Sessions: []codedb.TaskSession{{ID: "tab-att", TaskID: "ws-att", EngineID: "qodercn"}},
	}}
	app.code.activeTaskID = "ws-att"
	sess := &codeSession{tabID: "tab-att", engineID: "qodercn"}
	app.code.sessions["tab-att"] = sess

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderCodeComposer(c, pal, &app.code.tasks[0], sess)
	}, 900, 520)

	click(t, view, "输入")
	view.Type("hello")
	if !view.Focused("输入") {
		t.Fatalf("expected composer input focused before attachment")
	}
	// Adding an attachment row above ComposerInput must not shift its ID or drop focus.
	sess.attachments.Files = append(sess.attachments.Files, cds.ComposerAttachment{Path: "/tmp/note.txt"})
	view.Frame()
	if !view.Focused("输入") {
		t.Fatalf("attachment bar appearance dropped focus from composer input")
	}

	// CommandPalette auto-scrolls the active row on KeyDown.
	open := true
	query := ""
	items := make([]cds.CommandItem, 0, 20)
	for i := 0; i < 20; i++ {
		items = append(items, cds.CommandItem{
			ID:    fmt.Sprintf("cmd-%02d", i),
			Title: fmt.Sprintf("命令项 %02d", i),
		})
	}
	palView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		cds.CommandPalette(c, pal, &open, &query, items, nil)
	}, 900, 640)
	for i := 0; i < 12; i++ {
		palView.Key(0, ui.KeyDown)
	}
	r12, ok12 := palView.Find("命令项 12")
	if !ok12 || r12.Y <= 0 || r12.Y >= 640 {
		t.Fatalf("expected 命令项 12 scrolled into view, ok=%v rect=%v", ok12, r12)
	}
}

func TestUXUnifiedCodeThinkingPills(t *testing.T) {
	// 1. Standalone ACP thought_level (Claude) -> 2-level cascading flyout selector.
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{{ID: "claude", Label: "Claude Code", Kind: "acp", Available: true}}
	app.code.tasks = []codeTask{{
		ID:       "ws-think",
		TabID:    "tab-think",
		EngineID: "claude",
		Sessions: []codedb.TaskSession{{ID: "tab-think", TaskID: "ws-think", EngineID: "claude"}},
	}}
	app.code.activeTaskID = "ws-think"
	sess := &codeSession{
		tabID:    "tab-think",
		engineID: "claude",
		acpModels: &events.ACPModels{
			CurrentModelID: "claude-sonnet-4",
			AvailableModels: []events.ACPModel{
				{ModelID: "claude-sonnet-4", Name: "Claude Sonnet 4"},
				{ModelID: "claude-opus-4", Name: "Claude Opus 4"},
			},
		},
		configOptions: []events.ACPConfigOption{
			{
				ID:           "thought_level",
				Category:     "thought_level",
				Type:         "select",
				CurrentValue: "medium",
				Options: json.RawMessage(`[
					{"value":"low","name":"Low"},
					{"value":"medium","name":"Medium"},
					{"value":"high","name":"High"}
				]`),
			},
		},
	}
	app.code.sessions["tab-think"] = sess

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.codeComposerControls(c, pal)
	}, 980, 640)
	click(t, view, "选择模型")
	if _, ok := view.Find("模型"); !ok {
		t.Fatal("expected model popover a11y label \"模型\"")
	}
	has(t, view, "Claude Sonnet 4")
	has(t, view, "Claude Opus 4")
	// Secondary flyout is closed until a thinking-capable model row is hovered/clicked.
	if view.HasText("思考强度") {
		t.Fatalf("expected secondary flyout closed before hovering/clicking a model row")
	}
	click(t, view, "Claude Sonnet 4")
	// Exactly one "思考强度" entry may exist (the popover's a11y Label); a second would mean a visible header row returned.
	titleCount := 0
	for _, txt := range view.Texts() {
		if txt == "思考强度" {
			titleCount++
		}
	}
	if titleCount != 1 {
		t.Fatalf("expected only flyout a11y label \"思考强度\" (count=1, no visible header), got %d in texts=%v", titleCount, view.Texts())
	}
	has(t, view, "Low")
	has(t, view, "Medium")
	has(t, view, "High")
	sonnetRect := findRect(t, view, "Claude Sonnet 4")
	flyoutRect := findRect(t, view, "思考强度 High")
	// Status bar sits on the right side of the 980px window (sonnet X=683, W=282),
	// so the flyout automatically flips left of the primary popover without clipping.
	if flyoutRect.X+flyoutRect.W > sonnetRect.X && flyoutRect.X < sonnetRect.X+sonnetRect.W {
		t.Fatalf("expected cascading flyout beside primary row without overlap: sonnet=%v flyout=%v", sonnetRect, flyoutRect)
	}
	click(t, view, "思考强度 High")
	if app.code.modelMenuOpen {
		t.Fatalf("clicking flyout effort option should close model popover")
	}

	// 2. Multi-variant model (Codex/Antigravity) + direct model without thinking levels,
	// in a wider window where the flyout opens to the right of the primary row.
	sess.configOptions = nil
	sess.acpModels = &events.ACPModels{
		CurrentModelID: "gemini-4-neon-high",
		AvailableModels: []events.ACPModel{
			{ModelID: "gemini-4-neon-low", Name: "Gemini 4 Neon (Low)"},
			{ModelID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)"},
			{ModelID: "gpt-oss-120b", Name: "GPT-OSS 120B"},
		},
	}
	wideView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Row(c).FillWidth().Justify(ui.Start).Children(func() {
			anchor := ui.Button(c, "选择模型")
			if anchor.Clicked() {
				app.code.modelMenuOpen = !app.code.modelMenuOpen
			}
			if app.code.modelMenuOpen {
				app.renderCodeModelSelectorPopover(c, pal, anchor, &app.code.tasks[0], sess, "claude", true, false)
			}
		})
	}, 980, 640)
	click(t, wideView, "选择模型")
	has(t, wideView, "Gemini 4 Neon")
	has(t, wideView, "GPT-OSS 120B")
	click(t, wideView, "Gemini 4 Neon")
	// Exactly one "思考强度" entry may exist (the popover's a11y Label); a second would mean a visible header row returned.
	wideTitleCount := 0
	for _, txt := range wideView.Texts() {
		if txt == "思考强度" {
			wideTitleCount++
		}
	}
	if wideTitleCount != 1 {
		t.Fatalf("expected only variant flyout a11y label \"思考强度\" (count=1, no visible header), got %d in texts=%v", wideTitleCount, wideView.Texts())
	}
	has(t, wideView, "Low")
	has(t, wideView, "High")
	neonRect := findRect(t, wideView, "Gemini 4 Neon")
	lowRect := findRect(t, wideView, "思考强度 Low")
	if lowRect.X <= neonRect.X+neonRect.W {
		t.Fatalf("expected variant flyout to the right of primary row: neon=%v low=%v", neonRect, lowRect)
	}
	click(t, wideView, "思考强度 Low")
	if app.code.modelMenuOpen {
		t.Fatalf("clicking variant flyout option should close model popover")
	}

	// Clicking a model without thinking levels selects immediately and closes.
	click(t, wideView, "选择模型")
	click(t, wideView, "GPT-OSS 120B")
	if app.code.modelMenuOpen {
		t.Fatalf("clicking direct model without thinking levels should close popover")
	}
}

func TestUXHiddenEngineFilterAndTerminalFirstInNewWorkspaceModal(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	acpSvc := acphost.NewService(acphost.Deps{DataDir: t.TempDir()})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	projDir := t.TempDir()
	app.code.activeProject = projDir
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true},
		{ID: "disabled-custom", Label: "Disabled Custom", Kind: "acp", Available: false, Custom: true},
	}
	// Existing tab still bound to hidden engine "codex" keeps showing its status chip safely.
	app.code.tasks = []codeTask{{
		ID:          "ws-bound",
		TabID:       "tab-bound",
		ProjectPath: projDir,
		EngineID:    "codex",
		Sessions:    []codedb.TaskSession{{ID: "tab-bound", TaskID: "ws-bound", EngineID: "codex"}},
	}}
	app.code.activeTaskID = "ws-bound"
	app.code.sessions["tab-bound"] = &codeSession{tabID: "tab-bound", engineID: "codex"}

	barView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.codeComposerControls(c, pal)
	}, 980, 640)
	has(t, barView, "选择模型")
	if barView.HasText("选择引擎") {
		t.Fatal("unexpected engine switch in composer")
	}
	app.openNewCodeTaskModal(projDir)
	app.code.taskModal.title = "Terminal WS"
	if err := app.submitCodeTaskModal(); err != nil {
		t.Fatal(err)
	}
	task := app.activeCodeTask()
	shell := app.addWorkspaceTerminalTab(task)
	if shell == nil || shell.ID != task.ActiveTermTabID {
		t.Fatal("shell not selected")
	}
	app.reloadFromCodeHost()
	if app.activeCodeTask().ActiveTermTabID != shell.ID {
		t.Fatal("shell selection lost on reload")
	}

}

func TestCodeADETabStatesAndHideEngineBarOnTerminalOrPiTab(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	acpSvc := acphost.NewService(acphost.Deps{})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc

	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
		{ID: "pi", Label: "Pi", Kind: "interactive", Available: true},
	}
	task := codeTask{
		ID:              "ws-1",
		TabID:           "tab-1",
		ActiveSessionID: "tab-1",
		EngineID:        "codex",
		ProjectPath:     app.deps.Dir,
		Sessions: []codedb.TaskSession{
			{ID: "tab-1", TaskID: "ws-1", EngineID: "codex"},
			{ID: "tab-2", TaskID: "ws-1", EngineID: "codex"},
		},
	}
	app.code.tasks = []codeTask{task}
	app.code.activeTaskID = "ws-1"
	app.code.sessions["tab-1"] = &codeSession{tabID: "tab-1", engineID: "codex", running: true}
	app.code.sessions["tab-2"] = &codeSession{tabID: "tab-2", engineID: "codex"}

	// Verify 3-state tab status logic: 工作 vs 关闭 (plus 错误).
	dot1, label1 := app.workspaceAgentTabStatus(task.Sessions[0], app.code.sessions["tab-1"])
	if dot1 != cds.StatusRunning || label1 != "工作中" {
		t.Fatalf("running tab = (%v, %q), want (StatusRunning, 工作中)", dot1, label1)
	}
	dot2, label2 := app.workspaceAgentTabStatus(task.Sessions[1], app.code.sessions["tab-2"])
	if dot2 != cds.StatusReady || label2 != "已关闭" {
		t.Fatalf("stopped tab = (%v, %q), want (StatusReady, 已关闭)", dot2, label2)
	}

	// Agent tab active -> bottom engine controls visible.
	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.codeComposerControls(c, pal)
	}, 980, 640)
	has(t, view, "选择模型")
	has(t, view, "选择模型")

	// Pi terminal tab active -> bottom engine controls hidden.
	app.code.termTabsByTask["ws-1"] = []*codeWorkspaceTermTab{
		{ID: "term-pi", Title: "Pi", Dir: app.deps.Dir, EngineID: "pi", state: codeTermReady},
	}
	app.code.tasks[0].ActiveTermTabID = "term-pi"

	termView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.codeComposerControls(c, pal)
	}, 980, 640)
	if termView.HasText("选择引擎") || termView.HasText("选择模型") || termView.HasText("启动引擎会话并加载模型") {
		t.Fatalf("engine controls must be hidden on Pi/Terminal tab, got texts: %v", termView.Texts())
	}

}

func TestCodeACPSlashCommandsResumeAndImageSupport(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{{ID: "qodercn", Label: "QoderCN", Kind: "acp", Available: true}}
	app.code.selectedEngine = "qodercn"
	app.code.activeProject = app.deps.Dir
	app.createCodeTask(app.deps.Dir)
	task := app.activeCodeTask()
	if task == nil || task.TabID == "" {
		t.Fatalf("createCodeTask failed to create task/session: %+v", task)
	}
	tabID := task.TabID

	// Inject SessionChanged -> persists ExternalSessionRef into code.db & codeSession.
	if !app.onCodeEvent(events.Event{
		SessionID: tabID,
		Payload:   events.SessionChanged{SessionID: "ext-acp-999", CanResume: true},
	}) {
		t.Fatal("onCodeEvent(SessionChanged) returned false")
	}
	sess := app.code.sessions[tabID]
	if got := app.codeResumeSessionID(task, tabID, sess); got != "ext-acp-999" {
		t.Fatalf("codeResumeSessionID = %q, want ext-acp-999", got)
	}

	// Verify CodeHost DB also received ExternalSessionRef & CanResume.
	gotTask, err := app.deps.CodeHost.GetTask(context.Background(), task.ID)
	if err != nil || len(gotTask.Sessions) == 0 {
		t.Fatalf("GetTask failed: err=%v sessions=%v", err, gotTask.Sessions)
	}
	if gotTask.Sessions[0].ExternalSessionRef != "ext-acp-999" || !gotTask.Sessions[0].CanResume {
		t.Fatalf("CodeHost session resume fields not persisted: %+v", gotTask.Sessions[0])
	}

	// Slash command autocomplete popup & click fill.
	sess.availableCommands = []codeSlashCommand{
		{Name: "review", Description: "审查当前变更", Input: &codeSlashCommandInput{Hint: "<file>"}},
		{Name: "compact", Description: "压缩上下文"},
	}
	app.code.draft = "/re"
	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderCodeComposer(c, pal, task, sess)
	}, 900, 520)
	has(t, view, "/review")
	has(t, view, "审查当前变更")
	has(t, view, "<file>")
	click(t, view, "/review")
	if app.code.draft != "/review " {
		t.Fatalf("clicking slash command set draft=%q, want %q", app.code.draft, "/review ")
	}

	// Verify ACP allows image attachments cleanly without frontend model-vision rejection.
	imgPath := filepath.Join(t.TempDir(), "shot.png")
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	att := cds.ComposerAttachments{Files: []cds.ComposerAttachment{{Path: imgPath}}}
	app.sendCodeInput("分析截图", &att)
	if att.Error == "当前模型不支持图像输入，请切换到支持视觉的模型" {
		t.Fatalf("ACP frontend unexpectedly rejected image attachment: %q", att.Error)
	}
}

func TestADESettingsUpdatesCustomFilterMoveAddRemoveProjectIdleCustom(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	acpSvc := acphost.NewService(acphost.Deps{DataDir: t.TempDir()})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc

	app.settings.initialized = true
	app.settings.acpLoaded = true
	app.settings.category = settingsCatEngines
	app.settings.idleMinutes = 10
	app.settings.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true, Version: "1.0.0"},
		{ID: "deleted-custom", Label: "DeletedCustom", Kind: "acp", Available: true, Custom: true},
	}
	app.settings.acpCustom = nil // DeletedCustom not in acpCustom -> must NOT render.
	app.settings.acpManaged = map[string]bool{"update:codex": true}
	app.settings.acpUpdates = map[string]acphost.EngineUpdateStatus{
		"codex": {ID: "codex", Status: "update-available", InstalledVersion: "1.0.0", LatestVersion: "1.2.0"},
	}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.settingsEngines(c, pal)
	}, 960, 820)

	if view.HasText("默认项目路径") {
		t.Fatalf("dead setting 默认项目路径 must be removed")
	}
	if view.HasText("DeletedCustom") {
		t.Fatalf("deleted custom engine absent from acpCustom must not render")
	}
	has(t, view, "一键更新")
	has(t, view, "升级")
	has(t, view, "不回收")
	has(t, view, "添加自定义引擎")

	// Header "一键更新" must be to the left of "检查更新" and "重新扫描", and "添加自定义引擎" below the installed engine card.
	updateAllRect := findRect(t, view, "一键更新")
	checkUpdRect := findRect(t, view, "检查更新")
	rescanRect := findRect(t, view, "重新扫描")
	if updateAllRect.X >= checkUpdRect.X || checkUpdRect.X >= rescanRect.X {
		t.Fatalf("button order mismatch: update=%v check=%v rescan=%v", updateAllRect, checkUpdRect, rescanRect)
	}
	addCustomRect := findRect(t, view, "添加自定义引擎")
	codexRect := findRect(t, view, "Codex")
	if addCustomRect.Y <= codexRect.Y {
		t.Fatalf("添加自定义引擎 (%v) must be below engine list (%v)", addCustomRect, codexRect)
	}

	// Custom idle timeout input saves custom value.
	app.code.settingsIdleDraft = "45"
	click(t, view, "应用")
	if app.settings.idleMinutes != 45 {
		t.Fatalf("custom idleMinutes = %d, want 45", app.settings.idleMinutes)
	}
}

func TestCodeViewIgnoresUnsolicitedDeltaOutsideTurn(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.tasks = []codeTask{{ID: "t1", TabID: "tab-pi", ProjectPath: app.deps.Dir, EngineID: "pi"}}
	app.code.activeTaskID = "t1"
	sess := app.ensureCodeSession("tab-pi")
	sess.starting = true

	app.onCodeEvent(events.Event{
		SessionID: "tab-pi",
		Type:      events.EventTextDelta,
		Payload:   events.TextDelta{Text: "\n"},
	})
	if sess.running {
		t.Fatal("unsolicited TextDelta while starting must not flip sess.running=true")
	}
	if len(sess.items) != 0 {
		t.Fatalf("expected no assistant items from unsolicited TextDelta, got %d", len(sess.items))
	}
	sess.starting = false

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.codeMain(c)
		_ = pal
	}, 960, 640)
	if view.HasText("正在生成响应…") {
		t.Fatal("unexpected false streaming placeholder after startup")
	}
}

func TestADESidebarOrcaTreeDeepRevealAndUnread(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.workspace = cds.WorkspaceCode

	root := t.TempDir()
	projA := filepath.Join(root, "ProjAlpha")
	projB := filepath.Join(root, "ProjBeta")
	_ = os.MkdirAll(projA, 0755)
	_ = os.MkdirAll(projB, 0755)

	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true, SupportsACP: true, SupportsTUI: true},
	}
	app.code.projects = []ProjectInfo{
		{Path: projA, Name: "ProjAlpha"},
		{Path: projB, Name: "ProjBeta"},
	}
	app.code.activeProject = projB

	app.code.tasks = []codeTask{
		{
			ID:              "ws-a",
			Title:           "AlphaFix",
			ProjectPath:     projA,
			WorkspaceCwd:    projA,
			WorkspaceKind:   codedb.WorkspaceKindMainDir,
			GitBranch:       "main",
			EngineID:        "codex",
			TabID:           "sess-a1",
			ActiveSessionID: "sess-a1",
			Sessions: []codedb.TaskSession{
				{ID: "sess-a1", TaskID: "ws-a", Title: "排查构建", EngineID: "codex", Kind: codedb.ChatTab},
			},
		},
		{
			ID:              "ws-b",
			Title:           "BetaWork",
			ProjectPath:     projB,
			WorkspaceCwd:    projB,
			WorkspaceKind:   codedb.WorkspaceKindMainDir,
			GitBranch:       "main",
			EngineID:        "codex",
			TabID:           "sess-b1",
			ActiveSessionID: "sess-b1",
			Sessions: []codedb.TaskSession{
				{ID: "sess-b1", TaskID: "ws-b", Title: "主开发", EngineID: "codex", Kind: codedb.ChatTab},
				{ID: "sess-b2", TaskID: "ws-b", Title: "后台检查", EngineID: "codex", Kind: codedb.ChatTab},
			},
		},
		{
			ID:              "ws-b-wt",
			Title:           "AuthWorktree",
			ProjectPath:     projB,
			WorkspaceCwd:    filepath.Join(root, "wt-auth"),
			WorkspaceKind:   codedb.WorkspaceKindManagedWorktree,
			GitBranch:       "feat/auth",
			EngineID:        "codex",
			TabID:           "sess-b3",
			ActiveSessionID: "sess-b3",
			Sessions: []codedb.TaskSession{
				{ID: "sess-b3", TaskID: "ws-b-wt", Title: "鉴权重构", EngineID: "codex", Kind: codedb.ChatTab},
			},
		},
	}
	app.code.activeTaskID = "ws-b"
	app.code.showDiff = true

	// Set sess-a1 pending + sess-b2 running; add both a CLI session and a plain Shell tab under ws-b.
	sa1 := app.ensureCodeSession("sess-a1")
	sa1.engineID = "codex"
	sa1.pendingQuestion = true
	sb2 := app.ensureCodeSession("sess-b2")
	sb2.engineID = "codex"
	sb2.running = true
	app.code.termTabsByTask["ws-b"] = []*codeWorkspaceTermTab{
		{
			ID:       "cli-b1",
			Title:    "Codex CLI",
			Dir:      projB,
			EngineID: "codex",
			Kind:     codedb.CLITab,
			state:    codeTermReady,
		},
		{
			ID:    "term-b1",
			Title: "本地终端",
			Dir:   projB,
			Kind:  codedb.ShellTab,
			state: codeTermReady,
		},
	}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Box(c).Size(280, 720).Children(func() {
			app.codeSidebar(c)
		})
		_ = pal
	}, 300, 720)
	view.Frame()

	// Split sidebar: top Projects, bottom AI Agent sessions (Chat + CLI) ONLY grouped under Workspace headers (no Shell terminals).
	findRect(t, view, "项目列表区")
	findRect(t, view, "会话列表区")
	mainHdr := findRect(t, view, "工作区 主目录")
	wtHdr := findRect(t, view, "工作区 feat/auth")
	mainSess := findRect(t, view, "主开发")
	has(t, view, "后台检查")
	has(t, view, "Codex CLI")
	if view.HasText("本地终端") {
		t.Fatalf("local Shell tab must NOT appear in left sidebar; texts=%v", view.Texts())
	}
	wtSess := findRect(t, view, "鉴权重构")
	if !(mainHdr.Y < mainSess.Y && mainSess.Y < wtHdr.Y && wtHdr.Y < wtSess.Y) {
		t.Fatalf("expected sessions grouped under workspace headers: mainHdr=%.1f mainSess=%.1f wtHdr=%.1f wtSess=%.1f",
			mainHdr.Y, mainSess.Y, wtHdr.Y, wtSess.Y)
	}
	if _, found := view.Find("分支标签 feat/auth"); found {
		t.Fatalf("noisy per-row branch badge pill must NOT render on session rows")
	}
	if _, found := view.Find("分支标签 main"); found {
		t.Fatalf("main branch session must NOT render redundant branch badge")
	}
	if view.HasText("活跃与待办") || view.HasText("3 个智能体与终端") {
		t.Fatalf("unexpected legacy sidebar text in %v", view.Texts())
	}
	for _, txt := range view.Texts() {
		if txt == "Shell" || txt == "Chat" {
			t.Fatalf("unexpected toy badge pill %q in sidebar: %v", txt, view.Texts())
		}
	}

	// Clicking a worktree session row activates that worktree task & session tab directly.
	click(t, view, "鉴权重构")
	if app.code.activeTaskID != "ws-b-wt" || app.code.tasks[2].ActiveSessionID != "sess-b3" || app.code.showDiff {
		t.Fatalf("clicking worktree session failed: activeTask=%q activeSess=%q showDiff=%v",
			app.code.activeTaskID, app.code.tasks[2].ActiveSessionID, app.code.showDiff)
	}

	// Reveal target into ProjAlpha -> ws-a -> sess-a1 switches activeProject, clears showDiff, and shows Alpha's session.
	app.revealCodeSidebarTarget(projA, "ws-a", "sess-a1", false)
	view.Frame()
	if app.code.activeTaskID != "ws-a" || app.code.tasks[0].ActiveSessionID != "sess-a1" || app.code.showDiff {
		t.Fatalf("deep reveal failed: activeTask=%q activeSess=%q showDiff=%v",
			app.code.activeTaskID, app.code.tasks[0].ActiveSessionID, app.code.showDiff)
	}
	if !sameCodePath(app.code.activeProject, projA) {
		t.Fatalf("expected deep reveal to activate ProjAlpha (%q), got %q", projA, app.code.activeProject)
	}
	has(t, view, "排查构建")

	// Background RunFinished sets unread on sess-b2, and selecting sess-b2 clears it.
	app.onCodeEvent(events.Event{
		SessionID: "sess-b2",
		Type:      events.EventRunFinished,
		Payload:   events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop},
	})
	if !sb2.unread {
		t.Fatal("expected background RunFinished to set sb2.unread = true")
	}
	if st := app.resolveWorkspaceAggregatedStatus(app.code.tasks[1]); st.Code != "unread" {
		t.Fatalf("expected aggregated workspace status 'unread', got %+v", st)
	}
	app.selectWorkspaceAgentTab(&app.code.tasks[1], "sess-b2")
	if sb2.unread {
		t.Fatal("expected selecting tab to clear sb2.unread")
	}
}

func TestADESlashMenuDuringRunningSessionEnterSelectAndBackspace(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{{ID: "codebuddy", Label: "WorkBuddy", Kind: "acp", Available: true}}
	app.code.tasks = []codeTask{{
		ID:       "ws-slash-run",
		TabID:    "tab-slash-run",
		EngineID: "codebuddy",
		Sessions: []codedb.TaskSession{{ID: "tab-slash-run", TaskID: "ws-slash-run", EngineID: "codebuddy"}},
	}}
	app.code.activeTaskID = "ws-slash-run"
	sess := &codeSession{
		tabID:    "tab-slash-run",
		engineID: "codebuddy",
		running:  true, // active/running session must STILL allow "/" command autocomplete!
		availableCommands: []codeSlashCommand{
			{Name: "compact", Description: "压缩上下文"},
			{Name: "review", Description: "审查当前变更"},
		},
	}
	app.code.sessions["tab-slash-run"] = sess

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderCodeComposer(c, pal, &app.code.tasks[0], sess)
	}, 900, 520)

	click(t, view, "输入")
	view.Type("/compact")
	has(t, view, "/compact")
	has(t, view, "压缩上下文")

	// Pressing Enter on exact-match command without hint MUST select "/compact " and survive next frame (no rollback!).
	view.Key(0, ui.KeyEnter)
	view.Frame()
	if sess.draft != "/compact " || app.code.draft != "/compact " {
		t.Fatalf("Enter selection rolled back or failed: sess.draft=%q app.code.draft=%q", sess.draft, app.code.draft)
	}

	// Pressing Backspace at end of "/compact " removes the whole command atomically.
	view.Key(0, ui.KeyBackspace)
	view.Frame()
	if sess.draft != "" || app.code.draft != "" {
		t.Fatalf("Backspace did not atomically clear '/compact ': sess.draft=%q app.code.draft=%q", sess.draft, app.code.draft)
	}
}

func TestUnifiedTabLauncherModalWithoutWorktreeAndShortcuts(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")

	repoDir := initDirtyGitRepoForADE(t)
	app.openCodeProjectPath(repoDir)
	app.code.engines = []acphost.EngineInfo{
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Command: "claude", Available: true, SupportsACP: true, SupportsTUI: true},
		{ID: "pi", Label: "Pi", Kind: "acp", Command: "pi", Available: true, SupportsACP: true, SupportsTUI: true},
	}
	app.code.capabilities = codeCapabilityDirectory{
		cwd: repoDir,
		entries: map[string]*codeCapabilityEntry{
			"claude-code\x00acp": {
				latest: &codeCapabilityResult{
					choices: acphost.CapabilityChoices{
						Models: []events.ACPModel{
							{ModelID: "claude-fable", Name: "Claude Fable"},
						},
						Options: []events.ACPConfigOption{
							{
								ID:       "effort",
								Category: "thought_level",
								Type:     "select",
								Options:  json.RawMessage(`[{"value":"low","name":"Low"},{"value":"high","name":"High"}]`),
							},
						},
					},
				},
			},
			"pi\x00acp": {
				latest: &codeCapabilityResult{
					choices: acphost.CapabilityChoices{
						Models: []events.ACPModel{
							{ModelID: "fable", Name: "Fable"},
						},
						Options: []events.ACPConfigOption{
							{
								ID:       "thought_level",
								Category: "thought_level",
								Type:     "select",
								Options:  json.RawMessage(`[{"value":"medium","name":"Medium"},{"value":"high","name":"High"}]`),
							},
						},
					},
				},
			},
		},
	}
	app.code.newTerm = func(dir string) (*myterminal.Terminal, error) {
		return nil, nil
	}

	_, err := app.createCodeTaskWithRequest(repoDir, codehost.CreateTaskReq{
		Title:         "Tab Unified WS",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
		EngineID:      "claude-code",
	})
	if err != nil {
		t.Fatal(err)
	}
	ws := app.activeCodeTask()

	tt.SetSize(1280, 800)
	tt.Frame()

	// 1. Tab "+" opens the exact same centered 648px modal shell as Workspace launcher, without worktree/workspace-name controls.
	app.openNewCodeTaskModal(repoDir)
	tt.Frame()
	wsLauncherRect := findRect(t, tt, "新建会话启动器")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	click(t, tt, "新建标签")
	launcherRect := findRect(t, tt, "新建会话启动器")
	if launcherRect.W < 590 || launcherRect.W > 620 {
		t.Fatalf("expected unified 648px modal body width (~600-616px), got %.1f (rect=%+v)", launcherRect.W, launcherRect)
	}
	if dW := launcherRect.W - wsLauncherRect.W; dW < -2 || dW > 2 {
		t.Fatalf("tab launcher width %.1f != workspace launcher width %.1f", launcherRect.W, wsLauncherRect.W)
	}
	if dX := launcherRect.X - wsLauncherRect.X; dX < -2 || dX > 2 {
		t.Fatalf("tab launcher X %.1f != workspace launcher X %.1f", launcherRect.X, wsLauncherRect.X)
	}
	modalCenterX := launcherRect.X + launcherRect.W/2
	if modalCenterX < 636 || modalCenterX > 644 {
		t.Fatalf("expected centered modal around x=640, got center=%.1f (rect=%+v)", modalCenterX, launcherRect)
	}
	has(t, tt, "启动聊天")
	has(t, tt, "启动终端")
	has(t, tt, "编程引擎设置")

	for _, forbidden := range []string{"独立分支工作区", "已有分支工作区", "起始提交", "分支名", "主目录（非 Git 项目）"} {
		if tt.HasText(forbidden) {
			t.Fatalf("regular tab launcher must not show worktree control %q; texts=%v", forbidden, tt.Texts())
		}
	}
	if _, found := tt.Find("会话名称"); found {
		t.Fatal("regular tab launcher must not show workspace session-name input")
	}

	// 2. Esc closes the tab launcher cleanly and clears launcher state.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if app.code.launcherTask != "" || app.code.launcherPaneID != "" {
		t.Fatalf("Esc did not clear tab launcher state: task=%q pane=%q", app.code.launcherTask, app.code.launcherPaneID)
	}
	if _, found := tt.Find("新建会话启动器"); found {
		t.Fatal("tab launcher modal remained visible after Esc")
	}

	// 3. Reopen via explicit "+" button (clicking empty split pane must NOT open launcher), verify OS shell quick-launch works in 1 click.
	app.splitPane(ws, ws.activePaneID, splitHorizontal, false, "")
	tt.Frame()
	if _, found := tt.Find("打开启动器"); found {
		t.Fatal("empty split pane must not render click-anywhere launcher button")
	}
	emptyRect := findRect(t, tt, "空工作区")
	cx, cy := emptyRect.X+emptyRect.W/2, emptyRect.Y+emptyRect.H/2
	tt.Move(cx, cy)
	tt.Press(cx, cy)
	tt.Release(cx, cy)
	tt.Frame()
	if app.code.launcherTask != "" {
		t.Fatalf("clicking empty split pane must NOT open launcher, got task=%q", app.code.launcherTask)
	}
	click(t, tt, "新建标签")
	findRect(t, tt, "新建会话启动器")

	shellLabel := "本地终端 (Ctrl+Shift+T)"
	if shells := terminal.DetectLocalShells(); len(shells) > 0 {
		shellLabel = shells[0].Label
	}
	click(t, tt, shellLabel)
	if app.code.launcherTask != "" {
		t.Fatalf("expected shell quick-launch to close launcher, got task=%q", app.code.launcherTask)
	}
	if len(app.code.termTabsByTask[ws.ID]) != 1 || app.code.termTabsByTask[ws.ID][0].Kind != codedb.ShellTab {
		t.Fatalf("expected 1 shell tab launched from tab launcher, got %+v", app.code.termTabsByTask[ws.ID])
	}

	// 4. Select model + effort + prompt, then Ctrl+Enter launches Chat.
	click(t, tt, "新建标签")
	click(t, tt, "Claude Fable")
	click(t, tt, "强度 High")
	app.code.launchForm.prompt = "tab chat prompt"
	beforeChat := len(ws.Sessions)
	tt.Key(ui.Ctrl, ui.KeyEnter)
	tt.Frame()
	if app.code.launcherTask != "" {
		t.Fatalf("expected Ctrl+Enter to close tab launcher, got task=%q", app.code.launcherTask)
	}
	if len(ws.Sessions) != beforeChat+1 {
		t.Fatalf("expected Ctrl+Enter to launch Chat tab: before=%d after=%d", beforeChat, len(ws.Sessions))
	}
	newChat := ws.Sessions[len(ws.Sessions)-1]
	if newChat.Model != "claude-fable" {
		t.Fatalf("launched Chat Model = %q, want claude-fable", newChat.Model)
	}
	if sess := app.code.sessions[newChat.ID]; sess == nil || sess.launchPrompt != "tab chat prompt" {
		t.Fatalf("launched Chat prompt mismatch: %+v", sess)
	}

	// 5. Switch to Pi, select model + effort + prompt, then Enter launches Terminal CLI.
	click(t, tt, "新建标签")
	click(t, tt, "Pi")
	click(t, tt, "Fable")
	click(t, tt, "强度 High")
	app.code.launchForm.prompt = "tab cli prompt"
	beforeTerm := len(app.code.termTabsByTask[ws.ID])
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if app.code.launcherTask != "" {
		t.Fatalf("expected Enter to close tab launcher, got task=%q", app.code.launcherTask)
	}
	terms := app.code.termTabsByTask[ws.ID]
	if len(terms) != beforeTerm+1 {
		t.Fatalf("expected Enter to launch CLI terminal tab: before=%d after=%d", beforeTerm, len(terms))
	}
	cliTab := terms[len(terms)-1]
	if cliTab.Kind != codedb.CLITab || !strings.Contains(cliTab.lastCLICommand, "fable") || !strings.Contains(cliTab.lastCLICommand, "--thinking high") || !strings.Contains(cliTab.lastCLICommand, "tab cli prompt") {
		t.Fatalf("launched CLI tab mismatch: %+v", cliTab)
	}

	// 6. Dead-code hygiene check: anchored popover launcher artifacts must not exist.
	for _, fname := range []string{"code_workspace_interaction.go", "code_workspace_split.go", "code_task_modal.go"} {
		raw, err := os.ReadFile(fname)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		for _, dead := range []string{"新建标签启动器", "引擎启动配置", "selectOnHover", "autoFocusSearch", "AttachTo(leftPanel", "f.position"} {
			if strings.Contains(src, dead) {
				t.Fatalf("dead anchored-launcher code %q still present in %s", dead, fname)
			}
		}
	}
}

func TestADETurnStatusRowPhasesAndBorderlessReply(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{{ID: "pi", Label: "Pi", Kind: "acp", Available: true}}
	app.code.tasks = []codeTask{{
		ID:       "ws-status",
		TabID:    "tab-status",
		EngineID: "pi",
		Sessions: []codedb.TaskSession{{ID: "tab-status", TaskID: "ws-status", EngineID: "pi"}},
	}}
	app.code.activeTaskID = "ws-status"
	sess := app.ensureCodeSession("tab-status")
	sess.items = []*codeChatItem{
		{id: app.nextCodeID(), kind: codeItemUser, text: "检查主入口", done: true},
	}

	renderADE := func() *ui.Tester {
		v := ui.NewTester(func(c *ui.Context) {
			pal, _, _ := cds.Resolve(c, cds.ThemeLight)
			app.codeConversationPaneForSession(c, pal, &app.code.tasks[0], sess, true)
		}, 920, 640)
		v.SetPreferences(ui.Preferences{ReduceMotion: true})
		v.Frame()
		return v
	}

	// 1. Starting phase (prompt submitted before RunStarted)
	sess.starting = true
	sess.running = false
	sess.turnStartedAt = time.Now().Add(-3500 * time.Millisecond)
	view := renderADE()
	has(t, view, "正在启动…")
	has(t, view, "3s")

	// 2. Waiting phase (RunStarted arrived, no deltas or tools yet)
	app.onCodeEvent(events.Event{SessionID: "tab-status", Type: events.EventRunStarted, Payload: events.RunStarted{}})
	if sess.turnStartedAt.IsZero() {
		t.Fatal("expected turnStartedAt preserved on RunStarted")
	}
	view = renderADE()
	has(t, view, "正在等待响应…")

	// 3. Thinking phase (ReasoningDelta with snippet)
	app.onCodeEvent(events.Event{
		SessionID: "tab-status",
		Type:      events.EventReasoningDelta,
		Payload:   events.ReasoningDelta{Text: "先查看 main.go 入口结构"},
	})
	view = renderADE()
	has(t, view, "正在思考…")
	has(t, view, "先查看 main.go 入口结构")

	// 4. Tool phase (ToolStarted with target detail & step count)
	app.onCodeEvent(events.Event{
		SessionID: "tab-status",
		Type:      events.EventToolStarted,
		Payload: events.ToolStarted{
			ToolCallID: "call-1",
			ToolName:   "read",
			Title:      "main.go",
			Status:     events.ToolStatusRunning,
		},
	})
	view = renderADE()
	has(t, view, "main.go")
	has(t, view, "1 步")

	// 5. Pending approval hides TurnStatusRow while awaiting decision.
	sess.items = append(sess.items, &codeChatItem{
		id:   app.nextCodeID(),
		kind: codeItemApproval,
		approval: &codeApproval{
			ID:       "ap-1",
			ToolName: "bash",
			Title:    "执行命令",
			State:    cds.ApprovalPending,
		},
	})
	view = renderADE()
	if view.HasText("1 步") {
		t.Fatal("expected TurnStatusRow hidden while approval is pending")
	}
	sess.items[len(sess.items)-1].approval.State = cds.ApprovalApproved

	// 6. Responding phase (tool finished + streaming text) + borderless ADE reply check.
	app.onCodeEvent(events.Event{
		SessionID: "tab-status",
		Type:      events.EventToolFinished,
		Payload:   events.ToolFinished{ToolCallID: "call-1", ToolName: "read", Status: events.ToolStatusSuccess},
	})
	app.onCodeEvent(events.Event{
		SessionID: "tab-status",
		Type:      events.EventTextDelta,
		Payload:   events.TextDelta{Text: "已检查完成。"},
	})
	view = renderADE()
	view.Advance(500 * time.Millisecond)
	view.Frame()
	has(t, view, "正在生成回复…")
	has(t, view, "已检查完成。")
	has(t, view, "1 步")
	if view.HasText("正在生成响应…") {
		t.Fatal("legacy hardcoded ADE placeholder must not appear")
	}
	replyRect := findRect(t, view, "已检查完成。")
	img := view.Image()
	if img == nil {
		t.Fatal("nil ADE rendered image")
	}
	pal := cds.LightPaletteWithAccent(app.accentColorValue())
	px := img.RGBAAt(int(replyRect.X-6), int(replyRect.Y+replyRect.H/2))
	if px.R != pal.SheetBg.R || px.G != pal.SheetBg.G || px.B != pal.SheetBg.B {
		t.Fatalf("expected borderless ADE reply on SheetBg (%+v), got %+v", pal.SheetBg, px)
	}

	// 7. RunFinished clears turnStartedAt and hides TurnStatusRow.
	app.onCodeEvent(events.Event{SessionID: "tab-status", Type: events.EventRunFinished, Payload: events.RunFinished{Status: events.RunStatusCompleted}})
	if !sess.turnStartedAt.IsZero() {
		t.Fatal("expected turnStartedAt cleared on RunFinished")
	}
	view = renderADE()
	if view.HasText("正在生成回复…") || view.HasText("正在等待响应…") {
		t.Fatal("expected TurnStatusRow removed after RunFinished")
	}
}
