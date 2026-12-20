package sessionlog

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"tangbao/agent"
)

// AppendLedger syncs each transition before the caller proceeds.
func AppendLedger(path string, record agent.ToolLedgerRecord) (result error) {
	unlock := acquirePathLock(path + ".tools.jsonl")
	defer unlock()
	return appendLedgerLocked(path, record)
}

func appendLedgerLocked(path string, record agent.ToolLedgerRecord) (result error) {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path+".tools.jsonl", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, f.Close()) }()
	data = append(data, '\n')
	n, err := f.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return f.Sync()
}

// ReconcileLedger never executes a tool. A matching write target proves only
// that the desired bytes are present at the time of reconciliation.
func ReconcileLedger(path string) ([]agent.ToolLedgerRecord, error) {
	unlock := acquirePathLock(path + ".tools.jsonl")
	defer unlock()
	f, err := os.Open(path + ".tools.jsonl")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	var records []agent.ToolLedgerRecord
	indexes := make(map[string]int)
	for scanner.Scan() {
		var record agent.ToolLedgerRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return nil, err
		}
		if record.ExecutionID == "" {
			return nil, errors.New("ledger record missing execution id")
		}
		if index, ok := indexes[record.ExecutionID]; ok {
			records[index] = record
		} else {
			indexes[record.ExecutionID] = len(records)
			records = append(records, record)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	for i := range records {
		record := &records[i]
		if record.Status != "pending" && record.Status != "unknown" && record.Status != "unverified" {
			continue
		}
		if record.Status == "pending" {
			record.Status, record.ErrorCategory = "unknown", "interrupted"
			if err := appendLedgerLocked(path, *record); err != nil {
				return nil, err
			}
		}
		if record.ToolName == "write" && record.FilePath != "" && record.ExpectedHash != "" {
			data, err := os.ReadFile(record.FilePath)
			if err == nil {
				sum := sha256.Sum256(data)
				if hex.EncodeToString(sum[:]) == record.ExpectedHash {
					record.Status, record.ErrorCategory = "succeeded", ""
					if err := appendLedgerLocked(path, *record); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	return records, nil
}
