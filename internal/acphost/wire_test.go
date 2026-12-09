package acphost

import (
	"encoding/json"
	"strconv"
	"time"

	"tangbao/agent"
	"tangbao/internal/events"
)

type UnknownTool struct {
	CallID string `json:"callID"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type PendingApproval struct {
	ID          string            `json:"id"`
	Tool        string            `json:"tool"`
	RequestedAt time.Time         `json:"requestedAt"`
	Frame       *AgentUpdateFrame `json:"frame,omitempty"`
}

type TaskDisplayItem struct {
	Kind      string            `json:"kind"`
	Status    string            `json:"status,omitempty"`
	Text      string            `json:"text,omitempty"`
	MessageID string            `json:"messageId,omitempty"`
	Images    []string          `json:"images,omitempty"`
	Frame     *AgentUpdateFrame `json:"frame,omitempty"`
}

type TaskSnapshot struct {
	TabID           string                      `json:"tabID"`
	Incarnation     string                      `json:"incarnation"`
	Key             string                      `json:"key"`
	Status          string                      `json:"status"`
	Version         uint64                      `json:"version"`
	StopReason      string                      `json:"stopReason"`
	Termination     string                      `json:"termination"`
	Interrupted     bool                        `json:"interrupted"`
	UnknownTools    []UnknownTool               `json:"unknownTools"`
	PendingApproval *PendingApproval            `json:"pendingApproval"`
	UpdatedAt       time.Time                   `json:"updatedAt"`
	Items           []TaskDisplayItem           `json:"items"`
	Metadata        map[string]AgentUpdateFrame `json:"metadata,omitempty"`
	ProjectionError string                      `json:"projectionError,omitempty"`
}

type AgentUpdateFrame struct {
	Version       uint64          `json:"version,omitempty"`
	Incarnation   string          `json:"incarnation,omitempty"`
	Snapshot      *TaskSnapshot   `json:"snapshot,omitempty"`
	Type          string          `json:"type"`
	Text          string          `json:"text,omitempty"`
	Usage         *Usage          `json:"usage,omitempty"`
	ContextWindow *int            `json:"contextWindow,omitempty"`
	ContextUsed   *int            `json:"contextUsed,omitempty"`
	UsageCost     *ACPUsageCost   `json:"usageCost,omitempty"`
	MessageID     string          `json:"messageId,omitempty"`
	Content       json.RawMessage `json:"content,omitempty"`
	Error         string          `json:"error,omitempty"`
	Attempt       int             `json:"attempt,omitempty"`
	ToolCallID    string          `json:"toolCallID,omitempty"`
	Title         string          `json:"title,omitempty"`
	Status        string          `json:"status,omitempty"`
	Path          string          `json:"path,omitempty"`
	Unified       string          `json:"unified,omitempty"`
	ApprovalID    string          `json:"approvalId,omitempty"`
	ToolCall      any             `json:"toolCall,omitempty"`
	Options       any             `json:"options,omitempty"`
	StopReason    string          `json:"stopReason,omitempty"`
	RawStopReason string          `json:"rawStopReason,omitempty"`
	Termination   string          `json:"termination,omitempty"`
	CancelSource  string          `json:"cancelSource,omitempty"`
	SessionID     string          `json:"sessionID,omitempty"`
}

type ACPUsageCost struct {
	Amount   *float64 `json:"amount"`
	Currency string   `json:"currency"`
}

var wire = struct {
	Frame func(events.Event) AgentUpdateFrame
	Sink  func(func(AgentUpdateFrame) error) func(events.Event) error
}{
	Frame: testWireFrame,
	Sink:  testWireSink,
}

func testWireStreamID(id uint64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatUint(id, 10)
}

func testWireFrame(event events.Event) AgentUpdateFrame {
	f := AgentUpdateFrame{Version: event.Seq, Incarnation: testWireStreamID(event.StreamID)}
	switch p := event.Payload.(type) {
	case events.TaskCheckpoint:
		f.Type = "snapshot"
		if p.Snapshot != nil {
			snapshot := testWireSnapshot(*p.Snapshot)
			f.Snapshot = &snapshot
		}
	case events.RunStarted:
		f.Type = "start"
	case events.RunFinished:
		f.Type = "done"
		if p.Error != "" {
			f.Type = "error"
		}
		f.Error, f.StopReason, f.RawStopReason = p.Error, p.ReportedReason(), p.RawStopReason
		f.Termination, f.CancelSource = p.Termination, p.CancelSource
	case events.TextDelta:
		f.Type, f.Text, f.MessageID, f.Content = "delta", p.Text, p.MessageID, p.Content
	case events.ReasoningDelta:
		f.Type, f.Text, f.MessageID, f.Content = "reasoning_delta", p.Text, p.MessageID, p.Content
	case events.UserMessageChunk:
		f.Type, f.Text, f.MessageID, f.Content = "user_message_chunk", p.Text, p.MessageID, p.Content
	case events.UserSubmitted:
		f.Type, f.Text, f.MessageID, f.Status, f.Options = "user", p.Text, p.MessageID, p.Status, p.Images
	case events.SubmissionUpdated:
		f.Type, f.MessageID, f.Status = "user_submission", p.MessageID, p.Status
	case events.RunSteered:
		f.Type, f.Text, f.MessageID, f.Options = "injected", p.Text, p.MessageID, map[string]any{"images": p.Images}
	case events.ToolStarted, events.ToolOutput, events.ToolFinished:
		id, _, status, output, detail := events.ToolFields(event)
		f.Type, f.ToolCallID, f.Status, f.Text = "tool_call", id, string(status), output
		if status == events.ToolStatusCancelled {
			f.Status = "error"
		}
		f.Title, f.Path, f.Unified = detail.Title, detail.Path, detail.Unified
		if detail.Fields != nil {
			f.ToolCall = detail.Fields
		} else if len(detail.Arguments) != 0 {
			f.ToolCall = detail.Arguments
		}
	case events.ApprovalPreparing:
		f.Type = "permission_preparing"
	case events.ApprovalRequested:
		f.Type, f.ApprovalID, f.ToolCallID, f.Title, f.Path = "permission", p.ApprovalID, p.ToolCallID, p.Title, p.Path
		if len(p.Arguments) != 0 {
			f.ToolCall = p.Arguments
			f.ToolCallID, f.Title = "", ""
		} else {
			call := map[string]any{"title": p.Title, "rawInput": p.ToolInput}
			if p.ToolCallID != "" {
				call["toolCallId"] = p.ToolCallID
			}
			f.ToolCall = call
		}
		options := make([]map[string]string, 0, len(p.Options))
		for _, option := range p.Options {
			options = append(options, map[string]string{"optionId": option.ID, "name": option.Label, "kind": string(option.Kind)})
		}
		f.Options = options
	case events.ApprovalResolved:
		f.Type = "permission_resolved"
	case events.UsageUpdated:
		f.Type = "usage"
		f.Usage = &Usage{Input: p.InputTokens, Output: p.OutputTokens, CacheRead: p.CacheReadTokens, CacheWrite: p.CacheWriteTokens}
		f.ContextWindow, f.ContextUsed = p.ContextWindow, p.ContextUsed
		if p.Cost != nil {
			amount := p.Cost.Amount
			f.UsageCost = &ACPUsageCost{Amount: &amount, Currency: p.Cost.Currency}
		}
	case events.ContextEstimated:
		estimate := agent.ContextEstimate(p)
		f.Type, f.Options = "context", &estimate
	case events.Notice:
		f.Type, f.Text = "system", p.Text
		if p.ErrorCode != "" {
			f.Type, f.Text, f.Error, f.Attempt = "error", "", p.Text, p.Attempt
		}
	case events.PlanUpdated:
		f.Type, f.Text = "plan", string(p.Entries)
	case events.SessionChanged:
		f.Type, f.SessionID, f.Options = "session", p.SessionID, map[string]any{"canResume": p.CanResume}
	case events.ModelsUpdated:
		f.Type, f.Options = "acp_models", p.Models
	case events.ModesUpdated:
		f.Type, f.Options = "acp_modes", p.Modes
	case events.ConfigUpdated:
		f.Type, f.Options = "config_options", p.Options
	case events.CommandsUpdated:
		f.Type = "available_commands"
		var commands []any
		if json.Unmarshal(p.Commands, &commands) == nil {
			f.Options = commands
		} else {
			f.Options = p.Commands
		}
	case events.EngineOutput:
		f.Type, f.Text = "output", p.Text
	}
	return f
}

func testWireSnapshot(s events.TaskSnapshot) TaskSnapshot {
	result := TaskSnapshot{
		TabID: s.TabID, Incarnation: testWireStreamID(s.StreamID), Key: s.Key, Status: s.Status,
		Version: s.Version, StopReason: s.StopReason, Termination: s.Termination,
		Interrupted: s.Interrupted, UpdatedAt: s.UpdatedAt, ProjectionError: s.ProjectionError,
	}
	result.UnknownTools = make([]UnknownTool, 0, len(s.UnknownTools))
	for _, tool := range s.UnknownTools {
		result.UnknownTools = append(result.UnknownTools, UnknownTool(tool))
	}
	if s.PendingApproval != nil {
		p := s.PendingApproval
		result.PendingApproval = &PendingApproval{ID: p.ID, Tool: p.Tool, RequestedAt: p.RequestedAt}
		if p.Event != nil {
			f := testWireFrame(*p.Event)
			result.PendingApproval.Frame = &f
		}
	}
	if len(s.Items) != 0 {
		result.Items = make([]TaskDisplayItem, 0, len(s.Items))
	}
	for _, item := range s.Items {
		display := TaskDisplayItem{Kind: item.Kind, Status: item.Status, Text: item.Text, MessageID: item.MessageID, Images: item.Images}
		if item.Event != nil {
			f := testWireFrame(*item.Event)
			display.Frame = &f
		}
		result.Items = append(result.Items, display)
	}
	if len(s.Metadata) != 0 {
		result.Metadata = make(map[string]AgentUpdateFrame, len(s.Metadata))
	}
	for _, event := range s.Metadata {
		f := testWireFrame(event)
		result.Metadata[f.Type] = f
	}
	return result
}

func testWireSink(sink func(AgentUpdateFrame) error) func(events.Event) error {
	if sink == nil {
		return nil
	}
	return func(event events.Event) error { return sink(testWireFrame(event)) }
}
