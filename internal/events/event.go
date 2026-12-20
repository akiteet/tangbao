package events

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Event is the strongly-typed discriminated union wrapper combining Envelope metadata,
// a discriminator Type, and a sealed concrete Payload.
type Event struct {
	Envelope
	Type    EventType
	Payload Payload

	// StreamID identifies the local task stream for adapters that resume by cursor.
	StreamID uint64
}

type wireEvent struct {
	Type         EventType       `json:"type"`
	SessionID    string          `json:"sessionId"`
	SessionKind  SessionKind     `json:"sessionKind"`
	RunID        string          `json:"runId"`
	Lane         Lane            `json:"lane"`
	ReplyToMsgID string          `json:"replyToMsgId"`
	CompanionID      string          `json:"companionId"`
	Mentions     []string        `json:"mentions"`
	Seq          uint64          `json:"seq"`
	Payload      json.RawMessage `json:"payload"`
}

// New constructs and validates an Event from its envelope and concrete payload.
func New(env Envelope, payload Payload) (Event, error) {
	if payload == nil {
		return Event{}, errors.New("event payload is required")
	}
	env.Mentions = normalizeMentions(env.Mentions)
	ev := Event{
		Envelope: env,
		Type:     payload.EventType(),
		Payload:  payload,
	}
	if err := ev.Validate(); err != nil {
		return Event{}, err
	}
	return ev, nil
}

// Validate checks the envelope, discriminator consistency, and payload invariants.
func (e Event) Validate() error {
	if e.Payload == nil {
		return errors.New("event payload is required")
	}
	if err := e.Type.Validate(); err != nil {
		return err
	}
	if e.Type != e.Payload.EventType() {
		return fmt.Errorf("event type %q does not match payload type %q", e.Type, e.Payload.EventType())
	}
	if err := e.Envelope.Validate(); err != nil {
		return err
	}
	if err := e.Payload.Validate(); err != nil {
		return err
	}
	return nil
}

// MarshalJSON serializes a validated Event with stable JSON tags and non-null mentions.
func (e Event) MarshalJSON() ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}
	payloadBytes, err := json.Marshal(e.Payload)
	if err != nil {
		return nil, err
	}
	wire := wireEvent{
		Type:         e.Type,
		SessionID:    e.SessionID,
		SessionKind:  e.SessionKind,
		RunID:        e.RunID,
		Lane:         e.Lane,
		ReplyToMsgID: e.ReplyToMsgID,
		CompanionID:      e.CompanionID,
		Mentions:     normalizeMentions(e.Mentions),
		Seq:          e.Seq,
		Payload:      payloadBytes,
	}
	return json.Marshal(wire)
}

// UnmarshalJSON decodes a wire Event into its concrete Payload variant and validates it.
func (e *Event) UnmarshalJSON(data []byte) error {
	var wire wireEvent
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if err := wire.Type.Validate(); err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(wire.Payload)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '{' {
		return fmt.Errorf("event %q payload must be a JSON object", wire.Type)
	}
	payload, err := unmarshalPayload(wire.Type, trimmed)
	if err != nil {
		return err
	}
	decoded := Event{
		Envelope: Envelope{
			SessionID:    wire.SessionID,
			SessionKind:  wire.SessionKind,
			RunID:        wire.RunID,
			Lane:         wire.Lane,
			ReplyToMsgID: wire.ReplyToMsgID,
			CompanionID:      wire.CompanionID,
			Mentions:     normalizeMentions(wire.Mentions),
			Seq:          wire.Seq,
		},
		Type:    wire.Type,
		Payload: payload,
	}
	if err := decoded.Validate(); err != nil {
		return err
	}
	*e = decoded
	return nil
}

func unmarshalPayload(t EventType, raw []byte) (Payload, error) {
	switch t {
	case EventRunStarted:
		var p RunStarted
		return p, json.Unmarshal(raw, &p)
	case EventTextDelta:
		var p TextDelta
		return p, json.Unmarshal(raw, &p)
	case EventReasoningDelta:
		var p ReasoningDelta
		return p, json.Unmarshal(raw, &p)
	case EventToolStarted:
		var p ToolStarted
		return p, json.Unmarshal(raw, &p)
	case EventToolOutput:
		var p ToolOutput
		return p, json.Unmarshal(raw, &p)
	case EventToolFinished:
		var p ToolFinished
		return p, json.Unmarshal(raw, &p)
	case EventApprovalRequested:
		var p ApprovalRequested
		return p, json.Unmarshal(raw, &p)
	case EventApprovalResolved:
		var p ApprovalResolved
		return p, json.Unmarshal(raw, &p)
	case EventRunSteered:
		var p RunSteered
		return p, json.Unmarshal(raw, &p)
	case EventMemoryChanged:
		var p MemoryChanged
		return p, json.Unmarshal(raw, &p)
	case EventUsageUpdated:
		var p UsageUpdated
		return p, json.Unmarshal(raw, &p)
	case EventContextEstimated:
		var p ContextEstimated
		return p, json.Unmarshal(raw, &p)
	case EventRunFinished:
		var p RunFinished
		return p, json.Unmarshal(raw, &p)
	case EventNotice:
		var p Notice
		return p, json.Unmarshal(raw, &p)
	case EventPlanUpdated:
		var p PlanUpdated
		return p, json.Unmarshal(raw, &p)
	case EventUserMessageChunk:
		var p UserMessageChunk
		return p, json.Unmarshal(raw, &p)
	case EventUserSubmitted:
		var p UserSubmitted
		return p, json.Unmarshal(raw, &p)
	case EventSubmissionUpdated:
		var p SubmissionUpdated
		return p, json.Unmarshal(raw, &p)
	case EventApprovalPreparing:
		var p ApprovalPreparing
		return p, json.Unmarshal(raw, &p)
	case EventSessionChanged:
		var p SessionChanged
		return p, json.Unmarshal(raw, &p)
	case EventModelsUpdated:
		var p ModelsUpdated
		return p, json.Unmarshal(raw, &p)
	case EventModesUpdated:
		var p ModesUpdated
		return p, json.Unmarshal(raw, &p)
	case EventConfigUpdated:
		var p ConfigUpdated
		return p, json.Unmarshal(raw, &p)
	case EventCommandsUpdated:
		var p CommandsUpdated
		return p, json.Unmarshal(raw, &p)
	case EventEngineOutput:
		var p EngineOutput
		return p, json.Unmarshal(raw, &p)
	case EventTaskCheckpoint:
		var p TaskCheckpoint
		return p, json.Unmarshal(raw, &p)
	case EventCodeWorkspaceChanged:
		var p CodeWorkspaceChanged
		return p, json.Unmarshal(raw, &p)
	case EventWidgetAttached:
		var p WidgetAttached
		return p, json.Unmarshal(raw, &p)
	case EventADECardUpdated:
		var p ADECardUpdated
		return p, json.Unmarshal(raw, &p)
	default:
		return nil, fmt.Errorf("unknown event type %q", t)
	}
}
