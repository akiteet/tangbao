package nativeui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/git"
	"tangbao/internal/terminal"
)

// codeTaskModalState holds transient state for the unified Workspace/Session
// creation launcher modal, embedding the exact same tabLaunchForm used by the
// pane Tab launcher.
type codeTaskModalState struct {
	open             bool
	projectPath      string
	projectID        string
	title            string
	form             tabLaunchForm
	workspaceMode    codedb.WorkspaceKind
	branchName       string
	startCommit      string
	adoptedPath      string
	worktrees        []git.WorktreeInfo
	isGitRepo        bool
	worktreesChecked bool
	generation       uint64
	creating         bool
	errMsg           string
}

func (a *App) installedCLIEngines() []acphost.EngineInfo {
	out := make([]acphost.EngineInfo, 0, len(a.code.engines))
	for _, eng := range a.code.engines {
		if a.isCodeEngineEnabled(eng) && eng.SupportsTerminalCLI() {
			out = append(out, eng)
		}
	}
	return out
}

func (a *App) preferredCLIEngineID() string {
	cli := a.installedCLIEngines()
	if cur := strings.TrimSpace(a.code.selectedEngine); cur != "" {
		for _, eng := range cli {
			if eng.ID == cur {
				return eng.ID
			}
		}
	}
	if def := strings.TrimSpace(a.settings.engine); def != "" {
		for _, eng := range cli {
			if eng.ID == def {
				return eng.ID
			}
		}
	}
	if len(cli) > 0 {
		return cli[0].ID
	}
	return ""
}

func (a *App) openNewCodeTaskModal(projectPath string) {
	a.openCodeSessionModal(projectPath, codedb.WorkspaceKindMainDir)
}

func (a *App) openNewWorktreeTaskModal(projectPath string) {
	a.openCodeSessionModal(projectPath, codedb.WorkspaceKindManagedWorktree)
}

func (a *App) openCodeSessionModal(projectPath string, initialMode codedb.WorkspaceKind) {
	if projectPath == "" {
		projectPath = a.code.activeProject
	}
	if projectPath == "" {
		a.Notify("请先添加并选择项目目录")
		return
	}
	if initialMode == "" {
		initialMode = codedb.WorkspaceKindMainDir
	}

	reusable := a.findReusableTaskForSessionModal(projectPath, initialMode, "")
	form := a.newDefaultLaunchForm(reusable)
	form.paneID = ""
	if form.engine == "" {
		if id := a.preferredInstalledACPEngineID(); id != "" {
			form.engine = id
		} else if id := a.preferredCLIEngineID(); id != "" {
			form.engine = id
		}
	}

	projID := a.codeProjectIDByPath(projectPath)
	m := codeTaskModalState{
		open:          true,
		projectPath:   projectPath,
		projectID:     projID,
		form:          form,
		workspaceMode: initialMode,
		startCommit:   "HEAD",
	}

	m.generation = a.nextCodeID()
	a.closeTabLauncher()
	a.code.taskModal = m
	read := func() {
		var list []git.WorktreeInfo
		var err error
		if a.deps.CodeHost != nil && projID != "" {
			list, err = a.deps.CodeHost.ListWorktrees(context.Background(), projID)
		} else {
			list, err = git.ProjectWorktrees(context.Background(), projectPath)
		}
		a.runOnUI(func() {
			form := &a.code.taskModal
			if form.generation != m.generation || !form.open {
				return
			}
			if err != nil {
				form.errMsg = err.Error()
				return
			}
			form.worktreesChecked = true
			form.worktrees = list
			form.isGitRepo = len(list) > 0
			if !form.isGitRepo {
				form.workspaceMode = codedb.WorkspaceKindPlainDir
				return
			}
			form.adoptedPath = list[0].Path
			for _, wt := range list {
				if !wt.IsMain {
					form.adoptedPath = wt.Path
					break
				}
			}
		})
	}
	if a.win != nil {
		go read()
	} else {
		read()
	}
}

func (a *App) modalEffectiveCwd(m *codeTaskModalState) string {
	if m == nil {
		return ""
	}
	if m.workspaceMode == codedb.WorkspaceKindAdoptedWorktree && strings.TrimSpace(m.adoptedPath) != "" {
		return m.adoptedPath
	}
	return m.projectPath
}

func (a *App) renderCodeTaskModal(c *ui.Context, pal cds.Palette) {
	m := &a.code.taskModal
	if !m.open {
		return
	}

	reusable := a.findReusableTaskForSessionModal(m.projectPath, m.workspaceMode, m.adoptedPath)
	st := a.resolveUnifiedLauncherState(&m.form, reusable, a.modalEffectiveCwd(m))
	canSubmit := m.worktreesChecked && !m.creating

	launchKind := func(kind codedb.TabKind) {
		if !canSubmit {
			return
		}
		if err := a.launchCodeTaskModal(kind); err != nil {
			m.errMsg = err.Error()
		}
	}
	openSettings := func() {
		m.open = false
		a.settings.category = settingsCatEngines
		a.openSettings()
	}

	launchChat := func() { launchKind(codedb.ChatTab) }
	launchTerminal := func() { launchKind(codedb.CLITab) }
	launchShell := func(spec terminal.ShellOption) {
		if !canSubmit {
			return
		}
		cp := spec
		if err := a.launchCodeTaskModalShell(&cp); err != nil {
			m.errMsg = err.Error()
		}
	}
	launchDefaultShell := func() {
		if !canSubmit {
			return
		}
		if err := a.launchCodeTaskModalShell(nil); err != nil {
			m.errMsg = err.Error()
		}
	}

	a.renderUnifiedSessionLauncherModal(c, pal, unifiedSessionLauncherModalOpts{
		open:             &m.open,
		form:             &m.form,
		state:            &st,
		canSubmit:        canSubmit,
		showShellStrip:   true,
		errMsg:           m.errMsg,
		onLaunchChat:     launchChat,
		onLaunchTerminal: launchTerminal,
		onLaunchShell:    launchShell,
		onLaunchDefault:  launchDefaultShell,
		onOpenSettings:   openSettings,
		topStrip: func() {
			// Compact workspace location strip + optional inline session name
			ui.Column(c).FillWidth().Shrink(0).Gap(cds.Space2).Children(func() {
				var nameIn ui.Element
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
					// Left: Workspace mode selector
					wtModeRow := ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space2)
					if wtModeRow.Shortcut(0, ui.KeyEnter) {
						a.triggerLauncherDefaultLaunch(&st, canSubmit, launchChat, launchTerminal)
					}
					wtModeRow.Children(func() {
						if !m.worktreesChecked {
							if m.errMsg == "" {
								ui.Text(c, "正在读取工作目录…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
							}
						} else if !m.isGitRepo {
							ui.Row(c).
								Height(cds.ButtonHeightSM).
								Padding(0, cds.Space3).
								Radius(cds.RadiusBtn).
								Background(pal.Surface2).
								Border(1, pal.Border).
								AlignItems(ui.Center).
								Gap(6).
								Children(func() {
									cds.IconView(c, "folder", cds.IconSizeXS, pal.TextMuted)
									ui.Text(c, "主目录（非 Git 项目）").
										FontSize(cds.TextCaption).
										TextColor(pal.TextSecondary).
										SingleLine()
								})
						} else {
							cds.SegmentedTrack(c, pal, func() {
								modes := []struct {
									kind  codedb.WorkspaceKind
									label string
								}{
									{codedb.WorkspaceKindMainDir, "主目录"},
									{codedb.WorkspaceKindManagedWorktree, "独立分支工作区"},
									{codedb.WorkspaceKindAdoptedWorktree, "已有分支工作区"},
								}
								for _, opt := range modes {
									c.Key("wt-mode-" + string(opt.kind))
									selected := m.workspaceMode == opt.kind
									if cds.SegmentedOption(c, pal, opt.label, selected, false).Clicked() {
										m.workspaceMode = opt.kind
										m.errMsg = ""
									}
								}
							})
						}
					})

					// Right: Compact inline optional name input
					ui.Row(c).
						Width(176).
						Shrink(0).
						Height(cds.ButtonHeightSM).
						Padding(0, 10).
						Radius(cds.RadiusBtn).
						Background(pal.Surface2).
						Border(1, pal.Border).
						AlignItems(ui.Center).
						Children(func() {
							nameIn = ui.TextInputBase(c, &m.title).
								Label("会话名称").
								Placeholder("名称（可选）").
								PlaceholderColor(pal.TextMuted).
								FontSize(cds.TextCaption).
								TextColor(pal.TextPrimary).
								Grow(1).
								FocusRing(false)
							bindLauncherInputSubmit(nameIn, &m.form)
						})
				})
				a.handleLauncherInputSubmit(nameIn, &m.form, &st, canSubmit, launchChat, launchTerminal)

				// Fixed-height workspace detail slot so switching 主目录 / 独立 Worktree / 已有 Worktree
				// produces zero outer-modal vertical jump.
				ui.Column(c).FillWidth().Height(58).Shrink(0).Justify(ui.Center).Gap(4).Children(func() {
					if !m.worktreesChecked {
						ui.Row(c).
							FillWidth().
							Height(30).
							Padding(0, 10).
							Radius(cds.RadiusBtnSM).
							Background(pal.Surface2).
							AlignItems(ui.Center).
							Gap(6).
							Children(func() {
								cds.IconView(c, "folder", cds.IconSizeXS, pal.TextMuted)
								ui.Text(c, "正在读取项目工作区信息…").
									FontSize(cds.TextMicro).
									TextColor(pal.TextMuted).
									SingleLine()
							})
						return
					}
					if !m.isGitRepo {
						ui.Row(c).
							FillWidth().
							Height(30).
							Padding(0, 10).
							Radius(cds.RadiusBtnSM).
							Background(pal.Surface2).
							AlignItems(ui.Center).
							Gap(6).
							Tooltip(m.projectPath).
							Children(func() {
								cds.IconView(c, "folder", cds.IconSizeXS, pal.TextMuted)
								ui.Text(c, "将在主目录创建会话 · "+shortDisplayPath(m.projectPath)).
									FontSize(cds.TextMicro).
									TextColor(pal.TextMuted).
									SingleLine().
									Grow(1).
									MinWidth(0)
							})
						return
					}
					switch m.workspaceMode {
					case codedb.WorkspaceKindManagedWorktree:
						ui.Row(c).FillWidth().Gap(cds.Space2).Children(func() {
							ui.Row(c).
								Grow(1).
								MinWidth(0).
								Height(30).
								Padding(0, 10).
								Gap(6).
								Radius(cds.RadiusBtnSM).
								Background(pal.Surface2).
								Border(1, pal.Border).
								AlignItems(ui.Center).
								Children(func() {
									ui.Text(c, "起始提交").FontSize(cds.TextMicro).TextColor(pal.TextMuted).Shrink(0)
									startIn := ui.TextInputBase(c, &m.startCommit).
										Label("起始提交").
										Placeholder("HEAD").
										PlaceholderColor(pal.TextMuted).
										Font(cds.FontMono).
										FontSize(cds.TextCaption).
										TextColor(pal.TextPrimary).
										Grow(1).
										FocusRing(false)
									bindLauncherInputSubmit(startIn, &m.form)
									a.handleLauncherInputSubmit(startIn, &m.form, &st, canSubmit, launchChat, launchTerminal)
								})
							ui.Row(c).
								Grow(1).
								MinWidth(0).
								Height(30).
								Padding(0, 10).
								Gap(6).
								Radius(cds.RadiusBtnSM).
								Background(pal.Surface2).
								Border(1, pal.Border).
								AlignItems(ui.Center).
								Children(func() {
									ui.Text(c, "分支名").FontSize(cds.TextMicro).TextColor(pal.TextMuted).Shrink(0)
									branchIn := ui.TextInputBase(c, &m.branchName).
										Label("分支名").
										Placeholder("留空则使用分离头指针").
										PlaceholderColor(pal.TextMuted).
										Font(cds.FontMono).
										FontSize(cds.TextCaption).
										TextColor(pal.TextPrimary).
										Grow(1).
										FocusRing(false)
									bindLauncherInputSubmit(branchIn, &m.form)
									a.handleLauncherInputSubmit(branchIn, &m.form, &st, canSubmit, launchChat, launchTerminal)
								})
						})

					case codedb.WorkspaceKindAdoptedWorktree:
						adoptScroll := ui.Scroll(c).FillWidth().FillHeight().MinHeight(0).Gap(2)
						if adoptScroll.Shortcut(0, ui.KeyEnter) {
							a.triggerLauncherDefaultLaunch(&st, canSubmit, launchChat, launchTerminal)
						}
						adoptScroll.Children(func() {
							if len(m.worktrees) == 0 {
								ui.Text(c, "未发现已有分支工作区").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
								return
							}
							for _, wt := range m.worktrees {
								c.Key("adopt-" + wt.Path)
								selected := sameCodePath(m.adoptedPath, wt.Path)
								shortPath := shortDisplayPath(wt.Path)
								lbl := shortPath
								if lbl == "" {
									lbl = wt.Path
								}
								if wt.Branch != "" {
									if shortPath != "" {
										lbl = wt.Branch + " · " + shortPath
									} else {
										lbl = wt.Branch
									}
								}
								tip := wt.Path
								if wt.Branch != "" {
									tip = wt.Branch + "\n" + wt.Path
								}
								btn := ui.ButtonBase(c).
									FillWidth().
									Height(26).
									Padding(0, 8).
									Radius(cds.RadiusBtnSM).
									Justify(ui.SpaceBetween).
									AlignItems(ui.Center).
									Gap(6).
									Checked(selected).
									Label(lbl).
									Tooltip(tip)
								cds.InteractiveCursor(btn)
								bg := ui.Transparent
								switch {
								case selected:
									bg = pal.BrandSubtle
								case btn.Pressed():
									bg = pal.SurfacePressed
								case btn.Hovered():
									bg = pal.SurfaceHover
								}
								btn.Background(bg).Children(func() {
									ui.Text(c, lbl).
										Font(cds.FontMono).
										FontSize(cds.TextMicro).
										FontWeight(400).
										TextColor(pal.TextPrimary).
										SingleLine().
										Grow(1).
										MinWidth(0)
									if selected {
										cds.IconView(c, "check", cds.IconSizeXS, pal.Brand)
									}
								})
								if btn.Clicked() {
									m.adoptedPath = wt.Path
									m.errMsg = ""
								}
							}
						})

					default:
						ui.Row(c).
							FillWidth().
							Height(30).
							Padding(0, 10).
							Radius(cds.RadiusBtnSM).
							Background(pal.Surface2).
							AlignItems(ui.Center).
							Gap(6).
							Tooltip(m.projectPath).
							Children(func() {
								cds.IconView(c, "folder", cds.IconSizeXS, pal.TextMuted)
								ui.Text(c, "在项目主目录创建会话 · "+shortDisplayPath(m.projectPath)).
									FontSize(cds.TextMicro).
									TextColor(pal.TextMuted).
									SingleLine().
									Grow(1).
									MinWidth(0)
							})
					}
				})
			})
		},
	})
}

func (a *App) findReusableTaskForSessionModal(projectPath string, mode codedb.WorkspaceKind, adoptedPath string) *codeTask {
	canReuse := func(t *codeTask) bool {
		if t == nil || t.Archived || !sameCodePath(t.ProjectPath, projectPath) {
			return false
		}
		if a.deps.CodeHost != nil && strings.TrimSpace(t.WorkspaceID) == "" && strings.TrimSpace(t.ProjectID) == "" {
			return false
		}
		return true
	}
	switch mode {
	case codedb.WorkspaceKindMainDir, codedb.WorkspaceKindPlainDir, "":
		if cur := a.activeCodeTask(); canReuse(cur) &&
			(cur.WorkspaceKind == codedb.WorkspaceKindMainDir || cur.WorkspaceKind == codedb.WorkspaceKindPlainDir || cur.WorkspaceKind == "") {
			return cur
		}
		for i := range a.code.tasks {
			t := &a.code.tasks[i]
			if !canReuse(t) {
				continue
			}
			if t.WorkspaceKind == codedb.WorkspaceKindMainDir || t.WorkspaceKind == codedb.WorkspaceKindPlainDir || t.WorkspaceKind == "" {
				return t
			}
		}
	case codedb.WorkspaceKindAdoptedWorktree:
		if strings.TrimSpace(adoptedPath) == "" {
			return nil
		}
		for i := range a.code.tasks {
			t := &a.code.tasks[i]
			if canReuse(t) && sameCodePath(t.effectiveCwd(), adoptedPath) {
				return t
			}
		}
	}
	return nil
}

func (a *App) defaultTaskTitleForModal(m *codeTaskModalState, mode codedb.WorkspaceKind) string {
	if title := strings.TrimSpace(m.title); title != "" {
		return title
	}
	if branch := strings.TrimSpace(m.branchName); branch != "" {
		return branch
	}
	if mode == codedb.WorkspaceKindAdoptedWorktree {
		for _, wt := range m.worktrees {
			if sameCodePath(wt.Path, m.adoptedPath) && strings.TrimSpace(wt.Branch) != "" {
				return strings.TrimSpace(wt.Branch)
			}
		}
		if base := filepath.Base(filepath.Clean(m.adoptedPath)); base != "" && base != "." {
			return base
		}
	}
	if mode == codedb.WorkspaceKindManagedWorktree {
		count := 1
		for _, t := range a.code.tasks {
			if sameCodePath(t.ProjectPath, m.projectPath) && t.WorkspaceKind == codedb.WorkspaceKindManagedWorktree {
				count++
			}
		}
		return fmt.Sprintf("Worktree %d", count)
	}
	if name := strings.TrimSpace(a.projectDisplayName(m.projectPath)); name != "" {
		return name
	}
	return "主工作区"
}

func (a *App) submitCodeTaskModal() error {
	return a.launchCodeTaskModal("")
}

func (a *App) launchCodeTaskModal(kind codedb.TabKind) error {
	m := &a.code.taskModal
	sessionTitle := strings.TrimSpace(m.title)
	mode := m.workspaceMode
	if !m.isGitRepo {
		mode = codedb.WorkspaceKindPlainDir
	}

	reusable := a.findReusableTaskForSessionModal(m.projectPath, mode, m.adoptedPath)
	st := a.resolveUnifiedLauncherState(&m.form, reusable, a.modalEffectiveCwd(m))

	var spec codeSessionLaunchSpec
	if st.selectedFound {
		chosenKind := kind
		if chosenKind == "" {
			switch {
			case st.selected.SupportsChatUI():
				chosenKind = codedb.ChatTab
			case st.selected.SupportsTerminalCLI():
				chosenKind = codedb.CLITab
			}
		}
		if chosenKind != "" {
			spec = launcherSpecForTab(&m.form, &st, chosenKind, sessionTitle)
		}
	}

	return a.resolveModalWorkspaceAndLaunch(mode, reusable, spec.Kind != "" && spec.EngineID != "", func(task *codeTask) error {
		if spec.Kind != "" && spec.EngineID != "" {
			return a.launchSessionInTask(task, "", spec)
		}
		return nil
	})
}

func (a *App) launchCodeTaskModalShell(shellSpec *terminal.ShellOption) error {
	m := &a.code.taskModal
	sessionTitle := strings.TrimSpace(m.title)
	mode := m.workspaceMode
	if !m.isGitRepo {
		mode = codedb.WorkspaceKindPlainDir
	}
	reusable := a.findReusableTaskForSessionModal(m.projectPath, mode, m.adoptedPath)

	var specCopy *terminal.ShellOption
	if shellSpec != nil {
		cp := *shellSpec
		if sessionTitle != "" {
			cp.Label = sessionTitle
		}
		specCopy = &cp
	}

	return a.resolveModalWorkspaceAndLaunch(mode, reusable, true, func(task *codeTask) error {
		var tt *codeWorkspaceTermTab
		if specCopy != nil {
			tt = a.createShellTabInPane(task, "", *specCopy)
		} else {
			tt = a.addWorkspaceTerminalTabToPane(task, "")
			if tt != nil && sessionTitle != "" {
				a.commitRenameWorkspaceTab(task, tt.ID, true, sessionTitle)
			}
		}
		if tt == nil {
			return fmt.Errorf("创建本地终端失败")
		}
		return nil
	})
}

func (a *App) resolveModalWorkspaceAndLaunch(mode codedb.WorkspaceKind, reusable *codeTask, canReuseDirectly bool, onTask func(*codeTask) error) error {
	m := &a.code.taskModal
	if canReuseDirectly && reusable != nil {
		a.selectCodeTask(reusable.ID)
		if onTask != nil {
			if err := onTask(reusable); err != nil {
				return err
			}
		}
		m.open = false
		return nil
	}

	worktreePath := ""
	if mode == codedb.WorkspaceKindAdoptedWorktree {
		worktreePath = strings.TrimSpace(m.adoptedPath)
	}
	req := codehost.CreateTaskReq{
		ProjectID:          m.projectID,
		Title:              a.defaultTaskTitleForModal(m, mode),
		WorkspaceMode:      mode,
		BranchName:         strings.TrimSpace(m.branchName),
		BaseCommit:         strings.TrimSpace(m.startCommit),
		WorktreePath:       worktreePath,
		SkipInitialSession: true,
	}
	if a.win != nil && a.deps.CodeHost != nil {
		m.creating = true
		generation, path := m.generation, m.projectPath
		go func() {
			detail, err := a.deps.CodeHost.CreateTask(context.Background(), req)
			a.runOnUI(func() {
				sameForm := m.generation == generation && m.open
				if sameForm {
					m.creating = false
				}
				if err != nil {
					if sameForm {
						m.errMsg = err.Error()
					} else {
						a.Notify(err.Error())
					}
					return
				}
				created := a.acceptCreatedCodeTask(detail, path, true)
				if onTask != nil {
					if task := a.findTaskByID(created.ID); task != nil {
						if err := onTask(task); err != nil {
							if sameForm {
								m.errMsg = err.Error()
							} else {
								a.Notify(err.Error())
							}
							return
						}
					}
				}
				if sameForm {
					m.open = false
				}
			})
		}()
		return nil
	}

	created, err := a.createCodeTaskWithRequest(m.projectPath, req)
	if err != nil {
		return err
	}
	if onTask != nil {
		if task := a.findTaskByID(created.ID); task != nil {
			if err := onTask(task); err != nil {
				return err
			}
		}
	}
	m.open = false
	return nil
}
