//go:build !windows

package provider

import (
	"errors"
	"net/url"
	"os/exec"
	"runtime"
)

func openBrowserURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("invalid HTTP(S) URL")
	}
	if runtime.GOOS == "darwin" {
		return exec.Command("open", rawURL).Start()
	}
	return exec.Command("xdg-open", rawURL).Start()
}
