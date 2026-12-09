//go:build windows

package winproc

import (
	"os/exec"
	"syscall"
)

// Hide keeps child processes (node sidecars, ACP adapters) from
// opening a visible console window on Windows.
func Hide(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= 0x08000000 // CREATE_NO_WINDOW
}
