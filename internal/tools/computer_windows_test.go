//go:build windows

package tools

import (
	"context"
	"strings"
	"testing"
)

func TestListWindowsReusesSingleCallbackAndCleansState(t *testing.T) {
	firstCB := getEnumWindowsCallback()
	if firstCB == 0 {
		t.Fatal("expected non-zero EnumWindows callback")
	}
	for i := range 30 {
		if _, err := listWindows(); err != nil {
			t.Fatalf("listWindows call %d failed: %v", i, err)
		}
		if got := getEnumWindowsCallback(); got != firstCB {
			t.Fatalf("callback address changed on call %d: %v != %v", i, got, firstCB)
		}
	}
	enumWindowsMu.Lock()
	leaked := len(enumWindowsStates)
	enumWindowsMu.Unlock()
	if leaked != 0 {
		t.Fatalf("expected enumWindowsStates map empty after listWindows, got %d entries", leaked)
	}
}

func TestDecodeBoundedClipboardUTF16(t *testing.T) {
	// Null-terminated buffer.
	if got := decodeBoundedClipboardUTF16([]uint16{'h', 'i', 0, 'x', 'y'}); got != "hi" {
		t.Fatalf("null-terminated decode = %q, want %q", got, "hi")
	}
	// Non-null-terminated buffer must stop strictly at slice bound without reading OOB.
	if got := decodeBoundedClipboardUTF16([]uint16{'a', 'b', 'c'}); got != "abc" {
		t.Fatalf("unterminated bounded decode = %q, want %q", got, "abc")
	}
	if got := decodeBoundedClipboardUTF16(nil); got != "" {
		t.Fatalf("empty decode = %q, want empty", got)
	}
}

func TestRunPowerShellNoWindowFlag(t *testing.T) {
	if createNoWindow != 0x08000000 {
		t.Fatalf("createNoWindow = 0x%x, want 0x08000000", createNoWindow)
	}
	out, err := runPowerShell(context.Background(), "Write-Output 'PS_OK'", nil)
	if err != nil || !strings.Contains(out, "PS_OK") {
		t.Fatalf("runPowerShell = %q, %v", out, err)
	}
}
