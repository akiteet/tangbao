package acphost

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestFormatEffortLabelUnifiedEnglish(t *testing.T) {
	cases := map[string]string{
		"":           "Default",
		"default":    "Default",
		"默认":         "Default",
		"auto":       "Auto",
		"自动":         "Auto",
		"off":        "Off",
		"none":       "Off",
		"disabled":   "Off",
		"关闭":         "Off",
		"minimal":    "Minimal",
		"min":        "Minimal",
		"极低":         "Minimal",
		"low":        "Low",
		"低":          "Low",
		"medium":     "Medium",
		"med":        "Medium",
		"中":          "Medium",
		"high":       "High",
		"高":          "High",
		"xhigh":      "XHigh",
		"extra_high": "XHigh",
		"extra-high": "XHigh",
		"极高":         "XHigh",
		"max":        "Max",
		"最大":         "Max",
		"ultra":      "Ultra",
		"极致":         "Ultra",
	}
	for raw, want := range cases {
		if got := FormatEffortLabel(raw); got != want {
			t.Errorf("FormatEffortLabel(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestBuildTerminalCLILaunchPerEngine(t *testing.T) {
	tests := []struct {
		name     string
		eng      EngineInfo
		opts     CLILaunchOptions
		wantCmd  string
		wantArgs []string
		wantEnv  map[string]string
	}{
		{
			name:     "pi uses --thinking for all supported levels",
			eng:      EngineInfo{ID: "pi", TUICommand: "pi"},
			opts:     CLILaunchOptions{Model: "workbuddy/deepseek-v4.1-flash", Effort: "high", Prompt: "fix bug"},
			wantCmd:  "pi",
			wantArgs: []string{"--model", "workbuddy/deepseek-v4.1-flash", "--thinking", "high", "fix bug"},
		},
		{
			name:     "pi off and xhigh map cleanly to --thinking",
			eng:      EngineInfo{ID: "pi", TUICommand: "pi"},
			opts:     CLILaunchOptions{Effort: "none", Prompt: "-dash-prompt"},
			wantCmd:  "pi",
			wantArgs: []string{"--thinking", "off", "--", "-dash-prompt"},
		},
		{
			name:     "pi omits unsupported ultra effort",
			eng:      EngineInfo{ID: "pi", TUICommand: "pi"},
			opts:     CLILaunchOptions{Effort: "ultra"},
			wantCmd:  "pi",
			wantArgs: nil,
		},
		{
			name:     "omp uses --thinking=<level>",
			eng:      EngineInfo{ID: "omp", TUICommand: "omp"},
			opts:     CLILaunchOptions{Model: "deepseek/deepseek-v4-flash", Effort: "auto"},
			wantCmd:  "omp",
			wantArgs: []string{"--model", "deepseek/deepseek-v4-flash", "--thinking=auto"},
		},
		{
			name:     "claude-code omits default model and unsupported off/minimal effort",
			eng:      EngineInfo{ID: "claude-code", TUICommand: "claude"},
			opts:     CLILaunchOptions{Model: "default", Effort: "minimal"},
			wantCmd:  "claude",
			wantArgs: nil,
		},
		{
			name:     "claude-code passes supported --effort",
			eng:      EngineInfo{ID: "claude-code", TUICommand: "claude"},
			opts:     CLILaunchOptions{Model: "sonnet", Effort: "xhigh", Prompt: "review diff"},
			wantCmd:  "claude",
			wantArgs: []string{"--model", "sonnet", "--effort", "xhigh", "review diff"},
		},
		{
			name:     "codex strips bracketed ACP variant suffix and uses -c model_reasoning_effort",
			eng:      EngineInfo{ID: "codex", TUICommand: "codex"},
			opts:     CLILaunchOptions{Model: "gpt-6.2-sol[high]", Effort: "high"},
			wantCmd:  "codex",
			wantArgs: []string{"--model", "gpt-6.2-sol", "-c", "model_reasoning_effort=high"},
		},
		{
			name:     "codex maps off to none",
			eng:      EngineInfo{ID: "codex", TUICommand: "codex"},
			opts:     CLILaunchOptions{Model: "gpt-6.2-sol[low]", Effort: "off"},
			wantCmd:  "codex",
			wantArgs: []string{"--model", "gpt-6.2-sol", "-c", "model_reasoning_effort=none"},
		},
		{
			name:     "antigravity uses -i for prompt and skips redundant --effort when model suffix matches",
			eng:      EngineInfo{ID: "antigravity", TUICommand: "agy"},
			opts:     CLILaunchOptions{Model: "gemini-4-neon-high", Effort: "high", Prompt: "hello"},
			wantCmd:  "agy",
			wantArgs: []string{"--model", "gemini-4-neon-high", "-i", "hello"},
		},
		{
			name:     "antigravity passes --effort when model has no matching suffix",
			eng:      EngineInfo{ID: "antigravity", TUICommand: "agy"},
			opts:     CLILaunchOptions{Model: "gemini-pro-orchestrator", Effort: "xhigh"},
			wantCmd:  "agy",
			wantArgs: []string{"--model", "gemini-pro-orchestrator", "--effort", "xhigh"},
		},
		{
			name:     "codebuddy passes minimal..max and omits off",
			eng:      EngineInfo{ID: "codebuddy", TUICommand: "codebuddy"},
			opts:     CLILaunchOptions{Model: "glm-5.3", Effort: "minimal"},
			wantCmd:  "codebuddy",
			wantArgs: []string{"--model", "glm-5.3", "--effort", "minimal"},
		},
		{
			name:     "codebuddy omits off",
			eng:      EngineInfo{ID: "codebuddy", TUICommand: "codebuddy"},
			opts:     CLILaunchOptions{Effort: "off"},
			wantCmd:  "codebuddy",
			wantArgs: nil,
		},
		{
			name:     "qodercn uses --reasoning-effort and -i",
			eng:      EngineInfo{ID: "qodercn", TUICommand: "qoderclicn"},
			opts:     CLILaunchOptions{Model: "qwen", Effort: "xhigh", Prompt: "audit"},
			wantCmd:  "qoderclicn",
			wantArgs: []string{"--model", "qwen", "--reasoning-effort", "xhigh", "-i", "audit"},
		},
		{
			name:     "qodercn maps off to --thinking disabled",
			eng:      EngineInfo{ID: "qodercn", TUICommand: "qoderclicn"},
			opts:     CLILaunchOptions{Effort: "off"},
			wantCmd:  "qoderclicn",
			wantArgs: []string{"--thinking", "disabled"},
		},
		{
			name:     "kimi-cli uses env var and never invents --effort flag",
			eng:      EngineInfo{ID: "kimi-cli", TUICommand: "kimi"},
			opts:     CLILaunchOptions{Model: "k3.1-pro", Effort: "high"},
			wantCmd:  "kimi",
			wantArgs: []string{"--model", "k3.1-pro"},
			wantEnv:  map[string]string{"KIMI_MODEL_THINKING_EFFORT": "high"},
		},
		{
			name:     "opencode omits unsupported --model and --effort flags while preserving --prompt",
			eng:      EngineInfo{ID: "opencode", TUICommand: "opencode"},
			opts:     CLILaunchOptions{Model: "openai/gpt-5", Effort: "high", Prompt: "refactor"},
			wantCmd:  "opencode",
			wantArgs: []string{"--prompt", "refactor"},
		},
		{
			name:     "unknown custom CLI never invents --effort flag",
			eng:      EngineInfo{ID: "my-custom", TUICommand: "mycli"},
			opts:     CLILaunchOptions{Model: "m1", Effort: "high"},
			wantCmd:  "mycli",
			wantArgs: []string{"--model", "m1"},
		},
		{
			name:     "unwraps legacy cmd.exe /d /c wrapper",
			eng:      EngineInfo{ID: "claude-code", TUICommand: `C:\Windows\System32\cmd.exe`, TUIArgs: []string{"/d", "/c", `C:\npm\claude.cmd`}},
			opts:     CLILaunchOptions{Effort: "medium"},
			wantCmd:  `C:\npm\claude.cmd`,
			wantArgs: []string{"--effort", "medium"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := BuildTerminalCLILaunch(tc.eng, tc.opts)
			if got.Command != tc.wantCmd {
				t.Fatalf("Command = %q, want %q", got.Command, tc.wantCmd)
			}
			if !reflect.DeepEqual(got.Args, tc.wantArgs) {
				t.Fatalf("Args = %#v, want %#v", got.Args, tc.wantArgs)
			}
			if !reflect.DeepEqual(got.Env, tc.wantEnv) {
				t.Fatalf("Env = %#v, want %#v", got.Env, tc.wantEnv)
			}
		})
	}
}

func TestSupportsCLIResume(t *testing.T) {
	supported := []string{
		"claude-code", "claude",
		"codex",
		"pi",
		"omp", "oh-my-pi",
		"opencode",
		"antigravity", "agy",
		"codebuddy", "cbc",
		"qoder", "qodercli",
		"qodercn", "qoderclicn",
		"copilot",
		"kimi-cli", "kimi",
	}
	for _, id := range supported {
		if !SupportsCLIResume(id) {
			t.Errorf("SupportsCLIResume(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"", "my-custom", "unknown-cli"} {
		if SupportsCLIResume(id) {
			t.Errorf("SupportsCLIResume(%q) = true, want false", id)
		}
	}
}

func TestBuildTerminalCLILaunchResumePerEngine(t *testing.T) {
	tests := []struct {
		name     string
		eng      EngineInfo
		opts     CLILaunchOptions
		wantCmd  string
		wantArgs []string
		wantEnv  map[string]string
	}{
		{
			name:     "claude-code resume latest uses --continue and drops stale prompt",
			eng:      EngineInfo{ID: "claude-code", TUICommand: "claude"},
			opts:     CLILaunchOptions{Model: "sonnet", Effort: "xhigh", Prompt: "initial prompt", Resume: true},
			wantCmd:  "claude",
			wantArgs: []string{"--continue", "--model", "sonnet", "--effort", "xhigh"},
		},
		{
			name:     "claude-code resume specific session uses --resume <id>",
			eng:      EngineInfo{ID: "claude-code", TUICommand: "claude"},
			opts:     CLILaunchOptions{Model: "sonnet", Resume: true, SessionID: "sess-123"},
			wantCmd:  "claude",
			wantArgs: []string{"--resume", "sess-123", "--model", "sonnet"},
		},
		{
			name:     "codex resume latest uses resume --last before model and reasoning effort",
			eng:      EngineInfo{ID: "codex", TUICommand: "codex"},
			opts:     CLILaunchOptions{Model: "gpt-6.2-sol[high]", Effort: "high", Prompt: "initial prompt", Resume: true},
			wantCmd:  "codex",
			wantArgs: []string{"resume", "--last", "--model", "gpt-6.2-sol", "-c", "model_reasoning_effort=high"},
		},
		{
			name:     "codex resume specific session places options before session ID",
			eng:      EngineInfo{ID: "codex", TUICommand: "node", TUIArgs: []string{"codex.js"}},
			opts:     CLILaunchOptions{Model: "gpt-6.2-sol", Effort: "off", Resume: true, SessionID: "019abc-def"},
			wantCmd:  "node",
			wantArgs: []string{"codex.js", "resume", "--model", "gpt-6.2-sol", "-c", "model_reasoning_effort=none", "019abc-def"},
		},
		{
			name:     "pi resume latest uses --continue",
			eng:      EngineInfo{ID: "pi", TUICommand: "pi"},
			opts:     CLILaunchOptions{Model: "workbuddy/deepseek-v4.1-flash", Effort: "high", Prompt: "fix bug", Resume: true},
			wantCmd:  "pi",
			wantArgs: []string{"--continue", "--model", "workbuddy/deepseek-v4.1-flash", "--thinking", "high"},
		},
		{
			name:     "pi resume specific session uses --session <id>",
			eng:      EngineInfo{ID: "pi", TUICommand: "pi"},
			opts:     CLILaunchOptions{Resume: true, SessionID: "pi-sess-1"},
			wantCmd:  "pi",
			wantArgs: []string{"--session", "pi-sess-1"},
		},
		{
			name:     "omp resume latest uses --continue",
			eng:      EngineInfo{ID: "omp", TUICommand: "omp"},
			opts:     CLILaunchOptions{Model: "deepseek/deepseek-v4-flash", Effort: "auto", Prompt: "start", Resume: true},
			wantCmd:  "omp",
			wantArgs: []string{"--continue", "--model", "deepseek/deepseek-v4-flash", "--thinking=auto"},
		},
		{
			name:     "omp resume specific session uses --resume=<id>",
			eng:      EngineInfo{ID: "omp", TUICommand: "omp"},
			opts:     CLILaunchOptions{Resume: true, SessionID: "omp-42"},
			wantCmd:  "omp",
			wantArgs: []string{"--resume=omp-42"},
		},
		{
			name:     "opencode resume latest uses --continue and drops --model and --prompt",
			eng:      EngineInfo{ID: "opencode", TUICommand: "opencode"},
			opts:     CLILaunchOptions{Model: "openai/gpt-5", Prompt: "refactor", Resume: true},
			wantCmd:  "opencode",
			wantArgs: []string{"--continue"},
		},
		{
			name:     "opencode resume specific session uses --session <id> and omits --model",
			eng:      EngineInfo{ID: "opencode", TUICommand: "opencode"},
			opts:     CLILaunchOptions{Model: "workbuddy2api/deepseek-v4.1-flash", Resume: true, SessionID: "ses_4f2a1c"},
			wantCmd:  "opencode",
			wantArgs: []string{"--session", "ses_4f2a1c"},
		},
		{
			name:     "antigravity resume latest uses --continue and drops -i",
			eng:      EngineInfo{ID: "antigravity", TUICommand: "agy"},
			opts:     CLILaunchOptions{Model: "gemini-4-neon-high", Effort: "high", Prompt: "hello", Resume: true},
			wantCmd:  "agy",
			wantArgs: []string{"--continue", "--model", "gemini-4-neon-high"},
		},
		{
			name:     "antigravity resume specific session uses --resume <id>",
			eng:      EngineInfo{ID: "antigravity", TUICommand: "agy"},
			opts:     CLILaunchOptions{Resume: true, SessionID: "conv-9"},
			wantCmd:  "agy",
			wantArgs: []string{"--resume", "conv-9"},
		},
		{
			name:     "codebuddy resume latest uses --continue",
			eng:      EngineInfo{ID: "codebuddy", TUICommand: "codebuddy"},
			opts:     CLILaunchOptions{Model: "glm-5.3", Effort: "minimal", Prompt: "old", Resume: true},
			wantCmd:  "codebuddy",
			wantArgs: []string{"--continue", "--model", "glm-5.3", "--effort", "minimal"},
		},
		{
			name:     "codebuddy resume specific session uses --resume <id>",
			eng:      EngineInfo{ID: "codebuddy", TUICommand: "codebuddy"},
			opts:     CLILaunchOptions{Resume: true, SessionID: "cb-7"},
			wantCmd:  "codebuddy",
			wantArgs: []string{"--resume", "cb-7"},
		},
		{
			name:     "qoder resume latest uses --continue",
			eng:      EngineInfo{ID: "qoder", TUICommand: "qodercli"},
			opts:     CLILaunchOptions{Model: "qwen", Effort: "auto", Prompt: "old", Resume: true},
			wantCmd:  "qodercli",
			wantArgs: []string{"--continue", "--model", "qwen", "--thinking", "auto"},
		},
		{
			name:     "qodercn resume latest and specific session",
			eng:      EngineInfo{ID: "qodercn", TUICommand: "qoderclicn"},
			opts:     CLILaunchOptions{Model: "qwen", Effort: "xhigh", Prompt: "audit", Resume: true},
			wantCmd:  "qoderclicn",
			wantArgs: []string{"--continue", "--model", "qwen", "--reasoning-effort", "xhigh"},
		},
		{
			name:     "qodercn resume specific session uses --resume <id>",
			eng:      EngineInfo{ID: "qodercn", TUICommand: "qoderclicn"},
			opts:     CLILaunchOptions{Resume: true, SessionID: "qc-11"},
			wantCmd:  "qoderclicn",
			wantArgs: []string{"--resume", "qc-11"},
		},
		{
			name:     "copilot resume latest uses --continue and drops -i",
			eng:      EngineInfo{ID: "copilot", TUICommand: "copilot"},
			opts:     CLILaunchOptions{Effort: "high", Prompt: "fix", Resume: true},
			wantCmd:  "copilot",
			wantArgs: []string{"--continue", "--effort", "high"},
		},
		{
			name:     "copilot resume specific session uses --resume <id>",
			eng:      EngineInfo{ID: "copilot", TUICommand: "copilot"},
			opts:     CLILaunchOptions{Resume: true, SessionID: "3f4a1b2"},
			wantCmd:  "copilot",
			wantArgs: []string{"--resume", "3f4a1b2"},
		},
		{
			name:     "kimi-cli resume latest uses --continue and keeps effort env",
			eng:      EngineInfo{ID: "kimi-cli", TUICommand: "kimi"},
			opts:     CLILaunchOptions{Model: "k3.1-pro", Effort: "high", Prompt: "review", Resume: true},
			wantCmd:  "kimi",
			wantArgs: []string{"--continue", "--model", "k3.1-pro"},
			wantEnv:  map[string]string{"KIMI_MODEL_THINKING_EFFORT": "high"},
		},
		{
			name:     "kimi-cli resume specific session uses --session <id>",
			eng:      EngineInfo{ID: "kimi-cli", TUICommand: "kimi"},
			opts:     CLILaunchOptions{Resume: true, SessionID: "abc123"},
			wantCmd:  "kimi",
			wantArgs: []string{"--session", "abc123"},
		},
		{
			name:     "unknown custom CLI omits unverified resume flag and drops stale prompt",
			eng:      EngineInfo{ID: "my-custom", TUICommand: "mycli"},
			opts:     CLILaunchOptions{Model: "m1", Prompt: "old", Resume: true},
			wantCmd:  "mycli",
			wantArgs: []string{"--model", "m1"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := BuildTerminalCLILaunch(tc.eng, tc.opts)
			if got.Command != tc.wantCmd {
				t.Fatalf("Command = %q, want %q", got.Command, tc.wantCmd)
			}
			if !reflect.DeepEqual(got.Args, tc.wantArgs) {
				t.Fatalf("Args = %#v, want %#v", got.Args, tc.wantArgs)
			}
			if !reflect.DeepEqual(got.Env, tc.wantEnv) {
				t.Fatalf("Env = %#v, want %#v", got.Env, tc.wantEnv)
			}
		})
	}
}

func TestFormatShellCommandLine(t *testing.T) {
	ps := FormatShellCommandLine(ShellPowerShell, `C:\Program Files\nodejs\node.exe`, []string{`C:\Users\me\node_modules\@scope\cli.js`, "--thinking", "high", "it's\nmultiline"})
	if !strings.Contains(ps, `'C:\Users\me\node_modules\@scope\cli.js'`) {
		t.Fatalf("expected single-quoted path in PowerShell line: %s", ps)
	}
	if !strings.Contains(ps, `'it''s multiline'`) {
		t.Fatalf("expected escaped single quote & sanitized newline in PowerShell line: %s", ps)
	}
	if strings.ContainsAny(ps, "\r\n") {
		t.Fatalf("formatted shell line must never contain newlines: %q", ps)
	}

	cmd := FormatShellCommandLine(ShellCMD, `C:\Program Files\tool.exe`, []string{"--thinking", "high", "hello world"})
	if cmd != `"C:\Program Files\tool.exe" --thinking high "hello world"` {
		t.Fatalf("unexpected CMD line: %s", cmd)
	}

	posix := FormatShellCommandLine(ShellPOSIX, "/usr/local/bin/pi", []string{"--thinking", "xhigh", "say 'hi'"})
	if posix != `/usr/local/bin/pi --thinking xhigh 'say '\''hi'\'''` {
		t.Fatalf("unexpected POSIX line: %s", posix)
	}
}

func TestResolveDirectExeCmdShim(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows .cmd shim test")
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, "node_modules", "@anthropic-ai", "claude-code", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exePath := filepath.Join(binDir, "claude.exe")
	if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	shimPath := filepath.Join(dir, "claude.cmd")
	shimContent := "@ECHO off\r\nGOTO start\r\n:find_dp0\r\nSET dp0=%~dp0\r\nEXIT /b\r\n:start\r\nSETLOCAL\r\nCALL :find_dp0\r\n\"%dp0%\\node_modules\\@anthropic-ai\\claude-code\\bin\\claude.exe\"   %*\r\n"
	if err := os.WriteFile(shimPath, []byte(shimContent), 0o644); err != nil {
		t.Fatal(err)
	}

	gotCmd, gotArgs := AgentLaunchCommand(shimPath, []string{"--effort", "high"})
	if !strings.EqualFold(filepath.Clean(gotCmd), filepath.Clean(exePath)) {
		t.Fatalf("AgentLaunchCommand cmd = %q, want %q", gotCmd, exePath)
	}
	if !reflect.DeepEqual(gotArgs, []string{"--effort", "high"}) {
		t.Fatalf("AgentLaunchCommand args = %#v, want [--effort high]", gotArgs)
	}
}

func TestQuotePowerShellAdversarialBreakoutsAndControlChars(t *testing.T) {
	// Unicode curly single-quote variants must all be doubled so none can terminate the literal string.
	payload := "a\u2018; calc; \u2019; whoami; \u201a; dir; \u201b'b"
	quoted := quotePowerShell(payload)
	want := "'a\u2018\u2018; calc; \u2019\u2019; whoami; \u201a\u201a; dir; \u201b\u201b''b'"
	if quoted != want {
		t.Fatalf("quotePowerShell(%q) = %q, want %q", payload, quoted, want)
	}

	// Control characters including NUL, ESC, Ctrl-C, and newlines must never survive raw.
	ctrl := "safe\x00\x03\x1b[31m\r\n\t\x7fend"
	line := FormatShellCommandLine(ShellPowerShell, "pi", []string{"-i", ctrl})
	for _, r := range line {
		if r < 0x20 || r == 0x7f {
			t.Fatalf("control character %U leaked into PowerShell command line: %q", r, line)
		}
	}

	if runtime.GOOS == "windows" {
		if psExe, err := exec.LookPath("powershell.exe"); err == nil {
			marker := "PS_PWNED_123"
			evil := "x\u2019; Write-Output " + marker + "; \u2018y"
			psCmd := FormatShellCommandLine(ShellPowerShell, "Write-Output", []string{evil})
			out, runErr := exec.Command(psExe, "-NoProfile", "-Command", psCmd).CombinedOutput()
			if runErr != nil {
				t.Fatalf("powershell execution failed: %v\n%s", runErr, string(out))
			}
			got := strings.TrimSpace(string(out))
			if got != evil {
				t.Fatalf("PowerShell breakout or corruption: got %q, want %q", got, evil)
			}
		}
	}
}

func TestQuoteCMDAdversarialInjectionAndEnvExpansion(t *testing.T) {
	// Control characters (\r, \n, \x00, \x1b, etc.) must be rejected/stripped.
	for _, bad := range []string{"a\r\ncalc", "a\x00&calc", "a\x1b[2Jb"} {
		q := quoteCMD(bad)
		for i := 0; i < len(q); i++ {
			if q[i] < 0x20 || q[i] == 0x7f {
				t.Fatalf("quoteCMD(%q) leaked control byte 0x%02x in %q", bad, q[i], q)
			}
		}
	}

	// Must never emit `\"` at cmd parsing level (which cmd.exe treats as closing quote!).
	breakout := quoteCMD(`" & calc`)
	if strings.Contains(breakout, `\"`) && !strings.Contains(breakout, `\^"`) {
		t.Fatalf("quoteCMD produced unescaped cmd quote sequence: %q", breakout)
	}

	// %VAR% must be escaped outside quotes via ^% so cmd.exe never expands %PATH% or %OS%.
	envQ := quoteCMD(`%PATH%`)
	if !strings.Contains(envQ, `^%`) {
		t.Fatalf("quoteCMD(%q) = %q, expected ^%% escape", `%PATH%`, envQ)
	}

	if runtime.GOOS == "windows" {
		if nodeExe, err := exec.LookPath("node"); err == nil {
			cases := []string{
				`%PATH%`,
				`%OS%`,
				`" & calc`,
				`a\"b & calc`,
				`foo""bar`,
				`trailing\`,
				`& | < > ^ ( )`,
				`a\%OS%`,
			}
			const marker = "CMD_ROUNDTRIP_JSON:"
			args := append([]string{"-e", `console.log("CMD_ROUNDTRIP_"+"JSON:"+JSON.stringify(process.argv.slice(1)))`}, cases...)
			cmdLine := FormatShellCommandLine(ShellCMD, nodeExe, args)
			cmd := exec.Command("cmd.exe", "/d", "/q")
			cmd.Stdin = bytes.NewBufferString(cmdLine + "\r\nexit\r\n")
			out, runErr := cmd.CombinedOutput()
			if runErr != nil {
				t.Fatalf("cmd.exe failed (%v): cmdLine=%s\nout=%s", runErr, cmdLine, string(out))
			}
			idx := strings.Index(string(out), marker)
			if idx < 0 {
				t.Fatalf("missing marker %q in cmd.exe output:\ncmdLine=%s\nout=%s", marker, cmdLine, string(out))
			}
			jsonLine := strings.TrimSpace(strings.SplitN(string(out)[idx+len(marker):], "\n", 2)[0])
			var got []string
			if err := json.Unmarshal([]byte(jsonLine), &got); err != nil {
				t.Fatalf("unmarshal node argv %q: %v", jsonLine, err)
			}
			if !reflect.DeepEqual(got, cases) {
				t.Fatalf("cmd.exe roundtrip mismatch:\ncmdLine=%s\ngot:  %#v\nwant: %#v", cmdLine, got, cases)
			}
		}
	}
}

func TestBuildTerminalCLILaunchModelEffortReconciliation(t *testing.T) {
	// 1. Codex preserves bracketed effort when opts.Effort is empty.
	codexPlan := BuildTerminalCLILaunch(
		EngineInfo{ID: "codex", TUICommand: "codex"},
		CLILaunchOptions{Model: "gpt-6.2-sol[high]"},
	)
	if codexPlan.Command != "codex" || !reflect.DeepEqual(codexPlan.Args, []string{"--model", "gpt-6.2-sol", "-c", "model_reasoning_effort=high"}) {
		t.Fatalf("codex bracketed effort not preserved: %+v", codexPlan)
	}

	// 2. Antigravity reconciles conflicting inline effort suffix instead of emitting contradictory --model + --effort.
	agyReconciled := BuildTerminalCLILaunch(
		EngineInfo{ID: "antigravity", TUICommand: "agy"},
		CLILaunchOptions{Model: "gemini-helium-high", Effort: "low"},
	)
	if agyReconciled.Command != "agy" || !reflect.DeepEqual(agyReconciled.Args, []string{"--model", "gemini-helium-low"}) {
		t.Fatalf("antigravity suffix reconciliation = %+v, want --model gemini-helium-low", agyReconciled)
	}

	// 3. Antigravity maps canonical "off" effort to CLI flag "--effort none".
	agyOff := BuildTerminalCLILaunch(
		EngineInfo{ID: "antigravity", TUICommand: "agy"},
		CLILaunchOptions{Model: "gemini-pro-orchestrator", Effort: "off"},
	)
	if agyOff.Command != "agy" || !reflect.DeepEqual(agyOff.Args, []string{"--model", "gemini-pro-orchestrator", "--effort", "none"}) {
		t.Fatalf("antigravity off effort = %+v, want --model gemini-pro-orchestrator --effort none", agyOff)
	}
}

func TestHasCLIModelAndEffortArg(t *testing.T) {
	for _, args := range [][]string{
		{"--model", "sonnet"},
		{"--model=sonnet"},
		{"-m", "gpt-5.4"},
		{"-m=gpt-5.4"},
	} {
		if !HasCLIModelArg(args) {
			t.Errorf("HasCLIModelArg(%v) = false, want true", args)
		}
	}
	if HasCLIModelArg([]string{"--verbose", "-c", "approval_policy=never"}) {
		t.Error("HasCLIModelArg returned true for unrelated flags")
	}

	for _, args := range [][]string{
		{"--effort", "high"},
		{"--effort=low"},
		{"--thinking", "medium"},
		{"--thinking=auto"},
		{"--reasoning-effort", "xhigh"},
		{"-c", "model_reasoning_effort=high"},
		{"--config=model_reasoning_effort=low"},
	} {
		if !HasCLIEffortArg(args) {
			t.Errorf("HasCLIEffortArg(%v) = false, want true", args)
		}
	}
	if HasCLIEffortArg([]string{"--model", "sonnet", "-c", "approval_policy=never"}) {
		t.Error("HasCLIEffortArg returned true for unrelated flags")
	}
}

func TestBuildInteractiveShellCLICommand(t *testing.T) {
	// PowerShell launches via -NoExit -Command so zero wrapper text is typed into the prompt.
	psCmd, psInject := BuildInteractiveShellCLICommand(
		[]string{`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, "-NoLogo"},
		`agy --model gemini-helium-high`,
		"tangbao-shell-123",
	)
	if psInject != "" {
		t.Fatalf("PowerShell should not use keystroke injection, got injectLine=%q", psInject)
	}
	wantPS := []string{
		`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`,
		"-NoLogo",
		"-NoExit",
		"-Command",
		"try { agy --model gemini-helium-high } finally { $Host.UI.RawUI.WindowTitle = 'tangbao-shell-123' }",
	}
	if !reflect.DeepEqual(psCmd, wantPS) {
		t.Fatalf("PowerShell spawnCmd = %#v, want %#v", psCmd, wantPS)
	}

	// POSIX bash/zsh runs command then execs interactive shell with zero injection.
	shCmd, shInject := BuildInteractiveShellCLICommand(
		[]string{"/bin/zsh", "-l"},
		`agy --model gemini-helium-high`,
		"tangbao-shell-456",
	)
	if shInject != "" {
		t.Fatalf("POSIX shell should not use keystroke injection, got injectLine=%q", shInject)
	}
	if len(shCmd) < 5 || shCmd[0] != "/bin/zsh" || shCmd[1] != "-l" || shCmd[2] != "-c" || !strings.Contains(shCmd[3], `exec "$@"`) {
		t.Fatalf("unexpected POSIX spawnCmd: %#v", shCmd)
	}

	// CMD falls back to wrapped injection line.
	cmdShell := []string{`C:\Windows\System32\cmd.exe`, "/K"}
	cmdSpawn, cmdInject := BuildInteractiveShellCLICommand(cmdShell, `agy --model gemini-helium-high`, "tangbao-shell-789")
	if !reflect.DeepEqual(cmdSpawn, cmdShell) || !strings.Contains(cmdInject, "title tangbao-shell-789") {
		t.Fatalf("unexpected CMD fallback: spawn=%#v inject=%q", cmdSpawn, cmdInject)
	}

	// Real Windows PowerShell roundtrip: verify zero CLIXML stderr and clean interactive survival after CLI exits.
	if runtime.GOOS == "windows" {
		if psExe, err := exec.LookPath("powershell.exe"); err == nil {
			cliLine := FormatShellCommandLine(ShellPowerShell, "Write-Output", []string{"CLEAN_PS_LAUNCH_OK 中文"})
			spawnCmd, injectLine := BuildInteractiveShellCLICommand([]string{psExe, "-NoLogo"}, cliLine, "tangbao-shell-rt")
			if injectLine != "" {
				t.Fatalf("expected empty injectLine, got %q", injectLine)
			}
			cmd := exec.Command(spawnCmd[0], spawnCmd[1:]...)
			cmd.Stdin = strings.NewReader("Write-Output STILL_INTERACTIVE_OK\r\nexit\r\n")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("PowerShell -NoExit -Command failed: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
			}
			if strings.Contains(stderr.String(), "CLIXML") {
				t.Fatalf("unexpected CLIXML stderr leakage: %q", stderr.String())
			}
			if !strings.Contains(stdout.String(), "CLEAN_PS_LAUNCH_OK 中文") || !strings.Contains(stdout.String(), "STILL_INTERACTIVE_OK") {
				t.Fatalf("unexpected PowerShell roundtrip output:\nstdout=%s\nstderr=%s", stdout.String(), stderr.String())
			}
			if strings.Contains(stdout.String(), "tangbao-shell-rt") || strings.Contains(stdout.String(), "try {") {
				t.Fatalf("internal shell wrapper leaked into stdout:\n%s", stdout.String())
			}
		}
	}
}
