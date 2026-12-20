package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"tangbao/agent/dialect"
)

func TestProviderTransportStreamBoundaries(t *testing.T) {
	for _, kind := range []string{"chat-completions", "custom", "messages", "responses"} {
		for _, tc := range []struct {
			name string
			body string
			wantError bool
		}{
			{name: "empty", wantError: true},
			{name: "done-only", body: "data: [DONE]\n\n", wantError: true},
			{name: "comment-only", body: ": keepalive\n\n", wantError: true},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type","text/event-stream")
					fmt.Fprint(w, tc.body)
				}))
				defer server.Close()
				config := Config{Kind: kind, BaseURL: server.URL, Client: server.Client()}
				request := dialect.Request{Model: "m", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}
				err := config.Stream(context.Background(), request, "", 0, func(dialect.Event) error { return nil })
				if tc.wantError {
					if err == nil {
						t.Fatalf("unterminated response error = %v, want error", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestProviderTransportContentWithoutDone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type","text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
	}))
	defer server.Close()
	config := Config{Kind: "chat-completions", BaseURL: server.URL, Client: server.Client()}
	request := dialect.Request{Model: "m", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}
	var text strings.Builder
	if err := config.Stream(context.Background(), request, "", 0, func(event dialect.Event) error {
		if event.Kind == dialect.KindText { text.WriteString(event.Text) }
		return nil
	}); err == nil {
		t.Fatal("expected error for stream without terminal marker")
	}
	if text.String() != "hello" {
		t.Fatalf("streamed text = %q, want hello", text.String())
	}
	callbackErr := errors.New("consumer stopped")
	if err := config.Stream(context.Background(), request, "", 0, func(dialect.Event) error { return callbackErr }); !errors.Is(err, callbackErr) {
		t.Fatalf("callback error = %v, want %v", err, callbackErr)
	}
}

func TestProviderTransportPromptCacheKeyRouting(t *testing.T) {
	cases := []struct {
		name    string
		kind    string
		baseURL string
		wantKey bool
	}{
		{name: "openai-chat", kind: "chat-completions", baseURL: "https://api.openai.com/v1", wantKey: true},
		{name: "azure-openai-chat", kind: "chat-completions", baseURL: "https://my-res.openai.azure.com/openai", wantKey: true},
		{name: "third-party-chat", kind: "chat-completions", baseURL: "https://relay.example.com/v1", wantKey: false},
		{name: "responses-any-host", kind: "responses", baseURL: "https://relay.example.com/v1", wantKey: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPayload map[string]any
			rt := rtFunc(func(r *http.Request) (*http.Response, error) {
				if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
					t.Fatal(err)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(terminalFixture(tc.kind))),
				}, nil
			})
			cfg := Config{Kind: tc.kind, BaseURL: tc.baseURL, Key: "k", Client: &http.Client{Transport: rt}}
			req := dialect.Request{
				Model:    "m",
				CacheKey: "sess-key-1",
				Messages: []dialect.Message{{Role: "user", Content: "hi"}},
			}
			if err := cfg.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil }); err != nil {
				t.Fatal(err)
			}
			val, present := gotPayload["prompt_cache_key"]
			if tc.wantKey && (!present || val != "sess-key-1") {
				t.Fatalf("prompt_cache_key = %v (present=%v), want sess-key-1", val, present)
			}
			if !tc.wantKey && present {
				t.Fatalf("unexpected prompt_cache_key on non-OpenAI host: %v", val)
			}
		})
	}
}

func TestProviderTransportHTTP400CacheFallback(t *testing.T) {
	t.Run("messages-strips-cache-control-once", func(t *testing.T) {
		var attempts atomic.Int32
		var bodies []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(raw))
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"cache_control unsupported"}`)
				return
			}
			w.Header().Set("Content-Type","text/event-stream")
			fmt.Fprint(w, terminalFixture("messages"))
		}))
		defer server.Close()
		cfg := Config{Kind: "messages", BaseURL: server.URL, Client: server.Client()}
		req := dialect.Request{
			Model:    "claude-sonnet",
			System:   "sys",
			Messages: []dialect.Message{{Role: "user", Content: "hi"}},
			Tools:    []dialect.Tool{{Name: "read", Description: "read", Parameters: json.RawMessage(`{"type":"object"}`)}},
		}
		if err := cfg.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil }); err != nil {
			t.Fatalf("expected fallback to succeed, got %v", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		if !strings.Contains(bodies[0], "cache_control") {
			t.Fatalf("first body missing cache_control: %s", bodies[0])
		}
		if strings.Contains(bodies[1], "cache_control") {
			t.Fatalf("fallback body still contains cache_control: %s", bodies[1])
		}
	})

	t.Run("responses-strips-prompt-cache-key-once", func(t *testing.T) {
		var attempts atomic.Int32
		var bodies []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(raw))
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"unknown parameter prompt_cache_key"}`)
				return
			}
			w.Header().Set("Content-Type","text/event-stream")
			fmt.Fprint(w, terminalFixture("responses"))
		}))
		defer server.Close()
		cfg := Config{Kind: "responses", BaseURL: server.URL, Client: server.Client()}
		req := dialect.Request{
			Model:    "gpt-5",
			CacheKey: "sess-400",
			Messages: []dialect.Message{{Role: "user", Content: "hi"}},
		}
		if err := cfg.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil }); err != nil {
			t.Fatalf("expected fallback to succeed, got %v", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		if !strings.Contains(bodies[0], "prompt_cache_key") || strings.Contains(bodies[1], "prompt_cache_key") {
			t.Fatalf("unexpected bodies: first=%s second=%s", bodies[0], bodies[1])
		}
	})

	t.Run("plain-400-without-cache-fields-does-not-retry", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"bad model"}`)
		}))
		defer server.Close()
		cfg := Config{Kind: "chat-completions", BaseURL: server.URL, Client: server.Client()}
		req := dialect.Request{
			Model:    "bad",
			CacheKey: "sess-1",
			Messages: []dialect.Message{{Role: "user", Content: "hi"}},
		}
		err := cfg.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "400") {
			t.Fatalf("err = %v, want HTTP 400", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1", attempts.Load())
		}
	})

	t.Run("messages-repeated-400-stops-after-one-fallback", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"still bad"}`)
		}))
		defer server.Close()
		cfg := Config{Kind: "messages", BaseURL: server.URL, Client: server.Client()}
		req := dialect.Request{
			Model:    "m",
			Messages: []dialect.Message{{Role: "user", Content: "hi"}},
		}
		err := cfg.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "400") {
			t.Fatalf("err = %v, want HTTP 400", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
	})
}

func TestDiscoverModelSpecsAndIDs(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []DiscoveredModel
	}{
		{
			name: "openai-shape",
			body: `{"data":[{"id":"gpt-4o","context_length":128000,"max_output_tokens":16384},{"id":"o3","context_window":200000,"max_completion_tokens":100000}]}`,
			want: []DiscoveredModel{
				{ID: "gpt-4o", ContextWindow: 128000, MaxOutput: 16384},
				{ID: "o3", ContextWindow: 200000, MaxOutput: 100000},
			},
		},
		{
			name: "google-shape",
			body: `{"models":[{"name":"models/gemini-2.5-pro","inputTokenLimit":1048576,"outputTokenLimit":65536},{"name":"models/gemini-flash","input_token_limit":128000,"output_token_limit":8192}]}`,
			want: []DiscoveredModel{
				{ID: "gemini-2.5-pro", ContextWindow: 1048576, MaxOutput: 65536},
				{ID: "gemini-flash", ContextWindow: 128000, MaxOutput: 8192},
			},
		},
		{
			name: "plain-array",
			body: `["model-a","model-b"]`,
			want: []DiscoveredModel{{ID: "model-a"}, {ID: "model-b"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type","text/event-stream")
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			cfg := Config{Kind: "chat-completions", BaseURL: server.URL, Key: "k", Client: server.Client()}
			specs, err := cfg.DiscoverModelSpecs(context.Background())
			if err != nil {
				t.Fatalf("DiscoverModelSpecs: %v", err)
			}
			if len(specs) != len(tc.want) {
				t.Fatalf("len = %d, want %d: %+v", len(specs), len(tc.want), specs)
			}
			for i := range specs {
				if !reflect.DeepEqual(specs[i], tc.want[i]) {
					t.Fatalf("spec[%d] = %+v, want %+v", i, specs[i], tc.want[i])
				}
			}
			ids, err := cfg.DiscoverModels(context.Background())
			if err != nil {
				t.Fatalf("DiscoverModels: %v", err)
			}
			if len(ids) != len(tc.want) {
				t.Fatalf("ids len = %d, want %d", len(ids), len(tc.want))
			}
			for i := range ids {
				if ids[i] != tc.want[i].ID {
					t.Fatalf("id[%d] = %q, want %q", i, ids[i], tc.want[i].ID)
				}
			}
		})
	}
}

func TestCodexOAuthStickySessionAndTurnStateHeaders(t *testing.T) {
	ClearCodexTurnState("acct-a", "sess-codex-1")
	ClearCodexTurnState("acct-b", "sess-codex-1")

	var seenSessionIDs []string
	var seenTurnStates []string
	var seenBodies []map[string]any
	callNum := 0

	rt := rtFunc(func(r *http.Request) (*http.Response, error) {
		callNum++
		seenSessionIDs = append(seenSessionIDs, r.Header.Get("session_id"))
		if id := r.Header.Get("session_id"); r.Header.Get("x-client-request-id") != id || r.Header.Get("x-codex-window-id") != id+":0" {
			t.Fatal("Codex session headers do not identify the current conversation")
		}
		seenTurnStates = append(seenTurnStates, r.Header.Get("x-codex-turn-state"))
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		seenBodies = append(seenBodies, body)
		respHdr := http.Header{"Content-Type": []string{"text/event-stream"}}
		if callNum == 1 {
			respHdr.Set("x-codex-turn-state", "turn-state-token-1")
		} else if callNum == 2 {
			respHdr.Set("x-codex-turn-state", "turn-state-token-2")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     respHdr,
			Body:       io.NopCloser(strings.NewReader(terminalFixture("responses"))),
		}, nil
	})

	req := dialect.Request{
		Model:    "gpt-6.2-sol",
		CacheKey: "sess-codex-1",
		Messages: []dialect.Message{{Role: "user", Content: "hi"}},
	}

	// Turn 1 on acct-a: sends session_id + prompt_cache_key, no turn-state yet, captures response turn-state.
	cfgA := Config{Kind: "codex-oauth", BaseURL: "https://chatgpt.com/backend-api/codex", Key: "tok-a", AccountID: "acct-a", Client: &http.Client{Transport: rt}}
	if err := cfgA.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// Turn 2 on acct-a: echoes turn-state-token-1 and updates to turn-state-token-2.
	if err := cfgA.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// Turn 3 on acct-b with same CacheKey: must NOT receive acct-a's turn-state.
	cfgB := Config{Kind: "codex-oauth", BaseURL: "https://chatgpt.com/backend-api/codex", Key: "tok-b", AccountID: "acct-b", Client: &http.Client{Transport: rt}}
	if err := cfgB.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}

	if seenSessionIDs[0] != "sess-codex-1" || seenSessionIDs[1] != "sess-codex-1" || seenSessionIDs[2] != "sess-codex-1" {
		t.Fatalf("session_id headers = %v, want all sess-codex-1", seenSessionIDs)
	}
	if seenTurnStates[0] != "" || seenTurnStates[1] != "turn-state-token-1" || seenTurnStates[2] != "" {
		t.Fatalf("x-codex-turn-state headers = %v, want ['', 'turn-state-token-1', '']", seenTurnStates)
	}
	if got := LookupCodexTurnState("acct-a", "sess-codex-1"); got != "turn-state-token-2" {
		t.Fatalf("cached turn-state for acct-a = %q, want turn-state-token-2", got)
	}
	for i, b := range seenBodies {
		if b["prompt_cache_key"] != "sess-codex-1" {
			t.Fatalf("body[%d].prompt_cache_key = %v, want sess-codex-1", i, b["prompt_cache_key"])
		}
	}

	// HTTP 400 fallback clears cached turn-state and strips session_id / x-codex-turn-state on retry.
	var fallbackHeaders []string
	var attempts atomic.Int32
	rt400 := rtFunc(func(r *http.Request) (*http.Response, error) {
		fallbackHeaders = append(fallbackHeaders, r.Header.Get("session_id")+"|"+r.Header.Get("x-codex-turn-state"))
		if attempts.Add(1) == 1 {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":"bad cache header"}`)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(terminalFixture("responses"))),
		}, nil
	})
	cfg400 := Config{Kind: "codex-oauth", BaseURL: "https://chatgpt.com/backend-api/codex", Key: "tok-a", AccountID: "acct-a", Client: &http.Client{Transport: rt400}}
	if err := cfg400.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil }); err != nil {
		t.Fatalf("expected 400 fallback to succeed, got %v", err)
	}
	if len(fallbackHeaders) != 2 || fallbackHeaders[0] != "sess-codex-1|turn-state-token-2" || fallbackHeaders[1] != "|" {
		t.Fatalf("fallbackHeaders = %v, want ['sess-codex-1|turn-state-token-2', '|']", fallbackHeaders)
	}
	if got := LookupCodexTurnState("acct-a", "sess-codex-1"); got != "" {
		t.Fatalf("expected turn-state cleared after 400 fallback, got %q", got)
	}

	// Clear -> re-remember must remove the stale order entry so later FIFO evictions
	// do not prematurely evict the re-remembered state.
	RememberCodexTurnState("acct-a", "sess-codex-1", "stale-1")
	ClearCodexTurnState("acct-a", "sess-codex-1")
	for i := range maxCodexTurnStateEntries - 1 {
		RememberCodexTurnState("acct-fill", fmt.Sprintf("fill-%d", i), "v")
	}
	RememberCodexTurnState("acct-a", "sess-codex-1", "fresh-after-clear")
	RememberCodexTurnState("acct-fill", "fill-trigger-evict", "v")
	if got := LookupCodexTurnState("acct-a", "sess-codex-1"); got != "fresh-after-clear" {
		t.Fatalf("re-remembered turn-state evicted prematurely: got %q, want fresh-after-clear", got)
	}
}

func TestMessagesThinkingGuardAndHTTP400Fallback(t *testing.T) {
	t.Run("omits thinking when trailing tool_use lacks valid ThinkingBlocks", func(t *testing.T) {
		var got map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, terminalFixture("messages"))
		}))
		defer server.Close()
		cfg := Config{Kind: "messages", BaseURL: server.URL, Client: server.Client()}
		req := dialect.Request{
			Model: "claude-haiku-5-5",
			Messages: []dialect.Message{
				{Role: "user", Content: "search"},
				{Role: "assistant", ToolCalls: []dialect.ToolCall{{ID: "t1", Name: "web_search", Arguments: json.RawMessage(`{}`)}}},
				{Role: "tool", ToolCallID: "t1", Content: "result"},
			},
		}
		if err := cfg.Stream(context.Background(), req, "medium", 0, func(dialect.Event) error { return nil }); err != nil {
			t.Fatalf("Stream: %v", err)
		}
		if _, present := got["thinking"]; present {
			t.Fatalf("expected thinking omitted when trailing tool_use lacks ThinkingBlocks, got %+v", got["thinking"])
		}
	})

	t.Run("keeps thinking when trailing tool_use has valid ThinkingBlocks", func(t *testing.T) {
		var got map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, terminalFixture("messages"))
		}))
		defer server.Close()
		cfg := Config{Kind: "messages", BaseURL: server.URL, Client: server.Client()}
		req := dialect.Request{
			Model: "claude-haiku-5-5",
			Messages: []dialect.Message{
				{Role: "user", Content: "search"},
				{
					Role:           "assistant",
					ThinkingBlocks: []dialect.ThinkingBlock{{Type: "thinking", Thinking: "need search", Signature: "sig_1"}},
					ToolCalls:      []dialect.ToolCall{{ID: "t1", Name: "web_search", Arguments: json.RawMessage(`{}`)}}},
				{Role: "tool", ToolCallID: "t1", Content: "result"},
			},
		}
		if err := cfg.Stream(context.Background(), req, "medium", 0, func(dialect.Event) error { return nil }); err != nil {
			t.Fatalf("Stream: %v", err)
		}
		if got["thinking"] == nil {
			t.Fatalf("expected thinking enabled when trailing tool_use carries valid ThinkingBlocks: %+v", got)
		}
	})

	t.Run("keeps thinking on new user turn even if earlier completed turn lacked ThinkingBlocks", func(t *testing.T) {
		var got map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, terminalFixture("messages"))
		}))
		defer server.Close()
		cfg := Config{Kind: "messages", BaseURL: server.URL, Client: server.Client()}
		req := dialect.Request{
			Model: "claude-haiku-5-5",
			Messages: []dialect.Message{
				{Role: "user", Content: "old turn"},
				{Role: "assistant", ToolCalls: []dialect.ToolCall{{ID: "t1", Name: "web_search", Arguments: json.RawMessage(`{}`)}}},
				{Role: "tool", ToolCallID: "t1", Content: "old result"},
				{Role: "assistant", Content: "old reply"},
				{Role: "user", Content: "new turn"},
			},
		}
		if err := cfg.Stream(context.Background(), req, "medium", 0, func(dialect.Event) error { return nil }); err != nil {
			t.Fatalf("Stream: %v", err)
		}
		if got["thinking"] == nil {
			t.Fatalf("expected thinking enabled on fresh user turn: %+v", got)
		}
	})

	t.Run("HTTP 400 thinking rejection strips thinking and replays cleanly while keeping cache_control", func(t *testing.T) {
		var attempts atomic.Int32
		var bodies []map[string]any
		var rawBodies []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			rawBodies = append(rawBodies, string(raw))
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			bodies = append(bodies, m)
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid signature in thinking block"}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, terminalFixture("messages"))
		}))
		defer server.Close()
		cfg := Config{Kind: "messages", BaseURL: server.URL, Client: server.Client()}
		req := dialect.Request{
			Model:  "claude-haiku-5-5",
			System: "sys",
			Messages: []dialect.Message{
				{Role: "user", Content: "search"},
				{
					Role:           "assistant",
					ThinkingBlocks: []dialect.ThinkingBlock{{Type: "thinking", Thinking: "old", Signature: "stale_sig"}},
					ToolCalls:      []dialect.ToolCall{{ID: "t1", Name: "web_search", Arguments: json.RawMessage(`{}`)}}},
				{Role: "tool", ToolCallID: "t1", Content: "result"},
			},
		}
		if err := cfg.Stream(context.Background(), req, "medium", 0, func(dialect.Event) error { return nil }); err != nil {
			t.Fatalf("expected thinking 400 fallback to succeed, got %v", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		if bodies[0]["thinking"] == nil {
			t.Fatalf("attempt 1 should include thinking: %s", rawBodies[0])
		}
		if _, present := bodies[1]["thinking"]; present {
			t.Fatalf("attempt 2 must omit thinking: %s", rawBodies[1])
		}
		if strings.Contains(rawBodies[1], `"stale_sig"`) {
			t.Fatalf("attempt 2 must strip rejected thinking blocks: %s", rawBodies[1])
		}
		if !strings.Contains(rawBodies[1], `"cache_control"`) {
			t.Fatalf("thinking fallback must preserve cache_control: %s", rawBodies[1])
		}
	})
}
