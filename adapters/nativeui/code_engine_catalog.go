package nativeui

import (
	"tangbao/internal/acphost"
)

func (a *App) refreshCodeEngines(force bool) {
	a.beginCodeEngineRefresh(force, a.runOnUI, a.win != nil)
}

func (a *App) beginCodeEngineRefresh(force bool, post func(func()), background bool) {
	apply := func(list []acphost.EngineInfo) {
		filtered := make([]acphost.EngineInfo, 0, len(list))
		for _, eng := range list {
			if isRemovedNativeEngine(eng.ID, eng.Kind) {
				continue
			}
			filtered = append(filtered, eng)
		}
		a.code.engines = filtered
		if a.code.selectedEngine == "" || isRemovedNativeEngine(a.code.selectedEngine, "") || !a.hasVisibleEngine(a.code.selectedEngine) {
			if def := a.settings.engine; def != "" && !isRemovedNativeEngine(def, "") && a.hasVisibleEngine(def) {
				a.code.selectedEngine = def
			} else {
				a.code.selectedEngine = a.pickPreferredVisibleEngine(filtered)
			}
		}
	}
	if a.deps.ACP == nil {
		apply(nil)
		return
	}
	if a.code.enginesLoading {
		return
	}
	if force {
		a.code.capabilities.close()
	}
	a.code.enginesLoading = true
	svc := a.deps.ACP
	load := func() {
		err := svc.BrowseEngines(force, func(list []acphost.EngineInfo) { post(func() { apply(list) }) })
		post(func() {
			a.code.enginesLoading = false
			if err != nil {
				a.Notify("读取引擎目录失败：" + err.Error())
			}
		})
	}
	if background {
		go load()
	} else {
		load()
	}
}
