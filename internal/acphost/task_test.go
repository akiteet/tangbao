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
	"sync/atomic"
	"tangbao/acp"
	"tangbao/agent"
	"testing"
	"time"
)

type testPermissionRequester struct {
	entered   chan struct{}
	cancelled chan struct{}
	onceEnter sync.Once
	onceDone  sync.Once
}

func (r *testPermissionRequester) PermissionTimeout() time.Duration { return 30 * time.Second }

func (r *testPermissionRequester) RequestPermission(ctx context.Context, _ map[string]string, emit func(string)) (string, error) {
	if emit != nil {
		emit("approval-1")
	}
	r.onceEnter.Do(func() { close(r.entered) })
	<-ctx.Done()
	r.onceDone.Do(func() { close(r.cancelled) })
	return "", ctx.Err()
}

func TestACPQueueIsolatesSlowSessionAndCloses(t *testing.T) {
	s := newTestService(testDeps())
	defer s.Close()
	slow, fast := &acpSession{session: "slow"}, &acpSession{session: "fast"}
	pool := &acpPool{sessions: map[string]*acpSession{"slow": slow, "fast": fast}}
	slow.pool, fast.pool = pool, pool
	entered, release := make(chan struct{}), make(chan struct{})
	delivered := make(chan string, 2)
	slow.emitter.SetSink(wire.Sink(func(AgentUpdateFrame) error { close(entered); <-release; return nil }))
	fast.emitter.SetSink(wire.Sink(func(f AgentUpdateFrame) error { delivered <- f.Text; return nil }))
	makeUpdate := func(id, value string) acp.Notification {
		return acp.Notification{Method: "session/update", Params: json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":{"sessionUpdate":"agent_message_chunk","text":%q}}`, id, value))}
	}
	s.routeACPUpdate(pool, makeUpdate("slow", "blocked"))
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("slow sink not entered")
	}
	s.routeACPUpdate(pool, makeUpdate("slow", "queued"))
	s.routeACPUpdate(pool, makeUpdate("fast", "one"))
	s.routeACPUpdate(pool, makeUpdate("fast", "two"))
	for _, want := range []string{"one", "two"} {
		select {
		case got := <-delivered:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("fast session blocked")
		}
	}
	pool.mu.Lock()
	q := pool.updates[slow]
	closeACPUpdatesLocked(pool, slow)
	closeACPUpdatesLocked(pool, fast)
	if !q.closed || len(q.items) != 0 {
		t.Fatal("queue was not closed")
	}
	pool.mu.Unlock()
	close(release)
}

func TestWatcherStateSaturationRetainsTerminal(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	entered, release := make(chan struct{}), make(chan struct{})
	received := make(chan AgentUpdateFrame, events.QueueLimit+1)
	var once sync.Once
	detach, err := s.AttachWatcher("tab", wire.Sink(func(f AgentUpdateFrame) error { once.Do(func() { close(entered); <-release }); received <- f; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	defer detach()
	s.EmitTaskEvent("tab", events.Runtime(events.RunStarted{EngineID: "acp"}), nil)
	<-entered
	s.EmitTaskEvent("tab", events.Runtime(events.RunFinished{Status: events.RunStatusCompleted}), nil)
	for i := 0; i < events.QueueLimit+10; i++ {
		s.EmitTaskEvent("tab", events.Runtime(events.PlanUpdated{Entries: json.RawMessage("[]")}), nil)
	}
	close(release)
	for i := 0; i < events.QueueLimit+1; i++ {
		frame := watcherFrame(t, received)
		if frame.Type == "done" || (frame.Snapshot != nil && frame.Snapshot.Status == "completed") {
			return
		}
	}
	t.Fatal("terminal state was not retained in the resynchronization snapshot")
}

func TestFailedTabStartLeavesNoSnapshot(t *testing.T) {
	t.Setenv("TANGBAO_EARLY_FAIL", "1")
	s, entry, cwd := newEarlyVersionTestService(t)
	if _, err := s.StartSession("failed-tab", cwd, entry.ID, ""); err == nil {
		t.Fatal("expected startup failure")
	}
	if _, err := s.TaskSnapshot("failed-tab"); err == nil {
		t.Fatal("failed start left a snapshot")
	}
}

func TestTaskWatcherVersionAndDetach(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(snapshot *events.TaskSnapshot) { snapshot.Status = "running" })
	received := make(chan AgentUpdateFrame, 4)
	detach, err := s.AttachWatcher("tab", wire.Sink(func(frame AgentUpdateFrame) error { received <- frame; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	s.EmitTaskEvent("tab", events.Runtime(events.RunFinished{Status: events.RunStatusCompleted}), nil)
	frame := watcherFrame(t, received)
	snapshot, err := s.TaskSnapshot("tab")
	if err != nil || frame.Version == 0 || snapshot.Version < frame.Version {
		t.Fatalf("frame=%+v snapshot=%+v err=%v", frame, snapshot, err)
	}
	detach()
	s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: "update"}), nil)
	select {
	case frame := <-received:
		t.Fatalf("received after detach: %+v", frame)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestTaskWatcherFailureDetaches(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	called := make(chan struct{}, 2)
	closed := make(chan struct{})
	_, err := s.AttachWatcherWithClose("tab", wire.Sink(func(AgentUpdateFrame) error { called <- struct{}{}; return errors.New("closed") }), func() { close(closed) })
	if err != nil {
		t.Fatal(err)
	}
	s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: "update"}), nil)
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("watcher timed out")
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("watcher not detached")
	}
	s.EmitTaskEvent("tab", events.Runtime(events.RunFinished{Status: events.RunStatusCompleted}), nil)
	select {
	case <-called:
		t.Fatal("failed watcher called again")
	case <-time.After(20 * time.Millisecond):
	}
}

func TestTaskWatcherSlowConsumerAndTerminal(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	entered, release := make(chan struct{}), make(chan struct{})
	received := make(chan AgentUpdateFrame, events.QueueLimit+2)
	var once sync.Once
	detach, err := s.AttachWatcher("tab", wire.Sink(func(frame AgentUpdateFrame) error { once.Do(func() { close(entered); <-release }); received <- frame; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	defer detach()
	s.EmitTaskEvent("tab", events.Runtime(events.RunStarted{EngineID: "acp"}), nil)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("watcher did not start")
	}
	produced := make(chan struct{})
	go func() {
		for i := 0; i < events.QueueLimit+10; i++ {
			s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: "update"}), nil)
		}
		s.EmitTaskEvent("tab", events.Runtime(events.RunFinished{Status: events.RunStatusCompleted}), nil)
		close(produced)
	}()
	select {
	case <-produced:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("producer blocked")
	}
	close(release)
	var last uint64
	count := 0
	for {
		frame := watcherFrame(t, received)
		count++
		if frame.Version <= last {
			t.Fatalf("out of order: %d then %d", last, frame.Version)
		}
		last = frame.Version
		if frame.Type == "done" {
			break
		}
	}
	if count > events.QueueLimit+1 {
		t.Fatalf("queue did not drop deltas: %d", count)
	}
	snapshot, err := s.TaskSnapshot("tab")
	if err != nil || snapshot.Version < last {
		t.Fatalf("snapshot=%+v last=%d err=%v", snapshot, last, err)
	}
}

func TestTaskWatcherSessionOutputAndReplay(t *testing.T) {
	session := &acpSession{replayActive: true}
	s := &Service{sessions: map[string]*acpSession{"key": session}, tabs: map[string]*acpTab{"tab": {key: "key"}}}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	received := make(chan AgentUpdateFrame, 4)
	detach, err := s.AttachWatcher("tab", wire.Sink(func(frame AgentUpdateFrame) error { received <- frame; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	defer detach()
	s.emitSessionFrame(session, events.Runtime(events.EngineOutput{Text: "replay"}))
	first := watcherFrame(t, received)
	if first.Version == 0 {
		t.Fatal("unversioned replay")
	}
	var replay []AgentUpdateFrame
	session.emitter.SetSink(wire.Sink(func(frame AgentUpdateFrame) error { replay = append(replay, frame); return nil }))
	s.emitSessionFrame(session, events.Runtime(events.EngineOutput{Text: "interactive"}))
	second := watcherFrame(t, received)
	if second.Version <= first.Version || len(replay) != 2 || replay[0].Version != first.Version || replay[1].Version != second.Version {
		t.Fatalf("first=%+v second=%+v replay=%+v", first, second, replay)
	}
}

func TestConcurrentTaskFramesPreserveSinkOrder(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	var versions []uint64
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: "update"}), wire.Sink(func(frame AgentUpdateFrame) error { versions = append(versions, frame.Version); return nil }))
		}()
	}
	wg.Wait()
	if len(versions) != 100 {
		t.Fatalf("received %d frames", len(versions))
	}
	for i := 1; i < len(versions); i++ {
		if versions[i] <= versions[i-1] {
			t.Fatalf("out of order: %v", versions)
		}
	}
}

func TestCloseDoesNotWaitForDetachedWatcher(t *testing.T) {
	s := newTestService(testDeps())
	s.closeTimeout = time.Second
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	entered, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	detach, err := s.AttachWatcher("tab", wire.Sink(func(AgentUpdateFrame) error { close(entered); <-release; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: "update"}), nil)
	<-entered
	detach()
	go func() { _ = s.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("close waited for detached callback")
	}
	close(release)
}

func TestACPEarlyVersionHelper(t *testing.T) {
	if os.Getenv("TANGBAO_EARLY_VERSION_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(2)
		}
		switch request.Method {
		case "initialize":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}`+"\n", request.ID)
		case "session/close", "session/cancel":
		case "session/prompt":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", request.ID)
		case "session/new":
			if os.Getenv("TANGBAO_EARLY_FAIL") == "1" {
				for i := 1; i <= 3; i++ {
					fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-early","update":{"sessionUpdate":"agent_message_chunk","text":"early-%d"}}}`+"\n", i)
				}
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32000,"message":"startup rejected"}}`+"\n", request.ID)
				continue
			}
			if os.Getenv("TANGBAO_EARLY_OVERFLOW") == "1" {
				for i := 0; i < startupFrameLimit+20; i++ {
					fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-early","update":{"sessionUpdate":"agent_message_chunk","text":"overflow-%d"}}}`+"\n", i)
				}
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"s-early"}}`+"\n", request.ID)
				continue
			}
			fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-early","update":{"sessionUpdate":"agent_message_chunk","text":"early-1"}}}`)
			fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-early","update":{"sessionUpdate":"agent_message_chunk","text":"early-2"}}}`)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"s-early","models":{"currentModelId":"m1","availableModels":[{"modelId":"m1","name":"M1"}]},"modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default"}]}}}`+"\n", request.ID)
		default:
			os.Exit(2)
		}
	}
	os.Exit(0)
}

func newEarlyVersionTestService(t *testing.T) (*Service, EngineInfo, string) {
	t.Helper()
	t.Setenv("TANGBAO_EARLY_VERSION_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entry := EngineInfo{
		ID:        "early-acp",
		Command:   exe,
		Args:      []string{"-test.run=^TestACPEarlyVersionHelper$"},
		Kind:      "acp",
		Available: true,
	}
	cwd := t.TempDir()
	service := newTestService(testDeps())
	service.registry = []EngineInfo{entry}
	service.detectedAt = time.Now()
	t.Cleanup(func() { _ = service.Close() })
	return service, entry, cwd
}

func assertMonotonicVersions(t *testing.T, frames []AgentUpdateFrame) uint64 {
	t.Helper()
	var last uint64
	for i, frame := range frames {
		if frame.Version == 0 {
			t.Fatalf("frame %d (%+v) has version 0", i, frame)
		}
		if frame.Version <= last {
			t.Fatalf("frame %d version %d did not advance past %d: %+v", i, frame.Version, last, frames)
		}
		last = frame.Version
	}
	return last
}

func TestStartFirstFrameVersionedAfterRegistration(t *testing.T) {
	t.Run("acp start and first send start frame", func(t *testing.T) {
		service, entry, cwd := newEarlyVersionTestService(t)
		var mu sync.Mutex
		var received []AgentUpdateFrame
		sink := wire.Sink(func(frame AgentUpdateFrame) error {
			mu.Lock()
			received = append(received, frame)
			mu.Unlock()
			return nil
		})

		id, err := service.Start(cwd, entry.ID, "", "", sink)
		if err != nil || id != "s-early" {
			t.Fatalf("Start = %q, %v", id, err)
		}

		mu.Lock()
		startupFrames := append([]AgentUpdateFrame(nil), received...)
		mu.Unlock()
		if len(startupFrames) < 4 || startupFrames[0].Text != "early-1" || startupFrames[1].Text != "early-2" {
			t.Fatalf("unexpected startup frames: %+v", startupFrames)
		}
		lastStartupVersion := assertMonotonicVersions(t, startupFrames)
		snapAfterStart, err := service.TaskSnapshot(id)
		if err != nil || snapAfterStart.Version != lastStartupVersion {
			t.Fatalf("snapshot after Start = %+v (err=%v), want version %d", snapAfterStart, err, lastStartupVersion)
		}

		watched := make(chan AgentUpdateFrame, 8)
		detach, err := service.AttachWatcher(id, wire.Sink(func(frame AgentUpdateFrame) error {
			watched <- frame
			return nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		defer detach()

		if err := service.Send(id, "hello", sink); err != nil {
			t.Fatalf("Send: %v", err)
		}

		mu.Lock()
		allFrames := append([]AgentUpdateFrame(nil), received...)
		mu.Unlock()
		lastVersion := assertMonotonicVersions(t, allFrames)
		sendFrames := allFrames[len(startupFrames):]
		if len(sendFrames) == 0 || sendFrames[0].Type != agent.FrameStart {
			t.Fatalf("first Send frame was not start: %+v", sendFrames)
		}
		if sendFrames[0].Version <= lastStartupVersion {
			t.Fatalf("first start frame version %d did not advance past %d", sendFrames[0].Version, lastStartupVersion)
		}
		firstWatched := watcherFrame(t, watched)
		if firstWatched.Type != agent.FrameStart || firstWatched.Version != sendFrames[0].Version {
			t.Fatalf("watcher first frame = %+v, want start version %d", firstWatched, sendFrames[0].Version)
		}
		snapAfterSend, err := service.TaskSnapshot(id)
		if err != nil || snapAfterSend.Version != lastVersion {
			t.Fatalf("snapshot after Send = %+v (err=%v), want version %d", snapAfterSend, err, lastVersion)
		}
	})

	t.Run("early start frame staged before registration", func(t *testing.T) {
		s := &Service{sessions: make(map[string]*acpSession), tabs: make(map[string]*acpTab)}
		var delivered []AgentUpdateFrame
		stage := s.newStartupStage(wire.Sink(func(frame AgentUpdateFrame) error {
			delivered = append(delivered, frame)
			return nil
		}))
		defer s.cleanupStartupStage(stage)

		session := &acpSession{}
		session.emitter.SetSink(stage.sink)

		s.emitSessionFrame(session, events.Runtime(events.RunStarted{EngineID: "acp"}))
		if len(delivered) != 0 {
			t.Fatalf("early start frame delivered before registration: %+v", delivered)
		}

		s.mu.Lock()
		s.sessionRegistry().registerSession("tab-early", session)
		s.mu.Unlock()
		s.emitSessionFrame(session, events.Runtime(events.TextDelta{Text: "after"}))

		if len(delivered) != 2 || delivered[0].Type != agent.FrameStart || delivered[1].Type != agent.FrameDelta {
			t.Fatalf("unexpected delivered order: %+v", delivered)
		}
		last := assertMonotonicVersions(t, delivered)
		snap, err := s.TaskSnapshot("tab-early")
		if err != nil || snap.Version != last {
			t.Fatalf("snapshot = %+v (err=%v), want version %d", snap, err, last)
		}
	})
}

func TestResumeEarlyFramesOrderedAndVersioned(t *testing.T) {
	service, entry, cwd := newEarlyVersionTestService(t)
	var mu sync.Mutex
	var received []AgentUpdateFrame
	sink := wire.Sink(func(frame AgentUpdateFrame) error {
		mu.Lock()
		received = append(received, frame)
		mu.Unlock()
		return nil
	})

	id, err := service.Resume(cwd, entry.ID, "", "", "prev-session", sink)
	if err != nil || id != "s-early" {
		t.Fatalf("Resume = %q, %v", id, err)
	}

	mu.Lock()
	frames := append([]AgentUpdateFrame(nil), received...)
	mu.Unlock()
	if len(frames) < 4 || frames[0].Text != "early-1" || frames[1].Text != "early-2" {
		t.Fatalf("unexpected resume early frames: %+v", frames)
	}
	last := assertMonotonicVersions(t, frames)
	snap, err := service.TaskSnapshot(id)
	if err != nil || snap.Version != last {
		t.Fatalf("snapshot after Resume = %+v (err=%v), want version %d", snap, err, last)
	}
}

func TestStartupFailureClearsStagingWithoutBlocking(t *testing.T) {
	t.Run("acp startup failure drops staged early frames and delivers error", func(t *testing.T) {
		t.Setenv("TANGBAO_EARLY_FAIL", "1")
		for _, resume := range []bool{false, true} {
			service, entry, cwd := newEarlyVersionTestService(t)
			var mu sync.Mutex
			var received []AgentUpdateFrame
			sink := wire.Sink(func(frame AgentUpdateFrame) error {
				mu.Lock()
				received = append(received, frame)
				mu.Unlock()
				return nil
			})
			var err error
			if resume {
				_, err = service.Resume(cwd, entry.ID, "", "", "prev-session", sink)
			} else {
				_, err = service.Start(cwd, entry.ID, "", "", sink)
			}
			if err == nil {
				t.Fatalf("expected startup error (resume=%v)", resume)
			}
			mu.Lock()
			frames := append([]AgentUpdateFrame(nil), received...)
			mu.Unlock()
			if len(frames) != 1 || frames[0].Type != agent.FrameError || frames[0].Error == "" {
				t.Fatalf("expected single error frame on failure (resume=%v), got: %+v", resume, frames)
			}
			if _, snapErr := service.TaskSnapshot("s-early"); snapErr == nil {
				t.Fatalf("unexpected snapshot created for failed startup (resume=%v)", resume)
			}
			service.mu.Lock()
			leaked := len(service.startupStages)
			service.mu.Unlock()
			if leaked != 0 {
				t.Fatalf("leaked %d startup stage entries (resume=%v)", leaked, resume)
			}
		}
	})

	t.Run("bounded stage overflow then failure never blocks or leaks", func(t *testing.T) {
		s := &Service{}
		var received []AgentUpdateFrame
		stage := s.newStartupStage(wire.Sink(func(frame AgentUpdateFrame) error {
			received = append(received, frame)
			return nil
		}))
		defer s.cleanupStartupStage(stage)

		for i := 0; i < startupFrameLimit+25; i++ {
			_ = stage.sink(events.Runtime(events.TextDelta{Text: fmt.Sprintf("d-%d", i)}))
		}
		_ = stage.sink(events.Runtime(events.Failure("aborted", events.ErrorCodeInternal)))
		stage.mu.Lock()
		stagedLen := len(stage.staged)
		stage.mu.Unlock()
		if stagedLen != startupFrameLimit {
			t.Fatalf("stagedLen = %d, want %d", stagedLen, startupFrameLimit)
		}
		stage.fail()
		if len(received) != 1 || received[0].Type != agent.FrameError || received[0].Error != "aborted" {
			t.Fatalf("unexpected frames after failure: %+v", received)
		}
		stage.mu.Lock()
		remaining := len(stage.staged)
		closed := stage.closed
		stage.mu.Unlock()
		if remaining != 0 || !closed {
			t.Fatalf("stage not cleared after fail: remaining=%d closed=%v", remaining, closed)
		}
	})
}

func TestStartupEarlyFramesBoundedAndMonotonic(t *testing.T) {
	t.Setenv("TANGBAO_EARLY_OVERFLOW", "1")
	service, entry, cwd := newEarlyVersionTestService(t)
	var mu sync.Mutex
	var received []AgentUpdateFrame
	sink := wire.Sink(func(frame AgentUpdateFrame) error {
		mu.Lock()
		received = append(received, frame)
		mu.Unlock()
		return nil
	})

	id, err := service.Start(cwd, entry.ID, "", "", sink)
	if err != nil || id != "s-early" {
		t.Fatalf("Start = %q, %v", id, err)
	}
	mu.Lock()
	frames := append([]AgentUpdateFrame(nil), received...)
	mu.Unlock()
	if len(frames) == 0 || len(frames) > startupFrameLimit+2 {
		t.Fatalf("unexpected bounded frame count: %d", len(frames))
	}
	last := assertMonotonicVersions(t, frames)
	snap, err := service.TaskSnapshot(id)
	if err != nil || snap.Version != last {
		t.Fatalf("snapshot = %+v (err=%v), want version %d", snap, err, last)
	}
}

func TestWatchTaskCancellationDetaches(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	attached := make(chan struct{})
	go func() {
		result <- s.WatchTask(ctx, "tab", func(events.Event) error { close(attached); return nil })
	}()
	select {
	case <-attached:
	case <-time.After(time.Second):
		t.Fatal("watcher was not registered")
	}
	select {
	case err := <-result:
		t.Fatalf("watch returned early: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("watch did not stop")
	}
	snapshot, _ := s.TaskSnapshot("tab")
	if len(s.dispatcher.Close(snapshot.StreamID)) != 0 {
		t.Fatal("watcher remains registered")
	}
}

func TestWatchTaskSendFailureDetaches(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	want := errors.New("send failed")
	result := make(chan error, 1)
	go func() { result <- s.WatchTask(context.Background(), "tab", wire.Sink(func(AgentUpdateFrame) error { return want })) }()
	select {
	case err := <-result:
		if !errors.Is(err, want) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("watch did not stop")
	}
	snapshot, _ := s.TaskSnapshot("tab")
	if len(s.dispatcher.Close(snapshot.StreamID)) != 0 {
		t.Fatal("watcher remains registered")
	}
}

func TestWatchCancellationReleasesBlockedSink(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	ctx, cancel := context.WithCancel(context.Background())
	entered, release := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- s.WatchTask(ctx, "tab", wire.Sink(func(AgentUpdateFrame) error { close(entered); <-release; return nil }))
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("sink not entered")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("blocked sink held cancellation")
	}
	snapshot, _ := s.TaskSnapshot("tab")
	if len(s.dispatcher.Close(snapshot.StreamID)) != 0 {
		close(release)
		t.Fatal("watcher remains registered")
	}
	close(release)
}

func TestWatchInitialSnapshotThenOrderedFrames(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(v *events.TaskSnapshot) { v.Status = "running" })
	s.EmitTaskEvent("tab", events.Runtime(events.UserSubmitted{Text: "question"}), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.ReasoningDelta{Text: "thinking"}), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: "answer"}), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.ToolUpdate("t", "read", events.ToolStatusSuccess, "result", events.ToolDetails{Title: "read"})), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.ApprovalRequested{ApprovalID: "a", ToolName: "read", Arguments: json.RawMessage(`{"title":"read","rawInput":{"path":"/a"}}`), Options: []events.ApprovalOption{{Kind: events.ApprovalAllowOnce, ID: "yes", Label: "Allow"}}}), nil)
	received := make(chan AgentUpdateFrame, 4)
	detach, err := s.attachWatcher("tab", wire.Sink(func(f AgentUpdateFrame) error { received <- f; return nil }), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	defer detach()
	s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: " later"}), nil)
	first, next := watcherFrame(t, received), watcherFrame(t, received)
	if first.Type != "snapshot" || first.Snapshot == nil || len(first.Snapshot.Items) != 4 {
		t.Fatalf("initial: %+v", first)
	}
	if first.Snapshot.Items[1].Text != "thinking" || first.Snapshot.Items[2].Text != "answer" || first.Snapshot.Items[3].Frame.Text != "result" {
		t.Fatalf("projection: %+v", first.Snapshot.Items)
	}
	if first.Snapshot.PendingApproval == nil || first.Snapshot.PendingApproval.Frame == nil || first.Snapshot.PendingApproval.Frame.Options == nil {
		t.Fatal("approval details missing")
	}
	if next.Text != " later" || next.Version <= first.Version {
		t.Fatalf("next: %+v", next)
	}
}

func TestProjectionFailureStillDeliversApprovalAndTerminal(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	received := make(chan AgentUpdateFrame, 8)
	detach, err := s.attachWatcher("tab", wire.Sink(func(f AgentUpdateFrame) error { received <- f; return nil }), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	defer detach()
	_ = watcherFrame(t, received)
	s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: strings.Repeat("x", events.RetainedBytes+1)}), nil)
	if frame := watcherFrame(t, received); frame.Snapshot == nil || frame.Snapshot.ProjectionError == "" {
		t.Fatalf("no limit error: %+v", frame)
	}
	s.EmitTaskEvent("tab", events.Runtime(events.ApprovalRequested{ApprovalID: "a", ToolName: "read", Options: []events.ApprovalOption{{Kind: events.ApprovalAllowOnce, ID: "yes", Label: "Allow"}}}), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop}), nil)
	if frame := watcherFrame(t, received); frame.ApprovalID != "a" {
		t.Fatalf("approval hidden: %+v", frame)
	}
	if frame := watcherFrame(t, received); frame.Type != "done" {
		t.Fatalf("terminal hidden: %+v", frame)
	}
}

func TestTaskStreamIdentityChangesOnReplacement(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "old", func(*events.TaskSnapshot) {})
	old, _ := s.TaskSnapshot("tab")
	s.mu.Lock()
	delete(s.snapshots, "tab")
	s.mu.Unlock()
	s.CommitSnapshot("tab", "new", func(*events.TaskSnapshot) {})
	next, _ := s.TaskSnapshot("tab")
	if old.StreamID == 0 || old.StreamID == next.StreamID {
		t.Fatalf("stream IDs: %d %d", old.StreamID, next.StreamID)
	}
}

func TestRejectedSubmissionIsMarkedFailed(t *testing.T) {
	session := &acpSession{client: &acp.Client{}}
	s := &Service{sessions: map[string]*acpSession{"tab": session}}
	s.CommitSnapshot("tab", "tab", func(*events.TaskSnapshot) {})
	var frames []AgentUpdateFrame
	err := s.SendWithImagesIdentified("tab", "hello", []string{"image"}, "request-1", wire.Sink(func(frame AgentUpdateFrame) error { frames = append(frames, frame); return nil }))
	if err == nil {
		t.Fatal("expected rejection")
	}
	if len(frames) != 0 {
		t.Fatalf("rejected request emitted a start or user frame: %+v", frames)
	}
	snapshot, _ := s.TaskSnapshot("tab")
	if len(snapshot.Items) != 1 || snapshot.Items[0].MessageID != "request-1" || snapshot.Items[0].Status != "failed" {
		data, _ := json.Marshal(snapshot)
		t.Fatalf("submission: %s", data)
	}
}

func TestEmptyFinalToolRetainsStream(t *testing.T) {
	var snapshot events.TaskSnapshot
	snapshot.Apply(events.Runtime(events.ToolUpdate("t", "", events.ToolStatusRunning, "streamed", events.ToolDetails{Title: ""})))
	snapshot.Apply(events.Runtime(events.ToolUpdate("t", "", events.ToolStatusSuccess, "", events.ToolDetails{Title: ""})))
	if wire.Frame(*snapshot.Items[0].Event).Text != "streamed" {
		t.Fatal("streamed output lost")
	}
}

func TestTaskProjectionDistinguishesCancellationFromFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		frame     events.Event
		status    string
		wantError bool
	}{
		{"cancelled", events.Runtime(events.RunFinished{Status: events.RunStatusCancelled, StopReason: events.StopReasonAborted, Error: "context canceled", ErrorCode: events.ErrorCodeCancelled, Termination: "cancelled"}), "cancelled", false},
		{"provider failure", events.Runtime(events.RunFinished{Status: events.RunStatusFailed, StopReason: events.StopReasonError, Error: "provider failed", ErrorCode: events.ErrorCodeInternal, Termination: "provider_rejected"}), "error", true},
		{"persistence failure after cancel", events.Runtime(events.RunFinished{Status: events.RunStatusFailed, StopReason: events.StopReasonAborted, Error: "journal failed", ErrorCode: events.ErrorCodeInternal, Termination: "persistence_error"}), "error", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := events.TaskSnapshot{Status: "running"}
			snapshot.Apply(tc.frame)
			if snapshot.Status != tc.status {
				t.Fatalf("status = %q, want %q", snapshot.Status, tc.status)
			}
			hasError := false
			for _, item := range snapshot.Items {
				if item.Kind == "error" {
					hasError = true
				}
			}
			if hasError != tc.wantError {
				t.Fatalf("error item = %v, want %v", hasError, tc.wantError)
			}
			if tc.status == "cancelled" && (snapshot.StopReason != "aborted" || snapshot.Termination != "cancelled") {
				t.Fatalf("cancellation: %+v", snapshot)
			}
		})
	}
}

func TestApprovalPreparationIsVisibleBeforeRegistration(t *testing.T) {
	var snapshot events.TaskSnapshot
	snapshot.Apply(events.Runtime(events.ApprovalPreparing{}))
	if snapshot.PendingApproval == nil || snapshot.PendingApproval.ID != "" {
		t.Fatal("missing preparation marker")
	}
	snapshot.Apply(events.Runtime(events.ApprovalRequested{ApprovalID: "id", ToolName: "read", Options: []events.ApprovalOption{{Kind: events.ApprovalAllowOnce, ID: "yes", Label: "Allow"}}}))
	if snapshot.PendingApproval == nil || snapshot.PendingApproval.Event == nil || snapshot.PendingApproval.ID != "id" {
		t.Fatal("missing actionable approval")
	}
}

func TestReplacingMetadataDoesNotExhaustProjection(t *testing.T) {
	var snapshot events.TaskSnapshot
	for i := 0; i < 10000; i++ {
		snapshot.Apply(events.Runtime(events.ContextEstimated{Tokens: i}))
	}
	if snapshot.ProjectionError != "" {
		t.Fatalf("replaced metadata exhausted snapshot: %s", snapshot.ProjectionError)
	}
}

func TestInvalidACPApprovalIsCancelledWithoutRegistration(t *testing.T) {
	requester := &testPermissionRequester{entered: make(chan struct{}), cancelled: make(chan struct{})}
	deps := testDeps()
	deps.Permission = func() PermissionRequester { return requester }
	session := &acpSession{session: "acp-id"}
	s := newTestService(deps)
	s.tabs = map[string]*acpTab{"tab": {key: "key"}}
	s.sessions = map[string]*acpSession{"key": session}
	pool := &acpPool{sessions: map[string]*acpSession{"acp-id": session}}
	_, err := s.handleACPRequest(pool, context.Background(), "session/request_permission", json.RawMessage(`{"sessionId":"acp-id","toolCall":{"title":"shell"},"options":[{"optionId":"x","kind":"unknown"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-requester.entered:
		t.Fatal("invalid approval was registered")
	default:
	}
	snapshot, err := s.TaskSnapshot("tab")
	if err != nil || snapshot.PendingApproval != nil || snapshot.Status != "error" {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
}

func TestWatcherOverflowResynchronizesFullProjection(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	entered, release := make(chan struct{}), make(chan struct{})
	received := make(chan AgentUpdateFrame, events.QueueLimit+4)
	var once sync.Once
	detach, err := s.attachWatcher("tab", wire.Sink(func(f AgentUpdateFrame) error { once.Do(func() { close(entered); <-release }); received <- f; return nil }), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	defer detach()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("initial snapshot not delivered")
	}
	for i := 0; i < events.QueueLimit+20; i++ {
		s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: "x"}), nil)
	}
	close(release)
	initial := watcherFrame(t, received)
	if initial.Type != "snapshot" {
		t.Fatalf("first frame: %+v", initial)
	}
	resync := watcherFrame(t, received)
	if resync.Type != "snapshot" || resync.Snapshot == nil {
		t.Fatalf("overflow did not resync: %+v", resync)
	}
	content := resync.Snapshot.Items[0].Text
	version := resync.Version
	for len(content) < events.QueueLimit+20 {
		frame := watcherFrame(t, received)
		if frame.Version <= version {
			t.Fatalf("out-of-order %d after %d", frame.Version, version)
		}
		version = frame.Version
		if frame.Type == "delta" {
			content += frame.Text
		}
	}
	if content != strings.Repeat("x", events.QueueLimit+20) {
		t.Fatalf("incorrect restored content length %d", len(content))
	}
}

func TestProjectionLimitIsExplicit(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	s.EmitTaskEvent("tab", events.Runtime(events.TextDelta{Text: strings.Repeat("x", events.RetainedBytes+1)}), nil)
	snapshot, err := s.TaskSnapshot("tab")
	if err != nil || snapshot.ProjectionError == "" {
		t.Fatalf("missing limit error: %+v %v", snapshot, err)
	}
}

func TestProjectionPreservesToolOutputAndACPEcho(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	s.EmitTaskEvent("tab", events.Runtime(events.UserSubmitted{Text: "hello"}), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.UserMessageChunk{Text: "he"}), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.ToolUpdate("t", "bash", events.ToolStatusPending, "", events.ToolDetails{Title: "bash", Arguments: json.RawMessage(`{"command":"echo"}`)})), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.UserMessageChunk{Text: "llo"}), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.ToolUpdate("t", "", events.ToolStatusRunning, "one", events.ToolDetails{Title: ""})), nil)
	s.EmitTaskEvent("tab", events.Runtime(events.ToolUpdate("t", "", events.ToolStatusRunning, "two", events.ToolDetails{Title: ""})), nil)
	snapshot, err := s.TaskSnapshot("tab")
	if err != nil || len(snapshot.Items) != 2 || snapshot.Items[0].Text != "hello" || wire.Frame(*snapshot.Items[1].Event).Text != "onetwo" || wire.Frame(*snapshot.Items[1].Event).ToolCall == nil {
		t.Fatalf("projection: %+v %v", snapshot, err)
	}
}

func TestTaskSnapshotCommits(t *testing.T) {
	s := &Service{}
	s.CommitSnapshot("tab", "key", func(v *events.TaskSnapshot) { v.Status = "idle" })
	idle, err := s.TaskSnapshot("tab")
	if err != nil {
		t.Fatal(err)
	}
	s.CommitSnapshot("tab", "", func(v *events.TaskSnapshot) { v.Status = "running" })
	running, err := s.TaskSnapshot("tab")
	if err != nil || running.Status != "running" || running.Version <= idle.Version {
		t.Fatalf("running: %+v, %v", running, err)
	}
	s.CommitSnapshot("tab", "", func(v *events.TaskSnapshot) { v.Status = "completed"; v.StopReason = "stop" })
	completed, err := s.TaskSnapshot("tab")
	if err != nil || completed.Status != "completed" || completed.Version <= running.Version {
		t.Fatalf("completed: %+v, %v", completed, err)
	}
	s.CommitSnapshot("tab", "", func(v *events.TaskSnapshot) { v.Status = "cancelled" })
	cancelled, err := s.TaskSnapshot("tab")
	if err != nil || cancelled.Status != "cancelled" || cancelled.Version <= completed.Version {
		t.Fatalf("cancelled: %+v, %v", cancelled, err)
	}
}

func TestTaskSnapshotACPApprovalLifecycle(t *testing.T) {
	r := &testPermissionRequester{entered: make(chan struct{}), cancelled: make(chan struct{})}
	deps := testDeps()
	deps.Permission = func() PermissionRequester { return r }
	session := &acpSession{session: "acp-id"}
	s := newTestService(deps)
	s.tabs = map[string]*acpTab{"tab": {key: "key"}}
	s.sessions = map[string]*acpSession{"key": session}
	pool := &acpPool{sessions: map[string]*acpSession{"acp-id": session}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.handleACPRequest(pool, ctx, "session/request_permission", json.RawMessage(`{"sessionId":"acp-id","toolCall":{"title":"shell"},"options":[{"optionId":"yes","kind":"allow_once","name":"Allow"}]}`))
	}()
	select {
	case <-r.entered:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("approval not entered")
	}
	pending, err := s.TaskSnapshot("tab")
	if err != nil || pending.PendingApproval == nil || pending.PendingApproval.ID != "approval-1" || pending.PendingApproval.Tool != "shell" {
		cancel()
		t.Fatalf("pending: %+v %v", pending, err)
	}
	cancel()
	<-done
	cleared, err := s.TaskSnapshot("tab")
	if err != nil || cleared.PendingApproval != nil || cleared.Version <= pending.Version {
		t.Fatalf("cleared: %+v %v", cleared, err)
	}
}

func TestTaskSnapshotApprovalAndRestore(t *testing.T) {
	session := &acpSession{}
	s := &Service{tabs: map[string]*acpTab{"tab": {key: "key"}}, sessions: map[string]*acpSession{"key": session}}
	s.CommitSnapshot("tab", "key", func(v *events.TaskSnapshot) { v.Status = "running" })
	s.EmitTaskEvent("tab", events.Runtime(events.ApprovalRequested{ApprovalID: "approval", ToolName: "bash", Options: []events.ApprovalOption{{Kind: events.ApprovalAllowOnce, ID: "allow", Label: "Allow"}}}), nil)
	pending, err := s.TaskSnapshot("tab")
	if err != nil || pending.PendingApproval == nil || pending.PendingApproval.ID != "approval" {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	s.emitSessionFrame(session, events.Runtime(events.ApprovalResolved{ApprovalID: "approval", Status: events.ApprovalCancelled}))
	cleared, err := s.TaskSnapshot("tab")
	if err != nil || cleared.PendingApproval != nil || cleared.Version <= pending.Version {
		t.Fatalf("cleared: %+v, %v", cleared, err)
	}
	s.RecordRestore("tab", events.RestoredTask{
		Interrupted: true,
		Termination: "interrupted",
		UnknownTools: []events.UnknownTool{{CallID: "call", Name: "bash", Reason: "interrupted"}},
	})
	restored, err := s.TaskSnapshot("tab")
	if err != nil || restored.Status != "interrupted" || !restored.Interrupted || len(restored.UnknownTools) != 1 || restored.Version <= cleared.Version {
		t.Fatalf("restored: %+v, %v", restored, err)
	}
}

func TestTaskSnapshotVersionCommitMonotonicity(t *testing.T) {
	s := &Service{}
	tabID := "tab-commit-monotonic"

	s.CommitSnapshot(tabID, "key-commit", func(v *events.TaskSnapshot) { v.Status = "idle" })
	idle, err := s.TaskSnapshot(tabID)
	if err != nil || idle.Version == 0 {
		t.Fatalf("idle: %+v %v", idle, err)
	}

	s.CommitSnapshot(tabID, "", func(v *events.TaskSnapshot) { v.Status = "running" })
	running, err := s.TaskSnapshot(tabID)
	if err != nil || running.Version <= idle.Version {
		t.Fatalf("running: %+v %v", running, err)
	}

	s.CommitSnapshot(tabID, "", func(v *events.TaskSnapshot) { v.Status = "completed"; v.StopReason = "stop" })
	completed, err := s.TaskSnapshot(tabID)
	if err != nil || completed.Version <= running.Version {
		t.Fatalf("completed: %+v %v", completed, err)
	}

	s.CommitSnapshot(tabID, "", func(v *events.TaskSnapshot) { v.Status = "completed"; v.StopReason = "stop" })
	repeat, err := s.TaskSnapshot(tabID)
	if err != nil || repeat.Version < completed.Version {
		t.Fatalf("repeat: %+v %v", repeat, err)
	}
}

func TestTaskSnapshotVersionWithoutWatcherOrSink(t *testing.T) {
	tabID := "tab-no-watcher-no-sink"
	s := &Service{}
	s.CommitSnapshot(tabID, "key-nowatcher", func(v *events.TaskSnapshot) {
		v.Status = "idle"
	})

	snap1, err := s.TaskSnapshot(tabID)
	if err != nil || snap1.Version != 1 || snap1.Status != "idle" {
		t.Fatalf("snap1 = %+v, err=%v", snap1, err)
	}

	s.EmitTaskEvent(tabID, events.Runtime(events.TextDelta{Text: "sample text"}), nil)
	snap2, err := s.TaskSnapshot(tabID)
	if err != nil || snap2.Version != 2 {
		t.Fatalf("snap2 = %+v, err=%v", snap2, err)
	}

	s.CommitSnapshot(tabID, "", func(v *events.TaskSnapshot) {
		v.Status = "running"
	})
	snap3, err := s.TaskSnapshot(tabID)
	if err != nil || snap3.Version != 3 {
		t.Fatalf("snap3 = %+v, err=%v", snap3, err)
	}

	detach, err := s.AttachWatcher(tabID, wire.Sink(func(AgentUpdateFrame) error { return nil }))
	if err != nil {
		t.Fatalf("AttachWatcher: %v", err)
	}
	detach()

	s.EmitTaskEvent(tabID, events.Runtime(events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop}), nil)
	snap4, err := s.TaskSnapshot(tabID)
	if err != nil || snap4.Version != 4 {
		t.Fatalf("snap4 = %+v, err=%v", snap4, err)
	}
}

func TestTaskSnapshotVersionConcurrentReadAndCommit(t *testing.T) {
	s := &Service{}
	tabID := "tab-concurrent-monotonic"
	s.CommitSnapshot(tabID, "key-concurrent", func(v *events.TaskSnapshot) {
		v.Status = "idle"
	})

	const (
		numWriters  = 2
		numReaders  = 4
		writesPerGo = 50
		readsPerGo  = 100
	)

	var wg sync.WaitGroup
	var stopReaders atomic.Bool
	readerErrors := make(chan error, numReaders*readsPerGo)
	for r := 0; r < numReaders; r++ {
		wg.Add(1)
		go func(readerID int) {
			defer wg.Done()
			var lastVersion uint64
			count := 0
			for !stopReaders.Load() || count < readsPerGo {
				count++
				snap, err := s.TaskSnapshot(tabID)
				if err != nil {
					readerErrors <- fmt.Errorf("reader %d error: %w", readerID, err)
					return
				}
				if snap.Version < lastVersion {
					readerErrors <- fmt.Errorf("reader %d observed version regression: %d < %d", readerID, snap.Version, lastVersion)
					return
				}
				if snap.TabID != tabID {
					readerErrors <- fmt.Errorf("reader %d observed wrong TabID %q", readerID, snap.TabID)
					return
				}
				lastVersion = snap.Version
				time.Sleep(100 * time.Microsecond)
			}
		}(r)
	}

	var writerWg sync.WaitGroup
	for w := 0; w < numWriters; w++ {
		writerWg.Add(1)
		go func(writerID int) {
			defer writerWg.Done()
			statuses := []string{"running", "waiting", "idle", "running", "completed"}
			for i := 0; i < writesPerGo; i++ {
				status := statuses[i%len(statuses)]
				approvalID := ""
				if i%5 == 0 {
					approvalID = fmt.Sprintf("appr-%d-%d", writerID, i)
				}
				s.CommitSnapshot(tabID, "", func(v *events.TaskSnapshot) {
					v.Status = status
					if approvalID != "" {
						v.PendingApproval = &events.PendingApproval{ID: approvalID, Tool: "bash", RequestedAt: time.Now().UTC()}
					} else {
						v.PendingApproval = nil
					}
					if i%3 == 0 {
						v.UnknownTools = []events.UnknownTool{{CallID: fmt.Sprintf("call-%d", i), Name: "tool", Reason: "test"}}
					} else {
						v.UnknownTools = nil
					}
				})
				time.Sleep(200 * time.Microsecond)
			}
		}(w)
	}

	writerWg.Wait()
	stopReaders.Store(true)
	wg.Wait()
	close(readerErrors)
	for err := range readerErrors {
		t.Errorf("concurrency violation: %v", err)
	}

	finalSnap, err := s.TaskSnapshot(tabID)
	if err != nil {
		t.Fatalf("final snapshot failed: %v", err)
	}
	expectedFinalVersion := uint64(1 + numWriters*writesPerGo)
	if finalSnap.Version != expectedFinalVersion {
		t.Fatalf("expected final version %d, got %d", expectedFinalVersion, finalSnap.Version)
	}
}

func TestACPTaskStreamCarriesTypedRunEvents(t *testing.T) {
	service := &Service{}
	service.CommitSnapshot("tab", "key", func(*events.TaskSnapshot) {})
	received := make(chan events.Event, 3)
	detach, err := service.AttachWatcher("tab", func(event events.Event) error {
		received <- event
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer detach()

	service.EmitTaskEvent("tab", events.Runtime(events.RunStarted{EngineID: "test-acp"}), nil)
	update, ok := NormalizeACPUpdate("protocol-session", json.RawMessage(`{"sessionId":"protocol-session","update":{"sessionUpdate":"tool_call_update","toolCallId":"tool","title":"shell","status":"cancelled"}}`))
	if !ok {
		t.Fatal("missing protocol tool update")
	}
	service.EmitTaskEvent("tab", update, nil)
	service.EmitTaskEvent("tab", events.Runtime(events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop}), nil)

	var start events.Event
	var previous uint64
	for _, want := range []events.EventType{events.EventRunStarted, events.EventToolFinished, events.EventRunFinished} {
		select {
		case event := <-received:
			if start.RunID == "" {
				start = event
			}
			if err := event.Validate(); err != nil {
				t.Fatalf("%s: %v", event.Type, err)
			}
			if event.Type != want || event.RunID != start.RunID || event.SessionID != "tab" || event.Seq <= previous {
				t.Fatalf("want %s with run %q after sequence %d, got %+v", want, start.RunID, previous, event)
			}
			previous = event.Seq
			if tool, ok := event.Payload.(events.ToolFinished); ok && (tool.Status != events.ToolStatusCancelled || tool.ErrorCode != events.ErrorCodeCancelled) {
				t.Fatalf("unexpected tool outcome: %+v", tool)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing %s", want)
		}
	}
}
