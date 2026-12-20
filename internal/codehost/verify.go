package codehost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tangbao/internal/codedb"
	"tangbao/internal/codeverify"
	"tangbao/internal/git"
)

func (s *Service) RunVerification(ctx context.Context, req RunVerificationReq, onChunk func(chunk string)) (codedb.VerificationRun, error) {
	if strings.TrimSpace(req.TaskID) == "" {
		return codedb.VerificationRun{}, errors.New("codehost: taskId is required")
	}
	if strings.TrimSpace(req.Command) == "" {
		return codedb.VerificationRun{}, errors.New("codehost: verification command is required")
	}
	if key := strings.TrimSpace(req.IdempotencyKey); key != "" {
		s.mu.Lock()
		existingID, ok := s.idempRuns[key]
		s.mu.Unlock()
		if ok {
			return s.db.GetVerificationRun(ctx, existingID)
		}
	}

	task, err := s.db.GetTask(ctx, req.TaskID)
	if err != nil {
		return codedb.VerificationRun{}, err
	}
	ws, err := s.db.GetWorkspace(ctx, task.WorkspaceID)
	if err != nil {
		return codedb.VerificationRun{}, err
	}

	logDir, err := s.resolveConfinedLogDir(req.LogDir, ws.Cwd)
	if err != nil {
		return codedb.VerificationRun{}, err
	}

	runID := codedb.GenerateID()
	startedAt := time.Now().UnixMilli()

	// Capture initial fingerprint so the persisted running row already has a baseline.
	startFP, err := codeverify.CaptureFingerprint(ctx, ws.Cwd)
	if err != nil {
		return codedb.VerificationRun{}, fmt.Errorf("codehost: capture start fingerprint: %w", err)
	}
	startFPJSON, _ := json.Marshal(startFP)

	logPath := ""
	if logDir != "" {
		logPath = filepath.Join(logDir, runID+".log")
	}

	if _, err := s.db.CreateVerificationRun(ctx, codedb.VerificationRun{
		ID:                   runID,
		TaskID:               task.ID,
		WorkspaceID:          ws.ID,
		Command:              req.Command,
		Cwd:                  ws.Cwd,
		StartedAt:            startedAt,
		Status:               codedb.VerificationRunning,
		LogPath:              logPath,
		StartFingerprintJSON: string(startFPJSON),
	}); err != nil {
		return codedb.VerificationRun{}, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.activeRuns[runID] = cancel
	if key := strings.TrimSpace(req.IdempotencyKey); key != "" {
		s.idempRuns[key] = runID
	}
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.activeRuns, runID)
		s.mu.Unlock()
	}()

	res, err := codeverify.Run(runCtx, codeverify.RunRequest{
		RunID:       runID,
		TaskID:      task.ID,
		WorkspaceID: ws.ID,
		Command:     req.Command,
		Cwd:         ws.Cwd,
		LogDir:      logDir,
	}, onChunk)
	if err != nil {
		_ = s.db.FinishVerificationRun(context.Background(), runID, codedb.VerificationInterrupted, -1, time.Now().UnixMilli(), "", false)
		return codedb.VerificationRun{}, err
	}

	endFPJSON, _ := json.Marshal(res.EndFingerprint)
	// Also detect if files changed between our pre-run capture and codeverify's end capture.
	changedDuringRun := res.CodeChangedDuringRun || !codeverify.FingerprintsEqual(startFP, res.EndFingerprint)

	if err := s.db.FinishVerificationRun(
		context.Background(),
		runID,
		codedb.VerificationStatus(res.Status),
		res.ExitCode,
		res.FinishedAt.UnixMilli(),
		string(endFPJSON),
		changedDuringRun,
	); err != nil {
		return codedb.VerificationRun{}, err
	}

	return s.db.GetVerificationRun(context.Background(), runID)
}

func (s *Service) CancelVerification(_ context.Context, runID string) error {
	s.mu.Lock()
	cancel, ok := s.activeRuns[runID]
	s.mu.Unlock()
	if !ok {
		return ErrRunNotActive
	}
	cancel()
	return nil
}

func (s *Service) ListVerificationRuns(ctx context.Context, taskID string) ([]codedb.VerificationRun, error) {
	return s.db.ListVerificationRunsByTask(ctx, taskID)
}

func (s *Service) CheckVerificationStale(ctx context.Context, runID string) (VerificationStaleCheck, error) {
	run, err := s.db.GetVerificationRun(ctx, runID)
	if err != nil {
		return VerificationStaleCheck{}, err
	}

	fpRaw := strings.TrimSpace(run.EndFingerprintJSON)
	if fpRaw == "" {
		fpRaw = strings.TrimSpace(run.StartFingerprintJSON)
	}
	var recorded git.CodeFingerprint
	if fpRaw != "" {
		if err := json.Unmarshal([]byte(fpRaw), &recorded); err != nil {
			return VerificationStaleCheck{}, fmt.Errorf("codehost: decode recorded fingerprint: %w", err)
		}
	}

	stale, current, err := codeverify.IsResultStale(ctx, run.Cwd, recorded)
	if err != nil {
		return VerificationStaleCheck{}, err
	}

	return VerificationStaleCheck{
		RunID:                run.ID,
		Stale:                stale || run.CodeChangedDuringRun,
		CodeChangedDuringRun: run.CodeChangedDuringRun,
		RecordedFingerprint:  recorded,
		CurrentFingerprint:   current,
	}, nil
}

func (s *Service) BuildFixPrompt(ctx context.Context, runID string, selectedExcerpt string) (string, error) {
	run, err := s.db.GetVerificationRun(ctx, runID)
	if err != nil {
		return "", err
	}

	var startFP, endFP git.CodeFingerprint
	if strings.TrimSpace(run.StartFingerprintJSON) != "" {
		_ = json.Unmarshal([]byte(run.StartFingerprintJSON), &startFP)
	}
	if strings.TrimSpace(run.EndFingerprintJSON) != "" {
		_ = json.Unmarshal([]byte(run.EndFingerprintJSON), &endFP)
	}

	preview := ""
	if strings.TrimSpace(selectedExcerpt) == "" && strings.TrimSpace(run.LogPath) != "" {
		if raw, readErr := os.ReadFile(run.LogPath); readErr == nil {
			const maxFallback = 4096
			if len(raw) > maxFallback {
				raw = raw[len(raw)-maxFallback:]
			}
			preview = string(raw)
		}
	}

	res := codeverify.RunResult{
		RunID:                run.ID,
		TaskID:               run.TaskID,
		WorkspaceID:          run.WorkspaceID,
		Command:              run.Command,
		Cwd:                  run.Cwd,
		Status:               string(run.Status),
		ExitCode:             run.ExitCode,
		LogPath:              run.LogPath,
		OutputPreview:        preview,
		StartFingerprint:     startFP,
		EndFingerprint:       endFP,
		CodeChangedDuringRun: run.CodeChangedDuringRun,
	}
	return codeverify.BuildFixPromptQuote(res, selectedExcerpt), nil
}

func (s *Service) resolveConfinedLogDir(rawLogDir, wsCwd string) (string, error) {
	trimmed := strings.TrimSpace(rawLogDir)
	if trimmed == "" {
		return s.logDir, nil
	}
	if strings.ContainsRune(trimmed, 0) || strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, "//") {
		return "", fmt.Errorf("codehost: invalid logDir %q", rawLogDir)
	}
	candidate := trimmed
	if !filepath.IsAbs(candidate) {
		cleanedRel := filepath.Clean(candidate)
		if !filepath.IsLocal(cleanedRel) {
			return "", fmt.Errorf("codehost: logDir %q escapes workspace", rawLogDir)
		}
		if strings.TrimSpace(wsCwd) == "" {
			return "", errors.New("codehost: workspace cwd is required for relative logDir")
		}
		candidate = filepath.Join(wsCwd, cleanedRel)
	}
	absTarget, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("codehost: resolve logDir %q: %w", rawLogDir, err)
	}
	realTarget, err := resolveExistingAncestorPath(absTarget)
	if err != nil {
		return "", fmt.Errorf("codehost: resolve logDir %q: %w", rawLogDir, err)
	}
	for _, root := range []string{wsCwd, s.dataDir, s.logDir} {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		realRoot, err := resolveExistingAncestorPath(absRoot)
		if err != nil {
			continue
		}
		if isWithinOrEqualDir(realRoot, realTarget) {
			return absTarget, nil
		}
	}
	return "", fmt.Errorf("codehost: logDir %q must stay within workspace or app data directory", rawLogDir)
}

func resolveExistingAncestorPath(path string) (string, error) {
	cur := filepath.Clean(path)
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", err
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(path), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isWithinOrEqualDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}
