package nativeui

import (
	"github.com/egoist/mygo/ui"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/provider"
)

func (a *App) botModelOptions() []cds.SelectOption {
	opts := modelOptions(a.bot.providers)
	if len(opts) > 0 && opts[0].Value == "" {
		if defPID, defModel, err := provider.ResolveModel(a.bot.providers, a.settings.defaultModel, "", ""); err == nil && (defPID != "" || defModel != "") {
			var hints []string
			for _, p := range a.bot.providers {
				if p.ID == defPID {
					if strings.TrimSpace(p.Name) != "" {
						hints = append(hints, p.Name)
					}
					break
				}
			}
			if defPID != "" {
				hints = append(hints, defPID)
			}
			if defModel != "" {
				hints = append(hints, defModel)
			}
			opts[0].BrandHint = strings.Join(hints, " ")
		} else if def := strings.TrimSpace(a.settings.defaultModel); def != "" {
			opts[0].BrandHint = def
		}
	}
	return opts
}

func modelOptions(list []provider.ProviderInfo) []cds.SelectOption {
	options := []cds.SelectOption{{Value: "", Label: "跟随全局默认", Group: "默认"}}
	for _, model := range collectDefaultModelOptions(list) {
		options = append(options, cds.SelectOption{Value: model.Value, Label: model.ModelID, Group: model.ProviderName, BrandHint: model.ProviderName + " " + model.ProviderID + " " + model.ModelID})
	}
	return options
}

func botModelValue(bz botCompanionEntry) string {
	if bz.Spec.ProviderID == "" && bz.Spec.Model == "" {
		return ""
	}
	return bz.Spec.ProviderID + "\x00" + bz.Spec.Model
}

func (a *App) chooseBotModel(bz botCompanionEntry, value string, closeMenu bool) {
	providerID, model, _ := strings.Cut(value, "\x00")
	a.selectCompanionModel(bz, providerID, model, closeMenu)
}

func normalizeBotReasoningEffort(raw string) string {
	return provider.NormalizeReasoningEffort(raw)
}

func botEffortOptionsForModel(kind, model string) []cds.SelectOption {
	return botEffortOptionsForModelSpec(kind, provider.ProviderModel{ID: model})
}

func botEffortOptionsForModelSpec(kind string, model provider.ProviderModel) []cds.SelectOption {
	supported := provider.SupportedReasoningEffortsForModel(kind, model)
	if len(supported) == 0 {
		return nil
	}
	out := make([]cds.SelectOption, len(supported))
	for i, opt := range supported {
		out[i] = cds.SelectOption{Value: opt.Value, Label: opt.Label}
	}
	return out
}

func providerModelSpec(p provider.ProviderInfo, modelID string) provider.ProviderModel {
	id := strings.TrimSpace(modelID)
	if id == "" {
		id = strings.TrimSpace(p.Model)
	}
	for _, entry := range p.Models {
		if strings.EqualFold(strings.TrimSpace(entry.ID), id) {
			return entry
		}
	}
	return provider.ProviderModel{ID: id}
}

func (a *App) activeCompanionEffectiveProviderAndModel(bz botCompanionEntry) (provider.ProviderInfo, string) {
	if !a.bot.providersLoaded && a.deps.Providers != nil {
		a.refreshProviders()
	}
	effPID, effModel, err := provider.ResolveModel(a.bot.providers, a.settings.defaultModel, bz.Spec.ProviderID, bz.Spec.Model)
	if err != nil {
		effPID = strings.TrimSpace(bz.Spec.ProviderID)
		effModel = strings.TrimSpace(bz.Spec.Model)
	}
	for _, p := range a.bot.providers {
		if p.ID == effPID {
			return p, effModel
		}
	}
	return provider.ProviderInfo{ID: effPID}, effModel
}

func (a *App) effectiveBotReasoningEffortForModel(bz botCompanionEntry, prov provider.ProviderInfo, model string) string {
	raw := bz.Spec.ReasoningEffort
	if !bz.Spec.ReasoningEffortSet {
		raw = a.bot.reasoningEffort
	}
	return provider.ResolveModelReasoningEffortForModel(prov.Kind, providerModelSpec(prov, model), raw)
}

func (a *App) effectiveBotReasoningEffort(bz botCompanionEntry, kind, model string) string {
	effProv, effModel := a.activeCompanionEffectiveProviderAndModel(bz)
	if strings.EqualFold(effProv.Kind, kind) && strings.EqualFold(strings.TrimSpace(effModel), strings.TrimSpace(model)) {
		return a.effectiveBotReasoningEffortForModel(bz, effProv, model)
	}
	raw := bz.Spec.ReasoningEffort
	if !bz.Spec.ReasoningEffortSet {
		raw = a.bot.reasoningEffort
	}
	return provider.ResolveModelReasoningEffort(kind, model, raw)
}

func (a *App) setCompanionReasoningEffort(bz botCompanionEntry, effort string) {
	effProv, effModel := a.activeCompanionEffectiveProviderAndModel(bz)
	effort = provider.ResolveModelReasoningEffortForModel(effProv.Kind, providerModelSpec(effProv, effModel), effort)
	if a.bot.deletingCompanions[bz.Spec.Slug] {
		return
	}
	updated := bz.Spec
	updated.ReasoningEffort = effort
	updated.ReasoningEffortSet = true
	if bz.PersonaPath != "" {
		content, err := serializeCompanionPersona(updated)
		if err != nil {
			a.bot.permErr = "保存思考强度失败：" + err.Error()
			a.Notify(a.bot.permErr)
			return
		}
		if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
			a.bot.permErr = "保存思考强度失败：" + err.Error()
			a.Notify(a.bot.permErr)
			return
		}
	}
	a.bot.permErr = ""
	a.updateCompanionEntry(updated)
	if a.deps.Tangma != nil {
		a.deps.Tangma.SetCompanionReasoningEffort(bz.Spec.Slug, effort)
	}
	running := false
	if th := a.activeThread(); th != nil && th.running {
		running = true
	}
	if running {
		a.Notify("已切换思考强度，下轮对话后生效")
	}
}

func (a *App) renderCompanionModelCapsule(
	c *ui.Context,
	pal cds.Palette,
	bz botCompanionEntry,
	thread *botThread,
	running bool,
	menuOpen *bool,
	otherMenuOpen *bool,
	placeholder, anchorPrefix string,
	width float32,
	anchorTarget ui.Element,
	centerAnchor bool,
) {
	if placeholder == "" {
		placeholder = "默认模型"
	}
	if anchorPrefix == "" {
		anchorPrefix = "模型 "
	}
	baseLabel := strings.TrimSpace(a.botDisplayModel(bz, thread))
	if baseLabel == "" {
		baseLabel = placeholder
	}
	label := baseLabel
	effProv, effModel := a.activeCompanionEffectiveProviderAndModel(bz)
	options := a.botModelOptions()
	if running && thread != nil && thread.restartSession {
		label += " · 下轮生效"
	}
	wasOpen := menuOpen != nil && *menuOpen
	effSpec := providerModelSpec(effProv, effModel)
	effortOpts := botEffortOptionsForModelSpec(effProv.Kind, effSpec)
	effortVal := a.effectiveBotReasoningEffortForModel(bz, effProv, effModel)
	chosen, changed := cds.ModelCapsule(c, pal, menuOpen, botModelValue(bz), options, cds.ModelCapsuleConfig{
		Label:            label,
		Placeholder:      placeholder,
		AnchorLabel:      anchorPrefix + label,
		Width:            width,
		AnchorTarget:     anchorTarget,
		CenterAnchor:     centerAnchor,
		KeepOpenOnSelect: true,
		EffortLabel:      "思考强度",
		EffortOptions:    effortOpts,
		EffortValue:      effortVal,
		OnEffortSelect: func(val string) {
			a.setCompanionReasoningEffort(bz, val)
		},
	})
	if !wasOpen && menuOpen != nil && *menuOpen {
		if otherMenuOpen != nil {
			*otherMenuOpen = false
		}
		if a.deps.Providers != nil {
			a.reloadProviderCatalog(c)
		}
	}
	if changed {
		a.chooseBotModel(bz, chosen.Value, false)
	}
}

func (a *App) renderTopbarModelChip(c *ui.Context, pal cds.Palette, bz botCompanionEntry, thread *botThread, running bool) {
	a.renderCompanionModelCapsule(
		c, pal, bz, thread, running,
		&a.bot.modelMenuOpen, &a.bot.drawerModelMenuOpen,
		"默认模型", "模型 ", 300, ui.Element{}, false,
	)
}

func (a *App) renderDrawerModelChip(c *ui.Context, pal cds.Palette, bz botCompanionEntry, thread *botThread, running bool, drawerPanel ui.Element) {
	a.renderCompanionModelCapsule(
		c, pal, bz, thread, running,
		&a.bot.drawerModelMenuOpen, &a.bot.modelMenuOpen,
		"跟随全局默认", "抽屉模型 ", 280, drawerPanel, true,
	)
}

func (a *App) botDisplayModel(bz botCompanionEntry, thread *botThread) string {
	if thread != nil && thread.running && !thread.restartSession && strings.TrimSpace(thread.activeModel) != "" {
		return strings.TrimSpace(thread.activeModel)
	}
	if !a.bot.providersLoaded && a.deps.Providers != nil {
		a.refreshProviders()
	}
	if len(a.bot.providers) == 0 && a.deps.Providers == nil {
		return bz.Spec.Model
	}
	_, m, err := provider.ResolveModel(a.bot.providers, a.settings.defaultModel, bz.Spec.ProviderID, bz.Spec.Model)
	if err != nil && bz.Spec.Model != "" {
		return "请重新选择模型"
	}
	return m
}

func (a *App) selectCompanionModel(bz botCompanionEntry, providerID, model string, closeMenu bool) {
	if a.bot.deletingCompanions[bz.Spec.Slug] {
		return
	}
	providerID = strings.TrimSpace(providerID)
	model = strings.TrimSpace(model)
	updated := bz.Spec
	updated.ProviderID = providerID
	updated.Model = model
	if bz.PersonaPath == "" {
		a.bot.permErr = "保存模型配置失败：未找到 persona.md"
		a.Notify(a.bot.permErr)
		return
	}
	content, err := serializeCompanionPersona(updated)
	if err != nil {
		a.bot.permErr = "切换模型失败：" + err.Error()
		a.Notify(a.bot.permErr)
		return
	}
	if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
		a.bot.permErr = "保存模型配置失败：" + err.Error()
		a.Notify(a.bot.permErr)
		return
	}
	a.bot.permErr = ""
	a.updateCompanionEntry(updated)
	activeRunning := false
	if th := a.activeThread(); th != nil {
		activeRunning = th.running
		if !th.running {
			th.activeModel = model
			th.streamModel = model
			th.contextWindow = a.resolveCompanionContextWindow(updated)
		}
	}
	if bz.Spec.ProviderID != providerID || bz.Spec.Model != model {
		a.invalidateBotSessions(bz.Spec.Slug)
	}
	if closeMenu {
		a.bot.modelMenuOpen = false
		a.bot.drawerModelMenuOpen = false
	}
	suffix := ""
	if activeRunning {
		suffix = "，下轮对话后生效"
	}
	if model != "" {
		a.Notify("已切换模型：" + model + suffix)
	} else {
		a.Notify("已恢复跟随默认模型" + suffix)
	}
}

func (a *App) botPaletteItems() []cds.CommandItem {
	a.ensureBotInit()
	a.drainBotUI()
	items := []cds.CommandItem{
		{
			ID:       cmdBotNewCompanion,
			Title:    "新建伙伴",
			Subtitle: "创建一个新的糖包伙伴并生成 persona.md",
			Category: "糖包",
			Icon:     "plus",
		},
	}
	if a.bot.activeCompanion != "" {
		items = append(items,
			cds.CommandItem{
				ID:       cmdBotNewSideChat,
				Title:    "新建侧边会话",
				Subtitle: "在当前伙伴下创建空白侧边对话",
				Category: "糖包",
				Icon:     "branch",
			},
			cds.CommandItem{
				ID:       cmdBotDrawerSoulMemory,
				Title:    "打开人设与记忆",
				Subtitle: "管理伙伴身份、人设与长期记忆",
				Category: "抽屉",
				Icon:     soulIconName(),
			},
			cds.CommandItem{
				ID:       cmdBotDrawerSetting,
				Title:    "打开权限抽屉",
				Subtitle: "配置权限模式与工作区目录",
				Category: "抽屉",
				Icon:     "shield",
			},
			cds.CommandItem{
				ID:       cmdBotDrawerTerm,
				Title:    "切换终端面板",
				Subtitle: "在当前伙伴工作区中打开或关闭嵌入式终端",
				Category: "抽屉",
				Icon:     "terminal",
			},
			cds.CommandItem{
				ID:       cmdBotDrawerFiles,
				Title:    "切换文件面板",
				Subtitle: "在右栏查看当前伙伴工作区文件树",
				Category: "抽屉",
				Icon:     "folder",
			},
		)
	}
	for _, bz := range a.bot.companions {
		items = append(items, cds.CommandItem{
			ID:       cmdBotSelectPrefix + bz.Spec.Slug,
			Title:    "切换到伙伴：" + bz.DisplayName,
			Subtitle: bz.Spec.Slug,
			Category: "伙伴",
			Icon:     "chat",
		})
	}
	return items
}

func (a *App) onBotCommand(id string) bool {
	a.ensureBotInit()
	a.drainBotUI()
	switch id {
	case cmdBotNewCompanion:
		a.workspace = cds.WorkspaceChat
		a.openCreateCompanionModal()
		return true
	case cmdBotNewSideChat:
		a.workspace = cds.WorkspaceChat
		if a.bot.activeCompanion != "" {
			a.createSideChat(a.bot.activeCompanion, "", "")
		}
		return true
	case cmdBotDrawerSoulMemory:
		a.workspace = cds.WorkspaceChat
		a.toggleSoulMemoryDrawer()
		return true
	case cmdBotDrawerSetting:
		a.workspace = cds.WorkspaceChat
		a.toggleBotDrawer(botDrawerPermissions)
		return true
	case cmdBotDrawerTerm:
		a.workspace = cds.WorkspaceChat
		a.toggleBotTerminal()
		return true
	case cmdBotDrawerFiles:
		a.workspace = cds.WorkspaceChat
		a.toggleBotFiles()
		return true
	}
	if slug, ok := strings.CutPrefix(id, cmdBotSelectPrefix); ok && slug != "" {
		a.workspace = cds.WorkspaceChat
		a.selectCompanion(slug)
		return true
	}
	return false
}
