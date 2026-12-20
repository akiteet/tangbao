package nativeui

import (
	"errors"
	"strings"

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

func isThoughtConfigOption(opt acphost.ACPConfigOption) bool {
	if opt.Type != "select" {
		return false
	}
	cat := strings.ToLower(strings.TrimSpace(opt.Category))
	id := strings.ToLower(strings.TrimSpace(opt.ID))
	return cat == "thought_level" || id == "thought_level" || id == "reasoning_effort" || id == "effort"
}

func resolveLiveEffortValue(opt acphost.ACPConfigOption, desired string) (string, bool) {
	choices := parseACPConfigChoices(opt.Options)
	if len(choices) == 0 {
		return "", false
	}
	wantRaw := strings.TrimSpace(desired)
	wantNorm := acphost.NormalizeEffortValue(wantRaw)
	for _, ch := range choices {
		if ch.Value == wantRaw {
			return ch.Value, true
		}
	}
	for _, ch := range choices {
		if strings.EqualFold(strings.TrimSpace(ch.Value), wantRaw) {
			return ch.Value, true
		}
	}
	if wantNorm != "" {
		for _, ch := range choices {
			if acphost.NormalizeEffortValue(ch.Value) == wantNorm {
				return ch.Value, true
			}
		}
	}
	return "", false
}

func resolveLiveModelValue(meta acphost.ACPMetadata, options []acphost.ACPConfigOption, desiredModel, desiredEffort string) (modelID string, consumedEffort bool) {
	want := strings.TrimSpace(desiredModel)
	if want == "" {
		return "", false
	}
	var available []acphost.ACPModel
	if meta.Models != nil && len(meta.Models.AvailableModels) > 0 {
		available = meta.Models.AvailableModels
	} else {
		for _, opt := range options {
			if opt.Type == "select" && (opt.Category == "model" || opt.ID == "model") {
				available = parseACPConfigModels(opt.Options)
				break
			}
		}
	}
	if len(available) == 0 {
		return want, false
	}
	wantEffort := acphost.NormalizeEffortValue(desiredEffort)
	// 1. If a separate effort was also requested and the live ACP session exposes
	// inline-variant models (e.g. "gpt-6.2-sol[high]" or "gemini-helium-high"),
	// resolve the exact inline variant directly so model + effort apply atomically.
	if wantEffort != "" {
		wantBase, _, _, _, _ := splitModelAndEffort(acphost.ACPModel{ModelID: want})
		groups := groupACPModels(available)
		for _, grp := range groups {
			if len(grp.Variants) <= 1 {
				continue
			}
			if !strings.EqualFold(grp.BaseKey, want) && !strings.EqualFold(grp.BaseKey, wantBase) {
				continue
			}
			for _, v := range grp.Variants {
				if strings.EqualFold(v.EffortKey, wantEffort) {
					return v.Model.ModelID, true
				}
			}
		}
	}
	// 2. Exact match.
	for _, m := range available {
		if m.ModelID == want {
			return m.ModelID, false
		}
	}
	// 3. Case-insensitive match.
	for _, m := range available {
		if strings.EqualFold(strings.TrimSpace(m.ModelID), want) {
			return m.ModelID, false
		}
	}
	// 4. Base-model match when the live session uses inline variants but no effort was passed.
	groups := groupACPModels(available)
	for _, grp := range groups {
		if strings.EqualFold(grp.BaseKey, want) {
			if def, ok := grp.defaultVariant(); ok {
				return def.Model.ModelID, false
			}
		}
	}
	return want, false
}

// applyCodeConfigSelections applies queued launcher/picker model & effort choices
// against the live ACP session in order, resolving dynamic config option IDs and
// canonical effort aliases so startup selections never silently drop or fail.
func applyCodeConfigSelections(svc *acphost.Service, tabID string, changes []codeConfigSelection) error {
	for i := 0; i < len(changes); i++ {
		c := changes[i]
		meta, options, err := svc.SessionCapabilities(tabID)
		if err != nil {
			return err
		}
		switch c.kind {
		case "model":
			nextEffort := ""
			hasNextEffort := i+1 < len(changes) && (changes[i+1].kind == "thought_level" || (changes[i+1].kind == "option" && isThoughtChoiceID(changes[i+1].id)))
			if hasNextEffort {
				nextEffort = changes[i+1].value
			}
			resolvedModel, consumedEffort := resolveLiveModelValue(meta, options, c.value, nextEffort)
			id := "__acp_model"
			for _, opt := range options {
				if opt.Type == "select" && (opt.Category == "model" || opt.ID == "model") {
					id = opt.ID
					break
				}
			}
			if _, err := svc.SetConfigOption(tabID, id, resolvedModel); err != nil {
				return err
			}
			if consumedEffort && hasNextEffort {
				i++
			}
		case "thought_level":
			var matched *acphost.ACPConfigOption
			if strings.TrimSpace(c.id) != "" {
				for oi := range options {
					if options[oi].ID == c.id && options[oi].Type == "select" {
						opt := options[oi]
						matched = &opt
						break
					}
				}
			}
			if matched == nil {
				for oi := range options {
					if isThoughtConfigOption(options[oi]) {
						opt := options[oi]
						matched = &opt
						break
					}
				}
			}
			if matched == nil {
				continue
			}
			val, ok := resolveLiveEffortValue(*matched, c.value)
			if !ok {
				continue
			}
			if _, err := svc.SetConfigOption(tabID, matched.ID, val); err != nil {
				return err
			}
		case "option":
			id := strings.TrimSpace(c.id)
			val := c.value
			if id == "" {
				continue
			}
			for oi := range options {
				if options[oi].ID == id && isThoughtConfigOption(options[oi]) {
					if resolved, ok := resolveLiveEffortValue(options[oi], val); ok {
						val = resolved
					}
					break
				}
			}
			if _, err := svc.SetConfigOption(tabID, id, val); err != nil {
				return err
			}
		default:
			id := "__acp_" + c.kind
			for _, opt := range options {
				if opt.Category == c.kind || opt.ID == c.kind {
					id = opt.ID
					break
				}
			}
			if id == "" {
				continue
			}
			if _, err := svc.SetConfigOption(tabID, id, c.value); err != nil {
				return err
			}
		}
	}
	return nil
}

func isThoughtChoiceID(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "thought_level", "reasoning_effort", "effort":
		return true
	default:
		return false
	}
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
		applyErr := applyCodeConfigSelections(svc, tabID, changes)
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
