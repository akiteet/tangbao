package nativeui

import (
	"fmt"
	"github.com/egoist/mygo/ui"
	"strings"
	"sync/atomic"
	"tangbao/internal/acphost"
)

func (a *App) applyACPRefresh(engines []acphost.EngineInfo, managed map[string]bool, managedErr error, updates []acphost.EngineUpdateStatus, updatesErr error) {
	s := &a.settings
	s.engines = engines
	s.acpLoaded = true
	if managedErr != nil {
		s.setCategoryError(settingsCatEngines, "读取引擎管理状态失败："+managedErr.Error())
	} else {
		s.acpManaged = managed
	}
	if updatesErr != nil {
		s.acpUpdateErr = true
		s.acpUpdates = nil
	} else {
		s.acpUpdateErr = false
		s.acpUpdates = make(map[string]acphost.EngineUpdateStatus, len(updates))
		for _, u := range updates {
			s.acpUpdates[u.ID] = u
		}
	}
}

func (a *App) bumpACPRefreshGen() uint64 {
	return atomic.AddUint64(&a.settings.acpRefreshGen, 1)
}

func (a *App) settingsRefreshACP(c *ui.Context, notify bool) {
	a.settingsRunACPQuery(c, "acp-refresh", true, notify, formatACPRefreshToast)
}

func (a *App) settingsScanACP(c *ui.Context, notify bool) {
	a.settingsRunACPQuery(c, "acp-refresh", false, notify, func(_ []acphost.EngineUpdateStatus, managedErr, _ error) string {
		if managedErr != nil {
			return "重新扫描完成，部分状态获取失败"
		}
		return "已重新扫描本机 ACP 引擎"
	})
}

func (a *App) settingsCheckACPUpdates(c *ui.Context) {
	a.settingsRunACPQuery(c, "acp-updates", true, true, formatACPRefreshToast)
}

func (a *App) settingsRunACPQuery(
	c *ui.Context,
	jobName string,
	checkUpdates bool,
	notify bool,
	toastFn func([]acphost.EngineUpdateStatus, error, error) string,
) {
	if a.deps.ACP == nil {
		return
	}
	gen := a.bumpACPRefreshGen()
	a.settingsJob(c, jobName, func() func() {
		engines := a.deps.ACP.DetectAll()
		managed, managedErr := a.deps.ACP.ManagedEngines()
		var updates []acphost.EngineUpdateStatus
		var updatesErr error
		if checkUpdates {
			updates, updatesErr = a.deps.ACP.CheckUpdatesFor(engines)
		}
		custom := a.deps.ACP.ListCustomEngines()
		return func() {
			if atomic.LoadUint64(&a.settings.acpRefreshGen) != gen {
				return
			}
			if checkUpdates {
				a.applyACPRefresh(engines, managed, managedErr, updates, updatesErr)
			} else {
				a.settings.engines = engines
				a.settings.acpLoaded = true
				a.settings.acpManaged = managed
			}
			a.settings.acpCustom = custom
			a.refreshCodeEngines(false)
			if !notify || toastFn == nil {
				return
			}
			a.Notify(toastFn(updates, managedErr, updatesErr))
		}
	})
}

func formatACPRefreshToast(updates []acphost.EngineUpdateStatus, managedErr, updatesErr error) string {
	if updatesErr != nil || managedErr != nil {
		return "刷新引擎状态完成，部分状态检查失败"
	}
	updatable := 0
	unavailable := 0
	for _, u := range updates {
		switch u.Status {
		case "update-available":
			updatable++
		case "unavailable":
			unavailable++
		}
	}
	switch {
	case updatable > 0:
		return fmt.Sprintf("已刷新：发现 %d 个引擎可更新", updatable)
	case unavailable > 0:
		return "已刷新：当前可检查的引擎均为最新版本"
	default:
		return "已刷新：所有引擎均已是最新版本"
	}
}

func engineSourceReason(managed map[string]bool, id string) string {
	prefix := "reason:" + id + ":"
	for k := range managed {
		if strings.HasPrefix(k, prefix) {
			return strings.TrimPrefix(k, prefix)
		}
	}
	return ""
}

func engineUninstallPlan(managed map[string]bool, id string) string {
	prefix := "plan:" + id + ":"
	for k := range managed {
		if strings.HasPrefix(k, prefix) {
			return strings.TrimPrefix(k, prefix)
		}
	}
	return ""
}

func engineUninstallScope(managed map[string]bool, id string) string {
	if managed["scope:"+id+":adapter"] {
		return "adapter"
	}
	if managed["scope:"+id+":engine"] {
		return "engine"
	}
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "claude-code", "codex", "pi":
		return "adapter"
	default:
		return "engine"
	}
}
