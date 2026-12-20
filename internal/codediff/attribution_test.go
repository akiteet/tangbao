package codediff

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestScanPlainDirSkipsUnreadableEntriesAndEnforcesCaps(t *testing.T) {
	ctx := context.Background()

	t.Run("skips unreadable file without aborting walk", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "good.txt"), "hello\n")
		badPath := filepath.Join(dir, "locked.txt")
		writeFile(t, badPath, "secret\n")

		if runtime.GOOS == "windows" {
			// Deny read access via icacls so WalkDir/ReadFile hits an access error.
			user := os.Getenv("USERNAME")
			if user == "" {
				t.Skip("USERNAME env not set")
			}
			out, err := exec.Command("icacls", badPath, "/deny", user+":R").CombinedOutput()
			if err != nil {
				t.Skipf("icacls deny failed: %v\n%s", err, string(out))
			}
			t.Cleanup(func() {
				_, _ = exec.Command("icacls", badPath, "/remove:d", user).CombinedOutput()
			})
		} else {
			if err := os.Chmod(badPath, 0o000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(badPath, 0o644) })
			if _, err := os.ReadFile(badPath); err == nil {
				t.Skip("running as root; chmod 000 still readable")
			}
		}

		files, stats, err := scanPlainDirWithLimits(ctx, dir, plainDiffMaxFiles, plainDiffMaxTotalBytes)
		if err != nil {
			t.Fatalf("scanPlainDirWithLimits should not abort on unreadable file: %v", err)
		}
		if _, ok := files["good.txt"]; !ok {
			t.Fatalf("expected good.txt to be scanned, got %+v", files)
		}
		if _, ok := files["locked.txt"]; ok {
			t.Fatalf("expected unreadable locked.txt to be skipped, got %+v", files["locked.txt"])
		}
		if stats.Skipped < 1 {
			t.Fatalf("expected stats.Skipped >= 1, got %+v", stats)
		}
	})

	t.Run("skips unreadable directory without aborting walk", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "a_ok.txt"), "ok\n")
		badDir := filepath.Join(dir, "b_denied")
		writeFile(t, filepath.Join(badDir, "nested.txt"), "hidden\n")

		if runtime.GOOS == "windows" {
			user := os.Getenv("USERNAME")
			if user == "" {
				t.Skip("USERNAME env not set")
			}
			out, err := exec.Command("icacls", badDir, "/deny", user+":(OI)(CI)R").CombinedOutput()
			if err != nil {
				t.Skipf("icacls deny dir failed: %v\n%s", err, string(out))
			}
			t.Cleanup(func() {
				_, _ = exec.Command("icacls", badDir, "/remove:d", user).CombinedOutput()
			})
		} else {
			if err := os.Chmod(badDir, 0o000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(badDir, 0o755) })
			if _, err := os.ReadDir(badDir); err == nil {
				t.Skip("running as root; chmod 000 dir still readable")
			}
		}

		files, stats, err := scanPlainDirWithLimits(ctx, dir, plainDiffMaxFiles, plainDiffMaxTotalBytes)
		if err != nil {
			t.Fatalf("scanPlainDirWithLimits should not abort on unreadable dir: %v", err)
		}
		if _, ok := files["a_ok.txt"]; !ok {
			t.Fatalf("expected a_ok.txt in files, got %+v", files)
		}
		if stats.Skipped < 1 {
			t.Fatalf("expected stats.Skipped >= 1, got %+v", stats)
		}
	})

	t.Run("enforces max files cap", func(t *testing.T) {
		dir := t.TempDir()
		for i := 0; i < 12; i++ {
			writeFile(t, filepath.Join(dir, fmt.Sprintf("f%02d.txt", i)), "x")
		}
		files, stats, err := scanPlainDirWithLimits(ctx, dir, 5, plainDiffMaxTotalBytes)
		if err != nil {
			t.Fatalf("scanPlainDirWithLimits: %v", err)
		}
		if len(files) != 5 || !stats.Truncated {
			t.Fatalf("expected len=5 and Truncated=true, got len=%d stats=%+v", len(files), stats)
		}
	})

	t.Run("enforces aggregate byte cap", func(t *testing.T) {
		dir := t.TempDir()
		chunk := strings.Repeat("a", 1024)
		for i := 0; i < 10; i++ {
			writeFile(t, filepath.Join(dir, fmt.Sprintf("b%02d.txt", i)), chunk)
		}
		files, stats, err := scanPlainDirWithLimits(ctx, dir, plainDiffMaxFiles, 3500)
		if err != nil {
			t.Fatalf("scanPlainDirWithLimits: %v", err)
		}
		if len(files) != 3 || !stats.Truncated || stats.TotalBytes > 3500 {
			t.Fatalf("expected len=3, Truncated=true, TotalBytes<=3500; got len=%d stats=%+v", len(files), stats)
		}
	})
}

func TestGitExecForcesCLocale(t *testing.T) {
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	t.Setenv("LANG", "zh_CN.UTF-8")
	t.Setenv("LANGUAGE", "zh_CN:zh")

	repo := initRepo(t)
	// Running git status on a clean repo via gitExec must succeed with C locale.
	out, err := gitExec(context.Background(), repo, "status", "--porcelain=v1")
	if err != nil {
		t.Fatalf("gitExec: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected empty status, got %q", string(out))
	}
}
