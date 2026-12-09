//go:build !windows

package main

import "tangbao/internal/winproc"

var hideConsoleWindow = winproc.Hide
