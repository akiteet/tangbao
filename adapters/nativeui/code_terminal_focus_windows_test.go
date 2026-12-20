package nativeui

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/codehost"
	shellreg "tangbao/internal/terminal"
)

func TestTerminalKeyboardReceiver(t *testing.T) {
	path := os.Getenv("TANGBAO_TEST_PTY_RECEIPT")
	if path == "" {
		return
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		os.Exit(2)
	}
	if err = os.WriteFile(path, []byte(strings.TrimSpace(line)), 0600); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestTerminalTakesKeyboardOnCreation(t *testing.T) {
	for _, entry := range []string{"launcher", "shortcut", "loading", "dock"} {
		t.Run(entry, func(t *testing.T) {
			app, view := newTestApp(t)
			app.workspace = cds.WorkspaceCode
			app.ensureCodeInit()
			dir := t.TempDir()
			_, err := app.createCodeTaskWithRequest(dir, codehost.CreateTaskReq{Title: "Keyboard", SkipInitialSession: true})
			if err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(dir, "input.txt")
			t.Setenv("TANGBAO_TEST_PTY_RECEIPT", receipt)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			app.code.newTerm = func(cwd string) (*terminal.Terminal, error) {
				return terminal.New(terminal.Options{Dir: cwd, Command: []string{exe, "-test.run=^TestTerminalKeyboardReceiver$"}})
			}
			view.Frame()
			if entry == "launcher" {
				click(t, view, "新建标签")
				shellLabel := "本地终端"
				if shells := shellreg.DetectLocalShells(); len(shells) > 0 {
					shellLabel = shells[0].Label
				}
				click(t, view, shellLabel)
			} else if entry == "dock" {
				click(t, view, "终端")
			} else {
				view.Key(ui.Cmd|ui.Shift, ui.KeyT)
			}
			view.Frame()
			var tab *codeWorkspaceTermTab
			if entry == "loading" {
				tab = app.code.termTabsByTask[app.activeCodeTask().ID][0]
				tab.state = codeTermLoading
				tab.loadingFocus = true
				tab.focusOnReady = true
				view.Frame()
				has(t, view, "终端启动输入")
			} else {
				has(t, view, "Terminal")
			}
			view.Type("focus-ok")
			view.Key(0, ui.KeyEnter)
			if entry == "loading" {
				tab.state = codeTermReady
				view.Frame()
			}
			deadline := time.Now().Add(4 * time.Second)
			for time.Now().Before(deadline) {
				if data, err := os.ReadFile(receipt); err == nil && string(data) == "focus-ok" {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("new terminal did not receive keyboard input before any click inside it")
		})
	}
}

// The native topbar creates its PTY asynchronously. Render the loading frame
// before delivering the terminal so its view replaces an existing dock body.
func TestTopbarTerminalAcceptsKeysAfterLoading(t *testing.T) {
	for _, workspace := range []cds.Workspace{cds.WorkspaceChat, cds.WorkspaceCode} {
		t.Run(fmt.Sprint(workspace), func(t *testing.T) {
			app, view := newTestApp(t)
			app.workspace = workspace
			dir := t.TempDir()
			if workspace == cds.WorkspaceCode {
				app.ensureCodeInit()
				_, err := app.createCodeTaskWithRequest(dir, codehost.CreateTaskReq{Title: "Topbar", SkipInitialSession: true})
				if err != nil {
					t.Fatal(err)
				}
				app.code.termState = codeTermLoading
				app.code.termDir = app.activeTaskCwd()
			} else {
				app.ensureBotInit()
				app.bot.termLoading = true
			}
			view.Frame()
			click(t, view, "终端")
			has(t, view, "正在初始化终端…")
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(dir, "receipt.txt")
			t.Setenv("TANGBAO_TEST_PTY_RECEIPT", receipt)
			term, err := terminal.New(terminal.Options{Dir: dir, Command: []string{exe, "-test.run=^TestTerminalKeyboardReceiver$"}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = term.Close() })
			if workspace == cds.WorkspaceCode {
				app.code.term = term
				app.code.termState = codeTermReady
			} else {
				app.bot.term = term
				app.bot.termLoading = false
			}
			view.Frame()
			has(t, view, "Terminal")
			view.Type("dock-ready")
			view.Key(0, ui.KeyEnter)
			waitFrame(t, view, func() bool { data, _ := os.ReadFile(receipt); return string(data) == "dock-ready" })
		})
	}
}

func TestConsecutiveTerminalsAndSplitPaneFocusSwitching(t *testing.T) {
	app, view := newTestApp(t)
	app.workspace = cds.WorkspaceCode
	app.ensureCodeInit()
	dir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(dir, codehost.CreateTaskReq{Title: "SplitPTY", SkipInitialSession: true})
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var seq atomic.Int32
	app.code.newTerm = func(cwd string) (*terminal.Terminal, error) {
		n := seq.Add(1)
		receipt := filepath.Join(dir, fmt.Sprintf("receipt-%d.txt", n))
		t.Setenv("TANGBAO_TEST_PTY_RECEIPT", receipt)
		return terminal.New(terminal.Options{Dir: cwd, Command: []string{exe, "-test.run=^TestTerminalKeyboardReceiver$"}})
	}
	waitReceipt := func(idx int, want string) {
		t.Helper()
		path := filepath.Join(dir, fmt.Sprintf("receipt-%d.txt", idx))
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if data, rerr := os.ReadFile(path); rerr == nil && string(data) == want {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		data, _ := os.ReadFile(path)
		t.Fatalf("receipt-%d.txt got %q, want %q", idx, string(data), want)
	}

	view.Frame()

	// 1. Consecutive Ctrl+Shift+T creations take keyboard immediately without clicks.
	view.Key(ui.Cmd|ui.Shift, ui.KeyT)
	view.Frame()
	view.Type("term-one")
	view.Key(0, ui.KeyEnter)
	waitReceipt(1, "term-one")

	view.Key(ui.Cmd|ui.Shift, ui.KeyT)
	view.Frame()
	view.Type("term-two")
	view.Key(0, ui.KeyEnter)
	waitReceipt(2, "term-two")

	// 2. Create two fresh terminals (3 & 4), split them into left/right panes, and verify focus follows active pane.
	view.Key(ui.Cmd|ui.Shift, ui.KeyT)
	view.Frame()
	view.Key(ui.Cmd|ui.Shift, ui.KeyT)
	view.Frame()

	task := app.activeCodeTask()
	terms := app.code.termTabsByTask[task.ID]
	if len(terms) != 4 {
		t.Fatalf("expected 4 terminal tabs, got %d", len(terms))
	}
	t3, t4 := terms[2], terms[3]
	paneLeftID := task.activePaneID
	paneRightID := app.splitPane(task, paneLeftID, splitHorizontal, false, t4.ID)
	if paneRightID == "" {
		t.Fatal("splitPane returned empty right pane id")
	}
	// Make sure left pane displays t3 while right pane displays t4.
	paneLeft := findPaneByID(task.paneRoot, paneLeftID)
	if paneLeft == nil {
		t.Fatal("missing left pane")
	}
	paneLeft.ActiveTabID = t3.ID

	// Focus left pane (t3) via pane-switch shortcut and verify keyboard goes ONLY to t3.
	view.Key(ui.Cmd|ui.Shift, ui.KeyBracketLeft)
	view.Frame()
	if task.activePaneID != paneLeftID {
		t.Fatalf("expected active pane %q after Ctrl+Shift+[, got %q", paneLeftID, task.activePaneID)
	}
	view.Type("left-pane")
	view.Key(0, ui.KeyEnter)
	waitReceipt(3, "left-pane")
	if _, err := os.Stat(filepath.Join(dir, "receipt-4.txt")); !os.IsNotExist(err) {
		t.Fatal("inactive right pane unexpectedly received keyboard input")
	}

	// Switch focus to right pane (t4) via Ctrl+Shift+] and verify keyboard goes to t4.
	view.Key(ui.Cmd|ui.Shift, ui.KeyBracketRight)
	view.Frame()
	if task.activePaneID != paneRightID {
		t.Fatalf("expected active pane %q after Ctrl+Shift+], got %q", paneRightID, task.activePaneID)
	}
	view.Type("right-pane")
	view.Key(0, ui.KeyEnter)
	waitReceipt(4, "right-pane")
}
