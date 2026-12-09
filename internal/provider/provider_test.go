package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"tangbao/agent"
)

type memStateStore struct {
	mu    sync.Mutex
	state State
}

func (s *memStateStore) Load() (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, nil
}

func (s *memStateStore) Update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if err := fn(&next); err != nil {
		return err
	}
	s.state = next
	return nil
}

type memSecretStore struct {
	mu   sync.Mutex
	keys map[string]string
}

func (s *memSecretStore) Lookup(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys[id], nil
}

func (s *memSecretStore) LookupAll() (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.keys))
	for k, v := range s.keys {
		out[k] = v
	}
	return out, nil
}

func (s *memSecretStore) Set(id, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil {
		s.keys = map[string]string{}
	}
	s.keys[id] = key
	return nil
}

func (s *memSecretStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.keys, id)
	return nil
}

func TestStreamProviderPreservesInputTokensWithCacheRead(t *testing.T) {
	cases := []struct {
		name string
		kind string
		sse  string
		want Usage
	}{
		{
			name: "chat-completions",
			kind: ProviderKindChatCompletions,
			sse: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20,\"prompt_tokens_details\":{\"cached_tokens\":60}}}\n\n" +
				"data: [DONE]\n\n",
			want: Usage{Input: 100, Output: 20, CacheRead: 60},
		},
		{
			name: "responses",
			kind: ProviderKindResponses,
			sse: "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
				"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":20,\"input_tokens_details\":{\"cached_tokens\":60}}}}\n\n",
			want: Usage{Input: 100, Output: 20, CacheRead: 60},
		},
		{
			name: "messages",
			kind: ProviderKindMessages,
			sse: "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":40,\"cache_read_input_tokens\":60,\"cache_creation_input_tokens\":15}}}\n\n" +
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":20}}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n",
			want: Usage{Input: 40, Output: 20, CacheRead: 60, CacheWrite: 15},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, tc.sse)
			}))
			defer server.Close()
			var got *Usage
			err := StreamProvider(context.Background(), Request{
				ChatRequest: ChatRequest{
					Model:    "m",
					Messages: []ChatMessage{{Role: "user", Content: "hi"}},
				},
				Kind:    tc.kind,
				BaseURL: server.URL,
				Client:  server.Client(),
			}, func(d Delta) error {
				if d.Type == agent.FrameUsage {
					u := d.Usage
					got = &u
				}
				return nil
			})
			if err != nil {
				t.Fatalf("StreamProvider: %v", err)
			}
			if got == nil || *got != tc.want {
				t.Fatalf("usage = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestProviderServiceDiscoverModelSpecs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"deepseek-chat","context_length":65536,"max_output_tokens":8192}]}`)
	}))
	defer server.Close()

	svc := NewProviderService(&memStateStore{}, &memSecretStore{}, server.Client())
	if _, err := svc.Upsert(ProviderConfig{
		ID:      "ds",
		Kind:    ProviderKindChatCompletions,
		BaseURL: server.URL + "/v1",
		Model:   "deepseek-chat",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetKey("ds", "secret-key"); err != nil {
		t.Fatal(err)
	}
	specs, err := svc.DiscoverModelSpecs("ds")
	if err != nil {
		t.Fatalf("DiscoverModelSpecs: %v", err)
	}
	if len(specs) != 1 || specs[0].ID != "deepseek-chat" || specs[0].ContextWindow != 65536 || specs[0].MaxOutput != 8192 {
		t.Fatalf("specs = %+v", specs)
	}
}

func TestModelContextWindowDefault(t *testing.T) {
	models := []ProviderModel{
		{ID: "omitted"},
		{ID: "explicit", ContextWindow: 200000},
	}
	if got := ModelContextWindow(models, "omitted"); got != DefaultContextWindow {
		t.Fatalf("ModelContextWindow(omitted) = %d, want %d", got, DefaultContextWindow)
	}
	if got := ModelContextWindow(models, "explicit"); got != 200000 {
		t.Fatalf("ModelContextWindow(explicit) = %d, want 200000", got)
	}
	if got := ModelContextWindow(models, "unknown"); got != DefaultContextWindow {
		t.Fatalf("ModelContextWindow(unknown) = %d, want %d", got, DefaultContextWindow)
	}
}

func TestResolveModelDefaultAndDeleted(t *testing.T) {
	list := []ProviderInfo{
		{ID: "disabled", Enabled: false, Configured: true, Models: []ProviderModel{{ID: "m0"}}},
		{ID: "unconfigured", Enabled: true, Configured: false, Models: []ProviderModel{{ID: "m-nokey"}}},
		{
			ID: "p1", Enabled: true, Configured: true, Model: "stale-default",
			Models: []ProviderModel{{ID: "first"}, {ID: "second"}},
		},
		{
			ID: "p2", Enabled: true, Configured: true, Model: "third",
			Models: []ProviderModel{{ID: "third"}},
		},
	}

	// Empty preferred resolves to first valid configured provider/model even if p.Model is stale.
	pid, mid, err := ResolveModel(list, "", "", "")
	if err != nil || pid != "p1" || mid != "first" {
		t.Fatalf("empty preferred -> (%q, %q, %v), want (p1, first, nil)", pid, mid, err)
	}

	// Deleted global default falls back to first valid configured model.
	pid, mid, err = ResolveModel(list, "p1\x00deleted", "", "")
	if err != nil || pid != "p1" || mid != "first" {
		t.Fatalf("deleted preferred -> (%q, %q, %v), want (p1, first, nil)", pid, mid, err)
	}

	// Valid slash-formatted preferred also resolves cleanly.
	pid, mid, err = ResolveModel(list, "p2/third", "", "")
	if err != nil || pid != "p2" || mid != "third" {
		t.Fatalf("slash preferred -> (%q, %q, %v), want (p2, third, nil)", pid, mid, err)
	}

	// Explicit deleted model override must fail validation.
	if _, _, err := ResolveModel(list, "p1\x00first", "p1", "deleted"); err == nil {
		t.Fatal("expected deleted explicit model override to fail")
	}
	// Disabled or unconfigured explicit provider must fail validation.
	if _, _, err := ResolveModel(list, "", "disabled", ""); err == nil {
		t.Fatal("expected disabled explicit provider to fail")
	}
	if _, _, err := ResolveModel(list, "", "unconfigured", "m-nokey"); err == nil {
		t.Fatal("expected unconfigured explicit provider to fail")
	}
}

func TestProviderServiceReorderAndModelOrderPersistence(t *testing.T) {
	store := &memStateStore{}
	secrets := &memSecretStore{keys: map[string]string{}}
	svc := NewProviderService(store, secrets, nil)

	for _, cfg := range []ProviderConfig{
		{
			ID:      "alpha",
			Name:    "Alpha",
			Kind:    ProviderKindChatCompletions,
			BaseURL: "https://alpha.example.com/v1",
			Enabled: true,
			Models:  []ProviderModel{{ID: "m-z"}, {ID: "m-a"}, {ID: "m-m"}},
		},
		{
			ID:      "beta",
			Name:    "Beta",
			Kind:    ProviderKindChatCompletions,
			BaseURL: "https://beta.example.com/v1",
			Enabled: true,
			Models:  []ProviderModel{{ID: "b-1"}},
		},
		{
			ID:      "gamma",
			Name:    "Gamma",
			Kind:    ProviderKindChatCompletions,
			BaseURL: "https://gamma.example.com/v1",
			Enabled: true,
			Models:  []ProviderModel{{ID: "g-2"}, {ID: "g-1"}},
		},
	} {
		if _, err := svc.Upsert(cfg); err != nil {
			t.Fatal(err)
		}
		if err := svc.SetKey(cfg.ID, "sk-test"); err != nil {
			t.Fatal(err)
		}
	}

	if err := svc.Reorder([]string{"gamma", "alpha", "beta"}); err != nil {
		t.Fatalf("Reorder failed: %v", err)
	}

	// Reload via a fresh service instance to verify persistence.
	reloaded := NewProviderService(store, secrets, nil)
	list, err := reloaded.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].ID != "gamma" || list[1].ID != "alpha" || list[2].ID != "beta" {
		t.Fatalf("unexpected provider order after reload: %+v", list)
	}
	if len(list[0].Models) != 2 || list[0].Models[0].ID != "g-2" || list[0].Models[1].ID != "g-1" {
		t.Fatalf("gamma model order was re-sorted or lost: %+v", list[0].Models)
	}
	if len(list[1].Models) != 3 || list[1].Models[0].ID != "m-z" || list[1].Models[1].ID != "m-a" || list[1].Models[2].ID != "m-m" {
		t.Fatalf("alpha model order was re-sorted or lost: %+v", list[1].Models)
	}

	// Reordering models inside alpha via Upsert must preserve alpha's provider rank and new model order.
	if _, err := reloaded.Upsert(ProviderConfig{
		ID:      "alpha",
		Name:    "Alpha",
		Kind:    ProviderKindChatCompletions,
		BaseURL: "https://alpha.example.com/v1",
		Enabled: true,
		Models:  []ProviderModel{{ID: "m-a"}, {ID: "m-m"}, {ID: "m-z"}},
	}); err != nil {
		t.Fatal(err)
	}
	list2, err := NewProviderService(store, secrets, nil).List()
	if err != nil {
		t.Fatal(err)
	}
	if list2[0].ID != "gamma" || list2[1].ID != "alpha" || list2[2].ID != "beta" {
		t.Fatalf("Upsert lost provider rank: %+v", list2)
	}
	if list2[1].Model != "m-a" || len(list2[1].Models) != 3 || list2[1].Models[0].ID != "m-a" || list2[1].Models[1].ID != "m-m" || list2[1].Models[2].ID != "m-z" {
		t.Fatalf("alpha reordered models not preserved: %+v", list2[1])
	}
}

func TestOptionalProviderNameAndProtocolInference(t *testing.T) {
	store := &memStateStore{}
	secrets := &memSecretStore{keys: map[string]string{}}
	svc := NewProviderService(store, secrets, nil)

	// Blank / whitespace Name defaults to ID on create and update.
	created, err := svc.Upsert(ProviderConfig{
		ID:      "my-relay",
		Name:    "   ",
		BaseURL: "https://relay.example.com/v1",
		Model:   "m1",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("Upsert blank name: %v", err)
	}
	if created.Name != "my-relay" || created.Kind != ProviderKindCustom || !created.IsAPIKey() || created.IsOAuth() {
		t.Fatalf("created = %+v", created)
	}

	// Update with custom name, then update again with empty name -> falls back to ID.
	if _, err := svc.Upsert(ProviderConfig{
		ID:      "my-relay",
		Name:    "My Relay",
		BaseURL: "https://relay.example.com/v1",
		Model:   "m1",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := svc.Upsert(ProviderConfig{
		ID:      "my-relay",
		Name:    "\t ",
		BaseURL: "https://relay.example.com/v1",
		Model:   "m1",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("Upsert cleared name: %v", err)
	}
	if updated.Name != "my-relay" {
		t.Fatalf("updated.Name = %q, want my-relay", updated.Name)
	}

	// Auto-inferred protocol from BaseURL & AuthMode.
	cases := []struct {
		name      string
		cfg       ProviderConfig
		wantKind  string
		wantOAuth bool
	}{
		{
			name:     "anthropic-host",
			cfg:      ProviderConfig{ID: "anth", BaseURL: "https://api.anthropic.com/v1"},
			wantKind: ProviderKindMessages,
		},
		{
			name:     "messages-path",
			cfg:      ProviderConfig{ID: "anth-proxy", BaseURL: "https://proxy.example.com/v1/messages"},
			wantKind: ProviderKindMessages,
		},
		{
			name:     "responses-path",
			cfg:      ProviderConfig{ID: "resp-proxy", BaseURL: "https://proxy.example.com/v1/responses"},
			wantKind: ProviderKindResponses,
		},
		{
			name:     "openai-host",
			cfg:      ProviderConfig{ID: "oai", BaseURL: "https://api.openai.com/v1"},
			wantKind: ProviderKindChatCompletions,
		},
		{
			name:     "deepseek-host",
			cfg:      ProviderConfig{ID: "ds", BaseURL: "https://api.deepseek.com/v1"},
			wantKind: ProviderKindChatCompletions,
		},
		{
			name:     "explicit-saved-kind-preserved",
			cfg:      ProviderConfig{ID: "explicit", Kind: ProviderKindMessages, BaseURL: "https://api.openai.com/v1"},
			wantKind: ProviderKindMessages,
		},
		{
			name:      "codex-oauth",
			cfg:       ProviderConfig{ID: "codex-p", AuthMode: AuthModeOAuthCodex},
			wantKind:  ProviderKindCodexOAuth,
			wantOAuth: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := InferProviderKind(tc.cfg); got != tc.wantKind {
				t.Fatalf("InferProviderKind(%+v) = %q, want %q", tc.cfg, got, tc.wantKind)
			}
			info, err := svc.Upsert(tc.cfg)
			if err != nil {
				t.Fatalf("Upsert: %v", err)
			}
			if info.Kind != tc.wantKind || info.Name != tc.cfg.ID || info.IsOAuth() != tc.wantOAuth || info.IsAPIKey() == tc.wantOAuth {
				t.Fatalf("info = %+v, want kind=%q oauth=%v", info, tc.wantKind, tc.wantOAuth)
			}
		})
	}

	// Legacy saved copilot provider entries are gracefully ignored without panic or error.
	legacyState := &memStateStore{state: State{Settings: map[string]any{
		"providers": []any{
			map[string]any{"id": "legacy-copilot", "kind": "github-copilot", "authMode": "oauth_copilot", "enabled": true},
			map[string]any{"id": "kept-openai", "kind": ProviderKindChatCompletions, "baseUrl": "https://api.openai.com/v1", "model": "gpt-4o", "enabled": true},
		},
	}}}
	legacySvc := NewProviderService(legacyState, &memSecretStore{keys: map[string]string{}}, nil)
	list, err := legacySvc.List()
	if err != nil {
		t.Fatalf("List with legacy copilot provider: %v", err)
	}
	if len(list) != 1 || list[0].ID != "kept-openai" {
		t.Fatalf("expected legacy copilot provider filtered out, got %+v", list)
	}
}

func TestRemoveOAuthAccountInvalidatesPendingUpdates(t *testing.T) {
	const id = "codex-a"
	state := &memStateStore{state: State{Settings: map[string]any{DefaultModelSetting: id + "\x00shared"}}}
	vault := &memSecretStore{keys: map[string]string{codexOAuthSecretKey(id): "fixture", codexOAuthSecretKey("codex-b"): "keep"}}
	svc := NewProviderService(state, vault, nil)
	svc.ensureOAuthProviderInState(id, AuthModeOAuthCodex)
	version := svc.accountVersion(id)
	removed, err := svc.Remove(id)
	if err != nil || !removed {
		t.Fatalf("remove=%v error=%v", removed, err)
	}
	if err := svc.withAccountVersion(id, version, func() error { t.Fatal("stale update ran"); return nil }); err == nil {
		t.Fatal("stale update accepted")
	}
	cfg, _ := state.Load()
	if cfg.Settings[DefaultModelSetting] != "" || len(ProviderConfigsFromState(cfg)) != 0 {
		t.Fatal("deleted account retained in settings")
	}
	if deleted, _ := vault.Lookup(codexOAuthSecretKey(id)); deleted != "" {
		t.Fatal("deleted credential retained")
	}
	if kept, _ := vault.Lookup(codexOAuthSecretKey("codex-b")); kept != "keep" {
		t.Fatal("unrelated credential modified")
	}
}

func TestProviderImageModelsPersistenceAndSelection(t *testing.T) {
	state := &memStateStore{state: State{Settings: map[string]any{
		DefaultImageModelSetting: "p2\x00flux-pro",
	}}}
	vault := &memSecretStore{keys: map[string]string{"p1": "k1", "p2": "k2"}}
	svc := NewProviderService(state, vault, nil)

	if _, err := svc.Upsert(ProviderConfig{
		ID:          "p1",
		Kind:        ProviderKindChatCompletions,
		BaseURL:     "https://api.example.com/v1",
		Models:      []ProviderModel{{ID: "gpt-5"}},
		ImageModels: []string{"gpt-image-1", "gpt-image-1", "dall-e-3"},
		Enabled:     true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Upsert(ProviderConfig{
		ID:          "p2",
		Kind:        ProviderKindChatCompletions,
		BaseURL:     "https://img.example.com/v1",
		Models:      []ProviderModel{{ID: "chat-only"}},
		ImageModels: []string{"flux-pro"},
		Enabled:     true,
	}); err != nil {
		t.Fatal(err)
	}

	list, err := svc.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list[0].ImageModels) != 2 || list[0].ImageModels[0] != "gpt-image-1" {
		t.Fatalf("expected deduplicated ImageModels persisted, got %+v", list[0].ImageModels)
	}

	// DefaultImageModelSetting wins when enabled & configured.
	pid, mod := pickImageProviderAndModelWithDefault(list, "p2\x00flux-pro", "", "")
	if pid != "p2" || mod != "flux-pro" {
		t.Fatalf("got (%q, %q), want (p2, flux-pro)", pid, mod)
	}
	// When no default setting, explicit ImageModels on first provider wins.
	pid, mod = pickImageProviderAndModelWithDefault(list, "", "", "")
	if pid != "p1" || mod != "gpt-image-1" {
		t.Fatalf("got (%q, %q), want (p1, gpt-image-1)", pid, mod)
	}
	// Explicit model declared in ImageModels selects its owning provider.
	pid, mod = pickImageProviderAndModelWithDefault(list, "", "", "dall-e-3")
	if pid != "p1" || mod != "dall-e-3" {
		t.Fatalf("got (%q, %q), want (p1, dall-e-3)", pid, mod)
	}

	// Hallucinated/unconfigured wantedModel MUST NOT overwrite DefaultImageModelSetting or ImageModels[0].
	pid, mod = pickImageProviderAndModelWithDefault(list, "p2\x00flux-pro", "", "nonexistent-model-xyz")
	if pid != "p2" || mod != "flux-pro" {
		t.Fatalf("hallucinated model overwrote default: got (%q, %q), want (p2, flux-pro)", pid, mod)
	}
	pid, mod = pickImageProviderAndModelWithDefault(list, "", "", "nonexistent-model-xyz")
	if pid != "p1" || mod != "gpt-image-1" {
		t.Fatalf("hallucinated model overwrote ImageModels[0]: got (%q, %q), want (p1, gpt-image-1)", pid, mod)
	}

	// Hallucinated wantedProvider (chat-only without image capability) falls through to default image provider.
	chatOnly := ProviderInfo{
		ID:         "chat-only-prov",
		Enabled:    true,
		Configured: true,
		Models:     []ProviderModel{{ID: "claude-sonnet-4"}},
	}
	withChatOnly := append([]ProviderInfo{chatOnly}, list...)
	pid, mod = pickImageProviderAndModelWithDefault(withChatOnly, "p2\x00flux-pro", "chat-only-prov", "nonexistent")
	if pid != "p2" || mod != "flux-pro" {
		t.Fatalf("chat-only wantedProvider should fall through: got (%q, %q), want (p2, flux-pro)", pid, mod)
	}

	// ImageGenSummary reflects default and available models live.
	summary := svc.ImageGenSummary()
	if !strings.Contains(summary, "default: flux-pro (provider: p2)") || !strings.Contains(summary, "gpt-image-1") {
		t.Fatalf("unexpected ImageGenSummary: %q", summary)
	}

	// Removing default image provider clears DefaultImageModelSetting.
	removed, err := svc.Remove("p2")
	if err != nil || !removed {
		t.Fatalf("Remove(p2) failed: removed=%v err=%v", removed, err)
	}
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Settings[DefaultImageModelSetting].(string); got != "" {
		t.Fatalf("expected DefaultImageModelSetting cleared after Remove(p2), got %q", got)
	}
}

func TestLooksLikeImageGenModelFamilies(t *testing.T) {
	positives := []string{
		"gpt-image-1", "dall-e-3", "imagen-3.0-generate-002", "gemini-2.5-flash-image",
		"flux-pro", "seedream-3.0", "kolors-v1", "wanx-v1", "cogview-4",
		"recraft-v3", "ideogram-v2", "hidream-i1", "jimeng-3.0", "midjourney-v6",
		"aurora", "nano-banana", "playground-v2.5", "hunyuan-dit", "pixart-sigma", "janus-pro-7b",
	}
	for _, m := range positives {
		if !LooksLikeImageGenModel(m) {
			t.Errorf("expected LooksLikeImageGenModel(%q) == true", m)
		}
	}
	negatives := []string{"gpt-5", "claude-sonnet-4", "deepseek-chat", "qwen3-coder"}
	for _, m := range negatives {
		if LooksLikeImageGenModel(m) {
			t.Errorf("expected LooksLikeImageGenModel(%q) == false", m)
		}
	}
}

func TestImageOnlyProviderProbeSucceeds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Fatalf("expected /v1/models discovery for image-only provider, got %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"flux-pro","capabilities":{"type":"image"}}]}`))
	}))
	defer srv.Close()

	state := &memStateStore{state: State{Settings: map[string]any{}}}
	vault := &memSecretStore{keys: map[string]string{"img-only": "secret-k"}}
	svc := NewProviderService(state, vault, srv.Client())

	if _, err := svc.Upsert(ProviderConfig{
		ID:          "img-only",
		Kind:        ProviderKindChatCompletions,
		BaseURL:     srv.URL + "/v1",
		ImageModels: []string{"flux-pro"},
		Enabled:     true,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Test("img-only")
	if err != nil || !res.OK {
		t.Fatalf("expected image-only provider Test OK, got err=%v error=%s", err, res.Error)
	}
}
