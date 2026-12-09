package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	promptresources "tangbao/internal/resources"
)

// resources_test.go still uses the default-tool prompt helper.
var composeCodePrompt = promptresources.ComposeCodePrompt

func TestPromptComposition(t *testing.T) {
	if got := composeChatPrompt(" \n"); got != chatBasePrompt {
		t.Fatalf("empty chat style changed base: %q", got)
	}
	if got := composeChatPrompt(" 自定义提示词 "); got != " 自定义提示词 " || strings.Contains(got, "filename") {
		t.Fatalf("chat override was not a complete replacement: %q", got)
	}
	if got := composeCodePromptWithTools(" ", "\n", nil); got != codeBasePrompt {
		t.Fatalf("empty instructions changed base: %q", got)
	}
	want := codeBasePrompt + "\n\n## 全局指令（AGENT.md）\n全局规则\n\n## 项目指令（AGENT.md）\n项目规则\n"
	if got := composeCodePromptWithTools("全局规则", "项目规则\n", nil); got != want {
		t.Fatalf("code composition = %q, want %q", got, want)
	}
	if got := composeCodePromptWithTools("", "项目规则", nil); got != codeBasePrompt+"\n\n## 项目指令（AGENT.md）\n项目规则" {
		t.Fatalf("project-only composition = %q", got)
	}
}

func TestProjectInstructions(t *testing.T) {
	root := t.TempDir()
	if got, err := readProjectInstructions(filepath.Join(root, "missing")); err != nil || got != "" {
		t.Fatalf("missing directory: %q, %v", got, err)
	}
	contents := strings.Repeat("项目指令\n", 10000)
	if err := os.WriteFile(filepath.Join(root, "AGENT.md"), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readProjectInstructions(root)
	if err != nil || got != contents {
		t.Fatalf("project instructions not read in full: %v", err)
	}
	if prompt := composeCodePromptWithTools("全局", got, nil); !strings.HasSuffix(prompt, contents) || !strings.Contains(prompt, "## 全局指令（AGENT.md）\n全局") {
		t.Fatal("global and project instructions not merged")
	}
}

func TestGlobalAgentMD(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "state")
	s := &StateService{dir: dir}
	info, err := s.ReadGlobalAgentMD()
	if err != nil || info.Exists || info.Path != filepath.Join(dir, "AGENT.md") || info.Content != "" { t.Fatalf("missing file: %#v, %v", info, err) }
	if err := s.SaveGlobalAgentMD("全局指令\n"); err != nil { t.Fatal(err) }
	info, err = s.ReadGlobalAgentMD()
	if err != nil || !info.Exists || info.Content != "全局指令\n" { t.Fatalf("saved file: %#v, %v", info, err) }
}

