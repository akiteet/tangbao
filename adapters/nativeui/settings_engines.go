package nativeui

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
)

var moreHorizontalSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="currentColor"><circle cx="5" cy="12" r="1.75"/><circle cx="12" cy="12" r="1.75"/><circle cx="19" cy="12" r="1.75"/></svg>`))

func (a *App) ensureACPQueueSubscribed() {
	s := &a.settings
	if a.deps.ACP == nil || s.acpQueueSubscribed {
		return
	}
	s.acpQueueSubscribed = true
	s.acpQueue = a.deps.ACP.EngineQueueStatus()
	s.acpCustom = a.deps.ACP.ListCustomEngines()
	s.acpQueueSeenAt = make(map[string]time.Time)
	for id, res := range s.acpQueue.RecentResults {
		s.acpQueueSeenAt[id] = res.UpdatedAt
	}
	unsub := a.deps.ACP.OnEngineQueueChange(func(snap acphost.EngineQueueSnapshot) {
		a.runOnUI(func() {
			a.handleACPQueueUpdate(snap)
		})
	})
	s.acpQueueUnsub = unsub
	a.AddCloser(func() {
		if unsub != nil {
			unsub()
		}
	})
}

func (a *App) handleACPQueueUpdate(snap acphost.EngineQueueSnapshot) {
	s := &a.settings
	s.acpQueue = snap
	if s.acpQueueSeenAt == nil {
		s.acpQueueSeenAt = make(map[string]time.Time)
	}
	needRefresh := false
	for id, res := range snap.RecentResults {
		prev := s.acpQueueSeenAt[id]
		if !res.UpdatedAt.After(prev) {
			continue
		}
		s.acpQueueSeenAt[id] = res.UpdatedAt
		switch res.Status {
		case "done":
			needRefresh = true
			msg := strings.TrimSpace(res.Message)
			if msg == "" {
				msg = engineActionVerb(res.Action) + "完成"
			}
			a.Notify(msg)
		case "failed":
			msg := strings.TrimSpace(res.Message)
			if msg == "" {
				msg = engineActionVerb(res.Action) + "失败"
			}
			s.setCategoryError(settingsCatEngines, msg)
			if strings.Contains(msg, "跳过") {
				a.Notify(msg)
			} else {
				a.Notify(engineActionVerb(res.Action) + "失败")
			}
		}
	}
	if needRefresh && a.deps.ACP != nil {
		gen := a.bumpACPRefreshGen()
		go func() {
			engines := a.deps.ACP.DetectAll()
			managed, managedErr := a.deps.ACP.ManagedEngines()
			updates, updatesErr := a.deps.ACP.CheckUpdatesFor(engines)
			custom := a.deps.ACP.ListCustomEngines()
			a.runOnUI(func() {
				if atomic.LoadUint64(&a.settings.acpRefreshGen) != gen {
					return
				}
				a.applyACPRefresh(engines, managed, managedErr, updates, updatesErr)
				a.settings.acpCustom = custom
				a.refreshCodeEngines(false)
			})
		}()
	}
}

func (a *App) enqueueAllUpdatableACPEngines(ids []string) {
	if a.deps.ACP == nil || len(ids) == 0 {
		return
	}
	s := &a.settings
	queued := 0
	var errs []string
	for _, id := range ids {
		snap, err := a.deps.ACP.EnqueueEngineAction(id, "update")
		if err != nil {
			errs = append(errs, id+"："+err.Error())
			continue
		}
		s.acpQueue = snap
		queued++
	}
	if len(errs) > 0 {
		errMsg := strings.Join(errs, "；")
		s.setCategoryError(settingsCatEngines, errMsg)
		a.Notify(errMsg)
		return
	}
	s.clearCategoryError()
	if queued > 0 {
		a.Notify(fmt.Sprintf("已将 %d 个引擎加入一键升级队列", queued))
	}
}

func engineActionVerb(action string) string {
	switch action {
	case "install":
		return "安装引擎"
	case "update":
		return "更新引擎"
	case "uninstall":
		return "卸载引擎"
	default:
		return "引擎操作"
	}
}

func engineActionRunningLabel(action string) string {
	switch action {
	case "install":
		return "正在安装…"
	case "update":
		return "正在更新…"
	case "uninstall":
		return "正在卸载…"
	default:
		return "正在执行…"
	}
}

func (a *App) enqueueACPEngineAction(engineID, action, plan string) {
	if a.deps.ACP == nil {
		return
	}
	s := &a.settings
	var (
		snap acphost.EngineQueueSnapshot
		err  error
	)
	if plan != "" {
		snap, err = a.deps.ACP.EnqueueEngineActionWithPlan(engineID, action, plan)
	} else {
		snap, err = a.deps.ACP.EnqueueEngineAction(engineID, action)
	}
	if err != nil {
		s.setCategoryError(settingsCatEngines, engineActionVerb(action)+"失败："+err.Error())
		a.Notify(engineActionVerb(action) + "失败")
		return
	}
	s.clearCategoryError()
	s.acpQueue = snap
	status, pos, _ := snap.StatusFor(engineID)
	if status == "queued" {
		a.Notify(fmt.Sprintf("已加入操作队列 (#%d)", pos))
	}
}

func engineBrandHints(engine acphost.EngineInfo) []string {
	hints := make([]string, 0, 3)
	if icon := strings.TrimSpace(engine.Icon); icon != "" {
		hints = append(hints, icon)
	}
	if id := strings.TrimSpace(engine.ID); id != "" {
		hints = append(hints, id)
	}
	if label := strings.TrimSpace(engine.Label); label != "" {
		hints = append(hints, label)
	}
	return hints
}

func splitCommandArgs(raw string) []string {
	return acphost.SplitCommandArgs(raw)
}

func formatCommandArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		if strings.ContainsAny(arg, " \t\"") {
			parts = append(parts, `"`+strings.ReplaceAll(arg, `"`, `\"`)+`"`)
		} else {
			parts = append(parts, arg)
		}
	}
	return strings.Join(parts, " ")
}

func parseEnvLines(raw string) (map[string]string, error) {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var out map[string]string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("环境变量格式错误（应为 KEY=VALUE）：%s", line)
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[k] = strings.TrimSpace(v)
	}
	return out, nil
}

func formatEnvLines(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+env[k])
	}
	return strings.Join(lines, "\n")
}

func (a *App) collapseEngineModal() {
	s := &a.settings
	s.acpCustomEditing = false
	s.acpCustomIsNew = false
	s.acpEngineIsBuiltin = false
	s.acpEngineHasOverride = false
	s.acpCustomTUICommand = ""
	s.acpCustomTUIArgs = ""
	s.acpIconPickerOpen = false
	s.acpIconQuery = ""
	s.acpCustomUpdateOpen = false
	s.acpCustomError = ""
	s.acpCustomTestOK = ""
}

func (a *App) startNewCustomACPEngine() {
	s := &a.settings
	s.acpCustomEditing = true
	s.acpCustomIsNew = true
	s.acpEngineIsBuiltin = false
	s.acpEngineHasOverride = false
	s.acpCustomID = ""
	s.acpCustomLabel = ""
	s.acpCustomCommand = ""
	s.acpCustomArgs = ""
	s.acpCustomTUICommand = ""
	s.acpCustomTUIArgs = ""
	s.acpCustomIcon = ""
	s.acpCustomEnv = ""
	s.acpCustomEnabled = true
	s.acpCustomUpdateOpen = false
	s.acpCustomUpdateSrc = ""
	s.acpCustomPkgName = ""
	s.acpCustomUpdateCmd = ""
	s.acpCustomUpdateArgs = ""
	s.acpCustomVersionArgs = ""
	s.acpIconPickerOpen = false
	s.acpIconQuery = ""
	s.acpCustomError = ""
	s.acpCustomTestOK = ""
}

func (a *App) startEditCustomACPEngine(spec acphost.CustomEngineSpec) {
	s := &a.settings
	s.acpCustomEditing = true
	s.acpCustomIsNew = false
	s.acpEngineIsBuiltin = false
	s.acpEngineHasOverride = false
	s.acpCustomID = spec.ID
	s.acpCustomLabel = spec.Label
	cmd, args := acphost.NormalizeCommandAndArgs(spec.Command, spec.Args)
	tuiCmd, tuiArgs := acphost.NormalizeCommandAndArgs(spec.TUICommand, spec.TUIArgs)
	s.acpCustomCommand = cmd
	s.acpCustomArgs = formatCommandArgs(args)
	s.acpCustomTUICommand = tuiCmd
	s.acpCustomTUIArgs = formatCommandArgs(tuiArgs)
	s.acpCustomIcon = spec.Icon
	s.acpCustomEnv = formatEnvLines(spec.Env)
	s.acpCustomEnabled = spec.Enabled
	s.acpCustomUpdateSrc = spec.UpdateSource
	s.acpCustomPkgName = spec.PackageName
	s.acpCustomUpdateCmd = spec.UpdateCommand
	s.acpCustomUpdateArgs = formatCommandArgs(spec.UpdateArgs)
	s.acpCustomVersionArgs = formatCommandArgs(spec.VersionArgs)
	s.acpCustomUpdateOpen = spec.UpdateSource != "" || spec.PackageName != "" || spec.UpdateCommand != "" || len(spec.UpdateArgs) > 0 || len(spec.VersionArgs) > 0
	s.acpIconPickerOpen = false
	s.acpIconQuery = ""
	s.acpCustomError = ""
	s.acpCustomTestOK = ""
}

func (a *App) startEditBuiltinACPEngine(engine acphost.EngineInfo) {
	s := &a.settings
	s.acpCustomEditing = true
	s.acpCustomIsNew = false
	s.acpEngineIsBuiltin = true
	s.acpEngineHasOverride = engine.HasOverride
	s.acpCustomID = engine.ID
	s.acpCustomLabel = engine.Label
	s.acpCustomIcon = engine.Icon
	s.acpCustomEnabled = engine.Enabled
	s.acpCustomUpdateOpen = false
	s.acpCustomUpdateSrc = ""
	s.acpCustomPkgName = ""
	s.acpCustomUpdateCmd = ""
	s.acpCustomUpdateArgs = ""
	s.acpCustomVersionArgs = ""
	s.acpIconPickerOpen = false
	s.acpIconQuery = ""
	s.acpCustomError = ""
	s.acpCustomTestOK = ""

	cmd := strings.TrimSpace(engine.DefaultPath)
	if cmd == "" && (engine.SupportsACP || engine.Kind == "acp") {
		cmd = strings.TrimSpace(engine.Path)
		if cmd == "" {
			cmd = strings.TrimSpace(engine.Command)
		}
	}
	args := engine.DefaultArgs
	if engine.HasOverride && engine.LaunchArgs != nil {
		args = engine.LaunchArgs
	}
	cmd, args = acphost.NormalizeCommandAndArgs(cmd, args)

	tuiCmd := strings.TrimSpace(engine.DefaultTUICommand)
	if tuiCmd == "" {
		tuiCmd = strings.TrimSpace(engine.CLIPath)
	}
	if tuiCmd == "" {
		tuiCmd = strings.TrimSpace(engine.TUICommand)
	}
	tuiArgs := engine.DefaultTUIArgs
	if engine.HasOverride && engine.TUILaunchArgs != nil {
		tuiArgs = engine.TUILaunchArgs
	}
	tuiCmd, tuiArgs = acphost.NormalizeCommandAndArgs(tuiCmd, tuiArgs)
	env := engine.Env

	if a.deps.ACP != nil {
		if ov, ok, err := a.deps.ACP.GetBuiltinOverride(engine.ID); err == nil && ok {
			s.acpCustomEnabled = !ov.Disabled
			s.acpEngineHasOverride = ov.Command != "" || ov.Args != nil || ov.TUICommand != "" || ov.TUIArgs != nil || len(ov.Env) > 0
			if strings.TrimSpace(ov.Command) != "" {
				ovCmd, ovSplit := acphost.NormalizeCommandAndArgs(ov.Command, nil)
				cmd = ovCmd
				if ov.Args != nil {
					args = append(ovSplit, (*ov.Args)...)
				} else if len(ovSplit) > 0 {
					args = ovSplit
				}
			} else if ov.Args != nil {
				args = *ov.Args
			}
			if strings.TrimSpace(ov.TUICommand) != "" {
				ovTUI, ovTUISplit := acphost.NormalizeCommandAndArgs(ov.TUICommand, nil)
				tuiCmd = ovTUI
				if ov.TUIArgs != nil {
					tuiArgs = append(ovTUISplit, (*ov.TUIArgs)...)
				} else if len(ovTUISplit) > 0 {
					tuiArgs = ovTUISplit
				}
			} else if ov.TUIArgs != nil {
				tuiArgs = *ov.TUIArgs
			}
			env = ov.Env
		}
	}

	s.acpCustomCommand = cmd
	s.acpCustomArgs = formatCommandArgs(args)
	s.acpCustomTUICommand = tuiCmd
	s.acpCustomTUIArgs = formatCommandArgs(tuiArgs)
	s.acpCustomEnv = formatEnvLines(env)
}

func (a *App) buildCustomACPEngineSpec() (acphost.CustomEngineSpec, error) {
	s := &a.settings
	env, err := parseEnvLines(s.acpCustomEnv)
	if err != nil {
		return acphost.CustomEngineSpec{}, err
	}
	cmd, args := acphost.NormalizeCommandAndArgs(s.acpCustomCommand, splitCommandArgs(s.acpCustomArgs))
	tuiCmd, tuiArgs := acphost.NormalizeCommandAndArgs(s.acpCustomTUICommand, splitCommandArgs(s.acpCustomTUIArgs))
	spec := acphost.CustomEngineSpec{
		ID:            strings.TrimSpace(s.acpCustomID),
		Label:         strings.TrimSpace(s.acpCustomLabel),
		Command:       cmd,
		Args:          args,
		TUICommand:    tuiCmd,
		TUIArgs:       tuiArgs,
		Env:           env,
		Icon:          strings.TrimSpace(s.acpCustomIcon),
		Enabled:       s.acpCustomEnabled,
		UpdateSource:  strings.TrimSpace(s.acpCustomUpdateSrc),
		PackageName:   strings.TrimSpace(s.acpCustomPkgName),
		UpdateCommand: strings.TrimSpace(s.acpCustomUpdateCmd),
		UpdateArgs:    splitCommandArgs(s.acpCustomUpdateArgs),
		VersionArgs:   splitCommandArgs(s.acpCustomVersionArgs),
	}
	return acphost.ValidateCustomEngineSpec(spec)
}

func (a *App) buildBuiltinEngineOverride() (acphost.BuiltinEngineOverride, error) {
	s := &a.settings
	env, err := parseEnvLines(s.acpCustomEnv)
	if err != nil {
		return acphost.BuiltinEngineOverride{}, err
	}
	cmd, args := acphost.NormalizeCommandAndArgs(s.acpCustomCommand, splitCommandArgs(s.acpCustomArgs))
	if args == nil {
		args = []string{}
	}
	tuiCmd, tuiArgs := acphost.NormalizeCommandAndArgs(s.acpCustomTUICommand, splitCommandArgs(s.acpCustomTUIArgs))
	ov := acphost.BuiltinEngineOverride{
		ID:         strings.TrimSpace(s.acpCustomID),
		Command:    cmd,
		Args:       &args,
		TUICommand: tuiCmd,
		Env:        env,
		Disabled:   !s.acpCustomEnabled,
	}
	if len(tuiArgs) > 0 || tuiCmd != "" {
		if tuiArgs == nil {
			tuiArgs = []string{}
		}
		ov.TUIArgs = &tuiArgs
	}
	if eng, ok := a.findSettingsEngine(ov.ID); ok {
		defCmd, defArgs := acphost.NormalizeCommandAndArgs(eng.DefaultPath, eng.DefaultArgs)
		defTUI, defTUIArgs := acphost.NormalizeCommandAndArgs(eng.DefaultTUICommand, eng.DefaultTUIArgs)
		if ov.Command == defCmd {
			ov.Command = ""
		}
		if ov.TUICommand == defTUI {
			ov.TUICommand = ""
		}
		if slices.Equal(args, defArgs) {
			ov.Args = nil
		}
		if ov.TUIArgs != nil && slices.Equal(*ov.TUIArgs, defTUIArgs) {
			ov.TUIArgs = nil
		}
	}
	return acphost.ValidateBuiltinEngineOverride(ov)
}

func (a *App) findSettingsEngine(id string) (acphost.EngineInfo, bool) {
	for _, eng := range a.settings.engines {
		if eng.ID == id {
			return eng, true
		}
	}
	return acphost.EngineInfo{}, false
}

func formatCmdWithArgs(cmd string, args []string) string {
	normCmd, normArgs := acphost.NormalizeCommandAndArgs(cmd, args)
	if normCmd == "" {
		return ""
	}
	if len(normArgs) == 0 {
		return normCmd
	}
	return normCmd + " " + formatCommandArgs(normArgs)
}

func enginePathDisplay(engine acphost.EngineInfo, customSpec *acphost.CustomEngineSpec, sourceReason string) string {
	hasACP := engine.SupportsACP || (engine.Available && engine.Kind == "acp")
	if hasACP {
		cmd := strings.TrimSpace(engine.Path)
		args := engine.LaunchArgs
		if cmd == "" && engine.Custom && customSpec != nil {
			cmd = strings.TrimSpace(customSpec.Command)
			args = customSpec.Args
		}
		if cmd == "" {
			cmd = strings.TrimSpace(engine.Command)
			args = engine.Args
		}
		if cmd == "" {
			cmd = strings.TrimSpace(engine.DefaultPath)
			args = engine.DefaultArgs
		}
		if formatted := formatCmdWithArgs(cmd, args); formatted != "" {
			return formatted
		}
	}
	if engine.SupportsTUI {
		tuiCmd := strings.TrimSpace(engine.CLIPath)
		tuiArgs := engine.TUILaunchArgs
		if tuiCmd == "" {
			tuiCmd = strings.TrimSpace(engine.DefaultTUICommand)
			if len(tuiArgs) == 0 && !engine.HasOverride {
				tuiArgs = engine.DefaultTUIArgs
			}
		}
		if tuiCmd == "" {
			tuiCmd = strings.TrimSpace(engine.TUICommand)
			if len(tuiArgs) == 0 {
				tuiArgs = engine.TUIArgs
			}
		}
		if formatted := formatCmdWithArgs(tuiCmd, tuiArgs); formatted != "" {
			return "仅终端：" + formatted
		}
		return "仅终端"
	}
	if engine.Custom && customSpec != nil {
		if formatted := formatCmdWithArgs(customSpec.Command, customSpec.Args); formatted != "" {
			return formatted
		}
	}
	if sourceReason != "" {
		return sourceReason
	}
	if formatted := formatCmdWithArgs(engine.DefaultPath, engine.DefaultArgs); formatted != "" {
		return formatted
	}
	return "未检测到路径"
}

func (a *App) reconcileDefaultEngineAfterDisable(disabledID string) {
	s := &a.settings
	if strings.EqualFold(s.engine, disabledID) {
		fallback := ""
		for _, eng := range s.engines {
			if eng.Enabled && eng.Available && !strings.EqualFold(eng.ID, disabledID) {
				fallback = eng.ID
				break
			}
		}
		if a.deps.SaveSetting != nil {
			if a.settingsSave("native.code.engine", fallback) {
				s.engine = fallback
			}
		} else {
			s.engine = fallback
		}
	}
	if strings.EqualFold(a.code.selectedEngine, disabledID) {
		a.code.selectedEngine = a.preferredInstalledACPEngineID()
	}
}

func (a *App) setSettingsEngineEnabled(c *ui.Context, engine acphost.EngineInfo, nextEnabled bool) {
	s := &a.settings
	if a.deps.ACP == nil {
		return
	}
	if err := a.deps.ACP.SetEngineEnabled(engine.ID, nextEnabled); err != nil {
		s.setCategoryError(settingsCatEngines, "更新引擎启用状态失败："+err.Error())
		a.Notify("更新引擎启用状态失败")
		return
	}
	s.clearCategoryError()
	a.deps.ACP.InvalidateCapabilities(engine.ID)
	a.code.capabilities.close()
	s.acpCustom = a.deps.ACP.ListCustomEngines()
	s.engines = a.deps.ACP.ListAll()
	a.applyCodeEngines(s.engines)
	if !nextEnabled {
		a.reconcileDefaultEngineAfterDisable(engine.ID)
	}
	a.refreshCodeEngines(true)
	label := strings.TrimSpace(engine.Label)
	if label == "" {
		label = engine.ID
	}
	if nextEnabled {
		a.Notify("已启用引擎 " + label)
	} else {
		a.Notify("已停用引擎 " + label)
	}
}

func formatEngineVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		return v
	}
	return "v" + v
}

type engineVersionLine struct {
	text  string
	color ui.Color
}

func buildEngineVersionLines(
	pal cds.Palette,
	engine acphost.EngineInfo,
	updateStatus acphost.EngineUpdateStatus,
	hasUpdate, isRunningThis, isQueuedThis bool,
	runningAction string,
	qPos int,
) ([]engineVersionLine, string) {
	if isRunningThis {
		return []engineVersionLine{{text: engineActionRunningLabel(runningAction), color: pal.Brand}}, ""
	}
	if isQueuedThis {
		return []engineVersionLine{{text: fmt.Sprintf("排队中 (#%d)", qPos), color: pal.Warning}}, ""
	}
	primaryColor := pal.TextSecondary
	if !engine.Enabled {
		primaryColor = pal.TextMuted
	}
	hasUpdAvail := hasUpdate && updateStatus.Status == "update-available" && strings.TrimSpace(updateStatus.LatestVersion) != "" && engine.Enabled
	updScope := strings.TrimSpace(updateStatus.Scope)
	if updScope == "" {
		if engine.ACPMode == acphost.ACPModeAdapter {
			updScope = "adapter"
		} else {
			updScope = "engine"
		}
	}
	tip := updateStatus.Message

	if engine.Custom {
		ver := formatEngineVersion(engine.Version)
		if ver == "" {
			ver = formatEngineVersion(engine.ACPVersion)
		}
		if ver == "" && hasUpdate {
			ver = formatEngineVersion(updateStatus.InstalledVersion)
		}
		prefix := "ACP"
		subLabel := "自定义引擎"
		if !engine.SupportsACP && engine.SupportsTUI {
			prefix = "Agent"
			subLabel = "自定义终端"
		}
		if hasUpdAvail {
			cur := formatEngineVersion(updateStatus.InstalledVersion)
			if cur == "" {
				cur = ver
			}
			latest := formatEngineVersion(updateStatus.LatestVersion)
			line1 := prefix + " → " + latest
			if cur != "" {
				line1 = prefix + " " + cur + " → " + latest
			}
			return []engineVersionLine{
				{text: line1, color: pal.Brand},
				{text: subLabel, color: pal.TextMuted},
			}, tip
		}
		if ver != "" {
			return []engineVersionLine{
				{text: prefix + " " + ver, color: primaryColor},
				{text: subLabel, color: pal.TextMuted},
			}, tip
		}
		return []engineVersionLine{
			{text: prefix + " 版本未知", color: pal.TextMuted},
			{text: subLabel, color: pal.TextMuted},
		}, tip
	}

	if engine.ACPMode == acphost.ACPModeAdapter {
		var lines []engineVersionLine
		cliVer := formatEngineVersion(engine.CLIVersion)
		switch {
		case hasUpdAvail && updScope == "engine":
			cur := formatEngineVersion(updateStatus.InstalledVersion)
			if cur == "" {
				cur = cliVer
			}
			latest := formatEngineVersion(updateStatus.LatestVersion)
			if cur != "" {
				lines = append(lines, engineVersionLine{text: "Agent " + cur + " → " + latest, color: pal.Brand})
			} else {
				lines = append(lines, engineVersionLine{text: "Agent → " + latest, color: pal.Brand})
			}
		case engine.CLIInstalled || engine.SupportsTUI:
			if cliVer != "" {
				lines = append(lines, engineVersionLine{text: "Agent " + cliVer, color: primaryColor})
			} else {
				lines = append(lines, engineVersionLine{text: "Agent 版本未知", color: pal.TextMuted})
			}
		default:
			lines = append(lines, engineVersionLine{text: "Agent 未安装", color: pal.Warning})
		}

		acpVer := formatEngineVersion(engine.ACPVersion)
		switch {
		case hasUpdAvail && updScope == "adapter":
			cur := formatEngineVersion(updateStatus.InstalledVersion)
			if cur == "" {
				cur = acpVer
			}
			latest := formatEngineVersion(updateStatus.LatestVersion)
			if cur != "" {
				lines = append(lines, engineVersionLine{text: "ACP " + cur + " → " + latest, color: pal.Brand})
			} else {
				lines = append(lines, engineVersionLine{text: "ACP → " + latest, color: pal.Brand})
			}
		case engine.SupportsACP || engine.ACPInstalled:
			if acpVer != "" {
				lines = append(lines, engineVersionLine{text: "ACP " + acpVer, color: pal.TextMuted})
			} else {
				lines = append(lines, engineVersionLine{text: "ACP 版本未知", color: pal.TextMuted})
			}
		default:
			lines = append(lines, engineVersionLine{text: "ACP 未安装", color: pal.Warning})
		}
		return lines, tip
	}

	// Builtin-ACP engine: always render a uniform 2-line layout matching
	// adapter engines so the 版本 column aligns cleanly and row heights stay identical.
	secondLine := "内置 ACP"
	if !engine.SupportsACP && !engine.ACPInstalled && engine.Kind != "acp" && engine.ACPMode != acphost.ACPModeBuiltin {
		secondLine = "仅终端"
	}
	ver := formatEngineVersion(engine.CLIVersion)
	if ver == "" {
		ver = formatEngineVersion(engine.ACPVersion)
	}
	if ver == "" {
		ver = formatEngineVersion(engine.Version)
	}
	if ver == "" && hasUpdate {
		ver = formatEngineVersion(updateStatus.InstalledVersion)
	}
	if hasUpdAvail {
		cur := formatEngineVersion(updateStatus.InstalledVersion)
		if cur == "" {
			cur = ver
		}
		latest := formatEngineVersion(updateStatus.LatestVersion)
		lineText := "Agent → " + latest
		if cur != "" {
			lineText = "Agent " + cur + " → " + latest
		}
		return []engineVersionLine{
			{text: lineText, color: pal.Brand},
			{text: secondLine, color: pal.TextMuted},
		}, tip
	}
	if ver != "" {
		return []engineVersionLine{
			{text: "Agent " + ver, color: primaryColor},
			{text: secondLine, color: pal.TextMuted},
		}, tip
	}
	return []engineVersionLine{
		{text: "Agent 版本未知", color: pal.TextMuted},
		{text: secondLine, color: pal.TextMuted},
	}, tip
}

func engineTwoLayerSummary(engine acphost.EngineInfo, sourceReason string) string {
	if engine.Custom {
		if engine.SupportsACP && engine.SupportsTUI {
			return "自定义对话与终端"
		}
		if engine.SupportsACP {
			return "自定义 ACP 引擎"
		}
		if engine.SupportsTUI {
			return "自定义终端引擎"
		}
		return "未检测到可执行文件"
	}

	withSource := func(base string) string {
		if sourceReason != "" && !strings.Contains(base, sourceReason) {
			return base + " · " + sourceReason
		}
		return base
	}
	switch engine.LayerState() {
	case acphost.EngineLayerReady:
		if engine.ACPMode == acphost.ACPModeAdapter {
			return withSource("主程序 + 独立 ACP 适配器")
		}
		return withSource("内置 ACP 模式")
	case acphost.EngineLayerCLIOnly:
		if engine.ACPMode == acphost.ACPModeAdapter {
			return withSource("主程序已安装 · 未安装 ACP 适配器")
		}
		return withSource("主程序已安装 · 仅终端可用")
	case acphost.EngineLayerAdapterOnly:
		return withSource("缺少主程序 · 仅有 ACP 适配器")
	}
	if sourceReason != "" {
		return sourceReason
	}
	if engine.Kind == "acp" {
		return "内置 ACP 模式"
	}
	return "仅终端"
}

func enginePathTooltip(engine acphost.EngineInfo, customSpec *acphost.CustomEngineSpec, sourceReason string) string {
	var lines []string
	cliPath := strings.TrimSpace(engine.CLIPath)
	if cliPath == "" && engine.SupportsTUI {
		cliPath = strings.TrimSpace(engine.DefaultTUICommand)
		if cliPath == "" {
			cliPath = strings.TrimSpace(engine.TUICommand)
		}
	}
	tuiArgs := engine.TUILaunchArgs
	if len(tuiArgs) == 0 && !engine.HasOverride {
		tuiArgs = engine.DefaultTUIArgs
	}
	acpPath := strings.TrimSpace(engine.ACPPath)
	if acpPath == "" {
		acpPath = strings.TrimSpace(engine.Path)
	}
	if cliPath != "" && acpPath != "" && (!strings.EqualFold(filepath.Clean(cliPath), filepath.Clean(acpPath)) || len(tuiArgs) > 0 || len(engine.LaunchArgs) > 0) {
		lines = append(lines, "终端程序："+formatCmdWithArgs(cliPath, tuiArgs))
		lines = append(lines, "ACP 入口："+formatCmdWithArgs(acpPath, engine.LaunchArgs))
	} else if disp := enginePathDisplay(engine, customSpec, sourceReason); disp != "" {
		lines = append(lines, disp)
	}
	if sourceReason != "" && len(lines) > 0 && !strings.Contains(lines[0], sourceReason) {
		lines = append(lines, sourceReason)
	}
	return strings.Join(lines, "\n")
}

func engineInstallHint(engine acphost.EngineInfo, canInstall bool) string {
	cmdHint := strings.TrimSpace(engine.InstallHint)
	if canInstall {
		if cmdHint != "" {
			return "支持一键安装 · " + cmdHint
		}
		return "支持一键安装"
	}
	if cmdHint != "" {
		return "需手动安装 · " + cmdHint
	}
	return "请手动安装后点击「重新扫描」"
}

func (a *App) defaultEngineOptions() []cds.SelectOption {
	s := &a.settings
	opts := make([]cds.SelectOption, 0, len(s.engines))
	for _, eng := range s.engines {
		if !eng.Enabled || !eng.Available {
			continue
		}
		label := strings.TrimSpace(eng.Label)
		if label == "" {
			label = eng.ID
		}
		opts = append(opts, cds.SelectOption{
			Value:     eng.ID,
			Label:     label,
			BrandHint: strings.Join(engineBrandHints(eng), " "),
		})
	}
	return opts
}

func (a *App) settingsBehaviorSection(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	cds.SettingsSection(c, pal, "糖码工作方式", "", func() {
		cds.SettingRow(c, pal, "默认引擎", "", func() {
			if a.deps.ACP == nil {
				settingsText(c, pal, "不可用")
				return
			}
			opts := a.defaultEngineOptions()
			if len(opts) == 0 {
				settingsText(c, pal, "暂无已安装引擎")
				return
			}
			ui.Box(c).Width(240).Shrink(0).Children(func() {
				if chosen, changed := cds.SelectPopover(c, pal, &s.defaultEngineOpen, s.engine, opts, cds.SelectPopoverConfig{
					Placeholder: "选择默认引擎",
					AnchorLabel: "默认引擎",
					ShowBrand:   true,
					Width:       260,
				}); changed && a.deps.SaveSetting != nil {
					if a.settingsSave("native.code.engine", chosen.Value) {
						s.engine = chosen.Value
					}
				}
			})
		})

		cds.SettingRowWithHelp(c, pal, "空闲回收", "", "空闲超时后自动回收后台引擎进程；设为 0 表示不回收。", func() {
			if !a.code.settingsIdleInited || a.code.settingsIdleSynced != s.idleMinutes {
				a.code.settingsIdleDraft = strconv.Itoa(s.idleMinutes)
				a.code.settingsIdleSynced = s.idleMinutes
				a.code.settingsIdleInited = true
			}
			applyIdle := func(mins int) {
				if a.deps.SaveSetting == nil {
					return
				}
				if a.settingsSave("engine.idleMinutes", mins) {
					s.idleMinutes = mins
					a.code.settingsIdleDraft = strconv.Itoa(mins)
					a.code.settingsIdleSynced = mins
					a.code.settingsIdleInited = true
					s.clearCategoryError()
					if mins == 0 {
						a.Notify("已关闭引擎空闲回收")
					} else {
						a.Notify(fmt.Sprintf("已设置空闲回收为 %d 分钟", mins))
					}
				}
			}
			ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Wrap().Children(func() {
				cds.SegmentedTrack(c, pal, func() {
					for _, preset := range []struct {
						mins  int
						label string
					}{
						{0, "不回收"},
						{5, "5 分钟"},
						{10, "10 分钟"},
						{30, "30 分钟"},
					} {
						if cds.SegmentedOption(c, pal, preset.label, s.idleMinutes == preset.mins, a.deps.SaveSetting == nil).Clicked() {
							applyIdle(preset.mins)
						}
					}
				})
				in := ui.TextInput(c, &a.code.settingsIdleDraft).
					Label("自定义空闲回收分钟数").
					Placeholder("0-1440").
					Width(68)
				ui.Text(c, "分钟").FontSize(cds.TextCaption).TextColor(pal.TextMuted).SingleLine()
				applyCustom := func() {
					raw := strings.TrimSpace(a.code.settingsIdleDraft)
					mins, err := strconv.Atoi(raw)
					if err != nil || mins < 0 || mins > 1440 {
						s.setCategoryError(settingsCatEngines, "空闲回收时间需为 0 到 1440 之间的整数分钟")
						return
					}
					applyIdle(mins)
				}
				if in.Submitted() {
					applyCustom()
				}
				if settingsIconAction(c, pal, "check", "应用", cds.ButtonSecondary, a.deps.SaveSetting == nil) {
					applyCustom()
				}
			})
		})
	})
}

const (
	engineCapColWidth     float32 = 100
	engineVersionColWidth float32 = 216
	engineEnableColWidth  float32 = 44
	engineMoreColWidth    float32 = 28
)

func (a *App) settingsEngines(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	a.ensureACPQueueSubscribed()
	if a.deps.ACP != nil && !s.acpLoaded && !s.busy["acp-refresh"] {
		a.settingsRefreshACP(c, false)
	}

	a.settingsBehaviorSection(c, pal)

	if a.deps.ACP == nil {
		cds.SettingsSection(c, pal, "编程引擎", "", func() {
			settingsEmptyState(c, pal, "本机 ACP 引擎服务不可用。", "", nil)
		})
		return
	}

	customMap := make(map[string]acphost.CustomEngineSpec, len(s.acpCustom))
	for _, spec := range s.acpCustom {
		customMap[spec.ID] = spec
	}

	type engineEntry struct {
		info       acphost.EngineInfo
		customSpec *acphost.CustomEngineSpec
	}

	var installed []engineEntry
	var uninstalled []engineEntry
	seenCustom := make(map[string]bool)

	for _, engine := range s.engines {
		var specPtr *acphost.CustomEngineSpec
		if engine.Custom {
			sp, ok := customMap[engine.ID]
			if !ok {
				continue
			}
			seenCustom[engine.ID] = true
			copySpec := sp
			specPtr = &copySpec
			if engine.Available {
				installed = append(installed, engineEntry{info: engine, customSpec: specPtr})
			} else {
				uninstalled = append(uninstalled, engineEntry{info: engine, customSpec: specPtr})
			}
			continue
		}
		if engine.Available {
			installed = append(installed, engineEntry{info: engine})
		} else {
			uninstalled = append(uninstalled, engineEntry{info: engine})
		}
	}
	for _, spec := range s.acpCustom {
		if seenCustom[spec.ID] {
			continue
		}
		copySpec := spec
		uninstalled = append(uninstalled, engineEntry{
			info: acphost.EngineInfo{
				ID:        spec.ID,
				Label:     spec.Label,
				Command:   spec.Command,
				Args:      append([]string(nil), spec.Args...),
				Env:       spec.Env,
				Icon:      spec.Icon,
				Custom:    true,
				Enabled:   spec.Enabled,
				Available: false,
				Kind:      "acp",
			},
			customSpec: &copySpec,
		})
	}
	uninstalledPriority := func(e acphost.EngineInfo) int {
		switch {
		case e.AdapterOrphaned:
			return 0
		case e.HasOverride || e.Custom:
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(uninstalled, func(i, j int) bool {
		return uninstalledPriority(uninstalled[i].info) < uninstalledPriority(uninstalled[j].info)
	})

	var updatableIDs []string
	for _, item := range installed {
		engine := item.info
		if engine.Kind != "acp" || !s.acpManaged["update:"+engine.ID] {
			continue
		}
		upd, hasUpd := s.acpUpdates[engine.ID]
		if !hasUpd || upd.Status != "update-available" {
			continue
		}
		qStatus, _, _ := s.acpQueue.StatusFor(engine.ID)
		if qStatus == "running" || qStatus == "queued" {
			continue
		}
		updatableIDs = append(updatableIDs, engine.ID)
	}

	ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space3).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "本机 ACP 引擎").
					FontSize(cds.TextHeading).
					FontWeight(cds.UIWeight(cds.WeightSemibold)).
					TextColor(pal.TextPrimary).
					Role(ui.RoleHeading).
					Level(2)
			})
			ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
				if len(updatableIDs) > 0 {
					if cds.IconAction(c, pal, "download", "一键更新", cds.ButtonPrimary, cds.ButtonSM).
						Tooltip(fmt.Sprintf("一键更新 · 升级全部 %d 个可更新引擎", len(updatableIDs))).
						Clicked() {
						a.enqueueAllUpdatableACPEngines(updatableIDs)
					}
				}
				checkLabel := "检查更新"
				if s.busy["acp-updates"] {
					checkLabel = "正在检查…"
				}
				if settingsIconAction(c, pal, "refresh", checkLabel, cds.ButtonSecondary, s.busy["acp-updates"] || s.busy["acp-refresh"]) {
					a.settingsCheckACPUpdates(c)
				}
				refreshLabel := "重新扫描"
				if s.busy["acp-refresh"] {
					refreshLabel = "扫描中…"
				}
				if settingsIconAction(c, pal, "search", refreshLabel, cds.ButtonSecondary, s.busy["acp-refresh"] || s.busy["acp-updates"]) {
					a.settingsScanACP(c, true)
				}
			})
		})

		if s.acpQueue.HasPending() {
			runningText := ""
			if s.acpQueue.Running != nil {
				runningText = fmt.Sprintf("正在%s %s", strings.TrimSuffix(engineActionVerb(s.acpQueue.Running.Action), "引擎"), s.acpQueue.Running.EngineID)
			}
			if len(s.acpQueue.Queued) > 0 {
				runningText += fmt.Sprintf(" · 队列中还有 %d 项待执行", len(s.acpQueue.Queued))
			}
			ui.Row(c).
				FillWidth().
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusBtn).
				Background(pal.BrandSubtle).
				Border(1, pal.Brand.Alpha(0.35)).
				AlignItems(ui.Center).
				Gap(cds.Space2).
				Children(func() {
					cds.StatusDot(c, pal, cds.StatusRunning)
					ui.Text(c, runningText).FontSize(cds.TextCaption).TextColor(pal.TextPrimary).Grow(1)
				})
		}

		if len(installed) == 0 && len(uninstalled) == 0 {
			cds.SettingsTableCard(c, pal, func() {
				label := "重新扫描"
				if s.busy["acp-refresh"] {
					label = "扫描中…"
				}
				settingsEmptyState(c, pal, "未检测到本机引擎", label, func() {
					a.settingsScanACP(c, true)
				})
			})
		}

		if len(installed) > 0 {
			ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
				ui.Row(c).FillWidth().Padding(0, cds.Space4+1, 0, cds.Space1).AlignItems(ui.Center).Gap(cds.Space3).Children(func() {
					ui.Text(c, fmt.Sprintf("已安装 · %d", len(installed))).
						FontSize(cds.TextCaption).
						FontWeight(cds.UIWeight(cds.WeightMedium)).
						TextColor(pal.TextSecondary).
						Grow(1).
						MinWidth(0)
					ui.Row(c).Width(engineCapColWidth).Shrink(0).Justify(ui.Start).Children(func() {
						ui.Text(c, "能力").FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
					})
					ui.Row(c).Width(engineVersionColWidth).Shrink(0).Justify(ui.End).Children(func() {
						ui.Text(c, "版本").FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
					})
					ui.Row(c).Width(engineEnableColWidth).Shrink(0).Justify(ui.End).Children(func() {
						ui.Text(c, "启用").FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
					})
					ui.Box(c).Width(engineMoreColWidth).Shrink(0)
				})

				cds.SettingsTableCard(c, pal, func() {
					for _, item := range installed {
						engine := item.info
						specPtr := item.customSpec
						c.Key("acp-installed:" + engine.ID)
						isDefault := engine.Enabled && s.engine == engine.ID
						updateStatus, hasUpdate := s.acpUpdates[engine.ID]
						sourceReason := engineSourceReason(s.acpManaged, engine.ID)
						canManageUpdate := s.acpManaged["update:"+engine.ID] && engine.Kind == "acp"
						canUninstall := !engine.Custom && s.acpManaged["uninstall:"+engine.ID] && engine.Kind == "acp"

						qStatus, qPos, qResult := s.acpQueue.StatusFor(engine.ID)
						isRunningThis := qStatus == "running"
						isQueuedThis := qStatus == "queued"
						isQueueBusy := isRunningThis || isQueuedThis
						thisEngineBusy := isQueueBusy || engine.Running
						canShowUpgrade := canManageUpdate && hasUpdate && updateStatus.Status == "update-available"
						canInstallACP := !engine.Custom && engine.LayerState() == acphost.EngineLayerCLIOnly && (engine.CanInstall || s.acpManaged["install:"+engine.ID])
						runningAction := ""
						if isRunningThis && s.acpQueue.Running != nil {
							runningAction = s.acpQueue.Running.Action
						}

						subText := engineTwoLayerSummary(engine, sourceReason)
						subColor := pal.TextMuted
						rowTip := enginePathTooltip(engine, specPtr, sourceReason)
						if qStatus == "failed" && qResult.Message != "" {
							subText = "操作失败：" + qResult.Message
							subColor = pal.Danger
						}

						versionLines, versionTip := buildEngineVersionLines(pal, engine, updateStatus, hasUpdate, isRunningThis, isQueuedThis, runningAction, qPos)

						ui.Row(c).FillWidth().MinHeight(64).Padding(12, 0).Gap(cds.Space3).AlignItems(ui.Center).Label("引擎行 " + engine.Label).Children(func() {
							infoRow := ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space3)
							if rowTip != "" {
								infoRow.Tooltip(rowTip)
							}
							infoRow.Children(func() {
								cds.BrandIcon(c, pal, 24, engineBrandHints(engine)...)
								ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
									ui.Row(c).MinHeight(22).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
										nameColor := pal.TextPrimary
										switch {
										case !engine.Enabled:
											nameColor = pal.TextMuted
										case isDefault:
											nameColor = pal.Brand
										}
										ui.Text(c, engine.Label).
											FontSize(cds.TextFootnote).
											FontWeight(cds.UIWeight(cds.WeightMedium)).
											TextColor(nameColor).
											SingleLine()
										if isDefault {
											cds.Badge(c, pal, "默认", cds.ToneBrand)
										}
										if !engine.Enabled {
											cds.Badge(c, pal, "已停用", cds.ToneNeutral)
										}
										if engine.Custom {
											cds.Badge(c, pal, "自定义", cds.ToneNeutral)
										} else if engine.HasOverride {
											cds.Badge(c, pal, "已自定义命令", cds.ToneNeutral)
										}
									})
									ui.Text(c, subText).
										FontSize(cds.TextMicro).
										TextColor(subColor).
										SingleLine()
								})
							})

							ui.Row(c).Width(engineCapColWidth).Shrink(0).AlignItems(ui.Center).Justify(ui.Start).Gap(6).Label("能力 " + engine.Label).Children(func() {
								if engine.SupportsChatUI() {
									cds.Badge(c, pal, "对话", cds.ToneNeutral)
								}
								if engine.SupportsTerminalCLI() {
									cds.Badge(c, pal, "终端", cds.ToneNeutral)
								}
							})

							ui.Row(c).Width(engineVersionColWidth).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Gap(cds.Space2).Label("版本 " + engine.Label).Children(func() {
								vCol := ui.Column(c).AlignItems(ui.End).Gap(2).MinWidth(0)
								if versionTip != "" {
									vCol.Tooltip(versionTip)
								}
								vCol.Children(func() {
									for i, vl := range versionLines {
										fontSize := cds.TextCaption
										if i > 0 {
											fontSize = cds.TextMicro
										}
										ui.Text(c, vl.text).
											FontSize(fontSize).
											TextColor(vl.color).
											SingleLine().
											MinWidth(0)
									}
								})
								if canShowUpgrade {
									upTip := "升级 " + engine.Label
									if updateStatus.LatestVersion != "" {
										upTip = "升级至 " + updateStatus.LatestVersion
									}
									upBtn := cds.IconAction(c, pal, "download", "升级", cds.ButtonPrimary, cds.ButtonXS).
										Label("升级 " + engine.Label).
										Tooltip(upTip).
										Disabled(isQueueBusy)
									if upBtn.Clicked() {
										a.enqueueACPEngineAction(engine.ID, "update", "")
									}
								} else if canInstallACP && !isQueueBusy {
									if settingsButton(c, pal, "安装 ACP", cds.ButtonSecondary, thisEngineBusy) {
										a.enqueueACPEngineAction(engine.ID, "install", "")
									}
								}
							})

							ui.Row(c).Width(engineEnableColWidth).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Children(func() {
								enabled := engine.Enabled
								if ui.Switch(c, &enabled).Label("启用引擎 " + engine.Label).Disabled(thisEngineBusy).Changed() {
									a.setSettingsEngineEnabled(c, engine, enabled)
								}
							})

							ui.Row(c).Width(engineMoreColWidth).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Children(func() {
								moreBtn := ui.ButtonBase(c).
									Size(28, 28).
									Radius(cds.RadiusBtnSM).
									Label("操作 " + engine.Label).
									Tooltip("更多操作")
								bg := ui.Transparent
								fg := pal.TextSecondary
								if moreBtn.Pressed() {
									bg = pal.SurfacePressed
									fg = pal.TextPrimary
								} else if moreBtn.Hovered() {
									bg = pal.SurfaceHover
									fg = pal.TextPrimary
								}
								moreBtn.Background(bg).Children(func() {
									ui.Icon(c, moreHorizontalSVG).Size(cds.IconSizeMD, cds.IconSizeMD).TextColor(fg)
								})
								moreBtn.PopoverMenuButton(func(m *ui.Menu) {
									if isDefault {
										m.Item("当前默认引擎").Disabled(true)
									} else if m.Item("设为默认引擎").Disabled(!engine.Enabled || !engine.Available || a.deps.SaveSetting == nil).Chosen() {
										if a.settingsSave("native.code.engine", engine.ID) {
											s.engine = engine.ID
										}
									}

									if engine.Custom && specPtr != nil {
										m.Separator()
										if m.Item("编辑配置").Chosen() {
											a.startEditCustomACPEngine(*specPtr)
										}
										if canManageUpdate {
											scope := engineUninstallScope(s.acpManaged, engine.ID)
											updateLabel := "更新引擎程序"
											if scope == "adapter" {
												updateLabel = "更新 ACP 适配器"
											}
											if hasUpdate && updateStatus.Status == "update-available" && updateStatus.LatestVersion != "" {
												if scope == "adapter" {
													updateLabel = "更新适配器至 " + updateStatus.LatestVersion
												} else {
													updateLabel = "更新至 " + updateStatus.LatestVersion
												}
											}
											if m.Item(updateLabel).Disabled(isQueueBusy).Chosen() {
												a.enqueueACPEngineAction(engine.ID, "update", "")
											}
										}
										if m.Item("测试握手").Disabled(s.busy["custom-acp-test"]).Chosen() {
											spec := *specPtr
											a.settingsJob(c, "custom-acp-test", func() func() {
												err := a.deps.ACP.TestCustomEngine(spec)
												return func() {
													if err != nil {
														s.setCategoryError(settingsCatEngines, "ACP 握手测试失败："+err.Error())
														a.Notify("ACP 握手测试失败")
													} else {
														s.clearCategoryError()
														a.Notify("ACP 握手测试成功，引擎可用")
													}
												}
											})
										}
										if m.Item("删除").Chosen() {
											s.confirm = "delete-custom-acp"
											s.confirmID = engine.ID
										}
									} else {
										canEditBuiltin := true
										canInstallAdapter := engine.Kind != "acp" && (engine.CanInstall || s.acpManaged["install:"+engine.ID])
										if canEditBuiltin || canInstallAdapter || canManageUpdate || canUninstall {
											m.Separator()
										}
										if canEditBuiltin {
											if m.Item("编辑配置").Chosen() {
												a.startEditBuiltinACPEngine(engine)
											}
											if engine.HasOverride {
												if m.Item("恢复默认配置").Disabled(thisEngineBusy).Chosen() {
													a.resetBuiltinEngineOverride(c, engine.ID)
												}
											}
										}
										if canInstallAdapter {
											if m.Item("安装 ACP 适配器").Disabled(thisEngineBusy).Chosen() {
												a.enqueueACPEngineAction(engine.ID, "install", "")
											}
										}
										if canManageUpdate {
											scope := engineUninstallScope(s.acpManaged, engine.ID)
											updateLabel := "更新引擎程序"
											if scope == "adapter" {
												updateLabel = "更新 ACP 适配器"
											}
											if hasUpdate && updateStatus.Status == "update-available" && updateStatus.LatestVersion != "" {
												if scope == "adapter" {
													updateLabel = "更新适配器至 " + updateStatus.LatestVersion
												} else {
													updateLabel = "更新至 " + updateStatus.LatestVersion
												}
											}
											if m.Item(updateLabel).Disabled(isQueueBusy).Chosen() {
												a.enqueueACPEngineAction(engine.ID, "update", "")
											}
										}
										if canUninstall {
											scope := engineUninstallScope(s.acpManaged, engine.ID)
											uninstallLabel := "卸载引擎程序"
											if scope == "adapter" {
												uninstallLabel = "卸载 ACP 适配器"
											}
											if m.Item(uninstallLabel).Disabled(thisEngineBusy).Chosen() {
												plan := engineUninstallPlan(s.acpManaged, engine.ID)
												s.confirm = "uninstall-acp"
												s.confirmID = engine.ID
												s.confirmLabel = engine.Label
												s.confirmPlan = plan
												s.confirmScope = scope
											}
										}
									}

									copyPath := strings.TrimSpace(engine.Path)
									if copyPath == "" && engine.SupportsTUI {
										copyPath = strings.TrimSpace(engine.DefaultTUICommand)
										if copyPath == "" {
											copyPath = strings.TrimSpace(engine.TUICommand)
										}
									}
									if copyPath != "" {
										m.Separator()
										if m.Item("复制路径").Chosen() {
											c.WriteClipboard(copyPath)
											a.Notify("已复制引擎路径")
										}
									}
								})
							})
						})
					}
				})
			})
		}

		if len(uninstalled) > 0 {
			ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
				ui.Row(c).FillWidth().Padding(cds.Space1, cds.Space2, 0, cds.Space1).AlignItems(ui.Center).Children(func() {
					ui.Text(c, fmt.Sprintf("未安装 · %d", len(uninstalled))).
						FontSize(cds.TextCaption).
						FontWeight(500).
						TextColor(pal.TextSecondary)
				})

				cds.SettingsTableCard(c, pal, func() {
					for _, item := range uninstalled {
						engine := item.info
						specPtr := item.customSpec
						c.Key("acp-uninstalled:" + engine.ID)
						isAdapterOnly := !engine.Custom && (engine.LayerState() == acphost.EngineLayerAdapterOnly || engine.AdapterOrphaned)
						canInstall := !engine.Custom && (engine.CanInstall || (!isAdapterOnly && s.acpManaged["install:"+engine.ID]))
						canCleanup := isAdapterOnly && s.acpManaged["uninstall:"+engine.ID]
						qStatus, qPos, qResult := s.acpQueue.StatusFor(engine.ID)
						isRunningThis := qStatus == "running"
						isQueuedThis := qStatus == "queued"
						thisEngineBusy := isRunningThis || isQueuedThis
						runningAction := "install"
						if isRunningThis && s.acpQueue.Running != nil && s.acpQueue.Running.Action != "" {
							runningAction = s.acpQueue.Running.Action
						}

						var hintText string
						hintColor := pal.TextMuted
						rowTip := ""
						switch {
						case engine.Custom:
							hintText = "未检测到可执行文件，请检查启动命令"
							rowTip = enginePathDisplay(engine, specPtr, "")
						case isAdapterOnly:
							if v := formatEngineVersion(engine.ACPVersion); v != "" {
								hintText = fmt.Sprintf("缺少主程序 · 仅有 ACP 适配器 (ACP %s)", v)
							} else {
								hintText = "缺少主程序 · 仅有 ACP 适配器 (ACP 版本未知)"
							}
							rowTip = enginePathTooltip(engine, nil, "")
						case engine.HasOverride:
							hintText = "自定义启动命令未找到或不可用，请编辑或恢复默认"
							rowTip = enginePathDisplay(engine, nil, "")
						default:
							hintText = engineInstallHint(engine, canInstall)
						}
						if qStatus == "failed" && qResult.Message != "" {
							hintText = engineActionVerb(qResult.Action) + "失败：" + qResult.Message
							hintColor = pal.Danger
						}

						statusLabel := "未安装"
						statusColor := pal.TextMuted
						if isAdapterOnly || engine.HasOverride || engine.Custom {
							statusLabel = ""
						}
						if isRunningThis {
							statusLabel = engineActionRunningLabel(runningAction)
							statusColor = pal.Brand
						} else if isQueuedThis {
							statusLabel = fmt.Sprintf("排队中 (#%d)", qPos)
							statusColor = pal.Warning
						}

						ui.Row(c).FillWidth().MinHeight(64).Padding(12, 0).Gap(cds.Space3).AlignItems(ui.Center).Label("引擎行 " + engine.Label).Children(func() {
							infoRow := ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space3)
							if rowTip != "" {
								infoRow.Tooltip(rowTip)
							}
							infoRow.Children(func() {
								cds.BrandIcon(c, pal, 24, engineBrandHints(engine)...)
								ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
									ui.Row(c).MinHeight(22).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
										ui.Text(c, engine.Label).
											FontSize(cds.TextFootnote).
											FontWeight(500).
											TextColor(pal.TextPrimary).
											SingleLine()
										if engine.Custom {
											cds.Badge(c, pal, "自定义", cds.ToneNeutral)
											cds.Badge(c, pal, "路径未找到", cds.ToneWarning)
										} else if isAdapterOnly {
											cds.Badge(c, pal, "缺少主程序", cds.ToneWarning)
										} else if engine.HasOverride {
											cds.Badge(c, pal, "配置失效", cds.ToneWarning)
										}
									})
									ui.Text(c, hintText).
										FontSize(cds.TextMicro).
										TextColor(hintColor).
										SingleLine()
								})
							})

							ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
								if statusLabel != "" {
									ui.Text(c, statusLabel).
										FontSize(cds.TextCaption).
										TextColor(statusColor).
										SingleLine()
								}

								if engine.Custom && specPtr != nil {
									if settingsButton(c, pal, "编辑", cds.ButtonSecondary, thisEngineBusy) {
										a.startEditCustomACPEngine(*specPtr)
									}
									if settingsButton(c, pal, "删除", cds.ButtonGhostDanger, thisEngineBusy) {
										s.confirm = "delete-custom-acp"
										s.confirmID = engine.ID
									}
								} else if isAdapterOnly {
									if canCleanup {
										cleanupLabel := "清理适配器"
										if isRunningThis && runningAction == "uninstall" {
											cleanupLabel = "正在清理…"
										}
										if settingsButton(c, pal, cleanupLabel, cds.ButtonGhostDanger, thisEngineBusy) {
											s.confirm = "uninstall-acp"
											s.confirmID = engine.ID
											s.confirmLabel = engine.Label
											s.confirmPlan = engineUninstallPlan(s.acpManaged, engine.ID)
											s.confirmScope = "adapter"
										}
									} else if !canInstall && statusLabel == "" {
										ui.Text(c, "需手动清理").
											FontSize(cds.TextCaption).
											TextColor(pal.TextMuted).
											SingleLine()
									}
								} else if engine.HasOverride {
									if settingsButton(c, pal, "恢复默认", cds.ButtonSecondary, thisEngineBusy) {
										a.resetBuiltinEngineOverride(c, engine.ID)
									}
									if settingsButton(c, pal, "编辑", cds.ButtonGhost, thisEngineBusy) {
										a.startEditBuiltinACPEngine(engine)
									}
								}

								if canInstall {
									installLabel := "安装"
									if isAdapterOnly {
										installLabel = "安装主程序"
									}
									btn := ui.ButtonBase(c).
										Height(cds.ButtonHeightSM).
										PaddingX(10).
										Radius(cds.RadiusBtnSM).
										Gap(4).
										AlignItems(ui.Center).
										Label(installLabel + " " + engine.Label).
										Disabled(thisEngineBusy)
									hovered := btn.Hovered() && !btn.IsDisabled()
									pressed := btn.Pressed() && !btn.IsDisabled()
									bg, border, fg := pal.Surface2, pal.Border, pal.TextPrimary
									if pressed {
										bg, border = pal.SurfacePressed, pal.BorderStrong
									} else if hovered {
										bg, border = pal.SurfaceHover, pal.BorderStrong
									}
									btn.Background(bg).Border(1, border).Shadow(0, 1, 2, 0, pal.ShadowSM)
									btn.Children(func() {
										cds.IconView(c, "download", cds.IconSizeXS, fg)
										btnText := installLabel
										if isRunningThis && runningAction == "install" {
											btnText = "正在安装…"
										} else if isQueuedThis {
											btnText = fmt.Sprintf("排队中 (#%d)", qPos)
										}
										ui.Text(c, btnText).FontSize(cds.TextCaption).FontWeight(cds.UIWeight(cds.WeightMedium)).TextColor(fg).SingleLine().Top(cds.OpticalTextOffset(cds.TextCaption))
									})
									if btn.Clicked() {
										a.enqueueACPEngineAction(engine.ID, "install", "")
									}
								}
							})
						})
					}
				})
			})
		}
		ui.Row(c).FillWidth().Padding(cds.Space1, 0, 0, 0).Justify(ui.Start).Children(func() {
			if settingsIconAction(c, pal, "plus", "添加自定义引擎", cds.ButtonSecondary, false) {
				a.startNewCustomACPEngine()
			}
		})
	})
}

func (a *App) resetBuiltinEngineOverride(c *ui.Context, id string) {
	s := &a.settings
	if a.deps.ACP == nil {
		return
	}
	if _, err := a.deps.ACP.ResetBuiltinOverride(id); err != nil {
		msg := "恢复默认配置失败：" + err.Error()
		if s.acpCustomEditing {
			s.acpCustomError = msg
			s.acpCustomTestOK = ""
		} else {
			s.setCategoryError(settingsCatEngines, msg)
		}
		a.Notify("恢复默认配置失败")
		return
	}
	s.clearCategoryError()
	a.deps.ACP.InvalidateCapabilities(id)
	a.code.capabilities.close()
	s.engines = a.deps.ACP.ListAll()
	a.applyCodeEngines(s.engines)
	a.refreshCodeEngines(true)
	a.settingsRefreshACP(c, false)
	if s.acpCustomEditing && s.acpEngineIsBuiltin && s.acpCustomID == id {
		a.collapseEngineModal()
	}
	a.Notify("已恢复默认启动配置")
}

func (a *App) renderEngineModal(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	if !s.acpCustomEditing {
		return
	}
	open := s.acpCustomEditing
	title := "编辑自定义 ACP 引擎"
	switch {
	case s.acpEngineIsBuiltin:
		title = "编辑内置引擎启动配置"
	case s.acpCustomIsNew:
		title = "添加自定义 ACP 引擎"
	}

	width, height := c.Size()
	modalW := min(float32(680), max(1, width-2*cds.Space6))
	modalH := float32(720)
	if height > 0 {
		modalH = min(modalH, max(200, height-2*cds.Space6))
	}
	cds.ModalShellSized(c, pal, &open, title, modalW, modalH, func() {
		ui.Column(c).FillWidth().Grow(1).MinHeight(0).MinWidth(0).Gap(cds.Space3).Children(func() {
			bannerBudget := float32(0)
			if s.acpCustomError != "" || s.acpCustomTestOK != "" {
				bannerBudget = 136
			}
			scrollH := max(120, modalH-148-bannerBudget)
			ui.Scroll(c).FillWidth().MaxHeight(scrollH).Shrink(1).MinHeight(0).MinWidth(0).Padding(0, cds.Space4, 0, 0).Gap(cds.Space2).Children(func() {
				a.renderEngineModalForm(c, pal)
			})

			if s.acpCustomError != "" {
				cds.BoundedStatusBanner(c, pal, s.acpCustomError, cds.ToneDanger, 120)
			} else if s.acpCustomTestOK != "" {
				cds.BoundedStatusBanner(c, pal, s.acpCustomTestOK, cds.ToneSuccess, 120)
			}

			ui.Row(c).FillWidth().Shrink(0).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
					testLabel := "测试握手"
					if s.busy["custom-acp-test"] {
						testLabel = "测试中…"
					}
					if settingsButton(c, pal, testLabel, cds.ButtonSecondary, s.busy["custom-acp-test"]) {
						a.runEngineModalHandshakeTest(c)
					}
					if s.acpEngineIsBuiltin && s.acpEngineHasOverride {
						if settingsIconAction(c, pal, "rotate-ccw", "恢复默认", cds.ButtonGhostDanger, false) {
							a.resetBuiltinEngineOverride(c, s.acpCustomID)
						}
					}
				})

				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
					if settingsIconAction(c, pal, "close", "取消", cds.ButtonGhost, false) {
						a.collapseEngineModal()
					}
					saveLabel := "保存引擎"
					if s.acpEngineIsBuiltin {
						saveLabel = "保存配置"
					}
					if cds.IconAction(c, pal, "save", saveLabel, cds.ButtonPrimary, cds.ButtonMD).Clicked() {
						a.saveEngineModal(c)
					}
				})
			})
		})
	})
	if !open {
		a.collapseEngineModal()
	}
}

func engineExecutableBaseName(rawCmd string) string {
	normCmd, _ := acphost.NormalizeCommandAndArgs(rawCmd, nil)
	if normCmd == "" {
		return ""
	}
	base := filepath.Base(normCmd)
	ext := strings.ToLower(filepath.Ext(base))
	switch ext {
	case ".exe", ".cmd", ".bat", ".com":
		base = base[:len(base)-len(ext)]
	}
	return strings.ToLower(strings.TrimSpace(base))
}

func resolveACPModeBadge(acpCmd string, acpArgs []string, tuiCmd string) (label string, isAdapter bool) {
	acpBase := engineExecutableBaseName(acpCmd)
	tuiBase := engineExecutableBaseName(tuiCmd)
	if acpBase == "" {
		return "", false
	}
	if acpBase == "npx" || strings.HasSuffix(acpBase, "-acp") {
		return "独立 ACP 适配器", true
	}
	if tuiBase != "" {
		if acpBase != tuiBase {
			return "独立 ACP 适配器", true
		}
		return "内置 ACP 模式", false
	}
	if slices.Contains(acpArgs, "acp") || slices.Contains(acpArgs, "--acp") {
		return "内置 ACP 模式", false
	}
	if len(acpArgs) == 0 {
		return "独立 ACP 适配器", true
	}
	return "内置 ACP 模式", false
}

type engineLaunchCardConfig struct {
	cmdAccessibilityLabel     string
	argsAccessibilityLabel    string
	tuiCmdAccessibilityLabel  string
	tuiArgsAccessibilityLabel string
	cmdPlaceholder            string
	argsPlaceholder           string
	tuiCmdPlaceholder         string
	tuiArgsPlaceholder        string
	cmdRequired               bool
}

func (a *App) renderEngineLaunchModeCards(c *ui.Context, pal cds.Palette, cfg engineLaunchCardConfig) {
	s := &a.settings
	acpArgs := splitCommandArgs(s.acpCustomArgs)
	modeLabel, isAdapter := resolveACPModeBadge(s.acpCustomCommand, acpArgs, s.acpCustomTUICommand)
	argsPlaceholder := cfg.argsPlaceholder
	if argsPlaceholder == "" {
		if isAdapter {
			argsPlaceholder = "留空（独立适配器无需参数）"
		} else {
			argsPlaceholder = "例如 --acp 或 acp"
		}
	}

	c.Key("engine-acp-mode-card")
	cds.SurfaceCard(c, pal, cds.RadiusBtn).FillWidth().Padding(cds.Space2, cds.Space3).Gap(cds.Space1).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
			ui.Text(c, "ACP 对话模式").FontSize(cds.TextCaption).FontWeight(cds.UIWeight(cds.WeightSemibold)).TextColor(pal.TextPrimary).SingleLine()
			if modeLabel != "" {
				tone := cds.ToneBrand
				if isAdapter {
					tone = cds.ToneNeutral
				}
				cds.Badge(c, pal, modeLabel, tone)
			}
		})
		settingsRequiredField(c, pal, false, "ACP 启动命令", "", cfg.cmdRequired, func() {
			c.Key("engine-cmd")
			ui.TextInput(c, &s.acpCustomCommand).Label(cfg.cmdAccessibilityLabel).Placeholder(cfg.cmdPlaceholder).FillWidth()
		})
		settingsRequiredField(c, pal, false, "ACP 启动参数", "", false, func() {
			c.Key("engine-args")
			ui.TextInput(c, &s.acpCustomArgs).Label(cfg.argsAccessibilityLabel).Placeholder(argsPlaceholder).FillWidth()
		})
	})

	c.Key("engine-tui-mode-card")
	cds.SurfaceCard(c, pal, cds.RadiusBtn).FillWidth().Padding(cds.Space2, cds.Space3).Gap(cds.Space1).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
			ui.Text(c, "终端模式").FontSize(cds.TextCaption).FontWeight(cds.UIWeight(cds.WeightSemibold)).TextColor(pal.TextPrimary).SingleLine()
			if !s.acpEngineIsBuiltin {
				ui.Text(c, "可选").FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
			}
		})
		settingsRequiredField(c, pal, false, "终端启动命令", "", false, func() {
			c.Key("engine-tui-cmd")
			ui.TextInput(c, &s.acpCustomTUICommand).Label(cfg.tuiCmdAccessibilityLabel).Placeholder(cfg.tuiCmdPlaceholder).FillWidth()
		})
		settingsRequiredField(c, pal, false, "终端启动参数", "", false, func() {
			c.Key("engine-tui-args")
			ui.TextInput(c, &s.acpCustomTUIArgs).Label(cfg.tuiArgsAccessibilityLabel).Placeholder(cfg.tuiArgsPlaceholder).FillWidth()
		})
	})
}

func (a *App) renderEngineModalForm(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	if s.acpEngineIsBuiltin {
		eng, _ := a.findSettingsEngine(s.acpCustomID)
		ui.Row(c).FillWidth().Padding(cds.Space2, cds.Space3).Radius(cds.RadiusBtn).Background(pal.Surface2).Border(1, pal.Border).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Grow(1).MinWidth(0).Children(func() {
				cds.BrandIcon(c, pal, 20, s.acpCustomIcon, s.acpCustomID, s.acpCustomLabel)
				ui.Text(c, s.acpCustomLabel).FontSize(cds.TextFootnote).FontWeight(cds.UIWeight(cds.WeightSemibold)).TextColor(pal.TextPrimary).SingleLine()
				cds.Badge(c, pal, "内置引擎", cds.ToneNeutral)
				if s.acpEngineHasOverride {
					cds.Badge(c, pal, "已自定义命令", cds.ToneBrand)
				}
				if !s.acpCustomEnabled {
					cds.Badge(c, pal, "已停用", cds.ToneNeutral)
				}
			})
			ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space3).Children(func() {
				ui.Text(c, "标识："+s.acpCustomID).Font(cds.FontMono).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
				ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
					ui.Text(c, "启用").FontSize(cds.TextCaption).FontWeight(cds.UIWeight(cds.WeightMedium)).TextColor(pal.TextSecondary).SingleLine()
					ui.Switch(c, &s.acpCustomEnabled).Label("启用内置引擎")
				})
			})
		})

		defCmd, defArgs := acphost.NormalizeCommandAndArgs(eng.DefaultPath, eng.DefaultArgs)
		cmdHint := strings.TrimSpace(defCmd)
		if cmdHint == "" {
			cmdHint = "自动检测"
		}
		argsHint := formatCommandArgs(defArgs)
		if argsHint == "" {
			argsHint = "留空（独立适配器无需参数）"
		}
		defTUI, defTUIArgs := acphost.NormalizeCommandAndArgs(eng.DefaultTUICommand, eng.DefaultTUIArgs)
		tuiHint := strings.TrimSpace(defTUI)
		if tuiHint == "" {
			tuiHint = "自动检测"
		}
		tuiArgsHint := formatCommandArgs(defTUIArgs)
		if tuiArgsHint == "" {
			tuiArgsHint = "留空则无附加参数"
		}

		a.renderEngineLaunchModeCards(c, pal, engineLaunchCardConfig{
			cmdAccessibilityLabel:     "内置引擎启动命令",
			argsAccessibilityLabel:    "内置引擎命令参数",
			tuiCmdAccessibilityLabel:  "内置引擎终端启动命令",
			tuiArgsAccessibilityLabel: "内置引擎终端启动参数",
			cmdPlaceholder:            cmdHint,
			argsPlaceholder:           argsHint,
			tuiCmdPlaceholder:         tuiHint,
			tuiArgsPlaceholder:        tuiArgsHint,
		})

		settingsRequiredFieldWithHelp(c, pal, false, "环境变量 (可选)", "", "每行一条，格式为 KEY=VALUE。", false, func() {
			c.Key("engine-env")
			ui.TextArea(c, &s.acpCustomEnv).Label("内置引擎环境变量").FillWidth().Height(72)
		})
		return
	}

	ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(cds.Space3).Children(func() {
		settingsRequiredField(c, pal, true, "引擎 ID", "", true, func() {
			c.Key("engine-id")
			in := ui.TextInput(c, &s.acpCustomID).Label("自定义引擎 ID").Placeholder("例如 my-agent").FillWidth()
			if !s.acpCustomIsNew {
				in.ReadOnly(true)
			}
		})
		settingsRequiredField(c, pal, true, "显示名称", "", true, func() {
			c.Key("engine-label")
			ui.TextInput(c, &s.acpCustomLabel).Label("自定义引擎名称").Placeholder("例如 My ACP Agent").FillWidth()
		})
		ui.Column(c).Shrink(0).Gap(cds.Space1).Children(func() {
			settingsFieldLabel(c, pal, "启用", false)
			ui.Row(c).Height(32).AlignItems(ui.Center).Children(func() {
				ui.Switch(c, &s.acpCustomEnabled).Label("启用自定义引擎")
			})
		})
	})

	a.renderEngineLaunchModeCards(c, pal, engineLaunchCardConfig{
		cmdAccessibilityLabel:     "自定义引擎命令",
		argsAccessibilityLabel:    "自定义引擎参数",
		tuiCmdAccessibilityLabel:  "自定义引擎终端启动命令",
		tuiArgsAccessibilityLabel: "自定义引擎终端启动参数",
		cmdPlaceholder:            "例如 codex-acp、npx 或可执行文件路径",
		tuiCmdPlaceholder:         "例如 my-agent",
		tuiArgsPlaceholder:        "留空则无附加参数",
		cmdRequired:               true,
	})

	a.renderEngineIconPicker(c, pal)

	a.renderCustomUpdateConfigSection(c, pal)

	settingsRequiredFieldWithHelp(c, pal, false, "环境变量 (可选)", "", "每行一条，格式为 KEY=VALUE。", false, func() {
		c.Key("engine-env")
		ui.TextArea(c, &s.acpCustomEnv).Label("自定义引擎环境变量").FillWidth().Height(68)
	})
}

func (a *App) renderEngineIconPicker(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	settingsRequiredField(c, pal, false, "图标标识 (可选)", "", false, func() {
		currentLabel := cds.IconDisplayLabel(s.acpCustomIcon)
		if currentLabel == "" {
			currentLabel = "自动匹配"
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
			ui.Row(c).
				Grow(1).
				MinWidth(0).
				Height(34).
				Padding(0, cds.Space3).
				Radius(cds.RadiusBtn).
				Background(pal.Surface2).
				Border(1, pal.Border).
				AlignItems(ui.Center).
				Gap(cds.Space2).
				Children(func() {
					cds.BrandIconWithFallback(c, pal, 18, "engine", pal.TextSecondary, pal.TextPrimary, s.acpCustomIcon, s.acpCustomID, s.acpCustomLabel)
					textColor := pal.TextPrimary
					if strings.TrimSpace(s.acpCustomIcon) == "" {
						textColor = pal.TextMuted
					}
					ui.Text(c, currentLabel).FontSize(cds.TextCaption).TextColor(textColor).SingleLine().Grow(1)
				})
			toggleLabel := "选择图标"
			toggleIcon := "chevron-down"
			if s.acpIconPickerOpen {
				toggleLabel = "收起图标"
				toggleIcon = "chevron-up"
			}
			if settingsIconAction(c, pal, toggleIcon, toggleLabel, cds.ButtonSecondary, false) {
				s.acpIconPickerOpen = !s.acpIconPickerOpen
			}
			if strings.TrimSpace(s.acpCustomIcon) != "" {
				if settingsIconAction(c, pal, "trash", "清除", cds.ButtonGhost, false) {
					s.acpCustomIcon = ""
				}
			}
		})

		if s.acpIconPickerOpen {
			c.Key("engine-icon-picker")
			cds.SurfaceCard(c, pal, cds.RadiusBtn).FillWidth().Padding(cds.Space2, cds.Space3).Gap(cds.Space2).Children(func() {
				c.Key("engine-icon-search")
				ui.TextInput(c, &s.acpIconQuery).
					Label("搜索图标").
					Placeholder("输入品牌或图标名称搜索（如 openai / claude / terminal）…").
					FillWidth()

				catalog := cds.AllSelectableIcons()
				q := strings.ToLower(strings.TrimSpace(s.acpIconQuery))
				const maxVisible = 72
				matched := make([]cds.SelectableIcon, 0, maxVisible)
				totalMatches := 0
				for _, item := range catalog {
					if q != "" && !strings.Contains(strings.ToLower(item.Label), q) && !strings.Contains(strings.ToLower(item.ID), q) {
						continue
					}
					totalMatches++
					if len(matched) < maxVisible {
						matched = append(matched, item)
					}
				}

				countText := fmt.Sprintf("共 %d 个", totalMatches)
				if totalMatches > len(matched) {
					countText = fmt.Sprintf("显示 %d / %d", len(matched), totalMatches)
				}
				ui.Text(c, countText).FontSize(cds.TextMicro).TextColor(pal.TextMuted)

				if len(matched) == 0 {
					ui.Box(c).FillWidth().Padding(cds.Space3).Center().Children(func() {
						ui.Text(c, "未找到匹配的图标").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
					})
					return
				}

				ui.Scroll(c).FillWidth().Height(176).Children(func() {
					ui.Grid(c).Columns(3).FillWidth().Gap(cds.Space1).Children(func() {
						for _, item := range matched {
							c.Key("icon-opt:" + item.ID)
							active := s.acpCustomIcon == item.ID
							btn := ui.ButtonBase(c).
								FillWidth().
								Height(32).
								Padding(0, cds.Space2).
								Radius(cds.RadiusBtnSM).
								AlignItems(ui.Center).
								Justify(ui.Start).
								Gap(cds.Space2).
								Label(item.Label).
								Checked(active)
							bg, border := pal.Surface1, pal.Border
							switch {
							case active:
								bg, border = pal.BrandSubtle, pal.Brand
							case btn.Pressed():
								bg = pal.SurfacePressed
							case btn.Hovered():
								bg = pal.SurfaceHover
							}
							btn.Background(bg).Border(1, border).Children(func() {
								cds.BrandIconWithFallback(c, pal, 16, "engine", pal.TextSecondary, pal.TextPrimary, item.ID)
								ui.Text(c, item.Label).FontSize(cds.TextMicro).TextColor(pal.TextPrimary).SingleLine().Grow(1).MinWidth(0).Top(cds.OpticalTextOffset(cds.TextMicro))
							})
							if btn.Clicked() {
								s.acpCustomIcon = item.ID
								s.acpIconPickerOpen = false
							}
						}
					})
				})
			})
		}
	})
}

func (a *App) renderCustomUpdateConfigSection(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
			summary := "自动检测"
			switch s.acpCustomUpdateSrc {
			case "npm", "bun", "uv", "pip", "self", "custom", "none":
				summary = s.acpCustomUpdateSrc
			}
			ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
				ui.Text(c, "更新配置 (可选)").FontSize(cds.TextCaption).FontWeight(500).TextColor(pal.TextPrimary)
				cds.Badge(c, pal, summary, cds.ToneNeutral)
			})
			toggleText := "展开"
			toggleIcon := "chevron-down"
			if s.acpCustomUpdateOpen {
				toggleText = "收起"
				toggleIcon = "chevron-up"
			}
			if settingsIconAction(c, pal, toggleIcon, toggleText, cds.ButtonGhost, false) {
				s.acpCustomUpdateOpen = !s.acpCustomUpdateOpen
			}
		})

		if !s.acpCustomUpdateOpen {
			return
		}

		c.Key("custom-update-config")
		cds.SurfaceCard(c, pal, cds.RadiusBtn).FillWidth().Padding(cds.Space3, cds.Space3).Gap(cds.Space2).Children(func() {
			ui.Text(c, "更新来源").FontSize(cds.TextMicro).FontWeight(600).TextColor(pal.TextMuted)
			ui.Row(c).FillWidth().Gap(cds.Space1).Wrap().Children(func() {
				for _, opt := range []struct {
					val   string
					label string
				}{
					{"", "自动"},
					{"npm", "npm"},
					{"bun", "bun"},
					{"uv", "uv"},
					{"pip", "pip"},
					{"self", "自更新"},
					{"custom", "自定义命令"},
					{"none", "禁用"},
				} {
					if cds.ChoiceButton(c, pal, opt.label, s.acpCustomUpdateSrc == opt.val, false).Clicked() {
						s.acpCustomUpdateSrc = opt.val
					}
				}
			})

			switch s.acpCustomUpdateSrc {
			case "npm", "bun", "uv", "pip":
				settingsRequiredField(c, pal, false, "包名", "", true, func() {
					c.Key("custom-pkg-name")
					ui.TextInput(c, &s.acpCustomPkgName).Label("包名").Placeholder("例如 @org/agent-acp").FillWidth()
				})
			case "custom":
				settingsRequiredField(c, pal, false, "更新命令", "", true, func() {
					c.Key("custom-upd-cmd")
					ui.TextInput(c, &s.acpCustomUpdateCmd).Label("更新命令").Placeholder("例如 my-agent").FillWidth()
				})
				settingsRequiredField(c, pal, false, "更新参数", "", false, func() {
					c.Key("custom-upd-args")
					ui.TextInput(c, &s.acpCustomUpdateArgs).Label("更新参数").Placeholder("例如 update --yes").FillWidth()
				})
			}

			if s.acpCustomUpdateSrc != "none" {
				settingsRequiredFieldWithHelp(c, pal, false, "版本检查参数 (可选)", "", "默认 --version，多个参数以空格分隔。", false, func() {
					c.Key("custom-ver-args")
					ui.TextInput(c, &s.acpCustomVersionArgs).Label("版本检查参数").Placeholder("例如 --version").FillWidth()
				})
			}
		})
	})
}

func (a *App) runEngineModalHandshakeTest(c *ui.Context) {
	s := &a.settings
	if a.deps.ACP == nil {
		return
	}
	if s.acpEngineIsBuiltin {
		ov, err := a.buildBuiltinEngineOverride()
		if err != nil {
			s.acpCustomError = err.Error()
			s.acpCustomTestOK = ""
			return
		}
		cmd := ov.Command
		if cmd == "" {
			if eng, ok := a.findSettingsEngine(s.acpCustomID); ok {
				cmd = strings.TrimSpace(eng.DefaultPath)
				if cmd == "" {
					cmd = strings.TrimSpace(eng.Path)
				}
			}
		}
		var args []string
		if ov.Args != nil {
			args = *ov.Args
		} else if eng, ok := a.findSettingsEngine(ov.ID); ok {
			args = eng.DefaultArgs
		}
		s.acpCustomError = ""
		s.acpCustomTestOK = ""
		a.settingsJob(c, "custom-acp-test", func() func() {
			err := a.deps.ACP.TestEngineCommand(cmd, args, ov.Env)
			return func() {
				if !s.acpCustomEditing {
					return
				}
				if err != nil {
					s.acpCustomError = err.Error()
					s.acpCustomTestOK = ""
					a.Notify("ACP 握手测试失败")
				} else {
					s.acpCustomError = ""
					s.acpCustomTestOK = "ACP 握手测试成功，引擎可用"
					a.Notify("ACP 握手测试成功")
				}
			}
		})
		return
	}

	spec, err := a.buildCustomACPEngineSpec()
	if err != nil {
		s.acpCustomError = err.Error()
		s.acpCustomTestOK = ""
		return
	}
	s.acpCustomError = ""
	s.acpCustomTestOK = ""
	a.settingsJob(c, "custom-acp-test", func() func() {
		err := a.deps.ACP.TestCustomEngine(spec)
		return func() {
			if !s.acpCustomEditing {
				return
			}
			if err != nil {
				s.acpCustomError = err.Error()
				s.acpCustomTestOK = ""
				a.Notify("ACP 握手测试失败")
			} else {
				s.acpCustomError = ""
				s.acpCustomTestOK = "ACP 握手测试成功，引擎可用"
				a.Notify("ACP 握手测试成功")
			}
		}
	})
}

func (a *App) saveEngineModal(c *ui.Context) {
	s := &a.settings
	if a.deps.ACP == nil {
		return
	}
	if s.acpEngineIsBuiltin {
		ov, err := a.buildBuiltinEngineOverride()
		if err != nil {
			s.acpCustomError = err.Error()
			s.acpCustomTestOK = ""
			return
		}
		if _, err := a.deps.ACP.SaveBuiltinOverride(ov); err != nil {
			s.acpCustomError = "保存内置引擎配置失败：" + err.Error()
			s.acpCustomTestOK = ""
			return
		}
		a.collapseEngineModal()
		a.deps.ACP.InvalidateCapabilities(ov.ID)
		a.code.capabilities.close()
		s.engines = a.deps.ACP.ListAll()
		a.applyCodeEngines(s.engines)
		if ov.Disabled {
			a.reconcileDefaultEngineAfterDisable(ov.ID)
		}
		a.refreshCodeEngines(true)
		a.settingsRefreshACP(c, false)
		a.Notify("内置引擎配置已保存")
		return
	}

	spec, err := a.buildCustomACPEngineSpec()
	if err != nil {
		s.acpCustomError = err.Error()
		s.acpCustomTestOK = ""
		return
	}
	if err := a.deps.ACP.SaveCustomEngine(spec); err != nil {
		s.acpCustomError = "保存自定义引擎失败：" + err.Error()
		s.acpCustomTestOK = ""
		return
	}
	a.collapseEngineModal()
	a.deps.ACP.InvalidateCapabilities(spec.ID)
	a.code.capabilities.close()
	s.acpCustom = a.deps.ACP.ListCustomEngines()
	s.engines = a.deps.ACP.ListAll()
	a.applyCodeEngines(s.engines)
	if !spec.Enabled {
		a.reconcileDefaultEngineAfterDisable(spec.ID)
	}
	a.refreshCodeEngines(true)
	a.settingsRefreshACP(c, false)
	a.Notify("自定义 ACP 引擎已保存")
}
