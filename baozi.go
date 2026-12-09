package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/group"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

func newBaoziGroupService(runtime *tangma.Service, stateDir, baoziDir string, emit func(events.Event)) *group.Service {
	names := func() map[group.BaoziID]string {
		out := make(map[group.BaoziID]string)
		entries, _ := os.ReadDir(baoziDir)
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			slug := entry.Name()
			data, err := os.ReadFile(filepath.Join(baoziDir, slug, "persona.md"))
			if err == nil {
				if spec, err := tangma.LoadBaoziSpec(slug, string(data)); err == nil {
					out[slug] = strings.TrimSpace(spec.Name)
				}
			}
		}
		return out
	}
	runner := group.TurnRunnerFunc(func(ctx context.Context, req group.TurnRequest, onDelta func(string)) (group.TurnResult, error) {
		prompt := group.BuildTrailingUserPrompt(req.Group, req.TargetBaozi, names(), req.TriggerMessage, req.RecentMessages, req.Summary)
		var text, segmentText, reasoning strings.Builder
		steered := false
		var result group.TurnResult
		toolIndex := make(map[string]int)
		seenWidgets := make(map[string]struct{})
		tool := func(id, name string) *sessionlog.ToolActivity {
			i, ok := toolIndex[id]
			if !ok {
				i = len(result.Tools)
				toolIndex[id] = i
				result.Tools = append(result.Tools, sessionlog.ToolActivity{ID: id, Name: name})
			}
			return &result.Tools[i]
		}
		input := req.Input
		input.Content = prompt
		err := runtime.RunGroupMemberInputInDir(ctx, req.Group.ID, req.TargetBaozi, req.Group.WorkingDir, input, func(ev events.Event) {
			switch event := ev.Payload.(type) {
			case events.RunSteered:
				steered = true
				if text.Len() > 0 && !strings.HasSuffix(text.String(), "\n") {
					text.WriteString("\n\n")
				}
				segmentText.Reset()
			case events.TextDelta:
				text.WriteString(event.Text)
				segmentText.WriteString(event.Text)
				if onDelta != nil {
					onDelta(event.Text)
				}
			case events.ReasoningDelta:
				reasoning.WriteString(event.Text)
			case events.ToolStarted:
				item := tool(event.ToolCallID, event.ToolName)
				item.Title, item.Status = event.Title, string(event.Status)
				item.Arguments = event.Arguments
			case events.ToolFinished:
				item := tool(event.ToolCallID, event.ToolName)
				item.Output, item.Status = event.Output, string(event.Status)
			case events.WidgetAttached:
				key := event.Widget.Kind + "\x00" + event.Widget.TaskID + "\x00" + event.Widget.SessionID
				if _, dup := seenWidgets[key]; !dup && event.Widget.Validate() == nil {
					seenWidgets[key] = struct{}{}
					result.Widgets = append(result.Widgets, event.Widget)
				}
			case events.ContextEstimated:
				if result.Usage == nil {
					result.Usage = &sessionlog.UsageDetail{}
				}
				result.Usage.ContextUsed, result.Usage.ContextWindow = event.Tokens, event.Window
			case events.UsageUpdated:
				if result.Usage == nil {
					result.Usage = &sessionlog.UsageDetail{}
				}
				result.Usage.UnreportedInput = &event.UnreportedInput
				result.Usage.CacheRead, result.Usage.CacheWrite = event.CacheReadTokens, event.CacheWriteTokens
				if event.ContextUsed != nil {
					result.Usage.ContextUsed = *event.ContextUsed
				}
				if event.ContextWindow != nil {
					result.Usage.ContextWindow = *event.ContextWindow
				}
				result.InputTokens = event.InputTokens + event.CacheReadTokens + event.CacheWriteTokens
				result.OutputTokens = event.OutputTokens
			case events.RunFinished:
				result.RunID, result.StopReason = ev.RunID, string(event.StopReason)
			}
			if emit != nil {
				emit(ev)
			}
		})
		result.Content, result.Reasoning = text.String(), reasoning.String()
		if steered {
			parsed := group.ParseMentions(segmentText.String(), req.Group.Members, names(), req.TargetBaozi)
			if parsed == nil {
				parsed = []group.BaoziID{}
			}
			result.Mentions = parsed
		}
		return result, err
	})
	svc := group.NewService(group.NewStore(stateDir), runner, runtime.StopGroupMember, names, group.DefaultConfig())
	svc.SetMemberSteerer(func(groupID string, baoziID group.BaoziID, input agent.Message) error {
		return runtime.SteerGroupMember(groupID, baoziID, input)
	})
	return svc
}
