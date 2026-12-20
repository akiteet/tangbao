//go:build windows

package main

import (
	"log"
	"sync"
	"syscall"
	"unsafe"
)

var windowThemeState = struct {
	sync.Mutex
	hwnd uintptr
	mode string
}{mode: "system"}

func init() {
	initializeWindowTheme = func(hwnd uintptr) {
		windowThemeState.Lock()
		defer windowThemeState.Unlock()
		windowThemeState.hwnd = hwnd
		if hwnd != 0 {
			setWindowTheme(hwnd, windowThemeState.mode)
		}
	}
	applyWindowTheme = func(mode string) {
		windowThemeState.Lock()
		defer windowThemeState.Unlock()
		windowThemeState.mode = mode
		if windowThemeState.hwnd != 0 {
			setWindowTheme(windowThemeState.hwnd, mode)
		}
	}
}

func setWindowTheme(hwnd uintptr, mode string) {
	dark := mode == "dark"
	if mode == "system" {
		subkey, _ := syscall.UTF16PtrFromString(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`)
		valueName, _ := syscall.UTF16PtrFromString("AppsUseLightTheme")
		var value uint32
		size := uint32(4)
		proc := syscall.NewLazyDLL("advapi32.dll").NewProc("RegGetValueW")
		if err := proc.Find(); err != nil {
			log.Printf("window theme registry: %v", err)
		} else {
			result, _, _ := proc.Call(^uintptr(0x7ffffffe), uintptr(unsafe.Pointer(subkey)), uintptr(unsafe.Pointer(valueName)), 0x10, 0, uintptr(unsafe.Pointer(&value)), uintptr(unsafe.Pointer(&size)))
			if result != 0 {
				log.Printf("window theme registry: error %d", result)
			} else {
				dark = value == 0
			}
		}
	}
	// COLORREF 0x00BBGGRR matching CDS Border tokens (#e1e0d9 light, #2c2c2a dark).
	darkValue, border := int32(0), uint32(0x00d9e0e1)
	if dark {
		darkValue, border = 1, 0x002a2c2c
	}
	proc := syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	if err := proc.Find(); err != nil {
		log.Printf("window theme: %v", err)
		return
	}
	const (
		dwmwaUseImmersiveDarkMode = 20
		dwmwaBorderColor          = 34
		hresultInvalidArg         = 0x80070057
	)
	for _, attr := range []struct {
		id  uintptr
		ptr unsafe.Pointer
	}{{dwmwaUseImmersiveDarkMode, unsafe.Pointer(&darkValue)}, {dwmwaBorderColor, unsafe.Pointer(&border)}} {
		result, _, _ := proc.Call(hwnd, attr.id, uintptr(attr.ptr), 4)
		if result != 0 {
			// DWMWA_BORDER_COLOR is Windows 11+; Windows 10 returns E_INVALIDARG.
			if attr.id == dwmwaBorderColor && uint32(result) == hresultInvalidArg {
				continue
			}
			log.Printf("window theme attribute %d: HRESULT %#x", attr.id, uint32(result))
		}
	}
}
