package nativeui

import (
	"github.com/egoist/mygo/ui"
	"sort"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/events"
	"time"
	"unicode/utf8"
)

func hasPendingCodeApprovals(items []*codeChatItem) bool {
	for _, it := range items {
		if it != nil && it.kind == codeItemApproval && it.approval != nil && it.approval.State == cds.ApprovalPending {
			return true
		}
	}
	return false
}

// resolveCodeTurnStatus derives the live streaming status strip rendered by
// cds.TurnStatusRow for ADE turns.
func (a *App) resolveCodeTurnStatus(sess *codeSession, items []*codeChatItem, toolCount int) cds.TurnStatus {
	if sess == nil {
		return cds.TurnStatus{Phase: cds.TurnPhaseWaiting}
	}
	if (sess.running || sess.starting) && sess.turnStartedAt.IsZero() {
		sess.turnStartedAt = time.Now()
	}
	var elapsed time.Duration
	if !sess.turnStartedAt.IsZero() {
		elapsed = time.Since(sess.turnStartedAt)
	}
	steps := toolCount
	toolItems := 0
	for _, it := range items {
		if it != nil && it.kind == codeItemTool {
			toolItems++
		}
	}
	if toolItems > steps {
		steps = toolItems
	}

	if sess.starting && !sess.running {
		return cds.TurnStatus{
			Phase:     cds.TurnPhaseStarting,
			Label:     "正在启动…",
			StepCount: steps,
			Elapsed:   elapsed,
		}
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it == nil || it.kind != codeItemTool {
			continue
		}
		if it.toolStatus == string(events.ToolStatusRunning) || it.toolStatus == string(events.ToolStatusPending) {
			action, _ := cds.ToolActionMeta(it.toolName)
			label := "正在执行工具…"
			if action != "" && action != "工具调用" {
				label = "正在" + action + "…"
			}
			return cds.TurnStatus{
				Phase:     cds.TurnPhaseTool,
				Label:     label,
				Detail:    summarizeToolArgs(it.toolTitle, it.toolArgs, it.toolError),
				StepCount: steps,
				Elapsed:   elapsed,
			}
		}
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it == nil || it.kind != codeItemAssistant {
			continue
		}
		if it.thinkingStreaming || (cds.TrimMarkdown(it.thinking) != "" && cds.TrimMarkdown(it.text) == "") {
			return cds.TurnStatus{
				Phase:     cds.TurnPhaseThinking,
				Label:     "正在思考…",
				Detail:    lastNonEmptyLinePreview(it.thinking, 56),
				StepCount: steps,
				Elapsed:   elapsed,
			}
		}
		if cds.TrimMarkdown(it.text) != "" && !it.done {
			return cds.TurnStatus{
				Phase:     cds.TurnPhaseResponding,
				Label:     "正在生成回复…",
				StepCount: steps,
				Elapsed:   elapsed,
			}
		}
		break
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
		Phase:     cds.TurnPhaseWaiting,
		Label:     "正在等待响应…",
		StepCount: steps,
		Elapsed:   elapsed,
	}
}

func (a *App) codeConversationPane(c *ui.Context, pal cds.Palette) {
	task := a.activeCodeTask()
	var sess *codeSession
	if task != nil {
		sess = a.ensureCodeSession(task.TabID)
	}
	a.codeConversationPaneForSession(c, pal, task, sess, true)
}

func (a *App) codeConversationPaneForSession(c *ui.Context, pal cds.Palette, task *codeTask, sess *codeSession, isActivePane bool) {
	col := ui.Column(c).
		Fill().
		MinWidth(0).
		Background(pal.SheetBg).
		Label("代码对话区")
	col.Children(func() {
		if a.code.loadingWorkspace {
			ui.Text(c, "正在加载工作区…").TextColor(pal.TextMuted)
			return
		}
		if a.code.activeProject == "" && task == nil {
			ui.Column(c).FillWidth().Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(cds.PagePadding).Gap(cds.Space3).Label("空项目入口").Children(func() {
				if cds.IconAction(c, pal, "folder-open", "打开项目", cds.ButtonPrimary, cds.ButtonLG).Clicked() {
					a.addCodeProject()
				}
				if len(a.code.projectRecords) > 0 {
					ui.Column(c).Width(360).Gap(cds.Space1).Children(func() {
						ui.Text(c, "最近项目").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextMuted)
						for _, p := range a.code.projectRecords {
							c.Key("recent-proj-" + p.ID)
							name := strings.TrimSpace(p.Name)
							if name == "" {
								name = a.projectDisplayName(p.RootPath)
							}
							short := shortDisplayPath(p.RootPath)
							label := name
							if short != "" && !strings.EqualFold(short, name) {
								label = name + " · " + short
							}
							if cds.ButtonSized(c, pal, label, cds.ButtonSecondary, cds.ButtonXS).FillWidth().Tooltip(p.RootPath).Clicked() {
								a.openCodeProjectPath(p.RootPath)
							}
						}
					})
				}
			})
			return
		}

		if task == nil {
			ui.Column(c).FillWidth().Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(cds.PagePadding).Gap(cds.Space3).Children(func() {
				if cds.IconAction(c, pal, "plus", "新建会话", cds.ButtonPrimary, cds.ButtonLG).Clicked() {
					a.openNewCodeTaskModal(a.code.activeProject)
				}
			})
			return
		}

		agentTabs := a.workspaceAgentTabs(task)
		if len(agentTabs) == 0 || sess == nil {
			a.reconcilePaneTree(task)
			pane := findPaneByID(task.paneRoot, task.activePaneID)
			if pane == nil {
				if leaves := collectPaneLeaves(task.paneRoot); len(leaves) > 0 {
					pane = leaves[0]
				}
			}
			a.renderPaneEmptyState(c, pal, task, pane, false)
			return
		}

		if eng, ok := a.codeSessionEngine(task, sess); ok {
			if reason := eng.ChatUIBlockedReason(); reason != "" {
				ui.Column(c).FillWidth().Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(cds.PagePadding).Gap(cds.Space3).Label("不支持对话界面说明").Children(func() {
					cds.IconView(c, "warning", 28, pal.Warning)
					a.chatColumn(c, func() {
						cds.EmptyState(c, pal, eng.Label+" 仅支持终端模式", reason)
					})
					if eng.SupportsTerminalCLI() {
						if cds.IconAction(c, pal, "terminal", "改用终端模式启动", cds.ButtonPrimary, cds.ButtonMD).Clicked() {
							a.createCLITerminalTabInPane(task, task.activePaneID, eng.ID, eng.Label+" 终端", acphost.CLILaunchOptions{})
						}
					}
				})
				return
			}
		}

		hasAvail := a.hasAnyAvailableEngine()
		if len(sess.items) == 0 && !sess.running && !sess.starting {
			ui.Column(c).FillWidth().Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(cds.PagePadding).Gap(cds.Space3).Children(func() {
				if !hasAvail && a.deps.ACP != nil && !a.code.enginesLoading {
					ui.Text(c, "未检测到可用引擎").FontSize(cds.TextFootnote).FontWeight(500).TextColor(pal.TextMuted)
					ui.Row(c).Gap(cds.Space2).Children(func() {
						if cds.IconButton(c, pal, "refresh", "刷新引擎", false).Clicked() {
							a.refreshCodeEngines(true)
						}
						if cds.IconButton(c, pal, "settings", "打开设置", false).Clicked() {
							a.openSettings()
						}
					})
				}
			})
		} else {
			a.renderCodeChatList(c, pal, sess)
			a.renderCodeRevertDialog(c, pal, sess)
			if len(sess.items) > 0 && !sess.list.AtEnd() {
				cds.JumpToLatest(c, pal, a.chatPadX(cds.Space4), func() { sess.list.ScrollToEnd() })
			}
		}

		if sess != nil && len(sess.plan) > 0 {
			a.renderBotPlanBar(c, pal, sess.plan, a.chatPadX(cds.Space4))
		}

		a.renderCodeComposerForPane(c, pal, task, sess, isActivePane)
	})
}

func (a *App) hasAnyAvailableEngine() bool {
	for _, e := range a.code.engines {
		if e.Available && a.isCodeEngineEnabled(e) {
			return true
		}
	}
	return false
}

func (a *App) renderCodeChatList(c *ui.Context, pal cds.Palette, sess *codeSession) {
	type codeRow struct {
		startIdx int
		items    []*codeChatItem
	}
	var rows []codeRow
	for start := 0; start < len(sess.items); {
		end := start + 1
		kind := sess.items[start].kind
		if kind != codeItemUser && kind != codeItemNotice {
			for end < len(sess.items) && sess.items[end].kind != codeItemUser && sess.items[end].kind != codeItemNotice {
				end++
			}
		}
		rows = append(rows, codeRow{startIdx: start, items: sess.items[start:end]})
		start = end
	}

	showTrailingStatus := (sess.running || sess.starting) &&
		(len(rows) == 0 || rows[len(rows)-1].items[0].kind == codeItemUser || rows[len(rows)-1].items[0].kind == codeItemNotice)
	rowCount := len(rows)
	if showTrailingStatus {
		rowCount++
	}

	sess.list.Key = func(row int) any {
		if row >= 0 && row < len(rows) {
			return rows[row].items[0].id
		}
		if showTrailingStatus && row == len(rows) {
			return "code-live-status"
		}
		return row
	}
	padX := a.chatPadX(cds.Space4)
	ui.List(c, &sess.list, rowCount, func(i int) {
		if showTrailingStatus && i == len(rows) {
			ui.Box(c).FillWidth().Padding(cds.Space2, padX).Children(func() {
				a.chatColumn(c, func() {
					cds.TurnStatusRow(c, pal, a.resolveCodeTurnStatus(sess, nil, 0))
				})
			})
			return
		}
		row := rows[i]
		it := row.items[0]
		isLastRow := i == len(rows)-1
		ui.Box(c).FillWidth().Padding(cds.Space2, padX).Children(func() {
			a.chatColumn(c, func() {
				switch it.kind {
				case codeItemUser:
					ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
						a.userBubbleWithAttachments(c, pal, it.text, it.attachments)
						ui.Row(c).FillWidth().Justify(ui.End).Gap(cds.Space1).Children(func() {
							if a.miniIconAction(c, pal, "undo", "回退到发送前", false).Disabled(sess.running || sess.starting).Clicked() {
								sess.revertItem = it.id
							}
							if a.miniIconAction(c, pal, "branch", "从此消息分叉", false).Disabled(sess.running || sess.starting).Clicked() {
								a.forkCodeHistory(sess, row.startIdx+1)
							}
							if a.miniIconAction(c, pal, "copy", "复制消息", false).Disabled(it.text == "").Clicked() {
								c.WriteClipboard(it.text)
								a.Notify("已复制到剪贴板")
							}
						})
					})
				case codeItemNotice:
					a.renderCodeNoticeItem(c, pal, it)
				default:
					a.renderCodeTurn(c, pal, sess, row.items, row.startIdx, isLastRow)
				}
			})
		})
	}).Grow(1).FillWidth().MinHeight(0)
}

func (a *App) renderCodeTurn(c *ui.Context, pal cds.Palette, sess *codeSession, items []*codeChatItem, rowStartIdx int, isLastRow bool) {
	var assistant *codeChatItem
	var process []cds.ProcessItem
	for i, it := range items {
		switch it.kind {
		case codeItemAssistant:
			if assistant == nil {
				assistant = it
			}
			process = append(process, cds.ProcessItem{Kind: cds.ProcessThinking, Text: it.thinking, MsgIndex: i, Streaming: it.thinkingStreaming})
		case codeItemTool:
			process = append(process, cds.ProcessItem{Kind: cds.ProcessTool, MsgIndex: i})
		}
	}
	process = cds.NormalizeProcessItems(process)
	thinkingCount, toolCount := 0, 0
	for _, item := range process {
		if item.Kind == cds.ProcessThinking {
			thinkingCount++
		} else {
			toolCount++
		}
	}
	key := items[0].id
	if assistant != nil {
		key = assistant.id
	}

	live := (sess.running || sess.starting) && isLastRow
	open := resolveProcessOpen(sess.processOpen, key, live)

	ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
		ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
			wasOpen := open
			cds.TurnProcess(c, pal, &open, thinkingCount, toolCount, live, func() {
				for _, item := range process {
					it := items[item.MsgIndex]
					c.Key(it.id)
					if item.Kind == cds.ProcessThinking {
						a.thinkingBlock(c, pal, &it.thinkingOpen, item.Streaming, item.Text)
					} else {
						a.renderCodeToolItem(c, pal, it)
					}
				}
			})
			if open != wasOpen {
				if sess.processOpen == nil {
					sess.processOpen = make(map[uint64]bool)
				}
				sess.processOpen[key] = open
			}
			for _, it := range items {
				if it.kind == codeItemApproval {
					a.renderCodeApprovalItem(c, pal, it)
				}
			}
			for _, part := range items {
				if part.kind == codeItemAssistant {
					a.renderCodeAssistantBody(c, pal, part)
				}
			}
			if live && !hasPendingCodeApprovals(items) {
				cds.TurnStatusRow(c, pal, a.resolveCodeTurnStatus(sess, items, toolCount))
			}
		}).ContextMenu(func(m *ui.Menu) {
			if assistant != nil && assistant.text != "" {
				a.messageMenu(c, m, assistant.text)
			}
		})
		stopReason := ""
		copyText := ""
		if assistant != nil {
			stopReason = assistant.stopReason
			if assistant.done {
				copyText = assistant.text
			}
		}
		canRecover := !sess.running && !sess.starting
		if stopReason == "" && isLastRow && canRecover {
			stopReason = sess.stopReason
		}
		a.renderTurnFooter(
			c,
			pal,
			stopReason,
			canRecover,
			copyText,
			canRecover,
			func() { a.sendCodeMessage(continueTruncatedPrompt) },
			func() {
				if prompt := nearestPrecedingCodeUserPrompt(sess.items, rowStartIdx); prompt != "" {
					a.sendCodeMessage(prompt)
				} else {
					a.Notify("未找到可重试的用户消息")
				}
			},
			func() { a.forkCodeHistory(sess, rowStartIdx+len(items)) },
		)
	})
}

func nearestPrecedingCodeUserPrompt(items []*codeChatItem, beforeIdx int) string {
	if beforeIdx > len(items) {
		beforeIdx = len(items)
	}
	for i := beforeIdx - 1; i >= 0; i-- {
		if items[i] != nil && items[i].kind == codeItemUser {
			if text := strings.TrimSpace(items[i].text); text != "" {
				return text
			}
		}
	}
	return ""
}

func (a *App) renderCodeAssistantBody(c *ui.Context, pal cds.Palette, it *codeChatItem) {
	if text := cds.TrimMarkdown(it.text); text != "" {
		a.chatMarkdown(c, pal, text, !it.done)
	}
}

func (a *App) renderCodeToolItem(c *ui.Context, pal cds.Palette, it *codeChatItem) {
	name := it.toolName
	if name == "" {
		name = "工具调用"
	}
	summary := summarizeToolArgs(it.toolTitle, it.toolArgs, it.toolError)
	hasDetail := it.toolArgs != "" || it.toolOutput != "" || it.toolError != "" || it.toolDiff != ""

	ui.Column(c).FillWidth().Gap(2).Children(func() {
		row := cds.ToolRowCollapsible(c, pal, name, it.toolStatus, summary, hasDetail, it.toolExpanded)
		a.toolMenu(c, row, it.toolArgs, it.toolOutput, it.toolError)
		if hasDetail && row.Clicked() {
			it.toolExpanded = !it.toolExpanded
		}
		if hasDetail && it.toolExpanded {
			cds.Panel(c, pal, cds.RadiusBtn).FillWidth().Padding(cds.Space2, cds.Space3).Gap(cds.Space1).Children(func() {
				if it.toolArgs != "" {
					ui.Text(c, "参数：").FontSize(cds.TextMicro).FontWeight(600).TextColor(pal.TextMuted)
					ui.Scroll(c).FillWidth().MaxHeight(220).MinWidth(0).Children(func() {
						ui.Text(c, it.toolArgs).Font(cds.FontMono).FontSize(cds.TextCaption).LineHeight(cds.LineHeightCode).TextColor(pal.TextSecondary).FillWidth().MinWidth(0).Selectable()
					})
				}
				if it.toolOutput != "" {
					ui.Text(c, "输出：").FontSize(cds.TextMicro).FontWeight(600).TextColor(pal.TextMuted)
					ui.Scroll(c).FillWidth().MaxHeight(220).MinWidth(0).Children(func() {
						ui.Text(c, it.toolOutput).Font(cds.FontMono).FontSize(cds.TextCaption).LineHeight(cds.LineHeightCode).TextColor(pal.TextSecondary).FillWidth().MinWidth(0).Selectable()
					})
				}
				if it.toolError != "" {
					ui.Scroll(c).FillWidth().MaxHeight(220).MinWidth(0).Children(func() {
						ui.Text(c, "错误："+it.toolError).FontSize(cds.TextCaption).TextColor(pal.Danger).FillWidth().MinWidth(0).Selectable()
					})
				}
				if it.toolDiff != "" {
					ui.Text(c, "变更：").FontSize(cds.TextMicro).FontWeight(600).TextColor(pal.TextMuted)
					ui.Scroll(c).FillWidth().MaxHeight(220).MinWidth(0).Children(func() {
						ui.Text(c, it.toolDiff).Font(cds.FontMono).FontSize(cds.TextCaption).LineHeight(cds.LineHeightCode).TextColor(pal.TextSecondary).FillWidth().MinWidth(0).Selectable()
					})
				}
			})
		}
	})
}

func (a *App) renderCodeApprovalItem(c *ui.Context, pal cds.Palette, it *codeChatItem) {
	ap := it.approval
	if ap == nil {
		return
	}
	var opts []cds.ApprovalOption
	if len(ap.Options) > 0 {
		opts = make([]cds.ApprovalOption, len(ap.Options))
		for i, o := range ap.Options {
			opts[i] = cds.ApprovalOption{
				ID:    o.ID,
				Kind:  string(o.Kind),
				Label: o.Label,
			}
		}
	}
	cds.ApprovalCardWithOptions(c, pal, ap.Title, ap.ToolName, ap.ArgsJSON, ap.State, opts, func(decision string) {
		a.resolveCodeApproval(ap, decision)
	})
}

func isACPAuthNotice(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "authentication required") || strings.Contains(lower, "auth_required")
}

func (a *App) renderCodeNoticeItem(c *ui.Context, pal cds.Palette, it *codeChatItem) {
	msg := it.text
	isAuth := isACPAuthNotice(msg)
	if isAuth {
		msg = "引擎认证未就绪，请确认账号已登录（如 Antigravity 可执行 agy acp --login）后重试。"
	}
	cds.SurfaceCard(c, pal, cds.RadiusPanel).
		FillWidth().
		Padding(cds.Space2, cds.Space3).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(cds.Space2).Children(func() {
				ui.Box(c).Padding(2, 0, 0, 0).Shrink(0).Children(func() {
					cds.IconView(c, "warning", cds.IconSizeSM, pal.Warning)
				})
				ui.Scroll(c).Grow(1).MinWidth(0).MaxHeight(160).Children(func() {
					ui.Text(c, msg).
						FontSize(cds.TextCaption).
						LineHeight(cds.LineHeightBody).
						TextColor(pal.TextSecondary).
						FillWidth().
						MinWidth(0).
						Selectable()
				})
				if isAuth {
					task := a.activeCodeTask()
					if task != nil {
						if eng, ok := a.codeActiveEngine(task); ok && eng.Kind == "acp" {
							sess := a.code.sessions[task.TabID]
							busy := sess != nil && (sess.starting || sess.running)
							if cds.IconButtonSized(c, pal, "refresh", "重试会话", cds.ButtonHeightXS, false).Shrink(0).Disabled(busy).Clicked() {
								a.startCodeACPSession(task, eng)
							}
						}
					}
				}
			})
		})
}

func matchCodeSlashCommands(draft string, cmds []codeSlashCommand) ([]codeSlashCommand, bool) {
	if len(cmds) == 0 || !strings.HasPrefix(draft, "/") || strings.ContainsAny(draft, "\r\n") {
		return nil, false
	}
	rest := draft[1:]
	if strings.ContainsAny(rest, " \t") {
		return nil, false
	}
	query := strings.ToLower(strings.TrimSpace(rest))
	var prefixMatches []codeSlashCommand
	var otherMatches []codeSlashCommand
	for _, cmd := range cmds {
		name := strings.TrimSpace(cmd.Name)
		if name == "" {
			continue
		}
		lowerName := strings.ToLower(name)
		lowerDesc := strings.ToLower(cmd.Description)
		switch {
		case query == "" || strings.HasPrefix(lowerName, query):
			prefixMatches = append(prefixMatches, cmd)
		case strings.Contains(lowerName, query) || strings.Contains(lowerDesc, query):
			otherMatches = append(otherMatches, cmd)
		}
	}
	sort.SliceStable(prefixMatches, func(i, j int) bool {
		return strings.ToLower(prefixMatches[i].Name) < strings.ToLower(prefixMatches[j].Name)
	})
	matches := append(prefixMatches, otherMatches...)
	return matches, len(matches) > 0
}

// renderCodeSlashPopover floats the slash-command list above the composer
// input. It is an overlay, so it never changes the composer's element tree
// (an inline sibling used to shift the input's identity and drop its focus);
// rows keep focus in the input so Up/Down/Tab/Enter/Esc keep working, and the
// chosen row is scrolled into view when the keyboard or the query moves it.
func (a *App) renderCodeSlashPopover(c *ui.Context, pal cds.Palette, sess *codeSession, input, card ui.Element, matches []codeSlashCommand) {
	width := card.Bounds().W
	if width <= 0 {
		width = max(input.Bounds().W, 280)
	}
	open := true
	ui.PopoverBase(c, input, &open, func(panel ui.Element) {
		panel.AttachTo(input, ui.AnchorTopStart, ui.AnchorBottomStart).
			Margin(6, 0).
			Width(width).
			Padding(cds.Space1).
			Radius(cds.RadiusCard).
			Background(pal.Surface3).
			Border(1, pal.BorderStrong).
			Shadow(0, 8, 24, 0, pal.ShadowLG).
			Clip().
			Label("斜杠命令菜单")
		ui.Scroll(c).
			FillWidth().
			MaxHeight(212).
			Gap(2).
			Children(func() {
				revealed := false
				for idx, cmd := range matches {
					c.Key("slash-cmd-" + cmd.Name)
					active := idx == sess.slashMenuIdx
					row := ui.ButtonBase(c).
						FillWidth().
						Padding(7, 10).
						Radius(cds.RadiusBtnSM).
						Justify(ui.SpaceBetween).
						AlignItems(ui.Center).
						Gap(cds.Space2).
						KeepFocus().
						Label("/" + cmd.Name)
					rowBg := ui.Transparent
					switch {
					case row.Pressed():
						rowBg = pal.SurfacePressed
					case active:
						rowBg = pal.BrandSubtle
					case row.Hovered():
						rowBg = pal.SurfaceHover
					}
					row.Background(rowBg).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Grow(1).MinWidth(0).Children(func() {
							ui.Text(c, "/"+cmd.Name).
								Font(cds.FontMono).
								FontSize(cds.TextCaption).
								FontWeight(600).
								TextColor(pal.Brand).
								SingleLine()
							if cmd.Input != nil && strings.TrimSpace(cmd.Input.Hint) != "" {
								ui.Text(c, cmd.Input.Hint).
									FontSize(cds.TextMicro).
									TextColor(pal.TextMuted).
									SingleLine()
							}
							if desc := strings.TrimSpace(cmd.Description); desc != "" {
								ui.Text(c, desc).
									FontSize(cds.TextCaption).
									TextColor(pal.TextSecondary).
									SingleLine().
									MinWidth(0).
									Grow(1)
							}
						})
					})
					if active && sess.slashReveal {
						row.ScrollIntoView()
						revealed = true
					}
					if row.Clicked() {
						a.applyCodeSlashSelection(sess, cmd)
						a.quoteFocus = &sess.draft // refocus the input with the caret at the end
						c.Invalidate()
					}
				}
				if revealed {
					sess.slashReveal = false
				}
			})
	})
	if !open {
		sess.slashMenuDismissedDraft = sess.draft
	}
}

func (a *App) syncCodeDraft(sess *codeSession, next string) {
	if sess == nil {
		return
	}
	sess.draft = next
	if a.code.drafts == nil {
		a.code.drafts = make(map[string]string)
	}
	a.code.drafts[sess.tabID] = next
	if a.code.draftTab == sess.tabID {
		a.code.draft = next
	}
}

func (a *App) applyCodeSlashSelection(sess *codeSession, cmd codeSlashCommand) string {
	next := "/" + cmd.Name + " "
	a.syncCodeDraft(sess, next)
	sess.slashMenuIdx = 0
	sess.slashMenuDismissedDraft = ""
	return next
}

func (a *App) renderCodeComposer(c *ui.Context, pal cds.Palette, task *codeTask, sess *codeSession) {
	a.renderCodeComposerForPane(c, pal, task, sess, true)
}

func (a *App) renderCodeComposerForPane(c *ui.Context, pal cds.Palette, task *codeTask, sess *codeSession, isActivePane bool) {
	isStreaming := sess != nil && (sess.running || sess.starting)
	if a.code.drafts == nil {
		a.code.drafts = make(map[string]string)
	}

	// Each split pane owns its own session draft directly (&sess.draft) so pointer
	// identity never shifts when focusing between panes. Sync a.code.draft for the
	// active pane so keyboard shortcuts and tests reading a.code.draft stay consistent.
	if isActivePane {
		if a.code.draftTab != sess.tabID {
			a.code.draftTab = sess.tabID
			if sess.draft == "" {
				if saved, ok := a.code.drafts[sess.tabID]; ok && saved != "" {
					sess.draft = saved
				} else if a.code.draft != "" && len(a.code.drafts) == 0 {
					sess.draft = a.code.draft
				}
			}
			a.code.draft = sess.draft
			a.quoteFocus = &sess.draft
		} else if a.code.draft != sess.draft {
			// External caller (e.g. test or command) mutated a.code.draft.
			sess.draft = a.code.draft
		}
	} else if sess.draft == "" {
		if saved, ok := a.code.drafts[sess.tabID]; ok && saved != "" {
			sess.draft = saved
		}
	}
	draftPtr := &sess.draft

	activateSessionPane := func() {
		if task.TabID != sess.tabID {
			if owner := findPaneOwningTab(task.paneRoot, sess.tabID); owner != nil {
				owner.ActiveTabID = sess.tabID
				task.activePaneID = owner.ID
			}
			task.ActiveTermTabID = ""
			task.ActiveSessionID = sess.tabID
			task.TabID = sess.tabID
		}
	}

	if sess.launchPrompt != "" && sess.liveCapabilities && !sess.applyingChoices && len(sess.pendingChoices) == 0 && sess.lastError == "" {
		prompt := sess.launchPrompt
		sess.launchPrompt = ""
		if !a.sendCodeInputForSession(task, sess, prompt, &sess.attachments) {
			*draftPtr = prompt
		}
	}
	canSend := (strings.TrimSpace(*draftPtr) != "" || len(sess.attachments.Files) != 0 || len(sess.quotes) > 0) && !isStreaming

	if sess.slashMenuDismissedDraft != "" && *draftPtr != sess.slashMenuDismissedDraft {
		sess.slashMenuDismissedDraft = ""
	}
	var slashMatches []codeSlashCommand
	slashOpen := false
	if *draftPtr != sess.slashMenuDismissedDraft {
		slashMatches, slashOpen = matchCodeSlashCommands(*draftPtr, sess.availableCommands)
	}
	if slashOpen {
		if *draftPtr != sess.slashLastQuery {
			sess.slashLastQuery = *draftPtr
			sess.slashMenuIdx = 0
			sess.slashReveal = true
		} else if sess.slashMenuIdx < 0 || sess.slashMenuIdx >= len(slashMatches) {
			sess.slashMenuIdx = 0
		}
	} else {
		sess.slashMenuIdx = 0
		sess.slashLastQuery = ""
	}

	ui.Box(c).
		FillWidth().
		Shrink(0).
		Padding(cds.Space2, a.chatPadX(cds.Space4), cds.Space3, a.chatPadX(cds.Space4)).
		Children(func() {
			a.chatColumn(c, func() {

				c.Key("code-composer:" + sess.tabID)
				var input ui.Element
				var showSlash bool
				card := cds.ComposerCard(c, pal, cds.RadiusComposer, func() ui.Element {
					sess.quotes.render(c, pal)
					cds.ComposerAttachmentBar(c, pal, &sess.attachments)
					services := c.Services()
					input = cds.ComposerInput(c, pal, draftPtr, "输入指令或问题…")
					cds.ApplyComposerSlashHighlight(input, pal, *draftPtr)
					if isActivePane {
						input = a.bindCodeComposer(input)
					}
					a.focusQuotedDraft(input, draftPtr)
					input.OnPaste(func(string) bool { return sess.attachments.AcceptClipboardImage(services, a.sessionStateRoot()) })
					composing := input.Composing()
					showSlash = slashOpen && (isActivePane || input.Focused()) && !composing && len(slashMatches) > 0
					if showSlash {
						input.OnShortcut(0, ui.KeyEscape, func() {
							sess.slashMenuDismissedDraft = *draftPtr
							c.Invalidate()
						})
					}
					input.OnTextKey(func(k ui.TextKey) bool {
						if composing {
							return false
						}
						choices, open := slashMatches, showSlash
						if cur := k.Text(); cur != *draftPtr {
							choices, open = matchCodeSlashCommands(cur, sess.availableCommands)
							if cur == sess.slashMenuDismissedDraft {
								open = false
							}
							sess.slashMenuIdx = 0
							sess.slashReveal = true
						}
						if open && len(choices) > 0 && k.Mods == 0 {
							n := len(choices)
							idx := min(max(sess.slashMenuIdx, 0), n-1)
							switch k.Key {
							case ui.KeyUp:
								sess.slashMenuIdx = (idx - 1 + n) % n
								sess.slashReveal = true
								c.Invalidate()
								return true
							case ui.KeyDown:
								sess.slashMenuIdx = (idx + 1) % n
								sess.slashReveal = true
								c.Invalidate()
								return true
							case ui.KeyTab, ui.KeyEnter:
								next := a.applyCodeSlashSelection(sess, choices[idx])
								k.SetText(next)
								end := utf8.RuneCountInString(next)
								k.SetSelection(end, end)
								c.Invalidate()
								return true
							}
						}
						if k.Key != ui.KeyEnter || k.Mods != 0 {
							return false
						}
						if isStreaming {
							return true
						}
						activateSessionPane()
						msg := strings.TrimSpace(k.Text())
						if a.sendCodeInputForSession(task, sess, sess.quotes.message(msg), &sess.attachments) {
							sess.quotes = nil
							a.syncCodeDraft(sess, "")
							k.SetText("")
						}
						return true
					})

					cds.ComposerFooter(c, pal,
						func() {
							cds.ComposerPickAttachment(c, pal, &sess.attachments, a.deps.PickFiles)
							if modes, canSet := codeEffectiveModes(sess); canSet && modes != nil {
								curMode := modes.CurrentModeID
								if curMode == "" && len(modes.AvailableModes) > 0 {
									curMode = modes.AvailableModes[0].ID
								}
								curName := ""
								curDesc := ""
								for _, m := range modes.AvailableModes {
									if m.ID == curMode {
										curName = m.Name
										curDesc = strings.TrimSpace(m.Description)
										break
									}
								}
								fg, bg, border, curLabel := permissionModeStyle(curMode, curName, pal)
								busyMode := sess != nil && (sess.applyingChoices || sess.running)
								modeTip := curLabel
								if curDesc != "" {
									modeTip += "\n" + curDesc
								}
								modeBtn := ui.ButtonBase(c).
									Height(cds.ButtonHeightSM).
									Padding(0, 8).
									Radius(cds.RadiusBtnSM).
									AlignItems(ui.Center).
									Gap(4).
									Shrink(0).
									Disabled(busyMode).
									Label("模式：" + curLabel).
									Tooltip(modeTip)
								modeOpen := ui.Local(modeBtn, "modeOpen", func() bool { return false })
								if !busyMode {
									if modeBtn.Pressed() {
										bg = pal.SurfacePressed
									} else if modeBtn.Hovered() || *modeOpen {
										bg = pal.SurfaceHover
									}
								}
								if busyMode {
									fg = fg.Alpha(0.55)
									*modeOpen = false
								}
								modeBtn.Background(bg).Border(1, border).Children(func() {
									ui.Text(c, curLabel).
										FontSize(cds.TextCaption).
										FontWeight(500).
										TextColor(fg).
										SingleLine()
									cds.IconView(c, "chevron-down", cds.IconSizeXS, fg.Alpha(0.75))
								})
								if !busyMode && modeBtn.Clicked() {
									*modeOpen = !*modeOpen
								}
								if *modeOpen {
									ui.PopoverBase(c, modeBtn, modeOpen, func(panel ui.Element) {
										panel.MinWidth(200).
											MaxWidth(280).
											MaxHeight(320).
											Margin(4, 0, 4, 0).
											Radius(12).
											Background(pal.Surface3).
											Border(1, pal.BorderStrong).
											Shadow(0, 12, 32, 0, pal.ShadowLG).
											Transition(cds.EnterPop(c)).
											Clip().
											Label("模式")
										ui.Scroll(c).FillWidth().Grow(1).MinHeight(0).Padding(cds.Space1).Gap(2).Children(func() {
											for _, mode := range modes.AvailableModes {
												m := mode
												lbl := formatModeDisplayLabel(m.ID, m.Name)
												selected := m.ID == curMode
												c.Key("code-mode-" + m.ID)
												item := ui.ButtonBase(c).
													FillWidth().
													Padding(7, 10).
													Radius(cds.RadiusBtnSM).
													Justify(ui.SpaceBetween).
													AlignItems(ui.Center).
													Gap(cds.Space2).
													Label(lbl).
													Tooltip(strings.TrimSpace(m.Description)).
													Checked(selected)
												itemBg := ui.Transparent
												switch {
												case item.Pressed():
													itemBg = pal.SurfacePressed
												case item.Hovered():
													itemBg = pal.SurfaceHover
												case selected:
													itemBg = pal.BrandSubtle
												}
												item.Background(itemBg)
												w := 400
												if selected {
													w = 600
												}
												item.Children(func() {
													ui.Text(c, lbl).FontSize(cds.TextFootnote).FontWeight(w).TextColor(pal.TextPrimary).SingleLine().Grow(1).MinWidth(0)
													if selected {
														cds.IconView(c, "check", cds.IconSizeSM, pal.Brand)
													}
												})
												if item.Clicked() {
													*modeOpen = false
													if m.ID != curMode {
														a.queueCodeSettings(sess, codeConfigSelection{kind: "mode", value: m.ID})
													}
												}
											}
										})
									})
								}
							}
							if eng, ok := a.codeSessionEngine(task, sess); ok && sess != nil && sess.lastError != "" {
								a.renderACPPowerButton(c, pal, task, sess, eng)
							}
						},
						func() {
							a.codeComposerControlsForSession(c, pal, task, sess)
							cds.ComposerActions(c, pal, isStreaming, canSend,
								func() {
									activateSessionPane()
									if a.sendCodeInputForSession(task, sess, sess.quotes.message(*draftPtr), &sess.attachments) {
										sess.quotes = nil
										*draftPtr = ""
										a.code.drafts[sess.tabID] = ""
										if a.code.draftTab == sess.tabID {
											a.code.draft = ""
										}
									}
								},
								func() {
									a.stopCodeSession(sess.tabID)
								},
							)
						},
					)
					return input
				})
				a.code.drafts[sess.tabID] = sess.draft
				if isActivePane {
					a.code.draft = sess.draft
					a.code.slashMenuIdx = sess.slashMenuIdx
					a.code.slashMenuDismissedDraft = sess.slashMenuDismissedDraft
					a.code.slashLastQuery = sess.slashLastQuery
					a.code.slashReveal = sess.slashReveal
				}
				if showSlash {
					a.renderCodeSlashPopover(c, pal, sess, input, card, slashMatches)
				}
				sess.attachments.AcceptDrop(card)
			})
		})
}

func isThinkingEffortModeID(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "off", "none", "disabled", "minimal", "low", "med", "medium", "high", "xhigh", "extra_high", "extra-high", "max", "ultra":
		return true
	default:
		return false
	}
}

func isThinkingModesList(modes *events.ACPModes, sess *codeSession) bool {
	if modes == nil || len(modes.AvailableModes) == 0 {
		return false
	}
	thoughtVals := make(map[string]bool)
	if opt := codeACPThoughtLevelOption(sess); opt != nil {
		for _, ch := range parseACPConfigChoices(opt.Options) {
			if v := strings.ToLower(strings.TrimSpace(ch.Value)); v != "" {
				thoughtVals[v] = true
			}
		}
	}
	allThinkingNamed := true
	allThoughtVals := len(thoughtVals) > 0
	allEffortTokens := true
	for _, m := range modes.AvailableModes {
		id := strings.ToLower(strings.TrimSpace(m.ID))
		name := strings.ToLower(strings.TrimSpace(m.Name))
		if !strings.HasPrefix(name, "thinking:") && !strings.HasPrefix(name, "thought:") {
			allThinkingNamed = false
		}
		if !thoughtVals[id] {
			allThoughtVals = false
		}
		if !isThinkingEffortModeID(id) {
			allEffortTokens = false
		}
	}
	return allThinkingNamed || allThoughtVals || allEffortTokens
}

func filterEngineModes(engineID string, modes *events.ACPModes) *events.ACPModes {
	if modes == nil {
		return nil
	}
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id != "codebuddy" && id != "cbc" && id != "workbuddy" {
		return modes
	}
	// CodeBuddy CLI's interactive permission cycle exposes exactly 4 modes
	// (default, acceptEdits, plan, bypassPermissions); codebuddy --acp also
	// emits non-TUI/internal modes (auto, dontAsk, fullAccess). Filter to the
	// 4 real interactive modes while keeping CurrentModeID if already active.
	filtered := make([]events.ACPMode, 0, 4)
	for _, m := range modes.AvailableModes {
		norm := strings.ToLower(strings.TrimSpace(m.ID))
		isInteractive := norm == "default" || norm == "acceptedits" || norm == "plan" || norm == "bypasspermissions"
		isCurrent := modes.CurrentModeID != "" && strings.EqualFold(m.ID, modes.CurrentModeID)
		if isInteractive || isCurrent {
			filtered = append(filtered, m)
		}
	}
	if len(filtered) == 0 {
		return modes
	}
	cp := *modes
	cp.AvailableModes = filtered
	return &cp
}

func codeEffectiveModes(sess *codeSession) (*events.ACPModes, bool) {
	if sess == nil {
		return nil, false
	}
	if sess.acpModes != nil && sess.acpModes.CanSetMode && len(sess.acpModes.AvailableModes) > 0 && !isThinkingModesList(sess.acpModes, sess) {
		return filterEngineModes(sess.engineID, sess.acpModes), true
	}
	for _, opt := range sess.configOptions {
		if opt.Type != "select" || (opt.Category != "mode" && opt.ID != "mode") {
			continue
		}
		choices := parseACPConfigChoices(opt.Options)
		if len(choices) == 0 {
			continue
		}
		avail := make([]events.ACPMode, 0, len(choices))
		for _, ch := range choices {
			name := ch.Name
			if name == "" {
				name = ch.Value
			}
			avail = append(avail, events.ACPMode{ID: ch.Value, Name: name, Description: ch.Description})
		}
		modes := &events.ACPModes{
			CurrentModeID:  opt.CurrentValue,
			AvailableModes: avail,
			CanSetMode:     true,
		}
		if isThinkingModesList(modes, sess) {
			continue
		}
		return filterEngineModes(sess.engineID, modes), true
	}
	return nil, false
}

func formatModeDisplayLabel(modeID, modeName string) string {
	if name := strings.TrimSpace(modeName); name != "" {
		return name
	}
	switch strings.ToLower(strings.TrimSpace(modeID)) {
	case "ask":
		return "Ask"
	case "default":
		return "Default"
	case "manual":
		return "Manual"
	case "plan":
		return "Plan"
	case "readonly", "read_only", "read-only":
		return "Read Only"
	case "acceptedits", "accept_edits", "accept-edits", "edit":
		return "Accept Edits"
	case "auto-edit", "auto_edit", "autoedit":
		return "Auto Edit"
	case "workspace-write", "workspace_write":
		return "Workspace"
	case "auto":
		return "Auto"
	case "agent":
		return "Auto Review"
	case "dontask", "dont_ask", "dont-ask":
		return "Don't Ask"
	case "bypasspermissions", "bypass_permissions", "bypass", "yolo":
		return "Bypass Permissions"
	case "full-access", "full_access", "fullaccess", "agent-full-access", "danger-full-access":
		return "Full Access"
	case "code":
		return "Code"
	case "architect":
		return "Architect"
	}
	if id := strings.TrimSpace(modeID); id != "" {
		return id
	}
	return "Default"
}

func permissionModeStyle(modeID, modeName string, pal cds.Palette) (fg, bg, border ui.Color, label string) {
	label = formatModeDisplayLabel(modeID, modeName)
	switch strings.ToLower(strings.TrimSpace(modeID)) {
	case "yolo", "bypasspermissions", "bypass_permissions", "bypass",
		"full-access", "full_access", "fullaccess", "agent-full-access", "danger-full-access":
		return pal.Danger, pal.DangerSubtle, pal.Danger.Alpha(0.35), label
	case "dontask", "dont_ask", "dont-ask":
		return pal.Warning, pal.WarningSubtle, pal.Warning.Alpha(0.35), label
	default:
		return pal.TextSecondary, pal.Surface1, pal.Border, label
	}
}
