package nativeui

import (
	"encoding/json"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	shellreg "tangbao/internal/terminal"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
)

func TestLauncherEffortLabelsUnifiedNoMixedChineseAndNoDuplicates(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true, SupportsACP: true, SupportsTUI: true, TUICommand: "claude"},
		{ID: "pi", Label: "Pi", Kind: "acp", Available: true, SupportsACP: true, SupportsTUI: true, TUICommand: "pi"},
	}
	projDir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:              "Launcher Effort Check",
		WorkspaceMode:      codedb.WorkspaceKindPlainDir,
		SkipInitialSession: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ws := app.activeCodeTask()
	app.code.capabilities.cwd = ws.effectiveCwd()
	app.code.capabilities.entries = map[string]*codeCapabilityEntry{
		"claude-code\x00acp": {
			latest: &codeCapabilityResult{
				choices: acphost.CapabilityChoices{
					Models: []events.ACPModel{{ModelID: "sonnet", Name: "Sonnet"}},
					Options: []events.ACPConfigOption{{
						ID:       "effort",
						Category: "thought_level",
						Type:     "select",
						Options:  json.RawMessage(`[{"value":"default","name":"Default"},{"value":"low","name":"Low"},{"value":"medium","name":"Medium"},{"value":"high","name":"High"}]`),
					}},
				},
			},
		},
		"pi\x00acp": {
			latest: &codeCapabilityResult{
				choices: acphost.CapabilityChoices{
					Models: []events.ACPModel{{ModelID: "workbuddy/deepseek-v4.1-flash", Name: "workbuddy/deepseek-v4.1-flash"}},
					Options: []events.ACPConfigOption{{
						ID:       "thought_level",
						Category: "thought_level",
						Type:     "select",
						Options:  json.RawMessage(`[{"value":"off","name":"Thinking: off"},{"value":"minimal","name":"Thinking: minimal"},{"value":"low","name":"Thinking: low"},{"value":"medium","name":"Thinking: medium"},{"value":"high","name":"Thinking: high"}]`),
					}},
				},
			},
		},
	}

	tt.SetSize(1200, 720)
	tt.Frame()
	click(t, tt, "新建标签")
	click(t, tt, "Claude Code")

	// Must NEVER mix Chinese "默认" with English "Default", and "Default" must appear once.
	texts := tt.Texts()
	defaultCount := 0
	for _, txt := range texts {
		if txt == "默认" {
			t.Fatalf("mixed Chinese effort label '默认' appeared in launcher: %v", texts)
		}
		if txt == "Default" {
			defaultCount++
		}
	}
	if defaultCount != 1 {
		t.Fatalf("expected exactly 1 'Default' effort pill, got %d; texts=%v", defaultCount, texts)
	}
	has(t, tt, "Low")
	has(t, tt, "Medium")
	has(t, tt, "High")

	// Switch to Pi and select High effort -> launching terminal must construct `pi --thinking high`, NEVER `--effort`!
	click(t, tt, "Pi")
	click(t, tt, "强度 High")
	app.code.newTerm = func(dir string) (*terminal.Terminal, error) {
		return nil, nil
	}
	click(t, tt, "启动终端")
	tabs := app.code.termTabsByTask[ws.ID]
	if len(tabs) != 1 {
		t.Fatalf("expected 1 CLI terminal tab, got %d", len(tabs))
	}
	if !strings.Contains(tabs[0].lastCLICommand, "--thinking high") {
		t.Fatalf("Pi CLI command = %q, want --thinking high", tabs[0].lastCLICommand)
	}
	if strings.Contains(tabs[0].lastCLICommand, "--effort") {
		t.Fatalf("Pi CLI command must never use --effort: %q", tabs[0].lastCLICommand)
	}
}

func TestPermissionModeCleanEnglishPillAndDistinctLabels(t *testing.T) {
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{{ID: "codebuddy", Label: "WorkBuddy", Kind: "acp", Available: true}}
	app.code.tasks = []codeTask{{
		ID:       "ws-perm",
		TabID:    "tab-perm",
		EngineID: "codebuddy",
		Sessions: []codedb.TaskSession{{ID: "tab-perm", TaskID: "ws-perm", EngineID: "codebuddy"}},
	}}
	app.code.activeTaskID = "ws-perm"

	// All 7 real CodeBuddy modes must produce distinct English display labels.
	modes := []events.ACPMode{
		{ID: "default", Name: "Always Ask"},
		{ID: "acceptEdits", Name: "Accept Edits"},
		{ID: "plan", Name: "Plan"},
		{ID: "auto", Name: "Auto"},
		{ID: "dontAsk", Name: "Don't Ask"},
		{ID: "bypassPermissions", Name: "Bypass Permissions"},
		{ID: "fullAccess", Name: "Full Access"},
	}
	seen := make(map[string]string, len(modes))
	for _, m := range modes {
		lbl := formatModeDisplayLabel(m.ID, m.Name)
		if prev, dup := seen[lbl]; dup {
			t.Fatalf("duplicate permission mode label %q for %q and %q", lbl, prev, m.ID)
		}
		seen[lbl] = m.ID
	}

	// Codex's 4 real modes must also produce distinct English labels.
	codexModes := []events.ACPMode{
		{ID: "read-only", Name: "Read-only"},
		{ID: "workspace-write", Name: "Workspace access"},
		{ID: "agent", Name: "Auto review"},
		{ID: "agent-full-access", Name: "Full access"},
	}
	seenCodex := make(map[string]string, len(codexModes))
	for _, m := range codexModes {
		lbl := formatModeDisplayLabel(m.ID, m.Name)
		if prev, dup := seenCodex[lbl]; dup {
			t.Fatalf("duplicate codex permission mode label %q for %q and %q", lbl, prev, m.ID)
		}
		seenCodex[lbl] = m.ID
	}

	// CodeBuddy CLI exposes exactly 4 interactive modes; non-TUI modes (auto, dontAsk, fullAccess) are filtered out.
	sess := &codeSession{
		tabID:    "tab-perm",
		engineID: "codebuddy",
		acpModes: &events.ACPModes{
			CurrentModeID:  "acceptEdits",
			AvailableModes: modes,
			CanSetMode:     true,
		},
	}
	app.code.sessions["tab-perm"] = sess

	effModes, canSet := codeEffectiveModes(sess)
	if !canSet || effModes == nil || len(effModes.AvailableModes) != 4 {
		t.Fatalf("expected CodeBuddy to filter to 4 interactive modes, got canSet=%v modes=%+v", canSet, effModes)
	}
	// If CurrentModeID is outside the 4 interactive modes (e.g. fullAccess), preserve it so active state is not lost.
	sessFull := &codeSession{
		tabID:    "tab-perm-full",
		engineID: "codebuddy",
		acpModes: &events.ACPModes{
			CurrentModeID:  "fullAccess",
			AvailableModes: modes,
			CanSetMode:     true,
		},
	}
	effFull, _ := codeEffectiveModes(sessFull)
	if effFull == nil || len(effFull.AvailableModes) != 5 {
		t.Fatalf("expected active non-TUI mode fullAccess to be preserved alongside 4 modes, got %+v", effFull)
	}
	// Native mode Name must be preserved rather than overwritten.
	if got := formatModeDisplayLabel("default", "Always Ask"); got != "Always Ask" {
		t.Fatalf("formatModeDisplayLabel(default, Always Ask) = %q, want Always Ask", got)
	}

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.renderCodeComposer(c, pal, &app.code.tasks[0], sess)
	}, 960, 520)
	has(t, view, "Accept Edits")
	findRect(t, view, "模式：Accept Edits")
	click(t, view, "模式：Accept Edits")
	has(t, view, "模式")
	has(t, view, "Always Ask")
	if view.HasText("Don't Ask") || view.HasText("Full Access") {
		t.Fatalf("filtered non-TUI CodeBuddy modes unexpectedly rendered: %v", view.Texts())
	}

	// Normal modes share identical neutral pill styling (no random selected/unselected boxes).
	pal := cds.LightPalette()
	fgDef, bgDef, bDef, _ := permissionModeStyle("default", "", pal)
	fgAcc, bgAcc, bAcc, _ := permissionModeStyle("acceptEdits", "", pal)
	fgPlan, bgPlan, bPlan, _ := permissionModeStyle("plan", "", pal)
	if fgDef != fgAcc || bgDef != bgAcc || bDef != bAcc || fgDef != fgPlan || bgDef != bgPlan || bDef != bPlan {
		t.Fatalf("standard permission modes should share uniform pill styling: default=(%v,%v,%v) accept=(%v,%v,%v) plan=(%v,%v,%v)",
			fgDef, bgDef, bDef, fgAcc, bgAcc, bAcc, fgPlan, bgPlan, bPlan)
	}
	fgFull, _, _, _ := permissionModeStyle("fullAccess", "", pal)
	if fgFull != pal.Danger {
		t.Fatalf("fullAccess should use danger foreground, got %v", fgFull)
	}
}

func TestCLITerminalTabStaysAliveAfterCLIExitsOrFails(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("real Windows ConPTY interactive shell test")
	}

	app, _ := newTestApp(t)
	app.workspace = cds.WorkspaceCode
	app.ensureCodeInit()
	dir := t.TempDir()

	// Use a real local CLI that exits immediately with non-zero code (simulating CLI arg error / crash)
	// AND verify the tab stays an interactive shell that accepts subsequent commands!
	cmdExe, err := exec.LookPath("cmd.exe")
	if err != nil {
		t.Skip("cmd.exe not available")
	}
	app.code.engines = []acphost.EngineInfo{{
		ID:          "test-failing-cli",
		Label:       "FailingCLI",
		Kind:        "interactive",
		Available:   true,
		SupportsTUI: true,
		TUICommand:  cmdExe,
		TUIArgs:     []string{"/c", "echo CLI_RAN_AND_FAILED && exit /b 1"},
	}}

	task, err := app.createCodeTaskWithRequest(dir, codehost.CreateTaskReq{
		Title:              "Live Shell Tab",
		WorkspaceMode:      codedb.WorkspaceKindPlainDir,
		SkipInitialSession: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	shellCmd := app.preferredInteractiveShellCmd()
	app.code.newTerm = func(cwd string) (*terminal.Terminal, error) {
		return terminal.New(terminal.Options{
			Command: shellCmd,
			Dir:     cwd,
		})
	}

	tab := app.createCLITerminalTabInPane(&task, "", "test-failing-cli", "FailingCLI CLI", acphost.CLILaunchOptions{})
	if tab == nil || tab.term == nil {
		t.Fatalf("expected live CLI terminal tab, got %+v", tab)
	}
	t.Cleanup(func() { _ = tab.term.Close() })

	// 1. Wait for the injected CLI command to run inside the interactive shell.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tab.term.Text(), "CLI_RAN_AND_FAILED") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(tab.term.Text(), "CLI_RAN_AND_FAILED") {
		t.Fatalf("injected CLI command did not execute in shell; terminal text:\n%s", tab.term.Text())
	}

	// 2. Even though the CLI exited with code 1, the tab's shell MUST stay alive (NOT a dead tab)!
	time.Sleep(250 * time.Millisecond)
	select {
	case <-tab.term.Done():
		t.Fatalf("terminal PTY exited when child CLI failed; became a dead tab! text:\n%s", tab.term.Text())
	default:
	}
	if tab.exited {
		t.Fatal("tab.exited must remain false after child CLI exits")
	}

	// 3. Verify the shell still accepts new commands interactively!
	tab.term.Send([]byte("echo SHELL_STILL_ALIVE_OK\r"))
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tab.term.Text(), "SHELL_STILL_ALIVE_OK") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("shell did not execute follow-up command after CLI exit; terminal text:\n%s", tab.term.Text())
}

func TestRealPiCLIInInteractiveShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows real pi CLI test")
	}
	piPath := acphost.FindAgentExecutable("pi")
	if piPath == "" {
		t.Skip("pi CLI not installed locally")
	}
	tuiCmd, tuiArgs := acphost.AgentLaunchCommand(piPath, nil)
	eng := acphost.EngineInfo{
		ID:          "pi",
		Label:       "Pi",
		Kind:        "interactive",
		Available:   true,
		SupportsTUI: true,
		TUICommand:  tuiCmd,
		TUIArgs:     append(tuiArgs, "--version"),
	}
	plan := acphost.BuildTerminalCLILaunch(eng, acphost.CLILaunchOptions{Effort: "high"})
	autoShell, err := shellreg.ResolveInteractiveShell("")
	if err != nil {
		t.Skipf("no local interactive shell: %v", err)
	}
	shellCmd := autoShell.InteractiveCommand()
	cmdLine := acphost.FormatShellCommandLine(acphost.DetectShellDialect(shellCmd), plan.Command, plan.Args)
	if !strings.Contains(cmdLine, "--thinking high") {
		t.Fatalf("expected --thinking high in pi shell command line, got: %s", cmdLine)
	}

	term, err := terminal.New(terminal.Options{
		Command: shellCmd,
		Dir:     t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = term.Close() })

	// Wait for prompt, run real pi --version --thinking high, then verify shell stays alive.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.TrimSpace(term.Text()) != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)
	term.Send([]byte(cmdLine + " && echo PI_OK_ALIVE\r"))

	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(term.Text(), "PI_OK_ALIVE") {
			select {
			case <-term.Done():
				t.Fatal("interactive shell unexpectedly exited after pi exited")
			default:
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("real pi command did not succeed in interactive shell:\ncmdLine=%s\ntext:\n%s", cmdLine, term.Text())
}

func TestCodeTerminalCLIRestartAndRestoreResume(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows ConPTY terminal test")
	}

	app, _ := newTestApp(t)
	app.workspace = cds.WorkspaceCode
	app.ensureCodeInit()
	dir := t.TempDir()

	app.code.engines = []acphost.EngineInfo{
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true, SupportsTUI: true, TUICommand: "claude"},
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true, SupportsTUI: true, TUICommand: "codex"},
		{ID: "omp", Label: "Oh My Pi", Kind: "acp", Available: true, SupportsTUI: true, TUICommand: "omp"},
		{ID: "antigravity", Label: "Antigravity", Kind: "acp", Available: true, SupportsTUI: true, TUICommand: "agy"},
	}

	task, err := app.createCodeTaskWithRequest(dir, codehost.CreateTaskReq{
		Title:              "CLI Resume Lifecycle",
		WorkspaceMode:      codedb.WorkspaceKindPlainDir,
		SkipInitialSession: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	shellCmd := app.preferredInteractiveShellCmd()
	var terms []*terminal.Terminal
	t.Cleanup(func() {
		for _, term := range terms {
			if term != nil {
				_ = term.Close()
			}
		}
	})
	app.code.newTerm = func(cwd string) (*terminal.Terminal, error) {
		term, err := terminal.New(terminal.Options{
			Command: shellCmd,
			Dir:     cwd,
		})
		if term != nil {
			terms = append(terms, term)
		}
		return term, err
	}

	// 1. Fresh CLI tab with initial prompt: launches cleanly with prompt, marks CanResume=true.
	claudeTab := app.createCLITerminalTabInPane(&task, "", "claude-code", "Claude CLI", acphost.CLILaunchOptions{
		Model:  "sonnet",
		Effort: "high",
		Prompt: "initial task",
	})
	if claudeTab == nil || claudeTab.state != codeTermReady {
		t.Fatalf("expected ready claude terminal tab, got %+v", claudeTab)
	}
	if claudeTab.lastCLICommand != "claude --model sonnet --effort high 'initial task'" {
		t.Fatalf("unexpected fresh claude command: %q", claudeTab.lastCLICommand)
	}
	if claudeTab.launchOpts.Prompt != "" {
		t.Fatalf("expected initial prompt cleared after successful launch, got %q", claudeTab.launchOpts.Prompt)
	}
	if !claudeTab.canResume || !claudeTab.launchOpts.Resume {
		t.Fatal("expected CanResume=true and Resume=true armed after initial-prompt CLI launch")
	}

	// 2. Restarting an engaged CLI tab must launch with Resume=true and omit stale Prompt.
	app.restartWorkspaceTermTab(&task, claudeTab.ID)
	if claudeTab.state != codeTermReady {
		t.Fatalf("expected ready state after restart, got %v (err=%q)", claudeTab.state, claudeTab.errMsg)
	}
	if claudeTab.lastCLICommand != "claude --continue --model sonnet --effort high" {
		t.Fatalf("unexpected restarted claude command: %q", claudeTab.lastCLICommand)
	}

	// 3. Codex subcommand resume ordering on restart (resume --last before --model / -c).
	codexTab := app.createCLITerminalTabInPane(&task, "", "codex", "Codex CLI", acphost.CLILaunchOptions{
		Model:  "gpt-6.2-sol[high]",
		Effort: "high",
		Prompt: "audit repo",
	})
	if codexTab == nil || codexTab.lastCLICommand != "codex --model gpt-6.2-sol -c model_reasoning_effort=high 'audit repo'" {
		t.Fatalf("unexpected fresh codex command: %+v", codexTab)
	}
	app.restartWorkspaceTermTab(&task, codexTab.ID)
	if codexTab.lastCLICommand != "codex resume --last --model gpt-6.2-sol -c model_reasoning_effort=high" {
		t.Fatalf("unexpected restarted codex command: %q", codexTab.lastCLICommand)
	}

	// 4a. Untouched empty CLI tab (no initial prompt, no user submission) must NEVER arm Resume=true
	//     on launch, restart, or DB reopen — preventing `--continue` from hijacking an unrelated old
	//     session in the same working directory across ALL engines (omp, claude-code, codex, antigravity).
	emptyOmp := app.createCLITerminalTabInPane(&task, "", "omp", "Oh My Pi 终端", acphost.CLILaunchOptions{})
	if emptyOmp == nil || emptyOmp.state != codeTermReady {
		t.Fatalf("expected ready empty omp tab, got %+v", emptyOmp)
	}
	if emptyOmp.lastCLICommand != "omp" {
		t.Fatalf("fresh empty omp command = %q, want %q", emptyOmp.lastCLICommand, "omp")
	}
	if emptyOmp.canResume || emptyOmp.launchOpts.Resume {
		t.Fatalf("untouched empty CLI tab must NOT arm canResume/Resume: %+v", emptyOmp)
	}
	// Accidental empty Enter or typing + Esc / Ctrl+C must NOT mark the empty tab resumable.
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), 0, ui.KeyEnter)
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), 0, ui.KeyH)
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), 0, ui.KeyEscape)
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), 0, ui.KeyEnter)
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), 0, ui.KeyA)
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), ui.Ctrl, ui.KeyC)
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), 0, ui.KeyEnter)
	if emptyOmp.canResume || emptyOmp.launchOpts.Resume {
		t.Fatalf("cancelled/empty input must NOT arm canResume: %+v", emptyOmp)
	}
	// Restarting untouched empty tab must launch fresh `omp` without `--continue`.
	app.restartWorkspaceTermTab(&task, emptyOmp.ID)
	if emptyOmp.lastCLICommand != "omp" || emptyOmp.canResume {
		t.Fatalf("restarting untouched empty omp tab must omit --continue, got cmd=%q canResume=%v", emptyOmp.lastCLICommand, emptyOmp.canResume)
	}

	// Reopening untouched persisted CLI tabs (CanResume: false, ExternalSessionRef: "") across engines must NOT trigger --continue / resume --last.
	for _, tc := range []struct {
		id      string
		engine  string
		wantCmd string
	}{
		{"empty-persisted-omp", "omp", "omp"},
		{"empty-persisted-claude", "claude-code", "claude"},
		{"empty-persisted-codex", "codex", "codex"},
		{"empty-persisted-agy", "antigravity", "agy"},
	} {
		restoredEmpty := app.restoreTerminalTab(&task, codedb.TaskSession{
			ID:        tc.id,
			TaskID:    task.ID,
			Kind:      codedb.CLITab,
			EngineID:  tc.engine,
			Title:     tc.engine + " 终端",
			CanResume: false,
		})
		if restoredEmpty == nil || restoredEmpty.canResume || restoredEmpty.launchOpts.Resume {
			t.Fatalf("restored untouched %s tab armed Resume unexpectedly: %+v", tc.engine, restoredEmpty)
		}
		app.startWorkspaceTermTabInit(restoredEmpty)
		if restoredEmpty.lastCLICommand != tc.wantCmd {
			t.Fatalf("restored untouched %s command = %q, want %q (must NOT hijack old session)", tc.engine, restoredEmpty.lastCLICommand, tc.wantCmd)
		}
	}

	// 4b. Submitting real user input in the live CLI tab marks CanResume=true in memory + DB,
	//     so restart and reopen DO resume with --continue.
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), 0, ui.KeyH)
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), 0, ui.KeyI)
	app.noteCLITerminalKey(emptyOmp, emptyOmp.gen.Load(), 0, ui.KeyEnter)
	if !emptyOmp.canResume || !emptyOmp.launchOpts.Resume {
		t.Fatalf("expected CanResume=true after real user submission, got %+v", emptyOmp)
	}
	app.restartWorkspaceTermTab(&task, emptyOmp.ID)
	if emptyOmp.lastCLICommand != "omp --continue" {
		t.Fatalf("restarting engaged omp tab = %q, want %q", emptyOmp.lastCLICommand, "omp --continue")
	}

	// 4c. Reloaded/hydrated persisted CLI tab with CanResume=true from DB launches with Resume=true immediately.
	restoredCLI := app.restoreTerminalTab(&task, codedb.TaskSession{
		ID:        "persisted-codex-tab",
		TaskID:    task.ID,
		Kind:      codedb.CLITab,
		EngineID:  "codex",
		Model:     "gpt-6.2-sol",
		Title:     "Codex CLI",
		CanResume: true,
	})
	if restoredCLI == nil || !restoredCLI.canResume || !restoredCLI.launchOpts.Resume {
		t.Fatalf("expected restored resumable CLI tab to arm Resume=true, got %+v", restoredCLI)
	}
	app.startWorkspaceTermTabInit(restoredCLI)
	if restoredCLI.lastCLICommand != "codex resume --last --model gpt-6.2-sol" {
		t.Fatalf("unexpected restored codex command: %q", restoredCLI.lastCLICommand)
	}

	// 5. Plain OS Shell tab stays unaffected by CLI resume logic.
	restoredShell := app.restoreTerminalTab(&task, codedb.TaskSession{
		ID:       "persisted-shell-tab",
		TaskID:   task.ID,
		Kind:     codedb.ShellTab,
		EngineID: "powershell",
		Title:    "本地终端",
	})
	if restoredShell == nil || restoredShell.launchOpts.Resume {
		t.Fatalf("expected plain shell tab Resume=false, got %+v", restoredShell)
	}
	app.restartWorkspaceTermTab(&task, restoredShell.ID)
	if restoredShell.lastCLICommand != "" || restoredShell.launchOpts.Resume {
		t.Fatalf("plain shell tab should not build a CLI launch command: %+v", restoredShell)
	}

	// 6. Fresh CLI tab whose PTY init fails before CLI ever ran must NOT switch to Resume=true on retry.
	app.code.newTerm = func(cwd string) (*terminal.Terminal, error) {
		return nil, errors.New("pty unavailable")
	}
	failedTab := app.createCLITerminalTabInPane(&task, "", "claude-code", "Claude Retry", acphost.CLILaunchOptions{
		Model:  "sonnet",
		Prompt: "first try",
	})
	if failedTab == nil || failedTab.state != codeTermFailed {
		t.Fatalf("expected failed state when PTY creation fails, got %+v", failedTab)
	}
	if failedTab.canResume || failedTab.launchOpts.Resume {
		t.Fatal("failed pre-launch CLI tab must not arm Resume=true")
	}
	app.code.newTerm = func(cwd string) (*terminal.Terminal, error) {
		term, err := terminal.New(terminal.Options{Command: shellCmd, Dir: cwd})
		if term != nil {
			terms = append(terms, term)
		}
		return term, err
	}
	app.restartWorkspaceTermTab(&task, failedTab.ID)
	if failedTab.lastCLICommand != "claude --model sonnet 'first try'" {
		t.Fatalf("retrying pre-launch failure should preserve fresh prompt and omit --continue, got %q", failedTab.lastCLICommand)
	}
}

func TestCLITerminalTabPowerShellNoVisibleWrapperEcho(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows PowerShell ConPTY wrapper-free launch test")
	}
	cmdExe, err := exec.LookPath("cmd.exe")
	if err != nil {
		t.Skip("cmd.exe not available")
	}
	psExe, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("powershell.exe not available")
	}

	app, _ := newTestApp(t)
	app.workspace = cds.WorkspaceCode
	app.ensureCodeInit()
	dir := t.TempDir()

	app.code.engines = []acphost.EngineInfo{{
		ID:          "test-clean-cli",
		Label:       "CleanCLI",
		Kind:        "interactive",
		Available:   true,
		SupportsTUI: true,
		TUICommand:  cmdExe,
		TUIArgs:     []string{"/c", "echo CLEAN_CLI_OUTPUT_OK"},
	}}
	task, err := app.createCodeTaskWithRequest(dir, codehost.CreateTaskReq{
		Title:              "Clean PS Launch",
		WorkspaceMode:      codedb.WorkspaceKindPlainDir,
		SkipInitialSession: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	var spawnedCmd []string
	app.code.newTermWithOpts = func(opts terminal.Options) (*terminal.Terminal, error) {
		// Ensure PowerShell dialect is exercised even if user default shell differs.
		if acphost.DetectShellDialect(opts.Command) != acphost.ShellPowerShell {
			opts.Command, _ = acphost.BuildInteractiveShellCLICommand(
				[]string{psExe, "-NoLogo"},
				acphost.FormatShellCommandLine(acphost.ShellPowerShell, cmdExe, []string{"/c", "echo CLEAN_CLI_OUTPUT_OK"}),
				"tangbao-shell-test",
			)
		}
		spawnedCmd = append([]string(nil), opts.Command...)
		return terminal.New(opts)
	}

	tab := app.createCLITerminalTabInPane(&task, "", "test-clean-cli", "CleanCLI 终端", acphost.CLILaunchOptions{})
	if tab == nil || tab.term == nil {
		t.Fatalf("expected live terminal tab, got %+v", tab)
	}
	t.Cleanup(func() { _ = tab.term.Close() })

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tab.term.Text(), "CLEAN_CLI_OUTPUT_OK") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	text := tab.term.Text()
	if !strings.Contains(text, "CLEAN_CLI_OUTPUT_OK") {
		t.Fatalf("CLI did not run via -NoExit -Command (spawned=%#v); text:\n%s", spawnedCmd, text)
	}
	for _, leaked := range []string{"try {", "finally {", "$Host.UI.RawUI.WindowTitle", "tangbao-shell-"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("internal shell wrapper text %q echoed visibly into terminal!\nspawned=%#v\ntext:\n%s", leaked, spawnedCmd, text)
		}
	}

	// Shell remains interactive after the CLI exits.
	tab.term.Send([]byte("Write-Output STILL_ALIVE_AFTER_CLEAN_EXIT\r"))
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(tab.term.Text(), "STILL_ALIVE_AFTER_CLEAN_EXIT") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("PowerShell did not remain interactive after clean CLI exit; text:\n%s", tab.term.Text())
}
