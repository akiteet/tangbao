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
