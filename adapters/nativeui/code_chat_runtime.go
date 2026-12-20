package nativeui

import (
	"encoding/json"
	"strings"
	"time"
	"tangbao/internal/acphost"
)

func (a *App) hydrateCodeACPMetadata(acpSvc *acphost.Service, tabID string, finishLabel string) {
	if acpSvc == nil || tabID == "" {
		return
	}
	meta, opts, err := acpSvc.SessionCapabilities(tabID)
	a.runOnUI(func() {
		if err != nil {
			a.Notify("读取引擎能力失败：" + err.Error())
			if s := a.code.sessions[tabID]; s != nil {
				s.starting = false
				if !s.running {
					s.turnStartedAt = time.Time{}
				}
				s.lastError = err.Error()
			}
			return
		}
		s := a.code.sessions[tabID]
		if s != nil {
			s.liveCapabilities = true
			s.acpModels, s.acpModes, s.configOptions = meta.Models, meta.Modes, opts
			if len(meta.AvailableCommands) > 0 {
				var cmds []codeSlashCommand
				if err := json.Unmarshal(meta.AvailableCommands, &cmds); err != nil {
					a.Notify("引擎命令格式错误：" + err.Error())
				} else if len(cmds) > 0 {
					s.availableCommands = cmds
				}
			}
			if finishLabel != "" {
				s.starting = false
				if !s.running {
					s.turnStartedAt = time.Time{}
				}
				s.lastError = ""
				s.stopReason = ""
			}
			a.flushCodeSettings(s)
		}
		if finishLabel != "" {
			a.Notify("已启动引擎会话：" + finishLabel)
		}
	})
}

func (a *App) startCodeACPSession(task *codeTask, eng acphost.EngineInfo) {
	if task == nil {
		return
	}
	a.startCodeACPSessionForTab(task, task.TabID, eng)
}

func (a *App) startCodeACPSessionForTab(task *codeTask, tabID string, eng acphost.EngineInfo) {
	if task == nil || a.deps.ACP == nil {
		return
	}
	if tabID == "" {
		tabID = task.TabID
	}
	if tabID == "" {
		return
	}
	sess := a.ensureCodeSession(tabID)
	if sess == nil || sess.starting || sess.running {
		return
	}
	if a.deps.ACP.HasSession(tabID) {
		return
	}
	if task.EngineID == "" && tabID == task.TabID {
		task.EngineID = eng.ID
	}
	sess.starting = true
	sess.lastError = ""
	sess.stopReason = ""
	engLabel := eng.Label
	if engLabel == "" {
		engLabel = eng.ID
	}
	acpSvc := a.deps.ACP
	sink := a.codeEventSink()
	taskCwd := task.effectiveCwd()
	engineID := eng.ID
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

	run := func() {
		_, err := acpSvc.StartSessionWithOptions(tabID, taskCwd, engineID, providerID, modelID, sessOpts)
		if err != nil {
			a.runOnUI(func() {
				if s := a.code.sessions[tabID]; s != nil {
					s.starting = false
					if !s.running {
						s.turnStartedAt = time.Time{}
					}
					s.lastError = err.Error()
					s.items = append(s.items, &codeChatItem{
						id:   a.nextCodeID(),
						kind: codeItemNotice,
						text: "启动引擎会话失败：" + err.Error(),
						done: true,
					})
				}
				a.Notify("启动引擎会话失败：" + err.Error())
			})
			return
		}
		if sessOpts.ReplayHistory {
			if snap, snapErr := acpSvc.TaskSnapshot(tabID); snapErr == nil {
				a.runOnUI(func() {
					if s := a.code.sessions[tabID]; s != nil {
						a.applyTaskSnapshotToSession(task, s, snap)
					}
				})
			}
		}
		if !watching {
			cancel, wErr := acpSvc.AttachWatcher(tabID, sink)
			if wErr != nil {
				a.runOnUI(func() {
					sess.starting = false
					if !sess.running {
						sess.turnStartedAt = time.Time{}
					}
					sess.lastError = wErr.Error()
					a.Notify(wErr.Error())
				})
				return
			}
			{
				if a.code.termClosed.Load() {
					cancel()
				} else {
					a.runOnUI(func() {
						s := a.code.sessions[tabID]
						if a.code.termClosed.Load() || s == nil {
							cancel()
							return
						}
						if s.watcherCancel != nil {
							s.watcherCancel()
						}
						s.watcherAttached = true
						s.watcherCancel = cancel
					})
				}
			}
		}
		a.hydrateCodeACPMetadata(acpSvc, tabID, engLabel)
	}

	if a.win == nil {
		run()
	} else {
		go run()
	}
}

func (t *codeTask) codeSessionModel(tabID string) (provider, model string) {
	for _, tab := range t.Sessions {
		if tab.ID == tabID {
			return tab.ProviderID, tab.Model
		}
	}
	return "", ""
}

func (a *App) codeResumeSessionID(task *codeTask, tabID string, sess *codeSession) string {
	if sess != nil {
		if id := strings.TrimSpace(sess.externalSessionRef); id != "" {
			return id
		}
	}
	if task != nil {
		for _, ts := range task.Sessions {
			if ts.ID == tabID {
				if id := strings.TrimSpace(ts.ExternalSessionRef); id != "" {
					return id
				}
			}
		}
	}
	return ""
}
