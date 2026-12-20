package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitDiffToolRejectsPathspecAndFlagInjection(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@example.invalid")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(root, "-dash.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "--", "-dash.txt")
	run("commit", "-m", "init")
	if err := os.WriteFile(filepath.Join(root, "-dash.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, badInput := range []string{
		`{"path":":(glob)*.txt"}`,
		`{"path":":(exclude)-dash.txt"}`,
		`{"path":"-U99"}`,
		`{"path":"../escape.txt"}`,
		`{"path":"/etc/passwd"}`,
	} {
		out, err := goToolRun(t, reg, "git_diff", badInput)
		if err != nil {
			t.Fatalf("unexpected Go error (expected tool error string): %v", err)
		}
		if !strings.HasPrefix(out, "Error:") {
			t.Fatalf("git_diff(%s) = %q, expected Error: prefix", badInput, out)
		}
	}

	okOut, err := goToolRun(t, reg, "git_diff", `{"path":"./-dash.txt"}`)
	if err != nil {
		t.Fatalf("git_diff(./-dash.txt) failed: %v", err)
	}
	if !strings.Contains(okOut, "+two") {
		t.Fatalf("git_diff(./-dash.txt) unexpected output: %q", okOut)
	}
}
