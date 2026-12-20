package codeverify

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tangbao/internal/git"
)

func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustRunGit(t, dir, "init")
	mustRunGit(t, dir, "config", "user.email", "test@example.com")
	mustRunGit(t, dir, "config", "user.name", "Test User")
	writeText(t, filepath.Join(dir, "app.txt"), "v1\n")
	mustRunGit(t, dir, "add", ".")
	mustRunGit(t, dir, "commit", "-m", "init")
	return dir
}

func mustRunGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}
}

func writeText(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestRunGitPassFailAndStaleDetection(t *testing.T) {
	ctx := context.Background()
	repo := initGitRepo(t)
	logDir := t.TempDir()

	var mu sync.Mutex
	var streamed strings.Builder
	res, err := Run(ctx, RunRequest{
		RunID:       "verify-pass-1",
		TaskID:      "task-1",
		WorkspaceID: "ws-1",
		Command:     "echo hello-verify",
		Cwd:         repo,
		LogDir:      logDir,
	}, func(chunk string) {
		mu.Lock()
		streamed.WriteString(chunk)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("Run pass: %v", err)
	}
	if res.Status != StatusPassed || res.ExitCode != 0 {
		t.Fatalf("expected passed/0, got %s/%d", res.Status, res.ExitCode)
	}
	if res.CodeChangedDuringRun {
		t.Fatalf("expected CodeChangedDuringRun=false")
	}
	if !res.StartFingerprint.IsGit || !res.EndFingerprint.IsGit {
		t.Fatalf("expected Git fingerprints")
	}
	if !strings.Contains(streamed.String(), "hello-verify") {
		t.Fatalf("expected streamed output to contain hello-verify, got %q", streamed.String())
	}
	logBytes, err := os.ReadFile(res.LogPath)
	if err != nil || !strings.Contains(string(logBytes), "hello-verify") {
		t.Fatalf("log file mismatch: err=%v content=%q", err, string(logBytes))
	}

	// Before any edit, result is not stale.
	stale, _, err := IsResultStale(ctx, repo, res.EndFingerprint)
	if err != nil || stale {
		t.Fatalf("expected stale=false before edit, got stale=%v err=%v", stale, err)
	}

	// Edit a file after passing -> must become stale.
	writeText(t, filepath.Join(repo, "app.txt"), "v2-modified\n")
	stale, _, err = IsResultStale(ctx, repo, res.EndFingerprint)
	if err != nil || !stale {
		t.Fatalf("expected stale=true after edit, got stale=%v err=%v", stale, err)
	}

	// Failing command.
	failCmd := "echo boom-err && exit 3"
	if runtime.GOOS != "windows" {
		failCmd = "echo boom-err; exit 3"
	}
	failRes, err := Run(ctx, RunRequest{
		RunID:   "verify-fail-1",
		Command: failCmd,
		Cwd:     repo,
		LogDir:  logDir,
	}, nil)
	if err != nil {
		t.Fatalf("Run fail: %v", err)
	}
	if failRes.Status != StatusFailed || failRes.ExitCode != 3 {
		t.Fatalf("expected failed/3, got %s/%d", failRes.Status, failRes.ExitCode)
	}
}

func TestRunDetectsCodeChangedDuringRun(t *testing.T) {
	ctx := context.Background()
	repo := initGitRepo(t)
	logDir := t.TempDir()

	cmdStr := "echo changed > app.txt"
	res, err := Run(ctx, RunRequest{
		RunID:   "verify-mid-edit",
		Command: cmdStr,
		Cwd:     repo,
		LogDir:  logDir,
	}, nil)
	if err != nil {
		t.Fatalf("Run mid-edit: %v", err)
	}
	if res.Status != StatusPassed {
		t.Fatalf("expected passed, got %s", res.Status)
	}
	if !res.CodeChangedDuringRun {
		t.Fatalf("expected CodeChangedDuringRun=true when file modified during run")
	}
}

func TestRunCancelTerminatesChildProcessTree(t *testing.T) {
	repo := initGitRepo(t)
	logDir := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var cmdStr string
	if runtime.GOOS == "windows" {
		cmdStr = fmt.Sprintf(
			`powershell -NoProfile -Command "$p = Start-Process -FilePath powershell -ArgumentList '-NoProfile','-Command','Start-Sleep -Seconds 60' -PassThru -WindowStyle Hidden; Set-Content -Path '%s' -Value $p.Id -NoNewline; Start-Sleep -Seconds 60"`,
			pidFile,
		)
	} else {
		cmdStr = fmt.Sprintf("sleep 60 & echo $! > '%s'; wait", pidFile)
	}

	type outcome struct {
		res RunResult
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		r, err := Run(ctx, RunRequest{
			RunID:   "verify-cancel-1",
			Command: cmdStr,
			Cwd:     repo,
			LogDir:  logDir,
		}, nil)
		ch <- outcome{r, err}
	}()

	var childPID int
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(pidFile); err == nil {
			if id, parseErr := strconv.Atoi(strings.TrimSpace(string(data))); parseErr == nil && id > 0 {
				childPID = id
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if childPID == 0 {
		cancel()
		t.Fatalf("child PID was not written in time")
	}

	cancel()

	select {
	case out := <-ch:
		if out.err != nil {
			t.Fatalf("Run cancel returned unexpected error: %v", out.err)
		}
		if out.res.Status != StatusCancelled {
			t.Fatalf("expected status=%q, got %q", StatusCancelled, out.res.Status)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("Run did not finish promptly after cancel")
	}

	if runtime.GOOS == "windows" {
		// Verify child process is no longer running via tasklist.
		checkDeadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(checkDeadline) {
			out, _ := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", childPID), "/NH").CombinedOutput()
			if !strings.Contains(string(out), strconv.Itoa(childPID)) {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("grandchild PID %d still alive after verification cancel", childPID)
	}
}

func TestRunDeadlineExceededMarkedInterrupted(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cmdStr := "powershell -NoProfile -Command \"Start-Sleep -Seconds 15\""
	if runtime.GOOS != "windows" {
		cmdStr = "sleep 15"
	}

	res, err := Run(ctx, RunRequest{
		RunID:   "verify-timeout-1",
		Command: cmdStr,
		Cwd:     dir,
		LogDir:  t.TempDir(),
	}, nil)
	if err != nil {
		t.Fatalf("Run timeout: %v", err)
	}
	if res.Status != StatusInterrupted {
		t.Fatalf("expected status=%q, got %q", StatusInterrupted, res.Status)
	}
}

func TestPlainNonGitDirectoryFingerprintAndTruncation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	writeText(t, filepath.Join(dir, "main.go"), "package main\n")

	res, err := Run(ctx, RunRequest{
		RunID:   "plain-pass-1",
		Command: "echo plain-ok",
		Cwd:     dir,
		LogDir:  t.TempDir(),
	}, nil)
	if err != nil {
		t.Fatalf("Run plain dir: %v", err)
	}
	if res.Status != StatusPassed || res.StartFingerprint.IsGit || !res.StartFingerprint.Complete {
		t.Fatalf("unexpected plain dir result: %+v", res)
	}

	// Modify file after pass -> stale.
	writeText(t, filepath.Join(dir, "main.go"), "package main // edited\n")
	stale, _, err := IsResultStale(ctx, dir, res.EndFingerprint)
	if err != nil || !stale {
		t.Fatalf("expected plain dir stale=true after edit, got stale=%v err=%v", stale, err)
	}

	// Create > 200 files to test truncation coverage note.
	manyDir := t.TempDir()
	for i := 0; i < 205; i++ {
		writeText(t, filepath.Join(manyDir, fmt.Sprintf("f-%03d.txt", i)), "x")
	}
	fp, err := CaptureFingerprint(ctx, manyDir)
	if err != nil {
		t.Fatalf("CaptureFingerprint truncated: %v", err)
	}
	if fp.IsGit || fp.Complete || fp.CoverageNote == "" {
		t.Fatalf("expected IsGit=false, Complete=false, CoverageNote!=empty; got %+v", fp)
	}
}

func TestBuildFixPromptQuote(t *testing.T) {
	res := RunResult{
		RunID:          "run-42",
		Command:        "go test ./...",
		Cwd:            `e:\tangbao`,
		Status:         StatusFailed,
		ExitCode:       1,
		EndFingerprint: git.CodeFingerprint{Summary: "git:abc123456789:def987654321"},
	}
	quote := BuildFixPromptQuote(res, "--- FAIL: TestFoo (0.01s)\n    foo_test.go:12: boom")
	for _, want := range []string{
		"run-42",
		"go test ./...",
		`e:\tangbao`,
		"1",
		"git:abc123456789:def987654321",
		"--- FAIL: TestFoo (0.01s)",
	} {
		if !strings.Contains(quote, want) {
			t.Fatalf("quote missing %q:\n%s", want, quote)
		}
	}
}

func TestNextVerificationRunIDUniqueness(t *testing.T) {
	fixed := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	const workers = 32
	const perWorker = 64
	ids := make(chan string, workers*perWorker)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				ids <- nextVerificationRunID(fixed)
			}
		}()
	}
	wg.Wait()
	close(ids)

	seen := make(map[string]struct{}, workers*perWorker)
	for id := range ids {
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate verification runID generated: %q", id)
		}
		seen[id] = struct{}{}
	}
	if len(seen) != workers*perWorker {
		t.Fatalf("got %d unique IDs, want %d", len(seen), workers*perWorker)
	}
}
