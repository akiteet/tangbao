package nativeui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/git"
)

// Branch history is a transcript of completed work. A new agent receives this
// transcript as context without replaying the original prompts or tool calls.
type codeHistoryEntry struct {
	Role        string             `json:"role"`
	Text        string             `json:"text,omitempty"`
	Name        string             `json:"name,omitempty"`
	Status      string             `json:"status,omitempty"`
	Arguments   string             `json:"arguments,omitempty"`
	Attachments []agent.Attachment `json:"attachments,omitempty"`
}

func codeHistoryPrefix(items []*codeChatItem) (string, error) {
	var entries []codeHistoryEntry
	for _, it := range items {
		e := codeHistoryEntry{Text: it.text}
		switch it.kind {
		case codeItemUser:
			e.Role, e.Attachments = "user", it.attachments
		case codeItemAssistant:
			if it.text == "" {
				continue
			}
			e.Role = "assistant"
		case codeItemTool:
			e.Role, e.Name, e.Arguments, e.Text = "tool", it.toolName, it.toolArgs, it.toolOutput
			e.Status = it.toolStatus
			if it.toolError != "" {
				e.Text += "\n" + it.toolError
			}
			if it.toolDiff != "" {
				e.Text += "\n" + it.toolDiff
			}
		case codeItemNotice:
			e.Role = "notice"
		default:
			continue
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(entries)
	if len(raw) > events.RetainedBytes {
		return "", errors.New("所选历史超过会话容量，无法完整继承")
	}
	return string(raw), err
}

func (a *App) codePrefixItems(raw string) []*codeChatItem {
	var entries []codeHistoryEntry
	if raw == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		a.Notify("读取分叉记录失败：" + err.Error())
		return nil
	}
	items := make([]*codeChatItem, 0, len(entries))
	for _, e := range entries {
		it := &codeChatItem{id: a.nextCodeID(), done: true, text: e.Text, attachments: e.Attachments}
		switch e.Role {
		case "user":
			it.kind = codeItemUser
		case "assistant":
			it.kind = codeItemAssistant
		case "tool":
			it.kind, it.toolName, it.toolArgs, it.toolOutput, it.toolStatus = codeItemTool, e.Name, e.Arguments, e.Text, e.Status
			it.text = ""
		default:
			it.kind = codeItemNotice
		}
		items = append(items, it)
	}
	return items
}

func (a *App) forkCodeHistory(sess *codeSession, end int) {
	task := a.findTaskByTabID(sess.tabID)
	if task == nil || sess.running || sess.starting || end < 1 || end > len(sess.items) {
		return
	}
	prefix, err := codeHistoryPrefix(sess.items[:end])
	if err != nil {
		a.Notify(err.Error())
		return
	}
	req := codehost.CreateSessionReq{EngineID: sess.engineID, Role: sess.role, Title: "分叉会话", HistoryPrefix: prefix}
	for _, ts := range task.Sessions {
		if ts.ID == sess.tabID {
			req.ProviderID, req.Model = ts.ProviderID, ts.Model
			if ts.Title != "" {
				req.Title = ts.Title + " · 分叉"
			}
			break
		}
	}
	if sess.acpModels != nil && sess.acpModels.CurrentModelID != "" {
		req.Model = sess.acpModels.CurrentModelID
	}
	paneID := task.activePaneID
	if owner := findPaneOwningTab(task.paneRoot, sess.tabID); owner != nil {
		paneID = owner.ID
	}
	_, _ = a.createWorkspaceChatTab(task, paneID, req)
}

func (a *App) renderCodeRevertDialog(c *ui.Context, pal cds.Palette, sess *codeSession) {
	if sess.revertItem == 0 {
		return
	}
	index := -1
	for i, it := range sess.items {
		if it.id == sess.revertItem && it.kind == codeItemUser {
			index = i
			break
		}
	}
	if index < 0 || sess.running || sess.starting {
		sess.revertItem = 0
		return
	}
	var patches []string
	for _, it := range sess.items[index:] {
		if it.kind == codeItemTool && it.toolDiff != "" && it.toolStatus == string(events.ToolStatusSuccess) {
			patches = append(patches, it.toolDiff)
		}
	}
	open := true
	cds.ModalShellSized(c, pal, &open, "回退到这条消息之前", 408, 0, func() {
		ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
			message := "原消息将放回输入框。引擎未提供可撤销的文件差异。"
			if len(patches) > 0 {
				message = fmt.Sprintf("原消息将放回输入框。可同时撤销引擎记录的 %d 项文件差异。", len(patches))
			}
			ui.Text(c, message).FontSize(cds.TextFootnote).TextColor(pal.TextSecondary)
			ui.Row(c).FillWidth().Justify(ui.End).Wrap().Gap(cds.Space2).Children(func() {
				if cds.Button(c, pal, "取消", cds.ButtonGhost).Clicked() {
					open = false
				}
				if cds.Button(c, pal, "仅回退对话", cds.ButtonSecondary).Clicked() {
					open = false
					a.revertCodeHistory(sess, index, nil)
				}
				if len(patches) > 0 && cds.Button(c, pal, "同时回退文件", cds.ButtonPrimary).Clicked() {
					open = false
					a.revertCodeHistory(sess, index, patches)
				}
			})
		})
	})
	if !open {
		sess.revertItem = 0
	}
}

func (a *App) revertCodeHistory(sess *codeSession, index int, patches []string) {
	task := a.findTaskByTabID(sess.tabID)
	if task == nil || a.deps.CodeHost == nil || sess.running || sess.starting || index < 0 || index >= len(sess.items) || sess.items[index].kind != codeItemUser {
		return
	}
	prefix, err := codeHistoryPrefix(sess.items[:index])
	if err != nil {
		a.Notify(err.Error())
		return
	}
	user := sess.items[index]
	dir, tabID := task.effectiveCwd(), sess.tabID
	sess.starting = true
	if sess.watcherCancel != nil {
		sess.watcherCancel()
		sess.watcherCancel = nil
		sess.watcherAttached = false
	}
	work := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var err error
		if a.deps.ACP != nil {
			err = a.deps.ACP.StopSession(tabID)
		}
		if err == nil && len(patches) > 0 {
			err = git.ApplySessionPatches(ctx, dir, patches, true)
		}
		if err == nil {
			empty, idle, off := "", "idle", false
			_, err = a.deps.CodeHost.UpdateSessionStatus(ctx, codehost.UpdateSessionStatusReq{SessionID: tabID, HistoryPrefix: &prefix, ExternalSessionRef: &empty, CanResume: &off, StopReason: &empty, Status: &idle})
			if err != nil && len(patches) > 0 {
				undoCtx, finish := context.WithTimeout(context.Background(), 30*time.Second)
				err = errors.Join(err, git.ApplySessionPatches(undoCtx, dir, patches, false))
				finish()
			}
		}
		a.runOnUI(func() {
			if a.code.sessions[tabID] != sess {
				return
			}
			sess.starting = false
			if err != nil {
				a.Notify("回退失败：" + err.Error())
				return
			}
			sess.historyPrefix, sess.externalSessionRef, sess.canResume = prefix, "", false
			sess.lastStreamID, sess.lastSeq = 0, 0
			sess.items = a.codePrefixItems(prefix)
			sess.draft = user.text
			sess.attachments = cds.ComposerAttachments{}
			for _, attachment := range user.attachments {
				sess.attachments.AddPaths(attachment.Path)
			}
			sess.liveCapabilities = false
			sess.stopReason, sess.lastError = "", ""
			sess.plan = nil
			task := a.findTaskByTabID(tabID)
			if task != nil {
				for i := range task.Sessions {
					ts := &task.Sessions[i]
					if ts.ID == tabID {
						ts.HistoryPrefix, ts.ExternalSessionRef, ts.CanResume = prefix, "", false
						ts.Status, ts.StopReason = "idle", ""
						break
					}
				}
			}
			a.invalidateCodeUI()
		})
	}
	if a.win == nil {
		work()
	} else {
		go work()
	}
}
