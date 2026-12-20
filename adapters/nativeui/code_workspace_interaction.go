package nativeui

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/terminal"
)

func (a *App) createShellTabInPane(task *codeTask, paneID string, spec terminal.ShellOption) *codeWorkspaceTermTab {
	return a.createTerminalTabInPaneWithCmd(task, paneID, codedb.ShellTab, spec.ID, spec.Label, spec.InteractiveCommand())
}

type tabLaunchForm struct {
	paneID     string
	query      string
	engine     string
	lastEngine string
	modelQuery string
	model      string
	effort     string
	prompt     string
	errMsg     string
	submitChat bool
}

func totalActiveTab(t *codeTask) string {
	if t == nil {
		return ""
	}
	if t.ActiveTermTabID != "" {
		return t.ActiveTermTabID
	}
	return t.TabID
}

type codeSessionLaunchSpec struct {
	Kind     codedb.TabKind
	EngineID string
	Title    string
	ModelID  string
	EffortID string
	Effort   string
	Prompt   string
}

// launchSessionInTask is the single unified session launch path shared by both
// Tab creation and Workspace/Task creation, ensuring model, reasoning effort,
// and initial prompt propagate identically to Chat and CLI sessions.
func (a *App) launchSessionInTask(task *codeTask, paneID string, spec codeSessionLaunchSpec) error {
	if task == nil || spec.Kind == "" || spec.EngineID == "" {
		return nil
	}
	eng, hasEng := a.codeEngineByID(spec.EngineID)
	switch spec.Kind {
	case codedb.ChatTab:
		if hasEng {
			if reason := eng.ChatUIBlockedReason(); reason != "" {
				a.Notify(reason)
				return fmt.Errorf("%s", reason)
			}
		}
		tab, err := a.createWorkspaceChatTab(task, paneID, codehost.CreateSessionReq{
			EngineID: spec.EngineID,
			Title:    strings.TrimSpace(spec.Title),
			Model:    strings.TrimSpace(spec.ModelID),
		})
		if err != nil {
			return err
		}
		s := a.ensureCodeSession(tab.ID)
		if modelID := strings.TrimSpace(spec.ModelID); modelID != "" {
			s.pendingChoices = append(s.pendingChoices, codeConfigSelection{kind: "model", value: modelID})
		}
		if effortVal := strings.TrimSpace(spec.Effort); effortVal != "" {
			if effortID := strings.TrimSpace(spec.EffortID); effortID != "" {
				s.pendingChoices = append(s.pendingChoices, codeConfigSelection{
					kind:  "option",
					id:    effortID,
					value: effortVal,
				})
			} else {
				s.pendingChoices = append(s.pendingChoices, codeConfigSelection{
					kind:  "thought_level",
					value: effortVal,
				})
			}
		}
		if spec.Prompt != "" {
			s.launchPrompt = spec.Prompt
		}
		return nil
	case codedb.CLITab:
		if hasEng && !eng.SupportsTerminalCLI() {
			msg := fmt.Sprintf("%s 暂不支持终端模式", eng.Label)
			a.Notify(msg)
			return fmt.Errorf("%s", msg)
		}
		title := strings.TrimSpace(spec.Title)
		if title == "" {
			if hasEng && strings.TrimSpace(eng.Label) != "" {
				title = eng.Label + " 终端"
			} else {
				title = spec.EngineID + " 终端"
			}
		}
		if tt := a.createCLITerminalTabInPane(task, paneID, spec.EngineID, title, acphost.CLILaunchOptions{
			Model:  strings.TrimSpace(spec.ModelID),
			Effort: strings.TrimSpace(spec.Effort),
			Prompt: spec.Prompt,
		}); tt == nil {
			return fmt.Errorf("创建终端会话失败")
		}
		return nil
	default:
		return nil
	}
}

type unifiedLauncherState struct {
	engines         []acphost.EngineInfo
	filteredEngines []acphost.EngineInfo
	selected        acphost.EngineInfo
	selectedFound   bool
	choices         acphost.CapabilityChoices
	modelGroups     []acpModelGroup
	activeGroup     *acpModelGroup
	modelQuery      string
	effortID        string
	effortOpts      []cds.SelectOption
	resolvedModel   string
	resolvedEffort  string
}

func launcherSpecForTab(f *tabLaunchForm, st *unifiedLauncherState, kind codedb.TabKind, title string) codeSessionLaunchSpec {
	modelID := strings.TrimSpace(st.resolvedModel)
	effort := strings.TrimSpace(st.resolvedEffort)
	if kind == codedb.CLITab {
		// Honor explicit user-configured CLI flags in Settings unless the user
		// explicitly clicked a different model/effort in the launcher.
		if strings.TrimSpace(f.model) == "" && acphost.HasCLIModelArg(st.selected.TUILaunchArgs) {
			modelID = ""
		}
		if strings.TrimSpace(f.effort) == "" && acphost.HasCLIEffortArg(st.selected.TUILaunchArgs) {
			effort = ""
		}
	}
	spec := codeSessionLaunchSpec{
		Kind:     kind,
		EngineID: st.selected.ID,
		Title:    strings.TrimSpace(title),
		ModelID:  modelID,
		Effort:   effort,
		Prompt:   f.prompt,
	}
	if kind == codedb.ChatTab {
		spec.EffortID = st.effortID
	}
	return spec
}

func (a *App) ensureLauncherEngineCapabilities(cwd string, eng acphost.EngineInfo) {
	if a.deps.ACP == nil || !eng.Available {
		return
	}
	d := &a.code.capabilities
	if d.entries == nil {
		if cwd == "" {
			cwd = a.code.activeProject
		}
		if cwd == "" {
			return
		}
		d.cwd = cwd
		d.ctx, d.cancel = context.WithCancel(context.Background())
		d.entries = make(map[string]*codeCapabilityEntry)
	}
	var chatProto string
	if eng.SupportsChatUI() {
		chatProto = eng.CapabilitySource(acphost.ChatCapabilities).Protocol
		if chatProto != "" {
			a.scheduleCodeCapability(eng, acphost.ChatCapabilities, chatProto, false)
		}
	}
	cliProto := eng.CapabilitySource(acphost.TerminalCapabilities).Protocol
	if cliProto != "" && cliProto != chatProto {
		a.scheduleCodeCapability(eng, acphost.TerminalCapabilities, cliProto, false)
	}
}

func (a *App) resolveUnifiedLauncherState(f *tabLaunchForm, task *codeTask, cwd string) unifiedLauncherState {
	var st unifiedLauncherState
	for _, e := range a.code.engines {
		if !e.Available || !a.isCodeEngineEnabled(e) {
			continue
		}
		st.engines = append(st.engines, e)
	}
	if f.engine == "" && len(st.engines) > 0 {
		f.engine = a.newDefaultLaunchForm(task).engine
		if f.engine == "" {
			f.engine = st.engines[0].ID
		}
	}

	query := strings.ToLower(strings.TrimSpace(f.query))
	st.filteredEngines = make([]acphost.EngineInfo, 0, len(st.engines))
	for _, e := range st.engines {
		if query == "" ||
			strings.Contains(strings.ToLower(e.Label), query) ||
			strings.Contains(strings.ToLower(e.ID), query) {
			st.filteredEngines = append(st.filteredEngines, e)
		}
	}

	for _, e := range st.engines {
		if e.ID == f.engine {
			st.selected = e
			st.selectedFound = true
			break
		}
	}
	if !st.selectedFound && len(st.filteredEngines) > 0 {
		st.selected = st.filteredEngines[0]
		f.engine = st.selected.ID
		st.selectedFound = true
	}
	if !st.selectedFound {
		return st
	}
	if f.lastEngine != "" && f.lastEngine != st.selected.ID {
		f.model = ""
		f.effort = ""
		f.modelQuery = ""
		f.errMsg = ""
	}
	f.lastEngine = st.selected.ID

	a.ensureLauncherEngineCapabilities(cwd, st.selected)

	chatProtocol := ""
	if st.selected.SupportsChatUI() {
		chatProtocol = st.selected.CapabilitySource(acphost.ChatCapabilities).Protocol
	}
	cliProtocol := st.selected.CapabilitySource(acphost.TerminalCapabilities).Protocol

	// Prefer native CLI capability catalogs (e.g. claude-control, app-server,
	// agy-models, omp-models) over generic ACP probes for canonical Models and
	// per-model Reasoning tables, while still merging Options/Modes from ACP.
	protos := []string{chatProtocol, cliProtocol}
	if cliProtocol != "" && cliProtocol != "acp" {
		protos = []string{cliProtocol, chatProtocol}
	}
	nativeCatalogModels := false
	for _, proto := range protos {
		if proto == "" {
			continue
		}
		if entry := a.code.capabilities.entries[st.selected.ID+"\x00"+proto]; entry != nil && entry.latest != nil {
			c := entry.latest.choices
			if len(st.choices.Models) == 0 && len(c.Models) > 0 {
				st.choices.Models = c.Models
				if proto == cliProtocol && proto != "acp" {
					nativeCatalogModels = true
				}
			}
			if len(st.choices.Options) == 0 && len(c.Options) > 0 {
				st.choices.Options = c.Options
			}
			if len(st.choices.Modes) == 0 && len(c.Modes) > 0 {
				st.choices.Modes = c.Modes
			}
			if len(st.choices.Reasoning) == 0 && len(c.Reasoning) > 0 {
				st.choices.Reasoning = c.Reasoning
			}
		}
	}

	if st.selected.SupportsChatUI() {
		overlayLive := func(candidate *codeTask) bool {
			if candidate == nil {
				return false
			}
			for _, ts := range candidate.Sessions {
				if ts.EngineID == st.selected.ID {
					if sess := a.code.sessions[ts.ID]; sess != nil && sess.liveCapabilities {
						if !nativeCatalogModels {
							if liveModels, _ := codeAvailableACPModels(sess); len(liveModels) > 0 {
								st.choices.Models = liveModels
							}
						}
						if len(sess.configOptions) > 0 {
							st.choices.Options = sess.configOptions
						}
						return true
					}
				}
			}
			return false
		}
		if !overlayLive(task) && cwd != "" {
			for i := range a.code.tasks {
				if sameCodePath(a.code.tasks[i].ProjectPath, cwd) || sameCodePath(a.code.tasks[i].effectiveCwd(), cwd) {
					if overlayLive(&a.code.tasks[i]) {
						break
					}
				}
			}
		}
	}

	// Reconcile any previously selected model against the active engine's catalog
	// so stale model IDs from another engine or pre-refresh format shifts cannot bleed.
	allGroups := groupACPModels(st.choices.Models)
	if f.model != "" && len(st.choices.Models) > 0 {
		foundExact := false
		for _, m := range st.choices.Models {
			if m.ModelID == f.model {
				foundExact = true
				break
			}
		}
		if !foundExact {
			reqBase, _, reqEffort, _, hasReqEffort := splitModelAndEffort(events.ACPModel{ModelID: f.model})
			wantEffort := acphost.NormalizeEffortValue(f.effort)
			if wantEffort == "" && hasReqEffort {
				wantEffort = acphost.NormalizeEffortValue(reqEffort)
			}
			remapped := ""
			for _, grp := range allGroups {
				if !strings.EqualFold(grp.BaseKey, reqBase) {
					continue
				}
				if len(grp.Variants) > 1 && wantEffort != "" {
					for _, v := range grp.Variants {
						if strings.EqualFold(acphost.NormalizeEffortValue(v.EffortKey), wantEffort) {
							remapped = v.Model.ModelID
							break
						}
					}
				}
				if remapped == "" {
					if defV, ok := grp.defaultVariant(); ok {
						remapped = defV.Model.ModelID
					}
				}
				break
			}
			f.model = remapped
		}
	}

	st.modelQuery = strings.ToLower(strings.TrimSpace(f.modelQuery))
	filteredModels := make([]events.ACPModel, 0, len(st.choices.Models))
	for _, m := range st.choices.Models {
		baseKey, cleanName, _, _, _ := splitModelAndEffort(m)
		provider, displayName := splitModelProvider(baseKey, cleanName)
		if displayName == "" {
			displayName = m.ModelID
		}
		if st.modelQuery == "" ||
			strings.Contains(strings.ToLower(displayName), st.modelQuery) ||
			strings.Contains(strings.ToLower(provider), st.modelQuery) ||
			strings.Contains(strings.ToLower(cleanName), st.modelQuery) ||
			strings.Contains(strings.ToLower(m.ModelID), st.modelQuery) ||
			strings.Contains(strings.ToLower(m.Name), st.modelQuery) {
			filteredModels = append(filteredModels, m)
		}
	}

	st.modelGroups = groupACPModels(filteredModels)
	for i := range st.modelGroups {
		for _, v := range st.modelGroups[i].Variants {
			if v.Model.ModelID == f.model {
				st.activeGroup = &st.modelGroups[i]
				break
			}
		}
		if st.activeGroup != nil {
			break
		}
	}
	if st.activeGroup == nil && len(st.modelGroups) > 0 {
		st.activeGroup = &st.modelGroups[0]
	}

	st.effortID, st.effortOpts = resolveLauncherEffortOptions(st.choices, f.model, st.activeGroup)
	if f.effort != "" {
		supported := false
		for _, opt := range st.effortOpts {
			if opt.Value != "" && strings.EqualFold(opt.Value, f.effort) {
				supported = true
				break
			}
		}
		if !supported {
			f.effort = ""
		}
	}

	// Resolve exact model + effort matching what is visually selected in the launcher.
	if st.activeGroup != nil && len(st.activeGroup.Variants) > 1 {
		chosen, _ := st.activeGroup.defaultVariant()
		matched := false
		if f.model != "" {
			for _, v := range st.activeGroup.Variants {
				if v.Model.ModelID == f.model {
					chosen = v
					matched = true
					break
				}
			}
		}
		if !matched && f.effort != "" {
			for _, v := range st.activeGroup.Variants {
				if strings.EqualFold(v.EffortKey, f.effort) {
					chosen = v
					break
				}
			}
		}
		st.resolvedModel = chosen.Model.ModelID
		st.resolvedEffort = chosen.EffortKey
	} else if st.activeGroup != nil && len(st.activeGroup.Variants) == 1 {
		st.resolvedModel = st.activeGroup.Variants[0].Model.ModelID
		st.resolvedEffort = f.effort
	} else {
		st.resolvedModel = f.model
		st.resolvedEffort = f.effort
	}
	return st
}

type launcherEngineColumnOpts struct {
	showShellStrip       bool
	disabled             bool
	onLaunchShell        func(terminal.ShellOption)
	onLaunchDefaultShell func()
	onOpenSettings       func()
	onLaunchChat         func()
	onLaunchTerminal     func()
}

func bindLauncherInputSubmit(in ui.Element, f *tabLaunchForm) {
	if f == nil {
		return
	}
	in.OnTextKey(func(k ui.TextKey) bool {
		if k.Key == ui.KeyEnter && (k.Mods == ui.Ctrl || (ui.Cmd != ui.Ctrl && k.Mods == ui.Cmd)) {
			f.submitChat = true
			return true
		}
		return false
	})
}

func (a *App) triggerLauncherDefaultLaunch(st *unifiedLauncherState, canSubmit bool, onLaunchChat, onLaunchTerminal func()) {
	if !canSubmit || st == nil || !st.selectedFound {
		return
	}
	if st.selected.SupportsTerminalCLI() && onLaunchTerminal != nil {
		onLaunchTerminal()
	} else if st.selected.SupportsChatUI() && onLaunchChat != nil {
		onLaunchChat()
	}
}

func (a *App) handleLauncherInputSubmit(in ui.Element, f *tabLaunchForm, st *unifiedLauncherState, canSubmit bool, onLaunchChat, onLaunchTerminal func()) {
	if f != nil && f.submitChat {
		f.submitChat = false
		if canSubmit && st != nil && st.selectedFound && st.selected.SupportsChatUI() && onLaunchChat != nil {
			onLaunchChat()
		}
		return
	}
	if in.Submitted() {
		a.triggerLauncherDefaultLaunch(st, canSubmit, onLaunchChat, onLaunchTerminal)
	}
}

func (a *App) renderLauncherEngineColumn(
	c *ui.Context,
	p cds.Palette,
	f *tabLaunchForm,
	st *unifiedLauncherState,
	opts launcherEngineColumnOpts,
) {
	// 1. Top search bar
	ui.Row(c).
		FillWidth().
		Height(40).
		Shrink(0).
		Padding(0, 12).
		Gap(8).
		AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).
		BorderColor(p.Border).
		Children(func() {
			cds.IconView(c, "search", cds.IconSizeSM, p.TextMuted)
			in := ui.TextInputBase(c, &f.query).
				Label("搜索启动项").
				Placeholder("搜索引擎…").
				PlaceholderColor(p.TextMuted).
				FontSize(cds.TextFootnote).
				TextColor(p.TextPrimary).
				Grow(1).
				FocusRing(false)
			bindLauncherInputSubmit(in, f)
			a.handleLauncherInputSubmit(in, f, st, !opts.disabled, opts.onLaunchChat, opts.onLaunchTerminal)
			if f.query != "" && a.miniIconAction(c, p, "close", "清除搜索", false).Clicked() {
				f.query = ""
			}
			if !opts.showShellStrip && opts.onOpenSettings != nil {
				if cds.IconButtonSized(c, p, "settings", "编程引擎设置", cds.ButtonHeightXS, false).Clicked() {
					opts.onOpenSettings()
				}
			}
		})

	// 2. Optional quick utility icon strip (detected OS shells + Engine Settings) in Tab mode
	if opts.showShellStrip {
		ui.Row(c).
			FillWidth().
			Height(38).
			Shrink(0).
			Padding(0, 10).
			Gap(6).
			AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).
			BorderColor(p.Border).
			Children(func() {
				shells := terminal.DetectLocalShells()
				if len(shells) == 0 {
					defBtn := cds.IconButtonSized(c, p, "terminal", "本地终端 (Ctrl+Shift+T)", cds.ButtonHeightSM, false).Disabled(opts.disabled)
					if !opts.disabled && defBtn.Clicked() && opts.onLaunchDefaultShell != nil {
						opts.onLaunchDefaultShell()
					}
				} else {
					for _, sh := range shells {
						spec := sh
						c.Key("launch-shell-" + spec.ID)
						shBtn := ui.ButtonBase(c).
							Size(cds.ButtonHeightSM, cds.ButtonHeightSM).
							Radius(cds.RadiusBtnSM).
							Center().
							Shrink(0).
							Disabled(opts.disabled).
							Label(spec.Label).
							Tooltip(spec.Label)
						cds.InteractiveCursor(shBtn)
						if shBtn.Pressed() {
							shBtn.Background(p.SurfacePressed)
						} else if shBtn.Hovered() {
							shBtn.Background(p.SurfaceHover)
						}
						shBtn.Children(func() {
							cds.BrandIconWithFallback(c, p, cds.IconSizeMD, spec.Icon, p.TextSecondary, p.TextPrimary, spec.Icon, spec.ID, spec.Label)
						})
						if !opts.disabled && shBtn.Clicked() && opts.onLaunchShell != nil {
							opts.onLaunchShell(spec)
						}
					}
				}
				ui.Spacer(c)
				if opts.onOpenSettings != nil && cds.IconButtonSized(c, p, "settings", "编程引擎设置", cds.ButtonHeightSM, false).Clicked() {
					opts.onOpenSettings()
				}
			})
	}

	// 3. Unified engine list (fills remaining fixed-height column space)
	engScroll := ui.Scroll(c).FillWidth().Grow(1).MinHeight(0).Padding(4).Gap(2)
	if engScroll.Shortcut(0, ui.KeyEnter) {
		a.triggerLauncherDefaultLaunch(st, !opts.disabled, opts.onLaunchChat, opts.onLaunchTerminal)
	}
	engScroll.Children(func() {
		if len(st.filteredEngines) == 0 {
			ui.Box(c).FillWidth().Padding(16, 12).Center().Children(func() {
				msg := "没有匹配的引擎"
				if len(st.engines) == 0 {
					msg = "未检测到已安装引擎"
				}
				ui.Text(c, msg).FontSize(cds.TextCaption).TextColor(p.TextMuted)
			})
			return
		}
		for i, eng := range st.filteredEngines {
			e := eng
			c.Key("launch-eng-" + e.ID + fmt.Sprintf("-%d", i))
			isSel := e.ID == f.engine
			row := ui.ButtonBase(c).
				FillWidth().
				Height(36).
				Padding(0, 10).
				Radius(cds.RadiusBtn).
				Justify(ui.SpaceBetween).
				AlignItems(ui.Center).
				Gap(8).
				Label(e.Label).
				Checked(isSel)
			cds.InteractiveCursor(row)
			bg := ui.Transparent
			switch {
			case isSel:
				bg = p.BrandSubtle
			case row.Pressed():
				bg = p.SurfacePressed
			case row.Hovered():
				bg = p.SurfaceHover
			}
			row.Background(bg)
			if row.Clicked() && f.engine != e.ID {
				f.engine = e.ID
				f.model = ""
				f.effort = ""
				f.modelQuery = ""
				f.errMsg = ""
			}
			row.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(10).Grow(1).MinWidth(0).Children(func() {
					cds.BrandIconWithFallback(c, p, 18, "engine", p.TextSecondary, p.TextPrimary, codeEngineBrandHints(e)...)
					ui.Text(c, e.Label).
						FontSize(cds.TextFootnote).
						FontWeight(400).
						TextColor(p.TextPrimary).
						SingleLine().
						MinWidth(0)
					if !e.SupportsChatUI() {
						ui.Box(c).Padding(1, 5).Radius(4).Background(p.Surface1).Shrink(0).Children(func() {
							ui.Text(c, "仅终端").FontSize(cds.TextMicro).TextColor(p.TextMuted).SingleLine()
						})
					}
				})
				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					cds.IconView(c, "chevron-right", cds.IconSizeXS, p.TextMuted)
				})
			})
		}
	})
}

type launcherConfigColumnOpts struct {
	disabled         bool
	onLaunchChat     func()
	onLaunchTerminal func()
	onOpenSettings   func()
}

func (a *App) renderLauncherConfigColumn(
	c *ui.Context,
	p cds.Palette,
	f *tabLaunchForm,
	st *unifiedLauncherState,
	opts launcherConfigColumnOpts,
) {
	if !st.selectedFound {
		ui.Column(c).FillWidth().Grow(1).MinHeight(0).Center().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
			ui.Text(c, "未检测到可用编程引擎").FontSize(cds.TextFootnote).TextColor(p.TextSecondary)
			if opts.onOpenSettings != nil && cds.ButtonSized(c, p, "打开编程引擎设置", cds.ButtonSecondary, cds.ButtonSM).Clicked() {
				opts.onOpenSettings()
			}
		})
		return
	}

	// 1. Model search header
	ui.Row(c).
		FillWidth().
		Height(40).
		Shrink(0).
		Padding(0, 12).
		Gap(8).
		AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).
		BorderColor(p.Border).
		Children(func() {
			cds.IconView(c, "search", cds.IconSizeSM, p.TextMuted)
			modelIn := ui.TextInputBase(c, &f.modelQuery).
				Label("搜索模型").
				Placeholder("搜索 " + st.selected.Label + " 模型…").
				PlaceholderColor(p.TextMuted).
				FontSize(cds.TextFootnote).
				TextColor(p.TextPrimary).
				Grow(1).
				FocusRing(false)
			bindLauncherInputSubmit(modelIn, f)
			a.handleLauncherInputSubmit(modelIn, f, st, !opts.disabled, opts.onLaunchChat, opts.onLaunchTerminal)
			if f.modelQuery != "" && a.miniIconAction(c, p, "close", "清除模型筛选", false).Clicked() {
				f.modelQuery = ""
			}
		})

	// 2. Scrollable grouped model list with brand SVGs (absorbs vertical delta)
	var selectedGroup *acpModelGroup
	modScroll := ui.Scroll(c).FillWidth().Grow(1).MinHeight(0).Padding(4).Gap(2)
	if modScroll.Shortcut(0, ui.KeyEnter) {
		a.triggerLauncherDefaultLaunch(st, !opts.disabled, opts.onLaunchChat, opts.onLaunchTerminal)
	}
	modScroll.Children(func() {
		if len(st.modelGroups) == 0 {
			defaultRow := ui.ButtonBase(c).
				FillWidth().
				Height(34).
				Padding(0, 10).
				Radius(cds.RadiusBtn).
				Justify(ui.SpaceBetween).
				AlignItems(ui.Center).
				Gap(8).
				Background(p.BrandSubtle).
				Label("默认模型")
			defaultRow.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).MinWidth(0).Children(func() {
					cds.IconView(c, "model", cds.IconSizeMD, p.TextMuted)
					lbl := "默认模型"
					if len(st.choices.Models) > 0 && st.modelQuery != "" {
						lbl = "未找到匹配的模型"
					}
					ui.Text(c, lbl).FontSize(cds.TextCaption).TextColor(p.TextSecondary).SingleLine()
				})
				if len(st.choices.Models) == 0 {
					cds.IconView(c, "check", cds.IconSizeXS, p.Brand)
				}
			})
			return
		}
		for mi := range st.modelGroups {
			grp := st.modelGroups[mi]
			c.Key("launch-mod-" + grp.BaseKey + fmt.Sprintf("-%d", mi))
			isModSel := false
			if st.resolvedModel != "" {
				for _, v := range grp.Variants {
					if v.Model.ModelID == st.resolvedModel {
						isModSel = true
						break
					}
				}
			}
			if !isModSel && st.resolvedModel == "" && mi == 0 {
				isModSel = true
			}
			if isModSel && selectedGroup == nil {
				selectedGroup = &st.modelGroups[mi]
			}
			label := strings.TrimSpace(grp.BaseName)
			rawModelID := grp.BaseKey
			if len(grp.Variants) > 0 && grp.Variants[0].Model.ModelID != "" {
				rawModelID = grp.Variants[0].Model.ModelID
			}
			if label == "" {
				label = rawModelID
			}
			rowLabel := label
			if grp.Provider != "" {
				rowLabel = label + " · " + grp.Provider
			}
			modelHints := modelBrandHints(rawModelID, label, grp.Provider)
			mRow := ui.ButtonBase(c).
				FillWidth().
				Height(34).
				Padding(0, 10).
				Radius(cds.RadiusBtn).
				Justify(ui.SpaceBetween).
				AlignItems(ui.Center).
				Gap(8).
				Label(rowLabel).
				Checked(isModSel)
			cds.InteractiveCursor(mRow)
			bg := ui.Transparent
			switch {
			case isModSel:
				bg = p.BrandSubtle
			case mRow.Pressed():
				bg = p.SurfacePressed
			case mRow.Hovered():
				bg = p.SurfaceHover
			}
			mRow.Background(bg).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).MinWidth(0).Children(func() {
					cds.BrandIconWithFallback(c, p, cds.IconSizeMD, "model", p.TextSecondary, p.TextPrimary, modelHints...)
					ui.Text(c, label).
						FontSize(cds.TextFootnote).
						FontWeight(400).
						TextColor(p.TextPrimary).
						SingleLine().
						Grow(1).
						MinWidth(0)
				})
				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					renderModelProviderPill(c, p, grp.Provider)
					if isModSel {
						cds.IconView(c, "check", cds.IconSizeSM, p.Brand)
					}
				})
			})
			if mRow.Clicked() && len(grp.Variants) > 0 {
				chosen, _ := grp.defaultVariant()
				if len(grp.Variants) > 1 {
					if f.effort != "" {
						for _, v := range grp.Variants {
							if strings.EqualFold(v.EffortKey, f.effort) {
								chosen = v
								break
							}
						}
					}
					f.model = chosen.Model.ModelID
					f.effort = chosen.EffortKey
				} else {
					if f.effort != "" {
						matched := false
						if _, nextOpts := resolveLauncherEffortOptions(st.choices, chosen.Model.ModelID, &grp); len(nextOpts) > 0 {
							for _, opt := range nextOpts {
								if opt.Value != "" && strings.EqualFold(opt.Value, f.effort) {
									matched = true
									break
								}
							}
						}
						if !matched {
							f.effort = ""
						}
					}
					f.model = chosen.Model.ModelID
				}
			}
		}
	})

	// 3. Deduplicated model-aware reasoning effort pills
	if len(st.effortOpts) > 0 {
		cds.Divider(c, p)
		effortRow := ui.Row(c).FillWidth().Shrink(0).Padding(8, 12).Gap(4).Wrap().AlignItems(ui.Center)
		if effortRow.Shortcut(0, ui.KeyEnter) {
			a.triggerLauncherDefaultLaunch(st, !opts.disabled, opts.onLaunchChat, opts.onLaunchTerminal)
		}
		effortRow.Children(func() {
			activeEffort := st.resolvedEffort
			for _, eo := range st.effortOpts {
				opt := eo
				c.Key("launch-effort-" + opt.Label)
				active := (opt.Value == "" && activeEffort == "") || (opt.Value != "" && strings.EqualFold(activeEffort, opt.Value))
				pill := ui.ButtonBase(c).
					Height(24).
					Padding(0, 8).
					Radius(6).
					Center().
					Checked(active).
					Label("强度 " + opt.Label)
				cds.InteractiveCursor(pill)
				bg := ui.Transparent
				border := ui.Transparent
				fg := p.TextMuted
				w := 400
				if active {
					bg, border, fg = cds.ActiveToggleColors(p)
					w = 600
				} else if pill.Hovered() {
					bg = p.SurfaceHover.Alpha(0.6)
					fg = p.TextSecondary
				}
				pill.Background(bg).Border(1, border).Children(func() {
					ui.Text(c, opt.Label).FontSize(cds.TextMicro).FontWeight(w).TextColor(fg).SingleLine()
				})
				if pill.Clicked() {
					f.effort = opt.Value
					if selectedGroup != nil {
						if len(selectedGroup.Variants) > 1 {
							for _, v := range selectedGroup.Variants {
								if (opt.Value == "" && v.EffortKey == "") || (opt.Value != "" && strings.EqualFold(v.EffortKey, opt.Value)) {
									f.model = v.Model.ModelID
									break
								}
							}
						} else if f.model == "" && len(selectedGroup.Variants) == 1 {
							f.model = selectedGroup.Variants[0].Model.ModelID
						}
					}
				}
			}
		})
	}

	// 4. Explicit Chat UI unsupported notice (e.g. QoderCN)
	if blocked := st.selected.ChatUIBlockedReason(); blocked != "" {
		cds.Divider(c, p)
		ui.Row(c).
			FillWidth().
			Shrink(0).
			Padding(8, 12).
			Gap(8).
			AlignItems(ui.Center).
			Background(p.WarningSubtle).
			Children(func() {
				cds.IconView(c, "warning", cds.IconSizeSM, p.Warning)
				ui.Text(c, blocked).
					FontSize(cds.TextMicro).
					LineHeight(cds.LineHeightTight).
					TextColor(p.TextPrimary).
					Grow(1).
					MinWidth(0)
			})
	}

	// 5. Optional initial prompt input
	cds.Divider(c, p)
	ui.Box(c).FillWidth().Shrink(0).Padding(10, 12, 8, 12).Children(func() {
		ui.Row(c).
			FillWidth().
			Height(36).
			Padding(0, 10).
			Radius(10).
			Background(p.Surface2).
			Border(1, p.Border).
			AlignItems(ui.Center).
			Children(func() {
				promptIn := ui.TextInputBase(c, &f.prompt).
					Label("初始提示词").
					Placeholder("添加初始提示词…").
					PlaceholderColor(p.TextMuted).
					FontSize(cds.TextCaption).
					TextColor(p.TextPrimary).
					Grow(1).
					FocusRing(false)
				bindLauncherInputSubmit(promptIn, f)
				a.handleLauncherInputSubmit(promptIn, f, st, !opts.disabled, opts.onLaunchChat, opts.onLaunchTerminal)
			})
	})

	// 6. Bottom dual launch buttons
	ui.Row(c).FillWidth().Shrink(0).Padding(0, 12, 12, 12).Gap(8).Children(func() {
		chatDisabled := opts.disabled || !st.selected.SupportsChatUI()
		chatTip := "启动对话会话 (Ctrl+Enter)"
		if !st.selected.SupportsChatUI() {
			chatTip = st.selected.ChatUIBlockedReason()
		}
		chatBtn := ui.ButtonBase(c).
			Grow(1).
			MinWidth(0).
			Height(36).
			Padding(0, 10).
			Radius(cds.RadiusBtn).
			Justify(ui.SpaceBetween).
			AlignItems(ui.Center).
			Disabled(chatDisabled).
			Label("启动聊天").
			Tooltip(chatTip)
		cds.InteractiveCursor(chatBtn)
		chatBg := p.Surface2
		chatBorder := p.BorderStrong
		chatFg := p.TextPrimary
		switch {
		case chatDisabled:
			chatBg = p.Surface1
			chatBorder = p.Border
			chatFg = p.TextMuted
		case chatBtn.Pressed():
			chatBg = p.SurfacePressed
		case chatBtn.Hovered():
			chatBg = p.SurfaceHover
		}
		chatBtn.Background(chatBg).Border(1, chatBorder).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).MinWidth(0).Children(func() {
				cds.IconView(c, "chat", cds.IconSizeSM, chatFg)
				ui.Text(c, "启动聊天").FontSize(cds.TextCaption).FontWeight(500).TextColor(chatFg).SingleLine()
			})
			ui.Text(c, "Ctrl+↵").FontSize(cds.TextMicro).TextColor(p.TextMuted).SingleLine()
		})
		if !chatDisabled && chatBtn.Clicked() && opts.onLaunchChat != nil {
			opts.onLaunchChat()
		}

		termDisabled := opts.disabled || !st.selected.SupportsTerminalCLI()
		termTip := "启动终端会话 (Enter)"
		if !st.selected.SupportsTerminalCLI() {
			termTip = st.selected.Label + " 未检测到可用终端"
		}
		termBtn := ui.ButtonBase(c).
			Grow(1).
			MinWidth(0).
			Height(36).
			Padding(0, 10).
			Radius(cds.RadiusBtn).
			Justify(ui.SpaceBetween).
			AlignItems(ui.Center).
			Disabled(termDisabled).
			Label("启动终端").
			Tooltip(termTip)
		cds.InteractiveCursor(termBtn)
		termBg := p.TextPrimary
		termFg := p.Surface2
		if p.Dark {
			termBg = p.Brand
			termFg = p.BrandText
		}
		switch {
		case termDisabled:
			termBg = p.Surface1
			termFg = p.TextMuted
		case termBtn.Pressed():
			termBg = termBg.Alpha(0.85)
		case termBtn.Hovered():
			termBg = termBg.Alpha(0.92)
		}
		termBtn.Background(termBg).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).MinWidth(0).Children(func() {
				cds.IconView(c, "terminal", cds.IconSizeSM, termFg)
				ui.Text(c, "启动终端").FontSize(cds.TextCaption).FontWeight(600).TextColor(termFg).SingleLine()
			})
			ui.Text(c, "↵").FontSize(cds.TextMicro).TextColor(termFg.Alpha(0.75)).SingleLine()
		})
		if !termDisabled && termBtn.Clicked() && opts.onLaunchTerminal != nil {
			opts.onLaunchTerminal()
		}
	})
}

type unifiedSessionLauncherModalOpts struct {
	open             *bool
	form             *tabLaunchForm
	state            *unifiedLauncherState
	canSubmit        bool
	showShellStrip   bool
	errMsg           string
	topStrip         func()
	onLaunchChat     func()
	onLaunchTerminal func()
	onLaunchShell    func(terminal.ShellOption)
	onLaunchDefault  func()
	onOpenSettings   func()
}

func (a *App) renderUnifiedSessionLauncherModal(c *ui.Context, pal cds.Palette, opts unifiedSessionLauncherModalOpts) {
	if opts.open == nil || !*opts.open || opts.form == nil || opts.state == nil {
		return
	}
	st := opts.state
	cds.ModalShellSized(c, pal, opts.open, "新建会话", 648, 0, func() {
		root := ui.Column(c).FillWidth().Grow(1).MinHeight(0).MinWidth(0).Gap(cds.Space3)
		if opts.canSubmit && st.selectedFound {
			if st.selected.SupportsChatUI() && opts.onLaunchChat != nil &&
				(root.OverlayShortcut(ui.Ctrl, ui.KeyEnter) || (ui.Cmd != ui.Ctrl && root.OverlayShortcut(ui.Cmd, ui.KeyEnter))) {
				opts.onLaunchChat()
			} else if c.Shortcut(0, ui.KeyEnter) || root.OverlayShortcut(0, ui.KeyEnter) {
				a.triggerLauncherDefaultLaunch(st, true, opts.onLaunchChat, opts.onLaunchTerminal)
			}
		}
		root.Children(func() {
			if opts.topStrip != nil {
				opts.topStrip()
			}

			bodyH := float32(404)
			if _, winH := c.Size(); winH > 0 {
				availBody := winH - 150
				if opts.topStrip != nil {
					availBody -= 96
				}
				bodyH = min(bodyH, max(float32(280), availBody))
			}
			ui.Row(c).
				FillWidth().
				Height(bodyH).
				Shrink(0).
				AlignItems(ui.Stretch).
				Radius(10).
				Background(pal.Surface3).
				Border(1, pal.BorderStrong).
				Clip().
				Label("新建会话启动器").
				Children(func() {
					// Left pane: Engine search + optional OS shell quick-launch + list
					ui.Column(c).
						Width(236).
						FillHeight().
						MinHeight(0).
						Shrink(0).
						BorderWidth(0, 1, 0, 0).
						BorderColor(pal.Border).
						Children(func() {
							a.renderLauncherEngineColumn(c, pal, opts.form, st, launcherEngineColumnOpts{
								showShellStrip:       opts.showShellStrip,
								disabled:             !opts.canSubmit,
								onLaunchShell:        opts.onLaunchShell,
								onLaunchDefaultShell: opts.onLaunchDefault,
								onOpenSettings:       opts.onOpenSettings,
								onLaunchChat:         opts.onLaunchChat,
								onLaunchTerminal:     opts.onLaunchTerminal,
							})
						})

					// Right pane: Model search/list (with brand SVGs) + reasoning effort + prompt + dual launch buttons
					ui.Column(c).
						Grow(1).
						FillHeight().
						MinHeight(0).
						MinWidth(0).
						Children(func() {
							a.renderLauncherConfigColumn(c, pal, opts.form, st, launcherConfigColumnOpts{
								disabled:         !opts.canSubmit,
								onLaunchChat:     opts.onLaunchChat,
								onLaunchTerminal: opts.onLaunchTerminal,
								onOpenSettings:   opts.onOpenSettings,
							})
						})
				})

			if opts.errMsg != "" {
				cds.BoundedStatusBanner(c, pal, opts.errMsg, cds.ToneDanger, 96)
			}
		})
	})
}

func (a *App) workspaceLauncher(c *ui.Context, p cds.Palette, t *codeTask, paneID string) {
	add := cds.IconButtonSized(c, p, "plus", "新建标签", 22, a.code.launcherTask == t.ID && a.code.launcherPaneID == paneID)
	if add.Clicked() {
		if a.code.launcherTask == t.ID && a.code.launcherPaneID == paneID {
			a.closeTabLauncher()
		} else {
			a.openLauncherForPane(t, paneID)
		}
	}
}

func (a *App) renderTabLauncherModal(c *ui.Context, pal cds.Palette) {
	if a.code.launcherTask == "" {
		return
	}
	t := a.findTaskByID(a.code.launcherTask)
	if t == nil {
		a.closeTabLauncher()
		return
	}
	f := &a.code.launchForm
	if f.paneID == "" {
		f.paneID = a.code.launcherPaneID
	}
	targetPaneID := f.paneID
	if targetPaneID == "" {
		targetPaneID = t.activePaneID
	}

	st := a.resolveUnifiedLauncherState(f, t, t.effectiveCwd())
	open := true

	launchChat := func() {
		if !st.selectedFound {
			return
		}
		if err := a.launchSessionInTask(t, targetPaneID, launcherSpecForTab(f, &st, codedb.ChatTab, "")); err != nil {
			f.errMsg = err.Error()
		} else {
			open = false
		}
	}
	launchTerminal := func() {
		if !st.selectedFound {
			return
		}
		if err := a.launchSessionInTask(t, targetPaneID, launcherSpecForTab(f, &st, codedb.CLITab, "")); err != nil {
			f.errMsg = err.Error()
		} else {
			open = false
		}
	}
	openSettings := func() {
		open = false
		a.settings.category = settingsCatEngines
		a.openSettings()
	}

	a.renderUnifiedSessionLauncherModal(c, pal, unifiedSessionLauncherModalOpts{
		open:             &open,
		form:             f,
		state:            &st,
		canSubmit:        true,
		showShellStrip:   true,
		errMsg:           f.errMsg,
		onLaunchChat:     launchChat,
		onLaunchTerminal: launchTerminal,
		onLaunchShell: func(spec terminal.ShellOption) {
			a.createShellTabInPane(t, targetPaneID, spec)
			open = false
		},
		onLaunchDefault: func() {
			a.addWorkspaceTerminalTabToPane(t, targetPaneID)
			open = false
		},
		onOpenSettings: openSettings,
	})
	if !open {
		a.closeTabLauncher()
	}
}

func formatLauncherEffortLabel(raw string) string {
	return acphost.FormatEffortLabel(raw)
}

func resolveLauncherEffortOptions(choices acphost.CapabilityChoices, selectedModel string, activeGroup *acpModelGroup) (string, []cds.SelectOption) {
	var effortID string
	var effortOpts []cds.SelectOption
	addEffortOpt := func(rawVal string) {
		norm := acphost.NormalizeEffortValue(rawVal)
		if norm == "" {
			return
		}
		lbl := acphost.FormatEffortLabel(norm)
		for _, existing := range effortOpts {
			if existing.Value == norm || strings.EqualFold(existing.Label, lbl) {
				return
			}
		}
		effortOpts = append(effortOpts, cds.SelectOption{Value: norm, Label: lbl})
	}

	effectiveModelID := strings.TrimSpace(selectedModel)
	if activeGroup != nil && len(activeGroup.Variants) > 0 {
		belongs := false
		if effectiveModelID != "" {
			for _, v := range activeGroup.Variants {
				if v.Model.ModelID == effectiveModelID {
					belongs = true
					break
				}
			}
		}
		if !belongs {
			if defV, ok := activeGroup.defaultVariant(); ok {
				effectiveModelID = strings.TrimSpace(defV.Model.ModelID)
			}
		}
	}

	if activeGroup != nil && len(activeGroup.Variants) > 1 {
		for _, v := range activeGroup.Variants {
			if v.EffortKey != "" {
				addEffortOpt(v.EffortKey)
			}
		}
		// Inline variant models (e.g. gemini-4-neon-low..xhigh, gpt-6.2-sol[low..ultra])
		// already enumerate their exact supported effort variants; do not synthesize
		// a fake "Default" pill that maps to no distinct variant.
		return effortID, effortOpts
	}
	if len(choices.Reasoning) > 0 {
		perModel := choices.ReasoningEffortsForModel(effectiveModelID)
		if len(perModel) == 0 && activeGroup != nil && activeGroup.BaseKey != "" && activeGroup.BaseKey != effectiveModelID {
			perModel = choices.ReasoningEffortsForModel(activeGroup.BaseKey)
		}
		if len(perModel) == 0 {
			// Explicit per-model table declares no reasoning tiers for this model.
			return effortID, nil
		}
		for _, v := range acphost.FilterEffortOptionsForModel(effectiveModelID, perModel, nil) {
			addEffortOpt(v)
		}
		if len(effortOpts) > 0 {
			for _, o := range choices.Options {
				cat := strings.ToLower(strings.TrimSpace(o.Category))
				id := strings.ToLower(strings.TrimSpace(o.ID))
				if cat == "thought_level" || id == "thought_level" || id == "reasoning_effort" {
					effortID = o.ID
					break
				}
			}
		}
	} else {
		// If this engine encodes effort via inline model variants on other models,
		// a single-variant model does NOT support effort — never fall back to
		// session-level thought_level options.
		hasAnyInlineVariants := false
		for _, grp := range groupACPModels(choices.Models) {
			if len(grp.Variants) > 1 {
				hasAnyInlineVariants = true
				break
			}
		}
		if !hasAnyInlineVariants {
			for _, o := range choices.Options {
				cat := strings.ToLower(strings.TrimSpace(o.Category))
				id := strings.ToLower(strings.TrimSpace(o.ID))
				if cat == "thought_level" || id == "thought_level" || id == "reasoning_effort" {
					rawChoices := parseACPConfigChoices(o.Options)
					sessionValues := make([]string, 0, len(rawChoices))
					for _, v := range rawChoices {
						sessionValues = append(sessionValues, v.Value)
					}
					filtered := acphost.FilterEffortOptionsForModel(effectiveModelID, nil, sessionValues)
					if len(filtered) > 0 {
						effortID = o.ID
						for _, v := range filtered {
							addEffortOpt(v)
						}
					}
					break
				}
			}
		}
	}
	if len(effortOpts) > 0 {
		effortOpts = append([]cds.SelectOption{{Value: "", Label: "Default"}}, effortOpts...)
	}
	return effortID, effortOpts
}
