package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"tangbao/agent"
)

// newGoToolRegistry registers the native tools against the host services.
func NewRegistry(root string, files Files, git Git, approval Approval, snapshots Snapshots, shell func() (string, []string, error), markFailure func(context.Context), skillRoots ...string) (*agent.Registry, error) {
	return NewWorkspaceRegistry(root, Workspace{}, files, git, approval, snapshots, shell, markFailure, skillRoots...)
}

func NewWorkspaceRegistry(root string, workspace Workspace, files Files, git Git, approval Approval, snapshots Snapshots, shell func() (string, []string, error), markFailure func(context.Context), skillRoots ...string) (*agent.Registry, error) {
	if snapshots == nil {
		snapshots = &FileSnapshots{}
	}
	if markFailure == nil {
		markFailure = MarkToolFailure
	}
	registry := &agent.Registry{}
	base := goToolRoot{root: root, files: files, git: git, approval: approval, snapshots: snapshots, shell: shell, markFailure: markFailure, skillRoots: skillRoots, workspace: workspace}
	base.commands = &bashCommands{items: make(map[string]*bashProcess)}
	list := []agent.Tool{
		readTool{base}, writeTool{base}, editTool{base}, deleteTool{base}, moveTool{base}, todoTool{},
		listTool{base}, grepTool{base}, globTool{base}, gitStatusTool{base}, gitDiffTool{base},
	}
	if !workspace.NoShell {
		list = append(list, bashTool{base}, bashOutputTool{base}, bashKillTool{base})
	}
	if !workspace.NoWeb {
		list = append(list, webSearchTool{base}, webFetchTool{base})
	}
	if !workspace.NoOpen {
		list = append(list, openLocalTool(base))
	}
	if workspace.Computer {
		list = append(list, desktopTools(base)...)
	}
	if workspace.GenerateImage != nil {
		list = append(list, imageGenTool{base})
	}
	if workspace.InspectImage != nil {
		cache := workspace.VisionCache
		if cache == nil {
			cache = NewVisionCache(defaultVisionCacheEntries)
		}
		list = append(list, visionTool{goToolRoot: base, cache: cache})
	}
	if workspace.LoadSkill != nil {
		list = append(list, loadSkillTool{base})
	}
	if workspace.ADE != nil {
		list = append(list, adeTools(base, workspace.ADE)...)
	}
	for _, tool := range list {
		wrapped := agent.Tool(goRecoverableTool{Tool: tool, snapshots: base.snapshots, markFailure: markFailure})
		if closer, ok := tool.(io.Closer); ok {
			wrapped = goRecoverableCloser{goRecoverableTool{Tool: tool, snapshots: base.snapshots, markFailure: markFailure}, closer}
		}
		if err := registry.Register(wrapped); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

// goRecoverableTool reports ordinary tool failures to the model as results.
// Cancellation remains a turn-level error rather than a recoverable failure.
type goRecoverableTool struct {
	agent.Tool
	snapshots   Snapshots
	markFailure func(context.Context)
}

func (t goRecoverableTool) FileSnapshots() []FileSnapshot {
	return t.snapshots.List()
}

func (t goRecoverableTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	output, err := t.Tool.Run(ctx, input)
	if err == nil {
		return output, nil
	}
	if ctx.Err() != nil {
		return output, ctx.Err()
	}
	t.markFailure(ctx)
	if output != "" {
		return fmt.Sprintf("%s\nError: %v", output, err), nil
	}
	return fmt.Sprintf("Error: %v", err), nil
}

type goRecoverableCloser struct {
	goRecoverableTool
	closer io.Closer
}

func (t goRecoverableCloser) Close() error { return t.closer.Close() }
