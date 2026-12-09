package main

import "tangbao/agent"

// AgentUpdateFrame types preserve the existing host wire protocol. Core event
// values come from agent.Frame; host-only projections remain here until their
// control payloads move into the core event contract.
const (
	FrameStart     = agent.FrameStart
	FrameDelta     = agent.FrameDelta
	FrameReasoning = agent.FrameReasoning
	FrameToolCall  = agent.FrameToolCall
	FrameUsage     = agent.FrameUsage
	FrameDone      = agent.FrameDone
	FrameError     = agent.FrameError
	FrameContext   = agent.FrameContext
	FrameSystem    = agent.FrameSystem

	FramePlan              = "plan"
	FramePermission        = "permission"
	FrameInjected          = "injected"
	FrameACPModels         = "acp_models"
	FrameACPModes          = "acp_modes"
	FrameConfigOptions     = "config_options"
	FrameAvailableCommands = "available_commands"
	FrameOutput            = "output"
	FrameSession           = "session"
	FrameUserMessageChunk  = "user_message_chunk"
)
