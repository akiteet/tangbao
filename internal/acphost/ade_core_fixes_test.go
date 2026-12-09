package acphost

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

	"tangbao/internal/approval"
	"tangbao/internal/events"
)

// TestACPCancelTurnHelper is a subprocess ACP adapter that blocks the first
// session/prompt until a session/cancel notification arrives, then handles a
// second session/prompt on the exact same session ID.
func TestACPCancelTurnHelper(t *testing.T) {
	if os.Getenv("TANGBAO_CANCEL_TURN_HELPER") != "1" {
		return
	}
	cancelFile := os.Getenv("TANGBAO_CANCEL_RECORD_FILE")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var mu sync.Mutex
	promptCount := 0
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
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"keep-alive-sess","modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default"},{"id":"yolo","name":"YOLO"}]}}}`+"\n", req.ID)
		case "session/prompt":
			mu.Lock()
			promptCount++
			n := promptCount
			if n == 1 {
				pendingPromptID = append([]byte(nil), req.ID...)
				mu.Unlock()
				// Block until session/cancel arrives.
				continue
			}
			mu.Unlock()
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"keep-alive-sess","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"SECOND_TURN_OK"}}}}`+"\n")
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", req.ID)
		case "session/cancel":
			if cancelFile != "" {
				_ = os.WriteFile(cancelFile, req.Params, 0600)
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

func TestCancelTurnPreservesSessionAndCapabilities(t *testing.T) {
	t.Setenv("TANGBAO_CANCEL_TURN_HELPER", "1")
	cancelFile := filepath.Join(t.TempDir(), "cancel.json")
	t.Setenv("TANGBAO_CANCEL_RECORD_FILE", cancelFile)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	svc := newTestService(Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			return []DetectedAgent{{
				ID:        "cancel-agent",
				Kind:      "acp",
				Command:   exe,
				Args:      []string{"-test.run=^TestACPCancelTurnHelper$"},
				Available: true,
			}}
		},
	})
	defer svc.Close()

	// CancelTurn on unknown tab must be a clean no-op.
	if err := svc.CancelTurn("nonexistent-tab"); err != nil {
		t.Fatalf("CancelTurn(unknown) = %v, want nil", err)
	}

	dir := t.TempDir()
	if _, err := svc.StartSession("tab-cancel", dir, "cancel-agent", ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}

	// Launch hanging first turn.
	done := make(chan error, 1)
	go func() {
		done <- svc.Send("tab-cancel", "first turn", nil)
	}()

	// Wait for promptCancel to be armed on the session.
	deadline := time.After(5 * time.Second)
	for {
		svc.mu.Lock()
		tab := svc.tabs["tab-cancel"]
		var sess *acpSession
		if tab != nil {
			sess = svc.sessions[tab.key]
		}
		svc.mu.Unlock()
		if sess != nil {
			sess.promptMu.Lock()
			armed := sess.promptCancel != nil
			sess.promptMu.Unlock()
			if armed {
				break
			}
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for prompt to start")
		case <-time.After(5 * time.Millisecond):
		}
	}

	// Cancel only the active turn.
	if err := svc.CancelTurn("tab-cancel"); err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("first Send did not finish after CancelTurn")
	}

	// Adapter must receive session/cancel for the session (notification is async on the pipe).
	var raw []byte
	readDeadline := time.After(2 * time.Second)
	for {
		var readErr error
		raw, readErr = os.ReadFile(cancelFile)
		if readErr == nil && len(raw) > 0 {
			break
		}
		select {
		case <-readDeadline:
			t.Fatalf("expected session/cancel to be recorded: %v", readErr)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !strings.Contains(string(raw), "keep-alive-sess") {
		t.Fatalf("unexpected session/cancel payload: %s", raw)
	}

	// Session and capabilities must remain alive (NOT destroyed!).
	if !svc.HasSession("tab-cancel") {
		t.Fatal("HasSession(tab-cancel) = false after CancelTurn; session was destroyed")
	}
	meta, _, err := svc.SessionCapabilities("tab-cancel")
	if err != nil {
		t.Fatalf("SessionCapabilities after CancelTurn: %v", err)
	}
	if meta.Modes == nil || len(meta.Modes.AvailableModes) != 2 {
		t.Fatalf("live capabilities lost after CancelTurn: %+v", meta)
	}

	// Follow-up turn must succeed on the exact same ACP session.
	var secondText strings.Builder
	err = svc.Send("tab-cancel", "second turn", func(ev events.Event) error {
		if td, ok := ev.Payload.(events.TextDelta); ok {
			secondText.WriteString(td.Text)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("second Send after CancelTurn: %v", err)
	}
	if secondText.String() != "SECOND_TURN_OK" {
		t.Fatalf("second turn text = %q, want SECOND_TURN_OK", secondText.String())
	}
}

func TestResumeSessionReplayHistoryOption(t *testing.T) {
	t.Setenv("TANGBAO_RESUME_IMG_HELPER", "normal")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, replay := range []bool{true, false} {
		name := "suppress_replay"
		if replay {
			name = "preserve_replay"
		}
		t.Run(name, func(t *testing.T) {
			svc := newTestService(Deps{
				DataDir: t.TempDir(),
				Discover: func(map[string]DetectedAgent) []DetectedAgent {
					return []DetectedAgent{{
						ID:        "resume-agent",
						Kind:      "acp",
						Command:   exe,
						Args:      []string{"-test.run=^TestACPResumeAndImageHelper$"},
						Available: true,
					}}
				},
			})
			defer svc.Close()

			tabID := "tab-" + name
			_, err := svc.StartSessionWithOptions(tabID, t.TempDir(), "resume-agent", "", "", SessionStartOptions{
				ResumeSessionID: "prev-session-42",
				ReplayHistory:   replay,
			})
			if err != nil {
				t.Fatalf("StartSessionWithOptions: %v", err)
			}

			snap, err := svc.TaskSnapshot(tabID)
			if err != nil {
				t.Fatalf("TaskSnapshot: %v", err)
			}
			// Replayed session must be idle, never stuck in "running".
			if snap.Status != "idle" {
				t.Fatalf("snap.Status = %q, want idle", snap.Status)
			}

			// Live capabilities must be populated in both modes.
			meta, opts, err := svc.SessionCapabilities(tabID)
			if err != nil {
				t.Fatalf("SessionCapabilities: %v", err)
			}
			if !strings.Contains(string(meta.AvailableCommands), "review") {
				t.Fatalf("expected review command in meta, got %+v", meta)
			}
			if meta.Modes == nil || meta.Modes.CurrentModeID != "code" {
				t.Fatalf("expected currentModeId=code, got %+v", meta.Modes)
			}
			if len(opts) == 0 || opts[0].ID != "thought_level" {
				t.Fatalf("expected thought_level config option, got %+v", opts)
			}

			var hasUser, hasThought, hasAgent, hasTool bool
			for _, item := range snap.Items {
				if strings.Contains(item.Text, "OLD_USER_REPLAY") {
					hasUser = true
				}
				if strings.Contains(item.Text, "OLD_THOUGHT_REPLAY") {
					hasThought = true
				}
				if strings.Contains(item.Text, "OLD_AGENT_REPLAY") {
					hasAgent = true
				}
				if item.Event != nil {
					switch p := item.Event.Payload.(type) {
					case events.ToolStarted:
						if p.ToolCallID == "old-tool-1" {
							hasTool = true
						}
					case events.ToolFinished:
						if p.ToolCallID == "old-tool-1" {
							hasTool = true
						}
					}
				}
			}
			if replay {
				if !hasUser || !hasThought || !hasAgent || !hasTool {
					t.Fatalf("ReplayHistory=true missed replayed items: user=%v thought=%v agent=%v tool=%v items=%+v",
						hasUser, hasThought, hasAgent, hasTool, snap.Items)
				}
			} else {
				if hasUser || hasThought || hasAgent || hasTool {
					t.Fatalf("ReplayHistory=false leaked replayed items: items=%+v", snap.Items)
				}
			}
		})
	}
}

func TestDynamicACPPermissionOptionsPreservedAndResolvedByID(t *testing.T) {
	approvalSvc := &approval.Service{}
	s, pool, _, _, frames, framesMu := newFSTestSetup(t, approvalSvc)

	// Intercept ApprovalRequested & ApprovalResolved events and resolve by the SECOND allow_always option ID.
	resolved := make(chan events.ApprovalRequested, 1)
	var resolvedEv *events.ApprovalResolved
	var resolvedMu sync.Mutex
	origSink := s.Sink
	s.Sink = func(ev events.Event) error {
		if origSink != nil {
			_ = origSink(ev)
		}
		if req, ok := ev.Payload.(events.ApprovalRequested); ok {
			select {
			case resolved <- req:
			default:
			}
			go func(id string) {
				if err := approvalSvc.Resolve(id, "opt-prefix"); err != nil {
					t.Errorf("Resolve(opt-prefix) failed: %v", err)
				}
			}(req.ApprovalID)
		}
		if resEv, ok := ev.Payload.(events.ApprovalResolved); ok {
			resolvedMu.Lock()
			cp := resEv
			resolvedEv = &cp
			resolvedMu.Unlock()
		}
		return nil
	}
	_ = frames
	_ = framesMu

	params := json.RawMessage(`{
		"sessionId": "acp-fs",
		"toolCall": {"toolCallId": "tc-1", "title": "Run shell command", "rawInput": {"command": "git status"}},
		"options": [
			{"optionId": "opt-once", "kind": "allow_once", "name": "Allow once"},
			{"optionId": "opt-session", "kind": "allow_always", "name": "Allow for session"},
			{"optionId": "opt-prefix", "kind": "allow_always", "name": "Allow git prefix"},
			{"optionId": "opt-deny", "kind": "reject_once", "name": "Reject"}
		]
	}`)

	res, err := s.handleACPRequest(pool, context.Background(), "session/request_permission", params)
	if err != nil {
		t.Fatalf("handleACPRequest: %v", err)
	}

	var reqEvent events.ApprovalRequested
	select {
	case reqEvent = <-resolved:
	case <-time.After(2 * time.Second):
		t.Fatal("did not observe ApprovalRequested event")
	}

	if len(reqEvent.Options) != 4 {
		t.Fatalf("len(ApprovalRequested.Options) = %d, want 4: %+v", len(reqEvent.Options), reqEvent.Options)
	}
	wantIDs := []string{"opt-once", "opt-session", "opt-prefix", "opt-deny"}
	for i, wantID := range wantIDs {
		if reqEvent.Options[i].ID != wantID {
			t.Fatalf("option[%d].ID = %q, want %q", i, reqEvent.Options[i].ID, wantID)
		}
	}

	rawRes, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(rawRes, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Outcome.Outcome != "selected" || decoded.Outcome.OptionID != "opt-prefix" {
		t.Fatalf("permission response = %s, want selected opt-prefix", rawRes)
	}

	// Verify ApprovalResolved event recorded approved + allow_always.
	resolvedMu.Lock()
	gotResolved := resolvedEv
	resolvedMu.Unlock()
	if gotResolved == nil {
		t.Fatal("missing ApprovalResolved event")
	}
	if gotResolved.Status != events.ApprovalApproved || gotResolved.Decision != events.ApprovalAllowAlways {
		t.Fatalf("ApprovalResolved = %+v, want approved/allow_always", *gotResolved)
	}
}

func TestApproveFSPermissiveModesAndReadOnly(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		op       string
		readOnly bool
		want     bool
	}{
		{"yolo", "write", false, true},
		{"YOLO", "read", false, true},
		{" full-access ", "write", false, true},
		{"fullaccess", "write", false, true},
		{"agent-full-access", "write", false, true},
		{"danger-full-access", "write", false, true},
		{"dontAsk", "write", false, true},
		{"dont-ask", "read", false, true},
		{"bypassPermissions", "write", false, true},
		{"bypass-permissions", "write", false, true},
		{"acceptEdits", "write", false, true},
		{"auto-edit", "write", false, true},
		{"autoedit", "read", false, true},
		// readOnly strictly blocks write auto-approval even in yolo/bypassPermissions.
		{"yolo", "write", true, false},
		{"bypassPermissions", "write", true, false},
		{"full-access", "write", true, false},
		{"auto-edit", "write", true, false},
		// readOnly still permits read auto-approval in permissive modes.
		{"yolo", "read", true, true},
		{"bypassPermissions", "read", true, true},
		// Restrictive / default modes never auto-approve.
		{"default", "write", false, false},
		{"default", "read", false, false},
		{"plan", "write", false, false},
		{"", "write", false, false},
	} {
		if got := isFSModeAutoApproved(tc.mode, tc.op, tc.readOnly); got != tc.want {
			t.Errorf("isFSModeAutoApproved(%q, %q, readOnly=%v) = %v, want %v",
				tc.mode, tc.op, tc.readOnly, got, tc.want)
		}
	}

	// End-to-end FS handler test: yolo writes without prompting, readOnly blocks writes.
	req := &scriptedFSRequester{
		decide: func(_ int, _ context.Context, _ map[string]string) (string, error) {
			t.Error("unexpected permission prompt in permissive mode")
			return "deny", nil
		},
	}
	s, pool, session, project, _, _ := newFSTestSetup(t, req)
	session.modes.CurrentModeID = "yolo"

	if _, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file",
		json.RawMessage(`{"sessionId":"acp-fs","path":"ok.txt","content":"hello"}`)); err != nil {
		t.Fatalf("write in yolo mode failed: %v", err)
	}
	if req.callCount() != 0 {
		t.Fatalf("expected 0 prompts in yolo mode, got %d", req.callCount())
	}
	got, err := os.ReadFile(filepath.Join(project, "ok.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("written file = %q, %v", got, err)
	}

	// Enable readOnly: write must be rejected even in yolo mode, read still allowed.
	session.readOnly = true
	if _, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file",
		json.RawMessage(`{"sessionId":"acp-fs","path":"blocked.txt","content":"nope"}`)); err == nil {
		t.Fatal("expected write to fail when session.readOnly is true in yolo mode")
	}
	if _, err := s.handleACPRequest(pool, context.Background(), "fs/read_text_file",
		json.RawMessage(`{"sessionId":"acp-fs","path":"ok.txt"}`)); err != nil {
		t.Fatalf("read in yolo + readOnly mode failed: %v", err)
	}
}

func TestDetectAgentsGeminiBuiltin(t *testing.T) {
	if !IsBuiltinEngineID("gemini") {
		t.Fatal("IsBuiltinEngineID(\"gemini\") = false, want true")
	}
	for _, tc := range []struct {
		name     string
		binName  string
		binPath  string
		wantArgs []string
	}{
		{"primary gemini binary", "gemini", "/usr/local/bin/gemini", []string{"--acp"}},
		{"fallback gemini-cli binary", "gemini-cli", "/usr/local/bin/gemini-cli", []string{"--acp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			find := func(name string) string {
				if name == tc.binName {
					return tc.binPath
				}
				return ""
			}
			got := DetectAgents(find, nil)
			var found *DetectedAgent
			for i := range got {
				if got[i].ID == "gemini" {
					found = &got[i]
					break
				}
			}
			if found == nil {
				t.Fatal("gemini engine not returned by DetectAgents")
			}
			if !found.Available || found.Kind != "acp" || found.Label != "Gemini CLI" {
				t.Fatalf("unexpected gemini DetectedAgent: %+v", *found)
			}
			if found.Command != tc.binPath || len(found.Args) != len(tc.wantArgs) || found.Args[0] != tc.wantArgs[0] {
				t.Fatalf("command/args = %q %#v, want %q %#v", found.Command, found.Args, tc.binPath, tc.wantArgs)
			}
			if !found.SupportsACP || !found.SupportsTUI || found.InstallHint == "" {
				t.Fatalf("capabilities/hint = %+v", *found)
			}
		})
	}
}
