//go:build !windows

package cds

import (
	"errors"
	"image"
)

// CopyImageFileToClipboard is unsupported on non-Windows targets.
func CopyImageFileToClipboard(string) error {
	return errors.New("image clipboard copy is not supported on this platform")
}

// CopyImageBytesToClipboard is unsupported on non-Windows targets.
func CopyImageBytesToClipboard([]byte) error {
	return errors.New("image clipboard copy is not supported on this platform")
}

// CopyImageToClipboard is unsupported on non-Windows targets.
func CopyImageToClipboard(image.Image) error {
	return errors.New("image clipboard copy is not supported on this platform")
}
