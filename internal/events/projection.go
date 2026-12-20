package events

import (
	"encoding/json"
	"iter"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RetainedBytes bounds task recovery data and outstanding watcher data.
const RetainedBytes = 8 << 20

const projectionOverflow = "任务快照超过容量，历史内容不完整；后续状态和审批仍会继续更新。"

type UnknownTool struct {
	CallID string `json:"callID"`
	Name string `json:"name"`
	Reason string `json:"reason"`
}

type PendingApproval struct {
	ID string `json:"id"`
	Tool string `json:"tool"`
	RequestedAt time.Time `json:"requestedAt"`
	Event *Event `json:"event,omitempty"`
}

type TaskDisplayItem struct {
	Kind string `json:"kind"`
	Status string `json:"status,omitempty"`
	Text string `json:"text,omitempty"`
	MessageID string `json:"messageId,omitempty"`
	Images []string `json:"images,omitempty"`
	Event *Event `json:"event,omitempty"`
}

type TaskSnapshot struct {
	TabID           string             `json:"tabID"`
	TaskID          string             `json:"taskID,omitempty"`
	Role            string             `json:"role,omitempty"`
	ReadOnly        bool               `json:"readOnly,omitempty"`
	StreamID        uint64             `json:"streamId"`
	Key string `json:"key"`
	Status string `json:"status"`
	Version uint64 `json:"version"`
	StopReason string `json:"stopReason"`
	Termination string `json:"termination"`
	Interrupted bool `json:"interrupted"`
	UnknownTools []UnknownTool `json:"unknownTools"`
	PendingApproval *PendingApproval `json:"pendingApproval"`
	UpdatedAt time.Time `json:"updatedAt"`
	Items []TaskDisplayItem `json:"items"`
	Metadata map[EventType]Event `json:"metadata,omitempty"`
	ProjectionError string `json:"projectionError,omitempty"`

	bytes int
	echoExpected string
	echoSeen int
	lastUserChunk bool
	tools map[string]int
	text *strings.Builder
	toolOutput map[string]*strings.Builder
	engineID string
	runID string
	approvalChanged bool
}

// Copy captures the view for asynchronous delivery, sharing immutable payloads.
func (s TaskSnapshot) Copy() TaskSnapshot {
	s.Items = append([]TaskDisplayItem(nil), s.Items...)
	s.UnknownTools = append([]UnknownTool{}, s.UnknownTools...)
	if s.PendingApproval != nil {
		approval := *s.PendingApproval
		s.PendingApproval = &approval
	}
	if s.Metadata != nil {
		metadata := make(map[EventType]Event, len(s.Metadata))
		for kind, event := range s.Metadata { metadata[kind] = event }
		s.Metadata = metadata
	}
	s.tools = nil
	s.text = nil
	s.toolOutput = nil
	return s
}

func (s *TaskSnapshot) Advance() {
	s.Version++
	s.UpdatedAt = time.Now().UTC()
}

func (s TaskSnapshot) Checkpoint() Event {
	snapshot := s.Copy()
	return s.Route(Runtime(TaskCheckpoint{Snapshot: &snapshot}))
}

func (s TaskSnapshot) Route(event Event) Event {
	event.StreamID = s.StreamID
	event.Seq = s.Version
	event.SessionID = s.TabID
	if event.SessionKind == "" { event.SessionKind = SessionKindMain }
	if event.Lane == "" { event.Lane = LaneDeep }
	if event.CompanionID == "" { event.CompanionID = s.EngineID() }
	if event.RunID == "" { event.RunID = s.runID }
	if event.RunID == "" { event.RunID = "session-" + strconv.FormatUint(s.StreamID, 10) }
	return event
}

func (s TaskSnapshot) EngineID() string {
	if s.engineID != "" { return s.engineID }
	return "acp"
}

func (s *TaskSnapshot) ResetRun() {
	s.Status, s.StopReason, s.Termination = "running", "", ""
	s.Interrupted = false
	s.UnknownTools = nil
	s.PendingApproval = nil
}

type RestoredTask struct {
	History iter.Seq[Payload]
	Interrupted bool
	Termination string
	UnknownTools []UnknownTool
}

func (s *TaskSnapshot) Restore(restore RestoredTask) bool {
	changed := s.Version == 0
	status, reason := "idle", ""
	if restore.Interrupted { status, reason = "interrupted", "aborted" }
	if len(s.Items) == 0 && s.ProjectionError == "" && restore.History != nil {
		for payload := range restore.History {
			event := s.Route(Runtime(payload))
			if event.Seq == 0 { event.Seq = 1 }
			s.Apply(event)
			changed = true
			if s.ProjectionError != "" { break }
		}
	}
	changed = changed || s.Interrupted != restore.Interrupted || s.Termination != restore.Termination ||
		s.Status != status || s.StopReason != reason || !slices.Equal(s.UnknownTools, restore.UnknownTools)
	s.Interrupted, s.Termination = restore.Interrupted, restore.Termination
	s.Status, s.StopReason, s.UnknownTools = status, reason, restore.UnknownTools
	s.enforceLimit()
	return changed
}

// MergeStartup adopts the compacted startup history after event staging fills.
func (s *TaskSnapshot) MergeStartup(staged TaskSnapshot) {
	if staged.Status != "" {
		s.Status, s.StopReason, s.Termination = staged.Status, staged.StopReason, staged.Termination
	}
	if staged.engineID != "" { s.engineID = staged.engineID }
	if staged.runID != "" { s.runID = staged.runID }
	if staged.approvalChanged && staged.PendingApproval != nil && staged.PendingApproval.Event != nil {
		pending := *staged.PendingApproval
		event := s.Route(*pending.Event)
		pending.Event = &event
		s.PendingApproval = &pending
	} else if staged.approvalChanged {
		s.PendingApproval = staged.PendingApproval
	}
	for _, item := range staged.Items {
		if item.Event != nil {
			s.applyTool(s.Route(*item.Event))
		} else {
			s.appendItem(item)
		}
	}
	for _, event := range staged.Metadata { s.Apply(s.Route(event)) }
	if staged.ProjectionError != "" { s.ProjectionError = staged.ProjectionError }
	s.enforceLimit()
}

func (s *TaskSnapshot) Apply(event Event) {
	var cancelled bool
	switch p := event.Payload.(type) {
	case RunStarted:
		s.ResetRun()
		s.engineID, s.runID = p.EngineID, event.RunID
	case RunFinished:
		s.echoExpected, s.echoSeen = "", 0
		switch p.Status {
		case RunStatusCancelled:
			s.Status, cancelled = "cancelled", true
		case RunStatusFailed:
			s.Status = "error"
		default:
			s.Status = "completed"
		}
		s.StopReason, s.Termination = p.ReportedReason(), p.Termination
		s.PendingApproval = nil
	case Notice:
		if p.ErrorCode != "" {
			s.Status = "error"
			s.StopReason, s.Termination = "", ""
			s.PendingApproval = nil
		}
	case ApprovalPreparing:
		s.approvalChanged = true
		s.PendingApproval = &PendingApproval{}
	case ApprovalRequested:
		s.approvalChanged = true
		if p.ApprovalID != "" {
			tool := p.Title
			if tool == "" { tool = p.ToolName }
			s.PendingApproval = &PendingApproval{ID: p.ApprovalID, Tool: tool, Event: &event}
		}
	case ApprovalResolved:
		s.approvalChanged = true
		if s.PendingApproval != nil && (p.ApprovalID == "" || p.ApprovalID == s.PendingApproval.ID) {
			s.PendingApproval = nil
		}
	case TextDelta, ToolStarted, ToolFinished, ToolOutput:
		if s.PendingApproval != nil && s.PendingApproval.ID == "" { s.PendingApproval = nil }
	}

	if s.ProjectionError != "" {
		s.enforceLimit()
		return
	}
	previousUserChunk := s.lastUserChunk
	s.lastUserChunk = event.Type == EventUserMessageChunk
	switch p := event.Payload.(type) {
	case UsageUpdated, ContextEstimated, ConfigUpdated, ModelsUpdated, ModesUpdated, CommandsUpdated, SessionChanged:
		if s.Metadata == nil { s.Metadata = make(map[EventType]Event) }
		if previous, ok := s.Metadata[event.Type]; ok { s.bytes -= Size(previous) }
		s.Metadata[event.Type] = event
		s.bytes += Size(event)
	case UserMessageChunk:
		if len(p.Content) != 0 {
			var block struct { Type string `json:"type"` }
			if json.Unmarshal(p.Content, &block) != nil || (block.Type != "" && block.Type != "text") {
				s.ProjectionError = "ACP 用户消息包含无法从快照恢复的非文本内容。"
				break
			}
		}
		text := p.Text
		if s.echoExpected != "" {
			if strings.HasPrefix(s.echoExpected[s.echoSeen:], text) {
				s.echoSeen += len(text)
				if s.echoSeen == len(s.echoExpected) { s.echoExpected, s.echoSeen = "", 0 }
				break
			}
			text = s.echoExpected[:s.echoSeen] + text
			s.echoExpected, s.echoSeen = "", 0
		}
		last := len(s.Items)-1
		if previousUserChunk && last >= 0 && s.Items[last].Kind == "user" && (p.MessageID == "" || s.Items[last].MessageID == p.MessageID) {
			s.extendText(last, text)
		} else {
			s.appendItem(TaskDisplayItem{Kind: "user", Text: text, MessageID: p.MessageID})
		}
	case UserSubmitted:
		s.appendItem(TaskDisplayItem{Kind: "user", Text: p.Text, Images: p.Images, MessageID: p.MessageID, Status: p.Status})
		s.echoExpected, s.echoSeen = p.Text, 0
	case SubmissionUpdated:
		for i := len(s.Items)-1; i >= 0; i-- {
			item := &s.Items[i]
			if item.Kind == "user" && item.MessageID == p.MessageID {
				item.Status = p.Status
				break
			}
		}
	case RunSteered:
		s.appendItem(TaskDisplayItem{Kind: "user", Text: p.Text, Images: p.Images})
	case PlanUpdated:
		s.appendText("plan", string(p.Entries))
	case Notice:
		kind := "system"
		if p.ErrorCode != "" { kind = "error" }
		s.appendText(kind, p.Text)
	case RunFinished:
		if !cancelled { s.appendText("error", p.Error) }
	case ToolStarted, ToolOutput, ToolFinished:
		s.applyTool(event)
	case ReasoningDelta:
		s.appendText("reasoning", p.Text)
	case TextDelta:
		s.appendText("text", p.Text)
	case EngineOutput:
		s.appendText("text", p.Text)
	}

	s.enforceLimit()
}

// EnforceLimit also covers task state that arrives outside the event stream.
func (s *TaskSnapshot) EnforceLimit() { s.enforceLimit() }

func (s *TaskSnapshot) stateBytes() int {
	size := len(s.Termination) + len(s.StopReason) + len(s.Key)
	for _, item := range s.UnknownTools { size += 64 + len(item.CallID) + len(item.Name) + len(item.Reason) }
	return size
}

func (s *TaskSnapshot) enforceLimit() {
	stateBytes := s.stateBytes()
	if s.bytes+stateBytes+s.approvalBytes() > RetainedBytes-4096 {
		s.ProjectionError = projectionOverflow
	}
	if s.ProjectionError != "" {
		s.Items, s.Metadata, s.tools = nil, nil, nil
		s.text, s.toolOutput = nil, nil
		s.echoExpected, s.echoSeen = "", 0
		s.bytes = 0
		if stateBytes+s.approvalBytes() > RetainedBytes-4096 {
			s.UnknownTools = nil
			s.Key, s.Termination, s.StopReason = "", "", ""
			if s.approvalBytes() > RetainedBytes-4096 { s.PendingApproval.Event = nil }
		}
	}
}

func (s *TaskSnapshot) approvalBytes() int {
	if s.PendingApproval != nil && s.PendingApproval.Event != nil { return Size(*s.PendingApproval.Event) }
	return 0
}

func (s *TaskSnapshot) appendItem(item TaskDisplayItem) {
	s.bytes += 128 + stringSize(item.Text) + stringSize(item.MessageID) + stringsSize(item.Images)
	s.Items = append(s.Items, item)
	s.text = nil
}

func (s *TaskSnapshot) appendText(kind, text string) {
	if text == "" { return }
	last := len(s.Items)-1
	if last >= 0 && s.Items[last].Kind == kind && kind != "system" && kind != "plan" {
		s.extendText(last, text)
		return
	}
	s.appendItem(TaskDisplayItem{Kind: kind, Text: text})
}

func (s *TaskSnapshot) extendText(index int, text string) {
	item := &s.Items[index]
	if s.text == nil {
		s.text = &strings.Builder{}
		s.text.WriteString(item.Text)
	}
	s.text.WriteString(text)
	item.Text = s.text.String()
	s.bytes += stringSize(text)
}

// ToolFields extracts the common state for tool updates and adapter conversion.
func ToolFields(event Event) (id, name string, status ToolStatus, output string, detail ToolDetails) {
	switch p := event.Payload.(type) {
	case ToolStarted:
		detail = p.Details
		if detail.Title == "" { detail.Title = p.Title }
		if len(detail.Arguments) == 0 { detail.Arguments = p.Arguments }
		return p.ToolCallID, p.ToolName, p.Status, p.Output, detail
	case ToolFinished:
		detail = p.Details
		if p.Diff != nil {
			detail.Path, detail.Unified = p.Diff.Path, p.Diff.Unified
		}
		return p.ToolCallID, p.ToolName, p.Status, p.Output, detail
	case ToolOutput:
		return p.ToolCallID, p.ToolName, ToolStatusRunning, p.Chunk, ToolDetails{Title: p.ToolName}
	}
	return
}

func (s *TaskSnapshot) applyTool(event Event) {
	id, name, status, output, detail := ToolFields(event)
	if s.tools == nil { s.tools = make(map[string]int) }
	if i, found := s.tools[id]; id != "" && found {
		previous := s.Items[i].Event
		_, _, previousStatus, previousOutput, previousDetail := ToolFields(*previous)
		if detail.Fields == nil && len(detail.Arguments) == 0 {
			if status == ToolStatusRunning && previousStatus == ToolStatusRunning {
				if s.toolOutput == nil { s.toolOutput = make(map[string]*strings.Builder) }
				buffer := s.toolOutput[id]
				if buffer == nil {
					buffer = &strings.Builder{}
					buffer.WriteString(previousOutput)
					s.toolOutput[id] = buffer
				}
				buffer.WriteString(output)
				output = buffer.String()
			} else if output == "" {
				output = previousOutput
			}
			detail.Fields, detail.Arguments = previousDetail.Fields, previousDetail.Arguments
		} else {
			delete(s.toolOutput, id)
		}
		if detail.Title == "" { detail.Title = previousDetail.Title }
		if detail.Path == "" { detail.Path = previousDetail.Path }
		if detail.Unified == "" { detail.Unified = previousDetail.Unified }
		s.bytes -= Size(*previous)
		merged := ToolUpdate(id, name, status, output, detail)
		if original, ok := event.Payload.(ToolFinished); ok {
			finished := merged.(ToolFinished)
			finished.ErrorCode, finished.Error = original.ErrorCode, original.Error
			merged = finished
		}
		event.Payload = merged
		event.Type = event.Payload.EventType()
		s.Items[i].Event = &event
	} else {
		if id != "" { s.tools[id] = len(s.Items) }
		s.appendItem(TaskDisplayItem{Kind: "tool", Event: &event})
	}
	if status != ToolStatusRunning { delete(s.toolOutput, id) }
	s.bytes += Size(event)
}
