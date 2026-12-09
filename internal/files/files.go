package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

)

type FileNode struct {
	Name     string     `json:"name"`
	Type     string     `json:"type"`
	Size     int64      `json:"size"`
	MTime    time.Time  `json:"mtime"`
	Children []FileNode `json:"children,omitempty"`
}
type FsEvent struct {
	Type    string `json:"type"`
	Path    string `json:"path"`
	OldPath string `json:"oldPath,omitempty"`
	IsDir   bool   `json:"isDir"`
}
// Watcher starts watching before returning; it reports termination through emit.
type Watcher interface {
	Watch(ctx context.Context, root string, ignore func(string, bool) bool, emit func(FsEvent, error)) (func(), error)
}

type Service struct{ watcher Watcher }

func NewService(watcher Watcher) Service { return Service{watcher: watcher} }

// Ignored excludes generated and dependency artifacts from workspace scans.
func Ignored(name string) bool {
	switch strings.ToLower(name) {
	case ".git", "node_modules", ".mygo", "build", ".venv", "venv", "__pycache__", ".next", "vendor", "target", "dist":
		return true
	}
	return false
}
func (Service) Tree(root string, maxDepth int) (FileNode, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return FileNode{}, err
	}
	return treeNode(abs, maxDepth)
}
func treeNode(path string, depth int) (FileNode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return FileNode{}, err
	}
	n := FileNode{Name: info.Name(), Type: "file", Size: info.Size(), MTime: info.ModTime()}
	if info.Mode()&os.ModeSymlink != 0 {
		n.Type = "link"
		return n, nil
	}
	if info.IsDir() {
		n.Type = "directory"
		if depth <= 0 {
			return n, nil
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return FileNode{}, err
		}
		for _, e := range entries {
			if Ignored(e.Name()) {
				continue
			}
			child, err := treeNode(filepath.Join(path, e.Name()), depth-1)
			if err != nil {
				return FileNode{}, err
			}
			n.Children = append(n.Children, child)
		}
	}
	return n, nil
}
func (s Service) Watch(ctx context.Context, root string, emit func(FsEvent) error) error {
	if s.watcher == nil { return errors.New("file watcher unavailable") }
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan error, 1)
	queue := newWatchQueue(1024)
	closeWatch, err := s.watcher.Watch(ctx, root, func(path string, _ bool) bool {
		for _, part := range strings.Split(filepath.ToSlash(path), "/") {
			if Ignored(part) { return true }
		}
		return false
	}, func(event FsEvent, err error) {
		if err != nil { events <- err; return }
		queue.add(event)
	})
	if err != nil { return err }
	defer closeWatch()
	workerDone := make(chan struct{})
	var workerErr error
	go func() {
		workerErr = queue.run(ctx, emit)
		close(workerDone)
		cancel()
	}()
	select {
	case err := <-events:
		if err == io.EOF && ctx.Err() == nil {
			queue.finish()
			select { case <-workerDone: return workerErr; case <-ctx.Done(): return nil }
		}
		if ctx.Err() != nil { return nil }
		return err
	case <-workerDone:
		return workerErr
	case <-ctx.Done():
		return nil
	}
}

// watchQueue bounds pending paths. Overflow schedules a root refresh instead of
// silently losing the state of an evicted path; consumers already refresh the
// workspace on any filesystem event.
type watchQueue struct {
	mu       sync.Mutex
	capacity int
	order    []string
	pending  map[string]FsEvent
	wake     chan struct{}
	dropped  uint64
	refresh  bool
	finished bool
}

func newWatchQueue(capacity int) *watchQueue {
	return &watchQueue{capacity: capacity, pending: make(map[string]FsEvent), wake: make(chan struct{}, 1)}
}

func (q *watchQueue) add(event FsEvent) {
	q.mu.Lock()
	if previous, ok := q.pending[event.Path]; ok {
		if event.Type == "modified" && (previous.Type == "created" || previous.Type == "renamed") {
			event.Type, event.OldPath = previous.Type, previous.OldPath
		}
	} else {
		if len(q.order) == q.capacity {
			delete(q.pending, q.order[0])
			q.order = q.order[1:]
			q.dropped++
			q.refresh = true
		}
		q.order = append(q.order, event.Path)
	}
	q.pending[event.Path] = event
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *watchQueue) finish() {
	q.mu.Lock()
	q.finished = true
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *watchQueue) take() (FsEvent, bool, bool, uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.refresh {
		dropped := q.dropped
		q.refresh = false
		q.dropped = 0
		return FsEvent{Type: "modified", Path: ".", IsDir: true}, true, false, dropped
	}
	if len(q.order) == 0 {
		return FsEvent{}, false, q.finished, 0
	}
	path := q.order[0]
	q.order = q.order[1:]
	event := q.pending[path]
	delete(q.pending, path)
	return event, true, false, 0
}

func (q *watchQueue) run(ctx context.Context, send func(FsEvent) error) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		event, ok, finished, dropped := q.take()
		if finished {
			return nil
		}
		if dropped > 0 {
			log.Printf("file watch queue overflow: %d events evicted; refreshing workspace", dropped)
		}
		if ok {
			if err := send(event); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-q.wake:
		}
	}
}

// ReadFileText returns the UTF-8 text of a small file (capped at 256 KiB) so
// the renderer can attach it to a prompt. Binary or oversized files are
// rejected instead of being truncated silently.
func (Service) ReadFileText(path string) (string, error) {
	if path == "" {
		return "", errors.New("file path required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errors.New("path is a directory")
	}
	const maxBytes = 256 << 10
	if info.Size() > maxBytes {
		return "", errors.New("file too large for attachment (max 256 KiB)")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(raw) {
		return "", errors.New("file is not UTF-8 text")
	}
	return string(raw), nil
}

// WriteFileText writes UTF-8 text to a file, creating parent directories as
// needed. It refuses to overwrite a directory. Unlike ReadFileText it is not
// size-capped: the agent write tool may need to produce larger files.
func (Service) WriteFileText(path, content string) error {
	if path == "" {
		return errors.New("file path required")
	}
	info, err := os.Stat(path)
	if err == nil && info.IsDir() {
		return errors.New("path is a directory")
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	return writeFileAtomic(path, []byte(content))
}

// EditFileText replaces the first occurrence of old with new in a UTF-8 text
// file. An empty or absent old string is an error rather than a no-op, so the
// model cannot claim an edit that did nothing.
func (Service) EditFileText(path, oldText, newText string) error {
	if path == "" {
		return errors.New("file path required")
	}
	if oldText == "" {
		return errors.New("old text required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !utf8.Valid(raw) {
		return errors.New("file is not UTF-8 text")
	}
	content := string(raw)
	count := strings.Count(content, oldText)
	if count == 0 {
		return errors.New("old text not found in file")
	}
	if count > 1 {
		var lines []int
		for at := 0; at < len(content); {
			i := strings.Index(content[at:], oldText)
			if i < 0 {
				break
			}
			pos := at + i
			lines = append(lines, 1+strings.Count(content[:pos], "\n"))
			at = pos + len(oldText)
		}
		parts := make([]string, len(lines))
		for i, n := range lines {
			parts[i] = fmt.Sprint(n)
		}
		return fmt.Errorf("old text matches multiple times on lines: %s", strings.Join(parts, ", "))
	}
	replaced := strings.Replace(content, oldText, newText, 1)
	return writeFileAtomic(path, []byte(replaced))
}

// ListDir returns the immediate children of a directory, hidden build
// artifacts excluded, sorted by name. A non-directory path is an error.
func (Service) ListDir(path string) ([]FileNode, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("path is not a directory")
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	out := make([]FileNode, 0, len(entries))
	for _, e := range entries {
		if Ignored(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		typ := "file"
		if e.IsDir() {
			typ = "directory"
		}
		out = append(out, FileNode{Name: e.Name(), Type: typ, Size: fi.Size(), MTime: fi.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// writeFileAtomic writes data to path via a temp file + rename so a partial
// write never leaves a truncated file behind.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tangbao-write-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
