package terminal

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func nextTerminalExit(t *testing.T, frames <-chan TerminalFrame) {
	t.Helper()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case frame := <-frames:
			if frame.Type == "exit" {
				return
			}
		case <-timer.C:
			t.Fatal("terminal exit frame timeout")
		}
	}
}

func TestTerminalOutputAndExit(t *testing.T) {
	frames := make(chan TerminalFrame, 32)
	svc := &TerminalService{sendFrame: func(frame TerminalFrame) error { frames <- frame; return nil }}
	id, err := svc.Start(t.TempDir(), 100, 30, nil)
	if err != nil {
		t.Fatalf("start ConPTY: %v", err)
	}
	if err = svc.Resize(id, 110, 32); err != nil {
		t.Fatalf("resize ConPTY: %v", err)
	}
	if err = svc.Write(id, "echo LANE-PROBE\r\n"); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(15 * time.Second)
	gotOutput := false
	for !gotOutput {
		select {
		case frame := <-frames:
			gotOutput = frame.Type == "output" && strings.Contains(frame.Data, "LANE-PROBE")
		case <-deadline.C:
			_ = svc.Stop(id)
			t.Fatal("terminal output timeout")
		}
	}
	if err = svc.Write(id, "exit\r\n"); err != nil {
		t.Fatal(err)
	}
	nextTerminalExit(t, frames)
	if err = svc.Stop(id); err != nil {
		t.Fatalf("Stop after natural exit: %v", err)
	}

	abruptFrames := make(chan TerminalFrame, 32)
	svc = &TerminalService{sendFrame: func(frame TerminalFrame) error { abruptFrames <- frame; return nil }}
	id, err = svc.Start(t.TempDir(), 100, 30, nil)
	if err != nil {
		t.Fatalf("start second ConPTY: %v", err)
	}
	if err = svc.Stop(id); err != nil {
		t.Fatalf("abrupt Stop: %v", err)
	}
	nextTerminalExit(t, abruptFrames)
	if err = svc.Stop(id); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestTerminalStreamLifecycle(t *testing.T) {
	frames := make(chan TerminalFrame, 32)
	svc := &TerminalService{sendFrame: func(frame TerminalFrame) error { frames <- frame; return nil }}
	finished := make(chan error, 1)
	cwd := t.TempDir()
	go func() { finished <- svc.stream(cwd, 100, 30, nil) }()

	var id string
	select {
	case frame := <-frames:
		if frame.Type != "start" || frame.ID == "" {
			t.Fatalf("first stream frame = %+v, want start with session ID", frame)
		}
		id = frame.ID
	case <-time.After(15 * time.Second):
		t.Fatal("terminal start frame timeout")
	}
	defer func() { _ = svc.Stop(id) }()
	select {
	case err := <-finished:
		t.Fatalf("stream returned before terminal exit: %v", err)
	default:
	}
	if err := svc.Write(id, "echo STREAM-PROBE\r\n"); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for !strings.Contains(output.String(), "STREAM-PROBE") {
		select {
		case frame := <-frames:
			if frame.Type == "output" {
				output.WriteString(frame.Data)
			}
		case <-timer.C:
			t.Fatal("terminal output timeout")
		}
	}
	if err := svc.Stop(id); err != nil {
		t.Fatal(err)
	}
	nextTerminalExit(t, frames)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("stream returned error: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("stream did not finish after stop")
	}
}

func startTerminalForIdleTest(t *testing.T, timeout, interval time.Duration) (*TerminalService, *terminalSession, <-chan TerminalFrame) {
	t.Helper()
	frames := make(chan TerminalFrame, 8)
	svc := &TerminalService{
		idleTimeout:  timeout,
		reapInterval: interval,
		sendFrame: func(frame TerminalFrame) error {
			if frame.Type == "exit" {
				frames <- frame
			}
			return nil
		},
	}
	id, err := svc.Start(t.TempDir(), 100, 30, nil)
	if err != nil {
		t.Fatalf("start ConPTY: %v", err)
	}
	svc.mu.Lock()
	session := svc.sessions[id]
	svc.mu.Unlock()
	if session == nil {
		t.Fatal("terminal disappeared before test setup")
	}
	t.Cleanup(func() {
		if err := svc.Stop(id); err != nil {
			t.Errorf("cleanup Stop: %v", err)
		}
		select {
		case <-session.exited:
		case <-time.After(5 * time.Second):
			t.Error("terminal did not exit during cleanup")
		}
	})
	return svc, session, frames
}

func TestTerminalIdleReaped(t *testing.T) {
	svc, session, frames := startTerminalForIdleTest(t, 200*time.Millisecond, 10*time.Millisecond)
	nextTerminalExit(t, frames)
	if _, err := svc.get(session.id); err == nil {
		t.Fatal("idle terminal remains registered after exit")
	}
	select {
	case <-session.done:
	case <-time.After(5 * time.Second):
		t.Fatal("reaped terminal output pipe is still open")
	}
}

func TestTerminalWriteRenewsIdle(t *testing.T) {
	timeout := 300 * time.Millisecond
	svc, session, frames := startTerminalForIdleTest(t, timeout, 10*time.Millisecond)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	activeUntil := time.NewTimer(3 * timeout)
	defer activeUntil.Stop()
	for {
		if err := svc.Write(session.id, "echo ACTIVE\r\n"); err != nil {
			t.Fatalf("active terminal was reaped: %v", err)
		}
		select {
		case frame := <-frames:
			t.Fatalf("active terminal exited: %+v", frame)
		case <-ticker.C:
		case <-activeUntil.C:
			nextTerminalExit(t, frames)
			if _, err := svc.get(session.id); err == nil {
				t.Fatal("terminal not reclaimed after writes stopped")
			}
			return
		}
	}
}

func TestTerminalActivityPreventsStaleReap(t *testing.T) {
	for _, operation := range []string{"write", "resize"} {
		t.Run(operation, func(t *testing.T) {
			svc, session, frames := startTerminalForIdleTest(t, time.Hour, time.Hour)
			cutoff := time.Now().Add(-time.Second)
			svc.mu.Lock()
			session.setLastActive(cutoff.Add(-time.Second))
			svc.mu.Unlock()
			var err error
			if operation == "write" {
				err = svc.Write(session.id, "echo RENEW\r\n")
			} else {
				err = svc.Resize(session.id, 110, 32)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.stop(session.id, cutoff); err != nil {
				t.Fatal(err)
			}
			svc.mu.Lock()
			registered := svc.sessions[session.id] == session
			svc.mu.Unlock()
			if !registered {
				t.Fatal("stale reaper scan killed a renewed terminal")
			}
			select {
			case frame := <-frames:
				t.Fatalf("renewed terminal exited: %+v", frame)
			default:
			}
		})
	}
}

func TestTerminalOutputRenewsIdle(t *testing.T) {
	idleSince := time.Now().Add(-time.Hour)
	var output strings.Builder
	session := &terminalSession{
		output: strings.NewReader("active dev server output"),
		done:   make(chan struct{}),
		sendFrame: func(frame TerminalFrame) error {
			output.WriteString(frame.Data)
			return nil
		},
	}
	session.setLastActive(idleSince)
	svc := &TerminalService{}
	svc.readSession(session)
	if output.String() != "active dev server output" {
		t.Fatalf("output = %q", output.String())
	}
	if !session.lastActivityTime().After(idleSince) {
		t.Fatal("PTY output did not renew idle timeout")
	}
}

func TestTerminalShellArgsAndFallbackPaths(t *testing.T) {
	for _, name := range []string{"pwsh.exe", "powershell.exe"} {
		args := shellArgs(name)
		hasNoLogo := false
		for _, a := range args {
			if strings.EqualFold(a, "-NoProfile") {
				t.Fatalf("interactive shellArgs(%q) must not hardcode -NoProfile: %v", name, args)
			}
			if strings.EqualFold(a, "-NoLogo") {
				hasNoLogo = true
			}
		}
		if !hasNoLogo {
			t.Fatalf("interactive shellArgs(%q) missing -NoLogo: %v", name, args)
		}
	}
	if args := shellArgs("cmd.exe"); len(args) != 1 || args[0] != "/Q" {
		t.Fatalf("shellArgs(cmd.exe) = %v, want [/Q]", args)
	}

	candidates := fallbackShellCandidates(`C:\Windows`, `C:\Program Files`)
	if len(candidates) != 3 {
		t.Fatalf("fallbackShellCandidates len = %d, want 3", len(candidates))
	}
	wantPaths := []string{
		filepath.Join(`C:\Program Files`, "PowerShell", "7", "pwsh.exe"),
		filepath.Join(`C:\Windows`, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"),
		filepath.Join(`C:\Windows`, "System32", "cmd.exe"),
	}
	for i, want := range wantPaths {
		if candidates[i].path != want {
			t.Fatalf("candidate[%d].path = %q, want %q", i, candidates[i].path, want)
		}
	}
}

func TestTerminalExitedSessionNotReaped(t *testing.T) {
	svc, session, frames := startTerminalForIdleTest(t, time.Hour, time.Hour)
	if err := svc.Write(session.id, "exit\r\n"); err != nil {
		t.Fatal(err)
	}
	nextTerminalExit(t, frames)
	if _, err := svc.get(session.id); err == nil {
		t.Fatal("naturally exited terminal remains registered")
	}
	if err := svc.stop(session.id, time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := svc.Stop(session.id); err != nil {
		t.Fatal(err)
	}
	select {
	case frame := <-frames:
		t.Fatalf("exited terminal emitted another frame: %+v", frame)
	default:
	}
}

func TestTerminalConcurrentStop(t *testing.T) {
	svc, session, frames := startTerminalForIdleTest(t, time.Hour, time.Hour)
	start := make(chan struct{})
	results := make(chan error, 17)
	var workers sync.WaitGroup
	for range 16 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			results <- svc.Stop(session.id)
		}()
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		<-start
		results <- svc.stop(session.id, time.Now().Add(2*time.Hour))
	}()
	close(start)
	workers.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatalf("concurrent Stop: %v", err)
		}
	}
	nextTerminalExit(t, frames)
	if _, err := svc.get(session.id); err == nil {
		t.Fatal("stopped terminal remains registered")
	}
	select {
	case frame := <-frames:
		t.Fatalf("concurrent Stop emitted duplicate exit: %+v", frame)
	default:
	}
}

func TestTerminalRunOneShotAndCancel(t *testing.T) {
	shell, _, err := resolveTerminalShell()
	if err != nil {
		t.Fatal(err)
	}
	commandForShell := func(powershell, cmd string) string {
		if strings.EqualFold(filepath.Base(shell), "cmd.exe") {
			return cmd
		}
		return powershell
	}
	svc := &TerminalService{}
	cwd := t.TempDir()

	t.Run("output without command echo", func(t *testing.T) {
		out, err := svc.RunOneShot(context.Background(), cwd, "echo GO-ONESHOT")
		if err != nil {
			t.Fatalf("RunOneShot: %v", err)
		}
		if strings.TrimSpace(out) != "GO-ONESHOT" {
			t.Fatalf("RunOneShot output = %q, want only GO-ONESHOT", out)
		}
	})

	t.Run("working directory", func(t *testing.T) {
		command := commandForShell("[Console]::Out.Write((Get-Location).Path)", "cd")
		out, err := svc.RunOneShot(context.Background(), cwd, command)
		if err != nil {
			t.Fatalf("RunOneShot: %v", err)
		}
		if !strings.EqualFold(strings.TrimSpace(out), cwd) {
			t.Fatalf("working directory = %q, want %q", out, cwd)
		}
	})

	t.Run("nonzero exit includes stderr", func(t *testing.T) {
		command := commandForShell(
			"[Console]::Out.WriteLine('GO-STDOUT'); [Console]::Error.WriteLine('GO-STDERR'); exit 7",
			"echo GO-STDOUT & echo GO-STDERR 1>&2 & exit /b 7",
		)
		out, err := svc.RunOneShot(context.Background(), cwd, command)
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
			t.Fatalf("error = %v, want exit code 7", err)
		}
		if !strings.Contains(err.Error(), "GO-STDERR") {
			t.Fatalf("error = %v, want stderr summary", err)
		}
		if !strings.Contains(out, "GO-STDOUT") || !strings.Contains(out, "GO-STDERR") {
			t.Fatalf("combined output = %q", out)
		}
	})

	t.Run("context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		timer := time.AfterFunc(time.Second, cancel)
		defer timer.Stop()
		command := commandForShell("Start-Sleep -Seconds 120", "for /L %i in (0,0,1) do @rem")
		start := time.Now()
		_, err := svc.RunOneShot(ctx, cwd, command)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("cancel path took %v, want prompt kill", elapsed)
		}
	})

	t.Run("output limit retains prefix and stderr summary", func(t *testing.T) {
		command := commandForShell(
			"[Console]::Out.Write(('x' * 1052672)); [Console]::Error.WriteLine('GO-AFTER-LIMIT'); exit 9",
			"(for /L %i in (1,1,4112) do @<nul set /p="+strings.Repeat("x", 256)+") & echo GO-AFTER-LIMIT 1>&2 & exit /b 9",
		)
		out, err := svc.RunOneShot(context.Background(), cwd, command)
		if err == nil || !strings.Contains(err.Error(), "GO-AFTER-LIMIT") {
			t.Fatalf("error = %v, want stderr after output limit", err)
		}
		if out != strings.Repeat("x", maxOneShotOutput) {
			t.Fatalf("output length = %d, want exactly %d retained x bytes", len(out), maxOneShotOutput)
		}
	})
}

func TestShutdownStopsReaperAndIsRepeatable(t *testing.T) {
	svc := &TerminalService{}
	svc.mu.Lock()
	svc.startReaper()
	done := svc.reaperDone
	svc.mu.Unlock()
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := Shutdown(ctx, svc)
		cancel()
		if err != nil {
			t.Fatalf("Shutdown %d: %v", i, err)
		}
	}
	select {
	case <-done:
	default:
		t.Fatal("reaper still running")
	}
	svc.mu.Lock()
	closing := svc.closing
	svc.mu.Unlock()
	if !closing {
		t.Fatal("terminal admission remains open")
	}
}

func TestTerminalStopRemovesSessionAndShutdownReturns(t *testing.T) {
	svc, session, _ := startTerminalForIdleTest(t, time.Hour, time.Hour)
	if err := svc.Stop(session.id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-session.processDone:
	case <-time.After(15 * time.Second):
		t.Fatal("stopped process did not exit")
	}
	deadline := time.After(5 * time.Second)
	for {
		svc.mu.Lock()
		_, exists := svc.sessions[session.id]
		svc.mu.Unlock()
		if !exists {
			break
		}
		select {
		case <-deadline:
			t.Fatal("stopped session remains in map")
		case <-time.After(time.Millisecond):
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := Shutdown(ctx, svc); err != nil {
		t.Fatalf("Shutdown after Stop: %v", err)
	}
}

func TestShutdownWaitsForAlreadyStoppingSession(t *testing.T) {
	processDone := make(chan struct{})
	cleanupDone := make(chan struct{})
	session := &terminalSession{id: "stopping", stopping: true, processDone: processDone, cleanupDone: cleanupDone}
	svc := &TerminalService{sessions: map[string]*terminalSession{session.id: session}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- Shutdown(ctx, svc) }()
	select {
	case err := <-result:
		t.Fatalf("Shutdown returned before process exit: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(processDone)
	close(cleanupDone)
	if err := <-result; err != nil {
		t.Fatalf("Shutdown of already-stopping session: %v", err)
	}
}

func TestShutdownDuringFailedStartFrame(t *testing.T) {
	svc := &TerminalService{}
	entered, release := make(chan struct{}), make(chan struct{})
	startResult := make(chan error, 1)
	cwd := t.TempDir()
	go func() {
		startResult <- svc.Stream(cwd, 80, 24, func(frame TerminalFrame) error {
			if frame.Type == "start" {
				close(entered)
				<-release
				return errors.New("start delivery failed")
			}
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("start frame not reached")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- Shutdown(ctx, svc) }()
	for {
		svc.mu.Lock()
		closing := svc.closing
		svc.mu.Unlock()
		if closing {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("shutdown did not start")
		case <-time.After(time.Millisecond):
		}
	}
	close(release)
	if err := <-startResult; err == nil {
		t.Fatal("expected start failure")
	}
	if err := <-result; err != nil {
		t.Fatalf("shutdown after failed start: %v", err)
	}
}

func TestShutdownWaitsForExitCallback(t *testing.T) {
	svc := &TerminalService{}
	entered, release := make(chan struct{}), make(chan struct{})
	id, err := svc.Start(t.TempDir(), 80, 24, func(frame TerminalFrame) error {
		if frame.Type == "exit" {
			close(entered)
			<-release
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = svc.Stop(id) }()
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		close(release)
		t.Fatal("exit callback not reached")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	err = Shutdown(ctx, svc)
	cancel()
	if err == nil {
		close(release)
		t.Fatal("shutdown returned before exit callback finished")
	}
	close(release)
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := Shutdown(ctx, svc); err != nil {
		t.Fatalf("shutdown after callback: %v", err)
	}
}
