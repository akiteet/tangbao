//go:build !windows

package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
)

func openDirectoryPath(path string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", path).Start()
	}
	return exec.Command("xdg-open", path).Start()
}

func openExternalURL(rawURL string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", rawURL).Start()
	}
	return exec.Command("xdg-open", rawURL).Start()
}

func revealPath(path string, isDir bool) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", "-R", path).Start()
	}
	if !isDir {
		path = filepath.Dir(path)
	}
	return exec.Command("xdg-open", path).Start()
}
