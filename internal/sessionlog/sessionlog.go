// Package sessionlog reads and appends native session journals.
package sessionlog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"tangbao/agent"
	"tangbao/internal/events"
)

// MaxRecordLineBytes bounds a single JSONL line read by Visit/Read to prevent unbounded OOM.
const MaxRecordLineBytes = 16 << 20

// ErrRecordTooLarge indicates a JSONL record line exceeds MaxRecordLineBytes.
var ErrRecordTooLarge = errors.New("sessionlog: record line exceeds maximum length")

type pathLockEntry struct {
	mu   sync.Mutex
	refs int
}

var pathLocks = struct {
	sync.Mutex
	entries map[string]*pathLockEntry
}{
	entries: make(map[string]*pathLockEntry),
}

func canonicalLockPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	} else if dirResolved, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(dirResolved, filepath.Base(abs))
	}
	if runtime.GOOS == "windows" {
		abs = strings.ToLower(abs)
	}
	return abs
}

func acquirePathLock(path string) func() {
	key := canonicalLockPath(path)
	pathLocks.Lock()
	entry, ok := pathLocks.entries[key]
	if !ok {
		entry = &pathLockEntry{}
		pathLocks.entries[key] = entry
	}
	entry.refs++
	pathLocks.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		pathLocks.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(pathLocks.entries, key)
		}
		pathLocks.Unlock()
	}
}

type ToolActivity struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Title     string          `json:"title,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Status    string          `json:"status,omitempty"`
	Output    string          `json:"output,omitempty"`
}

// UsageDetail records provider-reported cache and context data for a completed turn.
type UsageDetail struct {
	UnreportedInput *int `json:"unreported_input,omitempty"`
	CacheRead       int  `json:"cache_read,omitempty"`
	CacheWrite      int  `json:"cache_write,omitempty"`
	ContextUsed     int  `json:"context_used,omitempty"`
	ContextWindow   int  `json:"context_window,omitempty"`
}

// MeasuredMisses excludes requests without cache telemetry. Older journals
// omitted explicit zero counters, so only nonzero cache counts prove coverage.
func (u *UsageDetail) MeasuredMisses(total int) int {
	if u == nil {
		return 0
	}
	unknown := 0
	if u.UnreportedInput != nil {
		unknown = max(0, *u.UnreportedInput)
	} else if u.CacheRead == 0 && u.CacheWrite == 0 {
		return 0
	}
	return max(0, total-max(0, u.CacheRead)-max(0, u.CacheWrite)-unknown)
}

type Record struct {
	Usage *UsageDetail `json:"usage,omitempty"`
	agent.Message
	ToolActivity []ToolActivity          `json:"tool_activity,omitempty"`
	Widgets      []events.WidgetRef      `json:"widgets,omitempty"`
	ADEAction    *events.ADEActionRecord `json:"ade_action,omitempty"`
	RelayDepth   int                     `json:"relay_depth,omitempty"`
	InputTokens  int                     `json:"input_tokens,omitempty"`
	OutputTokens int                     `json:"output_tokens,omitempty"`
	Timestamp    json.RawMessage         `json:"timestamp,omitempty"`
	Line         []byte                  `json:"-"`
	Offset       int64                   `json:"-"` // Byte offset of Line in the journal.
}

// Read decodes valid records without modifying the journal.
func Read(path string) ([]Record, int, error) {
	var records []Record
	malformed, err := Visit(path, func(record Record) error {
		records = append(records, record)
		return nil
	})
	if err != nil {
		return nil, malformed, err
	}
	return records, malformed, nil
}

// Visit decodes records in file order and stops if the callback returns an error.
func Visit(path string, visit func(Record) error) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 64*1024)
	var offset int64
	malformed := 0
	for {
		line, readErr := readLineBounded(reader, MaxRecordLineBytes)
		if readErr != nil && readErr != io.EOF {
			return malformed, readErr
		}
		if len(bytes.TrimSpace(line)) != 0 {
			var record Record
			if err := json.Unmarshal(line, &record); err != nil || !validRecord(record) {
				malformed++
			} else {
				record.Line, record.Offset = line, offset
				if err := visit(record); err != nil {
					return malformed, err
				}
			}
		}
		offset += int64(len(line))
		if readErr == io.EOF {
			break
		}
	}
	if malformed > 0 {
		log.Printf("native session: skipped %d malformed records in %s", malformed, path)
	}
	return malformed, nil
}

func readLineBounded(reader *bufio.Reader, maxBytes int) ([]byte, error) {
	var line []byte
	for {
		frag, err := reader.ReadSlice('\n')
		if len(line)+len(frag) > maxBytes {
			return nil, fmt.Errorf("%w (%d bytes limit)", ErrRecordTooLarge, maxBytes)
		}
		if len(frag) > 0 {
			line = append(line, frag...)
		}
		if err == nil {
			return line, nil
		}
		if err == io.EOF {
			return line, io.EOF
		}
		if err != bufio.ErrBufferFull {
			return nil, err
		}
	}
}

func validMessage(m agent.Message) bool {
	return m.IsConversation() || (m.Role == "system" && (m.Name == agent.ContextSummaryName || m.Name == agent.PinnedFactsName))
}

func validRecord(r Record) bool {
	return validMessage(r.Message) || (r.ADEAction != nil && r.ADEAction.Validate() == nil)
}

// Append routes ledger markers to the tool ledger; other messages repair an
// incomplete final fragment and append to the existing conversation journal.
func Append(path string, m agent.Message) error {
	return AppendRecord(path, Record{Message: m})
}

// AppendRecord appends a message with optional journal metadata.
func AppendRecord(path string, message Record) error {
	return appendRecord(path, &message)
}

// AppendIndexed appends a journal record and returns its canonical byte offset.
func AppendIndexed(path string, m agent.Message) (Record, error) {
	return AppendRecordIndexed(path, Record{Message: m})
}

// AppendRecordIndexed appends a journal record with metadata and returns its canonical byte offset.
func AppendRecordIndexed(path string, record Record) (Record, error) {
	err := appendRecord(path, &record)
	return record, err
}

func appendRecord(path string, message *Record) (result error) {
	m := message.Message
	if m.Role == "system" && m.Name == agent.LedgerMarker {
		var record agent.ToolLedgerRecord
		if err := json.Unmarshal([]byte(m.Content), &record); err != nil {
			return err
		}
		return AppendLedger(path, record)
	}
	if !validRecord(*message) {
		return errors.New("invalid native message role")
	}
	if len(message.Images) > 0 && len(message.Attachments) == 0 {
		files, err := storeLegacyImages(path, message.Images)
		if err != nil {
			return err
		}
		message.Attachments = files
	}
	if len(message.Images) > 0 && len(m.Attachments) != 0 {
		message.Message.DropImages()
	}
	message.Images = nil
	message.AttachmentText = ""
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	unlock := acquirePathLock(path)
	defer unlock()
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() > 0 {
		end := info.Size()
		pos := end
		var b [1]byte
		if _, err := f.ReadAt(b[:], end-1); err != nil {
			return err
		}
		if b[0] != '\n' {
			for pos > 0 {
				if _, err := f.ReadAt(b[:], pos-1); err != nil {
					return err
				}
				if b[0] == '\n' {
					break
				}
				pos--
			}
			tail := make([]byte, end-pos)
			if _, err := f.ReadAt(tail, pos); err != nil {
				return err
			}
			if !json.Valid(tail) && len(bytes.TrimSpace(tail)) > 0 {
				if err := f.Truncate(pos); err != nil {
					return err
				}
			} else {
				if _, err := f.Seek(0, io.SeekEnd); err != nil {
					return err
				}
				if n, err := f.Write([]byte{'\n'}); err != nil {
					return err
				} else if n != 1 {
					return io.ErrShortWrite
				}
			}
		}
	}
	offset, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	message.Offset = offset
	data = append(data, '\n')
	n, err := f.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return f.Sync()
}
