package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
)

// adeBridge exposes ADE state and orchestration to Bot tools. It never
// resolves ADE approvals; a pending approval always goes back to the user.
type adeBridge struct {
	code codehost.Client
	acp  *acphost.Service
	emit func(events.Event)
}

type adeSessionView struct {
	ID, TaskID, Engine, Kind, Status string
	Unread, Live                     bool
	PendingApprovals                 []string `json:",omitempty"`
}

type adeTaskView struct {
	ID, Title, Status, Workspace, Branch string
	Sessions                             []adeSessionView
}

func (b adeBridge) tasks(ctx context.Context) (map[string][]adeTaskView, []codedb.Project, error) {
	projects, err := b.code.ListProjects(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := make(map[string][]adeTaskView, len(projects))
	for _, p := range projects {
		details, err := b.code.ListTasks(ctx, p.ID, false)
		if err != nil {
			return nil, nil, err
		}
		for _, d := range details {
			view := adeTaskView{ID: d.Task.ID, Title: d.Task.Title, Status: d.Task.Status, Workspace: d.Workspace.Cwd, Branch: d.Workspace.GitBranch}
			pending, _ := b.code.ListPendingApprovals(ctx, d.Task.ID)
			for _, s := range d.Sessions {
				sv := adeSessionView{ID: s.ID, TaskID: d.Task.ID, Engine: s.EngineID, Kind: string(s.Kind), Status: s.Status, Unread: s.Unread, Live: b.acp.HasSession(s.ID)}
				for _, a := range pending {
					if a.SessionID == s.ID || a.SessionID == "" {
						sv.PendingApprovals = append(sv.PendingApprovals, a.Title)
					}
				}
				view.Sessions = append(view.Sessions, sv)
			}
			out[p.ID] = append(out[p.ID], view)
		}
	}
	return out, projects, nil
}

const adeBridgeStatusNote = "状态可能已变化，以最新 <ade_status> 为准"

func adeBridgeNow() string {
	return time.Now().UTC().Format(time.RFC3339)
}

func (b adeBridge) Overview(ctx context.Context) (string, error) {
	tasks, projects, err := b.tasks(ctx)
	if err != nil {
		return "", err
	}
	type projectView struct {
		ID, Name, Root string
		Tasks          []adeTaskView
	}
	var view struct {
		Projects   []projectView `json:"Projects"`
		Engines    []string      `json:"Engines"`
		AsOf       string        `json:"as_of"`
		StatusNote string        `json:"status_note"`
	}
	for _, p := range projects {
		view.Projects = append(view.Projects, projectView{p.ID, p.Name, p.RootPath, tasks[p.ID]})
	}
	for _, e := range b.acp.List() {
		if e.Available {
			view.Engines = append(view.Engines, e.ID)
		}
	}
	view.AsOf = adeBridgeNow()
	view.StatusNote = adeBridgeStatusNote
	return marshal(view)
}

func (b adeBridge) find(ctx context.Context, id string) (codehost.TaskDetail, codedb.TaskSession, error) {
	projects, err := b.code.ListProjects(ctx)
	if err != nil {
		return codehost.TaskDetail{}, codedb.TaskSession{}, err
	}
	for _, p := range projects {
		details, err := b.code.ListTasks(ctx, p.ID, false)
		if err != nil {
			return codehost.TaskDetail{}, codedb.TaskSession{}, err
		}
		for _, d := range details {
			if d.Task.ID == id && len(d.Sessions) > 0 {
				return d, d.Sessions[0], nil
			}
			for _, s := range d.Sessions {
				if s.ID == id {
					return d, s, nil
				}
			}
		}
	}
	return codehost.TaskDetail{}, codedb.TaskSession{}, fmt.Errorf("unknown ADE task or session %q", id)
}

func (b adeBridge) Inspect(ctx context.Context, id string) (string, error) {
	detail, session, err := b.find(ctx, id)
	if err != nil {
		return "", err
	}
	pending, _ := b.code.ListPendingApprovals(ctx, detail.Task.ID)
	view := map[string]any{
		"taskId":           detail.Task.ID,
		"sessionId":        session.ID,
		"task":             detail.Task,
		"session":          session,
		"workspace":        detail.Workspace,
		"pendingApprovals": pending,
		"as_of":            adeBridgeNow(),
		"status_note":      adeBridgeStatusNote,
	}
	if snap, err := b.acp.TaskSnapshot(session.ID); err == nil {
		items := snap.Items
		if len(items) > 8 {
			items = items[len(items)-8:]
		}
		var tail []string
		for _, it := range items {
			if text := strings.TrimSpace(it.Text); text != "" {
				tail = append(tail, it.Kind+": "+truncate(text, 600))
			}
		}
		view["snapshotStatus"], view["recent"] = snap.Status, tail
	}
	return marshal(view)
}

func (b adeBridge) emitWorkspaceChanged(projectID, taskID, sessionID string) {
	if b.emit == nil {
		return
	}
	b.emit(events.Runtime(events.CodeWorkspaceChanged{
		ProjectID: projectID,
		TaskID:    taskID,
		SessionID: sessionID,
	}))
}

func (b adeBridge) CreateTask(ctx context.Context, projectID, title, goal, engineID string) (string, error) {
	detail, err := b.code.CreateTask(ctx, codehost.CreateTaskReq{ProjectID: projectID, Title: title, Goal: goal, EngineID: engineID})
	if err != nil {
		return "", err
	}
	sessionID := detail.Task.ActiveSessionID
	if sessionID == "" && len(detail.Sessions) > 0 {
		sessionID = detail.Sessions[0].ID
	}
	b.emitWorkspaceChanged(detail.Task.ProjectID, detail.Task.ID, sessionID)
	return marshal(struct {
		codehost.TaskDetail
		TaskID     string `json:"taskId"`
		SessionID  string `json:"sessionId,omitempty"`
		AsOf       string `json:"as_of"`
		StatusNote string `json:"status_note"`
	}{
		TaskDetail: detail,
		TaskID:     detail.Task.ID,
		SessionID:  sessionID,
		AsOf:       adeBridgeNow(),
		StatusNote: adeBridgeStatusNote,
	})
}

func (b adeBridge) Send(ctx context.Context, sessionID, text string) (string, error) {
	detail, session, err := b.find(ctx, sessionID)
	if err != nil {
		return "", err
	}
	if pending, _ := b.code.ListPendingApprovals(ctx, detail.Task.ID); len(pending) > 0 {
		return marshal(map[string]any{
			"sent":             false,
			"taskId":           detail.Task.ID,
			"sessionId":        session.ID,
			"pendingApprovals": pending,
			"message":          fmt.Sprintf("未发送：ADE 有 %d 项待审批（%s）。请通知用户在 ADE 中手动审批，Bot 不会代为批准。", len(pending), pending[0].Title),
			"as_of":            adeBridgeNow(),
			"status_note":      adeBridgeStatusNote,
		})
	}
	if session.Kind != "chat" {
		return "", errors.New("仅引擎 Chat 标签支持发送消息")
	}
	b.emitWorkspaceChanged(detail.Task.ProjectID, detail.Task.ID, session.ID)
	if !b.acp.HasSession(session.ID) {
		opts := acphost.SessionStartOptions{
			TaskID:          detail.Task.ID,
			Role:            string(session.Role),
			ReadOnly:        session.Role == codedb.SessionRoleReviewer,
			ResumeSessionID: session.ExternalSessionRef,
			HistoryPrefix:   session.HistoryPrefix,
		}
		if _, err := b.acp.StartSessionWithOptions(session.ID, detail.Workspace.Cwd, session.EngineID, session.ProviderID, session.Model, opts); err != nil {
			return "", err
		}
	}
	go b.acp.SendWithImages(session.ID, text, nil, func(ev events.Event) error {
		if b.emit != nil {
			b.emit(ev)
		}
		return nil
	})
	return marshal(map[string]any{
		"sent":        true,
		"taskId":      detail.Task.ID,
		"sessionId":   session.ID,
		"message":     "已发送，会话在后台运行；用 ade_inspect 查看进度。",
		"as_of":       adeBridgeNow(),
		"status_note": adeBridgeStatusNote,
	})
}

func (b adeBridge) Stop(ctx context.Context, sessionID string) (string, error) {
	taskID := ""
	resolvedSessionID := sessionID
	if detail, session, err := b.find(ctx, sessionID); err == nil {
		taskID = detail.Task.ID
		resolvedSessionID = session.ID
	}
	if err := b.acp.StopSession(sessionID); err != nil {
		return "", err
	}
	return marshal(map[string]any{
		"stopped":     true,
		"taskId":      taskID,
		"sessionId":   resolvedSessionID,
		"message":     "已停止",
		"as_of":       adeBridgeNow(),
		"status_note": adeBridgeStatusNote,
	})
}

func (b adeBridge) Verify(ctx context.Context, taskID, command string) (string, error) {
	run, err := b.code.RunVerification(ctx, codehost.RunVerificationReq{TaskID: taskID, Command: command}, func(string) {})
	if err != nil {
		return "", err
	}
	sessionID := ""
	if detail, detailErr := b.code.GetTask(ctx, taskID); detailErr == nil {
		sessionID = detail.Task.ActiveSessionID
		if sessionID == "" && len(detail.Sessions) > 0 {
			sessionID = detail.Sessions[0].ID
		}
	}
	return marshal(struct {
		codedb.VerificationRun
		SessionID  string `json:"sessionId,omitempty"`
		AsOf       string `json:"as_of"`
		StatusNote string `json:"status_note"`
	}{
		VerificationRun: run,
		SessionID:       sessionID,
		AsOf:            adeBridgeNow(),
		StatusNote:      adeBridgeStatusNote,
	})
}

func marshal(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
