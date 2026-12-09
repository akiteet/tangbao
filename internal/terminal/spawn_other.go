//go:build !windows

package terminal

import "github.com/aymanbagabas/go-pty"

func configureTerminalCmd(cmd *pty.Cmd) {}
