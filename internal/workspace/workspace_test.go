package workspace

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"tangbao/internal/files"
)

// restoreStamp rewrites path with content while keeping the size and sets the
// mtime back to the previous value, reproducing an edit that a size+mtime
// watcher cannot see.
func restoreStamp(t *testing.T, path string, previous time.Time, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, previous, previous); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(previous) {
		t.Fatalf("mtime restore failed: have %v want %v", info.ModTime(), previous)
	}
}

func TestWorkspaceDetectsSameSizeSameMtimeEdit(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	if err := os.WriteFile(path, []byte("alpha"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var workspace Service
	if err := workspace.Snapshot(root); err != nil {
		t.Fatal(err)
	}
	changes, err := workspace.Changes(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Fatalf("unchanged workspace reported changes: %#v", changes)
	}
	restoreStamp(t, path, info.ModTime(), "alphb")
	changes, err = workspace.Changes(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Path != "note.txt" || changes[0].Status != "modified" {
		t.Fatalf("same-size same-mtime edit missed: %#v", changes)
	}
}

func TestWorkspaceLargeFilesKeepSizeMtimeComparison(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "blob.bin")
	if err := os.WriteFile(path, make([]byte, workspaceHashLimit+1), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() <= workspaceHashLimit {
		t.Fatalf("fixture size %d does not exceed the hash limit", info.Size())
	}
	files, err := scanWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	file, ok := files["blob.bin"]
	if !ok {
		t.Fatalf("scan missed large file: %#v", files)
	}
	if file.hash != "" {
		t.Fatal("large file was fingerprinted; content must not be read")
	}
	var workspace Service
	if err := workspace.Snapshot(root); err != nil {
		t.Fatal(err)
	}
	changed := make([]byte, workspaceHashLimit+1)
	changed[len(changed)-1] = 1
	restoreStamp(t, path, info.ModTime(), string(changed))
	changes, err := workspace.Changes(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Fatalf("large file change must stay invisible to size+mtime: %#v", changes)
	}
}

func TestWorkspaceAddedAndDeletedFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(root, "src", "keep.go")
	gone := filepath.Join(root, "src", "gone.go")
	for _, path := range []string{keep, gone} {
		if err := os.WriteFile(path, []byte("package src\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var workspace Service
	if err := workspace.Snapshot(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "fresh.go"), []byte("package src\n"), 0600); err != nil {
		t.Fatal(err)
	}
	changes, err := workspace.Changes(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 {
		t.Fatalf("expected added and removed changes, got %#v", changes)
	}
	got := make(map[string]string, len(changes))
	for _, change := range changes { got[change.Path] = change.Status }
	if got["src/fresh.go"] != "added" || got["src/gone.go"] != "removed" {
		t.Fatalf("added/deleted handling regressed: %#v", changes)
	}
}

func TestWorkspaceSameFileFallbacks(t *testing.T) {
	now := time.Now()
	if !sameWorkspaceFile(workspaceFile{now, 4, "aaaa"}, workspaceFile{now, 4, "aaaa"}) {
		t.Fatal("identical fingerprints reported as changed")
	}
	if sameWorkspaceFile(workspaceFile{now, 4, "aaaa"}, workspaceFile{now, 4, "bbbb"}) {
		t.Fatal("differing fingerprints reported as unchanged")
	}
	if !sameWorkspaceFile(workspaceFile{now, 4, ""}, workspaceFile{now, 4, "bbbb"}) {
		t.Fatal("missing fingerprint must fall back to size+mtime")
	}
	if sameWorkspaceFile(workspaceFile{now, 4, ""}, workspaceFile{now.Add(time.Second), 4, ""}) {
		t.Fatal("size+mtime fallback ignored the timestamp")
	}
	if sameWorkspaceFile(workspaceFile{now, 4, ""}, workspaceFile{now, 5, ""}) {
		t.Fatal("size+mtime fallback ignored the size")
	}
	if got := workspaceContentHash(filepath.Join(t.TempDir(), "absent"), 0); got != "" {
		t.Fatalf("missing file produced a fingerprint: %q", got)
	}
}

func TestWorkspaceAndTreeIgnoreArtifacts(t *testing.T) {
	root := t.TempDir()
	var workspace Service
	if err := workspace.Snapshot(root); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".git", "node_modules", ".mygo", "build", ".venv", "venv", "__pycache__", ".next", "vendor", "target", "dist", "NODE_MODULES"} {
		dir := filepath.Join(root, "src", name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "artifact.txt"), []byte("ignored"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "src", "source.txt"), []byte("visible"), 0600); err != nil {
		t.Fatal(err)
	}
	tree, err := (files.Service{}).Tree(root, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Children) != 1 || tree.Children[0].Name != "src" {
		t.Fatalf("unexpected root: %#v", tree.Children)
	}
	children := tree.Children[0].Children
	if len(children) != 1 || children[0].Name != "source.txt" {
		t.Fatalf("tree exposed ignored artifacts: %#v", children)
	}
	changes, err := workspace.Changes(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Path != "src/source.txt" || changes[0].Status != "added" {
		t.Fatalf("workspace exposed ignored artifacts: %#v", changes)
	}
}

func TestWorkspaceNonGitPreview(t *testing.T) {
	root := t.TempDir()
	var service Service
	if err := service.Snapshot(root); err != nil { t.Fatal(err) }
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("preview"), 0600); err != nil { t.Fatal(err) }
	changes, err := service.Changes(root)
	if err != nil || len(changes) != 1 || changes[0].Path != "note.txt" || changes[0].Status != "added" {
		t.Fatalf("changes = %#v, %v", changes, err)
	}
	text, err := service.ReadFile(root, changes[0].Path)
	if err != nil || text != "preview" { t.Fatalf("preview = %q, %v", text, err) }
	if _, err := service.ReadFile(root, "../outside.txt"); err == nil { t.Fatal("accepted path outside workspace") }
}

func TestWorkspaceSymlinkExcludedAndCannotEscape(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil { t.Fatal(err) }
	var service Service
	if err := service.Snapshot(root); err != nil { t.Fatal(err) }
	if err := os.Symlink(outside, filepath.Join(root, "link.txt")); err != nil { t.Skipf("symlink creation unavailable: %v", err) }
	changes, err := service.Changes(root)
	if err != nil || len(changes) != 0 { t.Fatalf("symlink included in changes: %#v, %v", changes, err) }
	if _, err := service.ReadFile(root, "link.txt"); err == nil { t.Fatal("read followed symlink outside workspace") }
}

func TestWorkspaceIncrementalCacheAndRepeatedSnapshot(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil { t.Fatal(err) }
	var service Service
	if err := service.Snapshot(root); err != nil { t.Fatal(err) }
	if err := os.WriteFile(path, []byte("after"), 0600); err != nil { t.Fatal(err) }

	// Apply the same path refresh used for watcher events, then remove the
	// directory: a cached watcher result must not walk the missing root.
	service.mu.Lock()
	snapshot := service.snapshots[root]
	if snapshot.cancel != nil { snapshot.cancel() }
	if err := updateWorkspacePath(root, snapshot, "note.txt"); err != nil { service.mu.Unlock(); t.Fatal(err) }
	service.snapshots[root] = &workspaceSnapshot{baseline: snapshot.baseline, changes: snapshot.changes, watching: true}
	service.mu.Unlock()
	if err := os.RemoveAll(root); err != nil { t.Fatal(err) }
	changes, err := service.Changes(root)
	if err != nil || len(changes) != 1 || changes[0].Status != "modified" {
		t.Fatalf("cached changes = %#v, %v", changes, err)
	}

	if err := os.MkdirAll(root, 0700); err != nil { t.Fatal(err) }
	if err := os.WriteFile(path, []byte("new baseline"), 0600); err != nil { t.Fatal(err) }
	if err := service.Snapshot(root); err != nil { t.Fatal(err) }
	changes, err = service.Changes(root)
	if err != nil || len(changes) != 0 { t.Fatalf("repeated snapshot changes = %#v, %v", changes, err) }
	service.mu.Lock()
	service.snapshots[root].cancel()
	service.mu.Unlock()
}

func TestWorkspaceIncrementalPathReverts(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil { t.Fatal(err) }
	baseline, err := scanWorkspace(root)
	if err != nil { t.Fatal(err) }
	snapshot := &workspaceSnapshot{baseline: baseline, changes: make(map[string]Change)}
	if err := os.WriteFile(path, []byte("after"), 0600); err != nil { t.Fatal(err) }
	if err := updateWorkspacePath(root, snapshot, "note.txt"); err != nil { t.Fatal(err) }
	if snapshot.changes["note.txt"].Status != "modified" { t.Fatalf("changes = %#v", snapshot.changes) }
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil { t.Fatal(err) }
	if err := updateWorkspacePath(root, snapshot, "note.txt"); err != nil { t.Fatal(err) }
	if len(snapshot.changes) != 0 { t.Fatalf("reverted file remains changed: %#v", snapshot.changes) }
}
