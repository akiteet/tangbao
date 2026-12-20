package nativeui

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/provider"
	"tangbao/internal/tangma"
	"unicode/utf8"
)

// --- Pure Helpers & Atomic File I/O ---

func serializeCompanionPersona(spec tangma.CompanionSpec) (string, error) {
	return tangma.FormatCompanionPersona(spec)
}

type botFilePathLockEntry struct {
	mu   sync.Mutex
	refs int
}

var botFilePathLocks = struct {
	sync.Mutex
	entries map[string]*botFilePathLockEntry
}{
	entries: make(map[string]*botFilePathLockEntry),
}

func acquireBotFileLock(path string) func() {
	key := filepath.Clean(path)
	if os.PathSeparator == '\\' {
		key = strings.ToLower(key)
	}
	botFilePathLocks.Lock()
	entry, ok := botFilePathLocks.entries[key]
	if !ok {
		entry = &botFilePathLockEntry{}
		botFilePathLocks.entries[key] = entry
	}
	entry.refs++
	botFilePathLocks.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		botFilePathLocks.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(botFilePathLocks.entries, key)
		}
		botFilePathLocks.Unlock()
	}
}

func writeFileAtomic0600(path string, data []byte) error {
	unlock := acquireBotFileLock(path)
	defer unlock()
	// CompanionSpec only models the fields used by the app. Retain any other
	// frontmatter blocks already present in the file when rewriting it.
	original, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && strings.HasPrefix(string(data), "---\n") {
		raw := strings.ReplaceAll(strings.TrimPrefix(string(original), "\ufeff"), "\r\n", "\n")
		if strings.HasPrefix(raw, "---\n") {
			var extra strings.Builder
			keep := false
			for _, line := range strings.Split(raw[len("---\n"):], "\n") {
				if line == "---" {
					break
				}
				if line != "" && line[0] != ' ' && line[0] != '\t' && !strings.HasPrefix(line, "#") {
					key, _, ok := strings.Cut(line, ":")
					if ok {
						switch strings.TrimSpace(key) {
						case "name", "avatar_shape", "avatar_color", "avatar_glyph", "provider_id", "model", "reasoning_effort", "permission_mode", "workspace_roots",
							"cap_computer_control", "cap_web_access", "cap_shell_exec", "cap_local_open",
							"disabled_skills":
							keep = false
						default:
							keep = true
						}
					}
				}
				if keep {
					extra.WriteString(line)
					extra.WriteByte('\n')
				}
			}
			if extra.Len() > 0 {
				data = []byte("---\n" + extra.String() + string(data[len("---\n"):]))
			}
		}
	}
	return writeBotFileAtomic(path, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

func writeBotFileAtomic(path string, write func(io.Writer) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tangbao-*.tmp")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	defer os.Remove(tmpName)
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if err := write(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return nil
}

func parseCompanionTabID(tabID string) (slug, chat string, ok bool) {
	if !strings.HasPrefix(tabID, "companion:") {
		return "", "", false
	}
	parts := strings.Split(tabID, ":")
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func defaultSideChatTitle(tabID string) string {
	_, chat, ok := parseCompanionTabID(tabID)
	if !ok {
		return "侧边会话"
	}
	suffix := strings.TrimPrefix(chat, "side-")
	if len(suffix) > 6 {
		suffix = suffix[:6]
	}
	if suffix == "" {
		return "侧边会话"
	}
	return "侧边会话 · " + suffix
}

func convertAgentMessages(msgs []agent.Message) []botMessage {
	out := make([]botMessage, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case "user":
			out = append(out, botMessage{
				Role:        "user",
				Content:     m.Content,
				Attachments: m.Attachments,
				Reasoning:   m.Reasoning,
				MsgID:       m.MsgID,
				Lane:        events.Lane(m.Lane),
			})
		case "assistant":
			bm := botMessage{
				Role:         "assistant",
				Content:      m.Content,
				Reasoning:    m.Reasoning,
				ThinkingOpen: false,
				MsgID:        m.MsgID,
				StopReason:   string(m.StopReason),
				Lane:         events.Lane(m.Lane),
			}
			for _, tc := range m.ToolCalls {
				bm.Tools = append(bm.Tools, botToolCall{
					ID:     tc.ID,
					Name:   tc.Name,
					Status: events.ToolStatusSuccess,
					Args:   compactRawJSON(tc.Input),
				})
			}
			out = append(out, bm)
		case "tool":
			if len(out) > 0 && out[len(out)-1].Role == "assistant" {
				last := &out[len(out)-1]
				if idx := findToolIndex(last.Tools, m.ToolCallID); idx >= 0 {
					last.Tools[idx].Output = truncateToolOutput(m.Content)
				} else {
					name := m.ToolName
					if name == "" {
						name = "工具"
					}
					last.Tools = append(last.Tools, botToolCall{
						ID:     m.ToolCallID,
						Name:   name,
						Status: events.ToolStatusSuccess,
						Output: truncateToolOutput(m.Content),
					})
				}
			}
		case "system":
			// Seamless infinite context: hide context_summary and pinned_facts system markers from chat transcript.
			continue
		}
	}
	return out
}

func upsertToolCall(list *[]botToolCall, item botToolCall) {
	for i := range *list {
		if (*list)[i].ID == item.ID {
			if item.Name != "" {
				(*list)[i].Name = item.Name
			}
			if item.Title != "" {
				(*list)[i].Title = item.Title
			}
			if item.Status != "" {
				(*list)[i].Status = item.Status
			}
			if item.Args != "" {
				(*list)[i].Args = item.Args
			}
			if item.Output != "" {
				(*list)[i].Output = item.Output
			}
			return
		}
	}
	*list = append(*list, item)
}

func findToolIndex(list []botToolCall, id string) int {
	if id == "" {
		return -1
	}
	for i := range list {
		if list[i].ID == id {
			return i
		}
	}
	return -1
}

func upsertApprovalItem(list *[]botApprovalItem, item botApprovalItem) {
	for i := range *list {
		if (*list)[i].ID == item.ID {
			(*list)[i] = item
			return
		}
	}
	*list = append(*list, item)
}

func updateApprovalState(th *botThread, approvalID string, state cds.ApprovalState) {
	for i := range th.liveApprovals {
		if th.liveApprovals[i].ID == approvalID {
			th.liveApprovals[i].State = state
		}
	}
	for mi := range th.messages {
		for ai := range th.messages[mi].Approvals {
			if th.messages[mi].Approvals[ai].ID == approvalID {
				th.messages[mi].Approvals[ai].State = state
			}
		}
	}
}

func hasPendingApprovals(th *botThread) bool {
	for _, ap := range th.liveApprovals {
		if ap.State == cds.ApprovalPending {
			return true
		}
	}
	return false
}

func mapApprovalResolution(status events.ApprovalResolution, decision events.ApprovalDecision) cds.ApprovalState {
	switch status {
	case events.ApprovalApproved:
		if decision == events.ApprovalAllowAlways {
			return cds.ApprovalAlways
		}
		return cds.ApprovalApproved
	case events.ApprovalCancelled:
		return cds.ApprovalCancelled
	default:
		return cds.ApprovalDenied
	}
}

func mapToolStatusForCDS(status events.ToolStatus) string {
	switch status {
	case events.ToolStatusPending:
		return "pending"
	case events.ToolStatusRunning:
		return "running"
	case events.ToolStatusSuccess:
		return "success"
	case events.ToolStatusError, events.ToolStatusCancelled:
		return "error"
	default:
		return "running"
	}
}

func formatApprovalArgs(p events.ApprovalRequested) string {
	if len(p.ToolInput) > 0 {
		return prettyJSON(p.ToolInput)
	}
	if len(p.Arguments) > 0 {
		return prettyJSON(p.Arguments)
	}
	if strings.TrimSpace(p.Payload) != "" {
		return p.Payload
	}
	if strings.TrimSpace(p.Path) != "" {
		return "路径：" + p.Path
	}
	return ""
}

func prettyJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var out bytes.Buffer
	if err := json.Indent(&out, trimmed, "", "  "); err == nil {
		return out.String()
	}
	return string(trimmed)
}

func compactRawJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var out bytes.Buffer
	s := string(trimmed)
	if err := json.Compact(&out, trimmed); err == nil {
		s = out.String()
	}
	runes := []rune(s)
	if len(runes) > 512 {
		return string(runes[:512]) + "…"
	}
	return s
}

func truncateToolOutput(s string) string {
	if len(s) <= botToolOutputMaxBytes {
		return s
	}
	trimmed := s[len(s)-botToolOutputMaxBytes:]
	for len(trimmed) > 0 && !utf8.RuneStart(trimmed[0]) {
		trimmed = trimmed[1:]
	}
	return "…（输出已截断）\n" + trimmed
}

func firstLinePreview(s string, maxRunes int) string {
	for line := range strings.SplitSeq(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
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

func parsePlanEntries(raw json.RawMessage) []botPlanItem {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var entries []struct {
		Text    string `json:"text"`
		Content string `json:"content"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	out := make([]botPlanItem, 0, len(entries))
	for _, e := range entries {
		text := strings.TrimSpace(e.Text)
		if text == "" {
			text = strings.TrimSpace(e.Content)
		}
		if text == "" {
			continue
		}
		out = append(out, botPlanItem{
			Text:   text,
			Status: strings.TrimSpace(e.Status),
		})
	}
	return out
}

func planStatusKind(status string) cds.StatusKind {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done":
		return cds.StatusSuccess
	case "in_progress", "running":
		return cds.StatusRunning
	case "failed", "error":
		return cds.StatusError
	default:
		return cds.StatusPending
	}
}

func localizeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "user":
		return "用户"
	case "assistant":
		return "助手"
	case "tool":
		return "工具"
	case "system":
		return "系统"
	default:
		return "消息"
	}
}

func localizeStartOrSendError(err error) (string, string) {
	raw := err.Error()
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "no provider selected"),
		strings.Contains(lower, "no api key"),
		strings.Contains(lower, "no model configured"),
		strings.Contains(lower, "provider resolver unavailable"),
		strings.Contains(lower, "provider not found"):
		return "尚未配置可用的模型服务商、密钥或默认模型，请前往设置完成配置。", "settings"
	case strings.Contains(lower, "workspace_roots"),
		strings.Contains(lower, "select a workspace"),
		strings.Contains(lower, "workspace root"):
		return "当前伙伴尚未配置有效的工作区目录，请在右侧「权限」中添加工作区目录。", "workspace"
	default:
		return localizeBackendError(err), ""
	}
}

func localizeBackendError(err error) string {
	if err == nil {
		return ""
	}
	raw := err.Error()
	lower := strings.ToLower(raw)
	switch {
	case errors.Is(err, os.ErrPermission):
		return "没有访问权限"
	case errors.Is(err, os.ErrNotExist):
		return "文件或目录不存在"
	case strings.Contains(lower, "msg_id") && strings.Contains(lower, "not found"):
		return "找不到分支起点，消息可能已被清理"
	case strings.Contains(lower, "decision not offered"):
		return "当前审批请求不支持此操作"
	case strings.Contains(lower, "memory engine unavailable"):
		return "记忆引擎不可用"
	case strings.Contains(lower, "engine session busy"), strings.Contains(lower, "source chat is busy"):
		return "当前会话正在运行，请等待完成后重试"
	case strings.Contains(lower, "approval not pending"):
		return "该审批请求已处理或已过期"
	case strings.Contains(lower, "terminal working directory unavailable"),
		strings.Contains(lower, "terminal working directory required"):
		return "终端工作目录不可用，请检查工作区目录配置"
	case strings.Contains(lower, "no supported terminal shell found"):
		return "未检测到可用的本地终端程序"
	case strings.Contains(lower, "keyword recall requires a search index"):
		return "记忆搜索索引未启用"
	default:
		return raw
	}
}

func configuredModel(providers []provider.ProviderInfo, id, model string) provider.ProviderModel {
	for _, p := range providers {
		if p.ID != id || !p.Enabled {
			continue
		}
		if model == "" {
			model = p.Model
		}
		for _, entry := range p.Models {
			if entry.ID == model {
				return entry
			}
		}
		return provider.ProviderModel{ID: model}
	}
	return provider.ProviderModel{ID: model}
}

func configuredModelSupportsImages(providers []provider.ProviderInfo, id, model string) bool {
	entry := configuredModel(providers, id, model)
	return entry.Images != nil && *entry.Images
}
