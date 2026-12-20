package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"

	"tangbao/internal/git"
)

// gitStatusTool reports git status entries for the project.
type gitStatusTool struct{ goToolRoot }

func (gitStatusTool) Name() string { return "git_status" }
func (gitStatusTool) Description() string {
	return "Report git working-tree status (path and status code) for the project."
}
func (gitStatusTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (t gitStatusTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	if ToolState(ctx) != nil {
		if msg, allowed, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "git_status"})); !allowed {
			return msg, err
		}
	}
	entries, err := t.git.Status(t.root)
	if err != nil {
		var exitErr *exec.ExitError
		if strings.Contains(strings.ToLower(err.Error()), "not a git repository") ||
			(errors.As(err, &exitErr) && strings.Contains(strings.ToLower(string(exitErr.Stderr)), "not a git repository")) {
			return "[]", nil
		}
		return "", err
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// gitDiffTool reports a unified diff for one path (the whole tree when path
// is omitted).
type gitDiffTool struct{ goToolRoot }

func (gitDiffTool) Name() string { return "git_diff" }
func (gitDiffTool) Description() string {
	return "Report a unified diff for a project path (the whole tree when path is omitted)."
}
func (gitDiffTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)
}
func (t gitDiffTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	pathspec, err := git.ValidatePathspec(req.Path)
	if err != nil {
		return "", err
	}
	if ToolState(ctx) != nil {
		if msg, allowed, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "git_diff", Path: pathspec})); !allowed {
			return msg, err
		}
	}
	// path is a git pathspec, repo-relative, not a host filesystem path.
	return t.git.Diff(t.root, pathspec)
}
