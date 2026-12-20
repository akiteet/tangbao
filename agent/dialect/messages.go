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
	switch typ, _ := block["type"].(string); typ {
	case "text":
		text, _ := block["text"].(string)
		return text != ""
	case "thinking", "redacted_thinking":
		return false
	default:
		return true
	}
}

type builtMessagesEntry struct {
	msg           map[string]any
	lastPersistAt int
}

func attachCacheControlToMessageAt(entry *builtMessagesEntry, idx int) bool {
	if entry == nil || idx < 0 {
		return false
	}
	switch content := entry.msg["content"].(type) {
	case string:
		if idx != 0 || content == "" {
			return false
		}
		entry.msg["content"] = []map[string]any{{
			"type":          "text",
			"text":          content,
			"cache_control": ephemeralCacheControl(),
		}}
		return true
	case []map[string]any:
		if idx >= len(content) || !isCacheableMessageBlock(content[idx]) {
			return false
		}
		content[idx]["cache_control"] = ephemeralCacheControl()
		return true
	default:
		return false
	}
}

func lastCacheableBlockIndex(blocks []map[string]any) int {
	for i := len(blocks) - 1; i >= 0; i-- {
		if isCacheableMessageBlock(blocks[i]) {
			return i
		}
	}
	return -1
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
		if c == "" {
			return nil
		}
		return []map[string]any{{"type": "text", "text": c}}
	default:
		return nil
	}
}

// Body builds a streaming /messages request. System prompts are hoisted out
// of the message list, all adjacent user/tool-result messages are merged into
// a single role:"user" content array for strict alternation while preserving
// block-level cache_control anchoring on persistent blocks, and unmodified
// thinking blocks are replayed ahead of assistant text/tool_use blocks.
func (m *Messages) Body(req Request) ([]byte, error) {
	if err := validateRequest(req); err != nil {
		return nil, err
	}
	system := strings.TrimSpace(req.System)
	built := make([]builtMessagesEntry, 0, len(req.Messages))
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
			if len(built) > 0 && built[len(built)-1].msg["role"] == "user" {
				last := &built[len(built)-1]
				existing := messageContentBlocks(last.msg["content"])
				newIdx := len(existing)
				last.msg["content"] = append(existing, block)
				if !msg.Ephemeral && isCacheableMessageBlock(block) {
					last.lastPersistAt = newIdx
				}
			} else {
				lp := -1
				if !msg.Ephemeral && isCacheableMessageBlock(block) {
					lp = 0
				}
				built = append(built, builtMessagesEntry{
					msg: map[string]any{
						"role":    "user",
						"content": []map[string]any{block},
					},
					lastPersistAt: lp,
				})
			}
		case "assistant":
			blocks := make([]map[string]any, 0, len(msg.ThinkingBlocks)+len(msg.ToolCalls)+1)
			for _, tb := range msg.ThinkingBlocks {
				switch tb.Type {
				case "thinking":
					if tb.Signature != "" {
						blocks = append(blocks, map[string]any{
							"type":      "thinking",
							"thinking":  tb.Thinking,
							"signature": tb.Signature,
						})
					}
				case "redacted_thinking":
					if tb.Data != "" {
						blocks = append(blocks, map[string]any{
							"type": "redacted_thinking",
							"data": tb.Data,
						})
					}
				}
			}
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
				continue
			}
			lp := -1
			if !msg.Ephemeral {
				lp = lastCacheableBlockIndex(blocks)
			}
			built = append(built, builtMessagesEntry{
				msg:           map[string]any{"role": "assistant", "content": blocks},
				lastPersistAt: lp,
			})
		default:
			content, err := UserContent(msg.Content, msg.Images, "messages")
			if err != nil {
				return nil, err
			}
			if len(built) > 0 && built[len(built)-1].msg["role"] == "user" {
				added := messageContentBlocks(content)
				if len(added) == 0 {
					continue
				}
				last := &built[len(built)-1]
				existing := messageContentBlocks(last.msg["content"])
				baseIdx := len(existing)
				last.msg["content"] = append(existing, added...)
				if !msg.Ephemeral {
					if rel := lastCacheableBlockIndex(added); rel >= 0 {
						last.lastPersistAt = baseIdx + rel
					}
				}
				continue
			}
			lp := -1
			if !msg.Ephemeral {
				switch c := content.(type) {
				case string:
					if c != "" {
						lp = 0
					}
				case []map[string]any:
					lp = lastCacheableBlockIndex(c)
				}
			}
			built = append(built, builtMessagesEntry{
				msg:           map[string]any{"role": "user", "content": content},
				lastPersistAt: lp,
			})
		}
	}
	if len(built) == 0 {
		return nil, errors.New("dialect: at least one non-system message is required")
	}
	messages := make([]map[string]any, len(built))
	for i := range built {
		messages[i] = built[i].msg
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
	if remaining > 0 && len(built) > 0 {
		msgBudget := min(remaining, 2)
		lastPersist := -1
		for i := len(built) - 1; i >= 0; i-- {
			if built[i].lastPersistAt >= 0 {
				lastPersist = i
				break
			}
		}
		if lastPersist >= 0 {
			targets := []int{lastPersist}
			if lastPersist >= 2 && msgBudget > 1 {
				targets = append(targets, lastPersist-2)
			}
			for _, idx := range targets {
				if msgBudget <= 0 || remaining <= 0 {
					break
				}
				if attachCacheControlToMessageAt(&built[idx], built[idx].lastPersistAt) {
					msgBudget--
					remaining--
				}
			}
		} else if attachCacheControlToMessage(built[len(built)-1].msg) {
			remaining--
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
		Type      string `json:"type"`
		ID        string `json:"id"`
		Name      string `json:"name"`
		Text      string `json:"text"`
		Thinking  string `json:"thinking"`
		Signature string `json:"signature"`
		Data      string `json:"data"`
	} `json:"content_block"`
	// Delta is set on content_block_delta and message_delta.
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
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

type thinkingBlockState struct {
	typ       string
	thinking  strings.Builder
	signature strings.Builder
	data      string
}

func (t *thinkingBlockState) block() ThinkingBlock {
	if t.typ == "redacted_thinking" {
		return ThinkingBlock{Type: "redacted_thinking", Data: t.data}
	}
	return ThinkingBlock{
		Type:      "thinking",
		Thinking:  t.thinking.String(),
		Signature: t.signature.String(),
	}
}

func (t *thinkingBlockState) emit(emit func(Event) error) error {
	block := t.block()
	if !block.Valid() {
		return nil
	}
	return emit(Event{Kind: KindThinkingBlock, ThinkingBlock: &block})
}

func (m *Messages) ParseEvents(stream EventStream, emit func(Event) error) error {
	m.Skipped = 0
	if emit == nil {
		return errors.New("dialect: emit is required")
	}
	// blocks holds tool_use calls only; thinking holds active thinking/redacted_thinking
	// blocks; known tracks every open block index so a delta for a never-started
	// index is reported as malformed.
	blocks := make(map[int]*toolCallState)
	thinking := make(map[int]*thinkingBlockState)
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
				tb := &thinkingBlockState{typ: "thinking"}
				if event.ContentBlock.Thinking != "" {
					tb.thinking.WriteString(event.ContentBlock.Thinking)
				}
				if event.ContentBlock.Signature != "" {
					tb.signature.WriteString(event.ContentBlock.Signature)
				}
				thinking[event.Index] = tb
				if event.ContentBlock.Thinking != "" {
					if err := emit(Event{Kind: KindReasoning, Text: event.ContentBlock.Thinking}); err != nil {
						return err
					}
				}
			case "redacted_thinking":
				thinking[event.Index] = &thinkingBlockState{
					typ:  "redacted_thinking",
					data: event.ContentBlock.Data,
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
				if tb := thinking[event.Index]; tb != nil && tb.typ == "thinking" {
					tb.thinking.WriteString(event.Delta.Thinking)
				}
				if event.Delta.Thinking != "" {
					if err := emit(Event{Kind: KindReasoning, Text: event.Delta.Thinking}); err != nil {
						return err
					}
				}
			case "signature_delta":
				tb := thinking[event.Index]
				if tb == nil || tb.typ != "thinking" {
					return errSkipEvent
				}
				tb.signature.WriteString(event.Delta.Signature)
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
			if tb, ok := thinking[event.Index]; ok {
				delete(thinking, event.Index)
				if err := tb.emit(emit); err != nil {
					return err
				}
			}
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
			if err := closeThinkingBlocks(thinking, emit); err != nil {
				return err
			}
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

// closeThinkingBlocks flushes any thinking block still open when message_stop arrives.
func closeThinkingBlocks(blocks map[int]*thinkingBlockState, emit func(Event) error) error {
	if len(blocks) == 0 {
		return nil
	}
	indexes := make([]int, 0, len(blocks))
	for index := range blocks {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	for _, index := range indexes {
		if err := blocks[index].emit(emit); err != nil {
			return err
		}
		delete(blocks, index)
	}
	return nil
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
