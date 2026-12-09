package adeview

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
)

// Derive projects the authoritative inputs for one ADE task/session into an
// immutable ADECardSnapshot. It is pure and side-effect free.
func Derive(in DeriveInput) ADECardSnapshot {
	task := in.Detail.Task
	ws := in.Detail.Workspace
	sess, hasSession := resolveSession(in.Detail, in.SessionID)

	sessionID := strings.TrimSpace(in.SessionID)
	if sessionID == "" && hasSession {
		sessionID = sess.ID
	}
	if sessionID == "" {
		sessionID = strings.TrimSpace(task.ActiveSessionID)
	}

	projectName := strings.TrimSpace(in.ProjectName)
	if projectName == "" && strings.TrimSpace(ws.Cwd) != "" {
		projectName = filepath.Base(ws.Cwd)
	}

	out := ADECardSnapshot{
		CardID:       CardIDFor(task.ID, sessionID),
		HostID:       in.Detail.HostID,
		ProjectID:    task.ProjectID,
		ProjectName:  projectName,
		TaskID:       task.ID,
		TaskTitle:    strings.TrimSpace(task.Title),
		Goal:         strings.TrimSpace(task.Goal),
		SessionID:    sessionID,
		SessionTitle: strings.TrimSpace(sess.Title),
		SessionKind:  sess.Kind,
		EngineID:     sess.EngineID,
		Model:        sess.Model,
		Branch:       ws.GitBranch,
		WorktreeKind: ws.Kind,
		Unread:       hasSession && sess.Unread,
		StartedAt:    task.CreatedAt,
		UpdatedAt:    task.UpdatedAt,
	}
	if out.TaskTitle == "" {
		out.TaskTitle = "未命名任务"
	}
	if hasSession && sess.UpdatedAt > out.UpdatedAt {
		out.UpdatedAt = sess.UpdatedAt
	}

	// Hydrate persisted terminal summary fallback when no live snapshot is present
	// and the summary belongs to this session (or is session-agnostic).
	rawFinal := strings.TrimSpace(in.FinalSummaryJSON)
	if rawFinal == "" {
		rawFinal = strings.TrimSpace(task.FinalSummaryJSON)
	}
	var fallback ADECardSnapshot
	hasFallback := false
	if in.Snapshot == nil && !in.HasLiveSession && rawFinal != "" {
		if parsed, ok := UnmarshalFinalSummary(rawFinal); ok &&
			(parsed.SessionID == "" || out.SessionID == "" || parsed.SessionID == out.SessionID) {
			fallback = parsed
			hasFallback = true
			out.FromFinalSummary = true
			if out.EngineID == "" {
				out.EngineID = parsed.EngineID
			}
			if out.Model == "" {
				out.Model = parsed.Model
			}
			if out.SessionKind == "" {
				out.SessionKind = parsed.SessionKind
			}
			if out.SessionTitle == "" {
				out.SessionTitle = strings.TrimSpace(parsed.SessionTitle)
			}
			if parsed.ElapsedMs > 0 {
				out.ElapsedMs = parsed.ElapsedMs
			}
			out.PlanDone = parsed.PlanDone
			out.PlanTotal = parsed.PlanTotal
			out.RecentSteps = append([]ADEStepBrief(nil), parsed.RecentSteps...)
			out.LatestExcerpt = truncateRunes(parsed.LatestExcerpt, MaxExcerptRunes)
			if parsed.DiffSummary != nil {
				cp := *parsed.DiffSummary
				cp.TopFiles = append([]string(nil), cp.TopFiles...)
				out.DiffSummary = &cp
			}
			if parsed.LastVerify != nil {
				cp := *parsed.LastVerify
				out.LastVerify = &cp
			}
			if parsed.UpdatedAt > out.UpdatedAt {
				out.UpdatedAt = parsed.UpdatedAt
			}
		}
	}

	// Live diff / verification inputs supersede persisted fallback.
	if in.Diff != nil {
		cp := *in.Diff
		if len(cp.TopFiles) > MaxDiffTopFiles {
			cp.TopFiles = append([]string(nil), cp.TopFiles[:MaxDiffTopFiles]...)
		} else if len(cp.TopFiles) > 0 {
			cp.TopFiles = append([]string(nil), cp.TopFiles...)
		}
		out.DiffSummary = &cp
	}
	if in.LastVerify != nil {
		out.LastVerify = &ADEVerifyBrief{
			RunID:      in.LastVerify.ID,
			Command:    in.LastVerify.Command,
			Status:     in.LastVerify.Status,
			ExitCode:   in.LastVerify.ExitCode,
			Stale:      in.VerifyStale,
			FinishedAt: in.LastVerify.FinishedAt,
		}
		if in.LastVerify.FinishedAt > out.UpdatedAt {
			out.UpdatedAt = in.LastVerify.FinishedAt
		} else if in.LastVerify.StartedAt > out.UpdatedAt {
			out.UpdatedAt = in.LastVerify.StartedAt
		}
	}

	// Pending approvals from codedb + live snapshot fallback, deduplicated.
	isPrimarySession := !hasSession || task.ActiveSessionID == "" || sessionID == "" || sessionID == task.ActiveSessionID || len(in.Detail.Sessions) <= 1
	out.PendingApprovals = collectPendingApprovals(in.PendingApprovals, in.Snapshot, task.ID, sessionID, isPrimarySession)

	// Extract live projection fields from events.TaskSnapshot.
	var snapVersion uint64
	if in.Snapshot != nil {
		snap := in.Snapshot
		snapVersion = snap.Version
		if !snap.UpdatedAt.IsZero() {
			ts := snap.UpdatedAt.UnixMilli()
			if ts > out.UpdatedAt {
				out.UpdatedAt = ts
			}
		}
		if out.Model == "" {
			if modEv, ok := snap.Metadata[events.EventModelsUpdated]; ok {
				if mp, ok := modEv.Payload.(events.ModelsUpdated); ok && mp.Models != nil && mp.Models.CurrentModelID != "" {
					out.Model = mp.Models.CurrentModelID
				}
			}
		}
		out.RecentSteps = extractRecentSteps(snap.Items)
		out.PlanDone, out.PlanTotal = extractPlanCounts(snap.Items)
		out.LatestExcerpt = extractLatestExcerpt(snap)
	}

	// Resolve card state with deterministic precedence.
	var verifyForState *codedb.VerificationRun
	if isPrimarySession {
		verifyForState = in.LastVerify
	}
	out.State = deriveCardState(out.PendingApprovals, verifyForState, in.Snapshot, in.HasLiveSession, sess, hasSession, task, fallback, hasFallback)
	out.CurrentStep = deriveCurrentStep(out, in.Snapshot)

	// Compute elapsed time for active tasks when started timestamp is known.
	if !out.State.IsTerminal() && out.State != StateIdle && out.StartedAt > 0 {
		now := in.Now
		if !now.IsZero() {
			if elapsed := now.UnixMilli() - out.StartedAt; elapsed > 0 {
				out.ElapsedMs = elapsed
			}
		}
	}

	// Version combines snapshot monotonic version and codedb/service revision.
	if hasFallback && snapVersion == 0 && fallback.Version > 0 {
		out.Version = fallback.Version + in.Revision
	} else {
		out.Version = snapVersion + in.Revision
	}

	// Interaction capability flags.
	isChat := out.SessionKind == "" || out.SessionKind == codedb.ChatTab
	out.CanCancelTurn = in.HasLiveSession && isChat && (out.State == StateRunning || out.State == StateStarting || out.State == StateWaitingApproval)
	out.CanSendPrompt = isChat && out.State != StateWaitingApproval && out.State != StateRunning && out.State != StateStarting && out.State != StateVerifying

	return out
}

func resolveSession(detail codehost.TaskDetail, sessionID string) (codedb.TaskSession, bool) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID != "" {
		for _, s := range detail.Sessions {
			if s.ID == sessionID {
				return s, true
			}
		}
		return codedb.TaskSession{}, false
	}
	if active := strings.TrimSpace(detail.Task.ActiveSessionID); active != "" {
		for _, s := range detail.Sessions {
			if s.ID == active {
				return s, true
			}
		}
	}
	if len(detail.Sessions) > 0 {
		return detail.Sessions[0], true
	}
	return codedb.TaskSession{}, false
}

func parsePersistedStatus(raw string, hasLive bool) (ADECardState, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "completed", "done":
		return StateCompleted, true
	case "error", "failed":
		return StateFailed, true
	case "cancelled", "canceled", "stopped", "interrupted":
		return StateCancelled, true
	case "running":
		if hasLive {
			return StateRunning, true
		}
	case "starting":
		if hasLive {
			return StateStarting, true
		}
	}
	return "", false
}

func deriveCardState(
	pending []ADEApprovalBrief,
	lastVerify *codedb.VerificationRun,
	snap *events.TaskSnapshot,
	hasLive bool,
	sess codedb.TaskSession,
	hasSession bool,
	task codedb.Task,
	fallback ADECardSnapshot,
	hasFallback bool,
) ADECardState {
	// 1. Pending approval always preempts.
	if len(pending) > 0 {
		return StateWaitingApproval
	}
	// 2. Active verification takes precedence over idle/completed.
	if lastVerify != nil && lastVerify.Status == codedb.VerificationRunning {
		return StateVerifying
	}
	// 3. Live ACP TaskSnapshot state.
	if snap != nil {
		switch strings.ToLower(strings.TrimSpace(snap.Status)) {
		case "starting":
			return StateStarting
		case "running":
			if len(snap.Items) == 0 && hasLive {
				return StateStarting
			}
			return StateRunning
		case "completed":
			return StateCompleted
		case "error", "failed":
			return StateFailed
		case "cancelled", "canceled", "interrupted":
			return StateCancelled
		case "idle", "":
			if hasLive {
				return StateIdle
			}
		}
	}
	// 4. Persisted terminal summary fallback when process restarted / no live snapshot.
	if hasFallback && fallback.State.IsTerminal() {
		return fallback.State
	}
	// 5. Fallback to session/task persisted status without leaking another session's task status.
	if hasSession && strings.TrimSpace(sess.Status) != "" {
		if st, ok := parsePersistedStatus(sess.Status, hasLive); ok {
			return st
		}
		if strings.EqualFold(strings.TrimSpace(sess.Status), "idle") {
			return StateIdle
		}
	}
	if st, ok := parsePersistedStatus(task.Status, hasLive); ok {
		return st
	}
	return StateIdle
}

func deriveCurrentStep(card ADECardSnapshot, snap *events.TaskSnapshot) string {
	switch card.State {
	case StateWaitingApproval:
		if len(card.PendingApprovals) > 0 {
			title := strings.TrimSpace(card.PendingApprovals[0].Title)
			if title == "" {
				title = card.PendingApprovals[0].ToolName
			}
			return truncateRunes("等待审批："+title, 120)
		}
		return "等待审批"
	case StateVerifying:
		if card.LastVerify != nil && strings.TrimSpace(card.LastVerify.Command) != "" {
			return truncateRunes("验证中："+card.LastVerify.Command, 120)
		}
		return "正在运行验证…"
	case StateStarting:
		return "正在启动引擎会话…"
	case StateRunning:
		for i := len(card.RecentSteps) - 1; i >= 0; i-- {
			st := card.RecentSteps[i]
			if st.Status == string(events.ToolStatusRunning) || st.Status == string(events.ToolStatusPending) {
				label := st.Name
				if st.Title != "" && st.Title != st.Name {
					label = st.Name + " · " + st.Title
				}
				return truncateRunes(label, 120)
			}
		}
		if snap != nil && len(snap.Items) > 0 && snap.Items[len(snap.Items)-1].Kind == "reasoning" {
			return "正在思考…"
		}
		return "正在执行…"
	case StateCompleted:
		return "已完成"
	case StateFailed:
		return "执行失败"
	case StateCancelled:
		return "已中止"
	default:
		if card.SessionKind == codedb.CLITab || card.SessionKind == codedb.ShellTab {
			return "终端任务"
		}
		return "空闲"
	}
}

func collectPendingApprovals(dbApprovals []codedb.Approval, snap *events.TaskSnapshot, taskID, sessionID string, isPrimarySession bool) []ADEApprovalBrief {
	seen := make(map[string]bool)
	var out []ADEApprovalBrief

	for _, a := range dbApprovals {
		if a.State != codedb.ApprovalPending {
			continue
		}
		if a.SessionID != "" {
			if sessionID != "" && a.SessionID != sessionID {
				continue
			}
		} else if !isPrimarySession {
			continue
		}
		if seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		title := strings.TrimSpace(a.Title)
		if title == "" {
			title = a.ToolName
		}
		out = append(out, ADEApprovalBrief{
			ApprovalID:  a.ID,
			TaskID:      firstNonEmpty(a.TaskID, taskID),
			SessionID:   firstNonEmpty(a.SessionID, sessionID),
			ToolCallID:  a.ToolCallID,
			ToolName:    a.ToolName,
			Title:       truncateRunes(title, 120),
			ArgsSummary: summarizePayload(a.PayloadJSON),
			RiskLevel:   classifyApprovalRisk(a.ToolName, title, a.PayloadJSON),
			Options:     parseApprovalOptions(a.OptionsJSON),
			RequestedAt: a.RequestedAt,
		})
	}

	if snap != nil && snap.PendingApproval != nil && snap.PendingApproval.ID != "" && !seen[snap.PendingApproval.ID] {
		pa := snap.PendingApproval
		brief := ADEApprovalBrief{
			ApprovalID: pa.ID,
			TaskID:     taskID,
			SessionID:  sessionID,
			ToolName:   pa.Tool,
			Title:      truncateRunes(pa.Tool, 120),
		}
		if !pa.RequestedAt.IsZero() {
			brief.RequestedAt = pa.RequestedAt.UnixMilli()
		}
		if pa.Event != nil {
			if req, ok := pa.Event.Payload.(events.ApprovalRequested); ok {
				brief.ToolCallID = req.ToolCallID
				brief.ToolName = firstNonEmpty(req.ToolName, pa.Tool)
				brief.Title = truncateRunes(firstNonEmpty(req.Title, req.ToolName, pa.Tool), 120)
				rawPayload := firstNonEmpty(string(req.Arguments), string(req.ToolInput), req.Payload, req.Path)
				brief.ArgsSummary = summarizePayload(rawPayload)
				brief.RiskLevel = classifyApprovalRisk(brief.ToolName, brief.Title, rawPayload)
				brief.Options = append([]events.ApprovalOption(nil), req.Options...)
			}
		}
		if brief.RiskLevel == "" {
			brief.RiskLevel = classifyApprovalRisk(brief.ToolName, brief.Title, brief.ArgsSummary)
		}
		out = append(out, brief)
	}
	return out
}

func parseApprovalOptions(raw string) []events.ApprovalOption {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []approval.PermissionOption
		if err := json.Unmarshal([]byte(trimmed), &list); err == nil && len(list) > 0 {
			out := make([]events.ApprovalOption, 0, len(list))
			for _, opt := range list {
				if opt.ID == "" {
					continue
				}
				label := strings.TrimSpace(opt.Label)
				if label == "" {
					label = opt.ID
				}
				out = append(out, events.ApprovalOption{
					ID:    opt.ID,
					Label: label,
					Kind:  events.ApprovalDecision(opt.Kind),
				})
			}
			return out
		}
	}
	if strings.HasPrefix(trimmed, "{") {
		var m map[string]string
		if err := json.Unmarshal([]byte(trimmed), &m); err == nil && len(m) > 0 {
			order := []struct {
				kind  events.ApprovalDecision
				label string
			}{
				{events.ApprovalAllowOnce, "Allow once"},
				{events.ApprovalAllowAlways, "Always allow"},
				{events.ApprovalRejectOnce, "Reject"},
				{events.ApprovalRejectAlways, "Always reject"},
			}
			var out []events.ApprovalOption
			for _, item := range order {
				if id, ok := m[string(item.kind)]; ok && id != "" {
					out = append(out, events.ApprovalOption{ID: id, Label: item.label, Kind: item.kind})
				}
			}
			return out
		}
	}
	return nil
}

func classifyApprovalRisk(toolName, title, payload string) string {
	combined := strings.ToLower(toolName + " " + title + " " + payload)
	highMarkers := []string{
		"delete", "remove", "rm ", "rm -rf", "rmdir", "drop ", "truncate",
		"git push --force", "git reset --hard", "format ", "shutdown", "reboot",
		"mouse_action", "keyboard_action", "window_control", "ui_invoke",
	}
	for _, m := range highMarkers {
		if strings.Contains(combined, m) {
			return "high"
		}
	}
	medMarkers := []string{"write", "edit", "move", "bash", "shell", "command", "exec", "run", "install"}
	for _, m := range medMarkers {
		if strings.Contains(combined, m) {
			return "medium"
		}
	}
	return "low"
}

type payloadSummaryShape struct {
	Command  string `json:"command"`
	Cmd      string `json:"cmd"`
	Path     string `json:"path"`
	Title    string `json:"title"`
	Target   string `json:"target"`
	RawInput struct {
		Command string `json:"command"`
		Cmd     string `json:"cmd"`
		Path    string `json:"path"`
	} `json:"rawInput"`
}

func summarizePayload(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var s payloadSummaryShape
		if json.Unmarshal([]byte(trimmed), &s) == nil {
			if v := firstNonEmpty(s.RawInput.Command, s.RawInput.Cmd, s.Command, s.Cmd, s.RawInput.Path, s.Path, s.Target, s.Title); v != "" {
				return truncateRunes(v, 160)
			}
		}
	}
	return truncateRunes(trimmed, 160)
}

func extractRecentSteps(items []events.TaskDisplayItem) []ADEStepBrief {
	var all []ADEStepBrief
	for _, it := range items {
		if it.Kind != "tool" || it.Event == nil {
			continue
		}
		id, name, status, output, detail := events.ToolFields(*it.Event)
		if name == "" && detail.Title == "" {
			continue
		}
		var errText string
		if fin, ok := it.Event.Payload.(events.ToolFinished); ok {
			errText = fin.Error
		}
		title := firstNonEmpty(detail.Title, detail.Path, name)
		summary := summarizePayload(string(detail.Arguments))
		if summary == "" && detail.Path != "" {
			summary = detail.Path
		}
		if summary == "" && output != "" {
			summary = truncateRunes(firstLine(output), MaxStepSummaryRunes)
		}
		all = append(all, ADEStepBrief{
			ID:      id,
			Name:    name,
			Title:   truncateRunes(title, 80),
			Status:  string(status),
			Summary: truncateRunes(summary, MaxStepSummaryRunes),
			Error:   truncateRunes(errText, MaxStepSummaryRunes),
		})
	}
	if len(all) > MaxRecentSteps {
		all = all[len(all)-MaxRecentSteps:]
	}
	return all
}

type planEntryJSON struct {
	Content string `json:"content"`
	Text    string `json:"text"`
	Status  string `json:"status"`
}

func extractPlanCounts(items []events.TaskDisplayItem) (done, total int) {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Kind != "plan" {
			continue
		}
		var entries []planEntryJSON
		if err := json.Unmarshal([]byte(items[i].Text), &entries); err != nil {
			continue
		}
		for _, e := range entries {
			if strings.TrimSpace(e.Content) == "" && strings.TrimSpace(e.Text) == "" {
				continue
			}
			total++
			switch strings.ToLower(strings.TrimSpace(e.Status)) {
			case "completed", "done", "success":
				done++
			}
		}
		return done, total
	}
	return 0, 0
}

func extractLatestExcerpt(snap *events.TaskSnapshot) string {
	if snap == nil {
		return ""
	}
	preferError := snap.Status == "error" || snap.Status == "failed"
	if preferError {
		for i := len(snap.Items) - 1; i >= 0; i-- {
			if snap.Items[i].Kind == "error" {
				if txt := strings.TrimSpace(snap.Items[i].Text); txt != "" {
					return truncateRunes(txt, MaxExcerptRunes)
				}
			}
		}
	}
	for i := len(snap.Items) - 1; i >= 0; i-- {
		if snap.Items[i].Kind == "text" {
			if txt := strings.TrimSpace(snap.Items[i].Text); txt != "" {
				return truncateRunes(txt, MaxExcerptRunes)
			}
		}
	}
	if snap.ProjectionError != "" {
		return truncateRunes(snap.ProjectionError, MaxExcerptRunes)
	}
	return ""
}

func firstLine(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
