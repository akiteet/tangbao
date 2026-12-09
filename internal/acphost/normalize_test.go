package acphost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"tangbao/agent"
)

func TestNormalizeACPUpdate(t *testing.T) {
	tests := []struct {
		name, body, kind, text, path string
		valid                        bool
	}{
		{"nested text", `{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"}}}`, "delta", "hello", "", true},
		{"thought", `{"sessionId":"s","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"thinking"}}}`, "reasoning_delta", "thinking", "", true},
		{"legacy", `{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","text":"hello"}}`, "delta", "hello", "", true},
		{"non-text", `{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"image","data":"abc"}}}`, "", "", "", false},
		{"wrong session", `{"sessionId":"other","update":{"sessionUpdate":"agent_message_chunk","text":"hello"}}`, "", "", "", false},
		{"tool location", `{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"id","locations":[{"path":"/file"}]}}`, "tool_call", "", "/file", true},
		{"missing tool id", `{"sessionId":"s","update":{"sessionUpdate":"tool_call_update"}}`, "", "", "", false},
		{"plan", `{"sessionId":"s","update":{"sessionUpdate":"plan","entries":[]}}`, "plan", "[]", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame, ok := normalizeWireUpdate("s", json.RawMessage(tt.body))
			if ok != tt.valid || frame.Type != tt.kind || frame.Text != tt.text || frame.Path != tt.path {
				t.Fatalf("got %+v, %v", frame, ok)
			}
		})
	}
}

func TestChatOutputSanitizerStreaming(t *testing.T) {
	tests := []struct {
		name  string
		input []byte
		want  string
	}{
		{"controls", []byte("a\x1b[31mred\x1b[0m\r\n\x1b[?25l\x1b[2Kdone"), "ared\ndone"},
		{"osc bell", []byte("before\x1b]0;secret\x07after"), "beforeafter"},
		{"osc st", []byte("before\x1b]8;;https://example.test\x1b\\link\x1b]8;;\x1b\\after"), "beforelinkafter"},
		{"string controls", []byte("a\x1bPsecret\x1b\\b\x1b(0c"), "abc"},
		{"utf8 and gbk", append(append([]byte("糖😀 "), 0xd6, 0xd0, 0xce, 0xc4), []byte("!\n")...), "糖😀 中文!\n"},
		{"replacement", []byte("a\xff\xff\xef\xbf\xbdb"), "ab"},
		{"incomplete escape", []byte("safe\x1b]secret"), "safe"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for split := 0; split <= len(tt.input); split++ {
				var sanitizer ChatOutputSanitizer
				got := sanitizer.Write(tt.input[:split]) + sanitizer.Write(tt.input[split:]) + sanitizer.Flush()
				if got != tt.want {
					t.Fatalf("split %d: got %q, want %q", split, got, tt.want)
				}
			}
			var sanitizer ChatOutputSanitizer
			var got strings.Builder
			for _, b := range tt.input {
				got.WriteString(sanitizer.Write([]byte{b}))
			}
			got.WriteString(sanitizer.Flush())
			if got.String() != tt.want {
				t.Fatalf("single-byte chunks: got %q, want %q", got.String(), tt.want)
			}
		})
	}
}

func TestACPUpdateNormalizerStreaming(t *testing.T) {
	var normalizer wireNormalizer
	var got strings.Builder
	for _, text := range []string{"hello\x1b]0;", "hidden\x07\x1b[", "31mworld\r", "\x1b[0m"} {
		body, err := json.Marshal(map[string]any{"sessionId": "s", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "text": text}})
		if err != nil {
			t.Fatal(err)
		}
		frame, ok := normalizer.Normalize("s", body)
		if ok {
			got.WriteString(frame.Text)
		}
	}
	if got.String() != "helloworld" {
		t.Fatalf("got %q", got.String())
	}
}

func TestACPToolStatusNormalization(t *testing.T) {
	tests := []struct {
		status string
		want   string
	}{
		{"pending", agent.ToolStatusPending},
		{"in_progress", agent.ToolStatusRunning},
		{"running", agent.ToolStatusRunning},
		{"completed", agent.ToolStatusSuccess},
		{"success", agent.ToolStatusSuccess},
		{"failed", agent.ToolStatusError},
		{"error", agent.ToolStatusError},
		{"", agent.ToolStatusPending},
		{"unknown", agent.ToolStatusPending},
		{"COMPLETED", agent.ToolStatusPending},
	}
	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"sessionId": "s",
				"update":    map[string]any{"sessionUpdate": "tool_call", "toolCallId": "tool", "status": tt.status},
			})
			if err != nil {
				t.Fatal(err)
			}
			frame, ok := normalizeWireUpdate("s", body)
			if !ok || frame.Status != tt.want {
				t.Fatalf("status %q: got %+v, %v; want %q", tt.status, frame, ok, tt.want)
			}
		})
	}
}

func TestACPToolCallUpdatesMerge(t *testing.T) {
	var normalizer wireNormalizer
	normalize := func(body string) AgentUpdateFrame {
		t.Helper()
		frame, ok := normalizer.Normalize("s", json.RawMessage(body))
		if !ok || frame.Type != "tool_call" || frame.ToolCallID != "tool" {
			t.Fatalf("invalid tool frame: %+v, %v", frame, ok)
		}
		return frame
	}
	start := normalize(`{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"tool","title":"Read source","status":"pending","rawInput":{"path":"/source","limit":10},"kind":"read","locations":[{"path":"/source","line":2}],"unified":"preview"}}`)
	frames := []AgentUpdateFrame{start}
	frames = append(frames,
		normalize(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"tool","status":"in_progress"}}`),
		normalize(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"tool","content":[{"type":"content","content":{"type":"text","text":"first"}},{"type":"content","content":{"type":"text","text":"second"}},{"type":"content","content":{"type":"image","data":"abc","mimeType":"image/png"}}]}}`),
		normalize(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"tool","status":"completed","rawOutput":{"lines":2}}}`),
	)
	wantStatuses := []string{agent.ToolStatusPending, agent.ToolStatusRunning, agent.ToolStatusRunning, agent.ToolStatusSuccess}
	calls := make(map[string]AgentUpdateFrame)
	for i, frame := range frames {
		calls[frame.ToolCallID] = frame
		if frame.Status != wantStatuses[i] || frame.Title != "Read source" || frame.Path != "/source" || frame.Unified != "preview" {
			t.Fatalf("frame %d lost merged state: %+v", i, frame)
		}
	}
	if len(normalizer.tools) != 1 || len(calls) != 1 {
		t.Fatalf("updates created duplicate calls: state=%d calls=%d", len(normalizer.tools), len(calls))
	}
	final := calls["tool"]
	if final.Text != "first\nsecond" {
		t.Fatalf("merged output = %q", final.Text)
	}
	encoded, err := json.Marshal(final)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		ToolCall struct {
			ID       string `json:"toolCallId"`
			Status   string `json:"status"`
			RawInput struct {
				Path  string `json:"path"`
				Limit int    `json:"limit"`
			} `json:"rawInput"`
			Kind      string `json:"kind"`
			Locations []struct {
				Path string `json:"path"`
				Line int    `json:"line"`
			} `json:"locations"`
			Content []struct {
				Content struct {
					Data     string `json:"data"`
					MimeType string `json:"mimeType"`
				} `json:"content"`
			} `json:"content"`
			RawOutput struct {
				Lines int `json:"lines"`
			} `json:"rawOutput"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	tool := wire.ToolCall
	if tool.ID != "tool" || tool.Status != agent.ToolStatusSuccess || tool.RawInput.Path != "/source" || tool.RawInput.Limit != 10 || tool.Kind != "read" || len(tool.Locations) != 1 || tool.Locations[0].Path != "/source" || tool.Locations[0].Line != 2 || len(tool.Content) != 3 || tool.Content[2].Content.Data != "abc" || tool.Content[2].Content.MimeType != "image/png" || tool.RawOutput.Lines != 2 {
		t.Fatalf("structured ACP payload was lost: %s", encoded)
	}
	initial := start.ToolCall.(map[string]json.RawMessage)
	if string(initial["status"]) != `"pending"` || initial["content"] != nil || initial["rawOutput"] != nil {
		t.Fatalf("later updates mutated the emitted start frame: %+v", initial)
	}
}

func TestACPToolPatchPresence(t *testing.T) {
	tests := []struct {
		name, patch, status, output string
	}{
		{"omitted status", `"content":[{"type":"content","content":{"type":"text","text":"new"}}]`, agent.ToolStatusRunning, "new"},
		{"empty status", `"status":""`, agent.ToolStatusPending, "old"},
		{"null status", `"status":null`, agent.ToolStatusPending, "old"},
		{"unknown status", `"status":"mystery"`, agent.ToolStatusPending, "old"},
		{"completed empty output", `"status":"completed","content":[]`, agent.ToolStatusSuccess, ""},
		{"failed", `"status":"failed"`, agent.ToolStatusError, "old"},
		{"null content", `"content":null`, agent.ToolStatusRunning, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var normalizer wireNormalizer
			_, ok := normalizer.Normalize("s", json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"tool","status":"in_progress","rawInput":{"path":"old"},"content":[{"type":"content","content":{"type":"text","text":"old"}}]}}`))
			if !ok {
				t.Fatal("start was rejected")
			}
			frame, ok := normalizer.Normalize("s", json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"tool",`+tt.patch+`}}`))
			if !ok || frame.Status != tt.status || frame.Text != tt.output {
				t.Fatalf("patch yielded %+v, %v; want %q, %q", frame, ok, tt.status, tt.output)
			}
			frame, ok = normalizer.Normalize("s", json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"tool","rawInput":null,"title":""}}`))
			tool := frame.ToolCall.(map[string]json.RawMessage)
			if !ok || frame.Status != tt.status || frame.Text != tt.output || string(tool["rawInput"]) != "null" || string(tool["title"]) != `""` {
				t.Fatalf("omission or explicit clearing was lost: %+v", frame)
			}
		})
	}
}

func TestACPToolUpdatesIsolation(t *testing.T) {
	var normalizer wireNormalizer
	_, ok := normalizer.Normalize("s", json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"first","status":"in_progress","title":"first"}}`))
	if !ok {
		t.Fatal("start was rejected")
	}
	frame, ok := normalizer.Normalize("s", json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"second","rawOutput":{"value":1}}}`))
	if !ok || frame.Status != agent.ToolStatusPending || frame.Title != "" || frame.Text != `{"value":1}` {
		t.Fatalf("new update inherited another call: %+v", frame)
	}
	for _, body := range []string{
		`{"sessionId":"other","update":{"sessionUpdate":"tool_call_update","toolCallId":"first","status":"completed"}}`,
		`{"update":{"sessionUpdate":"tool_call_update","status":"failed"}}`,
	} {
		if _, ok := normalizer.Normalize("s", json.RawMessage(body)); ok {
			t.Fatalf("invalid notification accepted: %s", body)
		}
	}
	frame, ok = normalizer.Normalize("s", json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"first","rawOutput":"done"}}`))
	if !ok || frame.Status != agent.ToolStatusRunning || frame.Title != "first" || frame.Text != "done" || len(normalizer.tools) != 2 {
		t.Fatalf("independent call was changed: %+v", frame)
	}
}

func TestUsageACPUpdates(t *testing.T) {
	tests := []struct {
		name, update string
		usage        Usage
		window, used int
		cost         float64
		currency     string
	}{
		{
			name:   "standard occupancy and cumulative cost are not turn tokens",
			update: `{"sessionUpdate":"usage_update","used":53000,"size":200000,"cost":{"amount":0.045,"currency":"USD"}}`,
			usage:  Usage{Input: -1, Output: -1, CacheRead: -1, CacheWrite: -1},
			window: 200000, used: 53000, cost: 0.045, currency: "USD",
		},
		{
			name:   "adapter token measurements",
			update: `{"sessionUpdate":"usage_update","contextWindow":128000,"inputTokens":120,"outputTokens":30,"cacheReadTokens":40,"cacheWriteTokens":50}`,
			usage:  Usage{Input: 120, Output: 30, CacheRead: 40, CacheWrite: 50},
			window: 128000, used: -1,
		},
		{
			name:   "nested usage and measured zeros",
			update: `{"sessionUpdate":"usage_update","usage":{"contextWindow":200000,"used":0,"inputTokens":0,"outputTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"cost":{"amount":0,"currency":"credits"}}}`,
			usage:  Usage{}, window: 200000, used: 0, currency: "credits",
		},
		{
			name:   "legacy host usage",
			update: `{"sessionUpdate":"usage","usage":{"input":10,"output":20,"cacheRead":3,"cacheWrite":4}}`,
			usage:  Usage{Input: 10, Output: 20, CacheRead: 3, CacheWrite: 4},
			window: -1, used: -1,
		},
		{
			name:   "absent null and invalid measurements stay unknown",
			update: `{"sessionUpdate":"usage_update","size":null,"used":-1,"inputTokens":null,"outputTokens":-2,"cacheReadTokens":"0","cacheWriteTokens":1.5,"cost":{"amount":null,"currency":"USD"}}`,
			usage:  Usage{Input: -1, Output: -1, CacheRead: -1, CacheWrite: -1},
			window: -1, used: -1,
		},
		{
			name:   "missing usage is not measured zero",
			update: `{"sessionUpdate":"usage"}`,
			usage:  Usage{Input: -1, Output: -1, CacheRead: -1, CacheWrite: -1},
			window: -1, used: -1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			frame, ok := normalizeWireUpdate("s", json.RawMessage(`{"sessionId":"s","update":`+tt.update+`}`))
			if !ok || frame.Type != "usage" || frame.Usage == nil || *frame.Usage != tt.usage {
				t.Fatalf("usage = %+v, accepted=%v; want %+v", frame, ok, tt.usage)
			}
			for name, pair := range map[string]struct {
				got  *int
				want int
			}{"window": {frame.ContextWindow, tt.window}, "used": {frame.ContextUsed, tt.used}} {
				if pair.want < 0 {
					if pair.got != nil {
						t.Fatalf("%s fabricated measurement: %d", name, *pair.got)
					}
				} else if pair.got == nil || *pair.got != pair.want {
					t.Fatalf("%s = %v, want %d", name, pair.got, pair.want)
				}
			}
			if tt.currency == "" {
				if frame.UsageCost != nil {
					t.Fatalf("fabricated cost: %+v", frame.UsageCost)
				}
			} else if frame.UsageCost == nil || frame.UsageCost.Amount == nil || *frame.UsageCost.Amount != tt.cost || frame.UsageCost.Currency != tt.currency {
				t.Fatalf("cost = %+v, want %g %s", frame.UsageCost, tt.cost, tt.currency)
			}
		})
	}
	if _, ok := normalizeWireUpdate("s", json.RawMessage(`{"update":{"sessionUpdate":"usage_update","usage":"invalid"}}`)); ok {
		t.Fatal("accepted malformed usage structure")
	}
}

func TestACPUnknownUpdatesReported(t *testing.T) {
	var normalizer, other ACPUpdateNormalizer
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	for _, kind := range []string{"future_update", "future_update", "another_update"} {
		if _, ok := normalizer.Normalize("s", json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"`+kind+`"}}`)); ok {
			t.Fatalf("unknown %s became a transcript frame", kind)
		}
	}
	for _, body := range []string{
		`{"sessionId":"other","update":{"sessionUpdate":"future_update"}}`,
		`{"update":{"sessionUpdate":42}}`,
		`{"update":{"sessionUpdate":"available_commands_update","availableCommands":[]}}`,
		`{"update":{"sessionUpdate":"config_option_update","configOptions":[]}}`,
		`{"update":{"sessionUpdate":"current_mode_update","currentModeId":"default"}}`,
	} {
		normalizer.Normalize("s", json.RawMessage(body))
	}
	other.Normalize("other", json.RawMessage(`{"update":{"sessionUpdate":"future_update"}}`))
	if normalizer.unknownKinds["future_update"] != 2 || normalizer.unknownKinds["another_update"] != 1 || len(normalizer.unknownKinds) != 2 || other.unknownKinds["future_update"] != 1 {
		t.Fatalf("unsupported counts not session-local: %+v / %+v", normalizer.unknownKinds, other.unknownKinds)
	}
	if !strings.Contains(logs.String(), `session="s" kind="future_update" count=2`) || !strings.Contains(logs.String(), `session="s" kind="another_update" count=1`) {
		t.Fatalf("unsupported kinds were not reported: %s", logs.String())
	}
}

func TestACPUpdateNormalizerNewSession(t *testing.T) {
	var normalizer wireNormalizer
	normalizer.Normalize("old", json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"tool","title":"old","status":"completed"}}`))
	for _, stream := range []*ChatOutputSanitizer{&normalizer.message, &normalizer.thought, &normalizer.user} {
		stream.Write([]byte("\x1b]unfinished"))
		stream.Write([]byte{0xe7, 0xb3})
	}
	for _, kind := range []string{"agent_message_chunk", "agent_thought_chunk", "user_message_chunk"} {
		frame, ok := normalizer.Normalize("new", json.RawMessage(`{"update":{"sessionUpdate":"`+kind+`","text":"fresh"}}`))
		if !ok || frame.Text != "fresh" {
			t.Fatalf("%s inherited old session state: %+v, %v", kind, frame, ok)
		}
	}
	frame, ok := normalizer.Normalize("new", json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"tool","rawOutput":"new"}}`))
	if !ok || frame.Title != "" || frame.Status != agent.ToolStatusPending || frame.Text != "new" {
		t.Fatalf("new session inherited old tool: %+v, %v", frame, ok)
	}
}

func TestACPReplayUserChunks(t *testing.T) {
	t.Setenv("TANGBAO_REPLAY_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	service := newTestService(Deps{
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			return []DetectedAgent{{ID: "replay", Kind: "acp", Command: exe, Args: []string{"-test.run=^TestACPReplayAdapter$"}, Available: true}}
		},
	})
	t.Cleanup(func() { _ = service.Close() })
	id, err := service.Start(cwd, "replay", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	frames := make(chan AgentUpdateFrame, 32)
	service.Sink = wire.Sink(func(frame AgentUpdateFrame) error { frames <- frame; return nil })
	if err := service.Load(id); err != nil {
		t.Fatal(err)
	}
	if err := service.Send(id, "continue", nil); err != nil {
		t.Fatal(err)
	}
	queued := make([]AgentUpdateFrame, 0, 5)
	deadline := time.After(5 * time.Second)
	for len(queued) < 5 {
		select {
		case frame := <-frames:
			if frame.Type == "user_message_chunk" || frame.Type == agent.FrameDelta {
				queued = append(queued, frame)
			}
		case <-deadline:
			t.Fatalf("replay lost frames: %+v", queued)
		}
	}
	first, answer, continuation, next, image := queued[0], queued[1], queued[2], queued[3], queued[4]
	if first.Type != "user_message_chunk" || continuation.Type != first.Type || first.MessageID != "user-1" || continuation.MessageID != first.MessageID || first.Text+continuation.Text != "hello world" {
		t.Fatalf("user chunks lost identity/text: %+v / %+v", first, continuation)
	}
	if answer.Type != "delta" || answer.MessageID != "agent-1" || answer.Text != "answer" {
		t.Fatalf("user sanitizer contaminated agent stream: %+v", answer)
	}
	if next.Type != "user_message_chunk" || next.MessageID != "user-2" || next.Text != "next" {
		t.Fatalf("new message inherited previous terminal state: %+v", next)
	}
	if image.Type != "user_message_chunk" || image.MessageID != next.MessageID || image.Text != "" || string(image.Content) != `{"type":"image","data":"abc","mimeType":"image/png"}` {
		t.Fatalf("non-text replay content lost: %+v", image)
	}
}

func TestACPReplayAdapter(t *testing.T) {
	if os.Getenv("TANGBAO_REPLAY_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage
			Method string
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(2)
		}
		result := `{}`
		switch request.Method {
		case "initialize":
			result = `{"agentCapabilities":{"loadSession":true}}`
		case "session/new":
			result = `{"sessionId":"s"}`
		case "session/load":
			updates := []string{
				`{"sessionUpdate":"user_message_chunk","messageId":"user-1","content":{"type":"text","text":"hello\u001b["}}`,
				`{"sessionUpdate":"agent_message_chunk","messageId":"agent-1","content":{"type":"text","text":"answer"}}`,
				`{"sessionUpdate":"user_message_chunk","messageId":"user-1","content":{"type":"text","text":"31m world\u001b[0m\u001b["}}`,
				`{"sessionUpdate":"user_message_chunk","messageId":"user-2","content":{"type":"text","text":"next"}}`,
				`{"sessionUpdate":"user_message_chunk","messageId":"user-2","content":{"type":"image","data":"abc","mimeType":"image/png"}}`,
			}
			for _, update := range updates {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":%s}}`+"\n", update)
			}
		case "session/prompt":
			result = `{"stopReason":"end_turn"}`
		}
		if len(request.ID) != 0 {
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", request.ID, result)
		}
	}
	os.Exit(0)
}
