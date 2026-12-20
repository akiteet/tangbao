package tangma

import (
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "errors"
 "fmt"
 "os"
	"path/filepath"
	"strings"
	"time"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/sessionlog"
)

// A digest gives every tab a portable, collision-resistant filename, including
// tabs containing path separators or Windows reserved characters.
func SessionPath(dir, tabID string) (string, error) {
	if tabID == "" {
		return "", errors.New("tab id required")
	}
	companion, chat, err := companionChat(tabID)
	if err != nil { return "", err }
	if companion != "" { return filepath.Join(dir, "companions", companion, "sessions", chat+".jsonl"), nil }
	sum := sha256.Sum256([]byte(tabID))
	return filepath.Join(dir, "agent-sessions", hex.EncodeToString(sum[:])+".jsonl"), nil
}

type RunState struct {
	Status string `json:"status"`
	StopReason string `json:"stopReason"`
	RawStopReason string `json:"rawStopReason,omitempty"`
	Termination string `json:"termination,omitempty"`
	CancelSource string `json:"cancelSource,omitempty"`
	TurnID string `json:"turnId"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func WriteRunState(path string, state RunState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil { return err }
	data, err := json.Marshal(state)
	if err != nil { return err }
	f, err := os.CreateTemp(filepath.Dir(path), ".run-*.tmp")
	if err != nil { return err }
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil { _, err = f.Write(data) }
	if err == nil { err = f.Sync() }
	closeErr := f.Close()
	if err != nil { return err }
	if closeErr != nil { return closeErr }
	return os.Rename(name, path+".run.json")
}

func ReconcileRunState(path string) error {
	data, err := os.ReadFile(path+".run.json")
	if errors.Is(err, os.ErrNotExist) { return nil }
	if err != nil { return err }
	state, err := DecodeRunState(data)
	if err != nil { return err }
	if state.Status == "running" {
		state.Status, state.StopReason, state.UpdatedAt = "interrupted", "aborted", time.Now().UTC()
		state.Termination = "interrupted"
		return WriteRunState(path, state)
	}
	return nil
}

// SessionUsageStats aggregates persisted usage metrics across a session journal.
type SessionUsageStats struct {
	InputTokens          int
	CacheReadTokens      int
	CacheWriteTokens     int
	LastInputTokens      int
	LastCacheReadTokens  int
	LastCacheWriteTokens int
	HasLastCacheData     bool
	TurnTokens           int
	ContextUsed          int
	ContextWindow        int
}

// AccumulateSessionUsage computes cumulative cache stats, latest turn cache
// stats, and the most recent turn token count from journal records.
func AccumulateSessionUsage(records []sessionlog.Record) SessionUsageStats {
	var stats SessionUsageStats
	turnTokens := 0
	turnInput, turnCR, turnCW := 0, 0, 0
	turnHasCache := false
	for _, rec := range records {
		switch rec.Message.Role {
		case "user":
			turnTokens = 0
			turnInput, turnCR, turnCW = 0, 0, 0
			turnHasCache = false
		case "assistant":
			var cr, cw int
			if rec.Usage != nil {
				cr = max(0, rec.Usage.CacheRead)
				cw = max(0, rec.Usage.CacheWrite)
				if rec.Usage.ContextUsed > 0 {
					stats.ContextUsed = rec.Usage.ContextUsed
				}
				if rec.Usage.ContextWindow > 0 {
					stats.ContextWindow = rec.Usage.ContextWindow
				}
			}
			in := max(0, rec.InputTokens)
			out := max(0, rec.OutputTokens)
			uncachedIn := rec.Usage.MeasuredMisses(in)
			stats.InputTokens += uncachedIn
			stats.CacheReadTokens += cr
			stats.CacheWriteTokens += cw
			if in > 0 || out > 0 || cr > 0 || cw > 0 {
				turnTokens += max(in, cr+cw) + out
				stats.TurnTokens = turnTokens
			}
			if in+cr+cw > 0 {
				turnInput += uncachedIn
				turnCR += cr
				turnCW += cw
				turnHasCache = turnInput+turnCR+turnCW > 0
				stats.LastInputTokens = turnInput
				stats.LastCacheReadTokens = turnCR
				stats.LastCacheWriteTokens = turnCW
				stats.HasLastCacheData = turnHasCache
			}
		}
	}
	return stats
}

func LoadSession(path string) ([]agent.Message, error) {
	messages, _, err := LoadSessionWithUsage(path)
	return messages, err
}

func LoadSessionWithUsage(path string) ([]agent.Message, SessionUsageStats, error) {
	if err := ReconcileRunState(path); err != nil { return nil, SessionUsageStats{}, fmt.Errorf("reconcile native run: %w", err) }
	if _, err := sessionlog.ReconcileLedger(path); err != nil { return nil, SessionUsageStats{}, fmt.Errorf("reconcile tool ledger: %w", err) }
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0600)
	if err != nil {
		return nil, SessionUsageStats{}, err
	}
	if err := f.Close(); err != nil {
		return nil, SessionUsageStats{}, err
	}
	records, malformed, err := sessionlog.Read(path)
	if err != nil {
		return nil, SessionUsageStats{}, err
	}
	var messages []agent.Message
	var validRecords []sessionlog.Record
	for _, record := range records {
		// A missing or corrupt record can invalidate a marker's journal index.
		if malformed > 0 && record.Message.Role == "system" && record.Message.Name == agent.ContextSummaryName {
			continue
		}
		if record.ADEAction != nil && !record.Message.IsConversation() {
			continue
		}
		validRecords = append(validRecords, record)
		messages = append(messages, record.Message)
	}
	return messages, AccumulateSessionUsage(validRecords), nil
}

// extractADEJournalContext collects unique ADE task IDs referenced anywhere in the
// session journal (via widgets or actions) plus ADEActionRecords appended after
// the previous assistant turn.
func extractADEJournalContext(records []sessionlog.Record) ([]string, []events.ADEActionRecord) {
	if len(records) == 0 {
		return nil, nil
	}
	var taskIDs []string
	seenTask := make(map[string]struct{})
	addTask := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seenTask[id]; !ok {
			seenTask[id] = struct{}{}
			taskIDs = append(taskIDs, id)
		}
	}
	lastAssistantIdx := -1
	for i, rec := range records {
		for _, w := range rec.Widgets {
			addTask(w.TaskID)
		}
		if rec.ADEAction != nil {
			addTask(rec.ADEAction.TaskID)
		}
		if rec.Message.Role == "assistant" {
			lastAssistantIdx = i
		}
	}
	var recentActions []events.ADEActionRecord
	for i := lastAssistantIdx + 1; i < len(records); i++ {
		if records[i].ADEAction != nil {
			recentActions = append(recentActions, *records[i].ADEAction)
		}
	}
	return taskIDs, recentActions
}

func AppendMessage(path string, m agent.Message) error {
	return sessionlog.Append(path, m)
}


func DecodeRunState(data []byte) (RunState, error) {
 var state RunState
 err := json.Unmarshal(data, &state)
 return state, err
}
