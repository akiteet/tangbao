package nativeui

import (
	"tangbao/adapters/nativeui/cds"
)

// ---------- Command Palette ----------

const (
	cmdCodeAddProject     = "code:add-project"
	cmdCodeNewTask        = "code:new-task"
	cmdCodeToggleFiles    = "code:toggle-files"
	cmdCodeToggleDiff     = "code:toggle-diff"
	cmdCodeToggleTerminal = "code:toggle-terminal"
	cmdCodeRefreshEngines = "code:refresh-engines"
	cmdCodeStopSession    = "code:stop-session"
	cmdCodeToggleSplit    = "code:toggle-split-axis"
	cmdCodeSwapSplitPanes = "code:swap-split-panes"
	cmdCodeEqualizeSplits = "code:equalize-splits"
	cmdCodeZoomPane       = "code:toggle-zoom-pane"
)

func (a *App) codePaletteItems() []cds.CommandItem {
	a.ensureCodeInit()
	items := []cds.CommandItem{
		{
			ID:       cmdCodeAddProject,
			Title:    "添加项目目录",
			Subtitle: "打开一个新的本地代码项目",
			Category: "糖码",
			Icon:     "folder",
		},
		{
			ID:       cmdCodeNewTask,
			Title:    "新建会话 / 工作区",
			Subtitle: "在当前项目或分支工作区中新建会话或终端",
			Category: "糖码",
			Icon:     "plus",
		},
		{
			ID:       cmdCodeToggleFiles,
			Title:    "切换文件面板",
			Subtitle: "在右栏查看项目目录与只读文件预览",
			Category: "糖码",
			Icon:     "folder",
		},
		{
			ID:       cmdCodeToggleDiff,
			Title:    "切换变更视图",
			Subtitle: "在中间主区查看 Git 状态与代码差异",
			Category: "糖码",
			Icon:     "diff",
		},
		{
			ID:       cmdCodeToggleTerminal,
			Title:    "切换终端面板",
			Subtitle: "在右栏打开或关闭嵌入式终端",
			Category: "糖码",
			Icon:     "terminal",
		},
		{
			ID:       cmdCodeRefreshEngines,
			Title:    "刷新编程引擎",
			Subtitle: "重新检测本地可用的编程引擎",
			Category: "糖码",
			Icon:     "refresh",
		},
	}

	if task := a.activeCodeTask(); task != nil {
		if paneLeafCount(task.paneRoot) > 1 {
			items = append(items,
				cds.CommandItem{
					ID:       cmdCodeToggleSplit,
					Title:    "切换分屏方向",
					Subtitle: "在左右分屏与上下分屏之间切换",
					Category: "糖码",
					Icon:     "split",
				},
				cds.CommandItem{
					ID:       cmdCodeSwapSplitPanes,
					Title:    "交换分屏窗格",
					Subtitle: "交换当前与相邻分屏窗格的位置",
					Category: "糖码",
					Icon:     "refresh",
				},
				cds.CommandItem{
					ID:       cmdCodeEqualizeSplits,
					Title:    "均分分屏比例",
					Subtitle: "将所有分屏窗格恢复为均等宽度或高度",
					Category: "糖码",
					Icon:     "split",
				},
				cds.CommandItem{
					ID:       cmdCodeZoomPane,
					Title:    "放大/还原当前窗格",
					Subtitle: "临时全屏专注当前分屏或恢复分屏布局",
					Category: "糖码",
					Icon:     "maximize",
				},
			)
		}
		if sess := a.code.sessions[task.TabID]; sess != nil && (sess.running || sess.starting) {
			items = append(items, cds.CommandItem{
				ID:       cmdCodeStopSession,
				Title:    "停止当前会话",
				Subtitle: "中止正在运行的编程引擎回合",
				Category: "糖码",
				Icon:     "stop",
			})
		}
	}
	return items
}

func (a *App) onCodeCommand(id string) bool {
	switch id {
	case cmdCodeAddProject:
		a.workspace = cds.WorkspaceCode
		a.addCodeProject()
		return true
	case cmdCodeNewTask:
		a.workspace = cds.WorkspaceCode
		a.openNewCodeTaskModal(a.code.activeProject)
		return true
	case cmdCodeToggleFiles:
		a.workspace = cds.WorkspaceCode
		a.toggleCodeFiles()
		return true
	case cmdCodeToggleDiff:
		a.workspace = cds.WorkspaceCode
		a.toggleCodeDiff()
		return true
	case cmdCodeToggleTerminal:
		a.workspace = cds.WorkspaceCode
		a.toggleCodeTerminal()
		return true
	case cmdCodeRefreshEngines:
		a.workspace = cds.WorkspaceCode
		a.refreshCodeEngines(true)
		return true
	case cmdCodeToggleSplit:
		a.workspace = cds.WorkspaceCode
		if task := a.activeCodeTask(); task != nil {
			a.toggleSplitAxis(task)
		}
		return true
	case cmdCodeSwapSplitPanes:
		a.workspace = cds.WorkspaceCode
		if task := a.activeCodeTask(); task != nil {
			a.swapSplitPanes(task)
		}
		return true
	case cmdCodeEqualizeSplits:
		a.workspace = cds.WorkspaceCode
		if task := a.activeCodeTask(); task != nil {
			a.equalizeSplitRatios(task)
		}
		return true
	case cmdCodeZoomPane:
		a.workspace = cds.WorkspaceCode
		if task := a.activeCodeTask(); task != nil {
			a.toggleZoomPane(task, task.activePaneID)
		}
		return true
	case cmdCodeStopSession:
		if task := a.activeCodeTask(); task != nil {
			a.stopCodeSession(task.TabID)
		}
		return true
	default:
		return false
	}
}
