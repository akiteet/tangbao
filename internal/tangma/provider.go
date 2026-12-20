package tangma

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"tangbao/agent"
	"tangbao/agent/dialect"
	"tangbao/internal/provider/transport"
	"tangbao/internal/tools"
	"time"
)

type Provider struct {
	Kind                   string
	BaseURL                string
	ApiKey                 string
	AccountID              string
	Model                  string
	SystemPrompt           string
	CacheKey               string
	MaxOutput              int
	HttpTransport          func() http.RoundTripper
	ReasoningEffort        string
	ReasoningTimeout       time.Duration
	ImageSupport           func() bool
	VisionInspectAvailable func() bool
}

func (p *Provider) AcceptsImages() bool {
	return p.ImageSupport == nil || p.ImageSupport()
}

// CanInspectImages reports whether the fallback inspect_image tool should be
// offered for the current model. Native-vision models never use inspect_image.
func (p *Provider) CanInspectImages() bool {
	if p.AcceptsImages() {
		return false
	}
	return p.VisionInspectAvailable == nil || p.VisionInspectAvailable()
}

func currentUserTurnStart(messages []agent.Message) int {
	lastUser := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" && !messages[i].Ephemeral {
			lastUser = i
			break
		}
	}
	if lastUser < 0 {
		return -1
	}
	start := lastUser
	for start > 0 && messages[start-1].Role == "user" && !messages[start-1].Ephemeral {
		start--
	}
	return start
}

func (p *Provider) Complete(ctx context.Context, messages []agent.Message, toolSpecs []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	hasText := false
	hasReasoning := false
	stopReason := dialect.StopUnknown
	req := dialect.Request{Model: p.Model, System: p.SystemPrompt, CacheKey: p.CacheKey}
	acceptsImages := p.AcceptsImages()
	canInspectImages := p.CanInspectImages()
	turnStart := currentUserTurnStart(messages)
	for i, m := range messages {
		if !acceptsImages {
			m.DropImages()
		}
		historical := m.Role == "user" && !m.Ephemeral && turnStart >= 0 && i < turnStart
		content := m.ModelTextWith(agent.ModelTextOptions{
			AcceptsImages:    acceptsImages,
			CanInspectImages: canInspectImages,
			Historical:       historical,
		})
		dm := dialect.Message{
			Role:           m.Role,
			Content:        content,
			Images:         m.Images,
			ToolCallID:     m.ToolCallID,
			ThinkingBlocks: append([]dialect.ThinkingBlock(nil), m.ThinkingBlocks...),
			Ephemeral:      m.Ephemeral,
		}
		for _, call := range m.ToolCalls {
			dm.ToolCalls = append(dm.ToolCalls, dialect.ToolCall{ID: call.ID, Name: call.Name, Arguments: call.Input})
		}
		req.Messages = append(req.Messages, dm)
	}
	for _, spec := range toolSpecs {
		if spec.Name == tools.VisionToolName && !canInspectImages {
			continue
		}
		req.Tools = append(req.Tools, dialect.Tool{Name: spec.Name, Description: spec.Description, Parameters: spec.Schema})
	}
	sort.SliceStable(req.Tools, func(i, j int) bool {
		return req.Tools[i].Name < req.Tools[j].Name
	})
	newTransport := p.HttpTransport

	config := transport.Config{Kind: p.Kind, BaseURL: p.BaseURL, Key: p.ApiKey, AccountID: p.AccountID, Client: &http.Client{Transport: newTransport()}}

	var calls []agent.ToolCall
	inProgress := map[string]*agent.ToolCall{}
	var order []string
	effort := p.ReasoningEffort
	emitErr := config.Stream(ctx, req, effort, p.MaxOutput, func(ev dialect.Event) error {
		switch ev.Kind {
		case dialect.KindText:
			if ev.Text == "" {
				return nil
			}
			hasText = true
			return emit(agent.Frame{Type: agent.FrameDelta, Text: ev.Text})
		case dialect.KindReasoning:
			if ev.Text == "" {
				return nil
			}
			hasReasoning = true
			// 推理不设时长/长度上限：只要模型还在输出就不截断。
			return emit(agent.Frame{Type: agent.FrameReasoning, Text: ev.Text})
		case dialect.KindThinkingBlock:
			if ev.ThinkingBlock == nil || !ev.ThinkingBlock.Valid() {
				return nil
			}
			hasReasoning = true
			tb := *ev.ThinkingBlock
			return emit(agent.Frame{Type: agent.FrameThinkingBlock, ThinkingBlock: &tb})
		case dialect.KindToolCallStart:
			call := &agent.ToolCall{ID: ev.ToolCallID, Name: ev.ToolName}
			inProgress[ev.ToolCallID] = call
			order = append(order, ev.ToolCallID)
			return nil
		case dialect.KindToolArgs:
			if call := inProgress[ev.ToolCallID]; call != nil {
				call.Input = append(call.Input, []byte(ev.ArgsFragment)...)
			}
			return nil
		case dialect.KindUsage:
			if ev.Usage == nil {
				return nil
			}
			in := ev.Usage.Input
			if ev.Usage.InputIncludesCache {
				in = max(0, in-ev.Usage.CacheRead-ev.Usage.CacheWrite)
			}
			unreported := 0
			if !ev.Usage.CacheReadReported {
				unreported = in
			}
			return emit(agent.Frame{Type: agent.FrameUsage, Usage: &agent.Usage{
				UnreportedInput: unreported, InputTokens: in, OutputTokens: ev.Usage.Output,
				CacheReadTokens: ev.Usage.CacheRead, CacheWriteTokens: ev.Usage.CacheWrite,
			}})
		case dialect.KindDone:
			stopReason = ev.StopReason
			return emit(agent.Frame{Type: agent.FrameDone, StopReason: ev.StopReason, RawStopReason: ev.RawStopReason})
		}
		return nil
	})
	if emitErr != nil {
		return nil, emitErr
	}
	for _, id := range order {
		call := inProgress[id]
		if call == nil {
			continue
		}
		if len(call.Input) == 0 {
			call.Input = json.RawMessage("{}")
		}
		calls = append(calls, *call)
	}
	if (stopReason == dialect.StopStop || stopReason == dialect.StopUnknown) && len(calls) == 0 && !hasText && len(messages) > 0 && messages[len(messages)-1].Role == "tool" {
		if hasReasoning {
			return nil, agent.ErrEmptyResponse
		}
		return nil, fmt.Errorf("工具执行后未产生助手回复: %w", agent.ErrEmptyResponse)
	}
	return calls, nil
}

func (p *Provider) ContextOutputBudget() int { return p.MaxOutput }
