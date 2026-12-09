package tangma

import (
	"errors"
	"os"
	"path/filepath"
	"tangbao/agent"
	"tangbao/internal/sessionlog"
)

func DeleteMessage(path, content string) ([]string, []agent.Message, error) {
	records, malformed, err := sessionlog.Read(path)
	if err != nil {
		return nil, nil, err
	}
	if malformed > 0 {
		return nil, nil, errors.New("native session contains malformed records")
	}
	index := -1
	for i, record := range records {
		if record.Message.Role == "assistant" && record.Message.Content == content {
			if index >= 0 {
				return nil, nil, errors.New("message is ambiguous in native journal")
			}
			index = i
		}
	}
	if index < 0 {
		return nil, nil, errors.New("message not found in native journal")
	}
	ids := make([]string, 0, len(records[index].Message.ToolCalls))
	removed := map[string]bool{}
	for _, call := range records[index].Message.ToolCalls {
		ids = append(ids, call.ID)
		removed[call.ID] = true
	}
	var data []byte
	var messages []agent.Message
	for i, record := range records {
		m := record.Message
		if i == index || (m.Role == "tool" && removed[m.ToolCallID]) || (m.Role == "system" && m.Name == agent.ContextSummaryName) {
			continue
		}
		messages = append(messages, m)
		data = append(data, record.Line...)
		if len(record.Line) > 0 && record.Line[len(record.Line)-1] != '\n' {
			data = append(data, '\n')
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".message-*.tmp")
	if err != nil {
		return nil, nil, err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return nil, nil, err
	}
	if closeErr != nil {
		return nil, nil, closeErr
	}
	if err = os.Rename(name, path); err != nil {
		return nil, nil, err
	}
	return ids, messages, nil
}

// TruncateJournalFrom removes a uniquely identified user message and all later records.
func TruncateJournalFrom(path, msgID string) (string, []agent.Message, error) {
	if msgID == "" {
		return "", nil, errors.New("empty message ID")
	}
	records, malformed, err := sessionlog.Read(path)
	if err != nil {
		return "", nil, err
	}
	if malformed > 0 {
		return "", nil, errors.New("native session contains malformed records")
	}
	index := -1
	for i, record := range records {
		if record.MsgID == msgID {
			if index >= 0 {
				return "", nil, errors.New("user message ID is ambiguous in native journal")
			}
			index = i
		}
	}
	if index < 0 || records[index].Role != "user" {
		return "", nil, errors.New("user message not found in native journal")
	}
	var data []byte
	var remaining []agent.Message
	for _, record := range records[:index] {
		remaining = append(remaining, record.Message)
		data = append(data, record.Line...)
		if len(record.Line) > 0 && record.Line[len(record.Line)-1] != '\n' {
			data = append(data, '\n')
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".truncate-*.tmp")
	if err != nil {
		return "", nil, err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return "", nil, err
	}
	if closeErr != nil {
		return "", nil, closeErr
	}
	if err = os.Remove(path + ".run.json"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", nil, err
	}
	if err = os.Rename(name, path); err != nil {
		return "", nil, err
	}
	return records[index].Content, remaining, nil
}
