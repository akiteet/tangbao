package codeipc

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

var (
	ErrMirrorSessionNotFound = errors.New("codeipc: terminal mirror session not found")
	ErrMirrorUnavailable     = errors.New("codeipc: terminal mirror unavailable (libghostty-vt not loaded)")
)

// Mirror matches github.com/egoist/mygo/plugins/terminal.Mirror without
// importing mygo into internal/codeipc (preserving the mygo host import boundary).
type Mirror interface {
	Frame() (frame []byte, due bool)
	Reset()
	Close()
}

// MirrorTerminal matches github.com/egoist/mygo/plugins/terminal.Terminal's
// server-side hosting methods.
type MirrorTerminal interface {
	NewMirror() (Mirror, error)
	Write(p []byte) (int, error)
	Resize(cols, rows int) error
	Close() error
}

type hostedTerminal struct {
	id   string
	term MirrorTerminal
}

// MirrorHost manages long-lived Ghostty terminal sessions inside tangbaod.
// Closing a client connection detaches its Mirror without stopping the terminal;
// reconnecting attaches a fresh Mirror that immediately emits a full screen +
// scrollback redraw frame.
type MirrorHost struct {
	mu            sync.Mutex
	sessions      map[string]*hostedTerminal
	frameInterval time.Duration
}

// NewMirrorHost creates a MirrorHost with the given frame polling interval
// (defaults to 16ms when <= 0).
func NewMirrorHost(frameInterval time.Duration) *MirrorHost {
	if frameInterval <= 0 {
		frameInterval = 16 * time.Millisecond
	}
	return &MirrorHost{
		sessions:      make(map[string]*hostedTerminal),
		frameInterval: frameInterval,
	}
}

// Start registers a live MirrorTerminal under sessionID. If a session with
// sessionID already exists, it is kept alive (idempotent).
func (h *MirrorHost) Start(sessionID string, factory func() (MirrorTerminal, error)) error {
	h.mu.Lock()
	if _, exists := h.sessions[sessionID]; exists {
		h.mu.Unlock()
		return nil
	}
	h.mu.Unlock()

	if factory == nil {
		return ErrMirrorUnavailable
	}
	term, err := factory()
	if err != nil {
		return err
	}

	h.mu.Lock()
	if _, exists := h.sessions[sessionID]; exists {
		h.mu.Unlock()
		_ = term.Close()
		return nil
	}
	h.sessions[sessionID] = &hostedTerminal{id: sessionID, term: term}
	h.mu.Unlock()
	return nil
}

// Attach connects a client stream (e.g. a Named Pipe connection) to sessionID.
// It creates a fresh Mirror (so reconnecting clients get a full initial frame
// restoring screen, alt-screen, and scrollback), forwards client input to the
// terminal, and detaches cleanly when conn closes or ctx is canceled WITHOUT
// closing the underlying MirrorTerminal.
func (h *MirrorHost) Attach(ctx context.Context, sessionID string, conn io.ReadWriteCloser) error {
	h.mu.Lock()
	ht, ok := h.sessions[sessionID]
	h.mu.Unlock()
	if !ok {
		return ErrMirrorSessionNotFound
	}

	mirror, err := ht.term.NewMirror()
	if err != nil {
		return err
	}
	defer mirror.Close()

	attachCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Forward client keystrokes -> terminal stdin.
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer cancel()
		buf := make([]byte, 4096)
		for {
			n, rErr := conn.Read(buf)
			if n > 0 {
				if _, wErr := ht.term.Write(buf[:n]); wErr != nil {
					return
				}
			}
			if rErr != nil {
				return
			}
		}
	}()

	// Emit initial full frame immediately on attach/reconnect.
	if frame, _ := mirror.Frame(); len(frame) > 0 {
		if _, wErr := conn.Write(frame); wErr != nil {
			_ = conn.Close()
			<-readDone
			return nil
		}
	}

	ticker := time.NewTicker(h.frameInterval)
	defer ticker.Stop()

	for {
		select {
		case <-attachCtx.Done():
			_ = conn.Close()
			<-readDone
			return nil
		case <-ticker.C:
			frame, _ := mirror.Frame()
			if len(frame) > 0 {
				if _, wErr := conn.Write(frame); wErr != nil {
					_ = conn.Close()
					<-readDone
					return nil
				}
			}
		}
	}
}

// Resize forwards a client resize request to the hosted terminal.
func (h *MirrorHost) Resize(sessionID string, cols, rows int) error {
	h.mu.Lock()
	ht, ok := h.sessions[sessionID]
	h.mu.Unlock()
	if !ok {
		return ErrMirrorSessionNotFound
	}
	return ht.term.Resize(cols, rows)
}

// HasSession reports whether sessionID is currently hosted and alive.
func (h *MirrorHost) HasSession(sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.sessions[sessionID]
	return ok
}

// CloseSession explicitly terminates a hosted terminal session.
func (h *MirrorHost) CloseSession(sessionID string) error {
	h.mu.Lock()
	ht, ok := h.sessions[sessionID]
	if ok {
		delete(h.sessions, sessionID)
	}
	h.mu.Unlock()
	if !ok {
		return nil
	}
	return ht.term.Close()
}

// CloseAll terminates all hosted terminal sessions (e.g. during daemon shutdown).
func (h *MirrorHost) CloseAll() error {
	h.mu.Lock()
	all := make([]*hostedTerminal, 0, len(h.sessions))
	for _, ht := range h.sessions {
		all = append(all, ht)
	}
	h.sessions = make(map[string]*hostedTerminal)
	h.mu.Unlock()

	var firstErr error
	for _, ht := range all {
		if err := ht.term.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
