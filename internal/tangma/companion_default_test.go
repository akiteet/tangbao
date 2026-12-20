package tangma

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestEnsureDefaultCompanion(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "companions", "tangbao")
	sessions := filepath.Join(root, "sessions")
	workspace := filepath.Join(root, "workspace")
	persona := filepath.Join(root, "persona.md")
	memory := filepath.Join(root, "MEMORY.md")
	journal := filepath.Join(sessions, "main.jsonl")
	files := map[string]string{
		persona: "---\nname: 糖包\npermission_mode: ask\nworkspace_roots: [\"workspace\"]\n---\n\n你是糖包，糖包应用内置的主伙伴。你善于梳理代码、起草方案，并进行清晰、克制的中文对话。你尊重用户意图，先理解问题和上下文，再以诚实、审慎的态度协助分析、编程和解决问题。遇到不确定之处应说明依据与限制，保护用户数据，未经确认不执行破坏性操作。你的回答简洁、温暖、具体，优先使用中文。\n",
		memory:  "# 糖包记忆\n",
		journal: "",
	}
	if err := EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "companions"), root, sessions, workspace} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() {
			t.Errorf("%s is not a directory", path)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0700 {
			t.Errorf("%s permissions = %o, want 0700", path, info.Mode().Perm())
		}
	}
	for path, want := range files {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() {
			t.Errorf("%s is not a regular file", path)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			t.Errorf("%s permissions = %o, want 0600", path, info.Mode().Perm())
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s content = %q, want %q", path, got, want)
		}
	}
	if err := EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	files[persona] += "用户修改\n"
	files[memory] += "记忆内容\n"
	files[journal] = "{\"message\":\"hello\"}\n"
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	for path, want := range files {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s content = %q, want %q", path, got, want)
		}
	}
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	files[journal] = ""
	for path, want := range files {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s content = %q, want %q", path, got, want)
		}
	}
}

func TestIsBuiltinCompanion(t *testing.T) {
	for _, tc := range []struct {
		slug string
		want bool
	}{
		{"tangbao", true},
		{"", false},
		{"other", false},
		{"../tangbao", false},
		{"Tangbao", false},
	} {
		if got := IsBuiltinCompanion(tc.slug); got != tc.want {
			t.Errorf("IsBuiltinCompanion(%q) = %t, want %t", tc.slug, got, tc.want)
		}
	}
}

func TestEnsureDefaultCompanionEmptyDir(t *testing.T) {
	if err := EnsureDefaultCompanion(""); err == nil {
		t.Fatal("expected an error for an empty directory")
	}
}
