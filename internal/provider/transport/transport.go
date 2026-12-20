// Package transport executes provider streams through the shared dialects.
// It preserves provider authentication, bounded error redaction, and up to
// three retries for HTTP 429 and 5xx responses before stream parsing begins.
// Successful streams have a configurable 90-second default byte-idle timeout;
// active streams have no transport-imposed total generation deadline.
package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"tangbao/agent/dialect"
)

// Config selects a provider protocol, endpoint, credentials, and HTTP client.
// Client must be supplied by the caller. Context controls cancellation.
// IdleTimeout bounds time waiting for response bytes, not consumer processing.
// Nonpositive values use the default 90-second idle timeout.
type Config struct {
	Kind, BaseURL, Key, AccountID string
	Client                        *http.Client
	IdleTimeout                   time.Duration
}

func (t Config) headers() map[string]string {
	if t.Kind == "messages" {
		return map[string]string{"x-api-key": t.Key, "anthropic-version": "2023-06-01"}
	}
	headers := map[string]string{"Authorization": "Bearer " + t.Key}
	if t.Kind == "codex-oauth" {
		headers["originator"] = "codex_cli_rs"
		headers["User-Agent"] = "codex_cli_rs/" + DefaultCodexClientVersion
		headers["version"] = DefaultCodexClientVersion
		if accountID := resolveCodexAccountID(t.AccountID, t.Key); accountID != "" {
			headers["ChatGPT-Account-ID"] = accountID
		}
	}
	return headers
}

var sensitiveProviderField = regexp.MustCompile(`(?i)("(?:api[_-]?key|authorization|token|secret)"\s*:\s*")[^"]*(")`)
var sensitiveBearer = regexp.MustCompile(`(?i)bearer\s+[^\s"\\,}]+`)

// client applies the same redirect policy to every credentialed request.
func (t Config) client() (http.Client, error) {
	var c http.Client
	if t.Client == nil || t.Client.Transport == nil {
		return c, errors.New("provider transport required")
	}
	c = *t.Client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c, nil
}

// Request executes a bounded non-streaming provider request. Provider bodies and
// network errors are never exposed to callers; status errors share Stream's form.
func (t Config) Request(ctx context.Context, method, endpoint string, headers map[string]string, body []byte, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("invalid provider request")
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	client, err := t.client()
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("provider timed out")
		}
		return nil, errors.New("provider connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("provider HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, errors.New("provider response unreadable")
	}
	return data, nil
}

func isChatCompletionsKind(kind string) bool {
	return kind == "chat-completions" || kind == "custom" || kind == ""
}

func isOpenAICacheHost(endpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "api.openai.com" || strings.HasSuffix(host, ".openai.azure.com")
}

// trailingToolLoopHasThinking reports whether every assistant tool_use message
// in the trailing Anthropic tool-use loop (since the last non-tool_result user
// turn) starts with a thinking or redacted_thinking block. When false (for
// example, legacy sessions or mid-turn model/provider switches), enabling
// Anthropic extended thinking would violate the Messages API contract.
func trailingToolLoopHasThinking(payload map[string]any) bool {
	msgs, ok := payload["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return true
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		msg, ok := msgs[i].(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		switch role {
		case "user":
			blocks, ok := msg["content"].([]any)
			if !ok {
				// Plain string user message starts the current user turn.
				return true
			}
			hasToolResult := false
			for _, raw := range blocks {
				if blk, ok := raw.(map[string]any); ok {
					if typ, _ := blk["type"].(string); typ == "tool_result" {
						hasToolResult = true
						break
					}
				}
			}
			if !hasToolResult {
				return true
			}
		case "assistant":
			blocks, ok := msg["content"].([]any)
			if !ok || len(blocks) == 0 {
				continue
			}
			hasToolUse := false
			for _, raw := range blocks {
				if blk, ok := raw.(map[string]any); ok {
					if typ, _ := blk["type"].(string); typ == "tool_use" {
						hasToolUse = true
						break
					}
				}
			}
			if !hasToolUse {
				continue
			}
			first, _ := blocks[0].(map[string]any)
			firstType, _ := first["type"].(string)
			if firstType != "thinking" && firstType != "redacted_thinking" {
				return false
			}
		}
	}
	return true
}

func isThinkingRejection400(data []byte) bool {
	lower := strings.ToLower(string(data))
	return strings.Contains(lower, "thinking") ||
		strings.Contains(lower, "budget_tokens") ||
		strings.Contains(lower, "signature")
}

func stripRequestThinkingBlocks(req dialect.Request) dialect.Request {
	msgs := make([]dialect.Message, len(req.Messages))
	copy(msgs, req.Messages)
	for i := range msgs {
		msgs[i].ThinkingBlocks = nil
	}
	req.Messages = msgs
	return req
}

func buildStreamBody(d dialect.Dialect, kind, endpoint string, request dialect.Request, effort string, maxOutput int, disableThinking bool) ([]byte, bool, bool, error) {
	if request.MaxTokens <= 0 {
		if maxOutput > 0 {
			request.MaxTokens = maxOutput
		} else {
			request.MaxTokens = 16384
		}
	}
	body, err := d.Body(request)
	if err != nil {
		return nil, false, false, err
	}
	effort = strings.ToLower(strings.TrimSpace(effort))
	budget := map[string]int{
		"minimal": 1024,
		"low":     1024,
		"medium":  4096,
		"high":    8192,
		"xhigh":   16384,
		"max":     16384,
	}[effort]
	if disableThinking {
		budget = 0
	}
	injectChatCacheKey := isChatCompletionsKind(kind) && request.CacheKey != "" && isOpenAICacheHost(endpoint)
	hasCacheFields := injectChatCacheKey ||
		((kind == "responses" || kind == "codex-oauth") && request.CacheKey != "") ||
		(kind == "messages" && !request.DisableCacheControl)
	hasThinking := false
	if budget > 0 || injectChatCacheKey {
		var payload map[string]any
		if err = json.Unmarshal(body, &payload); err != nil {
			return nil, false, false, err
		}
		if injectChatCacheKey {
			payload["prompt_cache_key"] = request.CacheKey
		}
		if budget > 0 {
			switch kind {
			case "messages":
				if trailingToolLoopHasThinking(payload) {
					if maxOutput == 0 {
						payload["max_tokens"] = max(request.MaxTokens, budget+16384)
						payload["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
						hasThinking = true
					} else {
						minBody := 8192
						if maxOutput < 16384 {
							minBody = maxOutput / 2
						}
						maxTokens := min(max(request.MaxTokens, budget+minBody), maxOutput)
						payload["max_tokens"] = maxTokens
						thinkingBudget := min(budget, maxTokens-minBody)
						if thinkingBudget >= 1024 {
							payload["thinking"] = map[string]any{"type": "enabled", "budget_tokens": thinkingBudget}
							hasThinking = true
						}
					}
				}
			case "responses":
				payload["reasoning"] = map[string]any{"effort": effort}
				if maxOutput == 0 {
					payload["max_output_tokens"] = max(request.MaxTokens, min(request.MaxTokens+budget, 32768))
				}
			case "codex-oauth":
				payload["reasoning"] = map[string]any{"effort": effort}
			default:
				payload["reasoning_effort"] = effort
				if maxOutput == 0 {
					payload["max_tokens"] = max(request.MaxTokens, min(request.MaxTokens+budget, 32768))
				}
			}
		}
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, false, false, err
		}
	}
	return body, hasCacheFields, hasThinking, nil
}

// Stream sends one dialect request and emits normalized events until the
// response ends, the context is cancelled, or the consumer returns an error.
func (t Config) Stream(ctx context.Context, request dialect.Request, effort string, maxOutput int, emit func(dialect.Event) error) error {
	protocol, err := generationProtocol(t.Kind)
	if err != nil {
		return err
	}
	endpoint, err := protocol.endpoint(t.BaseURL, false)
	if err != nil {
		return err
	}
	d := protocol.decoder(t.Kind)
	headers := t.headers()
	effectiveReq := request
	disableThinking := false
	body, hasCacheFields, hasThinking, err := buildStreamBody(d, t.Kind, endpoint, effectiveReq, effort, maxOutput, disableThinking)
	if err != nil {
		return err
	}
	copyClient, err := t.client()
	if err != nil {
		return err
	}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	httpRetries := 0
	eofRetries := 0
	cacheFallbackDone := false
	thinkingFallbackDone := false
	codexSessionID := ""
	codexScope := ""
	if t.Kind == "codex-oauth" && strings.TrimSpace(request.CacheKey) != "" {
		codexSessionID = strings.TrimSpace(request.CacheKey)
		codexScope = resolveCodexAccountID(t.AccountID, t.Key)
		if codexScope == "" {
			codexScope = strings.TrimSpace(t.Key)
		}
	}
	for {
		httpReq, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return errors.New("invalid provider request")
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		for name, value := range headers {
			httpReq.Header.Set(name, value)
		}
		// ChatGPT's Codex backend routes prompt-cache affinity by the session_id
		// and x-codex-turn-state HTTP headers (not only body prompt_cache_key).
		if codexSessionID != "" && !cacheFallbackDone {
			httpReq.Header.Set("session_id", codexSessionID)
			httpReq.Header.Set("x-client-request-id", codexSessionID)
			httpReq.Header.Set("x-codex-window-id", codexSessionID+":0")
			if turnState := LookupCodexTurnState(codexScope, codexSessionID); turnState != "" {
				httpReq.Header.Set("x-codex-turn-state", turnState)
			}
		}
		resp, err := copyClient.Do(httpReq)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("provider connection failed")
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode == http.StatusBadRequest && t.Kind == "messages" && hasThinking && !thinkingFallbackDone && isThinkingRejection400(data) {
				thinkingFallbackDone = true
				disableThinking = true
				effectiveReq = stripRequestThinkingBlocks(effectiveReq)
				body, hasCacheFields, hasThinking, err = buildStreamBody(d, t.Kind, endpoint, effectiveReq, effort, maxOutput, disableThinking)
				if err != nil {
					return err
				}
				continue
			}
			if resp.StatusCode == http.StatusBadRequest && hasCacheFields && !cacheFallbackDone {
				cacheFallbackDone = true
				if codexSessionID != "" {
					ClearCodexTurnState(codexScope, codexSessionID)
				}
				effectiveReq.DisableCacheControl = true
				effectiveReq.CacheKey = ""
				body, hasCacheFields, hasThinking, err = buildStreamBody(d, t.Kind, endpoint, effectiveReq, effort, maxOutput, disableThinking)
				if err != nil {
					return err
				}
				continue
			}
			if (resp.StatusCode == 429 || resp.StatusCode >= 500 && resp.StatusCode <= 599) && httpRetries < 3 {
				timer := time.NewTimer(time.Duration(100<<httpRetries) * time.Millisecond)
				httpRetries++
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
				continue
			}
			if summary := t.sanitizeErrorBody(data); summary != "" {
				return fmt.Errorf("provider HTTP %d: %s", resp.StatusCode, summary)
			}
			return fmt.Errorf("provider HTTP %d", resp.StatusCode)
		}
		if t.Kind != "codex-oauth" && !eventStreamType(resp.Header.Get("Content-Type")) {
			resp.Body.Close()
			return errProtocolMismatch
		}
		var callbackErr error
		emitted := false
		idle := newProviderIdleReader(requestCtx, cancel, resp.Body, t.IdleTimeout)
		err = d.ParseEvents(protocol.responseStream(t.Kind, idle, resp.StatusCode), func(event dialect.Event) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !emitted && codexSessionID != "" && !cacheFallbackDone {
				RememberCodexTurnState(codexScope, codexSessionID, resp.Header.Get("x-codex-turn-state"))
			}
			emitted = true
			callbackErr = emit(event)
			return callbackErr
		})
		idle.close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if callbackErr != nil {
			return callbackErr
		}
		if errors.Is(err, ErrStreamIdle) && idle.expired() {
			return ErrStreamIdle
		}
		// Retry transient connection/EOF drops only when no events reached the caller yet.
		if err != nil && !emitted && eofRetries < 2 && isTransientStreamEOF(err) {
			timer := time.NewTimer(time.Duration(150<<eofRetries) * time.Millisecond)
			eofRetries++
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			continue
		}
		return err
	}
}

func isTransientStreamEOF(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unexpected eof") || strings.Contains(msg, "connection reset")
}
