package nativeui

import (
	"context"
	"fmt"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"time"
)

// ---------- Right Dock (Terminal + Files) ----------

func (a *App) codeMainWidth(c *ui.Context) float32 {
	winW, _ := c.Size()
	if winW <= 0 {
		return 0
	}
	sideW := a.effectiveSidebarWidth()
	workW := winW - sideW
	if workW <= 0 {
		return 0
	}
	if !a.code.dockTerminal && !a.code.dockFiles {
		return workW
	}
	avail := workW - 1 // SplitPercent reserves one DIP for its divider.
	if avail <= 0 {
		return 0
	}
	pct := a.code.splitPercent
	if pct <= 0 {
		pct = codeDefaultSplitPct
	}
	pct = min(max(pct, 0), 100)
	minPane := c.Theme().Space(10)
	return min(max(avail*pct/100, minPane), max(avail-minPane, minPane))
}

func (a *App) codeDockPane(c *ui.Context, pal cds.Palette) {
	renderWorkspaceDockPane(c, pal, a.code.dockTerminal, a.code.dockFiles, &a.code.dockSplitPercent,
		func() { a.codeTerminalCard(c, pal) },
		func() { a.codeFilesCard(c, pal) },
	)
}

// ---------- Files Tab ----------

func (a *App) loadCodeFileTree(cwd string) {
	a.code.files.loadTree(a, cwd, a.codeCwdStillActive)
}

func (a *App) codeFilesCard(c *ui.Context, pal cds.Palette) {
	a.code.files.renderCard(a, c, pal, a.activeTaskCwd(), "请先选择工作区",
		a.codeCwdStillActive,
		func() { a.code.dockFiles = false },
	)
}

// ---------- Diff Main View (delegated to shared workspaceDiffState) ----------

// ---------- Paseo Workspace Multi-Tab Bar (Agent Tabs + Terminal Tabs) ----------

func (a *App) workspaceAgentTabs(task *codeTask) []codedb.TaskSession {
	if task == nil {
		return nil
	}
	if len(task.Sessions) > 0 {
		return task.Sessions
	}
	// In CodeHost mode, task.Sessions is authoritative (0 tabs is a valid state).
	if a.deps.CodeHost != nil {
		return nil
	}
	if strings.TrimSpace(task.TabID) == "" {
		return nil
	}
	return []codedb.TaskSession{{
		ID:         task.TabID,
		TaskID:     task.ID,
		Role:       codedb.SessionRoleImplementer,
		EngineID:   task.EngineID,
		ProviderID: task.ProviderID,
		Model:      task.Model,
	}}
}

func (a *App) addWorkspaceAgentTab(task *codeTask, engineID string) (codedb.TaskSession, error) {
	return a.addWorkspaceAgentTabToPane(task, "", engineID)
}

func (a *App) addWorkspaceAgentTabToPane(task *codeTask, paneID, engineID string) (codedb.TaskSession, error) {
	return a.createWorkspaceChatTab(task, paneID, codehost.CreateSessionReq{EngineID: engineID})
}

func (a *App) createWorkspaceChatTab(task *codeTask, paneID string, req codehost.CreateSessionReq) (codedb.TaskSession, error) {
	engineID := req.EngineID
	if task == nil || a.deps.CodeHost == nil {
		return codedb.TaskSession{}, fmt.Errorf("请先选择工作区")
	}
	if isRemovedNativeEngine(engineID, "") {
		engineID = ""
	}
	if engineID == "" {
		engineID = a.code.selectedEngine
	}
	if engineID == "" || isRemovedNativeEngine(engineID, "") {
		engineID = a.pickPreferredVisibleEngine(a.code.engines)
	}
	if engineID == "" {
		err := fmt.Errorf("未检测到支持 Chat UI 的编程引擎，请先在设置中安装或新建终端标签")
		a.Notify(err.Error())
		return codedb.TaskSession{}, err
	}
	if eng, ok := a.codeEngineByID(engineID); ok {
		if reason := eng.ChatUIBlockedReason(); reason != "" {
			a.Notify(reason)
			return codedb.TaskSession{}, fmt.Errorf("%s", reason)
		}
	}

	req.TaskID, req.EngineID, req.Kind, req.Activate = task.ID, engineID, codedb.ChatTab, true
	created, err := a.deps.CodeHost.CreateSession(context.Background(), req)
	if err != nil {
		a.Notify(err.Error())
		return codedb.TaskSession{}, err
	}
	task.Sessions = append(task.Sessions, created)
	task.ActiveSessionID = created.ID
	task.TabID = created.ID
	task.ActiveTermTabID = ""
	task.EngineID = created.EngineID
	a.code.selectedEngine = created.EngineID
	a.code.showDiff = false
	a.code.files.closePreview()
	a.code.scrollTabIntoViewID = created.ID

	sess := a.ensureCodeSession(created.ID)
	sess.sessionID = created.ID
	sess.taskID = task.ID
	sess.role = created.Role
	sess.readOnly = created.Role == codedb.SessionRoleReviewer
	sess.historyPrefix = created.HistoryPrefix
	sess.items = a.codePrefixItems(created.HistoryPrefix)
	sess.engineID = created.EngineID

	a.addTabToPane(task, paneID, created.ID)
	a.invalidateCodeUI()
	return created, nil
}

func (a *App) selectWorkspaceAgentTab(task *codeTask, sessionID string) {
	if task == nil || sessionID == "" {
		return
	}
	if a.code.renamingTabID != "" && a.code.renamingTabID != sessionID {
		a.cancelRenameWorkspaceTab()
	}
	a.reconcilePaneTree(task)
	if owner := findPaneOwningTab(task.paneRoot, sessionID); owner != nil {
		owner.ActiveTabID = sessionID
		task.activePaneID = owner.ID
	}
	task.ActiveTermTabID = ""
	a.code.showDiff = false
	a.code.files.closePreview()
	if len(task.Sessions) == 0 {
		task.ActiveSessionID = sessionID
		task.TabID = sessionID
		a.invalidateCodeUI()
		return
	}
	for _, ts := range task.Sessions {
		if ts.ID == sessionID {
			task.ActiveSessionID = ts.ID
			task.TabID = ts.ID
			if ts.EngineID != "" && !isRemovedNativeEngine(ts.EngineID, "") {
				task.EngineID = ts.EngineID
				a.code.selectedEngine = ts.EngineID
			}
			sess := a.ensureCodeSession(ts.ID)
			sess.sessionID = ts.ID
			sess.taskID = task.ID
			sess.role = ts.Role
			sess.readOnly = ts.Role == codedb.SessionRoleReviewer
			sess.engineID = ts.EngineID
			sess.unread = false
			if a.deps.ACP != nil && a.deps.ACP.HasSession(ts.ID) {
				sess.lastError = ""
			}
			for j := range task.Sessions {
				if task.Sessions[j].ID == ts.ID {
					task.Sessions[j].Unread = false
					break
				}
			}
			if sess.externalSessionRef == "" && ts.ExternalSessionRef != "" {
				sess.externalSessionRef = ts.ExternalSessionRef
				sess.canResume = ts.CanResume
			}
			a.hydrateLiveACPSession(task, ts.ID)
			if a.deps.CodeHost != nil {
				_ = a.deps.CodeHost.MarkSessionRead(context.Background(), ts.ID)
				_, _ = a.deps.CodeHost.UpdateTask(context.Background(), codehost.UpdateTaskReq{
					TaskID:          task.ID,
					ActiveSessionID: &ts.ID,
				})
			}
			a.invalidateCodeUI()
			return
		}
	}
}

func (a *App) deleteWorkspaceTab(id string) error {
	host, ok := a.deps.CodeHost.(codehost.TaskLifecycleClient)
	if !ok {
		return fmt.Errorf("当前工作区主机不支持关闭标签")
	}
	return host.DeleteSession(context.Background(), id)
}

func (a *App) disposeWorkspaceAgentTab(task *codeTask, sessionID string) bool {
	if task == nil || sessionID == "" {
		return false
	}
	if a.code.renamingTabID == sessionID {
		a.cancelRenameWorkspaceTab()
	}
	idx := -1
	for i, ts := range task.Sessions {
		if ts.ID == sessionID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	if err := a.deleteWorkspaceTab(sessionID); err != nil {
		a.Notify(err.Error())
		return false
	}
	a.closeCodeSession(sessionID)
	delete(a.code.sessions, sessionID)
	task.Sessions = append(task.Sessions[:idx], task.Sessions[idx+1:]...)
	return true
}

func (a *App) closeWorkspaceAgentTab(task *codeTask, sessionID string) {
	if task == nil || sessionID == "" {
		return
	}
	idx := -1
	for i, ts := range task.Sessions {
		if ts.ID == sessionID {
			idx = i
			break
		}
	}
	if !a.disposeWorkspaceAgentTab(task, sessionID) {
		return
	}
	if task.ActiveSessionID == sessionID || task.TabID == sessionID {
		if len(task.Sessions) > 0 {
			nextIdx := idx
			if nextIdx >= len(task.Sessions) {
				nextIdx = len(task.Sessions) - 1
			}
			next := task.Sessions[nextIdx]
			task.ActiveSessionID = next.ID
			task.TabID = next.ID
			if next.EngineID != "" && !isRemovedNativeEngine(next.EngineID, "") {
				task.EngineID = next.EngineID
				a.code.selectedEngine = next.EngineID
			}
			if task.ActiveTermTabID == "" && a.deps.CodeHost != nil {
				_, _ = a.deps.CodeHost.UpdateTask(context.Background(), codehost.UpdateTaskReq{
					TaskID:          task.ID,
					ActiveSessionID: &next.ID,
				})
			}
		} else {
			task.ActiveSessionID = ""
			task.TabID = ""
			if tabs := a.code.termTabsByTask[task.ID]; len(tabs) > 0 && task.ActiveTermTabID == "" {
				a.selectWorkspaceTermTab(task, tabs[0].ID)
			}
		}
	}
	a.reconcilePaneTree(task)
	a.saveSplitLayout(task)
	a.invalidateCodeUI()
}

func (a *App) closeOtherWorkspaceTabs(task *codeTask, keepID string, keepIsTerm bool) {
	if task == nil {
		return
	}
	if !keepIsTerm {
		agentIDs := make([]string, 0, len(task.Sessions))
		for _, ts := range task.Sessions {
			if ts.ID != keepID {
				agentIDs = append(agentIDs, ts.ID)
			}
		}
		for _, id := range agentIDs {
			a.closeWorkspaceAgentTab(task, id)
		}
		termIDs := make([]string, 0, len(a.code.termTabsByTask[task.ID]))
		for _, tt := range a.code.termTabsByTask[task.ID] {
			termIDs = append(termIDs, tt.ID)
		}
		for _, id := range termIDs {
			a.closeWorkspaceTermTab(task, id)
		}
		a.selectWorkspaceAgentTab(task, keepID)
		a.reconcilePaneTree(task)
		a.saveSplitLayout(task)
		return
	}

	agentIDs := make([]string, 0, len(task.Sessions))
	for _, ts := range task.Sessions {
		agentIDs = append(agentIDs, ts.ID)
	}
	for _, id := range agentIDs {
		a.closeWorkspaceAgentTab(task, id)
	}
	termIDs := make([]string, 0, len(a.code.termTabsByTask[task.ID]))
	for _, tt := range a.code.termTabsByTask[task.ID] {
		if tt.ID != keepID {
			termIDs = append(termIDs, tt.ID)
		}
	}
	for _, id := range termIDs {
		a.closeWorkspaceTermTab(task, id)
	}
	a.selectWorkspaceTermTab(task, keepID)
	a.reconcilePaneTree(task)
	a.saveSplitLayout(task)
}

func (a *App) startRenameWorkspaceTab(tabID string, isTerm bool, currentTitle string) {
	a.code.renamingTabID = tabID
	a.code.renamingTabIsTerm = isTerm
	a.code.renameTabDraft = currentTitle
}

func (a *App) cancelRenameWorkspaceTab() {
	a.code.renamingTabID = ""
	a.code.renamingTabIsTerm = false
	a.code.renameTabDraft = ""
}

func (a *App) commitRenameWorkspaceTab(task *codeTask, tabID string, isTerm bool, newTitle string) {
	title := strings.TrimSpace(newTitle)
	if task != nil && title != "" {
		if isTerm {
			if tt := a.findWorkspaceTermTab(task.ID, tabID); tt != nil {
				if _, err := a.deps.CodeHost.UpdateSessionStatus(context.Background(), codehost.UpdateSessionStatusReq{SessionID: tabID, Title: &title}); err != nil {
					a.Notify(err.Error())
					return
				}
				tt.Title = title
			}
		} else {
			for i := range task.Sessions {
				if task.Sessions[i].ID == tabID {
					task.Sessions[i].Title = title
					if a.deps.CodeHost != nil {
						_, _ = a.deps.CodeHost.UpdateSessionStatus(context.Background(), codehost.UpdateSessionStatusReq{
							SessionID: tabID,
							Title:     &title,
						})
					}
					break
				}
			}
		}
	}
	a.cancelRenameWorkspaceTab()
}

func (a *App) findWorkspaceTermTab(taskID, tabID string) *codeWorkspaceTermTab {
	for _, tt := range a.code.termTabsByTask[taskID] {
		if tt.ID == tabID {
			return tt
		}
	}
	return nil
}

func (a *App) addWorkspaceTerminalTab(task *codeTask) *codeWorkspaceTermTab {
	return a.addWorkspaceTerminalTabToPane(task, "")
}

func (a *App) addWorkspaceTerminalTabToPane(task *codeTask, paneID string) *codeWorkspaceTermTab {
	return a.createTerminalTabInPane(task, paneID, codedb.ShellTab, "", "本地 Shell")
}

func (a *App) addWorkspaceAgentTerminalTab(task *codeTask, eng acphost.EngineInfo) *codeWorkspaceTermTab {
	return a.createCLITerminalTabInPane(task, "", eng.ID, eng.Label+" CLI", acphost.CLILaunchOptions{})
}

func (a *App) createCLITerminalTabInPane(task *codeTask, paneID, engine, title string, opts acphost.CLILaunchOptions) *codeWorkspaceTermTab {
	tab, err := a.deps.CodeHost.CreateSession(context.Background(), codehost.CreateSessionReq{TaskID: task.ID, Activate: true, Kind: codedb.CLITab, EngineID: engine, Title: title})
	if err != nil {
		a.Notify("创建终端失败：" + err.Error())
		return nil
	}
	tt := a.restoreTerminalTab(task, tab)
	tt.launchOpts = opts
	a.addTabToPane(task, paneID, tt.ID)
	a.showTerminalTab(task, tt.ID)
	return tt
}

func (a *App) createTerminalTabInPane(task *codeTask, paneID string, kind codedb.TabKind, engine, title string) *codeWorkspaceTermTab {
	return a.createTerminalTabInPaneWithCmd(task, paneID, kind, engine, title, nil)
}

func (a *App) createTerminalTabInPaneWithCmd(task *codeTask, paneID string, kind codedb.TabKind, engine, title string, cmd []string) *codeWorkspaceTermTab {
	tab, err := a.deps.CodeHost.CreateSession(context.Background(), codehost.CreateSessionReq{TaskID: task.ID, Activate: true, Kind: kind, EngineID: engine, Title: title})
	if err != nil {
		a.Notify("创建终端失败：" + err.Error())
		return nil
	}
	tt := a.restoreTerminalTab(task, tab)
	if len(cmd) > 0 {
		tt.Command = append([]string(nil), cmd...)
	}
	a.addTabToPane(task, paneID, tt.ID)
	a.showTerminalTab(task, tt.ID)
	return tt
}

func (a *App) restoreTerminalTab(task *codeTask, tab codedb.TaskSession) *codeWorkspaceTermTab {
	if existing := a.findWorkspaceTermTab(task.ID, tab.ID); existing != nil {
		return existing
	}
	tt := &codeWorkspaceTermTab{ID: tab.ID, Title: tab.Title, Dir: task.effectiveCwd(), EngineID: tab.EngineID, Kind: tab.Kind}
	if tt.Title == "" {
		tt.Title = tab.EngineID + " CLI"
	}
	if tab.Kind == codedb.CLITab {
		// Persisted CLI tabs restored across restarts resume their previous session;
		// createCLITerminalTabInPane overwrites launchOpts for brand-new tabs.
		tt.launchOpts = acphost.CLILaunchOptions{
			Model:     strings.TrimSpace(tab.Model),
			Resume:    true,
			SessionID: strings.TrimSpace(tab.ExternalSessionRef),
		}
	}
	a.code.termTabsByTask[task.ID] = append(a.code.termTabsByTask[task.ID], tt)
	return tt
}

func (a *App) selectWorkspaceTermTab(task *codeTask, tabID string) {
	if _, err := a.deps.CodeHost.UpdateTask(context.Background(), codehost.UpdateTaskReq{TaskID: task.ID, ActiveSessionID: &tabID}); err != nil {
		a.Notify(err.Error())
		return
	}
	a.showTerminalTab(task, tabID)
}

func (a *App) showTerminalTab(task *codeTask, tabID string) {
	a.reconcilePaneTree(task)
	if owner := findPaneOwningTab(task.paneRoot, tabID); owner != nil {
		owner.ActiveTabID = tabID
		task.activePaneID = owner.ID
	}
	task.ActiveTermTabID = tabID
	a.code.showDiff = false
	a.code.files.closePreview()
	a.code.scrollTabIntoViewID = tabID
	if tt := a.findWorkspaceTermTab(task.ID, tabID); tt != nil {
		tt.focusOnReady = true
		tt.loadingFocus = true
		a.startWorkspaceTermTabInit(tt)
	}
	a.invalidateCodeUI()
}

func (a *App) restartWorkspaceTermTab(task *codeTask, tabID string) {
	if task == nil || tabID == "" {
		return
	}
	tt := a.findWorkspaceTermTab(task.ID, tabID)
	if tt == nil {
		return
	}
	if tt.Kind == codedb.CLITab && !tt.shellFallback && (tt.term != nil || tt.state == codeTermReady) {
		tt.launchOpts.Resume = true
		tt.launchOpts.Prompt = ""
	}
	a.closeWorkspaceTermTabInstance(tt)
	a.startWorkspaceTermTabInit(tt)
	a.invalidateCodeUI()
}

func (a *App) disposeWorkspaceTermTab(task *codeTask, tabID string) bool {
	if task == nil || tabID == "" {
		return false
	}
	if a.code.renamingTabID == tabID {
		a.cancelRenameWorkspaceTab()
	}
	tabs := a.code.termTabsByTask[task.ID]
	idx := -1
	for i, tt := range tabs {
		if tt.ID == tabID {
			if err := a.deleteWorkspaceTab(tabID); err != nil {
				a.Notify(err.Error())
				return false
			}
			idx = i
			a.closeWorkspaceTermTabInstance(tt)
			break
		}
	}
	if idx < 0 {
		return false
	}
	tabs = append(tabs[:idx], tabs[idx+1:]...)
	a.code.termTabsByTask[task.ID] = tabs
	return true
}

func (a *App) disposeWorkspaceTab(task *codeTask, tabID string) bool {
	if a.disposeWorkspaceTermTab(task, tabID) {
		return true
	}
	return a.disposeWorkspaceAgentTab(task, tabID)
}

func (a *App) closeWorkspaceTermTab(task *codeTask, tabID string) {
	if task == nil {
		return
	}
	tabs := a.code.termTabsByTask[task.ID]
	idx := -1
	for i, tt := range tabs {
		if tt.ID == tabID {
			idx = i
			break
		}
	}
	if !a.disposeWorkspaceTermTab(task, tabID) {
		return
	}
	tabs = a.code.termTabsByTask[task.ID]
	if task.ActiveTermTabID == tabID {
		if len(tabs) > 0 {
			nextIdx := idx
			if nextIdx >= len(tabs) {
				nextIdx = len(tabs) - 1
			}
			a.selectWorkspaceTermTab(task, tabs[nextIdx].ID)
		} else {
			task.ActiveTermTabID = ""
			if len(task.Sessions) > 0 {
				a.selectWorkspaceAgentTab(task, task.Sessions[0].ID)
			}
		}
	}
	a.reconcilePaneTree(task)
	a.saveSplitLayout(task)
	a.invalidateCodeUI()
}

func (a *App) closeWorkspaceTermTabInstance(tt *codeWorkspaceTermTab) {
	if tt == nil {
		return
	}
	tt.gen.Add(1)
	if pending := tt.pending.Swap(nil); pending != nil {
		if a.win == nil {
			_ = pending.Close()
		} else {
			go func(t *terminal.Terminal) { _ = t.Close() }(pending)
		}
	}
	if tt.term != nil {
		t := tt.term
		tt.term = nil
		if a.win == nil {
			_ = t.Close()
		} else {
			go func(term *terminal.Terminal) { _ = term.Close() }(t)
		}
	}
	tt.state = codeTermIdle
	tt.exited = false
	tt.exitCode = 0
	tt.liveTitle = ""
	tt.shellFallback = false
	tt.errMsg = ""
}

func defaultInteractiveShellCmd() []string {
	if shells := detectLocalShells(); len(shells) > 0 && len(shells[0].Cmd) > 0 {
		return append([]string(nil), shells[0].Cmd...)
	}
	return nil
}

func (a *App) injectWorkspaceTermCommand(tt *codeWorkspaceTermTab, term *terminal.Terminal, gen uint64, cmdLine string) {
	if tt == nil || term == nil || strings.TrimSpace(cmdLine) == "" {
		return
	}
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			if a.code.termClosed.Load() || tt.gen.Load() != gen {
				return
			}
			select {
			case <-term.Done():
				return
			default:
			}
			if strings.TrimSpace(term.Text()) != "" || time.Now().After(deadline) {
				break
			}
			<-ticker.C
		}
		if a.code.termClosed.Load() || tt.gen.Load() != gen {
			return
		}
		if runtime.GOOS == "windows" {
			select {
			case <-term.Done():
				return
			case <-time.After(80 * time.Millisecond):
			}
		}
		if a.code.termClosed.Load() || tt.gen.Load() != gen {
			return
		}
		term.Send([]byte(cmdLine + "\r"))
	}()
}

func (a *App) startWorkspaceTermTabInit(tt *codeWorkspaceTermTab) {
	if tt == nil || a.code.termClosed.Load() || tt.state != codeTermIdle {
		return
	}
	var extraEnv map[string]string
	var shellCmd []string
	var cliCmdLine string
	if tt.Kind == codedb.CLITab {
		eng, ok := a.codeEngineByID(tt.EngineID)
		if (!ok || !eng.Available) && a.code.enginesLoading {
			return
		}
		// Always spawn a real interactive shell so CLI startup errors, Ctrl+C,
		// or /exit return to a live prompt instead of turning into a dead tab.
		shellCmd = defaultInteractiveShellCmd()
		if ok && eng.Available && eng.SupportsTerminalCLI() {
			plan := acphost.BuildTerminalCLILaunch(eng, tt.launchOpts)
			extraEnv = plan.Env
			if plan.Command != "" {
				dialect := acphost.DetectShellDialect(shellCmd)
				cliCmdLine = acphost.FormatShellCommandLine(dialect, plan.Command, plan.Args)
			}
		} else {
			a.Notify("引擎 CLI 不可用：" + tt.EngineID + "（已打开交互式终端）")
		}
	} else {
		shellCmd = append([]string(nil), tt.Command...)
	}
	tt.lastCLICommand = cliCmdLine
	tt.shellFallback = tt.Kind == codedb.CLITab && cliCmdLine == ""
	dir := tt.Dir
	gen := tt.gen.Add(1)
	shellMarker := "tangbao-shell-" + codedb.GenerateID()
	if cliCmdLine != "" {
		switch acphost.DetectShellDialect(shellCmd) {
		case acphost.ShellPowerShell:
			cliCmdLine = "try { " + cliCmdLine + " } finally { $Host.UI.RawUI.WindowTitle = '" + shellMarker + "' }"
		case acphost.ShellCMD:
			cliCmdLine += " & title " + shellMarker
		default:
			cliCmdLine += "; printf '\\033]2;" + shellMarker + "\\007'"
		}
	}
	isDark := a.effectiveDark()
	accent := a.accentColorValue()
	lightTheme, darkTheme := terminalThemePair(accent)
	env := terminalThemeEnv(isDark)
	if len(extraEnv) > 0 {
		keys := make([]string, 0, len(extraEnv))
		for k := range extraEnv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			env = append(env, k+"="+extraEnv[k])
		}
	}
	newTerm := a.code.newTerm
	if newTerm == nil {
		if a.win == nil {
			tt.state = codeTermFailed
			tt.errMsg = "当前环境未加载嵌入式终端组件。"
			return
		}
		newTerm = func(dir string) (*terminal.Terminal, error) {
			return terminal.New(terminal.Options{
				Command:   shellCmd,
				Env:       env,
				Font:      terminal.Font{Family: cds.FontMono, Size: cds.TextCaption},
				Theme:     lightTheme,
				DarkTheme: darkTheme,
				Cursor:    terminal.CursorBar,
				Dir:       dir,
				OnExit: func(code int) {
					a.runOnUI(func() {
						if tt.gen.Load() == gen {
							tt.exited = true
							tt.exitCode = code
							a.invalidateCodeUI()
						}
					})
				},
				OnTitle: func(title string) {
					title = strings.TrimSpace(title)
					if title == "" {
						return
					}
					a.runOnUI(func() {
						if tt.gen.Load() == gen {
							if title == shellMarker {
								tt.shellFallback = true
								tt.liveTitle = ""
							} else {
								tt.liveTitle = title
							}
							a.invalidateCodeUI()
						}
					})
				},
			})
		}
	}
	apply := func(term *terminal.Terminal, err error) {
		if a.code.termClosed.Load() || tt.gen.Load() != gen {
			if term != nil {
				if a.win == nil {
					_ = term.Close()
				} else {
					go func(t *terminal.Terminal) { _ = t.Close() }(term)
				}
			}
			return
		}
		if err != nil {
			if term != nil {
				_ = term.Close()
			}
			tt.errMsg = err.Error()
			tt.state = codeTermFailed
		} else if term == nil {
			tt.errMsg = "未能创建终端实例"
			tt.state = codeTermFailed
		} else {
			if isDark {
				term.UseTheme(darkTheme)
				tt.termTheme = newTerminalThemeStamp(cds.DarkPaletteWithAccent(accent))
			} else {
				term.UseTheme(lightTheme)
				tt.termTheme = newTerminalThemeStamp(cds.LightPaletteWithAccent(accent))
			}
			tt.term = term
			tt.errMsg = ""
			tt.state = codeTermReady
			tt.launchOpts.Prompt = ""
			if cliCmdLine != "" {
				tt.launchOpts.Resume = true
				a.injectWorkspaceTermCommand(tt, term, gen, cliCmdLine)
			}
		}
	}
	if a.win == nil {
		apply(newTerm(dir))
		return
	}
	tt.state = codeTermLoading
	go func() {
		term, err := newTerm(dir)
		if a.code.termClosed.Load() || tt.gen.Load() != gen {
			if term != nil {
				_ = term.Close()
			}
			return
		}
		if prev := tt.pending.Swap(term); prev != nil {
			_ = prev.Close()
		}
		a.runOnUI(func() {
			if tt.gen.Load() != gen {
				if pending := tt.pending.Swap(nil); pending != nil {
					go func(t *terminal.Terminal) { _ = t.Close() }(pending)
				}
				return
			}
			apply(tt.pending.Swap(nil), err)
		})
	}()
}

func (a *App) agentTabBaseLabel(ts codedb.TaskSession) string {
	if strings.TrimSpace(ts.EngineID) == "" || isRemovedNativeEngine(ts.EngineID, "") {
		if pref := a.pickPreferredVisibleEngine(a.code.engines); pref != "" {
			return a.codeEngineSelectorLabel(pref)
		}
		return "引擎"
	}
	return a.codeEngineSelectorLabel(ts.EngineID)
}

func (a *App) agentTabBrandHints(ts codedb.TaskSession) []string {
	var hints []string
	if strings.TrimSpace(ts.EngineID) != "" && !isRemovedNativeEngine(ts.EngineID, "") {
		if eng, ok := a.codeEngineByID(ts.EngineID); ok {
			if strings.TrimSpace(eng.Icon) != "" {
				hints = append(hints, eng.Icon)
			}
			hints = append(hints, ts.EngineID)
			if eng.Label != "" {
				hints = append(hints, eng.Label)
			}
			if strings.TrimSpace(eng.Command) != "" {
				hints = append(hints, filepath.Base(eng.Command))
			}
		} else {
			hints = append(hints, ts.EngineID)
		}
	}
	if strings.TrimSpace(ts.Title) != "" {
		hints = append(hints, ts.Title)
	}
	if strings.TrimSpace(ts.Model) != "" {
		hints = append(hints, ts.Model)
	}
	if strings.TrimSpace(ts.ProviderID) != "" {
		hints = append(hints, ts.ProviderID)
	}
	return hints
}

func (a *App) termTabBrandHints(tt *codeWorkspaceTermTab) []string {
	if tt == nil {
		return nil
	}
	if tt.shellFallback || tt.exited {
		return nil
	}
	var hints []string
	if strings.TrimSpace(tt.EngineID) != "" {
		if eng, ok := a.codeEngineByID(tt.EngineID); ok {
			if strings.TrimSpace(eng.Icon) != "" {
				hints = append(hints, eng.Icon)
			}
			hints = append(hints, tt.EngineID)
			if eng.Label != "" {
				hints = append(hints, eng.Label)
			}
		} else {
			hints = append(hints, tt.EngineID)
		}
	}
	if len(tt.Command) > 0 && strings.TrimSpace(tt.Command[0]) != "" {
		hints = append(hints, filepath.Base(tt.Command[0]))
	}
	if strings.TrimSpace(tt.Title) != "" {
		hints = append(hints, tt.Title)
	}
	return hints
}

func (tt *codeWorkspaceTermTab) displayTitle() string {
	if tt.shellFallback {
		return "终端"
	}
	return tt.Title
}

type workspaceTabEntry struct {
	id         string
	label      string
	isTerm     bool
	active     bool
	showDot    bool
	dot        cds.StatusKind
	tooltip    string
	brandHints []string
	fallback   string
}

func (a *App) workspaceAgentTabStatus(ts codedb.TaskSession, sess *codeSession) (cds.StatusKind, string) {
	hasPending := sess != nil && sess.pendingQuestion
	if !hasPending && sess != nil {
		for _, it := range sess.items {
			if it.kind == codeItemApproval && it.approval != nil && it.approval.State == cds.ApprovalPending {
				hasPending = true
				break
			}
		}
	}
	if (sess != nil && (sess.running || sess.starting)) || hasPending {
		return cds.StatusRunning, "工作中"
	}
	hasLive := false
	if a.deps.ACP != nil && a.deps.ACP.HasSession(ts.ID) {
		hasLive = true
	}
	if hasLive {
		return cds.StatusSuccess, "已开启"
	}
	if sess != nil && sess.lastError != "" {
		return cds.StatusError, "已关闭（上次运行出错）"
	}
	return cds.StatusReady, "已关闭"
}

func (a *App) workspaceTaskTabEntries(task *codeTask) map[string]workspaceTabEntry {
	agentTabs := a.workspaceAgentTabs(task)
	termTabs := a.code.termTabsByTask[task.ID]

	// Disambiguate duplicate auto-generated engine names inside the same workspace ("Codex", "Codex 2").
	engineCounts := make(map[string]int, len(agentTabs))
	for _, ts := range agentTabs {
		if strings.TrimSpace(ts.Title) != "" {
			continue
		}
		lbl := a.agentTabBaseLabel(ts)
		engineCounts[lbl]++
	}
	engineSeen := make(map[string]int, len(agentTabs))

	entries := make(map[string]workspaceTabEntry, len(agentTabs)+len(termTabs))
	for _, ts := range agentTabs {
		tabLabel := strings.TrimSpace(ts.Title)
		if tabLabel == "" {
			lbl := a.agentTabBaseLabel(ts)
			engineSeen[lbl]++
			tabLabel = lbl
			if engineCounts[lbl] > 1 {
				tabLabel = fmt.Sprintf("%s %d", lbl, engineSeen[lbl])
			}
		}
		sess := a.code.sessions[ts.ID]
		dot, _ := a.workspaceAgentTabStatus(ts, sess)
		entries[ts.ID] = workspaceTabEntry{
			id:         ts.ID,
			label:      tabLabel,
			isTerm:     false,
			showDot:    dot != cds.StatusReady,
			dot:        dot,
			brandHints: a.agentTabBrandHints(ts),
			fallback:   "engine",
		}
	}
	for _, tt := range termTabs {
		hints := a.termTabBrandHints(tt)
		if !cds.HasBrandIcon(hints...) {
			hints = nil
		}
		entries[tt.ID] = workspaceTabEntry{
			id:         tt.ID,
			label:      tt.displayTitle(),
			isTerm:     true,
			showDot:    false,
			dot:        cds.StatusReady,
			brandHints: hints,
			fallback:   "terminal",
		}
	}
	return entries
}

func (a *App) renderWorkspacePaneTabBar(
	c *ui.Context,
	pal cds.Palette,
	task *codeTask,
	pane *workspacePaneNode,
	isSplit, isActivePane bool,
) bool {
	if task == nil || pane == nil {
		return false
	}
	byID := a.workspaceTaskTabEntries(task)
	paneEntries := make([]workspaceTabEntry, 0, len(pane.TabIDs))
	overlayActive := a.code.hasMainOverlay(&a.code.files)
	for _, id := range pane.TabIDs {
		e, ok := byID[id]
		if !ok {
			continue
		}
		e.active = !overlayActive && pane.ActiveTabID == id
		paneEntries = append(paneEntries, e)
	}

	totalTabs := len(paneEntries)
	scrollSt := a.paneScrollState(pane.ID)
	overflowing := scrollSt.MaxX > 1
	var activeTermTab *codeWorkspaceTermTab
	if !overlayActive && pane.ActiveTabID != "" {
		activeTermTab = a.findWorkspaceTermTab(task.ID, pane.ActiveTabID)
	}

	dragging := false
	bar := ui.Row(c).
		FillWidth().
		Height(cds.WorkspaceTabHeight).
		Shrink(0).
		Padding(0, 6, 0, 0).
		Background(pal.Surface0).
		BorderWidth(0, 0, 1, 0).
		BorderColor(pal.Border).
		AlignItems(ui.Stretch).
		Label("工作区标签栏")
	if isSplit && !isActivePane {
		bar.Background(pal.Surface0.Mix(pal.CanvasBg, 0.35))
	}
	if drag, ok := ui.DragOver[workspaceTabDrag](bar); ok && drag.TaskID == task.ID && drag.TabID != "" && drag.SourcePaneID != pane.ID {
		bar.Background(pal.Brand.Alpha(0.10))
	}
	if drag, ok := ui.Drop[workspaceTabDrag](bar); ok && drag.TaskID == task.ID && drag.TabID != "" {
		a.moveTabToPane(task, drag.TabID, pane.ID, -1)
		a.code.isDraggingTab = false
		a.code.draggingTab = workspaceTabDrag{}
	}
	bar.Children(func() {
		if overflowing {
			canLeft := scrollSt.X > 1
			ui.Box(c).FillHeight().Center().Padding(0, 2).Shrink(0).Children(func() {
				if cds.IconButtonSized(c, pal, "chevron-left", "向左滚动标签", 22, false).Disabled(!canLeft).Clicked() {
					scrollSt.ScrollTo(max(float32(0), scrollSt.X-160), 0, ui.Smooth)
				}
			})
		}

		tabScroll := ui.ScrollHorizontal(c).
			Shrink(1).
			MinWidth(0).
			Height(cds.WorkspaceTabHeight).
			AlignItems(ui.Stretch).
			Scrollbars(false).
			TrackScroll(scrollSt).
			Label("标签滚动区")
		if overflowing {
			tabScroll.Grow(1)
		}
		tabScroll.Children(func() {
			for idx, entry := range paneEntries {
				e := entry
				c.Key(pane.ID + "-tab-" + e.id)
				if a.renderWorkspacePaneTabChip(c, pal, task, pane, e, idx, isActivePane, totalTabs > 1) {
					dragging = true
				}
			}
		})

		if overflowing {
			canRight := scrollSt.X < scrollSt.MaxX-1
			ui.Box(c).FillHeight().Center().Padding(0, 2).Shrink(0).Children(func() {
				if cds.IconButtonSized(c, pal, "chevron-right", "向右滚动标签", 22, false).Disabled(!canRight).Clicked() {
					scrollSt.ScrollTo(min(scrollSt.MaxX, scrollSt.X+160), 0, ui.Smooth)
				}
			})
		}

		ui.Box(c).FillHeight().Center().Padding(0, 4).Shrink(0).Children(func() {
			a.workspaceLauncher(c, pal, task, pane.ID)
		})

		if !overflowing {
			ui.Spacer(c)
		}

		ui.Row(c).Shrink(0).Padding(0, 6, 0, 2).AlignItems(ui.Center).Gap(2).Children(func() {
			if task.zoomedPaneID == pane.ID {
				restoreBtn := ui.ButtonBase(c).
					Height(20).
					Padding(0, 6).
					Radius(cds.RadiusBtnXS).
					AlignItems(ui.Center).
					Gap(3).
					Background(pal.BrandSubtle).
					Border(1, pal.Brand.Alpha(0.35)).
					Label("还原分屏").
					Tooltip("退出窗格放大视图")
				restoreBtn.Children(func() {
					ui.Text(c, "还原分屏").FontSize(11).FontWeight(600).TextColor(pal.Brand).SingleLine()
				})
				if restoreBtn.Clicked() {
					a.toggleZoomPane(task, pane.ID)
				}
			}
			if cds.IconButtonSized(c, pal, "split", "向右分屏 (Ctrl+\\)", 22, false).Clicked() {
				a.splitPane(task, pane.ID, splitHorizontal, false, "")
			}
			if cds.IconButtonSized(c, pal, "split-vertical", "向下分屏 (Ctrl+Shift+\\)", 22, false).Clicked() {
				a.splitPane(task, pane.ID, splitVertical, false, "")
			}
			if activeTermTab != nil {
				termLoading := activeTermTab.state == codeTermLoading
				if cds.IconButtonSized(c, pal, "refresh", "重启终端", 22, termLoading).Disabled(termLoading).Clicked() {
					a.restartWorkspaceTermTab(task, activeTermTab.ID)
					c.Invalidate()
				}
			}
			if isSplit {
				splitMenuBtn := cds.IconButtonSized(c, pal, "maximize", "分屏操作", 22, task.zoomedPaneID == pane.ID)
				splitMenuBtn.PopoverMenuButton(func(m *ui.Menu) {
					if m.Item("切换分屏方向").Chosen() {
						a.focusWorkspacePane(task, pane.ID)
						a.toggleSplitAxis(task)
					}
					if m.Item("交换窗格位置").Chosen() {
						a.focusWorkspacePane(task, pane.ID)
						a.swapSplitPanes(task)
					}
					if m.Item("均分分屏比例").Chosen() {
						a.equalizeSplitRatios(task)
					}
					zoomLabel := "放大当前窗格"
					if task.zoomedPaneID == pane.ID {
						zoomLabel = "还原分屏布局"
					}
					if m.Item(zoomLabel).Chosen() {
						a.toggleZoomPane(task, pane.ID)
					}
					m.Separator()
					if m.Item("合并到相邻分屏").Chosen() {
						task.mergePaneID = pane.ID
					}
					if m.Item("关闭此分屏").Chosen() {
						task.closePaneID = pane.ID
					}
				})
				if cds.IconButtonSized(c, pal, "close", "关闭此分屏", 22, false).Clicked() {
					task.closePaneID = pane.ID
				}
			}

			if !isSplit && (task.WorkspaceKind == codedb.WorkspaceKindManagedWorktree || task.WorkspaceKind == codedb.WorkspaceKindAdoptedWorktree) {
				icon, kindLabel := workspaceKindMeta(*task)
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(4).Padding(0, 4, 0, 4).Children(func() {
					cds.IconView(c, icon, cds.IconSizeXS, pal.TextMuted)
					ui.Text(c, kindLabel).
						FontSize(cds.TextMicro).
						TextColor(pal.TextMuted).
						SingleLine()
				})
			}

			if totalTabs >= 3 || overflowing {
				listBtn := ui.ButtonBase(c).
					Height(22).
					Padding(0, 5).
					Radius(cds.RadiusBtnXS).
					Shrink(0).
					AlignItems(ui.Center).
					Gap(3).
					Label("所有标签")
				bg := ui.Transparent
				if listBtn.Hovered() || listBtn.Pressed() {
					bg = pal.Surface2
				}
				listBtn.Background(bg).Children(func() {
					ui.Text(c, fmt.Sprint(totalTabs)).
						FontSize(11).
						FontWeight(600).
						TextColor(pal.TextMuted).
						SingleLine()
					cds.IconView(c, "chevron-down", cds.IconSizeXS, pal.TextSecondary)
				})
				listBtn.PopoverMenuButton(func(m *ui.Menu) {
					for _, entry := range paneEntries {
						e := entry
						if m.Item(e.label).Radio(e.active).Chosen() {
							task.activePaneID = pane.ID
							a.code.scrollTabIntoViewID = e.id
							if e.isTerm {
								a.selectWorkspaceTermTab(task, e.id)
							} else {
								a.selectWorkspaceAgentTab(task, e.id)
							}
							c.Invalidate()
						}
					}
				})
			}
		})
	})
	return dragging
}

func (a *App) renderWorkspacePaneTabChip(
	c *ui.Context,
	pal cds.Palette,
	task *codeTask,
	pane *workspacePaneNode,
	e workspaceTabEntry,
	idx int,
	isActivePane bool,
	hasOtherTabs bool,
) bool {
	if a.code.renamingTabID == e.id {
		editRow := ui.Row(c).
			Height(cds.WorkspaceTabHeight-6).
			MinWidth(130).
			MaxWidth(210).
			Shrink(0).
			Margin(3, 4, 3, 4).
			Padding(0, 8).
			Radius(cds.RadiusBtnXS).
			Background(pal.SheetBg).
			Border(1, pal.Brand).
			AlignItems(ui.Center).
			Gap(3)
		editRow.Children(func() {
			in := ui.TextInputBase(c, &a.code.renameTabDraft).
				Label("重命名标签").
				FontSize(cds.TextCaption).
				TextColor(pal.TextPrimary).
				Grow(1).
				MinWidth(56).
				AutoFocus().
				FocusRing(false)
			if in.Submitted() {
				a.commitRenameWorkspaceTab(task, e.id, e.isTerm, a.code.renameTabDraft)
				c.Invalidate()
			}
			if in.Shortcut(0, ui.KeyEscape) {
				a.cancelRenameWorkspaceTab()
			}
			if a.miniIconAction(c, pal, "check", "保存标签名称", false).Clicked() {
				a.commitRenameWorkspaceTab(task, e.id, e.isTerm, a.code.renameTabDraft)
				c.Invalidate()
			}
			if a.miniIconAction(c, pal, "close", "取消重命名", false).Clicked() {
				a.cancelRenameWorkspaceTab()
			}
		})
		if a.code.scrollTabIntoViewID == e.id {
			editRow.ScrollIntoView()
			a.code.scrollTabIntoViewID = ""
		}
		return false
	}

	chip := ui.Row(c).
		Width(codeWorkspaceTabWidthDIP).
		FillHeight().
		Shrink(0).
		Padding(0, 6, 0, 10).
		AlignItems(ui.Center).
		Gap(4).
		Clip()
	hovered := chip.Hovered()
	bg := ui.Transparent
	fg, glyph, weight := pal.TextSecondary, pal.TextMuted, 400
	if e.active {
		bg = pal.SheetBg
		fg, weight = pal.TextPrimary, 600
		if isActivePane {
			glyph = pal.Brand
		} else {
			glyph = pal.TextSecondary
		}
	} else if hovered {
		bg = pal.SurfaceHover
		fg, glyph = pal.TextPrimary, pal.TextPrimary
	}

	dragOverHere := false
	if drag, ok := ui.DragOver[workspaceTabDrag](chip); ok && drag.TaskID == task.ID && drag.TabID != "" && drag.TabID != e.id {
		dragOverHere = true
	}
	if drag, ok := ui.Drop[workspaceTabDrag](chip); ok && drag.TaskID == task.ID && drag.TabID != "" && drag.TabID != e.id {
		a.moveTabToPane(task, drag.TabID, pane.ID, idx)
		a.code.isDraggingTab = false
		a.code.draggingTab = workspaceTabDrag{}
	}

	dragging := false
	chip.Background(bg).Transition(cds.ColorTransition(c))
	if e.active {
		leftBorder := float32(1)
		if idx == 0 {
			leftBorder = 0
		}
		chip.BorderWidth(0, 1, 0, leftBorder).BorderColor(pal.Border)
	} else {
		chip.BorderWidth(0, 1, 0, 0).BorderColor(pal.Border.Alpha(0.55))
	}
	chip.Children(func() {
		if e.active {
			barColor := pal.BorderStrong
			if isActivePane {
				barColor = pal.Brand
			}
			ui.Box(c).Absolute().Top(0).Left(0).Right(0).Height(2).Background(barColor).PassThrough()
		}
		if dragOverHere {
			ui.Box(c).Absolute().Left(0).Top(4).Bottom(4).Width(2).Background(pal.Brand).PassThrough()
		}

		btn := ui.ButtonBase(c).
			FillHeight().
			Grow(1).
			MinWidth(0).
			Padding(0, 3, 0, 0).
			Gap(6).
			Justify(ui.Start).
			AlignItems(ui.Center).
			Clip().
			Checked(e.active).
			Label("标签：" + e.label).
			Drag(workspaceTabDrag{TaskID: task.ID, TabID: e.id, SourcePaneID: pane.ID})
		btn.Background(ui.Transparent).Children(func() {
			if len(e.brandHints) > 0 {
				cds.BrandIconWithFallback(c, pal, 14, e.fallback, glyph, glyph, e.brandHints...)
			} else {
				cds.IconView(c, e.fallback, 14, glyph)
			}
			ui.Text(c, e.label).
				Grow(1).
				MinWidth(0).
				Font(cds.FontSans).
				FontSize(cds.TextCaption).
				FontWeight(weight).
				TextColor(fg).
				SingleLine()
			if e.showDot {
				cds.StatusIndicator(c, pal, e.dot)
			}
		})
		if btn.Dragging() {
			dragging = true
			a.code.draggingTab = workspaceTabDrag{TaskID: task.ID, TabID: e.id, SourcePaneID: pane.ID}
		}
		if btn.DoubleClicked() {
			task.activePaneID = pane.ID
			a.startRenameWorkspaceTab(e.id, e.isTerm, e.label)
		} else if btn.Clicked() {
			task.activePaneID = pane.ID
			if e.isTerm {
				a.selectWorkspaceTermTab(task, e.id)
			} else {
				a.selectWorkspaceAgentTab(task, e.id)
			}
			c.Invalidate()
		}
		if a.renderWorkspaceTabCloseButton(c, pal, e.label, e.active, hovered).Clicked() {
			if e.isTerm {
				a.closeWorkspaceTermTab(task, e.id)
			} else {
				a.closeWorkspaceAgentTab(task, e.id)
			}
			c.Invalidate()
		}
	}).ContextMenu(func(m *ui.Menu) {
		if m.Item("向右分屏").Disabled(paneLeafCount(task.paneRoot) >= maxWorkspaceSplitLeaves).Chosen() {
			a.splitPane(task, pane.ID, splitHorizontal, false, e.id)
		}
		if m.Item("向下分屏").Disabled(paneLeafCount(task.paneRoot) >= maxWorkspaceSplitLeaves).Chosen() {
			a.splitPane(task, pane.ID, splitVertical, false, e.id)
		}
		m.Separator()
		if e.isTerm {
			if m.Item("重启终端").Chosen() {
				a.restartWorkspaceTermTab(task, e.id)
				c.Invalidate()
			}
			m.Separator()
		}
		if m.Item("重命名标签").Chosen() {
			a.startRenameWorkspaceTab(e.id, e.isTerm, e.label)
		}
		m.Separator()
		if m.Item("关闭标签").Chosen() {
			if e.isTerm {
				a.closeWorkspaceTermTab(task, e.id)
			} else {
				a.closeWorkspaceAgentTab(task, e.id)
			}
			c.Invalidate()
		}
		if hasOtherTabs {
			if m.Item("关闭其他标签").Chosen() {
				a.closeOtherWorkspaceTabs(task, e.id, e.isTerm)
				c.Invalidate()
			}
		}
	})
	if a.code.scrollTabIntoViewID == e.id {
		chip.ScrollIntoView()
		a.code.scrollTabIntoViewID = ""
	}
	return dragging
}

func (a *App) renderWorkspaceTabCloseButton(c *ui.Context, pal cds.Palette, tabLabel string, active, tabHovered bool) ui.Element {
	btn := ui.ButtonBase(c).
		Size(18, 18).
		Margin(0, 1, 0, 0).
		Radius(4).
		Shrink(0).
		Center().
		Label("关闭 " + tabLabel)

	bg := ui.Transparent
	fg := pal.TextMuted
	switch {
	case btn.Pressed():
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
	case btn.Hovered():
		bg = pal.SurfaceHover
		fg = pal.TextPrimary
	case active || tabHovered:
		fg = pal.TextSecondary
	default:
		btn.Opacity(0)
	}
	btn.Background(bg).Children(func() {
		cds.IconView(c, "close", 10, fg)
	})
	return btn
}

func (a *App) renderWorkspaceTerminalTabPane(c *ui.Context, pal cds.Palette, task *codeTask, tt *codeWorkspaceTermTab, isActivePane bool) {
	if tt.state == codeTermIdle {
		a.startWorkspaceTermTabInit(tt)
	}
	ui.Column(c).
		Fill().
		MinWidth(0).
		MinHeight(0).
		Background(pal.SheetBg).
		Label("工作区终端标签").
		Children(func() {
			if tt.state == codeTermReady && tt.term != nil {
				syncTerminalTheme(tt.term, pal, &tt.termTheme)
				if len(tt.pendingInput) > 0 || tt.pendingLine != "" {
					tt.term.Send(append(tt.pendingInput, tt.pendingLine...))
					tt.pendingInput = nil
					tt.pendingLine = ""
				}
				view := terminal.View(c, tt.term).Bind(&tt.handle).Grow(1).FillWidth().MinHeight(0)
				if isActivePane && tt.focusOnReady && task.ActiveTermTabID == tt.ID {
					view.Focus()
					tt.focusOnReady = false
				}
				return
			}
			if tt.state == codeTermLoading {
				ui.Column(c).Fill().Center().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
					field := ui.TextInput(c, &tt.pendingLine).FillWidth().Label("终端启动输入").Placeholder("正在启动终端，可直接输入…")
					if isActivePane && tt.loadingFocus && task.ActiveTermTabID == tt.ID {
						field.Focus()
						tt.loadingFocus = false
					}
					if field.Submitted() {
						tt.pendingInput = append(tt.pendingInput, tt.pendingLine...)
						tt.pendingInput = append(tt.pendingInput, '\r')
						tt.pendingLine = ""
						c.Invalidate()
					}

				})
				return
			}
			msg := tt.errMsg
			if msg == "" {
				msg = "当前环境未加载嵌入式终端组件。"
			}
			ui.Column(c).Fill().Center().Padding(cds.Space4).Gap(cds.Space2).Children(func() {
				ui.Text(c, "终端暂不可用").FontSize(cds.TextFootnote).FontWeight(600).TextColor(pal.TextPrimary)
				ui.Scroll(c).FillWidth().MaxWidth(520).MaxHeight(160).MinWidth(0).Children(func() {
					ui.Text(c, msg).FontSize(cds.TextCaption).TextColor(pal.TextMuted).FillWidth().MinWidth(0).Selectable()
				})
				if a.win != nil && cds.IconAction(c, pal, "refresh", "重试初始化", cds.ButtonSecondary, cds.ButtonSM).Shrink(0).Clicked() {
					a.restartWorkspaceTermTab(task, tt.ID)
				}
			})
		})
}

func (a *App) codeDiffPane(c *ui.Context, pal cds.Palette) {
	a.code.renderMainPane(
		a,
		c,
		pal,
		&a.code.files,
		a.activeTaskCwd(),
		"请先选择工作区",
		a.codeMainMinWidth(c),
		a.codeMainWidth(c),
		a.codeCwdStillActive,
	)
}
