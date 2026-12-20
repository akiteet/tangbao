package nativeui

import (
	"encoding/json"
	"fmt"
	"github.com/egoist/mygo/ui"
	"sort"
	"strconv"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/events"
	"tangbao/internal/tangma"
	"time"
)

func isSearchingToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range []string{"search", "grep", "find", "glob", "web", "fetch", "lookup", "read", "ls", "list", "memory"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func (a *App) deriveBotThreadMascotState(th *botThread) CompanionState {
	if th == nil {
		return CompanionStateIdle
	}
	if th.running {
		if hasPendingApprovals(th) {
			return CompanionStateConfused
		}
		for i := len(th.streamTools) - 1; i >= 0; i-- {
			st := th.streamTools[i].Status
			if st == events.ToolStatusRunning || st == events.ToolStatusPending {
				if isSearchingToolName(th.streamTools[i].Name) {
					return CompanionStateSearching
				}
				return CompanionStateWorking
			}
		}
		if th.reasoningStreaming || (strings.TrimSpace(th.streamReasoning) != "" && strings.TrimSpace(th.streamText) == "") {
			return CompanionStateThinking
		}
		return CompanionStateWorking
	}
	if strings.TrimSpace(th.lastError) != "" {
		return CompanionStateFailed
	}
	for i := len(th.messages) - 1; i >= 0; i-- {
		m := th.messages[i]
		if m.Role != "assistant" {
			continue
		}
		switch normalizeStopKind(m.StopReason) {
		case "error":
			return CompanionStateFailed
		case "aborted", "length":
			return CompanionStateConfused
		}
		if strings.TrimSpace(m.Content) != "" {
			return CompanionStateDone
		}
		break
	}
	return CompanionStateIdle
}

func (a *App) deriveCompanionMascotState(slug string) CompanionState {
	if slug == "" {
		return CompanionStateIdle
	}
	if slug == a.bot.activeCompanion {
		if th := a.bot.threads[a.bot.activeTabID]; th != nil {
			return a.deriveBotThreadMascotState(th)
		}
	}
	prefix := "companion:" + slug + ":"
	for tabID, th := range a.bot.threads {
		if strings.HasPrefix(tabID, prefix) && th != nil && th.running {
			return a.deriveBotThreadMascotState(th)
		}
	}
	return CompanionStateIdle
}

func lastNonEmptyLinePreview(s string, maxRunes int) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		runes := []rune(t)
		if len(runes) > maxRunes {
			return string(runes[:maxRunes]) + "…"
		}
		return t
	}
	return ""
}

// resolveBotTurnStatus derives the structured live turn status shared by the
// inline TurnStatusRow and the topbar waiting label.
func (a *App) resolveBotTurnStatus(th *botThread, toolCount int) cds.TurnStatus {
	if th == nil {
		return cds.TurnStatus{Phase: cds.TurnPhaseThinking, Label: "正在思考…"}
	}
	if th.running && th.turnStartedAt.IsZero() {
		th.turnStartedAt = time.Now()
	}
	var elapsed time.Duration
	if !th.turnStartedAt.IsZero() {
		elapsed = time.Since(th.turnStartedAt)
	}
	steps := max(toolCount, len(th.streamTools))

	if th.stopping {
		return cds.TurnStatus{
			Phase:     cds.TurnPhaseWaiting,
			Label:     "正在停止…",
			StepCount: steps,
			Elapsed:   elapsed,
		}
	}
	for i := len(th.streamTools) - 1; i >= 0; i-- {
		st := th.streamTools[i].Status
		if st == events.ToolStatusPending {
			return cds.TurnStatus{
				Phase:     cds.TurnPhaseWaiting,
				Label:     "等待工具审批…",
				Detail:    summarizeToolCall(&th.streamTools[i]),
				StepCount: steps,
				Elapsed:   elapsed,
			}
		}
		if st == events.ToolStatusRunning {
			action, _ := cds.ToolActionMeta(th.streamTools[i].Name)
			label := "正在处理工具…"
			if action != "" && action != "工具调用" {
				label = "正在" + action + "…"
			}
			return cds.TurnStatus{
				Phase:     cds.TurnPhaseTool,
				Label:     label,
				Detail:    summarizeToolCall(&th.streamTools[i]),
				StepCount: steps,
				Elapsed:   elapsed,
			}
		}
	}
	if th.reasoningStreaming || (strings.TrimSpace(th.streamReasoning) != "" && cds.TrimMarkdown(th.streamText) == "") {
		return cds.TurnStatus{
			Phase:     cds.TurnPhaseThinking,
			Label:     "正在思考…",
			Detail:    lastNonEmptyLinePreview(th.streamReasoning, 56),
			StepCount: steps,
			Elapsed:   elapsed,
		}
	}
	if cds.TrimMarkdown(th.streamText) != "" {
		return cds.TurnStatus{
			Phase:     cds.TurnPhaseResponding,
			Label:     "正在生成回复…",
			StepCount: steps,
			Elapsed:   elapsed,
		}
	}
	if steps > 0 {
		return cds.TurnStatus{
			Phase:     cds.TurnPhaseWaiting,
			Label:     "正在组织回复…",
			StepCount: steps,
			Elapsed:   elapsed,
		}
	}
	return cds.TurnStatus{
		Phase:     cds.TurnPhaseThinking,
		Label:     "正在思考…",
		StepCount: steps,
		Elapsed:   elapsed,
	}
}

// resolveBotWaitingLabel derives a calm, informative live phase label while
// waiting for first token or between tool rounds.
func (a *App) resolveBotWaitingLabel(th *botThread) string {
	return a.resolveBotTurnStatus(th, 0).Label
}

func (a *App) renderCompanionChatAvatarState(c *ui.Context, pal cds.Palette, slug string, state CompanionState) ui.Element {
	avatar := tangma.CompanionAvatar{}
	displayName := slug
	for _, bz := range a.bot.companions {
		if bz.Spec.Slug == slug {
			avatar = bz.Spec.Avatar
			if strings.TrimSpace(bz.DisplayName) != "" {
				displayName = bz.DisplayName
			}
			break
		}
	}
	if displayName == "" {
		displayName = "糖包"
	}
	return ui.Box(c).Shrink(0).Margin(2, 0, 0, 0).Children(func() {
		companionAvatarStateSized(c, pal, avatar, state, slug, displayName, 28)
	})
}

func (a *App) renderAssistantTurn(c *ui.Context, pal cds.Palette, slug string, thread *botThread, row botRenderRow, isLastRow bool) {
	group := thread.messages[row.startIdx:row.endIdx:row.endIdx]
	if row.streaming {
		group = append(group, thread.streamMessage())
	}
	if len(group) == 0 {
		return
	}

	finalIdx := len(group) - 1
	var process []cds.ProcessItem
	for mi, msg := range group {
		process = append(process, cds.ProcessItem{Kind: cds.ProcessThinking, MsgIndex: mi, Text: msg.Reasoning})
		if mi != finalIdx || len(msg.Tools) > 0 {
			process = append(process, cds.ProcessItem{Kind: cds.ProcessText, MsgIndex: mi, Text: msg.Content})
		}
		for ti := range msg.Tools {
			process = append(process, cds.ProcessItem{Kind: cds.ProcessTool, MsgIndex: mi, ToolIndex: ti})
		}
	}
	process = cds.NormalizeProcessItems(process)
	thinkingCount, toolCount := 0, 0
	for _, item := range process {
		switch item.Kind {
		case cds.ProcessThinking:
			thinkingCount++
		case cds.ProcessTool:
			toolCount++
		}
	}

	live := thread.running && (row.streaming || isLastRow)
	open := resolveProcessOpen(thread.processOpen, row.key, live)

	final := &group[finalIdx]
	prose := cds.TrimMarkdown(final.Content)
	if len(final.Tools) > 0 {
		prose = ""
	}

	hasVisibleApproval := false
	for mi := range group {
		for ai := range group[mi].Approvals {
			if a.bot.showProcess || group[mi].Approvals[ai].State == cds.ApprovalPending {
				hasVisibleApproval = true
				break
			}
		}
		if hasVisibleApproval {
			break
		}
	}
	turnWidgets := collectTurnWidgets(group)
	if !a.bot.showProcess && !live && prose == "" && !hasVisibleApproval && len(turnWidgets) == 0 && normalizeStopKind(final.StopReason) == "" {
		return
	}

	col := ui.Column(c).FillWidth().MinWidth(0).Gap(cds.Space2)
	hovered := col.Hovered()
	col.Children(func() {
		if a.bot.showProcess && len(process) > 0 {
			wasOpen := open
			cds.TurnProcess(c, pal, &open, thinkingCount, toolCount, live, func() {
				a.renderBotProcessItems(c, pal, row.key, process, func(item cds.ProcessItem) *botToolCall {
					return &group[item.MsgIndex].Tools[item.ToolIndex]
				}, func(item cds.ProcessItem) {
					if row.streaming && item.MsgIndex == finalIdx {
						a.thinkingBlock(c, pal, &thread.thinkingOpen, thread.reasoningStreaming, item.Text)
					} else {
						a.thinkingBlock(c, pal, &thread.messages[row.startIdx+item.MsgIndex].ThinkingOpen, false, item.Text)
					}
				}, func(item cds.ProcessItem) {
					a.chatMarkdown(c, pal, item.Text, false)
				})
			})
			if open != wasOpen {
				if thread.processOpen == nil {
					thread.processOpen = make(map[string]bool)
				}
				thread.processOpen[row.key] = open
			}
		}

		for mi := range group {
			for ai := range group[mi].Approvals {
				if !a.bot.showProcess && group[mi].Approvals[ai].State != cds.ApprovalPending {
					continue
				}
				c.Key("ap:" + strconv.Itoa(mi) + ":" + strconv.Itoa(ai) + ":" + group[mi].Approvals[ai].ID)
				a.renderBotApprovalCard(c, pal, thread.tabID, &group[mi].Approvals[ai])
			}
		}

		if prose != "" {
			cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
				a.chatMarkdownInBubble(c, pal, prose, live)
			})
			if final.Lane == events.LaneReflex && final.SteerMode != "" {
				label, tone := botSteerModeBadge(final.SteerMode)
				if label != "" {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
						cds.Badge(c, pal, label, tone)
					})
				}
			}
		}
		// Live ADE status cards are never hidden or folded by bot.showProcess == false.
		if len(turnWidgets) > 0 {
			a.renderInlineADEWidgets(c, pal, thread.tabID, false, turnWidgets, a.bot.ade.frameRowIdx, a.bot.ade.frameWidgetOwners, func(ownerRow int) {
				thread.list.ScrollIntoView(ownerRow)
			})
		}
		if live {
			if !hasPendingApprovals(thread) {
				cds.TurnStatusRow(c, pal, a.resolveBotTurnStatus(thread, toolCount))
			}
			return
		}

		canRecover := !thread.running && thread.turnDone == nil
		hasStopBadge := normalizeStopKind(final.StopReason) != ""
		if prose != "" || hasStopBadge {
			copyText := ""
			if prose != "" {
				copyText = final.Content
			}
			canBranch := prose != "" && final.MsgID != "" && canRecover
			a.renderBotTurnFooter(
				c,
				pal,
				final.StopReason,
				canRecover,
				copyText,
				canBranch,
				isLastRow,
				hovered,
				func() { a.sendBotMessage(thread.tabID, continueTruncatedPrompt) },
				func() {
					if prompt := nearestPrecedingBotUserPrompt(thread.messages, row.startIdx); prompt != "" {
						a.sendBotMessage(thread.tabID, prompt)
					} else {
						a.Notify("未找到可重试的用户消息")
					}
				},
				func() { a.createSideChat(slug, thread.tabID, final.MsgID) },
			)
		}
	})
	if prose != "" {
		col.ContextMenu(func(m *ui.Menu) {
			a.messageMenu(c, m, final.Content)
			if final.MsgID != "" && m.Item("从此分支").Disabled(thread.running || thread.turnDone != nil).Chosen() {
				a.createSideChat(slug, thread.tabID, final.MsgID)
			}
		})
	}
}

// renderBotTurnFooter renders stop-reason badges (always visible) and
// hover-revealed copy/branch micro-actions (kept subtly visible on the latest
// completed assistant turn, and revealed on hover for historical turns without
// layout shift).
func (a *App) renderBotTurnFooter(
	c *ui.Context,
	pal cds.Palette,
	stopReason string,
	canRecover bool,
	copyText string,
	canBranch bool,
	isLastRow bool,
	hovered bool,
	onContinue func(),
	onRetry func(),
	onBranch func(),
) {
	kind := normalizeStopKind(stopReason)
	hasBadge := kind != ""
	hasCopy := copyText != ""
	showBranch := canBranch && onBranch != nil
	if !hasBadge && !hasCopy && !showBranch {
		return
	}
	ui.Row(c).
		FillWidth().
		MinHeight(cds.ButtonHeightXS).
		AlignItems(ui.Center).
		Gap(cds.Space1).
		Wrap().
		Children(func() {
			switch kind {
			case "aborted":
				cds.Badge(c, pal, "已停止", cds.ToneWarning)
			case "length":
				cds.Badge(c, pal, "达到长度上限", cds.ToneWarning)
				if canRecover && onContinue != nil {
					if a.miniIconAction(c, pal, "chevron-right", "继续", false).Clicked() {
						onContinue()
					}
				}
			case "error":
				cds.Badge(c, pal, "执行异常", cds.ToneDanger)
				if canRecover && onRetry != nil {
					if a.miniIconAction(c, pal, "refresh", "重试本轮", false).Clicked() {
						onRetry()
					}
				}
			}
			if hasCopy || showBranch {
				actions := ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1)
				if !hovered && !isLastRow {
					actions.Opacity(0)
				} else if !hovered && isLastRow {
					actions.Opacity(0.75)
				}
				actions.Children(func() {
					if hasCopy {
						if a.miniIconAction(c, pal, "copy", "复制回复", false).Clicked() {
							c.WriteClipboard(copyText)
							a.Notify("已复制到剪贴板")
						}
					}
					if showBranch {
						if a.miniIconAction(c, pal, "branch", "从此分支", false).Clicked() {
							onBranch()
						}
					}
				})
			}
		})
}

func nearestPrecedingBotUserPrompt(messages []botMessage, beforeIdx int) string {
	if beforeIdx > len(messages) {
		beforeIdx = len(messages)
	}
	for i := beforeIdx - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			if text := strings.TrimSpace(messages[i].Content); text != "" {
				return text
			}
		}
	}
	return ""
}

func (a *App) renderBotApprovalCard(c *ui.Context, pal cds.Palette, tabID string, ap *botApprovalItem) {
	apID := ap.ID
	cds.ApprovalCard(c, pal, ap.Title, ap.ToolName, ap.ArgsJSON, ap.State, func(decision string) {
		a.resolveBotApproval(tabID, apID, decision)
	})
}

func summarizeToolArgs(title, rawArgs, errText string) string {
	return summarizeToolCall(&botToolCall{Title: title, Args: rawArgs, Error: errText})
}

func summarizeToolCall(tool *botToolCall) string {
	if tool == nil {
		return ""
	}
	if tool.Status == events.ToolStatusCancelled {
		return "已取消"
	}
	if strings.TrimSpace(tool.Error) != "" {
		return firstLinePreview(tool.Error, 64)
	}
	if t := strings.TrimSpace(tool.Title); t != "" && !strings.HasPrefix(t, "{") && t != tool.Name {
		return firstLinePreview(t, 64)
	}
	rawArgs := strings.TrimSpace(tool.Args)
	var m map[string]any
	if strings.HasPrefix(rawArgs, "{") {
		_ = json.Unmarshal([]byte(rawArgs), &m)
	}

	switch tool.Name {
	case "bash_output":
		id := extractMapString(m, "id", "shell_id", "bash_id")
		var outMap map[string]any
		if strings.HasPrefix(strings.TrimSpace(tool.Output), "{") && json.Unmarshal([]byte(tool.Output), &outMap) == nil {
			if id == "" {
				id = extractMapString(outMap, "id")
			}
			prefix := ""
			if id != "" {
				prefix = "#" + id
			}
			outStr := extractMapString(outMap, "output")
			running, hasRunning := outMap["running"].(bool)
			if hasRunning && running {
				if outStr != "" {
					if prefix != "" {
						return firstLinePreview(prefix+" · "+firstLinePreview(outStr, 44), 64)
					}
					return firstLinePreview(outStr, 64)
				}
				if prefix != "" {
					return prefix + " · 运行中"
				}
				return "运行中"
			}
			if code, ok := outMap["exitCode"].(float64); ok && int(code) != 0 {
				if prefix != "" {
					return fmt.Sprintf("%s · 退出码 %d", prefix, int(code))
				}
				return fmt.Sprintf("退出码 %d", int(code))
			}
			if outStr != "" {
				if prefix != "" {
					return firstLinePreview(prefix+" · "+firstLinePreview(outStr, 44), 64)
				}
				return firstLinePreview(outStr, 64)
			}
			if prefix != "" {
				return prefix
			}
			return ""
		}
		if id != "" {
			return "#" + id
		}
	case "bash_kill", "kill_bash":
		if id := extractMapString(m, "id", "shell_id", "bash_id"); id != "" {
			return "#" + id
		}
	case "move":
		src := extractMapString(m, "source", "from", "path")
		dst := extractMapString(m, "destination", "to", "target")
		if src != "" && dst != "" {
			return firstLinePreview(src+" → "+dst, 64)
		}
	case "grep", "search":
		pat := extractMapString(m, "pattern", "query")
		path := extractMapString(m, "path", "dir")
		if pat != "" && path != "" {
			return firstLinePreview(pat+" · "+path, 64)
		}
	case "todo":
		for _, k := range []string{"todos", "items", "entries"} {
			if arr, ok := m[k].([]any); ok && len(arr) > 0 {
				return fmt.Sprintf("%d 项任务", len(arr))
			}
		}
		if strings.HasPrefix(strings.TrimSpace(tool.Output), "[") {
			var arr []any
			if json.Unmarshal([]byte(tool.Output), &arr) == nil && len(arr) > 0 {
				return fmt.Sprintf("%d 项任务", len(arr))
			}
		}
	}

	if m != nil {
		for _, key := range []string{"command", "cmd", "path", "file", "target", "destination", "pattern", "glob", "query", "keyword", "url", "id", "title"} {
			if val := extractMapString(m, key); val != "" {
				return firstLinePreview(val, 64)
			}
		}
	} else if rawArgs != "" && !strings.HasPrefix(rawArgs, "{") {
		return firstLinePreview(rawArgs, 64)
	}

	if tool.Status == events.ToolStatusError && tool.Output != "" {
		return firstLinePreview(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(tool.Output), "Error:")), 64)
	}
	if outTrim := strings.TrimSpace(tool.Output); outTrim != "" && !strings.HasPrefix(outTrim, "{") && !strings.HasPrefix(outTrim, "[") {
		return firstLinePreview(outTrim, 64)
	}
	return ""
}

func extractMapString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if val, ok := m[k].(string); ok && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func isTodoToolName(name string) bool {
	base := strings.TrimSpace(name)
	if idx := strings.LastIndex(base, "__"); idx >= 0 && idx+2 < len(base) {
		base = base[idx+2:]
	}
	if idx := strings.LastIndexByte(base, '/'); idx >= 0 && idx+1 < len(base) {
		base = base[idx+1:]
	}
	switch strings.ToLower(base) {
	case "todo", "todo_write", "todo_read", "update_plan", "plan":
		return true
	}
	return false
}

func parseTodoToolEntries(tool *botToolCall) []cds.PlanEntry {
	if tool == nil {
		return nil
	}
	var items []botPlanItem
	if trimmed := strings.TrimSpace(tool.Output); strings.HasPrefix(trimmed, "[") && json.Valid([]byte(trimmed)) {
		items = parsePlanEntries([]byte(trimmed))
	}
	if len(items) == 0 && strings.HasPrefix(strings.TrimSpace(tool.Args), "{") {
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(tool.Args), &m) == nil {
			for _, k := range []string{"items", "todos", "entries"} {
				if raw, ok := m[k]; ok {
					items = parsePlanEntries(raw)
					if len(items) > 0 {
						break
					}
				}
			}
		}
	}
	if len(items) == 0 {
		return nil
	}
	entries := make([]cds.PlanEntry, 0, len(items))
	for _, it := range items {
		entries = append(entries, cds.PlanEntry{
			Text:   it.Text,
			Status: planStatusKind(it.Status),
		})
	}
	return entries
}

func renderTodoToolChecklist(c *ui.Context, pal cds.Palette, entries []cds.PlanEntry) {
	sc := ui.Scroll(c).
		FillWidth().
		MaxHeight(168).
		Padding(cds.Space1, cds.Space2).
		Gap(2).
		Radius(cds.RadiusBtnSM).
		Background(pal.Surface0).
		Border(1, pal.Border).
		Label("任务清单记录")
	sc.Children(func() {
		for i, it := range entries {
			c.Key(i)
			ui.Row(c).
				FillWidth().
				Padding(3, 6).
				Radius(cds.RadiusBtnSM).
				AlignItems(ui.Center).
				Gap(cds.Space2).
				Children(func() {
					textCol := pal.TextSecondary
					switch it.Status {
					case cds.StatusSuccess:
						cds.IconView(c, "check", cds.IconSizeXS, pal.Success)
						textCol = pal.TextMuted
					case cds.StatusRunning:
						cds.Spinner(c, pal, 11, pal.Brand)
						textCol = pal.TextPrimary
					case cds.StatusError:
						cds.IconView(c, "close", cds.IconSizeXS, pal.Danger)
						textCol = pal.Danger
					default:
						ui.Box(c).Size(10, 10).Radius(cds.RadiusPill).Border(1, pal.BorderStrong).Shrink(0)
					}
					ui.Text(c, it.Text).
						Grow(1).
						MinWidth(0).
						FontSize(cds.TextMicro).
						TextColor(textCol).
						Selectable()
				})
		}
	})
}

func (a *App) renderBotProcessItems(
	c *ui.Context,
	pal cds.Palette,
	groupKey string,
	items []cds.ProcessItem,
	resolveTool func(cds.ProcessItem) *botToolCall,
	renderThinking func(cds.ProcessItem),
	renderText func(cds.ProcessItem),
) {
	var todoIndices []int
	for i, item := range items {
		if item.Kind == cds.ProcessTool && resolveTool != nil {
			if tool := resolveTool(item); tool != nil && isTodoToolName(tool.Name) {
				todoIndices = append(todoIndices, i)
			}
		}
	}
	foldTodos := len(todoIndices) >= 2
	lastTodoIdx := -1
	if foldTodos {
		lastTodoIdx = todoIndices[len(todoIndices)-1]
	}

	for i, item := range items {
		c.Key(fmt.Sprintf("%s:%d:%d:%d:%d", groupKey, i, item.Kind, item.MsgIndex, item.ToolIndex))
		switch item.Kind {
		case cds.ProcessThinking:
			if renderThinking != nil {
				renderThinking(item)
			}
		case cds.ProcessText:
			if renderText != nil {
				renderText(item)
			}
		case cds.ProcessTool:
			if resolveTool == nil {
				continue
			}
			tool := resolveTool(item)
			if tool == nil {
				continue
			}
			if foldTodos && isTodoToolName(tool.Name) {
				if i != lastTodoIdx {
					continue
				}
				a.renderCollapsedTodoUpdatesGroup(c, pal, groupKey, items, todoIndices, resolveTool)
				continue
			}
			a.renderBotToolRow(c, pal, tool)
		}
	}
}

func (a *App) renderCollapsedTodoUpdatesGroup(
	c *ui.Context,
	pal cds.Palette,
	groupKey string,
	items []cds.ProcessItem,
	todoIndices []int,
	resolveTool func(cds.ProcessItem) *botToolCall,
) {
	latest := resolveTool(items[todoIndices[len(todoIndices)-1]])
	summary := fmt.Sprintf("共 %d 次更新", len(todoIndices))
	if latestSummary := summarizeToolCall(latest); latestSummary != "" {
		summary = fmt.Sprintf("共 %d 次更新 · %s", len(todoIndices), latestSummary)
	}
	status := "success"
	if latest != nil {
		status = mapToolStatusForCDS(latest.Status)
	}
	col := ui.Column(c).FillWidth().Gap(cds.Space1)
	open := ui.Local(col, "todo-group:"+groupKey, func() bool { return false })
	col.Children(func() {
		row := cds.ToolRowCollapsible(c, pal, "todo", status, summary, true, *open)
		row.Label("任务清单更新记录")
		if row.Clicked() {
			*open = !*open
		}
		if *open {
			ui.Box(c).FillWidth().Padding(0, 0, 0, cds.Space2).Children(func() {
				ui.Column(c).
					FillWidth().
					MinWidth(0).
					Gap(2).
					Padding(0, 0, 0, cds.Space2).
					BorderWidth(0, 0, 0, 1.5).
					BorderColor(pal.Border).
					Children(func() {
						for ti, idx := range todoIndices {
							c.Key("todo-step:" + strconv.Itoa(ti))
							if step := resolveTool(items[idx]); step != nil {
								a.renderBotToolRow(c, pal, step)
							}
						}
					})
			})
		}
	})
}

type toolArgKV struct {
	Label string
	Value string
}

var toolArgDisplayOrder = []struct {
	Key   string
	Label string
}{
	{"command", "命令"},
	{"cmd", "命令"},
	{"path", "路径"},
	{"file", "文件"},
	{"source", "来源"},
	{"from", "来源"},
	{"destination", "目标"},
	{"target", "目标"},
	{"to", "目标"},
	{"pattern", "匹配"},
	{"glob", "匹配"},
	{"query", "查询"},
	{"keyword", "关键词"},
	{"url", "链接"},
	{"dir", "目录"},
	{"id", "编号"},
	{"title", "标题"},
}

func parseStructuredToolArgs(raw string) ([]toolArgKV, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil || len(m) == 0 {
		return nil, false
	}
	formatVal := func(v any) string {
		switch tv := v.(type) {
		case string:
			return strings.TrimSpace(tv)
		case float64:
			if tv == float64(int64(tv)) {
				return strconv.FormatInt(int64(tv), 10)
			}
			return strconv.FormatFloat(tv, 'f', -1, 64)
		case bool:
			if tv {
				return "true"
			}
			return "false"
		default:
			if b, err := json.Marshal(tv); err == nil {
				return string(b)
			}
			return fmt.Sprint(tv)
		}
	}

	seen := make(map[string]bool, len(m))
	out := make([]toolArgKV, 0, len(m))
	for _, spec := range toolArgDisplayOrder {
		if val, ok := m[spec.Key]; ok {
			seen[spec.Key] = true
			if s := formatVal(val); s != "" {
				out = append(out, toolArgKV{Label: spec.Label, Value: s})
			}
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		if s := formatVal(m[k]); s != "" {
			out = append(out, toolArgKV{Label: k, Value: s})
		}
	}
	return out, len(out) > 0
}

func (a *App) renderBotToolRow(c *ui.Context, pal cds.Palette, tool *botToolCall) {
	statusStr := mapToolStatusForCDS(tool.Status)
	summary := summarizeToolCall(tool)
	todoEntries := parseTodoToolEntries(tool)
	hasDetails := tool.Args != "" || tool.Output != "" || tool.Error != "" || len(todoEntries) > 0

	col := ui.Column(c).FillWidth().Gap(cds.Space1)
	expanded := ui.Local(col, "details:"+tool.ID, func() bool { return false })
	col.Children(func() {
		row := cds.ToolRowCollapsible(c, pal, tool.Name, statusStr, summary, hasDetails, *expanded)
		a.toolMenu(c, row, tool.Args, tool.Output, tool.Error)
		if hasDetails && row.Clicked() {
			*expanded = !*expanded
		}
		if hasDetails && *expanded {
			if isTodoToolName(tool.Name) && len(todoEntries) > 0 {
				renderTodoToolChecklist(c, pal, todoEntries)
				return
			}
			kvs, hasStructuredArgs := parseStructuredToolArgs(tool.Args)
			renderBody := func() {
				if hasStructuredArgs {
					ui.Column(c).FillWidth().Gap(4).Children(func() {
						for i, kv := range kvs {
							c.Key(fmt.Sprintf("kv-%d-%s", i, kv.Label))
							ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(8).Children(func() {
								ui.Text(c, kv.Label).
									Font(cds.FontSans).
									FontSize(cds.TextMicro).
									FontWeight(500).
									TextColor(pal.TextMuted).
									MinWidth(44).
									Shrink(0).
									SingleLine()
								ui.Text(c, kv.Value).
									Font(cds.FontMono).
									FontSize(cds.TextMicro).
									LineHeight(cds.LineHeightUI).
									TextColor(pal.TextPrimary).
									Grow(1).
									MinWidth(0).
									Selectable()
							})
						}
					})
				} else if strings.TrimSpace(tool.Args) != "" {
					ui.Text(c, strings.TrimSpace(tool.Args)).
						Font(cds.FontMono).
						FontSize(cds.TextMicro).
						LineHeight(cds.LineHeightCode).
						TextColor(pal.TextSecondary).
						Selectable()
				}
				if strings.TrimSpace(tool.Output) != "" {
					if hasStructuredArgs || strings.TrimSpace(tool.Args) != "" {
						cds.Divider(c, pal)
					}
					ui.Text(c, strings.TrimSpace(tool.Output)).
						Font(cds.FontMono).
						FontSize(cds.TextMicro).
						LineHeight(cds.LineHeightCode).
						TextColor(pal.TextSecondary).
						Selectable()
				}
				if strings.TrimSpace(tool.Error) != "" {
					if hasStructuredArgs || strings.TrimSpace(tool.Args) != "" || strings.TrimSpace(tool.Output) != "" {
						cds.Divider(c, pal)
					}
					ui.Text(c, "错误："+strings.TrimSpace(tool.Error)).
						Font(cds.FontMono).
						FontSize(cds.TextMicro).
						LineHeight(cds.LineHeightCode).
						TextColor(pal.Danger).
						Selectable()
				}
			}

			totalChars := len(tool.Args) + len(tool.Output) + len(tool.Error)
			totalLines := strings.Count(tool.Output, "\n") + strings.Count(tool.Error, "\n") + len(kvs)
			if totalChars > 600 || totalLines > 12 {
				ui.Scroll(c).
					FillWidth().
					MaxHeight(260).
					Padding(cds.Space2, cds.Space3).
					Gap(cds.Space2).
					Radius(cds.RadiusPanel).
					Background(pal.Surface0).
					Border(1, pal.Border).
					Transition(cds.EnterAccordion(c)).
					Children(renderBody)
			} else {
				ui.Column(c).
					FillWidth().
					Padding(cds.Space2, cds.Space3).
					Gap(cds.Space2).
					Radius(cds.RadiusPanel).
					Background(pal.Surface0).
					Border(1, pal.Border).
					Transition(cds.EnterAccordion(c)).
					Children(renderBody)
			}
		}
	})
}
