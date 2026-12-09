package approval

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
)

var (
	// ErrNotPending is returned when an approval ID is unknown or no longer pending.
	ErrNotPending = errors.New("approval not pending")
	// ErrAlreadyResolved is returned when a duplicate resolution is attempted on an
	// already-approved or already-rejected approval.
	ErrAlreadyResolved = errors.New("approval already resolved")
	// ErrApprovalExpired is returned when an approval timed out or a caller attempts
	// to resolve an expired approval.
	ErrApprovalExpired = errors.New("approval expired")
	// ErrApprovalCancelled is returned when a caller attempts to resolve a cancelled approval.
	ErrApprovalCancelled = errors.New("approval cancelled")
	// ErrInvalidDecision is returned when a frame-mode decision is not approve/reject.
	ErrInvalidDecision = errors.New("decision must be approve or reject")
	// ErrDecisionNotOffered is returned when a permission decision is not in the offered options.
	ErrDecisionNotOffered = errors.New("decision not offered by agent")
	// ErrRejected is returned to the requester when the user rejects an approval.
	ErrRejected = errors.New("approval rejected")
)

// State mirrors the persistent approval state machine in code.db.
type State string

const (
	StatePending   State = "pending"
	StateApproved  State = "approved"
	StateRejected  State = "rejected"
	StateExpired   State = "expired"
	StateCancelled State = "cancelled"
)

// Record represents a durably persisted approval lifecycle record.
type Record struct {
	ID          string
	TaskID      string
	SessionID   string
	RunID       string
	ToolCallID  string
	ToolName    string
	Title       string
	Payload     string
	OptionsJSON string
	State       State
	Decision    string
	ResolvedBy  string
	RequestedAt int64
	ResolvedAt  int64
}

// PermissionOption describes one selectable permission option offered by an agent.
type PermissionOption struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label,omitempty"`
}

// RequestOptions describes an approval request for WaitWithTimeout.
type RequestOptions struct {
	TaskID     string
	SessionID  string
	RunID      string
	ToolCallID string
	ToolName   string
	Title      string
	Payload    string
	// Options maps decision kind (e.g. "allow_once", "allow_always", "reject_once",
	// "reject_always") to the engine-specific option ID. When both Options and
	// PermissionOptions are empty, the request uses approve/reject frame mode.
	Options map[string]string
	// PermissionOptions preserves the full ordered list of agent-offered options,
	// including multiple options that share the same kind. When non-empty, callers
	// may resolve by exact Option.ID or fall back to legacy decision kind strings.
	PermissionOptions []PermissionOption
	// Emit is invoked with the newly generated UUID before waiting.
	Emit func(id string)
}

// PersistenceStore durably stores approval records and enforces single-winner
// atomic state transitions across restarts and concurrent clients.
// *codedb.DB satisfies this interface directly.
type PersistenceStore interface {
	InsertApprovalRecord(ctx context.Context, rec Record) error
	ResolveApprovalRecord(ctx context.Context, id string, state State, decision, resolvedBy string, resolvedAt int64) (existing Record, won bool, err error)
	GetApprovalRecord(ctx context.Context, id string) (Record, bool, error)
}

// NewUUID generates a cryptographically random RFC 4122 UUIDv4 string.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("approval: crypto/rand failed: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40 // Version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func errForTerminalState(state State) error {
	switch state {
	case StateExpired:
		return ErrApprovalExpired
	case StateCancelled:
		return ErrApprovalCancelled
	case StateApproved, StateRejected:
		return ErrAlreadyResolved
	default:
		return ErrNotPending
	}
}
