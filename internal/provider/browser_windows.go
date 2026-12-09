//go:build windows

package provider

import (
	"errors"
	"net/url"

	"golang.org/x/sys/windows"
)

func openBrowserURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("invalid HTTP(S) URL")
	}
	return windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(rawURL), nil, nil, windows.SW_SHOWNORMAL)
}
