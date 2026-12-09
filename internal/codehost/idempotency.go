package codehost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tangbao/internal/codedb"
)

// IdempotencyRecord caches the deterministic RunID and serialized response for
// an idempotency key so duplicate submissions never execute twice.
type IdempotencyRecord struct {
	Key          string          `json:"key"`
	Operation    string          `json:"operation"`
	RunID        string          `json:"runId"`
	ResponseJSON json.RawMessage `json:"responseJson,omitempty"`
	ErrorText    string          `json:"errorText,omitempty"`
	CreatedAt    int64           `json:"createdAt"`
}

// IdempotencyStore provides single-flight, crash-safe idempotency keyed by
// client-supplied IdempotencyKey.
type IdempotencyStore struct {
	mu       sync.Mutex
	filePath string
	records  map[string]IdempotencyRecord
	inflight map[string]*inflightCall
}

type inflightCall struct {
	done chan struct{}
	rec  IdempotencyRecord
	err  error
}

// NewIdempotencyStore creates a store backed by an optional JSON file on disk
// (when filePath != ""). Existing records are loaded automatically on startup.
func NewIdempotencyStore(filePath string) (*IdempotencyStore, error) {
	st := &IdempotencyStore{
		filePath: strings.TrimSpace(filePath),
		records:  make(map[string]IdempotencyRecord),
		inflight: make(map[string]*inflightCall),
	}
	if st.filePath != "" {
		raw, err := os.ReadFile(st.filePath)
		if err == nil && len(raw) > 0 {
			var list []IdempotencyRecord
			if jsonErr := json.Unmarshal(raw, &list); jsonErr == nil {
				for _, r := range list {
					if r.Key != "" {
						st.records[r.Key] = r
					}
				}
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return st, nil
}

// Execute runs fn at most once for a non-empty key. Concurrent callers with the
// same key coalesce onto the first execution and receive the same RunID and
// serialized response.
func (st *IdempotencyStore) Execute(key, operation string, fn func(runID string) (any, error)) (IdempotencyRecord, bool, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		runID := codedb.GenerateID()
		val, err := fn(runID)
		rec := IdempotencyRecord{
			Operation: operation,
			RunID:     runID,
			CreatedAt: time.Now().UnixMilli(),
		}
		if err != nil {
			rec.ErrorText = err.Error()
			return rec, false, err
		}
		if val != nil {
			if raw, mErr := json.Marshal(val); mErr == nil {
				rec.ResponseJSON = raw
			}
		}
		return rec, false, nil
	}

	st.mu.Lock()
	if existing, ok := st.records[key]; ok {
		st.mu.Unlock()
		if existing.ErrorText != "" {
			return existing, true, errors.New(existing.ErrorText)
		}
		return existing, true, nil
	}
	if call, ok := st.inflight[key]; ok {
		st.mu.Unlock()
		<-call.done
		return call.rec, true, call.err
	}
	call := &inflightCall{done: make(chan struct{})}
	st.inflight[key] = call
	st.mu.Unlock()

	runID := codedb.GenerateID()
	val, err := fn(runID)

	rec := IdempotencyRecord{
		Key:       key,
		Operation: operation,
		RunID:     runID,
		CreatedAt: time.Now().UnixMilli(),
	}
	if err != nil {
		rec.ErrorText = err.Error()
	} else if val != nil {
		if raw, mErr := json.Marshal(val); mErr == nil {
			rec.ResponseJSON = raw
		}
	}

	st.mu.Lock()
	delete(st.inflight, key)
	// Cache successful executions so retries return the deterministic RunID and result.
	if err == nil {
		st.records[key] = rec
		_ = st.persistLocked()
	}
	call.rec = rec
	call.err = err
	close(call.done)
	st.mu.Unlock()

	return rec, false, err
}

// Get returns a cached idempotency record by key, if present.
func (st *IdempotencyStore) Get(key string) (IdempotencyRecord, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.records[strings.TrimSpace(key)]
	return rec, ok
}

func (st *IdempotencyStore) persistLocked() error {
	if st.filePath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(st.filePath), 0o700); err != nil {
		return err
	}
	list := make([]IdempotencyRecord, 0, len(st.records))
	for _, r := range st.records {
		list = append(list, r)
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	tmp := st.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, st.filePath)
}

// RunState represents the lifecycle state of a tracked execution run.
type RunState struct {
	RunID      string `json:"runId"`
	TaskID     string `json:"taskId,omitempty"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exitCode,omitempty"`
	FinishedAt int64  `json:"finishedAt,omitempty"`
}

// WaitRun waits for runID to reach a terminal state, or returns immediately if
// the run already finished before WaitRun was called (post-completion lookup).
func (s *Service) WaitRun(ctx context.Context, runID string) (RunState, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return RunState{}, errors.New("codehost: runId is required")
	}

	// Fast-path: check persisted verification_runs table first.
	run, err := s.db.GetVerificationRun(ctx, runID)
	if err != nil {
		return RunState{}, err
	}
	if run.Status != codedb.VerificationRunning {
		return RunState{
			RunID:      run.ID,
			TaskID:     run.TaskID,
			Status:     string(run.Status),
			ExitCode:   run.ExitCode,
			FinishedAt: run.FinishedAt,
		}, nil
	}

	// Still running: poll/wait until terminal or ctx cancels.
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return RunState{}, ctx.Err()
		case <-ticker.C:
			cur, err := s.db.GetVerificationRun(ctx, runID)
			if err != nil {
				return RunState{}, err
			}
			if cur.Status != codedb.VerificationRunning {
				return RunState{
					RunID:      cur.ID,
					TaskID:     cur.TaskID,
					Status:     string(cur.Status),
					ExitCode:   cur.ExitCode,
					FinishedAt: cur.FinishedAt,
				}, nil
			}
		}
	}
}

// RecoverInterruptedRuns scans code.db for any verification runs left in
// status='running' after a daemon crash/restart and marks them 'interrupted'
// without replaying them.
func (s *Service) RecoverInterruptedRuns(ctx context.Context) (int, error) {
	running, err := s.db.ListRunningVerificationRuns(ctx)
	if err != nil {
		return 0, err
	}
	recovered := 0
	now := time.Now().UnixMilli()
	for _, r := range running {
		s.mu.Lock()
		_, isLive := s.activeRuns[r.ID]
		s.mu.Unlock()
		if isLive {
			continue
		}
		if err := s.db.FinishVerificationRun(ctx, r.ID, codedb.VerificationInterrupted, -1, now, r.EndFingerprintJSON, r.CodeChangedDuringRun); err != nil {
			return recovered, err
		}
		recovered++
	}
	return recovered, nil
}
