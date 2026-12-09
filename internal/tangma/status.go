package tangma

import (
 "encoding/json"
 "errors"
 "os"
 "tangbao/internal/sessionlog"
)

// SessionStatusInfo describes valid journal records on disk.
type SessionStatusInfo struct {
	Messages int   `json:"messages"`
	Bytes    int64 `json:"bytes"`
	Exists   bool  `json:"exists"`
}

type Turn struct {
	Index     int             `json:"index"`
	Content   string          `json:"content"`
	Timestamp json.RawMessage `json:"timestamp,omitempty"`
}

// nativeSessionRecords reads valid records without repairing the source journal.
func sessionRecords(stateDir, tabID string) ([]sessionlog.Record, error) {
	path, err := SessionPath(stateDir, tabID)
	if err != nil {
		return nil, err
	}
	records, _, err := sessionlog.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return records, err
}

func SessionTurns(stateDir, tabID string) ([]Turn, error) {
	records, err := sessionRecords(stateDir, tabID)
	if err != nil {
		return nil, err
	}
	turns := make([]Turn, 0)
	for _, record := range records {
		if record.Message.Role == "user" {
			turns = append(turns, Turn{Index: len(turns), Content: record.Message.Content, Timestamp: record.Timestamp})
		}
	}
	return turns, nil
}


// NativeSessionStatus counts valid JSONL records without modifying the journal.
func SessionStatus(stateDir, tabID string) (SessionStatusInfo, error) {
	path, err := SessionPath(stateDir, tabID)
	if err != nil {
		return SessionStatusInfo{}, err
	}
	records, _, err := sessionlog.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return SessionStatusInfo{}, nil
	}
	if err != nil {
		return SessionStatusInfo{}, err
	}
	status := SessionStatusInfo{Exists: true, Messages: len(records)}
	for _, record := range records {
		status.Bytes += int64(len(record.Line))
	}
	return status, nil
}

