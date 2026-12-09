//go:build windows

package cds

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cfDIB        = 8
	gmemMoveable = 0x0002
)

var (
	clipboardMu              sync.Mutex
	user32DLL                = windows.NewLazySystemDLL("user32.dll")
	kernel32DLL              = windows.NewLazySystemDLL("kernel32.dll")
	procOpenClipboard        = user32DLL.NewProc("OpenClipboard")
	procCloseClipboard       = user32DLL.NewProc("CloseClipboard")
	procEmptyClipboard       = user32DLL.NewProc("EmptyClipboard")
	procSetClipboardData     = user32DLL.NewProc("SetClipboardData")
	procRegClipboardFormatW  = user32DLL.NewProc("RegisterClipboardFormatW")
	procGlobalAlloc          = kernel32DLL.NewProc("GlobalAlloc")
	procGlobalFree           = kernel32DLL.NewProc("GlobalFree")
	procGlobalLock           = kernel32DLL.NewProc("GlobalLock")
	procGlobalUnlock         = kernel32DLL.NewProc("GlobalUnlock")
	procRtlMoveMemory        = kernel32DLL.NewProc("RtlMoveMemory")
)

// CopyImageFileToClipboard decodes an image file and places both CF_DIB and PNG
// representations on the Windows clipboard.
func CopyImageFileToClipboard(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return CopyImageBytesToClipboard(data)
}

// CopyImageBytesToClipboard decodes encoded image bytes and copies them to the clipboard.
func CopyImageBytesToClipboard(data []byte) error {
	if len(data) == 0 {
		return errors.New("empty image data")
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return err
	}
	var pngBytes []byte
	if format == "png" {
		pngBytes = data
	} else {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err == nil {
			pngBytes = buf.Bytes()
		}
	}
	dib := encodeBMPDIB(img)
	return writeClipboardImageFormats(dib, pngBytes)
}

// CopyImageToClipboard writes img as CF_DIB and PNG to the Windows clipboard.
func CopyImageToClipboard(img image.Image) error {
	if img == nil {
		return errors.New("nil image")
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return writeClipboardImageFormats(encodeBMPDIB(img), buf.Bytes())
}

// encodeBMPDIB converts img into a Windows CF_DIB payload (40-byte BITMAPINFOHEADER + bottom-up 32bpp BGRA).
func encodeBMPDIB(img image.Image) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	const headerSize = 40
	pixelSize := w * h * 4
	out := make([]byte, headerSize+pixelSize)
	binary.LittleEndian.PutUint32(out[0:4], headerSize)
	binary.LittleEndian.PutUint32(out[4:8], uint32(int32(w)))
	binary.LittleEndian.PutUint32(out[8:12], uint32(int32(h)))
	binary.LittleEndian.PutUint16(out[12:14], 1)
	binary.LittleEndian.PutUint16(out[14:16], 32)
	binary.LittleEndian.PutUint32(out[20:24], uint32(pixelSize))

	off := headerSize
	for y := b.Max.Y - 1; y >= b.Min.Y; y-- {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := img.At(x, y).RGBA()
			out[off+0] = byte(bl >> 8)
			out[off+1] = byte(g >> 8)
			out[off+2] = byte(r >> 8)
			out[off+3] = byte(a >> 8)
			off += 4
		}
	}
	return out
}

func writeClipboardImageFormats(dib, pngBytes []byte) error {
	if len(dib) == 0 && len(pngBytes) == 0 {
		return errors.New("no image clipboard payload to write")
	}
	clipboardMu.Lock()
	defer clipboardMu.Unlock()

	if err := openClipboardWithRetry(); err != nil {
		return err
	}
	defer procCloseClipboard.Call()

	if r, _, err := procEmptyClipboard.Call(); r == 0 {
		return fmt.Errorf("EmptyClipboard: %w", err)
	}

	wrote := false
	if len(pngBytes) > 0 {
		pngName, _ := windows.UTF16PtrFromString("PNG")
		if fmtID, _, _ := procRegClipboardFormatW.Call(uintptr(unsafe.Pointer(pngName))); fmtID != 0 {
			if err := setClipboardBytes(uint32(fmtID), pngBytes); err == nil {
				wrote = true
			}
		}
	}
	if len(dib) > 0 {
		if err := setClipboardBytes(cfDIB, dib); err != nil && !wrote {
			return err
		}
		wrote = true
	}
	if !wrote {
		return errors.New("failed to write image format to clipboard")
	}
	return nil
}

func openClipboardWithRetry() error {
	var lastErr error
	for range 10 {
		r, _, err := procOpenClipboard.Call(0)
		if r != 0 {
			return nil
		}
		lastErr = err
		time.Sleep(5 * time.Millisecond)
	}
	if lastErr == nil {
		lastErr = errors.New("OpenClipboard failed")
	}
	return lastErr
}

func setClipboardBytes(format uint32, data []byte) error {
	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, uintptr(len(data)))
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc: %w", err)
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return fmt.Errorf("GlobalLock: %w", err)
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	_, _, _ = procGlobalUnlock.Call(hMem)

	if r, _, err := procSetClipboardData.Call(uintptr(format), hMem); r == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return fmt.Errorf("SetClipboardData(%d): %w", format, err)
	}
	return nil
}
