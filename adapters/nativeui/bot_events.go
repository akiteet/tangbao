package nativeui

import (
	"errors"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"time"
)

// --- Event Bus Handler ---

// onBotEvent handles runtime events marshaled onto the UI thread by App.onEvent.
// Mutates botState directly without re-scheduling win.Update.
func (a *App) onBotEvent(ev events.Event) bool {
	if ev.Type == events.EventMemoryChanged {
		slug := a.bot.activeCompanion
		if slug != "" && !a.bot.deletingCompanions[slug] && (ev.CompanionID == "" || ev.CompanionID == slug) {
			a.bot.memDirty = true
			if a.bot.drawer == botDrawerSoulMemory {
				a.loadMemoryOverview(slug)
			}
		}
		return true
	}

	if strings.TrimSpace(ev.SessionID) == "" {
		return false
	}
	th := a.bot.threads[ev.SessionID]
	if th == nil {
		slug, _, ok := parseCompanionTabID(ev.SessionID)
		if !ok || a.bot.deletingCompanions[slug] {
			return false
		}
		if len(a.bot.chatsBySlug[slug]) == 0 {
			for _, bz := range a.bot.companions {
				if bz.Spec.Slug == slug {
					a.reloadChatsForCompanion(slug)
					break
				}
			}
		}
		found := false
		for _, ch := range a.bot.chatsBySlug[slug] {
			if ch.TabID == ev.SessionID {
				found = true
				break
			}
		}
		if !found {
			return false
		}
		th = a.ensureThread(ev.SessionID)
	}
	isAsideRun := ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-")
	if th.deleting || (!isAsideRun && ev.RunID != "" && th.activeRunID != "" && ev.RunID != th.activeRunID && th.running) {
		return true
	}

	switch p := ev.Payload.(type) {
	case events.RunStarted:
		if isAsideRun {
			th.reflexActive = true
			if aside := findPendingAsideForEvent(th, ev.ReplyToMsgID); aside != nil {
				aside.done = false
			}
			return true
		}
		if !th.running {
			a.commitStreamBuffer(th, "")
			th.plan, th.turnInput, th.turnCacheRead, th.turnCacheWrite = nil, 0, 0, 0
		}
		if th.turnStartedAt.IsZero() {
			th.turnStartedAt = time.Now()
		}
		th.running = true
		th.lastError = ""
		th.lastErrAction = ""
		th.activeRunID = ev.RunID
		if ev.Lane == events.LaneReflex {
			th.reflexActive = true
		} else {
			th.deepActive = true
		}
		if p.Model != "" {
			th.activeModel = p.Model
			th.streamModel = p.Model
		}
		th.streamLane = ev.Lane
		th.pinToBottom = true
		th.list.ScrollToEnd()
		return true

	case events.ReasoningDelta:
		if isAsideRun {
			return true
		}
		a.beginBotDelta(th, p.MessageID)
		th.running = true
		if ev.Lane == events.LaneReflex {
			th.reflexActive = true
		} else {
			th.deepActive = true
		}
		th.appendStreamReasoning(p.Text)
		th.reasoningStreaming = true
		if p.MessageID != "" {
			th.streamMsgID = p.MessageID
		}
		return true

	case events.TextDelta:
		if isAsideRun {
			th.reflexActive = true
			if aside := findPendingAsideForEvent(th, ev.ReplyToMsgID); aside != nil {
				aside.appendReply(p.Text)
				if p.MessageID != "" {
					aside.replyID = p.MessageID
				}
			}
			return true
		}
		a.beginBotDelta(th, p.MessageID)
		th.running = true
		if ev.Lane == events.LaneReflex {
			th.reflexActive = true
		} else {
			th.deepActive = true
		}
		th.reasoningStreaming = false
		th.appendStreamText(p.Text)
		if p.MessageID != "" {
			th.streamMsgID = p.MessageID
		}
		return true

	case events.ToolStarted:
		th.running = true
		th.reasoningStreaming = false
		upsertToolCall(&th.streamTools, botToolCall{
			ID:     p.ToolCallID,
			Name:   p.ToolName,
			Title:  p.Title,
			Status: p.Status,
			Args:   compactRawJSON(p.Arguments),
			Output: truncateToolOutput(p.Output),
		})
		return true

	case events.ToolOutput:
		idx := findToolIndex(th.streamTools, p.ToolCallID)
		if idx < 0 {
			name := p.ToolName
			if name == "" {
				name = "工具"
			}
			th.streamTools = append(th.streamTools, botToolCall{
				ID:     p.ToolCallID,
				Name:   name,
				Status: events.ToolStatusRunning,
				Output: truncateToolOutput(p.Chunk),
			})
		} else {
			th.streamTools[idx].Status = events.ToolStatusRunning
			th.streamTools[idx].Output = truncateToolOutput(th.streamTools[idx].Output + p.Chunk)
		}
		return true

	case events.ToolFinished:
		idx := findToolIndex(th.streamTools, p.ToolCallID)
		if idx < 0 {
			th.streamTools = append(th.streamTools, botToolCall{
				ID:     p.ToolCallID,
				Name:   p.ToolName,
				Status: p.Status,
				Output: truncateToolOutput(p.Output),
				Error:  p.Error,
			})
		} else {
			if p.ToolName != "" {
				th.streamTools[idx].Name = p.ToolName
			}
			th.streamTools[idx].Status = p.Status
			if p.Output != "" {
				th.streamTools[idx].Output = truncateToolOutput(p.Output)
			}
			if p.Error != "" {
				th.streamTools[idx].Error = p.Error
			}
		}
		return true

	case events.ApprovalRequested:
		ap := botApprovalItem{
			ID:         p.ApprovalID,
			ToolCallID: p.ToolCallID,
			ToolName:   p.ToolName,
			Title:      p.Title,
			ArgsJSON:   formatApprovalArgs(p),
			State:      cds.ApprovalPending,
			Options:    append([]events.ApprovalOption(nil), p.Options...),
		}
		upsertApprovalItem(&th.liveApprovals, ap)
		if p.ToolCallID != "" {
			if idx := findToolIndex(th.streamTools, p.ToolCallID); idx >= 0 {
				th.streamTools[idx].Status = events.ToolStatusPending
			}
		}
		th.pinToBottom = true
		th.list.ScrollToEnd()
		if ev.SessionID != a.bot.activeTabID {
			if cur := a.bot.threads[a.bot.activeTabID]; cur == nil || (len(cur.messages) == 0 && !cur.running && cur.streamText == "" && cur.streamReasoning == "" && len(cur.streamTools) == 0 && len(cur.liveApprovals) == 0) {
				if slug, _, ok := parseCompanionTabID(ev.SessionID); ok && !a.bot.deletingCompanions[slug] {
					a.bot.activeCompanion = slug
					a.selectChat(ev.SessionID)
				}
			}
		}
		return true

	case events.ApprovalResolved:
		state := mapApprovalResolution(p.Status, p.Decision)
		updateApprovalState(th, p.ApprovalID, state)
		if p.ToolCallID != "" {
			if idx := findToolIndex(th.streamTools, p.ToolCallID); idx >= 0 {
				switch p.Status {
				case events.ApprovalApproved:
					th.streamTools[idx].Status = events.ToolStatusRunning
				case events.ApprovalCancelled:
					th.streamTools[idx].Status = events.ToolStatusCancelled
				default:
					th.streamTools[idx].Status = events.ToolStatusError
				}
			}
		}
		return true

	case events.ContextEstimated:
		th.contextTokens = p.Tokens
		if p.Window > 0 {
			th.contextWindow = p.Window
		} else if th.contextWindow <= 0 {
			th.contextWindow = a.resolveThreadContextWindow(th.tabID)
		}
		return true

	case events.UsageUpdated:
		if ev.Lane == events.LaneReflex {
			return true
		}
		in := max(0, p.InputTokens)
		out := max(0, p.OutputTokens)
		cr := max(0, p.CacheReadTokens)
		cw := max(0, p.CacheWriteTokens)
		th.turnTokens = in + cr + cw + out
		in = max(0, in-p.UnreportedInput)
		th.inputTokens += max(0, in-th.turnInput)
		th.cacheReadTokens += max(0, cr-th.turnCacheRead)
		th.cacheWriteTokens += max(0, cw-th.turnCacheWrite)
		th.turnInput, th.turnCacheRead, th.turnCacheWrite = in, cr, cw
		if p.InputTokens+cr+cw > 0 {
			th.lastInputTokens = in
			th.lastCacheReadTokens = cr
			th.lastCacheWriteTokens = cw
			th.hasLastCache = in+cr+cw > 0
		}
		if p.ContextUsed != nil {
			th.contextTokens = *p.ContextUsed
		}
		if p.ContextWindow != nil && *p.ContextWindow > 0 {
			th.contextWindow = *p.ContextWindow
		} else if th.contextWindow <= 0 {
			th.contextWindow = a.resolveThreadContextWindow(th.tabID)
		}
		return true

	case events.Notice:
		if strings.HasPrefix(p.Text, "已压缩 ") {
			th.compactCount++
		}
		if text := strings.TrimSpace(p.Text); text != "" {
			th.lastNotice = text
			a.Notify(text)
		}
		return true

	case events.PlanUpdated:
		th.plan = parsePlanEntries(p.Entries)
		return true

	case events.WidgetAttached:
		if p.Widget.Kind == events.WidgetKindADETask && strings.TrimSpace(p.Widget.TaskID) != "" {
			appendUniqueWidget(&th.streamWidgets, p.Widget)
			a.ensureADECardHydrated(p.Widget.TaskID, p.Widget.SessionID)
			th.pinToBottom = true
			th.list.ScrollToEnd()
		}
		return true

	case events.RunSteered:
		if p.Text != "" || p.MessageID != "" {
			// Commit the active Deep stream BEFORE appending the steered user message
			// so chronological order is always: prior Deep output -> user message ->
			// settled Reflex aside confirmation (if any) -> next Deep turn.
			stopReason := ""
			if p.Mode == events.SteerPivot {
				stopReason = string(events.StopReasonAborted)
			}
			a.commitStreamBuffer(th, stopReason)
			var matched *botPendingAside
			for i := range th.pendingAsides {
				u := &th.pendingAsides[i].userMsg
				isMatch := false
				if p.MessageID != "" {
					isMatch = u.MsgID == p.MessageID
				} else if p.Text != "" {
					isMatch = u.Content == p.Text
				}
				if isMatch {
					cp := th.pendingAsides[i]
					if p.MessageID != "" {
						cp.userMsg.MsgID = p.MessageID
					}
					matched = &cp
					th.pendingAsides = append(th.pendingAsides[:i], th.pendingAsides[i+1:]...)
					break
				}
			}
			if matched != nil {
				if !hasMessageWithID(th.messages, "user", matched.userMsg.MsgID) {
					th.messages = append(th.messages, matched.userMsg)
					th.invalidateRenderRows()
				}
				if trimmed := strings.TrimSpace(matched.reply); trimmed != "" {
					if !hasMessageWithID(th.messages, "assistant", matched.replyID) {
						th.messages = append(th.messages, botMessage{
							Role:       "assistant",
							Content:    trimmed,
							MsgID:      matched.replyID,
							Model:      th.activeModel,
							StopReason: matched.stop,
							Lane:       events.LaneReflex,
							SteerMode:  p.Mode,
						})
						th.invalidateRenderRows()
					}
				}
			} else if !hasMessageWithID(th.messages, "user", p.MessageID) {
				th.messages = append(th.messages, botMessage{Role: "user", Content: p.Text, MsgID: p.MessageID, Lane: events.LaneReflex})
				th.invalidateRenderRows()
			}
			th.reflexActive = hasRunningPendingAside(th)
			th.deepActive = true
			th.streamLane = events.LaneDeep
			th.pinToBottom = true
			th.list.ScrollToEnd()
		}
		return true
	case events.RunFinished:
		if isAsideRun {
			if p.Status == events.RunStatusCancelled && p.ErrorCode == events.ErrorCodeCancelled && p.Termination == "turn_ended" && ev.ReplyToMsgID != "" {
				if removed, ok := takePendingAsideByID(th, ev.ReplyToMsgID); ok {
					th.reflexActive = hasRunningPendingAside(th)
					text := removed.rawText
					if text == "" {
						text = removed.userMsg.Content
					}
					a.fallbackSteerToSend(th.tabID, removed.userMsg.MsgID, text, removed.files)
					return true
				}
			}
			if p.Status == events.RunStatusFailed {
				a.Notify("旁路回复失败：" + localizeBackendError(errors.New(p.Error)))
			}
			if aside := findPendingAsideForEvent(th, ev.ReplyToMsgID); aside != nil {
				aside.done = true
				aside.stop = string(p.StopReason)
			}
			th.reflexActive = hasRunningPendingAside(th)
			return true
		}
		stopReason := string(p.StopReason)
		if p.Status == events.RunStatusCancelled && stopReason == "" {
			stopReason = string(events.StopReasonAborted)
		}
		if p.Status == events.RunStatusFailed && stopReason == "" {
			stopReason = string(events.StopReasonError)
		}
		a.finishBotRun(th, stopReason)

		switch p.Status {
		case events.RunStatusFailed:
			if strings.TrimSpace(p.Error) != "" {
				th.lastError, th.lastErrAction = localizeStartOrSendError(errors.New(p.Error))
				summary, _ := cds.SummarizeError(th.lastError)
				a.Notify("执行失败：" + summary)
			}
		case events.RunStatusCancelled:
			a.Notify("已停止生成")
		}
		a.refreshBotDiffStatus()
		return true
	}

	// All other event types are intentionally ignored.
	return false
}

func (a *App) beginBotDelta(th *botThread, messageID string) {
	if len(th.streamTools) > 0 || (messageID != "" && th.streamMsgID != "" && messageID != th.streamMsgID) {
		// A new provider message follows the tool results; keep its journal ID separate.
		a.commitStreamBuffer(th, "")
	}
}

func (a *App) finishBotRun(th *botThread, stopReason string) {
	th.running, th.deepActive, th.reflexActive = false, false, false
	th.turnStartedAt = time.Time{}
	th.reasoningStreaming = false
	for i := range th.liveApprovals {
		if th.liveApprovals[i].State == cds.ApprovalPending {
			th.liveApprovals[i].State = cds.ApprovalDenied
		}
	}
	for i := range th.streamTools {
		switch th.streamTools[i].Status {
		case events.ToolStatusPending, events.ToolStatusRunning:
			if stopReason == string(events.StopReasonAborted) {
				th.streamTools[i].Status = events.ToolStatusCancelled
			} else {
				th.streamTools[i].Status = events.ToolStatusError
			}
		}
	}
	a.commitStreamBuffer(th, stopReason)
	for _, aside := range th.pendingAsides {
		if !hasMessageWithID(th.messages, "user", aside.userMsg.MsgID) {
			th.messages = append(th.messages, aside.userMsg)
			th.invalidateRenderRows()
		}
		if trimmed := strings.TrimSpace(aside.reply); trimmed != "" {
			if !hasMessageWithID(th.messages, "assistant", aside.replyID) {
				th.messages = append(th.messages, botMessage{
					Role:       "assistant",
					Content:    trimmed,
					MsgID:      aside.replyID,
					Model:      th.activeModel,
					StopReason: aside.stop,
					Lane:       events.LaneReflex,
				})
				th.invalidateRenderRows()
			}
		}
	}
	th.pendingAsides = nil
	a.refreshCompanionLastMessageForTab(th.tabID)
	th.thinkingOpen = false
	if len(th.processOpen) > 0 {
		rows := th.baseRenderRows()
		start := 0
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].kind == botRowUser {
				start = i + 1
				break
			}
		}
		for i := start; i < len(rows); i++ {
			if rows[i].kind == botRowAssistantTurn {
				delete(th.processOpen, rows[i].key)
			}
		}
	}
	if len(th.deferredSteers) > 0 && !th.deleting {
		next := th.deferredSteers[0]
		th.deferredSteers = th.deferredSteers[1:]
		a.fallbackSteerToSend(th.tabID, next.msgID, next.text, next.files)
	}
}

func (a *App) commitStreamBuffer(th *botThread, stopReason string) {
	if th.streamText == "" && th.streamReasoning == "" && len(th.streamTools) == 0 && len(th.liveApprovals) == 0 && len(th.streamWidgets) == 0 {
		return
	}
	msg := th.streamMessage()
	msg.StopReason = stopReason
	th.messages = append(th.messages, msg)
	th.invalidateRenderRows()
	a.refreshCompanionLastMessageForTab(th.tabID)
	th.resetStreamBuffers()
	th.thinkingOpen = false
	th.streamTools = nil
	th.liveApprovals = nil
	th.streamWidgets = nil
	th.streamMsgID = ""
}

func (th *botThread) streamMessage() botMessage {
	return botMessage{
		Role:         "assistant",
		Content:      th.streamText,
		Reasoning:    th.streamReasoning,
		ThinkingOpen: th.thinkingOpen,
		Tools:        th.streamTools,
		Approvals:    th.liveApprovals,
		Widgets:      append([]events.WidgetRef(nil), th.streamWidgets...),
		Model:        th.streamModel,
		MsgID:        th.streamMsgID,
		Lane:         th.streamLane,
	}
}

func syncBotJournalIDs(messages []botMessage, runID string, persisted []agent.Message) {
	if runID == "" {
		return
	}
	for i := range messages {
		for j, m := range persisted {
			if m.RunID == runID && m.Role == messages[i].Role && m.MsgID != "" &&
				(messages[i].MsgID == m.MsgID || (messages[i].MsgID == "" && messages[i].Content == m.Content && len(messages[i].Tools) == len(m.ToolCalls))) {
				messages[i].MsgID = m.MsgID
				persisted = persisted[j+1:]
				break
			}
		}
	}
}

// --- Approval Resolution ---

func (a *App) resolveBotApproval(tabID, approvalID, decision string) {
	if approvalID == "" {
		return
	}
	targetState := cds.ApprovalApproved
	wireDecision := decision
	switch decision {
	case cds.DecisionAllowAlways:
		targetState = cds.ApprovalAlways
		// approval.Service accepts "always_allow" in both RequestPermission and RequestContext.
		wireDecision = "always_allow"
	case cds.DecisionDeny:
		targetState = cds.ApprovalDenied
		wireDecision = "deny"
	default:
		targetState = cds.ApprovalApproved
		wireDecision = "allow_once"
	}

	th := a.bot.threads[tabID]
	if th == nil || th.deleting {
		return
	}
	if a.deps.Approval == nil {
		a.Notify("审批服务不可用，无法提交决定")
		return
	}
	if err := a.deps.Approval.Resolve(approvalID, wireDecision); err != nil {
		a.Notify("审批提交失败：" + localizeBackendError(err))
		return
	}
	updateApprovalState(th, approvalID, targetState)
}
