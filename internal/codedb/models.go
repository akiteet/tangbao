package codedb

import "errors"

var (
	ErrNotFound           = errors.New("codedb: record not found")
	ErrApprovalNotPending = errors.New("codedb: approval is not pending")
)

type WorkspaceKind string

const (
	WorkspaceKindMainDir         WorkspaceKind = "main_dir"
	WorkspaceKindManagedWorktree WorkspaceKind = "managed_worktree"
	WorkspaceKindAdoptedWorktree WorkspaceKind = "adopted_worktree"
	WorkspaceKindPlainDir        WorkspaceKind = "plain_dir"
)

type WorkspaceOwnership string

const (
	WorkspaceOwnershipUser    WorkspaceOwnership = "user"
	WorkspaceOwnershipManaged WorkspaceOwnership = "managed"
)

type SessionRole string

const (
	SessionRoleImplementer SessionRole = "implementer"
	SessionRoleReviewer    SessionRole = "reviewer"
	SessionRoleSubtask     SessionRole = "subtask"
)

type VerificationStatus string

const (
	VerificationRunning     VerificationStatus = "running"
	VerificationPassed      VerificationStatus = "passed"
	VerificationFailed      VerificationStatus = "failed"
	VerificationCancelled   VerificationStatus = "cancelled"
	VerificationInterrupted VerificationStatus = "interrupted"
)

type ApprovalState string

const (
	ApprovalPending   ApprovalState = "pending"
	ApprovalApproved  ApprovalState = "approved"
	ApprovalRejected  ApprovalState = "rejected"
	ApprovalExpired   ApprovalState = "expired"
	ApprovalCancelled ApprovalState = "cancelled"
)

type ReviewCommentSource string

const (
	ReviewCommentSourceUser  ReviewCommentSource = "user"
	ReviewCommentSourceAgent ReviewCommentSource = "agent"
)

type ReviewCommentStatus string

const (
	ReviewCommentStatusDraft    ReviewCommentStatus = "draft"
	ReviewCommentStatusSent     ReviewCommentStatus = "sent"
	ReviewCommentStatusResolved ReviewCommentStatus = "resolved"
	ReviewCommentStatusStale    ReviewCommentStatus = "stale"
)

// Project represents a row in the projects table.
type Project struct {
	ID                 string   `json:"id"`
	RootPath           string   `json:"rootPath"`
	Name               string   `json:"name"`
	VerifyCommands     []string `json:"verifyCommands,omitempty"`
	VerifyCommandsJSON string   `json:"verifyCommandsJson,omitempty"`
	LastOpenedAt       int64    `json:"lastOpenedAt"`
	CreatedAt          int64    `json:"createdAt"`
	// BadgeText is the user-chosen one-rune monogram; empty derives it from Name.
	BadgeText string `json:"badgeText,omitempty"`
	// BadgeColor is the user-chosen "#RRGGBB" badge color; empty derives a palette color.
	BadgeColor string `json:"badgeColor,omitempty"`
}

// Workspace represents a row in the workspaces table.
type Workspace struct {
	ID         string             `json:"id"`
	ProjectID  string             `json:"projectId"`
	Cwd        string             `json:"cwd"`
	Kind       WorkspaceKind      `json:"kind"`
	Ownership  WorkspaceOwnership `json:"ownership"`
	GitBranch  string             `json:"gitBranch"`
	BaseCommit string             `json:"baseCommit"`
	CreatedAt  int64              `json:"createdAt"`
	ArchivedAt int64              `json:"archivedAt"`
}

// Task represents a row in the tasks table.
type Task struct {
	ID               string `json:"id"`
	ProjectID        string `json:"projectId"`
	WorkspaceID      string `json:"workspaceId"`
	ParentTaskID     string `json:"parentTaskId,omitempty"`
	Title            string `json:"title"`
	Goal             string `json:"goal"`
	Status           string `json:"status"`
	Archived         bool   `json:"archived"`
	ActiveSessionID  string `json:"activeSessionId"`
	FinalSummaryJSON string `json:"finalSummaryJson,omitempty"`
	CreatedAt        int64  `json:"createdAt"`
	UpdatedAt        int64  `json:"updatedAt"`
}

// TaskSession represents a row in the task_sessions table (1:N with tasks).
type TabKind string

const (
	ChatTab  TabKind = "chat"
	CLITab   TabKind = "cli"
	ShellTab TabKind = "shell"
)

type TaskSession struct {
	HistoryPrefix      string      `json:"historyPrefix,omitempty"`
	ID                 string      `json:"id"`
	TaskID             string      `json:"taskId"`
	Title              string      `json:"title,omitempty"`
	Role               SessionRole `json:"role"`
	EngineID           string      `json:"engineId"`
	ProviderID         string      `json:"providerId"`
	Model              string      `json:"model"`
	Kind               TabKind     `json:"kind"`
	ExternalSessionRef string      `json:"externalSessionRef"`
	CanResume          bool        `json:"canResume"`
	Status             string      `json:"status"`
	StopReason         string      `json:"stopReason"`
	Unread             bool        `json:"unread"`
	CreatedAt          int64       `json:"createdAt"`
	UpdatedAt          int64       `json:"updatedAt"`
}

// VerificationRun represents a row in the verification_runs table.
type VerificationRun struct {
	ID                   string             `json:"id"`
	TaskID               string             `json:"taskId"`
	WorkspaceID          string             `json:"workspaceId"`
	Command              string             `json:"command"`
	Cwd                  string             `json:"cwd"`
	StartedAt            int64              `json:"startedAt"`
	FinishedAt           int64              `json:"finishedAt"`
	Status               VerificationStatus `json:"status"`
	ExitCode             int                `json:"exitCode"`
	LogPath              string             `json:"logPath"`
	StartFingerprintJSON string             `json:"startFingerprintJson"`
	EndFingerprintJSON   string             `json:"endFingerprintJson"`
	CodeChangedDuringRun bool               `json:"codeChangedDuringRun"`
}

// Approval represents a row in the approvals table.
type Approval struct {
	ID          string        `json:"id"`
	TaskID      string        `json:"taskId"`
	SessionID   string        `json:"sessionId"`
	RunID       string        `json:"runId"`
	ToolCallID  string        `json:"toolCallId"`
	ToolName    string        `json:"toolName"`
	Title       string        `json:"title"`
	PayloadJSON string        `json:"payloadJson"`
	OptionsJSON string        `json:"optionsJson"`
	State       ApprovalState `json:"state"`
	Decision    string        `json:"decision"`
	ResolvedBy  string        `json:"resolvedBy"`
	RequestedAt int64         `json:"requestedAt"`
	ResolvedAt  int64         `json:"resolvedAt"`
}

// ReviewComment represents a row in the review_comments table.
type ReviewComment struct {
	ID          string              `json:"id"`
	TaskID      string              `json:"taskId"`
	SessionID   string              `json:"sessionId,omitempty"`
	FilePath    string              `json:"filePath"`
	Side        string              `json:"side"`
	StartLine   int                 `json:"startLine"`
	EndLine     int                 `json:"endLine"`
	Snippet     string              `json:"snippet"`
	SnippetHash string              `json:"snippetHash"`
	Body        string              `json:"body"`
	Source      ReviewCommentSource `json:"source"`
	Status      ReviewCommentStatus `json:"status"`
	CreatedAt   int64               `json:"createdAt"`
	UpdatedAt   int64               `json:"updatedAt"`
}

// LegacyProject represents an existing project entry passed into legacy migration.
type LegacyProject struct {
	ID           string `json:"id,omitempty"`
	RootPath     string `json:"rootPath"`
	Name         string `json:"name,omitempty"`
	LastOpenedAt int64  `json:"lastOpenedAt,omitempty"`
	CreatedAt    int64  `json:"createdAt,omitempty"`
}

// LegacyTask matches the exact JSON schema of adapters/nativeui/code_view.go's
// native.code.tasks setting.
type LegacyTask struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	ProjectPath string `json:"projectPath"`
	EngineID    string `json:"engineId"`
	ProviderID  string `json:"providerId,omitempty"`
	Model       string `json:"model,omitempty"`
	Archived    bool   `json:"archived,omitempty"`
	CreatedAt   int64  `json:"createdAt"`
	TabID       string `json:"tabId"`
}

// MigrationReport summarizes the outcome of MigrateLegacyNativeTasks.
type MigrationReport struct {
	ProjectsCreated   int `json:"projectsCreated"`
	WorkspacesCreated int `json:"workspacesCreated"`
	TasksMigrated     int `json:"tasksMigrated"`
	TasksSkipped      int `json:"tasksSkipped"`
	SessionsCreated   int `json:"sessionsCreated"`
}
