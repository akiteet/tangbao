package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"tangbao/internal/platform"
)

// A vault file without a recoverable master key must fail loud without
// overwriting master-key or silently quarantining secrets.bin.
func TestSecretsFailLoudWithLostMasterKey(t *testing.T) {
	dir := t.TempDir()
	store := newMemoryStore()
	original := []byte("not decryptable")
	vaultPath := filepath.Join(dir, "secrets.bin")
	if err := os.WriteFile(vaultPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &SecretsService{dir: dir, keys: store}
	if _, err := svc.lookup("apinebula"); !errors.Is(err, platform.ErrVaultMasterKeyMissing) {
		t.Fatalf("lookup err = %v, want ErrVaultMasterKeyMissing", err)
	}
	if err := svc.Set("apinebula", "sk-test"); !errors.Is(err, platform.ErrVaultMasterKeyMissing) {
		t.Fatalf("Set err = %v, want ErrVaultMasterKeyMissing", err)
	}
	if _, err := store.Get("master-key"); !errors.Is(err, mygo.ErrSecretNotFound) {
		t.Fatalf("master-key should not be overwritten, got err=%v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*")); len(matches) != 0 {
		t.Fatalf("vault unexpectedly quarantined: %v", matches)
	}
	if blob, err := os.ReadFile(vaultPath); err != nil || !bytes.Equal(blob, original) {
		t.Fatalf("vault changed = %q, %v", blob, err)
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
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	store := newMemoryStore()
	svc := &SecretsService{dir: dir, keys: store}
	status, err := svc.Status()
	if err != nil || !status.VaultExists || !status.NeedsRecovery || status.Recovered || status.BackupCount != 0 {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if blob, err := os.ReadFile(path); err != nil || !bytes.Equal(blob, original) {
		t.Fatalf("vault changed = %q, %v", blob, err)
	}
	if _, err := store.Get("master-key"); !errors.Is(err, mygo.ErrSecretNotFound) {
		t.Fatalf("status touched key store: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*")); len(matches) != 0 {
		t.Fatalf("status quarantined: %v", matches)
	}
	if err := svc.Set("provider", "key"); !errors.Is(err, platform.ErrVaultMasterKeyMissing) {
		t.Fatalf("expected fail-loud ErrVaultMasterKeyMissing, got %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*")); len(matches) != 0 {
		t.Fatalf("write unexpectedly quarantined: %v", matches)
	}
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

func TestTruncatedVaultWithKeyFailsLoudOnWrite(t *testing.T) {
	dir := t.TempDir()
	store := newMemoryStore()
	origKey := bytes.Repeat([]byte{1}, 32)
	if err := store.Set("master-key", origKey); err != nil {
		t.Fatal(err)
	}
	original := []byte("short")
	path := filepath.Join(dir, "secrets.bin")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &SecretsService{dir: dir, keys: store}
	if _, err := svc.lookup("provider"); !errors.Is(err, platform.ErrVaultCorrupt) {
		t.Fatalf("truncated vault lookup = %v, want ErrVaultCorrupt", err)
	}
	if err := svc.Set("provider", "key"); !errors.Is(err, platform.ErrVaultCorrupt) {
		t.Fatalf("truncated vault set = %v, want ErrVaultCorrupt", err)
	}
	if blob, err := os.ReadFile(path); err != nil || !bytes.Equal(blob, original) {
		t.Fatalf("vault changed: %q %v", blob, err)
	}
	if gotKey, err := store.Get("master-key"); err != nil || !bytes.Equal(gotKey, origKey) {
		t.Fatalf("master-key overwritten: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "secrets.bin.broken-*")); len(matches) != 0 {
		t.Fatalf("unexpected quarantine: %v", matches)
	}
}
