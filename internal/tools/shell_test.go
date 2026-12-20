package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"tangbao/internal/terminal"
	"testing"
	"time"
)

func TestBashShellArgsDispatch(t *testing.T) {
	if got := bashShellArgs("/bin/sh", "echo hi"); !reflect.DeepEqual(got, []string{"-c", "echo hi"}) {
		t.Fatalf("/bin/sh args = %#v", got)
	}
	if got := bashShellArgs("/usr/bin/zsh", "echo hi"); !reflect.DeepEqual(got, []string{"-c", "echo hi"}) {
		t.Fatalf("/usr/bin/zsh args = %#v", got)
	}
	if got := bashShellArgs(`C:\Windows\System32\cmd.exe`, "echo hi"); !reflect.DeepEqual(got, []string{"/d", "/s", "/c", "echo hi"}) {
		t.Fatalf("cmd.exe args = %#v", got)
	}
	if got := bashShellArgs(`C:\Windows\System32\wsl.exe`, "echo hi"); !reflect.DeepEqual(got, []string{"--", "sh", "-lc", "echo hi"}) {
		t.Fatalf("wsl.exe args = %#v", got)
	}
	if got := bashShellArgs(`C:\Tools\nu.exe`, "echo hi"); !reflect.DeepEqual(got, []string{"-c", "echo hi"}) {
		t.Fatalf("nu.exe args = %#v", got)
	}
	if got := bashShellArgs("/usr/bin/fish", "echo hi"); !reflect.DeepEqual(got, []string{"-c", "echo hi"}) {
		t.Fatalf("fish args = %#v", got)
	}
	if got := bashShellArgs(`C:\Program Files\PowerShell\7\pwsh.exe`, "echo ok # comment"); len(got) != 5 || got[0] != "-NoLogo" || got[3] != "-Command" || !strings.Contains(got[4], "& {\necho ok # comment\n};") {
		t.Fatalf("pwsh args = %#v", got)
	}
}

func TestBashToolHonorsDefaultShellAndFallsBackSafely(t *testing.T) {
	origPref := terminal.DefaultShellPreference()
	t.Cleanup(func() { terminal.SetDefaultShellPreference(origPref) })

	// Configure a nonexistent custom shell: bashTool must safely fall back
	// to a verified system shell rather than failing execution.
	terminal.SetDefaultShellPreference(filepath.Join(t.TempDir(), "missing-shell.exe"))
	ctx := WithToolState(context.Background(), &TurnToolState{PermissionMode: func() string { return "bypassPermissions" }})
	tool := bashTool{goToolRoot{root: t.TempDir(), approval: &ApprovalService{}}}
	out, err := tool.Run(ctx, json.RawMessage(`{"command":"echo FALLBACK_OK"}`))
	if err != nil {
		t.Fatalf("bash tool failed on invalid default shell instead of falling back: %v", err)
	}
	if !strings.Contains(out, "FALLBACK_OK") || !strings.Contains(out, "Exit code: 0") {
		t.Fatalf("unexpected fallback output: %q", out)
	}

	if runtime.GOOS == "windows" {
		// Switch runtime default terminal to cmd and verify immediate effect.
		terminal.SetDefaultShellPreference("cmd")
		out, err = tool.Run(ctx, json.RawMessage(`{"command":"echo CMD_OK"}`))
		if err != nil {
			t.Fatalf("bash tool with cmd default failed: %v", err)
		}
		if !strings.Contains(out, "CMD_OK") || !strings.Contains(out, "Exit code: 0") {
			t.Fatalf("unexpected cmd output: %q", out)
		}
	}
}

func TestBashTrailingHashComment(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("PowerShell trailing comment test runs on Windows")
	}
	shell, _, err := resolveTerminalShell()
	if err != nil || strings.EqualFold(filepath.Base(shell), "cmd.exe") {
		t.Skip("PowerShell unavailable")
	}
	svc, _ := autoResolve(t, "approve")
	tool := bashTool{goToolRoot{root: t.TempDir(), approval: svc}}
	out, err := tool.Run(context.Background(), json.RawMessage(`{"command":"Write-Output 'HASH_OK' # trailing comment without newline"}`))
	if err != nil {
		t.Fatalf("bash failed: %v", err)
	}
	if !strings.Contains(out, "HASH_OK") || !strings.Contains(out, "Exit code: 0") {
		t.Fatalf("unexpected output for trailing comment: %q", out)
	}
}

func TestBashLogCleanupRunsOnceOnFirstRunNotInit(t *testing.T) {
	// Reset sync.Once for deterministic verification that Run triggers cleanup once.
	origOnce := cleanBashLogsOnce
	cleanBashLogsOnce = new(sync.Once)
	t.Cleanup(func() { cleanBashLogsOnce = origOnce })

	staleFile, err := os.CreateTemp("", "tangma-bash-*.log")
	if err != nil {
		t.Fatal(err)
	}
	stalePath := staleFile.Name()
	staleFile.Close()
	t.Cleanup(func() { _ = os.Remove(stalePath) })

	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stalePath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	ctx := WithToolState(context.Background(), &TurnToolState{PermissionMode: func() string { return "bypassPermissions" }})
	tool := bashTool{goToolRoot{root: t.TempDir(), approval: &ApprovalService{}}}
	if _, err := tool.Run(ctx, json.RawMessage(`{"command":"echo cleanup-check"}`)); err != nil {
		t.Fatalf("bash Run failed: %v", err)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expected stale bash log %s to be cleaned on first Run, stat err=%v", stalePath, err)
	}
}
