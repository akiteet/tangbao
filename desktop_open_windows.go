//go:build windows

package main

import "golang.org/x/sys/windows"

func openDirectoryPath(path string) error {
	// ShellExecute delegates to the Windows shell; launching explorer.exe directly
	// can fail to open a window from an elevated process.
	return windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(path), nil, nil, windows.SW_SHOWNORMAL)
}

func openExternalURL(rawURL string) error {
	return windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(rawURL), nil, nil, windows.SW_SHOWNORMAL)
}

func revealPath(path string, _ bool) error {
	return windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr("explorer.exe"), windows.StringToUTF16Ptr(`/select,"`+path+`"`), nil, windows.SW_SHOWNORMAL)
}
