package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
)

// A vault file without a recoverable master key must not block provider
// editing: the host quarantines the blob and starts a fresh empty vault.
func TestSecretsRecoversFromLostMasterKey(t *testing.T) {
	dir := t.TempDir()
	store := newMemoryStore()
	if err := os.WriteFile(filepath.Join(dir, "secrets.bin"), []byte("not decryptable"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &SecretsService{dir: dir, keys: store}
	if _, err := svc.lookup("apinebula"); err == nil { t.Fatal("lookup should report a missing master key") }
	if err := svc.Set("apinebula", "sk-test"); err != nil { t.Fatalf("set after lost key: %v", err) }
	if _, err := store.Get("master-key"); err != nil {
		t.Fatalf("new master key not stored: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*"))
	if len(matches) != 1 {
		t.Fatalf("expected one quarantined vault, got %v", matches)
	}
	if err := svc.Set("apinebula", "sk-test"); err != nil {
		t.Fatalf("set after recovery: %v", err)
	}
	if key, err := svc.lookup("apinebula"); err != nil || key != "sk-test" {
		t.Fatalf("lookup after set = %v, %v", key, err)
	}
}

func TestSecretsStatusNoBackupsIsReadOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-created")
	store := newMemoryStore()
	status, err := (&SecretsService{dir: dir, keys: store}).Status()
	if err != nil || status.Recovered || status.BackupPath != "" || !status.BackupAt.IsZero() {
		t.Fatalf("status without backups = %+v, %v", status, err)
	}
	if _, err := store.Get("master-key"); !errors.Is(err, mygo.ErrSecretNotFound) {
		t.Fatalf("status touched the credential store: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status created the vault directory: %v", err)
	}
}

func TestSecretsStatusTruncatedVaultIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.bin")
	original := []byte("truncated")
	if err := os.WriteFile(path, original, 0o600); err != nil { t.Fatal(err) }
	store := newMemoryStore()
	svc := &SecretsService{dir: dir, keys: store}
	status, err := svc.Status()
	if err != nil || !status.VaultExists || !status.NeedsRecovery || status.Recovered || status.BackupCount != 0 { t.Fatalf("status = %+v, %v", status, err) }
	if blob, err := os.ReadFile(path); err != nil || !bytes.Equal(blob, original) { t.Fatalf("vault changed = %q, %v", blob, err) }
	if _, err := store.Get("master-key"); !errors.Is(err, mygo.ErrSecretNotFound) { t.Fatalf("status touched key store: %v", err) }
	if matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*")); len(matches) != 0 { t.Fatalf("status quarantined: %v", matches) }
	if err := svc.Set("provider", "key"); err != nil { t.Fatal(err) }
	if matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*")); len(matches) != 1 { t.Fatalf("write did not quarantine: %v", matches) }
}

func TestSecretsStatusLatestBackup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backups []string
		want    string
	}{
		{"single", []string{"secrets.bin.broken-1700000000"}, "secrets.bin.broken-1700000000"},
		{"multiple", []string{"secrets.bin.broken-900000000", "secrets.bin.broken-1700000000", "secrets.bin.broken-1600000000"}, "secrets.bin.broken-1700000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for i, name := range tc.backups {
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
					t.Fatal(err)
				}
				// Copied backups can have mtimes that disagree with recovery order.
				mtime := time.Unix(1800000000+int64(i), 0)
				if err := os.Chtimes(path, mtime, mtime); err != nil {
					t.Fatal(err)
				}
			}
			status, err := (&SecretsService{dir: dir, keys: newMemoryStore()}).Status()
			if err != nil || !status.Recovered || status.BackupPath != filepath.Join(dir, tc.want) || !status.BackupAt.Equal(time.Unix(1700000000, 0)) {
				t.Fatalf("latest backup = %+v, %v", status, err)
			}
			if info, err := os.Stat(status.BackupPath); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("reported backup does not exist: %v", err)
			}
			for _, name := range tc.backups {
				if blob, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(blob) != name {
					t.Fatalf("backup changed or removed: %s, %v", name, err)
				}
			}
		})
	}
}

func TestTruncatedVaultWithKeyIsQuarantinedOnWrite(t *testing.T) {
    dir := t.TempDir()
    store := newMemoryStore()
    if err := store.Set("master-key", bytes.Repeat([]byte{1}, 32)); err != nil { t.Fatal(err) }
    original := []byte("short")
    path := filepath.Join(dir, "secrets.bin")
    if err := os.WriteFile(path, original, 0o600); err != nil { t.Fatal(err) }
    svc := &SecretsService{dir: dir, keys: store}
    if _, err := svc.lookup("provider"); err == nil { t.Fatal("truncated vault lookup succeeded") }
    if blob, err := os.ReadFile(path); err != nil || !bytes.Equal(blob, original) { t.Fatalf("lookup changed vault: %q %v", blob, err) }
    if err := svc.Set("provider", "key"); err != nil { t.Fatal(err) }
    matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*"))
    if len(matches) != 1 { t.Fatalf("quarantine = %v", matches) }
    if blob, err := os.ReadFile(matches[0]); err != nil || !bytes.Equal(blob, original) { t.Fatalf("quarantined bytes = %q %v", blob, err) }
}
