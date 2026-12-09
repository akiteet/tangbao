//go:build windows

package acp

import (
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processTreeHandle struct {
	mu     sync.Mutex
	handle windows.Handle
	closed bool
}

func attachProcessTree(cmd *exec.Cmd) *processTreeHandle {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return nil
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	assignErr := windows.AssignProcessToJobObject(job, proc)
	_ = windows.CloseHandle(proc)
	if assignErr != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	return &processTreeHandle{handle: job}
}

func (h *processTreeHandle) terminateAndClose() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.handle == 0 {
		return false
	}
	handle := h.handle
	h.handle = 0
	h.closed = true
	termErr := windows.TerminateJobObject(handle, 1)
	_ = windows.CloseHandle(handle)
	return termErr == nil
}

func (h *processTreeHandle) release() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.handle == 0 {
		return
	}
	handle := h.handle
	h.handle = 0
	h.closed = true
	_ = windows.CloseHandle(handle)
}

// hideConsoleWindow prevents ACP adapters and sidecars from flashing a console
// window when the host spawns them.
func hideConsoleWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= 0x08000000 // CREATE_NO_WINDOW
}

func closeProcessTree(cmd *exec.Cmd, tree *processTreeHandle) {
	if tree != nil && tree.terminateAndClose() {
		return
	}
	killProcessTree(cmd)
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	killer := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	killer.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	_ = killer.Run()
	_ = cmd.Process.Kill()
}

type processEntry struct {
	Size uint32
	Usage uint32
	PID uint32
	Heap uintptr
	ModuleID uint32
	Threads uint32
	ParentPID uint32
	Priority int32
	Flags uint32
	ExeFile [260]uint16
}

func processTreeCount(cmd *exec.Cmd) int {
	if cmd.Process == nil { return 0 }
	kernel := syscall.NewLazyDLL("kernel32.dll")
	snapshot, _, _ := kernel.NewProc("CreateToolhelp32Snapshot").Call(2, 0)
	if snapshot == ^uintptr(0) { return 1 }
	defer syscall.CloseHandle(syscall.Handle(snapshot))
	entry := processEntry{Size: uint32(unsafe.Sizeof(processEntry{}))}
	first := kernel.NewProc("Process32FirstW")
	next := kernel.NewProc("Process32NextW")
	parents := make(map[uint32]uint32)
	ok, _, _ := first.Call(snapshot, uintptr(unsafe.Pointer(&entry)))
	for ok != 0 {
		parents[entry.PID] = entry.ParentPID
		ok, _, _ = next.Call(snapshot, uintptr(unsafe.Pointer(&entry)))
	}
	root := uint32(cmd.Process.Pid)
	count := 0
	for pid := range parents {
		for current, steps := pid, 0; current != 0 && steps <= len(parents); steps++ {
			if current == root { count++; break }
			current = parents[current]
		}
	}
	return count
}
