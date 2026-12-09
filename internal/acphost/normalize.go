package acphost

import (
	"encoding/json"
	"log"
	"regexp"
	"strconv"
	"strings"

	"tangbao/internal/events"
)

// ACPUpdateNormalizer maintains independent text streams and tool snapshots per ACP session.
// A different session ID discards unfinished streams and snapshots; restarted
// sessions get a fresh normalizer even when the adapter reuses the same ID.
// Like ChatOutputSanitizer, it is not concurrent-safe.
// Missing ACP token measurements use -1; context occupancy is not input usage.
type ACPUpdateNormalizer struct {
	sessionID     string
	message       ChatOutputSanitizer
	thought       ChatOutputSanitizer
	user          ChatOutputSanitizer
	userMessageID string
	tools         map[string]map[string]json.RawMessage
	unknownKinds  map[string]uint64
}

var acpAttemptPattern = regexp.MustCompile(`(?i)\battempt\s+(\d+)\b`)

// Normalize converts an ACP update, suppressing empty sanitized text frames.
func (n *ACPUpdateNormalizer) Normalize(sessionID string, raw json.RawMessage) (events.Event, bool) {
	if n.sessionID != sessionID {
		*n = ACPUpdateNormalizer{sessionID: sessionID}
	}
	payload := n.normalizeACPUpdate(sessionID, raw)
	switch p := payload.(type) {
	case events.TextDelta:
		p.Text = n.message.Write([]byte(p.Text))
		if p.Text == "" { return events.Event{}, false }
		payload = p
	case events.ReasoningDelta:
		p.Text = n.thought.Write([]byte(p.Text))
		if p.Text == "" { return events.Event{}, false }
		payload = p
	case events.UserMessageChunk:
		if p.MessageID != "" && p.MessageID != n.userMessageID {
			n.user = ChatOutputSanitizer{}
			n.userMessageID = p.MessageID
		}
		p.Text = n.user.Write([]byte(p.Text))
		if p.Text == "" && len(p.Content) == 0 { return events.Event{}, false }
		payload = p
	case events.Notice:
		var sanitizer ChatOutputSanitizer
		p.Text = sanitizer.Write([]byte(p.Text)) + sanitizer.Flush()
		if p.Text == "" { return events.Event{}, false }
		if match := acpAttemptPattern.FindStringSubmatch(p.Text); match != nil {
			p.Attempt, _ = strconv.Atoi(match[1])
		}
		payload = p
	}
	if payload == nil { return events.Event{}, false }
	event := events.Runtime(payload)
	event.SessionID = sessionID
	return event, true
}

// NormalizeACPUpdate converts a standalone ACP update to a typed local event.
func NormalizeACPUpdate(sessionID string, raw json.RawMessage) (events.Event, bool) {
	var n ACPUpdateNormalizer
	return n.Normalize(sessionID, raw)
}

func (n *ACPUpdateNormalizer) normalizeACPUpdate(sessionID string, raw json.RawMessage) events.Payload {
	var update struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if json.Unmarshal(raw, &update) != nil {
		return nil
	}
	if update.SessionID != "" && sessionID != "" && update.SessionID != sessionID {
		return nil
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(update.Update, &payload) != nil {
		return nil
	}
	var kind string
	if json.Unmarshal(payload["sessionUpdate"], &kind) != nil {
		return nil
	}
	readString := func(keys ...string) string {
		for _, key := range keys {
			var value string
			if json.Unmarshal(payload[key], &value) == nil && value != "" {
				return value
			}
		}
		return ""
	}
	readContentText := func() (string, bool) {
		if content, ok := payload["content"]; ok {
			var block struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(content, &block) != nil || block.Type != "text" {
				return "", false
			}
			return block.Text, true
		}
		var text string
		if json.Unmarshal(payload["text"], &text) != nil {
			return "", false
		}
		return text, true
	}
	switch kind {
	case "user_message_chunk", "agent_message_chunk", "agent_thought_chunk":
		text, ok := readContentText()
		if !ok && kind != "user_message_chunk" {
			return nil
		}
		content, messageID := payload["content"], readString("messageId")
		switch kind {
		case "agent_thought_chunk":
			return events.ReasoningDelta{Text: text, MessageID: messageID, Content: content}
		case "user_message_chunk":
			if !ok && len(content) == 0 { return nil }
			return events.UserMessageChunk{Text: text, MessageID: messageID, Content: content}
		default:
			return events.TextDelta{Text: text, MessageID: messageID, Content: content}
		}
	case "tool_call", "tool_call_update":
		id := readString("toolCallId", "id")
		if id == "" {
			return nil
		}
		// ACP updates replace only present fields (including empty/null values).
		// Copy the snapshot so previously emitted ToolCall maps remain unchanged.
		previous := n.tools[id]
		merged := make(map[string]json.RawMessage, len(previous)+len(payload))
		for key, value := range previous {
			merged[key] = value
		}
		for key, value := range payload {
			if key != "sessionUpdate" {
				merged[key] = value
			}
		}
		status := events.ToolStatusPending
		if _, present := payload["status"]; present || previous == nil {
			status = events.NormalizeToolStatus(readString("status"))
		} else {
			_ = json.Unmarshal(previous["status"], &status)
		}
		merged["status"], _ = json.Marshal(status)
		merged["toolCallId"], _ = json.Marshal(id)
		if n.tools == nil {
			n.tools = make(map[string]map[string]json.RawMessage)
		}
		n.tools[id] = merged
		payload = merged
		path := readString("path")
		if path == "" {
			var locations []struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(payload["locations"], &locations) == nil && len(locations) > 0 {
				path = locations[0].Path
			}
		}
		title := readString("title")
		return events.ToolUpdate(id, readString("name", "title"), status, acpToolOutput(merged),
			events.ToolDetails{Title: title, Path: path, Unified: readString("unified"), Fields: merged, Arguments: merged["rawInput"]})
	case "usage", "usage_update":
		return acpUsageEvent(payload)
	case "error":
		message := readString("text", "error", "message")
		if message == "" {
			return nil
		}
		return events.Notice{Text: message, ErrorCode: events.ErrorCodeProviderError}
	case "plan":
		var entries []json.RawMessage
		if json.Unmarshal(payload["entries"], &entries) != nil || entries == nil {
			return nil
		}
		return events.PlanUpdated{Entries: payload["entries"]}
	case "available_commands_update", "current_mode_update", "config_option_update", "config_options_update":
		// Service applies these session metadata updates before normalization.
		return nil
	default:
		if n.unknownKinds == nil {
			n.unknownKinds = make(map[string]uint64)
		}
		n.unknownKinds[kind]++
		log.Printf("ACP unsupported session update: session=%q kind=%q count=%d", sessionID, kind, n.unknownKinds[kind])
		return nil
	}
}

func acpUsageEvent(payload map[string]json.RawMessage) events.Payload {
	var nested map[string]json.RawMessage
	if raw, present := payload["usage"]; present && json.Unmarshal(raw, &nested) != nil {
		return nil
	}
	count := func(keys ...string) *int {
		for _, source := range []map[string]json.RawMessage{payload, nested} {
			for _, key := range keys {
				if len(source[key]) == 0 || string(source[key]) == "null" {
					continue
				}
				var value *int
				if json.Unmarshal(source[key], &value) == nil && value != nil && *value >= 0 {
					return value
				}
			}
		}
		return nil
	}
	measurement := func(keys ...string) int {
		if value := count(keys...); value != nil {
			return *value
		}
		return -1
	}
	p := events.UsageUpdated{
		InputTokens: measurement("inputTokens", "input"),
		OutputTokens: measurement("outputTokens", "output"),
		CacheReadTokens: measurement("cacheReadTokens", "cacheReadInputTokens", "cacheRead"),
		CacheWriteTokens: measurement("cacheWriteTokens", "cacheCreationInputTokens", "cacheWrite"),
		ContextWindow: count("size", "contextWindow"),
		ContextUsed: count("used", "contextUsed"),
	}
	for _, source := range []map[string]json.RawMessage{payload, nested} {
		if len(source["cost"]) == 0 || string(source["cost"]) == "null" {
			continue
		}
		var cost struct {
			Amount *float64
			Currency string
		}
		if json.Unmarshal(source["cost"], &cost) == nil && cost.Amount != nil && *cost.Amount >= 0 && cost.Currency != "" {
			p.Cost = &events.UsageCost{Amount: *cost.Amount, Currency: cost.Currency}
			break
		}
	}
	return p
}

func acpToolOutput(payload map[string]json.RawMessage) string {
	var blocks []struct {
		Type    string `json:"type"`
		Content struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if _, present := payload["content"]; present {
		_ = json.Unmarshal(payload["content"], &blocks)
		var out strings.Builder
		for _, block := range blocks {
			if block.Type == "content" && block.Content.Type == "text" {
				if out.Len() > 0 {
					out.WriteByte('\n')
				}
				out.WriteString(block.Content.Text)
			}
		}
		return out.String()
	}
	if output, present := payload["rawOutput"]; present {
		var text string
		if json.Unmarshal(output, &text) == nil {
			return text
		}
		if string(output) != "null" {
			return string(output)
		}
	}
	return ""
}
