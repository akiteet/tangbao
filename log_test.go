package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newTestLog(t *testing.T) (*LogService, string) {
	t.Helper()
	dir := t.TempDir()
	return &LogService{dir: dir}, dir
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestLogAppendsAllowlistedLines(t *testing.T) {
	svc, dir := newTestLog(t)
	path := filepath.Join(dir, "renderer.log")

	for _, line := range []string{LogBootHostPresent, LogBindOK, LogFallbackChannel} {
		if err := svc.Log(line); err != nil {
			t.Fatalf("log %q: %v", line, err)
		}
	}
	want := LogBootHostPresent + "\n" + LogBindOK + "\n" + LogFallbackChannel + "\n"
	if got := readFile(t, path); got != want {
		t.Fatalf("renderer.log = %q, want %q", got, want)
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("renderer.log missing: %v", err)
	}
}

// The boot line is the user-visible proof that the renderer is on the host
// path, so its spelling is part of the contract: unprefixed, no colon, and
// only the two exact forms. Renaming the constant must not drift the string.
func TestLogBootLinesAreExact(t *testing.T) {
	svc, dir := newTestLog(t)
	if LogBootHostPresent != "boot host=true" || LogBootHostMissing != "boot host=false" {
		t.Fatalf("boot literals = %q / %q", LogBootHostPresent, LogBootHostMissing)
	}
	for _, line := range []string{LogBootHostPresent, LogBootHostMissing} {
		if err := svc.Log(line); err != nil {
			t.Fatalf("log %q: %v", line, err)
		}
	}
	want := "boot host=true\nboot host=false\n"
	if got := readFile(t, filepath.Join(dir, "renderer.log")); got != want {
		t.Fatalf("renderer.log = %q, want %q", got, want)
	}
	// The old prefixed spelling is no longer accepted anywhere.
	for _, line := range []string{"BRIDGE BOOT: host=true", "BRIDGE BOOT: host=false", "boot host=TRUE"} {
		if err := svc.Log(line); !errors.Is(err, errLogMessageNotAllowed) {
			t.Fatalf("log %q err = %v, want refusal", line, err)
		}
	}
}

func TestLogTrimsTrailingWhitespace(t *testing.T) {
	svc, dir := newTestLog(t)
	if err := svc.Log(LogBindOK + " \t\r\n"); err != nil {
		t.Fatalf("log with trailing whitespace: %v", err)
	}
	if got, want := readFile(t, filepath.Join(dir, "renderer.log")), LogBindOK+"\n"; got != want {
		t.Fatalf("renderer.log = %q, want %q", got, want)
	}
}

func TestLogRefusesEverythingElse(t *testing.T) {
	svc, dir := newTestLog(t)
	path := filepath.Join(dir, "renderer.log")
	cases := []string{
		"",
		"   ",
		// A newline cannot smuggle a second line in: the literal stops
		// matching once the input is no longer one line.
		"BRIDGE BIND: ok\nBRIDGE BIND: failed",
		// Interpolated detail, paths, URLs, tokens and exception text are
		// exactly what the allowlist exists to keep out of the file.
		"BRIDGE BIND: failed: token=abc",
		"boot host=true user=C:/Users/me",
		"BRIDGE FALLBACK: stream-sim https://example.test/?key=sk-1",
		"C:/Users/me/AppData/Roaming/糖包/state.json",
		"uncaught TypeError: cannot read properties of undefined",
		strings.Repeat("A", 512),
		// Matching is exact: case, leading whitespace and trailing
		// punctuation all matter.
		"bridge bind: ok",
		" BRIDGE BIND: ok",
		"BRIDGE BIND: ok!",
	}
	for _, line := range cases {
		err := svc.Log(line)
		if !errors.Is(err, errLogMessageNotAllowed) {
			t.Fatalf("log %q err = %v, want %v", line, err, errLogMessageNotAllowed)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused lines created renderer.log: %v", err)
	}
	// A refused call must not echo its input into the error either.
	err := svc.Log("sk-secret-123")
	if err == nil {
		t.Fatal("refused secret-shaped line was accepted")
	}
	if strings.Contains(err.Error(), "sk-secret-123") {
		t.Fatalf("error echoed the refused input: %v", err)
	}
}

// The refusal error is a fixed sentence so callers cannot log it back into a
// file and reintroduce the payload they tried to write.
func TestLogRefusalErrorIsFixed(t *testing.T) {
	svc, _ := newTestLog(t)
	err := svc.Log("token=abc")
	if err == nil || err.Error() != "log message not allowed" {
		t.Fatalf("refusal error = %v", err)
	}
}

func TestLogRotatesAtLimit(t *testing.T) {
	dir := t.TempDir()
	svc := &LogService{dir: dir, limit: 64}
	path := filepath.Join(dir, "renderer.log")

	// 7 lines against a 64-byte cap: several rotations, and only the newest
	// backup survives, so renderer.log.1 never accumulates generations.
	lines := []string{LogBootHostPresent, LogDetectHostPresent, LogBindOK, LogChannelOpen, LogChannelClosed, LogEventDelivered, LogEventDropped}
	for _, line := range lines {
		if err := svc.Log(line); err != nil {
			t.Fatalf("log %q: %v", line, err)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat renderer.log: %v", err)
	}
	if info.Size() > 64 {
		t.Fatalf("renderer.log = %d bytes, want <= 64", info.Size())
	}
	backup, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatalf("renderer.log.1 missing after rotation: %v", err)
	}
	if backup.Size() > 64 {
		t.Fatalf("renderer.log.1 = %d bytes, want <= 64", backup.Size())
	}
	// Only one backup generation exists.
	if _, err := os.Stat(path + ".2"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("renderer.log.2 exists: %v", err)
	}
	// Rotation must never reorder, drop or duplicate a line: the kept
	// backup followed by the current file has to be a contiguous suffix of
	// what was written, in write order, ending with the newest line.
	cur, prev := readFile(t, path), readFile(t, path+".1")
	full := strings.Join(lines, "\n") + "\n"
	if joined := prev + cur; !strings.HasSuffix(full, joined) || joined == "" {
		t.Fatalf("renderer.log.1 + renderer.log = %q, want a suffix of %q", joined, full)
	}
	if !strings.HasSuffix(cur, LogEventDropped+"\n") {
		t.Fatalf("renderer.log = %q, want newest line last", cur)
	}
}

func TestLogDefaultLimitBoundsFile(t *testing.T) {
	dir := t.TempDir()
	svc := &LogService{dir: dir}
	path := filepath.Join(dir, "renderer.log")
	// ~17 bytes per line against a 128 KiB cap: 20000 appends cross it twice.
	allowed := []string{
		LogBootHostPresent, LogBootHostMissing, LogDetectHostPresent, LogDetectHostMissing,
		LogDetectInvokeFail, LogBindOK, LogBindFailed, LogChannelOpen, LogChannelClosed,
		LogChannelError, LogEventDelivered, LogEventDropped, LogFallbackStreamSim, LogFallbackChannel,
		LogFallbackHostCall,
	}
	if logRendererMaxBytes != 128<<10 {
		t.Fatalf("default cap = %d, want 128 KiB (the documented bound)", logRendererMaxBytes)
	}
	for i := range 20000 {
		if err := svc.Log(allowed[i%len(allowed)]); err != nil {
			t.Fatalf("log: %v", err)
		}
		if i%500 == 0 {
			if info, err := os.Stat(path); err == nil && info.Size() > int64(logRendererMaxBytes) {
				t.Fatalf("renderer.log grew to %d at iteration %d", info.Size(), i)
			}
		}
	}
	for _, name := range []string{path, path + ".1"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if info.Size() > int64(logRendererMaxBytes) {
			t.Fatalf("%s = %d bytes, want <= %d", name, info.Size(), logRendererMaxBytes)
		}
	}
	if _, err := os.Stat(path + ".2"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("renderer.log.2 exists: %v", err)
	}
}

func TestLogConcurrentWritesStayLineIntact(t *testing.T) {
	svc, dir := newTestLog(t)
	lines := []string{LogBootHostPresent, LogDetectHostPresent, LogBindOK, LogChannelOpen}
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := svc.Log(lines[i%len(lines)]); err != nil {
				t.Errorf("concurrent log: %v", err)
			}
		}(i)
	}
	wg.Wait()
	content := readFile(t, filepath.Join(dir, "renderer.log"))
	got := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if len(got) != 64 {
		t.Fatalf("line count = %d, want 64", len(got))
	}
	for _, line := range got {
		if _, ok := allowedLogLines[line]; !ok {
			t.Fatalf("corrupt line %q", line)
		}
	}
}

func TestLogAcceptsEveryAllowlistedLine(t *testing.T) {
	svc, dir := newTestLog(t)
	for line := range allowedLogLines {
		if err := svc.Log(line); err != nil {
			t.Fatalf("log allowlisted %q: %v", line, err)
		}
	}
	if got := strings.Count(readFile(t, filepath.Join(dir, "renderer.log")), "\n"); got != len(allowedLogLines) {
		t.Fatalf("wrote %d lines, want %d", got, len(allowedLogLines))
	}
}
