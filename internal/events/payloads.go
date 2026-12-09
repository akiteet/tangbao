package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Payload is the sealed discriminated union implemented by every concrete event payload.
type Payload interface {
	isPayload()
	EventType() EventType
	Validate() error
}

// RunStarted marks the beginning of an agent run.
type RunStarted struct {
	EngineID   string `json:"engineId"`
	ProviderID string `json:"providerId,omitempty"`
	Model      string `json:"model,omitempty"`
	Mode       string `json:"mode,omitempty"`
}

func (RunStarted) isPayload()           {}
func (RunStarted) EventType() EventType { return EventRunStarted }
func (p RunStarted) Validate() error {
	if strings.TrimSpace(p.EngineID) == "" {
		return errors.New("run_started: engineId is required")
	}
	return nil
}

// TextDelta carries an incremental assistant text fragment.
type TextDelta struct {
	Text      string `json:"text"`
	MessageID string `json:"messageId,omitempty"`
	Content json.RawMessage `json:"content,omitempty"`
}

func (TextDelta) isPayload()           {}
func (TextDelta) EventType() EventType { return EventTextDelta }
func (p TextDelta) Validate() error {
	if p.Text == "" {
		return errors.New("text_delta: text is required")
	}
	return nil
}

// ReasoningDelta carries an incremental model reasoning/thinking fragment.
type ReasoningDelta struct {
	Text      string `json:"text"`
	MessageID string `json:"messageId,omitempty"`
	Content json.RawMessage `json:"content,omitempty"`
}

func (ReasoningDelta) isPayload()           {}
func (ReasoningDelta) EventType() EventType { return EventReasoningDelta }
func (p ReasoningDelta) Validate() error {
	if p.Text == "" {
		return errors.New("reasoning_delta: text is required")
	}
	return nil
}

// ToolStarted marks a tool invocation entering a non-terminal active state.
type ToolStarted struct {
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Title      string          `json:"title,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Status     ToolStatus      `json:"status"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
	Output string `json:"output,omitempty"`
	Details ToolDetails `json:"details,omitzero"`
}

func (ToolStarted) isPayload()           {}
func (ToolStarted) EventType() EventType { return EventToolStarted }
func (p ToolStarted) Validate() error {
	if strings.TrimSpace(p.ToolCallID) == "" {
		return errors.New("tool_started: toolCallId is required")
	}
	if strings.TrimSpace(p.ToolName) == "" {
		return errors.New("tool_started: toolName is required")
	}
	if err := p.Status.Validate(); err != nil {
		return fmt.Errorf("tool_started: %w", err)
	}
	if p.Status.IsTerminal() {
		return fmt.Errorf("tool_started: status %q must not be terminal", p.Status)
	}
	if len(p.Arguments) > 0 && !json.Valid(p.Arguments) {
		return errors.New("tool_started: arguments must be valid JSON")
	}
	return nil
}

// ToolOutput carries a streaming output chunk emitted by a running tool.
type ToolOutput struct {
	ToolCallID string           `json:"toolCallId"`
	ToolName   string           `json:"toolName,omitempty"`
	Stream     ToolOutputStream `json:"stream,omitempty"`
	Chunk      string           `json:"chunk"`
}

func (ToolOutput) isPayload()           {}
func (ToolOutput) EventType() EventType { return EventToolOutput }
func (p ToolOutput) Validate() error {
	if strings.TrimSpace(p.ToolCallID) == "" {
		return errors.New("tool_output: toolCallId is required")
	}
	if p.Stream != "" {
		if err := p.Stream.Validate(); err != nil {
			return fmt.Errorf("tool_output: %w", err)
		}
	}
	if p.Chunk == "" {
		return errors.New("tool_output: chunk is required")
	}
	return nil
}

// ToolDiff describes file modifications produced by a tool invocation.
type ToolDiff struct {
	Path    string `json:"path"`
	Unified string `json:"unified"`
	Before  string `json:"before,omitempty"`
	After   string `json:"after,omitempty"`
}

// Validate checks that the diff identifies a path and contains diff content.
func (d ToolDiff) Validate() error {
	if strings.TrimSpace(d.Path) == "" {
		return errors.New("diff path is required")
	}
	if d.Unified == "" && d.Before == "" && d.After == "" {
		return errors.New("diff content is required")
	}
	return nil
}

// ToolFinished marks the completion of a tool invocation with unified status and optional diff.
type ToolFinished struct {
	ToolCallID string     `json:"toolCallId"`
	ToolName   string     `json:"toolName"`
	Status     ToolStatus `json:"status"`
	Output     string     `json:"output,omitempty"`
	ErrorCode  ErrorCode  `json:"errorCode,omitempty"`
	Error      string     `json:"error,omitempty"`
	Diff       *ToolDiff  `json:"diff,omitempty"`
	Details ToolDetails `json:"details,omitzero"`
}

func (ToolFinished) isPayload()           {}
func (ToolFinished) EventType() EventType { return EventToolFinished }
func (p ToolFinished) Validate() error {
	if strings.TrimSpace(p.ToolCallID) == "" {
		return errors.New("tool_finished: toolCallId is required")
	}
	if strings.TrimSpace(p.ToolName) == "" {
		return errors.New("tool_finished: toolName is required")
	}
	if err := p.Status.Validate(); err != nil {
		return fmt.Errorf("tool_finished: %w", err)
	}
	if !p.Status.IsTerminal() {
		return fmt.Errorf("tool_finished: status %q must be terminal", p.Status)
	}
	if err := validateTerminalError(p.Status == ToolStatusSuccess, p.Status == ToolStatusError, p.ErrorCode); err != nil {
		return fmt.Errorf("tool_finished: %w", err)
	}
	if p.Diff != nil {
		if err := p.Diff.Validate(); err != nil {
			return fmt.Errorf("tool_finished: %w", err)
		}
	}
	return nil
}

// ApprovalOption describes a selectable permission option presented to the user or policy layer.
type ApprovalOption struct {
	ID    string           `json:"id"`
	Label string           `json:"label"`
	Kind  ApprovalDecision `json:"kind"`
}

// Validate checks that the approval option has an ID, label, and valid decision kind.
func (o ApprovalOption) Validate() error {
	if strings.TrimSpace(o.ID) == "" {
		return errors.New("approval option id is required")
	}
	if strings.TrimSpace(o.Label) == "" {
		return errors.New("approval option label is required")
	}
	if err := o.Kind.Validate(); err != nil {
		return err
	}
	return nil
}

// ApprovalRequested signals that an action is waiting for permission resolution.
type ApprovalRequested struct {
	ApprovalID string           `json:"approvalId"`
	ToolCallID string           `json:"toolCallId,omitempty"`
	ToolName   string           `json:"toolName"`
	Title      string           `json:"title,omitempty"`
	Payload    string           `json:"payload,omitempty"`
	Options    []ApprovalOption `json:"options,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Path string `json:"path,omitempty"`
	ToolInput json.RawMessage `json:"toolInput,omitempty"`
}

func (ApprovalRequested) isPayload()           {}
func (ApprovalRequested) EventType() EventType { return EventApprovalRequested }
func (p ApprovalRequested) Validate() error {
	if strings.TrimSpace(p.ApprovalID) == "" {
		return errors.New("approval_requested: approvalId is required")
	}
	if strings.TrimSpace(p.ToolName) == "" {
		return errors.New("approval_requested: toolName is required")
	}
	for i, opt := range p.Options {
		if err := opt.Validate(); err != nil {
			return fmt.Errorf("approval_requested: options[%d]: %w", i, err)
		}
	}
	return nil
}

// ApprovalResolved records the resolution of a pending approval request.
type ApprovalResolved struct {
	ApprovalID string             `json:"approvalId"`
	ToolCallID string             `json:"toolCallId,omitempty"`
	Status     ApprovalResolution `json:"status"`
	Decision   ApprovalDecision   `json:"decision,omitempty"`
	Reason     string             `json:"reason,omitempty"`
}

func (ApprovalResolved) isPayload()           {}
func (ApprovalResolved) EventType() EventType { return EventApprovalResolved }
func (p ApprovalResolved) Validate() error {
	if strings.TrimSpace(p.ApprovalID) == "" && p.Status != ApprovalCancelled && p.Status != ApprovalTimedOut {
		return errors.New("approval_resolved: approvalId is required")
	}
	if err := p.Status.Validate(); err != nil {
		return fmt.Errorf("approval_resolved: %w", err)
	}
	if p.Decision != "" {
		if err := p.Decision.Validate(); err != nil {
			return fmt.Errorf("approval_resolved: %w", err)
		}
		if p.Status == ApprovalApproved && !p.Decision.IsAllow() {
			return fmt.Errorf("approval_resolved: status %q conflicts with decision %q", p.Status, p.Decision)
		}
		if p.Status == ApprovalRejected && !p.Decision.IsReject() {
			return fmt.Errorf("approval_resolved: status %q conflicts with decision %q", p.Status, p.Decision)
		}
		if p.Status == ApprovalTimedOut || p.Status == ApprovalCancelled {
			return fmt.Errorf("approval_resolved: status %q must not specify decision %q", p.Status, p.Decision)
		}
	}
	return nil
}

// RunSteered records an inject, pivot, or followup steering instruction applied to a run.
type RunSteered struct {
	Mode      SteerMode `json:"mode"`
	Text      string    `json:"text"`
	MessageID string    `json:"messageId,omitempty"`
	Source    string    `json:"source,omitempty"`
	Images []string `json:"images,omitempty"`
}

func (RunSteered) isPayload()           {}
func (RunSteered) EventType() EventType { return EventRunSteered }
func (p RunSteered) Validate() error {
	if err := p.Mode.Validate(); err != nil {
		return fmt.Errorf("run_steered: %w", err)
	}
	if strings.TrimSpace(p.Text) == "" && len(p.Images) == 0 {
		return errors.New("run_steered: text or images are required")
	}
	return nil
}

// MemoryChanged records a mutation to persistent or scoped memory state.
type MemoryChanged struct {
	Scope   MemoryScope `json:"scope"`
	Key     string      `json:"key"`
	Op      MemoryOp    `json:"op"`
	Summary string      `json:"summary,omitempty"`
}

func (MemoryChanged) isPayload()           {}
func (MemoryChanged) EventType() EventType { return EventMemoryChanged }
func (p MemoryChanged) Validate() error {
	if err := p.Scope.Validate(); err != nil {
		return fmt.Errorf("memory_changed: %w", err)
	}
	if strings.TrimSpace(p.Key) == "" {
		return errors.New("memory_changed: key is required")
	}
	if err := p.Op.Validate(); err != nil {
		return fmt.Errorf("memory_changed: %w", err)
	}
	return nil
}

// UsageCost captures cumulative cost accounting in a specific currency.
type UsageCost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// Validate checks that the cost amount is non-negative and currency is specified.
func (c UsageCost) Validate() error {
	if c.Amount < 0 {
		return errors.New("usage cost amount must be non-negative")
	}
	if strings.TrimSpace(c.Currency) == "" {
		return errors.New("usage cost currency is required")
	}
	return nil
}

// UsageUpdated reports token accounting for a turn or session.
// Token fields allow -1 as the ACP unknown sentinel or values >= 0.
type UsageUpdated struct {
	UnreportedInput int `json:"unreportedInput,omitempty"`
	InputTokens      int        `json:"inputTokens"`
	OutputTokens     int        `json:"outputTokens"`
	CacheReadTokens  int        `json:"cacheReadTokens"`
	CacheWriteTokens int        `json:"cacheWriteTokens"`
	Cost             *UsageCost `json:"cost,omitempty"`
	ContextWindow *int `json:"contextWindow,omitempty"`
	ContextUsed *int `json:"contextUsed,omitempty"`
}

func (UsageUpdated) isPayload()           {}
func (UsageUpdated) EventType() EventType { return EventUsageUpdated }
func (p UsageUpdated) Validate() error {
	counts := []struct {
		name string
		val  int
	}{
		{"inputTokens", p.InputTokens},
		{"outputTokens", p.OutputTokens},
		{"cacheReadTokens", p.CacheReadTokens},
		{"cacheWriteTokens", p.CacheWriteTokens},
	}
	for _, c := range counts {
		if c.val < -1 {
			return fmt.Errorf("usage_updated: %s (%d) must be >= -1", c.name, c.val)
		}
	}
	if p.Cost != nil {
		if err := p.Cost.Validate(); err != nil {
			return fmt.Errorf("usage_updated: %w", err)
		}
	}
	return nil
}

// ContextEstimated reports estimated token occupancy relative to the context window.
type ContextEstimated struct {
	Tokens        int `json:"tokens"`
	MessageTokens int `json:"messageTokens"`
	ToolTokens    int `json:"toolTokens"`
	Window        int `json:"window"`
	Messages      int `json:"messages"`
}

func (ContextEstimated) isPayload()           {}
func (ContextEstimated) EventType() EventType { return EventContextEstimated }
func (p ContextEstimated) Validate() error {
	if p.Tokens < 0 || p.MessageTokens < 0 || p.ToolTokens < 0 || p.Window < 0 || p.Messages < 0 {
		return errors.New("context_estimated: counts must be non-negative")
	}
	return nil
}

// RunFinished marks the terminal outcome of an agent run.
type RunFinished struct {
	Status        RunStatus  `json:"status"`
	StopReason    StopReason `json:"stopReason,omitempty"`
	RawStopReason string     `json:"rawStopReason,omitempty"`
	ErrorCode     ErrorCode  `json:"errorCode,omitempty"`
	Error         string     `json:"error,omitempty"`
	CancelSource  string     `json:"cancelSource,omitempty"`
	ReportedStopReason string `json:"reportedStopReason,omitempty"`
	Termination string `json:"termination,omitempty"`
}

func (RunFinished) isPayload()           {}
func (RunFinished) EventType() EventType { return EventRunFinished }
func (p RunFinished) Validate() error {
	if err := p.Status.Validate(); err != nil {
		return fmt.Errorf("run_finished: %w", err)
	}
	if p.StopReason != "" {
		if err := p.StopReason.Validate(); err != nil {
			return fmt.Errorf("run_finished: %w", err)
		}
	}
	if err := validateTerminalError(p.Status == RunStatusCompleted, p.Status == RunStatusFailed, p.ErrorCode); err != nil {
		return fmt.Errorf("run_finished: %w", err)
	}
	return nil
}

func validateTerminalError(isSuccess, isError bool, code ErrorCode) error {
	if isSuccess {
		if code != "" {
			return fmt.Errorf("errorCode %q must be empty on success", code)
		}
		return nil
	}
	if isError {
		if err := code.Validate(); err != nil {
			return err
		}
		return nil
	}
	if code != "" {
		return code.Validate()
	}
	return nil
}
