package terminal

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestDetectLocalShellsWindowsIncludesBothPwshAndPowerShell(t *testing.T) {
	env := map[string]string{
		"SystemRoot":        `C:\Windows`,
		"ProgramFiles":      `C:\Program Files`,
		"ProgramFiles(x86)": `C:\Program Files (x86)`,
		"LOCALAPPDATA":      `C:\Users\dev\AppData\Local`,
		"USERPROFILE":       `C:\Users\dev`,
	}
	existing := map[string]bool{
		filepath.Join(`C:\Program Files`, "PowerShell", "7", "pwsh.exe"):                       true,
		filepath.Join(`C:\Windows`, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"): true,
		filepath.Join(`C:\Windows`, "System32", "cmd.exe"):                                     true,
		filepath.Join(`C:\Program Files`, "Git", "bin", "bash.exe"):                            true,
		filepath.Join(`C:\Windows`, "System32", "wsl.exe"):                                     true,
	}
	shells := detectLocalShells(detectDeps{
		goos:   "windows",
		getenv: func(k string) string { return env[k] },
		lookPath: func(name string) (string, error) {
			// Simulate WindowsApps alias on PATH while real Program Files install exists.
			if name == "pwsh.exe" {
				return filepath.Join(`C:\Users\dev\AppData\Local`, "Microsoft", "WindowsApps", "pwsh.exe"), nil
			}
			return "", errors.New("not on PATH")
		},
		statFile: func(p string) bool { return existing[p] },
		listWSL: func() []WSLDistro {
			return []WSLDistro{{Name: "Ubuntu", Version: "24.04", IsDefault: true}}
		},
	})

	gotIDs := make([]string, len(shells))
	byID := make(map[string]ShellOption, len(shells))
	for i, s := range shells {
		gotIDs[i] = s.ID
		byID[s.ID] = s
	}
	wantIDs := []string{"pwsh", "powershell", "cmd", "git-bash", "wsl"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("Windows detected shell IDs = %v, want %v", gotIDs, wantIDs)
	}
	// Real Program Files pwsh.exe should be preferred over WindowsApps alias.
	wantPwsh := filepath.Join(`C:\Program Files`, "PowerShell", "7", "pwsh.exe")
	if byID["pwsh"].Path != wantPwsh {
		t.Fatalf("pwsh.Path = %q, want %q", byID["pwsh"].Path, wantPwsh)
	}
	// pwsh (7) and powershell (5.1) MUST have distinct icons, labels, and descriptions.
	if byID["pwsh"].Icon != "shell-pwsh" || byID["powershell"].Icon != "shell-powershell" {
		t.Fatalf("expected distinct pwsh vs powershell icons, got pwsh=%q powershell=%q", byID["pwsh"].Icon, byID["powershell"].Icon)
	}
	if byID["pwsh"].Label == byID["powershell"].Label || byID["pwsh"].Description == byID["powershell"].Description {
		t.Fatalf("expected distinct labels/descriptions: pwsh=%+v powershell=%+v", byID["pwsh"], byID["powershell"])
	}
	if byID["git-bash"].Icon != "shell-git-bash" || byID["cmd"].Icon != "shell-cmd" || byID["wsl"].Icon != "shell-wsl" {
		t.Fatalf("unexpected shell icons: git-bash=%q cmd=%q wsl=%q", byID["git-bash"].Icon, byID["cmd"].Icon, byID["wsl"].Icon)
	}
	if !strings.Contains(byID["wsl"].Description, "Ubuntu 24.04") {
		t.Fatalf("expected WSL description to mention distro, got %q", byID["wsl"].Description)
	}
}

func TestDetectLocalShellsWindowsExtendedPresetsAndWSLFiltering(t *testing.T) {
	env := map[string]string{
		"SystemRoot":        `C:\Windows`,
		"ProgramFiles":      `C:\Program Files`,
		"ProgramFiles(x86)": `C:\Program Files (x86)`,
		"LOCALAPPDATA":      `C:\Users\dev\AppData\Local`,
		"USERPROFILE":       `C:\Users\dev`,
	}
	existing := map[string]bool{
		filepath.Join(`C:\Program Files`, "PowerShell", "7", "pwsh.exe"):                       true,
		filepath.Join(`C:\Program Files`, "PowerShell", "7-preview", "pwsh.exe"):               true,
		filepath.Join(`C:\Windows`, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"): true,
		filepath.Join(`C:\Windows`, "System32", "cmd.exe"):                                     true,
		filepath.Join(`C:\Windows`, "System32", "wsl.exe"):                                     true,
		filepath.Join(`C:\Users\dev`, ".cargo", "bin", "nu.exe"):                               true,
		`C:\msys64\usr\bin\bash.exe`:                                                           true,
		`C:\msys64\usr\bin\zsh.exe`:                                                            true,
		`C:\msys64\usr\bin\fish.exe`:                                                           true,
		`C:\cygwin64\bin\bash.exe`:                                                             true,
	}

	// Case 1: 0 WSL distros registered + WindowsApps\bash.exe on PATH must NOT advertise WSL or misdetect Git Bash.
	shellsNoWSL := detectLocalShells(detectDeps{
		goos:   "windows",
		getenv: func(k string) string { return env[k] },
		lookPath: func(name string) (string, error) {
			if name == "bash.exe" {
				return `C:\Users\dev\AppData\Local\Microsoft\WindowsApps\bash.exe`, nil
			}
			return "", errors.New("not found")
		},
		statFile: func(p string) bool { return existing[p] },
		listWSL:  func() []WSLDistro { return nil },
	})
	byID := make(map[string]ShellOption, len(shellsNoWSL))
	for _, s := range shellsNoWSL {
		byID[s.ID] = s
	}
	for _, forbidden := range []string{"wsl", "git-bash"} {
		if _, exists := byID[forbidden]; exists {
			t.Fatalf("expected %q to be excluded when absent/shim-only, got %+v", forbidden, byID[forbidden])
		}
	}
	for _, want := range []struct {
		id, icon, dialect string
	}{
		{"pwsh", "shell-pwsh", DialectPowerShell7},
		{"pwsh-preview", "shell-pwsh", DialectPowerShell7},
		{"powershell", "shell-powershell", DialectPowerShell},
		{"cmd", "shell-cmd", DialectCmd},
		{"nu", "shell-nu", DialectNushell},
		{"msys2-bash", "shell-msys2", DialectPOSIX},
		{"msys2-zsh", "shell-zsh", DialectPOSIX},
		{"cygwin-bash", "shell-cygwin", DialectPOSIX},
		{"fish", "shell-fish", DialectFish},
	} {
		got, ok := byID[want.id]
		if !ok {
			t.Fatalf("missing expected extended Windows shell %q in %+v", want.id, shellsNoWSL)
		}
		if got.Icon != want.icon || got.Dialect != want.dialect {
			t.Fatalf("shell %q = (icon=%q, dialect=%q), want (%q, %q)", want.id, got.Icon, got.Dialect, want.icon, want.dialect)
		}
	}

	// Case 2: Multiple WSL distros expose default "wsl" plus named "wsl:<distro>" entries.
	shellsMultiWSL := detectLocalShells(detectDeps{
		goos:     "windows",
		getenv:   func(k string) string { return env[k] },
		lookPath: func(string) (string, error) { return "", errors.New("not found") },
		statFile: func(p string) bool { return p == filepath.Join(`C:\Windows`, "System32", "wsl.exe") },
		listWSL: func() []WSLDistro {
			return []WSLDistro{
				{Name: "Debian", Version: "12", IsDefault: false},
				{Name: "Ubuntu", Version: "24.04", IsDefault: true},
			}
		},
	})
	if len(shellsMultiWSL) != 2 || shellsMultiWSL[0].ID != "wsl" || shellsMultiWSL[1].ID != "wsl:debian" {
		t.Fatalf("unexpected multi-WSL shells: %+v", shellsMultiWSL)
	}
	if !reflect.DeepEqual(shellsMultiWSL[1].Args, []string{"-d", "Debian"}) {
		t.Fatalf("expected Debian args [-d Debian], got %v", shellsMultiWSL[1].Args)
	}
}

func TestDetectLocalShellsPOSIXAndSymlinkDedup(t *testing.T) {
	existing := map[string]bool{
		"/opt/homebrew/bin/zsh": true,
		"/bin/bash":             true,
		"/usr/bin/bash":         true,
		"/opt/homebrew/bin/fish": true,
		"/home/dev/.cargo/bin/nu": true,
		"/bin/sh":               true,
	}
	shells := detectLocalShells(detectDeps{
		goos: "darwin",
		getenv: func(k string) string {
			switch k {
			case "SHELL":
				return "/opt/homebrew/bin/zsh"
			case "HOME":
				return "/home/dev"
			}
			return ""
		},
		lookPath: func(name string) (string, error) {
			if name == "bash" {
				return "/usr/bin/bash", nil
			}
			return "", errors.New("not found")
		},
		statFile: func(p string) bool { return existing[p] },
		evalSymlinks: func(p string) (string, error) {
			if p == "/usr/bin/bash" {
				return "/bin/bash", nil
			}
			return p, nil
		},
	})
	gotIDs := make([]string, len(shells))
	for i, s := range shells {
		gotIDs[i] = s.ID
	}
	wantIDs := []string{"zsh", "bash", "fish", "nu", "sh"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("POSIX detected shell IDs = %v, want %v", gotIDs, wantIDs)
	}

	// Ensure symlink pointing to an already-added binary doesn't create a duplicate.
	countBash := 0
	for _, s := range shells {
		if s.ID == "bash" {
			countBash++
		}
	}
	if countBash != 1 {
		t.Fatalf("expected exactly 1 bash entry after symlink dedup, got %d", countBash)
	}
}

func TestInferShellIconAndCustomPathSpec(t *testing.T) {
	cases := []struct {
		path        string
		wantDialect string
		wantIcon    string
	}{
		{`C:\Program Files\PowerShell\7\pwsh.exe`, DialectPowerShell7, "shell-pwsh"},
		{`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, DialectPowerShell, "shell-powershell"},
		{`C:\Windows\System32\cmd.exe`, DialectCmd, "shell-cmd"},
		{`C:\Program Files\Git\bin\bash.exe`, DialectPOSIX, "shell-git-bash"},
		{`C:\msys64\usr\bin\bash.exe`, DialectPOSIX, "shell-msys2"},
		{`C:\cygwin64\bin\bash.exe`, DialectPOSIX, "shell-cygwin"},
		{`/bin/bash`, DialectPOSIX, "shell-bash"},
		{`/opt/homebrew/bin/zsh`, DialectPOSIX, "shell-zsh"},
		{`/opt/homebrew/bin/fish`, DialectFish, "shell-fish"},
		{`C:\Users\dev\.cargo\bin\nu.exe`, DialectNushell, "shell-nu"},
		{`C:\Windows\System32\wsl.exe`, DialectWSL, "shell-wsl"},
		{`C:\Tools\my-custom-shell.exe`, DialectUnknown, "shell-custom"},
	}
	for _, tc := range cases {
		spec := ShellSpecForPath(tc.path)
		if spec.Dialect != tc.wantDialect || spec.Icon != tc.wantIcon {
			t.Fatalf("ShellSpecForPath(%q) = (dialect=%q, icon=%q), want (%q, %q)",
				tc.path, spec.Dialect, spec.Icon, tc.wantDialect, tc.wantIcon)
		}
	}
	if got := inferShellIcon(`C:\Tools\my-custom-shell.exe`); got == inferShellIcon(`C:\Program Files\Git\bin\bash.exe`) {
		t.Fatalf("custom unknown shell icon %q must differ from Git Bash icon", got)
	}
}

func TestResolveInteractiveAndAgentToolShellWithSafeFallback(t *testing.T) {
	detected := []ShellOption{
		{ID: "pwsh", Label: "PowerShell 7", Icon: "shell-pwsh", Path: `C:\Program Files\PowerShell\7\pwsh.exe`, Args: []string{"-NoLogo"}, Dialect: DialectPowerShell7},
		{ID: "powershell", Label: "Windows PowerShell 5.1", Icon: "shell-powershell", Path: `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, Args: []string{"-NoLogo"}, Dialect: DialectPowerShell},
		{ID: "cmd", Label: "命令提示符", Icon: "shell-cmd", Path: `C:\Windows\System32\cmd.exe`, Args: []string{"/Q"}, Dialect: DialectCmd},
		{ID: "git-bash", Label: "Git Bash", Icon: "shell-git-bash", Path: `C:\Program Files\Git\bin\bash.exe`, Args: []string{"--login", "-i"}, Dialect: DialectPOSIX},
		{ID: "wsl", Label: "WSL", Icon: "shell-wsl", Path: `C:\Windows\System32\wsl.exe`, Dialect: DialectWSL},
	}

	fakeValidate := func(raw string) (string, string, error) {
		switch raw {
		case `C:\Tools\unknown-shell.exe`:
			return raw, DialectUnknown, nil
		case `C:\Custom\bash.exe`:
			return raw, DialectPOSIX, nil
		case `C:\Tools\nu.exe`:
			return raw, DialectNushell, nil
		case `C:\Tools\fish.exe`:
			return raw, DialectFish, nil
		default:
			return "", DialectUnknown, errors.New("missing")
		}
	}

	// 1. Auto selects first detected shell.
	autoSpec, err := resolveInteractiveShellWith("", "windows", detected, fakeValidate)
	if err != nil || autoSpec.ID != "pwsh" || autoSpec.Fallback {
		t.Fatalf("auto interactive = %+v, %v", autoSpec, err)
	}

	// 2. Detected ID selection works for both interactive and agent tools.
	for _, id := range []string{"powershell", "cmd", "git-bash", "wsl"} {
		ispec, err := resolveInteractiveShellWith(id, "windows", detected, fakeValidate)
		if err != nil || ispec.ID != id || ispec.Fallback {
			t.Fatalf("interactive(%q) = %+v, %v", id, ispec, err)
		}
		aspec, err := resolveAgentToolShellWith(id, "windows", detected, fakeValidate)
		if err != nil || aspec.ID != id || aspec.Fallback {
			t.Fatalf("agent(%q) = %+v, %v", id, aspec, err)
		}
	}

	// 3. Unrecognized custom executable is allowed for interactive terminal with shell-custom icon,
	//    but agent tool safely falls back to verified system shell (pwsh).
	customInteractive, err := resolveInteractiveShellWith(`C:\Tools\unknown-shell.exe`, "windows", detected, fakeValidate)
	if err != nil || !customInteractive.IsCustom || customInteractive.Fallback || customInteractive.Icon != "shell-custom" {
		t.Fatalf("custom interactive = %+v, %v", customInteractive, err)
	}
	customAgentFallback, err := resolveAgentToolShellWith(`C:\Tools\unknown-shell.exe`, "windows", detected, fakeValidate)
	if err != nil || !customAgentFallback.Fallback || customAgentFallback.ID != "pwsh" {
		t.Fatalf("custom unrecognized agent shell must fall back to pwsh, got %+v, %v", customAgentFallback, err)
	}

	// 4. Custom recognized shells (bash.exe, nu.exe, fish.exe) are honored by agent tool directly.
	for _, tc := range []struct {
		path, wantDialect string
	}{
		{`C:\Custom\bash.exe`, DialectPOSIX},
		{`C:\Tools\nu.exe`, DialectNushell},
		{`C:\Tools\fish.exe`, DialectFish},
	} {
		spec, err := resolveAgentToolShellWith(tc.path, "windows", detected, fakeValidate)
		if err != nil || spec.Fallback || spec.Path != tc.path || spec.Dialect != tc.wantDialect {
			t.Fatalf("custom agent(%q) = %+v, %v", tc.path, spec, err)
		}
	}

	// 5. Missing/deleted custom path falls back safely in BOTH resolvers.
	missingInteractive, err := resolveInteractiveShellWith(`C:\NoSuch\shell.exe`, "windows", detected, fakeValidate)
	if err != nil || !missingInteractive.Fallback || missingInteractive.ID != "pwsh" {
		t.Fatalf("missing interactive fallback = %+v, %v", missingInteractive, err)
	}
	missingAgent, err := resolveAgentToolShellWith(`C:\NoSuch\shell.exe`, "windows", detected, fakeValidate)
	if err != nil || !missingAgent.Fallback || missingAgent.ID != "pwsh" {
		t.Fatalf("missing agent fallback = %+v, %v", missingAgent, err)
	}
}

func TestBuildAgentCommandArgsDialectsAndChereInvoking(t *testing.T) {
	pwshArgs, err := BuildAgentCommandArgs(ShellSpec{Path: `C:\Program Files\PowerShell\7\pwsh.exe`, Dialect: DialectPowerShell7}, "echo ok", false)
	if err != nil || !reflect.DeepEqual(pwshArgs, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "echo ok"}) {
		t.Fatalf("pwsh args = %v, %v", pwshArgs, err)
	}

	cmdArgs, err := BuildAgentCommandArgs(ShellSpec{Path: `C:\Windows\System32\cmd.exe`, Dialect: DialectCmd}, "echo ok", false)
	if err != nil || !reflect.DeepEqual(cmdArgs, []string{"/d", "/s", "/c", "echo ok"}) {
		t.Fatalf("cmd args = %v, %v", cmdArgs, err)
	}

	nuArgs, err := BuildAgentCommandArgs(ShellSpec{Path: `C:\Tools\nu.exe`, Dialect: DialectNushell}, "echo ok", false)
	if err != nil || !reflect.DeepEqual(nuArgs, []string{"-c", "echo ok"}) {
		t.Fatalf("nu args = %v, %v", nuArgs, err)
	}

	fishArgs, err := BuildAgentCommandArgs(ShellSpec{Path: "/usr/bin/fish", Dialect: DialectFish}, "echo ok", false)
	if err != nil || !reflect.DeepEqual(fishArgs, []string{"-c", "echo ok"}) {
		t.Fatalf("fish args = %v, %v", fishArgs, err)
	}

	gitBashSpec := ShellSpec{ID: "git-bash", Path: `C:\Program Files\Git\bin\bash.exe`, Dialect: DialectPOSIX}
	gitBashArgs, err := BuildAgentCommandArgs(gitBashSpec, "echo ok", false)
	if err != nil || !reflect.DeepEqual(gitBashArgs, []string{"-lc", "echo ok"}) {
		t.Fatalf("git-bash args = %v, %v", gitBashArgs, err)
	}
	msys2Spec := ShellSpec{ID: "msys2-bash", Path: `C:\msys64\usr\bin\bash.exe`, Dialect: DialectPOSIX}
	msys2Args, err := BuildAgentCommandArgs(msys2Spec, "echo ok", false)
	if err != nil || !reflect.DeepEqual(msys2Args, []string{"-lc", "echo ok"}) {
		t.Fatalf("msys2-bash args = %v, %v", msys2Args, err)
	}

	shArgs, err := BuildAgentCommandArgs(ShellSpec{ID: "sh", Path: "/bin/sh", Dialect: DialectPOSIX}, "echo ok", false)
	if err != nil || !reflect.DeepEqual(shArgs, []string{"-c", "echo ok"}) {
		t.Fatalf("sh args = %v, %v", shArgs, err)
	}

	wslArgs, err := BuildAgentCommandArgs(ShellSpec{ID: "wsl", Path: `C:\Windows\System32\wsl.exe`, Dialect: DialectWSL}, "echo ok", false)
	if err != nil || !reflect.DeepEqual(wslArgs, []string{"--", "sh", "-lc", "echo ok"}) {
		t.Fatalf("wsl args = %v, %v", wslArgs, err)
	}

	wslDistroArgs, err := BuildAgentCommandArgs(ShellSpec{ID: "wsl:debian", Path: `C:\Windows\System32\wsl.exe`, Args: []string{"-d", "Debian"}, Dialect: DialectWSL}, "echo ok", false)
	if err != nil || !reflect.DeepEqual(wslDistroArgs, []string{"-d", "Debian", "--", "sh", "-lc", "echo ok"}) {
		t.Fatalf("wsl distro args = %v, %v", wslDistroArgs, err)
	}

	if _, err := BuildAgentCommandArgs(ShellSpec{Path: `C:\Tools\unknown.exe`, Dialect: DialectUnknown}, "echo ok", false); err == nil {
		t.Fatal("expected error for unknown shell dialect")
	}

	if !NeedsChereInvoking(gitBashSpec) || !NeedsChereInvoking(msys2Spec) || !NeedsChereInvoking(ShellSpec{ID: "cygwin-bash", Dialect: DialectPOSIX}) {
		t.Fatal("expected NeedsChereInvoking=true for Git Bash / MSYS2 / Cygwin")
	}
	if NeedsChereInvoking(ShellSpec{ID: "nu", Path: `C:\Tools\nu.exe`, Dialect: DialectNushell}) ||
		NeedsChereInvoking(ShellSpec{ID: "fish", Path: `C:\Tools\fish.exe`, Dialect: DialectFish}) ||
		NeedsChereInvoking(ShellSpec{ID: "pwsh", Path: `C:\Program Files\PowerShell\7\pwsh.exe`, Dialect: DialectPowerShell7}) {
		t.Fatal("expected NeedsChereInvoking=false for nu/fish/pwsh")
	}
}

func TestValidateShellPathLive(t *testing.T) {
	dir := t.TempDir()
	fakeExe := filepath.Join(dir, "bash.exe")
	if runtime.GOOS != "windows" {
		fakeExe = filepath.Join(dir, "bash")
	}
	if err := os.WriteFile(fakeExe, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	resolved, dialect, err := ValidateShellPath(fakeExe)
	if err != nil || !strings.EqualFold(filepath.Clean(resolved), filepath.Clean(fakeExe)) || dialect != DialectPOSIX {
		t.Fatalf("ValidateShellPath(%q) = (%q, %q, %v)", fakeExe, resolved, dialect, err)
	}
	if _, _, err := ValidateShellPath(filepath.Join(dir, "nonexistent-shell.exe")); err == nil {
		t.Fatal("expected error for nonexistent shell path")
	}
	if _, _, err := ValidateShellPath(dir); err == nil {
		t.Fatal("expected error when pointing to a directory")
	}
}
