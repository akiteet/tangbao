package nativeui

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
)

func readCodeWorkspace(host codehost.Client) ([]codedb.Project, []codehost.TaskDetail, error) {
	ctx := context.Background()
	projects, err := host.ListProjects(ctx)
	if err != nil {
		return nil, nil, err
	}
	tasks, err := host.ListTasks(ctx, "", true)
	return projects, tasks, err
}

func (a *App) reloadFromCodeHost() {
	a.initCodeMaps()
	a.code.loadingWorkspace = true
	read := func() {
		projects, tasks, err := readCodeWorkspace(a.deps.CodeHost)
		a.runOnUI(func() {
			a.code.loadingWorkspace = false
			if err != nil {
				a.Notify("加载工作区失败：" + err.Error())
				return
			}
			a.applyCodeWorkspace(projects, tasks)
			a.selectInitialCodeWorkspace()
			a.hydrateAllLiveACPSessions()
		})
	}
	if a.win != nil {
		go read()
	} else {
		read()
	}
}

// syncCodeWorkspaceFromHost refreshes tasks/sessions from CodeHost without
// clobbering active workspace selection, pane splits, or live streaming buffers.
func (a *App) syncCodeWorkspaceFromHost() {
	if a.deps.CodeHost == nil {
		return
	}
	a.initCodeMaps()
	read := func() {
		projects, tasks, err := readCodeWorkspace(a.deps.CodeHost)
		if err != nil {
			return
		}
		a.runOnUI(func() {
			a.mergeCodeWorkspace(projects, tasks)
			a.hydrateAllLiveACPSessions()
		})
	}
	if a.win != nil {
		go read()
	} else {
		read()
	}
}

func (a *App) mergeCodeWorkspace(projs []codedb.Project, details []codehost.TaskDetail) {
	previous := make(map[string]*codeTask, len(a.code.tasks))
	for i := range a.code.tasks {
		existing := &a.code.tasks[i]
		if existing.paneRoot != nil {
			previous[existing.ID] = existing
		}
	}
	a.applyCodeWorkspace(projs, details)
	for i := range a.code.tasks {
		t := &a.code.tasks[i]
		if old := previous[t.ID]; old != nil {
			t.paneRoot = old.paneRoot
			t.paneSeq = old.paneSeq
			t.activePaneID = old.activePaneID
			t.zoomedPaneID = old.zoomedPaneID
			t.splitLoaded = true
			a.reconcilePaneTree(t)
		}
	}
	if a.code.activeTaskID != "" {
		found := false
		for i := range a.code.tasks {
			if a.code.tasks[i].ID == a.code.activeTaskID {
				found = true
				break
			}
		}
		if !found {
			a.selectInitialCodeWorkspace()
		}
	} else {
		a.selectInitialCodeWorkspace()
	}
	a.invalidateCodeUI()
}

func (a *App) hydrateAllLiveACPSessions() {
	if a.deps.ACP == nil {
		return
	}
	for i := range a.code.tasks {
		t := &a.code.tasks[i]
		for _, ts := range a.workspaceAgentTabs(t) {
			if a.deps.ACP.HasSession(ts.ID) {
				a.hydrateLiveACPSession(t, ts.ID)
			}
		}
	}
}

func (a *App) hydrateLiveACPSession(task *codeTask, tabID string) {
	if a.deps.ACP == nil || strings.TrimSpace(tabID) == "" {
		return
	}
	acpSvc := a.deps.ACP
	if !acpSvc.HasSession(tabID) {
		return
	}
	sess := a.ensureCodeSession(tabID)
	if sess == nil {
		return
	}
	if task != nil {
		sess.taskID = task.ID
	}
	if snap, err := acpSvc.TaskSnapshot(tabID); err == nil {
		a.applyTaskSnapshotToSession(task, sess, snap)
	}
	if !sess.watcherAttached && a.win != nil {
		sink := a.codeEventSink()
		if cancel, err := acpSvc.AttachWatcher(tabID, sink); err == nil && cancel != nil {
			if a.code.termClosed.Load() {
				cancel()
				return
			}
			if sess.watcherCancel != nil {
				sess.watcherCancel()
			}
			sess.watcherAttached = true
			sess.watcherCancel = cancel
		}
	}
}

func (a *App) applyTaskSnapshotToSession(task *codeTask, sess *codeSession, snap events.TaskSnapshot) {
	if sess == nil {
		return
	}
	if snap.StreamID != 0 && snap.StreamID == sess.lastStreamID && snap.Version <= sess.lastSeq {
		return
	}
	if snap.StreamID != 0 {
		sess.lastStreamID = snap.StreamID
	}
	if snap.Version > sess.lastSeq {
		sess.lastSeq = snap.Version
	}
	switch snap.Status {
	case "running":
		if sess.turnStartedAt.IsZero() {
			sess.turnStartedAt = time.Now()
		}
		sess.running = true
		sess.starting = false
	case "idle", "completed", "error", "cancelled":
		sess.running = false
		sess.starting = false
		sess.turnStartedAt = time.Time{}
	}
	if snap.StopReason != "" {
		sess.stopReason = snap.StopReason
	}
	// Rebuild items from the authoritative snapshot only when newer/richer than local buffer.
	items := make([]*codeChatItem, 0, len(snap.Items)+1)
	for _, di := range snap.Items {
		switch di.Kind {
		case "user":
			items = append(items, &codeChatItem{
				id:        a.nextCodeID(),
				kind:      codeItemUser,
				messageID: di.MessageID,
				text:      di.Text,
				done:      true,
			})
		case "reasoning":
			if len(items) > 0 && items[len(items)-1].kind == codeItemAssistant {
				items[len(items)-1].thinking += di.Text
			} else {
				items = append(items, &codeChatItem{
					id:       a.nextCodeID(),
					kind:     codeItemAssistant,
					thinking: di.Text,
					done:     !sess.running,
				})
			}
		case "text":
			if len(items) > 0 && items[len(items)-1].kind == codeItemAssistant {
				items[len(items)-1].text += di.Text
			} else {
				items = append(items, &codeChatItem{
					id:   a.nextCodeID(),
					kind: codeItemAssistant,
					text: di.Text,
					done: !sess.running,
				})
			}
		case "plan":
			if di.Text != "" {
				sess.plan = parsePlanEntries(json.RawMessage(di.Text))
			}
		case "system", "error":
			if di.Kind == "error" && di.Text != "" {
				sess.lastError = di.Text
			}
			items = append(items, &codeChatItem{
				id:   a.nextCodeID(),
				kind: codeItemNotice,
				text: di.Text,
				done: true,
			})
		case "tool":
			if di.Event != nil {
				id, name, status, output, detail := events.ToolFields(*di.Event)
				args := ""
				if len(detail.Arguments) > 0 {
					args = string(detail.Arguments)
				}
				errMsg := ""
				if fin, ok := di.Event.Payload.(events.ToolFinished); ok {
					errMsg = fin.Error
				}
				items = append(items, &codeChatItem{
					id:         a.nextCodeID(),
					kind:       codeItemTool,
					toolCallID: id,
					toolName:   name,
					toolTitle:  detail.Title,
					toolStatus: string(status),
					toolArgs:   args,
					toolOutput: output,
					toolError:  errMsg,
					toolDiff:   detail.Unified,
					done:       status != events.ToolStatusRunning,
				})
			}
		}
	}
	if snap.PendingApproval != nil && snap.PendingApproval.Event != nil {
		if ap, ok := snap.PendingApproval.Event.Payload.(events.ApprovalRequested); ok {
			items = append(items, &codeChatItem{
				id:   a.nextCodeID(),
				kind: codeItemApproval,
				approval: &codeApproval{
					ID:         ap.ApprovalID,
					ToolCallID: ap.ToolCallID,
					ToolName:   ap.ToolName,
					Title:      ap.Title,
					ArgsJSON:   formatApprovalPayload(ap),
					Options:    append([]events.ApprovalOption(nil), ap.Options...),
					State:      cds.ApprovalPending,
				},
			})
			if task != nil {
				if a.code.pendingApprovalTasks == nil {
					a.code.pendingApprovalTasks = make(map[string]bool)
				}
				a.code.pendingApprovalTasks[task.ID] = true
			}
		}
	}
	if len(items) > 0 || len(sess.items) == 0 {
		sess.items = append(a.codePrefixItems(sess.historyPrefix), items...)
	}
	for _, ev := range snap.Metadata {
		switch p := ev.Payload.(type) {
		case events.ModelsUpdated:
			sess.acpModels = p.Models
		case events.ModesUpdated:
			sess.acpModes = p.Modes
		case events.ConfigUpdated:
			sess.configOptions = p.Options
		case events.ContextEstimated:
			sess.ctxTokens = p.Tokens
			sess.ctxWindow = p.Window
		case events.UsageUpdated:
			in := max(0, p.InputTokens)
			out := max(0, p.OutputTokens)
			cr := max(0, p.CacheReadTokens)
			cw := max(0, p.CacheWriteTokens)
			sess.turnTokens = in + cr + cw + out
			if in+cr+cw > 0 {
				sess.lastInputTokens = in
				sess.lastCacheReadTokens = cr
				sess.lastCacheWriteTokens = cw
				sess.hasLastCache = true
			}
			if p.ContextUsed != nil {
				sess.ctxTokens = *p.ContextUsed
			}
			if p.ContextWindow != nil {
				sess.ctxWindow = *p.ContextWindow
			}
		case events.SessionChanged:
			sess.externalSessionRef = strings.TrimSpace(p.SessionID)
			sess.canResume = p.CanResume
		}
	}
}

func (a *App) applyCodeWorkspace(projs []codedb.Project, details []codehost.TaskDetail) {
	a.code.projectRecords = projs
	paths := make(map[string]string, len(projs))
	infos := make([]ProjectInfo, 0, len(projs))
	for _, p := range projs {
		paths[p.ID] = p.RootPath
		infos = append(infos, ProjectInfo{Path: p.RootPath, Name: p.Name, BadgeText: p.BadgeText, BadgeColor: p.BadgeColor})
	}
	a.code.projects = infos
	tasks := make([]codeTask, 0, len(details))
	pendingMap := make(map[string]bool, len(details))
	for _, td := range details {
		projPath := paths[td.Task.ProjectID]
		var terminals, chats []codedb.TaskSession
		activeID := td.Task.ActiveSessionID
		for _, tab := range td.Sessions {
			if tab.Kind == codedb.ShellTab || tab.Kind == codedb.CLITab {
				terminals = append(terminals, tab)
				if activeID == tab.ID {
					td.Task.ActiveSessionID = ""
				}
			} else {
				chats = append(chats, tab)
			}
		}
		td.Sessions = chats
		ct := taskDetailToCodeTask(td, projPath)
		for _, tab := range terminals {
			tt := a.restoreTerminalTab(&ct, tab)
			if tt != nil {
				if tab.Kind != "" {
					tt.Kind = tab.Kind
				}
				if strings.TrimSpace(tab.Title) != "" {
					tt.Title = tab.Title
				}
			}
			if tab.ID == activeID {
				ct.ActiveTermTabID = tab.ID
			}
		}
		for j := range ct.Sessions {
			if ov := a.code.sessionEngineOverrides[ct.Sessions[j].ID]; ov != "" {
				ct.Sessions[j].EngineID = ov
				if ct.Sessions[j].ID == ct.ActiveSessionID || ct.Sessions[j].ID == ct.TabID {
					ct.EngineID = ov
				}
			}
		}
		tasks = append(tasks, ct)
		if td.PendingApproval {
			pendingMap[ct.ID] = true
		}
		for _, ts := range ct.Sessions {
			s := a.ensureCodeSession(ts.ID)
			if ts.HistoryPrefix != s.historyPrefix {
				s.historyPrefix = ts.HistoryPrefix
				if len(s.items) == 0 {
					s.items = a.codePrefixItems(ts.HistoryPrefix)
				}
			}
			s.sessionID = ts.ID
			s.taskID = ct.ID
			s.role = ts.Role
			s.readOnly = ts.Role == codedb.SessionRoleReviewer
			s.engineID = ts.EngineID
			s.unread = ts.Unread
			if s.externalSessionRef == "" && ts.ExternalSessionRef != "" {
				s.externalSessionRef = ts.ExternalSessionRef
				s.canResume = ts.CanResume
			}
			if s.stopReason == "" && ts.StopReason != "" {
				s.stopReason = ts.StopReason
			}
		}
	}
	a.code.pendingApprovalTasks = pendingMap
	a.code.tasks = tasks
	for i := range a.code.tasks {
		a.restoreSplitLayout(&a.code.tasks[i])
	}
}

func (a *App) loadCodeInitialData() {
	a.reloadFromCodeHost()

	a.refreshCodeEngines(false)
}

func (a *App) selectInitialCodeWorkspace() {
	if len(a.code.projects) > 0 && a.code.activeProject == "" {
		a.code.activeProject = a.code.projects[0].Path
	} else if len(a.code.tasks) > 0 && a.code.activeProject == "" {
		a.code.activeProject = a.code.tasks[0].ProjectPath
	}
	a.ensureActiveCodeTask()
}
