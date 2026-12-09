package codeipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
)

// Server exposes a codehost.Client (and optional *codehost.Service, *EventHub,
// *MirrorHost) over both local Named Pipe / Unix socket NDJSON framing and a
// transport-agnostic http.Handler seam for R3 remote mode.
type Server struct {
	host       codehost.Client
	service    *codehost.Service
	hub        *EventHub
	mirrors    *MirrorHost
	hostID     string
	pipeName   string
	onShutdown func()

	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

// ServerConfig configures a codeipc.Server.
type ServerConfig struct {
	Host       codehost.Client
	Service    *codehost.Service
	Hub        *EventHub
	Mirrors    *MirrorHost
	HostID     string
	PipeName   string
	OnShutdown func()
}

// NewServer constructs a codeipc.Server.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Host == nil && cfg.Service != nil {
		cfg.Host = cfg.Service
	}
	if cfg.Host == nil {
		return nil, errors.New("codeipc: Host or Service is required")
	}
	hostID := strings.TrimSpace(cfg.HostID)
	if hostID == "" {
		if cfg.Service != nil {
			hostID = cfg.Service.HostID()
		} else {
			hostID = codehost.DefaultHostID
		}
	}
	hub := cfg.Hub
	if hub == nil {
		hub = NewEventHub(hostID, 256, nil)
	}
	mirrors := cfg.Mirrors
	if mirrors == nil {
		mirrors = NewMirrorHost(0)
	}
	return &Server{
		host:       cfg.Host,
		service:    cfg.Service,
		hub:        hub,
		mirrors:    mirrors,
		hostID:     hostID,
		pipeName:   cfg.PipeName,
		onShutdown: cfg.OnShutdown,
		conns:      make(map[net.Conn]struct{}),
	}, nil
}

func (s *Server) Hub() *EventHub       { return s.hub }
func (s *Server) Mirrors() *MirrorHost { return s.mirrors }

// ServeListener accepts connections on ln and serves NDJSON RPC requests until
// ctx is canceled or ln is closed.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
		s.closeAllConns()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return nil
			}
			return err
		}
		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.mu.Unlock()

		go s.handleConn(ctx, conn)
	}
}

func (s *Server) closeAllConns() {
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.conns = make(map[net.Conn]struct{})
	s.mu.Unlock()
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
	}()

	reader := bufio.NewReaderSize(conn, 64*1024)
	enc := json.NewEncoder(conn)

	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var req Request
			if uErr := json.Unmarshal(line, &req); uErr != nil {
				_ = enc.Encode(Response{
					HostID: s.hostID,
					Error:  &RPCError{Code: "bad_request", Message: uErr.Error()},
				})
				continue
			}
			resp := s.Dispatch(ctx, req)
			if wErr := enc.Encode(resp); wErr != nil {
				return
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return
			}
			return
		}
	}
}

// HTTPHandler returns a transport-agnostic http.Handler for the same RPC
// dispatch layer (reserved seam for R3 remote HTTPS / Tailscale Serve).
func (s *Server) HTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		defer r.Body.Close()
		var req Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(Response{
				HostID: s.hostID,
				Error:  &RPCError{Code: "bad_request", Message: err.Error()},
			})
			return
		}
		resp := s.Dispatch(r.Context(), req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
}

// Dispatch executes a single RPC Request against the underlying codehost.Client.
func (s *Server) Dispatch(ctx context.Context, req Request) Response {
	resp := Response{
		ID:     req.ID,
		HostID: s.hostID,
	}
	result, err := s.dispatchMethod(ctx, req.Method, req.Params)
	if err != nil {
		resp.Error = classifyRPCError(err)
		return resp
	}
	if result != nil {
		raw, mErr := json.Marshal(result)
		if mErr != nil {
			resp.Error = &RPCError{Code: "encode_error", Message: mErr.Error()}
			return resp
		}
		resp.Result = raw
	}
	return resp
}

func (s *Server) dispatchMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case MethodDaemonHealth:
		return DaemonHealth{HostID: s.hostID, PipeName: s.pipeName, Ready: true}, nil

	case MethodDaemonShutdown:
		if s.onShutdown != nil {
			go s.onShutdown()
		}
		return map[string]bool{"shuttingDown": true}, nil

	case MethodOpenProject:
		var p struct {
			RootPath string `json:"rootPath"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.OpenProject(ctx, p.RootPath)

	case MethodListProjects:
		return s.host.ListProjects(ctx)

	case MethodSaveVerifyCommands:
		var p struct {
			ProjectID string   `json:"projectId"`
			Commands  []string `json:"commands"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return nil, s.host.SaveVerifyCommands(ctx, p.ProjectID, p.Commands)

	case MethodListWorktrees:
		var p struct {
			ProjectID string `json:"projectId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.ListWorktrees(ctx, p.ProjectID)

	case MethodCreateTask:
		var req codehost.CreateTaskReq
		if err := unmarshalParams(params, &req); err != nil {
			return nil, err
		}
		return s.host.CreateTask(ctx, req)

	case MethodGetTask:
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.GetTask(ctx, p.TaskID)

	case MethodListTasks:
		var p struct {
			ProjectID       string `json:"projectId"`
			IncludeArchived bool   `json:"includeArchived"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.ListTasks(ctx, p.ProjectID, p.IncludeArchived)

	case MethodUpdateTask:
		var req codehost.UpdateTaskReq
		if err := unmarshalParams(params, &req); err != nil {
			return nil, err
		}
		return s.host.UpdateTask(ctx, req)

	case MethodArchiveTask:
		var p struct {
			TaskID   string `json:"taskId"`
			Archived bool   `json:"archived"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.ArchiveTask(ctx, p.TaskID, p.Archived)

	case MethodCleanupWorkspace:
		var p struct {
			WorkspaceID string `json:"workspaceId"`
			Force       bool   `json:"force"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.CleanupManagedWorkspace(ctx, p.WorkspaceID, p.Force)

	case MethodCreateSession:
		var req codehost.CreateSessionReq
		if err := unmarshalParams(params, &req); err != nil {
			return nil, err
		}
		return s.host.CreateSession(ctx, req)

	case MethodListSessions:
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.ListSessions(ctx, p.TaskID)

	case MethodUpdateSessionStatus:
		var req codehost.UpdateSessionStatusReq
		if err := unmarshalParams(params, &req); err != nil {
			return nil, err
		}
		return s.host.UpdateSessionStatus(ctx, req)

	case MethodMarkSessionRead:
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return nil, s.host.MarkSessionRead(ctx, p.SessionID)

	case MethodRunVerification:
		var req codehost.RunVerificationReq
		if err := unmarshalParams(params, &req); err != nil {
			return nil, err
		}
		return s.host.RunVerification(ctx, req, func(chunk string) {
			s.hub.Publish("verify:"+req.TaskID, "verify_chunk", map[string]string{"chunk": chunk})
		})

	case MethodCancelVerification:
		var p struct {
			RunID string `json:"runId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return nil, s.host.CancelVerification(ctx, p.RunID)

	case MethodListVerificationRuns:
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.ListVerificationRuns(ctx, p.TaskID)

	case MethodCheckVerifyStale:
		var p struct {
			RunID string `json:"runId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.CheckVerificationStale(ctx, p.RunID)

	case MethodBuildFixPrompt:
		var p struct {
			RunID           string `json:"runId"`
			SelectedExcerpt string `json:"selectedExcerpt"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		prompt, err := s.host.BuildFixPrompt(ctx, p.RunID, p.SelectedExcerpt)
		if err != nil {
			return nil, err
		}
		return map[string]string{"prompt": prompt}, nil

	case MethodListPendingApprovals:
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.ListPendingApprovals(ctx, p.TaskID)

	case MethodResolveApproval:
		var p struct {
			ApprovalID string `json:"approvalId"`
			Decision   string `json:"decision"`
			Actor      string `json:"actor"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.ResolveApproval(ctx, p.ApprovalID, p.Decision, p.Actor)

	case MethodCreateReviewComment:
		var req codehost.CreateReviewCommentReq
		if err := unmarshalParams(params, &req); err != nil {
			return nil, err
		}
		return s.host.CreateReviewComment(ctx, req)

	case MethodUpdateReviewComment:
		var req codehost.UpdateReviewCommentReq
		if err := unmarshalParams(params, &req); err != nil {
			return nil, err
		}
		return s.host.UpdateReviewComment(ctx, req)

	case MethodListReviewComments:
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.ListReviewComments(ctx, p.TaskID)

	case MethodMarkCommentsSent:
		var p struct {
			CommentIDs []string `json:"commentIds"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return nil, s.host.MarkCommentsSent(ctx, p.CommentIDs)

	case MethodMigrateLegacyTasks:
		var p struct {
			RawTasksJSON   string                 `json:"rawTasksJson"`
			LegacyProjects []codedb.LegacyProject `json:"legacyProjects"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.host.MigrateLegacyTasks(ctx, p.RawTasksJSON, p.LegacyProjects)

	case MethodWaitRun:
		if s.service == nil {
			return nil, errors.New("codeipc: WaitRun unavailable on this host")
		}
		var p struct {
			RunID string `json:"runId"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		return s.service.WaitRun(ctx, p.RunID)

	default:
		return nil, errors.New("codeipc: unknown method " + method)
	}
}

func unmarshalParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func classifyRPCError(err error) *RPCError {
	code := "internal"
	switch {
	case errors.Is(err, codedb.ErrNotFound):
		code = "not_found"
	case errors.Is(err, approval.ErrAlreadyResolved):
		code = "already_resolved"
	case errors.Is(err, approval.ErrApprovalExpired):
		code = "approval_expired"
	case errors.Is(err, approval.ErrApprovalCancelled):
		code = "approval_cancelled"
	case errors.Is(err, codehost.ErrWorkspaceUserOwned):
		code = "workspace_user_owned"
	case errors.Is(err, codehost.ErrWorkspaceInUse):
		code = "workspace_in_use"
	case errors.Is(err, codehost.ErrWorkspaceUnsafe):
		code = "workspace_unsafe"
	case errors.Is(err, codehost.ErrRunNotActive):
		code = "run_not_active"
	}
	return &RPCError{Code: code, Message: err.Error()}
}
