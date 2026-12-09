package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func boolPtr(v bool) *bool { return &v }

func TestResolveVisionModel(t *testing.T) {
	list := []ProviderInfo{
		{
			ID:         "p1",
			Enabled:    true,
			Configured: true,
			Models: []ProviderModel{
				{ID: "vision-a", Images: boolPtr(true)},
				{ID: "text-only", Images: boolPtr(false)},
				{ID: "unknown-cap"},
			},
		},
		{
			ID:         "disabled",
			Enabled:    false,
			Configured: true,
			Models:     []ProviderModel{{ID: "vision-off", Images: boolPtr(true)}},
		},
		{
			ID:         "unconfigured",
			Enabled:    true,
			Configured: false,
			Models:     []ProviderModel{{ID: "vision-nokey", Images: boolPtr(true)}},
		},
	}

	// Empty setting never falls back to any model.
	if pid, mid, ok := ResolveVisionModel(list, ""); ok || pid != "" || mid != "" {
		t.Fatalf("empty setting resolved to (%q, %q, %v), want disabled", pid, mid, ok)
	}

	// Valid vision model with NUL separator.
	if pid, mid, ok := ResolveVisionModel(list, "p1\x00vision-a"); !ok || pid != "p1" || mid != "vision-a" {
		t.Fatalf("valid NUL setting = (%q, %q, %v)", pid, mid, ok)
	}

	// Valid vision model with legacy slash separator.
	if pid, mid, ok := ResolveVisionModel(list, "p1/vision-a"); !ok || pid != "p1" || mid != "vision-a" {
		t.Fatalf("valid slash setting = (%q, %q, %v)", pid, mid, ok)
	}

	// Text-only, unknown-capability, disabled, unconfigured, and missing models are rejected.
	for _, bad := range []string{
		"p1\x00text-only",
		"p1\x00unknown-cap",
		"p1\x00missing",
		"disabled\x00vision-off",
		"unconfigured\x00vision-nokey",
		"ghost\x00vision-a",
		"malformed",
	} {
		if pid, mid, ok := ResolveVisionModel(list, bad); ok {
			t.Fatalf("setting %q unexpectedly resolved to (%q, %q)", bad, pid, mid)
		}
	}
}

func TestProviderServiceRemoveClearsDefaultVisionModelSetting(t *testing.T) {
	store := &memStateStore{
		state: State{
			Settings: map[string]any{
				DefaultVisionModelSetting: "drop\x00gpt-4o",
			},
		},
	}
	secrets := &memSecretStore{}
	svc := NewProviderService(store, secrets, &http.Client{Transport: http.DefaultTransport})

	if _, err := svc.Upsert(ProviderConfig{
		ID: "drop", Kind: ProviderKindChatCompletions, BaseURL: "https://example.invalid/v1", Enabled: true,
		Models: []ProviderModel{{ID: "gpt-4o", Images: boolPtr(true)}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Upsert(ProviderConfig{
		ID: "keep", Kind: ProviderKindChatCompletions, BaseURL: "https://example.invalid/v1", Enabled: true,
		Models: []ProviderModel{{ID: "claude-vision", Images: boolPtr(true)}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetKey("drop", "sk-drop"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetKey("keep", "sk-keep"); err != nil {
		t.Fatal(err)
	}
	if !svc.HasVisionModel() {
		t.Fatal("expected HasVisionModel=true before removing provider")
	}

	// Removing another provider must keep the setting intact.
	if removed, err := svc.Remove("keep"); err != nil || !removed {
		t.Fatalf("Remove(keep) = %v, %v", removed, err)
	}
	st, _ := store.Load()
	if got, _ := st.Settings[DefaultVisionModelSetting].(string); got != "drop\x00gpt-4o" {
		t.Fatalf("DefaultVisionModelSetting after unrelated remove = %q", got)
	}

	// Removing the owning provider clears DefaultVisionModelSetting.
	if removed, err := svc.Remove("drop"); err != nil || !removed {
		t.Fatalf("Remove(drop) = %v, %v", removed, err)
	}
	st, _ = store.Load()
	if got, _ := st.Settings[DefaultVisionModelSetting].(string); got != "" {
		t.Fatalf("DefaultVisionModelSetting survived provider removal: %q", got)
	}
	if svc.HasVisionModel() {
		t.Fatal("expected HasVisionModel=false after owning provider removed")
	}
}

func TestProviderServiceInspectImageDynamicAndProtocols(t *testing.T) {
	var lastAuth, lastAPIKey, lastBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuth = r.Header.Get("Authorization")
		lastAPIKey = r.Header.Get("x-api-key")
		raw, _ := io.ReadAll(r.Body)
		lastBody = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Anthropic sees: HTTP 502\"}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
		default:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OpenAI sees: red button\"}}]}\n\n"+
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer server.Close()

	store := &memStateStore{state: State{Settings: map[string]any{}}}
	secrets := &memSecretStore{}
	svc := NewProviderService(store, secrets, server.Client())

	if _, err := svc.Upsert(ProviderConfig{
		ID: "openai-v", Kind: ProviderKindChatCompletions, BaseURL: server.URL + "/v1", Enabled: true,
		Models: []ProviderModel{{ID: "gpt-4o", Images: boolPtr(true)}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetKey("openai-v", "sk-openai-vision"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Upsert(ProviderConfig{
		ID: "claude-v", Kind: ProviderKindMessages, BaseURL: server.URL, Enabled: true,
		Models: []ProviderModel{{ID: "claude-sonnet-4", Images: boolPtr(true)}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetKey("claude-v", "sk-claude-vision"); err != nil {
		t.Fatal(err)
	}

	const sampleURI = "data:image/png;base64,iVBORw0KGgo="

	// Unconfigured by default -> actionable error.
	if _, err := svc.InspectImage(context.Background(), nil, VisionInspectRequest{ImageDataURI: sampleURI}); err == nil || !strings.Contains(err.Error(), "视觉模型") {
		t.Fatalf("expected unconfigured vision error, got %v", err)
	}

	// Dynamically select openai-v without restarting service.
	_ = store.Update(func(st *State) error {
		st.Settings[DefaultVisionModelSetting] = "openai-v\x00gpt-4o"
		return nil
	})
	res, err := svc.InspectImage(context.Background(), nil, VisionInspectRequest{
		ImageDataURI: sampleURI,
		Question:     "What color is the button?",
	})
	if err != nil {
		t.Fatalf("InspectImage(chat-completions): %v", err)
	}
	if res.Observation != "OpenAI sees: red button" || res.Provider != "openai-v" || res.Model != "gpt-4o" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if lastAuth != "Bearer sk-openai-vision" || !strings.Contains(lastBody, sampleURI) || !strings.Contains(lastBody, "What color is the button?") {
		t.Fatalf("unexpected chat-completions request: auth=%q body=%s", lastAuth, lastBody)
	}

	// Switch live to messages protocol provider without restart.
	_ = store.Update(func(st *State) error {
		st.Settings[DefaultVisionModelSetting] = "claude-v\x00claude-sonnet-4"
		return nil
	})
	res, err = svc.InspectImage(context.Background(), nil, VisionInspectRequest{ImageDataURI: sampleURI})
	if err != nil {
		t.Fatalf("InspectImage(messages): %v", err)
	}
	if res.Observation != "Anthropic sees: HTTP 502" || res.Provider != "claude-v" || res.Model != "claude-sonnet-4" {
		t.Fatalf("unexpected messages result: %+v", res)
	}
	if lastAPIKey != "sk-claude-vision" || !strings.Contains(lastBody, "iVBORw0KGgo=") {
		t.Fatalf("unexpected messages request: key=%q body=%s", lastAPIKey, lastBody)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(lastBody), &decoded); err != nil {
		t.Fatalf("request body not valid JSON: %v", err)
	}
}
