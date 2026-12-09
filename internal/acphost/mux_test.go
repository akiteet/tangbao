package acphost

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"tangbao/agent"
	"testing"
	"time"
)

// TestACPMuxAdapter runs as a child of the test process and speaks ACP over stdio.
func TestACPMuxAdapter(t *testing.T) {
	if os.Getenv("TANGBAO_MUX_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	next := 0
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(2)
		}
		switch req.Method {
		case "initialize":
			cwd, err := os.Getwd()
			if err != nil {
				os.Exit(3)
			}
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"cwd":%q}}`+"\n", req.ID, cwd)
		case "session/new":
			next++
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"s%d"}}`+"\n", req.ID, next)
		case "session/prompt":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"agent_message_chunk","text":%q}}}`+"\n", req.Params.SessionID, req.Params.SessionID)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", req.ID)
		}
	}
	os.Exit(0)
}

func TestACPPoolRoutesAndStopsSessionsIndependently(t *testing.T) {
	t.Setenv("TANGBAO_MUX_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	service := newTestService(testDeps())
	entry := EngineInfo{ID: "mux-test", Command: exe, Args: []string{"-test.run=^TestACPMuxAdapter$"}, Kind: "acp", Available: true}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cwd := t.TempDir()
	pool, err := service.acquireACPPool(ctx, entry, cwd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID) })
	otherPool, err := service.acquireACPPool(ctx, entry, cwd)
	if err != nil || otherPool != pool {
		t.Fatalf("adapter was not shared: %v", err)
	}
	for _, tabID := range []string{"a", "b"} {
		raw, err := pool.client.NewSession(ctx, cwd)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		session := &acpSession{client: pool.client, pool: pool, session: result.SessionID, engineID: entry.ID, lastActive: time.Now()}
		pool.mu.Lock()
		pool.sessions[result.SessionID] = session
		pool.mu.Unlock()
		ready := make(chan struct{})
		close(ready)
		service.mu.Lock()
		service.sessions[tabID] = session
		service.tabs[tabID] = &acpTab{ready: ready, stopped: make(chan struct{}), key: tabID, id: result.SessionID, engineID: entry.ID}
		service.mu.Unlock()
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	received := make(map[string][]AgentUpdateFrame)
	var receivedMu sync.Mutex
	for _, tabID := range []string{"a", "b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			errs <- service.sendWithImages(id, "hello", nil, wire.Sink(func(frame AgentUpdateFrame) error {
				receivedMu.Lock()
				defer receivedMu.Unlock()
				received[id] = append(received[id], frame)
				return nil
			}), true)
		}(tabID)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// Per-session delivery is asynchronous; wait for the expected frames.
	wants := map[string]string{"a": "s1", "b": "s2"}
	deadline := time.Now().Add(3 * time.Second)
	for {
		pending := 0
		receivedMu.Lock()
		for tabID, want := range wants {
			found := false
			for _, frame := range received[tabID] {
				if frame.Text == want {
					found = true
					break
				}
			}
			if !found {
				pending++
			}
		}
		receivedMu.Unlock()
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			receivedMu.Lock()
			snapshot := map[string][]AgentUpdateFrame{}
			for tabID := range wants {
				snapshot[tabID] = append([]AgentUpdateFrame(nil), received[tabID]...)
			}
			receivedMu.Unlock()
			t.Fatalf("frames not delivered in time: %+v", snapshot)
		}
		time.Sleep(5 * time.Millisecond)
	}
	var flushed []AgentUpdateFrame
	var flushedMu sync.Mutex
	if err := service.sendWithImages("a", "flush", nil, wire.Sink(func(frame AgentUpdateFrame) error {
		flushedMu.Lock()
		defer flushedMu.Unlock()
		flushed = append(flushed, frame)
		return nil
	}), true); err != nil {
		t.Fatal(err)
	}
	flushedMu.Lock()
	if len(flushed) == 0 || flushed[0].Type != agent.FrameStart {
		t.Fatalf("new stream did not start with a start frame: %+v", flushed)
	}
	flushedMu.Unlock()
	if err := service.StopSession("a"); err != nil {
		t.Fatal(err)
	}
	if err := service.StopSession("a"); err != nil {
		t.Fatalf("repeated stop: %v", err)
	}
	flushedMu.Lock()
	count := len(flushed)
	flushedMu.Unlock()
	if service.sessions["a"] != nil || service.tabs["a"] != nil || pool.sessions["s1"] != nil {
		t.Fatal("stopped session left mappings")
	}
	if err := service.Send("a", "late", nil); err == nil {
		t.Fatal("stopped ACP session accepted a prompt")
	}
	if err := service.sendWithImages("a", "late", nil, wire.Sink(func(frame AgentUpdateFrame) error {
		flushedMu.Lock()
		defer flushedMu.Unlock()
		flushed = append(flushed, frame)
		return nil
	}), true); err == nil {
		t.Fatal("stopped session accepted sink send")
	}
	flushedMu.Lock()
	if len(flushed) != count {
		t.Fatalf("stopped session wrote frames: %+v", flushed[count:])
	}
	flushedMu.Unlock()
	select {
	case <-pool.client.Failed():
		t.Fatal("stopping a session killed the shared adapter")
	default:
	}
	if err := service.Send("b", "again", nil); err != nil {
		t.Fatalf("remaining session failed: %v", err)
	}
	if err := pool.client.Close(); err != nil {
		t.Fatal(err)
	}
}
