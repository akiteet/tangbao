package terminal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"tangbao/internal/winproc"
	"time"

	"github.com/aymanbagabas/go-pty"
)

type TerminalFrame struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
	Data string `json:"data,omitempty"`
	Code int    `json:"code,omitempty"`
}

type terminalSession struct {
	id          string
	pty         pty.Pty
	cmd         *pty.Cmd
	input       io.Writer
	output      io.Reader
	sendFrame   func(TerminalFrame) error
	cancel      chan struct{}
	cancelOnce  sync.Once
	closeOnce   sync.Once
	exitOnce    sync.Once
	done        chan struct{}
	exited      chan struct{}
	processDone chan struct{}
	cleanupDone chan struct{}
	stopping    bool // Guarded by TerminalService.mu.
	mu          sync.Mutex
	code        int
	lastActive  atomic.Int64 // UnixNano; renewed on input, resize, and PTY output.
}

func (session *terminalSession) touchActivity() {
	session.lastActive.Store(time.Now().UnixNano())
}

func (session *terminalSession) setLastActive(at time.Time) {
	session.lastActive.Store(at.UnixNano())
}

func (session *terminalSession) lastActivityTime() time.Time {
	return time.Unix(0, session.lastActive.Load())
}

type TerminalService struct {
	mu           sync.Mutex
	sessions     map[string]*terminalSession
	next         uint64
	sendFrame    func(TerminalFrame) error
	idleTimeout  time.Duration // Set before first spawn; nonpositive uses 30 minutes.
	reapInterval time.Duration // Set before first spawn; nonpositive uses one minute.
	reaperOnce   sync.Once
	reaperStop   chan struct{}
	reaperDone   chan struct{}
	closing      bool
	starting     sync.WaitGroup
}

type Service = TerminalService

// ResolveShell locates the interactive shell used by terminal sessions,
// honoring DefaultShellPreference() with safe fallback.
func ResolveShell() (string, []string, error) { return resolveTerminalShell() }

// MaxOneShotOutput is the output limit shared with engine tools.
const MaxOneShotOutput = maxOneShotOutput

type shellCandidate struct {
	name string
	path string
}

func fallbackShellCandidates(systemRoot, programFiles string) []shellCandidate {
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	if programFiles == "" {
		programFiles = `C:\Program Files`
	}
	return []shellCandidate{
		{name: "pwsh.exe", path: filepath.Join(programFiles, "PowerShell", "7", "pwsh.exe")},
		{name: "powershell.exe", path: filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")},
		{name: "cmd.exe", path: filepath.Join(systemRoot, "System32", "cmd.exe")},
	}
}

func resolveTerminalShell() (string, []string, error) {
	spec, err := ResolveInteractiveShell(DefaultShellPreference())
	if err != nil {
		return "", nil, err
	}
	return spec.Path, spec.Args, nil
}

func shellArgs(name string) []string {
	if strings.EqualFold(name, "cmd.exe") {
		return []string{"/Q"}
	}
	return []string{"-NoLogo"}
}

func (s *TerminalService) Start(cwd string, cols, rows int, emit func(TerminalFrame) error) (string, error) {
	session, err := s.start(cwd, cols, rows, emit, false)
	if err != nil {
		return "", err
	}
	return session.id, nil
}

// Stream emits the start frame before any output and waits for the terminal to exit.
func (s *TerminalService) Stream(cwd string, cols, rows int, emit func(TerminalFrame) error) error {
	return s.stream(cwd, cols, rows, emit)
}

func (s *TerminalService) stream(cwd string, cols, rows int, emit func(TerminalFrame) error) error {
	session, err := s.start(cwd, cols, rows, emit, true)
	if err != nil {
		return err
	}
	<-session.exited
	return nil
}

func (s *TerminalService) start(cwd string, cols, rows int, emit func(TerminalFrame) error, announce bool) (*terminalSession, error) {
	if emit == nil {
		emit = s.sendFrame
	}
	return s.spawn(cwd, cols, rows, emit, announce)
}

// spawn creates and starts one interactive ConPTY session, routing every frame
// through sendFn for Start and Stream.
func (s *TerminalService) spawn(cwd string, cols, rows int, sendFn func(TerminalFrame) error, announce bool) (*terminalSession, error) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return nil, errors.New("terminal service closed")
	}
	s.starting.Add(1)
	s.mu.Unlock()
	defer s.starting.Done()
	if cwd == "" {
		return nil, errors.New("terminal working directory required")
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return nil, errors.New("terminal working directory unavailable")
	}
	cwd = abs
	if cols < 1 || rows < 1 {
		return nil, errors.New("terminal dimensions must be positive")
	}
	spec, err := ResolveInteractiveShell(DefaultShellPreference())
	if err != nil {
		return nil, err
	}
	term, err := pty.New()
	if err != nil {
		return nil, err
	}
	cmd := term.Command(spec.Path, spec.Args...)
	configureTerminalCmd(cmd)
	cmd.Dir = cwd
	if NeedsChereInvoking(spec) {
		cmd.Env = append(os.Environ(), "CHERE_INVOKING=1")
	}
	if err = cmd.Start(); err != nil {
		_ = term.Close()
		return nil, err
	}
	if err = term.Resize(cols, rows); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = term.Close()
		return nil, err
	}
	var input io.Writer = term
	var output io.Reader = term
	if conpty, ok := term.(pty.ConPty); ok {
		input, output = conpty.InputPipe(), conpty.OutputPipe()
	}
	session := &terminalSession{
		pty:         term,
		cmd:         cmd,
		input:       input,
		output:      output,
		sendFrame:   sendFn,
		cancel:      make(chan struct{}),
		done:        make(chan struct{}),
		exited:      make(chan struct{}),
		processDone: make(chan struct{}),
		cleanupDone: make(chan struct{}),
	}

	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = term.Close()
		return nil, errors.New("terminal service closed")
	}
	if s.sessions == nil {
		s.sessions = make(map[string]*terminalSession)
	}
	s.next++
	id := fmt.Sprintf("terminal-%d", s.next)
	session.id = id
	session.touchActivity()
	s.sessions[id] = session
	s.startReaper() // Called while holding mu, so shutdown cannot miss the worker.
	s.mu.Unlock()
	if announce {
		if err := session.send(TerminalFrame{Type: "start", ID: id}); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			close(session.processDone)
			session.closeOnce.Do(func() { _ = term.Close() })
			s.finishSession(session)
			return nil, err
		}
	}
	go s.readSession(session)
	go s.waitSession(session)
	return session, nil
}

func (s *TerminalService) readSession(session *terminalSession) {
	buffer := make([]byte, 4096)
	for {
		n, err := session.output.Read(buffer)
		if n > 0 {
			session.touchActivity()
			_ = session.send(TerminalFrame{Type: "output", Data: string(buffer[:n])})
		}
		if err != nil {
			break
		}
	}
	close(session.done)
}

// waitSession owns cmd.Wait: the process exit is what produces the exit frame,
// so a shell that leaves its ConPTY output pipe open (pwsh does) still reports exit.
func (s *TerminalService) waitSession(session *terminalSession) {
	waitErr := session.cmd.Wait()
	close(session.processDone)
	code := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = -1
		}
	}
	session.mu.Lock()
	session.code = code
	session.mu.Unlock()
	session.closeOnce.Do(func() { _ = session.pty.Close() })
	<-session.done
	session.emitExit(code)
	s.finishSession(session)
}

// finishSession keeps the session visible until all of its cleanup is complete.
func (s *TerminalService) finishSession(session *terminalSession) {
	s.mu.Lock()
	close(session.cleanupDone)
	if s.sessions[session.id] == session {
		delete(s.sessions, session.id)
	}
	s.mu.Unlock()
}

func (session *terminalSession) send(frame TerminalFrame) error {
	if session.sendFrame != nil {
		return session.sendFrame(frame)
	}
	return nil
}

func (session *terminalSession) emitExit(code int) {
	session.exitOnce.Do(func() {
		_ = session.send(TerminalFrame{Type: "exit", Code: code})
		close(session.exited)
	})
}

// startReaper lazily starts one service-lifetime worker. Both user input/resize
// and PTY output renew activity so long-running builds, dev servers, and AI CLIs
// are not silently killed while actively producing output.
func (s *TerminalService) startReaper() {
	s.reaperOnce.Do(func() {
		s.reaperStop = make(chan struct{})
		s.reaperDone = make(chan struct{})
		timeout := s.idleTimeout
		if timeout <= 0 {
			timeout = 30 * time.Minute
		}
		interval := s.reapInterval
		if interval <= 0 {
			interval = time.Minute
		}
		go func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			defer close(s.reaperDone)
			var expired []string
			for {
				select {
				case <-s.reaperStop:
					return
				case <-ticker.C:
				}
				cutoff := time.Now().Add(-timeout)
				expired = expired[:0]
				s.mu.Lock()
				for id, session := range s.sessions {
					if !session.lastActivityTime().After(cutoff) {
						expired = append(expired, id)
					}
				}
				s.mu.Unlock()
				for _, id := range expired {
					_ = s.stop(id, cutoff)
				}
			}
		}()
	})
}

// Shutdown stops admission, interactive sessions and the idle reaper within ctx.
// It is a package function so it is not exposed through the renderer binding.
func Shutdown(ctx context.Context, s *Service) error {
	s.mu.Lock()
	if !s.closing {
		s.closing = true
		if s.reaperStop != nil {
			close(s.reaperStop)
		}
	}
	sessions := make(map[string]*terminalSession, len(s.sessions))
	for id, session := range s.sessions {
		sessions[id] = session
	}
	reaperDone := s.reaperDone
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for id, session := range sessions {
			wg.Add(1)
			go func(id string, session *terminalSession) {
				defer wg.Done()
				// Another caller may already own Stop; cleanupDone joins all cleanup.
				_ = s.Stop(id)
				<-session.cleanupDone
			}(id, session)
		}
		wg.Wait()
		s.starting.Wait()
		if reaperDone != nil {
			<-reaperDone
		}
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("terminal cleanup incomplete: %w", ctx.Err())
	}
}

func (s *TerminalService) take(id string, idleBefore time.Time) *terminalSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[id]
	if session == nil || session.stopping || (!idleBefore.IsZero() && session.lastActivityTime().After(idleBefore)) {
		return nil
	}
	session.stopping = true
	return session
}

func (s *TerminalService) get(id string) (*terminalSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[id]
	if session == nil || session.stopping {
		return nil, errors.New("terminal session not found")
	}
	select {
	case <-session.processDone:
		return nil, errors.New("terminal session not found")
	default:
	}
	session.touchActivity()
	return session, nil
}

func (s *TerminalService) Write(id, data string) error {
	session, err := s.get(id)
	if err != nil {
		return err
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	_, err = io.WriteString(session.input, data)
	return err
}

func (s *TerminalService) Resize(id string, cols, rows int) error {
	if cols < 1 || rows < 1 {
		return errors.New("terminal dimensions must be positive")
	}
	session, err := s.get(id)
	if err != nil {
		return err
	}
	return session.pty.Resize(cols, rows)
}

func (s *TerminalService) Stop(id string) error {
	return s.stop(id, time.Time{})
}

func (s *TerminalService) stop(id string, idleBefore time.Time) error {
	// Recheck activity under the same lock as claiming: input arriving after the
	// reaper's scan must not be killed using a stale idle timestamp.
	session := s.take(id, idleBefore)
	if session == nil {
		return nil
	}
	session.cancelOnce.Do(func() { close(session.cancel) })
	_ = session.cmd.Process.Kill()
	select {
	case <-session.cleanupDone:
	case <-time.After(2 * time.Second):
	}

	return nil
}

// maxOneShotOutput caps the bytes a one-shot command may emit so a runaway
// command cannot exhaust memory before the timeout kills it.
const maxOneShotOutput = 1 << 20

// oneShotTimeout is the bash tool's hard deadline: a command that outlives it
// is killed and reported, never left running.
const oneShotTimeout = 60 * time.Second

// oneShotOutput retains a bounded prefix while continuing to drain command output.
// stdout and stderr may write concurrently when stderr is also captured separately.
type oneShotOutput struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (o *oneShotOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if remaining := o.limit - o.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = o.buf.Write(p)
	}
	return n, nil
}

// RunOneShot executes a shell command without a PTY or command echo. Output is
// combined and capped; cancellation and the hard deadline terminate the shell.
func (s *TerminalService) RunOneShot(ctx context.Context, cwd, command string) (string, error) {
	if strings.TrimSpace(command) == "" {
		return "", errors.New("command required")
	}
	if cwd == "" {
		return "", errors.New("terminal working directory required")
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return "", errors.New("terminal working directory unavailable")
	}
	spec, err := ResolveAgentToolShell(DefaultShellPreference())
	if err != nil {
		return "", err
	}
	args, err := BuildAgentCommandArgs(spec, command, false)
	if err != nil {
		return "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, oneShotTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, spec.Path, args...)
	winproc.Hide(cmd)
	cmd.Dir = abs
	if NeedsChereInvoking(spec) {
		cmd.Env = append(os.Environ(), "CHERE_INVOKING=1")
	}
	// Descendants can inherit the output pipes; do not let them block cancellation.
	cmd.WaitDelay = time.Second
	output := &oneShotOutput{limit: maxOneShotOutput}
	stderr := &oneShotOutput{limit: 4096}
	cmd.Stdout = output
	cmd.Stderr = io.MultiWriter(output, stderr)
	err = cmd.Run()
	out := output.buf.String()
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if runCtx.Err() != nil {
		return out, errors.New("command timed out after 60s")
	}
	if err != nil {
		if summary := strings.TrimSpace(stderr.buf.String()); summary != "" {
			return out, fmt.Errorf("command failed: %w: %s", err, summary)
		}
		return out, fmt.Errorf("command failed: %w", err)
	}
	return out, nil
}
