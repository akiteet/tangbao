//go:build !windows

package winproc

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
)

// ProcessTreeJob tracks a POSIX process group so terminating or closing the job
// sends SIGKILL to the entire process tree.
type ProcessTreeJob struct {
	mu     sync.Mutex
	pgid   int
	closed bool
}

// NewProcessTreeJob creates a new POSIX process-group tracker.
func NewProcessTreeJob() (*ProcessTreeJob, error) {
	return &ProcessTreeJob{}, nil
}

// Assign records the process group leader PID for subsequent tree termination.
func (j *ProcessTreeJob) Assign(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return errors.New("process tree job is closed")
	}
	j.pgid = pid
	return nil
}

// Terminate sends SIGKILL to the entire process group.
func (j *ProcessTreeJob) Terminate(_ uint32) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.pgid <= 0 {
		return nil
	}
	err := syscall.Kill(-j.pgid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// Close terminates any remaining processes in the group and marks the job closed.
func (j *ProcessTreeJob) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil
	}
	pgid := j.pgid
	j.pgid = 0
	j.closed = true
	if pgid > 0 {
		err := syscall.Kill(-pgid, syscall.SIGKILL)
		if err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
	}
	return nil
}

// ShellCommand constructs a POSIX sh -c command.
func ShellCommand(command string) *exec.Cmd {
	return exec.Command("sh", "-c", command)
}

// StartInProcessTree starts cmd in its own process group and returns a
// ProcessTreeJob bound to that group.
func StartInProcessTree(cmd *exec.Cmd) (*ProcessTreeJob, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true

	job, err := NewProcessTreeJob()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = job.Close()
		return nil, err
	}
	if err := job.Assign(cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = job.Close()
		return nil, err
	}
	return job, nil
}

// RunInProcessTree starts cmd in its own process group and terminates the whole
// group if ctx is cancelled.
func RunInProcessTree(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	job, err := StartInProcessTree(cmd)
	if err != nil {
		return err
	}
	defer func() {
		_ = job.Terminate(1)
		_ = job.Close()
	}()

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = job.Terminate(1)
		_ = job.Close()
		<-done
		return ctx.Err()
	}
}
