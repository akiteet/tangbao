//go:build windows

package winproc

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ProcessTreeJob wraps a Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so terminating or closing the job
// deterministically kills the assigned process and its entire descendant tree.
type ProcessTreeJob struct {
	mu     sync.Mutex
	handle windows.Handle
	closed bool
}

// NewProcessTreeJob creates a Windows Job Object that terminates all assigned
// processes when the job is terminated or its handle is closed.
func NewProcessTreeJob() (*ProcessTreeJob, error) {
	handle, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		handle,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("configure job object limits: %w", err)
	}
	return &ProcessTreeJob{handle: handle}, nil
}

// Assign attaches the process with the given PID to this Job Object.
func (j *ProcessTreeJob) Assign(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return errors.New("job object is closed")
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(proc)
	if err := windows.AssignProcessToJobObject(j.handle, proc); err != nil {
		return fmt.Errorf("assign process %d to job object: %w", pid, err)
	}
	return nil
}

// Terminate forcefully terminates every process currently in the Job Object.
func (j *ProcessTreeJob) Terminate(exitCode uint32) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return nil
	}
	if err := windows.TerminateJobObject(j.handle, exitCode); err != nil {
		return fmt.Errorf("terminate job object: %w", err)
	}
	return nil
}

// Close closes the Job Object handle. Because JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
// is enabled, any remaining processes in the job are also terminated by Windows.
func (j *ProcessTreeJob) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return nil
	}
	h := j.handle
	j.handle = 0
	j.closed = true
	if err := windows.CloseHandle(h); err != nil {
		return fmt.Errorf("close job object: %w", err)
	}
	return nil
}

// StartInProcessTree hides the console window, starts cmd suspended, assigns it
// to a newly created ProcessTreeJob before any user-mode code executes, and
// then resumes its primary thread. Callers must Close the returned job.
func StartInProcessTree(cmd *exec.Cmd) (*ProcessTreeJob, error) {
	Hide(cmd)
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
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
	if err := resumeProcessThreads(cmd.Process.Pid); err != nil {
		_ = job.Terminate(1)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = job.Close()
		return nil, err
	}
	return job, nil
}

func resumeProcessThreads(pid int) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("create thread snapshot for pid %d: %w", pid, err)
	}
	defer windows.CloseHandle(snapshot)

	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Thread32First(snapshot, &entry); err != nil {
		return fmt.Errorf("enumerate threads for pid %d: %w", pid, err)
	}

	resumed := 0
	for {
		if entry.OwnerProcessID == uint32(pid) {
			th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if err != nil {
				return fmt.Errorf("open thread %d of pid %d: %w", entry.ThreadID, pid, err)
			}
			_, resumeErr := windows.ResumeThread(th)
			_ = windows.CloseHandle(th)
			if resumeErr != nil {
				return fmt.Errorf("resume thread %d of pid %d: %w", entry.ThreadID, pid, resumeErr)
			}
			resumed++
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		if err := windows.Thread32Next(snapshot, &entry); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return fmt.Errorf("next thread for pid %d: %w", pid, err)
		}
	}
	if resumed == 0 {
		return fmt.Errorf("no suspended thread found for pid %d", pid)
	}
	return nil
}

// RunInProcessTree starts cmd inside a ProcessTreeJob and waits for it to exit
// or for ctx to be cancelled. On cancellation, the entire process tree is
// terminated before returning ctx.Err().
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

// ShellCommand constructs a Windows cmd.exe command using /S /C "..." so outer
// quotes are stripped predictably and inner quoted executable paths and
// arguments (e.g. `"C:\Program Files\tool.exe" "arg 1"`) are preserved verbatim.
func ShellCommand(command string) *exec.Cmd {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: `cmd.exe /S /C "` + command + `"`,
	}
	return cmd
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259 // STILL_ACTIVE
	return code == stillActive
}
