package approval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestApprovalJSONEscaping(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "empty"},
		{name: "quotes", text: `{"tool":"read"}`, want: `{"tool":"read"}`},
		{name: "backslashes", text: `one\two\\three`, want: `one\two\\three`},
		{name: "newlines", text: "line one\nline two\r\n", want: "line one\nline two\r\n"},
		{name: "controls", text: "\x00\x01\x07\x08\x0b\x0c\x1f\t", want: "\x00\x01\x07\x08\x0b\x0c\x1f\t"},
		{name: "windows path", text: `C:\Users\测试\AppData\Local\a "quoted" file.txt`, want: `C:\Users\测试\AppData\Local\a "quoted" file.txt`},
		{name: "invalid UTF-8", text: "before\xff\xfeafter", want: "before\ufffd\ufffdafter"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := []byte(marshalApproval(Frame{
				ID: tt.text, State: tt.text, Payload: tt.text, Error: tt.text,
			}))
			if !json.Valid(raw) {
				t.Fatalf("invalid approval JSON: %q", raw)
			}
			var fields map[string]string
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"id", "state", "payload", "error"} {
				if got, ok := fields[key]; !ok || got != tt.want {
					t.Errorf("field %q = %q (present %t), want %q", key, got, ok, tt.want)
				}
			}
		})
	}
}

func TestApprovalTransitions(t *testing.T) {
	var mu sync.Mutex
	var frames []Frame
	svc := &Service{Send: func(raw string) error {
		var f Frame
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			return err
		}
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
		return nil
	}}
	results := make(chan error, 1)
	go func() { _, err := svc.Request(`{"tool":"read"}`); results <- err }()
	waitFrame := func(index int) Frame {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			mu.Lock()
			if len(frames) > index {
				f := frames[index]
				mu.Unlock()
				return f
			}
			mu.Unlock()
			select {
			case <-deadline:
				t.Fatal("approval frame timeout")
				return Frame{}
			case <-time.After(time.Millisecond):
			}
		}
	}
	pending := waitFrame(0)
	if pending.State != "pending_approval" {
		t.Fatalf("state %q", pending.State)
	}
	if err := svc.Resolve("missing", "approve"); err == nil {
		t.Fatal("unknown approval accepted")
	}
	if err := svc.Resolve(pending.ID, "approve"); err != nil {
		t.Fatal(err)
	}
	if f := waitFrame(1); f.State != "running" {
		t.Fatalf("state %q", f.State)
	}
	if f := waitFrame(2); f.State != "success" {
		t.Fatalf("state %q", f.State)
	}
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	go func() { _, err := svc.Request("reject me"); results <- err }()
	rejected := waitFrame(3)
	if rejected.State != "pending_approval" {
		t.Fatalf("state %q", rejected.State)
	}
	if err := svc.Resolve(rejected.ID, "reject"); err != nil {
		t.Fatal(err)
	}
	if f := waitFrame(4); f.State != "error" {
		t.Fatalf("state %q", f.State)
	}
	if err := <-results; err == nil || err.Error() != "approval rejected" {
		t.Fatalf("unexpected rejection: %v", err)
	}
}

func TestApprovalCancellationCleansUp(t *testing.T) {
	var mu sync.Mutex
	var frames []Frame
	svc := &Service{Send: func(raw string) error {
		var f Frame
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			return err
		}
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
		return nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := svc.RequestContext(ctx, "cancel me"); done <- err }()

	var pending Frame
	deadline := time.After(2 * time.Second)
	for {
		mu.Lock()
		if len(frames) > 0 {
			pending = frames[0]
			mu.Unlock()
			break
		}
		mu.Unlock()
		select {
		case <-deadline:
			t.Fatal("approval frame timeout")
		case <-time.After(time.Millisecond):
		}
	}
	if pending.State != "pending_approval" {
		t.Fatalf("state %q", pending.State)
	}

	cancel()
	select {
	case err := <-done:
		if err == nil || err.Error() != "context canceled" {
			t.Fatalf("unexpected cancel error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RequestContext did not return after cancel")
	}

	svc.mu.Lock()
	_, leaked := svc.pending[pending.ID]
	svc.mu.Unlock()
	if leaked {
		t.Fatal("pending entry leaked after cancellation")
	}
	if err := svc.Resolve(pending.ID, "approve"); err == nil {
		t.Fatal("cancelled approval still resolvable")
	}
}

var uuidv4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestUUIDv4UniquenessAndFormat(t *testing.T) {
	seen := make(map[string]struct{}, 1000)
	for i := 0; i < 1000; i++ {
		id := NewUUID()
		if !uuidv4Pattern.MatchString(id) {
			t.Fatalf("invalid UUIDv4 format: %q", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate UUID generated: %q", id)
		}
		seen[id] = struct{}{}
	}

	// Verify Service.RequestPermission emits UUIDv4 IDs rather than sequential IDs.
	svc := &Service{}
	var emitted string
	_, err := svc.RequestPermission(context.Background(), map[string]string{"allow_once": "ok"}, func(id string) {
		emitted = id
		_ = svc.Resolve(id, "allow_once")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !uuidv4Pattern.MatchString(emitted) {
		t.Fatalf("RequestPermission emitted non-UUIDv4 ID: %q", emitted)
	}
}

func TestWaitWithTimeoutLongWaitAndCancellation(t *testing.T) {
	// Service.Timeout is tiny (5ms), but WaitWithTimeout(..., 0) must wait indefinitely
	// until user decides or ctx is canceled.
	svc := &Service{Timeout: 5 * time.Millisecond}

	// 1. Long-wait resolved after Service.Timeout has elapsed.
	idCh := make(chan string, 1)
	resCh := make(chan error, 1)
	var gotDec string
	go func() {
		_, dec, err := svc.WaitWithTimeout(context.Background(), RequestOptions{
			TaskID:   "t-long",
			ToolName: "bash",
			Options:  map[string]string{"allow_once": "allowed"},
			Emit:     func(id string) { idCh <- id },
		}, 0)
		gotDec = dec
		resCh <- err
	}()

	id := <-idCh
	time.Sleep(25 * time.Millisecond) // 5x longer than svc.Timeout
	if _, err := svc.ResolveWithActor(id, "allow_once", "user-returning-later"); err != nil {
		t.Fatalf("ResolveWithActor after long wait: %v", err)
	}
	if err := <-resCh; err != nil || gotDec != "allowed" {
		t.Fatalf("long wait got dec=%q err=%v", gotDec, err)
	}

	// 2. Long-wait cancelled via ctx.
	ctx, cancel := context.WithCancel(context.Background())
	idCh2 := make(chan string, 1)
	resCh2 := make(chan error, 1)
	go func() {
		_, _, err := svc.WaitWithTimeout(ctx, RequestOptions{
			TaskID:   "t-cancel",
			ToolName: "bash",
			Options:  map[string]string{"allow_once": "allowed"},
			Emit:     func(id string) { idCh2 <- id },
		}, 0)
		resCh2 <- err
	}()
	id2 := <-idCh2
	cancel()
	if err := <-resCh2; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if _, err := svc.ResolveWithActor(id2, "allow_once", "late"); !errors.Is(err, ErrApprovalCancelled) {
		t.Fatalf("expected ErrApprovalCancelled on late resolve, got %v", err)
	}
}

func TestWaitWithTimeoutExpiryNonReplay(t *testing.T) {
	svc := &Service{}
	var id string
	_, _, err := svc.WaitWithTimeout(context.Background(), RequestOptions{
		TaskID:   "t-exp",
		ToolName: "bash",
		Options:  map[string]string{"allow_once": "ok"},
		Emit:     func(v string) { id = v },
	}, 15*time.Millisecond)
	if !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("got err=%v, want ErrApprovalExpired", err)
	}
	if svc.PendingCount() != 0 {
		t.Fatalf("PendingCount = %d, want 0", svc.PendingCount())
	}
	rec, err := svc.ResolveWithActor(id, "allow_once", "late-client")
	if !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("replay on expired approval err=%v, want ErrApprovalExpired", err)
	}
	if rec.State != StateExpired {
		t.Fatalf("record state = %q, want expired", rec.State)
	}
}

func TestResolveWithActorSingleWinnerConcurrency(t *testing.T) {
	svc := &Service{}
	idCh := make(chan string, 1)
	doneCh := make(chan string, 1)
	go func() {
		_, dec, err := svc.WaitWithTimeout(context.Background(), RequestOptions{
			TaskID:   "t-race",
			ToolName: "write",
			Options:  map[string]string{"allow_once": "yes", "reject_once": "no"},
			Emit:     func(id string) { idCh <- id },
		}, 0)
		if err != nil {
			t.Errorf("WaitWithTimeout error: %v", err)
		}
		doneCh <- dec
	}()

	id := <-idCh
	const callers = 32
	var wins atomic.Int32
	var alreadyResolved atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			dec := "allow_once"
			if idx%2 == 1 {
				dec = "deny"
			}
			_, err := svc.ResolveWithActor(id, dec, fmt.Sprintf("actor-%d", idx))
			if err == nil {
				wins.Add(1)
			} else if errors.Is(err, ErrAlreadyResolved) {
				alreadyResolved.Add(1)
			} else {
				t.Errorf("unexpected error from caller %d: %v", idx, err)
			}
		}(i)
	}

	close(start)
	wg.Wait()
	<-doneCh

	if wins.Load() != 1 {
		t.Fatalf("expected exactly 1 winner, got %d", wins.Load())
	}
	if alreadyResolved.Load() != callers-1 {
		t.Fatalf("expected %d ErrAlreadyResolved, got %d", callers-1, alreadyResolved.Load())
	}
}

type memStore struct {
	mu      sync.Mutex
	records map[string]Record
}

func newMemStore() *memStore {
	return &memStore{records: make(map[string]Record)}
}

func (m *memStore) InsertApprovalRecord(_ context.Context, rec Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[rec.ID] = rec
	return nil
}

func (m *memStore) ResolveApprovalRecord(_ context.Context, id string, state State, decision, resolvedBy string, resolvedAt int64) (Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.records[id]
	if !ok {
		return Record{}, false, ErrNotPending
	}
	if rec.State != StatePending {
		return rec, false, nil
	}
	rec.State = state
	rec.Decision = decision
	rec.ResolvedBy = resolvedBy
	rec.ResolvedAt = resolvedAt
	m.records[id] = rec
	return rec, true, nil
}

func (m *memStore) GetApprovalRecord(_ context.Context, id string) (Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.records[id]
	return rec, ok, nil
}

func TestPersistenceStoreRoundtrip(t *testing.T) {
	store := newMemStore()
	svc := &Service{}
	svc.SetStore(store)

	idCh := make(chan string, 1)
	doneCh := make(chan error, 1)
	go func() {
		_, _, err := svc.WaitWithTimeout(context.Background(), RequestOptions{
			TaskID:     "task-p",
			SessionID:  "sess-p",
			RunID:      "run-p",
			ToolCallID: "call-p",
			ToolName:   "edit",
			Title:      "Edit main.go",
			Payload:    `{"path":"main.go"}`,
			Options:    map[string]string{"allow_once": "ok"},
			Emit:       func(id string) { idCh <- id },
		}, 0)
		doneCh <- err
	}()

	id := <-idCh
	rec, ok, err := store.GetApprovalRecord(context.Background(), id)
	if err != nil || !ok || rec.State != StatePending || rec.TaskID != "task-p" || rec.RunID != "run-p" {
		t.Fatalf("inserted record mismatch: %+v ok=%v err=%v", rec, ok, err)
	}

	resolved, err := svc.ResolveWithActor(id, "allow_once", "tester")
	if err != nil {
		t.Fatalf("ResolveWithActor: %v", err)
	}
	if resolved.State != StateApproved || resolved.ResolvedBy != "tester" || resolved.ResolvedAt == 0 {
		t.Fatalf("resolved record mismatch: %+v", resolved)
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("WaitWithTimeout err: %v", err)
	}

	// A brand-new Service sharing the same store must reject replay with ErrAlreadyResolved.
	svc2 := &Service{}
	svc2.SetStore(store)
	got, err := svc2.ResolveWithActor(id, "allow_once", "replay")
	if !errors.Is(err, ErrAlreadyResolved) {
		t.Fatalf("replay err = %v, want ErrAlreadyResolved", err)
	}
	if got.ResolvedBy != "tester" {
		t.Fatalf("replay returned wrong record: %+v", got)
	}
}

type failingResolveStore struct {
	*memStore
	resolveErr error
	forceLost  *Record
}

func (f *failingResolveStore) ResolveApprovalRecord(ctx context.Context, id string, state State, decision, resolvedBy string, resolvedAt int64) (Record, bool, error) {
	if f.resolveErr != nil {
		return Record{}, false, f.resolveErr
	}
	if f.forceLost != nil {
		return *f.forceLost, false, nil
	}
	return f.memStore.ResolveApprovalRecord(ctx, id, state, decision, resolvedBy, resolvedAt)
}

func TestResolveWithActorStoreErrorDoesNotDeadlock(t *testing.T) {
	boom := errors.New("db write failed")
	for _, tc := range []struct {
		name      string
		frameMode bool
	}{
		{"permission_mode", false},
		{"frame_mode", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &failingResolveStore{memStore: newMemStore(), resolveErr: boom}
			svc := &Service{}
			svc.SetStore(store)

			idCh := make(chan string, 1)
			errCh := make(chan error, 1)
			go func() {
				req := RequestOptions{
					ToolName: "bash",
					Emit:     func(id string) { idCh <- id },
				}
				if !tc.frameMode {
					req.Options = map[string]string{"allow_once": "ok"}
				}
				_, _, err := svc.WaitWithTimeout(context.Background(), req, 0)
				errCh <- err
			}()

			id := <-idCh
			decision := "allow_once"
			if tc.frameMode {
				decision = "approve"
			}
			if _, err := svc.ResolveWithActor(id, decision, "actor"); !errors.Is(err, boom) {
				t.Fatalf("ResolveWithActor err = %v, want %v", err, boom)
			}
			select {
			case err := <-errCh:
				if !errors.Is(err, boom) {
					t.Fatalf("waiter err = %v, want %v", err, boom)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("waiter deadlocked after store.ResolveApprovalRecord error")
			}
			if svc.PendingCount() != 0 {
				t.Fatalf("PendingCount = %d, want 0", svc.PendingCount())
			}
		})
	}
}

func TestResolveWithActorLostCASWakesWaiter(t *testing.T) {
	for _, tc := range []struct {
		name      string
		frameMode bool
		persisted Record
		wantDec   string
		wantErr   error
	}{
		{
			name:      "permission_expired_elsewhere",
			frameMode: false,
			persisted: Record{State: StateExpired, ResolvedBy: "peer"},
			wantErr:   ErrApprovalExpired,
		},
		{
			name:      "permission_approved_elsewhere",
			frameMode: false,
			persisted: Record{State: StateApproved, Decision: "allow_once", ResolvedBy: "peer"},
			wantDec:   "ok",
		},
		{
			name:      "frame_rejected_elsewhere",
			frameMode: true,
			persisted: Record{State: StateRejected, Decision: "reject", ResolvedBy: "peer"},
			wantErr:   ErrRejected,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			persisted := tc.persisted
			store := &failingResolveStore{memStore: newMemStore(), forceLost: &persisted}
			svc := &Service{}
			svc.SetStore(store)

			idCh := make(chan string, 1)
			type waitRes struct {
				dec string
				err error
			}
			resCh := make(chan waitRes, 1)
			go func() {
				req := RequestOptions{
					ToolName: "write",
					Emit:     func(id string) { idCh <- id },
				}
				if !tc.frameMode {
					req.Options = map[string]string{"allow_once": "ok", "reject_once": "no"}
				}
				_, dec, err := svc.WaitWithTimeout(context.Background(), req, 0)
				resCh <- waitRes{dec: dec, err: err}
			}()

			id := <-idCh
			decision := "allow_once"
			if tc.frameMode {
				decision = "approve"
			}
			gotRec, resolveErr := svc.ResolveWithActor(id, decision, "loser")
			if !errors.Is(resolveErr, errForTerminalState(persisted.State)) {
				t.Fatalf("ResolveWithActor err = %v, want %v", resolveErr, errForTerminalState(persisted.State))
			}
			if gotRec.ResolvedBy != "peer" {
				t.Fatalf("gotRec = %+v, want ResolvedBy=peer", gotRec)
			}
			select {
			case got := <-resCh:
				if !errors.Is(got.err, tc.wantErr) || got.dec != tc.wantDec {
					t.Fatalf("waiter got dec=%q err=%v, want dec=%q err=%v", got.dec, got.err, tc.wantDec, tc.wantErr)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("waiter deadlocked after !won CAS")
			}
		})
	}
}

func TestResolvedCacheBoundedFIFOEviction(t *testing.T) {
	svc := &Service{maxResolved: 4}
	var ids []string
	for i := 0; i < 10; i++ {
		var id string
		_, err := svc.RequestPermission(context.Background(), map[string]string{"allow_once": "ok"}, func(v string) {
			id = v
			_ = svc.Resolve(v, "allow_once")
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	svc.mu.Lock()
	resolvedLen := len(svc.resolved)
	orderLen := len(svc.resolvedOrder)
	_, hasOldest := svc.resolved[ids[0]]
	_, hasNewest := svc.resolved[ids[len(ids)-1]]
	svc.mu.Unlock()

	if resolvedLen != 4 || orderLen != 4 {
		t.Fatalf("resolved cache not bounded: resolved=%d order=%d want 4", resolvedLen, orderLen)
	}
	if hasOldest {
		t.Fatalf("expected oldest entry %s to be evicted", ids[0])
	}
	if !hasNewest {
		t.Fatalf("expected newest entry %s to remain cached", ids[len(ids)-1])
	}
}
