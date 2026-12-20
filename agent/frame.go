// Package agent provides a host-independent agent core.
package agent

import "tangbao/agent/dialect"

type Usage struct {
	UnreportedInput int `json:"unreportedInput,omitempty"`
	InputTokens      int `json:"inputTokens"`
	OutputTokens     int `json:"outputTokens"`
	CacheReadTokens  int `json:"cacheReadTokens"`
	CacheWriteTokens int `json:"cacheWriteTokens"`
}

const (
	FrameStart         = "start"
	FrameDelta         = "delta"
	FrameReasoning     = "reasoning_delta"
	FrameThinkingBlock = "thinking_block"
	FrameToolCall      = "tool_call"
	FrameUsage     = "usage"
	FrameDone      = "done"
	FrameError     = "error"
	FrameContext   = "context"
	FrameSystem    = "system"
)

type Frame struct {
	Type       string `json:"type"`
	StopReason dialect.StopReason `json:"stopReason,omitempty"`
	RawStopReason string `json:"rawStopReason,omitempty"`
	Termination string `json:"termination,omitempty"`
	Text          string                 `json:"text,omitempty"`
	ThinkingBlock *dialect.ThinkingBlock `json:"thinkingBlock,omitempty"`
	ToolCallID    string                 `json:"toolCallID,omitempty"`
	ToolName   string `json:"toolName,omitempty"`
	ToolInput  string `json:"toolInput,omitempty"`
	ToolFailed bool `json:"toolFailed,omitempty"`
	Output     string `json:"output,omitempty"`
	Usage      *Usage `json:"usage,omitempty"`
	Context    *ContextEstimate `json:"context,omitempty"`
	Err        string `json:"err,omitempty"`
}
