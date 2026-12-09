package acphost

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// ShellDialect identifies how a command line should be quoted before sending
// it to an interactive shell PTY.
type ShellDialect string

const (
	ShellPowerShell ShellDialect = "powershell"
	ShellCMD        ShellDialect = "cmd"
	ShellPOSIX      ShellDialect = "posix"
)

// CLILaunchOptions captures the user's launcher selections when opening an
// Agent CLI inside an interactive terminal tab.
type CLILaunchOptions struct {
	Model     string
	Effort    string
	Prompt    string
	Resume    bool
	SessionID string
}

// CLILaunchPlan is the resolved executable, arguments, and extra environment
// variables for launching an engine's terminal CLI inside a live shell.
type CLILaunchPlan struct {
	Command string
	Args    []string
	Env     map[string]string
}

// NormalizeEffortValue maps user- or engine-supplied effort aliases (including
// legacy Chinese labels) to a canonical lowercase key. Empty string means default.
func NormalizeEffortValue(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default", "默认":
		return ""
	case "auto", "自动":
		return "auto"
	case "none", "off", "disabled", "关闭":
		return "off"
	case "minimal", "min", "极低":
		return "minimal"
	case "low", "低":
		return "low"
	case "medium", "med", "中":
		return "medium"
	case "high", "高":
		return "high"
	case "xhigh", "extra_high", "extra-high", "extra high", "极高":
		return "xhigh"
	case "max", "最大":
		return "max"
	case "ultra", "极致":
		return "ultra"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// FormatEffortLabel returns the unified English display label for any effort
// key or alias so launcher pills and model pickers never mix Chinese and English.
func FormatEffortLabel(raw string) string {
	switch NormalizeEffortValue(raw) {
	case "":
		return "Default"
	case "auto":
		return "Auto"
	case "off":
		return "Off"
	case "minimal":
		return "Minimal"
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh":
		return "XHigh"
	case "max":
		return "Max"
	case "ultra":
		return "Ultra"
	default:
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return "Default"
		}
		return trimmed
	}
}

// SupportedCLIEfforts returns the canonical effort values verified to be
// accepted by the given engine's terminal CLI. Unknown or non-effort CLIs
// return nil so the launcher never fabricates unsupported flags.
func SupportedCLIEfforts(engineID string) []string {
	switch canonicalEngineID(engineID) {
	case "pi":
		return []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}
	case "omp":
		return []string{"off", "auto", "minimal", "low", "medium", "high", "xhigh", "max"}
	case "claude-code":
		return []string{"low", "medium", "high", "xhigh", "max"}
	case "codex":
		return []string{"off", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}
	case "antigravity":
		return []string{"low", "medium", "high", "xhigh", "max"}
	case "codebuddy":
		return []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	case "qoder", "qodercn":
		return []string{"off", "auto", "minimal", "low", "medium", "high", "xhigh", "max"}
	case "copilot":
		return []string{"low", "medium", "high", "xhigh", "max"}
	case "kimi-cli":
		return []string{"low", "medium", "high", "max"}
	default:
		return nil
	}
}

func canonicalEngineID(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "claude", "claude-code":
		return "claude-code"
	case "codex":
		return "codex"
	case "pi":
		return "pi"
	case "omp", "oh-my-pi":
		return "omp"
	case "agy", "antigravity":
		return "antigravity"
	case "codebuddy", "cbc":
		return "codebuddy"
	case "qoder", "qodercli":
		return "qoder"
	case "qodercn", "qoderclicn":
		return "qodercn"
	case "copilot":
		return "copilot"
	case "opencode":
		return "opencode"
	case "kimi", "kimi-cli":
		return "kimi-cli"
	case "gemini", "gemini-cli":
		return "gemini"
	default:
		return strings.ToLower(strings.TrimSpace(id))
	}
}

// SupportsCLIResume reports whether the built-in terminal CLI for engineID has
// a verified flag or subcommand to resume an existing session.
func SupportsCLIResume(engineID string) bool {
	switch canonicalEngineID(engineID) {
	case "claude-code", "codex", "pi", "omp", "opencode", "antigravity",
		"codebuddy", "qoder", "qodercn", "gemini", "copilot", "kimi-cli":
		return true
	default:
		return false
	}
}

func appendCLIResumeLeadArgs(engine, sessionID string, args []string) []string {
	switch engine {
	case "codex":
		args = append(args, "resume")
		if sessionID == "" {
			args = append(args, "--last")
		}
		return args
	case "gemini":
		if sessionID == "" {
			return append(args, "--resume", "latest")
		}
		return append(args, "--resume", sessionID)
	case "omp":
		if sessionID == "" {
			return append(args, "--continue")
		}
		return append(args, "--resume="+sessionID)
	case "pi", "opencode", "kimi-cli":
		if sessionID == "" {
			return append(args, "--continue")
		}
		return append(args, "--session", sessionID)
	case "claude-code", "antigravity", "codebuddy", "qoder", "qodercn", "copilot":
		if sessionID == "" {
			return append(args, "--continue")
		}
		return append(args, "--resume", sessionID)
	default:
		return args
	}
}

// BuildTerminalCLILaunch constructs the verified CLI invocation for eng given
// model, thinking effort, optional resume state, and optional initial prompt.
// Unsupported effort levels and resume flags are omitted rather than passed as
// invalid flags that crash the CLI.
func BuildTerminalCLILaunch(eng EngineInfo, opts CLILaunchOptions) CLILaunchPlan {
	cmd := strings.TrimSpace(eng.TUICommand)
	args := append([]string(nil), eng.TUIArgs...)
	if cmd == "" {
		cmd = strings.TrimSpace(eng.Command)
		args = append([]string(nil), eng.Args...)
	}
	cmd, args = unwrapCmdWrapper(cmd, args)

	plan := CLILaunchPlan{
		Command: cmd,
		Args:    args,
		Env:     cloneStringMap(eng.Env),
	}
	engine := canonicalEngineID(eng.ID)
	model := strings.TrimSpace(opts.Model)
	effort := NormalizeEffortValue(opts.Effort)
	prompt := strings.TrimSpace(opts.Prompt)
	sessionID := strings.TrimSpace(opts.SessionID)

	if opts.Resume {
		plan.Args = appendCLIResumeLeadArgs(engine, sessionID, plan.Args)
	}

	if strings.EqualFold(model, "default") {
		model = ""
	}

	// Codex ACP reports synthetic bracketed variants like "gpt-6.2-sol[high]".
	// The real `codex` CLI expects the base model ID plus `-c model_reasoning_effort=...`.
	if engine == "codex" && model != "" {
		if open := strings.LastIndexByte(model, '['); open > 0 && strings.HasSuffix(model, "]") {
			model = strings.TrimSpace(model[:open])
		}
	}

	if model != "" {
		plan.Args = append(plan.Args, "--model", model)
	}

	if effort != "" {
		supported := SupportedCLIEfforts(engine)
		if slices.Contains(supported, effort) {
			switch engine {
			case "pi":
				plan.Args = append(plan.Args, "--thinking", effort)
			case "omp":
				plan.Args = append(plan.Args, "--thinking="+effort)
			case "codex":
				val := effort
				if val == "off" {
					val = "none"
				}
				plan.Args = append(plan.Args, "-c", "model_reasoning_effort="+val)
			case "claude-code", "codebuddy", "copilot":
				plan.Args = append(plan.Args, "--effort", effort)
			case "antigravity":
				// If model already encodes the exact effort suffix (e.g. "gemini-4-neon-high"),
				// omit redundant --effort; otherwise pass --effort explicitly.
				if !strings.HasSuffix(strings.ToLower(model), "-"+effort) {
					plan.Args = append(plan.Args, "--effort", effort)
				}
			case "qoder", "qodercn":
				switch effort {
				case "off":
					plan.Args = append(plan.Args, "--thinking", "disabled")
				case "auto":
					plan.Args = append(plan.Args, "--thinking", "auto")
				default:
					plan.Args = append(plan.Args, "--reasoning-effort", effort)
				}
			case "kimi-cli":
				if plan.Env == nil {
					plan.Env = make(map[string]string, 1)
				}
				plan.Env["KIMI_MODEL_THINKING_EFFORT"] = effort
			}
		}
	}

	if opts.Resume && engine == "codex" && sessionID != "" {
		plan.Args = append(plan.Args, sessionID)
	}

	if !opts.Resume && prompt != "" {
		switch engine {
		case "antigravity", "qoder", "qodercn", "copilot", "gemini":
			plan.Args = append(plan.Args, "-i", prompt)
		case "opencode":
			plan.Args = append(plan.Args, "--prompt", prompt)
		default:
			if strings.HasPrefix(prompt, "-") {
				plan.Args = append(plan.Args, "--", prompt)
			} else {
				plan.Args = append(plan.Args, prompt)
			}
		}
	}

	return plan
}

// unwrapCmdWrapper removes a redundant `cmd.exe /d /c <target>` prefix when a
// CLI will be executed inside an interactive shell.
func unwrapCmdWrapper(cmd string, args []string) (string, []string) {
	base := strings.ToLower(filepath.Base(cmd))
	if (base == "cmd.exe" || base == "cmd") && len(args) >= 3 &&
		strings.EqualFold(args[0], "/d") && strings.EqualFold(args[1], "/c") {
		return args[2], append([]string(nil), args[3:]...)
	}
	return cmd, args
}

// DetectShellDialect classifies a shell executable path for command quoting.
func DetectShellDialect(shellCmd []string) ShellDialect {
	if len(shellCmd) == 0 {
		if runtime.GOOS == "windows" {
			return ShellPowerShell
		}
		return ShellPOSIX
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(shellCmd[0]), filepath.Ext(shellCmd[0])))
	switch base {
	case "pwsh", "powershell":
		return ShellPowerShell
	case "cmd":
		return ShellCMD
	default:
		return ShellPOSIX
	}
}

func sanitizeShellArg(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// FormatShellCommandLine formats an executable and arguments as a single line
// safe to send to an interactive shell of the given dialect.
func FormatShellCommandLine(dialect ShellDialect, cmd string, args []string) string {
	cmd = simplifyCommandForShell(sanitizeShellArg(cmd))
	if cmd == "" {
		return ""
	}
	var b strings.Builder
	switch dialect {
	case ShellPowerShell:
		if isBareSafeToken(cmd) {
			b.WriteString(cmd)
		} else {
			b.WriteString("& ")
			b.WriteString(quotePowerShell(cmd))
		}
		for _, arg := range args {
			arg = sanitizeShellArg(arg)
			b.WriteByte(' ')
			if isBareSafeToken(arg) {
				b.WriteString(arg)
			} else {
				b.WriteString(quotePowerShell(arg))
			}
		}
	case ShellCMD:
		b.WriteString(quoteCMD(cmd))
		for _, arg := range args {
			b.WriteByte(' ')
			b.WriteString(quoteCMD(sanitizeShellArg(arg)))
		}
	default:
		b.WriteString(quotePOSIX(cmd))
		for _, arg := range args {
			b.WriteByte(' ')
			b.WriteString(quotePOSIX(sanitizeShellArg(arg)))
		}
	}
	return b.String()
}

// simplifyCommandForShell shortens an absolute path to its bare executable name
// when PATH already resolves that bare name to the exact same binary (e.g.
// `C:\Program Files\nodejs\node.exe` -> `node`, `...\omp.exe` -> `omp`).
func simplifyCommandForShell(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" || !filepath.IsAbs(cmd) {
		return cmd
	}
	base := filepath.Base(cmd)
	short := base
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(base), ".exe") {
		short = strings.TrimSuffix(base, filepath.Ext(base))
	}
	if !isBareSafeToken(short) {
		return cmd
	}
	resolved, err := exec.LookPath(short)
	if err != nil {
		return cmd
	}
	if abs, err := filepath.Abs(resolved); err == nil {
		resolved = abs
	}
	same := resolved == cmd
	if runtime.GOOS == "windows" {
		same = strings.EqualFold(filepath.Clean(resolved), filepath.Clean(cmd))
	}
	if same {
		return short
	}
	return cmd
}

func isBareSafeToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '-', '_', '.', '/', ':', '=', '+':
			continue
		default:
			return false
		}
	}
	return true
}

func quotePowerShell(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func quoteCMD(s string) string {
	if isBareSafeToken(s) {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

func quotePOSIX(s string) string {
	if isBareSafeToken(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
