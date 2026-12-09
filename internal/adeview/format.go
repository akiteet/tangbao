package adeview

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// FormatStatusForBot renders a compact, ephemeral <ade_status>...</ade_status>
// context block for injection at the start of a Bot turn, grouped by Project
// and filtered strictly to in-progress and completed-unread sessions.
// The result is strictly bounded by maxRunes (defaulting to
// DefaultBotStatusMaxRunes = 1200, ~<=600 tokens). Returns an empty string when
// no visible sessions or recent actions exist.
func FormatStatusForBot(cards []ADECardSnapshot, actions []ActionBrief, maxRunes int) string {
	visible := make([]ADECardSnapshot, 0, len(cards))
	for _, c := range cards {
		if c.IsBotVisible() {
			visible = append(visible, c)
		}
	}
	if len(visible) == 0 && len(actions) == 0 {
		return ""
	}
	if maxRunes <= 0 {
		maxRunes = DefaultBotStatusMaxRunes
	}

	const openTag = "<ade_status>\n"
	const closeTag = "</ade_status>"
	minBudget := len([]rune(openTag)) + len([]rune(closeTag))
	if maxRunes <= minBudget {
		return openTag + closeTag
	}

	type projectGroup struct {
		key      string
		name     string
		bestPri  int
		latestAt int64
		sessions []ADECardSnapshot
	}
	groupMap := make(map[string]*projectGroup)
	var groups []*projectGroup
	for _, c := range visible {
		projName := firstNonEmpty(c.ProjectName, c.ProjectID, "未命名项目")
		projKey := firstNonEmpty(c.ProjectID, projName)
		g := groupMap[projKey]
		if g == nil {
			g = &projectGroup{
				key:     projKey,
				name:    projName,
				bestPri: cardPriority(c.State),
			}
			groupMap[projKey] = g
			groups = append(groups, g)
		}
		if p := cardPriority(c.State); p < g.bestPri {
			g.bestPri = p
		}
		if c.UpdatedAt > g.latestAt {
			g.latestAt = c.UpdatedAt
		}
		g.sessions = append(g.sessions, c)
	}

	for _, g := range groups {
		sort.SliceStable(g.sessions, func(i, j int) bool {
			pi, pj := cardPriority(g.sessions[i].State), cardPriority(g.sessions[j].State)
			if pi != pj {
				return pi < pj
			}
			if g.sessions[i].UpdatedAt != g.sessions[j].UpdatedAt {
				return g.sessions[i].UpdatedAt > g.sessions[j].UpdatedAt
			}
			return g.sessions[i].CardKey() < g.sessions[j].CardKey()
		})
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].bestPri != groups[j].bestPri {
			return groups[i].bestPri < groups[j].bestPri
		}
		if groups[i].latestAt != groups[j].latestAt {
			return groups[i].latestAt > groups[j].latestAt
		}
		return groups[i].name < groups[j].name
	})

	sortedActions := append([]ActionBrief(nil), actions...)
	sort.SliceStable(sortedActions, func(i, j int) bool {
		return sortedActions[i].At < sortedActions[j].At
	})

	var body strings.Builder
	used := minBudget
	appendLine := func(line string) bool {
		if line == "" {
			return true
		}
		withNL := line + "\n"
		need := len([]rune(withNL))
		if used+need > maxRunes {
			avail := maxRunes - used - 1
			if avail < 16 {
				return false
			}
			trimmed := truncateRunes(line, avail) + "\n"
			body.WriteString(trimmed)
			used += len([]rune(trimmed))
			return false
		}
		body.WriteString(withNL)
		used += need
		return true
	}

	if len(groups) > 0 {
		if appendLine("当前 ADE 进行中与待查看会话（按项目分组，以本节为准）：") {
			stopped := false
			for _, g := range groups {
				if !appendLine("项目: " + truncateRunes(g.name, 48)) {
					break
				}
				for _, c := range g.sessions {
					if !appendLine(formatCardLine(c)) {
						stopped = true
						break
					}
				}
				if stopped {
					break
				}
			}
		}
	}

	if len(sortedActions) > 0 && used < maxRunes-24 {
		if appendLine("用户近期 ADE 操作记录：") {
			for _, act := range sortedActions {
				if !appendLine(formatActionLine(act)) {
					break
				}
			}
		}
	}

	return openTag + body.String() + closeTag
}

func cardPriority(state ADECardState) int {
	switch state {
	case StateWaitingApproval:
		return 0
	case StateRunning, StateStarting, StateVerifying:
		return 1
	case StateFailed:
		return 2
	case StateCompleted, StateCancelled:
		return 3
	default:
		return 4
	}
}

func formatCardLine(c ADECardSnapshot) string {
	var parts []string
	stateTag := string(c.State)
	if c.State.IsTerminal() && c.Unread {
		stateTag += ":unread"
	}
	header := fmt.Sprintf("  - [%s] task=%s", stateTag, c.TaskID)
	if c.SessionID != "" {
		header += " session=" + c.SessionID
	}
	title := firstNonEmpty(c.SessionTitle, c.TaskTitle)
	if title != "" {
		header += " 「" + truncateRunes(title, 40) + "」"
	}
	parts = append(parts, header)

	if c.SessionKind != "" {
		parts = append(parts, "kind="+string(c.SessionKind))
	}
	if c.EngineID != "" {
		parts = append(parts, "engine="+c.EngineID)
	}
	if c.PlanTotal > 0 {
		parts = append(parts, fmt.Sprintf("plan=%d/%d", c.PlanDone, c.PlanTotal))
	}
	if len(c.PendingApprovals) > 0 {
		ap := c.PendingApprovals[0]
		parts = append(parts, fmt.Sprintf("待审批(%d): %s", len(c.PendingApprovals), truncateRunes(firstNonEmpty(ap.Title, ap.ToolName), 48)))
	} else if c.CurrentStep != "" {
		parts = append(parts, "阶段="+truncateRunes(c.CurrentStep, 48))
	}
	if c.DiffSummary != nil && c.DiffSummary.FilesChanged > 0 {
		parts = append(parts, fmt.Sprintf("改动=%d文件", c.DiffSummary.FilesChanged))
	}
	if c.LastVerify != nil {
		parts = append(parts, fmt.Sprintf("验证=%s(%s)", c.LastVerify.Status, truncateRunes(c.LastVerify.Command, 32)))
	}
	if c.LatestExcerpt != "" {
		parts = append(parts, "摘要="+truncateRunes(firstLine(c.LatestExcerpt), 80))
	}
	return strings.Join(parts, " | ")
}

func formatActionLine(a ActionBrief) string {
	ts := ""
	if a.At > 0 {
		ts = time.UnixMilli(a.At).UTC().Format("15:04:05") + " "
	}
	line := fmt.Sprintf("- %sactor=%s action=%s task=%s", ts, firstNonEmpty(a.Actor, "user"), a.Kind, a.TaskID)
	if a.Brief != "" {
		line += " (" + truncateRunes(a.Brief, 64) + ")"
	}
	return line
}
