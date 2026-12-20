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

// BuildTerminalCLILaunch constructs the verified CLI invocation for eng given
// model, thinking effort, optional resume state, and optional initial prompt.
// Unsupported effort levels and resume flags are omitted rather than passed as
// invalid flags that crash the CLI.
func BuildTerminalCLILaunch(eng EngineInfo, opts CLILaunchOptions) CLILaunchPlan {
	cmd := strings.TrimSpace(eng.TUICommand)
	args := append([]string(nil), eng.TUIArgs...)
	if cmd == "" {
		if cliPath := strings.TrimSpace(eng.CLIPath); cliPath != "" {
			cmd = cliPath
			args = append([]string(nil), eng.TUILaunchArgs...)
		} else {
			cmd = strings.TrimSpace(eng.Command)
			args = append([]string(nil), eng.Args...)
		}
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
	// Preserve the bracketed effort when opts.Effort was not explicitly overridden.
	if engine == "codex" && model != "" {
		if open := strings.LastIndexByte(model, '['); open > 0 && strings.HasSuffix(model, "]") {
			if bracketEffort := NormalizeEffortValue(model[open+1 : len(model)-1]); effort == "" && bracketEffort != "" {
				effort = bracketEffort
			}
			model = strings.TrimSpace(model[:open])
		}
	}

	// Antigravity encodes thinking effort directly on inline-variant model IDs
	// (e.g. "gemini-helium-high"). Reconcile any conflicting model suffix and effort
	// before emitting --model so agy never receives contradictory flags.
	agyEffortHandledByModel := false
	if engine == "antigravity" && model != "" && effort != "" {
		if base, suffixEffort, ok := splitAntigravityEffortSuffix(model); ok {
			switch effort {
			case suffixEffort:
				agyEffortHandledByModel = true
			case "low", "medium", "high", "xhigh", "max":
				model = base + "-" + effort
				agyEffortHandledByModel = true
			}
		}
	}

	// @opencode/cli v2 root `opencode` TUI does not accept --model (only `mini`/`run` do);
	// omit --model so launching the full interactive TUI never crashes on an unrecognized flag.
	if model != "" && engine != "opencode" {
		plan.Args = append(plan.Args, "--model", model)
	}

	if effort != "" {
		supported := SupportedCLIEfforts(engine)
		if slices.Contains(supported, effort) {
			switch {
			case engine == "pi":
				plan.Args = append(plan.Args, "--thinking", effort)
			case engine == "omp":
				plan.Args = append(plan.Args, "--thinking="+effort)
			case engine == "codex":
				val := effort
				if val == "off" {
					val = "none"
				}
				plan.Args = append(plan.Args, "-c", "model_reasoning_effort="+val)
			case manifestEffortFlag(engine) != "":
				plan.Args = append(plan.Args, manifestEffortFlag(engine), effort)
			case engine == "antigravity":
				if !agyEffortHandledByModel {
					val := effort
					if val == "off" {
						val = "none"
					}
					plan.Args = append(plan.Args, "--effort", val)
				}
			case engine == "qoder", engine == "qodercn":
				switch effort {
				case "off":
					plan.Args = append(plan.Args, "--thinking", "disabled")
				case "auto":
					plan.Args = append(plan.Args, "--thinking", "auto")
				default:
					plan.Args = append(plan.Args, "--reasoning-effort", effort)
				}
			case engine == "kimi-cli":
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
		switch flag := manifestPromptFlag(engine); {
		case flag != "":
			plan.Args = append(plan.Args, flag, prompt)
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

func splitAntigravityEffortSuffix(model string) (base, effort string, ok bool) {
	lower := strings.ToLower(model)
	for _, suffix := range []string{"-xhigh", "-low", "-medium", "-high", "-max", "-ultra"} {
		if strings.HasSuffix(lower, suffix) && len(model) > len(suffix) {
			return model[:len(model)-len(suffix)], suffix[1:], true
		}
	}
	return "", "", false
}

// HasCLIModelArg reports whether user-configured terminal args already specify
// a model flag (--model, --model=..., -m, -m=...).
func HasCLIModelArg(args []string) bool {
	for _, raw := range args {
		a := strings.TrimSpace(raw)
		if a == "--model" || a == "-m" || strings.HasPrefix(a, "--model=") || strings.HasPrefix(a, "-m=") {
			return true
		}
	}
	return false
}

// HasCLIEffortArg reports whether user-configured terminal args already specify
// a thinking/reasoning effort flag.
func HasCLIEffortArg(args []string) bool {
	for _, raw := range args {
		a := strings.TrimSpace(raw)
		if a == "--effort" || strings.HasPrefix(a, "--effort=") ||
			a == "--thinking" || strings.HasPrefix(a, "--thinking=") ||
			a == "--reasoning-effort" || strings.HasPrefix(a, "--reasoning-effort=") ||
			strings.HasPrefix(a, "model_reasoning_effort=") ||
			strings.HasPrefix(a, "-c=model_reasoning_effort=") ||
			strings.HasPrefix(a, "--config=model_reasoning_effort=") {
			return true
		}
	}
	return false
}

// WrapShellExitMarker wraps a formatted CLI command line with a dialect-native
// window-title marker emitted once the CLI exits back to its host shell.
func WrapShellExitMarker(dialect ShellDialect, cliCmdLine, shellMarker string) string {
	cliCmdLine = strings.TrimSpace(cliCmdLine)
	if cliCmdLine == "" || strings.TrimSpace(shellMarker) == "" {
		return cliCmdLine
	}
	switch dialect {
	case ShellPowerShell:
		return "try { " + cliCmdLine + " } finally { $Host.UI.RawUI.WindowTitle = '" + shellMarker + "' }"
	case ShellCMD:
		return cliCmdLine + " & title " + shellMarker
	default:
		return cliCmdLine + "; printf '\\033]2;" + shellMarker + "\\007'"
	}
}

// BuildInteractiveShellCLICommand constructs a shell-native startup argv that
// runs cliCmdLine directly and drops cleanly into an interactive shell after
// the CLI exits (emitting shellMarker via window title), avoiding visible
// try/finally command echo, command-history pollution, and prompt-readiness
// races. For shells that do not support safe argv startup scripts (e.g. cmd.exe
// or unknown custom shells), it returns the original shellCmd plus a fallback
// injectLine to type once the prompt appears.
func BuildInteractiveShellCLICommand(shellCmd []string, cliCmdLine, shellMarker string) (spawnCmd []string, injectLine string) {
	spawnCmd = append([]string(nil), shellCmd...)
	cliCmdLine = strings.TrimSpace(cliCmdLine)
	if cliCmdLine == "" || len(spawnCmd) == 0 {
		return spawnCmd, ""
	}
	dialect := DetectShellDialect(spawnCmd)
	switch dialect {
	case ShellPowerShell:
		script := WrapShellExitMarker(ShellPowerShell, cliCmdLine, shellMarker)
		spawnCmd = append(spawnCmd, "-NoExit", "-Command", script)
		return spawnCmd, ""
	case ShellPOSIX:
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(spawnCmd[0]), filepath.Ext(spawnCmd[0])))
		if base == "bash" || base == "zsh" || base == "sh" {
			script := WrapShellExitMarker(ShellPOSIX, cliCmdLine, shellMarker) + `; exec "$@"`
			cmd := make([]string, 0, len(spawnCmd)+5)
			cmd = append(cmd, spawnCmd[0], "-l", "-c", script, "_")
			cmd = append(cmd, spawnCmd...)
			return cmd, ""
		}
		return spawnCmd, WrapShellExitMarker(ShellPOSIX, cliCmdLine, shellMarker)
	default:
		return spawnCmd, WrapShellExitMarker(dialect, cliCmdLine, shellMarker)
	}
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
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\r' || r == '\n' || r == '\t' || r == '\u0085' || r == '\u2028' || r == '\u2029':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f:
			// Strip NUL and remaining control/escape bytes so live PTY input cannot inject signals or ANSI sequences.
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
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
	s = sanitizeShellArg(s)
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for _, r := range s {
		b.WriteRune(r)
		// PowerShell treats ASCII ' and Unicode curly single-quote variants as string delimiters.
		switch r {
		case '\'', '\u2018', '\u2019', '\u201a', '\u201b':
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func quoteCMD(s string) string {
	s = sanitizeShellArg(s)
	if isBareSafeToken(s) {
		return s
	}
	if s == "" {
		return `""`
	}
	// cmd.exe does not treat \" as an escape and expands %VAR% even inside double quotes.
	// Emit literal " outside cmd quotes via \^" (which CommandLineToArgvW/MSVC parses as literal "),
	// emit literal % outside cmd quotes via ^% (preventing %VAR% expansion), and double preceding
	// backslashes before any closing " so CommandLineToArgvW preserves them verbatim.
	var b strings.Builder
	b.Grow(len(s) + 4)
	inQuote := false
	slashes := 0
	openQuote := func() {
		if !inQuote {
			b.WriteByte('"')
			inQuote = true
		}
	}
	flushEscapedSlashes := func() {
		for range slashes * 2 {
			b.WriteByte('\\')
		}
		slashes = 0
	}
	closeQuote := func() {
		flushEscapedSlashes()
		if inQuote {
			b.WriteByte('"')
			inQuote = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			openQuote()
			slashes++
		case '"':
			closeQuote()
			b.WriteString(`\^"`)
		case '%':
			closeQuote()
			b.WriteString(`^%`)
		default:
			openQuote()
			for range slashes {
				b.WriteByte('\\')
			}
			slashes = 0
			b.WriteByte(c)
		}
	}
	closeQuote()
	return b.String()
}

func quotePOSIX(s string) string {
	s = sanitizeShellArg(s)
	if isBareSafeToken(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
