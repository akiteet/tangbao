package nativeui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
)

// ---------- Sidebar ----------

type sidebarSessionKind uint8

const (
	sidebarSessionChat sidebarSessionKind = iota
	sidebarSessionCLI
	sidebarSessionShell
	sidebarSessionEmptyTask
)

type sidebarSessionItem struct {
	kind       sidebarSessionKind
	task       codeTask
	tabID      string
	isTerm     bool
	label      string
	status     codeTaskStatusInfo
	brandHints []string
	fallback   string
	active     bool
}

type sidebarWorkspaceGroup struct {
	task     codeTask
	header   string
	tip      string
	sessions []sidebarSessionItem
}

func (a *App) codeSidebar(c *ui.Context) {
	a.ensureCodeInit()
	pal, _, _ := a.resolvePalette(c)

	if a.code.sidebarSplitPercent < codeMinSidebarSplitPct || a.code.sidebarSplitPercent > codeMaxSidebarSplitPct {
		a.code.sidebarSplitPercent = codeDefaultSidebarSplitPct
	}

	ui.Column(c).FillWidth().Grow(1).MinHeight(0).Padding(cds.Space1, cds.Space2, cds.Space2, cds.Space2).Children(func() {
		splitChanged := cds.FloatingSplit(c, pal, &a.code.sidebarSplitPercent, true,
			func() {
				a.codeSidebarProjectsPane(c, pal)
			},
			func() {
				a.codeSidebarSessionsPane(c, pal)
			},
		)
		a.code.sidebarSplitPercent = min(max(a.code.sidebarSplitPercent, codeMinSidebarSplitPct), codeMaxSidebarSplitPct)
		if splitChanged && a.deps.SaveSetting != nil {
			_ = a.deps.SaveSetting("native.ui.codeSidebarSplitPercent", float64(a.code.sidebarSplitPercent))
		}
	})

	if a.code.confirmDeleteID != "" {
		open := true
		targetID := a.code.confirmDeleteID
		title := "删除工作区"
		if t := a.findTaskByID(targetID); t != nil {
			title = "删除「" + t.Title + "」"
		}
		cds.ConfirmDialog(c, pal, &open, title, "将停止关联会话并永久删除该工作区记录。", "删除", "取消", true, func() {
			a.deleteCodeTask(targetID)
		})
		if !open {
			a.code.confirmDeleteID = ""
		}
	}
}

func (a *App) findTaskByID(id string) *codeTask {
	for i := range a.code.tasks {
		if a.code.tasks[i].ID == id {
			return &a.code.tasks[i]
		}
	}
	return nil
}

func (a *App) isCodeProjectArchivedExpanded(projPath string) bool {
	return a.code.archivedProjects[projPath]
}

func (a *App) toggleCodeProjectArchivedExpanded(projPath string) {
	if a.code.archivedProjects == nil {
		a.code.archivedProjects = make(map[string]bool)
	}
	a.code.archivedProjects[projPath] = !a.code.archivedProjects[projPath]
}

// isCLITermTab distinguishes agent CLI terminal tabs from plain local Shell tabs.
func isCLITermTab(tt *codeWorkspaceTermTab) bool {
	if tt == nil {
		return false
	}
	if tt.Kind == codedb.CLITab {
		return true
	}
	if tt.Kind == codedb.ShellTab {
		return false
	}
	return strings.TrimSpace(tt.EngineID) != ""
}

func isDefaultMainBranch(branch string) bool {
	switch strings.ToLower(strings.TrimSpace(branch)) {
	case "", "main", "master", "head":
		return true
	default:
		return false
	}
}

// sidebarWorkspaceHeader returns the quiet muted group header text and tooltip
// for a workspace in the bottom sessions pane.
func sidebarWorkspaceHeader(t codeTask, projName string, multiMain bool) (header, tip string) {
	branch := strings.TrimSpace(t.GitBranch)
	cwd := t.effectiveCwd()
	switch t.WorkspaceKind {
	case codedb.WorkspaceKindManagedWorktree:
		if branch != "" {
			return branch, "独立 Worktree · " + branch + " · " + cwd
		}
		if title := strings.TrimSpace(t.Title); title != "" {
			return title, "独立 Worktree · " + cwd
		}
		base := filepath.Base(filepath.Clean(cwd))
		if base == "" || base == "." || sameCodePath(cwd, t.ProjectPath) {
			base = "worktree"
		}
		return base, "独立 Worktree · " + base
	case codedb.WorkspaceKindAdoptedWorktree:
		if branch != "" {
			return branch, "已有 Worktree · " + branch + " · " + cwd
		}
		if title := strings.TrimSpace(t.Title); title != "" {
			return title, "已有 Worktree · " + cwd
		}
		base := filepath.Base(filepath.Clean(cwd))
		if base == "" || base == "." || sameCodePath(cwd, t.ProjectPath) {
			base = "worktree"
		}
		return base, "已有 Worktree · " + base
	default:
		if !isDefaultMainBranch(branch) {
			return "主目录 · " + branch, "主目录 · " + branch + " · " + cwd
		}
		if multiMain {
			if title := strings.TrimSpace(t.Title); title != "" && title != projName && title != "主工作区" {
				return title, cwd
			}
		}
		return "主目录", cwd
	}
}

// workspaceKindMeta formats the worktree indicator used by the workspace tab bar.
func workspaceKindMeta(t codeTask) (icon, badge string) {
	switch t.WorkspaceKind {
	case codedb.WorkspaceKindManagedWorktree:
		if strings.TrimSpace(t.GitBranch) != "" {
			return "branch", "独立 Worktree · " + strings.TrimSpace(t.GitBranch)
		}
		return "branch", "独立 Worktree"
	case codedb.WorkspaceKindAdoptedWorktree:
		if strings.TrimSpace(t.GitBranch) != "" {
			return "branch", "已有 Worktree · " + strings.TrimSpace(t.GitBranch)
		}
		return "branch", "已有 Worktree"
	default:
		return "code", "主目录"
	}
}

func (a *App) revealCodeSidebarTarget(projPath, taskID, tabID string, isTerm bool) {
	if projPath != "" {
		a.code.activeProject = projPath
	}
	if taskID != "" {
		a.selectCodeTask(taskID)
	}
	a.code.showDiff = false
	a.code.files.closePreview()
	if task := a.findTaskByID(taskID); task != nil && tabID != "" {
		a.reconcilePaneTree(task)
		if task.zoomedPaneID != "" {
			if owner := findPaneOwningTab(task.paneRoot, tabID); owner != nil && owner.ID != task.zoomedPaneID {
				task.zoomedPaneID = ""
				a.saveSplitLayout(task)
			}
		}
		a.code.scrollTabIntoViewID = tabID
		if isTerm {
			a.selectWorkspaceTermTab(task, tabID)
		} else {
			a.selectWorkspaceAgentTab(task, tabID)
		}
	}
	a.invalidateCodeUI()
}

func (a *App) createSidebarTerminal(projPath string) {
	if projPath == "" {
		return
	}
	var target *codeTask
	if cur := a.activeCodeTask(); cur != nil && !cur.Archived && sameCodePath(cur.ProjectPath, projPath) {
		target = cur
	}
	if target == nil {
		for i := range a.code.tasks {
			if !a.code.tasks[i].Archived && sameCodePath(a.code.tasks[i].ProjectPath, projPath) {
				target = &a.code.tasks[i]
				break
			}
		}
	}
	if target == nil {
		created, err := a.createCodeTaskWithRequest(projPath, codehost.CreateTaskReq{
			Title:              "终端",
			WorkspaceMode:      codedb.WorkspaceKindMainDir,
			SkipInitialSession: true,
		})
		if err != nil {
			a.Notify("创建终端失败：" + err.Error())
			return
		}
		target = a.findTaskByID(created.ID)
	}
	if target == nil {
		return
	}
	a.selectCodeTask(target.ID)
	if tt := a.addWorkspaceTerminalTab(target); tt != nil {
		a.revealCodeSidebarTarget(projPath, target.ID, tt.ID, true)
	}
}

func (a *App) collectProjectSidebarGroups(projPath string) ([]sidebarWorkspaceGroup, int, []codeTask) {
	var activeTasks []codeTask
	var archivedTasks []codeTask
	mainCount := 0
	for _, t := range a.code.tasks {
		if !sameCodePath(t.ProjectPath, projPath) {
			continue
		}
		if t.Archived {
			archivedTasks = append(archivedTasks, t)
		} else {
			activeTasks = append(activeTasks, t)
			if t.WorkspaceKind != codedb.WorkspaceKindManagedWorktree && t.WorkspaceKind != codedb.WorkspaceKindAdoptedWorktree {
				mainCount++
			}
		}
	}

	// Count untitled Chat sessions per engine across the project so duplicates disambiguate cleanly.
	engineCounts := make(map[string]int)
	for _, t := range activeTasks {
		for _, ts := range a.workspaceAgentTabs(&t) {
			if strings.TrimSpace(ts.Title) != "" {
				continue
			}
			engineCounts[a.agentTabBaseLabel(ts)]++
		}
	}
	engineSeen := make(map[string]int, len(engineCounts))

	overlayActive := a.code.hasMainOverlay(&a.code.files)
	projName := a.projectDisplayName(projPath)
	groups := make([]sidebarWorkspaceGroup, 0, len(activeTasks))
	totalSessions := 0

	for _, t := range activeTasks {
		taskCopy := t
		isTaskActive := taskCopy.ID == a.code.activeTaskID
		header, tip := sidebarWorkspaceHeader(taskCopy, projName, mainCount > 1)
		agentTabs := a.workspaceAgentTabs(&taskCopy)
		termTabs := a.code.termTabsByTask[taskCopy.ID]

		items := make([]sidebarSessionItem, 0, len(agentTabs)+len(termTabs))
		for _, s := range agentTabs {
			label := strings.TrimSpace(s.Title)
			if label == "" {
				base := a.agentTabBaseLabel(s)
				engineSeen[base]++
				label = base
				if engineCounts[base] > 1 {
					label = fmt.Sprintf("%s %d", base, engineSeen[base])
				}
			}
			items = append(items, sidebarSessionItem{
				kind:       sidebarSessionChat,
				task:       taskCopy,
				tabID:      s.ID,
				isTerm:     false,
				label:      label,
				status:     a.workspaceSessionStatus(taskCopy, s),
				brandHints: a.agentTabBrandHints(s),
				fallback:   "engine",
				active:     isTaskActive && !overlayActive && a.isTabVisibleInAnyPane(&taskCopy, s.ID),
			})
		}

		for _, tt := range termTabs {
			if tt == nil {
				continue
			}
			label := strings.TrimSpace(tt.liveTitle)
			if label == "" {
				label = tt.displayTitle()
			}
			var st codeTaskStatusInfo
			switch {
			case tt.state == codeTermLoading:
				st = codeTaskStatusInfo{Code: "running", Dot: cds.StatusRunning, Label: "终端启动中"}
			case tt.state == codeTermFailed || (tt.exited && tt.exitCode != 0):
				st = codeTaskStatusInfo{Code: "failed", Dot: cds.StatusError, Label: "终端异常"}
			case tt.exited:
				st = codeTaskStatusInfo{Code: "ready", Dot: cds.StatusReady, Label: "终端已退出"}
			default:
				st = codeTaskStatusInfo{Code: "ready", Dot: cds.StatusReady, Label: "终端就绪"}
			}
			kind := sidebarSessionShell
			var hints []string
			if isCLITermTab(tt) {
				kind = sidebarSessionCLI
				hints = a.termTabBrandHints(tt)
			}
			items = append(items, sidebarSessionItem{
				kind:       kind,
				task:       taskCopy,
				tabID:      tt.ID,
				isTerm:     true,
				label:      label,
				status:     st,
				brandHints: hints,
				fallback:   "terminal",
				active:     isTaskActive && !overlayActive && a.isTabVisibleInAnyPane(&taskCopy, tt.ID),
			})
		}

		if len(items) == 0 {
			label := strings.TrimSpace(taskCopy.Title)
			if label == "" {
				label = "空工作区"
			}
			fallback := "code"
			if taskCopy.WorkspaceKind == codedb.WorkspaceKindManagedWorktree || taskCopy.WorkspaceKind == codedb.WorkspaceKindAdoptedWorktree {
				fallback = "branch"
			}
			items = append(items, sidebarSessionItem{
				kind:     sidebarSessionEmptyTask,
				task:     taskCopy,
				label:    label,
				status:   a.resolveWorkspaceAggregatedStatus(taskCopy),
				fallback: fallback,
				active:   isTaskActive && !overlayActive,
			})
		}

		totalSessions += len(items)
		groups = append(groups, sidebarWorkspaceGroup{
			task:     taskCopy,
			header:   header,
			tip:      tip,
			sessions: items,
		})
	}

	return groups, totalSessions, archivedTasks
}

// codeSidebarProjectsPane renders the top half of the split sidebar: a flat,
// scrollable list of Projects with clear active selection and status badges.
func (a *App) codeSidebarProjectsPane(c *ui.Context, pal cds.Palette) {
	ui.Column(c).Fill().MinHeight(0).Gap(cds.Space1).Label("项目列表区").Children(func() {
		ui.Row(c).
			FillWidth().
			Height(26).
			Shrink(0).
			Padding(0, 4, 0, 6).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Children(func() {
				ui.Row(c).
					Grow(1).
					MinWidth(0).
					Gap(5).
					AlignItems(ui.Center).
					Children(func() {
						ui.Text(c, "项目").
							Font(cds.FontSans).
							FontSize(cds.TextMicro).
							FontWeight(600).
							TextColor(pal.TextMuted)
						ui.Text(c, fmt.Sprint(len(a.code.projects))).
							FontSize(cds.TextMicro).
							TextColor(pal.TextMuted.Alpha(0.75))
					})
				if a.miniIconActionCompact(c, pal, "plus", "添加项目", false).Clicked() {
					a.addCodeProject()
				}
			})

		ui.Scroll(c).
			FillWidth().
			Grow(1).
			MinHeight(0).
			Gap(2).
			Children(func() {
				if len(a.code.projects) == 0 {
					emptyBtn := ui.ButtonBase(c).
						FillWidth().
						Height(28).
						Padding(0, 8).
						Radius(8).
						Justify(ui.Start).
						AlignItems(ui.Center).
						Gap(6).
						Label("添加项目")
					cds.InteractiveCursor(emptyBtn)
					if emptyBtn.Hovered() {
						emptyBtn.Background(pal.SurfaceHover.Alpha(0.6))
					}
					emptyBtn.Children(func() {
						cds.IconView(c, "plus", cds.IconSizeXS, pal.TextMuted)
						ui.Text(c, "添加项目").
							FontSize(cds.TextCaption).
							TextColor(pal.TextMuted).
							SingleLine()
					})
					if emptyBtn.Clicked() {
						a.addCodeProject()
					}
					return
				}

				for _, proj := range a.code.projects {
					c.Key("proj:" + proj.Path)
					active := sameCodePath(proj.Path, a.code.activeProject)
					name := proj.Name
					if strings.TrimSpace(name) == "" {
						name = a.projectDisplayName(proj.Path)
					}

					_, sessionCount, _ := a.collectProjectSidebarGroups(proj.Path)
					pending := a.projectPendingSummary(proj.Path)
					projStatus := cds.StatusReady
					switch {
					case pending.Count > 0:
						projStatus = cds.StatusPending
					case pending.ErrorCount > 0:
						projStatus = cds.StatusError
					case pending.RunningCount > 0:
						projStatus = cds.StatusRunning
					case pending.UnreadCount > 0 && !active:
						projStatus = cds.StatusActive
					}
					projPath := proj.Path

					codeProjectRow(c, pal, name, active, projStatus, sessionCount, func() {
						a.selectCodeProject(projPath)
					}, func() {
						if a.miniIconActionCompact(c, pal, "plus", "在 "+name+" 中新建会话", false).Clicked() {
							a.openNewCodeTaskModal(projPath)
						}
					}).ContextMenu(func(m *ui.Menu) {
						if m.Item("新建会话").Chosen() {
							a.openNewCodeTaskModal(projPath)
						}
						if m.Item("在 Worktree 中新建会话").Chosen() {
							a.openNewWorktreeTaskModal(projPath)
						}
						if a.deps.ShowInFolder != nil {
							if m.Item("在资源管理器中显示").Chosen() {
								if err := a.deps.ShowInFolder(projPath); err != nil {
									a.Notify("无法打开目录：" + err.Error())
								}
							}
						}
						m.Separator()
						if m.Item("移除项目").Chosen() {
							a.removeCodeProject(projPath)
						}
					})
				}
			})
	})
}

// codeSidebarSessionsPane renders the bottom half of the split sidebar:
// all sessions (Agent Chat + CLI + Shell) for the selected Project, grouped
// under quiet, light-font Workspace headers.
func (a *App) codeSidebarSessionsPane(c *ui.Context, pal cds.Palette) {
	activeProj := a.code.activeProject
	headerTitle := "会话"
	var groups []sidebarWorkspaceGroup
	var totalSessions int
	var archivedTasks []codeTask
	if activeProj != "" {
		if name := a.projectDisplayName(activeProj); name != "" {
			headerTitle = name
		}
		groups, totalSessions, archivedTasks = a.collectProjectSidebarGroups(activeProj)
	}

	ui.Column(c).Fill().MinHeight(0).Gap(cds.Space1).Label("会话列表区").Children(func() {
		ui.Box(c).FillWidth().Height(1).Shrink(0).Background(pal.Border.Alpha(0.55))

		ui.Row(c).
			FillWidth().
			Height(26).
			Shrink(0).
			Padding(0, 4, 0, 6).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Children(func() {
				ui.Row(c).
					Grow(1).
					MinWidth(0).
					Gap(5).
					AlignItems(ui.Center).
					Children(func() {
						ui.Text(c, headerTitle).
							Font(cds.FontSans).
							FontSize(cds.TextMicro).
							FontWeight(600).
							TextColor(pal.TextMuted).
							MinWidth(0).
							Shrink(1).
							SingleLine()
						if activeProj != "" {
							ui.Text(c, fmt.Sprint(totalSessions)).
								FontSize(cds.TextMicro).
								TextColor(pal.TextMuted.Alpha(0.75)).
								Shrink(0)
						}
					})
				if activeProj != "" {
					ui.Row(c).Shrink(0).Gap(2).AlignItems(ui.Center).Children(func() {
						if a.miniIconActionCompact(c, pal, "terminal", "新建终端", false).Clicked() {
							a.createSidebarTerminal(activeProj)
						}
						if a.miniIconActionCompact(c, pal, "plus", "新建会话", false).Clicked() {
							a.openNewCodeTaskModal(activeProj)
						}
					})
				}
			})

		ui.Scroll(c).
			FillWidth().
			Grow(1).
			MinHeight(0).
			Gap(2).
			Children(func() {
				if activeProj == "" {
					ui.Box(c).FillWidth().Padding(8, 6).Children(func() {
						ui.Text(c, "选择一个项目以查看会话").
							FontSize(cds.TextCaption).
							TextColor(pal.TextMuted).
							SingleLine()
					})
					return
				}

				if len(groups) == 0 {
					emptyBtn := ui.ButtonBase(c).
						FillWidth().
						Height(28).
						Padding(0, 8).
						Radius(8).
						Justify(ui.Start).
						AlignItems(ui.Center).
						Gap(6).
						Label("新建会话")
					cds.InteractiveCursor(emptyBtn)
					if emptyBtn.Hovered() {
						emptyBtn.Background(pal.SurfaceHover.Alpha(0.6))
					}
					emptyBtn.Children(func() {
						cds.IconView(c, "plus", cds.IconSizeXS, pal.TextMuted)
						ui.Text(c, "新建会话").
							FontSize(cds.TextCaption).
							TextColor(pal.TextMuted).
							SingleLine()
					})
					if emptyBtn.Clicked() {
						a.openNewCodeTaskModal(activeProj)
					}
				} else {
					for gi, grp := range groups {
						c.Key("ws-grp:" + grp.task.ID)
						topPad := float32(2)
						if gi > 0 {
							topPad = 8
						}
						a.renderSidebarWorkspaceHeader(c, pal, grp, topPad)
						for _, item := range grp.sessions {
							key := "sess:" + item.task.ID + ":" + item.tabID
							if item.kind == sidebarSessionEmptyTask {
								key = "empty-task:" + item.task.ID
							}
							c.Key(key)
							a.renderSidebarSessionRow(c, pal, item)
						}
					}
				}

				if len(archivedTasks) > 0 {
					archOpen := a.isCodeProjectArchivedExpanded(activeProj)
					chev := "chevron-right"
					if archOpen {
						chev = "chevron-down"
					}
					toggle := ui.ButtonBase(c).
						FillWidth().
						Height(24).
						Padding(0, 8).
						Radius(6).
						Justify(ui.SpaceBetween).
						AlignItems(ui.Center).
						Label(fmt.Sprintf("已归档（%d）", len(archivedTasks)))
					cds.InteractiveCursor(toggle)
					if toggle.Hovered() {
						toggle.Background(pal.SurfaceHover.Alpha(0.6))
					}
					toggle.Children(func() {
						ui.Text(c, fmt.Sprintf("已归档 · %d", len(archivedTasks))).
							FontSize(cds.TextMicro).
							FontWeight(600).
							TextColor(pal.TextMuted).
							SingleLine()
						cds.IconView(c, chev, cds.IconSizeXS, pal.TextMuted)
					})
					if toggle.Clicked() {
						a.toggleCodeProjectArchivedExpanded(activeProj)
					}
					if archOpen {
						for _, t := range archivedTasks {
							c.Key("arch-" + t.ID)
							a.renderArchivedTaskRow(c, pal, t)
						}
					}
				}
			})
	})
}

func (a *App) startSidebarRename(taskID, tabID string, isTerm bool, currentTitle string) {
	a.code.sidebarRename = codeSidebarRenameState{
		taskID: taskID,
		tabID:  tabID,
		isTerm: isTerm,
		draft:  currentTitle,
	}
}

func (a *App) cancelSidebarRename() {
	a.code.sidebarRename = codeSidebarRenameState{}
}

func (a *App) commitSidebarRename() {
	r := a.code.sidebarRename
	if r.taskID == "" {
		return
	}
	if r.tabID == "" {
		a.commitRenameCodeTask(r.taskID, r.draft)
		return
	}
	if task := a.findTaskByID(r.taskID); task != nil {
		a.commitRenameWorkspaceTab(task, r.tabID, r.isTerm, r.draft)
	}
	a.cancelSidebarRename()
}

func (a *App) isRenamingSidebarItem(item sidebarSessionItem) bool {
	r := a.code.sidebarRename
	if r.taskID == "" || r.taskID != item.task.ID {
		return false
	}
	return r.tabID == item.tabID
}

func (a *App) renderSidebarRenameRow(c *ui.Context, pal cds.Palette) {
	ui.Row(c).
		FillWidth().
		Height(28).
		Padding(0, 6).
		Gap(cds.Space1).
		Radius(7).
		Background(pal.Surface2).
		Border(1, pal.BorderStrong).
		AlignItems(ui.Center).
		Children(func() {
			in := ui.TextInputBase(c, &a.code.sidebarRename.draft).
				Label("重命名会话").
				Font(cds.FontSans).
				FontSize(cds.TextCaption).
				TextColor(pal.TextPrimary).
				Grow(1).
				AutoFocus().
				FocusRing(false)
			if in.Submitted() {
				a.commitSidebarRename()
			}
			if in.Shortcut(0, ui.KeyEscape) {
				a.cancelSidebarRename()
			}
			if a.miniIconActionCompact(c, pal, "check", "保存名称", false).Clicked() {
				a.commitSidebarRename()
			}
			if a.miniIconActionCompact(c, pal, "close", "取消", false).Clicked() {
				a.cancelSidebarRename()
			}
		})
}

func (a *App) renderSidebarWorkspaceHeader(c *ui.Context, pal cds.Palette, grp sidebarWorkspaceGroup, topPad float32) {
	if a.code.sidebarRename.taskID == grp.task.ID && a.code.sidebarRename.tabID == "" &&
		(len(grp.sessions) == 0 || grp.sessions[0].kind != sidebarSessionEmptyTask) {
		a.renderSidebarRenameRow(c, pal)
		return
	}
	taskID := grp.task.ID
	row := ui.Row(c).
		FillWidth().
		Padding(topPad, 6, 2, 8).
		AlignItems(ui.Center).
		Label("工作区 " + grp.header).
		Tooltip(grp.tip)
	row.Children(func() {
		ui.Text(c, grp.header).
			Font(cds.FontSans).
			FontSize(cds.TextMicro).
			FontWeight(400).
			TextColor(pal.TextMuted).
			SingleLine().
			Grow(1).
			MinWidth(0)
	})
	row.ContextMenu(func(m *ui.Menu) {
		task := a.findTaskByID(taskID)
		if task == nil {
			return
		}
		if m.Item("新建会话").Chosen() {
			a.selectCodeTask(task.ID)
			a.openLauncherForPane(task, task.activePaneID)
		}
		if m.Item("重命名工作区").Chosen() {
			a.startSidebarRename(task.ID, "", false, task.Title)
		}
		m.Separator()
		if m.Item("归档工作区").Chosen() {
			a.setCodeTaskArchived(task.ID, true)
		}
		if m.Item("删除工作区").Chosen() {
			a.code.confirmDeleteID = task.ID
		}
	})
}

func (a *App) renderSidebarSessionRow(c *ui.Context, pal cds.Palette, item sidebarSessionItem) {
	if a.isRenamingSidebarItem(item) {
		a.renderSidebarRenameRow(c, pal)
		return
	}

	taskID := item.task.ID
	projPath := item.task.ProjectPath
	tabID := item.tabID
	isTerm := item.isTerm
	label := item.label

	btn := ui.ButtonBase(c).
		FillWidth().
		Height(28).
		Padding(0, 8).
		Radius(7).
		Justify(ui.Start).
		AlignItems(ui.Center).
		Gap(6).
		Checked(item.active).
		Label(label)
	cds.InteractiveCursor(btn)

	bg, fg, glyph := ui.Transparent, pal.TextSecondary, pal.TextMuted
	switch {
	case item.active:
		bg, fg, glyph = pal.BrandSubtle, pal.TextPrimary, pal.TextPrimary
	case btn.Pressed():
		bg, fg, glyph = pal.SurfacePressed, pal.TextPrimary, pal.TextPrimary
	case btn.Hovered():
		bg, fg, glyph = pal.SurfaceHover, pal.TextPrimary, pal.TextPrimary
	}

	btn.Background(bg).Transition(cds.ColorTransition(c)).Children(func() {
		if len(item.brandHints) > 0 && cds.HasBrandIcon(item.brandHints...) {
			cds.BrandIconWithFallback(c, pal, 13, item.fallback, glyph, glyph, item.brandHints...)
		} else {
			cds.IconView(c, item.fallback, 13, glyph)
		}
		ui.Text(c, label).
			Grow(1).
			MinWidth(0).
			Font(cds.FontSans).
			FontSize(cds.TextCaption).
			FontWeight(400).
			TextColor(fg).
			SingleLine()
		if item.status.Dot != cds.StatusReady && item.status.Dot != cds.StatusSuccess {
			ui.Box(c).Shrink(0).Label("会话状态 " + label).Children(func() {
				cds.StatusIndicator(c, pal, item.status.Dot)
			})
		}
	})

	btn.ContextMenu(func(m *ui.Menu) {
		task := a.findTaskByID(taskID)
		if task == nil {
			return
		}
		switch item.kind {
		case sidebarSessionChat:
			if m.Item("打开会话").Chosen() {
				a.revealCodeSidebarTarget(task.ProjectPath, task.ID, tabID, false)
			}
			canSplit := paneLeafCount(task.paneRoot) < maxWorkspaceSplitLeaves
			if m.Item("向右分屏打开").Disabled(!canSplit).Chosen() {
				a.selectCodeTask(task.ID)
				a.splitPane(task, task.activePaneID, splitHorizontal, false, tabID)
			}
			if m.Item("向下分屏打开").Disabled(!canSplit).Chosen() {
				a.selectCodeTask(task.ID)
				a.splitPane(task, task.activePaneID, splitVertical, false, tabID)
			}
			m.Separator()
			if m.Item("重命名").Chosen() {
				a.startSidebarRename(task.ID, tabID, false, label)
			}
			if m.Item("关闭会话").Chosen() {
				a.closeWorkspaceAgentTab(task, tabID)
			}
			m.Separator()
			if m.Item("归档").Chosen() {
				a.setCodeTaskArchived(task.ID, true)
			}
			if m.Item("删除").Chosen() {
				a.code.confirmDeleteID = task.ID
			}

		case sidebarSessionCLI, sidebarSessionShell:
			openLabel := "打开会话"
			closeLabel := "关闭会话"
			if item.kind == sidebarSessionShell {
				openLabel = "打开终端"
				closeLabel = "关闭终端"
			}
			if m.Item(openLabel).Chosen() {
				a.revealCodeSidebarTarget(task.ProjectPath, task.ID, tabID, true)
			}
			canSplit := paneLeafCount(task.paneRoot) < maxWorkspaceSplitLeaves
			if m.Item("向右分屏打开").Disabled(!canSplit).Chosen() {
				a.selectCodeTask(task.ID)
				a.splitPane(task, task.activePaneID, splitHorizontal, false, tabID)
			}
			if m.Item("向下分屏打开").Disabled(!canSplit).Chosen() {
				a.selectCodeTask(task.ID)
				a.splitPane(task, task.activePaneID, splitVertical, false, tabID)
			}
			m.Separator()
			if m.Item("重启终端").Chosen() {
				a.restartWorkspaceTermTab(task, tabID)
			}
			if m.Item("重命名").Chosen() {
				a.startSidebarRename(task.ID, tabID, true, label)
			}
			if m.Item(closeLabel).Chosen() {
				a.closeWorkspaceTermTab(task, tabID)
			}
			m.Separator()
			if m.Item("归档").Chosen() {
				a.setCodeTaskArchived(task.ID, true)
			}
			if m.Item("删除").Chosen() {
				a.code.confirmDeleteID = task.ID
			}

		case sidebarSessionEmptyTask:
			if m.Item("打开").Chosen() {
				a.revealCodeSidebarTarget(task.ProjectPath, task.ID, "", false)
			}
			if m.Item("新建会话").Chosen() {
				a.selectCodeTask(task.ID)
				a.openLauncherForPane(task, task.activePaneID)
			}
			m.Separator()
			if m.Item("重命名").Chosen() {
				a.startSidebarRename(task.ID, "", false, task.Title)
			}
			if m.Item("归档").Chosen() {
				a.setCodeTaskArchived(task.ID, true)
			}
			if m.Item("删除").Chosen() {
				a.code.confirmDeleteID = task.ID
			}
		}
	})

	if btn.Clicked() {
		a.revealCodeSidebarTarget(projPath, taskID, tabID, isTerm)
	}
}

func (a *App) renderArchivedTaskRow(c *ui.Context, pal cds.Palette, t codeTask) {
	ui.Row(c).
		FillWidth().
		Height(24).
		Padding(0, 6).
		Radius(5).
		AlignItems(ui.Center).
		Gap(cds.Space1).
		Children(func() {
			btn := ui.ButtonBase(c).
				Grow(1).
				MinWidth(0).
				Justify(ui.Start).
				AlignItems(ui.Center).
				Gap(5).
				Label(t.Title)
			cds.InteractiveCursor(btn)
			btn.Transition(cds.ColorTransition(c)).Children(func() {
				ui.Text(c, t.Title).
					Grow(1).
					MinWidth(0).
					FontSize(cds.TextMicro).
					FontWeight(400).
					TextColor(pal.TextMuted).
					SingleLine()
			})
			btn.ContextMenu(func(m *ui.Menu) {
				if m.Item("恢复").Chosen() {
					a.setCodeTaskArchived(t.ID, false)
				}
				if m.Item("彻底删除").Chosen() {
					a.code.confirmDeleteID = t.ID
				}
			})
			if btn.Clicked() {
				a.setCodeTaskArchived(t.ID, false)
			}
			if a.miniIconActionCompact(c, pal, "undo", "恢复", false).Clicked() {
				a.setCodeTaskArchived(t.ID, false)
			}
		})
}

// miniIconActionCompact renders a 20x20 inline row action button that fits
// cleanly inside 28px/30px sidebar rows without vertical overflow.
func (a *App) miniIconActionCompact(c *ui.Context, pal cds.Palette, icon, label string, danger bool) ui.Element {
	btn := ui.ButtonBase(c).
		Size(20, 20).
		Radius(5).
		Shrink(0).
		Center().
		Label(label).
		Tooltip(label)

	cds.InteractiveCursor(btn)
	pressed := btn.Pressed()
	bg := ui.Transparent
	fg := pal.TextMuted.Alpha(0.65)
	if pressed {
		if danger {
			bg = pal.DangerSubtle
			fg = pal.Danger
		} else {
			bg = pal.SurfacePressed
			fg = pal.TextPrimary
		}
	} else if btn.Hovered() {
		if danger {
			bg = pal.DangerSubtle
			fg = pal.Danger
		} else {
			bg = pal.SurfaceHover
			fg = pal.TextPrimary
		}
	}
	btn.Background(bg).Transition(cds.ColorTransition(c))
	btn.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			cds.IconView(c, icon, cds.IconSizeXS, fg)
		})
		cds.ApplyPressVisual(c, wrap, pressed)
	})
	return btn
}

// codeProjectRow renders a flat selectable project row for the top half of the
// split sidebar with highlight background selection (never mutating font weight).
func codeProjectRow(
	c *ui.Context,
	pal cds.Palette,
	title string,
	active bool,
	status cds.StatusKind,
	sessionCount int,
	selectRow func(),
	actions func(),
) ui.Element {
	row := ui.Row(c).
		FillWidth().
		Height(30).
		Padding(0, 4, 0, 6).
		Radius(8).
		AlignItems(ui.Center).
		Gap(2)
	bg := ui.Transparent
	fg := pal.TextSecondary
	iconName := "folder"
	iconColor := pal.TextMuted
	switch {
	case active:
		bg = pal.BrandSubtle
		fg = pal.TextPrimary
		iconName = "folder-open"
		iconColor = pal.TextPrimary
	case row.Pressed():
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
		iconColor = pal.TextPrimary
	case row.Hovered():
		bg = pal.SurfaceHover
		fg = pal.TextPrimary
		iconColor = pal.TextPrimary
	}
	row.Background(bg).Transition(cds.ColorTransition(c)).Children(func() {
		btn := ui.ButtonBase(c).
			Grow(1).
			MinWidth(0).
			Height(26).
			Padding(0, 4, 0, 2).
			Justify(ui.Start).
			AlignItems(ui.Center).
			Gap(6).
			Checked(active).
			Label(title)
		cds.InteractiveCursor(btn)
		btn.Background(ui.Transparent).FocusRing(true).Children(func() {
			cds.IconView(c, iconName, cds.IconSizeSM, iconColor)
			ui.Text(c, title).
				Grow(1).
				MinWidth(0).
				Font(cds.FontSans).
				FontSize(cds.TextFootnote).
				FontWeight(400).
				TextColor(fg).
				SingleLine()
			if status == cds.StatusRunning || status == cds.StatusPending || status == cds.StatusError || status == cds.StatusActive {
				cds.StatusIndicator(c, pal, status)
			}
			if sessionCount > 0 {
				ui.Text(c, fmt.Sprint(sessionCount)).
					FontSize(11).
					FontWeight(400).
					TextColor(pal.TextMuted.Alpha(0.75)).
					Padding(0, 2).
					Shrink(0).
					SingleLine()
			}
		})
		if btn.Clicked() && selectRow != nil {
			selectRow()
		}

		if actions != nil {
			ui.Row(c).Shrink(0).Padding(0, 2, 0, 0).Gap(2).AlignItems(ui.Center).Children(actions)
		}
	})
	return row
}

func (a *App) invalidateCodeUI() {
	a.mu.RLock()
	win := a.win
	closed := a.closed
	a.mu.RUnlock()
	if !closed && win != nil {
		win.Invalidate()
	}
}

func (a *App) selectCodeEngine(engineID string) {
	if task := a.activeCodeTask(); task != nil {
		targetTabID := task.ActiveSessionID
		if targetTabID == "" {
			targetTabID = task.TabID
		}
		sess := a.code.sessions[targetTabID]
		if sess == nil && task.TabID != "" {
			sess = a.code.sessions[task.TabID]
		}
		if sess != nil && (sess.running || sess.starting) {
			a.Notify("任务运行中，请先停止后再切换引擎")
			return
		}
		a.code.selectedEngine = engineID
		changed := task.EngineID != engineID
		oldTab := targetTabID
		task.EngineID = engineID
		for i := range task.Sessions {
			if task.Sessions[i].ID == targetTabID || (task.TabID != "" && task.Sessions[i].ID == task.TabID) {
				if task.Sessions[i].EngineID != engineID {
					changed = true
				}
				task.Sessions[i].EngineID = engineID
				if changed {
					task.Sessions[i].ExternalSessionRef = ""
					task.Sessions[i].CanResume = false
				}
				if a.code.sessionEngineOverrides == nil {
					a.code.sessionEngineOverrides = make(map[string]string)
				}
				a.code.sessionEngineOverrides[task.Sessions[i].ID] = engineID
			}
		}
		if sess != nil {
			sess.engineID = engineID
		}
		if changed {
			if a.deps.CodeHost != nil && oldTab != "" {
				empty := ""
				canRes := false
				ch := a.deps.CodeHost
				req := codehost.UpdateSessionStatusReq{
					SessionID:          oldTab,
					ExternalSessionRef: &empty,
					CanResume:          &canRes,
				}
				if a.win == nil {
					_, _ = ch.UpdateSessionStatus(context.Background(), req)
				} else {
					go func() { _, _ = ch.UpdateSessionStatus(context.Background(), req) }()
				}
			}
			if sess != nil {
				sess.liveCapabilities = false
				sess.pendingChoices = nil
				sess.catalogResult = nil
				sess.preparedEngine = ""
				sess.acpModels = nil
				sess.acpModes = nil
				sess.configOptions = nil
				sess.availableCommands = nil
				sess.externalSessionRef = ""
				sess.canResume = false
				sess.lastError = ""
				sess.stopReason = ""
			}
			if a.deps.ACP != nil && oldTab != "" && a.deps.ACP.HasSession(oldTab) {
				svc := a.deps.ACP
				sess.starting = true
				stop := func() {
					err := svc.StopSession(oldTab)
					a.runOnUI(func() {
						sess.starting = false
						if err != nil {
							sess.preparedEngine = engineID
							sess.lastError = err.Error()
							a.Notify(err.Error())
						}
					})
				}
				if a.win == nil {
					stop()
				} else {
					go stop()
				}
			}
		}
		a.invalidateCodeUI()
		return
	}
	a.code.selectedEngine = engineID
	a.invalidateCodeUI()
}

func boolWeight(active bool) int {
	if active {
		return 600
	}
	return 400
}
