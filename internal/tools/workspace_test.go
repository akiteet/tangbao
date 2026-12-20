package tools

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestWorkspaceWritesGatesCleanupOnRelease(t *testing.T) {
	writes := &WorkspaceWrites{}
	base := t.TempDir()

	for i := range 25 {
		root := filepath.Join(base, "wt", string(rune('a'+i)))
		rel, err := writes.Acquire(context.Background(), root)
		if err != nil {
			t.Fatalf("Acquire %d: %v", i, err)
		}
		writes.mu.Lock()
		n := len(writes.gates)
		writes.mu.Unlock()
		if n != 1 {
			t.Fatalf("expected 1 active gate while held, got %d", n)
		}
		rel()
		// Double release must be safe and not panic or corrupt refcount.
		rel()
		writes.mu.Lock()
		nAfter := len(writes.gates)
		writes.mu.Unlock()
		if nAfter != 0 {
			t.Fatalf("expected gates map to be empty after release, got %d entries", nAfter)
		}
	}

	// Contended acquire + cancelled waiter must still clean up gates to 0 when all finish.
	root := filepath.Join(base, "contended")
	rel1, err := writes.Acquire(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := writes.Acquire(cancelCtx, root); err == nil {
		t.Fatal("expected contended Acquire with short deadline to fail")
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rel2, err := writes.Acquire(context.Background(), root)
		if err != nil {
			t.Errorf("second Acquire failed: %v", err)
			return
		}
		rel2()
	}()
	time.Sleep(20 * time.Millisecond)
	rel1()
	wg.Wait()

	writes.mu.Lock()
	remaining := len(writes.gates)
	writes.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 gate entries after all releases, got %d", remaining)
	}
}
