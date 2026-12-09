package provider

import (
	"context"
	"errors"
	"net/http"

	"tangbao/agent"
	"tangbao/agent/dialect"
	"tangbao/internal/provider/transport"
)

type ChatMessage struct {
	Role    string   `json:"role"`
	Content string   `json:"content"`
	Images  []string `json:"images,omitempty"`
}
type ChatRequest struct {
	ID              string        `json:"id"`
	SessionID       string        `json:"sessionID,omitempty"`
	Provider        string        `json:"provider"`
	Model           string        `json:"model"`
	Messages        []ChatMessage `json:"messages"`
	MaxTokens       int           `json:"maxTokens"`
	ReasoningEffort string        `json:"reasoningEffort,omitempty"`
}
type Usage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cacheRead"`
	CacheWrite int `json:"cacheWrite"`
}
type Delta struct {
	Type          string
	Text          string
	Usage         Usage
	StopReason    dialect.StopReason
	RawStopReason string
}
type Request struct {
	ChatRequest
	Kind, BaseURL, Key, AccountID string
	Client                                  *http.Client
	MaxOutput                               int
}

func StreamProvider(ctx context.Context, req Request, emit func(Delta) error) error {
	if req.Model == "" || len(req.Messages) == 0 {
		return errors.New("model and messages are required")
	}
	request := dialect.Request{Model: req.Model, MaxTokens: req.MaxTokens, CacheKey: req.SessionID}
	for _, m := range req.Messages {
		request.Messages = append(request.Messages, dialect.Message{Role: m.Role, Content: m.Content, Images: m.Images})
	}
	config := transport.Config{Kind: req.Kind, BaseURL: req.BaseURL, Key: req.Key, AccountID: req.AccountID, Client: req.Client}
	return config.Stream(ctx, request, req.ReasoningEffort, req.MaxOutput, func(event dialect.Event) error {
		switch event.Kind {
		case dialect.KindDone:
			return emit(Delta{Type: agent.FrameDone, StopReason: event.StopReason, RawStopReason: event.RawStopReason})
		case dialect.KindText:
			return emit(Delta{Type: agent.FrameDelta, Text: event.Text})
		case dialect.KindReasoning:
			return emit(Delta{Type: agent.FrameReasoning, Text: event.Text})
		case dialect.KindUsage:
			if event.Usage != nil {
				u := event.Usage
				return emit(Delta{Type: agent.FrameUsage, Usage: Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}})
			}
		}
		return nil
	})
}

const DefaultContextWindow = 128000

func ModelOutputLimit(models []ProviderModel, model string) int {
	for _, m := range models {
		if m.ID == model {
			return m.MaxOutput
		}
	}
	return 0
}

// ModelContextWindow returns the configured context window for model, or
// DefaultContextWindow (128000) when omitted or non-positive.
func ModelContextWindow(models []ProviderModel, model string) int {
	for _, m := range models {
		if m.ID == model {
			if m.ContextWindow > 0 {
				return m.ContextWindow
			}
			break
		}
	}
	return DefaultContextWindow
}
