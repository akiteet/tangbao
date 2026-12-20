package nativeui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/codedb"
	"tangbao/internal/tangma"
)

func TestTopBarNavControlsShiftHorizontallyOnlyOnCollapse(t *testing.T) {
	app, tt := newTestApp(t)
	tt.Frame()

	expSearch := findRect(t, tt, "搜索与命令 Ctrl+K")
	expSwitch := findRect(t, tt, "工作区切换")
	expTitle := findRect(t, tt, app.activeTopbarTitle())

	click(t, tt, "折叠侧栏")
	tt.Advance(80 * time.Millisecond)
	midSwitch := findRect(t, tt, "工作区切换")
	if midSwitch.Y != expSwitch.Y {
		t.Fatalf("mid-animation WorkspaceSwitcher Y jumped: expanded=%.1f mid=%.1f", expSwitch.Y, midSwitch.Y)
	}
	if midSwitch.X >= expSwitch.X {
		t.Fatalf("expected WorkspaceSwitcher to slide left mid-animation: expanded=%.1f mid=%.1f", expSwitch.X, midSwitch.X)
	}

	tt.Advance(300 * time.Millisecond)
	colSearch := findRect(t, tt, "搜索与命令 Ctrl+K")
	colSwitch := findRect(t, tt, "工作区切换")
	colTitle := findRect(t, tt, app.activeTopbarTitle())
	collapseBtn := findRect(t, tt, "展开侧栏")

	if colSearch.Y != expSearch.Y || colSwitch.Y != expSwitch.Y || colTitle.Y != expTitle.Y {
		t.Fatalf("Y coordinate jumped on collapse: search=(%.1f->%.1f) switch=(%.1f->%.1f) title=(%.1f->%.1f)",
			expSearch.Y, colSearch.Y, expSwitch.Y, colSwitch.Y, expTitle.Y, colTitle.Y)
	}
	if !(colSearch.X < expSearch.X && colSwitch.X < expSwitch.X && colTitle.X < expTitle.X) {
		t.Fatalf("expected pure leftward slide: search=(%.1f->%.1f) switch=(%.1f->%.1f) title=(%.1f->%.1f)",
			expSearch.X, colSearch.X, expSwitch.X, colSwitch.X, expTitle.X, colTitle.X)
	}
	if expSwitch.X+expSwitch.W > expSearch.X {
		t.Fatalf("expected WorkspaceSwitcher left of search button when expanded: switch=%+v search=%+v", expSwitch, expSearch)
	}
	if colSwitch.X+colSwitch.W > colSearch.X {
		t.Fatalf("expected WorkspaceSwitcher left of search button when collapsed: switch=%+v search=%+v", colSwitch, colSearch)
	}
	if colSwitch.X < collapseBtn.X+collapseBtn.W {
		t.Fatalf("WorkspaceSwitcher overlaps collapse button: collapse=%+v switch=%+v", collapseBtn, colSwitch)
	}
	if colTitle.X < colSearch.X+colSearch.W {
		t.Fatalf("title overlaps search button: search=%+v title=%+v", colSearch, colTitle)
	}

	// Expanding back restores exact X/Y positions.
	click(t, tt, "展开侧栏")
	tt.Advance(300 * time.Millisecond)
	reSwitch := findRect(t, tt, "工作区切换")
	if !near(reSwitch.X, expSwitch.X) || !near(reSwitch.Y, expSwitch.Y) {
		t.Fatalf("WorkspaceSwitcher did not restore: want=(%.1f,%.1f) got=(%.1f,%.1f)", expSwitch.X, expSwitch.Y, reSwitch.X, reSwitch.Y)
	}
}

func TestBotCollapsedRailRendersCompanionsAndSwitches(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.bot.initialized = true
	app.bot.activeCompanion = "tangbao"
	app.bot.companions = []botCompanionEntry{
		{Spec: tangma.CompanionSpec{Slug: "tangbao", Name: "糖包"}, DisplayName: "糖包"},
		{Spec: tangma.CompanionSpec{Slug: "helper", Name: "研发搭档"}, DisplayName: "研发搭档"},
	}
	app.sidebarCollapsed = true
	tt.Frame()

	findRect(t, tt, "伙伴窄栏")
	findRect(t, tt, "研发搭档")
	findRect(t, tt, "新建伙伴")
	findRect(t, tt, "设置")

	click(t, tt, "研发搭档")
	if app.bot.activeCompanion != "helper" {
		t.Fatalf("activeCompanion = %q, want helper", app.bot.activeCompanion)
	}
}

func TestADERailShowsBothProjectsAndSessionsAndSwitches(t *testing.T) {
	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.ensureCodeInit()
	app.workspace = cds.WorkspaceCode
	app.sidebarCollapsed = true

	projA := filepath.Join(t.TempDir(), "alpha-app")
	projB := filepath.Join(t.TempDir(), "beta-svc")
	app.code.projects = []ProjectInfo{
		{Path: projA, Name: "alpha-app", BadgeText: "α", BadgeColor: "#2563eb"},
		{Path: projB, Name: "beta-svc"},
	}
	app.code.activeProject = projA
	app.code.tasks = []codeTask{
		{
			ID:          "task-a",
			ProjectPath: projA,
			Title:       "Main A",
			EngineID:    "claude",
			Sessions: []codedb.TaskSession{
				{ID: "sess-a1", TaskID: "task-a", EngineID: "claude", Title: "Claude 主对话", Kind: codedb.ChatTab},
			},
		},
		{
			ID:          "task-b",
			ProjectPath: projB,
			Title:       "Main B",
			EngineID:    "codex",
			Sessions: []codedb.TaskSession{
				{ID: "sess-b1", TaskID: "task-b", EngineID: "codex", Title: "Codex 会话", Kind: codedb.ChatTab},
			},
		},
		{
			ID:            "task-a-wt",
			ProjectPath:   projA,
			Title:         "rail-wt",
			WorkspaceKind: codedb.WorkspaceKindManagedWorktree,
			GitBranch:     "feat/rail",
		},
	}
	app.code.termTabsByTask["task-a"] = []*codeWorkspaceTermTab{
		{ID: "term-a1", Title: "本地终端 A", Dir: projA, Kind: codedb.ShellTab, state: codeTermReady},
	}
	app.code.termTabsByTask["task-a-wt"] = []*codeWorkspaceTermTab{
		{ID: "term-wt1", Title: "本地终端 W", Dir: projA, Kind: codedb.ShellTab, state: codeTermReady},
	}
	app.code.activeTaskID = "task-a"
	tt.Frame()

	projPane := findRect(t, tt, "项目窄栏区")
	sessPane := findRect(t, tt, "会话窄栏区")
	if projPane.Y >= sessPane.Y {
		t.Fatalf("expected projects pane above sessions pane: proj=%+v sess=%+v", projPane, sessPane)
	}
	if !tt.HasText("Α") && !tt.HasText("α") {
		t.Fatalf("expected custom monogram for alpha-app; texts=%v", tt.Texts())
	}
	if !tt.HasText("B") {
		t.Fatalf("expected derived monogram B for beta-svc; texts=%v", tt.Texts())
	}
	findRect(t, tt, "Claude 主对话")
	findRect(t, tt, "添加项目")
	findRect(t, tt, "新建会话")
	// Rail lists AI sessions only: plain Shell tabs (still in the workspace tab bar)
	// and the standalone terminal button are gone from the collapsed rail.
	rail := findRect(t, tt, "项目会话窄栏")
	for _, gone := range []string{"本地终端 A", "本地终端 W"} {
		if r, ok := tt.Find(gone); ok && r.X < rail.X+rail.W {
			t.Fatalf("collapsed rail must not render Shell tab %q: rail=%+v item=%+v", gone, rail, r)
		}
	}
	findRect(t, tt, "标签：本地终端 A")
	if _, ok := tt.Find("新建终端"); ok {
		t.Fatalf("collapsed rail must not render standalone 新建终端 button; texts=%v", tt.Texts())
	}
	// A worktree with zero AI sessions stays reachable through its clickable rail icon.
	click(t, tt, "工作区 feat/rail")
	tt.Frame()
	if app.code.activeTaskID != "task-a-wt" {
		t.Fatalf("activeTaskID = %q, want task-a-wt after clicking worktree rail icon", app.code.activeTaskID)
	}

	// Switching to project B updates the lower sessions pane.
	click(t, tt, "beta-svc")
	tt.Frame()
	if !sameCodePath(app.code.activeProject, projB) {
		t.Fatalf("activeProject = %q, want %q", app.code.activeProject, projB)
	}
	findRect(t, tt, "Codex 会话")
}

func TestProjectDisplayBadgeDerivationAndModalPersistence(t *testing.T) {
	if got := deriveProjectBadgeText("_my-repo", ""); got != "M" {
		t.Fatalf("deriveProjectBadgeText(_my-repo) = %q, want M", got)
	}
	if got := deriveProjectBadgeText("糖包桌面", ""); got != "糖" {
		t.Fatalf("deriveProjectBadgeText(糖包桌面) = %q, want 糖", got)
	}
	if got := deriveProjectBadgeText("demo", "z"); got != "Z" {
		t.Fatalf("deriveProjectBadgeText custom z = %q, want Z", got)
	}

	app, tt := newTestApp(t)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	app.ensureCodeInit()
	app.workspace = cds.WorkspaceCode

	projDir := filepath.Join(t.TempDir(), "gamma-proj")
	proj, err := app.deps.CodeHost.OpenProject(context.Background(), projDir)
	if err != nil {
		t.Fatalf("OpenProject: %v", err)
	}
	app.rememberCodeProject(proj)
	app.code.activeProject = proj.RootPath
	app.sidebarCollapsed = true
	tt.Frame()

	app.openProjectDisplayModal(app.code.projects[0])
	tt.Frame()
	findRect(t, tt, "项目显示设置")
	app.code.displayModal.badgeText = "火"
	click(t, tt, "颜色 翡翠绿")
	click(t, tt, "保存")
	tt.Frame()

	if app.code.displayModal.open {
		t.Fatal("expected display modal to close after save")
	}
	stored, err := app.deps.CodeHost.ListProjects(context.Background())
	if err != nil || len(stored) != 1 {
		t.Fatalf("ListProjects: %+v, %v", stored, err)
	}
	if stored[0].BadgeText != "火" || stored[0].BadgeColor != "#059669" {
		t.Fatalf("persisted badge = %q/%q, want 火/#059669", stored[0].BadgeText, stored[0].BadgeColor)
	}
	if !tt.HasText("火") {
		t.Fatalf("expected collapsed rail to show updated monogram 火; texts=%v", tt.Texts())
	}

	// Expanded mode keeps the folder icon rather than switching to monogram badges.
	src, err := os.ReadFile("code_sidebar.go")
	if err != nil {
		t.Fatal(err)
	}
	expandedFn := string(src)
	idx := strings.Index(expandedFn, "func codeProjectRow(")
	if idx < 0 || !strings.Contains(expandedFn[idx:idx+1800], `iconName := "folder"`) {
		t.Fatal("expected expanded codeProjectRow to preserve folder icon")
	}
}
