package nativeui

import (
	"errors"

	"tangbao/internal/acphost"
)

type codeConfigSelection struct{ kind, id, value string }

func (a *App) setCodeACPModel(_ *codeTask, sess *codeSession, model string) {
	a.queueCodeSettings(sess, codeConfigSelection{kind: "model", value: model})
}

// Cached selections are applied against the live engine in selection order.
// A failed model change also cancels its dependent reasoning choice.
func (a *App) queueCodeSettings(sess *codeSession, changes ...codeConfigSelection) {
	sess.pendingChoices = append(sess.pendingChoices, changes...)
	if !sess.liveCapabilities && !sess.starting && a.deps.ACP != nil {
		task := a.findTaskByID(sess.taskID)
		if task == nil {
			task = a.activeCodeTask()
		}
		var eng acphost.EngineInfo
		ok := false
		if sess.engineID != "" {
			eng, ok = a.codeEngineByID(sess.engineID)
		}
		if !ok {
			eng, ok = a.codeActiveEngine(task)
		}
		if ok && task != nil {
			a.startCodeACPSessionForTab(task, sess.tabID, eng)
		}
	}
	a.flushCodeSettings(sess)
}

func (a *App) flushCodeSettings(sess *codeSession) {
	if !sess.liveCapabilities || sess.applyingChoices || len(sess.pendingChoices) == 0 {
		return
	}
	svc := a.deps.ACP
	changes := sess.pendingChoices
	sess.pendingChoices = nil
	sess.applyingChoices = true
	tabID := sess.tabID
	apply := func() {
		var applyErr error
		for _, c := range changes {
			_, options, err := svc.SessionCapabilities(tabID)
			if err != nil {
				applyErr = err
				break
			}
			id := c.id
			if c.kind != "option" {
				id = "__acp_" + c.kind
				for _, opt := range options {
					if opt.Category == c.kind || opt.ID == c.kind {
						id = opt.ID
						break
					}
				}
			}
			if id == "" {
				continue
			}
			if _, err := svc.SetConfigOption(tabID, id, c.value); err != nil {
				applyErr = err
				break
			}
		}
		meta, opts, readErr := svc.SessionCapabilities(tabID)
		a.runOnUI(func() {
			sess.applyingChoices = false
			if readErr == nil {
				sess.acpModels, sess.acpModes, sess.configOptions = meta.Models, meta.Modes, opts
			}
			if err := errors.Join(applyErr, readErr); err != nil {
				sess.pendingChoices = nil
				if readErr != nil || !svc.HasSession(tabID) {
					sess.lastError = err.Error()
				}
				a.Notify("设置引擎失败：" + err.Error())
				return
			}
			sess.lastError = ""
			a.flushCodeSettings(sess)
		})
	}
	if a.win == nil {
		apply()
	} else {
		go apply()
	}
}
