package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"tangbao/internal/events"
	"tangbao/internal/files"
	"tangbao/internal/git"
	"time"
)

// goToolRoot is the shared plumbing for every Go-core tool: the project root
// for path resolution and the host services each tool calls.
type goToolRoot struct {
	root        string
	files       Files
	git         Git
	approval    Approval
	commands    *bashCommands
	snapshots   Snapshots
	shell       func() (string, []string, error)
	markFailure func(context.Context)
	skillRoots  []string
	workspace   Workspace
}

// mutateFile serializes the first snapshot with both native text mutations.
func (g goToolRoot) mutateFile(ctx context.Context, path string, mutate func() error) error {
	release, err := g.workspace.Writes.acquire(ctx, g.root)
	if err != nil {
		return err
	}
	defer release()
	path, err = g.confinedPath(path)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(g.root)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	rel := path
	if isInside(root, path) {
		rel, _ = filepath.Rel(root, path)
	}
	return g.snapshots.Mutate(path, filepath.ToSlash(rel), mutate)
}

// resolvePath resolves a tool path against the project root. Absolute paths
// are used as-is; relative paths join the root. An empty path is an error.
func resolveConfinedRootPath(rootDir, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path required")
	}
	if !filepath.IsAbs(path) && !filepath.IsLocal(path) {
		return "", errors.New("invalid relative path")
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	return filepath.Join(rootDir, filepath.Clean(path)), nil
}

// ConfinedPath rejects traversal and symlink escapes against rootDir, including for a new destination.
func ConfinedPath(rootDir, name string) (string, error) {
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		if part == ".." {
			return "", errors.New("path must not contain ..")
		}
	}
	path, err := resolveConfinedRootPath(rootDir, name)
	if err != nil {
		return "", err
	}
	root, err := filepath.Abs(rootDir)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return "", err
	}
	// Resolve the deepest existing ancestor, including the final component.
	ancestor := path
	var missing []string
	for {
		resolved, e := filepath.EvalSymlinks(ancestor)
		if e == nil {
			path = resolved
			for i := len(missing) - 1; i >= 0; i-- {
				path = filepath.Join(path, missing[i])
			}
			break
		}
		if !errors.Is(e, os.ErrNotExist) {
			return "", e
		}
		if _, e = os.Lstat(ancestor); e == nil {
			return "", errors.New("dangling symlink in path")
		} else if !errors.Is(e, os.ErrNotExist) {
			return "", e
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", errors.New("path has no existing ancestor")
		}
		missing = append(missing, filepath.Base(ancestor))
		ancestor = parent
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path must be inside project root")
	}
	return path, nil
}

// confinedPath rejects traversal and symlink escapes, including for a new destination.
func (g goToolRoot) confinedPath(name string) (string, error) {
	path, err := ConfinedPath(g.root, name)
	if err == nil || !filepath.IsAbs(name) {
		return path, err
	}
	for _, root := range g.workspace.Roots {
		if path, otherErr := ConfinedPath(root, name); otherErr == nil {
			return path, nil
		}
	}
	return "", err
}

// readPath grants the configured skill directories only to read operations.
func (g goToolRoot) readPath(name string) (string, error) {
	path, err := g.confinedPath(name)
	if err == nil {
		return path, nil
	}
	if !filepath.IsAbs(name) {
		return "", err
	}
	for _, root := range g.skillRoots {
		if path, e := (goToolRoot{root: root}).confinedPath(name); e == nil {
			return path, nil
		}
	}
	return "", err
}

// imagePath confines image reads to the workspace roots, skill roots, and configured media directory.
func (g goToolRoot) imagePath(name string) (string, error) {
	path, err := g.readPath(name)
	if err == nil {
		return path, nil
	}
	if !filepath.IsAbs(name) {
		return "", err
	}
	if dir := strings.TrimSpace(g.workspace.MediaDir); dir != "" {
		if path, mediaErr := ConfinedPath(dir, name); mediaErr == nil {
			return path, nil
		}
	}
	return "", err
}

// approve gates a mutating or executing tool on ApprovalService adjudication.
// It returns ok=true to proceed. A denial returns a message with a nil error,
// so the agent loop surfaces it to the model as a normal tool result instead
// of aborting the turn. A cancelled context returns the context error so the
// loop terminates without emitting done.
func (g goToolRoot) approve(ctx context.Context, payload string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	state := ToolState(ctx)
	var request ToolApprovalPayload
	if state != nil {
		if err := json.Unmarshal([]byte(payload), &request); err != nil {
			return "", false, err
		}
		for _, path := range []*string{&request.Path, &request.Destination} {
			if *path == "" || request.Tool == "glob" || request.Tool == "web_fetch" || request.Tool == "web_search" || request.Tool == "remember" || request.Tool == "forget" {
				continue
			}
			resolve := g.confinedPath
			if request.Tool == "read" {
				resolve = g.readPath
			} else if request.Tool == VisionToolName {
				resolve = g.imagePath
			}
			resolved, err := resolve(*path)
			if err != nil {
				return "", false, err
			}
			*path = resolved
		}
		mode, rule := "", ""
		if state.PermissionMode != nil {
			mode = state.PermissionMode()
		}
		if state.PermissionRule != nil {
			var err error
			mode, rule, err = state.PermissionRule(request)
			if err != nil {
				return "", false, err
			}
		}
		switch rule {
		case "allow":
			return "", true, nil
		case "deny":
			g.markToolFailure(ctx)
			return "operation denied by persistent permission rule", false, nil
		}
		if rule == "" && (mode == "bypassPermissions" || (mode == "acceptEdits" && acceptsEditMode(request.Tool))) {
			return "", true, nil
		}
	}
	if g.approval == nil {
		g.markToolFailure(ctx)
		return "operation denied: approval service unavailable", false, nil
	}
	if state != nil && state.EmitPermission != nil {
		if state.PreparingPermission != nil {
			state.PreparingPermission()
		}
		timeout := g.approval.PermissionTimeout()
		steerCtx, steerCancel := context.WithCancelCause(ctx)
		state.SetApprovalCancel(steerCancel)
		defer func() {
			state.SetApprovalCancel(nil)
			steerCancel(nil)
		}()
		approvalCtx, cancel := context.WithTimeout(steerCtx, timeout)
		defer cancel()
		options := map[string]string{"allow_once": "allow_once", "allow_always": "always_allow", "reject_once": "deny"}
		var approvalID string
		decision, err := g.approval.RequestPermission(approvalCtx, options, func(id string) {
			approvalID = id
			state.EmitPermission(id, request)
		})
		invalidated := ctx.Err() == nil && errors.Is(context.Cause(steerCtx), ErrApprovalInvalidated)
		if state.ResolvePermission != nil {
			if invalidated {
				state.ResolvePermission(events.ApprovalResolved{
					ApprovalID: approvalID,
					Status:     events.ApprovalCancelled,
					Reason:     "用户已更新要求，原审批已失效",
				})
			} else {
				state.ResolvePermission(events.ApprovalOutcome(approvalID, decision, err, events.LocalApprovalOptions()))
			}
		} else {
			state.EmitPermission("", request)
		}
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		if invalidated {
			g.markToolFailure(ctx)
			return "approval invalidated before execution: user sent updated instructions; review the new user message and re-plan before executing this tool", false, nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			g.markToolFailure(ctx)
			return "审批超时，未执行", false, nil
		}
		if err != nil {
			return "", false, err
		}
		if decision == "deny" {
			g.markToolFailure(ctx)
			return "operation denied by user", false, nil
		}
		if decision == "always_allow" && state.RememberPermission != nil {
			if err := state.RememberPermission(request); err != nil {
				return "", false, err
			}
		}
		return "", true, nil
	}
	if _, err := g.approval.RequestContext(ctx, payload); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", false, err
		}
		g.markToolFailure(ctx)
		return fmt.Sprintf("operation denied by user: %v", err), false, nil
	}
	return "", true, nil
}

// ToolApprovalPayload is the JSON string the approval card renders verbatim.

func approvalPayload(p ToolApprovalPayload) string {
	b, _ := json.Marshal(p)
	return string(b)
}

// Approver is implemented by registered workspace tools so host-registered tools
// (such as global memory mutations) can reuse the workspace's approval pipeline.
type Approver interface {
	Approve(ctx context.Context, request ToolApprovalPayload) (string, bool, error)
}

func (g goToolRoot) Approve(ctx context.Context, request ToolApprovalPayload) (string, bool, error) {
	return g.approve(ctx, approvalPayload(request))
}

func (t goRecoverableTool) Approve(ctx context.Context, request ToolApprovalPayload) (string, bool, error) {
	if a, ok := t.Tool.(Approver); ok {
		return a.Approve(ctx, request)
	}
	return "operation denied: approval service unavailable", false, nil
}

// Host capabilities used by the tools.
type Files interface {
	ReadFileText(string) (string, error)
	WriteFileText(string, string) error
	EditFileText(string, string, string) error
	ListDir(string) ([]files.FileNode, error)
}
type Git interface {
	Status(string) ([]git.Entry, error)
	Diff(string, string) (string, error)
}
type Approval interface {
	PermissionTimeout() time.Duration
	RequestPermission(context.Context, map[string]string, func(string)) (string, error)
	RequestContext(context.Context, string) (string, error)
}
type Snapshots interface {
	Mutate(string, string, func() error) error
	List() []FileSnapshot
}

func (g goToolRoot) markToolFailure(ctx context.Context) {
	if g.markFailure != nil {
		g.markFailure(ctx)
	} else {
		MarkToolFailure(ctx)
	}
}

func acceptsEditMode(name string) bool {
	switch name {
	case "read", "list", "grep", "glob", "git_status", "git_diff", "web_search", "edit", "write":
		return true
	default:
		return false
	}
}
