package platform

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/egoist/mygo"
)

type memKeyStore struct {
	mu       sync.Mutex
	entries  map[string][]byte
	getErr   error
	setErr   error
	setCalls int
}

func newMemKeyStore() *memKeyStore {
	return &memKeyStore{entries: make(map[string][]byte)}
}

func (m *memKeyStore) Get(key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return nil, m.getErr
	}
	v, ok := m.entries[key]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return append([]byte(nil), v...), nil
}

func (m *memKeyStore) Set(key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setCalls++
	if m.setErr != nil {
		return m.setErr
	}
	m.entries[key] = append([]byte(nil), value...)
	return nil
}

func (m *memKeyStore) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, key)
	return nil
}

func testWriteAtomic(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), data, 0o600)
}

func TestSecretsFirstRunBootstrapAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := newMemKeyStore()
	svc := NewSecretsService(dir, "tangbao-test", store, testWriteAtomic)

	// Read-only Lookup on fresh vault must NOT create master-key.
	if val, err := svc.Lookup("openai"); err != nil || val != "" {
		t.Fatalf("Lookup empty = %q, %v", val, err)
	}
	if store.setCalls != 0 {
		t.Fatalf("Lookup initialized master-key unexpectedly (%d calls)", store.setCalls)
	}

	// First Set initializes master-key and writes encrypted secrets.bin.
	if err := svc.Set("openai", "sk-first-run"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	if store.setCalls != 1 {
		t.Fatalf("expected 1 Set on master-key, got %d", store.setCalls)
	}
	if val, err := svc.Lookup("openai"); err != nil || val != "sk-first-run" {
		t.Fatalf("Lookup after Set = %q, %v", val, err)
	}
	all, err := svc.LookupAll()
	if err != nil || all["openai"] != "sk-first-run" {
		t.Fatalf("LookupAll = %+v, %v", all, err)
	}
}

func TestSecretsFailLoudMissingMasterKeyWithExistingVault(t *testing.T) {
	dir := t.TempDir()
	store := newMemKeyStore()
	vaultPath := filepath.Join(dir, "secrets.bin")
	original := []byte("encrypted-vault-bytes")
	if err := os.WriteFile(vaultPath, original, 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewSecretsService(dir, "tangbao-test", store, testWriteAtomic)

	for name, fn := range map[string]func() error{
		"Lookup":    func() error { _, err := svc.Lookup("openai"); return err },
		"LookupAll": func() error { _, err := svc.LookupAll(); return err },
		"Set":       func() error { return svc.Set("openai", "sk-new") },
		"Delete":    func() error { return svc.Delete("openai") },
	} {
		err := fn()
		if !errors.Is(err, ErrVaultMasterKeyMissing) {
			t.Fatalf("%s error = %v, want ErrVaultMasterKeyMissing", name, err)
		}
	}

	if store.setCalls != 0 {
		t.Fatalf("master-key was overwritten (%d Set calls)", store.setCalls)
	}
	if _, err := store.Get("master-key"); !errors.Is(err, mygo.ErrSecretNotFound) {
		t.Fatalf("master-key should remain absent, got err=%v", err)
	}
	if got, err := os.ReadFile(vaultPath); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("secrets.bin was modified or quarantined: %q, %v", got, err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*")); len(matches) != 0 {
		t.Fatalf("secrets.bin was silently quarantined: %v", matches)
	}
}

func TestSecretsFailLoudCorruptVaultDoesNotOverwriteMasterKey(t *testing.T) {
	dir := t.TempDir()
	store := newMemKeyStore()
	masterKey := bytes.Repeat([]byte{0x42}, 32)
	if err := store.Set("master-key", masterKey); err != nil {
		t.Fatal(err)
	}
	store.setCalls = 0

	vaultPath := filepath.Join(dir, "secrets.bin")
	corrupt := bytes.Repeat([]byte{0x99}, 64)
	if err := os.WriteFile(vaultPath, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewSecretsService(dir, "tangbao-test", store, testWriteAtomic)

	for name, fn := range map[string]func() error{
		"Lookup":    func() error { _, err := svc.Lookup("openai"); return err },
		"LookupAll": func() error { _, err := svc.LookupAll(); return err },
		"Set":       func() error { return svc.Set("openai", "sk-new") },
		"Delete":    func() error { return svc.Delete("openai") },
	} {
		err := fn()
		if !errors.Is(err, ErrVaultCorrupt) {
			t.Fatalf("%s error = %v, want ErrVaultCorrupt", name, err)
		}
	}

	if store.setCalls != 0 {
		t.Fatalf("master-key was overwritten on corrupt vault (%d calls)", store.setCalls)
	}
	gotKey, err := store.Get("master-key")
	if err != nil || !bytes.Equal(gotKey, masterKey) {
		t.Fatalf("master-key mutated: got=%x err=%v", gotKey, err)
	}
	if got, err := os.ReadFile(vaultPath); err != nil || !bytes.Equal(got, corrupt) {
		t.Fatalf("corrupt secrets.bin was modified or quarantined: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*")); len(matches) != 0 {
		t.Fatalf("corrupt secrets.bin was silently quarantined: %v", matches)
	}
}

func TestSecretsFailLoudLockedKeyStore(t *testing.T) {
	dir := t.TempDir()
	store := newMemKeyStore()
	store.getErr = errors.New("keychain locked")

	svc := NewSecretsService(dir, "tangbao-test", store, testWriteAtomic)
	for name, fn := range map[string]func() error{
		"Lookup": func() error { _, err := svc.Lookup("openai"); return err },
		"Set":    func() error { return svc.Set("openai", "sk-new") },
		"Delete": func() error { return svc.Delete("openai") },
	} {
		err := fn()
		if !errors.Is(err, ErrVaultKeyStoreUnavailable) {
			t.Fatalf("%s error = %v, want ErrVaultKeyStoreUnavailable", name, err)
		}
	}
	if store.setCalls != 0 {
		t.Fatalf("expected 0 master-key writes when keychain locked, got %d", store.setCalls)
	}
}

func TestSecretsFailLoudInvalidMasterKeyLength(t *testing.T) {
	dir := t.TempDir()
	store := newMemKeyStore()
	_ = store.Set("master-key", []byte("short"))
	store.setCalls = 0

	svc := NewSecretsService(dir, "tangbao-test", store, testWriteAtomic)
	if err := svc.Set("openai", "sk-new"); !errors.Is(err, ErrVaultInvalidMasterKey) {
		t.Fatalf("Set error = %v, want ErrVaultInvalidMasterKey", err)
	}
	if store.setCalls != 0 {
		t.Fatalf("invalid master-key was overwritten (%d calls)", store.setCalls)
	}
}
