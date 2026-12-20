package tools

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"tangbao/internal/provider"
	"tangbao/internal/provider/transport"
)

type writeGate struct {
	ch   chan struct{}
	refs int
}

// WorkspaceWrites serializes mutations per canonical workspace root so parallel
// tasks in distinct worktrees can proceed concurrently while writes to the same
// worktree remain serialized.
type WorkspaceWrites struct {
	mu    sync.Mutex
	gates map[string]*writeGate
}

func canonicalWriteRoot(root string) string {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		cleaned = resolved
	}
	if runtime.GOOS == "windows" {
		cleaned = strings.ToLower(cleaned)
	}
	return cleaned
}

func (w *WorkspaceWrites) gateFor(root string) (string, *writeGate) {
	key := canonicalWriteRoot(root)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.gates == nil {
		w.gates = make(map[string]*writeGate)
	}
	gate := w.gates[key]
	if gate == nil {
		gate = &writeGate{ch: make(chan struct{}, 1)}
		w.gates[key] = gate
	}
	gate.refs++
	return key, gate
}

func (w *WorkspaceWrites) releaseGateRef(key string, gate *writeGate) {
	w.mu.Lock()
	gate.refs--
	if gate.refs == 0 && w.gates[key] == gate {
		delete(w.gates, key)
	}
	w.mu.Unlock()
}

// Acquire serializes write operations for the given workspace root.
func (w *WorkspaceWrites) Acquire(ctx context.Context, root string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if w == nil {
		return func() {}, nil
	}
	key, gate := w.gateFor(root)
	select {
	case gate.ch <- struct{}{}:
		var once sync.Once
		release := func() {
			once.Do(func() {
				<-gate.ch
				w.releaseGateRef(key, gate)
			})
		}
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		return release, nil
	case <-ctx.Done():
		w.releaseGateRef(key, gate)
		return nil, ctx.Err()
	}
}

func (w *WorkspaceWrites) acquire(ctx context.Context, roots ...string) (func(), error) {
	root := ""
	if len(roots) > 0 {
		root = roots[0]
	}
	return w.Acquire(ctx, root)
}

type Workspace struct {
	Roots          []string
	MediaDir       string
	Writes         *WorkspaceWrites
	WebFetch       func(ctx context.Context, rawURL string, maxChars int) (transport.WebPageResult, error)
	WebSearch      func(ctx context.Context, query string, limit int) ([]transport.WebSearchResult, error)
	GenerateImage  func(ctx context.Context, req provider.ImageGenRequest) (provider.ImageGenResult, error)
	InspectImage   func(ctx context.Context, req provider.VisionInspectRequest) (provider.VisionInspectResult, error)
	VisionModelKey func() string
	VisionCache    *VisionCache
	LoadSkill      func(name string) (string, string, error)

	// Capability gates; the zero value keeps shell, web and open enabled.
	Computer, NoWeb, NoShell, NoOpen bool
	ADE                              ADEBridge
}

func (g goToolRoot) isWorkspaceRoot(path string) bool {
	for _, root := range append([]string{g.root}, g.workspace.Roots...) {
		if canonical, err := ConfinedPath(root, "."); err == nil && samePath(path, canonical) {
			return true
		}
	}
	return false
}

func samePath(a, b string) bool {
	rel, err := filepath.Rel(a, b)
	return err == nil && rel == "."
}

func isInside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
