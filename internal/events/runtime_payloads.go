package events

import (
	"encoding/json"
	"errors"
	"strings"
)

// ACPConfigOption is an option supplied by the agent, including its unmodified
// select values or value groups. The agent remains authoritative for values.
type ACPConfigOption struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Category     string          `json:"category,omitempty"`
	Type         string          `json:"type"`
	CurrentValue string          `json:"currentValue,omitempty"`
	Options      json.RawMessage `json:"options,omitempty"`
}

type ACPModel struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type ACPModels struct {
	CurrentModelID  string     `json:"currentModelId"`
	AvailableModels []ACPModel `json:"availableModels"`
	CanSetModel     bool       `json:"canSetModel"`
}

type ACPMode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type ACPModes struct {
	CurrentModeID  string    `json:"currentModeId"`
	AvailableModes []ACPMode `json:"availableModes"`
	CanSetMode     bool      `json:"canSetMode"`
}

type Notice struct {
	Text string `json:"text"`
	ErrorCode ErrorCode `json:"errorCode,omitempty"`
	Attempt int `json:"attempt,omitempty"`
}

func (Notice) isPayload() {}
func (Notice) EventType() EventType { return EventNotice }
func (p Notice) Validate() error {
	if p.ErrorCode != "" {
		return p.ErrorCode.Validate()
	}
	return nil
}

type PlanUpdated struct {
	Entries json.RawMessage `json:"entries"`
}

func (PlanUpdated) isPayload() {}
func (PlanUpdated) EventType() EventType { return EventPlanUpdated }
func (p PlanUpdated) Validate() error {
	if !json.Valid(p.Entries) {
		return errors.New("plan_updated: entries must be valid JSON")
	}
	return nil
}

type UserMessageChunk struct {
	Text string `json:"text,omitempty"`
	MessageID string `json:"messageId,omitempty"`
	Content json.RawMessage `json:"content,omitempty"`
}

func (UserMessageChunk) isPayload() {}
func (UserMessageChunk) EventType() EventType { return EventUserMessageChunk }
func (p UserMessageChunk) Validate() error {
	if p.Text == "" && len(p.Content) == 0 {
		return errors.New("user_message_chunk: text or content is required")
	}
	return nil
}

type UserSubmitted struct {
	Text string `json:"text"`
	MessageID string `json:"messageId,omitempty"`
	Status string `json:"status,omitempty"`
	Source string `json:"source,omitempty"`
	Images []string `json:"images,omitempty"`
}

func (UserSubmitted) isPayload() {}
func (UserSubmitted) EventType() EventType { return EventUserSubmitted }
func (UserSubmitted) Validate() error { return nil }

type SubmissionUpdated struct {
	MessageID string `json:"messageId"`
	Status string `json:"status"`
}

func (SubmissionUpdated) isPayload() {}
func (SubmissionUpdated) EventType() EventType { return EventSubmissionUpdated }
func (p SubmissionUpdated) Validate() error {
	if strings.TrimSpace(p.MessageID) == "" {
		return errors.New("submission_updated: messageId is required")
	}
	switch p.Status {
	case "accepted", "failed", "cancelled":
		return nil
	default:
		return errors.New("submission_updated: invalid status")
	}
}

type ApprovalPreparing struct{}

func (ApprovalPreparing) isPayload() {}
func (ApprovalPreparing) EventType() EventType { return EventApprovalPreparing }
func (ApprovalPreparing) Validate() error { return nil }

type SessionChanged struct {
	SessionID string `json:"sessionId"`
	CanResume bool `json:"canResume"`
}

func (SessionChanged) isPayload() {}
func (SessionChanged) EventType() EventType { return EventSessionChanged }
func (p SessionChanged) Validate() error {
	if strings.TrimSpace(p.SessionID) == "" {
		return errors.New("session_changed: sessionId is required")
	}
	return nil
}

type ModelsUpdated struct {
	Models *ACPModels `json:"models"`
}

func (ModelsUpdated) isPayload() {}
func (ModelsUpdated) EventType() EventType { return EventModelsUpdated }
func (ModelsUpdated) Validate() error { return nil }

type ModesUpdated struct {
	Modes *ACPModes `json:"modes"`
}

func (ModesUpdated) isPayload() {}
func (ModesUpdated) EventType() EventType { return EventModesUpdated }
func (ModesUpdated) Validate() error { return nil }

type ConfigUpdated struct {
	Options []ACPConfigOption `json:"options"`
}

func (ConfigUpdated) isPayload() {}
func (ConfigUpdated) EventType() EventType { return EventConfigUpdated }
func (ConfigUpdated) Validate() error { return nil }

type CommandsUpdated struct {
	Commands json.RawMessage `json:"commands"`
}

func (CommandsUpdated) isPayload() {}
func (CommandsUpdated) EventType() EventType { return EventCommandsUpdated }
func (p CommandsUpdated) Validate() error {
	if !json.Valid(p.Commands) {
		return errors.New("commands_updated: commands must be valid JSON")
	}
	return nil
}

type EngineOutput struct {
	Text string `json:"text"`
}

func (EngineOutput) isPayload() {}
func (EngineOutput) EventType() EventType { return EventEngineOutput }
func (EngineOutput) Validate() error { return nil }

type TaskCheckpoint struct {
	Snapshot *TaskSnapshot `json:"snapshot"`
}

func (TaskCheckpoint) isPayload() {}
func (TaskCheckpoint) EventType() EventType { return EventTaskCheckpoint }
func (p TaskCheckpoint) Validate() error {
	if p.Snapshot == nil {
		return errors.New("task_checkpoint: snapshot is required")
	}
	return nil
}

type CodeWorkspaceChanged struct {
	ProjectID string `json:"projectId,omitempty"`
	TaskID    string `json:"taskId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}

func (CodeWorkspaceChanged) isPayload() {}
func (CodeWorkspaceChanged) EventType() EventType { return EventCodeWorkspaceChanged }
func (CodeWorkspaceChanged) Validate() error { return nil }
