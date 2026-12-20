package codeverify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tangbao/internal/git"
	"tangbao/internal/winproc"
)

var runIDSeq atomic.Uint64

func nextVerificationRunID(now time.Time) string {
	return fmt.Sprintf("run-%d-%d", now.UTC().UnixNano(), runIDSeq.Add(1))
}

const (
	StatusRunning     = "running"
	StatusPassed      = "passed"
	StatusFailed      = "failed"
	StatusCancelled   = "cancelled"
	StatusInterrupted = "interrupted"

	maxOutputPreviewBytes = 4096
)

// RunRequest describes a task-scoped verification command execution.
type RunRequest struct {
	RunID       string `json:"runId"`
	TaskID      string `json:"taskId"`
	WorkspaceID string `json:"workspaceId"`
	Command     string `json:"command"`
	Cwd         string `json:"cwd"`
	LogDir      string `json:"logDir"`
}

// RunResult captures the full outcome and code-state fingerprints of a verification run.
type RunResult struct {
	RunID                string              `json:"runId"`
	TaskID               string              `json:"taskId"`
	WorkspaceID          string              `json:"workspaceId"`
	Command              string              `json:"command"`
	Cwd                  string              `json:"cwd"`
	Status               string              `json:"status"`
	ExitCode             int                 `json:"exitCode"`
	LogPath              string              `json:"logPath"`
	OutputPreview        string              `json:"outputPreview"`
	StartFingerprint     git.CodeFingerprint `json:"startFingerprint"`
	EndFingerprint       git.CodeFingerprint `json:"endFingerprint"`
	CodeChangedDuringRun bool                `json:"codeChangedDuringRun"`
	StartedAt            time.Time           `json:"startedAt"`
	FinishedAt           time.Time           `json:"finishedAt"`
}

// Run executes req.Command in req.Cwd inside a winproc.ProcessTreeJob, streams
// output to onChunk and <LogDir>/<RunID>.log, and records before/after code
// state fingerprints.
func Run(ctx context.Context, req RunRequest, onChunk func(chunk string)) (RunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.Command) == "" {
		return RunResult{}, fmt.Errorf("verification command required")
	}
	if strings.TrimSpace(req.Cwd) == "" {
		return RunResult{}, fmt.Errorf("verification cwd required")
	}
	runID := strings.TrimSpace(req.RunID)
	if runID == "" {
		runID = nextVerificationRunID(time.Now())
	}

	res := RunResult{
		RunID:       runID,
		TaskID:      req.TaskID,
		WorkspaceID: req.WorkspaceID,
		Command:     req.Command,
		Cwd:         req.Cwd,
		Status:      StatusRunning,
		StartedAt:   time.Now().UTC(),
	}

	startFP, err := CaptureFingerprint(ctx, req.Cwd)
	if err != nil {
		return RunResult{}, fmt.Errorf("capture start fingerprint: %w", err)
	}
	res.StartFingerprint = startFP

	var logFile *os.File
	if strings.TrimSpace(req.LogDir) != "" {
		if err := os.MkdirAll(req.LogDir, 0o755); err != nil {
			return RunResult{}, fmt.Errorf("create log dir %q: %w", req.LogDir, err)
		}
		res.LogPath = filepath.Join(req.LogDir, runID+".log")
		f, err := os.Create(res.LogPath)
		if err != nil {
			return RunResult{}, fmt.Errorf("create log file %q: %w", res.LogPath, err)
		}
		logFile = f
	}

	writer := &streamWriter{
		file:    logFile,
		onChunk: onChunk,
	}

	cmd := winproc.ShellCommand(req.Command)
	cmd.Dir = req.Cwd
	cmd.Stdout = writer
	cmd.Stderr = writer

	runErr := winproc.RunInProcessTree(ctx, cmd)
	if logFile != nil {
		_ = logFile.Close()
	}

	res.OutputPreview = writer.previewString()
	res.Status, res.ExitCode = classifyOutcome(ctx, runErr)

	// Always capture post-run fingerprint with a fresh context so cancellation
	// does not prevent detecting mid-run edits.
	endCtx, endCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer endCancel()
	if endFP, fpErr := CaptureFingerprint(endCtx, req.Cwd); fpErr == nil {
		res.EndFingerprint = endFP
		res.CodeChangedDuringRun = !FingerprintsEqual(res.StartFingerprint, res.EndFingerprint)
	}

	res.FinishedAt = time.Now().UTC()
	return res, nil
}

func classifyOutcome(ctx context.Context, runErr error) (string, int) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return StatusCancelled, -1
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return StatusInterrupted, -1
	}
	if runErr == nil {
		return StatusPassed, 0
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		code := exitErr.ExitCode()
		if code < 0 {
			return StatusInterrupted, code
		}
		return StatusFailed, code
	}
	return StatusInterrupted, -1
}

type streamWriter struct {
	mu      sync.Mutex
	file    *os.File
	preview bytes.Buffer
	onChunk func(string)
}

func (w *streamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file != nil {
		_, _ = w.file.Write(p)
	}
	if w.preview.Len() < maxOutputPreviewBytes {
		rem := maxOutputPreviewBytes - w.preview.Len()
		if len(p) <= rem {
			w.preview.Write(p)
		} else {
			w.preview.Write(p[:rem])
		}
	}
	if w.onChunk != nil && len(p) > 0 {
		w.onChunk(string(p))
	}
	return len(p), nil
}

func (w *streamWriter) previewString() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.preview.String()
}
