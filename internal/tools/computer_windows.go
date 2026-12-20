//go:build windows

package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")

	pGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	pEnumWindows         = user32.NewProc("EnumWindows")
	pIsWindowVisible     = user32.NewProc("IsWindowVisible")
	pIsIconic            = user32.NewProc("IsIconic")
	pGetWindowTextW      = user32.NewProc("GetWindowTextW")
	pGetWindowThreadPID  = user32.NewProc("GetWindowThreadProcessId")
	pGetWindowRect       = user32.NewProc("GetWindowRect")
	pGetForegroundWindow = user32.NewProc("GetForegroundWindow")
	pSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	pShowWindow          = user32.NewProc("ShowWindow")
	pPostMessageW        = user32.NewProc("PostMessageW")
	pSetCursorPos        = user32.NewProc("SetCursorPos")
	pSendInput           = user32.NewProc("SendInput")
	pGetDC               = user32.NewProc("GetDC")
	pReleaseDC           = user32.NewProc("ReleaseDC")
	pOpenClipboard       = user32.NewProc("OpenClipboard")
	pCloseClipboard      = user32.NewProc("CloseClipboard")
	pEmptyClipboard      = user32.NewProc("EmptyClipboard")
	pGetClipboardData    = user32.NewProc("GetClipboardData")
	pSetClipboardData    = user32.NewProc("SetClipboardData")
	pCreateCompatibleDC  = gdi32.NewProc("CreateCompatibleDC")
	pCreateCompatibleBmp = gdi32.NewProc("CreateCompatibleBitmap")
	pSelectObject        = gdi32.NewProc("SelectObject")
	pBitBlt              = gdi32.NewProc("BitBlt")
	pGetDIBits           = gdi32.NewProc("GetDIBits")
	pDeleteObject        = gdi32.NewProc("DeleteObject")
	pDeleteDC            = gdi32.NewProc("DeleteDC")
	pGlobalAlloc         = kernel32.NewProc("GlobalAlloc")
	pGlobalFree          = kernel32.NewProc("GlobalFree")
	pGlobalLock          = kernel32.NewProc("GlobalLock")
	pGlobalSize          = kernel32.NewProc("GlobalSize")
	pGlobalUnlock        = kernel32.NewProc("GlobalUnlock")
	pShellExecuteW       = shell32.NewProc("ShellExecuteW")
)

const (
	createNoWindow    = 0x08000000
	maxClipboardBytes = 4 << 20
)

// ptr converts a Win32 address without tripping vet's unsafeptr check.
func ptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func metric(i uintptr) int { r, _, _ := pGetSystemMetrics.Call(i); return int(int32(r)) }

func virtualScreen() image.Rectangle {
	x, y := metric(76), metric(77)
	return image.Rect(x, y, x+metric(78), y+metric(79))
}

func windowRect(hwnd uintptr) (image.Rectangle, error) {
	var r [4]int32
	if ok, _, _ := pGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r[0]))); ok == 0 {
		return image.Rectangle{}, errors.New("invalid window handle")
	}
	return image.Rect(int(r[0]), int(r[1]), int(r[2]), int(r[3])), nil
}

func captureScreen(rect image.Rectangle) (*image.RGBA, error) {
	if rect.Empty() {
		rect = virtualScreen()
	}
	w, h := rect.Dx(), rect.Dy()
	if w <= 0 || h <= 0 {
		return nil, errors.New("empty capture area")
	}
	screen, _, _ := pGetDC.Call(0)
	if screen == 0 {
		return nil, errors.New("GetDC failed")
	}
	defer pReleaseDC.Call(0, screen)
	mem, _, _ := pCreateCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, errors.New("CreateCompatibleDC failed")
	}
	defer pDeleteDC.Call(mem)
	bmp, _, _ := pCreateCompatibleBmp.Call(screen, uintptr(w), uintptr(h))
	if bmp == 0 {
		return nil, errors.New("CreateCompatibleBitmap failed")
	}
	defer pDeleteObject.Call(bmp)
	oldBmp, _, _ := pSelectObject.Call(mem, bmp)
	if oldBmp == 0 {
		return nil, errors.New("SelectObject failed")
	}
	defer pSelectObject.Call(mem, oldBmp)
	if ok, _, _ := pBitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, uintptr(rect.Min.X), uintptr(rect.Min.Y), 0x00CC0020); ok == 0 {
		return nil, errors.New("BitBlt failed")
	}
	header := struct {
		Size                   uint32
		Width, Height          int32
		Planes, BitCount       uint16
		Compression, SizeImage uint32
		XPels, YPels           int32
		ClrUsed, ClrImportant  uint32
	}{Size: 40, Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if n, _, _ := pGetDIBits.Call(mem, bmp, 0, uintptr(h), uintptr(unsafe.Pointer(&img.Pix[0])), uintptr(unsafe.Pointer(&header)), 0); n == 0 {
		return nil, errors.New("GetDIBits failed")
	}
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+2], img.Pix[i+3] = img.Pix[i+2], img.Pix[i], 255
	}
	return img, nil
}

type enumWindowsState struct {
	fg  uintptr
	out []deskWindow
}

var (
	enumWindowsOnce   sync.Once
	enumWindowsCB     uintptr
	enumWindowsMu     sync.Mutex
	enumWindowsNextID uintptr
	enumWindowsStates = make(map[uintptr]*enumWindowsState)
)

func enumWindowsProc(hwnd, lParam uintptr) uintptr {
	if vis, _, _ := pIsWindowVisible.Call(hwnd); vis == 0 {
		return 1
	}
	buf := make([]uint16, 256)
	n, _, _ := pGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), 256)
	if n == 0 {
		return 1
	}
	var pid uint32
	pGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	rect, _ := windowRect(hwnd)
	icon, _, _ := pIsIconic.Call(hwnd)

	enumWindowsMu.Lock()
	state := enumWindowsStates[lParam]
	if state != nil {
		state.out = append(state.out, deskWindow{
			Handle:     int64(hwnd),
			Title:      syscall.UTF16ToString(buf[:n]),
			PID:        pid,
			Rect:       rect,
			Minimized:  icon != 0,
			Foreground: hwnd == state.fg,
		})
	}
	enumWindowsMu.Unlock()
	return 1
}

func getEnumWindowsCallback() uintptr {
	enumWindowsOnce.Do(func() {
		enumWindowsCB = syscall.NewCallback(enumWindowsProc)
	})
	return enumWindowsCB
}

func listWindows() ([]deskWindow, error) {
	fg, _, _ := pGetForegroundWindow.Call()
	state := &enumWindowsState{fg: fg}
	enumWindowsMu.Lock()
	enumWindowsNextID++
	if enumWindowsNextID == 0 {
		enumWindowsNextID++
	}
	id := enumWindowsNextID
	enumWindowsStates[id] = state
	enumWindowsMu.Unlock()
	defer func() {
		enumWindowsMu.Lock()
		delete(enumWindowsStates, id)
		enumWindowsMu.Unlock()
	}()
	pEnumWindows.Call(getEnumWindowsCallback(), id)
	return state.out, nil
}

func controlWindow(hwnd uintptr, action string) error {
	if _, err := windowRect(hwnd); err != nil {
		return err
	}
	switch action {
	case "focus":
		if icon, _, _ := pIsIconic.Call(hwnd); icon != 0 {
			pShowWindow.Call(hwnd, 9)
		}
		pSetForegroundWindow.Call(hwnd)
	case "minimize":
		pShowWindow.Call(hwnd, 6)
	case "maximize":
		pShowWindow.Call(hwnd, 3)
	case "restore":
		pShowWindow.Call(hwnd, 9)
	case "close":
		pPostMessageW.Call(hwnd, 0x0010, 0, 0)
	default:
		return fmt.Errorf("unknown window action %q", action)
	}
	return nil
}

type mouseInput struct {
	typ    uint32
	_      uint32
	dx, dy int32
	data   uint32
	flags  uint32
	time   uint32
	_      uint32
	extra  uintptr
}

type keyInput struct {
	typ      uint32
	_        uint32
	vk, scan uint16
	flags    uint32
	time     uint32
	extra    uintptr
	_        [8]byte
}

func sendMouse(flags uint32, data int32) {
	in := mouseInput{flags: flags, data: uint32(data)}
	pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendKey(vk, scan uint16, flags uint32) {
	in := keyInput{typ: 1, vk: vk, scan: scan, flags: flags}
	pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func mouseAction(req mouseReq) error {
	buttons := map[string][2]uint32{"": {0x2, 0x4}, "left": {0x2, 0x4}, "right": {0x8, 0x10}, "middle": {0x20, 0x40}}
	pair, ok := buttons[req.Button]
	if !ok {
		return fmt.Errorf("unknown button %q", req.Button)
	}
	if req.Action != "scroll" || req.X != 0 || req.Y != 0 {
		pSetCursorPos.Call(uintptr(req.X), uintptr(req.Y))
	}
	switch req.Action {
	case "move":
	case "click", "double_click":
		for i := 0; i < map[string]int{"click": 1, "double_click": 2}[req.Action]; i++ {
			sendMouse(pair[0], 0)
			sendMouse(pair[1], 0)
		}
	case "drag":
		sendMouse(pair[0], 0)
		for i := 1; i <= 10; i++ {
			time.Sleep(15 * time.Millisecond)
			pSetCursorPos.Call(uintptr(req.X+(req.X2-req.X)*i/10), uintptr(req.Y+(req.Y2-req.Y)*i/10))
		}
		sendMouse(pair[1], 0)
	case "scroll":
		sendMouse(0x0800, int32(req.Amount*120))
	default:
		return fmt.Errorf("unknown mouse action %q", req.Action)
	}
	return nil
}

func typeText(text string) error {
	for _, unit := range utf16.Encode([]rune(text)) {
		sendKey(0, unit, 0x4)
		sendKey(0, unit, 0x4|0x2)
	}
	return nil
}

func pressKeys(vks []uint16) error {
	for _, vk := range vks {
		sendKey(vk, 0, 0)
	}
	for i := len(vks) - 1; i >= 0; i-- {
		sendKey(vks[i], 0, 0x2)
	}
	return nil
}

func withClipboard(fn func() error) error {
	for i := 0; i < 10; i++ {
		if ok, _, _ := pOpenClipboard.Call(0); ok != 0 {
			defer pCloseClipboard.Call()
			return fn()
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("clipboard is busy")
}

func decodeBoundedClipboardUTF16(raw []uint16) string {
	end := len(raw)
	for i, u := range raw {
		if u == 0 {
			end = i
			break
		}
	}
	return string(utf16.Decode(raw[:end]))
}

func clipboardGet() (text string, err error) {
	err = withClipboard(func() error {
		h, _, _ := pGetClipboardData.Call(13)
		if h == 0 {
			return nil
		}
		size, _, _ := pGlobalSize.Call(h)
		if size == 0 {
			return nil
		}
		if size > maxClipboardBytes {
			size = maxClipboardBytes
		}
		maxUnits := int(size / 2)
		if maxUnits <= 0 {
			return nil
		}
		p, _, _ := pGlobalLock.Call(h)
		if p == 0 {
			return errors.New("GlobalLock failed")
		}
		defer pGlobalUnlock.Call(h)
		raw := unsafe.Slice((*uint16)(ptr(p)), maxUnits)
		text = decodeBoundedClipboardUTF16(raw)
		return nil
	})
	return text, err
}

func clipboardSet(text string) error {
	units := utf16.Encode([]rune(text + "\x00"))
	return withClipboard(func() error {
		pEmptyClipboard.Call()
		h, _, _ := pGlobalAlloc.Call(0x2, uintptr(len(units)*2))
		if h == 0 {
			return errors.New("GlobalAlloc failed")
		}
		p, _, _ := pGlobalLock.Call(h)
		if p == 0 {
			pGlobalFree.Call(h)
			return errors.New("GlobalLock failed")
		}
		copy(unsafe.Slice((*uint16)(ptr(p)), len(units)), units)
		pGlobalUnlock.Call(h)
		if r, _, _ := pSetClipboardData.Call(13, h); r == 0 {
			pGlobalFree.Call(h)
			return errors.New("SetClipboardData failed")
		}
		return nil
	})
}

func openTarget(target string) error {
	verb, _ := syscall.UTF16PtrFromString("open")
	file, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if r, _, _ := pShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, 0, 1); r <= 32 {
		return fmt.Errorf("ShellExecute failed (%d)", r)
	}
	return nil
}

func runPowerShell(ctx context.Context, script string, env []string) (string, error) {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}
