package dialect

import (
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
)

// Messages speaks the Anthropic Messages streaming protocol.
type Messages struct {
	// Skipped counts malformed SSE events ignored by the last Parse call.
	Skipped int
}

// defaultMessagesMaxTokens is the protocol's mandatory max_tokens value when
// the caller leaves it unset.
const defaultMessagesMaxTokens = 4096

// maxAnthropicCacheBreakpoints is Anthropic's hard limit on cache_control markers
// across tools, system blocks, and conversation messages in a single request.
const maxAnthropicCacheBreakpoints = 4

func ephemeralCacheControl() map[string]any {
	return map[string]any{"type": "ephemeral"}
}

func isCacheableMessageBlock(block map[string]any) bool {
	if block == nil {
		return false
	}
	if typ, _ := block["type"].(string); typ == "text" {
		text, _ := block["text"].(string)
		return text != ""
	}
	return true
}

func attachCacheControlToMessage(msg map[string]any) bool {
	switch content := msg["content"].(type) {
	case string:
		if content == "" {
			return false
		}
		msg["content"] = []map[string]any{{
			"type":          "text",
			"text":          content,
			"cache_control": ephemeralCacheControl(),
		}}
		return true
	case []map[string]any:
		for i := len(content) - 1; i >= 0; i-- {
			if isCacheableMessageBlock(content[i]) {
				content[i]["cache_control"] = ephemeralCacheControl()
				return true
			}
		}
		return false
	default:
		return false
	}
}

func messageContentBlocks(content any) []map[string]any {
	switch c := content.(type) {
	case []map[string]any:
		return c
	case string:
		return []map[string]any{{"type": "text", "text": c}}
	default:
		return nil
	}
}

// Body builds a streaming /messages request. System prompts are hoisted out
// of the message list, consecutive tool results and same-persistence user
// messages are merged into ordered content blocks, and explicit ephemeral
// cache_control breakpoints are attached unless disabled.
func (m *Messages) Body(req Request) ([]byte, error) {
	if err := validateRequest(req); err != nil {
		return nil, err
	}
	system := strings.TrimSpace(req.System)
	messages := make([]map[string]any, 0, len(req.Messages))
	ephemeral := make([]bool, 0, len(req.Messages))
	prevWasTool := false
	for _, msg := range req.Messages {
		switch msg.Role {
		case "system":
			if msg.Content != "" {
				if system != "" {
					system += "\n\n"
				}
				system += msg.Content
			}
		case "tool":
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": msg.ToolCallID,
				"content":     msg.Content,
			}
			if prevWasTool && len(messages) > 0 {
				existing := messages[len(messages)-1]["content"].([]map[string]any)
				messages[len(messages)-1]["content"] = append(existing, block)
				if !msg.Ephemeral {
					ephemeral[len(ephemeral)-1] = false
				}
			} else {
				messages = append(messages, map[string]any{
					"role":    "user",
					"content": []map[string]any{block},
				})
				ephemeral = append(ephemeral, msg.Ephemeral)
				prevWasTool = true
			}
		case "assistant":
			prevWasTool = false
			blocks := make([]map[string]any, 0, len(msg.ToolCalls)+1)
			if msg.Content != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": msg.Content})
			}
			for _, call := range msg.ToolCalls {
				var input any = map[string]any{}
				if raw := parseArguments(call.Arguments); len(raw) > 0 {
					var decoded any
					if json.Unmarshal(raw, &decoded) == nil {
						input = decoded
					}
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    call.ID,
					"name":  call.Name,
					"input": input,
				})
			}
			if len(blocks) == 0 {
				blocks = append(blocks, map[string]any{"type": "text", "text": ""})
			}
			messages = append(messages, map[string]any{"role": "assistant", "content": blocks})
			ephemeral = append(ephemeral, msg.Ephemeral)
		default:
			prevWasTool = false
			content, err := UserContent(msg.Content, msg.Images, "messages")
			if err != nil {
				return nil, err
			}
			if len(messages) > 0 && messages[len(messages)-1]["role"] == "user" && ephemeral[len(ephemeral)-1] == msg.Ephemeral {
				existing := messageContentBlocks(messages[len(messages)-1]["content"])
				added := messageContentBlocks(content)
				messages[len(messages)-1]["content"] = append(existing, added...)
				continue
			}
			messages = append(messages, map[string]any{"role": "user", "content": content})
			ephemeral = append(ephemeral, msg.Ephemeral)
		}
	}
	if len(messages) == 0 {
		return nil, errors.New("dialect: at least one non-system message is required")
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMessagesMaxTokens
	}
	remaining := maxAnthropicCacheBreakpoints
	if req.DisableCacheControl {
		remaining = 0
	}
	payload := map[string]any{
		"model":      req.Model,
		"messages":   messages,
		"max_tokens": maxTokens,
		"stream":     true,
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, tool := range req.Tools {
			tools = append(tools, map[string]any{
				"name":         tool.Name,
				"description":  tool.Description,
				"input_schema": parseArguments(tool.Parameters),
			})
		}
		if remaining > 0 {
			tools[len(tools)-1]["cache_control"] = ephemeralCacheControl()
			remaining--
		}
		payload["tools"] = tools
	}
	if system != "" {
		if req.DisableCacheControl {
			payload["system"] = system
		} else {
			block := map[string]any{"type": "text", "text": system}
			if remaining > 0 {
				block["cache_control"] = ephemeralCacheControl()
				remaining--
			}
			payload["system"] = []map[string]any{block}
		}
	}
	if remaining > 0 && len(messages) > 0 {
		msgBudget := min(remaining, 2)
		lastPersist := -1
		for i := len(messages) - 1; i >= 0; i-- {
			if !ephemeral[i] {
				lastPersist = i
				break
			}
		}
		var targets []int
		if lastPersist >= 0 {
			targets = append(targets, lastPersist)
			if lastPersist >= 2 && msgBudget > 1 {
				targets = append(targets, lastPersist-2)
			}
		} else {
			targets = append(targets, len(messages)-1)
		}
		for _, idx := range targets {
			if msgBudget <= 0 || remaining <= 0 {
				break
			}
			if attachCacheControlToMessage(messages[idx]) {
				msgBudget--
				remaining--
			}
		}
	}
	return json.Marshal(payload)
}

// messagesEvent covers every /messages SSE payload; unused fields stay zero.
type messagesEvent struct {
	Type  string `json:"type"`
	Index int    `json:"index"`
	// ContentBlock is set on content_block_start.
	ContentBlock struct {
		Type     string `json:"type"`
		ID       string `json:"id"`
		Name     string `json:"name"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	} `json:"content_block"`
	// Delta is set on content_block_delta and message_delta.
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	// Message is set on message_start.
	Message struct {
		Usage      messagesUsage `json:"usage"`
		StopReason string        `json:"stop_reason"`
	} `json:"message"`
	// Usage is set on message_delta.
	Usage *messagesUsage `json:"usage"`
}

// messagesUsage is the Anthropic token block. Input counts uncached prompt
// tokens only; cache reads and writes are reported alongside it, matching the
// protocol rather than folding them into Input.
type messagesUsage struct {
	InputTokens              *int `json:"input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
}

// Parse streams /messages events as normalized events. Tool calls are opened
// by content_block_start and closed by content_block_stop.
func (m *Messages) Parse(reader io.Reader, emit func(Event) error) error {
	return m.ParseEvents(ReadSSE(reader), emit)
}

func (m *Messages) ParseEvents(stream EventStream, emit func(Event) error) error {
	m.Skipped = 0
	if emit == nil {
		return errors.New("dialect: emit is required")
	}
	// blocks holds tool_use calls only; known tracks every open block index
	// so a delta for a never-started index is reported as malformed.
	blocks := make(map[int]*toolCallState)
	known := make(map[int]bool)
	usage := &Usage{}
	haveUsage := false
	var rawReason string
	skipped, err := stream(func(data string) error {
		var event messagesEvent
		if json.Unmarshal([]byte(data), &event) != nil {
			return errSkipEvent
		}
		if event.Type == "error" {
			return errors.New("dialect: provider error event")
		}
		switch event.Type {
		case "message_start":
			if event.Message.StopReason != "" {
				rawReason = event.Message.StopReason
			}
			haveUsage = applyMessagesUsage(usage, event.Message.Usage) || haveUsage
		case "content_block_start":
			known[event.Index] = true
			switch event.ContentBlock.Type {
			case "tool_use":
				state := &toolCallState{}
				state.addID(event.ContentBlock.ID)
				state.addName(event.ContentBlock.Name)
				blocks[event.Index] = state
				if err := state.start(emit); err != nil {
					return err
				}
			case "text":
				if event.ContentBlock.Text != "" {
					if err := emit(Event{Kind: KindText, Text: event.ContentBlock.Text}); err != nil {
						return err
					}
				}
			case "thinking":
				if event.ContentBlock.Thinking != "" {
					if err := emit(Event{Kind: KindReasoning, Text: event.ContentBlock.Thinking}); err != nil {
						return err
					}
				}
			}
		case "content_block_delta":
			if !known[event.Index] {
				return errSkipEvent
			}
			state := blocks[event.Index]
			switch event.Delta.Type {
			case "text_delta":
				if event.Delta.Text != "" {
					if err := emit(Event{Kind: KindText, Text: event.Delta.Text}); err != nil {
						return err
					}
				}
			case "thinking_delta":
				if event.Delta.Thinking != "" {
					if err := emit(Event{Kind: KindReasoning, Text: event.Delta.Thinking}); err != nil {
						return err
					}
				}
			case "input_json_delta":
				if state == nil {
					return errSkipEvent
				}
				if err := state.addArgs(event.Delta.PartialJSON, emit); err != nil {
					return err
				}
			default:
				return errSkipEvent
			}
		case "content_block_stop":
			if !known[event.Index] {
				return errSkipEvent
			}
			delete(known, event.Index)
			if state, ok := blocks[event.Index]; ok {
				delete(blocks, event.Index)
				if err := state.end(emit); err != nil {
					return err
				}
			}
		case "message_delta":
			if event.Delta.StopReason != "" {
				rawReason = event.Delta.StopReason
			}
			if event.Usage != nil {
				haveUsage = applyMessagesUsage(usage, *event.Usage) || haveUsage
			}
		case "message_stop":
			if err := closeBlocks(blocks, emit); err != nil {
				return err
			}
			if haveUsage {
				if err := emit(Event{Kind: KindUsage, Usage: usage}); err != nil {
					return err
				}
			}
			if err := emit(Event{Kind: KindDone, StopReason: normalizeStopReason(rawReason), RawStopReason: rawReason}); err != nil {
				return err
			}
			return errStopStream
		case "ping":
			// Keep-alive frame; carries nothing.
		default:
			return errSkipEvent
		}
		return nil
	})
	m.Skipped = skipped
	if errors.Is(err, errStopStream) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("dialect: stream ended before message_stop")
}

// applyMessagesUsage merges the counters one event reports and reports whether
// any were present. message_start carries input and cache counts while
// message_delta carries mostly output tokens, so absent fields are preserved
// instead of zeroing what an earlier event already established.
func applyMessagesUsage(dst *Usage, src messagesUsage) bool {
	seen := false
	if src.InputTokens != nil {
		if *src.InputTokens > 0 || dst.Input == 0 {
			dst.Input = *src.InputTokens
		}
		seen = true
	}
	if src.OutputTokens != nil {
		if *src.OutputTokens > 0 || dst.Output == 0 {
			dst.Output = *src.OutputTokens
		}
		seen = true
	}
	if src.CacheReadInputTokens != nil {
		dst.CacheReadReported = true
		if *src.CacheReadInputTokens > 0 || dst.CacheRead == 0 {
			dst.CacheRead = *src.CacheReadInputTokens
		}
		seen = true
	}
	if src.CacheCreationInputTokens != nil {
		if *src.CacheCreationInputTokens > 0 || dst.CacheWrite == 0 {
			dst.CacheWrite = *src.CacheCreationInputTokens
		}
		seen = true
	}
	return seen
}

// closeBlocks ends any tool call still open when the stream stops early.
func closeBlocks(blocks map[int]*toolCallState, emit func(Event) error) error {
	indexes := make([]int, 0, len(blocks))
	for index := range blocks {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	for _, index := range indexes {
		if err := blocks[index].end(emit); err != nil {
			return err
		}
	}
	return nil
}
