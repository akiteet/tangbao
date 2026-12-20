// Package codehost defines the pure Go host Client interface and local
// implementation shared by the native desktop UI (R1a/R1b) and the background
// tangbaod daemon (R2/R3). Every operation carries explicit TaskID/SessionID/
// RunID/ProjectID/WorkspaceID/HostID identifiers — zero implicit "active project"
// state.
package codehost

import (
	"context"
	"errors"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/git"
)

const DefaultHostID = "local"

var (
	ErrWorkspaceUserOwned = errors.New("codehost: refusing to remove user-owned workspace")
	ErrWorkspaceInUse     = errors.New("codehost: workspace is still referenced by active tasks")
	ErrWorkspaceUnsafe    = errors.New("codehost: workspace has uncommitted changes or unmerged commits")
	ErrRunNotActive       = errors.New("codehost: verification run is not active")
)

// CreateTaskReq creates a new task, its resolved workspace, and optionally its
// initial implementer session (skipped when SkipInitialSession is true).
type CreateTaskReq struct {
	HostID             string               `json:"hostId,omitempty"`
	IdempotencyKey     string               `json:"idempotencyKey,omitempty"`
	ProjectID          string               `json:"projectId"`
	ParentTaskID       string               `json:"parentTaskId,omitempty"`
	Title              string               `json:"title"`
	Goal               string               `json:"goal,omitempty"`
	WorkspaceMode      codedb.WorkspaceKind `json:"workspaceMode,omitempty"`
	WorktreePath       string               `json:"worktreePath,omitempty"`
	BranchName         string               `json:"branchName,omitempty"`
	BaseCommit         string               `json:"baseCommit,omitempty"`
	EngineID           string               `json:"engineId,omitempty"`
	ProviderID         string               `json:"providerId,omitempty"`
	Model              string               `json:"model,omitempty"`
	Kind               codedb.TabKind       `json:"kind,omitempty"`
	SkipInitialSession bool                 `json:"skipInitialSession,omitempty"`
}

// UpdateTaskReq updates mutable fields on an existing task.
type UpdateTaskReq struct {
	HostID          string  `json:"hostId,omitempty"`
	TaskID          string  `json:"taskId"`
	Title           *string `json:"title,omitempty"`
	Goal            *string `json:"goal,omitempty"`
	Status          *string `json:"status,omitempty"`
	ActiveSessionID *string `json:"activeSessionId,omitempty"`
	Archived        *bool   `json:"archived,omitempty"`
}

// TaskDetail bundles a task with its authoritative Workspace (single source of
// truth for cwd) and all 1:N TaskSessions.
type TaskDetail struct {
	PendingApproval bool                 `json:"pendingApproval,omitempty"`
	HostID          string               `json:"hostId"`
	Task            codedb.Task          `json:"task"`
	Workspace       codedb.Workspace     `json:"workspace"`
	Sessions        []codedb.TaskSession `json:"sessions"`
}

// CreateSessionReq creates an additional session (e.g. reviewer or subtask)
// attached to an existing task.
type CreateSessionReq struct {
	HistoryPrefix      string             `json:"historyPrefix,omitempty"`
	Activate           bool               `json:"activate,omitempty"`
	HostID             string             `json:"hostId,omitempty"`
	IdempotencyKey     string             `json:"idempotencyKey,omitempty"`
	TaskID             string             `json:"taskId"`
	Title              string             `json:"title,omitempty"`
	Role               codedb.SessionRole `json:"role"`
	EngineID           string             `json:"engineId,omitempty"`
	ProviderID         string             `json:"providerId,omitempty"`
	Model              string             `json:"model,omitempty"`
	Kind               codedb.TabKind     `json:"kind,omitempty"`
	ExternalSessionRef string             `json:"externalSessionRef,omitempty"`
	CanResume          bool               `json:"canResume,omitempty"`
}

// UpdateSessionStatusReq updates mutable metadata/status fields on a session.
type UpdateSessionStatusReq struct {
	HistoryPrefix      *string `json:"historyPrefix,omitempty"`
	HostID             string  `json:"hostId,omitempty"`
	SessionID          string  `json:"sessionId"`
	Title              *string `json:"title,omitempty"`
	Status             *string `json:"status,omitempty"`
	StopReason         *string `json:"stopReason,omitempty"`
	ExternalSessionRef *string `json:"externalSessionRef,omitempty"`
	CanResume          *bool   `json:"canResume,omitempty"`
	Unread             *bool   `json:"unread,omitempty"`
}

// CleanupWorkspaceResult reports the safety inspection and removal outcome of
// CleanupManagedWorkspace.
type CleanupWorkspaceResult struct {
	WorkspaceID string             `json:"workspaceId"`
	Removed     bool               `json:"removed"`
	Safety      git.WorktreeSafety `json:"safety"`
	Warnings    []string           `json:"warnings,omitempty"`
}

// RunVerificationReq runs a verification command inside the task's workspace cwd.
type RunVerificationReq struct {
	HostID         string `json:"hostId,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	TaskID         string `json:"taskId"`
	Command        string `json:"command"`
	LogDir         string `json:"logDir,omitempty"`
}

// VerificationStaleCheck reports whether code in the workspace has changed
// during or after a verification run.
type VerificationStaleCheck struct {
	RunID                string              `json:"runId"`
	Stale                bool                `json:"stale"`
	CodeChangedDuringRun bool                `json:"codeChangedDuringRun"`
	RecordedFingerprint  git.CodeFingerprint `json:"recordedFingerprint"`
	CurrentFingerprint   git.CodeFingerprint `json:"currentFingerprint"`
}

// ResolveApprovalResult describes the outcome of a single-winner approval decision.
type ResolveApprovalResult struct {
	HostID          string          `json:"hostId"`
	Record          approval.Record `json:"record"`
	AlreadyResolved bool            `json:"alreadyResolved,omitempty"`
	Expired         bool            `json:"expired,omitempty"`
	Cancelled       bool            `json:"cancelled,omitempty"`
}

// CreateReviewCommentReq creates a line/block review comment attached to a task.
type CreateReviewCommentReq struct {
	HostID      string                     `json:"hostId,omitempty"`
	TaskID      string                     `json:"taskId"`
	SessionID   string                     `json:"sessionId,omitempty"`
	FilePath    string                     `json:"filePath"`
	Side        string                     `json:"side,omitempty"`
	StartLine   int                        `json:"startLine"`
	EndLine     int                        `json:"endLine"`
	Snippet     string                     `json:"snippet,omitempty"`
	SnippetHash string                     `json:"snippetHash,omitempty"`
	Body        string                     `json:"body"`
	Source      codedb.ReviewCommentSource `json:"source,omitempty"`
	Status      codedb.ReviewCommentStatus `json:"status,omitempty"`
}

// UpdateReviewCommentReq updates a review comment's body, anchor, or status.
type UpdateReviewCommentReq struct {
	HostID      string                      `json:"hostId,omitempty"`
	CommentID   string                      `json:"commentId"`
	StartLine   *int                        `json:"startLine,omitempty"`
	EndLine     *int                        `json:"endLine,omitempty"`
	Snippet     *string                     `json:"snippet,omitempty"`
	SnippetHash *string                     `json:"snippetHash,omitempty"`
	Body        *string                     `json:"body,omitempty"`
	Status      *codedb.ReviewCommentStatus `json:"status,omitempty"`
}

// Client is the transport-agnostic Code host interface. R1a/R1b call Service
// in-process; R2 wraps this same interface over Windows Named Pipe IPC.
type Client interface {
	// Projects
	OpenProject(ctx context.Context, rootPath string) (codedb.Project, error)
	ListProjects(ctx context.Context) ([]codedb.Project, error)
	SaveVerifyCommands(ctx context.Context, projectID string, commands []string) error
	UpdateProjectDisplay(ctx context.Context, projectID, badgeText, badgeColor string) error

	// Workspaces & Tasks
	ListWorktrees(ctx context.Context, projectID string) ([]git.WorktreeInfo, error)
	CreateTask(ctx context.Context, req CreateTaskReq) (TaskDetail, error)
	GetTask(ctx context.Context, taskID string) (TaskDetail, error)
	ListTasks(ctx context.Context, projectID string, includeArchived bool) ([]TaskDetail, error)
	UpdateTask(ctx context.Context, req UpdateTaskReq) (codedb.Task, error)
	ArchiveTask(ctx context.Context, taskID string, archived bool) (codedb.Task, error)
	CleanupManagedWorkspace(ctx context.Context, workspaceID string, force bool) (CleanupWorkspaceResult, error)

	// 1:N Sessions
	CreateSession(ctx context.Context, req CreateSessionReq) (codedb.TaskSession, error)
	ListSessions(ctx context.Context, taskID string) ([]codedb.TaskSession, error)
	UpdateSessionStatus(ctx context.Context, req UpdateSessionStatusReq) (codedb.TaskSession, error)
	MarkSessionRead(ctx context.Context, sessionID string) error

	// Verification
	RunVerification(ctx context.Context, req RunVerificationReq, onChunk func(chunk string)) (codedb.VerificationRun, error)
	CancelVerification(ctx context.Context, runID string) error
	ListVerificationRuns(ctx context.Context, taskID string) ([]codedb.VerificationRun, error)
	CheckVerificationStale(ctx context.Context, runID string) (VerificationStaleCheck, error)
	BuildFixPrompt(ctx context.Context, runID string, selectedExcerpt string) (string, error)

	// Approvals
	ListPendingApprovals(ctx context.Context, taskID string) ([]codedb.Approval, error)
	ResolveApproval(ctx context.Context, approvalID, decision, actor string) (ResolveApprovalResult, error)

	// Review Comments
	CreateReviewComment(ctx context.Context, req CreateReviewCommentReq) (codedb.ReviewComment, error)
	UpdateReviewComment(ctx context.Context, req UpdateReviewCommentReq) (codedb.ReviewComment, error)
	ListReviewComments(ctx context.Context, taskID string) ([]codedb.ReviewComment, error)
	MarkCommentsSent(ctx context.Context, commentIDs []string) error

	// Migration
	MigrateLegacyTasks(ctx context.Context, rawTasksJSON string, legacyProjects []codedb.LegacyProject) (codedb.MigrationReport, error)
}

// TaskLifecycleClient is an optional extension implemented by *Service for
// permanently deleting tasks/workspaces and closing individual sessions.
type TaskLifecycleClient interface {
	DeleteTask(ctx context.Context, taskID string) error
	DeleteSession(ctx context.Context, sessionID string) error
}

// TaskSummaryClient is an optional extension implemented by *Service for
// persisting and retrieving compact terminal task summary snapshots.
type TaskSummaryClient interface {
	SetTaskFinalSummary(ctx context.Context, taskID, summaryJSON string) error
	GetTaskFinalSummary(ctx context.Context, taskID string) (string, error)
}
