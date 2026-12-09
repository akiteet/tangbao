package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Diagnostic lines the renderer may log. The set is a closed allowlist of
// fixed literals: renderer.log must never receive user data, file paths,
// URLs, request ids, exception text or credentials. Adding a line is a
// deliberate host-side change, not something the page can decide.
//
// The boot pair is the one exception to the "BRIDGE <CATEGORY>: <detail>"
// shape: it is the first line a user reads, so it stays unprefixed and
// human-readable, exactly "boot host=true" or "boot host=false".
const (
	LogBootHostPresent   = "boot host=true"
	LogBootHostMissing   = "boot host=false"
	LogDetectHostPresent = "BRIDGE DETECT: host-present"
	LogDetectHostMissing = "BRIDGE DETECT: host-missing"
	LogDetectInvokeFail  = "BRIDGE DETECT: invoke-failed"
	LogBindOK            = "BRIDGE BIND: ok"
	LogBindFailed        = "BRIDGE BIND: failed"
	LogChannelOpen       = "BRIDGE CHANNEL: open"
	LogChannelClosed     = "BRIDGE CHANNEL: closed"
	LogChannelError      = "BRIDGE CHANNEL: error"
	LogEventDelivered    = "BRIDGE EVENT: delivered"
	LogEventDropped      = "BRIDGE EVENT: dropped"
	LogFallbackStreamSim = "BRIDGE FALLBACK: stream-sim"
	LogFallbackChannel   = "BRIDGE FALLBACK: channel-unavailable"
	LogFallbackHostCall  = "BRIDGE FALLBACK: host-invoke-failed"
)

// logRendererMaxBytes bounds renderer.log. One previous file is kept as
// renderer.log.1, so a renderer stuck in a boot loop can never fill the
// data directory.
const (
	logRendererName     = "renderer.log"
	logRendererMaxBytes = 128 << 10
)

// errLogMessageNotAllowed is the only error Log returns. It is a fixed
// sentence on purpose: echoing the refused input would put the very bytes
// the allowlist exists to keep out into an error surface (and any log that
// prints it).
var errLogMessageNotAllowed = errors.New("log message not allowed")

var allowedLogLines = map[string]struct{}{
	LogBootHostPresent:   {},
	LogBootHostMissing:   {},
	LogDetectHostPresent: {},
	LogDetectHostMissing: {},
	LogDetectInvokeFail:  {},
	LogBindOK:            {},
	LogBindFailed:        {},
	LogChannelOpen:       {},
	LogChannelClosed:     {},
	LogChannelError:      {},
	LogEventDelivered:    {},
	LogEventDropped:      {},
	LogFallbackStreamSim: {},
	LogFallbackChannel:   {},
	LogFallbackHostCall:  {},
}

// LogService appends fixed bridge diagnostics to <dir>/renderer.log, the
// same data root as state.json and sessions (%APPDATA%/糖包 on Windows).
// The file is append-only, capped at 128 KiB with a single renderer.log.1
// generation, and only accepts the fixed literals in allowedLogLines.
type LogService struct {
	dir string
	// limit overrides the 128 KiB cap; tests set it to exercise rotation
	// without writing 128 KiB.
	limit int
	mu    sync.Mutex
}

// Log appends one diagnostic line. Trailing spaces, tabs and CR/LF are
// trimmed so a caller cannot smuggle a second line or blank padding in;
// anything that is not one of the fixed allowlisted literals is refused with
// the fixed error "log message not allowed" and nothing is written. The
// rejection never echoes its input.
func (s *LogService) Log(line string) error {
	line = strings.TrimRight(line, " \t\r\n")
	if _, ok := allowedLogLines[line]; !ok {
		return errLogMessageNotAllowed
	}
	limit := s.limit
	if limit <= 0 {
		limit = logRendererMaxBytes
	}
	payload := line + "\n"

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(s.dir, logRendererName)
	size := 0
	if info, err := os.Stat(path); err == nil {
		size = int(info.Size())
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if size > 0 && size+len(payload) > limit {
		if err := os.Remove(path + ".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(path, path+".1"); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(payload)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
