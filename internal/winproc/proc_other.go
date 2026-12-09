//go:build !windows

package winproc

import "os/exec"

func Hide(cmd *exec.Cmd) {}
