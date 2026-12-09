package codeipc_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/codeipc"
)

func testPipeName(t *testing.T) string {
	t.Helper()
	id := codedb.GenerateID()
	if runtime.GOOS == "windows" {
		return `\\.\pipe\tangbaod-test-` + id
	}
	return filepath.Join(t.TempDir(), "test-"+id[:8]+".sock")
}

func TestNamedPipeRoundtripIdempotencyWaitRunAndReconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir := t.TempDir()
	db, err := codedb.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	svc, err := codehost.NewService(codehost.Config{
		DB:        db,
		Approvals: &approval.Service{},
		DataDir:   dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	pipeName := testPipeName(t)
	ln, err := codeipc.Listen(pipeName)
	if err != nil {
		t.Fatalf("Listen(%q): %v", pipeName, err)
	}
	defer ln.Close()

	srv, err := codeipc.NewServer(codeipc.ServerConfig{
		Service:  svc,
		PipeName: pipeName,
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.ServeListener(ctx, ln) }()

	client := codeipc.NewClient(pipeName)
	defer client.Close()

	// 1. Health check over real Named Pipe.
	health, err := client.Health(ctx)
	if err != nil || !health.Ready || health.HostID != codehost.DefaultHostID {
		t.Fatalf("Health = %+v, %v", health, err)
	}

	// 2. OpenProject + CreateTask with IdempotencyKey -> duplicate submit returns same TaskID!
	projDir := t.TempDir()
	proj, err := client.OpenProject(ctx, projDir)
	if err != nil {
		t.Fatalf("OpenProject over pipe: %v", err)
	}

	t1, err := client.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:      proj.ID,
		Title:          "Pipe Task",
		IdempotencyKey: "idem-task-1",
	})
	if err != nil {
		t.Fatalf("CreateTask 1: %v", err)
	}
	t2, err := client.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:      proj.ID,
		Title:          "Pipe Task Duplicate",
		IdempotencyKey: "idem-task-1",
	})
	if err != nil {
		t.Fatalf("CreateTask 2: %v", err)
	}
	if t1.Task.ID != t2.Task.ID {
		t.Fatalf("idempotency failed: first=%s second=%s", t1.Task.ID, t2.Task.ID)
	}

	// 3. RunVerification + late WaitRun after completion.
	run, err := client.RunVerification(ctx, codehost.RunVerificationReq{
		TaskID:         t1.Task.ID,
		Command:        "echo pipe-verify-ok",
		IdempotencyKey: "idem-run-1",
	}, nil)
	if err != nil {
		t.Fatalf("RunVerification: %v", err)
	}
	if run.Status != codedb.VerificationPassed {
		t.Fatalf("expected passed, got %s", run.Status)
	}
	// Duplicate RunVerification with same idempotency key returns the exact same RunID!
	runDup, err := client.RunVerification(ctx, codehost.RunVerificationReq{
		TaskID:         t1.Task.ID,
		Command:        "echo should-not-run-twice",
		IdempotencyKey: "idem-run-1",
	}, nil)
	if err != nil || runDup.ID != run.ID {
		t.Fatalf("duplicate RunVerification idempotency failed: got %s, want %s (err=%v)", runDup.ID, run.ID, err)
	}

	// Late WaitRun after run already finished returns terminal state immediately!
	waitState, err := client.WaitRun(ctx, run.ID)
	if err != nil || waitState.Status != string(codedb.VerificationPassed) {
		t.Fatalf("late WaitRun = %+v, %v", waitState, err)
	}

	// 4. Explicit client disconnect & automatic reconnect!
	if err := client.Close(); err != nil {
		t.Fatalf("client.Close: %v", err)
	}
	gotTask, err := client.GetTask(ctx, t1.Task.ID)
	if err != nil || gotTask.Task.Title != "Pipe Task" {
		t.Fatalf("GetTask after reconnect = %+v, %v", gotTask, err)
	}
}

func TestEventHubCursorResubscribeAndSnapshotFallback(t *testing.T) {
	hub := codeipc.NewEventHub("local", 3, func(streamID string) (json.RawMessage, error) {
		return json.RawMessage(`{"state":"fresh-snapshot"}`), nil
	})

	// Publish 5 events into a ring buffer of size 3 (retains seq 3, 4, 5).
	for i := 1; i <= 5; i++ {
		hub.Publish("task:1", "delta", map[string]int{"n": i})
	}

	// Subscriber with lastSeq=3 is within retention window -> gets seq 4, 5 (no snapshot).
	chInWindow, cancelIn := hub.Subscribe("task:1", 3)
	defer cancelIn()
	f4 := <-chInWindow
	f5 := <-chInWindow
	if f4.IsSnapshot || f4.Seq != 4 || f5.Seq != 5 {
		t.Fatalf("in-window replay mismatch: f4=%+v f5=%+v", f4, f5)
	}

	// Subscriber with lastSeq=1 fell behind oldestSeq=3 -> MUST receive snapshot first!
	chLag, cancelLag := hub.Subscribe("task:1", 1)
	defer cancelLag()
	snap := <-chLag
	if !snap.IsSnapshot || snap.Seq != 5 || !strings.Contains(string(snap.Payload), "fresh-snapshot") {
		t.Fatalf("expected snapshot catch-up frame, got %+v", snap)
	}

	// Live delta after snapshot is delivered cleanly.
	hub.Publish("task:1", "delta", map[string]int{"n": 6})
	live := <-chLag
	if live.IsSnapshot || live.Seq != 6 {
		t.Fatalf("expected live delta seq 6, got %+v", live)
	}
}

type fakeMirror struct {
	mu      sync.Mutex
	started bool
	term    *fakeMirrorTerm
}

func (m *fakeMirror) Frame() ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.started {
		m.started = true
		return []byte(m.term.snapshot()), false
	}
	return nil, false
}
func (m *fakeMirror) Reset() { m.mu.Lock(); m.started = false; m.mu.Unlock() }
func (m *fakeMirror) Close() {}

type fakeMirrorTerm struct {
	mu     sync.Mutex
	buf    strings.Builder
	closed atomic.Bool
}

func (t *fakeMirrorTerm) NewMirror() (codeipc.Mirror, error) {
	return &fakeMirror{term: t}, nil
}
func (t *fakeMirrorTerm) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.Write(p)
}
func (t *fakeMirrorTerm) Resize(_, _ int) error { return nil }
func (t *fakeMirrorTerm) Close() error          { t.closed.Store(true); return nil }
func (t *fakeMirrorTerm) snapshot() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return "SCREEN:" + t.buf.String()
}

func TestMirrorHostDetachAndReconnectRestoresScreen(t *testing.T) {
	host := codeipc.NewMirrorHost(5 * time.Millisecond)
	term := &fakeMirrorTerm{}
	_, _ = term.Write([]byte("hello-vt"))

	if err := host.Start("sess-1", func() (codeipc.MirrorTerminal, error) {
		return term, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Client 1 attaches, receives initial screen, sends input, then disconnects.
	c1Server, c1Client := net.Pipe()
	ctx1, cancel1 := context.WithCancel(context.Background())
	attachDone1 := make(chan error, 1)
	go func() { attachDone1 <- host.Attach(ctx1, "sess-1", c1Server) }()

	buf := make([]byte, 128)
	n, err := c1Client.Read(buf)
	if err != nil || string(buf[:n]) != "SCREEN:hello-vt" {
		t.Fatalf("client 1 initial frame = %q, %v", string(buf[:n]), err)
	}
	_, _ = c1Client.Write([]byte("+more"))
	time.Sleep(15 * time.Millisecond)
	_ = c1Client.Close()
	cancel1()
	<-attachDone1

	// Underlying terminal MUST still be alive after client 1 disconnects!
	if term.closed.Load() || !host.HasSession("sess-1") {
		t.Fatal("terminal was killed when client 1 disconnected")
	}

	// Client 2 reconnects and immediately receives full restored screen including client 1's input!
	c2Server, c2Client := net.Pipe()
	ctx2, cancel2 := context.WithCancel(context.Background())
	attachDone2 := make(chan error, 1)
	go func() { attachDone2 <- host.Attach(ctx2, "sess-1", c2Server) }()

	n2, err := c2Client.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatalf("client 2 read: %v", err)
	}
	if string(buf[:n2]) != "SCREEN:hello-vt+more" {
		t.Fatalf("client 2 reconnected frame = %q, want SCREEN:hello-vt+more", string(buf[:n2]))
	}
	_ = c2Client.Close()
	cancel2()
	<-attachDone2

	_ = host.CloseAll()
	if !term.closed.Load() {
		t.Fatal("expected CloseAll to close terminal")
	}
}

func TestTryConnectProbeAndFallback(t *testing.T) {
	ctx := context.Background()

	// 1. Probing a non-existent pipe fails quickly so caller can fall back to in-process Service.
	missingPipe := testPipeName(t)
	start := time.Now()
	if c, err := codeipc.TryConnect(ctx, missingPipe); err == nil {
		_ = c.Close()
		t.Fatal("expected error probing non-existent pipe")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("TryConnect took too long to fail: %v", elapsed)
	}

	// 2. Probing a live server succeeds and returns a ready Client.
	dataDir := t.TempDir()
	db, err := codedb.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc, err := codehost.NewService(codehost.Config{DB: db, DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	livePipe := testPipeName(t)
	ln, err := codeipc.Listen(livePipe)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv, err := codeipc.NewServer(codeipc.ServerConfig{Service: svc, PipeName: livePipe})
	if err != nil {
		t.Fatal(err)
	}
	srvCtx, srvCancel := context.WithCancel(ctx)
	defer srvCancel()
	go func() { _ = srv.ServeListener(srvCtx, ln) }()

	client, err := codeipc.TryConnect(ctx, livePipe)
	if err != nil {
		t.Fatalf("TryConnect live pipe: %v", err)
	}
	defer client.Close()
	if h, err := client.Health(ctx); err != nil || !h.Ready {
		t.Fatalf("Health after TryConnect = %+v, %v", h, err)
	}
}
