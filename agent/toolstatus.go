package agent

import "tangbao/internal/events"

const (
	ToolStatusPending = string(events.ToolStatusPending)
	ToolStatusRunning = string(events.ToolStatusRunning)
	ToolStatusSuccess = string(events.ToolStatusSuccess)
	ToolStatusError   = string(events.ToolStatusError)
)

// NormalizeToolStatus returns the canonical tool status as a string.
func NormalizeToolStatus(status string) string {
	return string(events.NormalizeToolStatus(status))
}
