//go:build !windows

package tools

import (
	"context"
	"errors"
	"image"
)

var errDesktop = errors.New("desktop control is only supported on Windows")

func captureScreen(image.Rectangle) (*image.RGBA, error) { return nil, errDesktop }
func windowRect(uintptr) (image.Rectangle, error)        { return image.Rectangle{}, errDesktop }
func listWindows() ([]deskWindow, error)                 { return nil, errDesktop }
func controlWindow(uintptr, string) error                { return errDesktop }
func mouseAction(mouseReq) error                         { return errDesktop }
func typeText(string) error                              { return errDesktop }
func pressKeys([]uint16) error                           { return errDesktop }
func clipboardGet() (string, error)                      { return "", errDesktop }
func clipboardSet(string) error                          { return errDesktop }
func openTarget(string) error                            { return errDesktop }
func runPowerShell(context.Context, string, []string) (string, error) {
	return "", errDesktop
}
