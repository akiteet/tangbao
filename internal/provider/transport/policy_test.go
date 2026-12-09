package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tangbao/agent/dialect"
)

func TestProviderTransportRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		status, failures, wantRequests int
		wantError bool
	}{
		{name: "rate-limit-recovery", status: 429, failures: 1, wantRequests: 2},
		{name: "server-error-recovery", status: 503, failures: 1, wantRequests: 2},
		{name: "rate-limit-exhausted", status: 429, failures: 4, wantRequests: 4, wantError: true},
		{name: "unauthorized-no-retry", status: 401, failures: 4, wantRequests: 1, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if int(requests.Add(1)) <= tc.failures {
					http.Error(w, "try later", tc.status)
					return
				}
				w.Header().Set("Content-Type","text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()
			config := Config{BaseURL: server.URL, Client: server.Client()}
			request := dialect.Request{Model: "m", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}
			var text strings.Builder
			err := config.Stream(context.Background(), request, "", 0, func(event dialect.Event) error {
				if event.Kind == dialect.KindText { text.WriteString(event.Text) }
				return nil
			})
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", tc.status)) {
					t.Fatalf("error = %v, want HTTP %d", err, tc.status)
				}
			} else if err != nil || text.String() != "recovered" {
				t.Fatalf("text = %q, error = %v", text.String(), err)
			}
			if got := int(requests.Load()); got != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", got, tc.wantRequests)
			}
		})
	}
}

func TestProviderTransportErrorRedactionAndLimit(t *testing.T) {
	const key = "configured-key"
	const body = `{"message":"upstream rejected configured-key","api_key":"other-key","authorization":"Bearer bearer-key","token":"other-token","secret":"other-secret"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, body, strings.Repeat("x", 4096), "outside-summary")
	}))
	defer server.Close()
	config := Config{BaseURL: server.URL, Key: key, Client: server.Client()}
	request := dialect.Request{Model: "m", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}
	err := config.Stream(context.Background(), request, "", 0, func(dialect.Event) error { return nil })
	if err == nil { t.Fatal("expected HTTP error") }
	summary := err.Error()
	if !strings.Contains(summary, "HTTP 401") || !strings.Contains(summary, "upstream rejected [redacted]") {
		t.Fatalf("missing status or useful redacted summary: %s", summary)
	}
	for _, secret := range []string{key, "other-key", "bearer-key", "other-token", "other-secret", "outside-summary"} {
		if strings.Contains(summary, secret) { t.Fatalf("error leaked %q", secret) }
	}
}

func TestProviderTransportOutputBudget(t *testing.T) {
	for _, tc := range []struct {
		name, kind, effort, field string
		maxTokens, maxOutput, wantTokens, wantBudget int
	}{
		{name: "chat-model-cap", kind: "chat-completions", field: "max_tokens", maxOutput: 256, wantTokens: 256},
		{name: "custom-model-cap", kind: "custom", field: "max_tokens", maxOutput: 256, wantTokens: 256},
		{name: "responses-model-cap", kind: "responses", field: "max_output_tokens", maxOutput: 256, wantTokens: 256},
		{name: "messages-model-cap", kind: "messages", field: "max_tokens", maxOutput: 256, wantTokens: 256},
		{name: "chat-large-max-output", kind: "chat-completions", field: "max_tokens", maxOutput: 32768, wantTokens: 32768},
		{name: "messages-large-max-output", kind: "messages", field: "max_tokens", maxOutput: 65536, wantTokens: 65536},
		{name: "responses-large-max-output", kind: "responses", field: "max_output_tokens", maxOutput: 32768, wantTokens: 32768},
		{name: "thinking-capped-too-small-for-min-body", kind: "messages", effort: "high", field: "max_tokens", maxTokens: 64, maxOutput: 256, wantTokens: 256, wantBudget: 0},
		{name: "thinking-room-required", kind: "messages", effort: "high", field: "max_tokens", maxTokens: 64, wantTokens: 24576, wantBudget: 8192},
		{name: "thinking-messages-16k-cap", kind: "messages", effort: "high", field: "max_tokens", maxOutput: 16384, wantTokens: 16384, wantBudget: 8192},
		{name: "thinking-messages-8k-cap-splits-half", kind: "messages", effort: "high", field: "max_tokens", maxOutput: 8192, wantTokens: 8192, wantBudget: 4096},
		{name: "thinking-messages-2k-cap-min-budget", kind: "messages", effort: "high", field: "max_tokens", maxOutput: 2048, wantTokens: 2048, wantBudget: 1024},
		{name: "no-room-for-thinking", kind: "messages", effort: "high", field: "max_tokens", maxOutput: 1, wantTokens: 1},
		{name: "chat-thinking-raises-max-tokens", kind: "chat-completions", effort: "high", field: "max_tokens", wantTokens: 24576},
		{name: "responses-thinking-raises-max-output-tokens", kind: "responses", effort: "high", field: "max_output_tokens", wantTokens: 24576},
		{name: "chat-thinking-capped-at-32k", kind: "chat-completions", effort: "high", field: "max_tokens", maxTokens: 28672, wantTokens: 32768},
		{name: "messages-max-budget", kind: "messages", effort: "max", field: "max_tokens", maxTokens: 64, wantTokens: 32768, wantBudget: 16384},
		{name: "responses-xhigh-effort", kind: "responses", effort: "xhigh", field: "max_output_tokens", wantTokens: 32768},
		{name: "chat-minimal-effort", kind: "chat-completions", effort: "minimal", field: "max_tokens", wantTokens: 17408},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if got := payload[tc.field]; got != float64(tc.wantTokens) {
					t.Errorf("%s = %v, want %d", tc.field, got, tc.wantTokens)
				}
				if tc.wantBudget > 0 {
					thinking, ok := payload["thinking"].(map[string]any)
					if !ok || thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(tc.wantBudget) {
						t.Errorf("thinking = %v, want enabled budget %d", payload["thinking"], tc.wantBudget)
					}
				} else if _, present := payload["thinking"]; present {
					t.Errorf("unexpected thinking: %v", payload["thinking"])
				}
				w.Header().Set("Content-Type","text/event-stream")
				fmt.Fprint(w, terminalFixture(tc.kind))
			}))
			defer server.Close()
			config := Config{Kind: tc.kind, BaseURL: server.URL, Client: server.Client()}
			request := dialect.Request{Model: "m", MaxTokens: tc.maxTokens, Messages: []dialect.Message{{Role: "user", Content: "hi"}}}
			if err := config.Stream(context.Background(), request, tc.effort, tc.maxOutput, func(dialect.Event) error { return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProviderTransportPathsAndAuth(t *testing.T) {
	for _, tc := range []struct {
		kind, path, authKey, authValue string
	}{
		{kind: "chat-completions", path: "/chat/completions", authKey: "Authorization", authValue: "Bearer secret"},
		{kind: "messages", path: "/messages", authKey: "X-Api-Key", authValue: "secret"},
		{kind: "responses", path: "/responses", authKey: "Authorization", authValue: "Bearer secret"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1"+tc.path {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				if got := r.Header.Get(tc.authKey); got != tc.authValue {
					t.Errorf("%s = %q, want %q", tc.authKey, got, tc.authValue)
				}
				if tc.kind == "messages" && r.Header.Get("Anthropic-Version") != "2023-06-01" {
					t.Errorf("Anthropic-Version = %q", r.Header.Get("Anthropic-Version"))
				}
				w.Header().Set("Content-Type","text/event-stream")
				fmt.Fprint(w, terminalFixture(tc.kind))
			}))
			defer server.Close()
			config := Config{Kind: tc.kind, BaseURL: server.URL+"/v1/", Key: "secret", Client: server.Client()}
			request := dialect.Request{Model: "m", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}
			if err := config.Stream(context.Background(), request, "", 0, func(dialect.Event) error { return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func terminalFixture(kind string) string {
	switch kind {
	case "messages": return "data: {\"type\":\"message_stop\"}\n\n"
	case "responses": return "data: {\"type\":\"response.completed\",\"response\":{}}\n\n"
	default: return "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	}
}

func TestProviderRequestRedactsErrors(t *testing.T) {
 server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
  w.WriteHeader(http.StatusUnauthorized)
  fmt.Fprint(w, `{"error":"private-key"}`)
 }))
 defer server.Close()
 for _, method := range []string{http.MethodGet, http.MethodPost} {
  _, err := (Config{Client:server.Client(), Key:"private-key"}).Request(context.Background(), method, server.URL, map[string]string{"Authorization":"Bearer private-key"}, nil, 1024)
  if err == nil || strings.Contains(err.Error(), "private-key") || !strings.Contains(err.Error(), "401") { t.Fatalf("%s: %v", method, err) }
 }
}
