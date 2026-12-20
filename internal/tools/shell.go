package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"tangbao/internal/terminal"
	"time"
)

var resolveTerminalShell = terminal.ResolveAgentShell
var bashBackgroundAfter = 15 * time.Second

const maxOneShotOutput = terminal.MaxOneShotOutput

var cleanBashLogsOnce = new(sync.Once)

func bashShellArgs(shell, command string) []string {
	spec := terminal.ShellSpecForPath(shell)
	if args, err := terminal.BuildAgentCommandArgs(spec, command, true); err == nil {
		return args
	}
	return []string{"-c", command}
}

func cleanOldBashLogs() {
	paths, _ := filepath.Glob(filepath.Join(os.TempDir(), "tangma-bash-*.log"))
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
			_ = os.Remove(path)
		}
	}
}

func removeBashOutputAfterTTL(output *bashOutput) {
	time.AfterFunc(10*time.Minute, func() { _ = os.Remove(output.path) })
}

// bashTool runs a bounded, cancellable shell command without a terminal session.
type bashTool struct{ goToolRoot }

func (t bashTool) Close() error {
	if t.commands != nil {
		return t.commands.Close()
	}
	return nil
}

func (bashTool) Name() string { return "bash" }
func (bashTool) Description() string {
	return "Run a noninteractive shell command. After 15 seconds it continues in the background; use bash_output and bash_kill. timeout is the hard limit in seconds (default and maximum 600). Requires approval."
}
func (bashTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"timeout":{"type":"number","exclusiveMinimum":0,"maximum":600}},"required":["command"]}`)
}
func (t bashTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Command string   `json:"command"`
		Timeout *float64 `json:"timeout"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	if strings.TrimSpace(req.Command) == "" {
		return "", errors.New("command required")
	}
	timeout := 600 * time.Second
	if req.Timeout != nil {
		if *req.Timeout <= 0 || *req.Timeout > 600 {
			return "", errors.New("timeout must be greater than 0 and at most 600 seconds")
		}
		timeout = time.Duration(*req.Timeout * float64(time.Second))
		if timeout <= 0 {
			return "", errors.New("timeout is too small")
		}
	}
	if msg, ok, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "bash", Command: req.Command})); !ok {
		return msg, err
	}
	cleanBashLogsOnce.Do(func() { cleanOldBashLogs() })
	release, err := t.workspace.Writes.acquire(ctx, t.root)
	if err != nil {
		return "", err
	}
	var releaseSync sync.Once
	releaseOnce := func() { releaseSync.Do(func() { release() }) }
	transferred := false
	defer func() {
		if !transferred {
			releaseOnce()
		}
	}()
	var spec terminal.ShellSpec
	if t.shell == nil {
		spec, err = terminal.ResolveAgentToolShell(terminal.DefaultShellPreference())
		if err != nil {
			return "", err
		}
	} else {
		var shellPath string
		var shellArgs []string
		shellPath, shellArgs, err = t.shell()
		if err != nil {
			return "", err
		}
		spec = terminal.ShellSpecForPath(shellPath)
		if len(shellArgs) > 0 {
			spec.Args = shellArgs
		}
	}
	shell := spec.Path
	args, argErr := terminal.BuildAgentCommandArgs(spec, req.Command, true)
	if argErr != nil {
		// Safety net: if an injected/custom shell has an unrecognized dialect,
		// fall back to a verified system shell rather than breaking agent tools.
		if fbSpec, fbErr := terminal.ResolveAgentToolShell(""); fbErr == nil {
			spec = fbSpec
			shell = fbSpec.Path
			args, _ = terminal.BuildAgentCommandArgs(fbSpec, req.Command, true)
		} else {
			args = bashShellArgs(shell, req.Command)
		}
	}
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	cmd := exec.CommandContext(runCtx, shell, args...)
	cmd.Dir = t.root
	if terminal.NeedsChereInvoking(spec) {
		cmd.Env = append(os.Environ(), "CHERE_INVOKING=1")
	}
	cmd.Stdin = strings.NewReader("")
	configureBashCommand(cmd)
	cmd.Cancel = func() error { return killBashTree(cmd) }
	cmd.WaitDelay = 2 * time.Second
	file, err := os.CreateTemp("", "tangma-bash-*.log")
	if err != nil {
		cancel()
		return "", err
	}
	output := &bashOutput{file: file, path: file.Name()}
	if state := ToolState(ctx); state != nil {
		output.emit = state.EmitOutput
	}
	defer output.stopEmitting()
	cmd.Stdout, cmd.Stderr = output, output
	commands := t.commands
	if commands != nil {
		commands.mu.Lock()
		if commands.closed {
			commands.mu.Unlock()
			cancel()
			file.Close()
			os.Remove(file.Name())
			return "", errors.New("bash registry closed")
		}
	}
	if err := cmd.Start(); err != nil {
		if commands != nil {
			commands.mu.Unlock()
		}
		cancel()
		file.Close()
		os.Remove(file.Name())
		return "", err
	}
	process := &bashProcess{cmd: cmd, output: output, cancel: cancel, done: make(chan struct{})}
	id := ""
	if commands != nil {
		id = fmt.Sprintf("bash-%d", atomic.AddUint64(&commands.next, 1))
		commands.items[id] = process
		commands.mu.Unlock()
	}
	transferred = true
	go func() {
		err := cmd.Wait()
		file.Close()
		process.mu.Lock()
		process.err = err
		process.timedOut = errors.Is(runCtx.Err(), context.DeadlineExceeded)
		if cmd.ProcessState != nil {
			process.code = cmd.ProcessState.ExitCode()
		}
		process.mu.Unlock()
		cancel()
		releaseOnce()
		close(process.done)
	}()
	timer := time.NewTimer(bashBackgroundAfter)
	defer timer.Stop()
	select {
	case <-process.done:
		t.commands.expire(id, process)
		result := output.String()
		if ctx.Err() != nil {
			return "已取消，输出如下：\n" + result, ctx.Err()
		}
		process.mu.Lock()
		err, code, timedOut := process.err, process.code, process.timedOut
		process.mu.Unlock()
		if timedOut {
			return fmt.Sprintf("%s\nExit code: %d\ncommand timed out", result, code), nil
		}
		if err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				return result, err
			}
		}
		return fmt.Sprintf("%s\nExit code: %d", result, code), nil
	case <-ctx.Done():
		cancel()
		<-process.done
		t.commands.expire(id, process)
		return "已取消，输出如下：\n" + output.String(), ctx.Err()
	case <-timer.C:
		if t.commands == nil {
			cancel()
			<-process.done
			releaseOnce()
			removeBashOutputAfterTTL(output)
			return output.String(), errors.New("background command registry unavailable")
		}
		// Release the foreground mutation lock once a command detaches to the
		// background so subsequent write/edit/bash calls do not deadlock for up to
		// 600s while a dev server or watcher runs. bash_output/bash_kill do not
		// acquire WorkspaceWrites.
		releaseOnce()
		t.commands.expire(id, process)
		return fmt.Sprintf("命令仍在后台运行，ID=%s，当前输出：\n%s", id, output.String()), nil
	}
}

type bashCommands struct {
	mu        sync.Mutex
	next      uint64
	items     map[string]*bashProcess
	closed    bool
	closeDone chan struct{}
	closeErr  error
}

// Close prevents admission, terminates every tracked command, and waits for cleanup.
func (c *bashCommands) Close() error {
	c.mu.Lock()
	if c.closed {
		done := c.closeDone
		c.mu.Unlock()
		<-done
		return c.closeErr
	}
	c.closed = true
	c.closeDone = make(chan struct{})
	items := make([]*bashProcess, 0, len(c.items))
	for _, p := range c.items {
		items = append(items, p)
	}
	c.mu.Unlock()
	for _, p := range items {
		p.cancel()
	}
	var err error
	for _, p := range items {
		<-p.done
		p.mu.Lock()
		waitErr := p.err
		p.mu.Unlock()
		var exitErr *exec.ExitError
		if waitErr != nil && !errors.As(waitErr, &exitErr) && !errors.Is(waitErr, context.Canceled) && !errors.Is(waitErr, context.DeadlineExceeded) {
			err = errors.Join(err, waitErr)
		}
		if e := os.Remove(p.output.path); e != nil && !errors.Is(e, os.ErrNotExist) {
			err = errors.Join(err, e)
		}
	}
	c.mu.Lock()
	c.items = nil
	c.closeErr = err
	close(c.closeDone)
	c.mu.Unlock()
	return err
}

func (c *bashCommands) expire(id string, p *bashProcess) {
	if c == nil {
		removeBashOutputAfterTTL(p.output)
		return
	}
	time.AfterFunc(10*time.Minute, func() {
		c.mu.Lock()
		if c.closed || c.items[id] != p {
			c.mu.Unlock()
			return
		}
		// Keep the item visible to Close until the process and file are gone.
		p.cancel()
		<-p.done
		_ = os.Remove(p.output.path)
		delete(c.items, id)
		c.mu.Unlock()
	})
}

type bashProcess struct {
	cmd      *exec.Cmd
	mu       sync.Mutex
	output   *bashOutput
	cancel   context.CancelFunc
	done     chan struct{}
	err      error
	code     int
	timedOut bool
}

func (c *bashCommands) get(id string) (*bashProcess, error) {
	if c == nil {
		return nil, errors.New("background command registry unavailable")
	}
	c.mu.Lock()
	p := c.items[id]
	c.mu.Unlock()
	if p == nil {
		return nil, fmt.Errorf("unknown background command %q", id)
	}
	return p, nil
}

type bashOutputTool struct{ goToolRoot }

func (bashOutputTool) Name() string { return "bash_output" }
func (bashOutputTool) Description() string {
	return "Read a background command's output and status. Omit offset for full output; use the returned nextOffset for incremental output."
}
func (bashOutputTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"offset":{"type":"integer","minimum":0}},"required":["id"]}`)
}
func (t bashOutputTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		ID     string `json:"id"`
		Offset int    `json:"offset"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	if req.Offset < 0 {
		return "", errors.New("offset must be nonnegative")
	}
	p, err := t.commands.get(req.ID)
	if err != nil {
		return "", err
	}
	output, total, err := p.output.page(int64(req.Offset))
	if err != nil {
		return "", err
	}
	result := map[string]any{"id": req.ID, "path": p.output.path, "output": output, "totalBytes": total, "nextOffset": req.Offset + len(output), "running": true}
	select {
	case <-p.done:
		p.mu.Lock()
		result["running"] = false
		result["exitCode"] = p.code
		result["timedOut"] = p.timedOut
		if p.err != nil {
			var exitErr *exec.ExitError
			if !errors.As(p.err, &exitErr) {
				result["error"] = p.err.Error()
			}
		}
		p.mu.Unlock()
	default:
	}
	data, err := json.Marshal(result)
	return string(data), err
}

type bashKillTool struct{ goToolRoot }

func (bashKillTool) Name() string        { return "bash_kill" }
func (bashKillTool) Description() string { return "Stop a background command by ID." }
func (bashKillTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)
}
func (t bashKillTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	p, err := t.commands.get(req.ID)
	if err != nil {
		return "", err
	}
	p.cancel()
	select {
	case <-p.done:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	t.commands.mu.Lock()
	if t.commands.items[req.ID] == p {
		_ = os.Remove(p.output.path)
		delete(t.commands.items, req.ID)
	}
	t.commands.mu.Unlock()
	return fmt.Sprintf("命令 %s 已停止。", req.ID), nil
}

// bashOutput persists every byte and keeps only the preview in memory.
type bashOutput struct {
	mu      sync.Mutex
	file    *os.File
	path    string
	preview []byte
	size    int64
	emit    func(string)
}

func (b *bashOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	n, err := b.file.Write(p)
	b.size += int64(n)
	remaining := maxOneShotOutput - len(b.preview)
	if remaining > n {
		remaining = n
	}
	if remaining > 0 {
		b.preview = append(b.preview, p[:remaining]...)
	}
	emit := b.emit
	var delta string
	if emit != nil && remaining > 0 {
		delta = string(p[:remaining])
	}
	b.mu.Unlock()
	if delta != "" {
		emit(delta)
	}
	return n, err
}
func (b *bashOutput) stopEmitting() { b.mu.Lock(); b.emit = nil; b.mu.Unlock() }
func (b *bashOutput) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fmt.Sprintf("%s\nOutput file: %s\nTotal bytes: %d", string(b.preview), b.path, b.size)
}
func (b *bashOutput) page(offset int64) (string, int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if offset > b.size {
		return "", b.size, errors.New("offset exceeds output length")
	}
	f, err := os.Open(b.path)
	if err != nil {
		return "", b.size, err
	}
	defer f.Close()
	data := make([]byte, 65536)
	n, err := f.ReadAt(data, offset)
	if err != nil && err != io.EOF {
		return "", b.size, err
	}
	return string(data[:n]), b.size, nil
}
