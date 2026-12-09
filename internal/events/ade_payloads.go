package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	// WidgetKindADETask identifies a live ADE task status card attached to a Bot message.
	WidgetKindADETask = "ade_task"

	// ADECardSessionNamespace is the Envelope.SessionID namespace used when
	// publishing ADECardUpdated events so onCodeEvent never swallows them.
	ADECardSessionNamespace = "ade:card"
)

// WidgetRef is a lightweight append-only reference to a live card bound to a Bot turn.
type WidgetRef struct {
	Kind      string `json:"kind"`
	TaskID    string `json:"taskId"`
	SessionID string `json:"sessionId,omitempty"`
}

// Validate checks that Kind and TaskID are populated.
func (w WidgetRef) Validate() error {
	if strings.TrimSpace(w.Kind) == "" {
		return errors.New("widget: kind is required")
	}
	if strings.TrimSpace(w.TaskID) == "" {
		return errors.New("widget: taskId is required")
	}
	return nil
}

// WidgetAttached announces that a tool call or turn bound a live widget card to a Bot thread.
type WidgetAttached struct {
	TabID  string    `json:"tabId,omitempty"`
	MsgID  string    `json:"msgId,omitempty"`
	Widget WidgetRef `json:"widget"`
}

func (WidgetAttached) isPayload()           {}
func (WidgetAttached) EventType() EventType { return EventWidgetAttached }
func (p WidgetAttached) Validate() error {
	if err := p.Widget.Validate(); err != nil {
		return fmt.Errorf("widget_attached: %w", err)
	}
	return nil
}

// ADECardUpdated broadcasts a projected ADE task card update to Bot UI and remote clients.
// Publishers should route desktop events with Envelope.SessionID = ADECardSessionNamespace.
type ADECardUpdated struct {
	CardID       string `json:"cardId"`
	TaskID       string `json:"taskId"`
	SessionID    string `json:"sessionId,omitempty"`
	Version      uint64 `json:"version"`
	State        string `json:"state"`
	SnapshotJSON string `json:"snapshotJson,omitempty"`
}

func (ADECardUpdated) isPayload()           {}
func (ADECardUpdated) EventType() EventType { return EventADECardUpdated }
func (p ADECardUpdated) Validate() error {
	if strings.TrimSpace(p.CardID) == "" {
		return errors.New("ade_card_updated: cardId is required")
	}
	if strings.TrimSpace(p.TaskID) == "" {
		return errors.New("ade_card_updated: taskId is required")
	}
	if s := strings.TrimSpace(p.SnapshotJSON); s != "" && !json.Valid([]byte(s)) {
		return errors.New("ade_card_updated: snapshotJson must be valid JSON")
	}
	return nil
}

// ADEActionRecord captures an append-only human action taken directly on an ADE
// status card (such as approve, reject, cancel, prompt, or verify) so the Bot
// journal and next-turn <ade_status> projection stay consistent with user actions.
type ADEActionRecord struct {
	Actor     string `json:"actor"`
	Kind      string `json:"kind"`
	TaskID    string `json:"taskId"`
	SessionID string `json:"sessionId,omitempty"`
	Brief     string `json:"brief,omitempty"`
	At        int64  `json:"at"`
}

// Validate checks required fields of an ADEActionRecord.
func (r ADEActionRecord) Validate() error {
	if strings.TrimSpace(r.Kind) == "" {
		return errors.New("ade_action: kind is required")
	}
	if strings.TrimSpace(r.TaskID) == "" {
		return errors.New("ade_action: taskId is required")
	}
	return nil
}
