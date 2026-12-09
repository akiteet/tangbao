package group

import (
	"fmt"
	"strings"
)

// BuildTrailingUserPrompt constructs the L4 trailing user message for a member Baozi.
// Crucially, it leaves the member's L1 static prefix (Tools, SystemPrompt, StaticContext,
// FrozenMemory, CacheKey) 100% untouched.
func BuildTrailingUserPrompt(
	g Group,
	target BaoziID,
	memberNames map[BaoziID]string,
	trigger GroupMessage,
	recent []GroupMessage,
	summary string,
) string {
	var b strings.Builder

	b.WriteString("[群组协作上下文]\n")
	b.WriteString("群组名称：")
	b.WriteString(g.Name)
	b.WriteByte('\n')

	if instructions := strings.TrimSpace(g.Instructions); instructions != "" {
		fmt.Fprintf(&b, "群组协作约定：%s\n", instructions)
	}
	if workDir := strings.TrimSpace(g.WorkingDir); workDir != "" {
		fmt.Fprintf(&b, "工作目录：%s\n", workDir)
	}
	adminName := memberNames[g.AdminID]
	if adminName == "" {
		adminName = g.AdminID
	}
	b.WriteString(fmt.Sprintf("主理包子：%s (@%s)\n", adminName, g.AdminID))

	b.WriteString("群组成员：")
	for i, m := range g.Members {
		name := memberNames[m]
		if name == "" {
			name = m
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(fmt.Sprintf("%s (@%s)", name, m))
	}
	b.WriteByte('\n')

	targetName := memberNames[target]
	if targetName == "" {
		targetName = target
	}
	roleTag := "专长成员"
	if target == g.AdminID {
		roleTag = "主理包子"
	}
	b.WriteString(fmt.Sprintf("你的当前身份：%s (@%s) [%s]\n", targetName, target, roleTag))
	switch g.RoutingMode {
	case RoutingMentionOnly:
		b.WriteString("协作规则：当前为「仅 @直达」模式，直接给出你的专业回复，系统不会自动转发你的 @ 提及给其他成员。\n")
	case RoutingAllMembers:
		b.WriteString("协作规则：当前为「全员轮流」模式，请结合前面成员的观点直接给出你的补充或专业结论；如需进一步接力请显式 @成员。\n")
	default:
		b.WriteString("协作规则：直接给出你的专业回复；如需群内其他成员接力处理子任务，请在回复正文中显式包含 @成员名称 或 @成员标识。无需接力时不要输出多余的 @。\n")
	}

	if target == g.AdminID {
		b.WriteString("处理包含多个可跟踪步骤的复杂任务时，用 todo 建立清单，并在完成步骤后更新。\n")
	}
	if shared := strings.TrimSpace(g.SharedContext); shared != "" {
		b.WriteString("\n[群组共享上下文]\n")
		b.WriteString(shared)
		b.WriteByte('\n')
	}
	if strings.TrimSpace(summary) != "" {
		b.WriteString("\n[前期群聊摘要]\n")
		b.WriteString(strings.TrimSpace(summary))
		b.WriteByte('\n')
	}

	if g.RecentWindow > 0 && len(recent) > g.RecentWindow {
		recent = recent[len(recent)-g.RecentWindow:]
	}
	// Avoid duplicating the trigger message when it is already the latest item in recent.
	if len(recent) > 0 && trigger.MsgID != "" && recent[len(recent)-1].MsgID == trigger.MsgID {
		recent = recent[:len(recent)-1]
	}
	b.WriteString("\n[群聊记录，按时间排序]\n")
	writeMessage := func(msg GroupMessage) {
		sender := "用户"
		switch msg.Sender {
		case SenderUser:
		case SenderSystem:
			sender = "系统"
		default:
			name := memberNames[msg.Sender]
			if name == "" {
				name = msg.Sender
			}
			sender = fmt.Sprintf("%s (@%s)", name, msg.Sender)
		}
		fmt.Fprintf(&b, "来自 [%s]:\n%s", sender, strings.TrimSpace(msg.Content))
		for _, file := range msg.Attachments {
			if file.IsImage() {
				b.WriteString("\n[图片附件]")
			} else {
				fmt.Fprintf(&b, "\n附件 %q", file.Path)
			}
		}
		if msg.Content == "" && len(msg.Attachments) == 0 && msg.Reasoning != "" {
			b.WriteString("（思考中）")
		}
		b.WriteByte('\n')
	}
	for _, msg := range recent {
		writeMessage(msg)
	}
	writeMessage(trigger)
	b.WriteString("\n请回应最后一条消息。")

	return b.String()
}

// CompactHistorySummary deterministically rolls older messages into a compact text summary.
func CompactHistorySummary(oldSummary string, messages []GroupMessage, memberNames map[BaoziID]string) string {
	var b strings.Builder
	if strings.TrimSpace(oldSummary) != "" {
		b.WriteString(strings.TrimSpace(oldSummary))
		b.WriteByte('\n')
	}
	for _, m := range messages {
		if strings.TrimSpace(m.Content) == "" {
			continue
		}
		sender := "用户"
		if m.Sender != SenderUser && m.Sender != SenderSystem {
			sName := memberNames[m.Sender]
			if sName == "" {
				sName = m.Sender
			}
			sender = sName
		} else if m.Sender == SenderSystem {
			sender = "系统"
		}

		line := firstLine(m.Content, 80)
		b.WriteString(fmt.Sprintf("• %s: %s\n", sender, line))
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	const summaryLines = 40
	if len(lines) > summaryLines {
		lines = lines[len(lines)-summaryLines:]
	}
	return strings.Join(lines, "\n")
}

func firstLine(text string, maxLen int) string {
	text = strings.TrimSpace(text)
	if idx := strings.IndexAny(text, "\r\n"); idx >= 0 {
		text = strings.TrimSpace(text[:idx])
	}
	runes := []rune(text)
	if len(runes) > maxLen {
		return string(runes[:maxLen]) + "…"
	}
	return text
}
