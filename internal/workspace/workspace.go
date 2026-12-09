package workspace

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	filepkg "tangbao/internal/files"
)

// workspaceHashLimit bounds content fingerprinting so a scan of a large
// workspace never reads more than a fixed amount per file. Files above the
// limit keep the cheap size+mtime comparison only.
const workspaceHashLimit = 1 << 20

type workspaceFile struct {
	mtime time.Time
	size  int64
	// hash is the raw sha256 of the file content for regular files within
	// workspaceHashLimit. It stays empty when the file is too large, when
	// it changed while being read, or when reading it failed; an empty hash
	// makes the comparison fall back to size+mtime, exactly the pre-hash
	// behaviour, instead of reporting a truncated digest as a fingerprint.
	hash string
}

// workspaceContentHash fingerprints a file of the given size. It returns an
// empty string rather than a partial digest when the content does not match
// the reported size, so a racing writer can never smuggle in a truncated
// fingerprint.
func workspaceContentHash(path string, size int64) string {
	if size < 0 || size > workspaceHashLimit {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	sum := sha256.New()
	written, err := io.Copy(sum, io.LimitReader(file, workspaceHashLimit+1))
	if err != nil || written != size {
		return ""
	}
	return string(sum.Sum(nil))
}

type Change struct {
	Path string `json:"path"`
	Status string `json:"status"`
	Mtime int64 `json:"mtime"`
}

type Watcher interface {
	Watch(context.Context, string, func(string, bool) bool, func(filepkg.FsEvent, error)) (func(), error)
}

type Service struct {
	mu sync.RWMutex
	snapshots map[string]*workspaceSnapshot
	watcher Watcher
}

func NewService(watcher Watcher) Service { return Service{watcher: watcher} }

type workspaceSnapshot struct {
	baseline map[string]workspaceFile
	changes map[string]Change
	cancel context.CancelFunc
	watching bool
}

func workspaceRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" { return "", fmt.Errorf("workspace root required") }
	return filepath.Abs(root)
}

func scanWorkspace(root string) (map[string]workspaceFile, error) {
	files := make(map[string]workspaceFile)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil { return err }
		if path != root && filepkg.Ignored(entry.Name()) {
			if entry.IsDir() { return filepath.SkipDir }
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 { return nil }
		info, err := entry.Info()
		if err != nil { return err }
		if !info.Mode().IsRegular() { return nil }
		rel, err := filepath.Rel(root, path)
		if err != nil { return err }
		files[filepath.ToSlash(rel)] = workspaceFile{
			mtime: info.ModTime(),
			size:  info.Size(),
			hash:  workspaceContentHash(path, info.Size()),
		}
		return nil
	})
	return files, err
}

// sameWorkspaceFile reports whether two scans describe the same content.
// Content fingerprints decide when both sides have one, which catches an
// edit that keeps the size and lands inside the filesystem's timestamp
// granularity. Without fingerprints (large file, unreadable file, or a file
// that changed mid-read) the comparison degrades to size+mtime so the call
// stays cheap and never reports a false change from a missing digest.
func sameWorkspaceFile(a, b workspaceFile) bool {
	if a.hash != "" && b.hash != "" { return a.hash == b.hash }
	return a.size == b.size && a.mtime.Equal(b.mtime)
}


func (s *Service) Snapshot(root string) error {
	root, err := workspaceRoot(root)
	if err != nil { return err }
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshots == nil { s.snapshots = make(map[string]*workspaceSnapshot) }
	if old := s.snapshots[root]; old != nil && old.cancel != nil { old.cancel() }
	delete(s.snapshots, root)
	files, err := scanWorkspace(root)
	if err != nil { return err }
	ctx, cancel := context.WithCancel(context.Background())
	snapshot := &workspaceSnapshot{baseline: files, changes: make(map[string]Change), cancel: cancel}
	s.snapshots[root] = snapshot
	if s.watcher == nil { cancel(); return nil }
	closeWatch, err := s.watcher.Watch(ctx, root, func(path string, _ bool) bool {
		for _, part := range strings.Split(filepath.ToSlash(path), "/") {
			if filepkg.Ignored(part) { return true }
		}
		return false
	}, func(event filepkg.FsEvent, err error) { s.consumeWorkspace(root, snapshot, event, err) })
	if err != nil { cancel(); return nil }
	go func() { <-ctx.Done(); closeWatch() }()
	snapshot.watching = true
	// Reconcile the interval between the baseline scan and watcher readiness.
	if err := reconcileWorkspace(root, snapshot); err != nil {
		cancel()
		snapshot.watching = false
		return err
	}
	return nil
}

func reconcileWorkspace(root string, snapshot *workspaceSnapshot) error {
	files, err := scanWorkspace(root)
	if err != nil { return err }
	changes := make(map[string]Change)
	for path, file := range files {
		old, exists := snapshot.baseline[path]
		if exists && sameWorkspaceFile(old, file) { continue }
		status := "modified"
		if !exists { status = "added" }
		changes[path] = Change{path, status, file.mtime.UnixNano()}
	}
	for path, file := range snapshot.baseline {
		if _, exists := files[path]; !exists { changes[path] = Change{path, "removed", file.mtime.UnixNano()} }
	}
	snapshot.changes = changes
	return nil
}

func updateWorkspacePath(root string, snapshot *workspaceSnapshot, path string) error {
	full := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	old, exists := snapshot.baseline[path]
	if os.IsNotExist(err) || err == nil && !info.Mode().IsRegular() {
		if exists { snapshot.changes[path] = Change{path, "removed", old.mtime.UnixNano()} } else { delete(snapshot.changes, path) }
		return nil
	}
	if err != nil { return err }
	file := workspaceFile{info.ModTime(), info.Size(), workspaceContentHash(full, info.Size())}
	if exists && sameWorkspaceFile(old, file) { delete(snapshot.changes, path); return nil }
	status := "modified"
	if !exists { status = "added" }
	snapshot.changes[path] = Change{path, status, file.mtime.UnixNano()}
	return nil
}

func (s *Service) consumeWorkspace(root string, snapshot *workspaceSnapshot, event filepkg.FsEvent, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshots[root] != snapshot { return }
	if err != nil { snapshot.watching = false; return }
	if event.IsDir || event.Type == "hint" {
		if reconcileWorkspace(root, snapshot) != nil { snapshot.watching = false; snapshot.cancel() }
		return
	}
	if event.Type == "renamed" {
		if updateWorkspacePath(root, snapshot, event.OldPath) != nil { snapshot.watching = false; snapshot.cancel(); return }
	}
	if updateWorkspacePath(root, snapshot, event.Path) != nil { snapshot.watching = false; snapshot.cancel() }
}

func (s *Service) Changes(root string) ([]Change, error) {
	root, err := workspaceRoot(root)
	if err != nil { return nil, err }
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := s.snapshots[root]
	if snapshot == nil { return nil, fmt.Errorf("workspace snapshot not initialized") }
	if len(snapshot.changes) == 0 || !snapshot.watching {
		if err := reconcileWorkspace(root, snapshot); err != nil { return nil, err }
	}
	changes := make([]Change, 0, len(snapshot.changes))
	for _, change := range snapshot.changes { changes = append(changes, change) }
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Mtime == changes[j].Mtime { return changes[i].Path < changes[j].Path }
		return changes[i].Mtime > changes[j].Mtime
	})
	if len(changes) > 200 { changes = changes[:200] }
	return changes, nil
}

func (s *Service) ReadFile(root, path string) (string, error) {
	root, err := workspaceRoot(root)
	if err != nil { return "", err }
	if filepath.IsAbs(path) { return "", fmt.Errorf("relative path required") }
	full := filepath.Join(root, filepath.FromSlash(path))
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) { return "", fmt.Errorf("path outside workspace") }
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil { return "", err }
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil { return "", err }
	rel, err = filepath.Rel(resolvedRoot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) { return "", fmt.Errorf("path outside workspace") }
	data, err := os.ReadFile(resolved)
	if err != nil { return "", err }
	if !utf8.Valid(data) || strings.ContainsRune(string(data), '\x00') { return "", fmt.Errorf("not a text file") }
	return string(data), nil
}
