package tangma

import (
 "errors"
 "encoding/hex"
 "strings"
 "fmt"
 "os"
 "path/filepath"
 "tangbao/agent"
 "tangbao/internal/events"
 "tangbao/internal/sessionlog"
)

type SessionRestore struct {
	SessionID   string          `json:"sessionID"`
	Messages    []agent.Message `json:"messages"`
	Interrupted bool            `json:"interrupted"`
	Termination string          `json:"termination,omitempty"`
	ToolLedger []agent.ToolLedgerRecord `json:"toolLedger"`
}

func PrepareResume(stateDir, sourceKey, targetTabID, target string) (SessionRestore, error) {
 var result SessionRestore
	path := filepath.Join(stateDir, "agent-sessions", sourceKey)
	info, err := os.Lstat(path)
	if err != nil { return result, fmt.Errorf("read source session: %w", err) }
	if !info.Mode().IsRegular() { return result, errors.New("source session is not a regular file") }
	if err = ReconcileRunState(path); err != nil { return result, fmt.Errorf("reconcile native run: %w", err) }
	var run RunState
	if runData, readErr := os.ReadFile(path+".run.json"); readErr == nil {
		if run, err = DecodeRunState(runData); err != nil { return result, err }
	} else if !errors.Is(readErr, os.ErrNotExist) { return result, readErr }
	result.ToolLedger, err = sessionlog.ReconcileLedger(path)
	if err != nil { return result, fmt.Errorf("reconcile tool ledger: %w", err) }
	records, malformed, err := sessionlog.Read(path)
	if err != nil { return result, fmt.Errorf("read source session: %w", err) }
	var data []byte
	result.Messages = make([]agent.Message, 0, len(records))
	for _, record := range records {
		if malformed > 0 && record.Message.Role == "system" && record.Message.Name == agent.ContextSummaryName { continue }
		result.Messages = append(result.Messages, record.Message)
		data = append(data, record.Line...)
		if len(record.Line) > 0 && record.Line[len(record.Line)-1] != '\n' { data = append(data, '\n') }
	}
	if len(result.Messages) == 0 { return SessionRestore{}, errors.New("source session is empty") }
	last := result.Messages[len(result.Messages)-1]
	result.Interrupted = run.Status == "interrupted" || malformed > 0 || last.Role != "assistant" || len(last.ToolCalls) > 0
	if result.Interrupted { result.Termination = "interrupted" }
	if err = WriteFork(stateDir, targetTabID, data); err != nil { return SessionRestore{}, err }
	for _, entry := range result.ToolLedger {
		if err = sessionlog.AppendLedger(target, entry); err != nil { _ = os.Remove(target); _ = os.Remove(target+".tools.jsonl"); return SessionRestore{}, err }
	}
	return result, nil
}

func ReadRestoreSnapshot(path string) (SessionRestore, bool, error) {
	data, err := os.ReadFile(path + ".run.json")
	if err != nil && !errors.Is(err, os.ErrNotExist) { return SessionRestore{}, false, err }
	var run RunState
	if len(data) != 0 { if run, err = DecodeRunState(data); err != nil { return SessionRestore{}, false, err } }
	ledger, err := sessionlog.ReconcileLedger(path)
	if err != nil { return SessionRestore{}, false, err }
	interrupted := run.Status == "interrupted"
	unknown := false
	for _, item := range ledger { if item.Status == "unknown" { unknown = true; break } }
	records, _, readErr := sessionlog.Read(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) { return SessionRestore{}, false, readErr }
	if interrupted || unknown || len(records) != 0 {
		restore := SessionRestore{Interrupted: interrupted, ToolLedger: ledger}
		for _, record := range records { restore.Messages = append(restore.Messages, record.Message) }
		if interrupted { restore.Termination = "interrupted" }
		return restore, true, nil
	}
	return SessionRestore{}, false, nil
}

// ResumeDeps binds registry coordination and host session registration.
type ResumeDeps struct {
 StateDir string
 SettingsAvailable bool
 Lock func()
 Unlock func()
 ValidateSessions func(sourceKey, targetTabID string) error
 Start func(targetTabID, projectPath, providerID, model string) (string, error)
 Stop func(targetTabID string)
 Metadata func(targetTabID, projectPath, title, providerID, model string) error
 Record func(targetTabID string, result SessionRestore)
}

func (s *Service) Resume(deps ResumeDeps, sourceKey, targetTabID, projectPath, title, providerID, model string) (SessionRestore, error) {
 var result SessionRestore
 if !deps.SettingsAvailable { return result, errors.New("state service unavailable") }
 if len(sourceKey) != 70 || !strings.HasSuffix(sourceKey, ".jsonl") { return result, errors.New("invalid session reference") }
 if _, err := hex.DecodeString(sourceKey[:64]); err != nil { return result, errors.New("invalid session reference") }
 target, err := SessionPath(deps.StateDir, targetTabID)
 if err != nil { return result, err }
 if filepath.Base(target) == sourceKey { return result, errors.New("source and target must differ") }
 deps.Lock()
 if err := deps.ValidateSessions(sourceKey, targetTabID); err != nil { deps.Unlock(); return result, err }
 result, err = PrepareResume(deps.StateDir, sourceKey, targetTabID, target)
 deps.Unlock()
 if err != nil { return SessionRestore{}, err }
 cleanup := func() { _ = os.Remove(target); _ = os.Remove(target+".tools.jsonl") }
 id, err := deps.Start(targetTabID, projectPath, providerID, model)
 if err != nil { cleanup(); return SessionRestore{}, err }
 result.SessionID = id
 if err := deps.Metadata(targetTabID, projectPath, title, providerID, model); err != nil {
  deps.Stop(targetTabID)
  cleanup()
  return SessionRestore{}, err
 }
 deps.Record(targetTabID, result)
 return result, nil
}

// TaskRestore maps persisted native history to the same payloads as a live turn.
func (r SessionRestore) TaskRestore() events.RestoredTask {
	restore := events.RestoredTask{Interrupted: r.Interrupted, Termination: r.Termination}
	for _, item := range r.ToolLedger {
		if item.Status == "unknown" {
			restore.UnknownTools = append(restore.UnknownTools, events.UnknownTool{
				CallID: item.ToolCallID, Name: item.ToolName, Reason: item.ErrorCategory,
			})
		}
	}
	restore.History = func(yield func(events.Payload) bool) {
		for _, message := range r.Messages {
			switch message.Role {
			case "user":
				if !yield(events.UserSubmitted{Text: message.Content, Images: message.Images}) { return }
			case "assistant":
				if message.Content != "" && !yield(events.TextDelta{Text: message.Content}) { return }
				for _, call := range message.ToolCalls {
					detail := events.ToolDetails{Title: call.Name, Arguments: call.Input}
					if !yield(events.ToolUpdate(call.ID, call.Name, events.ToolStatusPending, "", detail)) { return }
				}
			case "tool":
				detail := events.ToolDetails{Title: message.ToolName}
				if !yield(events.ToolUpdate(message.ToolCallID, message.ToolName, events.ToolStatusSuccess, message.Content, detail)) { return }
			}
		}
	}
	return restore
}
