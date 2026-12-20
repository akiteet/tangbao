package acphost

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
)

func TestACPPermissionPersistsMetadataToCodeDB(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	db, err := codedb.Open(ctx, dataDir)
	if err != nil {
		t.Fatalf("codedb.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	approvalSvc := &approval.Service{}
	approvalSvc.SetTimeout(5 * time.Second)
	hostSvc, err := codehost.NewService(codehost.Config{
		DB:        db,
		Approvals: approvalSvc,
		DataDir:   dataDir,
	})
	if err != nil {
		t.Fatalf("codehost.NewService: %v", err)
	}

	proj, err := hostSvc.OpenProject(ctx, filepath.Join(dataDir, "repo"))
	if err != nil {
		t.Fatalf("OpenProject: %v", err)
	}
	detail, err := hostSvc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Approval Metadata Task",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	taskID := detail.Task.ID
	tabID := detail.Sessions[0].ID

	s, pool, sess, _, _, _ := newFSTestSetup(t, approvalSvc)
	// Replace the synthetic "tab" mapping from newFSTestSetup with the real task/session IDs.
	s.mu.Lock()
	delete(s.tabs, "tab")
	delete(s.snapshots, "tab")
	sess.taskID = taskID
	s.tabs[tabID] = &acpTab{
		ready:    make(chan struct{}),
		stopped:  make(chan struct{}),
		key:      "key",
		id:       "acp-fs",
		engineID: "codex",
		taskID:   taskID,
	}
	close(s.tabs[tabID].ready)
	s.mu.Unlock()

	// Publish RunStarted so snapshot has a concrete RunID.
	started := s.PublishTaskEvent(tabID, events.Runtime(events.RunStarted{EngineID: "codex"}))
	wantRunID := started.RunID

	gotApproval := make(chan codedb.Approval, 1)
	s.Sink = func(ev events.Event) error {
		if req, ok := ev.Payload.(events.ApprovalRequested); ok {
			go func(id string) {
				pending, listErr := hostSvc.ListPendingApprovals(ctx, taskID)
				if listErr != nil {
					t.Errorf("ListPendingApprovals: %v", listErr)
					return
				}
				if len(pending) == 1 {
					gotApproval <- pending[0]
				} else {
					t.Errorf("ListPendingApprovals(%q) len=%d, want 1", taskID, len(pending))
				}
				if _, resErr := hostSvc.ResolveApproval(ctx, id, "opt-once", "mobile:test"); resErr != nil {
					t.Errorf("ResolveApproval: %v", resErr)
				}
			}(req.ApprovalID)
		}
		return nil
	}

	params := json.RawMessage(`{
		"sessionId": "acp-fs",
		"toolCall": {"toolCallId": "tc-42", "name": "bash", "title": "Run tests", "rawInput": {"command": "go test ./..."}},
		"options": [
			{"optionId": "opt-once", "kind": "allow_once", "name": "Allow once"},
			{"optionId": "opt-deny", "kind": "reject_once", "name": "Deny"}
		]
	}`)
	res, err := s.handleACPRequest(pool, ctx, "session/request_permission", params)
	if err != nil {
		t.Fatalf("handleACPRequest: %v", err)
	}

	var rec codedb.Approval
	select {
	case rec = <-gotApproval:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for persisted pending approval")
	}

	if rec.TaskID != taskID {
		t.Fatalf("Approval.TaskID = %q, want %q", rec.TaskID, taskID)
	}
	if rec.SessionID != tabID {
		t.Fatalf("Approval.SessionID = %q, want %q", rec.SessionID, tabID)
	}
	if rec.RunID != wantRunID {
		t.Fatalf("Approval.RunID = %q, want %q", rec.RunID, wantRunID)
	}
	if rec.ToolCallID != "tc-42" {
		t.Fatalf("Approval.ToolCallID = %q, want tc-42", rec.ToolCallID)
	}
	if rec.ToolName != "bash" {
		t.Fatalf("Approval.ToolName = %q, want bash", rec.ToolName)
	}
	if rec.Title != "Run tests" {
		t.Fatalf("Approval.Title = %q, want Run tests", rec.Title)
	}
	if !strings.Contains(rec.PayloadJSON, "go test ./...") {
		t.Fatalf("Approval.PayloadJSON = %q, want command payload", rec.PayloadJSON)
	}
	if !strings.Contains(rec.OptionsJSON, "opt-once") {
		t.Fatalf("Approval.OptionsJSON = %q, want opt-once", rec.OptionsJSON)
	}

	rawRes, _ := json.Marshal(res)
	if !strings.Contains(string(rawRes), `"opt-once"`) {
		t.Fatalf("unexpected ACP permission result: %s", rawRes)
	}

	// Verify FS approval path also populates task_id / session_id / tool metadata.
	gotFS := make(chan codedb.Approval, 1)
	s.Sink = func(ev events.Event) error {
		if req, ok := ev.Payload.(events.ApprovalRequested); ok {
			go func(id string) {
				pending, listErr := hostSvc.ListPendingApprovals(ctx, taskID)
				if listErr == nil && len(pending) == 1 {
					gotFS <- pending[0]
				}
				_, _ = hostSvc.ResolveApproval(ctx, id, "allow_once", "desktop")
			}(req.ApprovalID)
		}
		return nil
	}

	fsParams := json.RawMessage(`{"sessionId":"acp-fs","path":"hello.txt","content":"hi"}`)
	if _, err := s.handleACPRequest(pool, ctx, "fs/write_text_file", fsParams); err != nil {
		t.Fatalf("handleACPRequest(fs/write_text_file): %v", err)
	}

	var fsRec codedb.Approval
	select {
	case fsRec = <-gotFS:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for persisted FS approval")
	}
	if fsRec.TaskID != taskID || fsRec.SessionID != tabID {
		t.Fatalf("FS approval task/session = (%q,%q), want (%q,%q)", fsRec.TaskID, fsRec.SessionID, taskID, tabID)
	}
	if fsRec.ToolName != "write" || !strings.Contains(fsRec.Title, "hello.txt") {
		t.Fatalf("FS approval tool/title = (%q,%q), want write / hello.txt", fsRec.ToolName, fsRec.Title)
	}
	if !strings.Contains(fsRec.PayloadJSON, "hello.txt") || !strings.Contains(fsRec.OptionsJSON, "allow_once") {
		t.Fatalf("FS approval payload/options incomplete: payload=%q options=%q", fsRec.PayloadJSON, fsRec.OptionsJSON)
	}
}

func TestAddEventObserverGlobalNonBlockingAndDeadlockFree(t *testing.T) {
	s := NewService(Deps{
		Discover: func(map[string]DetectedAgent) []DetectedAgent { return nil },
	})
	t.Cleanup(func() { _ = s.Close() })

	var mu sync.Mutex
	seen := make([]string, 0, 4)
	doneCh := make(chan struct{})
	var doneOnce sync.Once

	unsub := s.AddEventObserver(func(tabID string, ev events.Event, snap events.TaskSnapshot) {
		// Re-entrantly invoke Service read methods that acquire s.mu to verify no deadlock.
		_ = s.HasSession(tabID)
		_, _ = s.TaskSnapshot(tabID)
		_ = s.List()

		mu.Lock()
		seen = append(seen, tabID+":"+string(ev.Type))
		count := len(seen)
		mu.Unlock()
		if count >= 3 {
			doneOnce.Do(func() { close(doneCh) })
		}
	})
	defer unsub()

	s.CommitSnapshot("tab-a", "k-a", func(snap *events.TaskSnapshot) {
		snap.TaskID = "task-a"
		snap.Status = "idle"
	})
	s.PublishTaskEvent("tab-a", events.Runtime(events.RunStarted{EngineID: "codex"}))
	s.PublishTaskEvent("tab-b", events.Runtime(events.TextDelta{Text: "hello"}))

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		mu.Lock()
		got := append([]string(nil), seen...)
		mu.Unlock()
		t.Fatalf("timed out waiting for global observer events; got=%v", got)
	}

	// Verify unsubscribe can be called safely from inside a callback without deadlocking.
	unsubSelfDone := make(chan struct{})
	var selfUnsub func()
	selfUnsub = s.AddEventObserver(func(tabID string, ev events.Event, snap events.TaskSnapshot) {
		if selfUnsub != nil {
			selfUnsub()
		}
		select {
		case <-unsubSelfDone:
		default:
			close(unsubSelfDone)
		}
	})
	s.PublishTaskEvent("tab-c", events.Runtime(events.TextDelta{Text: "bye"}))
	select {
	case <-unsubSelfDone:
	case <-time.After(2 * time.Second):
		t.Fatal("re-entrant unsubscribe deadlocked or timed out")
	}

	if err := s.CloseWatchers("", time.Now().Add(2*time.Second)); err != nil {
		t.Fatalf("CloseWatchers: %v", err)
	}
}
