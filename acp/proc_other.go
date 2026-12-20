//go:build !windows

package acp

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

type processTreeHandle struct{}

func startProcessTree(cmd *exec.Cmd) (*processTreeHandle, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return nil, nil
}
func (h *processTreeHandle) release() {}

func hideConsoleWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func closeProcessTree(cmd *exec.Cmd, _ *processTreeHandle) {
	killProcessTree(cmd)
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
	}
}

func processTreeCount(cmd *exec.Cmd) int {
	if cmd.Process == nil {
		return 0
	}
	output, err := exec.Command("ps", "-eo", "pid=,ppid=").Output()
	if err != nil {
		return 1
	}
	parents := make(map[int]int)
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		parent, err2 := strconv.Atoi(fields[1])
		if err1 == nil && err2 == nil {
			parents[pid] = parent
		}
	}
	count := 0
	for pid := range parents {
		for current, steps := pid, 0; current != 0 && steps <= len(parents); steps++ {
			if current == cmd.Process.Pid {
				count++
				break
			}
			current = parents[current]
		}
	}
	return count
}
