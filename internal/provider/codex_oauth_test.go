package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func makeCodexTestJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return hdr + "." + payload + ".sig"
}

func TestCodexDeviceLoginUsesClientFlow(t *testing.T) {
	token := makeCodexTestJWT(t, map[string]any{"email": "member@example.com", "chatgpt_account_id": "account-1"})
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			var input map[string]string
			_ = json.NewDecoder(r.Body).Decode(&input)
			if input["client_id"] != DefaultCodexOAuthClientID {
				t.Error("wrong client")
			}
			fmt.Fprint(w, `{"device_auth_id":"device","usercode":"ABCD-EFGH","interval":"1"}`)
		case "/api/accounts/deviceauth/token":
			var input map[string]string
			_ = json.NewDecoder(r.Body).Decode(&input)
			if input["device_auth_id"] != "device" || input["user_code"] != "ABCD-EFGH" {
				t.Error("wrong device")
			}
			polls++
			if polls == 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprint(w, `{"authorization_code":"grant","code_verifier":"verifier"}`)
		case "/oauth/token":
			_ = r.ParseForm()
			if r.FormValue("code") != "grant" || r.FormValue("code_verifier") != "verifier" ||
				r.FormValue("redirect_uri") != "http://"+r.Host+"/deviceauth/callback" {
				t.Error("invalid exchange")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "refresh_token": "fake-refresh", "expires_in": 3600})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	svc := NewProviderService(&memStateStore{}, &memSecretStore{}, server.Client())
	svc.codexOAuthCfg.issuer = server.URL
	var challenge CodexOAuthStatus
	st, err := svc.StartCodexOAuthLogin(context.Background(), "codex-main", func(pending CodexOAuthStatus) {
		challenge = pending
	})
	if err != nil || !st.Connected || st.LoggingIn || st.AccountID != "account-1" || st.Source != codexSourceDevice ||
		!challenge.LoggingIn || challenge.UserCode != "ABCD-EFGH" || challenge.AuthURL != server.URL+"/codex/device" {
		t.Fatalf("status=%+v challenge=%+v err=%v", st, challenge, err)
	}
	list, err := svc.List()
	if err != nil || len(list) != 1 || list[0].AccountLabel != "member@example.com" || !list[0].Configured {
		t.Fatalf("list=%+v err=%v", list, err)
	}
}

func TestCodexDeviceLoginCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/accounts/deviceauth/usercode" {
			fmt.Fprint(w, `{"device_auth_id":"device","user_code":"ABCD","interval":5}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	svc := NewProviderService(&memStateStore{}, &memSecretStore{}, server.Client())
	svc.codexOAuthCfg.issuer = server.URL
	st, err := svc.StartCodexOAuthLogin(context.Background(), "personal", func(pending CodexOAuthStatus) {
		if !svc.CodexOAuthStatus("personal").LoggingIn {
			t.Fatal("missing pending login")
		}
		svc.CancelCodexOAuthLogin("personal")
	})
	if !errors.Is(err, context.Canceled) || st.LoggingIn || st.Connected {
		t.Fatalf("cancel=%+v, %v", st, err)
	}
}

func TestCodexOAuthAutoRefreshWithMutex(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	expiringJWT := makeCodexTestJWT(t, map[string]any{
		"exp": float64(now.Add(2 * time.Minute).Unix()), // inside 5-minute refresh window
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_refresh",
		},
	})
	freshJWT := makeCodexTestJWT(t, map[string]any{
		"exp": float64(now.Add(2 * time.Hour).Unix()),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_refresh",
		},
	})

	var refreshHits atomic.Int32
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshHits.Add(1)
		time.Sleep(40 * time.Millisecond)
		_ = r.ParseForm()
		if r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") != "rt_old" {
			t.Errorf("unexpected refresh form: %v", r.Form)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  freshJWT,
			"refresh_token": "rt_rotated",
			"expires_in":    7200,
		})
	}))
	defer tokenServer.Close()

	stateStore := &memStateStore{}
	secretStore := &memSecretStore{keys: map[string]string{}}
	svc := NewProviderService(stateStore, secretStore, tokenServer.Client())
	svc.codexOAuthCfg = codexOAuthOverrides{
		tokenURL:      tokenServer.URL,
		codexAuthPath: filepath.Join(t.TempDir(), "missing.json"),
		now:           func() time.Time { return now },
	}
	if _, err := svc.Upsert(ProviderConfig{
		ID:      "codex-refresh",
		Kind:    ProviderKindCodexOAuth,
		Model:   "gpt-5.3-codex",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.saveCodexBundle("codex-refresh", codexOAuthBundle{
		AccessToken:  expiringJWT,
		RefreshToken: "rt_old",
		AccountID:    "acct_refresh",
		Email:        "user@example.com",
		ExpiresAt:    now.Add(2 * time.Minute),
		Source:       "oauth",
	}); err != nil {
		t.Fatal(err)
	}

	// Hammer EngineConfig concurrently: per-provider mutex ensures only 1 refresh call.
	const callers = 6
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, key, err := svc.EngineConfig("codex-refresh")
			if err != nil {
				errs <- err
				return
			}
			if key != freshJWT {
				errs <- fmt.Errorf("got key %q, want refreshed JWT", key)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := refreshHits.Load(); got != 1 {
		t.Fatalf("refreshHits = %d, want 1", got)
	}
	// Verify rotated refresh token persisted.
	raw, _ := secretStore.Lookup(codexOAuthSecretKey("codex-refresh"))
	bundle, ok := decodeCodexBundle(raw)
	if !ok || bundle.RefreshToken != "rt_rotated" || bundle.AccessToken != freshJWT {
		t.Fatalf("persisted bundle = %+v (ok=%v)", bundle, ok)
	}
}

func TestCodexLocalAuthImportAndModelFallback(t *testing.T) {
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	future := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Second)
	accessJWT := makeCodexTestJWT(t, map[string]any{
		"exp": float64(future.Unix()),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_local_cli",
		},
	})
	idJWT := makeCodexTestJWT(t, map[string]any{
		"email": "cli@example.com",
	})
	authBlob, _ := json.Marshal(map[string]any{
		"OPENAI_API_KEY": nil,
		"auth_mode":      "chatgpt",
		"tokens": map[string]any{
			"access_token":  accessJWT,
			"refresh_token": "rt_local_cli",
			"id_token":      idJWT,
			"account_id":    "acct_local_cli",
		},
	})
	if err := os.WriteFile(authPath, authBlob, 0o600); err != nil {
		t.Fatal(err)
	}

	// Mock backend where /models returns 404 (non-standard) and /responses succeeds.
	var probeAccountID, probeAuth string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			http.NotFound(w, r)
		case "/v1/responses":
			probeAccountID = r.Header.Get("ChatGPT-Account-ID")
			probeAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{}}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer backend.Close()

	stateStore := &memStateStore{}
	secretStore := &memSecretStore{keys: map[string]string{}}
	svc := NewProviderService(stateStore, secretStore, backend.Client())
	svc.codexOAuthCfg = codexOAuthOverrides{codexAuthPath: authPath}

	if !svc.HasLocalCodexAuth() {
		t.Fatal("HasLocalCodexAuth() = false, want true")
	}

	if _, err := svc.Upsert(ProviderConfig{
		ID:       "codex-imported",
		Name:     "Codex Imported",
		AuthMode: AuthModeOAuthCodex,
		BaseURL:  backend.URL,
		Model:    "gpt-5.3-codex",
		Enabled:  true,
	}); err != nil {
		t.Fatal(err)
	}

	st, err := svc.ImportLocalCodexAuth("codex-imported")
	if err != nil {
		t.Fatalf("ImportLocalCodexAuth: %v", err)
	}
	if !st.Connected || st.Source != "codex_cli" || st.Email != "cli@example.com" || st.AccountID != "acct_local_cli" || !st.LocalAuthAvailable {
		t.Fatalf("status = %+v", st)
	}

	// Probe sends Authorization + ChatGPT-Account-ID.
	res, err := svc.Test("codex-imported")
	if err != nil || !res.OK {
		t.Fatalf("Test = %+v, err=%v", res, err)
	}
	if probeAuth != "Bearer "+accessJWT || probeAccountID != "acct_local_cli" {
		t.Fatalf("probe headers auth=%q account=%q", probeAuth, probeAccountID)
	}

	// DiscoverModels falls back cleanly to curated DefaultCodexModels on 404.
	models, err := svc.DiscoverModels("codex-imported")
	if err != nil {
		t.Fatalf("DiscoverModels fallback failed: %v", err)
	}
	wantDefaults := DefaultCodexModels()
	if len(models) != len(wantDefaults) || models[0] != wantDefaults[0].ID {
		t.Fatalf("models = %v, want defaults starting with %q", models, wantDefaults[0].ID)
	}

	// A key-only auth file cannot replace a subscription login.
	apiKeyPath := filepath.Join(dir, "auth-apikey.json")
	if err := os.WriteFile(apiKeyPath, []byte(`{"OPENAI_API_KEY":"sk-from-codex-file"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.codexOAuthCfg.codexAuthPath = apiKeyPath
	if st, err := svc.ImportLocalCodexAuth("codex-imported"); err == nil || !st.Connected || st.Source != codexSourceLocalCLI {
		t.Fatalf("API key import must preserve the connected subscription; error=%v", err)
	}
}

func TestSetKeyPreservesExistingOnMaskedPlaceholder(t *testing.T) {
	svc := NewProviderService(&memStateStore{}, &memSecretStore{keys: map[string]string{}}, nil)
	if _, err := svc.Upsert(ProviderConfig{
		ID:      "p-mask",
		Kind:    ProviderKindChatCompletions,
		BaseURL: "https://gateway.example.com/v1",
		Model:   "m",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Rejects placeholder when no key is stored yet.
	if err := svc.SetKey("p-mask", "********"); err == nil {
		t.Fatal("expected error saving masked placeholder with no existing key")
	}
	if err := svc.SetKey("p-mask", "sk-real-secret-value"); err != nil {
		t.Fatal(err)
	}
	// Masked placeholders must NOT overwrite the existing key.
	for _, mask := range []string{"********", "••••••••", "●●●●●●●●", "sk-******"} {
		if err := svc.SetKey("p-mask", mask); err != nil {
			t.Fatalf("SetKey(%q) with existing key failed: %v", mask, err)
		}
		_, key, err := svc.EngineConfig("p-mask")
		if err != nil || key != "sk-real-secret-value" {
			t.Fatalf("masked placeholder %q clobbered key: got %q, err=%v", mask, key, err)
		}
	}
}

func TestCodexOAuthLiveModelDiscoveryAndRefresh(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	accessJWT := makeCodexTestJWT(t, map[string]any{
		"exp": float64(now.Add(2 * time.Hour).Unix()),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_live_models",
		},
	})

	var gotClientVersion string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		gotClientVersion = r.URL.Query().Get("client_version")
		if gotClientVersion == "" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"client_version required"}}`)
			return
		}
		if r.Header.Get("ChatGPT-Account-ID") != "acct_live_models" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{
			"models": [
				{"slug":"gpt-6.2-sol","visibility":"list","supported_in_api":true,"priority":1,"context_window":500000,"input_modalities":["text","image"]},
				{"slug":"gpt-6.2-astra","visibility":"list","supported_in_api":true,"priority":2,"context_window":272000,"input_modalities":["text","image"]},
				{"slug":"gpt-reserve","visibility":"hide","supported_in_api":true,"priority":3,"context_window":272000}
			]
		}`)
	}))
	defer backend.Close()

	stateStore := &memStateStore{}
	secretStore := &memSecretStore{keys: map[string]string{}}
	svc := NewProviderService(stateStore, secretStore, backend.Client())
	svc.codexOAuthCfg = codexOAuthOverrides{now: func() time.Time { return now }}

	// Seed with an outdated model list (like gpt-5.3-codex).
	if _, err := svc.Upsert(ProviderConfig{
		ID:      DefaultCodexProviderID,
		Name:    "OpenAI Codex",
		Kind:    ProviderKindCodexOAuth,
		BaseURL: backend.URL,
		Model:   "gpt-5.3-codex",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.saveCodexBundle(DefaultCodexProviderID, codexOAuthBundle{
		AccessToken: accessJWT,
		AccountID:   "acct_live_models",
		ExpiresAt:   now.Add(2 * time.Hour),
		Source:      "oauth",
	}); err != nil {
		t.Fatal(err)
	}

	info, err := svc.RefreshOAuthModels(DefaultCodexProviderID)
	if err != nil {
		t.Fatalf("RefreshOAuthModels: %v", err)
	}
	if gotClientVersion == "" {
		t.Fatal("expected client_version query parameter on /models request")
	}
	if len(info.Models) != 2 || info.Models[0].ID != "gpt-6.2-sol" || info.Models[1].ID != "gpt-6.2-astra" {
		t.Fatalf("refreshed models = %+v", info.Models)
	}
	if info.Model != "gpt-6.2-sol" {
		t.Fatalf("primary model = %q, want gpt-6.2-sol (outdated model replaced)", info.Model)
	}
	if info.Models[0].ContextWindow != 500000 || info.Models[0].Images == nil || !*info.Models[0].Images {
		t.Fatalf("model[0] metadata = %+v", info.Models[0])
	}

	// If user already picked gpt-6.2-astra, a subsequent refresh preserves it as primary.
	if _, err := svc.Upsert(ProviderConfig{
		ID:      DefaultCodexProviderID,
		Name:    "OpenAI Codex",
		Kind:    ProviderKindCodexOAuth,
		BaseURL: backend.URL,
		Models:  []ProviderModel{{ID: "gpt-6.2-astra"}, {ID: "gpt-6.2-sol"}},
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	info2, err := svc.RefreshOAuthModels(DefaultCodexProviderID)
	if err != nil {
		t.Fatalf("second RefreshOAuthModels: %v", err)
	}
	if info2.Model != "gpt-6.2-astra" || info2.Models[0].ID != "gpt-6.2-astra" {
		t.Fatalf("expected active model gpt-6.2-astra preserved at index 0, got %+v", info2.Models)
	}
}

func TestSharedModelProbeUsesSelectedOAuthAccount(t *testing.T) {
	got := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("ChatGPT-Account-ID")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"codex.rate_limits\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n")
	}))
	defer server.Close()
	svc := NewProviderService(&memStateStore{}, &memSecretStore{}, server.Client())
	for _, id := range []string{"work", "personal"} {
		_, err := svc.Upsert(ProviderConfig{ID: id, Name: "Codex", Kind: ProviderKindCodexOAuth, BaseURL: server.URL, Model: "shared", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		// One identity may belong to more than one ChatGPT workspace. The
		// account supplied with the selected bundle controls request routing.
		err = svc.saveCodexBundle(id, codexOAuthBundle{AccessToken: "same-opaque-token", AccountID: id})
		if err != nil {
			t.Fatal(err)
		}
	}
	list, err := svc.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"personal", "work"} {
		chosen, model, err := ResolveModel(list, id+"\x00shared", "", "")
		if err != nil || chosen != id || model != "shared" {
			t.Fatalf("resolve %s: %s/%s, %v", id, chosen, model, err)
		}
		result, err := svc.Test(chosen)
		if err != nil || !result.OK {
			t.Fatalf("probe %s: %+v, %v", id, result, err)
		}
		if want := <-got; want != chosen {
			t.Fatalf("selected %q, request used account %q", chosen, want)
		}
	}
}

func TestOAuthDisplayNameNormalizationAndCustomNamePreservation(t *testing.T) {
	if got := FormatOAuthDisplayName(ProviderKindCodexOAuth, "", "alice@example.com", "openai-codex-2"); got != "OpenAI Codex (alice@example.com)" {
		t.Fatalf("FormatOAuthDisplayName codex = %q", got)
	}
	if got := FormatOAuthDisplayName(ProviderKindCodexOAuth, "", "", DefaultCodexProviderID); got != "OpenAI Codex" {
		t.Fatalf("FormatOAuthDisplayName unsigned primary = %q", got)
	}

	svc := NewProviderService(&memStateStore{}, &memSecretStore{keys: map[string]string{}}, nil)
	// Pre-create auto-named secondary Codex slot (like Settings UI does before login).
	if _, err := svc.Upsert(ProviderConfig{
		ID:      "openai-codex-2",
		Name:    "OpenAI Codex (openai-codex-2)",
		Kind:    ProviderKindCodexOAuth,
		Model:   "gpt-6.2-sol",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Pre-create a user-customized Codex slot.
	if _, err := svc.Upsert(ProviderConfig{
		ID:      "openai-codex-3",
		Name:    "公司专用 Codex",
		Kind:    ProviderKindCodexOAuth,
		Model:   "gpt-6.2-sol",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Save credentials with real identity.
	tok2 := makeCodexTestJWT(t, map[string]any{"email": "alice@example.com", "chatgpt_account_id": "acct-2"})
	if err := svc.saveCodexBundle("openai-codex-2", codexOAuthBundle{AccessToken: tok2}); err != nil {
		t.Fatal(err)
	}
	tok3 := makeCodexTestJWT(t, map[string]any{"email": "bob@example.com", "chatgpt_account_id": "acct-3"})
	if err := svc.saveCodexBundle("openai-codex-3", codexOAuthBundle{AccessToken: tok3}); err != nil {
		t.Fatal(err)
	}

	list, err := svc.List()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]ProviderInfo{}
	for _, p := range list {
		byID[p.ID] = p
	}
	if got := byID["openai-codex-2"].Name; got != "OpenAI Codex (alice@example.com)" {
		t.Fatalf("auto-named slot should update to email identity, got %q", got)
	}
	if got := byID["openai-codex-3"].Name; got != "公司专用 Codex" {
		t.Fatalf("user-customized name must be preserved, got %q", got)
	}
	if byID["openai-codex-2"].SupportsImageGeneration() {
		t.Fatal("codex-oauth must report SupportsImageGeneration() == false")
	}

	// API-key provider supports image generation.
	apiInfo := ProviderInfo{ID: "openai", Kind: ProviderKindChatCompletions}
	if !apiInfo.SupportsImageGeneration() {
		t.Fatal("chat-completions API-key provider should report SupportsImageGeneration() == true")
	}
}

func TestCodexAndImageFallbackModelOverridesAndGeminiSpoofGuard(t *testing.T) {
	t.Setenv("TANGBAO_CODEX_MODEL", "gpt-6.5-codex")
	models := DefaultCodexModels()
	if len(models) != 1 || models[0].ID != "gpt-6.5-codex" {
		t.Fatalf("DefaultCodexModels with env override = %+v", models)
	}

	// Spoofed URL containing generativelanguage.googleapis.com in path must NOT
	// select the Gemini fallback image model.
	t.Setenv("TANGBAO_GEMINI_IMAGE_MODEL", "gemini-override")
	t.Setenv("TANGBAO_OPENAI_IMAGE_MODEL", "openai-override")
	spoofed := ProviderInfo{
		ID:      "spoof",
		BaseURL: "https://evil.example.com/generativelanguage.googleapis.com/v1",
	}
	if got := resolveImageModelForProvider(spoofed, ""); got != "openai-override" {
		t.Fatalf("spoofed Gemini URL selected %q, want openai-override", got)
	}
	official := ProviderInfo{
		ID:      "official",
		BaseURL: "https://generativelanguage.googleapis.com/v1beta",
	}
	if got := resolveImageModelForProvider(official, ""); got != "gemini-override" {
		t.Fatalf("official Gemini URL selected %q, want gemini-override", got)
	}
}
