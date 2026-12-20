package tangma

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"tangbao/agent"
	"tangbao/agent/dialect"
)

func TestProviderCacheKeyAndToolOrder(t *testing.T) {
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
	}))
	defer server.Close()

	p := &Provider{
		Kind:          "responses",
		BaseURL:       server.URL,
		ApiKey:        "k",
		Model:         "m",
		SystemPrompt:  "sys",
		CacheKey:      "sess-cache-key",
		HttpTransport: func() http.RoundTripper { return http.DefaultTransport },
	}
	specs := []agent.Spec{
		{Name: "write", Description: "w", Schema: json.RawMessage(`{"type":"object"}`)},
		{Name: "bash", Description: "b", Schema: json.RawMessage(`{"type":"object"}`)},
		{Name: "read", Description: "r", Schema: json.RawMessage(`{"type":"object"}`)},
	}
	_, err := p.Complete(context.Background(), []agent.Message{{Role: "user", Content: "hi"}}, specs, func(agent.Frame) error { return nil })
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	var payload struct {
		PromptCacheKey string `json:"prompt_cache_key"`
		Tools          []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.PromptCacheKey != "sess-cache-key" {
		t.Fatalf("prompt_cache_key = %q, want sess-cache-key", payload.PromptCacheKey)
	}
	if len(payload.Tools) != 3 || payload.Tools[0].Name != "bash" || payload.Tools[1].Name != "read" || payload.Tools[2].Name != "write" {
		t.Fatalf("tool order not deterministic/sorted: %+v", payload.Tools)
	}
}

func TestProviderInputIncludesCacheNormalization(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":15,\"input_tokens_details\":{\"cached_tokens\":80}}}}\n\n")
	}))
	defer server.Close()

	p := &Provider{
		Kind:          "responses",
		BaseURL:       server.URL,
		ApiKey:        "k",
		Model:         "m",
		HttpTransport: func() http.RoundTripper { return http.DefaultTransport },
	}
	var got *agent.Usage
	_, err := p.Complete(context.Background(), []agent.Message{{Role: "user", Content: "hi"}}, nil, func(f agent.Frame) error {
		if f.Type == agent.FrameUsage && f.Usage != nil {
			u := *f.Usage
			got = &u
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got == nil {
		t.Fatal("expected FrameUsage frame")
	}
	if got.InputTokens != 20 || got.CacheReadTokens != 80 || got.OutputTokens != 15 {
		t.Fatalf("normalized usage = %+v, want in=20 cacheRead=80 out=15", got)
	}
}

func TestProviderErrEmptyResponseWrapping(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sse      string
		wantText string
	}{
		{
			name:     "reasoning_only",
			sse:      "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantText: "未产生正文",
		},
		{
			name:     "silent_empty",
			sse:      "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantText: "工具执行后未产生助手回复",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.sse)
			}))
			defer server.Close()

			p := &Provider{
				Kind:          "chat-completions",
				BaseURL:       server.URL,
				ApiKey:        "k",
				Model:         "m",
				HttpTransport: func() http.RoundTripper { return http.DefaultTransport },
			}
			msgs := []agent.Message{
				{Role: "user", Content: "go"},
				{Role: "assistant", ToolCalls: []agent.ToolCall{{ID: "c1", Name: "read", Input: json.RawMessage(`{}`)}}},
				{Role: "tool", ToolCallID: "c1", ToolName: "read", Content: "ok"},
			}
			_, err := p.Complete(context.Background(), msgs, nil, func(agent.Frame) error { return nil })
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !errors.Is(err, agent.ErrEmptyResponse) {
				t.Fatalf("expected errors.Is(err, agent.ErrEmptyResponse), got %v", err)
			}
			if tc.name == "reasoning_only" && err.Error() != tc.wantText {
				t.Fatalf("err.Error() = %q, want %q", err.Error(), tc.wantText)
			}
		})
	}
}

func TestStartAndSetModelPreservesCacheKeyAndMaxOutput(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Deps{StateDir: dir})
	deps := StartDeps{
		StateDir:            dir,
		SettingsAvailable:   true,
		ResolveProjectPath:  func(string) (string, error) { return dir, nil },
		ProjectInstructions: func(string) (string, error) { return "", nil },
		GlobalInstructions:  func() (string, error) { return "", nil },
		Resources:           func(string) (any, error) { return nil, nil },
		Tools:               func(string) (*agent.Registry, error) { return &agent.Registry{}, nil },
		ComposePrompt:       func(_, _ string, _ []string, _ any) string { return "base-prompt" },
		Provider: func(string) (ProviderConfig, error) {
			return ProviderConfig{Kind: "custom", BaseURL: "https://x.invalid", APIKey: "k", Model: "m1"}, nil
		},
		OutputLimit: func(_, model string) int {
			if model == "m1" {
				return 32768
			}
			return 65536
		},
		NewProvider: func(cfg ProviderConfig, prompt string) agent.Provider {
			return &Provider{
				Kind:         cfg.Kind,
				BaseURL:      cfg.BaseURL,
				ApiKey:       cfg.APIKey,
				Model:        cfg.Model,
				SystemPrompt: prompt,
				MaxOutput:    cfg.OutputLimit,
			}
		},
	}

	started, err := svc.StartWithDeps("tab-cache", "proj", "p1", "m1", deps)
	if err != nil {
		t.Fatal(err)
	}
	if started.CacheKey == "" {
		t.Fatal("expected non-empty CacheKey on StartedSession")
	}
	p1, ok := started.Agent.Provider.(*Provider)
	if !ok || p1.CacheKey != started.CacheKey || p1.MaxOutput != 32768 || started.Agent.MaxOutput != 32768 {
		t.Fatalf("unexpected initial provider/agent state: %+v, agent.MaxOutput=%d", p1, started.Agent.MaxOutput)
	}
	if err := svc.Register("tab-cache", started); err != nil {
		t.Fatal(err)
	}

	// Model switch without explicit CacheKey preserves session CacheKey and updates MaxOutput.
	p2 := &Provider{Kind: "custom", BaseURL: "https://x.invalid", ApiKey: "k", Model: "m2", MaxOutput: 65536}
	if err := svc.SetModel("tab-cache", "p1", "m2", p2, 200000); err != nil {
		t.Fatal(err)
	}
	if p2.CacheKey != started.CacheKey || p2.SystemPrompt != "base-prompt" || started.Agent.MaxOutput != 65536 {
		t.Fatalf("SetModel did not preserve CacheKey/SystemPrompt/MaxOutput: p2=%+v agent.MaxOutput=%d", p2, started.Agent.MaxOutput)
	}

	// ConfigureTurn must not zero MaxOutput.
	turnDeps := Deps{Start: deps}
	if err := svc.ConfigureTurn("tab-cache", turnDeps); err != nil {
		t.Fatal(err)
	}
	if p2.MaxOutput != 65536 || started.Agent.MaxOutput != 65536 {
		t.Fatalf("ConfigureTurn zeroed or desynced MaxOutput: p2=%d agent=%d", p2.MaxOutput, started.Agent.MaxOutput)
	}
}

func TestProviderMultiProtocolUsageNormalization(t *testing.T) {
	cases := []struct {
		name    string
		kind    string
		sse     string
		wantIn  int
		wantCR  int
		wantCW  int
		wantOut int
	}{
		{
			name: "deepseek-chat-prompt-cache-hit",
			kind: "chat-completions",
			sse: "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":25,\"prompt_cache_hit_tokens\":800}}\n\n" +
				"data: [DONE]\n\n",
			wantIn: 200, wantCR: 800, wantCW: 0, wantOut: 25,
		},
		{
			name: "anthropic-messages-uncached-input",
			kind: "messages",
			sse: "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":700,\"cache_creation_input_tokens\":200}}}\n\n" +
				"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"ok\"}}\n\n" +
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":18}}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n",
			wantIn: 100, wantCR: 700, wantCW: 200, wantOut: 18,
		},
		{
			name: "anthropic-over-chat-relay",
			kind: "custom",
			sse: "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":30,\"cache_read_input_tokens\":5000,\"cache_creation_input_tokens\":200}}\n\n" +
				"data: [DONE]\n\n",
			wantIn: 120, wantCR: 5000, wantCW: 200, wantOut: 30,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, tc.sse)
			}))
			defer server.Close()
			p := &Provider{
				Kind:          tc.kind,
				BaseURL:       server.URL,
				ApiKey:        "k",
				Model:         "m",
				HttpTransport: func() http.RoundTripper { return http.DefaultTransport },
			}
			var got *agent.Usage
			if _, err := p.Complete(context.Background(), []agent.Message{{Role: "user", Content: "hi"}}, nil, func(f agent.Frame) error {
				if f.Type == agent.FrameUsage && f.Usage != nil {
					u := *f.Usage
					got = &u
				}
				return nil
			}); err != nil {
				t.Fatalf("Complete: %v", err)
			}
			if got == nil || got.InputTokens != tc.wantIn || got.CacheReadTokens != tc.wantCR || got.CacheWriteTokens != tc.wantCW || got.OutputTokens != tc.wantOut {
				t.Fatalf("got %+v, want in=%d cr=%d cw=%d out=%d", got, tc.wantIn, tc.wantCR, tc.wantCW, tc.wantOut)
			}
		})
	}
}

func TestCacheTelemetryDistinguishesOmittedReadCountFromZero(t *testing.T) {
	for _, tc := range []struct {
		details string
		unknown int
	}{
		{"", 100}, {`,"input_tokens_details":{"cached_tokens":0}`, 0},
	} {
		t.Run(fmt.Sprint(tc.unknown), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":100%s}}}\n\n", tc.details)
			}))
			defer server.Close()
			p := Provider{Kind: "responses", BaseURL: server.URL, Model: "m", HttpTransport: func() http.RoundTripper { return server.Client().Transport }}
			var got *agent.Usage
			_, err := p.Complete(context.Background(), []agent.Message{{Role: "user", Content: "hi"}}, nil, func(f agent.Frame) error {
				if f.Type == agent.FrameUsage {
					got = f.Usage
				}
				return nil
			})
			if err != nil || got == nil || got.InputTokens != 100 || got.UnreportedInput != tc.unknown {
				t.Fatalf("usage=%+v err=%v", got, err)
			}
		})
	}
}

func TestProviderMessagesThinkingBlockEndToEndRoundTrip(t *testing.T) {
	var round2Body map[string]any
	callNum := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callNum++
		if callNum == 2 {
			_ = json.NewDecoder(r.Body).Decode(&round2Body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if callNum == 1 {
			fmt.Fprint(w,
				"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50,\"output_tokens\":1}}}\n\n"+
					"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"+
					"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"let me check\"}}\n\n"+
					"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig_e2e_1\"}}\n\n"+
					"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
					"data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_e2e\",\"name\":\"echo\"}}\n\n"+
					"data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{}\"}}\n\n"+
					"data: {\"type\":\"content_block_stop\",\"index\":1}\n\n"+
					"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":20}}\n\n"+
					"data: {\"type\":\"message_stop\"}\n\n")
			return
		}
		fmt.Fprint(w,
			"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":60,\"output_tokens\":1}}}\n\n"+
				"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"all good\"}}\n\n"+
				"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer server.Close()

	p := &Provider{
		Kind:            "messages",
		BaseURL:         server.URL,
		ApiKey:          "k",
		Model:           "claude-haiku-5-5",
		ReasoningEffort: "medium",
		HttpTransport:   func() http.RoundTripper { return http.DefaultTransport },
	}
	var gotBlocks []dialect.ThinkingBlock
	calls, err := p.Complete(context.Background(), []agent.Message{{Role: "user", Content: "check"}}, nil, func(f agent.Frame) error {
		if f.Type == agent.FrameThinkingBlock && f.ThinkingBlock != nil {
			gotBlocks = append(gotBlocks, *f.ThinkingBlock)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Round 1 Complete: %v", err)
	}
	if len(calls) != 1 || len(gotBlocks) != 1 || gotBlocks[0].Signature != "sig_e2e_1" || gotBlocks[0].Thinking != "let me check" {
		t.Fatalf("Round 1 calls=%+v blocks=%+v", calls, gotBlocks)
	}

	// Round 2 replays captured ThinkingBlocks and keeps Anthropic thinking enabled.
	_, err = p.Complete(context.Background(), []agent.Message{
		{Role: "user", Content: "check"},
		{Role: "assistant", ThinkingBlocks: gotBlocks, ToolCalls: calls},
		{Role: "tool", ToolCallID: "toolu_e2e", ToolName: "echo", Content: "ok"},
	}, nil, func(agent.Frame) error { return nil })
	if err != nil {
		t.Fatalf("Round 2 Complete: %v", err)
	}
	if round2Body["thinking"] == nil {
		t.Fatalf("Round 2 unexpectedly dropped thinking: %+v", round2Body)
	}
	msgs := round2Body["messages"].([]any)
	asstBlocks := msgs[1].(map[string]any)["content"].([]any)
	first := asstBlocks[0].(map[string]any)
	if first["type"] != "thinking" || first["signature"] != "sig_e2e_1" || first["thinking"] != "let me check" {
		t.Fatalf("Round 2 assistant first block = %+v, want unmodified thinking block", first)
	}
}
