package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)


func TestApprovalTransitions(t *testing.T) {
	var mu sync.Mutex
	var frames []ApprovalFrame
	svc := &ApprovalService{Send: func(raw string) error {
		var f ApprovalFrame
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
	waitFrame := func(index int) ApprovalFrame {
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
				return ApprovalFrame{}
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
	var frames []ApprovalFrame
	svc := &ApprovalService{Send: func(raw string) error {
		var f ApprovalFrame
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

	var pending ApprovalFrame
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

	if svc.PendingCount() != 0 {
		t.Fatal("pending entry leaked after cancellation")
	}
	if err := svc.Resolve(pending.ID, "approve"); err == nil {
		t.Fatal("cancelled approval still resolvable")
	}
}
