//go:build !windows

package resources

import "os/exec"

func hideCommandWindow(_ *exec.Cmd) {}
