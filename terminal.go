package main

import (
	"github.com/egoist/mygo"
	"tangbao/internal/terminal"
)

type TerminalFrame = terminal.TerminalFrame
type TerminalService struct { terminal.Service }

func (s *TerminalService) Start(cwd string, cols, rows int, channel *mygo.Channel[TerminalFrame]) (string, error) {
	var emit func(TerminalFrame) error
	if channel != nil { emit = channel.Send }
	return s.Service.Start(cwd, cols, rows, emit)
}

func (s *TerminalService) Stream(cwd string, cols, rows int, channel *mygo.Channel[TerminalFrame]) error {
	var emit func(TerminalFrame) error
	if channel != nil { emit = channel.Send }
	return s.Service.Stream(cwd, cols, rows, emit)
}

// Engine tools share the terminal shell selection.
var resolveTerminalShell = terminal.ResolveShell

