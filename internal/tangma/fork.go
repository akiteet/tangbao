package tangma

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"tangbao/internal/sessionlog"
)

func WriteFork(stateDir, targetTabID string, prefix []byte) error {
	target, err := SessionPath(stateDir, targetTabID)
	if err != nil {
		return err
	}
	return writeForkPath(target, prefix, true)
}

func writeForkPath(target string, prefix []byte, allowEmpty bool) error {
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if allowEmpty && errors.Is(err, os.ErrExist) {
		f, err = os.OpenFile(target, os.O_WRONLY, 0600)
		if err == nil {
			info, statErr := f.Stat()
			if statErr != nil {
				f.Close()
				return statErr
			}
			if info.Size() != 0 {
				f.Close()
				return fmt.Errorf("target native session %q is not empty", filepath.Base(target))
			}
		}
	}
	if err != nil {
		return err
	}
	n, err := f.Write(prefix)
	if err == nil && n != len(prefix) { err = errors.New("short native session write") }
	if err == nil { err = f.Sync() }
	closeErr := f.Close()
	if err != nil {
		_ = os.Remove(target)
		return err
	}
	if closeErr != nil { _ = os.Remove(target) }
	return closeErr
}


func CloneSession(stateDir, sourceTabID, targetTabID string) error {
	source, err := SessionPath(stateDir, sourceTabID)
	if err != nil {
		return err
	}
	target, err := SessionPath(stateDir, targetTabID)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(source)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("source native session %q not found", sourceTabID)
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	if info, err := os.Stat(target); err == nil && info.Size() > 0 {
		return fmt.Errorf("target native session %q is not empty", targetTabID)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(target, data, 0600)
}


func ForkSession(stateDir, sourceTabID, targetTabID string, userTurn int) error {
	if sourceTabID == targetTabID {
		return errors.New("source and target must differ")
	}
	source, err := SessionPath(stateDir, sourceTabID)
	if err != nil {
		return err
	}
	records, malformed, err := sessionlog.Read(source)
	if err != nil {
		return err
	}
	if malformed > 0 {
		return errors.New("source native session contains malformed records")
	}
	var prefix []byte
	turn := 0
	found := false
	for _, record := range records {
		if record.Message.Role == "user" {
			if turn == userTurn {
				found = true
				break
			}
			turn++
		}
		prefix = append(prefix, record.Line...)
		if len(record.Line) > 0 && record.Line[len(record.Line)-1] != '\n' {
			prefix = append(prefix, '\n')
		}
	}
	if !found {
		return fmt.Errorf("user turn %d out of range", userTurn)
	}
	return WriteFork(stateDir, targetTabID, prefix)
}


func ForkSessionAtReply(stateDir, path, targetTabID string, replyIndex int, content string) error {
	records, malformed, err := sessionlog.Read(path)
	if err != nil { return err }
	if malformed > 0 { return errors.New("source native session contains malformed records") }
	if content == "" || replyIndex < 0 { return errors.New("assistant reply required") }
	selected, count := -1, 0
	for i, record := range records {
		m := record.Message
		if m.Role != "assistant" || m.Content == "" || m.ToolCallID != "" { continue }
		if count == replyIndex {
			selected = i
			break
		}
		count++
	}
	if selected < 0 {
		return errors.New("assistant reply index out of range")
	}
	if records[selected].Message.Content != content {
		return errors.New("assistant reply does not match native journal")
	}
	needed := make(map[string]bool)
	for _, call := range records[selected].Message.ToolCalls {
		if call.ID == "" || needed[call.ID] { return errors.New("invalid assistant tool calls") }
		needed[call.ID] = true
	}
	var prefix []byte
	appendLine := func(line []byte) {
		prefix = append(prefix, line...)
		if len(line) > 0 && line[len(line)-1] != '\n' { prefix = append(prefix, '\n') }
	}
	for i := 0; i <= selected; i++ { appendLine(records[i].Line) }
	for _, record := range records[selected+1:] {
		if record.Message.Role == "user" { break }
		if record.Message.Role == "tool" && needed[record.Message.ToolCallID] {
			appendLine(record.Line)
			delete(needed, record.Message.ToolCallID)
		}
	}
	if len(needed) != 0 { return errors.New("assistant tool results are incomplete") }
	return WriteFork(stateDir, targetTabID, prefix)
}

