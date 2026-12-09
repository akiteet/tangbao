package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"tangbao/internal/provider"
)

// memorySecretStore stands in for the OS credential store so tests never
// touch the user's keychain.
type memorySecretStore struct {
	mu     sync.Mutex
	values map[string][]byte
}

func (m *memorySecretStore) Get(key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.values[key]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return value, nil
}

func (m *memorySecretStore) Set(key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[string][]byte{}
	}
	m.values[key] = value
	return nil
}

func (m *memorySecretStore) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, key)
	return nil
}

// newMemoryStore returns an in-memory credential store. Tests that build a
// SecretsService directly use it so a test run never touches the user's
// keychain; chat_test.go shares it.
func newMemoryStore() secretStore { return &memorySecretStore{} }

// newTestProviderService returns services writing into a temporary data
// dir with an in-memory credential store.
func newTestProviderService(t *testing.T) (*ProviderService, *StateService, *SecretsService, string) {
	t.Helper()
	dir := t.TempDir()
	secrets := &SecretsService{dir: dir, keys: &memorySecretStore{}}
	state := &StateService{dir: dir}
	return NewProviderService(state, secrets), state, secrets, dir
}

// testBaseURL is a placeholder endpoint for tests that never issue a
// request: baseUrl is required for every kind now.
const testBaseURL = "https://gateway.example.com/v1"

func TestProviderImageCapabilityPersistsExplicitFalse(t *testing.T) {
	service, _, _, _ := newTestProviderService(t)
	no, yes := false, true
	_, err := service.Upsert(ProviderConfig{ID: "images", Kind: ProviderKindChatCompletions, BaseURL: testBaseURL, Models: []ProviderModel{{ID: "gpt-6", Images: &no}, {ID: "custom", Images: &yes}, {ID: "unknown"}}})
	if err != nil {
		t.Fatal(err)
	}
	providers, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	models := providers[0].Models
	if len(models) != 3 || models[0].Images == nil || *models[0].Images || models[1].Images == nil || !*models[1].Images || models[2].Images != nil {
		t.Fatalf("image capabilities: %#v", models)
	}
}

func TestProviderKindsAreProtocolNames(t *testing.T) {
	if ProviderKindChatCompletions != "chat-completions" || ProviderKindMessages != "messages" || ProviderKindCustom != "custom" {
		t.Fatalf("kind constants changed: %q %q %q", ProviderKindChatCompletions, ProviderKindMessages, ProviderKindCustom)
	}
}

func TestProviderKindMigrationIsCanonical(t *testing.T) {
	service, state, _, _ := newTestProviderService(t)

	// Legacy vendor-shaped values are accepted on input and stored in
	// protocol form; no vendor name may survive into state.json.
	for in, want := range map[string]string{
		"openai":               ProviderKindChatCompletions,
		"OpenAI":               ProviderKindChatCompletions,
		"openai-compatible":    ProviderKindChatCompletions,
		"deepseek":             ProviderKindChatCompletions,
		"anthropic":            ProviderKindMessages,
		"anthropic-compatible": ProviderKindMessages,
		"messages":             ProviderKindMessages,
		"custom":               ProviderKindCustom,
		"":                     ProviderKindCustom,
	} {
		id := "k-" + strings.ReplaceAll(strings.ToLower(in), "_", "-")
		if id == "k-" {
			id = "k-empty"
		}
		info, err := service.Upsert(ProviderConfig{ID: id, Kind: in, BaseURL: testBaseURL, Model: "m"})
		if err != nil {
			t.Fatalf("Upsert(kind=%q): %v", in, err)
		}
		if info.Kind != want {
			t.Fatalf("kind %q stored as %q, want %q", in, info.Kind, want)
		}
	}

	if _, err := service.Upsert(ProviderConfig{ID: "bad", Kind: "gemini", BaseURL: testBaseURL}); err == nil {
		t.Fatal("Upsert accepted an unknown kind")
	} else if !strings.Contains(err.Error(), "unsupported provider kind") || !strings.Contains(err.Error(), `"gemini"`) {
		t.Fatalf("error = %v", err)
	}

	loaded, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	blob, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	for _, vendor := range []string{"openai", "anthropic", "deepseek", "claude", "gemini"} {
		if strings.Contains(strings.ToLower(string(blob)), `"kind":"`+vendor+`"`) {
			t.Fatalf("state.json kept vendor kind %q: %s", vendor, blob)
		}
	}
}

func TestProviderReadsLegacyKindFromExistingState(t *testing.T) {
	service, state, _, _ := newTestProviderService(t)
	// Simulate a state.json written by an earlier build.
	loaded, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	loaded.Settings = map[string]any{"providers": []any{
		map[string]any{"id": "legacy", "name": "Legacy", "kind": "openai", "baseUrl": testBaseURL, "model": "m", "enabled": true},
		map[string]any{"id": "legacy-msg", "name": "Legacy Messages", "kind": "anthropic", "baseUrl": testBaseURL, "model": "m", "enabled": true},
	}}
	if _, err = state.Save(loaded); err != nil {
		t.Fatal(err)
	}
	list, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list = %#v", list)
	}
	for _, info := range list {
		switch info.ID {
		case "legacy":
			if info.Kind != ProviderKindChatCompletions {
				t.Fatalf("legacy kind = %q", info.Kind)
			}
		case "legacy-msg":
			if info.Kind != ProviderKindMessages {
				t.Fatalf("legacy messages kind = %q", info.Kind)
			}
		}
	}
	// engineConfig sees the canonical kind too, so the engine is never
	// handed a vendor name.
	cfg, _, err := service.engineConfig("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Kind != ProviderKindChatCompletions {
		t.Fatalf("engineConfig kind = %q", cfg.Kind)
	}
}

func TestProviderUpsertRequiresBaseURLAndValidates(t *testing.T) {
	service, state, _, _ := newTestProviderService(t)
	info, err := service.Upsert(ProviderConfig{ID: "main", Kind: "chat-completions", BaseURL: testBaseURL + "/", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if info.BaseURL != testBaseURL {
		t.Fatalf("baseUrl = %q, want trailing slash trimmed", info.BaseURL)
	}
	if info.Name != "main" {
		t.Fatalf("name = %q, want id fallback", info.Name)
	}
	if info.Configured {
		t.Fatal("configured without a key")
	}

	for _, bad := range []ProviderConfig{
		{ID: "", Kind: "chat-completions", BaseURL: testBaseURL},
		{ID: "bad id", Kind: "chat-completions", BaseURL: testBaseURL},
		{ID: strings.Repeat("a", 65), Kind: "chat-completions", BaseURL: testBaseURL},
		// baseUrl is mandatory for every kind: no vendor default applies.
		{ID: "nobase", Kind: "chat-completions", Model: "m"},
		{ID: "nobase2", Kind: ProviderKindMessages, Model: "m"},
		{ID: "nohost", Kind: "custom", BaseURL: "https://"},
		{ID: "ftp", Kind: "custom", BaseURL: "ftp://example.com"},
	} {
		if _, err := service.Upsert(bad); err == nil {
			t.Fatalf("Upsert(%#v) accepted", bad)
		}
	}

	// Replacement, not append.
	if _, err = service.Upsert(ProviderConfig{ID: "main", Name: "Main", Kind: "chat-completions", BaseURL: testBaseURL, Model: "m2", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	loaded, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	configs := providerConfigsFromState(loaded)
	if len(configs) != 1 || configs[0].Name != "Main" || !configs[0].Enabled || configs[0].Model != "m2" {
		t.Fatalf("config not replaced: %#v", configs)
	}
}

func TestProviderUpsertKeepsOtherSettings(t *testing.T) {
	service, state, _, _ := newTestProviderService(t)
	initial, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	initial.Settings = map[string]any{"engine": "tangma", "model": "chosen"}
	if _, err = state.Save(initial); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Upsert(ProviderConfig{ID: "p1", Kind: "chat-completions", BaseURL: testBaseURL}); err != nil {
		t.Fatal(err)
	}
	loaded, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Settings["engine"] != "tangma" || loaded.Settings["model"] != "chosen" {
		t.Fatalf("provider write clobbered engine choice: %#v", loaded.Settings)
	}
}

func TestProviderListNeverCarriesSecrets(t *testing.T) {
	service, _, _, _ := newTestProviderService(t)
	const apiKey = "sk-list-secret-value"
	if _, err := service.Upsert(ProviderConfig{ID: "z-chat", Name: "Zeta", Kind: "chat-completions", BaseURL: testBaseURL, Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Upsert(ProviderConfig{ID: "a-msg", Name: "Alpha", Kind: "messages", BaseURL: testBaseURL, Model: "m2"}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("z-chat", apiKey); err != nil {
		t.Fatal(err)
	}
	list, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list = %#v", list)
	}
	// Sorted by name so the panel order is stable.
	if list[0].ID != "a-msg" || list[1].ID != "z-chat" {
		t.Fatalf("order = %#v", list)
	}
	if list[0].Configured || !list[1].Configured {
		t.Fatalf("configured flags = %#v", list)
	}
	blob, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), apiKey) {
		t.Fatalf("list leaked the key: %s", blob)
	}
	for _, field := range []string{`"id"`, `"name"`, `"kind"`, `"baseUrl"`, `"model"`, `"enabled"`, `"configured"`} {
		if !strings.Contains(string(blob), field) {
			t.Fatalf("list missing %s: %s", field, blob)
		}
	}
	if strings.Contains(string(blob), `"key"`) {
		t.Fatalf("list exposes a key field: %s", blob)
	}
}

func TestProviderSetKeyRequiresKnownProviderAndEncrypts(t *testing.T) {
	service, _, _, dir := newTestProviderService(t)
	if err := service.SetKey("ghost", "sk-ghost"); err == nil {
		t.Fatal("SetKey accepted an unknown provider")
	}
	if _, err := service.Upsert(ProviderConfig{ID: "chat-main", Kind: "chat-completions", BaseURL: testBaseURL, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("chat-main", "  "); err == nil {
		t.Fatal("SetKey accepted a blank key")
	}
	const apiKey = "sk-stored-in-vault"
	if err := service.SetKey("chat-main", " "+apiKey+" "); err != nil {
		t.Fatal(err)
	}
	cfg, key, err := service.engineConfig("chat-main")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ID != "chat-main" || key != apiKey {
		t.Fatalf("engineConfig = %#v, %q", cfg, key)
	}
	blob, err := os.ReadFile(filepath.Join(dir, "secrets.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), apiKey) {
		t.Fatal("secrets.bin holds the key in plaintext")
	}
	stateFile, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stateFile), apiKey) {
		t.Fatal("state.json holds the key")
	}
	// Upsert after SetKey keeps the key and reports configured.
	info, err := service.Upsert(ProviderConfig{ID: "chat-main", Name: "Renamed", Kind: "chat-completions", BaseURL: testBaseURL})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Configured || info.Name != "Renamed" {
		t.Fatalf("upsert dropped the key: %#v", info)
	}
}

func TestProviderRemoveDeletesMetadataAndKey(t *testing.T) {
	service, stateStore, secrets, _ := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "keep", Kind: "chat-completions", BaseURL: testBaseURL}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Upsert(ProviderConfig{ID: "drop", Kind: "messages", BaseURL: testBaseURL}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("drop", "sk-drop"); err != nil {
		t.Fatal(err)
	}
	removed, err := service.Remove("drop")
	if err != nil {
		t.Fatal(err)
	}
	if !removed {
		t.Fatal("Remove reported missing")
	}
	if key, err := secrets.lookup("drop"); err != nil || key != "" {
		t.Fatalf("key survived removal: %v, %v", key, err)
	}
	list, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != "keep" {
		t.Fatalf("list after remove = %#v", list)
	}
	again, err := service.Remove("drop")
	if err != nil || again {
		t.Fatalf("second Remove = %v, %v", again, err)
	}
	if _, err := service.Remove(""); err == nil {
		t.Fatal("Remove accepted an empty id")
	}
	// An emptied list stays an empty array, not a missing key, so the
	// renderer cannot fall back to its own defaults.
	if _, err = service.Remove("keep"); err != nil {
		t.Fatal(err)
	}
	state, err := stateStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := state.Settings["providers"]
	if !ok {
		t.Fatal("providers key disappeared")
	}
	if values, ok := raw.([]any); !ok || len(values) != 0 {
		t.Fatalf("providers = %#v", raw)
	}
}

func TestProviderTestProbesChatCompletions(t *testing.T) {
	var mu sync.Mutex
	var paths, auths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if payload["max_tokens"] != float64(16) {
			t.Errorf("max_tokens = %v", payload["max_tokens"])
		}
		if payload["stream"] != true {
			t.Errorf("probe must stream")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	service, _, _, _ := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "local", Kind: "chat-completions", BaseURL: server.URL + "/v1/", Model: "test-model", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("local", "sk-probe"); err != nil {
		t.Fatal(err)
	}
	result, err := service.Test("local")
	if err != nil {
		t.Fatal(err)
	}
	if !result.OK || result.Error != "" {
		t.Fatalf("result = %#v", result)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/v1/chat/completions" {
		t.Fatalf("paths = %#v", paths)
	}
	if auths[0] != "Bearer sk-probe" {
		t.Fatalf("auth = %q", auths[0])
	}
}

// TestProviderTestMessagesSurface covers the "messages" kind: /messages,
// x-api-key and the wire-required version header, no bearer token.
func TestProviderTestMessagesSurface(t *testing.T) {
	var path, apiKey, version, auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, apiKey, version, auth = r.URL.Path, r.Header.Get("x-api-key"), r.Header.Get("anthropic-version"), r.Header.Get("Authorization")
		w.Header().Set("Content-Type","text/event-stream")
		fmt.Fprint(w,"data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer server.Close()

	service, _, _, _ := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "msg", Kind: "messages", BaseURL: server.URL, Model: "test-model", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("msg", "sk-msg-probe"); err != nil {
		t.Fatal(err)
	}
	result, err := service.Test("msg")
	if err != nil {
		t.Fatal(err)
	}
	if !result.OK {
		t.Fatalf("result = %#v", result)
	}
	if path != "/v1/messages" || apiKey != "sk-msg-probe" || version != "2023-06-01" {
		t.Fatalf("path=%q key=%q version=%q", path, apiKey, version)
	}
	if auth != "" {
		t.Fatalf("messages probe sent Authorization %q", auth)
	}
}

// TestProviderTestAcceptsEndpointBaseURL keeps a pasted full endpoint
// working: the probe must not append the path twice.
func TestProviderTestAcceptsEndpointBaseURL(t *testing.T) {
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	service, _, _, _ := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "full", Kind: "chat-completions", BaseURL: server.URL + "/v1/chat/completions", Model: "m", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("full", "sk-full"); err != nil {
		t.Fatal(err)
	}
	if result, err := service.Test("full"); err != nil || !result.OK {
		t.Fatalf("result = %#v, err = %v", result, err)
	}
	if path != "/v1/chat/completions" {
		t.Fatalf("path = %q", path)
	}
}

func TestProviderTestFailuresAreSanitized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"Incorrect API key sk-leaked-zzz"}}`)
	}))
	defer server.Close()

	service, _, _, _ := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "bad", Kind: "chat-completions", BaseURL: server.URL, Model: "m", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("bad", "sk-leaked-zzz"); err != nil {
		t.Fatal(err)
	}
	result, err := service.Test("bad")
	if err != nil {
		t.Fatal(err)
	}
	if result.OK || !strings.Contains(result.Error, "401") {
		t.Fatalf("result = %#v", result)
	}
	if strings.Contains(result.Error, "sk-leaked-zzz") {
		t.Fatalf("error echoed the key: %q", result.Error)
	}

	// No key: reported without a request.
	if _, err = service.Upsert(ProviderConfig{ID: "keyless", Kind: "chat-completions", BaseURL: server.URL, Model: "m", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	result, err = service.Test("keyless")
	if err != nil {
		t.Fatal(err)
	}
	if result.OK || result.Error != "provider key not configured" {
		t.Fatalf("result = %#v", result)
	}

	// Disabled: reported without a request even with a key present.
	if _, err = service.Upsert(ProviderConfig{ID: "off", Kind: "chat-completions", BaseURL: server.URL, Model: "m", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err = service.SetKey("off", "sk-off"); err != nil {
		t.Fatal(err)
	}
	result, err = service.Test("off")
	if err != nil {
		t.Fatal(err)
	}
	if result.OK || result.Error != "provider disabled" {
		t.Fatalf("result = %#v", result)
	}

	// No model and no vendor default: the probe says so instead of
	// substituting an endpoint-specific model.
	if _, err = service.Upsert(ProviderConfig{ID: "nomodel", Kind: "chat-completions", BaseURL: server.URL, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err = service.SetKey("nomodel", "sk-nomodel"); err != nil {
		t.Fatal(err)
	}
	result, err = service.Test("nomodel")
	if err != nil {
		t.Fatal(err)
	}
	if result.OK || result.Error != "provider model required" {
		t.Fatalf("result = %#v", result)
	}

	if _, err = service.Test("ghost"); err == nil {
		t.Fatal("Test accepted an unknown provider")
	}
	if _, err = service.Test(""); err == nil {
		t.Fatal("Test accepted an empty id")
	}
}

func TestProviderEngineConfigAndKeyEnv(t *testing.T) {
	service, _, _, _ := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "my.provider-2", Kind: "chat-completions", BaseURL: testBaseURL, Model: "m", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Upsert(ProviderConfig{ID: "disabled", Kind: "chat-completions", BaseURL: testBaseURL, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.engineConfig("disabled"); err == nil || err.Error() != "provider disabled" {
		t.Fatalf("disabled engineConfig error = %v", err)
	}
	// A missing key is not an error: the engine starts unconfigured
	// instead of failing to launch.
	cfg, key, err := service.engineConfig("my.provider-2")
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		t.Fatalf("key = %q, want empty", key)
	}
	if cfg.BaseURL != testBaseURL || cfg.Kind != ProviderKindChatCompletions {
		t.Fatalf("cfg = %#v", cfg)
	}
	if _, _, err = service.engineConfig("nope"); err == nil {
		t.Fatal("engineConfig accepted an unknown provider")
	}
	if _, _, err = service.engineConfig(""); err == nil {
		t.Fatal("engineConfig accepted an empty id")
	}
	for id, want := range map[string]string{
		"my.provider-2": "TANGMA_KEY_MY_PROVIDER_2",
		"chat":          "TANGMA_KEY_CHAT",
		"":              "TANGMA_KEY_",
	} {
		if got := providerKeyEnv(id); got != want {
			t.Fatalf("providerKeyEnv(%q) = %q, want %q", id, got, want)
		}
	}
}

// TestProviderConcurrentUpsertRetriesRevisionConflicts drives several
// writers at once: without the reload-and-retry in updateState, a sibling
// writer's revision bump would surface as a user-visible conflict.
func TestProviderConcurrentUpsertRetriesRevisionConflicts(t *testing.T) {
	service, state, _, _ := newTestProviderService(t)
	const writers = 12
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cfg := ProviderConfig{ID: fmt.Sprintf("p%02d", i), Kind: "chat-completions", BaseURL: testBaseURL}
			if _, err := service.Upsert(cfg); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Upsert: %v", err)
	}
	list, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != writers {
		t.Fatalf("lost writes: %d of %d", len(list), writers)
	}
	loaded, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Revision == 0 {
		t.Fatal("revision never advanced")
	}
}

func TestProviderPersistenceRoundTrip(t *testing.T) {
	service, _, secrets, dir := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "rt", Name: "Round Trip", Kind: "custom", BaseURL: testBaseURL, Model: "m1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("rt", "sk-round-trip"); err != nil {
		t.Fatal(err)
	}
	// A fresh service over the same directory sees the same records.
	reopened := NewProviderService(&StateService{dir: dir}, &SecretsService{dir: dir, keys: secrets.keys.(*memorySecretStore)})
	list, err := reopened.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("list = %#v", list)
	}
	got := list[0]
	if got.ID != "rt" || got.Name != "Round Trip" || got.Kind != "custom" || got.BaseURL != testBaseURL || got.Model != "m1" || !got.Enabled || !got.Configured {
		t.Fatalf("round trip = %#v", got)
	}
	stateBlob, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded State
	if err = json.Unmarshal(stateBlob, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Settings["providers"] == nil {
		t.Fatalf("providers not persisted: %s", stateBlob)
	}
	if strings.Contains(string(stateBlob), "sk-round-trip") {
		t.Fatalf("state.json holds the key: %s", stateBlob)
	}
}

// TestProviderStateShapeGuardsJSONRoundTrip keeps settings.providers
// decodable after the renderer sends it back through StateService.
func TestProviderStateShapeGuardsJSONRoundTrip(t *testing.T) {
	service, state, _, _ := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "shape", Name: "Shape", Kind: "messages", BaseURL: testBaseURL, Model: "m"}); err != nil {
		t.Fatal(err)
	}
	loaded, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	blob, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	var back State
	if err = json.Unmarshal(blob, &back); err != nil {
		t.Fatal(err)
	}
	configs := providerConfigsFromState(back)
	if len(configs) != 1 || configs[0].ID != "shape" || configs[0].Kind != ProviderKindMessages {
		t.Fatalf("round trip lost the config: %#v", configs)
	}
	// Garbage in settings must not panic or invent providers.
	back.Settings["providers"] = "not-a-list"
	if configs = providerConfigsFromState(back); len(configs) != 0 {
		t.Fatalf("garbage accepted: %#v", configs)
	}
}

// TestProviderStateProvidersMirror keeps the renderer's AppState.providers
// in step with settings.providers: the UI reads the former, and stale or
// hand-written entries there would hide the real providers.
func TestProviderStateProvidersMirror(t *testing.T) {
	service, state, _, _ := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "mirror", Name: "Mirror", Kind: "chat-completions", BaseURL: testBaseURL, Model: "m1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	loaded, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Providers) != 1 {
		t.Fatalf("State.Providers = %#v", loaded.Providers)
	}
	entry := loaded.Providers[0]
	if entry["id"] != "mirror" || entry["name"] != "Mirror" || entry["kind"] != "chat-completions" || entry["baseUrl"] != testBaseURL || entry["model"] != "m1" || entry["enabled"] != true {
		t.Fatalf("projection = %#v", entry)
	}
	if models, ok := entry["models"].([]any); !ok || len(models) != 1 {
		t.Fatalf("models = %#v", entry["models"])
	} else if first, ok := models[0].(map[string]any); !ok || first["id"] != "m1" {
		t.Fatalf("models[0] = %#v", models[0])
	}
	if entry["configured"] != false {
		t.Fatalf("configured before SetKey = %#v", entry["configured"])
	}

	// SetKey flips the projected flag without a second call.
	if err = service.SetKey("mirror", "sk-mirror"); err != nil {
		t.Fatal(err)
	}
	loaded, err = state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Providers[0]["configured"] != true {
		t.Fatalf("configured after SetKey = %#v", loaded.Providers[0]["configured"])
	}

	// Remove drops it from both places.
	if _, err = service.Remove("mirror"); err != nil {
		t.Fatal(err)
	}
	loaded, err = state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Providers) != 0 {
		t.Fatalf("State.Providers after Remove = %#v", loaded.Providers)
	}
	blob, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), "sk-mirror") {
		t.Fatalf("state leaked the key: %s", blob)
	}
}

// TestProviderTestAgainstLocalFakeSSEServer is the connection test the
// panel's "测试连接" button runs, against a local fake provider that
// answers in SSE framing exactly as a chat-completions gateway does. It
// asserts the two things the user sees: ok=true, and a latency that
// reflects the round trip (the server holds the response briefly, so a
// constant or zero latency would fail).
func TestProviderTestAgainstLocalFakeSSEServer(t *testing.T) {
	const serverDelay = 40 * time.Millisecond
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("probe hit %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-sse-local" {
			t.Errorf("authorization = %q", got)
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode: %v", err)
		}
		if payload["model"] != "sse-model" || payload["max_tokens"] != float64(16) {
			t.Errorf("payload = %#v", payload)
		}
		time.Sleep(serverDelay)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("fake server cannot flush")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"pong\"},\"finish_reason\":\"stop\"}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	service, _, _, _ := newTestProviderService(t)
	if _, err := service.Upsert(ProviderConfig{ID: "sse", Name: "Local SSE", Kind: "chat-completions", BaseURL: server.URL + "/v1", Model: "sse-model", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("sse", "sk-sse-local"); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	result, err := service.Test("sse")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if !result.OK {
		t.Fatalf("Test failed against the local fake SSE server: %#v", result)
	}
	if result.Error != "" {
		t.Fatalf("error on success: %q", result.Error)
	}
	if result.LatencyMs < serverDelay.Milliseconds() {
		t.Fatalf("latency %dms does not cover the %s server delay", result.LatencyMs, serverDelay)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("probe took %s", elapsed)
	}
	if hits.Load() != 1 {
		t.Fatalf("probe requests = %d, want exactly 1", hits.Load())
	}
	if strings.Contains(result.Error, "sk-sse-local") {
		t.Fatal("result leaked the key")
	}
}

// TestProviderMultiModelOrderAndLimits covers the ordered model list: the
// legacy single "model" field folds into it, limits survive a state.json
// round trip, and the provider list follows the drag rank rather than the
// name.
func TestProviderMultiModelOrderAndLimits(t *testing.T) {
	service, state, _, _ := newTestProviderService(t)
	info, err := service.Upsert(ProviderConfig{
		ID:      "multi",
		Name:    "Multi",
		Kind:    "chat-completions",
		BaseURL: testBaseURL,
		// The legacy field must not override an explicit list.
		Model: "legacy",
		Models: []ProviderModel{
			{ID: "first", ContextWindow: 200000, MaxOutput: 8192},
			{ID: "second", ContextWindow: 128000},
			{ID: " "},
			{ID: "first"},
		},
		Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Models) != 2 || info.Models[0].ID != "first" || info.Models[1].ID != "second" {
		t.Fatalf("models = %#v", info.Models)
	}
	if info.Model != "first" {
		t.Fatalf("legacy model = %q, want the first row", info.Model)
	}
	if info.Models[0].ContextWindow != 200000 || info.Models[0].MaxOutput != 8192 {
		t.Fatalf("limits = %#v", info.Models[0])
	}

	loaded, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	stored := providerConfigsFromState(loaded)
	if len(stored) != 1 || len(stored[0].Models) != 2 {
		t.Fatalf("stored configs = %#v", stored)
	}
	// The limits are declared metadata: they must survive persistence, not
	// just the in-memory return value.
	if stored[0].Models[0].ContextWindow != 200000 || stored[0].Models[0].MaxOutput != 8192 {
		t.Fatalf("persisted limits = %#v", stored[0].Models[0])
	}
	// A state.json written before multi-model support keeps working: only
	// "model" is present.
	legacy, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	legacy.Settings["providers"] = []any{map[string]any{
		"id": "legacy-file", "name": "Legacy", "kind": "chat-completions", "baseUrl": testBaseURL, "model": "only-one",
	}}
	if _, err = state.Save(legacy); err != nil {
		t.Fatal(err)
	}
	list, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	var found *ProviderInfo
	for i := range list {
		if list[i].ID == "legacy-file" {
			found = &list[i]
		}
	}
	if found == nil || len(found.Models) != 1 || found.Models[0].ID != "only-one" || found.Model != "only-one" {
		t.Fatalf("legacy record = %#v", found)
	}
}

// TestProviderListFollowsOrderRank proves a drag survives a restart: the
// rank wins over the name, and a record without one sorts after the ranked
// cards instead of jumping to the front.
func TestProviderListFollowsOrderRank(t *testing.T) {
	service, _, _, _ := newTestProviderService(t)
	for _, cfg := range []ProviderConfig{
		{ID: "alpha", Name: "Alpha", Kind: "chat-completions", BaseURL: testBaseURL, Model: "m", Order: 2},
		{ID: "zeta", Name: "Zeta", Kind: "chat-completions", BaseURL: testBaseURL, Model: "m", Order: 1},
		{ID: "middle", Name: "Middle", Kind: "chat-completions", BaseURL: testBaseURL, Model: "m"},
	} {
		if _, err := service.Upsert(cfg); err != nil {
			t.Fatalf("Upsert(%s): %v", cfg.ID, err)
		}
	}
	list, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	got := []string{list[0].ID, list[1].ID, list[2].ID}
	if got[0] != "zeta" || got[1] != "alpha" || got[2] != "middle" {
		t.Fatalf("order = %v", got)
	}
	// Saving an existing provider without a rank keeps its rank.
	if _, err = service.Upsert(ProviderConfig{ID: "zeta", Name: "Zeta", Kind: "chat-completions", BaseURL: testBaseURL, Model: "m2"}); err != nil {
		t.Fatal(err)
	}
	list, err = service.List()
	if err != nil {
		t.Fatal(err)
	}
	if list[0].ID != "zeta" || list[0].Order != 1 {
		t.Fatalf("rank lost on re-save: %#v", list[0])
	}
	if list[0].Model != "m2" {
		t.Fatalf("model not replaced: %#v", list[0])
	}
}

// TestProviderUpsertRejectsRunawayModelList keeps a malformed renderer
// payload from growing state.json without bound.
func TestProviderUpsertRejectsRunawayModelList(t *testing.T) {
	service, _, _, _ := newTestProviderService(t)
	models := make([]ProviderModel, 0, maxProviderModels+1)
	for i := range maxProviderModels + 1 {
		models = append(models, ProviderModel{ID: fmt.Sprintf("m%d", i)})
	}
	if _, err := service.Upsert(ProviderConfig{ID: "too-many", Kind: "chat-completions", BaseURL: testBaseURL, Models: models}); err == nil {
		t.Fatal("Upsert accepted more models than the limit")
	}
	if _, err := service.Upsert(ProviderConfig{ID: "too-long", Kind: "chat-completions", BaseURL: testBaseURL,
		Models: []ProviderModel{{ID: strings.Repeat("x", 201)}}}); err == nil {
		t.Fatal("Upsert accepted an oversized model id")
	}
}

func TestResponsesProviderConfiguration(t *testing.T) {
	service, _, _, _ := newTestProviderService(t)
	config := ProviderConfig{ID: "responses-test", Kind: ProviderKindResponses, BaseURL: testBaseURL, Model: "m", Enabled: true}
	if _, err := service.Upsert(config); err != nil {
		t.Fatal(err)
	}
	providers, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(providers) != 1 || providers[0].Kind != ProviderKindResponses {
		t.Fatalf("providers: %#v", providers)
	}

}

func TestProviderDisabledSharedResolver(t *testing.T) {
 service, _, _, _ := newTestProviderService(t)
 if _, err := service.Upsert(ProviderConfig{ID:"disabled-shared", BaseURL:testBaseURL, Model:"m", Enabled:false}); err != nil { t.Fatal(err) }
 if _, _, err := service.engineConfig("disabled-shared"); err == nil || err.Error() != "provider disabled" { t.Fatalf("code resolver: %v", err) }
 if _, _, _, _, err := service.Resolve("disabled-shared"); err == nil || err.Error() != "provider disabled" { t.Fatalf("chat resolver: %v", err) }
}

func TestProviderDiscoveryAndProbeDoNotFollowRedirects(t *testing.T) {
 var reached atomic.Int32
 target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1) }))
 defer target.Close()
 source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect) }))
 defer source.Close()
 service, _, _, _ := newTestProviderService(t)
 if _, err := service.Upsert(ProviderConfig{ID:"redirect", BaseURL:source.URL, Model:"m", Enabled:true}); err != nil { t.Fatal(err) }
 if err := service.SetKey("redirect", "private-key"); err != nil { t.Fatal(err) }
 if _, err := service.DiscoverModels("redirect"); err == nil || strings.Contains(err.Error(), "private-key") { t.Fatalf("discovery error: %v", err) }
 result, err := service.Test("redirect")
 if err != nil || result.OK || strings.Contains(result.Error, "private-key") { t.Fatalf("probe: %#v %v", result, err) }
 if reached.Load() != 0 { t.Fatal("redirect was followed") }
}

func TestCodexOAuthEncryptedVaultAndStateRedaction(t *testing.T) {
	service, _, _, dir := newTestProviderService(t)
	authPath := filepath.Join(t.TempDir(), "auth.json")
	t.Setenv("CODEX_HOME", filepath.Dir(authPath))

	const rawAccess = "eyJhbGciOiJSUzI1NiJ9.eyJodHRwczovL2FwaS5vcGVuYWkuY29tL2F1dGgiOnsiY2hhdGdwdF9hY2NvdW50X2lkIjoiYWNjdF92YXVsdF8xIn0sImV4cCI6NDA5OTk5OTk5OX0.sig_secret_access"
	const rawRefresh = "rt_vault_super_secret_token"
	const rawID = "eyJhbGciOiJSUzI1NiJ9.eyJlbWFpbCI6InZhdWx0QGV4YW1wbGUuY29tIn0.sig_secret_id"
	blob, err := json.Marshal(map[string]any{
		"auth_mode": "chatgpt",
		"tokens": map[string]any{
			"access_token":  rawAccess,
			"refresh_token": rawRefresh,
			"id_token":      rawID,
			"account_id":    "acct_vault_1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, blob, 0o600); err != nil {
		t.Fatal(err)
	}

	if !service.HasLocalCodexAuth() {
		t.Fatal("HasLocalCodexAuth() = false, want true")
	}
	info, err := service.Upsert(ProviderConfig{
		ID:      "codex-oauth",
		Name:    "OpenAI Codex",
		Kind:    ProviderKindCodexOAuth,
		Model:   "gpt-5.3-codex",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("Upsert codex-oauth: %v", err)
	}
	if info.BaseURL != DefaultCodexBaseURL || info.AuthMode != AuthModeOAuthCodex {
		t.Fatalf("info = %+v", info)
	}

	st, err := service.ImportLocalCodexAuth("codex-oauth")
	if err != nil {
		t.Fatalf("ImportLocalCodexAuth: %v", err)
	}
	if !st.Connected || st.AccountID != "acct_vault_1" || st.Email != "vault@example.com" {
		t.Fatalf("status = %+v", st)
	}

	// Verify secrets.bin is encrypted and state.json holds zero raw tokens.
	vaultBytes, err := os.ReadFile(filepath.Join(dir, "secrets.bin"))
	if err != nil {
		t.Fatal(err)
	}
	stateBytes, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{rawAccess, rawRefresh, rawID} {
		if strings.Contains(string(vaultBytes), secret) {
			t.Fatalf("secrets.bin holds token in plaintext: %q", secret)
		}
		if strings.Contains(string(stateBytes), secret) {
			t.Fatalf("state.json leaked OAuth token: %q", secret)
		}
	}

	list, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].Configured || list[0].AuthMode != AuthModeOAuthCodex {
		t.Fatalf("list = %+v", list)
	}
	if err := service.LogoutCodexOAuth("codex-oauth"); err != nil {
		t.Fatal(err)
	}
	list, _ = service.List()
	if list[0].Configured {
		t.Fatal("expected Configured=false after LogoutCodexOAuth")
	}
}

func TestProviderOptionalNameRootWrapper(t *testing.T) {
	service, _, _, _ := newTestProviderService(t)
	info, err := service.Upsert(ProviderConfig{
		ID:      "anthropic-auto",
		Name:    "   ",
		BaseURL: "https://api.anthropic.com/v1",
		Model:   "claude-sonnet-4",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if info.Name != "anthropic-auto" || info.Kind != ProviderKindMessages || !info.IsAPIKey() {
		t.Fatalf("info = %+v", info)
	}
}

func TestProviderRemoveClearsDefaultVisionModelSettingInState(t *testing.T) {
	service, stateStore, _, _ := newTestProviderService(t)
	yes := true
	if _, err := service.Upsert(ProviderConfig{
		ID: "vis", Kind: ProviderKindChatCompletions, BaseURL: testBaseURL, Enabled: true,
		Models: []ProviderModel{{ID: "gpt-4o", Images: &yes}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetKey("vis", "sk-vis"); err != nil {
		t.Fatal(err)
	}
	st, err := stateStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.Settings[provider.DefaultVisionModelSetting] = "vis\x00gpt-4o"
	if _, err := stateStore.Save(st); err != nil {
		t.Fatal(err)
	}
	if removed, err := service.Remove("vis"); err != nil || !removed {
		t.Fatalf("Remove(vis) = %v, %v", removed, err)
	}
	reloaded, err := stateStore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := reloaded.Settings[provider.DefaultVisionModelSetting].(string); got != "" {
		t.Fatalf("DefaultVisionModelSetting survived provider removal: %q", got)
	}
}
