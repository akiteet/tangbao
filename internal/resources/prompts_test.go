package resources

import (
	"strings"
	"testing"
)

func TestComposeCompanionPromptWithToolsUsesCompanionIdentity(t *testing.T) {
	got := ComposeCompanionPromptWithTools(
		"Dario",
		"dario",
		"全局规则：保持简洁",
		"",
		[]string{"read", "bash"},
		CodeResourceSet{Cwd: `C:\Users\test\companions\dario\workspace`},
	)
	if !strings.Contains(got, "你是「Dario」") {
		t.Fatalf("expected Dario identity in prompt, got:\n%s", got)
	}
	if strings.Contains(got, "糖码") || strings.Contains(got, "Sweet Code") {
		t.Fatalf("Companion prompt must not inject Sweet Code identity:\n%s", got)
	}
	if !strings.Contains(got, "## 全局指令（AGENT.md）\n全局规则：保持简洁") {
		t.Fatalf("expected global instructions in prompt, got:\n%s", got)
	}
	if !strings.Contains(got, "## 工具工作目录（内部使用，勿在日常寒暄中主动念出）") {
		t.Fatalf("expected internalized CWD header in Companion prompt, got:\n%s", got)
	}
	if !strings.Contains(got, "## 可用工具\nread, bash") {
		t.Fatalf("expected tools section in prompt, got:\n%s", got)
	}
}

func TestComposeCompanionPromptWithToolsFallsBackToSlugThenDefault(t *testing.T) {
	slugOnly := ComposeCompanionPromptWithTools("  ", "worker-one", "", "", []string{"read"})
	if !strings.Contains(slugOnly, "你是「worker-one」") {
		t.Fatalf("expected slug fallback, got:\n%s", slugOnly)
	}
	empty := ComposeCompanionPromptWithTools("", "", "", "", nil)
	if !strings.Contains(empty, "你是「糖包」") {
		t.Fatalf("expected default name fallback, got:\n%s", empty)
	}
}

func TestBotADEPromptsReflectSessionHierarchyAndNoStaleClaims(t *testing.T) {
	companion := ComposeCompanionPromptWithTools("糖包", "tangbao", "", "", []string{"ade_overview", "ade_send"})
	for _, tc := range []struct {
		name   string
		prompt string
	}{
		{"ChatBasePrompt", ChatBasePrompt},
		{"ComposeCompanionPromptWithTools", companion},
	} {
		if !strings.Contains(tc.prompt, "项目（Project）→ 工作区（Workspace/Task）→ 会话（Session，含 Chat / CLI / Shell）") {
			t.Errorf("%s missing updated Project->Workspace->Session hierarchy:\n%s", tc.name, tc.prompt)
		}
		for _, stale := range []string{"创建工作树", "MCP", "TUI"} {
			if strings.Contains(tc.prompt, stale) {
				t.Errorf("%s contains stale reference %q:\n%s", tc.name, stale, tc.prompt)
			}
		}
	}
}
