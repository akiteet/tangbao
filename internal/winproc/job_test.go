package winproc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRunInProcessTreeNormalExit(t *testing.T) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/C", "echo ok")
	} else {
		cmd = exec.Command("sh", "-c", "echo ok")
	}
	if err := RunInProcessTree(context.Background(), cmd); err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
}

func TestRunInProcessTreeCancelKillsParentAndGrandchild(t *testing.T) {
	tmpDir := t.TempDir()
	pidFile := filepath.Join(tmpDir, "child.pid")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		// Parent powershell spawns a detached child powershell sleeping 60s,
		// writes the child PID to pidFile, and waits.
		script := "$p = Start-Process -FilePath powershell -ArgumentList '-NoProfile','-Command','Start-Sleep -Seconds 60' -PassThru -WindowStyle Hidden; " +
			"Set-Content -Path '" + pidFile + "' -Value $p.Id -NoNewline; " +
			"Start-Sleep -Seconds 60"
		cmd = exec.Command("powershell", "-NoProfile", "-Command", script)
	} else {
		script := "sleep 60 & echo $! > '" + pidFile + "'; wait"
		cmd = exec.Command("sh", "-c", script)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunInProcessTree(ctx, cmd)
	}()

	// Wait for the child PID file to be written.
	var childPID int
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(pidFile)
		if err == nil {
			if id, parseErr := strconv.Atoi(strings.TrimSpace(string(data))); parseErr == nil && id > 0 {
				childPID = id
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if childPID == 0 {
		cancel()
		t.Fatalf("child PID was not written within timeout")
	}
	parentPID := 0
	if cmd.Process != nil {
		parentPID = cmd.Process.Pid
	}
	if runtime.GOOS == "windows" && !processAlive(childPID) {
		cancel()
		t.Fatalf("expected child process %d to be alive before cancel", childPID)
	}

	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("RunInProcessTree did not return promptly after cancel")
	}

	// Verify both parent and child processes are terminated.
	if runtime.GOOS == "windows" {
		waitDead := time.Now().Add(5 * time.Second)
		for time.Now().Before(waitDead) {
			if !processAlive(childPID) && (parentPID == 0 || !processAlive(parentPID)) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("lingering process detected after cancel: parent(%d) alive=%v, child(%d) alive=%v",
			parentPID, processAlive(parentPID), childPID, processAlive(childPID))
	}
}

func TestShellCommandQuotedPathAndQuotedArgs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific cmd.exe /S /C quoting test")
	}
	spacedDir := filepath.Join(t.TempDir(), "Program Files Test")
	if err := os.MkdirAll(spacedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(spacedDir, "echo tool.cmd")
	scriptBody := "@echo off\r\necho ARG1=%~1 ARG2=%~2\r\n"
	if err := os.WriteFile(scriptPath, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	command := `"` + scriptPath + `" "hello world" "foo bar"`
	cmd := ShellCommand(command)
	Hide(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ShellCommand(%q) failed: %v (output=%q)", command, err, string(out))
	}
	got := strings.TrimSpace(string(out))
	want := "ARG1=hello world ARG2=foo bar"
	if got != want {
		t.Fatalf("ShellCommand output = %q, want %q", got, want)
	}
}
