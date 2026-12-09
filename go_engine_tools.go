package main

import (
	"tangbao/agent"
	"tangbao/internal/tools"
)

// newGoToolRegistry adapts host services to the native tool registry.
func newGoToolRegistry(root string, files *FilesService, git *GitService, terminal *TerminalService, approval *ApprovalService, skillRoots ...string) (*agent.Registry, error) {
	var approver tools.Approval
	if approval != nil {
		approver = approval
	}
	return tools.NewRegistry(root, files, git, approver, &tools.FileSnapshots{}, resolveTerminalShell, tools.MarkToolFailure, skillRoots...)
}
