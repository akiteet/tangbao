package codehost_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
)

func TestRunVerificationLogDirConfinement(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)
	projDir := t.TempDir()

	proj, err := svc.OpenProject(ctx, projDir)
	if err != nil {
		t.Fatal(err)
	}
	td, err := svc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "LogDir confinement task",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	outsideDir := t.TempDir()
	rejected := []string{
		"../outside-logs",
		filepath.Join("sub", "..", "..", "escape"),
		outsideDir,
		`\\evil-server\share\logs`,
		"//evil-server/share/logs",
	}
	if runtime.GOOS == "windows" {
		rejected = append(rejected, `C:\Windows\Temp\tangbao-evil`)
	} else {
		rejected = append(rejected, "/tmp/tangbao-evil-outside")
	}

	for _, bad := range rejected {
		if _, err := svc.RunVerification(ctx, codehost.RunVerificationReq{
			TaskID:  td.Task.ID,
			Command: "echo should-not-run",
			LogDir:  bad,
		}, nil); err == nil {
			t.Fatalf("RunVerification unexpectedly accepted unconfined LogDir %q", bad)
		}
	}

	// Relative LogDir inside workspace must succeed and place log inside workspace.
	runRel, err := svc.RunVerification(ctx, codehost.RunVerificationReq{
		TaskID:  td.Task.ID,
		Command: "echo verify-confined-ok",
		LogDir:  filepath.Join("verify-logs", "sub"),
	}, nil)
	if err != nil {
		t.Fatalf("RunVerification relative confined LogDir failed: %v", err)
	}
	if !strings.HasPrefix(filepath.Clean(runRel.LogPath), filepath.Clean(td.Workspace.Cwd)) {
		t.Fatalf("relative LogPath = %q, expected under workspace %q", runRel.LogPath, td.Workspace.Cwd)
	}
	if _, err := os.Stat(runRel.LogPath); err != nil {
		t.Fatalf("expected verification log at %q: %v", runRel.LogPath, err)
	}

	// Absolute LogDir inside workspace must also succeed.
	wsAbsLogs := filepath.Join(td.Workspace.Cwd, ".custom-verify-logs")
	runAbs, err := svc.RunVerification(ctx, codehost.RunVerificationReq{
		TaskID:  td.Task.ID,
		Command: "echo verify-abs-ok",
		LogDir:  wsAbsLogs,
	}, nil)
	if err != nil {
		t.Fatalf("RunVerification workspace-abs LogDir failed: %v", err)
	}
	if !strings.HasPrefix(filepath.Clean(runAbs.LogPath), filepath.Clean(wsAbsLogs)) {
		t.Fatalf("abs LogPath = %q, expected under %q", runAbs.LogPath, wsAbsLogs)
	}
}
