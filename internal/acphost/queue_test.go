package acphost

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestEngineQueueFIFOAndNonBlocking(t *testing.T) {
	svc := NewService(Deps{DataDir: t.TempDir()})
	defer svc.Close()

	started := make(chan string, 4)
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var order []string

	svc.queueActionHook = func(engineID, action, plan string) (EngineInstallResult, error) {
		mu.Lock()
		order = append(order, engineID+":"+action)
		mu.Unlock()
		started <- engineID
		if engineID == "codex" {
			<-releaseFirst
		}
		if engineID == "qoder" {
			return EngineInstallResult{}, errors.New("network error")
		}
		return EngineInstallResult{Output: "ok-" + engineID}, nil
	}

	var snapsMu sync.Mutex
	var snapshots []EngineQueueSnapshot
	unsub := svc.OnEngineQueueChange(func(snap EngineQueueSnapshot) {
		snapsMu.Lock()
		snapshots = append(snapshots, snap)
		snapsMu.Unlock()
	})
	defer unsub()

	// Enqueue first engine; worker starts it and blocks on releaseFirst.
	if _, err := svc.EnqueueEngineAction("codex", "update"); err != nil {
		t.Fatalf("enqueue codex: %v", err)
	}
	select {
	case id := <-started:
		if id != "codex" {
			t.Fatalf("first started = %q, want codex", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for codex to start")
	}

	// Enqueue two more engines while codex is still running (must NOT block!).
	snap, err := svc.EnqueueEngineAction("kimi-cli", "install")
	if err != nil {
		t.Fatalf("enqueue kimi-cli: %v", err)
	}
	snap, err = svc.EnqueueEngineAction("qoder", "install")
	if err != nil {
		t.Fatalf("enqueue qoder: %v", err)
	}

	if snap.Running == nil || snap.Running.EngineID != "codex" {
		t.Fatalf("expected codex running, got %+v", snap.Running)
	}
	if len(snap.Queued) != 2 || snap.Queued[0].EngineID != "kimi-cli" || snap.Queued[1].EngineID != "qoder" {
		t.Fatalf("unexpected queued items: %+v", snap.Queued)
	}
	if status, pos, _ := snap.StatusFor("codex"); status != "running" || pos != 0 {
		t.Fatalf("StatusFor(codex) = %s, %d", status, pos)
	}
	if status, pos, _ := snap.StatusFor("kimi-cli"); status != "queued" || pos != 1 {
		t.Fatalf("StatusFor(kimi-cli) = %s, %d", status, pos)
	}
	if status, pos, _ := snap.StatusFor("qoder"); status != "queued" || pos != 2 {
		t.Fatalf("StatusFor(qoder) = %s, %d", status, pos)
	}

	// Duplicate enqueue for already-running or already-queued engine must be idempotent.
	dupSnap, err := svc.EnqueueEngineAction("codex", "update")
	if err != nil || len(dupSnap.Queued) != 2 {
		t.Fatalf("duplicate running enqueue = %+v, %v", dupSnap, err)
	}
	dupSnap, err = svc.EnqueueEngineAction("kimi-cli", "install")
	if err != nil || len(dupSnap.Queued) != 2 {
		t.Fatalf("duplicate queued enqueue = %+v, %v", dupSnap, err)
	}

	// Unblock codex and wait for queue to drain.
	close(releaseFirst)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !svc.EngineQueueStatus().HasPending() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	final := svc.EngineQueueStatus()
	if final.HasPending() {
		t.Fatalf("queue did not drain: %+v", final)
	}
	mu.Lock()
	gotOrder := append([]string(nil), order...)
	mu.Unlock()
	wantOrder := []string{"codex:update", "kimi-cli:install", "qoder:install"}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("execution order = %v, want %v", gotOrder, wantOrder)
	}

	if st, _, res := final.StatusFor("codex"); st != "done" || res.Output != "ok-codex" {
		t.Fatalf("codex final = %s %+v", st, res)
	}
	if st, _, res := final.StatusFor("kimi-cli"); st != "done" || res.Output != "ok-kimi-cli" {
		t.Fatalf("kimi-cli final = %s %+v", st, res)
	}
	if st, _, res := final.StatusFor("qoder"); st != "failed" || res.Message != "network error" {
		t.Fatalf("qoder final = %s %+v", st, res)
	}
	if st, _, _ := final.StatusFor("opencode"); st != "idle" {
		t.Fatalf("opencode final = %s, want idle", st)
	}

	snapsMu.Lock()
	snapCount := len(snapshots)
	snapsMu.Unlock()
	if snapCount < 6 {
		t.Fatalf("expected live queue change notifications, got only %d", snapCount)
	}
}

func TestEngineQueueValidationAndJSONPayload(t *testing.T) {
	svc := NewService(Deps{DataDir: t.TempDir()})
	defer svc.Close()

	if _, err := svc.EnqueueEngineAction("", "install"); err == nil {
		t.Fatal("expected error for empty engineID")
	}
	if _, err := svc.EnqueueEngineAction("unknown-engine", "install"); err == nil {
		t.Fatal("expected error for unlisted install engine")
	}
	if _, err := svc.EnqueueEngineAction("antigravity", "install"); err == nil {
		t.Fatal("expected error for non-npm engine install")
	}
	if _, err := svc.EnqueueEngineAction("codex", "invalid"); err == nil {
		t.Fatal("expected error for invalid action")
	}
	if _, err := svc.EnqueueEngineAction("codex", "uninstall"); err == nil {
		t.Fatal("expected error for uninstall without plan")
	}

	done := make(chan string, 1)
	svc.queueActionHook = func(engineID, action, plan string) (EngineInstallResult, error) {
		done <- engineID + "|" + action + "|" + plan
		return EngineInstallResult{}, nil
	}
	if _, err := svc.EnqueueEngineAction(`{"id":"codex","plan":"my-plan"}`, "uninstall"); err != nil {
		t.Fatalf("JSON uninstall enqueue failed: %v", err)
	}
	select {
	case got := <-done:
		if got != "codex|uninstall|my-plan" {
			t.Fatalf("got %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for uninstall")
	}
}
