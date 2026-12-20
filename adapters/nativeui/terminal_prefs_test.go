package nativeui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/adeview"
	"tangbao/internal/codedb"
	"tangbao/internal/terminal"
)

func TestSettingsEnginesTwoLayerAdapterOnlyAndVersionUpdates(t *testing.T) {
	app, _ := newTestApp(t)
	acpSvc := acphost.NewService(acphost.Deps{DataDir: t.TempDir()})
	t.Cleanup(func() { _ = acpSvc.Close() })
	app.deps.ACP = acpSvc
	app.settingsInit()
	app.settings.acpLoaded = true
	app.settings.acpManaged = map[string]bool{
		"uninstall:codex":     true,
		"plan:codex:testplan": true,
		"update:claude-code":  true,
	}
	app.settings.acpUpdates = map[string]acphost.EngineUpdateStatus{
		"claude-code": {
			ID:               "claude-code",
			InstalledVersion: "0.118.1",
			LatestVersion:    "0.120.0",
			Status:           "update-available",
			Scope:            "adapter",
			Message:          "ACP 适配器可更新至 0.120.0",
		},
	}
	app.settings.engines = []acphost.EngineInfo{
		{
			ID:           "claude-code",
			Label:        "Claude Code",
			Kind:         "acp",
			Enabled:      true,
			Available:    true,
			CLIInstalled: true,
			CLIVersion:   "2.1.7",
			ACPMode:      acphost.ACPModeAdapter,
			ACPInstalled: true,
			ACPVersion:   "0.118.1",
			SupportsACP:  true,
			SupportsTUI:  true,
		},
		{
			ID:           "codebuddy",
			Label:        "WorkBuddy",
			Kind:         "acp",
			Enabled:      true,
			Available:    true,
			CLIInstalled: true,
			ACPMode:      acphost.ACPModeBuiltin,
			ACPInstalled: true,
			SupportsACP:  true,
			SupportsTUI:  true,
		},
		{
			ID:              "codex",
			Label:           "Codex",
			Kind:            "interactive",
			Enabled:         true,
			Available:       false,
			ACPMode:         acphost.ACPModeAdapter,
			ACPInstalled:    true,
			ACPVersion:      "0.4.2",
			AdapterOrphaned: true,
			CanInstall:      true,
		},
	}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsEngines(c, pal)
		})
	}, 1000, 900)
	view.Frame()

	// Adapter update must NOT overwrite Agent CLI version: both layers stay explicitly labeled.
	has(t, view, "Agent v2.1.7")
	has(t, view, "ACP v0.118.1 → v0.120.0")

	// Builtin-ACP engine with unprobed version must show uniform 2-line version column ("Agent 版本未知" + "内置 ACP"), never bare "可用".
	has(t, view, "Agent 版本未知")
	has(t, view, "内置 ACP")
	if view.HasText("可用") {
		t.Fatalf("unexpected bare '可用' text in settingsEngines: %v", view.Texts())
	}

	// AdapterOnly (codex) must NOT be trapped in only "一键清理": must show BOTH "安装主程序" and "清理适配器".
	has(t, view, "缺少主程序")
	has(t, view, "缺少主程序 · 仅有 ACP 适配器 (ACP v0.4.2)")
	has(t, view, "安装主程序")
	has(t, view, "清理适配器")
}

func TestSettingsTerminalSectionAndPrefs(t *testing.T) {
	origPref := terminal.DefaultShellPreference()
	t.Cleanup(func() { terminal.SetDefaultShellPreference(origPref) })

	saved := map[string]any{}
	app, _ := newTestApp(t)
	app.deps.LoadSettings = func() (map[string]any, error) { return saved, nil }
	app.deps.SaveSetting = func(key string, value any) error {
		saved[key] = value
		return nil
	}
	app.settingsInit()

	// Render default terminal section inside General & Appearance.
	view := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := cds.Resolve(c, cds.ThemeLight)
		c.SetTheme(cds.Theme(dark))
		ui.Scroll(c).Fill().Padding(24).Children(func() {
			app.settingsTerminalSection(c, pal)
		})
	}, 1000, 600)
	view.Frame()
	has(t, view, "默认终端")
	has(t, view, "默认终端程序")
	has(t, view, "自动（推荐）")

	// Switch to custom mode and verify live validation feedback for invalid vs valid paths.
	st := app.termPrefs()
	st.customEditing = true
	st.customDraft = filepath.Join(t.TempDir(), "does-not-exist-shell.exe")
	view.Frame()
	has(t, view, "自定义可执行路径")
	has(t, view, "路径不可用：文件不存在")

	validExe := filepath.Join(t.TempDir(), "bash.exe")
	if runtime.GOOS != "windows" {
		validExe = filepath.Join(t.TempDir(), "bash")
	}
	if err := os.WriteFile(validExe, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	st.customDraft = validExe
	view.Frame()
	has(t, view, "路径有效（已识别为 POSIX Shell）："+validExe)

	// Saving preference updates both persisted setting and runtime preferredInteractiveShellCmd.
	if !app.setDefaultShellPref(validExe) {
		t.Fatal("setDefaultShellPref failed")
	}
	if got := saved[terminal.DefaultShellSettingKey]; got != validExe {
		t.Fatalf("saved setting = %v, want %q", got, validExe)
	}
	if got := terminal.DefaultShellPreference(); got != validExe {
		t.Fatalf("runtime DefaultShellPreference = %q, want %q", got, validExe)
	}
	cmd := app.preferredInteractiveShellCmd()
	if len(cmd) == 0 || !strings.EqualFold(filepath.Clean(cmd[0]), filepath.Clean(validExe)) {
		t.Fatalf("preferredInteractiveShellCmd = %v, want leading %q", cmd, validExe)
	}

	// Verify picker options distinguish Custom Path from Git Bash and pwsh from Windows PowerShell.
	st.pickerOpen = true
	view.Frame()
	if cds.DetectBrand("shell-custom") == cds.DetectBrand("shell-git-bash") {
		t.Fatal("custom path brand icon must differ from Git Bash brand icon")
	}
	if cds.DetectBrand("shell-pwsh") == cds.DetectBrand("shell-powershell") {
		t.Fatal("PowerShell 7 brand icon must differ from Windows PowerShell 5.1 brand icon")
	}
	has(t, view, "自定义路径…")
}

func TestShellBrandIconForCmdDistinctShellIcons(t *testing.T) {
	cases := []struct {
		name     string
		engineID string
		cmd      []string
		want     string
	}{
		{name: "pwsh", engineID: "pwsh", want: "shell-pwsh"},
		{name: "pwsh-preview", engineID: "pwsh-preview", want: "shell-pwsh"},
		{name: "powershell", engineID: "powershell", want: "shell-powershell"},
		{name: "cmd", engineID: "cmd", want: "shell-cmd"},
		{name: "git-bash", engineID: "git-bash", want: "shell-git-bash"},
		{name: "bash-git-path", engineID: "bash", cmd: []string{`C:\Program Files\Git\bin\bash.exe`}, want: "shell-git-bash"},
		{name: "bash-gnu", engineID: "bash", cmd: []string{"/bin/bash"}, want: "shell-bash"},
		{name: "zsh", engineID: "zsh", want: "shell-zsh"},
		{name: "fish", engineID: "fish", want: "shell-fish"},
		{name: "nu", engineID: "nu", want: "shell-nu"},
		{name: "msys2-bash", engineID: "msys2-bash", want: "shell-msys2"},
		{name: "msys2-zsh", engineID: "msys2-zsh", want: "shell-zsh"},
		{name: "cygwin-bash", engineID: "cygwin-bash", want: "shell-cygwin"},
		{name: "wsl-distro", engineID: "wsl:Ubuntu", want: "shell-wsl"},
		{name: "custom-path", engineID: "custom", cmd: []string{`C:\Tools\mysh.exe`}, want: "shell-custom"},
		{name: "cmd-fallback-pwsh", cmd: []string{`C:\Program Files\PowerShell\7\pwsh.exe`}, want: "shell-pwsh"},
		{name: "cmd-fallback-powershell", cmd: []string{`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`}, want: "shell-powershell"},
	}
	for _, tc := range cases {
		if got := shellBrandIconForCmd(tc.engineID, tc.cmd); got != tc.want {
			t.Errorf("%s: shellBrandIconForCmd(%q, %v) = %q, want %q", tc.name, tc.engineID, tc.cmd, got, tc.want)
		}
		if !cds.HasBrandIcon(tc.want) {
			t.Errorf("%s: missing brand icon %q in cds", tc.name, tc.want)
		}
	}

	// Verify Bot ADE Shell card hints resolve distinct color shell brands too.
	adeCases := []struct {
		snap adeview.ADECardSnapshot
		want string
	}{
		{snap: adeview.ADECardSnapshot{SessionKind: codedb.ShellTab, EngineID: "powershell"}, want: "shell-powershell"},
		{snap: adeview.ADECardSnapshot{SessionKind: codedb.ShellTab, EngineID: "git-bash"}, want: "shell-git-bash"},
		{snap: adeview.ADECardSnapshot{SessionKind: codedb.ShellTab, EngineID: "fish"}, want: "shell-fish"},
		{snap: adeview.ADECardSnapshot{SessionKind: codedb.ShellTab, EngineID: "msys2-zsh"}, want: "shell-zsh"},
		{snap: adeview.ADECardSnapshot{SessionKind: codedb.ShellTab, EngineID: "nu"}, want: "shell-nu"},
		{snap: adeview.ADECardSnapshot{SessionKind: codedb.ShellTab, EngineID: "custom"}, want: "shell-custom"},
	}
	for _, tc := range adeCases {
		if got := cds.DetectBrand(adeShellBrandHints(tc.snap)...); got != tc.want {
			t.Errorf("adeShellBrandHints(%q) -> DetectBrand = %q, want %q", tc.snap.EngineID, got, tc.want)
		}
	}
}
