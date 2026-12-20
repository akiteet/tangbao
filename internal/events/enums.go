package events

import "fmt"

// EventType identifies the concrete payload variant carried by an Event.
type EventType string

const (
	EventRunStarted        EventType = "run_started"
	EventTextDelta         EventType = "text_delta"
	EventReasoningDelta    EventType = "reasoning_delta"
	EventToolStarted       EventType = "tool_started"
	EventToolOutput        EventType = "tool_output"
	EventToolFinished      EventType = "tool_finished"
	EventApprovalRequested EventType = "approval_requested"
	EventApprovalResolved  EventType = "approval_resolved"
	EventRunSteered        EventType = "run_steered"
	EventMemoryChanged     EventType = "memory_changed"
	EventUsageUpdated      EventType = "usage_updated"
	EventContextEstimated  EventType = "context_estimated"
	EventRunFinished       EventType = "run_finished"
	EventNotice EventType = "notice"
	EventPlanUpdated EventType = "plan_updated"
	EventUserMessageChunk EventType = "user_message_chunk"
	EventUserSubmitted EventType = "user_submitted"
	EventSubmissionUpdated EventType = "submission_updated"
	EventApprovalPreparing EventType = "approval_preparing"
	EventSessionChanged EventType = "session_changed"
	EventModelsUpdated EventType = "models_updated"
	EventModesUpdated EventType = "modes_updated"
	EventConfigUpdated EventType = "config_updated"
	EventCommandsUpdated EventType = "commands_updated"
	EventEngineOutput EventType = "engine_output"
	EventTaskCheckpoint EventType = "task_checkpoint"
	EventCodeWorkspaceChanged EventType = "code_workspace_changed"
	EventWidgetAttached EventType = "widget_attached"
	EventADECardUpdated EventType = "ade_card_updated"
)

// Valid reports whether t is a known event type.
func (t EventType) Valid() bool {
	switch t {
	case EventRunStarted,
		EventTextDelta,
		EventReasoningDelta,
		EventToolStarted,
		EventToolOutput,
		EventToolFinished,
		EventApprovalRequested,
		EventApprovalResolved,
		EventRunSteered,
		EventMemoryChanged,
		EventUsageUpdated,
		EventContextEstimated,
		EventRunFinished,
		EventNotice,
		EventPlanUpdated,
		EventUserMessageChunk,
		EventUserSubmitted,
		EventSubmissionUpdated,
		EventApprovalPreparing,
		EventSessionChanged,
		EventModelsUpdated,
		EventModesUpdated,
		EventConfigUpdated,
		EventCommandsUpdated,
		EventEngineOutput,
		EventTaskCheckpoint,
		EventCodeWorkspaceChanged,
		EventWidgetAttached,
		EventADECardUpdated:
		return true
	default:
		return false
	}
}

// Validate checks that t is a known event type.
func (t EventType) Validate() error {
	if !t.Valid() {
		return fmt.Errorf("invalid event type %q", string(t))
	}
	return nil
}

// SessionKind classifies the conversation topology an event belongs to.
type SessionKind string

const (
	SessionKindMain SessionKind = "main"
	SessionKindSide SessionKind = "side"
	SessionKindRoom SessionKind = "room"
)

// Valid reports whether k is a known session kind.
func (k SessionKind) Valid() bool {
	switch k {
	case SessionKindMain, SessionKindSide, SessionKindRoom:
		return true
	default:
		return false
	}
}

// Validate checks that k is a known session kind.
func (k SessionKind) Validate() error {
	if !k.Valid() {
		return fmt.Errorf("invalid session kind %q", string(k))
	}
	return nil
}

// Lane identifies the execution lane of a run.
type Lane string

const (
	LaneDeep   Lane = "deep"
	LaneReflex Lane = "reflex"
)

// Valid reports whether l is a known execution lane.
func (l Lane) Valid() bool {
	switch l {
	case LaneDeep, LaneReflex:
		return true
	default:
		return false
	}
}

// Validate checks that l is a known execution lane.
func (l Lane) Validate() error {
	if !l.Valid() {
		return fmt.Errorf("invalid lane %q", string(l))
	}
	return nil
}

// ToolStatus is the unified lifecycle status for tool execution across runtimes.
type ToolStatus string

const (
	ToolStatusPending   ToolStatus = "pending"
	ToolStatusRunning   ToolStatus = "running"
	ToolStatusSuccess   ToolStatus = "success"
	ToolStatusError     ToolStatus = "error"
	ToolStatusCancelled ToolStatus = "cancelled"
)

// Valid reports whether s is a known tool status.
func (s ToolStatus) Valid() bool {
	switch s {
	case ToolStatusPending, ToolStatusRunning, ToolStatusSuccess, ToolStatusError, ToolStatusCancelled:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether s represents a completed tool state.
func (s ToolStatus) IsTerminal() bool {
	switch s {
	case ToolStatusSuccess, ToolStatusError, ToolStatusCancelled:
		return true
	default:
		return false
	}
}

// Validate checks that s is a known tool status.
func (s ToolStatus) Validate() error {
	if !s.Valid() {
		return fmt.Errorf("invalid tool status %q", string(s))
	}
	return nil
}

// ToolOutputStream identifies the output channel of a ToolOutput chunk.
type ToolOutputStream string

const (
	ToolOutputStdout   ToolOutputStream = "stdout"
	ToolOutputStderr   ToolOutputStream = "stderr"
	ToolOutputCombined ToolOutputStream = "combined"
)

// Valid reports whether s is a known tool output stream.
func (s ToolOutputStream) Valid() bool {
	switch s {
	case ToolOutputStdout, ToolOutputStderr, ToolOutputCombined:
		return true
	default:
		return false
	}
}

// Validate checks that s is a known tool output stream.
func (s ToolOutputStream) Validate() error {
	if !s.Valid() {
		return fmt.Errorf("invalid tool output stream %q", string(s))
	}
	return nil
}

// RunStatus is the unified terminal status for a run.
type RunStatus string

const (
	RunStatusCompleted RunStatus = "completed"
	RunStatusFailed    RunStatus = "failed"
	RunStatusCancelled RunStatus = "cancelled"
)

// Valid reports whether s is a known run status.
func (s RunStatus) Valid() bool {
	switch s {
	case RunStatusCompleted, RunStatusFailed, RunStatusCancelled:
		return true
	default:
		return false
	}
}

// Validate checks that s is a known run status.
func (s RunStatus) Validate() error {
	if !s.Valid() {
		return fmt.Errorf("invalid run status %q", string(s))
	}
	return nil
}

// StopReason classifies why a model turn stopped.
type StopReason string

const (
	StopReasonStop          StopReason = "stop"
	StopReasonLength        StopReason = "length"
	StopReasonToolUse       StopReason = "tool_use"
	StopReasonError         StopReason = "error"
	StopReasonAborted       StopReason = "aborted"
	StopReasonContentFilter StopReason = "content_filter"
	StopReasonUnknown       StopReason = "unknown"
)

// Valid reports whether r is a known stop reason.
func (r StopReason) Valid() bool {
	switch r {
	case StopReasonStop,
		StopReasonLength,
		StopReasonToolUse,
		StopReasonError,
		StopReasonAborted,
		StopReasonContentFilter,
		StopReasonUnknown:
		return true
	default:
		return false
	}
}

// Validate checks that r is a known stop reason.
func (r StopReason) Validate() error {
	if !r.Valid() {
		return fmt.Errorf("invalid stop reason %q", string(r))
	}
	return nil
}

// ErrorCode is the unified machine-readable failure code across engines and tools.
type ErrorCode string

const (
	ErrorCodeUnknown          ErrorCode = "unknown"
	ErrorCodeInvalidArgs      ErrorCode = "invalid_args"
	ErrorCodePermissionDenied ErrorCode = "permission_denied"
	ErrorCodeApprovalTimeout  ErrorCode = "approval_timeout"
	ErrorCodeToolFailed       ErrorCode = "tool_failed"
	ErrorCodeToolNotFound     ErrorCode = "tool_not_found"
	ErrorCodeProviderError    ErrorCode = "provider_error"
	ErrorCodeRateLimited      ErrorCode = "rate_limited"
	ErrorCodeContextExceeded  ErrorCode = "context_exceeded"
	ErrorCodeOutputLimit      ErrorCode = "output_limit"
	ErrorCodeNetworkError     ErrorCode = "network_error"
	ErrorCodeCancelled        ErrorCode = "cancelled"
	ErrorCodeInternal         ErrorCode = "internal"
)

// Valid reports whether c is a known non-empty error code.
func (c ErrorCode) Valid() bool {
	switch c {
	case ErrorCodeUnknown,
		ErrorCodeInvalidArgs,
		ErrorCodePermissionDenied,
		ErrorCodeApprovalTimeout,
		ErrorCodeToolFailed,
		ErrorCodeToolNotFound,
		ErrorCodeProviderError,
		ErrorCodeRateLimited,
		ErrorCodeContextExceeded,
		ErrorCodeOutputLimit,
		ErrorCodeNetworkError,
		ErrorCodeCancelled,
		ErrorCodeInternal:
		return true
	default:
		return false
	}
}

// Validate checks that c is a known non-empty error code.
func (c ErrorCode) Validate() error {
	if !c.Valid() {
		return fmt.Errorf("invalid error code %q", string(c))
	}
	return nil
}

// SteerMode classifies how an in-flight run is steered.
type SteerMode string

const (
	SteerInject   SteerMode = "inject"
	SteerPivot    SteerMode = "pivot"
	SteerFollowup SteerMode = "followup"
)

// Valid reports whether m is a known steering mode.
func (m SteerMode) Valid() bool {
	switch m {
	case SteerInject, SteerPivot, SteerFollowup:
		return true
	default:
		return false
	}
}

// Validate checks that m is a known steering mode.
func (m SteerMode) Validate() error {
	if !m.Valid() {
		return fmt.Errorf("invalid steer mode %q", string(m))
	}
	return nil
}

// ApprovalDecision identifies the chosen option for an approval request.
type ApprovalDecision string

const (
	ApprovalAllowOnce    ApprovalDecision = "allow_once"
	ApprovalAllowAlways  ApprovalDecision = "allow_always"
	ApprovalRejectOnce   ApprovalDecision = "reject_once"
	ApprovalRejectAlways ApprovalDecision = "reject_always"
)

// Valid reports whether d is a known approval decision.
func (d ApprovalDecision) Valid() bool {
	switch d {
	case ApprovalAllowOnce, ApprovalAllowAlways, ApprovalRejectOnce, ApprovalRejectAlways:
		return true
	default:
		return false
	}
}

// IsAllow reports whether d grants permission.
func (d ApprovalDecision) IsAllow() bool {
	return d == ApprovalAllowOnce || d == ApprovalAllowAlways
}

// IsReject reports whether d denies permission.
func (d ApprovalDecision) IsReject() bool {
	return d == ApprovalRejectOnce || d == ApprovalRejectAlways
}

// Validate checks that d is a known approval decision.
func (d ApprovalDecision) Validate() error {
	if !d.Valid() {
		return fmt.Errorf("invalid approval decision %q", string(d))
	}
	return nil
}

// ApprovalResolution is the terminal outcome of an approval request.
type ApprovalResolution string

const (
	ApprovalApproved  ApprovalResolution = "approved"
	ApprovalRejected  ApprovalResolution = "rejected"
	ApprovalTimedOut  ApprovalResolution = "timed_out"
	ApprovalCancelled ApprovalResolution = "cancelled"
)

// Valid reports whether r is a known approval resolution.
func (r ApprovalResolution) Valid() bool {
	switch r {
	case ApprovalApproved, ApprovalRejected, ApprovalTimedOut, ApprovalCancelled:
		return true
	default:
		return false
	}
}

// Validate checks that r is a known approval resolution.
func (r ApprovalResolution) Validate() error {
	if !r.Valid() {
		return fmt.Errorf("invalid approval resolution %q", string(r))
	}
	return nil
}

// MemoryOp identifies the mutation performed on memory state.
type MemoryOp string

const (
	MemoryOpCreated MemoryOp = "created"
	MemoryOpUpdated MemoryOp = "updated"
	MemoryOpDeleted MemoryOp = "deleted"
)

// Valid reports whether op is a known memory operation.
func (op MemoryOp) Valid() bool {
	switch op {
	case MemoryOpCreated, MemoryOpUpdated, MemoryOpDeleted:
		return true
	default:
		return false
	}
}

// Validate checks that op is a known memory operation.
func (op MemoryOp) Validate() error {
	if !op.Valid() {
		return fmt.Errorf("invalid memory op %q", string(op))
	}
	return nil
}

// MemoryScope identifies the visibility scope of a memory change.
type MemoryScope string

const (
	MemoryScopeSession   MemoryScope = "session"
	MemoryScopeCompanion     MemoryScope = "companion"
	MemoryScopeWorkspace MemoryScope = "workspace"
	MemoryScopeGlobal    MemoryScope = "global"
)

// Valid reports whether s is a known memory scope.
func (s MemoryScope) Valid() bool {
	switch s {
	case MemoryScopeSession, MemoryScopeCompanion, MemoryScopeWorkspace, MemoryScopeGlobal:
		return true
	default:
		return false
	}
}

// Validate checks that s is a known memory scope.
func (s MemoryScope) Validate() error {
	if !s.Valid() {
		return fmt.Errorf("invalid memory scope %q", string(s))
	}
	return nil
}
