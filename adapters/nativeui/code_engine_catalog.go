package nativeui

import (
	"tangbao/internal/acphost"
)

func (a *App) refreshCodeEngines(force bool) {
	a.beginCodeEngineRefresh(force, a.runOnUI, a.win != nil)
}

func (a *App) applyCodeEngines(list []acphost.EngineInfo) {
	filtered := append([]acphost.EngineInfo(nil), list...)
	a.code.engines = filtered
	if a.code.selectedEngine == "" || !a.hasVisibleEngine(a.code.selectedEngine) {
		if def := a.settings.engine; def != "" && a.hasVisibleEngine(def) {
			a.code.selectedEngine = def
		} else {
			a.code.selectedEngine = a.pickPreferredVisibleEngine(filtered)
		}
	}
}

func (a *App) beginCodeEngineRefresh(force bool, post func(func()), background bool) {
	if a.deps.ACP == nil {
		a.applyCodeEngines(nil)
		return
	}
	if a.code.enginesLoading {
		a.code.enginesRefreshPending = true
		if force {
			a.code.enginesRefreshForce = true
		}
		return
	}
	if force {
		a.code.capabilities.close()
	}
	a.code.enginesLoading = true
	svc := a.deps.ACP
	load := func() {
		err := svc.BrowseEngines(force, func(list []acphost.EngineInfo) { post(func() { a.applyCodeEngines(list) }) })
		post(func() {
			a.code.enginesLoading = false
			if err != nil {
				a.Notify("读取引擎目录失败：" + err.Error())
			}
			if a.code.enginesRefreshPending {
				nextForce := a.code.enginesRefreshForce
				a.code.enginesRefreshPending = false
				a.code.enginesRefreshForce = false
				a.beginCodeEngineRefresh(nextForce, post, background)
			}
		})
	}
	if background {
		go load()
	} else {
		load()
	}
}
