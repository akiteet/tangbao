package tangma

import (
	"context"
	"os"
	"strings"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/tools"
)

// RunGroupMember starts an isolated turn with the member's normal main-session
// provider, tools, workspace and frozen prefix. The caller owns the transcript.
func (s *Service) RunGroupMember(ctx context.Context, roomID, member, prompt string, emit func(events.Event)) error {
	return s.RunGroupMemberInput(ctx, roomID, member, agent.Message{Content: prompt}, emit)
}

func (s *Service) RunGroupMemberInput(ctx context.Context, roomID, member string, input agent.Message, emit func(events.Event)) error {
	return s.RunGroupMemberInputInDir(ctx, roomID, member, "", input, emit)
}

// RunGroupMemberInputInDir executes a group member turn, binding tool execution
// to workingDir when specified while preserving the member's main L1 prefix.
func (s *Service) RunGroupMemberInputInDir(ctx context.Context, roomID, member, workingDir string, input agent.Message, emit func(events.Event)) error {
	mainTab, err := MainTabID(member)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	started, err := s.startWithDeps(mainTab, "", "", "", s.Deps.Start, true)
	if err != nil {
		return err
	}
	if dir := strings.TrimSpace(workingDir); dir != "" && s.Deps.Start.WorkspaceTools != nil && started.Agent != nil {
		if absDir, dirErr := tools.ConfinedPath(dir, "."); dirErr == nil {
			if info, stErr := os.Stat(absDir); stErr == nil && info.IsDir() {
				ws := started.workspace
				roots := []string{absDir}
				for _, r := range ws.Roots {
					if r != "" && r != absDir {
						roots = append(roots, r)
					}
				}
				if started.root != "" && started.root != absDir {
					roots = append(roots, started.root)
				}
				ws.Roots = roots
				if reg, regErr := s.Deps.Start.WorkspaceTools(absDir, ws); regErr == nil && reg != nil {
					started.Agent.Tools = reg
				}
			}
		}
	}
	tabID := groupMemberTabID(roomID, member)
	if err := s.Register(tabID, started); err != nil {
		return err
	}
	defer s.Close(tabID)
	run, err := s.session(tabID)
	if err != nil {
		return err
	}

	deps := s.Deps
	deps.ConfigureContext = func() error {
		var reasoning func(string)
		providerKind := ""
		if p, ok := started.Agent.Provider.(*Provider); ok {
			providerKind = p.Kind
			reasoning = func(effort string) { p.ReasoningEffort = effort }
		}
		return s.configureContextForSession(started.Agent, member, started.reasoningEffort, started.reasoningEffortSet, providerKind, started.ProviderID, started.Model, reasoning, s.Deps)
	}
	deps.SetSystemPrompt = nil
	deps.Emit = func(_ string, event events.Event) {
		if emit != nil {
			event.SessionID = "group:" + roomID
			emit(event)
		}
	}
	return s.send(ctx, run, tabID, input, deps, false)
}

func groupMemberTabID(roomID, member string) string {
	return "group:" + roomID + ":" + member
}

func (s *Service) StopGroupMember(roomID, member string) {
	s.Stop(groupMemberTabID(roomID, member), "user")
}

// SteerGroupMember injects a mid-turn user message into the currently speaking
// group member's tangma session, preserving MsgID, attachments, images, and
// framing it clearly as a live group-chat user correction. Returns an error if
// the member is not running so the group router can fall back to queuing cleanly.
func (s *Service) SteerGroupMember(roomID, member string, input agent.Message) error {
	framed := input
	if trimmed := strings.TrimSpace(input.Content); trimmed != "" && !strings.HasPrefix(trimmed, "[群聊用户补充]") {
		framed.Content = "[群聊用户补充]\n" + trimmed
	}
	return s.SteerMessage(groupMemberTabID(roomID, member), events.SteerInject, framed)
}
