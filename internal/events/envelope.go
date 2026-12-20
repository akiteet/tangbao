package events

import (
	"errors"
	"fmt"
	"strings"
)

// Envelope carries the routing, attribution, and ordering metadata required on every event.
// All eight fields are always serialized on the wire without omitempty.
type Envelope struct {
	SessionID    string      `json:"sessionId"`
	SessionKind  SessionKind `json:"sessionKind"`
	RunID        string      `json:"runId"`
	Lane         Lane        `json:"lane"`
	ReplyToMsgID string      `json:"replyToMsgId"`
	CompanionID      string      `json:"companionId"`
	Mentions     []string    `json:"mentions"`
	Seq          uint64      `json:"seq"`
}

// Validate checks that all required envelope fields and enums are populated and valid.
// ReplyToMsgID may be empty for root/unthreaded runs, and Mentions may be empty,
// though non-empty Mentions entries must not be blank.
func (e Envelope) Validate() error {
	if strings.TrimSpace(e.SessionID) == "" {
		return errors.New("sessionId is required")
	}
	if err := e.SessionKind.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(e.RunID) == "" {
		return errors.New("runId is required")
	}
	if err := e.Lane.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(e.CompanionID) == "" {
		return errors.New("companionId is required")
	}
	for i, mention := range e.Mentions {
		if strings.TrimSpace(mention) == "" {
			return fmt.Errorf("mentions[%d] must not be blank", i)
		}
	}
	if e.Seq == 0 {
		return errors.New("seq must be greater than 0")
	}
	return nil
}

func normalizeMentions(mentions []string) []string {
	if len(mentions) == 0 {
		return []string{}
	}
	cp := make([]string, len(mentions))
	copy(cp, mentions)
	return cp
}
