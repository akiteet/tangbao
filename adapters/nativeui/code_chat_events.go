package nativeui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"unicode/utf8"
)

func (it *codeChatItem) appendText(delta string) {
	if delta == "" {
		return
	}
	if it.textBuf.Len() == 0 && it.text != "" {
		it.textBuf.WriteString(it.text)
	}
	it.textBuf.WriteString(delta)
	it.text = it.textBuf.String()
}

func (it *codeChatItem) appendThinking(delta string) {
	if delta == "" {
		return
	}
	if it.thinkingBuf.Len() == 0 && it.thinking != "" {
		it.thinkingBuf.WriteString(it.thinking)
	}
	it.thinkingBuf.WriteString(delta)
	it.thinking = it.thinkingBuf.String()
}

func (it *codeChatItem) setToolOutput(out string) {
	it.toolOutputBuf.Reset()
	it.toolOutputTruncated = false
	it.toolOutput = ""
	it.appendToolOutput(out)
}

func (it *codeChatItem) appendToolOutput(chunk string) {
	if chunk == "" || it.toolOutputTruncated {
		return
	}
	if it.toolOutputBuf.Len() == 0 && it.toolOutput != "" {
		it.toolOutputBuf.WriteString(it.toolOutput)
	}
	remaining := maxCodeToolOutputBytes - it.toolOutputBuf.Len()
	if remaining <= 0 {
		it.toolOutputBuf.WriteString(codeToolOutputTruncatedNote)
		it.toolOutputTruncated = true
		it.toolOutput = it.toolOutputBuf.String()
		return
	}
	if len(chunk) > remaining {
		cut := remaining
		for cut > 0 && !utf8.RuneStart(chunk[cut]) {
			cut--
		}
		it.toolOutputBuf.WriteString(chunk[:cut])
		it.toolOutputBuf.WriteString(codeToolOutputTruncatedNote)
		it.toolOutputTruncated = true
		it.toolOutput = it.toolOutputBuf.String()
		return
	}
	it.toolOutputBuf.WriteString(chunk)
	it.toolOutput = it.toolOutputBuf.String()
}

func (a *App) sendCodeInput(text string, attachments *cds.ComposerAttachments) bool {
	return a.sendCodeInputForSession(nil, nil, text, attachments)
}

func (a *App) sendCodeInputForSession(task *codeTask, sess *codeSession, text string, attachments *cds.ComposerAttachments) bool {
	text = strings.TrimSpace(text)
	if text == "" && len(attachments.Files) == 0 {
		return false
	}
	if task == nil {
		task = a.activeCodeTask()
	}
	if task == nil {
		if a.code.activeProject == "" {
			a.Notify("请先添加并选择项目目录")
			return false
		}
		task = a.ensureMainWorkspaceForProject(a.code.activeProject)
	}
	if task == nil {
		return false
	}
	if sess == nil && task.TabID == "" && len(task.Sessions) == 0 {
		preferred := a.pickPreferredVisibleEngine(a.code.engines)
		if preferred == "" {
			a.Notify("未找到可用的外部编程引擎，请先在设置中安装或新建终端标签")
			return false
		}
		if _, err := a.addWorkspaceAgentTab(task, preferred); err != nil {
			return false
		}
	}
	if sess == nil {
		sess = a.ensureCodeSession(task.TabID)
	}
	if sess == nil || sess.running || sess.starting {
		return false
	}
	tabID := sess.tabID
	if tabID == "" {
		tabID = task.TabID
	}

	engineID := sess.engineID
	if engineID == "" {
		engineID = task.EngineID
	}
	if engineID == "" {
		engineID = a.code.selectedEngine
	}
	if engineID == "" {
		engineID = a.pickPreferredVisibleEngine(a.code.engines)
	}
	if engineID == "" {
		a.Notify("未找到可用的编程引擎，请先在设置或底栏引擎菜单中安装引擎")
		return false
	}
	if eng, ok := a.codeEngineByID(engineID); ok && !eng.Available {
		a.Notify("引擎「" + eng.Label + "」尚未安装，请先安装或切换引擎")
		return false
	}
	if sess.engineID == "" {
		sess.engineID = engineID
	}
	if task.TabID == tabID && task.EngineID != engineID {
		task.EngineID = engineID
	}

	eng, hasEng := a.codeEngineByID(engineID)
	allowImages := hasEng && eng.Kind == "acp"
	input, err := attachments.Message(text, allowImages)
	if err != nil {
		attachments.Error = err.Error()
		return false
	}
	if a.deps.ACP == nil {
		sess.items = append(sess.items,
			&codeChatItem{id: a.nextCodeID(), kind: codeItemUser, text: text, attachments: input.Attachments, done: true},
			&codeChatItem{id: a.nextCodeID(), kind: codeItemNotice, text: "编程引擎服务未就绪，无法发送消息", done: true},
		)
		sess.lastError = "编程引擎服务未就绪"
		return false
	}

	*attachments = cds.ComposerAttachments{}
	submissionID := fmt.Sprintf("submission-%d", events.NextID())
	sess.items = append(sess.items, &codeChatItem{
		messageID:   submissionID,
		id:          a.nextCodeID(),
		kind:        codeItemUser,
		text:        text,
		attachments: input.Attachments,
		done:        true,
	})
	sess.lastError = ""
	sess.stopReason = ""
	sess.starting = true
	sess.turnStartedAt = time.Now()
	sess.list.ScrollToEnd()

	taskCwd := task.effectiveCwd()
	acpSvc := a.deps.ACP
	sink := a.codeEventSink()
	hasWindow := a.win != nil
	watching := sess.watcherAttached
	providerID, modelID := task.codeSessionModel(tabID)
	resumeID := a.codeResumeSessionID(task, tabID, sess)
	sessOpts := acphost.SessionStartOptions{
		TaskID:          task.ID,
		Role:            string(sess.role),
		ReadOnly:        sess.readOnly,
		ResumeSessionID: resumeID,
		ReplayHistory:   resumeID != "" && len(sess.items) == 0,
		HistoryPrefix:   sess.historyPrefix,
	}
	sess.turnID++
	turnID := sess.turnID
	var preSendChoices []codeConfigSelection
	if len(sess.pendingChoices) > 0 {
		preSendChoices = append([]codeConfigSelection(nil), sess.pendingChoices...)
		sess.pendingChoices = nil
	}
	currentSession := func() *codeSession {
		if a.code.sessions[tabID] != sess || sess.turnID != turnID {
			return nil
		}
		return sess
	}

	execTurn := func() {
		if !acpSvc.HasSession(tabID) {
			watching = false
			_, err := acpSvc.StartSessionWithOptions(tabID, taskCwd, engineID, providerID, modelID, sessOpts)
			if err != nil {
				a.runOnUI(func() {
					s := currentSession()
					if s == nil {
						return
					}
					s.starting = false
					s.running = false
					s.turnStartedAt = time.Time{}
					errText := err.Error()
					s.lastError = errText
					if strings.Contains(strings.ToLower(errText), "provider") || strings.Contains(strings.ToLower(errText), "key") {
						errText = "引擎启动失败（请前往设置检查模型供应商与密钥）：" + errText
					} else {
						errText = "启动引擎会话失败：" + errText
					}
					s.items = append(s.items, &codeChatItem{
						id:   a.nextCodeID(),
						kind: codeItemNotice,
						text: errText,
						done: true,
					})
					a.Notify(errText)
				})
				return
			}
			if len(preSendChoices) > 0 {
				if cfgErr := applyCodeConfigSelections(acpSvc, tabID, preSendChoices); cfgErr != nil {
					a.runOnUI(func() {
						a.Notify("设置引擎失败：" + cfgErr.Error())
					})
				}
				preSendChoices = nil
			}
			a.hydrateCodeACPMetadata(acpSvc, tabID, "")
		} else if len(preSendChoices) > 0 {
			if cfgErr := applyCodeConfigSelections(acpSvc, tabID, preSendChoices); cfgErr != nil {
				a.runOnUI(func() {
					a.Notify("设置引擎失败：" + cfgErr.Error())
				})
			}
			preSendChoices = nil
			a.hydrateCodeACPMetadata(acpSvc, tabID, "")
		}

		var replayThrough uint64
		if hasWindow && !watching {
			// Startup frames already published before the watcher are replayed by Send.
			if snapshot, err := acpSvc.TaskSnapshot(tabID); err == nil {
				replayThrough = snapshot.Version
			}
			if cancel, err := acpSvc.AttachWatcher(tabID, sink); err == nil && cancel != nil {
				watching = true
				if a.code.termClosed.Load() {
					cancel()
					return
				}
				a.runOnUI(func() {
					if a.code.termClosed.Load() || currentSession() == nil {
						cancel()
						return
					}
					if sess.watcherCancel != nil {
						sess.watcherCancel()
					}
					sess.watcherAttached = true
					sess.watcherCancel = cancel
				})
			}
		}

		var sawFinish atomic.Bool
		err := acpSvc.SendWithImagesIdentified(tabID, input.ModelText(), input.Images, submissionID, func(ev events.Event) error {
			if _, ok := ev.Payload.(events.RunFinished); ok {
				sawFinish.Store(true)
			}
			if !watching || ev.Seq <= replayThrough {
				return sink(ev)
			}
			return nil // Live sequenced frames arrive through the watcher.
		})
		if sawFinish.Load() {
			return
		}
		a.runOnUI(func() {
			s := currentSession()
			if s == nil {
				return
			}
			s.starting = false
			s.running = false
			s.turnStartedAt = time.Time{}
			a.finalizeActiveAssistantItem(s)
			if err != nil {
				s.lastError = err.Error()
				s.items = append(s.items, &codeChatItem{
					id:   a.nextCodeID(),
					kind: codeItemNotice,
					text: "发送或执行失败：" + err.Error(),
					done: true,
				})
			}
		})
	}

	if a.win == nil {
		execTurn()
		return true
	}
	go execTurn()
	return true
}

// stopCodeSession cancels the active prompt turn for tabID while keeping the
// ACP session, context, watcher, and live capabilities intact. If no live ACP
// session exists yet, it falls back to closeCodeSession.
func (a *App) stopCodeSession(tabID string) {
	if tabID == "" {
		return
	}
	hasLive := a.deps.ACP != nil && a.deps.ACP.HasSession(tabID)
	if !hasLive {
		a.closeCodeSession(tabID)
		return
	}
	sess := a.code.sessions[tabID]
	if sess != nil {
		sess.turnID++
		sess.starting = false
		sess.running = false
		sess.turnStartedAt = time.Time{}
		a.finalizeActiveAssistantItem(sess)
		sess.stopReason = string(events.RunStatusCancelled)
	}
	if a.win == nil {
		_ = a.deps.ACP.CancelTurn(tabID)
		return
	}
	acpSvc := a.deps.ACP
	go func() {
		if err := acpSvc.CancelTurn(tabID); err != nil {
			a.Notify("停止任务失败：" + err.Error())
		}
	}()
}

// closeCodeSession tears down the ACP session and detaches its watcher.
// Used for tab close, power-off, engine switch, and shutdown.
func (a *App) closeCodeSession(tabID string) {
	if tabID == "" {
		return
	}
	sess := a.code.sessions[tabID]
	if sess != nil {
		sess.liveCapabilities = false
		sess.pendingChoices = nil
		sess.turnID++
		if sess.watcherCancel != nil {
			sess.watcherCancel()
			sess.watcherCancel = nil
			sess.watcherAttached = false
		}
		sess.starting = false
		sess.running = false
		sess.turnStartedAt = time.Time{}
		a.finalizeActiveAssistantItem(sess)
		sess.stopReason = string(events.RunStatusCancelled)
	}
	if a.deps.ACP == nil {
		return
	}
	if a.win == nil {
		_ = a.deps.ACP.StopSession(tabID)
		return
	}
	acpSvc := a.deps.ACP
	go func() {
		if err := acpSvc.StopSession(tabID); err != nil {
			a.Notify("停止任务失败：" + err.Error())
		}
	}()
}

func (a *App) findTaskByTabID(tabID string) *codeTask {
	for i := range a.code.tasks {
		if a.code.tasks[i].TabID == tabID || a.code.tasks[i].ActiveSessionID == tabID {
			return &a.code.tasks[i]
		}
		for _, ts := range a.code.tasks[i].Sessions {
			if ts.ID == tabID {
				return &a.code.tasks[i]
			}
		}
	}
	return nil
}

func (a *App) activeAssistantItem(sess *codeSession, create bool) *codeChatItem {
	for i := len(sess.items) - 1; i >= 0; i-- {
		it := sess.items[i]
		if it.kind == codeItemAssistant && !it.done {
			return it
		}
		if it.kind == codeItemUser {
			break
		}
	}
	if !create {
		return nil
	}
	it := &codeChatItem{
		id:   a.nextCodeID(),
		kind: codeItemAssistant,
	}
	sess.items = append(sess.items, it)
	return it
}

func (a *App) finalizeActiveAssistantItem(sess *codeSession) {
	if sess == nil {
		return
	}
	var assistant *codeChatItem
	var firstTurnItem *codeChatItem
	for _, it := range sess.items {
		switch it.kind {
		case codeItemUser, codeItemNotice:
			assistant = nil
			firstTurnItem = nil
			continue
		case codeItemAssistant:
			if firstTurnItem == nil {
				firstTurnItem = it
			}
			if assistant == nil {
				assistant = it
			}
		default:
			if firstTurnItem == nil {
				firstTurnItem = it
			}
			continue
		}
		if it.done {
			continue
		}
		it.done = true
		it.thinkingStreaming = false
		if len(sess.processOpen) > 0 {
			if assistant != nil {
				delete(sess.processOpen, assistant.id)
			}
			if firstTurnItem != nil {
				delete(sess.processOpen, firstTurnItem.id)
			}
		}
	}
}

func (a *App) findToolItem(sess *codeSession, callID string) *codeChatItem {
	if callID == "" {
		return nil
	}
	for i := len(sess.items) - 1; i >= 0; i-- {
		if sess.items[i].kind == codeItemTool && sess.items[i].toolCallID == callID {
			return sess.items[i]
		}
	}
	return nil
}

func (a *App) findApprovalItem(sess *codeSession, approvalID string) *codeChatItem {
	if approvalID == "" {
		return nil
	}
	for i := len(sess.items) - 1; i >= 0; i-- {
		if sess.items[i].kind == codeItemApproval && sess.items[i].approval != nil && sess.items[i].approval.ID == approvalID {
			return sess.items[i]
		}
	}
	return nil
}

func (a *App) onCodeEvent(ev events.Event) bool {
	if ev.Type == events.EventADECardUpdated || ev.SessionID == events.ADECardSessionNamespace {
		return false
	}
	if p, ok := ev.Payload.(events.CodeWorkspaceChanged); ok {
		a.syncCodeWorkspaceFromHost()
		a.notifyADETaskChanged(p.TaskID)
		return true
	}
	if ev.SessionID == "" {
		return false
	}
	task := a.findTaskByTabID(ev.SessionID)
	if task == nil {
		return false
	}
	sess := a.ensureCodeSession(ev.SessionID)
	if sess == nil {
		return false
	}
	if cp, ok := ev.Payload.(events.TaskCheckpoint); ok && cp.Snapshot != nil {
		a.applyTaskSnapshotToSession(task, sess, *cp.Snapshot)
		return true
	}
	if ev.StreamID != 0 && ev.Seq > 0 {
		if ev.StreamID == sess.lastStreamID && ev.Seq <= sess.lastSeq {
			return true
		}
		sess.lastStreamID = ev.StreamID
		sess.lastSeq = ev.Seq
	}

	switch p := ev.Payload.(type) {
	case events.UserSubmitted:
		if p.MessageID != "" {
			for i := len(sess.items) - 1; i >= 0; i-- {
				if sess.items[i].kind == codeItemUser && sess.items[i].messageID == p.MessageID {
					return true
				}
			}
		}
		sess.items = append(sess.items, &codeChatItem{
			id: a.nextCodeID(), kind: codeItemUser, messageID: p.MessageID, text: p.Text, done: true,
		})
	case events.RunStarted:
		sess.turnInput, sess.turnOutput, sess.turnCacheRead, sess.turnCacheWrite = 0, 0, 0, 0
		if sess.turnStartedAt.IsZero() {
			sess.turnStartedAt = time.Now()
		}
		sess.running = true
		sess.starting = false
		sess.lastError = ""
		sess.stopReason = ""
	case events.TextDelta:
		if !sess.running {
			return true
		}
		sess.starting = false
		it := a.activeAssistantItem(sess, true)
		it.thinkingStreaming = false
		it.appendText(p.Text)
	case events.ReasoningDelta:
		if !sess.running {
			return true
		}
		sess.starting = false
		it := a.activeAssistantItem(sess, true)
		it.appendThinking(p.Text)
		it.thinkingStreaming = true
	case events.ToolStarted:
		if !sess.running {
			return true
		}
		if cur := a.activeAssistantItem(sess, false); cur != nil {
			cur.thinkingStreaming = false
		}
		it := a.findToolItem(sess, p.ToolCallID)
		if it == nil {
			it = &codeChatItem{
				id:         a.nextCodeID(),
				kind:       codeItemTool,
				toolCallID: p.ToolCallID,
			}
			sess.items = append(sess.items, it)
		}
		it.toolName = p.ToolName
		it.toolTitle = p.Title
		if p.Status != "" {
			it.toolStatus = string(p.Status)
		} else {
			it.toolStatus = string(events.ToolStatusRunning)
		}
		if len(p.Arguments) > 0 {
			it.toolArgs = string(p.Arguments)
		} else if len(p.Details.Arguments) > 0 {
			it.toolArgs = string(p.Details.Arguments)
		}
		if p.Output != "" {
			it.setToolOutput(p.Output)
		}
		if it.toolTitle == "" && p.Details.Title != "" {
			it.toolTitle = p.Details.Title
		}
		if it.toolTitle == "" && p.Details.Path != "" {
			it.toolTitle = p.Details.Path
		}
	case events.ToolOutput:
		it := a.findToolItem(sess, p.ToolCallID)
		if it == nil {
			it = &codeChatItem{
				id:         a.nextCodeID(),
				kind:       codeItemTool,
				toolCallID: p.ToolCallID,
				toolName:   p.ToolName,
				toolStatus: string(events.ToolStatusRunning),
			}
			sess.items = append(sess.items, it)
		}
		it.appendToolOutput(p.Chunk)
	case events.ToolFinished:
		it := a.findToolItem(sess, p.ToolCallID)
		if it == nil {
			it = &codeChatItem{
				id:         a.nextCodeID(),
				kind:       codeItemTool,
				toolCallID: p.ToolCallID,
				toolName:   p.ToolName,
			}
			sess.items = append(sess.items, it)
		}
		if p.ToolName != "" {
			it.toolName = p.ToolName
		}
		if p.Status != "" {
			it.toolStatus = string(p.Status)
		} else {
			it.toolStatus = string(events.ToolStatusSuccess)
		}
		if p.Output != "" {
			it.setToolOutput(p.Output)
		}
		if p.Error != "" {
			it.toolError = p.Error
		}
		if p.Diff != nil && p.Diff.Unified != "" {
			it.toolDiff = p.Diff.Unified
		} else if p.Details.Unified != "" {
			it.toolDiff = p.Details.Unified
		}
		it.done = true
	case events.RunFinished:
		sess.running = false
		sess.starting = false
		sess.turnStartedAt = time.Time{}
		a.finalizeActiveAssistantItem(sess)
		if p.StopReason != "" {
			sess.stopReason = string(p.StopReason)
		} else if p.Status != "" {
			sess.stopReason = string(p.Status)
		}
		if sess.stopReason != "" {
			for i := len(sess.items) - 1; i >= 0; i-- {
				it := sess.items[i]
				if it.kind == codeItemUser {
					break
				}
				if it.kind == codeItemAssistant {
					it.stopReason = sess.stopReason
					break
				}
			}
		}
		if p.Error != "" {
			sess.lastError = p.Error
			sess.items = append(sess.items, &codeChatItem{
				id:   a.nextCodeID(),
				kind: codeItemNotice,
				text: p.Error,
				done: true,
			})
		}
		isVisible := a.workspace == cds.WorkspaceCode &&
			task != nil &&
			a.code.activeTaskID == task.ID &&
			task.ActiveTermTabID == "" &&
			(task.ActiveSessionID == ev.SessionID || task.TabID == ev.SessionID)
		if !isVisible {
			sess.unread = true
			if task != nil {
				for i := range task.Sessions {
					if task.Sessions[i].ID == ev.SessionID {
						task.Sessions[i].Unread = true
						break
					}
				}
			}
			if a.deps.CodeHost != nil {
				ch := a.deps.CodeHost
				sessID := ev.SessionID
				unreadTrue := true
				a.runCodeHostAsync(codeHostRPCTimeout, func(ctx context.Context) error {
					_, err := ch.UpdateSessionStatus(ctx, codehost.UpdateSessionStatusReq{
						SessionID: sessID,
						Unread:    &unreadTrue,
					})
					return err
				}, nil)
			}
		}
		if task != nil {
			if cwd := task.effectiveCwd(); cwd != "" && a.codeCwdStillActive(cwd) {
				a.code.refreshStatus(a, cwd, a.codeCwdStillActive)
			}
		}
	case events.ContextEstimated:
		sess.ctxTokens = p.Tokens
		sess.ctxWindow = p.Window
	case events.UsageUpdated:
		in := max(0, p.InputTokens)
		out := max(0, p.OutputTokens)
		cr := max(0, p.CacheReadTokens)
		cw := max(0, p.CacheWriteTokens)
		sess.inputTokens += max(0, in-sess.turnInput)
		sess.outputTokens += max(0, out-sess.turnOutput)
		sess.cacheReadTokens += max(0, cr-sess.turnCacheRead)
		sess.cacheWriteTokens += max(0, cw-sess.turnCacheWrite)
		sess.turnInput, sess.turnOutput = in, out
		sess.turnCacheRead, sess.turnCacheWrite = cr, cw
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
	case events.Notice:
		if strings.HasPrefix(p.Text, "已压缩 ") {
			sess.compactCount++
		}
		if strings.TrimSpace(p.Text) != "" {
			sess.items = append(sess.items, &codeChatItem{
				id:   a.nextCodeID(),
				kind: codeItemNotice,
				text: p.Text,
				done: true,
			})
			if p.ErrorCode != "" {
				sess.lastError = p.Text
			}
		}
	case events.PlanUpdated:
		sess.plan = parsePlanEntries(p.Entries)
	case events.ApprovalRequested:
		if a.findApprovalItem(sess, p.ApprovalID) == nil {
			args := formatApprovalPayload(p)
			sess.items = append(sess.items, &codeChatItem{
				id:   a.nextCodeID(),
				kind: codeItemApproval,
				approval: &codeApproval{
					ID:         p.ApprovalID,
					ToolCallID: p.ToolCallID,
					ToolName:   p.ToolName,
					Title:      p.Title,
					ArgsJSON:   args,
					Options:    append([]events.ApprovalOption(nil), p.Options...),
					State:      cds.ApprovalPending,
				},
			})
		}
		if a.code.pendingApprovalTasks == nil {
			a.code.pendingApprovalTasks = make(map[string]bool)
		}
		a.code.pendingApprovalTasks[task.ID] = true
	case events.ApprovalResolved:
		if it := a.findApprovalItem(sess, p.ApprovalID); it != nil && it.approval != nil {
			applyApprovalResolution(it.approval, p)
		}
		a.recomputeTaskPendingApprovalCache(*task)
	case events.ModelsUpdated:
		sess.acpModels = p.Models
	case events.ModesUpdated:
		sess.acpModes = p.Modes
	case events.ConfigUpdated:
		sess.configOptions = p.Options
	case events.SessionChanged:
		extID := strings.TrimSpace(p.SessionID)
		sess.externalSessionRef = extID
		sess.canResume = p.CanResume
		for i := range task.Sessions {
			if task.Sessions[i].ID == ev.SessionID {
				task.Sessions[i].ExternalSessionRef = extID
				task.Sessions[i].CanResume = p.CanResume
				break
			}
		}
		if a.deps.CodeHost != nil {
			req := codehost.UpdateSessionStatusReq{
				SessionID:          ev.SessionID,
				ExternalSessionRef: &extID,
				CanResume:          &p.CanResume,
			}
			ch := a.deps.CodeHost
			a.runCodeHostAsync(codeHostRPCTimeout, func(ctx context.Context) error {
				_, err := ch.UpdateSessionStatus(ctx, req)
				return err
			}, nil)
		}
	case events.CommandsUpdated:
		var cmds []codeSlashCommand
		if len(p.Commands) > 0 && json.Unmarshal(p.Commands, &cmds) == nil {
			sess.availableCommands = cmds
		}
	}
	return true
}

func formatApprovalPayload(p events.ApprovalRequested) string {
	if len(p.Arguments) > 0 {
		return string(p.Arguments)
	}
	if len(p.ToolInput) > 0 {
		return string(p.ToolInput)
	}
	if p.Payload != "" {
		return p.Payload
	}
	return p.Path
}

func applyApprovalResolution(ap *codeApproval, res events.ApprovalResolved) {
	switch res.Status {
	case events.ApprovalApproved:
		if res.Decision == events.ApprovalAllowAlways {
			ap.State = cds.ApprovalAlways
		} else {
			ap.State = cds.ApprovalApproved
		}
	case events.ApprovalCancelled:
		ap.State = cds.ApprovalCancelled
	default:
		ap.State = cds.ApprovalDenied
	}
	if res.Reason != "" {
		ap.Decision = res.Reason
	} else {
		ap.Decision = string(res.Decision)
	}
}

func (a *App) resolveCodeApproval(ap *codeApproval, decision string) {
	if ap == nil || ap.State != cds.ApprovalPending {
		return
	}
	if a.deps.Approval == nil {
		a.Notify("审批服务不可用")
		return
	}
	serviceDecision := decision
	if len(ap.Options) == 0 && decision == cds.DecisionAllowAlways {
		serviceDecision = "always_allow"
	}
	if err := a.deps.Approval.Resolve(ap.ID, serviceDecision); err != nil {
		a.Notify("提交审批结果失败：" + err.Error())
		return
	}
	matchedKind := ""
	for _, opt := range ap.Options {
		if opt.ID == decision {
			matchedKind = string(opt.Kind)
			break
		}
	}
	switch matchedKind {
	case string(events.ApprovalAllowOnce):
		ap.State = cds.ApprovalApproved
	case string(events.ApprovalAllowAlways):
		ap.State = cds.ApprovalAlways
	case string(events.ApprovalRejectOnce), string(events.ApprovalRejectAlways):
		ap.State = cds.ApprovalDenied
	default:
		switch decision {
		case cds.DecisionAllowOnce:
			ap.State = cds.ApprovalApproved
		case cds.DecisionAllowAlways, "always_allow":
			ap.State = cds.ApprovalAlways
		case cds.DecisionDeny:
			ap.State = cds.ApprovalDenied
		}
	}
	if task := a.activeCodeTask(); task != nil {
		a.recomputeTaskPendingApprovalCache(*task)
	}
}

func (a *App) recomputeTaskPendingApprovalCache(t codeTask) {
	if a.code.pendingApprovalTasks == nil {
		return
	}
	has := false
	check := func(tabID string) {
		if sess := a.code.sessions[tabID]; sess != nil {
			for _, it := range sess.items {
				if it.kind == codeItemApproval && it.approval != nil && it.approval.State == cds.ApprovalPending {
					has = true
					return
				}
			}
		}
	}
	check(t.TabID)
	for _, ts := range t.Sessions {
		if has {
			break
		}
		check(ts.ID)
	}
	if has {
		a.code.pendingApprovalTasks[t.ID] = true
	} else {
		delete(a.code.pendingApprovalTasks, t.ID)
	}
}
