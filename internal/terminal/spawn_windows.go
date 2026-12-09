//go:build windows

package terminal

import (
	"syscall"

	"github.com/aymanbagabas/go-pty"
)

func configureTerminalCmd(cmd *pty.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
}
