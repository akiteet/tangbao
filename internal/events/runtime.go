package events

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
)

var runtimeIDs atomic.Uint64

// NextID assigns a process-local identity to a run, stream, or submission.
func NextID() uint64 { return runtimeIDs.Add(1) }

// Runtime creates a local event. A task stream supplies its routing and sequence
// when it publishes the event.
func Runtime(p Payload) Event {
	return Event{Type: p.EventType(), Payload: p}
}

func NormalizeToolStatus(status string) ToolStatus {
	switch status {
	case "running", "in_progress":
		return ToolStatusRunning
	case "success", "completed":
		return ToolStatusSuccess
	case "error", "failed":
		return ToolStatusError
	case "cancelled", "canceled":
		return ToolStatusCancelled
	default:
		return ToolStatusPending
	}
}

func NormalizeStopReason(reason string) StopReason {
	switch reason {
	case "", "unknown":
		return StopReasonUnknown
	case "stop", "end_turn", "endTurn", "stop_sequence", "completed":
		return StopReasonStop
	case "length", "max_tokens", "max_turn_requests", "max_output_tokens", "model_context_window_exceeded":
		return StopReasonLength
	case "tool_use", "tool_calls", "function_call":
		return StopReasonToolUse
	case "error", "failed":
		return StopReasonError
	case "aborted", "cancelled", "canceled":
		return StopReasonAborted
	case "content_filter", "refusal":
		return StopReasonContentFilter
	default:
		return StopReasonUnknown
	}
}

func Failure(message string, code ErrorCode) RunFinished {
	return RunFinished{Status: RunStatusFailed, StopReason: StopReasonError, ErrorCode: code, Error: message}
}

func (p RunFinished) ReportedReason() string {
	if p.ReportedStopReason != "" { return p.ReportedStopReason }
	if p.StopReason == StopReasonUnknown { return "" }
	return string(p.StopReason)
}

func ApprovalOutcome(id, selected string, err error, options []ApprovalOption) ApprovalResolved {
	p := ApprovalResolved{ApprovalID: id, Status: ApprovalCancelled}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		p.Status = ApprovalTimedOut
	case err == nil:
		for _, option := range options {
			if option.ID != selected { continue }
			p.Decision = option.Kind
			if option.Kind.IsAllow() { p.Status = ApprovalApproved } else { p.Status = ApprovalRejected }
			break
		}
	}
	return p
}

func LocalApprovalOptions() []ApprovalOption {
	return []ApprovalOption{
		{ID: "allow_once", Kind: ApprovalAllowOnce, Label: "Allow once"},
		{ID: "always_allow", Kind: ApprovalAllowAlways, Label: "Always allow"},
		{ID: "deny", Kind: ApprovalRejectOnce, Label: "Deny"},
	}
}

// ToolDetails carries optional structured input, protocol fields, and a diff location.
type ToolDetails struct {
	Title string `json:"title,omitempty"`
	Path string `json:"path,omitempty"`
	Unified string `json:"unified,omitempty"`
	Fields map[string]json.RawMessage `json:"fields,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

func ToolUpdate(id, name string, status ToolStatus, output string, detail ToolDetails) Payload {
	if strings.TrimSpace(name) == "" { name = "tool" }
	if status.IsTerminal() {
		p := ToolFinished{ToolCallID: id, ToolName: name, Status: status, Output: output, Details: detail}
		switch status {
		case ToolStatusError:
			p.ErrorCode = ErrorCodeToolFailed
			if msg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(output), "Error:")); msg != "" {
				p.Error = msg
			}
		case ToolStatusCancelled:
			p.ErrorCode = ErrorCodeCancelled
		}
		if detail.Path != "" && detail.Unified != "" { p.Diff = &ToolDiff{Path: detail.Path, Unified: detail.Unified} }
		return p
	}
	return ToolStarted{ToolCallID: id, ToolName: name, Title: detail.Title, Status: status, Arguments: detail.Arguments, Output: output, Details: detail}
}
