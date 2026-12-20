package tools

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"tangbao/agent"
	"tangbao/internal/approval"
	"tangbao/internal/files"
	"tangbao/internal/git"
	"tangbao/internal/terminal"
)

type ApprovalService = approval.Service
type ApprovalFrame = approval.Frame
type FilesService = files.Service
type FileNode = files.FileNode
type GitService = git.Service
type GitEntry = git.Entry
type TerminalService = terminal.Service

func newGoToolRegistry(root string, files *FilesService, git *GitService, terminal *TerminalService, approval *ApprovalService, roots ...string) (*agent.Registry, error) {
	var a Approval
	if approval != nil {
		a = approval
	}
	return NewRegistry(root, files, git, a, &FileSnapshots{}, resolveTerminalShell, MarkToolFailure, roots...)
}

// autoResolve returns an ApprovalService whose frame sink resolves the first
// pending approval with the given decision as soon as it appears. It captures
// every emitted frame for assertions.
func autoResolve(t *testing.T, decision string) (*ApprovalService, *[]ApprovalFrame) {
	t.Helper()
	var mu sync.Mutex
	var frames []ApprovalFrame
	var svc *ApprovalService
	svc = &ApprovalService{Send: func(raw string) error {
		var f ApprovalFrame
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			return err
		}
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
		if f.State == "pending_approval" {
			go func(id string) { _ = svc.Resolve(id, decision) }(f.ID)
		}
		return nil
	}}
	return svc, &frames
}

func goToolRun(t *testing.T, reg *agent.Registry, name string, input string) (string, error) {
	t.Helper()
	tool, ok := reg.Get(name)
	if !ok {
		t.Fatalf("tool %q not registered", name)
	}
	return tool.Run(context.Background(), json.RawMessage(input))
}

func TestBashOutputEmitsDeltasOutsideLock(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	output := &bashOutput{file: f, path: f.Name()}
	var chunks []string
	output.emit = func(chunk string) {
		_ = output.String()
		chunks = append(chunks, chunk)
	}
	for _, chunk := range []string{"first", "second"} {
		if _, err := output.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if len(chunks) != 2 || chunks[0] != "first" || chunks[1] != "second" {
		t.Fatalf("emitted chunks: %q", chunks)
	}
}

func TestBashKillRemovesOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output.log")
	if err := os.WriteFile(path, []byte("result"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	close(done)
	p := &bashProcess{output: &bashOutput{path: path}, done: done, cancel: func() {}}
	commands := &bashCommands{items: map[string]*bashProcess{"id": p}}
	_, err := (bashKillTool{goToolRoot{commands: commands}}).Run(context.Background(), json.RawMessage(`{"id":"id"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("output remains: %v", err)
	}
	if _, err := commands.get("id"); err == nil {
		t.Fatal("command remains registered")
	}
}

func TestNativePermissionPolicy(t *testing.T) {
	for _, tc := range []struct {
		mode, tool string
		allowed    bool
	}{
		{"default", "read", false}, {"default", "write", false},
		{"acceptEdits", "read", true}, {"acceptEdits", "write", true},
		{"acceptEdits", "web_fetch", false}, {"acceptEdits", "inspect_image", false},
		{"acceptEdits", "generate_image", false},
		{"acceptEdits", "bash", false}, {"bypassPermissions", "bash", true},
	} {
		t.Run(tc.mode+"/"+tc.tool, func(t *testing.T) {
			state := &TurnToolState{PermissionMode: func() string { return tc.mode }}
			ctx := WithToolState(context.Background(), state)
			_, allowed, err := (goToolRoot{}).approve(ctx, approvalPayload(ToolApprovalPayload{Tool: tc.tool}))
			if err != nil || allowed != tc.allowed {
				t.Fatalf("allowed=%v error=%v", allowed, err)
			}
		})
	}
}

func TestDeleteToolApprovalPayloadIncludesRecursiveFlag(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	var seen []ToolApprovalPayload
	svc := &ApprovalService{}
	state := &TurnToolState{
		EmitPermission: func(id string, req ToolApprovalPayload) {
			if id == "" {
				return
			}
			seen = append(seen, req)
			go func() { _ = svc.Resolve(id, "deny") }()
		},
	}
	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, svc)
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := reg.Get("delete")
	ctx := WithToolState(context.Background(), state)
	_, _ = tool.Run(ctx, json.RawMessage(`{"path":"sub","recursive":false}`))
	_, _ = tool.Run(ctx, json.RawMessage(`{"path":"sub","recursive":true}`))
	if len(seen) != 2 || seen[0].Recursive || !seen[1].Recursive {
		t.Fatalf("unexpected delete approval payloads: %+v", seen)
	}
}

func TestGoToolBashBypassDoesNotRequestApproval(t *testing.T) {
	requested := false
	state := &TurnToolState{PermissionMode: func() string { return "bypassPermissions" }, EmitPermission: func(string, ToolApprovalPayload) { requested = true }}
	ctx := WithToolState(context.Background(), state)
	tool := bashTool{goToolRoot{root: t.TempDir(), approval: &ApprovalService{}}}
	out, err := tool.Run(ctx, json.RawMessage(`{"command":"echo bypass-ok"}`))
	if err != nil || requested || !strings.Contains(out, "bypass-ok") {
		t.Fatalf("output %q, error %v, approval %v", out, err, requested)
	}
}

func TestGoToolReadAndList(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello world\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	out, err := goToolRun(t, reg, "read", `{"path":"hello.txt"}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != "hello world\n" {
		t.Fatalf("read = %q", out)
	}

	listOut, err := goToolRun(t, reg, "list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var entries []FileNode
	if err := json.Unmarshal([]byte(listOut), &entries); err != nil {
		t.Fatalf("list output not JSON: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	if len(names) != 2 || names[0] != "hello.txt" || names[1] != "sub" {
		t.Fatalf("list names = %v", names)
	}
}

func TestGoToolWriteApproved(t *testing.T) {
	root := t.TempDir()
	svc, frames := autoResolve(t, "approve")
	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, svc)
	if err != nil {
		t.Fatal(err)
	}
	out, err := goToolRun(t, reg, "write", `{"path":"nested/a.txt","content":"data"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "wrote 4 bytes") {
		t.Fatalf("write output = %q", out)
	}
	raw, err := os.ReadFile(filepath.Join(root, "nested", "a.txt"))
	if err != nil || string(raw) != "data" {
		t.Fatalf("file content = %q, err = %v", raw, err)
	}
	// Three-state approval frames were emitted.
	var states []string
	for _, f := range *frames {
		states = append(states, f.State)
	}
	if !containsStr(states, "pending_approval") || !containsStr(states, "running") || !containsStr(states, "success") {
		t.Fatalf("approval frames = %v", states)
	}
}

func TestGoToolWriteDenied(t *testing.T) {
	root := t.TempDir()
	svc, _ := autoResolve(t, "reject")
	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, svc)
	if err != nil {
		t.Fatal(err)
	}
	out, err := goToolRun(t, reg, "write", `{"path":"a.txt","content":"data"}`)
	if err != nil {
		t.Fatalf("denial must not surface as an error: %v", err)
	}
	if !strings.Contains(out, "denied") {
		t.Fatalf("denial output = %q", out)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("file written despite denial")
	}
}

func TestGoToolEditApproved(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("alpha beta gamma"), 0600); err != nil {
		t.Fatal(err)
	}
	svc, _ := autoResolve(t, "approve")
	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, svc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := goToolRun(t, reg, "edit", `{"path":"f.txt","oldText":"alpha","newText":"gamma"}`); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "f.txt"))
	if string(raw) != "gamma beta gamma" {
		t.Fatalf("edited content = %q", raw)
	}
}

func TestGoToolEditRejectsMultipleMatches(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "f.txt")
	const content = "alpha beta\nmiddle\nalpha gamma\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	svc, _ := autoResolve(t, "approve")
	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, svc)
	if err != nil {
		t.Fatal(err)
	}
	output, err := goToolRun(t, reg, "edit", `{"path":"f.txt","oldText":"alpha","newText":"gamma"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(output, "Error:") || !strings.Contains(output, "lines: 1, 3") {
		t.Fatalf("expected ambiguous edit error with matching line numbers, got %q", output)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != content {
		t.Fatalf("ambiguous edit changed file content: %q", raw)
	}
}

func TestGoToolBashApproved(t *testing.T) {
	root := t.TempDir()
	svc, _ := autoResolve(t, "approve")
	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, svc)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out, err := goToolRun(t, reg, "bash", `{"command":"echo GO-BASH-MARKER"}`)
	if err != nil {
		t.Fatalf("bash: %v", err)
	}
	if !strings.Contains(out, "GO-BASH-MARKER") {
		t.Fatalf("bash output = %q", out)
	}
	if time.Since(start) > 30*time.Second {
		t.Fatalf("bash took too long: %v", time.Since(start))
	}
}

func TestGoToolBashTimeout(t *testing.T) {
	svc, _ := autoResolve(t, "approve")
	tool := bashTool{goToolRoot{root: t.TempDir(), approval: svc}}
	start := time.Now()
	out, err := tool.Run(context.Background(), json.RawMessage(`{"command":"echo BEFORE-TIMEOUT; Start-Sleep -Seconds 60","timeout":10}`))
	if err != nil || !strings.Contains(out, "timed out") || !strings.Contains(out, "BEFORE-TIMEOUT") {
		t.Fatalf("timeout output %q, error %v", out, err)
	}
	if elapsed := time.Since(start); elapsed < 9*time.Second || elapsed > 17*time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
}

func TestGoToolBashInfiniteOutput(t *testing.T) {
	svc, _ := autoResolve(t, "approve")
	tool := bashTool{goToolRoot{root: t.TempDir(), approval: svc}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var outputMu sync.Mutex
	var observed strings.Builder
	ctx = WithToolState(ctx, &TurnToolState{EmitOutput: func(delta string) {
		outputMu.Lock()
		defer outputMu.Unlock()
		observed.WriteString(delta)
		if strings.Contains(observed.String(), "continuous-output") {
			cancel()
		}
	}})
	out, err := tool.Run(ctx, json.RawMessage(`{"command":"while ($true) { 'continuous-output' }"}`))
	if err != context.Canceled || !strings.Contains(out, "continuous-output") || len(out) > maxOneShotOutput+256 {
		t.Fatalf("output %q, error %v", out, err)
	}
}

func TestGoToolBashNonzeroExit(t *testing.T) {
	svc, _ := autoResolve(t, "approve")
	tool := bashTool{goToolRoot{root: t.TempDir(), approval: svc}}
	out, err := tool.Run(context.Background(), json.RawMessage(`{"command":"Write-Output 'before-exit'; exit 7"}`))
	if err != nil || !strings.Contains(out, "before-exit") || !strings.Contains(out, "Exit code: 7") {
		t.Fatalf("output %q, error %v", out, err)
	}
}

func TestGoToolBashCancel(t *testing.T) {
	svc, _ := autoResolve(t, "approve")
	tool := bashTool{goToolRoot{root: t.TempDir(), approval: svc}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var outputMu sync.Mutex
	var observed strings.Builder
	ctx = WithToolState(ctx, &TurnToolState{EmitOutput: func(delta string) {
		outputMu.Lock()
		defer outputMu.Unlock()
		observed.WriteString(delta)
		if strings.Contains(observed.String(), "BEFORE-CANCEL") {
			cancel()
		}
	}})
	out, err := tool.Run(ctx, json.RawMessage(`{"command":"echo BEFORE-CANCEL; Start-Sleep -Seconds 60"}`))
	if err != context.Canceled || !strings.Contains(out, "BEFORE-CANCEL") {
		t.Fatalf("output %q, error %v", out, err)
	}
}

func TestGoToolBashKillsChildTree(t *testing.T) {
	root := t.TempDir()
	svc, _ := autoResolve(t, "approve")
	tool := bashTool{goToolRoot{root: root, approval: svc}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := tool.Run(ctx, json.RawMessage(`{"command":"$p = Start-Process -FilePath (Get-Process -Id $PID).Path -ArgumentList '-NoProfile','-Command','Set-Content child-started yes; Start-Sleep -Seconds 4; Set-Content child-survived yes' -PassThru -NoNewWindow; Wait-Process -Id $p.Id"}`))
		done <- err
	}()
	deadline := time.After(15 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "child-started")); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("child did not start")
		case <-time.After(25 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("cancel error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancellation blocked")
	}
	time.Sleep(5 * time.Second)
	if _, err := os.Stat(filepath.Join(root, "child-survived")); !os.IsNotExist(err) {
		t.Fatalf("child survived cancellation: %v", err)
	}
}

func TestGoToolGitStatusAndDiff(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	run("init")
	run("config", "user.email", "test@example.invalid")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked.txt")
	run("commit", "-m", "initial")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("two\n"), 0600); err != nil {
		t.Fatal(err)
	}

	reg, err := newGoToolRegistry(root, &FilesService{}, &GitService{}, &TerminalService{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	statusOut, err := goToolRun(t, reg, "git_status", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var entries []GitEntry
	if err := json.Unmarshal([]byte(statusOut), &entries); err != nil {
		t.Fatalf("git_status output not JSON: %v", err)
	}
	found := false
	for _, e := range entries {
		if e.Path == "tracked.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("git_status missing tracked.txt: %#v", entries)
	}

	diffOut, err := goToolRun(t, reg, "git_diff", `{"path":"tracked.txt"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diffOut, "---") || !strings.Contains(diffOut, "+++") {
		t.Fatalf("git_diff missing headers: %q", diffOut)
	}
}

func TestGoToolGitStatusOutsideRepository(t *testing.T) {
	reg, err := newGoToolRegistry(t.TempDir(), &FilesService{}, &GitService{}, &TerminalService{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := goToolRun(t, reg, "git_status", `{}`)
	if err != nil || result != "[]" {
		t.Fatalf("git_status = %q, %v; want [] and nil", result, err)
	}
}

func TestGoToolFailureBecomesResult(t *testing.T) {
	reg, err := newGoToolRegistry(t.TempDir(), &FilesService{}, &GitService{}, &TerminalService{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := goToolRun(t, reg, "list", `{"path":"missing-directory"}`)
	if err != nil || !strings.Contains(result, "Error:") || !strings.Contains(result, "missing-directory") {
		t.Fatalf("list result = %q, %v", result, err)
	}
}

func containsStr(hay []string, needle string) bool {
	for _, s := range hay {
		if s == needle {
			return true
		}
	}
	return false
}

func TestGoToolWriteAppendChunksAndSnapshot(t *testing.T) {
	root := t.TempDir()
	svc, _ := autoResolve(t, "approve")
	snapshots := &FileSnapshots{}
	reg, err := NewWorkspaceRegistry(root, Workspace{Writes: &WorkspaceWrites{}}, &FilesService{}, &GitService{}, svc, snapshots, resolveTerminalShell, MarkToolFailure)
	if err != nil {
		t.Fatal(err)
	}

	// Verify LedgerFile clears expectedHash when append=true.
	wt := writeTool{goToolRoot{root: root}}
	if p, h := wt.LedgerFile(json.RawMessage(`{"path":"nested/chunked.txt","content":"part1","append":false}`)); p == "" || h == "" {
		t.Fatalf("expected path and hash for overwrite, got %q %q", p, h)
	}
	if p, h := wt.LedgerFile(json.RawMessage(`{"path":"nested/chunked.txt","content":"part2","append":true}`)); p == "" || h != "" {
		t.Fatalf("expected path and empty hash for append, got %q %q", p, h)
	}

	// First chunk with append=true on a missing file creates parent dirs & file.
	out1, err := goToolRun(t, reg, "write", `{"path":"nested/chunked.txt","content":"line1\n","append":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out1, "appended 6 bytes") {
		t.Fatalf("append 1 output = %q", out1)
	}

	// Second chunk appends without overwriting snapshot.
	out2, err := goToolRun(t, reg, "write", `{"path":"nested/chunked.txt","content":"line2\n","append":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2, "appended 6 bytes") {
		t.Fatalf("append 2 output = %q", out2)
	}

	raw, err := os.ReadFile(filepath.Join(root, "nested", "chunked.txt"))
	if err != nil || string(raw) != "line1\nline2\n" {
		t.Fatalf("chunked file = %q, err = %v", raw, err)
	}
	snaps := snapshots.List()
	if len(snaps) != 1 || snaps[0].Path != "nested/chunked.txt" || snaps[0].Exists {
		t.Fatalf("expected original non-existent snapshot, got %+v", snaps)
	}

	// Non-UTF-8 file cannot be appended to.
	binPath := filepath.Join(root, "bin.dat")
	if err := os.WriteFile(binPath, []byte{0xff, 0xfe, 0x00}, 0600); err != nil {
		t.Fatal(err)
	}
	res, err := goToolRun(t, reg, "write", `{"path":"bin.dat","content":"abc","append":true}`)
	if err != nil || !strings.Contains(res, "not UTF-8 text") {
		t.Fatalf("expected UTF-8 error for binary append, got %q, %v", res, err)
	}
}

func TestGoToolBashBackgroundReleasesWriteLock(t *testing.T) {
	orig := bashBackgroundAfter
	bashBackgroundAfter = 200 * time.Millisecond
	t.Cleanup(func() { bashBackgroundAfter = orig })

	root := t.TempDir()
	ws := Workspace{Writes: &WorkspaceWrites{}}
	reg, err := NewWorkspaceRegistry(root, ws, &FilesService{}, &GitService{}, nil, &FileSnapshots{}, resolveTerminalShell, MarkToolFailure)
	if err != nil {
		t.Fatal(err)
	}
	bash, ok := reg.Get("bash")
	if !ok {
		t.Fatal("bash not registered")
	}
	if closer, ok := bash.(io.Closer); ok {
		t.Cleanup(func() { _ = closer.Close() })
	}

	ctx := WithToolState(context.Background(), &TurnToolState{PermissionMode: func() string { return "bypassPermissions" }})
	out, err := bash.Run(ctx, json.RawMessage(`{"command":"Write-Output 'bg-started'; Start-Sleep -Seconds 30"}`))
	if err != nil {
		t.Fatalf("background bash failed: %v", err)
	}
	match := regexp.MustCompile(`ID=(bash-\d+)`).FindStringSubmatch(out)
	if len(match) != 2 {
		t.Fatalf("expected background bash ID, got %q", out)
	}

	// Subsequent write and bash must NOT deadlock on ws.Writes while background task runs.
	writeDone := make(chan error, 1)
	go func() {
		wt, _ := reg.Get("write")
		_, werr := wt.Run(ctx, json.RawMessage(`{"path":"after-bg.txt","content":"unlocked"}`))
		writeDone <- werr
	}()
	select {
	case werr := <-writeDone:
		if werr != nil {
			t.Fatalf("write after background bash failed: %v", werr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("write deadlocked on workspace write lock held by background bash")
	}
	data, err := os.ReadFile(filepath.Join(root, "after-bg.txt"))
	if err != nil || string(data) != "unlocked" {
		t.Fatalf("after-bg.txt = %q, err = %v", data, err)
	}

	// Cleanly stop background command via bash_kill.
	killTool, _ := reg.Get("bash_kill")
	if _, err := killTool.Run(ctx, json.RawMessage(`{"id":"`+match[1]+`"}`)); err != nil {
		t.Fatalf("bash_kill failed: %v", err)
	}
}

func TestWorkspaceWritesPerRootConcurrency(t *testing.T) {
	ctx := context.Background()
	writes := &WorkspaceWrites{}
	rootA := t.TempDir()
	rootB := t.TempDir()

	releaseA1, err := writes.Acquire(ctx, rootA)
	if err != nil {
		t.Fatalf("acquire rootA: %v", err)
	}

	// Different worktree root must NOT be blocked while rootA is held.
	acquiredB := make(chan func(), 1)
	go func() {
		rel, err := writes.Acquire(ctx, rootB)
		if err != nil {
			t.Errorf("acquire rootB: %v", err)
			return
		}
		acquiredB <- rel
	}()
	select {
	case relB := <-acquiredB:
		relB()
	case <-time.After(2 * time.Second):
		releaseA1()
		t.Fatal("rootB write lock blocked by rootA write lock")
	}

	// Same worktree root MUST serialize until releaseA1 is called.
	acquiredA2 := make(chan func(), 1)
	go func() {
		rel, err := writes.Acquire(ctx, rootA)
		if err != nil {
			t.Errorf("second acquire rootA: %v", err)
			return
		}
		acquiredA2 <- rel
	}()
	select {
	case rel := <-acquiredA2:
		rel()
		releaseA1()
		t.Fatal("second acquire on rootA proceeded while first lock was held")
	case <-time.After(100 * time.Millisecond):
	}

	releaseA1()
	select {
	case relA2 := <-acquiredA2:
		relA2()
	case <-time.After(2 * time.Second):
		t.Fatal("second acquire on rootA did not proceed after release")
	}
}
