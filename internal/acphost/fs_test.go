package acphost

import (
	"tangbao/internal/events"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"tangbao/acp"
	"tangbao/agent"
	"testing"
	"time"
)

type scriptedFSRequester struct {
	mu      sync.Mutex
	calls   int
	timeout time.Duration
	decide  func(call int, ctx context.Context, options map[string]string) (string, error)
}

func (r *scriptedFSRequester) PermissionTimeout() time.Duration {
	if r.timeout > 0 {
		return r.timeout
	}
	return 5 * time.Second
}

func (r *scriptedFSRequester) RequestPermission(ctx context.Context, options map[string]string, emit func(string)) (string, error) {
	r.mu.Lock()
	r.calls++
	call := r.calls
	r.mu.Unlock()
	if emit != nil {
		emit(fmt.Sprintf("fs-approval-%d", call))
	}
	return r.decide(call, ctx, options)
}

func (r *scriptedFSRequester) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func TestACPFSInitializeHelper(t *testing.T) {
	if os.Getenv("TANGBAO_FS_INIT_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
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
			outPath := os.Getenv("TANGBAO_FS_INIT_RECORD")
			if outPath != "" {
				_ = os.WriteFile(outPath, req.Params, 0600)
			}
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}`+"\n", req.ID)
		case "session/new":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"s-fs"}}`+"\n", req.ID)
		case "session/close", "session/cancel":
		}
	}
	os.Exit(0)
}

func TestACPFSInitializeCapabilityAdvertisement(t *testing.T) {
	t.Setenv("TANGBAO_FS_INIT_HELPER", "1")
	recordPath := filepath.Join(t.TempDir(), "init-params.json")
	t.Setenv("TANGBAO_FS_INIT_RECORD", recordPath)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	service := newTestService(testDeps())
	t.Cleanup(func() { _ = service.Close() })
	entry := EngineInfo{ID: "fs-init", Command: exe, Args: []string{"-test.run=^TestACPFSInitializeHelper$"}, Kind: "acp", Available: true}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := service.acquireACPPool(ctx, entry, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var params struct {
		ClientCapabilities struct {
			FS struct {
				ReadTextFile  bool `json:"readTextFile"`
				WriteTextFile bool `json:"writeTextFile"`
			} `json:"fs"`
		} `json:"clientCapabilities"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	if !params.ClientCapabilities.FS.ReadTextFile || !params.ClientCapabilities.FS.WriteTextFile {
		t.Fatalf("clientCapabilities.fs = %+v, raw=%s", params.ClientCapabilities.FS, raw)
	}
}

func newFSTestSetup(t *testing.T, requester PermissionRequester) (*Service, *acpPool, *acpSession, string, *[]AgentUpdateFrame, *sync.Mutex) {
	t.Helper()
	project := t.TempDir()
	outside := t.TempDir()
	_ = outside
	deps := testDeps()
	if requester != nil {
		deps.Permission = func() PermissionRequester { return requester }
	}
	s := newTestService(deps)
	var framesMu sync.Mutex
	var frames []AgentUpdateFrame
	s.Sink = wire.Sink(func(f AgentUpdateFrame) error {
		framesMu.Lock()
		frames = append(frames, f)
		framesMu.Unlock()
		return nil
	})
	session := &acpSession{
		session: "acp-fs",
		cwd:     project,
		modes: &ACPModes{
			CurrentModeID: "default",
			AvailableModes: []ACPMode{
				{ID: "default", Name: "Default"},
				{ID: "acceptEdits", Name: "Accept Edits"},
			},
		},
	}
	pool := &acpPool{sessions: map[string]*acpSession{"acp-fs": session}}
	s.sessions["key"] = session
	s.tabs["tab"] = &acpTab{key: "key", id: "acp-fs"}
	s.CommitSnapshot("tab", "key", func(snap *events.TaskSnapshot) { snap.Status = "running" })
	return s, pool, session, project, &frames, &framesMu
}

func TestACPFSReadTextFileConfinedAndApproved(t *testing.T) {
	req := &scriptedFSRequester{
		decide: func(_ int, _ context.Context, _ map[string]string) (string, error) {
			return "allow_once", nil
		},
	}
	s, pool, _, project, _, _ := newFSTestSetup(t, req)
	filePath := filepath.Join(project, "sub", "notes.txt")
	if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filePath, []byte("line1\nline2\nline3\nline4\n"), 0600); err != nil {
		t.Fatal(err)
	}

	res, err := s.handleACPRequest(pool, context.Background(), "fs/read_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"sub/notes.txt","line":2,"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]any)
	if out["content"] != "line2\nline3\n" {
		t.Fatalf("unexpected content: %q", out["content"])
	}
	if req.callCount() != 1 {
		t.Fatalf("expected 1 approval call, got %d", req.callCount())
	}

	// Reject traversal outside project root before asking approval.
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	_ = os.WriteFile(outsideFile, []byte("secret"), 0600)
	for _, badPath := range []string{"../secret.txt", outsideFile} {
		raw, _ := json.Marshal(map[string]any{"sessionId": "acp-fs", "path": badPath})
		_, err := s.handleACPRequest(pool, context.Background(), "fs/read_text_file", raw)
		var rpcErr *acp.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32602 {
			t.Fatalf("path %q expected -32602, got %v", badPath, err)
		}
	}
	if req.callCount() != 1 {
		t.Fatalf("traversal must not invoke approval, got calls=%d", req.callCount())
	}

	// Symlink pointing outside project root must be rejected.
	linkPath := filepath.Join(project, "escape.txt")
	if err := os.Symlink(outsideFile, linkPath); err == nil {
		_, err = s.handleACPRequest(pool, context.Background(), "fs/read_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"escape.txt"}`))
		var rpcErr *acp.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32602 {
			t.Fatalf("symlink escape expected -32602, got %v", err)
		}
	}

	// Binary data rejected.
	binPath := filepath.Join(project, "bin.dat")
	if err := os.WriteFile(binPath, []byte{0, 1, 2, 3}, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = s.handleACPRequest(pool, context.Background(), "fs/read_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"bin.dat"}`))
	var rpcErr *acp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32000 {
		t.Fatalf("binary file expected -32000, got %v", err)
	}
}

func TestACPFSWriteTextFileApprovalSnapshotsAndDiff(t *testing.T) {
	t.Run("nil_permission_denies_write", func(t *testing.T) {
		s, pool, _, project, _, _ := newFSTestSetup(t, nil)
		_, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"a.txt","content":"hello"}`))
		var rpcErr *acp.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32000 {
			t.Fatalf("expected -32000 when permission nil, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(project, "a.txt")); !os.IsNotExist(statErr) {
			t.Fatalf("denied write created file: %v", statErr)
		}
	})

	t.Run("allow_deny_timeout_and_always_allow", func(t *testing.T) {
		req := &scriptedFSRequester{
			timeout: 50 * time.Millisecond,
			decide: func(call int, ctx context.Context, _ map[string]string) (string, error) {
				switch call {
				case 1:
					return "deny", nil
				case 2:
					<-ctx.Done()
					return "", ctx.Err()
				case 3:
					return "allow_once", nil
				default:
					return "always_allow", nil
				}
			},
		}
		s, pool, _, project, frames, framesMu := newFSTestSetup(t, req)
		target := filepath.Join(project, "doc.txt")
		if err := os.WriteFile(target, []byte("old line\n"), 0600); err != nil {
			t.Fatal(err)
		}

		// 1. User denies write: file unchanged, snapshot pending approval cleared.
		if _, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"doc.txt","content":"denied"}`)); err == nil {
			t.Fatal("expected deny error")
		}
		if got, _ := os.ReadFile(target); string(got) != "old line\n" {
			t.Fatalf("denied write modified file: %q", got)
		}
		if snap, err := s.TaskSnapshot("tab"); err != nil || snap.PendingApproval != nil {
			t.Fatalf("pending approval not cleared: %+v %v", snap, err)
		}

		// 2. Approval timeout: emits error & permission_resolved.
		if _, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"doc.txt","content":"timeout"}`)); err == nil {
			t.Fatal("expected timeout error")
		}
		framesMu.Lock()
		hasTimeoutErr := false
		for _, f := range *frames {
			if f.Type == agent.FrameError && strings.Contains(f.Error, "timeout") {
				hasTimeoutErr = true
			}
		}
		*frames = nil
		framesMu.Unlock()
		if !hasTimeoutErr {
			t.Fatal("missing timeout error frame")
		}

		// 3. allow_once: writes file, records pre-write snapshot, emits diff FrameToolCall.
		if _, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"doc.txt","content":"new line\n"}`)); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(target); string(got) != "new line\n" {
			t.Fatalf("file content = %q", got)
		}
		snaps, err := s.FileSnapshots("tab")
		if err != nil || len(snaps) != 1 || snaps[0].Path != "doc.txt" || !snaps[0].Exists || snaps[0].Content != "old line\n" {
			t.Fatalf("unexpected file snapshots: %+v, err=%v", snaps, err)
		}
		framesMu.Lock()
		var toolFrame *AgentUpdateFrame
		for i := range *frames {
			if (*frames)[i].Type == agent.FrameToolCall {
				toolFrame = &(*frames)[i]
			}
		}
		framesMu.Unlock()
		if toolFrame == nil || toolFrame.Path != "doc.txt" || !strings.Contains(toolFrame.Unified, "-old line") || !strings.Contains(toolFrame.Unified, "+new line") {
			t.Fatalf("unexpected tool diff frame: %+v", toolFrame)
		}

		// 4. always_allow caches write approval for subsequent calls.
		if _, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"doc.txt","content":"v2\n"}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"doc.txt","content":"v3\n"}`)); err != nil {
			t.Fatal(err)
		}
		if req.callCount() != 4 {
			t.Fatalf("expected always_allow to skip 5th approval, calls=%d", req.callCount())
		}
		if got, _ := os.ReadFile(target); string(got) != "v3\n" {
			t.Fatalf("final content = %q", got)
		}
	})

	t.Run("acceptEdits_bypasses_fs_prompt_and_captures_new_file", func(t *testing.T) {
		req := &scriptedFSRequester{
			decide: func(_ int, _ context.Context, _ map[string]string) (string, error) {
				return "", errors.New("should not prompt")
			},
		}
		s, pool, session, project, frames, framesMu := newFSTestSetup(t, req)
		session.modes.CurrentModeID = "acceptEdits"
		if _, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"fresh.txt","content":"brand new\n"}`)); err != nil {
			t.Fatal(err)
		}
		if req.callCount() != 0 {
			t.Fatalf("acceptEdits unexpectedly requested permission: %d", req.callCount())
		}
		snaps, err := s.FileSnapshots("tab")
		if err != nil || len(snaps) != 1 || snaps[0].Exists {
			t.Fatalf("unexpected snapshots for new file: %+v, err=%v", snaps, err)
		}
		framesMu.Lock()
		var unified string
		for _, f := range *frames {
			if f.Type == agent.FrameToolCall {
				unified = f.Unified
			}
		}
		framesMu.Unlock()
		if !strings.Contains(unified, "--- /dev/null") || !strings.Contains(unified, "+++ b/fresh.txt") || !strings.Contains(unified, "+brand new") {
			t.Fatalf("unexpected new-file diff: %q", unified)
		}
		if got, _ := os.ReadFile(filepath.Join(project, "fresh.txt")); string(got) != "brand new\n" {
			t.Fatalf("unexpected written file: %q", got)
		}
	})
}
