package acphost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangbao/acp"
	"tangbao/internal/events"
)

func TestACPPoolWorkingDirectoryIsolation(t *testing.T) {
	t.Setenv("TANGBAO_MUX_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{sessions: make(map[string]*acpSession), tabs: make(map[string]*acpTab)}
	entry := EngineInfo{ID: "isolation-test", Command: exe, Args: []string{"-test.run=^TestACPMuxAdapter$"}, Kind: "acp"}
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID) })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	firstCwd, secondCwd := t.TempDir(), t.TempDir()
	first, err := service.acquireACPPool(ctx, entry, firstCwd)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.acquireACPPool(ctx, entry, secondCwd)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("different projects shared an adapter")
	}
	for _, tt := range []struct {
		cwd  string
		pool *acpPool
	}{{firstCwd, first}, {secondCwd, second}} {
		var initialized struct {
			Cwd string `json:"cwd"`
		}
		if err := json.Unmarshal(tt.pool.initResponse, &initialized); err != nil {
			t.Fatal(err)
		}
		if filepath.Clean(initialized.Cwd) != filepath.Clean(tt.cwd) {
			t.Fatalf("adapter cwd = %q, want %q", initialized.Cwd, tt.cwd)
		}
		shared, err := service.acquireACPPool(ctx, entry, filepath.Join(tt.cwd, "."))
		if err != nil || shared != tt.pool {
			t.Fatalf("same project did not share its adapter: %v", err)
		}
	}
	running := service.runningACPEngines()
	if len(running) != 1 || !running[entry.ID].Running {
		t.Fatalf("pools not aggregated by engine: %+v", running)
	}
	wantCount := first.client.ProcessCount() + second.client.ProcessCount()
	if count, err := service.StopAll(entry.ID); err != nil || count != wantCount {
		t.Fatalf("StopAll = %d, %v; want %d", count, err, wantCount)
	}
	for _, pool := range []*acpPool{first, second} {
		select {
		case <-pool.client.Failed():
		default:
			t.Fatal("StopAll left a project adapter running")
		}
	}
	if len(service.acpPools) != 0 || len(service.runningACPEngines()) != 0 {
		t.Fatal("StopAll left pool or running-engine mappings")
	}
}

func TestACPSessionNormalizerIsolation(t *testing.T) {
	for _, action := range []string{"restart", "new"} {
		t.Run(action, func(t *testing.T) {
			service, old := newACPStartupSession(t)
			old.updateMu.Lock()
			old.normalizer.Normalize(old.session, json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"tool","title":"old","status":"completed"}}`))
			normalizer := old.normalizer.(*testNormalizer)
			normalizer.poisoned = true
			old.updateMu.Unlock()
			if action == "restart" {
				if err := service.restartACP("tab", old, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := service.Stop("tab"); err != nil {
					t.Fatal(err)
				}
				if _, err := service.start(old.projectPath, old.engineID, "", "", "", "tab", nil); err != nil {
					t.Fatal(err)
				}
			}
			session := service.sessions["tab"]
			if session == old || session.session != old.session {
				t.Fatal("expected a fresh host session with a reused ACP ID")
			}
			session.updateMu.Lock()
			defer session.updateMu.Unlock()
			for _, kind := range []string{"agent_message_chunk", "agent_thought_chunk", "user_message_chunk"} {
				frame, ok := normalizeWire(session.normalizer, session.session, json.RawMessage(`{"update":{"sessionUpdate":"`+kind+`","text":"fresh"}}`))
				if !ok || frame.Text != "fresh" {
					t.Fatalf("%s inherited old stream state: %+v, %v", kind, frame, ok)
				}
			}
			frame, ok := normalizeWire(session.normalizer, session.session, json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"tool","rawOutput":"new"}}`))
			if !ok || frame.Title != "" || frame.Status != "pending" || frame.Text != "new" {
				t.Fatalf("new session inherited tool snapshot: %+v, %v", frame, ok)
			}
		})
	}
}

func TestACPUnsupportedAgentRequest(t *testing.T) {
	service := &Service{}
	_, err := service.handleACPRequest(nil, context.Background(), "unknown/method", json.RawMessage(`{}`))
	var rpcErr *acp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
		t.Fatalf("unsupported request error = %v; want RPC code -32601", err)
	}
}

func TestACPHostRejectsTangmaEngineID(t *testing.T) {
	service := newTestService(testDeps())
	t.Cleanup(func() { _ = service.Close() })
	if _, err := service.StartSession("tab", t.TempDir(), "tangma", ""); err == nil {
		t.Fatal("acphost accepted tangma engineID")
	}
	if _, err := service.Start(t.TempDir(), "tangma", "", "", nil); err == nil {
		t.Fatal("acphost Start accepted tangma engineID")
	}
	for _, entry := range service.List() {
		if entry.ID == "tangma" {
			t.Fatalf("acphost List exposed tangma: %+v", entry)
		}
	}
}

func TestACPReadOnlySessionDeniesWriteTextFile(t *testing.T) {
	req := &scriptedFSRequester{
		decide: func(int, context.Context, map[string]string) (string, error) {
			return "opt-allow", nil
		},
	}
	s, pool, session, project, frames, framesMu := newFSTestSetup(t, req)
	session.readOnly = true
	session.role = "reviewer"
	session.taskID = "task-ro-1"

	_, err := s.handleACPRequest(pool, context.Background(), "fs/write_text_file", json.RawMessage(`{"sessionId":"acp-fs","path":"blocked.txt","content":"should not write\n"}`))
	if err == nil || !strings.Contains(err.Error(), "read-only review session: fs/write_text_file denied") {
		t.Fatalf("expected read-only denial error, got %v", err)
	}
	if req.callCount() != 0 {
		t.Fatalf("read-only session unexpectedly requested permission: %d", req.callCount())
	}
	if _, statErr := os.Stat(filepath.Join(project, "blocked.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("read-only session created blocked.txt on disk: %v", statErr)
	}
	framesMu.Lock()
	var sawDenial bool
	for _, f := range *frames {
		if f.Type == "error" && strings.Contains(f.Error, "read-only review session: fs/write_text_file denied") {
			sawDenial = true
		}
	}
	framesMu.Unlock()
	if !sawDenial {
		t.Fatalf("expected denial notice frame, got %+v", *frames)
	}
}

func TestACPSessionMetadataOnSnapshot(t *testing.T) {
	service := newTestService(testDeps())
	t.Cleanup(func() { _ = service.Close() })
	service.mu.Lock()
	service.tabs["tab-ro"] = &acpTab{
		ready:    make(chan struct{}),
		stopped:  make(chan struct{}),
		key:      "k-ro",
		engineID: "codex",
		taskID:   "task-99",
		role:     "reviewer",
		readOnly: true,
	}
	service.mu.Unlock()
	service.CommitSnapshot("tab-ro", "k-ro", func(snapshot *events.TaskSnapshot) {
		snapshot.Status = "idle"
	})
	snap, err := service.TaskSnapshot("tab-ro")
	if err != nil {
		t.Fatal(err)
	}
	if snap.TaskID != "task-99" || snap.Role != "reviewer" || !snap.ReadOnly {
		t.Fatalf("snapshot metadata mismatch: %+v", snap)
	}
}

// TestACPTransientStartHelper models Antigravity's intermittent -32603 startup
// failure modes using a counter file shared across spawned processes.
func TestACPTransientStartHelper(t *testing.T) {
	mode := os.Getenv("TANGBAO_TRANSIENT_START_HELPER")
	if mode == "" {
		return
	}
	counterFile := os.Getenv("TANGBAO_TRANSIENT_COUNTER_FILE")
	spawnFile := os.Getenv("TANGBAO_TRANSIENT_SPAWN_FILE")
	bumpFile := func(path string) int {
		if path == "" {
			return 0
		}
		data, _ := os.ReadFile(path)
		n := len(strings.TrimSpace(string(data))) + 1
		_ = os.WriteFile(path, []byte(strings.Repeat("x", n)), 0600)
		return n
	}
	spawnNum := bumpFile(spawnFile)
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(2)
		}
		switch req.Method {
		case "initialize":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}`+"\n", req.ID)
		case "session/cancel", "session/close":
		case "session/new":
			callNum := bumpFile(counterFile)
			switch mode {
			case "warm-retry":
				if callNum == 1 {
					fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"Failed to start Antigravity conversation"}}`+"\n", req.ID)
					continue
				}
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"warm-ok-%d-%d"}}`+"\n", req.ID, spawnNum, callNum)
			case "recycle":
				if spawnNum == 1 {
					fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"Failed to start Antigravity conversation"}}`+"\n", req.ID)
					continue
				}
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"recycled-ok-%d-%d"}}`+"\n", req.ID, spawnNum, callNum)
			case "always-32603":
				fmt.Fprintln(os.Stderr, "trajectory db lock busy")
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"Failed to start Antigravity conversation","data":{"reason":"db busy"}}}`+"\n", req.ID)
			case "invalid-params":
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Invalid params"}}`+"\n", req.ID)
			}
		}
	}
	os.Exit(0)
}

func withFastACPStartRetries(t *testing.T) {
	t.Helper()
	origWarm, origRecycle := acpStartWarmRetryDelay, acpStartRecycleRetryDelay
	acpStartWarmRetryDelay = 5 * time.Millisecond
	acpStartRecycleRetryDelay = 5 * time.Millisecond
	t.Cleanup(func() {
		acpStartWarmRetryDelay = origWarm
		acpStartRecycleRetryDelay = origRecycle
	})
}

func TestACPStartTransient32603WarmRetry(t *testing.T) {
	withFastACPStartRetries(t)
	dir := t.TempDir()
	counterFile := filepath.Join(dir, "calls")
	spawnFile := filepath.Join(dir, "spawns")
	t.Setenv("TANGBAO_TRANSIENT_START_HELPER", "warm-retry")
	t.Setenv("TANGBAO_TRANSIENT_COUNTER_FILE", counterFile)
	t.Setenv("TANGBAO_TRANSIENT_SPAWN_FILE", spawnFile)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entry := EngineInfo{ID: "antigravity", Command: exe, Args: []string{"-test.run=^TestACPTransientStartHelper$"}, Kind: "acp", Available: true}
	service := newTestService(testDeps())
	service.registry = []EngineInfo{entry}
	service.detectedAt = time.Now()
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID); _ = service.Close() })

	id, err := service.StartSession("tab-warm", dir, entry.ID, "")
	if err != nil {
		t.Fatalf("expected warm retry to recover from first -32603, got: %v", err)
	}
	if id != "warm-ok-1-2" {
		t.Fatalf("unexpected session id = %q, want warm-ok-1-2 (same warm process, 2nd session/new)", id)
	}
}

func TestACPStartTransient32603PoolRecycle(t *testing.T) {
	withFastACPStartRetries(t)
	dir := t.TempDir()
	counterFile := filepath.Join(dir, "calls")
	spawnFile := filepath.Join(dir, "spawns")
	t.Setenv("TANGBAO_TRANSIENT_START_HELPER", "recycle")
	t.Setenv("TANGBAO_TRANSIENT_COUNTER_FILE", counterFile)
	t.Setenv("TANGBAO_TRANSIENT_SPAWN_FILE", spawnFile)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entry := EngineInfo{ID: "antigravity", Command: exe, Args: []string{"-test.run=^TestACPTransientStartHelper$"}, Kind: "acp", Available: true}
	service := newTestService(testDeps())
	service.registry = []EngineInfo{entry}
	service.detectedAt = time.Now()
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID); _ = service.Close() })

	id, err := service.StartSession("tab-recycle", dir, entry.ID, "")
	if err != nil {
		t.Fatalf("expected pool recycle retry to succeed, got: %v", err)
	}
	if id != "recycled-ok-2-3" {
		t.Fatalf("unexpected session id = %q, want recycled-ok-2-3 (2nd spawned process, 3rd session/new)", id)
	}
}

func TestACPStartPersistent32603EvictsAndFormatsDiagnostics(t *testing.T) {
	withFastACPStartRetries(t)
	dir := t.TempDir()
	counterFile := filepath.Join(dir, "calls")
	spawnFile := filepath.Join(dir, "spawns")
	t.Setenv("TANGBAO_TRANSIENT_START_HELPER", "always-32603")
	t.Setenv("TANGBAO_TRANSIENT_COUNTER_FILE", counterFile)
	t.Setenv("TANGBAO_TRANSIENT_SPAWN_FILE", spawnFile)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entry := EngineInfo{ID: "antigravity", Command: exe, Args: []string{"-test.run=^TestACPTransientStartHelper$"}, Kind: "acp", Available: true}
	service := newTestService(testDeps())
	service.registry = []EngineInfo{entry}
	service.detectedAt = time.Now()
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID); _ = service.Close() })

	_, err = service.StartSession("tab-fail", dir, entry.ID, "")
	if err == nil {
		t.Fatal("expected persistent -32603 to fail")
	}
	msg := err.Error()
	for _, want := range []string{"ACP error -32603", "Failed to start Antigravity conversation", "retried 2 times", "db busy"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("diagnostic error %q missing %q", msg, want)
		}
	}
	service.acpMu.Lock()
	remainingPools := len(service.acpPools)
	service.acpMu.Unlock()
	if remainingPools != 0 {
		t.Fatalf("expected failed empty pool to be evicted, found %d pools", remainingPools)
	}
}

func TestACPStartNonTransientErrorDoesNotRetry(t *testing.T) {
	withFastACPStartRetries(t)
	dir := t.TempDir()
	counterFile := filepath.Join(dir, "calls")
	t.Setenv("TANGBAO_TRANSIENT_START_HELPER", "invalid-params")
	t.Setenv("TANGBAO_TRANSIENT_COUNTER_FILE", counterFile)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entry := EngineInfo{ID: "antigravity", Command: exe, Args: []string{"-test.run=^TestACPTransientStartHelper$"}, Kind: "acp", Available: true}
	service := newTestService(testDeps())
	service.registry = []EngineInfo{entry}
	service.detectedAt = time.Now()
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID); _ = service.Close() })

	_, err = service.StartSession("tab-32602", dir, entry.ID, "")
	if err == nil || !strings.Contains(err.Error(), "-32602") {
		t.Fatalf("expected -32602 error, got %v", err)
	}
	raw, _ := os.ReadFile(counterFile)
	if len(strings.TrimSpace(string(raw))) != 1 {
		t.Fatalf("non-transient error should not retry; got %d attempts", len(strings.TrimSpace(string(raw))))
	}
}
