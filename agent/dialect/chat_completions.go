package dialect

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// ChatCompletions speaks the OpenAI Chat Completions streaming protocol.
type ChatCompletions struct {
	// Skipped counts malformed SSE events ignored by the last Parse call.
	Skipped int
}

// Body builds a streaming chat-completions request.
func (c *ChatCompletions) Body(req Request) ([]byte, error) {
	if err := validateRequest(req); err != nil {
		return nil, err
	}
	system := strings.TrimSpace(req.System)
	for _, m := range req.Messages {
		if m.Role == "system" && m.Content != "" {
			if system != "" {
				system += "\n\n"
			}
			system += m.Content
		}
	}
	messages := make([]map[string]any, 0, len(req.Messages)+1)
	if system != "" {
		messages = append(messages, map[string]any{"role": "system", "content": system})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			messages = append(messages, map[string]any{"role": "tool", "tool_call_id": m.ToolCallID, "content": m.Content})
		case "assistant":
			entry := map[string]any{"role": "assistant", "content": m.Content}
			if len(m.ToolCalls) > 0 {
				calls := make([]map[string]any, 0, len(m.ToolCalls))
				for _, call := range m.ToolCalls {
					calls = append(calls, map[string]any{
						"id":   call.ID,
						"type": "function",
						"function": map[string]any{
							"name":      call.Name,
							"arguments": string(parseArguments(call.Arguments)),
						},
					})
				}
				entry["tool_calls"] = calls
			}
			messages = append(messages, entry)
		case "system":
			continue
		default:
			content, err := UserContent(m.Content, m.Images, "chat_completions")
			if err != nil {
				return nil, err
			}
			messages = append(messages, map[string]any{"role": "user", "content": content})
		}
	}
	payload := map[string]any{
		"model":          req.Model,
		"messages":       messages,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, tool := range req.Tools {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        tool.Name,
					"description": tool.Description,
					"parameters":  parseArguments(tool.Parameters),
				},
			})
		}
		payload["tools"] = tools
	}
	return json.Marshal(payload)
}

// chatChunk is one chat-completions SSE data payload.
type chatChunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			Reasoning string `json:"reasoning_content"`
			// reasoning is the DeepSeek-style alias some relays emit.
			ReasoningAlt string `json:"reasoning"`
			ToolCalls    []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *chatUsage `json:"usage"`
}

// chatUsage is the chat-completions token block.
type chatUsage struct {
	PromptTokens             *int `json:"prompt_tokens"`
	CompletionTokens         *int `json:"completion_tokens"`
	CachedTokens             *int `json:"cached_tokens"`
	PromptCacheHitTokens     *int `json:"prompt_cache_hit_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	CachedContentTokenCount  *int `json:"cached_content_token_count"`
	PromptTokensDetails      *struct {
		CachedTokens        *int `json:"cached_tokens"`
		CacheCreationTokens *int `json:"cache_creation_tokens"`
		CacheWriteTokens    *int `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
}

// Parse streams chat-completions chunks as normalized events.
func (c *ChatCompletions) Parse(reader io.Reader, emit func(Event) error) error {
	return c.ParseEvents(ReadSSE(reader), emit)
}

func (c *ChatCompletions) ParseEvents(stream EventStream, emit func(Event) error) error {
	c.Skipped = 0
	if emit == nil {
		return errors.New("dialect: emit is required")
	}
	calls := make(map[int]*toolCallState)
	order := make([]*toolCallState, 0, 2)
	var usage *Usage
	var rawReason string
	skipped, err := stream(func(data string) error {
		if data == "[DONE]" {
			if rawReason == "" {
				return errors.New("dialect: missing finish reason")
			}
			if err := endChatToolCalls(order, emit); err != nil {
				return err
			}
			if usage != nil {
				if err := emit(Event{Kind: KindUsage, Usage: usage}); err != nil {
					return err
				}
			}
			if err := emit(Event{Kind: KindDone, StopReason: normalizeStopReason(rawReason), RawStopReason: rawReason}); err != nil {
				return err
			}
			return errStopStream
		}
		var chunk chatChunk
		if json.Unmarshal([]byte(data), &chunk) != nil {
			return errSkipEvent
		}
		for _, choice := range chunk.Choices {
			delta := choice.Delta
			reasoning := delta.Reasoning
			if reasoning == "" {
				reasoning = delta.ReasoningAlt
			}
			if reasoning != "" {
				if err := emit(Event{Kind: KindReasoning, Text: reasoning}); err != nil {
					return err
				}
			}
			if delta.Content != "" {
				if err := emit(Event{Kind: KindText, Text: delta.Content}); err != nil {
					return err
				}
			}
			for _, fragment := range delta.ToolCalls {
				index := 0
				if fragment.Index != nil {
					index = *fragment.Index
				}
				state, ok := calls[index]
				if !ok {
					state = &toolCallState{}
					calls[index] = state
					order = append(order, state)
				}
				state.addID(fragment.ID)
				state.addName(fragment.Function.Name)
				// Wait until the call closes: IDs and function names can arrive in later fragments.
				if err := state.addArgs(fragment.Function.Arguments, emit); err != nil {
					return err
				}
			}
			if choice.FinishReason != "" {
				rawReason = choice.FinishReason
				if choice.FinishReason == "tool_calls" && len(order) == 0 {
					// Preserve a missing-call signal through adapters that only forward tool events.
					state := &toolCallState{}
					state.addID("__dialect_missing_tool_calls__")
					order = append(order, state)
				}
				if err := endChatToolCalls(order, emit); err != nil {
					return err
				}
			}
		}
		if chunk.Usage != nil {
			if usage == nil {
				usage = &Usage{InputIncludesCache: true}
			}
			if chunk.Usage.PromptTokens != nil {
				usage.Input = *chunk.Usage.PromptTokens
			}
			if chunk.Usage.CompletionTokens != nil {
				usage.Output = *chunk.Usage.CompletionTokens
			}
			var cacheReadCandidates []*int
			if details := chunk.Usage.PromptTokensDetails; details != nil && details.CachedTokens != nil {
				cacheReadCandidates = append(cacheReadCandidates, details.CachedTokens)
			}
			if chunk.Usage.CachedTokens != nil {
				cacheReadCandidates = append(cacheReadCandidates, chunk.Usage.CachedTokens)
			}
			if chunk.Usage.PromptCacheHitTokens != nil {
				cacheReadCandidates = append(cacheReadCandidates, chunk.Usage.PromptCacheHitTokens)
			}
			if chunk.Usage.CacheReadInputTokens != nil {
				cacheReadCandidates = append(cacheReadCandidates, chunk.Usage.CacheReadInputTokens)
			}
			if chunk.Usage.CachedContentTokenCount != nil {
				cacheReadCandidates = append(cacheReadCandidates, chunk.Usage.CachedContentTokenCount)
			}
			usage.CacheReadReported = usage.CacheReadReported || len(cacheReadCandidates) > 0
			for _, cand := range cacheReadCandidates {
				if *cand > 0 {
					usage.CacheRead = *cand
					break
				}
			}
			var cacheWriteCandidates []*int
			if chunk.Usage.CacheCreationInputTokens != nil {
				cacheWriteCandidates = append(cacheWriteCandidates, chunk.Usage.CacheCreationInputTokens)
			}
			if details := chunk.Usage.PromptTokensDetails; details != nil {
				if details.CacheCreationTokens != nil {
					cacheWriteCandidates = append(cacheWriteCandidates, details.CacheCreationTokens)
				}
				if details.CacheWriteTokens != nil {
					cacheWriteCandidates = append(cacheWriteCandidates, details.CacheWriteTokens)
				}
			}
			for _, cand := range cacheWriteCandidates {
				if *cand > 0 {
					usage.CacheWrite = *cand
					break
				}
			}
			// Some Anthropic-over-ChatCompletions relays report uncached input in
			// prompt_tokens while placing cached counts in cache_read_input_tokens /
			// cache_creation_input_tokens. A total cannot be smaller than its parts.
			usage.InputIncludesCache = usage.Input >= usage.CacheRead+usage.CacheWrite
		}
		return nil
	})
	c.Skipped = skipped
	if errors.Is(err, errStopStream) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("dialect: stream ended before [DONE]")
}

// endChatToolCalls normalizes empty provider arguments before emitting them.
func endChatToolCalls(calls []*toolCallState, emit func(Event) error) error {
	for _, call := range calls {
		if call.ended {
			continue
		}
		switch strings.TrimSpace(call.args.String()) {
		case "", `""`, "null":
			call.args.Reset()
			call.args.WriteString(`{}`)
		}
	}
	return endToolCalls(calls, emit)
}
