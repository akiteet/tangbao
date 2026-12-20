package nativeui

import (
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/events"
	"tangbao/internal/provider"
	"tangbao/internal/tangma"
)

func startBotSession(svc *tangma.Service, tabID, providerID, model string, restart bool) error {
	pid, current, exists := svc.SessionModel(tabID)
	if restart || (exists && providerID != "" && (pid != providerID || (model != "" && model != current))) {
		if err := stopAndCloseBotSession(svc, tabID, "configuration_changed"); err != nil {
			return err
		}
	}
	if svc.HasSession(tabID) {
		return nil
	}
	started, err := svc.Start(tabID, "", providerID, model)
	if err != nil {
		return err
	}
	return svc.Register(tabID, started)
}

func stopAndCloseBotSession(svc *tangma.Service, tabID, source string) error {
	if svc == nil || !svc.HasSession(tabID) {
		return nil
	}
	if done := svc.Stop(tabID, source); done != nil {
		<-done
	}
	return svc.Close(tabID)
}

func (a *App) invalidateBotSessions(slug string) {
	svc := a.deps.Tangma
	if svc == nil {
		return
	}
	prefix := "companion:" + slug + ":"
	for tabID, th := range a.bot.threads {
		if strings.HasPrefix(tabID, prefix) {
			th.restartSession = true
		}
	}
	for _, tabID := range svc.Tabs() {
		if strings.HasPrefix(tabID, prefix) {
			a.ensureThread(tabID).restartSession = true
		}
	}
}

func (a *App) botRunModel(spec tangma.CompanionSpec) (providerID, model string) {
	if a.deps.Providers != nil {
		p, m, _ := provider.ResolveModel(a.bot.providers, a.settings.defaultModel, spec.ProviderID, spec.Model)
		return p, m
	}
	providerID, model = strings.TrimSpace(spec.ProviderID), strings.TrimSpace(spec.Model)
	if providerID == "" && a.deps.Tangma != nil {
		if restore := a.deps.Tangma.Deps.Start.RestoreProvider; restore != nil {
			providerID = strings.TrimSpace(restore())
		}
	}
	if providerID == "" {
		return a.resolveFallbackProvider(model)
	}
	return providerID, model
}

func (a *App) resolveTurnDeps(tabID string, svc *tangma.Service) tangma.Deps {
	turnDeps := svc.Deps
	if a.deps.TangmaTurnDeps != nil {
		td := a.deps.TangmaTurnDeps(tabID)
		if td.Emit == nil {
			td.Emit = svc.Deps.Emit
		}
		if td.StateDir == "" {
			td.StateDir = svc.Deps.StateDir
		}
		if td.Memory == nil {
			td.Memory = svc.Deps.Memory
		}
		if td.Index == nil {
			td.Index = svc.Deps.Index
		}
		turnDeps = td
	}
	return turnDeps
}

func (a *App) refreshProviders() {
	if a.deps.Providers == nil {
		a.bot.providersLoaded = false
		a.bot.providers = nil
		return
	}
	if list, err := a.deps.Providers.List(); err == nil {
		a.bot.providersLoaded = true
		a.bot.providers = list
	}
}

func (a *App) resolveFallbackProvider(currentModel string) (string, string) {
	a.refreshProviders()
	for _, p := range a.bot.providers {
		if p.Enabled && p.Configured {
			m := currentModel
			if m == "" {
				m = p.Model
			}
			return p.ID, m
		}
	}
	return "", currentModel
}

func (a *App) isProviderUnconfigured(spec tangma.CompanionSpec) bool {
	if strings.TrimSpace(spec.ProviderID) != "" {
		return false
	}
	if a.deps.Providers == nil {
		return false
	}
	if !a.bot.providersLoaded {
		a.refreshProviders()
	}
	for _, p := range a.bot.providers {
		if p.Enabled && p.Configured {
			return false
		}
	}
	if a.deps.Tangma != nil && a.deps.Tangma.Deps.Start.RestoreProvider != nil {
		if strings.TrimSpace(a.deps.Tangma.Deps.Start.RestoreProvider()) != "" {
			return false
		}
	}
	return true
}

func (a *App) resolveBotRunPhase(th *botThread) (cds.RunPhase, string) {
	if th == nil || !th.running {
		return cds.RunPhaseIdle, ""
	}
	if th.stopping || th.deleting {
		return cds.RunPhaseStopping, ""
	}
	if hasPendingApprovals(th) {
		return cds.RunPhasePending, ""
	}

	var toolName, livePhase string
	for i := len(th.streamTools) - 1; i >= 0; i-- {
		st := th.streamTools[i].Status
		if st == events.ToolStatusRunning || st == events.ToolStatusPending {
			toolName = strings.TrimSpace(th.streamTools[i].Title)
			if toolName == "" {
				toolName = strings.TrimSpace(th.streamTools[i].Name)
			}
			break
		}
	}
	if a.deps.Tangma != nil && a.deps.Tangma.HasSession(th.tabID) {
		if live, err := a.deps.Tangma.LiveContext(th.tabID); err == nil {
			if toolName == "" {
				toolName = strings.TrimSpace(live.ToolName)
			}
			livePhase = live.Phase
		}
	}
	if toolName != "" {
		return cds.RunPhaseTool, toolName
	}
	if th.reasoningStreaming {
		return cds.RunPhaseThinking, ""
	}
	if cds.TrimMarkdown(th.streamText) != "" {
		return cds.RunPhaseResponding, ""
	}
	if th.reflexActive && !th.deepActive {
		return cds.RunPhaseReflex, ""
	}
	if livePhase == "pivoting" {
		return cds.RunPhaseReflex, ""
	}
	if livePhase == "starting" {
		return cds.RunPhaseStarting, ""
	}
	return cds.RunPhaseWorking, ""
}
