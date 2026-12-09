package dialect

import (
 "io"
	"encoding/json"
	"errors"
	"strings"
)

// Responses speaks the OpenAI Responses streaming protocol.
type Responses struct {
	// Codex enables ChatGPT Codex backend compatibility (store=false, required
	// instructions, and omitting max_output_tokens).
	Codex bool
	// Skipped counts malformed SSE events ignored by the last Parse call.
	Skipped int
}

// Body builds a streaming /responses request. The protocol takes a single
// instructions string plus an item list, so tool results and prior calls are
// encoded as their own items rather than message roles.
func (r *Responses) Body(req Request) ([]byte, error) {
	if err := validateRequest(req); err != nil {
		return nil, err
	}
	instructions := strings.TrimSpace(req.System)
	input := make([]map[string]any, 0, len(req.Messages))
	for _, msg := range req.Messages {
		switch msg.Role {
		case "system":
			if msg.Content != "" {
				if instructions != "" {
					instructions += "\n\n"
				}
				instructions += msg.Content
			}
		case "tool":
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": msg.ToolCallID,
				"output":  msg.Content,
			})
		case "assistant":
			if msg.Content != "" {
				input = append(input, map[string]any{
					"type":    "message",
					"role":    "assistant",
					"content": []map[string]any{{"type": "output_text", "text": msg.Content}},
				})
			}
			for _, call := range msg.ToolCalls {
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   call.ID,
					"name":      call.Name,
					"arguments": string(parseArguments(call.Arguments)),
				})
			}
		default:
			content, err := UserContent(msg.Content, msg.Images, "responses")
			if err != nil {
				return nil, err
			}
			input = append(input, map[string]any{
				"type": "message", "role": "user", "content": content,
			})
		}
	}
	if len(input) == 0 {
		return nil, errors.New("dialect: at least one non-system message is required")
	}
	payload := map[string]any{
		"model":  req.Model,
		"input":  input,
		"stream": true,
	}
	if r.Codex {
		payload["store"] = false
		payload["include"] = []string{"reasoning.encrypted_content"}
		payload["parallel_tool_calls"] = true
		if instructions == "" {
			instructions = "You are a helpful assistant."
		}
		payload["instructions"] = instructions
	} else {
		if instructions != "" {
			payload["instructions"] = instructions
		}
		if req.MaxTokens > 0 {
			payload["max_output_tokens"] = req.MaxTokens
		}
	}
	if req.CacheKey != "" {
		payload["prompt_cache_key"] = req.CacheKey
	}
	if len(req.Tools) > 0 || r.Codex {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, tool := range req.Tools {
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        tool.Name,
				"description": tool.Description,
				"parameters":  parseArguments(tool.Parameters),
			})
		}
		payload["tools"] = tools
	}
	return json.Marshal(payload)
}

// responsesEvent covers the Responses SSE payloads this dialect consumes.
type responsesEvent struct {
	Type   string `json:"type"`
	ItemID string `json:"item_id"`
	Delta  string `json:"delta"`
	// Arguments holds the complete argument string on arguments.done.
	Arguments string `json:"arguments"`
	Item      struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		CallID string `json:"call_id"`
		Name   string `json:"name"`
	} `json:"item"`
	Response struct {
		Usage *responsesUsage `json:"usage"`
		IncompleteDetails *struct { Reason string `json:"reason"` } `json:"incomplete_details"`
	} `json:"response"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// responsesUsage is the Responses token block.
type responsesUsage struct {
	InputTokens              *int `json:"input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	PromptCacheHitTokens     *int `json:"prompt_cache_hit_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	InputTokensDetails       *struct {
		CachedTokens *int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

func extractResponsesUsage(counted *responsesUsage) *Usage {
	if counted == nil {
		return nil
	}
	u := &Usage{InputIncludesCache: true}
	if counted.InputTokens != nil {
		u.Input = *counted.InputTokens
	}
	if counted.OutputTokens != nil {
		u.Output = *counted.OutputTokens
	}
	var cacheReadCandidates []*int
	if details := counted.InputTokensDetails; details != nil && details.CachedTokens != nil {
		cacheReadCandidates = append(cacheReadCandidates, details.CachedTokens)
	}
	if counted.PromptCacheHitTokens != nil {
		cacheReadCandidates = append(cacheReadCandidates, counted.PromptCacheHitTokens)
	}
	if counted.CacheReadInputTokens != nil {
		cacheReadCandidates = append(cacheReadCandidates, counted.CacheReadInputTokens)
	}
	u.CacheReadReported = len(cacheReadCandidates)>0
	for _, cand := range cacheReadCandidates {
		if *cand > 0 {
			u.CacheRead = *cand
			break
		}
	}
	if counted.CacheCreationInputTokens != nil {
		u.CacheWrite = *counted.CacheCreationInputTokens
	}
	if u.Input < u.CacheRead+u.CacheWrite {
		u.InputIncludesCache = false
	}
	return u
}

// Parse streams /responses events as normalized events.
func (r *Responses) Parse(reader io.Reader,emit func(Event)error)error{return r.ParseEvents(ReadSSE(reader),emit)}

func (r *Responses) ParseEvents(stream EventStream, emit func(Event) error) error {
	r.Skipped = 0
	if emit == nil {
		return errors.New("dialect: emit is required")
	}
	// Calls are keyed by item_id, which function_call_arguments events carry.
	calls := make(map[string]*toolCallState)
	order := make([]*toolCallState, 0, 2)
	var usage *Usage
	finish := func(reason StopReason, raw string) error {
		if err := endToolCalls(order, emit); err != nil {
			return err
		}
		if usage != nil {
			if err := emit(Event{Kind: KindUsage, Usage: usage}); err != nil {
				return err
			}
		}
		if err := emit(Event{Kind: KindDone, StopReason: reason, RawStopReason: raw}); err != nil { return err }
		return nil
	}
	skipped, err := stream(func(data string) error {
		var event responsesEvent
		if json.Unmarshal([]byte(data), &event) != nil {
			return errSkipEvent
		}
		if event.Type == "" {
			return errSkipEvent
		}
		switch event.Type {
		case "error", "response.failed":
			message := "dialect: provider error event"
			if event.Error != nil && event.Error.Message != "" { message = "dialect: provider error: " + event.Error.Message }
			return &ProviderError{Raw: data, Message: message}
		}
		switch event.Type {
		case "response.output_text.delta":
			if event.Delta != "" {
				if err := emit(Event{Kind: KindText, Text: event.Delta}); err != nil {
					return err
				}
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if event.Delta != "" {
				if err := emit(Event{Kind: KindReasoning, Text: event.Delta}); err != nil {
					return err
				}
			}
		case "response.output_item.added":
			if event.Item.Type != "function_call" {
				return nil
			}
			state := &toolCallState{}
			id := event.Item.CallID
			if id == "" {
				id = event.Item.ID
			}
			state.addID(id)
			state.addName(event.Item.Name)
			calls[event.Item.ID] = state
			order = append(order, state)
			return state.start(emit)
		case "response.function_call_arguments.delta":
			state, ok := calls[event.ItemID]
			if !ok {
				return errSkipEvent
			}
			return state.addArgs(event.Delta, emit)
		case "response.function_call_arguments.done":
			state, ok := calls[event.ItemID]
			if !ok {
				return errSkipEvent
			}
			// The done frame repeats the whole argument string. Only a call
			// that received no deltas needs it.
			if !state.gotArgs() && event.Arguments != "" {
				if err := emit(Event{Kind: KindToolArgs, ToolCallID: state.id.String(), ToolName: state.name.String(), ArgsFragment: event.Arguments}); err != nil {
					return err
				}
			}
			return state.end(emit)
		case "response.output_item.done":
			state, ok := calls[event.Item.ID]
			if !ok {
				return nil
			}
			return state.end(emit)
		case "response.completed":
			if extracted := extractResponsesUsage(event.Response.Usage); extracted != nil {
				usage = extracted
			}
			reason := StopStop
			if len(order) > 0 { reason = StopToolUse }
			if err := finish(reason, "completed"); err != nil {
				return err
			}
			return errStopStream
		case "response.incomplete":
			if extracted := extractResponsesUsage(event.Response.Usage); extracted != nil {
				usage = extracted
			}
			raw := ""
			if event.Response.IncompleteDetails != nil { raw = event.Response.IncompleteDetails.Reason }
			if err := finish(normalizeStopReason(raw), raw); err != nil {
				return err
			}
			return errStopStream
		default:
			// Lifecycle and delta types this dialect ignores.
		}
		return nil
	})
	r.Skipped = skipped
	if errors.Is(err, errStopStream) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("dialect: stream ended before response terminal event")
}
