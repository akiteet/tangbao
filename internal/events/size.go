package events

import "encoding/json"

func stringSize(s string) int { return len(s) }

func stringsSize(items []string) int {
	size := 0
	for _, item := range items { size += len(item) + 4 }
	return size
}

func rawFieldsSize(fields map[string]json.RawMessage) int {
	size := 0
	for key, value := range fields { size += len(key) + len(value) + 8 }
	return size
}

// Size estimates retained bytes from populated fields without encoding the event.
func Size(event Event) int {
	size := 256 + len(event.SessionID) + len(event.RunID) + len(event.ReplyToMsgID) + len(event.CompanionID) + stringsSize(event.Mentions)
	switch p := event.Payload.(type) {
	case ToolStarted, ToolFinished, ToolOutput:
		id, name, _, output, detail := ToolFields(event)
		size += len(id) + len(name) + len(output) + len(detail.Title) + len(detail.Path) + len(detail.Unified) + len(detail.Arguments) + rawFieldsSize(detail.Fields)
	case TextDelta:
		size += len(p.Text) + len(p.MessageID) + len(p.Content)
	case ReasoningDelta:
		size += len(p.Text) + len(p.MessageID) + len(p.Content)
	case UserMessageChunk:
		size += len(p.Text) + len(p.MessageID) + len(p.Content)
	case UserSubmitted:
		size += len(p.Text) + len(p.MessageID) + len(p.Source) + stringsSize(p.Images)
	case RunSteered:
		size += len(p.Text) + len(p.MessageID) + len(p.Source) + stringsSize(p.Images)
	case ApprovalRequested:
		size += len(p.ApprovalID) + len(p.ToolCallID) + len(p.ToolName) + len(p.Title) + len(p.Payload) + len(p.Arguments) + len(p.ToolInput) + len(p.Path)
		for _, option := range p.Options { size += 64 + len(option.ID) + len(option.Label) + len(option.Kind) }
	case RunFinished:
		size += len(p.Error) + len(p.Termination) + len(p.RawStopReason) + len(p.ReportedStopReason)
	case Notice:
		size += len(p.Text)
	case EngineOutput:
		size += len(p.Text)
	case PlanUpdated:
		size += len(p.Entries)
	case CommandsUpdated:
		size += len(p.Commands)
	case UsageUpdated:
		if p.Cost != nil { size += len(p.Cost.Currency) }
	case ModelsUpdated:
		if p.Models != nil {
			size += len(p.Models.CurrentModelID)
			for _, model := range p.Models.AvailableModels { size += 64 + len(model.ModelID) + len(model.Name) + len(model.Description) }
		}
	case ModesUpdated:
		if p.Modes != nil {
			size += len(p.Modes.CurrentModeID)
			for _, mode := range p.Modes.AvailableModes { size += 64 + len(mode.ID) + len(mode.Name) + len(mode.Description) }
		}
	case ConfigUpdated:
		for _, option := range p.Options { size += 128 + len(option.ID) + len(option.Name) + len(option.Description) + len(option.Options) + len(option.CurrentValue) }
	case TaskCheckpoint:
		if p.Snapshot != nil { size += p.Snapshot.bytes + p.Snapshot.approvalBytes() + p.Snapshot.stateBytes() }
	case WidgetAttached:
		size += len(p.TabID) + len(p.MsgID) + len(p.Widget.Kind) + len(p.Widget.TaskID) + len(p.Widget.SessionID)
	case ADECardUpdated:
		size += len(p.CardID) + len(p.TaskID) + len(p.SessionID) + len(p.State) + len(p.SnapshotJSON)
	}
	return size
}
