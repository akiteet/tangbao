// Package codeipc provides local Named Pipe (Windows SDDL) / Unix socket IPC,
// monotonic event cursor streaming, Ghostty Mirror terminal hosting, and a
// transport-agnostic HTTP handler seam for tangbaod.
package codeipc

import "encoding/json"

const (
	MethodOpenProject          = "projects.open"
	MethodListProjects         = "projects.list"
	MethodSaveVerifyCommands   = "projects.saveVerifyCommands"
	MethodListWorktrees        = "workspaces.listWorktrees"
	MethodCleanupWorkspace     = "workspaces.cleanup"
	MethodCreateTask           = "tasks.create"
	MethodGetTask              = "tasks.get"
	MethodListTasks            = "tasks.list"
	MethodUpdateTask           = "tasks.update"
	MethodArchiveTask          = "tasks.archive"
	MethodCreateSession        = "sessions.create"
	MethodListSessions         = "sessions.list"
	MethodUpdateSessionStatus  = "sessions.updateStatus"
	MethodMarkSessionRead      = "sessions.markRead"
	MethodRunVerification      = "verify.run"
	MethodCancelVerification   = "verify.cancel"
	MethodListVerificationRuns = "verify.list"
	MethodCheckVerifyStale     = "verify.checkStale"
	MethodBuildFixPrompt       = "verify.buildFixPrompt"
	MethodListPendingApprovals = "approvals.listPending"
	MethodResolveApproval      = "approvals.resolve"
	MethodCreateReviewComment  = "review.create"
	MethodUpdateReviewComment  = "review.update"
	MethodListReviewComments   = "review.list"
	MethodMarkCommentsSent     = "review.markSent"
	MethodMigrateLegacyTasks   = "migration.legacyTasks"
	MethodWaitRun              = "runs.wait"
	MethodDaemonHealth         = "daemon.health"
	MethodDaemonShutdown       = "daemon.shutdown"
)

// Request is the NDJSON / HTTP RPC request envelope.
type Request struct {
	ID     string          `json:"id"`
	HostID string          `json:"hostId,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response is the NDJSON / HTTP RPC response envelope.
type Response struct {
	ID     string          `json:"id"`
	HostID string          `json:"hostId"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// RPCError carries structured error code and message across the IPC boundary.
type RPCError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return e.Code + ": " + e.Message
	}
	return e.Message
}

// DaemonHealth reports daemon liveness and host identity.
type DaemonHealth struct {
	HostID   string `json:"hostId"`
	PipeName string `json:"pipeName,omitempty"`
	Ready    bool   `json:"ready"`
}
