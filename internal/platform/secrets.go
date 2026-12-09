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

// secretStore is the OS credential store holding the vault's master key.
// mygo's SecretsModule satisfies it; tests inject an in-memory store so a
// test run never touches the user's keychain.
type SecretStore interface {
	Get(key string) ([]byte, error)
	Set(key string, value []byte) error
	Delete(key string) error
}

func NewSecretsService(dir, service string, keys SecretStore, writeAtomic func(string, string, []byte) error) *SecretsService {
 return &SecretsService{dir: dir, service: service, keys: keys, writeAtomic: writeAtomic}
}

type SecretsService struct {
 writeAtomic func(string, string, []byte) error
	dir string
	mu  sync.Mutex
	// service names the credential store entry, "tangbao" when empty.
	service string
	// keys replaces the OS credential store. Tests set it so a test run
	// never touches the user's keychain.
	keys SecretStore
}

// SecretStatus reports the latest quarantined vault; it never exposes secret values.
type SecretStatus struct {
	Recovered  bool      `json:"recovered"`
	VaultExists bool     `json:"vaultExists"`
	NeedsRecovery bool   `json:"needsRecovery"`
	BackupCount int      `json:"backupCount"`
	BackupPath string    `json:"backupPath"`
	BackupAt   time.Time `json:"backupAt"`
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

// quarantineVault renames an undecryptable secrets.bin so the vault can be
// recreated without losing the old bytes on disk.
func quarantineVault(dir string) error {
	src := filepath.Join(dir, "secrets.bin")
	dst := filepath.Join(dir, fmt.Sprintf("secrets.bin.broken-%d", time.Now().Unix()))
	if err := os.Rename(src, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *SecretsService) read() (map[string]string, []byte, error) {
	return s.readMode(true)
}

func (s *SecretsService) readMode(recoverVault bool) (map[string]string, []byte, error) {
	store := s.secretStore()
	key, err := store.Get("master-key")
	if errors.Is(err, mygo.ErrSecretNotFound) {
		_, statErr := os.Stat(filepath.Join(s.dir, "secrets.bin"))
		if statErr == nil {
			if !recoverVault { return nil, nil, errors.New("vault master key missing") }
			// The vault exists but its master key is gone (credential entry
			// cleared or restored from another machine). Those bytes cannot be
			// recovered; quarantine them and start a fresh vault so provider
			// editing keeps working instead of failing forever.
			if qerr := quarantineVault(s.dir); qerr != nil {
				return nil, nil, qerr
			}
			key = make([]byte, 32)
			if _, rerr := io.ReadFull(rand.Reader, key); rerr != nil {
				return nil, nil, rerr
			}
			if serr := store.Set("master-key", key); serr != nil {
				return nil, nil, serr
			}
			return map[string]string{}, key, nil
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return nil, nil, statErr
		}
		if !recoverVault { return map[string]string{}, nil, nil }
		key = make([]byte, 32)
		if _, err = io.ReadFull(rand.Reader, key); err != nil {
			return nil, nil, err
		}
		err = store.Set("master-key", key)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(key) != 32 {
		return nil, nil, errors.New("invalid master key length")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	b, err := os.ReadFile(filepath.Join(s.dir, "secrets.bin"))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, key, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var plain []byte
	if len(b) < g.NonceSize()+g.Overhead() {
		err = errors.New("invalid vault")
	} else {
		plain, err = g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
	}
	var values map[string]string
	if err == nil {
		err = json.Unmarshal(plain, &values)
		if err == nil && values == nil { err = errors.New("invalid vault contents") }
	}
	if err != nil {
		if !recoverVault { return nil, nil, errors.New("invalid vault") }
		// The vault cannot be decrypted with the current master key (key rotated,
		// restored backup, or a damaged blob). Quarantine it and start empty with
		// a fresh key instead of blocking every provider write behind a dead vault.
		if qerr := quarantineVault(s.dir); qerr != nil {
			return nil, nil, qerr
		}
		fresh := make([]byte, 32)
		if _, rerr := io.ReadFull(rand.Reader, fresh); rerr != nil {
			return nil, nil, rerr
		}
		if serr := store.Set("master-key", fresh); serr != nil {
			return nil, nil, serr
		}
		return map[string]string{}, fresh, nil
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

// lookup returns the secret stored for name, "" when there is none. It is
// unexported: no bound service exposes secret values.
func (s *SecretsService) Lookup(name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	values, _, err := s.readMode(false)
	if err != nil {
		return "", err
	}
	return values[name], nil
}

// lookupAll returns every stored secret by name, as a copy. Decrypting the
// vault once serves a whole provider list instead of once per provider.
// It is unexported for the same reason as lookup.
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
	if status.VaultExists { status.Recovered = false }
	return status, nil
}
func (s *SecretsService) Set(provider, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if provider == "" || key == "" {
		return fmt.Errorf("provider and key must be nonempty")
	}
	values, master, err := s.read()
	if err != nil {
		return err
	}
	values[provider] = key
	return s.writeVault(values, master)
}
func (s *SecretsService) Delete(provider string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	values, master, err := s.read()
	if err != nil {
		return err
	}
	delete(values, provider)
	return s.writeVault(values, master)
}
