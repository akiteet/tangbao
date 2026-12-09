package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitStatusAndDiff(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	run("init")
	run("config", "user.email", "test@example.invalid")
	run("config", "user.name", "Test")
	file := filepath.Join(root, "tracked.txt")
	if err := os.WriteFile(file, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked.txt")
	run("commit", "-m", "initial")
	if err := os.WriteFile(file, []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	entries, err := (GitService{}).Status(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("expected modified file in git status")
	}
	valid := false
	for _, e := range entries {
		if e.Path == "tracked.txt" && strings.ContainsAny(e.Status, "MADRCU?!") {
			valid = true
		}
	}
	if !valid {
		t.Fatalf("no valid status entry: %#v", entries)
	}
	diff, err := (GitService{}).Diff(root, "tracked.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "---") || !strings.Contains(diff, "+++") {
		t.Fatalf("expected unified diff headers: %q", diff)
	}
	if err := os.WriteFile(file, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	entries, err = (GitService{}).Status(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Path == "tracked.txt" {
			t.Fatal("test modification was not reverted")
		}
	}
	_ = bytes.MinRead
}

func TestGitUntrackedDiffPreservesIndex(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "unborn"
		if committed {
			name = "committed-subdirectory"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			run := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			write := func(path, content string) {
				t.Helper()
				full := filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			run("init")
			run("config", "user.email", "test@example.invalid")
			run("config", "user.name", "Test")
			run("config", "core.autocrlf", "false")
			write("src/tracked.txt", "baseline\n")
			run("add", "src/tracked.txt")
			if committed {
				run("commit", "-m", "initial")
			}
			write("src/staged.txt", "staged addition\n")
			run("add", "src/staged.txt")
			write("src/tracked.txt", "worktree change\n")
			write("src/new file.txt", "new content\n")
			write("src/no-newline.txt", "unterminated")
			write("src/empty.txt", "")
			write("src/binary.dat", "\x00\x01\x02")
			write("src/[literal].txt", "literal filename\n")
			write("src/.gitignore", "ignored.txt\n")
			write("src/ignored.txt", "must not appear\n")
			before, err := os.ReadFile(filepath.Join(root, ".git", "index"))
			if err != nil {
				t.Fatal(err)
			}
			cwd := root
			if committed {
				cwd = filepath.Join(root, "src")
			}
			diff, err := (GitService{}).Diff(cwd, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, expected := range []string{"+worktree change", "+staged addition", "+new content", "+unterminated", "\\ No newline at end of file", "empty.txt", "Binary files", "+literal filename"} {
				if !strings.Contains(diff, expected) {
					t.Errorf("missing %q in diff:\n%s", expected, diff)
				}
			}
			if strings.Contains(diff, "must not appear") || strings.Count(diff, "+new content") != 1 {
				t.Errorf("ignored or duplicate additions in diff:\n%s", diff)
			}
			single, err := (GitService{}).Diff(root, "src/new file.txt")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(single, "+new content") || strings.Contains(single, "+worktree change") || strings.Contains(single, "+literal filename") {
				t.Errorf("single-file diff included wrong paths:\n%s", single)
			}
			after, err := os.ReadFile(filepath.Join(root, ".git", "index"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("diff changed the real Git index")
			}
		})
	}
}
