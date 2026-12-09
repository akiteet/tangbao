package acphost

import (
	"os"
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
			name:     "opencode never invents --effort flag",
			eng:      EngineInfo{ID: "opencode", TUICommand: "opencode"},
			opts:     CLILaunchOptions{Model: "openai/gpt-5", Effort: "high", Prompt: "refactor"},
			wantCmd:  "opencode",
			wantArgs: []string{"--model", "openai/gpt-5", "--prompt", "refactor"},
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
		"gemini", "gemini-cli",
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
			name:     "opencode resume latest uses --continue and drops --prompt",
			eng:      EngineInfo{ID: "opencode", TUICommand: "opencode"},
			opts:     CLILaunchOptions{Model: "openai/gpt-5", Prompt: "refactor", Resume: true},
			wantCmd:  "opencode",
			wantArgs: []string{"--continue", "--model", "openai/gpt-5"},
		},
		{
			name:     "opencode resume specific session uses --session <id>",
			eng:      EngineInfo{ID: "opencode", TUICommand: "opencode"},
			opts:     CLILaunchOptions{Resume: true, SessionID: "ses_4f2a1c"},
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
			name:     "gemini resume latest uses --resume latest and drops -i",
			eng:      EngineInfo{ID: "gemini", TUICommand: "gemini"},
			opts:     CLILaunchOptions{Model: "gemini-2.5-pro", Prompt: "explain", Resume: true},
			wantCmd:  "gemini",
			wantArgs: []string{"--resume", "latest", "--model", "gemini-2.5-pro"},
		},
		{
			name:     "gemini resume specific session uses --resume <id>",
			eng:      EngineInfo{ID: "gemini", TUICommand: "gemini"},
			opts:     CLILaunchOptions{Resume: true, SessionID: "5"},
			wantCmd:  "gemini",
			wantArgs: []string{"--resume", "5"},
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
