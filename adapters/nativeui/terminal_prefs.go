package nativeui

import (
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/terminal"
)

const customShellOptionValue = "__custom__"

type terminalPrefsState struct {
	loaded        bool
	closerAdded   bool
	pref          string
	pickerOpen    bool
	customEditing bool
	customDraft   string
}

var appTerminalPrefs sync.Map // *App -> *terminalPrefsState

func (a *App) termPrefs() *terminalPrefsState {
	if existing, ok := appTerminalPrefs.Load(a); ok {
		return existing.(*terminalPrefsState)
	}
	st := &terminalPrefsState{}
	actual, loaded := appTerminalPrefs.LoadOrStore(a, st)
	st = actual.(*terminalPrefsState)
	if !loaded && !st.closerAdded {
		st.closerAdded = true
		a.AddCloser(func() {
			appTerminalPrefs.Delete(a)
		})
	}
	return st
}

func (a *App) ensureTerminalPrefsLoaded() *terminalPrefsState {
	st := a.termPrefs()
	if st.loaded {
		return st
	}
	st.loaded = true
	if a.deps.LoadSettings != nil {
		if cfg, err := a.deps.LoadSettings(); err == nil && cfg != nil {
			if raw, ok := cfg[terminal.DefaultShellSettingKey].(string); ok {
				st.pref = strings.TrimSpace(raw)
			}
		}
	}
	terminal.SetDefaultShellPreference(st.pref)
	if st.pref != "" && !isDetectedShellPref(st.pref, terminal.DetectLocalShells()) {
		st.customEditing = true
		st.customDraft = st.pref
	}
	return st
}

func isDetectedShellPref(pref string, detected []terminal.ShellOption) bool {
	trimmed := strings.TrimSpace(pref)
	if trimmed == "" || strings.EqualFold(trimmed, "auto") {
		return true
	}
	for _, opt := range detected {
		if strings.EqualFold(opt.ID, trimmed) {
			return true
		}
	}
	return false
}

// defaultShellPref returns the currently configured terminal.defaultShell value.
func (a *App) defaultShellPref() string {
	return a.ensureTerminalPrefsLoaded().pref
}

func (a *App) setDefaultShellPref(pref string) bool {
	trimmed := strings.TrimSpace(pref)
	if !a.settingsSave(terminal.DefaultShellSettingKey, trimmed) {
		return false
	}
	st := a.ensureTerminalPrefsLoaded()
	st.pref = trimmed
	terminal.SetDefaultShellPreference(trimmed)
	return true
}

// preferredShellOption returns the resolved local shell option honoring
// terminal.defaultShell (with automatic fallback to the best detected shell).
func (a *App) preferredShellOption() terminal.ShellOption {
	spec, err := terminal.ResolveInteractiveShell(a.defaultShellPref())
	if err != nil {
		return terminal.ShellOption{}
	}
	return spec.Option()
}

// preferredInteractiveShellCmd returns the argv slice [path, args...] for
// spawning an interactive UI terminal (Ghostty / PTY).
func (a *App) preferredInteractiveShellCmd() []string {
	return a.preferredShellOption().InteractiveCommand()
}

func appendShellEnvForCmd(env []string, shellCmd []string) []string {
	if len(shellCmd) == 0 {
		return env
	}
	if terminal.NeedsChereInvoking(terminal.ShellSpecForPath(shellCmd[0])) {
		return append(env, "CHERE_INVOKING=1")
	}
	return env
}

func (a *App) settingsTerminalSection(c *ui.Context, pal cds.Palette) {
	st := a.ensureTerminalPrefsLoaded()
	detected := terminal.DetectLocalShells()

	autoBrand := "shell-pwsh"
	autoDesc := "根据系统自动选择可用内置 Shell"
	if len(detected) > 0 {
		autoBrand = detected[0].Icon
		autoDesc = "当前自动选择：" + detected[0].Label
	}

	opts := make([]cds.SelectOption, 0, len(detected)+2)
	opts = append(opts, cds.SelectOption{
		Value:       "",
		Label:       "自动（推荐）",
		Description: autoDesc,
		BrandHint:   autoBrand,
	})
	for _, sh := range detected {
		desc := sh.Path
		if sh.Description != "" {
			desc = sh.Description + " · " + sh.Path
		}
		opts = append(opts, cds.SelectOption{
			Value:       sh.ID,
			Label:       sh.Label,
			Description: desc,
			BrandHint:   sh.Icon,
		})
	}
	opts = append(opts, cds.SelectOption{
		Value:       customShellOptionValue,
		Label:       "自定义路径…",
		Description: "指定本机任意 Shell 可执行文件路径",
		BrandHint:   "shell-custom",
	})

	selectedVal := st.pref
	if st.customEditing || (selectedVal != "" && !isDetectedShellPref(selectedVal, detected)) {
		selectedVal = customShellOptionValue
		if !st.customEditing && st.customDraft == "" {
			st.customDraft = st.pref
		}
	}

	cds.SettingsSection(c, pal, "默认终端", "", func() {
		cds.SettingRowWithHelp(c, pal, "默认终端程序", "", "配置糖包内置交互终端与 Agent 命令工具使用的 Shell（非外部终端模拟器如 Windows Terminal / iTerm2 / Alacritty）。若所选 Shell 不可用或不支持非交互执行，将自动回退至系统默认 Shell。", func() {
			ui.Box(c).Width(260).Shrink(0).Children(func() {
				if chosen, changed := cds.SelectPopover(c, pal, &st.pickerOpen, selectedVal, opts, cds.SelectPopoverConfig{
					Placeholder: "选择默认终端",
					AnchorLabel: "默认终端程序",
					ShowBrand:   true,
					Width:       320,
				}); changed {
					if chosen.Value == customShellOptionValue {
						st.customEditing = true
						if st.customDraft == "" && st.pref != "" && !isDetectedShellPref(st.pref, detected) {
							st.customDraft = st.pref
						}
					} else {
						st.customEditing = false
						if a.setDefaultShellPref(chosen.Value) {
							if chosen.Value == "" {
								a.Notify("已切换默认终端为自动选择")
							} else {
								a.Notify("已切换默认终端为 " + chosen.Label)
							}
							c.Invalidate()
						}
					}
				}
			})
		})

		if selectedVal == customShellOptionValue {
			placeholder := "/usr/local/bin/zsh"
			if runtime.GOOS == "windows" {
				placeholder = `C:\Program Files\Git\bin\bash.exe`
			}
			draft := strings.TrimSpace(st.customDraft)
			var (
				resolvedPath string
				dialect      string
				valErr       error
			)
			if draft != "" {
				resolvedPath, dialect, valErr = terminal.ValidateShellPath(draft)
			}

			applyCustom := func() {
				if draft == "" {
					a.settings.setCategoryError(settingsCatGeneralAppearance, "请输入自定义终端可执行文件路径")
					return
				}
				if valErr != nil {
					a.settings.setCategoryError(settingsCatGeneralAppearance, "终端路径无效："+valErr.Error())
					return
				}
				if a.setDefaultShellPref(resolvedPath) {
					st.customDraft = resolvedPath
					st.customEditing = true
					a.Notify("已保存自定义默认终端")
					c.Invalidate()
				}
			}

			cds.SettingRow(c, pal, "自定义可执行路径", "", func() {
				ui.Column(c).Width(360).Shrink(0).Gap(cds.Space1).Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
						in := ui.TextInput(c, &st.customDraft).
							Label("自定义终端路径").
							Placeholder(placeholder).
							Grow(1).
							MinWidth(0)
						if in.Submitted() {
							applyCustom()
						}
						if settingsIconAction(c, pal, "check", "应用", cds.ButtonSecondary, a.deps.SaveSetting == nil || draft == "" || valErr != nil) {
							applyCustom()
						}
					})
					switch {
					case draft == "":
						ui.Text(c, "输入可执行文件完整路径或 PATH 中的命令名").
							FontSize(cds.TextMicro).
							TextColor(pal.TextMuted).
							SingleLine()
					case valErr != nil:
						ui.Text(c, "路径不可用："+valErr.Error()).
							FontSize(cds.TextMicro).
							TextColor(pal.Danger).
							SingleLine()
					case dialect == terminal.DialectUnknown:
						ui.Text(c, fmt.Sprintf("路径有效（%s）；Agent 工具将安全回退至系统终端", resolvedPath)).
							FontSize(cds.TextMicro).
							TextColor(pal.Warning).
							SingleLine()
					default:
						if name := terminal.ShellDialectDisplayName(dialect); name != "" {
							ui.Text(c, fmt.Sprintf("路径有效（已识别为 %s）：%s", name, resolvedPath)).
								FontSize(cds.TextMicro).
								TextColor(pal.Success).
								SingleLine()
						} else {
							ui.Text(c, "路径有效："+resolvedPath).
								FontSize(cds.TextMicro).
								TextColor(pal.Success).
								SingleLine()
						}
					}
				})
			})
		}
	})
}
