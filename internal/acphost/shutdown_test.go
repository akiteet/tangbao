package acphost

import (
	"tangbao/internal/events"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func newStopACPPool(t *testing.T) (*Service, *acpPool) {
	t.Helper()
	t.Setenv("TANGBAO_MUX_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	service := newTestService(testDeps())
	entry := EngineInfo{ID: "stop-mux", Command: exe, Args: []string{"-test.run=^TestACPMuxAdapter$"}, Kind: "acp", Available: true}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := service.acquireACPPool(ctx, entry, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.client.Close() })
	for _, key := range []string{"tab", "unscoped", "pool-only"} {
		raw, err := pool.client.NewSession(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		session := &acpSession{client: pool.client, pool: pool, session: response.SessionID, engineID: entry.ID, lastActive: time.Now()}
		pool.sessions[session.session] = session
		if key != "pool-only" {
			service.sessions[key] = session
		}
		if key == "tab" {
			ready := make(chan struct{})
			close(ready)
			service.tabs[key] = &acpTab{key: key, id: session.session, engineID: entry.ID, ready: ready, stopped: make(chan struct{})}
		}
	}
	return service, pool
}

func assertStoppedACPPool(t *testing.T, service *Service, pool *acpPool) {
	t.Helper()
	if len(service.sessions) != 0 || len(service.tabs) != 0 || len(pool.sessions) != 0 || len(service.acpPools) != 0 {
		t.Fatalf("remaining mappings: service=%d, tabs=%d, pool=%d, adapters=%d", len(service.sessions), len(service.tabs), len(pool.sessions), len(service.acpPools))
	}
	select {
	case <-pool.client.Failed():
	default:
		t.Fatal("adapter process survived pool shutdown")
	}
	if err := service.StopSession("tab"); err != nil {
		t.Fatal(err)
	}
	if err := pool.client.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStopAllACPClearsAllMappings(t *testing.T) {
	service, pool := newStopACPPool(t)
	if _, err := service.StopAll(pool.entry.ID); err != nil {
		t.Fatal(err)
	}
	assertStoppedACPPool(t, service, pool)
	if count, err := service.StopAll(pool.entry.ID); err != nil || count != 0 {
		t.Fatalf("repeated StopAll count=%d, err=%v", count, err)
	}
}

func TestACPPoolIdleEvictionCleansMappings(t *testing.T) {
	service, pool := newStopACPPool(t)
	future := time.Now().Add(20 * time.Minute)
	service.sessions["tab"].activeRequests = 1
	service.reclaimIdlePools(future, 10*time.Minute)
	if len(service.acpPools) != 1 {
		t.Fatal("evicted pool with an active request")
	}
	service.sessions["tab"].activeRequests = 0
	service.reclaimIdlePools(future, 10*time.Minute)
	assertStoppedACPPool(t, service, pool)
}

func TestSessionFrameFallbackDoesNotReplayDroppedFrames(t *testing.T) {
	service := &Service{}
	session := &acpSession{}
	service.emitSessionFrame(session, events.Runtime(events.UserMessageChunk{MessageID: "user-1", Text: "hello"}))
	var got []AgentUpdateFrame
	service.Sink = wire.Sink(func(frame AgentUpdateFrame) error {
		got = append(got, frame)
		return nil
	})
	service.emitSessionFrame(session, events.Runtime(events.UserMessageChunk{MessageID: "user-2", Text: "next"}))
	if len(got) != 1 || got[0].MessageID != "user-2" || got[0].Text != "next" {
		t.Fatalf("fallback received unexpected frames: %+v", got)
	}
}

func TestACPUnresponsiveShutdownHelper(t *testing.T) {
	mode := os.Getenv("TANGBAO_UNRESPONSIVE_ACP_SHUTDOWN")
	if mode == "" {
		return
	}
	if mode == "init_hang" {
		done := make(chan struct{})
		go func() {
			buf := make([]byte, 256)
			for {
				if _, err := os.Stdin.Read(buf); err != nil {
					close(done)
					return
				}
			}
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		os.Exit(0)
	}
	scanner := bufio.NewScanner(os.Stdin)
	next := 0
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
		case "session/new":
			next++
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"unresponsive-%d"}}`+"\n", req.ID, next)
		case "session/prompt":
			select {}
		}
	}
	os.Exit(0)
}

func TestServiceCloseBoundedOnUnresponsiveACP(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("unresponsive_prompt", func(t *testing.T) {
		t.Setenv("TANGBAO_UNRESPONSIVE_ACP_SHUTDOWN", "prompt_hang")
		service := newTestService(testDeps())
		service.closeTimeout = 150 * time.Millisecond
		entry := EngineInfo{
			ID:        "unresponsive-acp",
			Command:   exe,
			Args:      []string{"-test.run=^TestACPUnresponsiveShutdownHelper$"},
			Kind:      "acp",
			Available: true,
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		pool, err := service.acquireACPPool(ctx, entry, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pool.client.Close() })

		raw, err := pool.client.NewSession(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		var resp struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		session := &acpSession{client: pool.client, pool: pool, session: resp.SessionID, engineID: entry.ID, lastActive: time.Now()}
		pool.mu.Lock()
		pool.sessions[resp.SessionID] = session
		pool.mu.Unlock()
		ready := make(chan struct{})
		close(ready)
		service.mu.Lock()
		service.sessions["acp-tab"] = session
		service.tabs["acp-tab"] = &acpTab{ready: ready, stopped: make(chan struct{}), key: "acp-tab", id: resp.SessionID, engineID: entry.ID}
		service.mu.Unlock()

		sendErr := make(chan error, 1)
		go func() { sendErr <- service.Send("acp-tab", "hang", nil) }()

		deadline := time.After(5 * time.Second)
		for {
			session.promptMu.Lock()
			inFlight := session.promptCancel != nil
			session.promptMu.Unlock()
			if inFlight {
				break
			}
			select {
			case <-deadline:
				t.Fatal("ACP prompt never started")
			case <-time.After(time.Millisecond):
			}
		}

		start := time.Now()
		closeErr := service.Close()
		elapsed := time.Since(start)
		if closeErr != nil && !strings.Contains(closeErr.Error(), "incomplete cleanup: acp pool close timed out") {
			t.Fatalf("Close returned unexpected error: %v", closeErr)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("Close took %v on unresponsive ACP prompt", elapsed)
		}
		if closeErr == nil {
			select {
			case <-pool.client.Done():
			default:
				t.Fatal("Close reported success before the ACP process exited")
			}
		}
		select {
		case <-pool.client.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("pool ACP client process survived Service.Close")
		}
		if err := <-sendErr; err == nil {
			t.Fatal("hung ACP prompt unexpectedly succeeded")
		}
		service.acpMu.Lock()
		poolsLen := len(service.acpPools)
		service.acpMu.Unlock()
		if poolsLen != 0 {
			t.Fatalf("acpPools not cleared: %d", poolsLen)
		}
	})

	t.Run("unresponsive_initialize", func(t *testing.T) {
		t.Setenv("TANGBAO_UNRESPONSIVE_ACP_SHUTDOWN", "init_hang")
		service := newTestService(testDeps())
		service.closeTimeout = 80 * time.Millisecond
		entry := EngineInfo{
			ID:        "unresponsive-init",
			Command:   exe,
			Args:      []string{"-test.run=^TestACPUnresponsiveShutdownHelper$"},
			Kind:      "acp",
			Available: true,
		}
		acquireDone := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, err := service.acquireACPPool(ctx, entry, t.TempDir())
			acquireDone <- err
		}()

		deadline := time.After(5 * time.Second)
		for {
			service.acpMu.Lock()
			count := len(service.acpPools)
			service.acpMu.Unlock()
			if count > 0 {
				break
			}
			select {
			case <-deadline:
				t.Fatal("acquireACPPool did not register pool")
			case <-time.After(time.Millisecond):
			}
		}

		start := time.Now()
		err := service.Close()
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("expected timeout error during hung ACP init")
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("Close took %v on hung ACP initialize", elapsed)
		}
		select {
		case <-service.reclaimDone:
		case <-time.After(2 * time.Second):
			t.Fatal("reclaimIdle did not exit")
		}
		select {
		case <-acquireDone:
		case <-time.After(5 * time.Second):
			t.Fatal("acquireACPPool helper did not terminate")
		}
	})

	t.Run("single_session_stop_keeps_shared_acp_pool", func(t *testing.T) {
		service, pool := newStopACPPool(t)
		t.Cleanup(func() { _ = service.Close() })
		if err := service.StopSession("tab"); err != nil {
			t.Fatalf("StopSession = %v", err)
		}
		select {
		case <-pool.client.Failed():
			t.Fatal("single session stop closed shared ACP pool client")
		default:
		}
		if err := service.Close(); err != nil {
			t.Fatalf("Service.Close = %v", err)
		}
		select {
		case <-pool.client.Failed():
		case <-time.After(2 * time.Second):
			t.Fatal("Service.Close did not close shared ACP pool client")
		}
	})
}

func TestServiceCloseAggregatesHookAndWatcherErrors(t *testing.T) {
	service := newTestService(testDeps())
	service.closeTimeout = 30 * time.Millisecond
	hookErr := errors.New("terminal cleanup failed")
	service.SetShutdownHook(func(context.Context) error { return hookErr })
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	service.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	_, err := service.AttachWatcher("tab", wire.Sink(func(AgentUpdateFrame) error {
		close(started)
		<-release
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	service.PublishTaskEvent("tab", events.Runtime(events.TextDelta{Text: "update"}))
	<-started
	err = service.Close()
	if !errors.Is(err, hookErr) || !strings.Contains(err.Error(), "watch") {
		t.Fatalf("Close = %v, want hook and watcher errors", err)
	}
}

func TestCloseJoinsStopAllOwningACPClient(t *testing.T) {
	service, pool := newStopACPPool(t)
	service.closeTimeout = 2 * time.Second
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	service.CommitSnapshot("tab", "tab", func(*events.TaskSnapshot) {})
	_, err := service.AttachWatcher("tab", wire.Sink(func(AgentUpdateFrame) error { close(entered); <-release; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	service.PublishTaskEvent("tab", events.Runtime(events.TextDelta{Text: "update"}))
	<-entered
	stopResult := make(chan error, 1)
	go func() { _, err := service.StopAll(pool.entry.ID); stopResult <- err }()
	deadline := time.After(5 * time.Second)
	for {
		service.acpMu.Lock()
		pools := len(service.acpPools)
		service.acpMu.Unlock()
		service.mu.Lock()
		tab := service.tabs["tab"]
		service.mu.Unlock()
		if pools == 0 && tab == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("StopAll did not reach watcher wait")
		case <-time.After(time.Millisecond):
		}
	}
	closeResult := make(chan error, 1)
	go func() { closeResult <- service.Close() }()
	select {
	case err := <-closeResult:
		t.Fatalf("Close returned before ACP owner finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	if err := <-stopResult; err != nil {
		t.Fatalf("StopAll: %v", err)
	}
	if err := <-closeResult; err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-pool.client.Failed():
	default:
		t.Fatal("ACP client survived Close")
	}
}
