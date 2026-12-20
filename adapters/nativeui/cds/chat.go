package cds

import (
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"tangbao/agent"
)

// ApprovalState represents the resolution state of a tool approval request.
type ApprovalState string

const (
	ApprovalPending   ApprovalState = "pending"
	ApprovalApproved  ApprovalState = "approved"
	ApprovalAlways    ApprovalState = "always"
	ApprovalDenied    ApprovalState = "denied"
	ApprovalCancelled ApprovalState = "cancelled"
)

// ApprovalOption describes a selectable permission decision offered by an engine.
type ApprovalOption struct {
	ID    string
	Kind  string
	Label string
}

// Decision identifiers passed to ApprovalCard's onDecision callback.
const (
	DecisionAllowOnce   = "allow_once"
	DecisionAllowAlways = "allow_always"
	DecisionDeny        = "deny"
)

// ThinkingAccordion renders collapsible reasoning output in a capped-height
// viewport (auto-scrolling to the latest lines without expanding the full
// transcript inline) styled as an ultra-compact inline step.
func ThinkingAccordion(c *ui.Context, pal Palette, open *bool, streaming bool, text string) ui.Element {
	root := ui.Column(c).Selectable().
		FillWidth().
		Clip()

	if open == nil {
		open = ui.Local(root, "open", func() bool { return false })
	}
	scrollState := ui.Local(root, "scroll", func() ui.ScrollState { return ui.ScrollState{Y: math.MaxFloat32} })
	prevLen := ui.Local(root, "prevLen", func() int { return -1 })

	isOpen := open != nil && *open
	triggerLabel := "思考过程"
	if streaming {
		triggerLabel = "正在思考…"
	}

	root.Children(func() {
		trigger := ui.ButtonBase(c).
			FillWidth().
			Height(26).
			Padding(0, 4).
			Radius(6).
			Justify(ui.Start).
			AlignItems(ui.Center).
			Gap(6).
			Role(ui.RoleDisclosure).
			Expanded(isOpen).
			Label(triggerLabel)

		hovered := trigger.Hovered()
		if hovered {
			trigger.Background(pal.SurfaceHover)
		} else {
			trigger.Background(ui.Transparent)
		}
		InteractiveCursor(trigger)
		trigger.FocusRing(true).Transition(ColorTransition(c))

		trigger.ContextMenu(func(m *ui.Menu) {
			if strings.TrimSpace(text) != "" {
				if m.Item("复制思考过程").Chosen() {
					c.WriteClipboard(strings.TrimSpace(text))
				}
			}
			toggleLabel := "展开思考"
			if isOpen {
				toggleLabel = "收起思考"
			}
			if open != nil && m.Item(toggleLabel).Chosen() {
				*open = !*open
				isOpen = *open
			}
		})

		trigger.Children(func() {
			textColor := pal.TextMuted
			if streaming || hovered {
				textColor = pal.TextSecondary
			}
			chev := "chevron-right"
			if isOpen {
				chev = "chevron-down"
			}
			if streaming {
				Spinner(c, pal, IconSizeXS, pal.Brand)
				ui.Text(c, triggerLabel).
					Font(FontSans).
					FontSize(TextCaption).
					FontWeight(WeightMedium).
					TextColor(textColor).
					SingleLine()
				IconView(c, chev, IconSizeXS, pal.TextMuted.Alpha(0.75))
			} else {
				IconView(c, chev, IconSizeXS, pal.TextMuted)
				ui.Text(c, triggerLabel).
					Font(FontSans).
					FontSize(TextCaption).
					FontWeight(WeightMedium).
					TextColor(textColor).
					SingleLine()
			}
		})

		if trigger.Clicked() && open != nil {
			*open = !*open
			isOpen = *open
		}

		if isOpen && strings.TrimSpace(text) != "" {
			trimmed := strings.TrimSpace(text)
			if len(trimmed) > 600 {
				if scrollState != nil && prevLen != nil && *prevLen != len(text) {
					if streaming || *prevLen < 0 || scrollState.Y >= scrollState.MaxY-4 {
						scrollState.Y = math.MaxFloat32
					}
					*prevLen = len(text)
				}
				ui.Box(c).FillWidth().Padding(2, 0, 2, 8).Children(func() {
					sc := ui.Scroll(c).
						FillWidth().
						MinWidth(0).
						MaxHeight(240).
						Padding(4, 10, 4, 12).
						BorderWidth(0, 0, 0, 2).
						BorderColor(pal.Border).
						Transition(EnterAccordion(c)).
						Label("思考内容框")
					if scrollState != nil {
						sc.TrackScroll(scrollState)
					}
					sc.Children(func() {
						ui.Text(c, trimmed).
							Font(FontSans).
							FontSize(TextCaption).
							LineHeight(LineHeightUI).
							TextColor(pal.TextMuted).
							Selectable()
					})
				})
			} else {
				ui.Box(c).FillWidth().Padding(2, 0, 2, 8).Children(func() {
					ui.Column(c).
						FillWidth().
						MinWidth(0).
						Padding(4, 10, 4, 12).
						BorderWidth(0, 0, 0, 2).
						BorderColor(pal.Border).
						Transition(EnterAccordion(c)).
						Label("思考内容框").
						Children(func() {
							ui.Text(c, trimmed).
								Font(FontSans).
								FontSize(TextCaption).
								LineHeight(LineHeightUI).
								TextColor(pal.TextMuted).
								Selectable()
						})
				})
			}
		}
	})
	return root
}

// ToolActionMeta maps internal tool identifiers to clean Chinese action labels
// and semantic vector icon names, humanizing unknown snake_case names so raw
// internal tool identifiers never leak into the UI.
func ToolActionMeta(name string) (action, icon string) {
	raw := strings.TrimSpace(name)
	if raw == "" {
		return "工具调用", "code"
	}
	base := raw
	if idx := strings.LastIndex(base, "__"); idx >= 0 && idx+2 < len(base) {
		base = base[idx+2:]
	}
	if idx := strings.LastIndexByte(base, '/'); idx >= 0 && idx+1 < len(base) {
		base = base[idx+1:]
	}
	switch strings.ToLower(base) {
	case "bash", "shell", "run_command", "execute_command", "exec", "cmd", "powershell":
		return "运行命令", "terminal"
	case "bash_output", "command_output", "read_terminal", "get_terminal_output", "shell_output":
		return "读取终端输出", "terminal"
	case "kill_bash", "kill_shell", "stop_command", "terminate_command", "kill_process":
		return "停止命令", "stop"
	case "read", "read_file", "view_file", "cat", "open_file":
		return "读取文件", "file"
	case "write", "write_file", "create_file", "save_file":
		return "写入文件", "file"
	case "edit", "edit_file", "multi_edit", "replace_in_file", "apply_patch", "patch", "str_replace_editor":
		return "编辑文件", "file"
	case "glob", "list_dir", "list_directory", "ls", "find_by_name", "read_dir":
		return "浏览目录", "folder"
	case "grep", "search", "ripgrep", "grep_search", "code_search", "find_in_files":
		return "搜索代码", "search"
	case "web_fetch", "fetch", "fetch_url", "read_url", "http_get":
		return "读取网页", "globe"
	case "web_search", "search_web", "google_search", "internet_search":
		return "搜索网页", "search"
	case "todo", "todo_write", "todo_read", "update_plan", "plan":
		return "更新任务清单", "check"
	case "memory_read", "memory_search", "memory_get", "recall_memory", "recall":
		return "检索记忆", "memory"
	case "memory_write", "memory_save", "memory_upsert", "memory_append", "memory_delete", "save_memory":
		return "更新记忆", "memory"
	case "subagent", "task", "agent", "delegate":
		return "委派子任务", "members"
	case "skill", "use_skill", "load_skill":
		return "加载技能", "engine"
	case "generate_image":
		return "生成图片", "eye"
	case "工具调用":
		return "工具调用", "code"
	}

	lower := strings.ToLower(base)
	icon = "code"
	switch {
	case strings.Contains(lower, "bash") || strings.Contains(lower, "shell") || strings.Contains(lower, "term") || strings.Contains(lower, "cmd") || strings.Contains(lower, "exec"):
		icon = "terminal"
	case strings.Contains(lower, "read") || strings.Contains(lower, "write") || strings.Contains(lower, "edit") || strings.Contains(lower, "file"):
		icon = "file"
	case strings.Contains(lower, "dir") || strings.Contains(lower, "folder") || strings.Contains(lower, "glob"):
		icon = "folder"
	case strings.Contains(lower, "search") || strings.Contains(lower, "grep") || strings.Contains(lower, "find") || strings.Contains(lower, "query"):
		icon = "search"
	case strings.Contains(lower, "web") || strings.Contains(lower, "http") || strings.Contains(lower, "url") || strings.Contains(lower, "fetch"):
		icon = "globe"
	case strings.Contains(lower, "mem"):
		icon = "memory"
	case strings.Contains(lower, "todo") || strings.Contains(lower, "plan"):
		icon = "check"
	}

	if !strings.ContainsAny(base, "_-") {
		return base, icon
	}
	parts := strings.FieldsFunc(base, func(r rune) bool {
		return r == '_' || r == '-' || r == '.'
	})
	if len(parts) == 0 {
		return "工具调用", icon
	}
	for i, p := range parts {
		if len(p) > 0 && p[0] >= 'a' && p[0] <= 'z' {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " "), icon
}

func compactToolSummary(summary string) string {
	fields := strings.Fields(strings.TrimSpace(summary))
	if len(fields) == 0 {
		return ""
	}
	out := strings.Join(fields, " ")
	const maxRunes = 96
	if r := []rune(out); len(r) > maxRunes {
		out = string(r[:maxRunes]) + "…"
	}
	return out
}

// ToolRow renders an ultra-compact 20px inline tool execution step with clean
// localized action label, tool-specific icon, and inline monospace summary.
func ToolRow(c *ui.Context, pal Palette, name, status, summary string) ui.Element {
	return ToolRowCollapsible(c, pal, name, status, summary, false, false)
}

// ToolRowCollapsible renders a calm 26px inline tool step with disclosure
// state when expandable is true, flipping the chevron when expanded.
func ToolRowCollapsible(c *ui.Context, pal Palette, name, status, summary string, expandable, expanded bool) ui.Element {
	kind := ParseStatus(status)
	statusLabel, _ := toolStatusMeta(kind)
	action, icon := ToolActionMeta(name)
	cleanSummary := compactToolSummary(summary)

	row := ui.ButtonBase(c).
		FillWidth().
		Height(26).
		Padding(0, 6).
		Radius(6).
		Gap(6).
		AlignItems(ui.Center).
		Justify(ui.Start).
		Clip().
		Label(action + " " + name)
	if expandable {
		row.Role(ui.RoleDisclosure).Expanded(expanded)
	}
	hovered := row.Hovered()
	if hovered {
		row.Background(pal.SurfaceHover)
	}
	InteractiveCursor(row)
	row.Transition(ColorTransition(c))
	row.Children(func() {
		if kind == StatusRunning {
			Spinner(c, pal, IconSizeXS, pal.Brand)
		} else {
			iconColor := pal.TextMuted
			switch kind {
			case StatusError:
				iconColor = pal.Danger
			case StatusPending:
				iconColor = pal.Warning
			}
			IconView(c, icon, IconSizeXS, iconColor)
		}
		actionColor := pal.TextSecondary
		if hovered {
			actionColor = pal.TextPrimary
		}
		ui.Text(c, action).
			FontSize(TextCaption).
			FontWeight(500).
			TextColor(actionColor).
			SingleLine().
			Shrink(0)
		if cleanSummary != "" && cleanSummary != action {
			ui.Text(c, cleanSummary).
				Font(FontMono).
				FontSize(TextMicro).
				TextColor(pal.TextMuted).
				SingleLine().
				MinWidth(0).
				Shrink(1)
		}
		if kind == StatusRunning || kind == StatusError || kind == StatusPending {
			ui.Text(c, statusLabel).
				FontSize(TextMicro).
				TextColor(StatusColor(pal, kind)).
				SingleLine().
				Shrink(0)
		}
		chev := "chevron-right"
		if expandable && expanded {
			chev = "chevron-down"
		}
		IconView(c, chev, IconSizeXS, pal.TextMuted.Alpha(0.75))
	})
	return row
}

func toolStatusMeta(kind StatusKind) (string, Tone) {
	switch kind {
	case StatusRunning:
		return "运行中", ToneBrand
	case StatusSuccess:
		return "已完成", ToneSuccess
	case StatusError:
		return "失败", ToneDanger
	case StatusPending:
		return "待审批", ToneWarning
	default:
		return "已就绪", ToneNeutral
	}
}

// ApprovalCard renders a tool-permission approval card with a three-segment
// status badge header (请求类型 / 工具名 / 审批状态) and weighted Chinese actions:
// 单次批准 (primary), 始终允许 (secondary), 拒绝 (ghost with danger hover).
func ApprovalCard(c *ui.Context, pal Palette, title, toolName, argsJSON string, state ApprovalState, onDecision func(string)) ui.Element {
	return ApprovalCardWithOptions(c, pal, title, toolName, argsJSON, state, nil, onDecision)
}

// ApprovalCardWithOptions renders a tool-permission approval card supporting
// dynamic engine-provided permission options. When options is empty, it falls
// back to the standard three-button set (单次批准 / 始终允许 / 拒绝).
func ApprovalCardWithOptions(c *ui.Context, pal Palette, title, toolName, argsJSON string, state ApprovalState, options []ApprovalOption, onDecision func(string)) ui.Element {
	if title == "" {
		title = "工具调用审批"
	}
	if state == "" {
		state = ApprovalPending
	}

	stateLabel, stateTone, dotStatus := approvalStateMeta(state)
	if state != ApprovalPending {
		root := ui.Column(c).FillWidth()
		open := ui.Local(root, "approvalDetails", func() bool { return false })
		root.Children(func() {
			btn := ui.ButtonBase(c).Height(26).FillWidth().Padding(0, 6).Radius(6).Gap(6).AlignItems(ui.Center).Justify(ui.Start).Label(title + " " + stateLabel)
			if btn.Hovered() {
				btn.Background(pal.SurfaceHover)
			}
			InteractiveCursor(btn)
			btn.Transition(ColorTransition(c))
			btn.Children(func() {
				IconView(c, "shield", IconSizeXS, pal.TextMuted)
				ui.Text(c, title).SingleLine().MinWidth(0).FontSize(TextCaption).TextColor(pal.TextSecondary)
				ui.Text(c, stateLabel).FontSize(TextMicro).TextColor(StatusColor(pal, dotStatus)).SingleLine()
				chev := "chevron-right"
				if *open {
					chev = "chevron-down"
				}
				IconView(c, chev, IconSizeXS, pal.TextMuted.Alpha(0.75))
			})
			if btn.Clicked() {
				*open = !*open
			}
			if *open && argsJSON != "" {
				ui.Text(c, argsJSON).FillWidth().Padding(4, 8).Font(FontMono).FontSize(TextMicro).TextColor(pal.TextMuted).Selectable()
			}
		})
		return root
	}

	card := SurfaceCard(c, pal, 12).
		FillWidth().
		Padding(Space3, Space4).
		Gap(Space3)

	card.Children(func() {
		ui.Row(c).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(Space2).
			Children(func() {
				ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(Space2).Children(func() {
					IconView(c, "shield", IconSizeSM, StatusColor(pal, dotStatus))
					ui.Text(c, title).
						FontSize(TextFootnote).
						FontWeight(UIWeight(WeightSemibold)).
						TextColor(pal.TextPrimary).
						SingleLine().
						MinWidth(0)
					if toolName != "" && !strings.EqualFold(toolName, title) {
						ui.Text(c, toolName).
							Font(FontMono).
							FontSize(TextMicro).
							TextColor(pal.TextMuted).
							SingleLine().
							Shrink(0)
					}
				})
				Badge(c, pal, stateLabel, stateTone)
			})

		if argsJSON != "" {
			ui.Scroll(c).
				FillWidth().
				MaxHeight(220).
				MinWidth(0).
				Padding(8, 12).
				Radius(RadiusBtn).
				Background(pal.Surface0).
				Border(1, pal.Border.Alpha(0.75)).
				Children(func() {
					ui.Text(c, argsJSON).
						Font(FontMono).
						FontSize(TextCaption).
						LineHeight(LineHeightCode).
						TextColor(pal.TextSecondary).
						FillWidth().
						MinWidth(0).
						Selectable()
				})
		}

		if state == ApprovalPending {
			row := ui.Row(c).
				FillWidth().
				AlignItems(ui.Center).
				Gap(Space2)
			if len(options) > 3 {
				row.Wrap()
			}
			row.Children(func() {
				if len(options) > 0 {
					for i, opt := range options {
						if opt.ID != "" {
							c.Key("approval-opt-" + opt.ID)
						} else {
							c.Key(i)
						}
						label := approvalOptionLabel(opt)
						variant := approvalOptionVariant(opt.Kind)
						optID := opt.ID
						if ButtonSized(c, pal, label, variant, ButtonSM).Clicked() && onDecision != nil {
							onDecision(optID)
						}
					}
					return
				}
				if ButtonSized(c, pal, "单次批准", ButtonPrimary, ButtonSM).Clicked() && onDecision != nil {
					onDecision(DecisionAllowOnce)
				}
				if ButtonSized(c, pal, "始终允许", ButtonSecondary, ButtonSM).Clicked() && onDecision != nil {
					onDecision(DecisionAllowAlways)
				}
				if ButtonSized(c, pal, "拒绝", ButtonGhostDanger, ButtonSM).Clicked() && onDecision != nil {
					onDecision(DecisionDeny)
				}
			})
		}
	})
	return card
}

func approvalOptionLabel(opt ApprovalOption) string {
	if label := strings.TrimSpace(opt.Label); label != "" {
		return label
	}
	switch strings.ToLower(strings.TrimSpace(opt.Kind)) {
	case "allow_once":
		return "单次批准"
	case "allow_always", "always_allow":
		return "始终允许"
	case "reject_always":
		return "始终拒绝"
	case "reject_once", "deny":
		return "拒绝"
	default:
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(opt.Kind)), "reject_") {
			return "拒绝"
		}
		if id := strings.TrimSpace(opt.ID); id != "" {
			return id
		}
		return "确认"
	}
}

func approvalOptionVariant(kind string) ButtonVariant {
	switch k := strings.ToLower(strings.TrimSpace(kind)); {
	case k == "allow_once":
		return ButtonPrimary
	case k == "allow_always" || k == "always_allow":
		return ButtonSecondary
	case strings.HasPrefix(k, "reject_") || k == "deny":
		return ButtonGhostDanger
	default:
		return ButtonSecondary
	}
}

func approvalStateMeta(state ApprovalState) (label string, tone Tone, status StatusKind) {
	switch state {
	case ApprovalApproved:
		return "已批准", ToneSuccess, StatusSuccess
	case ApprovalAlways:
		return "已始终允许", ToneSuccess, StatusSuccess
	case ApprovalDenied:
		return "已拒绝", ToneDanger, StatusError
	case ApprovalCancelled:
		return "已失效", ToneNeutral, StatusReady
	default:
		return "待审批", ToneWarning, StatusPending
	}
}

// EmptyState renders a centered placeholder with vector mark, title, and hint copy.
func EmptyState(c *ui.Context, pal Palette, title, hint string) ui.Element {
	return ui.Column(c).
		FillWidth().
		Center().
		Padding(PagePadding).
		Gap(Space2).
		Children(func() {
			ui.Box(c).
				Size(40, 40).
				Radius(RadiusComposer).
				Background(pal.Surface2).
				Border(1, pal.Border).
				Center().
				Shrink(0).
				Children(func() {
					IconView(c, "tangbao", IconSizeLG, pal.TextMuted)
				})
			ui.Text(c, title).
				FontSize(TextHeading).
				FontWeight(UIWeight(WeightSemibold)).
				TextColor(pal.TextPrimary).
				TextAlign(ui.Center)
			if hint != "" {
				ui.Text(c, hint).
					FontSize(TextFootnote).
					LineHeight(LineHeightBody).
					TextColor(pal.TextMuted).
					TextAlign(ui.Center).
					MaxWidth(420)
			}
		})
}

// ChatColumn renders the centered reading column capped at width.MaxWidth().
func ChatColumn(c *ui.Context, width ChatWidth, body func()) ui.Element {
	col := ui.Column(c).
		FillWidth().
		MinWidth(0).
		AlignSelf(ui.Center).
		MaxWidth(width.MaxWidth()).
		Font(FontSans).FontSize(TextConversation).
		LineHeight(LineHeightConversation).
		Gap(Space3)
	if body != nil {
		col.Children(body)
	}
	return col
}

// MarkdownColumn renders the centered compact (768px max-width) reading column
// container. Markdown rendering itself lives outside CDS.
func MarkdownColumn(c *ui.Context, body func()) ui.Element {
	return ChatColumn(c, ChatWidthCompact, body)
}

// UserBubble renders a user chat message bubble matching CDS specs
// with the shared conversation type size and line height.
func UserBubble(c *ui.Context, pal Palette, text string) ui.Element {
	return UserBubbleWidth(c, pal, text, ChatWidthCompact)
}

// ParseUserMessageQuotes splits leading Markdown blockquote blocks (`> ...`)
// from the trailing message body so UserBubbleWidth renders quoted passages as
// structured quote blocks instead of raw `>` lines.
func ParseUserMessageQuotes(text string) (quotes []string, body string) {
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	for i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(trimmed, ">") {
			break
		}
		var qLines []string
		for i < len(lines) {
			cur := strings.TrimSpace(lines[i])
			if !strings.HasPrefix(cur, ">") {
				break
			}
			line := strings.TrimPrefix(cur, ">")
			if strings.HasPrefix(line, " ") {
				line = line[1:]
			}
			qLines = append(qLines, line)
			i++
		}
		q := strings.TrimSpace(strings.Join(qLines, "\n"))
		if q != "" {
			quotes = append(quotes, q)
		}
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
			i++
		}
	}
	if len(quotes) == 0 {
		return nil, text
	}
	if i < len(lines) {
		body = strings.TrimSpace(strings.Join(lines[i:], "\n"))
	}
	return quotes, body
}

// UserBubbleWidth renders a user chat message bubble capped at the selected
// ChatWidth's bubble width.
func UserBubbleWidth(c *ui.Context, pal Palette, text string, width ChatWidth) ui.Element {
	return UserBubbleWidthWithAttachments(c, pal, text, nil, width)
}

// UserBubbleWidthWithAttachments renders a user chat message bubble supporting
// image thumbnails (with click-to-enlarge preview), file chips, sleek quoted
// passages, and body text.
func UserBubbleWidthWithAttachments(c *ui.Context, pal Palette, text string, attachments []agent.Attachment, width ChatWidth) ui.Element {
	quotes, body := ParseUserMessageQuotes(text)
	if len(attachments) > 0 && strings.TrimSpace(body) == agent.ImagePlaceholder {
		body = ""
	}
	col := ui.Column(c).Selectable().
		AlignSelf(ui.End).
		MaxWidth(width.UserBubbleMaxWidth()).
		Padding(11, 15).
		Gap(6).
		Radius(16).
		Background(pal.UserBubble).
		Border(1, pal.Border.Alpha(0.55))
	return col.Children(func() {
		if len(attachments) > 0 {
			renderMessageAttachments(c, pal, col, attachments)
		}
		if len(quotes) > 0 {
			ui.Row(c).
				Wrap().
				AlignItems(ui.Center).
				Gap(8).
				Children(func() {
					for _, q := range quotes {
						preview := strings.Join(strings.Fields(q), " ")
						ui.Row(c).
							AlignItems(ui.Center).
							Gap(6).
							Tooltip(q).
							Children(func() {
								ui.Box(c).
									Width(2.5).
									Height(14).
									Radius(1.25).
									Background(pal.Brand.Alpha(0.65)).
									Shrink(0)
								ui.Text(c, preview).
									Font(FontSans).
									FontSize(TextConversation).
									LineHeight(LineHeightUI).
									TextColor(pal.TextSecondary).
									SingleLine().
									Ellipsis("…").
									MaxWidth(280).
									Selectable()
							})
					}
				})
		}
		if body != "" || (len(quotes) == 0 && len(attachments) == 0) {
			if cmdName, rest, _, ok := ParseLeadingSlashCommand(body); ok {
				spans := []ui.Span{SlashSkillSpan(pal, cmdName)}
				if rest != "" {
					spans = append(spans, ui.Span{Text: rest})
				}
				ui.RichText(c, spans...).
					Font(FontSans).FontSize(TextBody).
					LineHeight(LineHeightBody).
					TextColor(pal.TextPrimary).
					Selectable()
			} else {
				ui.Text(c, body).
					Font(FontSans).FontSize(TextBody).
					LineHeight(LineHeightBody).
					TextColor(pal.TextPrimary).
					Selectable()
			}
		}
	})
}

var (
	htmlTitleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	htmlH1Re    = regexp.MustCompile(`(?is)<h1[^>]*>(.*?)</h1>`)
	htmlTagRe   = regexp.MustCompile(`(?s)<[^>]+>`)
)

func stripHTMLTags(s string) string {
	cleaned := htmlTagRe.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(cleaned), " ")
}

func truncateErrorRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

func htmlMarkerIndex(lower string) int {
	best := -1
	for _, marker := range []string{"<!doctype", "<html", "<head", "<body"} {
		if idx := strings.Index(lower, marker); idx >= 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	return best
}

// SummarizeError extracts a concise single-line summary from an error message,
// gracefully handling raw HTML payloads (such as Cloudflare 520 pages), and
// reports whether the error warrants a collapsible detail container.
func SummarizeError(raw string) (summary string, hasDetail bool) {
	norm := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if norm == "" {
		return "", false
	}
	const maxSummaryRunes = 140
	lower := strings.ToLower(norm)
	if idx := htmlMarkerIndex(lower); idx >= 0 {
		prefix := strings.TrimRight(strings.TrimSpace(norm[:idx]), ":：")
		htmlPart := norm[idx:]
		detail := ""
		if m := htmlTitleRe.FindStringSubmatch(htmlPart); len(m) == 2 {
			detail = stripHTMLTags(m[1])
		}
		if detail == "" {
			if m := htmlH1Re.FindStringSubmatch(htmlPart); len(m) == 2 {
				detail = stripHTMLTags(m[1])
			}
		}
		if detail != "" {
			if _, right, ok := strings.Cut(detail, "|"); ok {
				if trimmed := strings.TrimSpace(right); trimmed != "" {
					detail = trimmed
				}
			}
			// Avoid duplicating status code when prefix already ends with it (e.g. "provider HTTP 520" + "520: Web server...").
			if prefix != "" {
				if code, msg, ok := strings.Cut(detail, ":"); ok && strings.HasSuffix(prefix, strings.TrimSpace(code)) {
					if trimmedMsg := strings.TrimSpace(msg); trimmedMsg != "" {
						detail = trimmedMsg
					}
				}
				return truncateErrorRunes(prefix+": "+detail, maxSummaryRunes), true
			}
			return truncateErrorRunes(detail, maxSummaryRunes), true
		}
		if prefix != "" {
			return truncateErrorRunes(prefix+"（服务返回了异常 HTML 响应）", maxSummaryRunes), true
		}
		if plain := stripHTMLTags(htmlPart); plain != "" {
			return truncateErrorRunes(plain, maxSummaryRunes), true
		}
		return "服务返回了异常 HTML 响应", true
	}

	firstLine := ""
	for _, line := range strings.Split(norm, "\n") {
		if collapsed := strings.Join(strings.Fields(line), " "); collapsed != "" {
			firstLine = collapsed
			break
		}
	}
	if firstLine == "" {
		firstLine = norm
	}
	hasDetail = strings.Contains(norm, "\n") || utf8.RuneCountInString(norm) > maxSummaryRunes
	return truncateErrorRunes(firstLine, maxSummaryRunes), hasDetail
}

// ErrorBanner renders a compact error banner that collapses multi-line,
// HTML-heavy, or long errors by default and constrains expanded details inside
// an internal scrollable container so chat history is never buried.
func ErrorBanner(c *ui.Context, pal Palette, raw string, actions func(), onClose func()) ui.Element {
	summary, hasDetail := SummarizeError(raw)
	if summary == "" {
		return ui.Element{}
	}
	card := ui.Column(c).
		FillWidth().
		Padding(Space2, Space3).
		Gap(Space2).
		Radius(RadiusPanel).
		Background(pal.DangerSubtle).
		Border(1, pal.Danger.Alpha(0.35)).
		Clip()

	expanded := ui.Local(card, "errorExpanded", func() bool { return false })
	prevRaw := ui.Local(card, "errorPrev", func() string { return raw })
	if *prevRaw != raw {
		*prevRaw = raw
		*expanded = false
	}

	card.Children(func() {
		ui.Row(c).
			FillWidth().
			AlignItems(ui.Center).
			Gap(Space2).
			Children(func() {
				IconView(c, "warning", IconSizeSM, pal.Danger)
				if hasDetail {
					toggleLabel := "展开错误详情"
					chev := "chevron-right"
					if *expanded {
						toggleLabel = "收起错误详情"
						chev = "chevron-down"
					}
					btn := ui.ButtonBase(c).
						Grow(1).
						MinWidth(0).
						Padding(2, 4).
						Radius(RadiusBtnXS).
						AlignItems(ui.Center).
						Justify(ui.Start).
						Gap(Space1).
						Role(ui.RoleDisclosure).
						Expanded(*expanded).
						Label(toggleLabel).
						Tooltip(toggleLabel)
					if btn.Hovered() {
						btn.Background(pal.Danger.Alpha(0.08))
					}
					InteractiveCursor(btn)
					btn.Transition(ColorTransition(c))
					btn.Children(func() {
						ui.Text(c, summary).
							FontSize(TextCaption).
							LineHeight(LineHeightTight).
							TextColor(pal.Danger).
							SingleLine().
							Grow(1).
							MinWidth(0)
						IconView(c, chev, IconSizeXS, pal.Danger)
					})
					if btn.Clicked() {
						*expanded = !*expanded
					}
				} else {
					ui.Text(c, summary).
						FontSize(TextCaption).
						LineHeight(LineHeightTight).
						TextColor(pal.Danger).
						Grow(1).
						MinWidth(0)
				}
				if actions != nil {
					actions()
				}
				if onClose != nil {
					if IconButtonSized(c, pal, "close", "关闭错误提示", ButtonHeightXS, false).Clicked() {
						onClose()
					}
				}
			})

		if hasDetail && *expanded {
			ui.Scroll(c).
				FillWidth().
				MaxHeight(180).
				MinWidth(0).
				Padding(Space2).
				Radius(RadiusBtnSM).
				Background(pal.Surface0.Alpha(0.75)).
				Border(1, pal.Danger.Alpha(0.2)).
				Label("错误详情框").
				Children(func() {
					ui.Text(c, strings.TrimSpace(raw)).
						Font(FontMono).
						FontSize(TextMicro).
						LineHeight(LineHeightCode).
						TextColor(pal.TextSecondary).
						FillWidth().
						MinWidth(0).
						Selectable()
				})
		}
	})
	return card
}

// JumpToLatest renders a right-aligned circular scroll-to-latest button row.
func JumpToLatest(c *ui.Context, pal Palette, padX float32, onClick func()) ui.Element {
	return ui.Row(c).
		FillWidth().
		Shrink(0).
		Justify(ui.End).
		Padding(0, padX, Space1, padX).
		Children(func() {
			if IconButtonRound(c, pal, "chevron-down", "跳至最新", 32).Clicked() && onClick != nil {
				onClick()
			}
		})
}

const (
	assistantBubblePadY float32 = 13
	assistantBubblePadX float32 = 17
)

// AssistantBubble renders a refined warm uniform-radius assistant bubble using
// ChatWidthMedium defaults.
func AssistantBubble(c *ui.Context, pal Palette, body func()) ui.Element {
	return AssistantBubbleWidth(c, pal, ChatWidthMedium, body)
}

// AssistantBubbleWidth wraps a Bot assistant reply in a clean, uniform-radius
// warm tonal bubble with comfortable padding and subtle hairline separation.
func AssistantBubbleWidth(c *ui.Context, pal Palette, width ChatWidth, body func()) ui.Element {
	borderCol := pal.Border.Alpha(0.72)
	if pal.Dark {
		borderCol = pal.Border.Alpha(0.84)
	}
	col := ui.Column(c).
		AlignSelf(ui.Start).
		MaxWidth(width.AssistantBubbleMaxWidth()).
		MinWidth(0).
		Clip().
		Padding(assistantBubblePadY, assistantBubblePadX).
		Gap(Space3).
		Radius(RadiusCard).
		Background(pal.AssistantBubble).
		Border(1, borderCol)
	if body != nil {
		col.Children(body)
	}
	return col
}
