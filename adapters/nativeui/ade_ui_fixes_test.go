package nativeui

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/events"
	"tangbao/internal/git"
)

// TestADEUIACPHelper is a subprocess ACP agent used by ADE UI tests to verify
// CancelTurn (preserving live session + capabilities) and session/load history
// replay (ReplayHistory: true vs false).
func TestADEUIACPHelper(t *testing.T) {
	if os.Getenv("TANGBAO_ADE_UI_ACP_HELPER") != "1" {
		return
	}
	cancelFile := os.Getenv("TANGBAO_ADE_UI_CANCEL_FILE")
	promptFile := os.Getenv("TANGBAO_ADE_UI_PROMPT_FILE")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var mu sync.Mutex
	var pendingPromptID json.RawMessage
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(2)
		}
		switch req.Method {
		case "initialize":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}`+"\n", req.ID)
		case "session/new":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ade-live-sess","modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default"},{"id":"yolo","name":"YOLO"}]}}}`+"\n", req.ID)
		case "session/load":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			sid := p.SessionID
			if sid == "" {
				sid = "ade-resumed-sess"
			}
			// Emit historical replay notifications during session/load.
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"请检查 auth.go"}}}}`+"\n", sid)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"先读取 auth.go 文件"}}}}`+"\n", sid)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"tool_call","toolCallId":"tc-replay-1","title":"读取 auth.go","kind":"read","status":"in_progress"}}}`+"\n", sid)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"tool_call_update","toolCallId":"tc-replay-1","status":"completed","rawOutput":"package auth"}}}`+"\n", sid)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"已检查完毕，auth.go 无异常。"}}}}`+"\n", sid)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":%q,"modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default"}]}}}`+"\n", req.ID, sid)
		case "session/prompt":
			mu.Lock()
			pendingPromptID = append([]byte(nil), req.ID...)
			mu.Unlock()
			if promptFile != "" {
				_ = os.WriteFile(promptFile, []byte("started"), 0o600)
			}
		case "session/cancel":
			if cancelFile != "" {
				_ = os.WriteFile(cancelFile, req.Params, 0o600)
			}
			mu.Lock()
			id := pendingPromptID
			pendingPromptID = nil
			mu.Unlock()
			if len(id) > 0 {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"cancelled"}}`+"\n", id)
			}
		}
	}
	os.Exit(0)
}

func newADEHelperACPService(t *testing.T, cancelFile string) (*acphost.Service, acphost.EngineInfo) {
	t.Helper()
	t.Setenv("TANGBAO_ADE_UI_ACP_HELPER", "1")
	if cancelFile != "" {
		t.Setenv("TANGBAO_ADE_UI_CANCEL_FILE", cancelFile)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	eng := acphost.EngineInfo{
		ID:        "ade-helper",
		Label:     "ADE Helper",
		Kind:      "acp",
		Available: true,
	}
	svc := acphost.NewService(acphost.Deps{
		DataDir: t.TempDir(),
		ResolveProjectPath: func(p string) (string, error) {
			return filepath.Abs(p)
		},
		Discover: func(map[string]acphost.DetectedAgent) []acphost.DetectedAgent {
			return []acphost.DetectedAgent{{
				ID:        eng.ID,
				Label:     eng.Label,
				Kind:      "acp",
				Command:   exe,
				Args:      []string{"-test.run=^TestADEUIACPHelper$"},
				Available: true,
			}}
		},
	})
	t.Cleanup(func() { _ = svc.Close() })
	return svc, eng
}

func TestADEStopCallsCancelTurnAndPreservesSession(t *testing.T) {
	tmp := t.TempDir()
	cancelFile := filepath.Join(tmp, "cancel.json")
	promptFile := filepath.Join(tmp, "prompt.started")
	t.Setenv("TANGBAO_ADE_UI_PROMPT_FILE", promptFile)
	acpSvc, eng := newADEHelperACPService(t, cancelFile)

	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.deps.ACP = acpSvc
	app.code.engines = []acphost.EngineInfo{eng}

	dir := t.TempDir()
	tabID := "tab-stop-cancel"
	task := codeTask{
		ID:          "task-stop-cancel",
		TabID:       tabID,
		ProjectPath: dir,
		EngineID:    eng.ID,
		Sessions:    []codedb.TaskSession{{ID: tabID, TaskID: "task-stop-cancel", EngineID: eng.ID}},
	}
	app.code.tasks = []codeTask{task}
	app.code.activeTaskID = task.ID

	app.startCodeACPSessionForTab(&app.code.tasks[0], tabID, eng)
	sess := app.code.sessions[tabID]
	if sess == nil {
		t.Fatal("expected codeSession to exist")
	}
	if !acpSvc.HasSession(tabID) {
		t.Fatal("expected live ACP session after start")
	}
	if !sess.liveCapabilities || sess.acpModes == nil {
		t.Fatalf("expected liveCapabilities=true and acpModes populated; live=%v modes=%v", sess.liveCapabilities, sess.acpModes)
	}

	// Simulate an active turn running against the live session.
	promptDone := make(chan error, 1)
	sess.running = true
	go func() {
		promptDone <- acpSvc.Send(tabID, "long running prompt", nil)
	}()

	// Wait until session/prompt has actually reached the helper subprocess, then click Stop.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(promptFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for session/prompt to reach helper agent")
		}
		time.Sleep(10 * time.Millisecond)
	}
	app.stopCodeSession(tabID)

	select {
	case <-promptDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cancelled prompt to return")
	}

	cancelDeadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(cancelFile); err == nil {
			break
		}
		if time.Now().After(cancelDeadline) {
			t.Fatal("expected session/cancel notification to be sent to agent")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !acpSvc.HasSession(tabID) {
		t.Fatal("stopCodeSession must preserve the live ACP session via CancelTurn")
	}
	if !sess.liveCapabilities {
		t.Fatal("stopCodeSession must preserve sess.liveCapabilities")
	}
	if sess.acpModes == nil || len(sess.acpModes.AvailableModes) == 0 {
		t.Fatal("stopCodeSession must preserve cached acpModes")
	}
	if sess.running || sess.starting {
		t.Fatalf("expected session idle after stopCodeSession; running=%v starting=%v", sess.running, sess.starting)
	}

	// Full teardown via closeCodeSession (tab close / power-off) must stop the ACP session.
	app.closeCodeSession(tabID)
	if acpSvc.HasSession(tabID) {
		t.Fatal("closeCodeSession must tear down the ACP session via StopSession")
	}
	if sess.liveCapabilities {
		t.Fatal("closeCodeSession must clear sess.liveCapabilities")
	}
}

func TestADERestartReplayHistoryHydratesEmptyAndSkipsPopulated(t *testing.T) {
	acpSvc, eng := newADEHelperACPService(t, "")

	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.deps.ACP = acpSvc
	app.code.engines = []acphost.EngineInfo{eng}

	dir := t.TempDir()

	// Case 1: Cold restart (len(sess.items) == 0) with persisted ExternalSessionRef.
	tabCold := "tab-replay-cold"
	taskCold := codeTask{
		ID:          "task-replay-cold",
		TabID:       tabCold,
		ProjectPath: dir,
		EngineID:    eng.ID,
		Sessions: []codedb.TaskSession{{
			ID:                 tabCold,
			TaskID:             "task-replay-cold",
			EngineID:           eng.ID,
			ExternalSessionRef: "persisted-sess-1",
		}},
	}
	app.code.tasks = []codeTask{taskCold}
	app.code.activeTaskID = taskCold.ID

	app.startCodeACPSessionForTab(&app.code.tasks[0], tabCold, eng)
	sessCold := app.code.sessions[tabCold]
	if sessCold == nil {
		t.Fatal("expected cold session to exist")
	}
	if sessCold.running || sessCold.starting {
		t.Fatalf("replayed cold session must end idle, got running=%v starting=%v", sessCold.running, sessCold.starting)
	}
	var sawUser, sawAssistant, sawThinking, sawTool bool
	for _, it := range sessCold.items {
		switch it.kind {
		case codeItemUser:
			if strings.Contains(it.text, "请检查 auth.go") {
				sawUser = true
			}
		case codeItemAssistant:
			if strings.Contains(it.text, "auth.go 无异常") {
				sawAssistant = true
			}
			if strings.Contains(it.thinking, "先读取 auth.go 文件") {
				sawThinking = true
			}
			if !it.done {
				t.Fatalf("replayed assistant item must be done=true, got done=false (%+v)", it)
			}
		case codeItemTool:
			if it.toolCallID == "tc-replay-1" && it.done {
				sawTool = true
			}
		}
	}
	if !sawUser || !sawAssistant || !sawThinking || !sawTool {
		t.Fatalf("expected replayed user/assistant/thinking/tool items; got user=%v assistant=%v thinking=%v tool=%v items=%d",
			sawUser, sawAssistant, sawThinking, sawTool, len(sessCold.items))
	}

	// Case 2: Reconnect when UI already has items (len(sess.items) > 0) -> ReplayHistory=false, no duplicates.
	tabWarm := "tab-replay-warm"
	taskWarm := codeTask{
		ID:          "task-replay-warm",
		TabID:       tabWarm,
		ProjectPath: dir,
		EngineID:    eng.ID,
		Sessions: []codedb.TaskSession{{
			ID:                 tabWarm,
			TaskID:             "task-replay-warm",
			EngineID:           eng.ID,
			ExternalSessionRef: "persisted-sess-2",
		}},
	}
	app.code.tasks = append(app.code.tasks, taskWarm)
	sessWarm := app.ensureCodeSession(tabWarm)
	sessWarm.items = []*codeChatItem{
		{id: app.nextCodeID(), kind: codeItemUser, text: "已存在的消息", done: true},
	}

	app.startCodeACPSessionForTab(&app.code.tasks[1], tabWarm, eng)
	if len(sessWarm.items) != 1 || sessWarm.items[0].text != "已存在的消息" {
		t.Fatalf("expected populated session to skip replay and avoid duplicates, got %d items", len(sessWarm.items))
	}
}

func TestADEDynamicApprovalOptionsAndCancelledState(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	approvalSvc := &approval.Service{Timeout: 10 * time.Second}
	app.deps.Approval = approvalSvc

	tabID := "tab-approval-dyn"
	task := codeTask{
		ID:       "task-approval-dyn",
		TabID:    tabID,
		EngineID: "claude",
		Sessions: []codedb.TaskSession{{ID: tabID, TaskID: "task-approval-dyn", EngineID: "claude"}},
	}
	app.code.tasks = []codeTask{task}
	app.code.activeTaskID = task.ID

	// Register a real dynamic permission request in approval.Service with two distinct allow_always options.
	acpOpts := []approval.PermissionOption{
		{ID: "opt-once", Kind: "allow_once", Label: "仅允许本次"},
		{ID: "opt-always-repo", Kind: "allow_always", Label: "本仓库始终允许"},
		{ID: "opt-always-global", Kind: "allow_always", Label: "全局始终允许"},
		{ID: "opt-reject", Kind: "reject_once", Label: ""}, // empty label falls back to "拒绝"
	}
	idCh := make(chan string, 1)
	resCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		choice, err := approvalSvc.RequestPermissionOptions(context.Background(), acpOpts, func(id string) {
			idCh <- id
		})
		resCh <- choice
		errCh <- err
	}()
	approvalID := <-idCh

	evOpts := []events.ApprovalOption{
		{ID: "opt-once", Kind: events.ApprovalAllowOnce, Label: "仅允许本次"},
		{ID: "opt-always-repo", Kind: events.ApprovalAllowAlways, Label: "本仓库始终允许"},
		{ID: "opt-always-global", Kind: events.ApprovalAllowAlways, Label: "全局始终允许"},
		{ID: "opt-reject", Kind: events.ApprovalRejectOnce, Label: ""},
	}
	app.onCodeEvent(events.Event{
		Envelope: events.Envelope{SessionID: tabID},
		Type:     events.EventApprovalRequested,
		Payload: events.ApprovalRequested{
			ApprovalID: approvalID,
			ToolCallID: "tc-1",
			ToolName:   "bash",
			Title:      "执行命令",
			Payload:    `{"command":"go test ./..."}`,
			Options:    evOpts,
		},
	})

	sess := app.code.sessions[tabID]
	it := app.findApprovalItem(sess, approvalID)
	if it == nil || it.approval == nil {
		t.Fatal("expected approval item to be recorded")
	}
	if len(it.approval.Options) != 4 {
		t.Fatalf("expected 4 dynamic options stored on codeApproval, got %d", len(it.approval.Options))
	}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderCodeApprovalItem(c, pal, it)
	}, 900, 480)
	has(t, view, "仅允许本次")
	has(t, view, "本仓库始终允许")
	has(t, view, "全局始终允许")
	has(t, view, "拒绝")

	// Click the second allow_always option and verify exact OptionID resolution.
	click(t, view, "本仓库始终允许")

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("RequestPermissionOptions returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for dynamic approval resolution")
	}
	if got := <-resCh; got != "opt-always-repo" {
		t.Fatalf("resolved option ID = %q, want %q", got, "opt-always-repo")
	}
	if it.approval.State != cds.ApprovalAlways {
		t.Fatalf("approval state = %q, want %q", it.approval.State, cds.ApprovalAlways)
	}

	// Verify events.ApprovalCancelled maps to cds.ApprovalCancelled and renders "已失效" (distinct from "已拒绝").
	cancelID := "approval-stale-1"
	app.onCodeEvent(events.Event{
		Envelope: events.Envelope{SessionID: tabID},
		Type:     events.EventApprovalRequested,
		Payload: events.ApprovalRequested{
			ApprovalID: cancelID,
			ToolName:   "write_file",
			Title:      "写入文件",
		},
	})
	app.onCodeEvent(events.Event{
		Envelope: events.Envelope{SessionID: tabID},
		Type:     events.EventApprovalResolved,
		Payload: events.ApprovalResolved{
			ApprovalID: cancelID,
			Status:     events.ApprovalCancelled,
			Reason:     "用户已更新要求，原审批已失效",
		},
	})
	cancelledItem := app.findApprovalItem(sess, cancelID)
	if cancelledItem == nil || cancelledItem.approval == nil {
		t.Fatal("expected cancelled approval item")
	}
	if cancelledItem.approval.State != cds.ApprovalCancelled {
		t.Fatalf("cancelled approval state = %q, want %q", cancelledItem.approval.State, cds.ApprovalCancelled)
	}
	cancelView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderCodeApprovalItem(c, pal, cancelledItem)
	}, 900, 320)
	has(t, cancelView, "已失效")
	if cancelView.HasText("已拒绝") {
		t.Fatalf("cancelled approval should render 已失效, not 已拒绝; texts=%v", cancelView.Texts())
	}
}

func TestADESlashCompletionSetsCaretToEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  ui.Key
	}{
		{name: "Tab", key: ui.KeyTab},
		{name: "Enter", key: ui.KeyEnter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := newTestApp(t)
			app.ensureCodeInit()
			tabID := "tab-slash-" + tc.name
			task := codeTask{
				ID:       "task-slash-" + tc.name,
				TabID:    tabID,
				EngineID: "claude",
				Sessions: []codedb.TaskSession{{ID: tabID, TaskID: "task-slash-" + tc.name, EngineID: "claude"}},
			}
			app.code.tasks = []codeTask{task}
			app.code.activeTaskID = task.ID
			sess := app.ensureCodeSession(tabID)
			sess.availableCommands = []codeSlashCommand{
				{Name: "review", Description: "审查当前变更"},
			}
			view := ui.NewTester(func(c *ui.Context) {
				pal, _, _ := cds.Resolve(c, cds.ThemeLight)
				app.renderCodeComposerForPane(c, pal, &app.code.tasks[0], sess, true)
			}, 960, 480)

			click(t, view, "输入")
			view.Type("/rev")
			view.Frame()
			view.Key(0, tc.key)
			view.Frame()

			if sess.draft != "/review " {
				t.Fatalf("draft after %s completion = %q, want %q", tc.name, sess.draft, "/review ")
			}

			// Type immediately after completion: caret must be at the end of "/review ".
			view.Type("auth.go")
			view.Frame()
			if sess.draft != "/review auth.go" {
				t.Fatalf("draft after typing = %q, want %q (caret was not at end)", sess.draft, "/review auth.go")
			}
		})
	}
}

func TestADEHideSingleMainDirHeaderAndFilterTerminalRawPaths(t *testing.T) {
	app, _ := newTestApp(t)
	app.initCodeMaps()
	app.code.initOnce.Do(func() {})
	projDir := filepath.Join(t.TempDir(), "DemoProj")
	_ = os.MkdirAll(projDir, 0o755)
	app.code.projects = []ProjectInfo{{Path: projDir, Name: "DemoProj"}}
	app.code.activeProject = projDir

	mainTask := codeTask{
		ID:              "ws-single-main",
		Title:           "主工作区",
		ProjectPath:     projDir,
		WorkspaceCwd:    projDir,
		WorkspaceKind:   codedb.WorkspaceKindMainDir,
		GitBranch:       "main",
		EngineID:        "codex",
		TabID:           "sess-1",
		ActiveSessionID: "sess-1",
		Sessions: []codedb.TaskSession{
			{ID: "sess-1", TaskID: "ws-single-main", Title: "主对话", EngineID: "codex", Kind: codedb.ChatTab},
		},
	}
	rawPathTitle := `C:\Program Files\WindowsApps\Microsoft.PowerShell_7.4.6.0_x64__8wekyb3d8bbwe\pwsh.exe`
	shellTab := &codeWorkspaceTermTab{
		ID:        "term-shell-1",
		Title:     "本地终端",
		liveTitle: rawPathTitle,
		Dir:       projDir,
		Kind:      codedb.ShellTab,
		state:     codeTermReady,
	}
	app.code.tasks = []codeTask{mainTask}
	app.code.activeTaskID = mainTask.ID
	app.code.termTabsByTask[mainTask.ID] = []*codeWorkspaceTermTab{shellTab}

	// 1. Single MainDir workspace on default branch omits redundant "主目录" header in sidebar,
	//    and filters WindowsApps raw exe path from both sidebar and workspace tab bar.
	sideView := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Size(280, 720).Children(func() {
			app.codeSidebar(c)
		})
	}, 300, 720)
	sideView.Frame()
	if _, ok := sideView.Find("工作区 主目录"); ok {
		t.Fatalf("single MainDir workspace on default branch must hide redundant 主目录 header; texts=%v", sideView.Texts())
	}
	has(t, sideView, "主对话")
	if _, ok := sideView.Find("本地终端"); ok {
		t.Fatalf("left sidebar must list AI sessions only and hide plain Shell tabs; texts=%v", sideView.Texts())
	}
	for _, txt := range sideView.Texts() {
		if strings.Contains(txt, "WindowsApps") || strings.Contains(txt, "pwsh.exe") {
			t.Fatalf("sidebar leaked raw terminal exe path %q", txt)
		}
	}

	tabView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.reconcilePaneTree(&app.code.tasks[0])
		leaves := collectPaneLeaves(app.code.tasks[0].paneRoot)
		app.renderWorkspacePaneTabBar(c, pal, &app.code.tasks[0], leaves[0], false, true)
	}, 960, 120)
	tabView.Frame()
	has(t, tabView, "本地终端")
	for _, txt := range tabView.Texts() {
		if strings.Contains(txt, "WindowsApps") || strings.Contains(txt, "pwsh.exe") {
			t.Fatalf("tab bar leaked raw terminal exe path %q", txt)
		}
	}

	// 2. Non-default branch on single MainDir keeps its workspace header visible.
	app.code.tasks[0].GitBranch = "feat/hotfix"
	sideView.Frame()
	findRect(t, sideView, "工作区 主目录 · feat/hotfix")

	// 3. Single ManagedWorktree workspace keeps its branch header visible.
	app.code.tasks[0].WorkspaceKind = codedb.WorkspaceKindManagedWorktree
	app.code.tasks[0].GitBranch = "feat/wt"
	sideView.Frame()
	findRect(t, sideView, "工作区 feat/wt")

	// 4. Shared terminalDisplayTitle normalization & restoreTerminalTab fallback.
	if got := terminalDisplayTitle(&codeWorkspaceTermTab{
		Title:     "本地终端",
		liveTitle: `Administrator: C:\WINDOWS\system32\cmd.exe`,
		Kind:      codedb.ShellTab,
	}); got != "本地终端" {
		t.Fatalf("cmd.exe liveTitle should normalize to 本地终端, got %q", got)
	}
	if got := terminalDisplayTitle(&codeWorkspaceTermTab{
		Title:     "本地终端",
		liveTitle: "/usr/bin/zsh",
		Kind:      codedb.ShellTab,
	}); got != "本地终端" {
		t.Fatalf("/usr/bin/zsh liveTitle should normalize to 本地终端, got %q", got)
	}
	if got := terminalDisplayTitle(&codeWorkspaceTermTab{
		Title:     "本地终端",
		liveTitle: "npm test",
		Kind:      codedb.ShellTab,
	}); got != "npm test" {
		t.Fatalf("clean short OSC title should surface as npm test, got %q", got)
	}
	if got := terminalDisplayTitle(&codeWorkspaceTermTab{
		Title:     "构建日志",
		liveTitle: "npm test",
		Kind:      codedb.ShellTab,
	}); got != "构建日志" {
		t.Fatalf("user-renamed terminal title must be preserved, got %q", got)
	}

	restoredDefault := app.restoreTerminalTab(&app.code.tasks[0], codedb.TaskSession{
		ID:     "restored-shell-empty",
		TaskID: mainTask.ID,
		Kind:   codedb.ShellTab,
	})
	if restoredDefault.Title != "本地终端" {
		t.Fatalf("restored empty ShellTab title = %q, want 本地终端", restoredDefault.Title)
	}
	restoredPwsh := app.restoreTerminalTab(&app.code.tasks[0], codedb.TaskSession{
		ID:       "restored-shell-pwsh",
		TaskID:   mainTask.ID,
		Kind:     codedb.ShellTab,
		EngineID: "pwsh",
	})
	if restoredPwsh.Title != "PowerShell 7" {
		t.Fatalf("restored pwsh ShellTab title = %q, want PowerShell 7", restoredPwsh.Title)
	}
}

func TestADEUnifiedLauncherStableHeightAndShortPaths(t *testing.T) {
	app, _ := newTestApp(t)
	app.initCodeMaps()
	app.code.initOnce.Do(func() {})

	projRoot := filepath.Join(t.TempDir(), "deep", "nested", "workspace", "TangbaoRepo")
	wtPath := filepath.Join(t.TempDir(), "deep", "worktrees", "feat-auth")
	_ = os.MkdirAll(projRoot, 0o755)
	_ = os.MkdirAll(wtPath, 0o755)

	// Configure engines with 0, 2, and 12 models + ChatUIBlockedReason engine.
	var twelveModels []events.ACPModel
	for i := 1; i <= 12; i++ {
		twelveModels = append(twelveModels, events.ACPModel{
			ModelID: fmt.Sprintf("model-%02d", i),
			Name:    fmt.Sprintf("Model %02d", i),
		})
	}
	app.code.engines = []acphost.EngineInfo{
		{ID: "empty-eng", Label: "EmptyEngine", Kind: "acp", Available: true, SupportsACP: true, SupportsTUI: true},
		{ID: "small-eng", Label: "SmallEngine", Kind: "acp", Available: true, SupportsACP: true, SupportsTUI: true},
		{ID: "large-eng", Label: "LargeEngine", Kind: "acp", Available: true, SupportsACP: true, SupportsTUI: true},
		{ID: "qodercn", Label: "QoderCN", Kind: "acp", Available: true, SupportsACP: false, SupportsTUI: true},
	}
	app.code.capabilities.entries = map[string]*codeCapabilityEntry{
		"small-eng\x00acp": {
			latest: &codeCapabilityResult{
				choices: acphost.CapabilityChoices{
					Models: []events.ACPModel{
						{ModelID: "sm-1", Name: "Small 1"},
						{ModelID: "sm-2", Name: "Small 2"},
					},
					Options: []events.ACPConfigOption{{
						ID:       "thought_level",
						Category: "thought_level",
						Type:     "select",
						Options:  []byte(`[{"value":"low","name":"Low"},{"value":"high","name":"High"}]`),
					}},
				},
			},
		},
		"large-eng\x00acp": {
			latest: &codeCapabilityResult{
				choices: acphost.CapabilityChoices{
					Models: twelveModels,
					Options: []events.ACPConfigOption{{
						ID:       "thought_level",
						Category: "thought_level",
						Type:     "select",
						Options:  []byte(`[{"value":"low","name":"Low"},{"value":"medium","name":"Medium"},{"value":"high","name":"High"},{"value":"max","name":"Max"}]`),
					}},
				},
			},
		},
	}

	task := codeTask{
		ID:            "ws-height-test",
		Title:         "HeightWS",
		ProjectPath:   projRoot,
		WorkspaceCwd:  projRoot,
		WorkspaceKind: codedb.WorkspaceKindMainDir,
		EngineID:      "empty-eng",
	}
	app.code.tasks = []codeTask{task}
	app.code.activeTaskID = task.ID
	app.code.activeProject = projRoot

	// 1. Tab launcher height stays locked across 0 / 2 / 12 models and ChatUIBlockedReason.
	app.openLauncherForPane(&app.code.tasks[0], "")
	tabModalView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderTabLauncherModal(c, pal)
	}, 1280, 800)

	var baseLauncherRect, baseBtnRect ui.Rect
	for i, engID := range []string{"empty-eng", "small-eng", "large-eng", "qodercn"} {
		app.code.launchForm.engine = engID
		tabModalView.Frame()
		rect := findRect(t, tabModalView, "新建会话启动器")
		btn := findRect(t, tabModalView, "启动终端")
		if i == 0 {
			baseLauncherRect = rect
			baseBtnRect = btn
		} else {
			if d := rect.H - baseLauncherRect.H; d < -0.5 || d > 0.5 {
				t.Fatalf("tab launcher height jumped for %s: got %.1f, want %.1f", engID, rect.H, baseLauncherRect.H)
			}
			if d := rect.Y - baseLauncherRect.Y; d < -0.5 || d > 0.5 {
				t.Fatalf("tab launcher Y jumped for %s: got %.1f, want %.1f", engID, rect.Y, baseLauncherRect.Y)
			}
			if d := btn.Y - baseBtnRect.Y; d < -0.5 || d > 0.5 {
				t.Fatalf("launch button Y jumped for %s: got %.1f, want %.1f", engID, btn.Y, baseBtnRect.Y)
			}
		}
	}
	app.closeTabLauncher()

	// 2. Task modal height stays locked across worktree modes (主目录 / 独立 Worktree / 已有 Worktree) and engines.
	app.code.taskModal = codeTaskModalState{
		open:             true,
		projectPath:      projRoot,
		workspaceMode:    codedb.WorkspaceKindMainDir,
		startCommit:      "HEAD",
		adoptedPath:      wtPath,
		isGitRepo:        true,
		worktreesChecked: true,
		worktrees: []git.WorktreeInfo{
			{Path: projRoot, Branch: "main", IsMain: true},
			{Path: wtPath, Branch: "feat/auth"},
		},
		form: tabLaunchForm{engine: "empty-eng"},
	}
	taskModalView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderCodeTaskModal(c, pal)
	}, 1280, 800)

	var wsBaseRect ui.Rect
	modes := []codedb.WorkspaceKind{
		codedb.WorkspaceKindMainDir,
		codedb.WorkspaceKindManagedWorktree,
		codedb.WorkspaceKindAdoptedWorktree,
	}
	for mi, mode := range modes {
		for ei, engID := range []string{"empty-eng", "large-eng", "qodercn"} {
			app.code.taskModal.workspaceMode = mode
			app.code.taskModal.form.engine = engID
			taskModalView.Frame()
			rect := findRect(t, taskModalView, "新建会话启动器")
			if mi == 0 && ei == 0 {
				wsBaseRect = rect
			} else {
				if d := rect.H - wsBaseRect.H; d < -0.5 || d > 0.5 {
					t.Fatalf("task modal launcher H jumped (%s/%s): got %.1f, want %.1f", mode, engID, rect.H, wsBaseRect.H)
				}
				if d := rect.Y - wsBaseRect.Y; d < -0.5 || d > 0.5 {
					t.Fatalf("task modal launcher Y jumped (%s/%s): got %.1f, want %.1f", mode, engID, rect.Y, wsBaseRect.Y)
				}
			}
			if mode == codedb.WorkspaceKindAdoptedWorktree {
				has(t, taskModalView, "feat/auth · worktrees/feat-auth")
				if taskModalView.HasText(wtPath) {
					t.Fatalf("adopted worktree picker leaked full raw path %q; texts=%v", wtPath, taskModalView.Texts())
				}
			}
		}
	}

	// 3. Empty-state recent projects uses shortDisplayPath instead of overflowing full raw path.
	app.code.activeProject = ""
	app.code.activeTaskID = ""
	app.code.tasks = nil
	app.code.projectRecords = []codedb.Project{{
		ID:       "proj-recent-1",
		Name:     "TangbaoRepo",
		RootPath: projRoot,
	}}
	chatEmptyView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.codeConversationPaneForSession(c, pal, nil, nil, true)
	}, 960, 480)
	chatEmptyView.Frame()
	has(t, chatEmptyView, "TangbaoRepo · workspace/TangbaoRepo")
	if chatEmptyView.HasText(projRoot) {
		t.Fatalf("recent projects leaked raw full path %q; texts=%v", projRoot, chatEmptyView.Texts())
	}
}

func TestADECompactInsetTabBarMetrics(t *testing.T) {
	app, _ := newTestApp(t)
	app.initCodeMaps()
	app.code.initOnce.Do(func() {})
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true},
		{ID: "long-eng", Label: "Very Long Custom Engine Name", Kind: "acp", Available: true},
	}
	task := codeTask{
		ID:              "ws-tab-metrics",
		ProjectPath:     t.TempDir(),
		WorkspaceKind:   codedb.WorkspaceKindPlainDir,
		TabID:           "s1",
		ActiveSessionID: "s1",
		Sessions: []codedb.TaskSession{
			{ID: "s1", TaskID: "ws-tab-metrics", EngineID: "codex"},
			{ID: "s2", TaskID: "ws-tab-metrics", EngineID: "claude-code"},
			{ID: "s3", TaskID: "ws-tab-metrics", EngineID: "long-eng"},
		},
	}
	app.code.tasks = []codeTask{task}
	app.code.activeTaskID = task.ID
	app.reconcilePaneTree(&app.code.tasks[0])
	leaves := collectPaneLeaves(app.code.tasks[0].paneRoot)

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderWorkspacePaneTabBar(c, pal, &app.code.tasks[0], leaves[0], false, true)
	}, 1200, 120)
	view.Frame()

	bar := findRect(t, view, "工作区标签栏")
	if bar.H != cds.WorkspaceTabHeight {
		t.Fatalf("tab bar height = %.1f, want cds.WorkspaceTabHeight (%.1f)", bar.H, cds.WorkspaceTabHeight)
	}
	shortTab := findRect(t, view, "标签：Codex")
	shortClose := findRect(t, view, "关闭 Codex")
	longTab := findRect(t, view, "标签：Very Long Custom Engine Name")
	longClose := findRect(t, view, "关闭 Very Long Custom Engine Name")
	for _, pair := range [][2]ui.Rect{{shortTab, shortClose}, {longTab, longClose}} {
		btnR, closeR := pair[0], pair[1]
		chipW := (closeR.X + closeR.W - btnR.X) + 18
		if btnR.H < 24 || btnR.H > 26 {
			t.Fatalf("inset tab chip height = %.1f, want [24, 26]", btnR.H)
		}
		if chipW < 95 || chipW > 169 {
			t.Fatalf("inset tab chip width = %.1f outside [96, 168] (btn=%+v close=%+v)", chipW, btnR, closeR)
		}
	}
	if longTab.W <= shortTab.W+10 {
		t.Fatalf("expected adaptive long tab (%.1f) wider than short tab (%.1f)", longTab.W, shortTab.W)
	}
}
