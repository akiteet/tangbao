package main

import (
	"tangbao/agent"
	"tangbao/internal/approval"
	"tangbao/internal/git"
	"tangbao/internal/resources"
	"tangbao/internal/tools"
	"tangbao/internal/winproc"
	"tangbao/internal/workspace"
)

// Host-facing aliases for internal packages (kept so mygo bindings and root callers share one name).
type GitEntry = git.Entry
type GitService = git.Service
type ApprovalFrame = approval.Frame
type ApprovalService = approval.Service
type WorkspaceChange = workspace.Change
type WorkspaceService = workspace.Service
type AgentMDInfo = resources.AgentMDInfo

var hideConsoleWindow = winproc.Hide

const chatBasePrompt = resources.ChatBasePrompt
const codeBasePrompt = resources.CodeBasePrompt

var composeChatPrompt = resources.ComposeChatPrompt
var composeCodePromptWithTools = resources.ComposeCodePromptWithTools
var composeCompanionPromptWithTools = resources.ComposeCompanionPromptWithTools
var readProjectInstructions = resources.ReadProjectInstructions

func (s *StateService) ReadGlobalAgentMD() (AgentMDInfo, error) {
	defer s.lock()()
	return resources.ReadGlobalAgentMD(s.dir)
}

func (s *StateService) SaveGlobalAgentMD(content string) error {
	defer s.lock()()
	return resources.SaveGlobalAgentMD(s.dir, content, writeAtomic)
}

func (s *StateService) globalAgentInstructions() (string, error) {
	defer s.lock()()
	return resources.GlobalAgentInstructions(s.dir, func() (map[string]any, error) {
		state, err := s.load()
		return state.Settings, err
	}, writeAtomic)
}

// newGoToolRegistry adapts host services to the native tool registry.
func newGoToolRegistry(root string, files *FilesService, git *GitService, terminal *TerminalService, approval *ApprovalService, skillRoots ...string) (*agent.Registry, error) {
	var approver tools.Approval
	if approval != nil {
		approver = approval
	}
	return tools.NewRegistry(root, files, git, approver, &tools.FileSnapshots{}, resolveTerminalShell, tools.MarkToolFailure, skillRoots...)
}
