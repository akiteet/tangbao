package codeipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/git"
)

// Client implements codehost.Client over a local Named Pipe (Windows) or Unix
// socket (non-Windows), automatically reconnecting if the pipe connection drops.
type Client struct {
	pipeName string
	hostID   string

	mu     sync.Mutex
	conn   net.Conn
	reader *bufio.Reader
	enc    *json.Encoder
	nextID atomic.Uint64
}

var _ codehost.Client = (*Client)(nil)

// NewClient creates a Client targeting pipeName (or DefaultPipeName if empty).
func NewClient(pipeName string) *Client {
	return &Client{
		pipeName: pipeName,
		hostID:   codehost.DefaultHostID,
	}
}

// Close closes the active underlying IPC connection. Subsequent calls will
// automatically reconnect.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeLocked()
}

func (c *Client) closeLocked() error {
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	c.reader = nil
	c.enc = nil
	return err
}

func (c *Client) ensureConnLocked(ctx context.Context) error {
	if c.conn != nil {
		return nil
	}
	conn, err := Dial(ctx, c.pipeName)
	if err != nil {
		return err
	}
	c.conn = conn
	c.reader = bufio.NewReaderSize(conn, 64*1024)
	c.enc = json.NewEncoder(conn)
	return nil
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}

	req := Request{
		ID:     fmt.Sprintf("req-%d", c.nextID.Add(1)),
		HostID: c.hostID,
		Method: method,
		Params: rawParams,
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// Try once, and if a stale connection broke, transparently redial once.
	var resp Response
	for attempt := 0; attempt < 2; attempt++ {
		if err := c.ensureConnLocked(ctx); err != nil {
			return err
		}
		if err := c.enc.Encode(req); err != nil {
			_ = c.closeLocked()
			if attempt == 0 {
				continue
			}
			return err
		}
		line, err := c.reader.ReadBytes('\n')
		if err != nil {
			_ = c.closeLocked()
			if attempt == 0 {
				continue
			}
			return err
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			return err
		}
		break
	}

	if resp.Error != nil {
		return decodeRPCError(resp.Error)
	}
	if out != nil && len(resp.Result) > 0 {
		return json.Unmarshal(resp.Result, out)
	}
	return nil
}

func decodeRPCError(e *RPCError) error {
	switch e.Code {
	case "not_found":
		return fmt.Errorf("%w: %s", codedb.ErrNotFound, e.Message)
	case "already_resolved":
		return fmt.Errorf("%w: %s", approval.ErrAlreadyResolved, e.Message)
	case "approval_expired":
		return fmt.Errorf("%w: %s", approval.ErrApprovalExpired, e.Message)
	case "approval_cancelled":
		return fmt.Errorf("%w: %s", approval.ErrApprovalCancelled, e.Message)
	case "workspace_user_owned":
		return fmt.Errorf("%w: %s", codehost.ErrWorkspaceUserOwned, e.Message)
	case "workspace_in_use":
		return fmt.Errorf("%w: %s", codehost.ErrWorkspaceInUse, e.Message)
	case "workspace_unsafe":
		return fmt.Errorf("%w: %s", codehost.ErrWorkspaceUnsafe, e.Message)
	case "run_not_active":
		return fmt.Errorf("%w: %s", codehost.ErrRunNotActive, e.Message)
	default:
		return errors.New(e.Error())
	}
}

// --- Daemon control & WaitRun ---

func (c *Client) Health(ctx context.Context) (DaemonHealth, error) {
	var out DaemonHealth
	err := c.call(ctx, MethodDaemonHealth, nil, &out)
	return out, err
}

func (c *Client) Shutdown(ctx context.Context) error {
	return c.call(ctx, MethodDaemonShutdown, nil, nil)
}

func (c *Client) WaitRun(ctx context.Context, runID string) (codehost.RunState, error) {
	var out codehost.RunState
	err := c.call(ctx, MethodWaitRun, map[string]string{"runId": runID}, &out)
	return out, err
}

// --- codehost.Client implementation ---

func (c *Client) OpenProject(ctx context.Context, rootPath string) (codedb.Project, error) {
	var out codedb.Project
	err := c.call(ctx, MethodOpenProject, map[string]string{"rootPath": rootPath}, &out)
	return out, err
}

func (c *Client) ListProjects(ctx context.Context) ([]codedb.Project, error) {
	var out []codedb.Project
	err := c.call(ctx, MethodListProjects, nil, &out)
	return out, err
}

func (c *Client) SaveVerifyCommands(ctx context.Context, projectID string, commands []string) error {
	return c.call(ctx, MethodSaveVerifyCommands, map[string]any{
		"projectId": projectID,
		"commands":  commands,
	}, nil)
}

func (c *Client) ListWorktrees(ctx context.Context, projectID string) ([]git.WorktreeInfo, error) {
	var out []git.WorktreeInfo
	err := c.call(ctx, MethodListWorktrees, map[string]string{"projectId": projectID}, &out)
	return out, err
}

func (c *Client) CreateTask(ctx context.Context, req codehost.CreateTaskReq) (codehost.TaskDetail, error) {
	var out codehost.TaskDetail
	err := c.call(ctx, MethodCreateTask, req, &out)
	return out, err
}

func (c *Client) GetTask(ctx context.Context, taskID string) (codehost.TaskDetail, error) {
	var out codehost.TaskDetail
	err := c.call(ctx, MethodGetTask, map[string]string{"taskId": taskID}, &out)
	return out, err
}

func (c *Client) ListTasks(ctx context.Context, projectID string, includeArchived bool) ([]codehost.TaskDetail, error) {
	var out []codehost.TaskDetail
	err := c.call(ctx, MethodListTasks, map[string]any{
		"projectId":       projectID,
		"includeArchived": includeArchived,
	}, &out)
	return out, err
}

func (c *Client) UpdateTask(ctx context.Context, req codehost.UpdateTaskReq) (codedb.Task, error) {
	var out codedb.Task
	err := c.call(ctx, MethodUpdateTask, req, &out)
	return out, err
}

func (c *Client) ArchiveTask(ctx context.Context, taskID string, archived bool) (codedb.Task, error) {
	var out codedb.Task
	err := c.call(ctx, MethodArchiveTask, map[string]any{
		"taskId":   taskID,
		"archived": archived,
	}, &out)
	return out, err
}

func (c *Client) CleanupManagedWorkspace(ctx context.Context, workspaceID string, force bool) (codehost.CleanupWorkspaceResult, error) {
	var out codehost.CleanupWorkspaceResult
	err := c.call(ctx, MethodCleanupWorkspace, map[string]any{
		"workspaceId": workspaceID,
		"force":       force,
	}, &out)
	return out, err
}

func (c *Client) CreateSession(ctx context.Context, req codehost.CreateSessionReq) (codedb.TaskSession, error) {
	var out codedb.TaskSession
	err := c.call(ctx, MethodCreateSession, req, &out)
	return out, err
}

func (c *Client) ListSessions(ctx context.Context, taskID string) ([]codedb.TaskSession, error) {
	var out []codedb.TaskSession
	err := c.call(ctx, MethodListSessions, map[string]string{"taskId": taskID}, &out)
	return out, err
}

func (c *Client) UpdateSessionStatus(ctx context.Context, req codehost.UpdateSessionStatusReq) (codedb.TaskSession, error) {
	var out codedb.TaskSession
	err := c.call(ctx, MethodUpdateSessionStatus, req, &out)
	return out, err
}

func (c *Client) MarkSessionRead(ctx context.Context, sessionID string) error {
	return c.call(ctx, MethodMarkSessionRead, map[string]string{"sessionId": sessionID}, nil)
}

func (c *Client) RunVerification(ctx context.Context, req codehost.RunVerificationReq, _ func(chunk string)) (codedb.VerificationRun, error) {
	var out codedb.VerificationRun
	err := c.call(ctx, MethodRunVerification, req, &out)
	return out, err
}

func (c *Client) CancelVerification(ctx context.Context, runID string) error {
	return c.call(ctx, MethodCancelVerification, map[string]string{"runId": runID}, nil)
}

func (c *Client) ListVerificationRuns(ctx context.Context, taskID string) ([]codedb.VerificationRun, error) {
	var out []codedb.VerificationRun
	err := c.call(ctx, MethodListVerificationRuns, map[string]string{"taskId": taskID}, &out)
	return out, err
}

func (c *Client) CheckVerificationStale(ctx context.Context, runID string) (codehost.VerificationStaleCheck, error) {
	var out codehost.VerificationStaleCheck
	err := c.call(ctx, MethodCheckVerifyStale, map[string]string{"runId": runID}, &out)
	return out, err
}

func (c *Client) BuildFixPrompt(ctx context.Context, runID string, selectedExcerpt string) (string, error) {
	var out struct {
		Prompt string `json:"prompt"`
	}
	err := c.call(ctx, MethodBuildFixPrompt, map[string]string{
		"runId":           runID,
		"selectedExcerpt": selectedExcerpt,
	}, &out)
	return out.Prompt, err
}

func (c *Client) ListPendingApprovals(ctx context.Context, taskID string) ([]codedb.Approval, error) {
	var out []codedb.Approval
	err := c.call(ctx, MethodListPendingApprovals, map[string]string{"taskId": taskID}, &out)
	return out, err
}

func (c *Client) ResolveApproval(ctx context.Context, approvalID, decision, actor string) (codehost.ResolveApprovalResult, error) {
	var out codehost.ResolveApprovalResult
	err := c.call(ctx, MethodResolveApproval, map[string]string{
		"approvalId": approvalID,
		"decision":   decision,
		"actor":      actor,
	}, &out)
	return out, err
}

func (c *Client) CreateReviewComment(ctx context.Context, req codehost.CreateReviewCommentReq) (codedb.ReviewComment, error) {
	var out codedb.ReviewComment
	err := c.call(ctx, MethodCreateReviewComment, req, &out)
	return out, err
}

func (c *Client) UpdateReviewComment(ctx context.Context, req codehost.UpdateReviewCommentReq) (codedb.ReviewComment, error) {
	var out codedb.ReviewComment
	err := c.call(ctx, MethodUpdateReviewComment, req, &out)
	return out, err
}

func (c *Client) ListReviewComments(ctx context.Context, taskID string) ([]codedb.ReviewComment, error) {
	var out []codedb.ReviewComment
	err := c.call(ctx, MethodListReviewComments, map[string]string{"taskId": taskID}, &out)
	return out, err
}

func (c *Client) MarkCommentsSent(ctx context.Context, commentIDs []string) error {
	return c.call(ctx, MethodMarkCommentsSent, map[string]any{"commentIds": commentIDs}, nil)
}

func (c *Client) MigrateLegacyTasks(ctx context.Context, rawTasksJSON string, legacyProjects []codedb.LegacyProject) (codedb.MigrationReport, error) {
	var out codedb.MigrationReport
	err := c.call(ctx, MethodMigrateLegacyTasks, map[string]any{
		"rawTasksJson":   rawTasksJSON,
		"legacyProjects": legacyProjects,
	}, &out)
	return out, err
}
