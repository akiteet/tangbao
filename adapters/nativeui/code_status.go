package nativeui

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
	"tangbao/internal/events"
)

// ---------- Topbar ----------

func (a *App) codeTopbarTitle() string {
	a.ensureCodeInit()
	task := a.activeCodeTask()
	if task != nil {
		projName := strings.TrimSpace(a.projectDisplayName(task.ProjectPath))
		title := strings.TrimSpace(task.Title)
		var parts []string
		if projName != "" {
			parts = append(parts, projName)
		}
		if title != "" && !strings.EqualFold(title, projName) {
			parts = append(parts, title)
		}
		// Append git branch or isolated worktree indicator ONLY when distinct from project/task name.
		if branch := strings.TrimSpace(task.GitBranch); branch != "" && !strings.EqualFold(branch, projName) && !strings.EqualFold(branch, title) {
			parts = append(parts, branch)
		} else if task.WorkspaceKind == codedb.WorkspaceKindManagedWorktree {
			wtBase := filepath.Base(filepath.Clean(task.effectiveCwd()))
			if wtBase != "" && !strings.EqualFold(wtBase, projName) {
				parts = append(parts, wtBase)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " · ")
		}
	}
	if projName := a.projectDisplayName(a.code.activeProject); projName != "" {
		return projName
	}
	return "糖码工作区"
}

func (a *App) resolveCodeRunPhase(task *codeTask) (cds.RunPhase, string) {
	if task == nil {
		return cds.RunPhaseIdle, ""
	}
	if task.ActiveTermTabID != "" {
		if tt := a.findWorkspaceTermTab(task.ID, task.ActiveTermTabID); tt != nil && tt.state == codeTermLoading {
			return cds.RunPhaseStarting, "终端启动中"
		}
		return cds.RunPhaseIdle, ""
	}
	tabID := task.ActiveSessionID
	if tabID == "" {
		tabID = task.TabID
	}
	sess := a.code.sessions[tabID]
	if sess == nil && task.TabID != "" {
		sess = a.code.sessions[task.TabID]
	}
	if sess == nil {
		return cds.RunPhaseIdle, ""
	}
	if sess.pendingQuestion {
		return cds.RunPhasePending, "等待回复"
	}
	for i := len(sess.items) - 1; i >= 0; i-- {
		it := sess.items[i]
		if it != nil && it.approval != nil && it.approval.State == cds.ApprovalPending {
			return cds.RunPhasePending, "等待确认"
		}
	}
	if sess.starting {
		return cds.RunPhaseStarting, "启动中"
	}
	if !sess.running {
		return cds.RunPhaseIdle, ""
	}
	for i := len(sess.items) - 1; i >= 0; i-- {
		it := sess.items[i]
		if it == nil {
			continue
		}
		if it.kind == codeItemTool && (it.toolStatus == "running" || it.toolStatus == "pending") {
			return cds.RunPhaseTool, ""
		}
		if it.thinkingStreaming && !it.done {
			return cds.RunPhaseThinking, ""
		}
		if it.kind == codeItemAssistant && !it.done && strings.TrimSpace(it.text) != "" {
			return cds.RunPhaseResponding, ""
		}
	}
	return cds.RunPhaseWorking, ""
}

func (a *App) codeTopbarStatus(c *ui.Context) {
	a.ensureCodeInit()
	pal, _, _ := a.resolvePalette(c)

	task := a.activeCodeTask()
	if phase, detail := a.resolveCodeRunPhase(task); phase != cds.RunPhaseIdle || detail != "" {
		cds.RunStatusCapsule(c, pal, phase, detail)
	}

	cwd := a.activeTaskCwd()
	ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Shrink(0).Label("工作区工具栏").Children(func() {
		a.code.renderTopbarButton(a, c, pal, cwd, a.codeCwdStillActive, a.toggleCodeDiff)
		if cds.IconButton(c, pal, "terminal", "终端", a.code.dockTerminal).Clicked() {
			a.toggleCodeTerminal()
		}
		if cds.IconButton(c, pal, "folder", "文件", a.code.dockFiles).Clicked() {
			a.toggleCodeFiles()
		}
	})
}

func (a *App) toggleCodeDiff() {
	a.code.toggle(a, &a.code.files, a.activeTaskCwd(), a.codeCwdStillActive)
}

func (a *App) toggleCodeTerminal() {
	a.code.dockTerminal = !a.code.dockTerminal
	if a.code.dockTerminal {
		if a.code.termState == codeTermIdle {
			a.startCodeTerminalInit()
		}
		a.code.dockTerminalHandle.Focus()
		return
	}
	a.closeCodeTerminal()
}

func (a *App) toggleCodeFiles() {
	a.code.dockFiles = !a.code.dockFiles
	cwd := a.activeTaskCwd()
	if a.code.dockFiles && cwd != "" && !sameCodePath(a.code.files.projectDir, cwd) {
		a.loadCodeFileTree(cwd)
	}
}

func (a *App) refreshCodePanelsForActiveTask() {
	cwd := a.activeTaskCwd()
	if cwd == "" {
		a.code.resetDiff()
		if a.code.term != nil {
			a.resetCodeTerminal()
		}
		return
	}
	if a.code.dockFiles {
		a.loadCodeFileTree(cwd)
	}
	a.code.refreshStatus(a, cwd, a.codeCwdStillActive)
	if (a.code.term != nil || (a.code.dockTerminal && a.code.termState != codeTermIdle)) && !sameCodePath(a.code.termDir, cwd) {
		a.resetCodeTerminal()
	}
}

func (a *App) codeActiveModelLabel(task *codeTask, sess *codeSession) string {
	if eng, ok := a.codeActiveEngine(task); ok && eng.Kind == "acp" {
		models, currentID := codeAvailableACPModels(sess)
		if currentID != "" {
			groups := groupACPModels(models)
			hasInlineGroupVariants := false
			for _, grp := range groups {
				if len(grp.Variants) > 1 {
					hasInlineGroupVariants = true
					break
				}
			}
			for _, grp := range groups {
				for _, v := range grp.Variants {
					if v.Model.ModelID != currentID {
						continue
					}
					display := formatModelDisplayLabel(grp.Provider, grp.BaseName)
					if display == "" {
						prov, clean := splitModelProvider(currentID, v.Model.Name)
						display = formatModelDisplayLabel(prov, clean)
					}
					if v.EffortLabel != "" && display != "" {
						return display + " · " + v.EffortLabel
					}
					return a.appendThoughtLevelSuffix(sess, eng.ID, currentID, hasInlineGroupVariants, display)
				}
			}
			prov, clean := splitModelProvider(currentID, currentID)
			return a.appendThoughtLevelSuffix(sess, eng.ID, currentID, hasInlineGroupVariants, formatModelDisplayLabel(prov, clean))
		}
		return ""
	}
	return ""
}

func (a *App) codeReasoningCapabilities(engineID string, sess *codeSession) acphost.CapabilityChoices {
	if sess != nil && sess.catalogResult != nil && len(sess.catalogResult.choices.Reasoning) > 0 {
		return sess.catalogResult.choices
	}
	for key, entry := range a.code.capabilities.entries {
		if entry != nil && entry.latest != nil && strings.HasPrefix(key, engineID+"\x00") && len(entry.latest.choices.Reasoning) > 0 {
			return entry.latest.choices
		}
	}
	return acphost.CapabilityChoices{}
}

func filterACPThoughtChoicesForModel(modelID string, capChoices acphost.CapabilityChoices, thoughtChoices []acpConfigChoice) []acpConfigChoice {
	if len(thoughtChoices) == 0 {
		return nil
	}
	perModel := capChoices.ReasoningEffortsForModel(modelID)
	if len(capChoices.Reasoning) > 0 && len(perModel) == 0 {
		// Explicit per-model table declares no reasoning tiers for this model.
		return nil
	}
	sessionValues := make([]string, 0, len(thoughtChoices))
	for _, ch := range thoughtChoices {
		sessionValues = append(sessionValues, ch.Value)
	}
	filtered := acphost.FilterEffortOptionsForModel(modelID, perModel, sessionValues)
	if len(filtered) == 0 {
		return nil
	}
	allowed := make(map[string]bool, len(filtered)*2)
	for _, val := range filtered {
		if rawLower := strings.ToLower(strings.TrimSpace(val)); rawLower != "" {
			allowed[rawLower] = true
		}
		if norm := acphost.NormalizeEffortValue(val); norm != "" {
			allowed[norm] = true
		}
	}
	out := make([]acpConfigChoice, 0, len(thoughtChoices))
	for _, ch := range thoughtChoices {
		rawLower := strings.ToLower(strings.TrimSpace(ch.Value))
		norm := acphost.NormalizeEffortValue(ch.Value)
		isNeutralDefault := rawLower == "" || rawLower == "default"
		if !allowed[rawLower] && (norm == "" || !allowed[norm]) && !(len(perModel) > 0 && isNeutralDefault) {
			continue
		}
		out = append(out, ch)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (a *App) appendThoughtLevelSuffix(sess *codeSession, engineID, modelID string, hasInlineGroupVariants bool, base string) string {
	if hasInlineGroupVariants {
		return base
	}
	opt := codeACPThoughtLevelOption(sess)
	if opt == nil || strings.TrimSpace(opt.CurrentValue) == "" {
		return base
	}
	capChoices := a.codeReasoningCapabilities(engineID, sess)
	thoughtChoices := parseACPConfigChoices(opt.Options)
	curRaw := strings.ToLower(strings.TrimSpace(opt.CurrentValue))
	curNorm := acphost.NormalizeEffortValue(opt.CurrentValue)
	if len(thoughtChoices) > 0 {
		allowed := filterACPThoughtChoicesForModel(modelID, capChoices, thoughtChoices)
		matched := false
		for _, ch := range allowed {
			chRaw := strings.ToLower(strings.TrimSpace(ch.Value))
			chNorm := acphost.NormalizeEffortValue(ch.Value)
			if chRaw == curRaw || (curNorm != "" && chNorm == curNorm) {
				matched = true
				break
			}
		}
		if !matched {
			return base
		}
	} else {
		perModel := capChoices.ReasoningEffortsForModel(modelID)
		if len(capChoices.Reasoning) > 0 && len(perModel) == 0 {
			return base
		}
		if len(acphost.FilterEffortOptionsForModel(modelID, perModel, []string{opt.CurrentValue})) == 0 {
			return base
		}
	}
	lbl := formatACPThoughtEffortLabel(opt.CurrentValue, opt.CurrentValue)
	if lbl == "" {
		return base
	}
	return base + " · " + lbl
}

type acpConfigChoice struct {
	Value       string
	Name        string
	Description string
}

func parseACPConfigChoices(raw json.RawMessage) []acpConfigChoice {
	if len(raw) == 0 {
		return nil
	}
	type choice struct {
		Value       string `json:"value"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	var items []struct {
		Value       string   `json:"value"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Options     []choice `json:"options"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var out []acpConfigChoice
	for _, item := range items {
		if len(item.Options) > 0 {
			for _, sub := range item.Options {
				val := strings.TrimSpace(sub.Value)
				if val == "" {
					continue
				}
				name := strings.TrimSpace(sub.Name)
				if name == "" {
					name = val
				}
				out = append(out, acpConfigChoice{Value: val, Name: name, Description: sub.Description})
			}
			continue
		}
		val := strings.TrimSpace(item.Value)
		if val == "" {
			continue
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = val
		}
		out = append(out, acpConfigChoice{Value: val, Name: name, Description: item.Description})
	}
	return out
}

func codeACPThoughtLevelOption(sess *codeSession) *events.ACPConfigOption {
	if sess == nil {
		return nil
	}
	for i := range sess.configOptions {
		opt := &sess.configOptions[i]
		if opt.Type != "select" {
			continue
		}
		cat := strings.ToLower(strings.TrimSpace(opt.Category))
		id := strings.ToLower(strings.TrimSpace(opt.ID))
		if cat == "thought_level" || id == "thought_level" || id == "reasoning_effort" {
			return opt
		}
	}
	return nil
}

func formatACPThoughtEffortLabel(value, fallback string) string {
	key := strings.ToLower(strings.TrimSpace(value))
	switch key {
	case "", "default", "auto", "默认":
		return "Default"
	case "none", "off", "disabled", "关闭":
		return "Off"
	default:
		if _, lbl, ok := normalizeEffortLabel(key); ok {
			return lbl
		}
	}
	if strings.TrimSpace(fallback) != "" {
		return strings.TrimSpace(fallback)
	}
	return strings.TrimSpace(value)
}

func codeAvailableACPModels(sess *codeSession) ([]events.ACPModel, string) {
	if sess == nil {
		return nil, ""
	}
	var models []events.ACPModel
	currentID := ""
	if sess.acpModels != nil {
		models = sess.acpModels.AvailableModels
		currentID = sess.acpModels.CurrentModelID
	}
	for _, opt := range sess.configOptions {
		if opt.Type != "select" || (opt.Category != "model" && opt.ID != "model") {
			continue
		}
		if currentID == "" && opt.CurrentValue != "" {
			currentID = opt.CurrentValue
		}
		if len(models) == 0 && len(opt.Options) > 0 {
			models = parseACPConfigModels(opt.Options)
		}
	}
	return models, currentID
}

func parseACPConfigModels(raw json.RawMessage) []events.ACPModel {
	type choice struct {
		Value       string `json:"value"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	var items []struct {
		Value       string   `json:"value"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Options     []choice `json:"options"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	var out []events.ACPModel
	for _, item := range items {
		if len(item.Options) > 0 {
			for _, sub := range item.Options {
				if strings.TrimSpace(sub.Value) == "" {
					continue
				}
				name := strings.TrimSpace(sub.Name)
				if name == "" {
					name = sub.Value
				}
				out = append(out, events.ACPModel{ModelID: sub.Value, Name: name, Description: sub.Description})
			}
			continue
		}
		if strings.TrimSpace(item.Value) == "" {
			continue
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = item.Value
		}
		out = append(out, events.ACPModel{ModelID: item.Value, Name: name, Description: item.Description})
	}
	return out
}

type acpModelVariant struct {
	Model       events.ACPModel
	EffortKey   string
	EffortLabel string
}

type acpModelGroup struct {
	BaseKey           string
	Provider          string
	BaseName          string
	Variants          []acpModelVariant
	DefaultVariantIdx int
}

func (g acpModelGroup) defaultVariant() (acpModelVariant, bool) {
	if len(g.Variants) == 0 {
		return acpModelVariant{}, false
	}
	idx := g.DefaultVariantIdx
	if idx < 0 || idx >= len(g.Variants) {
		idx = 0
	}
	return g.Variants[idx], true
}

func effortSortRank(raw string) int {
	switch acphost.NormalizeEffortValue(raw) {
	case "off":
		return 1
	case "auto":
		return 2
	case "minimal":
		return 3
	case "low":
		return 4
	case "medium":
		return 5
	case "high":
		return 6
	case "xhigh":
		return 7
	case "max":
		return 8
	case "ultra":
		return 9
	default:
		return 100
	}
}

// trimLeadingProviderPrefix strips a case-insensitive leading "<provider>" followed
// by optional horizontal whitespace, one separator rune from seps, and optional
// whitespace. It returns ok=false when the remainder would be empty or the next
// non-space rune is not in seps (e.g. "openai-2 / gpt-5").
func trimLeadingProviderPrefix(name, provider, seps string) (trimmed string, ok bool) {
	if provider == "" || len(name) < len(provider) || !strings.EqualFold(name[:len(provider)], provider) {
		return name, false
	}
	rest := strings.TrimLeft(name[len(provider):], " \t")
	if rest == "" {
		return name, false
	}
	r, size := utf8.DecodeRuneInString(rest)
	if !strings.ContainsRune(seps, r) {
		return name, false
	}
	trimmed = strings.TrimSpace(rest[size:])
	if trimmed == "" {
		return name, false
	}
	return trimmed, true
}

// splitModelProvider separates a multi-provider prefix (e.g. "openai/gpt-5",
// "openrouter/anthropic/claude-sonnet-4") from the clean model display name.
// It only splits on the first '/' of modelID (when non-empty and whitespace-free)
// so single-provider models keep an empty provider and colliding model IDs across
// providers remain unambiguous.
func splitModelProvider(modelID, name string) (provider, displayName string) {
	id := strings.TrimSpace(modelID)
	rawName := strings.TrimSpace(name)
	if id == "" {
		id = rawName
	}
	modelPart := id
	if idx := strings.IndexByte(id, '/'); idx > 0 && idx < len(id)-1 {
		cand := id[:idx]
		if !strings.ContainsAny(cand, " \t") {
			provider = cand
			modelPart = id[idx+1:]
		}
	}
	if rawName == "" {
		return provider, modelPart
	}
	if trimmed, ok := trimLeadingProviderPrefix(rawName, provider, "/"); ok {
		return provider, trimmed
	}
	return provider, rawName
}

// formatModelDisplayLabel formats a model with its provider prefix when present
// (e.g. "openai · gpt-5") for compact chips and native menus.
func formatModelDisplayLabel(provider, name string) string {
	p := strings.TrimSpace(provider)
	n := strings.TrimSpace(name)
	if p == "" {
		return n
	}
	if n == "" {
		return p
	}
	if _, alreadyPrefixed := trimLeadingProviderPrefix(n, p, "/·"); alreadyPrefixed {
		return n
	}
	return p + " · " + n
}

// modelBrandHints orders brand detection hints so the model family icon wins
// over a routing provider (e.g. Claude icon for "openrouter/claude-sonnet-4"),
// falling back to the raw ID and provider when the model name is generic.
func modelBrandHints(modelID, displayName, provider string) []string {
	hints := make([]string, 0, 3)
	for _, h := range []string{displayName, modelID, provider} {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		hints = append(hints, h)
	}
	return hints
}

func renderModelProviderPill(c *ui.Context, pal cds.Palette, provider string) {
	p := strings.TrimSpace(provider)
	if p == "" {
		return
	}
	ui.Box(c).
		Height(18).
		Padding(0, 6).
		Radius(4).
		Background(pal.Surface1).
		Border(1, pal.Border).
		Center().
		Shrink(0).
		Children(func() {
			ui.Text(c, p).
				FontSize(cds.TextMicro).
				FontWeight(cds.UIWeight(cds.WeightMedium)).
				TextColor(pal.TextMuted).
				SingleLine().
				Top(cds.OpticalTextOffset(cds.TextMicro))
		})
}

func normalizeEffortLabel(raw string) (string, string, bool) {
	key := strings.ToLower(strings.TrimSpace(raw))
	switch key {
	case "minimal", "min", "极低":
		return "minimal", "Minimal", true
	case "low", "低":
		return "low", "Low", true
	case "medium", "med", "中":
		return "medium", "Medium", true
	case "high", "高":
		return "high", "High", true
	case "xhigh", "extra high", "extra_high", "extra-high", "极高":
		return "xhigh", "XHigh", true
	case "max", "最大":
		return "max", "Max", true
	case "ultra", "极致":
		return "ultra", "Ultra", true
	default:
		return "", "", false
	}
}

func splitModelAndEffort(m events.ACPModel) (baseKey, baseName, effortKey, effortLabel string, hasEffort bool) {
	baseKey, baseName, effortKey, effortLabel, _, hasEffort = parseModelEffortCandidate(m)
	return baseKey, baseName, effortKey, effortLabel, hasEffort
}

// parseModelEffortCandidate parses a model's potential effort variant suffix.
// explicit is true when the effort is unambiguously encoded via bracket syntax
// (e.g. "gpt-6.2-sol[xhigh]") or corroborated by a trailing "(Effort)" in Name
// (e.g. "Gemini 4 Neon (High)"). Bare "-max"/"-ultra"/etc. suffixes without a
// matching Name paren are marked ambiguous (explicit=false) so standalone model
// names like "qwen-max" are only grouped if sibling effort variants exist.
func parseModelEffortCandidate(m events.ACPModel) (baseKey, baseName, effortKey, effortLabel string, explicit, hasEffort bool) {
	id := strings.TrimSpace(m.ModelID)
	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = id
	}
	// Pattern 1: Codex style "gpt-6.2-sol[xhigh]" / "6.2 Sol (xhigh)"
	if open := strings.LastIndexByte(id, '['); open > 0 && strings.HasSuffix(id, "]") {
		if ek, el, ok := normalizeEffortLabel(id[open+1 : len(id)-1]); ok {
			baseKey = id[:open]
			baseName = stripTrailingParenEffort(name)
			return baseKey, baseName, ek, el, true, true
		}
	}
	// Pattern 2: Antigravity style "gemini-4-neon-high" / "Gemini 4 Neon (High)"
	for _, suffix := range []string{"-xhigh", "-low", "-medium", "-high", "-max", "-ultra"} {
		if strings.HasSuffix(strings.ToLower(id), suffix) {
			if ek, el, ok := normalizeEffortLabel(suffix[1:]); ok {
				baseKey = id[:len(id)-len(suffix)]
				stripped := stripTrailingParenEffort(name)
				hasParen := stripped != name
				return baseKey, stripped, ek, el, hasParen, true
			}
		}
	}
	return id, name, "", "", false, false
}

func stripTrailingParenEffort(name string) string {
	if open := strings.LastIndexByte(name, '('); open > 0 && strings.HasSuffix(name, ")") {
		if _, _, ok := normalizeEffortLabel(name[open+1 : len(name)-1]); ok {
			return strings.TrimSpace(name[:open])
		}
	}
	return name
}

func groupACPModels(models []events.ACPModel) []acpModelGroup {
	// Pre-count distinct effort keys per baseKey so ambiguous suffixes like
	// "qwen-max" (no sibling variants and no "(Max)" paren) stay unsplit.
	baseCounts := make(map[string]int, len(models))
	for _, m := range models {
		if strings.TrimSpace(m.ModelID) == "" && strings.TrimSpace(m.Name) == "" {
			continue
		}
		if baseKey, _, _, _, _, hasEffort := parseModelEffortCandidate(m); hasEffort {
			baseCounts[baseKey]++
		}
	}

	groups := make([]acpModelGroup, 0, len(models))
	index := make(map[string]int, len(models))
	for _, m := range models {
		if strings.TrimSpace(m.ModelID) == "" && strings.TrimSpace(m.Name) == "" {
			continue
		}
		baseKey, baseName, ek, el, explicit, hasEffort := parseModelEffortCandidate(m)
		if !hasEffort || (!explicit && baseCounts[baseKey] < 2) {
			provider, displayName := splitModelProvider(m.ModelID, m.Name)
			groups = append(groups, acpModelGroup{
				BaseKey:  m.ModelID,
				Provider: provider,
				BaseName: displayName,
				Variants: []acpModelVariant{{Model: m}},
			})
			continue
		}
		pos, ok := index[baseKey]
		if !ok {
			provider, displayName := splitModelProvider(baseKey, baseName)
			pos = len(groups)
			index[baseKey] = pos
			groups = append(groups, acpModelGroup{
				BaseKey:  baseKey,
				Provider: provider,
				BaseName: displayName,
			})
		}
		groups[pos].Variants = append(groups[pos].Variants, acpModelVariant{
			Model:       m,
			EffortKey:   ek,
			EffortLabel: el,
		})
	}
	for i := range groups {
		if len(groups[i].Variants) <= 1 {
			continue
		}
		defaultID := groups[i].Variants[0].Model.ModelID
		sort.SliceStable(groups[i].Variants, func(a, b int) bool {
			return effortSortRank(groups[i].Variants[a].EffortKey) < effortSortRank(groups[i].Variants[b].EffortKey)
		})
		for vi, v := range groups[i].Variants {
			if v.Model.ModelID == defaultID {
				groups[i].DefaultVariantIdx = vi
				break
			}
		}
	}
	return groups
}
