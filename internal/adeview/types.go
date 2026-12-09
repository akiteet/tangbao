// Package adeview projects ADE task, session, approval, verification, and git
// state into compact, strongly-typed card snapshots shared by Bot UI and future
// remote adapters.
package adeview

import (
	"encoding/json"
	"strings"
	"time"

	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
)

const (
	MaxExcerptRunes          = 360
	MaxStepSummaryRunes      = 120
	MaxRecentSteps           = 5
	MaxDiffTopFiles          = 5
	MaxFinalSummaryBytes     = 2048
	DefaultBotStatusMaxRunes = 1200
)

// ADECardState enumerates the lifecycle states of an ADE task card.
type ADECardState string

const (
	StateIdle            ADECardState = "idle"
	StateStarting        ADECardState = "starting"
	StateRunning         ADECardState = "running"
	StateWaitingApproval ADECardState = "waiting_approval"
	StateVerifying       ADECardState = "verifying"
	StateCompleted       ADECardState = "completed"
	StateFailed          ADECardState = "failed"
	StateCancelled       ADECardState = "cancelled"
)

// IsTerminal reports whether s is a completed/failed/cancelled terminal state.
func (s ADECardState) IsTerminal() bool {
	switch s {
	case StateCompleted, StateFailed, StateCancelled:
		return true
	default:
		return false
	}
}

// IsInProgress reports whether s represents an active in-progress lifecycle state.
func (s ADECardState) IsInProgress() bool {
	switch s {
	case StateStarting, StateRunning, StateWaitingApproval, StateVerifying:
		return true
	default:
		return false
	}
}

// ADEStepBrief summarizes one recent tool or execution step on a card.
type ADEStepBrief struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
	Error   string `json:"error,omitempty"`
}

// ADEDiffSummary summarizes working-tree file changes for a task workspace.
type ADEDiffSummary struct {
	FilesChanged int      `json:"filesChanged"`
	Added        int      `json:"added,omitempty"`
	Deleted      int      `json:"deleted,omitempty"`
	TopFiles     []string `json:"topFiles,omitempty"`
}

// ADEApprovalBrief summarizes one pending approval request rendered on a card.
type ADEApprovalBrief struct {
	ApprovalID  string                  `json:"approvalId"`
	TaskID      string                  `json:"taskId,omitempty"`
	SessionID   string                  `json:"sessionId,omitempty"`
	ToolCallID  string                  `json:"toolCallId,omitempty"`
	ToolName    string                  `json:"toolName"`
	Title       string                  `json:"title,omitempty"`
	ArgsSummary string                  `json:"argsSummary,omitempty"`
	RiskLevel   string                  `json:"riskLevel,omitempty"` // low | medium | high
	Options     []events.ApprovalOption `json:"options,omitempty"`
	RequestedAt int64                   `json:"requestedAt,omitempty"`
}

// ADEVerifyBrief summarizes the most recent verification run for a task.
type ADEVerifyBrief struct {
	RunID      string                    `json:"runId"`
	Command    string                    `json:"command"`
	Status     codedb.VerificationStatus `json:"status"`
	ExitCode   int                       `json:"exitCode,omitempty"`
	Stale      bool                      `json:"stale,omitempty"`
	FinishedAt int64                     `json:"finishedAt,omitempty"`
}

// ActionBrief describes one human-initiated action taken on an ADE card
// (approve/reject/cancel/prompt/verify) for Bot context injection.
type ActionBrief struct {
	Actor     string `json:"actor"`
	Kind      string `json:"kind"`
	TaskID    string `json:"taskId"`
	SessionID string `json:"sessionId,omitempty"`
	Brief     string `json:"brief,omitempty"`
	At        int64  `json:"at"`
}

// ADECardSnapshot is the authoritative projected view model for an ADE task card.
type ADECardSnapshot struct {
	CardID           string               `json:"cardId"`
	HostID           string               `json:"hostId,omitempty"`
	ProjectID        string               `json:"projectId"`
	ProjectName      string               `json:"projectName,omitempty"`
	TaskID           string               `json:"taskId"`
	TaskTitle        string               `json:"taskTitle"`
	Goal             string               `json:"goal,omitempty"`
	SessionID        string               `json:"sessionId,omitempty"`
	SessionTitle     string               `json:"sessionTitle,omitempty"`
	SessionKind      codedb.TabKind       `json:"sessionKind,omitempty"`
	EngineID         string               `json:"engineId,omitempty"`
	Model            string               `json:"model,omitempty"`
	Branch           string               `json:"branch,omitempty"`
	WorktreeKind     codedb.WorkspaceKind `json:"worktreeKind,omitempty"`
	State            ADECardState         `json:"state"`
	Unread           bool                 `json:"unread,omitempty"`
	Version          uint64               `json:"version"`
	StartedAt        int64                `json:"startedAt,omitempty"`
	UpdatedAt        int64                `json:"updatedAt,omitempty"`
	ElapsedMs        int64                `json:"elapsedMs,omitempty"`
	CurrentStep      string               `json:"currentStep,omitempty"`
	PlanDone         int                  `json:"planDone,omitempty"`
	PlanTotal        int                  `json:"planTotal,omitempty"`
	RecentSteps      []ADEStepBrief       `json:"recentSteps,omitempty"`
	LatestExcerpt    string               `json:"latestExcerpt,omitempty"`
	DiffSummary      *ADEDiffSummary      `json:"diffSummary,omitempty"`
	PendingApprovals []ADEApprovalBrief   `json:"pendingApprovals,omitempty"`
	LastVerify       *ADEVerifyBrief      `json:"lastVerify,omitempty"`
	CanCancelTurn    bool                 `json:"canCancelTurn,omitempty"`
	CanSendPrompt    bool                 `json:"canSendPrompt,omitempty"`
	FromFinalSummary bool                 `json:"fromFinalSummary,omitempty"`
}

// DeriveInput bundles all authoritative inputs needed to derive an ADECardSnapshot.
type DeriveInput struct {
	ProjectName      string
	Detail           codehost.TaskDetail
	SessionID        string
	Snapshot         *events.TaskSnapshot
	HasLiveSession   bool
	PendingApprovals []codedb.Approval
	LastVerify       *codedb.VerificationRun
	VerifyStale      bool
	Diff             *ADEDiffSummary
	FinalSummaryJSON string
	Revision         uint64
	Now              time.Time
}

// CardIDFor builds the stable identifier for a task/session card.
func CardIDFor(taskID, sessionID string) string {
	taskID = strings.TrimSpace(taskID)
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return taskID
	}
	return taskID + ":" + sessionID
}

// CardKey returns the stable session-scoped key (SessionID if non-empty, else TaskID).
func (c ADECardSnapshot) CardKey() string {
	if sid := strings.TrimSpace(c.SessionID); sid != "" {
		return sid
	}
	return strings.TrimSpace(c.TaskID)
}

// IsActive reports whether this session is currently in progress or waiting on approval.
func (c ADECardSnapshot) IsActive() bool {
	if strings.TrimSpace(c.TaskID) == "" {
		return false
	}
	return len(c.PendingApprovals) > 0 || c.State.IsInProgress()
}

// IsCompletedUnread reports whether this session finished in a terminal state and is awaiting user review.
func (c ADECardSnapshot) IsCompletedUnread() bool {
	if strings.TrimSpace(c.TaskID) == "" {
		return false
	}
	return c.State.IsTerminal() && c.Unread
}

// IsBotVisible reports whether this session should be shown in Bot ADE surfaces
// (strictly in-progress or completed-and-unread sessions).
func (c ADECardSnapshot) IsBotVisible() bool {
	return c.IsActive() || c.IsCompletedUnread()
}

// MarshalFinalSummary encodes a terminal snapshot into compact JSON strictly
// bounded by MaxFinalSummaryBytes (2048 bytes) for storage in code.db.
func MarshalFinalSummary(snap ADECardSnapshot) (string, error) {
	compact := ADECardSnapshot{
		CardID:        snap.CardID,
		HostID:        snap.HostID,
		ProjectID:     snap.ProjectID,
		ProjectName:   snap.ProjectName,
		TaskID:        snap.TaskID,
		TaskTitle:     truncateRunes(snap.TaskTitle, 120),
		SessionID:     snap.SessionID,
		SessionTitle:  truncateRunes(snap.SessionTitle, 80),
		SessionKind:   snap.SessionKind,
		EngineID:      snap.EngineID,
		Model:         snap.Model,
		Branch:        snap.Branch,
		WorktreeKind:  snap.WorktreeKind,
		State:         snap.State,
		Version:       snap.Version,
		StartedAt:     snap.StartedAt,
		UpdatedAt:     snap.UpdatedAt,
		ElapsedMs:     snap.ElapsedMs,
		PlanDone:      snap.PlanDone,
		PlanTotal:     snap.PlanTotal,
		LatestExcerpt: truncateRunes(snap.LatestExcerpt, MaxExcerptRunes),
	}
	if len(snap.RecentSteps) > 0 {
		limit := len(snap.RecentSteps)
		if limit > MaxRecentSteps {
			limit = MaxRecentSteps
		}
		compact.RecentSteps = make([]ADEStepBrief, 0, limit)
		for _, st := range snap.RecentSteps[len(snap.RecentSteps)-limit:] {
			compact.RecentSteps = append(compact.RecentSteps, ADEStepBrief{
				ID:      st.ID,
				Name:    st.Name,
				Title:   truncateRunes(st.Title, 80),
				Status:  st.Status,
				Summary: truncateRunes(st.Summary, 80),
				Error:   truncateRunes(st.Error, 80),
			})
		}
	}
	if snap.DiffSummary != nil {
		diff := *snap.DiffSummary
		if len(diff.TopFiles) > MaxDiffTopFiles {
			diff.TopFiles = append([]string(nil), diff.TopFiles[:MaxDiffTopFiles]...)
		} else if len(diff.TopFiles) > 0 {
			diff.TopFiles = append([]string(nil), diff.TopFiles...)
		}
		compact.DiffSummary = &diff
	}
	if snap.LastVerify != nil {
		v := *snap.LastVerify
		v.Command = truncateRunes(v.Command, 120)
		compact.LastVerify = &v
	}

	raw, err := json.Marshal(compact)
	if err != nil {
		return "", err
	}
	if len(raw) <= MaxFinalSummaryBytes {
		return string(raw), nil
	}

	// Progressively trim optional detail fields until within 2KB budget.
	for _, excerptCap := range []int{240, 140, 80} {
		compact.LatestExcerpt = truncateRunes(compact.LatestExcerpt, excerptCap)
		if len(compact.RecentSteps) > 3 {
			compact.RecentSteps = compact.RecentSteps[len(compact.RecentSteps)-3:]
		}
		if compact.DiffSummary != nil && len(compact.DiffSummary.TopFiles) > 3 {
			compact.DiffSummary.TopFiles = compact.DiffSummary.TopFiles[:3]
		}
		raw, err = json.Marshal(compact)
		if err != nil {
			return "", err
		}
		if len(raw) <= MaxFinalSummaryBytes {
			return string(raw), nil
		}
	}

	compact.RecentSteps = nil
	if compact.DiffSummary != nil {
		compact.DiffSummary.TopFiles = nil
	}
	compact.LatestExcerpt = truncateRunes(compact.LatestExcerpt, 60)
	raw, err = json.Marshal(compact)
	if err != nil {
		return "", err
	}
	if len(raw) <= MaxFinalSummaryBytes {
		return string(raw), nil
	}

	compact.LatestExcerpt = ""
	compact.TaskTitle = truncateRunes(compact.TaskTitle, 64)
	compact.LastVerify = nil
	raw, err = json.Marshal(compact)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// UnmarshalFinalSummary decodes a previously persisted compact summary JSON.
func UnmarshalFinalSummary(raw string) (ADECardSnapshot, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return ADECardSnapshot{}, false
	}
	var snap ADECardSnapshot
	if err := json.Unmarshal([]byte(trimmed), &snap); err != nil {
		return ADECardSnapshot{}, false
	}
	return snap, true
}

func truncateRunes(s string, limit int) string {
	s = strings.TrimSpace(s)
	if limit <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	if limit == 1 {
		return "…"
	}
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}
