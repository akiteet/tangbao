package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSmokeHostServices(t *testing.T) {
	dir := t.TempDir()

	// --- StateService: round trip + revision guard ---
	s := &StateService{dir: dir}
	st, err := s.Load()
	if err != nil {
		t.Fatalf("load empty: %v", err)
	}
	if st.Revision != 0 {
		t.Fatalf("fresh revision = %d, want 0", st.Revision)
	}
	st.Settings = map[string]any{"theme": "dark"}
	st.PinnedOrder = []string{"a", "b"}
	saved, err := s.Save(st)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if saved.Revision != 1 {
		t.Fatalf("revision after save = %d, want 1", saved.Revision)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		t.Fatalf("state.json missing: %v", err)
	}
	again, err := s.Load()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if again.Settings["theme"] != "dark" || len(again.PinnedOrder) != 2 {
		t.Fatalf("round trip mismatch: %+v", again)
	}
	// Independent stale keys merge; changing a key written since the baseline conflicts.
	if _, err := s.Save(State{Revision: 0, Layout: map[string]any{"sidebar": true}}); err != nil {
		t.Fatalf("independent stale write: %v", err)
	}
	stale := State{Revision: 0, Settings: map[string]any{"theme": "light"}}
	if _, err := s.Save(stale); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("conflicting stale write = %v, want revision conflict", err)
	}
	// no temp files left behind
	if matches, _ := filepath.Glob(filepath.Join(dir, ".tangbao-*")); len(matches) != 0 {
		t.Fatalf("temp files left behind: %v", matches)
	}

	// --- SecretsService: AES-GCM vault with an injected credential store ---
	// A fake store keeps the test from touching (or deleting) the real OS
	// credential entry that the packaged app uses for its vault master key.
	store := newMemoryStore()
	sec := &SecretsService{dir: dir, keys: store}
	if key, err := sec.lookup("openai"); err != nil || key != "" {
		t.Fatalf("key before set = %v, %v", key, err)
	}
	if err := sec.Set("openai", "sk-smoke-123"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if key, err := sec.lookup("openai"); err != nil || key != "sk-smoke-123" {
		t.Fatalf("key after set = %v, %v", key, err)
	}
	blob, err := os.ReadFile(filepath.Join(dir, "secrets.bin"))
	if err != nil {
		t.Fatalf("secrets.bin missing: %v", err)
	}
	if len(blob) == 0 || contains(blob, []byte("sk-smoke-123")) {
		t.Fatal("secrets.bin must be encrypted, found plaintext")
	}
	if err := sec.Delete("openai"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if key, err := sec.lookup("openai"); err != nil || key != "" {
		t.Fatalf("key after delete = %v, %v", key, err)
	}
	// master key must live in the OS credential store, not on disk
	if _, err := os.Stat(filepath.Join(dir, "master.key")); !os.IsNotExist(err) {
		t.Fatal("master key leaked to disk")
	}
	if _, err := store.Get("master-key"); err != nil {
		t.Fatalf("master key not in credential store: %v", err)
	}
}

func contains(hay, needle []byte) bool {
	for i := 0; i+len(needle) <= len(hay); i++ {
		match := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
