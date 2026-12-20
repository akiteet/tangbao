package terminal

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// DefaultShellSettingKey is the persisted setting key for the user's preferred
// default terminal shell ("" / "auto", a detected shell ID, or a custom path).
const DefaultShellSettingKey = "terminal.defaultShell"

// Shell dialect identifiers used to build exact non-interactive invocations
// and infer matching icons/descriptions for custom executable paths.
const (
	DialectPowerShell7 = "pwsh"
	DialectPowerShell  = "powershell"
	DialectCmd         = "cmd"
	DialectPOSIX       = "posix"
	DialectNushell     = "nu"
	DialectFish        = "fish"
	DialectWSL         = "wsl"
	DialectUnknown     = "unknown"
)

// WSLDistro describes one registered Windows Subsystem for Linux distribution.
type WSLDistro struct {
	Name      string
	Version   string
	IsDefault bool
}

// ShellOption describes one locally detected shell entry suitable for UI pickers.
type ShellOption struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Icon        string   `json:"icon"`
	Path        string   `json:"path"`
	Args        []string `json:"args,omitempty"`
	Dialect     string   `json:"dialect,omitempty"`
}

// InteractiveCommand returns the argv slice [Path, Args...] for launching an
// interactive terminal session, or nil if Path is empty.
func (o ShellOption) InteractiveCommand() []string {
	if strings.TrimSpace(o.Path) == "" {
		return nil
	}
	cmd := make([]string, 0, 1+len(o.Args))
	cmd = append(cmd, o.Path)
	cmd = append(cmd, o.Args...)
	return cmd
}

// ShellSpec is a resolved shell target for either interactive terminals or
// non-interactive agent tool execution.
type ShellSpec struct {
	ID             string
	Label          string
	Description    string
	Icon           string
	Path           string
	Args           []string
	Dialect        string
	IsCustom       bool
	Fallback       bool
	FallbackReason string
}

// InteractiveCommand returns [Path, Args...] for launching an interactive PTY.
func (s ShellSpec) InteractiveCommand() []string {
	if strings.TrimSpace(s.Path) == "" {
		return nil
	}
	cmd := make([]string, 0, 1+len(s.Args))
	cmd = append(cmd, s.Path)
	cmd = append(cmd, s.Args...)
	return cmd
}

// Option converts this resolved spec into a ShellOption view.
func (s ShellSpec) Option() ShellOption {
	return ShellOption{
		ID:          s.ID,
		Label:       s.Label,
		Description: s.Description,
		Icon:        s.Icon,
		Path:        s.Path,
		Args:        append([]string(nil), s.Args...),
		Dialect:     s.Dialect,
	}
}

// ShellDialectDisplayName returns a concise human-readable label for a dialect.
func ShellDialectDisplayName(dialect string) string {
	switch dialect {
	case DialectPowerShell7:
		return "PowerShell 7"
	case DialectPowerShell:
		return "Windows PowerShell 5.1"
	case DialectCmd:
		return "命令提示符 (cmd)"
	case DialectPOSIX:
		return "POSIX Shell"
	case DialectNushell:
		return "Nushell"
	case DialectFish:
		return "Fish"
	case DialectWSL:
		return "WSL"
	default:
		return ""
	}
}

var (
	defaultShellPrefMu sync.RWMutex
	defaultShellPref   string
)

// SetDefaultShellPreference updates the in-process default terminal preference
// so interactive terminals and backend Agent tools honor changes immediately.
func SetDefaultShellPreference(pref string) {
	defaultShellPrefMu.Lock()
	defaultShellPref = strings.TrimSpace(pref)
	defaultShellPrefMu.Unlock()
}

// DefaultShellPreference returns the active runtime default shell preference.
func DefaultShellPreference() string {
	defaultShellPrefMu.RLock()
	pref := defaultShellPref
	defaultShellPrefMu.RUnlock()
	return pref
}

var (
	localShellsOnce  sync.Once
	localShellsCache []ShellOption
)

// DetectLocalShells is the single shell registry shared by every surface
// (Settings picker, launcher strip, workspace/dock terminals, Agent tools).
// Host probing runs once per process; callers receive an independent copy.
func DetectLocalShells() []ShellOption {
	localShellsOnce.Do(func() {
		localShellsCache = detectLocalShells(detectDeps{
			goos:         runtime.GOOS,
			getenv:       os.Getenv,
			lookPath:     exec.LookPath,
			statFile:     isExecutableFile,
			evalSymlinks: filepath.EvalSymlinks,
			listWSL:      detectWSLDistrosWindows,
		})
	})
	out := make([]ShellOption, len(localShellsCache))
	for i, opt := range localShellsCache {
		opt.Args = append([]string(nil), opt.Args...)
		out[i] = opt
	}
	return out
}

// FindDetectedShell looks up a detected shell by ID (accepting the legacy
// "bash" alias for Git Bash) or by executable path.
func FindDetectedShell(idOrPath string) (ShellOption, bool) {
	return matchDetectedShell(idOrPath, DetectLocalShells())
}

type detectDeps struct {
	goos         string
	getenv       func(string) string
	lookPath     func(string) (string, error)
	statFile     func(string) bool
	evalSymlinks func(string) (string, error)
	listWSL      func() []WSLDistro
}

type posixPreset struct {
	id          string
	label       string
	description string
	icon        string
	dialect     string
	args        []string
	fallbacks   []string
}

func posixShellPresets(home string) []posixPreset {
	nuFallbacks := []string{"/opt/homebrew/bin/nu", "/usr/local/bin/nu", "/usr/bin/nu", "/bin/nu"}
	if home != "" {
		nuFallbacks = append(nuFallbacks, path.Join(home, ".cargo", "bin", "nu"))
	}
	return []posixPreset{
		{
			id:          "zsh",
			label:       "Zsh",
			description: "Z Shell",
			icon:        "shell-zsh",
			dialect:     DialectPOSIX,
			fallbacks:   []string{"/bin/zsh", "/usr/bin/zsh", "/opt/homebrew/bin/zsh", "/usr/local/bin/zsh"},
		},
		{
			id:          "bash",
			label:       "Bash",
			description: "GNU Bourne-Again Shell",
			icon:        "shell-bash",
			dialect:     DialectPOSIX,
			fallbacks:   []string{"/bin/bash", "/usr/bin/bash", "/opt/homebrew/bin/bash", "/usr/local/bin/bash"},
		},
		{
			id:          "fish",
			label:       "Fish",
			description: "友好交互式 Shell",
			icon:        "shell-fish",
			dialect:     DialectFish,
			fallbacks:   []string{"/opt/homebrew/bin/fish", "/usr/local/bin/fish", "/usr/bin/fish", "/bin/fish"},
		},
		{
			id:          "nu",
			label:       "Nushell",
			description: "现代结构化 Shell",
			icon:        "shell-nu",
			dialect:     DialectNushell,
			fallbacks:   nuFallbacks,
		},
		{
			id:          "pwsh",
			label:       "PowerShell 7",
			description: "跨平台新版 (pwsh)",
			icon:        "shell-pwsh",
			dialect:     DialectPowerShell7,
			args:        []string{"-NoLogo"},
			fallbacks:   []string{"/usr/local/bin/pwsh", "/opt/homebrew/bin/pwsh", "/usr/bin/pwsh"},
		},
		{
			id:          "dash",
			label:       "Dash",
			description: "轻量 POSIX Shell",
			icon:        "shell-bash",
			dialect:     DialectPOSIX,
			fallbacks:   []string{"/bin/dash", "/usr/bin/dash"},
		},
		{
			id:          "sh",
			label:       "POSIX sh",
			description: "系统默认 POSIX Shell",
			icon:        "shell-bash",
			dialect:     DialectPOSIX,
			fallbacks:   []string{"/bin/sh", "/usr/bin/sh"},
		},
	}
}

func detectLocalShells(deps detectDeps) []ShellOption {
	goos := deps.goos
	getenv := deps.getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	statFile := deps.statFile
	if statFile == nil {
		statFile = func(string) bool { return false }
	}

	var out []ShellOption
	seenID := make(map[string]bool)
	seenTarget := make(map[string]bool)

	normalizePathKey := func(p string) string {
		resolved := p
		if deps.evalSymlinks != nil {
			if sym, err := deps.evalSymlinks(p); err == nil && strings.TrimSpace(sym) != "" {
				resolved = sym
			}
		}
		clean := filepath.Clean(resolved)
		if goos == "windows" {
			return strings.ToLower(clean)
		}
		return clean
	}

	add := func(opt ShellOption) {
		opt.Path = strings.TrimSpace(opt.Path)
		if opt.Path == "" || seenID[opt.ID] {
			return
		}
		if opt.Dialect == "" {
			opt.Dialect = DetectShellDialect(opt.Path)
		}
		targetKey := normalizePathKey(opt.Path) + "\x00" + strings.Join(opt.Args, "\x1f")
		if seenTarget[targetKey] {
			return
		}
		seenID[opt.ID] = true
		seenTarget[targetKey] = true
		opt.Args = append([]string(nil), opt.Args...)
		out = append(out, opt)
	}

	findFirst := func(lookName string, fallbacks ...string) string {
		if lookName != "" && deps.lookPath != nil {
			if p, err := deps.lookPath(lookName); err == nil && strings.TrimSpace(p) != "" {
				return p
			}
		}
		for _, fb := range fallbacks {
			if fb != "" && statFile(fb) {
				return fb
			}
		}
		return ""
	}

	findPreferringFallbacks := func(lookName string, fallbacks ...string) string {
		for _, fb := range fallbacks {
			if fb != "" && statFile(fb) {
				return fb
			}
		}
		if lookName != "" && deps.lookPath != nil {
			if p, err := deps.lookPath(lookName); err == nil && strings.TrimSpace(p) != "" {
				return p
			}
		}
		return ""
	}

	if goos == "windows" {
		sysRoot := strings.TrimSpace(getenv("SystemRoot"))
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		progFiles := strings.TrimSpace(getenv("ProgramFiles"))
		if progFiles == "" {
			progFiles = `C:\Program Files`
		}
		progFilesX86 := strings.TrimSpace(getenv("ProgramFiles(x86)"))
		if progFilesX86 == "" {
			progFilesX86 = `C:\Program Files (x86)`
		}
		localAppData := strings.TrimSpace(getenv("LOCALAPPDATA"))
		userProfile := strings.TrimSpace(getenv("USERPROFILE"))
		msys2RootEnv := strings.TrimSpace(getenv("MSYS2_ROOT"))

		// 1. PowerShell 7 (cross-platform modern pwsh) — prefer real install dir over WindowsApps alias.
		pwshFallbacks := []string{
			filepath.Join(progFiles, "PowerShell", "7", "pwsh.exe"),
			filepath.Join(progFilesX86, "PowerShell", "7", "pwsh.exe"),
		}
		if userProfile != "" {
			pwshFallbacks = append(pwshFallbacks, filepath.Join(userProfile, "scoop", "shims", "pwsh.exe"))
		}
		if localAppData != "" {
			pwshFallbacks = append(pwshFallbacks, filepath.Join(localAppData, "Microsoft", "WindowsApps", "pwsh.exe"))
		}
		if p := findPreferringFallbacks("pwsh.exe", pwshFallbacks...); p != "" {
			add(ShellOption{
				ID:          "pwsh",
				Label:       "PowerShell 7",
				Description: "跨平台新版 (pwsh)",
				Icon:        "shell-pwsh",
				Path:        p,
				Args:        []string{"-NoLogo"},
				Dialect:     DialectPowerShell7,
			})
		}

		// PowerShell 7 Preview (only when installed alongside or independently of stable).
		pwshPreview := filepath.Join(progFiles, "PowerShell", "7-preview", "pwsh.exe")
		if statFile(pwshPreview) {
			add(ShellOption{
				ID:          "pwsh-preview",
				Label:       "PowerShell 7 Preview",
				Description: "预览版 (pwsh)",
				Icon:        "shell-pwsh",
				Path:        pwshPreview,
				Args:        []string{"-NoLogo"},
				Dialect:     DialectPowerShell7,
			})
		}

		// 2. Windows PowerShell 5.1 (built-in .NET Framework edition, distinct from pwsh 7).
		if p := findFirst("powershell.exe", filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")); p != "" {
			add(ShellOption{
				ID:          "powershell",
				Label:       "Windows PowerShell 5.1",
				Description: "系统内置旧版",
				Icon:        "shell-powershell",
				Path:        p,
				Args:        []string{"-NoLogo"},
				Dialect:     DialectPowerShell,
			})
		}

		// 3. Command Prompt (cmd.exe).
		if p := findFirst("cmd.exe", filepath.Join(sysRoot, "System32", "cmd.exe")); p != "" {
			add(ShellOption{
				ID:          "cmd",
				Label:       "命令提示符",
				Description: "Windows 传统命令行",
				Icon:        "shell-cmd",
				Path:        p,
				Args:        []string{"/Q"},
				Dialect:     DialectCmd,
			})
		}

		// Known MSYS2 & Cygwin roots so PATH bash.exe doesn't misidentify them as Git Bash.
		var msys2Roots []string
		if msys2RootEnv != "" {
			msys2Roots = append(msys2Roots, msys2RootEnv)
		}
		msys2Roots = append(msys2Roots, `C:\msys64`, `C:\tools\msys64`)
		if userProfile != "" {
			msys2Roots = append(msys2Roots, filepath.Join(userProfile, "scoop", "apps", "msys2", "current"))
		}
		cygwinRoots := []string{`C:\cygwin64`, `C:\cygwin`}

		isExcludedFromGitBash := func(p string) bool {
			lp := strings.ToLower(filepath.Clean(p))
			sysBash := strings.ToLower(filepath.Clean(filepath.Join(sysRoot, "System32", "bash.exe")))
			if lp == sysBash {
				return true
			}
			// Microsoft Store WSL bash.exe shim.
			if strings.Contains(lp, `\microsoft\windowsapps\bash.exe`) {
				return true
			}
			for _, root := range append(append([]string(nil), msys2Roots...), cygwinRoots...) {
				lr := strings.ToLower(filepath.Clean(root)) + `\`
				if strings.HasPrefix(lp, lr) {
					return true
				}
			}
			return false
		}

		// 4. Git Bash.
		gitBashFallbacks := []string{
			filepath.Join(progFiles, "Git", "bin", "bash.exe"),
			filepath.Join(progFilesX86, "Git", "bin", "bash.exe"),
		}
		if localAppData != "" {
			gitBashFallbacks = append(gitBashFallbacks, filepath.Join(localAppData, "Programs", "Git", "bin", "bash.exe"))
		}
		if userProfile != "" {
			gitBashFallbacks = append(gitBashFallbacks, filepath.Join(userProfile, "scoop", "apps", "git", "current", "bin", "bash.exe"))
		}
		gitBash := ""
		for _, cand := range gitBashFallbacks {
			if statFile(cand) {
				gitBash = cand
				break
			}
		}
		if gitBash == "" && deps.lookPath != nil {
			if p, err := deps.lookPath("bash.exe"); err == nil && strings.TrimSpace(p) != "" && !isExcludedFromGitBash(p) {
				gitBash = p
			}
		}
		if gitBash != "" {
			add(ShellOption{
				ID:          "git-bash",
				Label:       "Git Bash",
				Description: "Git 附带的 Bash 环境",
				Icon:        "shell-git-bash",
				Path:        gitBash,
				Args:        []string{"--login", "-i"},
				Dialect:     DialectPOSIX,
			})
		}

		// 5. WSL (only advertised when at least one distro is registered).
		if p := findFirst("wsl.exe", filepath.Join(sysRoot, "System32", "wsl.exe")); p != "" {
			var distros []WSLDistro
			if deps.listWSL != nil {
				distros = sortWSLDistros(deps.listWSL())
			}
			if len(distros) > 0 {
				def := distros[0]
				desc := "Linux 子系统 · " + formatWSLDistroSummary(def)
				if len(distros) > 1 {
					desc = "默认发行版 · " + formatWSLDistroSummary(def)
				}
				add(ShellOption{
					ID:          "wsl",
					Label:       "WSL",
					Description: desc,
					Icon:        "shell-wsl",
					Path:        p,
					Dialect:     DialectWSL,
				})
				if len(distros) > 1 {
					for _, d := range distros[1:] {
						add(ShellOption{
							ID:          "wsl:" + strings.ToLower(strings.ReplaceAll(d.Name, " ", "-")),
							Label:       "WSL · " + d.Name,
							Description: "Linux 子系统 · " + formatWSLDistroSummary(d),
							Icon:        "shell-wsl",
							Path:        p,
							Args:        []string{"-d", d.Name},
							Dialect:     DialectWSL,
						})
					}
				}
			}
		}

		// 6. Nushell (nu.exe).
		nuFallbacks := []string{
			filepath.Join(progFiles, "nu", "bin", "nu.exe"),
		}
		if localAppData != "" {
			nuFallbacks = append(nuFallbacks, filepath.Join(localAppData, "Programs", "nu", "bin", "nu.exe"))
		}
		if userProfile != "" {
			nuFallbacks = append(nuFallbacks,
				filepath.Join(userProfile, ".cargo", "bin", "nu.exe"),
				filepath.Join(userProfile, "scoop", "shims", "nu.exe"),
			)
		}
		if p := findFirst("nu.exe", nuFallbacks...); p != "" {
			add(ShellOption{
				ID:          "nu",
				Label:       "Nushell",
				Description: "现代结构化 Shell",
				Icon:        "shell-nu",
				Path:        p,
				Dialect:     DialectNushell,
			})
		}

		// 7. MSYS2 (direct usr\bin\bash.exe / zsh.exe, NOT msys2_shell.cmd which spawns external mintty).
		var fishFallbacks []string
		for _, root := range msys2Roots {
			bashPath := filepath.Join(root, "usr", "bin", "bash.exe")
			if statFile(bashPath) {
				add(ShellOption{
					ID:          "msys2-bash",
					Label:       "MSYS2 Bash",
					Description: "MSYS2 POSIX 环境",
					Icon:        "shell-msys2",
					Path:        bashPath,
					Args:        []string{"--login", "-i"},
					Dialect:     DialectPOSIX,
				})
			}
			zshPath := filepath.Join(root, "usr", "bin", "zsh.exe")
			if statFile(zshPath) {
				add(ShellOption{
					ID:          "msys2-zsh",
					Label:       "MSYS2 Zsh",
					Description: "MSYS2 Zsh 环境",
					Icon:        "shell-zsh",
					Path:        zshPath,
					Args:        []string{"--login", "-i"},
					Dialect:     DialectPOSIX,
				})
			}
			fishFallbacks = append(fishFallbacks, filepath.Join(root, "usr", "bin", "fish.exe"))
		}

		// 8. Cygwin.
		for _, root := range cygwinRoots {
			bashPath := filepath.Join(root, "bin", "bash.exe")
			if statFile(bashPath) {
				add(ShellOption{
					ID:          "cygwin-bash",
					Label:       "Cygwin Bash",
					Description: "Cygwin POSIX 环境",
					Icon:        "shell-cygwin",
					Path:        bashPath,
					Args:        []string{"--login", "-i"},
					Dialect:     DialectPOSIX,
				})
			}
		}

		// 9. Fish & standalone Zsh.
		if userProfile != "" {
			fishFallbacks = append(fishFallbacks, filepath.Join(userProfile, "scoop", "shims", "fish.exe"))
		}
		if p := findFirst("fish.exe", fishFallbacks...); p != "" {
			add(ShellOption{
				ID:          "fish",
				Label:       "Fish",
				Description: "友好交互式 Shell",
				Icon:        "shell-fish",
				Path:        p,
				Dialect:     DialectFish,
			})
		}
		if p := findFirst("zsh.exe"); p != "" {
			add(ShellOption{
				ID:          "zsh",
				Label:       "Zsh",
				Description: "Z Shell",
				Icon:        "shell-zsh",
				Path:        p,
				Args:        []string{"--login", "-i"},
				Dialect:     DialectPOSIX,
			})
		}
		return out
	}

	// POSIX (macOS / Linux / BSD)
	home := strings.TrimSpace(getenv("HOME"))
	presets := posixShellPresets(home)
	presetByID := make(map[string]posixPreset, len(presets))
	for _, pr := range presets {
		presetByID[pr.id] = pr
	}

	if sh := strings.TrimSpace(getenv("SHELL")); sh != "" && statFile(sh) {
		base := strings.ToLower(filepath.Base(sh))
		if pr, ok := presetByID[base]; ok {
			add(ShellOption{
				ID:          pr.id,
				Label:       pr.label,
				Description: "当前登录 Shell · " + pr.description,
				Icon:        pr.icon,
				Path:        sh,
				Args:        pr.args,
				Dialect:     pr.dialect,
			})
		} else {
			add(ShellOption{
				ID:          base,
				Label:       filepath.Base(sh),
				Description: "当前登录 Shell",
				Icon:        inferShellIcon(sh),
				Path:        sh,
				Dialect:     DetectShellDialect(sh),
			})
		}
	}
	for _, pr := range presets {
		if p := findFirst(pr.id, pr.fallbacks...); p != "" {
			add(ShellOption{
				ID:          pr.id,
				Label:       pr.label,
				Description: pr.description,
				Icon:        pr.icon,
				Path:        p,
				Args:        pr.args,
				Dialect:     pr.dialect,
			})
		}
	}
	return out
}

func sortWSLDistros(distros []WSLDistro) []WSLDistro {
	if len(distros) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(distros))
	out := make([]WSLDistro, 0, len(distros))
	for _, d := range distros {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		d.Name = name
		d.Version = strings.TrimSpace(d.Version)
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func formatWSLDistroSummary(d WSLDistro) string {
	if d.Version != "" {
		return d.Name + " " + d.Version
	}
	return d.Name
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
		return false
	}
	return true
}

// ValidateShellPath verifies that raw points to an existing executable file
// (or resolves via PATH) and returns its absolute path and detected dialect.
func ValidateShellPath(raw string) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.Trim(trimmed, `"'`)
	if trimmed == "" {
		return "", DialectUnknown, errors.New("路径不能为空")
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", DialectUnknown, errors.New("路径包含非法字符")
	}
	if filepath.IsAbs(trimmed) || strings.ContainsAny(trimmed, `/\`) {
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			return "", DialectUnknown, fmt.Errorf("无效路径：%w", err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return "", DialectUnknown, errors.New("文件不存在")
		}
		if info.IsDir() {
			return "", DialectUnknown, errors.New("路径指向目录，请指定可执行文件")
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
			return "", DialectUnknown, errors.New("文件没有可执行权限")
		}
		return abs, DetectShellDialect(abs), nil
	}
	found, err := exec.LookPath(trimmed)
	if err != nil || strings.TrimSpace(found) == "" {
		return "", DialectUnknown, fmt.Errorf("在 PATH 中未找到 %q", trimmed)
	}
	if abs, err := filepath.Abs(found); err == nil {
		found = abs
	}
	return found, DetectShellDialect(found), nil
}

// DetectShellDialect classifies a shell executable path into a known dialect.
func DetectShellDialect(execPath string) string {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(execPath)))
	base = strings.TrimSuffix(base, ".exe")
	base = strings.TrimSuffix(base, ".cmd")
	base = strings.TrimSuffix(base, ".bat")
	switch base {
	case "pwsh", "pwsh-preview":
		return DialectPowerShell7
	case "powershell":
		return DialectPowerShell
	case "cmd":
		return DialectCmd
	case "wsl":
		return DialectWSL
	case "nu", "nushell":
		return DialectNushell
	case "fish":
		return DialectFish
	case "bash", "sh", "zsh", "dash", "ash", "ksh", "mksh":
		return DialectPOSIX
	default:
		return DialectUnknown
	}
}

func inferShellIcon(execPath string) string {
	lp := strings.ToLower(filepath.Clean(execPath))
	base := strings.ToLower(strings.TrimSpace(filepath.Base(execPath)))
	base = strings.TrimSuffix(base, ".exe")
	base = strings.TrimSuffix(base, ".cmd")
	base = strings.TrimSuffix(base, ".bat")
	switch base {
	case "pwsh", "pwsh-preview":
		return "shell-pwsh"
	case "powershell":
		return "shell-powershell"
	case "cmd":
		return "shell-cmd"
	case "wsl":
		return "shell-wsl"
	case "nu", "nushell":
		return "shell-nu"
	case "fish":
		return "shell-fish"
	case "zsh":
		return "shell-zsh"
	case "bash":
		switch {
		case strings.Contains(lp, `\git\`) || strings.Contains(lp, `/git/`):
			return "shell-git-bash"
		case strings.Contains(lp, `\msys64\`) || strings.Contains(lp, `\msys2\`):
			return "shell-msys2"
		case strings.Contains(lp, `\cygwin64\`) || strings.Contains(lp, `\cygwin\`):
			return "shell-cygwin"
		default:
			return "shell-bash"
		}
	case "sh", "dash", "ash", "ksh", "mksh":
		return "shell-bash"
	default:
		return "shell-custom"
	}
}

func inferCustomShellID(execPath, dialect, goos string) string {
	icon := inferShellIcon(execPath)
	switch icon {
	case "shell-git-bash":
		return "git-bash"
	case "shell-msys2":
		return "msys2-bash"
	case "shell-cygwin":
		return "cygwin-bash"
	}
	if dialect == DialectPOSIX && goos == "windows" && strings.EqualFold(filepath.Base(execPath), "bash.exe") {
		return "git-bash"
	}
	if dialect != DialectUnknown {
		return dialect
	}
	return "custom"
}

func defaultInteractiveArgsForDialect(dialect string, goos string) []string {
	switch dialect {
	case DialectPowerShell7, DialectPowerShell:
		return []string{"-NoLogo"}
	case DialectCmd:
		return []string{"/Q"}
	case DialectPOSIX:
		if goos == "windows" {
			return []string{"--login", "-i"}
		}
		return nil
	default:
		return nil
	}
}

// ShellSpecForPath constructs a ShellSpec from a direct executable path.
func ShellSpecForPath(execPath string) ShellSpec {
	clean := strings.TrimSpace(execPath)
	dialect := DetectShellDialect(clean)
	return ShellSpec{
		ID:          inferCustomShellID(clean, dialect, runtime.GOOS),
		Label:       filepath.Base(clean),
		Description: ShellDialectDisplayName(dialect),
		Icon:        inferShellIcon(clean),
		Path:        clean,
		Args:        defaultInteractiveArgsForDialect(dialect, runtime.GOOS),
		Dialect:     dialect,
	}
}

func specFromOption(opt ShellOption) ShellSpec {
	dialect := opt.Dialect
	if dialect == "" {
		dialect = DetectShellDialect(opt.Path)
	}
	return ShellSpec{
		ID:          opt.ID,
		Label:       opt.Label,
		Description: opt.Description,
		Icon:        opt.Icon,
		Path:        opt.Path,
		Args:        append([]string(nil), opt.Args...),
		Dialect:     dialect,
	}
}

func matchDetectedShell(pref string, detected []ShellOption) (ShellOption, bool) {
	trimmed := strings.TrimSpace(pref)
	if trimmed == "" {
		return ShellOption{}, false
	}
	for _, opt := range detected {
		if strings.EqualFold(opt.ID, trimmed) {
			return opt, true
		}
	}
	// Accept legacy "bash" alias for "git-bash" on Windows.
	if strings.EqualFold(trimmed, "bash") {
		for _, opt := range detected {
			if strings.EqualFold(opt.ID, "git-bash") {
				return opt, true
			}
		}
	}
	cleanPref := filepath.Clean(strings.Trim(trimmed, `"'`))
	for _, opt := range detected {
		// Only match bare path to entries without extra distro/profile args so
		// "wsl.exe" maps to the default "wsl" entry, not "wsl:debian".
		if len(opt.Args) >= 2 && strings.EqualFold(opt.Args[0], "-d") && opt.Dialect == DialectWSL {
			continue
		}
		if runtime.GOOS == "windows" {
			if strings.EqualFold(filepath.Clean(opt.Path), cleanPref) {
				return opt, true
			}
		} else if filepath.Clean(opt.Path) == cleanPref {
			return opt, true
		}
	}
	return ShellOption{}, false
}

// ResolveInteractiveShell resolves pref (""/"auto", detected shell ID, or
// custom executable path) into a runnable interactive shell, falling back
// gracefully to the best detected local shell if pref is missing or invalid.
func ResolveInteractiveShell(pref string) (ShellSpec, error) {
	return resolveInteractiveShellWith(pref, runtime.GOOS, DetectLocalShells(), ValidateShellPath)
}

func resolveInteractiveShellWith(
	pref string,
	goos string,
	detected []ShellOption,
	validate func(string) (string, string, error),
) (ShellSpec, error) {
	trimmed := strings.TrimSpace(pref)
	if trimmed != "" && !strings.EqualFold(trimmed, "auto") {
		if opt, ok := matchDetectedShell(trimmed, detected); ok {
			return specFromOption(opt), nil
		}
		if resolved, dialect, err := validate(trimmed); err == nil {
			return ShellSpec{
				ID:          "custom",
				Label:       filepath.Base(resolved),
				Description: ShellDialectDisplayName(dialect),
				Icon:        inferShellIcon(resolved),
				Path:        resolved,
				Args:        defaultInteractiveArgsForDialect(dialect, goos),
				Dialect:     dialect,
				IsCustom:    true,
			}, nil
		} else {
			if len(detected) > 0 {
				fb := specFromOption(detected[0])
				fb.Fallback = true
				fb.FallbackReason = fmt.Sprintf("preferred interactive shell %q unavailable (%v); fell back to %s", trimmed, err, fb.Label)
				log.Printf("[terminal] %s", fb.FallbackReason)
				return fb, nil
			}
			return ShellSpec{}, fmt.Errorf("preferred shell %q unavailable and no fallback shell found: %w", trimmed, err)
		}
	}
	if len(detected) == 0 {
		return ShellSpec{}, errors.New("no supported terminal shell found")
	}
	return specFromOption(detected[0]), nil
}

// ResolveAgentToolShell resolves pref for non-interactive agent tool execution
// (internal/tools bash tool and TerminalService.RunOneShot). If pref is missing,
// unexecutable, or not a recognized non-interactive shell dialect, it logs and
// safely falls back to a verified system shell instead of breaking agent tools.
func ResolveAgentToolShell(pref string) (ShellSpec, error) {
	return resolveAgentToolShellWith(pref, runtime.GOOS, DetectLocalShells(), ValidateShellPath)
}

func resolveAgentToolShellWith(
	pref string,
	goos string,
	detected []ShellOption,
	validate func(string) (string, string, error),
) (ShellSpec, error) {
	bestSafeFallback := func(reason string) (ShellSpec, error) {
		preferredOrder := []string{"pwsh", "powershell", "cmd"}
		if goos != "windows" {
			preferredOrder = []string{"bash", "zsh", "sh"}
		}
		for _, id := range preferredOrder {
			for _, opt := range detected {
				spec := specFromOption(opt)
				if strings.EqualFold(opt.ID, id) && isSupportedAgentDialect(spec.Dialect) {
					if reason != "" {
						spec.Fallback = true
						spec.FallbackReason = reason
						log.Printf("[terminal] %s; fell back to %s (%s)", reason, spec.Label, spec.Path)
					}
					return spec, nil
				}
			}
		}
		for _, opt := range detected {
			spec := specFromOption(opt)
			if isSupportedAgentDialect(spec.Dialect) {
				if reason != "" {
					spec.Fallback = true
					spec.FallbackReason = reason
					log.Printf("[terminal] %s; fell back to %s (%s)", reason, spec.Label, spec.Path)
				}
				return spec, nil
			}
		}
		return ShellSpec{}, errors.New("no supported terminal shell found")
	}

	trimmed := strings.TrimSpace(pref)
	if trimmed == "" || strings.EqualFold(trimmed, "auto") {
		return bestSafeFallback("")
	}
	if opt, ok := matchDetectedShell(trimmed, detected); ok {
		spec := specFromOption(opt)
		if isSupportedAgentDialect(spec.Dialect) {
			return spec, nil
		}
		return bestSafeFallback(fmt.Sprintf("preferred shell %q (%s) unsupported for non-interactive agent execution", trimmed, spec.Path))
	}
	resolved, dialect, err := validate(trimmed)
	if err != nil {
		return bestSafeFallback(fmt.Sprintf("preferred agent shell %q unavailable (%v)", trimmed, err))
	}
	if !isSupportedAgentDialect(dialect) {
		return bestSafeFallback(fmt.Sprintf("custom shell %q (%s) is not a recognized non-interactive shell dialect", trimmed, resolved))
	}
	return ShellSpec{
		ID:          inferCustomShellID(resolved, dialect, goos),
		Label:       filepath.Base(resolved),
		Description: ShellDialectDisplayName(dialect),
		Icon:        inferShellIcon(resolved),
		Path:        resolved,
		Args:        defaultInteractiveArgsForDialect(dialect, goos),
		Dialect:     dialect,
		IsCustom:    true,
	}, nil
}

func isSupportedAgentDialect(dialect string) bool {
	switch dialect {
	case DialectPowerShell7, DialectPowerShell, DialectCmd, DialectPOSIX, DialectNushell, DialectFish, DialectWSL:
		return true
	default:
		return false
	}
}

// ResolveAgentShell returns the path and default args of the resolved agent
// tool shell honoring DefaultShellPreference() with safe fallback.
func ResolveAgentShell() (string, []string, error) {
	spec, err := ResolveAgentToolShell(DefaultShellPreference())
	if err != nil {
		return "", nil, err
	}
	return spec.Path, spec.Args, nil
}

// BuildAgentCommandArgs builds the exact non-interactive command invocation
// arguments for the given resolved shell spec.
// When wrapPowerShellExit is true, PowerShell commands are wrapped so trailing
// comments and non-zero native command exit codes propagate reliably.
func BuildAgentCommandArgs(spec ShellSpec, command string, wrapPowerShellExit bool) ([]string, error) {
	dialect := spec.Dialect
	if dialect == "" {
		dialect = DetectShellDialect(spec.Path)
	}
	switch dialect {
	case DialectPowerShell7, DialectPowerShell:
		cmdText := command
		if wrapPowerShellExit {
			// Newlines prevent a trailing '#' comment in command from swallowing the closing '}'.
			cmdText = "& {\n" + command + "\n}; if (-not $?) { if ($LASTEXITCODE) { exit $LASTEXITCODE } else { exit 1 } }"
		}
		return []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", cmdText}, nil
	case DialectCmd:
		return []string{"/d", "/s", "/c", command}, nil
	case DialectNushell, DialectFish:
		return []string{"-c", command}, nil
	case DialectPOSIX:
		if isWindowsLoginPOSIXSpec(spec) {
			return []string{"-lc", command}, nil
		}
		return []string{"-c", command}, nil
	case DialectWSL:
		var args []string
		for i := 0; i+1 < len(spec.Args); i++ {
			if spec.Args[i] == "-d" || spec.Args[i] == "--distribution" {
				args = append(args, spec.Args[i], spec.Args[i+1])
				break
			}
		}
		return append(args, "--", "sh", "-lc", command), nil
	default:
		return nil, fmt.Errorf("unsupported shell dialect %q for %q", dialect, spec.Path)
	}
}

func isWindowsLoginPOSIXSpec(spec ShellSpec) bool {
	switch spec.ID {
	case "git-bash", "msys2-bash", "msys2-zsh", "cygwin-bash":
		return true
	}
	base := strings.ToLower(strings.TrimSpace(filepath.Base(spec.Path)))
	return runtime.GOOS == "windows" && (base == "bash.exe" || base == "zsh.exe")
}

// NeedsChereInvoking reports whether the shell requires CHERE_INVOKING=1 in its
// environment to preserve the working directory under login mode (Git Bash /
// MSYS2 / Cygwin on Windows).
func NeedsChereInvoking(spec ShellSpec) bool {
	return isWindowsLoginPOSIXSpec(spec)
}
