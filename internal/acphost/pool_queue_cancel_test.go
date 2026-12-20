package acphost

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"tangbao/acp"
)

func TestACPUpdateQueueLosslessBurst(t *testing.T) {
	const totalChunks = 5000
	s := NewService(Deps{DataDir: t.TempDir()})
	defer s.Close()

	session := &acpSession{session: "burst-sess"}
	pool := &acpPool{sessions: map[string]*acpSession{"burst-sess": session}}
	session.pool = pool

	entered := make(chan struct{})
	release := make(chan struct{})
	var firstOnce sync.Once
	var mu sync.Mutex
	var gotText, gotThought, gotUser strings.Builder

	session.emitter.SetSink(wire.Sink(func(f AgentUpdateFrame) error {
		firstOnce.Do(func() {
			close(entered)
			<-release
		})
		mu.Lock()
		switch f.Type {
		case "delta":
			gotText.WriteString(f.Text)
		case "reasoning_delta":
			gotThought.WriteString(f.Text)
		case "user_message_chunk":
			gotUser.WriteString(f.Text)
		}
		mu.Unlock()
		return nil
	}))

	// Trigger slow consumer with a chunk larger than any streaming redactor lookahead.
	firstChunk := "BEGIN_STREAM_" + strings.Repeat("A", 64) + "|"
	s.routeACPUpdate(pool, acp.Notification{
		Method: "session/update",
		Params: json.RawMessage(fmt.Sprintf(`{"sessionId":"burst-sess","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}`, firstChunk)),
	})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("consumer did not start")
	}

	var wantText, wantThought, wantUser strings.Builder
	wantText.WriteString(firstChunk)
	for i := 0; i < totalChunks; i++ {
		tok := fmt.Sprintf("c%d;", i)
		wantText.WriteString(tok)
		s.routeACPUpdate(pool, acp.Notification{
			Method: "session/update",
			Params: json.RawMessage(fmt.Sprintf(`{"sessionId":"burst-sess","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}`, tok)),
		})
	}
	for i := 0; i < 400; i++ {
		tok := fmt.Sprintf("r%d;", i)
		wantThought.WriteString(tok)
		s.routeACPUpdate(pool, acp.Notification{
			Method: "session/update",
			Params: json.RawMessage(fmt.Sprintf(`{"sessionId":"burst-sess","update":{"sessionUpdate":"agent_thought_chunk","text":%q}}`, tok)),
		})
	}
	for i := 0; i < 400; i++ {
		tok := fmt.Sprintf("u%d;", i)
		wantUser.WriteString(tok)
		s.routeACPUpdate(pool, acp.Notification{
			Method: "session/update",
			Params: json.RawMessage(fmt.Sprintf(`{"sessionId":"burst-sess","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":%q}}}`, tok)),
		})
	}

	close(release)
	s.waitACPUpdatesDrained(session, 5*time.Second)
	s.flushSessionStreamRedactors(session)

	pool.mu.Lock()
	closeACPUpdatesLocked(pool, session)
	pool.mu.Unlock()

	mu.Lock()
	defer mu.Unlock()
	if gotText.String() != wantText.String() {
		t.Fatalf("agent_message_chunk loss detected: got len %d, want len %d", gotText.Len(), wantText.Len())
	}
	if gotThought.String() != wantThought.String() {
		t.Fatalf("agent_thought_chunk loss detected: got len %d, want len %d", gotThought.Len(), wantThought.Len())
	}
	if gotUser.String() != wantUser.String() {
		t.Fatalf("user_message_chunk loss detected: got len %d, want len %d", gotUser.Len(), wantUser.Len())
	}
}

func TestACPUpdateQueueBackpressureUnblocksOnClose(t *testing.T) {
	s := NewService(Deps{DataDir: t.TempDir()})
	defer s.Close()

	session := &acpSession{session: "bp-sess"}
	pool := &acpPool{sessions: map[string]*acpSession{"bp-sess": session}}
	session.pool = pool

	entered := make(chan struct{})
	release := make(chan struct{})
	var firstOnce sync.Once
	session.emitter.SetSink(wire.Sink(func(AgentUpdateFrame) error {
		firstOnce.Do(func() {
			close(entered)
			<-release
		})
		return nil
	}))

	s.routeACPUpdate(pool, acp.Notification{
		Method: "session/update",
		Params: json.RawMessage(`{"sessionId":"bp-sess","update":{"sessionUpdate":"tool_call","toolCallId":"tc-0","title":"t0","status":"pending"}}`),
	})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("backpressure test consumer did not start")
	}

	for i := 1; i <= acpUpdateQueueLimit; i++ {
		s.routeACPUpdate(pool, acp.Notification{
			Method: "session/update",
			Params: json.RawMessage(fmt.Sprintf(`{"sessionId":"bp-sess","update":{"sessionUpdate":"tool_call","toolCallId":"tc-%d","title":"t%d","status":"pending"}}`, i, i)),
		})
	}

	blocked := make(chan struct{})
	go func() {
		defer close(blocked)
		s.routeACPUpdate(pool, acp.Notification{
			Method: "session/update",
			Params: json.RawMessage(`{"sessionId":"bp-sess","update":{"sessionUpdate":"tool_call","toolCallId":"tc-overflow","title":"overflow","status":"pending"}}`),
		})
	}()

	select {
	case <-blocked:
		t.Fatal("expected routeACPUpdate to block under backpressure when queue is full of non-coalesceable frames")
	case <-time.After(30 * time.Millisecond):
	}

	pool.mu.Lock()
	closeACPUpdatesLocked(pool, session)
	pool.mu.Unlock()

	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("routeACPUpdate deadlocked on closeACPUpdatesLocked")
	}
	close(release)
}

func TestACPCancelStallHelper(t *testing.T) {
	if os.Getenv("TANGBAO_CANCEL_STALL_HELPER") != "1" {
		return
	}
	// Never read stdin so oversized writes stall the OS pipe.
	time.Sleep(10 * time.Second)
	os.Exit(0)
}

func TestCancelTurnCancelsPromptImmediatelyWhenRemoteStalls(t *testing.T) {
	t.Setenv("TANGBAO_CANCEL_STALL_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := acp.New(exe, []string{"-test.run=^TestACPCancelStallHelper$"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// Stall client's writeGate with an oversized write to the unread stdin pipe.
	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWrite()
	go func() {
		_, _ = client.SetMode(writeCtx, "stalled-sess", strings.Repeat("x", 256*1024))
	}()
	time.Sleep(30 * time.Millisecond)

	s := newTestService(testDeps())
	defer s.Close()

	promptCtx, promptCancel := context.WithCancel(context.Background())
	session := &acpSession{
		client:       client,
		session:      "stalled-sess",
		promptCancel: promptCancel,
	}
	ready := make(chan struct{})
	close(ready)
	s.mu.Lock()
	s.sessions["tab-stall"] = session
	s.tabs["tab-stall"] = &acpTab{key: "tab-stall", id: "stalled-sess", ready: ready, stopped: make(chan struct{})}
	s.mu.Unlock()

	start := time.Now()
	if err := s.CancelTurn("tab-stall"); err != nil {
		t.Fatalf("CancelTurn: %v", err)
	}
	elapsed := time.Since(start)
	select {
	case <-promptCtx.Done():
	default:
		t.Fatal("CancelTurn did not cancel local prompt context immediately")
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("CancelTurn blocked for %v while remote Cancel stalled (want <250ms)", elapsed)
	}
}
