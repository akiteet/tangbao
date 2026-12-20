package transport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tangbao/agent/dialect"
)

func makeTestJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return hdr + "." + payload + ".signature"
}

func TestParseCodexJWTClaims(t *testing.T) {
	exp := time.Date(2027, 3, 15, 10, 0, 0, 0, time.UTC)
	jwt := makeTestJWT(t, map[string]any{
		"exp": float64(exp.Unix()),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_codex_123",
		},
		"https://api.openai.com/profile": map[string]any{
			"email": "dev@example.com",
		},
	})
	got := ParseCodexJWTClaims(jwt)
	if got.AccountID != "acct_codex_123" {
		t.Fatalf("AccountID = %q, want acct_codex_123", got.AccountID)
	}
	if got.Email != "dev@example.com" {
		t.Fatalf("Email = %q, want dev@example.com", got.Email)
	}
	if !got.ExpiresAt.Equal(exp) {
		t.Fatalf("ExpiresAt = %v, want %v", got.ExpiresAt, exp)
	}
	if id := ExtractCodexAccountID(jwt); id != "acct_codex_123" {
		t.Fatalf("ExtractCodexAccountID = %q", id)
	}
	if bad := ParseCodexJWTClaims("not-a-jwt"); bad.AccountID != "" || bad.Email != "" || !bad.ExpiresAt.IsZero() {
		t.Fatalf("unexpected claims for invalid token: %+v", bad)
	}

	// Name and plan_type extraction fallback from profile/auth claims.
	richJWT := makeTestJWT(t, map[string]any{
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_rich",
			"chatgpt_plan_type":  "plus",
		},
		"https://api.openai.com/profile": map[string]any{
			"name": "Alice Developer",
		},
	})
	rich := ParseCodexJWTClaims(richJWT)
	if rich.AccountID != "acct_rich" || rich.PlanType != "plus" || rich.Name != "Alice Developer" {
		t.Fatalf("rich claims = %+v", rich)
	}
}

func TestParseModelSpecsReasoningEfforts(t *testing.T) {
	t.Run("codex supported_reasoning_levels object and string arrays", func(t *testing.T) {
		raw := []byte(`{
			"models": [
				{
					"slug": "gpt-5.3-codex",
					"visibility": "list",
					"supported_in_api": true,
					"supported_reasoning_levels": [
						{"effort": "high", "description": "deep"},
						{"effort": "low"},
						{"effort": "xhigh"}
					]
				},
				{
					"slug": "custom-str-efforts",
					"visibility": "list",
					"supported_in_api": true,
					"supported_effort_levels": ["medium", "minimal"]
				}
			]
		}`)
		specs, err := parseModelSpecs(raw)
		if err != nil {
			t.Fatalf("parseModelSpecs: %v", err)
		}
		if len(specs) != 2 {
			t.Fatalf("len(specs) = %d, want 2", len(specs))
		}
		want0 := []string{"low", "high", "xhigh"}
		if strings.Join(specs[0].ReasoningEfforts, ",") != strings.Join(want0, ",") {
			t.Fatalf("specs[0].ReasoningEfforts = %v, want %v", specs[0].ReasoningEfforts, want0)
		}
		want1 := []string{"minimal", "medium"}
		if strings.Join(specs[1].ReasoningEfforts, ",") != strings.Join(want1, ",") {
			t.Fatalf("specs[1].ReasoningEfforts = %v, want %v", specs[1].ReasoningEfforts, want1)
		}
	})

	t.Run("openai data capabilities.supports.reasoning_effort", func(t *testing.T) {
		raw := []byte(`{
			"data": [
				{
					"id": "claude-opus-4-6",
					"capabilities": {
						"type": "chat",
						"supports": {
							"vision": true,
							"reasoning_effort": ["max", "low", "medium", "high"]
						}
					}
				}
			]
		}`)
		specs, err := parseModelSpecs(raw)
		if err != nil {
			t.Fatalf("parseModelSpecs: %v", err)
		}
		want := []string{"low", "medium", "high", "max"}
		if len(specs) != 1 || strings.Join(specs[0].ReasoningEfforts, ",") != strings.Join(want, ",") {
			t.Fatalf("specs = %+v, want %v", specs, want)
		}
	})
}

func TestCodexOAuthStreamProbeAndModelSpecs(t *testing.T) {
	accessToken := makeTestJWT(t, map[string]any{
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_from_jwt",
		},
	})

	t.Run("stream injects headers and codex body fields", func(t *testing.T) {
		var gotAuth, gotAccount, gotBeta, gotOriginator, gotPath string
		var gotPayload map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotAccount = r.Header.Get("ChatGPT-Account-ID")
			gotBeta = r.Header.Get("OpenAI-Beta")
			gotOriginator = r.Header.Get("originator")
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\n")
		}))
		defer server.Close()

		cfg := Config{Kind: "codex-oauth", BaseURL: server.URL, Key: accessToken, Client: server.Client()}
		req := dialect.Request{
			Model:    "gpt-5.3-codex",
			Messages: []dialect.Message{{Role: "user", Content: "hi"}},
		}
		var text strings.Builder
		err := cfg.Stream(context.Background(), req, "medium", 8192, func(ev dialect.Event) error {
			if ev.Kind == dialect.KindText {
				text.WriteString(ev.Text)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		if text.String() != "ok" {
			t.Fatalf("text = %q, want ok", text.String())
		}
		if gotPath != "/v1/responses" {
			t.Fatalf("path = %q, want /responses", gotPath)
		}
		if gotAuth != "Bearer "+accessToken {
			t.Fatalf("Authorization = %q", gotAuth)
		}
		if gotAccount != "acct_from_jwt" {
			t.Fatalf("ChatGPT-Account-ID = %q, want acct_from_jwt", gotAccount)
		}
		if gotBeta != "" || gotOriginator != "codex_cli_rs" {
			t.Fatalf("codex headers beta=%q originator=%q", gotBeta, gotOriginator)
		}
		if gotPayload["store"] != false || gotPayload["stream"] != true {
			t.Fatalf("codex payload flags: %#v", gotPayload)
		}
		tools, ok := gotPayload["tools"].([]any)
		if !ok || len(tools) != 0 || gotPayload["parallel_tool_calls"] != true {
			t.Fatalf("codex tool fields: %#v", gotPayload)
		}
		include, ok := gotPayload["include"].([]any)
		if !ok || len(include) != 1 || include[0] != "reasoning.encrypted_content" {
			t.Fatalf("include = %#v", gotPayload["include"])
		}
		if instr, ok := gotPayload["instructions"].(string); !ok || instr == "" {
			t.Fatalf("missing instructions: %#v", gotPayload)
		}
		if _, hasMax := gotPayload["max_output_tokens"]; hasMax {
			t.Fatalf("codex stream should omit max_output_tokens: %#v", gotPayload)
		}
		if reasoning, ok := gotPayload["reasoning"].(map[string]any); !ok || reasoning["effort"] != "medium" {
			t.Fatalf("reasoning = %#v", gotPayload["reasoning"])
		}
	})

	t.Run("selected account ID works for opaque access token", func(t *testing.T) {
		opaque := "opaque-access-token-xyz"
		var gotAccount string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAccount = r.Header.Get("ChatGPT-Account-ID")
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{}}\n\n")
		}))
		defer server.Close()

		cfg := Config{Kind: "codex-oauth", BaseURL: server.URL, Key: opaque, AccountID: "acct_selected", Client: server.Client()}
		if err := cfg.Probe(context.Background(), "gpt-5.3-codex"); err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if gotAccount != "acct_selected" {
			t.Fatalf("ChatGPT-Account-ID = %q, want acct_selected", gotAccount)
		}
	})

	t.Run("codex slug model list parses client_version filters hidden and sorts by priority", func(t *testing.T) {
		var gotClientVersion, gotOriginator, gotAccount, gotUA string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotClientVersion = r.URL.Query().Get("client_version")
			gotOriginator = r.Header.Get("originator")
			gotAccount = r.Header.Get("ChatGPT-Account-ID")
			gotUA = r.Header.Get("User-Agent")
			if gotClientVersion == "" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"missing client_version"}}`)
				return
			}
			fmt.Fprint(w, `{
				"models": [
					{"slug":"gpt-5.6-sol","visibility":"list","supported_in_api":true,"priority":9,"context_window":272000,"input_modalities":["text","image"]},
					{"slug":"gpt-reserve","visibility":"hide","supported_in_api":true,"priority":4,"context_window":272000},
					{"slug":"gpt-unsupported","visibility":"list","supported_in_api":false,"priority":2,"context_window":272000},
					{"slug":"gpt-6.2-sol","visibility":"list","supported_in_api":true,"priority":1,"context_window":500000,"max_output_tokens":128000,"input_modalities":["text","image"]},
					{"slug":"gpt-text-only","visibility":"list","supported_in_api":true,"priority":3,"context_window":200000,"input_modalities":["text"]}
				]
			}`)
		}))
		defer server.Close()

		cfg := Config{Kind: "codex-oauth", BaseURL: server.URL, Key: "tok", AccountID: "acct_explicit", Client: server.Client()}
		specs, err := cfg.DiscoverModelSpecs(context.Background())
		if err != nil {
			t.Fatalf("DiscoverModelSpecs: %v", err)
		}
		if gotClientVersion != DefaultCodexClientVersion {
			t.Fatalf("client_version = %q, want %q", gotClientVersion, DefaultCodexClientVersion)
		}
		if gotOriginator != "codex_cli_rs" || gotAccount != "acct_explicit" || !strings.HasPrefix(gotUA, "codex_cli_rs/") {
			t.Fatalf("headers originator=%q account=%q ua=%q", gotOriginator, gotAccount, gotUA)
		}
		if len(specs) != 3 {
			t.Fatalf("len(specs) = %d, want 3 (hidden and unsupported filtered): %+v", len(specs), specs)
		}
		if specs[0].ID != "gpt-6.2-sol" || specs[0].ContextWindow != 500000 || specs[0].MaxOutput != 128000 || specs[0].Images == nil || !*specs[0].Images {
			t.Fatalf("specs[0] = %+v", specs[0])
		}
		if specs[1].ID != "gpt-text-only" || specs[1].Images == nil || *specs[1].Images {
			t.Fatalf("specs[1] = %+v", specs[1])
		}
		if specs[2].ID != "gpt-5.6-sol" || specs[2].ContextWindow != 272000 {
			t.Fatalf("specs[2] = %+v", specs[2])
		}
	})
}

func TestExchangeAndRefreshCodexOAuthTokenRedactsSecrets(t *testing.T) {
	t.Run("exchange success", func(t *testing.T) {
		var gotForm map[string]string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			gotForm = map[string]string{
				"grant_type":    r.FormValue("grant_type"),
				"client_id":     r.FormValue("client_id"),
				"code":          r.FormValue("code"),
				"code_verifier": r.FormValue("code_verifier"),
				"redirect_uri":  r.FormValue("redirect_uri"),
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"at_1","refresh_token":"rt_1","id_token":"id_1","expires_in":3600}`)
		}))
		defer server.Close()

		resp, err := ExchangeCodexOAuthCode(context.Background(), server.Client(), server.URL, "cid_1", "code_1", "ver_1", "http://localhost:1455/auth/callback")
		if err != nil {
			t.Fatalf("ExchangeCodexOAuthCode: %v", err)
		}
		if resp.AccessToken != "at_1" || resp.RefreshToken != "rt_1" || resp.IDToken != "id_1" || resp.ExpiresIn != 3600 {
			t.Fatalf("resp = %+v", resp)
		}
		if gotForm["grant_type"] != "authorization_code" || gotForm["client_id"] != "cid_1" || gotForm["code_verifier"] != "ver_1" {
			t.Fatalf("form = %+v", gotForm)
		}
	})

	t.Run("refresh error redacts secret refresh token", func(t *testing.T) {
		const secretRT = "rt-super-secret-refresh-token"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":"invalid_grant","error_description":"rejected refresh token %s"}`, secretRT)
		}))
		defer server.Close()

		_, err := RefreshCodexOAuthToken(context.Background(), server.Client(), server.URL, "cid_1", secretRT)
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), secretRT) {
			t.Fatalf("error leaked refresh token: %v", err)
		}
		if !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "[redacted]") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestCodexTurnStateStoreTrueLRU(t *testing.T) {
	scope := "lru-test-scope"
	hotLookup := "session-hot-lookup"
	hotUpdate := "session-hot-update"

	t.Cleanup(func() {
		ClearCodexTurnState(scope, hotLookup)
		ClearCodexTurnState(scope, hotUpdate)
		for i := 0; i < maxCodexTurnStateEntries+32; i++ {
			ClearCodexTurnState(scope, fmt.Sprintf("session-cold-%d", i))
		}
	})

	RememberCodexTurnState(scope, hotLookup, "state-hot-lookup")
	RememberCodexTurnState(scope, hotUpdate, "state-hot-update-v1")

	// Fill up to capacity (minus the two hot entries).
	for i := 0; i < maxCodexTurnStateEntries-2; i++ {
		RememberCodexTurnState(scope, fmt.Sprintf("session-cold-%d", i), fmt.Sprintf("val-%d", i))
	}

	// Promote hotLookup via Lookup and hotUpdate via Remember update.
	if got := LookupCodexTurnState(scope, hotLookup); got != "state-hot-lookup" {
		t.Fatalf("hotLookup = %q, want state-hot-lookup", got)
	}
	RememberCodexTurnState(scope, hotUpdate, "state-hot-update-v2")

	// Insert 32 more entries so the oldest cold entries must be evicted,
	// while the promoted hot entries must survive.
	for i := maxCodexTurnStateEntries - 2; i < maxCodexTurnStateEntries+30; i++ {
		RememberCodexTurnState(scope, fmt.Sprintf("session-cold-%d", i), fmt.Sprintf("val-%d", i))
	}

	if got := LookupCodexTurnState(scope, hotLookup); got != "state-hot-lookup" {
		t.Fatalf("hotLookup was evicted despite recent lookup, got %q", got)
	}
	if got := LookupCodexTurnState(scope, hotUpdate); got != "state-hot-update-v2" {
		t.Fatalf("hotUpdate was evicted despite recent update, got %q", got)
	}
	if got := LookupCodexTurnState(scope, "session-cold-0"); got != "" {
		t.Fatalf("expected coldest entry session-cold-0 evicted, got %q", got)
	}
}
