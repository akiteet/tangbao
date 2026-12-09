package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/codeipc"
)

func TestDaemonLifecycleProviderSnapshotAndGracefulRelease(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	// Seed an orphaned 'running' verification run before daemon starts to prove
	// crash recovery marks it 'interrupted' without replaying.
	seedDB, err := codedb.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	proj, err := seedDB.UpsertProject(ctx, codedb.Project{RootPath: t.TempDir(), Name: "seed"})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := seedDB.CreateWorkspace(ctx, codedb.Workspace{
		ProjectID: proj.ID,
		Cwd:       proj.RootPath,
		Kind:      codedb.WorkspaceKindPlainDir,
		Ownership: codedb.WorkspaceOwnershipUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := seedDB.CreateTask(ctx, codedb.Task{
		ProjectID:   proj.ID,
		WorkspaceID: ws.ID,
		Title:       "Orphaned",
	})
	if err != nil {
		t.Fatal(err)
	}
	orphanedRun, err := seedDB.CreateVerificationRun(ctx, codedb.VerificationRun{
		TaskID:      task.ID,
		WorkspaceID: ws.ID,
		Command:     "go test ./...",
		Cwd:         ws.Cwd,
		Status:      codedb.VerificationRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := seedDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Write a one-way provider snapshot JSON file.
	snapPath := filepath.Join(dataDir, "providers.snapshot.json")
	if err := os.WriteFile(snapPath, []byte(`{"updatedAt":1700000000000,"providers":[{"id":"openai"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	pipeName := filepath.Join(t.TempDir(), "tangbaod-test.sock")
	if runtime.GOOS == "windows" {
		pipeName = `\\.\pipe\tangbaod-daemon-test-` + codedb.GenerateID()
	}

	d := NewDaemon(DaemonConfig{
		DataDir:              dataDir,
		PipeName:             pipeName,
		ProviderSnapshotPath: snapPath,
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Daemon.Start: %v", err)
	}

	// Verify one-way provider snapshot was loaded.
	if snap := d.ProviderSnapshot(); snap.UpdatedAt != 1700000000000 {
		t.Fatalf("unexpected provider snapshot: %+v", snap)
	}

	// Connect over Named Pipe and verify Health + orphaned run recovery.
	client := codeipc.NewClient(pipeName)
	defer client.Close()

	health, err := client.Health(ctx)
	if err != nil || !health.Ready {
		t.Fatalf("Health = %+v, %v", health, err)
	}

	waitState, err := client.WaitRun(ctx, orphanedRun.ID)
	if err != nil || waitState.Status != string(codedb.VerificationInterrupted) {
		t.Fatalf("expected orphaned run to be recovered as interrupted, got %+v, %v", waitState, err)
	}

	// Verify RPC task creation over daemon pipe.
	created, err := client.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID: proj.ID,
		Title:     "Created via tangbaod",
	})
	if err != nil || created.Task.Title != "Created via tangbaod" {
		t.Fatalf("CreateTask via daemon = %+v, %v", created, err)
	}

	// Trigger graceful shutdown via IPC and verify code.db file handle is released
	// (critical for MigrateDataDir on Windows!).
	if err := client.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown RPC: %v", err)
	}
	d.Wait()
	if err := d.Stop(); err != nil {
		t.Fatalf("Daemon.Stop: %v", err)
	}

	dbFile := filepath.Join(dataDir, codedb.DefaultDBFilename)
	movedFile := filepath.Join(dataDir, "code.db.migrated")
	if err := os.Rename(dbFile, movedFile); err != nil {
		t.Fatalf("code.db handle was not released on graceful shutdown: %v", err)
	}
}
