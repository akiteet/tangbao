package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// DesktopService provides desktop integration such as showing items in the system
// file manager and copying text to the clipboard without browser APIs.
type DesktopService struct{}

// OpenURL opens an HTTP(S) link in the system default browser.
func (DesktopService) OpenURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("invalid HTTP(S) URL")
	}
	return openExternalURL(rawURL)
}

// OpenFolder opens a directory in the native file manager rather than selecting it.
func (DesktopService) OpenFolder(targetPath string) error {
	if strings.TrimSpace(targetPath) == "" {
		return errors.New("directory path required")
	}
	clean, err := filepath.Abs(filepath.Clean(targetPath))
	if err != nil {
		return fmt.Errorf("resolve directory path: %w", err)
	}
	info, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("open directory %q: %w", clean, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("path %q is not a directory", clean)
	}
	if err := openDirectoryPath(clean); err != nil {
		return fmt.Errorf("open directory %q: %w", clean, err)
	}
	return nil
}

// ShowInFolder reveals the given file or directory in the native file explorer.
// On Windows: explorer /select,"path"
func (DesktopService) ShowInFolder(targetPath string) error {
	if strings.TrimSpace(targetPath) == "" {
		return errors.New("path required")
	}
	clean, err := filepath.Abs(filepath.Clean(targetPath))
	if err != nil {
		return err
	}
	info, err := os.Stat(clean)
	if err != nil {
		return err
	}
	return revealPath(clean, info.IsDir())
}

// CopyToClipboard copies plain text into the system clipboard without browser APIs.
func (DesktopService) CopyToClipboard(text string) error {
	switch runtime.GOOS {
	case "windows":
		cmd := exec.Command("powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", `Set-Clipboard -Value $env:TANGBAO_CLIP_TEXT`)
		cmd.Env = append(os.Environ(), "TANGBAO_CLIP_TEXT="+text)
		hideConsoleWindow(cmd)
		if err := cmd.Run(); err == nil {
			return nil
		}
		clip := exec.Command("clip.exe")
		hideConsoleWindow(clip)
		clip.Stdin = strings.NewReader(text)
		return clip.Run()
	case "darwin":
		cmd := exec.Command("pbcopy")
		cmd.Stdin = strings.NewReader(text)
		return cmd.Run()
	default:
		for _, tool := range []string{"wl-copy", "xclip", "xsel"} {
			if path, err := exec.LookPath(tool); err == nil {
				var cmd *exec.Cmd
				if tool == "xclip" {
					cmd = exec.Command(path, "-selection", "clipboard")
				} else if tool == "xsel" {
					cmd = exec.Command(path, "--clipboard", "--input")
				} else {
					cmd = exec.Command(path)
				}
				cmd.Stdin = strings.NewReader(text)
				if err := cmd.Run(); err == nil {
					return nil
				}
			}
		}
		return errors.New("no clipboard tool available")
	}
}
