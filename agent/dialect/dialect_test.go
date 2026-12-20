package dialect

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// readFixture loads one SSE fixture from testdata.
func readFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(data)
}

// collect parses a fixture and returns every emitted event.
func collect(t *testing.T, d Dialect, body string) []Event {
	t.Helper()
	var events []Event
	if err := d.Parse(strings.NewReader(body), func(event Event) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	return events
}

// Skipped reads the dialect's malformed-event counter.
func Skipped(d Dialect) int {
	switch v := d.(type) {
	case *ChatCompletions:
		return v.Skipped
	case *Messages:
		return v.Skipped
	case *Responses:
		return v.Skipped
	default:
		return 0
	}
}

// summarize renders events as comparable text so a failure shows the whole
// sequence at once.
func summarize(events []Event) []string {
	out := make([]string, 0, len(events))
	for _, event := range events {
		switch event.Kind {
		case KindText:
			out = append(out, "text:"+event.Text)
		case KindReasoning:
			out = append(out, "reasoning:"+event.Text)
		case KindToolCallStart:
			out = append(out, fmt.Sprintf("start:%s/%s", event.ToolCallID, event.ToolName))
		case KindToolArgs:
			out = append(out, "args:"+event.ToolCallID+":"+event.ArgsFragment)
		case KindToolCallEnd:
			out = append(out, "end:"+event.ToolCallID)
		case KindUsage:
			out = append(out, fmt.Sprintf("usage:%d/%d/%d/%d", event.Usage.Input, event.Usage.Output, event.Usage.CacheRead, event.Usage.CacheWrite))
		case KindDone:
			out = append(out, "done")
		default:
			out = append(out, event.Kind.String())
		}
	}
	return out
}

func TestMessageJSONShape(t *testing.T) {
	// Guard: chat-completions tool_call arguments must be a string, not an
	// object, or the provider rejects the follow-up turn.
	body, err := (&ChatCompletions{}).Body(Request{
		Model: "m",
		Messages: []Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)}}},
			{Role: "tool", ToolCallID: "c1", Content: "ok"},
		},
	})
	if err != nil {
		t.Fatalf("body: %v", err)
	}
	var decoded struct {
		Messages []struct {
			Role       string `json:"role"`
			Content    string `json:"content"`
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments any    `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if len(decoded.Messages) != 3 || len(decoded.Messages[1].ToolCalls) != 1 {
		t.Fatalf("unexpected body shape: %s", body)
	}
	call := decoded.Messages[1].ToolCalls[0]
	if decoded.Messages[1].Role != "assistant" || call.ID != "c1" || call.Type != "function" || call.Function.Name != "read" {
		t.Fatalf("invalid assistant call: %s", body)
	}
	result := decoded.Messages[2]
	if result.Role != "tool" || result.ToolCallID != "c1" || result.Content != "ok" {
		t.Fatalf("invalid tool result: %s", body)
	}
	arguments := decoded.Messages[1].ToolCalls[0].Function.Arguments
	text, ok := arguments.(string)
	if !ok {
		t.Fatalf("arguments must serialize as a string, got %T", arguments)
	}
	if text != `{"path":"a"}` {
		t.Fatalf("arguments = %q", text)
	}
}

func TestBodiesEncodeProtocolShapes(t *testing.T) {
	req := Request{
		Model:  "m1",
		System: "be terse",
		Messages: []Message{
			{Role: "user", Content: "go"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "glob", Arguments: json.RawMessage(`not json`)}}},
			{Role: "tool", ToolCallID: "c1", Content: "a.go"},
		},
		Tools: []Tool{{Name: "glob", Description: "find", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}
	cases := []struct {
		name    string
		dialect Dialect
		check   func(t *testing.T, body map[string]any)
	}{
		{
			name:    "chat_completions",
			dialect: &ChatCompletions{},
			check: func(t *testing.T, body map[string]any) {
				if body["stream"] != true {
					t.Fatal("stream must be true")
				}
				if _, ok := body["stream_options"]; !ok {
					t.Fatal("stream_options required for usage frames")
				}
				messages := body["messages"].([]any)
				// A system message is prepended, not folded into the first user turn.
				if first := messages[0].(map[string]any); first["role"] != "system" || first["content"] != "be terse" {
					t.Fatalf("unexpected system message: %v", first)
				}
				toolMsg := messages[len(messages)-1].(map[string]any)
				if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "c1" {
					t.Fatalf("unexpected tool message: %v", toolMsg)
				}
			},
		},
		{
			name:    "messages",
			dialect: &Messages{},
			check: func(t *testing.T, body map[string]any) {
				systemBlocks, ok := body["system"].([]any)
				if !ok || len(systemBlocks) != 1 {
					t.Fatalf("system must be hoisted as structured block, got %v", body["system"])
				}
				sysBlock := systemBlocks[0].(map[string]any)
				if sysBlock["type"] != "text" || sysBlock["text"] != "be terse" {
					t.Fatalf("unexpected system block: %v", sysBlock)
				}
				if sysBlock["cache_control"] == nil {
					t.Fatalf("expected cache_control on system block: %v", sysBlock)
				}
				if body["max_tokens"] == nil {
					t.Fatal("max_tokens is mandatory")
				}
				messages := body["messages"].([]any)
				for _, entry := range messages {
					if entry.(map[string]any)["role"] == "system" {
						t.Fatal("system role is not allowed inside messages")
					}
				}
				last := messages[len(messages)-1].(map[string]any)
				result := last["content"].([]any)[0].(map[string]any)
				if result["type"] != "tool_result" || result["tool_use_id"] != "c1" {
					t.Fatalf("unexpected tool result: %v", result)
				}
			},
		},
		{
			name:    "responses",
			dialect: &Responses{},
			check: func(t *testing.T, body map[string]any) {
				if body["instructions"] != "be terse" {
					t.Fatalf("instructions = %v", body["instructions"])
				}
				items := body["input"].([]any)
				kinds := make([]string, 0, len(items))
				for _, item := range items {
					kinds = append(kinds, item.(map[string]any)["type"].(string))
				}
				want := "message,function_call,function_call_output"
				if got := strings.Join(kinds, ","); got != want {
					t.Fatalf("input item types = %s, want %s", got, want)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := tc.dialect.Body(req)
			if err != nil {
				t.Fatalf("body: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if body["model"] != "m1" || body["stream"] != true {
				t.Fatalf("model/stream missing: %s", raw)
			}
			if _, ok := body["tools"]; !ok {
				t.Fatalf("tools missing: %s", raw)
			}
			tc.check(t, body)
		})
	}
}

func TestChatCompletionsHoistsSystemMessages(t *testing.T) {
	req := Request{Model: "m", System: " base ", Messages: []Message{
		{Role: "user", Content: "first"},
		{Role: "system", Content: "summary"},
		{Role: "assistant", Content: "answer"},
		{Role: "system", Content: "constraint"},
	}}
	raw, err := (&ChatCompletions{}).Body(req)
	if err != nil { t.Fatal(err) }
	var body struct { Messages []struct { Role, Content string } `json:"messages"` }
	if err := json.Unmarshal(raw, &body); err != nil { t.Fatal(err) }
	if len(body.Messages) != 3 || body.Messages[0].Role != "system" || body.Messages[0].Content != "base\n\nsummary\n\nconstraint" || body.Messages[1].Role != "user" || body.Messages[2].Role != "assistant" {
		t.Fatalf("unexpected messages: %#v", body.Messages)
	}
}

func TestBodiesRejectIncompleteRequests(t *testing.T) {
	dialects := map[string]Dialect{
		"chat_completions": &ChatCompletions{},
		"messages":         &Messages{},
		"responses":        &Responses{},
	}
	for name, d := range dialects {
		t.Run(name, func(t *testing.T) {
			if _, err := d.Body(Request{Messages: []Message{{Role: "user", Content: "x"}}}); err == nil {
				t.Fatal("expected missing model error")
			}
			if _, err := d.Body(Request{Model: "m"}); err == nil {
				t.Fatal("expected missing messages error")
			}
			if _, err := d.Body(Request{Model: "m", Messages: []Message{{Role: "alien", Content: "x"}}}); err == nil {
				t.Fatal("expected invalid role error")
			}
		})
	}
}

func TestChatCompletionsStream(t *testing.T) {
	dialect := &ChatCompletions{}
	events := summarize(collect(t, dialect, readFixture(t, "chat_completions.sse")))
	want := []string{
		"reasoning:plan ",
		"reasoning:steps",
		"text:Hello",
		"text: world",
		"start:call_s1/read_file",
		`args:call_s1:{"path":"a.txt"}`,
		"end:call_s1",
		"start:call_s2/list_dir",
		`args:call_s2:{"dir":"."}`,
		"end:call_s2",
		"usage:120/18/64/0",
		"done",
	}
	if got := strings.Join(events, "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("event sequence mismatch\n got:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if dialect.Skipped != 1 {
		t.Fatalf("skipped = %d, want 1", dialect.Skipped)
	}
}

func TestMessagesStream(t *testing.T) {
	dialect := &Messages{}
	events := summarize(collect(t, dialect, readFixture(t, "messages.sse")))
	want := []string{
		"reasoning:weigh ",
		"reasoning:options",
		"text:Reading ",
		"text:now.",
		"start:toolu_9/read_file",
		`args:toolu_9:{"path":`,
		`args:toolu_9:"a.txt"}`,
		"end:toolu_9",
		"usage:90/24/32/8",
		"done",
	}
	if got := strings.Join(events, "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("event sequence mismatch\n got:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if dialect.Skipped != 1 {
		t.Fatalf("skipped = %d, want 1", dialect.Skipped)
	}
}

func TestResponsesStream(t *testing.T) {
	dialect := &Responses{}
	events := summarize(collect(t, dialect, readFixture(t, "responses.sse")))
	want := []string{
		"reasoning:consider ",
		"reasoning:the repo",
		"text:Linting ",
		"text:the tree.",
		"start:call_r1/glob",
		`args:call_r1:{"pat`,
		`args:call_r1:tern":"*.go"}`,
		"end:call_r1",
		"usage:200/31/128/0",
		"done",
	}
	if got := strings.Join(events, "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("event sequence mismatch\n got:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if dialect.Skipped != 1 {
		t.Fatalf("skipped = %d, want 1", dialect.Skipped)
	}
}

// TestStreamEdgeCases covers framing details the happy-path fixtures miss.
func TestStreamEdgeCases(t *testing.T) {
	cases := []struct {
		name    string
		dialect Dialect
		body    string
		want    []string
		skipped int
	}{
		{
			name:    "chat comments and blank framing ignored",
			dialect: &ChatCompletions{},
			body: ": keep-alive\n\n" +
				"event: message_not_data\n" +
				"data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: [DONE]\n\n",
			want: []string{"text:a", "done"},
		},
		{
			name:    "chat stream without done marker fails",
			dialect: &ChatCompletions{},
			body:    "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n",
		},
		{
			name:    "chat argument fragments before identity buffer",
			dialect: &ChatCompletions{},
			body: "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{}\"}}]}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c9\",\"function\":{\"name\":\"noop\",\"arguments\":\"\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n" +
				"data: [DONE]\n\n",
			want: []string{"start:c9/noop", "args:c9:{}", "end:c9", "done"},
		},
		{
			name:    "chat name fragments and late id",
			dialect: &ChatCompletions{},
			body: "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"re\",\"arguments\":\"{\"}}]}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"ad\",\"arguments\":\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n" +
				"data: [DONE]\n\n",
			want: []string{"start:c1/read", "args:c1:{}", "end:c1", "done"},
		},
		{
			name:    "messages delta for unknown block is skipped",
			dialect: &Messages{},
			body: "data: {\"type\":\"content_block_delta\",\"index\":4,\"delta\":{\"type\":\"text_delta\",\"text\":\"ghost\"}}\n\n" +
				"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"hi\"}}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n",
			want:    []string{"text:hi", "done"},
			skipped: 1,
		},
		{
			name:    "messages provider error surfaces",
			dialect: &Messages{},
			body:    "data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n",
		},
		{
			name:    "chat id arriving before name is carried into start",
			dialect: &ChatCompletions{},
			body: "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_q\",\"type\":\"function\"}]}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"grep\",\"arguments\":\"{}\"}}]}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
				"data: [DONE]\n\n",
			want: []string{"start:call_q/grep", "args:call_q:{}", "end:call_q", "done"},
		},
		{
			name:    "messages output-only usage keeps input counters",
			dialect: &Messages{},
			body: "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":40,\"cache_read_input_tokens\":12}}}\n\n" +
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":7}}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n",
			want: []string{"usage:40/7/12/0", "done"},
		},
		{
			name:    "chat usage split across chunks merges",
			dialect: &ChatCompletions{},
			body: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11}}\n\n" +
				"data: {\"choices\":[],\"usage\":{\"completion_tokens\":3}}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: [DONE]\n\n",
			want: []string{"text:hi", "usage:11/3/0/0", "done"},
		},
		{
			name:    "responses arguments done supplies whole call",
			dialect: &Responses{},
			body: "data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\",\"id\":\"fc_2\",\"call_id\":\"call_z\",\"name\":\"bash\"}}\n\n" +
				"data: {\"type\":\"response.function_call_arguments.done\",\"item_id\":\"fc_2\",\"arguments\":\"{\\\"cmd\\\":\\\"ls\\\"}\"}\n\n" +
				"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":9,\"output_tokens\":2}}}\n\n",
			want: []string{"start:call_z/bash", `args:call_z:{"cmd":"ls"}`, "end:call_z", "usage:9/2/0/0", "done"},
		},
		{
			name:    "responses output text done is ignored",
			dialect: &Responses{},
			body: "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
				"data: {\"type\":\"response.output_text.done\",\"text\":\"hi\"}\n\n" +
				"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n",
			want: []string{"text:hi", "usage:5/1/0/0", "done"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var events []Event
			err := tc.dialect.Parse(strings.NewReader(tc.body), func(event Event) error {
				events = append(events, event)
				return nil
			})
			if tc.want == nil {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			got := strings.Join(summarize(events), "\n")
			if got != strings.Join(tc.want, "\n") {
				t.Fatalf("got:\n%s\nwant:\n%s", got, strings.Join(tc.want, "\n"))
			}
			if got := Skipped(tc.dialect); got != tc.skipped {
				t.Fatalf("skipped = %d, want %d", got, tc.skipped)
			}
		})
	}
}

func TestEmitErrorStopsParsing(t *testing.T) {
	stop := errors.New("stop here")
	var calls int
	err := (&ChatCompletions{}).Parse(strings.NewReader(
		"data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"content\":\"b\"}}]}\n\n"+
			"data: [DONE]\n\n"), func(Event) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("err = %v, want %v", err, stop)
	}
	if calls != 1 {
		t.Fatalf("emit called %d times, want 1", calls)
	}
}

func TestEmptyStreamIsAnError(t *testing.T) {
	for name, d := range map[string]Dialect{
		"chat_completions": &ChatCompletions{},
		"messages":         &Messages{},
		"responses":        &Responses{},
	} {
		t.Run(name, func(t *testing.T) {
			if err := d.Parse(strings.NewReader("\n\n"), func(Event) error { return nil }); err == nil {
				t.Fatal("expected empty stream error")
			}
		})
	}
}

func TestParseRejectsNilEmit(t *testing.T) {
	for name, d := range map[string]Dialect{
		"chat_completions": &ChatCompletions{},
		"messages":         &Messages{},
		"responses":        &Responses{},
	} {
		t.Run(name, func(t *testing.T) {
			if err := d.Parse(strings.NewReader(""), nil); err == nil {
				t.Fatal("expected nil emit error")
			}
		})
	}
}

func TestBodiesEncodeImages(t *testing.T) {
	url := "data:image/png;base64,aGVsbG8="
	for _, tc := range []struct {
		name      string
		d         Dialect
		key       string
		imageType string
	}{
		{"chat", &ChatCompletions{}, "messages", "image_url"},
		{"messages", &Messages{}, "messages", "image"},
		{"responses", &Responses{}, "input", "input_image"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := tc.d.Body(Request{Model: "m", Messages: []Message{{Role: "user", Content: "describe", Images: []string{url}}}})
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			items := body[tc.key].([]any)
			blocks := items[0].(map[string]any)["content"].([]any)
			if len(blocks) != 2 || blocks[0].(map[string]any)["text"] != "describe" {
				t.Fatalf("content: %s", raw)
			}
			image := blocks[1].(map[string]any)
			if image["type"] != tc.imageType {
				t.Fatalf("image: %s", raw)
			}
			switch tc.name {
			case "chat":
				if image["image_url"].(map[string]any)["url"] != url {
					t.Fatalf("image: %s", raw)
				}
			case "messages":
				source := image["source"].(map[string]any)
				if source["type"] != "base64" || source["media_type"] != "image/png" || source["data"] != "aGVsbG8=" {
					t.Fatalf("image: %s", raw)
				}
			case "responses":
				if image["image_url"] != url {
					t.Fatalf("image: %s", raw)
				}
			}
		})
	}
}

func TestTerminationReasonsAndRawFailure(t *testing.T) {
 for _, tc := range []struct{ raw, want string }{{"stop", "completed"}, {"length", "output_limit"}, {"max_tokens", "output_limit"}, {"refusal", "provider_rejected"}} {
  if got := Termination(normalizeStopReason(tc.raw)); got != tc.want { t.Errorf("%s: got %s, want %s", tc.raw, got, tc.want) }
 }
 raw := `{"type":"response.failed","response":{"error":{"code":"quota_exceeded"}}}`
 err := (&Responses{}).Parse(strings.NewReader("data: " + raw + "\n\n"), func(Event) error { return nil })
 var failure *ProviderError
 if !errors.As(err, &failure) || failure.Raw != raw { t.Fatalf("provider failure = %#v", err) }
}

func countCacheControls(v any) int {
	count := 0
	switch val := v.(type) {
	case map[string]any:
		if _, ok := val["cache_control"]; ok {
			count++
		}
		for _, child := range val {
			count += countCacheControls(child)
		}
	case []any:
		for _, child := range val {
			count += countCacheControls(child)
		}
	}
	return count
}

func TestMessagesPromptCachingAndDisableFlag(t *testing.T) {
	req := Request{
		Model:  "claude-sonnet-4-5",
		System: "system rules",
		Tools: []Tool{
			{Name: "read", Description: "read file", Parameters: json.RawMessage(`{"type":"object"}`)},
			{Name: "write", Description: "write file", Parameters: json.RawMessage(`{"type":"object"}`)},
		},
		Messages: []Message{
			{Role: "user", Content: "step 1"},
			{Role: "assistant", Content: "calling read", ToolCalls: []ToolCall{{ID: "c1", Name: "read", Arguments: json.RawMessage(`{}`)}}},
			{Role: "tool", ToolCallID: "c1", Content: "file a"},
			{Role: "assistant", Content: "calling write", ToolCalls: []ToolCall{{ID: "c2", Name: "write", Arguments: json.RawMessage(`{}`)}}},
			{Role: "tool", ToolCallID: "c2", Content: "ok"},
		},
	}

	raw, err := (&Messages{}).Body(req)
	if err != nil {
		t.Fatalf("Body: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := countCacheControls(payload); got != 4 {
		t.Fatalf("total cache_control count = %d, want 4; payload=%s", got, raw)
	}
	tools := payload["tools"].([]any)
	if tools[0].(map[string]any)["cache_control"] != nil {
		t.Fatalf("unexpected cache_control on first tool: %v", tools[0])
	}
	if tools[1].(map[string]any)["cache_control"] == nil {
		t.Fatalf("expected cache_control on last tool: %v", tools[1])
	}
	sysBlocks := payload["system"].([]any)
	if sysBlocks[0].(map[string]any)["cache_control"] == nil {
		t.Fatalf("expected cache_control on system block: %v", sysBlocks[0])
	}
	msgs := payload["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("messages len = %d, want 5", len(msgs))
	}
	// len-3 (index 2: first tool_result) and len-1 (index 4: last tool_result) should have cache_control
	if msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)["cache_control"] == nil {
		t.Fatalf("expected cache_control on len-3 message: %v", msgs[2])
	}
	if msgs[4].(map[string]any)["content"].([]any)[0].(map[string]any)["cache_control"] == nil {
		t.Fatalf("expected cache_control on last message: %v", msgs[4])
	}

	// String content on last message gets promoted to structured text block with cache_control.
	strReq := Request{
		Model: "claude-sonnet-4-5",
		Messages: []Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "hi"},
			{Role: "user", Content: "follow up"},
		},
	}
	strRaw, err := (&Messages{}).Body(strReq)
	if err != nil {
		t.Fatalf("str Body: %v", err)
	}
	var strPayload map[string]any
	if err := json.Unmarshal(strRaw, &strPayload); err != nil {
		t.Fatal(err)
	}
	if got := countCacheControls(strPayload); got != 2 {
		t.Fatalf("str payload cache_control count = %d, want 2", got)
	}
	strMsgs := strPayload["messages"].([]any)
	lastBlocks, ok := strMsgs[2].(map[string]any)["content"].([]any)
	if !ok || len(lastBlocks) != 1 || lastBlocks[0].(map[string]any)["cache_control"] == nil {
		t.Fatalf("expected string content converted to block with cache_control: %v", strMsgs[2])
	}

	// DisableCacheControl strips all cache_control markers cleanly.
	req.DisableCacheControl = true
	disabledRaw, err := (&Messages{}).Body(req)
	if err != nil {
		t.Fatalf("disabled Body: %v", err)
	}
	var disabledPayload map[string]any
	if err := json.Unmarshal(disabledRaw, &disabledPayload); err != nil {
		t.Fatal(err)
	}
	if got := countCacheControls(disabledPayload); got != 0 {
		t.Fatalf("disabled cache_control count = %d, want 0; payload=%s", got, disabledRaw)
	}
	if disabledPayload["system"] != "system rules" {
		t.Fatalf("disabled system = %v, want bare string", disabledPayload["system"])
	}
}

func TestMessagesEmptyTextBlockNotMarkedForCache(t *testing.T) {
	raw, err := (&Messages{}).Body(Request{
		Model: "claude-sonnet-4-5",
		Messages: []Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", Content: ""},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"text":""`) {
		t.Fatalf("empty assistant text block must never be emitted: %s", raw)
	}
	var payload struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Messages) != 1 || payload.Messages[0].Role != "user" {
		t.Fatalf("empty assistant message must be omitted, got %+v", payload.Messages)
	}

	// Thinking-only assistant blocks must never receive cache_control.
	rawThinkingOnly, err := (&Messages{}).Body(Request{
		Model: "claude-sonnet-4-5",
		Messages: []Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", ThinkingBlocks: []ThinkingBlock{{Type: "thinking", Thinking: "hmm", Signature: "sig_1"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var tp struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(rawThinkingOnly, &tp); err != nil {
		t.Fatal(err)
	}
	if len(tp.Messages) != 2 || tp.Messages[1].Content[0]["cache_control"] != nil {
		t.Fatalf("thinking block must not receive cache_control: %s", rawThinkingOnly)
	}
}

func TestMessagesMergesConsecutiveToolResults(t *testing.T) {
	raw, err := (&Messages{}).Body(Request{
		Model: "claude-sonnet-4-5",
		Messages: []Message{
			{Role: "user", Content: "check files"},
			{Role: "assistant", ToolCalls: []ToolCall{
				{ID: "c1", Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)},
				{ID: "c2", Name: "read", Arguments: json.RawMessage(`{"path":"b"}`)},
			}},
			{Role: "tool", ToolCallID: "c1", Content: "alpha"},
			{Role: "tool", ToolCallID: "c2", Content: "beta"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type         string         `json:"type"`
				ToolUseID    string         `json:"tool_use_id"`
				Content      string         `json:"content"`
				CacheControl map[string]any `json:"cache_control"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Messages) != 3 {
		t.Fatalf("messages len = %d, want 3 (merged tool_results)", len(payload.Messages))
	}
	last := payload.Messages[2]
	if last.Role != "user" || len(last.Content) != 2 {
		t.Fatalf("merged message = %+v", last)
	}
	if last.Content[0].ToolUseID != "c1" || last.Content[0].Content != "alpha" || last.Content[0].CacheControl != nil {
		t.Fatalf("first block = %+v", last.Content[0])
	}
	if last.Content[1].ToolUseID != "c2" || last.Content[1].Content != "beta" || last.Content[1].CacheControl == nil {
		t.Fatalf("second block = %+v", last.Content[1])
	}
}

func TestResponsesPromptCacheKey(t *testing.T) {
	raw, err := (&Responses{}).Body(Request{
		Model:    "gpt-5",
		CacheKey: "conv-abc-123",
		Messages: []Message{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body["prompt_cache_key"] != "conv-abc-123" {
		t.Fatalf("prompt_cache_key = %v, want conv-abc-123", body["prompt_cache_key"])
	}

	rawNoKey, err := (&Responses{}).Body(Request{
		Model:    "gpt-5",
		Messages: []Message{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var bodyNoKey map[string]any
	if err := json.Unmarshal(rawNoKey, &bodyNoKey); err != nil {
		t.Fatal(err)
	}
	if _, present := bodyNoKey["prompt_cache_key"]; present {
		t.Fatalf("unexpected prompt_cache_key when empty: %v", bodyNoKey)
	}
}

func TestResponsesCodexModeBody(t *testing.T) {
	raw, err := (&Responses{Codex: true}).Body(Request{
		Model:     "gpt-5.3-codex",
		MaxTokens: 4096,
		Messages:  []Message{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("Codex Body: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body["store"] != false {
		t.Fatalf("store = %v, want false", body["store"])
	}
	if body["stream"] != true {
		t.Fatalf("stream = %v, want true", body["stream"])
	}
	if instr, ok := body["instructions"].(string); !ok || strings.TrimSpace(instr) == "" {
		t.Fatalf("instructions = %v, want non-empty default", body["instructions"])
	}
	if _, present := body["max_output_tokens"]; present {
		t.Fatalf("unexpected max_output_tokens on Codex Responses body: %v", body["max_output_tokens"])
	}

	rawCustom, err := (&Responses{Codex: true}).Body(Request{
		Model:    "gpt-5.3-codex",
		System:   "be concise",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var bodyCustom map[string]any
	if err := json.Unmarshal(rawCustom, &bodyCustom); err != nil {
		t.Fatal(err)
	}
	if bodyCustom["instructions"] != "be concise" {
		t.Fatalf("instructions = %v, want be concise", bodyCustom["instructions"])
	}
}

func TestChatCompletionsMultiProviderCacheUsage(t *testing.T) {
	cases := []struct {
		name      string
		usageJSON string
		want      string
	}{
		{
			name:      "openai prompt_tokens_details",
			usageJSON: `{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":80}}`,
			want:      "usage:100/20/80/0",
		},
		{
			name:      "deepseek prompt_cache_hit_tokens",
			usageJSON: `{"prompt_tokens":150,"completion_tokens":30,"prompt_cache_hit_tokens":128}`,
			want:      "usage:150/30/128/0",
		},
		{
			name:      "anthropic-via-openai relay cache_read and cache_creation",
			usageJSON: `{"prompt_tokens":200,"completion_tokens":40,"cache_read_input_tokens":140,"cache_creation_input_tokens":25}`,
			want:      "usage:200/40/140/25",
		},
		{
			name:      "no double count when multiple fields present",
			usageJSON: `{"prompt_tokens":120,"completion_tokens":15,"prompt_tokens_details":{"cached_tokens":60},"prompt_cache_hit_tokens":60,"cache_read_input_tokens":60}`,
			want:      "usage:120/15/60/0",
		},
		{
			name:      "fallback to cached_content_token_count when cached_tokens is zero",
			usageJSON: `{"prompt_tokens":120,"completion_tokens":15,"prompt_tokens_details":{"cached_tokens":0},"cached_content_token_count":90}`,
			want:      "usage:120/15/90/0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sse := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: {\"choices\":[],\"usage\":" + tc.usageJSON + "}\n\n" +
				"data: [DONE]\n\n"
			events := summarize(collect(t, &ChatCompletions{}, sse))
			found := false
			for _, ev := range events {
				if strings.HasPrefix(ev, "usage:") {
					found = true
					if ev != tc.want {
						t.Fatalf("got %s, want %s", ev, tc.want)
					}
				}
			}
			if !found {
				t.Fatal("missing usage event")
			}
		})
	}
}

func TestMessagesEphemeralDynamicContextDoesNotShiftCacheControl(t *testing.T) {
	t.Run("tool_result-plus-ephemeral-merges-with-block-level-cache-control", func(t *testing.T) {
		req := Request{
			Model:  "claude-sonnet-4-5",
			System: "system rules",
			Tools:  []Tool{{Name: "read", Description: "read file", Parameters: json.RawMessage(`{"type":"object"}`)}},
			Messages: []Message{
				{Role: "user", Content: "step 1"},
				{Role: "assistant", Content: "calling read", ToolCalls: []ToolCall{{ID: "c1", Name: "read", Arguments: json.RawMessage(`{}`)}}},
				{Role: "tool", ToolCallID: "c1", Content: "file a"},
				{Role: "user", Content: "dynamic state round 1", Ephemeral: true},
			},
		}
		raw, err := (&Messages{}).Body(req)
		if err != nil {
			t.Fatalf("Body: %v", err)
		}
		var payload struct {
			Messages []struct {
				Role    string           `json:"role"`
				Content []map[string]any `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(payload.Messages) != 3 {
			t.Fatalf("messages len = %d, want 3 (strict user/assistant alternation): %s", len(payload.Messages), raw)
		}
		last := payload.Messages[2]
		if last.Role != "user" || len(last.Content) != 2 {
			t.Fatalf("merged tail user message = %+v, want [tool_result, dynamic_text]", last)
		}
		if last.Content[0]["type"] != "tool_result" || last.Content[0]["cache_control"] == nil {
			t.Fatalf("expected cache_control on persistent tool_result block 0: %+v", last.Content[0])
		}
		if last.Content[1]["type"] != "text" || last.Content[1]["text"] != "dynamic state round 1" || last.Content[1]["cache_control"] != nil {
			t.Fatalf("ephemeral block 1 must not receive cache_control: %+v", last.Content[1])
		}
		// Persistent user message index 0 also receives the second message cache breakpoint.
		if payload.Messages[0].Content[0]["cache_control"] == nil {
			t.Fatalf("expected cache_control on persistent message 0: %+v", payload.Messages[0])
		}
	})

	t.Run("user-plus-ephemeral-merges-without-shifting-cache-control", func(t *testing.T) {
		req := Request{
			Model: "claude-sonnet-4-5",
			Messages: []Message{
				{Role: "user", Content: "what is the status?"},
				{Role: "user", Content: "<ade_status>running</ade_status>", Ephemeral: true},
			},
		}
		raw, err := (&Messages{}).Body(req)
		if err != nil {
			t.Fatalf("Body: %v", err)
		}
		var payload struct {
			Messages []struct {
				Role    string           `json:"role"`
				Content []map[string]any `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(payload.Messages) != 1 || payload.Messages[0].Role != "user" || len(payload.Messages[0].Content) != 2 {
			t.Fatalf("expected single merged user message with 2 blocks, got: %s", raw)
		}
		blocks := payload.Messages[0].Content
		if blocks[0]["text"] != "what is the status?" || blocks[0]["cache_control"] == nil {
			t.Fatalf("persistent block 0 must hold cache_control: %+v", blocks[0])
		}
		if blocks[1]["text"] != "<ade_status>running</ade_status>" || blocks[1]["cache_control"] != nil {
			t.Fatalf("ephemeral block 1 must not hold cache_control: %+v", blocks[1])
		}
	})
}

func TestMessagesThinkingBlockParseAndReplay(t *testing.T) {
	sse := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50,\"output_tokens\":1}}}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\",\"signature\":\"\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"step 1. \"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"step 2.\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig_part_1\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"_part_2\"}}\n\n" +
		"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"redacted_thinking\",\"data\":\"opaque_blob_xyz\"}}\n\n" +
		"data: {\"type\":\"content_block_stop\",\"index\":1}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"text\",\"text\":\"Checking.\"}}\n\n" +
		"data: {\"type\":\"content_block_stop\",\"index\":2}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":3,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"web_search\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":3,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\":\\\"go\\\"}\"}}\n\n" +
		"data: {\"type\":\"content_block_stop\",\"index\":3}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":40}}\n\n" +
		"data: {\"type\":\"message_stop\"}\n\n"

	d := &Messages{}
	events := collect(t, d, sse)
	if d.Skipped != 0 {
		t.Fatalf("Skipped = %d, want 0 (signature_delta and redacted_thinking must be parsed)", d.Skipped)
	}
	var gotBlocks []ThinkingBlock
	var reasoning strings.Builder
	for _, ev := range events {
		if ev.Kind == KindReasoning {
			reasoning.WriteString(ev.Text)
		}
		if ev.Kind == KindThinkingBlock && ev.ThinkingBlock != nil {
			gotBlocks = append(gotBlocks, *ev.ThinkingBlock)
		}
	}
	if reasoning.String() != "step 1. step 2." {
		t.Fatalf("reasoning = %q, want %q", reasoning.String(), "step 1. step 2.")
	}
	if len(gotBlocks) != 2 {
		t.Fatalf("thinking blocks = %+v, want 2", gotBlocks)
	}
	if gotBlocks[0].Type != "thinking" || gotBlocks[0].Thinking != "step 1. step 2." || gotBlocks[0].Signature != "sig_part_1_part_2" {
		t.Fatalf("block[0] = %+v", gotBlocks[0])
	}
	if gotBlocks[1].Type != "redacted_thinking" || gotBlocks[1].Data != "opaque_blob_xyz" {
		t.Fatalf("block[1] = %+v", gotBlocks[1])
	}

	// Replay unmodified thinking blocks ahead of text and tool_use in Messages.Body.
	raw, err := d.Body(Request{
		Model: "claude-haiku-5-5",
		Messages: []Message{
			{Role: "user", Content: "search go"},
			{
				Role:           "assistant",
				Content:        "Checking.",
				ThinkingBlocks: gotBlocks,
				ToolCalls:      []ToolCall{{ID: "toolu_1", Name: "web_search", Arguments: json.RawMessage(`{"q":"go"}`)}},
			},
			{Role: "tool", ToolCallID: "toolu_1", Content: "results"},
		},
	})
	if err != nil {
		t.Fatalf("Body: %v", err)
	}
	var payload struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Messages) != 3 {
		t.Fatalf("messages len = %d, want 3", len(payload.Messages))
	}
	asst := payload.Messages[1].Content
	if len(asst) != 4 {
		t.Fatalf("assistant content blocks = %+v, want 4", asst)
	}
	if asst[0]["type"] != "thinking" || asst[0]["thinking"] != "step 1. step 2." || asst[0]["signature"] != "sig_part_1_part_2" {
		t.Fatalf("block[0] = %+v", asst[0])
	}
	if asst[1]["type"] != "redacted_thinking" || asst[1]["data"] != "opaque_blob_xyz" {
		t.Fatalf("block[1] = %+v", asst[1])
	}
	if asst[2]["type"] != "text" || asst[2]["text"] != "Checking." {
		t.Fatalf("block[2] = %+v", asst[2])
	}
	if asst[3]["type"] != "tool_use" || asst[3]["id"] != "toolu_1" {
		t.Fatalf("block[3] = %+v", asst[3])
	}
}

func TestMessagesMergesConsecutivePersistentUserAndToolMessages(t *testing.T) {
	req := Request{
		Model: "claude-sonnet-4-5",
		Messages: []Message{
			{Role: "user", Content: "整理周报"},
			{Role: "assistant", Content: "读取中", ToolCalls: []ToolCall{{ID: "c1", Name: "read", Arguments: json.RawMessage(`{}`)}}},
			{Role: "tool", ToolCallID: "c1", Content: "report data"},
			{Role: "user", Content: "只写客户端"},
			{Role: "user", Content: "用中文"},
			{Role: "user", Content: "先别发"},
		},
	}
	raw, err := (&Messages{}).Body(req)
	if err != nil {
		t.Fatalf("Body: %v", err)
	}
	var payload struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(payload.Messages) != 3 {
		t.Fatalf("messages len = %d, want 3 (strict user/assistant alternation): %s", len(payload.Messages), raw)
	}
	last := payload.Messages[2]
	if last.Role != "user" || len(last.Content) != 4 {
		t.Fatalf("merged user message = %+v, want 1 tool_result + 3 text blocks", last)
	}
	if last.Content[0]["type"] != "tool_result" || last.Content[1]["text"] != "只写客户端" || last.Content[2]["text"] != "用中文" || last.Content[3]["text"] != "先别发" {
		t.Fatalf("unexpected merged block order: %+v", last.Content)
	}
}

func TestMessagesUsageZeroDoesNotOverwritePositiveCounts(t *testing.T) {
	sse := "event: message_start\n" +
		"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":12,\"cache_read_input_tokens\":900,\"cache_creation_input_tokens\":100}}}\n\n" +
		"event: content_block_start\n" +
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
		"event: content_block_stop\n" +
		"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":0,\"output_tokens\":25,\"cache_read_input_tokens\":0,\"cache_creation_input_tokens\":0}}\n\n" +
		"event: message_stop\n" +
		"data: {\"type\":\"message_stop\"}\n\n"

	events := summarize(collect(t, &Messages{}, sse))
	want := "usage:12/25/900/100"
	found := false
	for _, ev := range events {
		if strings.HasPrefix(ev, "usage:") {
			found = true
			if ev != want {
				t.Fatalf("got %s, want %s (zero in message_delta should not overwrite message_start)", ev, want)
			}
		}
	}
	if !found {
		t.Fatal("missing usage event")
	}
}

func TestUsageCacheFieldVariantsAndRelayAccounting(t *testing.T) {
	t.Run("chat-top-level-cached-tokens-and-details-cache-write", func(t *testing.T) {
		sse := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":20,\"cached_tokens\":750,\"prompt_tokens_details\":{\"cache_write_tokens\":100}}}\n\n" +
			"data: [DONE]\n\n"
		var got *Usage
		for _, ev := range collect(t, &ChatCompletions{}, sse) {
			if ev.Kind == KindUsage {
				got = ev.Usage
			}
		}
		if got == nil || got.Input != 1000 || got.Output != 20 || got.CacheRead != 750 || got.CacheWrite != 100 || !got.InputIncludesCache {
			t.Fatalf("got usage %+v, want in=1000 out=20 cr=750 cw=100 includes=true", got)
		}
	})

	t.Run("chat-anthropic-relay-uncached-prompt-tokens-sets-includes-false", func(t *testing.T) {
		sse := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":30,\"cache_read_input_tokens\":5000,\"cache_creation_input_tokens\":200}}\n\n" +
			"data: [DONE]\n\n"
		var got *Usage
		for _, ev := range collect(t, &ChatCompletions{}, sse) {
			if ev.Kind == KindUsage {
				got = ev.Usage
			}
		}
		if got == nil || got.Input != 120 || got.CacheRead != 5000 || got.CacheWrite != 200 || got.InputIncludesCache {
			t.Fatalf("got usage %+v, want in=120 cr=5000 cw=200 includes=false", got)
		}
	})

	t.Run("responses-fallback-prompt-cache-hit-tokens", func(t *testing.T) {
		sse := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":800,\"output_tokens\":10,\"prompt_cache_hit_tokens\":640}}}\n\n"
		var got *Usage
		for _, ev := range collect(t, &Responses{}, sse) {
			if ev.Kind == KindUsage {
				got = ev.Usage
			}
		}
		if got == nil || got.Input != 800 || got.CacheRead != 640 || !got.InputIncludesCache {
			t.Fatalf("got usage %+v, want in=800 cr=640 includes=true", got)
		}
	})
}
