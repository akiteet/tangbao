package platform

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/egoist/mygo"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SecretStore is the OS credential store holding the vault's master key.
// mygo's SecretsModule satisfies it; tests inject an in-memory store so a
// test run never touches the user's keychain.
type SecretStore interface {
	Get(key string) ([]byte, error)
	Set(key string, value []byte) error
	Delete(key string) error
}

var (
	ErrVaultMasterKeyMissing    = errors.New("secrets vault: master key missing while secrets.bin exists")
	ErrVaultKeyStoreUnavailable = errors.New("secrets vault: credential store unavailable")
	ErrVaultInvalidMasterKey    = errors.New("secrets vault: invalid master key")
	ErrVaultCorrupt             = errors.New("secrets vault: vault cannot be decrypted or parsed")
)

// VaultError describes a fail-loud vault or credential-store failure without
// exposing secret material.
type VaultError struct {
	Op     string
	Reason string
	Err    error
}

func (e *VaultError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("secrets vault (%s): %s", e.Op, e.Reason)
	}
	return fmt.Sprintf("secrets vault (%s): %v", e.Op, e.Err)
}

func (e *VaultError) Unwrap() error { return e.Err }

func NewSecretsService(dir, service string, keys SecretStore, writeAtomic func(string, string, []byte) error) *SecretsService {
	return &SecretsService{dir: dir, service: service, keys: keys, writeAtomic: writeAtomic}
}

type SecretsService struct {
	writeAtomic func(string, string, []byte) error
	dir         string
	mu          sync.Mutex
	// service names the credential store entry, "tangbao" when empty.
	service string
	// keys replaces the OS credential store. Tests set it so a test run
	// never touches the user's keychain.
	keys SecretStore
}

// SecretStatus reports the vault's filesystem metadata and any legacy backup
// files; it never exposes secret values.
type SecretStatus struct {
	Recovered     bool      `json:"recovered"`
	VaultExists   bool      `json:"vaultExists"`
	NeedsRecovery bool      `json:"needsRecovery"`
	BackupCount   int       `json:"backupCount"`
	BackupPath    string    `json:"backupPath"`
	BackupAt      time.Time `json:"backupAt"`
}

// secretStore returns the credential store holding this vault's master key.
func (s *SecretsService) secretStore() SecretStore {
	if s.keys != nil {
		return s.keys
	}
	service := s.service
	if service == "" {
		service = "tangbao"
	}
	return mygo.Secrets.Service(service)
}

func (s *SecretsService) readMode(initializeIfNew bool) (map[string]string, []byte, error) {
	store := s.secretStore()
	vaultPath := filepath.Join(s.dir, "secrets.bin")

	key, err := store.Get("master-key")
	if err != nil {
		if !errors.Is(err, mygo.ErrSecretNotFound) {
			return nil, nil, &VaultError{
				Op:     "get_master_key",
				Reason: err.Error(),
				Err:    fmt.Errorf("%w: %w", ErrVaultKeyStoreUnavailable, err),
			}
		}
		_, statErr := os.Stat(vaultPath)
		if statErr == nil {
			// Fail loud: never overwrite master-key or silently quarantine secrets.bin
			// when an encrypted vault already exists on disk.
			return nil, nil, &VaultError{
				Op:     "open_vault",
				Reason: "secrets.bin exists on disk without master-key in credential store",
				Err:    ErrVaultMasterKeyMissing,
			}
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return nil, nil, &VaultError{
				Op:     "stat_vault",
				Reason: statErr.Error(),
				Err:    statErr,
			}
		}
		if !initializeIfNew {
			return map[string]string{}, nil, nil
		}
		// First-run bootstrap: both secrets.bin and master-key are absent.
		key = make([]byte, 32)
		if _, rerr := io.ReadFull(rand.Reader, key); rerr != nil {
			return nil, nil, &VaultError{Op: "generate_master_key", Reason: rerr.Error(), Err: rerr}
		}
		if serr := store.Set("master-key", key); serr != nil {
			return nil, nil, &VaultError{
				Op:     "store_master_key",
				Reason: serr.Error(),
				Err:    fmt.Errorf("%w: %w", ErrVaultKeyStoreUnavailable, serr),
			}
		}
		return map[string]string{}, key, nil
	}

	if len(key) != 32 {
		return nil, nil, &VaultError{
			Op:     "validate_master_key",
			Reason: fmt.Sprintf("invalid master key length %d (expected 32)", len(key)),
			Err:    ErrVaultInvalidMasterKey,
		}
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, &VaultError{Op: "init_cipher", Reason: err.Error(), Err: err}
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, &VaultError{Op: "init_gcm", Reason: err.Error(), Err: err}
	}
	b, err := os.ReadFile(vaultPath)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, key, nil
	}
	if err != nil {
		return nil, nil, &VaultError{Op: "read_vault", Reason: err.Error(), Err: err}
	}
	if len(b) < g.NonceSize()+g.Overhead() {
		return nil, nil, &VaultError{
			Op:     "decrypt_vault",
			Reason: "vault file is truncated or malformed",
			Err:    ErrVaultCorrupt,
		}
	}
	plain, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
	if err != nil {
		return nil, nil, &VaultError{
			Op:     "decrypt_vault",
			Reason: "AES-GCM authentication failed",
			Err:    fmt.Errorf("%w: %w", ErrVaultCorrupt, err),
		}
	}
	var values map[string]string
	if err := json.Unmarshal(plain, &values); err != nil || values == nil {
		return nil, nil, &VaultError{
			Op:     "parse_vault",
			Reason: "vault payload is invalid JSON",
			Err:    ErrVaultCorrupt,
		}
	}
	return values, key, nil
}
func (s *SecretsService) writeVault(values map[string]string, key []byte) error {
	b, err := json.Marshal(values)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	return s.writeAtomic(s.dir, "secrets.bin", g.Seal(nonce, nonce, b, nil))
}

// Lookup returns the secret stored for name, or "" when there is none.
func (s *SecretsService) Lookup(name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	values, _, err := s.readMode(false)
	if err != nil {
		return "", err
	}
	return values[name], nil
}

// LookupAll returns every stored secret by name as a copy so one vault
// decryption serves a whole provider list.
func (s *SecretsService) LookupAll() (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	values, _, err := s.readMode(false)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(values))
	for name, value := range values {
		out[name] = value
	}
	return out, nil
}

// Status inspects filesystem metadata only; it cannot detect authenticated corruption.
func (s *SecretsService) Status() (SecretStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var status SecretStatus
	info, err := os.Stat(filepath.Join(s.dir, "secrets.bin"))
	if err == nil {
		status.VaultExists = true
		// AES-GCM uses a 12-byte nonce and a 16-byte authentication tag.
		status.NeedsRecovery = !info.Mode().IsRegular() || info.Size() < 28
	} else if !errors.Is(err, os.ErrNotExist) {
		return SecretStatus{}, err
	}
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return SecretStatus{}, nil
	}
	if err != nil {
		return SecretStatus{}, err
	}
	const prefix = "secrets.bin.broken-"
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) || entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return SecretStatus{}, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		status.BackupCount++
		backupAt := info.ModTime()
		if stamp, err := strconv.ParseInt(strings.TrimPrefix(entry.Name(), prefix), 10, 64); err == nil {
			backupAt = time.Unix(stamp, 0).UTC()
		}
		path := filepath.Join(s.dir, entry.Name())
		if !status.Recovered || backupAt.After(status.BackupAt) || (backupAt.Equal(status.BackupAt) && path > status.BackupPath) {
			status.Recovered, status.BackupPath, status.BackupAt = true, path, backupAt
		}
	}
	if status.VaultExists {
		status.Recovered = false
	}
	return status, nil
}
func (s *SecretsService) Set(provider, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if provider == "" || key == "" {
		return fmt.Errorf("provider and key must be nonempty")
	}
	values, master, err := s.readMode(true)
	if err != nil {
		return err
	}
	values[provider] = key
	return s.writeVault(values, master)
}
func (s *SecretsService) Delete(provider string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	values, master, err := s.readMode(false)
	if err != nil {
		return err
	}
	if master == nil {
		return nil
	}
	delete(values, provider)
	return s.writeVault(values, master)
}
