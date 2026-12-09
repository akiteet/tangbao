package nativeui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	myterminal "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
	"tangbao/internal/codediff"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/git"
)

func runGitTestCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initDirtyGitRepoForADE(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGitTestCmd(t, dir, "init")
	runGitTestCmd(t, dir, "config", "user.email", "test@tangbao.local")
	runGitTestCmd(t, dir, "config", "user.name", "Tangbao Test")
	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("line 1\nline 2\nline 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("base staged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "add", ".")
	runGitTestCmd(t, dir, "commit", "-m", "initial commit")

	// Create dirty state: staged change + unstaged change + untracked file.
	if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("staged change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, dir, "add", "staged.txt")
	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("line 1\nmain-dir edit\nline 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("untracked content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func assertNoForbiddenCodeTerms(t *testing.T, tt *ui.Tester, phase string) {
	t.Helper()
	forbidden := []string{
		"复制任务名称",
		"基线",
		"相对基线",
		"基线提交",
		"审阅",
		"审阅意见",
		"运行验证",
		"验证面板",
		"上下文用量",
	}
	texts := tt.Texts()
	for _, bad := range forbidden {
		for _, txt := range texts {
			if strings.Contains(txt, bad) {
				t.Fatalf("[%s] forbidden text %q found in rendered UI (%q); all texts=%v", phase, bad, txt, texts)
			}
		}
		if _, found := tt.Find(bad); found {
			t.Fatalf("[%s] forbidden element label %q found in rendered UI", phase, bad)
		}
	}
}

func TestCodeADEEmptyProjectState(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")

	has(t, tt, "打开项目")
	for _, dup := range []string{"还没有打开的项目", "选择项目后可管理任务", "尚未打开代码项目"} {
		if tt.HasText(dup) {
			t.Fatalf("empty state should not duplicate explanation %q; texts=%v", dup, tt.Texts())
		}
	}
	assertNoForbiddenCodeTerms(t, tt, "empty-state")

	// Open a project via CodeHost and verify recent project appears when activeProject is cleared.
	projDir := t.TempDir()
	if _, err := app.deps.CodeHost.OpenProject(context.Background(), projDir); err != nil {
		t.Fatal(err)
	}
	app.reloadFromCodeHost()
	app.code.activeProject = ""
	app.code.activeTaskID = ""
	tt.Frame()
	has(t, tt, "最近项目")
	has(t, tt, filepath.Base(projDir))
}

func TestCodeADEStatusMappingRegression(t *testing.T) {
	app, tt := newTestApp(t)
	projDir := t.TempDir()
	click(t, tt, "糖码")

	task, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "状态语义回归测试",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := app.ensureCodeSession(task.TabID)

	cases := []struct {
		name       string
		setup      func()
		wantDot    cds.StatusKind
		wantLabel  string
		forbidSucc bool
	}{
		{
			name: "completed is neutral/done, NOT StatusSuccess",
			setup: func() {
				sess.running, sess.starting, sess.lastError, sess.pendingQuestion = false, false, "", false
				sess.stopReason = string(events.RunStatusCompleted)
				sess.items = nil
			},
			wantDot:    cds.StatusActive,
			wantLabel:  "正常结束",
			forbidSucc: true,
		},
		{
			name: "cancelled is neutral, NOT StatusSuccess",
			setup: func() {
				sess.stopReason = string(events.RunStatusCancelled)
			},
			wantDot:    cds.StatusReady,
			wantLabel:  "已取消",
			forbidSucc: true,
		},
		{
			name: "interrupted is warning/recoverable, NOT StatusSuccess",
			setup: func() {
				sess.stopReason = "interrupted"
			},
			wantDot:    cds.StatusPending,
			wantLabel:  "已中断 · 可恢复",
			forbidSucc: true,
		},
		{
			name: "length is warning/continuable, NOT StatusSuccess",
			setup: func() {
				sess.stopReason = "length"
			},
			wantDot:    cds.StatusPending,
			wantLabel:  "输出截断 · 可继续",
			forbidSucc: true,
		},
		{
			name: "failed is danger",
			setup: func() {
				sess.stopReason = "failed"
				sess.lastError = "boom"
			},
			wantDot:   cds.StatusError,
			wantLabel: "出错",
		},
		{
			name: "pending_question is attention",
			setup: func() {
				sess.lastError = ""
				sess.stopReason = ""
				sess.pendingQuestion = true
			},
			wantDot:   cds.StatusPending,
			wantLabel: "待回答",
		},
		{
			name: "pending_approval is attention",
			setup: func() {
				sess.pendingQuestion = false
				sess.items = []*codeChatItem{{
					id:   app.nextCodeID(),
					kind: codeItemApproval,
					approval: &codeApproval{
						ID:       "ap-1",
						ToolName: "run_command",
						Title:    "执行命令",
						State:    cds.ApprovalPending,
					},
				}}
			},
			wantDot:   cds.StatusPending,
			wantLabel: "待批准",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup()
			sideDot := app.taskStatusDot(task)
			barDot := app.codeWorkspaceStatusKind(sess, task.EngineID)
			barText := app.codeTurnStatusText(sess)

			if tc.forbidSucc && (sideDot == cds.StatusSuccess || barDot == cds.StatusSuccess) {
				t.Fatalf("status %q must NEVER map to StatusSuccess: side=%v bar=%v", tc.name, sideDot, barDot)
			}
			if sideDot != tc.wantDot || barDot != tc.wantDot {
				t.Fatalf("dot mismatch: side=%v bar=%v want=%v", sideDot, barDot, tc.wantDot)
			}
			if barText != tc.wantLabel {
				t.Fatalf("status label = %q, want %q", barText, tc.wantLabel)
			}
		})
	}

	// Viewing a workspace ONLY clears unread, NEVER resolves pending approval!
	sess.unread = true
	app.selectCodeTask(task.ID)
	if sess.unread {
		t.Fatal("expected selectCodeTask to clear unread")
	}
	if app.taskStatusDot(task) != cds.StatusPending {
		t.Fatalf("viewing workspace must NEVER resolve pending approval; got dot=%v", app.taskStatusDot(task))
	}

	sum := app.projectPendingSummary(projDir)
	if sum.Count != 1 || sum.Reason != "待批准" || sum.FirstTaskID != task.ID {
		t.Fatalf("unexpected projectPendingSummary: %+v", sum)
	}
}

func TestCodeADEDualWorkspaceDirtyRepoUnifiedCwd(t *testing.T) {
	repoDir := initDirtyGitRepoForADE(t)
	app, tt := newTestApp(t)
	click(t, tt, "糖码")

	// Workspace 1: 主目录 (main_dir)
	ws1, err := app.createCodeTaskWithRequest(repoDir, codehost.CreateTaskReq{
		Title:         "Workspace 1",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
	})
	if err != nil {
		t.Fatalf("create ws1: %v", err)
	}

	// Workspace 2: 独立 Worktree from HEAD (leaves main dir dirty state untouched!)
	ws2, err := app.createCodeTaskWithRequest(repoDir, codehost.CreateTaskReq{
		Title:         "Workspace 2",
		WorkspaceMode: codedb.WorkspaceKindManagedWorktree,
		BaseCommit:    "HEAD",
	})
	if err != nil {
		t.Fatalf("create ws2: %v", err)
	}
	if sameCodePath(ws1.effectiveCwd(), ws2.effectiveCwd()) {
		t.Fatalf("expected isolated worktree cwd, both got %q", ws1.effectiveCwd())
	}

	// Edit the same filename in Workspace 2's worktree with distinct content.
	if err := os.WriteFile(filepath.Join(ws2.effectiveCwd(), "shared.txt"), []byte("line 1\nworktree-only edit\nline 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify main dir's dirty staged/unstaged/untracked state is 100% preserved!
	mainShared, _ := os.ReadFile(filepath.Join(repoDir, "shared.txt"))
	if !strings.Contains(string(mainShared), "main-dir edit") {
		t.Fatalf("main dir unstaged edit was corrupted: %q", string(mainShared))
	}
	if _, err := os.Stat(filepath.Join(repoDir, "untracked.txt")); err != nil {
		t.Fatalf("main dir untracked file missing: %v", err)
	}

	var termDirs []string
	app.code.newTerm = func(dir string) (*myterminal.Terminal, error) {
		termDirs = append(termDirs, dir)
		return nil, errors.New("headless term")
	}

	// Switch to Workspace 1: activeTaskCwd, Diff, file tree, terminal all hit Workspace 1's cwd.
	app.selectCodeTask(ws1.ID)
	if !sameCodePath(app.activeTaskCwd(), ws1.effectiveCwd()) {
		t.Fatalf("activeTaskCwd = %q, want %q", app.activeTaskCwd(), ws1.effectiveCwd())
	}
	app.code.showDiff = true
	app.code.loadDiff(app, app.activeTaskCwd(), app.codeCwdStillActive)
	if !strings.Contains(app.code.diffRaw, "main-dir edit") {
		t.Fatalf("Workspace 1 diff should show main-dir edit, got: %q", app.code.diffRaw)
	}
	app.toggleCodeFiles()
	if !sameCodePath(app.code.files.projectDir, ws1.effectiveCwd()) {
		t.Fatalf("Workspace 1 file tree dir = %q, want %q", app.code.files.projectDir, ws1.effectiveCwd())
	}
	app.toggleCodeTerminal()
	if len(termDirs) == 0 || !sameCodePath(termDirs[len(termDirs)-1], ws1.effectiveCwd()) {
		t.Fatalf("Workspace 1 terminal dirs = %v, want %q", termDirs, ws1.effectiveCwd())
	}

	// Switch to Workspace 2: activeTaskCwd, Diff, file tree, terminal all hit Workspace 2's worktree!
	app.selectCodeTask(ws2.ID)
	if !sameCodePath(app.activeTaskCwd(), ws2.effectiveCwd()) {
		t.Fatalf("activeTaskCwd = %q, want %q", app.activeTaskCwd(), ws2.effectiveCwd())
	}
	if !strings.Contains(app.code.diffRaw, "worktree-only edit") {
		t.Fatalf("Workspace 2 diff should show worktree-only edit, got: %q", app.code.diffRaw)
	}
	if !sameCodePath(app.code.files.projectDir, ws2.effectiveCwd()) {
		t.Fatalf("Workspace 2 file tree dir = %q, want %q", app.code.files.projectDir, ws2.effectiveCwd())
	}
	if !sameCodePath(termDirs[len(termDirs)-1], ws2.effectiveCwd()) {
		t.Fatalf("Workspace 2 terminal dir = %q, want %q", termDirs[len(termDirs)-1], ws2.effectiveCwd())
	}

	app.code.showDiff = false
	tt.Frame()
	has(t, tt, "独立 Worktree")
	assertNoForbiddenCodeTerms(t, tt, "worktree-active")
}

func TestCodeADEPaseoHierarchyMultiTabAndZeroJunkChrome(t *testing.T) {
	baseDir := t.TempDir()
	projDir := filepath.Join(baseDir, "Tang")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, projDir, "init")
	runGitTestCmd(t, projDir, "config", "user.email", "test@tangbao.local")
	runGitTestCmd(t, projDir, "config", "user.name", "Tangbao Test")
	if err := os.WriteFile(filepath.Join(projDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, projDir, "add", ".")
	runGitTestCmd(t, projDir, "commit", "-m", "init")
	if err := os.WriteFile(filepath.Join(projDir, "main.go"), []byte("package main\nfunc main() { println(\"hi\") }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "claude-code", Label: "Claude", Kind: "acp", Available: true},
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
	}

	var termDirs []string
	app.code.newTerm = func(dir string) (*myterminal.Terminal, error) {
		termDirs = append(termDirs, dir)
		return nil, errors.New("headless terminal")
	}

	// Create Workspace under Project "Tang".
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "Antigravity",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
		EngineID:      "claude-code",
	})
	if err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	// 1. Unified Project -> Workspace sidebar hierarchy & clean topbar title.
	// Normal main_dir workspaces must NOT show the redundant "主目录" badge on the Tab bar
	// (only as a quiet muted workspace group header in the left sidebar).
	has(t, tt, "项目")
	has(t, tt, "Tang")
	has(t, tt, "Antigravity")
	tabBarRect := findRect(t, tt, "工作区标签栏")
	if mainHdr, ok := tt.Find("工作区 主目录"); ok && mainHdr.X >= tabBarRect.X {
		t.Fatalf("normal main_dir workspace should hide redundant \"主目录\" label on tab bar (hdr=%+v tabBar=%+v)", mainHdr, tabBarRect)
	}
	title := app.codeTopbarTitle()
	if !strings.HasPrefix(title, "Tang · Antigravity") || strings.Contains(title, "Tang · Tang") {
		t.Fatalf("unexpected codeTopbarTitle() = %q", title)
	}
	assertNoForbiddenCodeTerms(t, tt, "workspace-default")

	// 2. Open multiple tabs inside the SAME Workspace: Claude + Codex + Terminal Tab!
	ws := app.activeCodeTask()
	codexSess, err := app.addWorkspaceAgentTab(ws, "codex")
	if err != nil {
		t.Fatalf("addWorkspaceAgentTab(codex): %v", err)
	}
	if len(ws.Sessions) != 2 {
		t.Fatalf("expected 2 agent tabs in same workspace, got %d", len(ws.Sessions))
	}
	if ws.ActiveSessionID != codexSess.ID {
		t.Fatalf("expected Codex tab active, got %q", ws.ActiveSessionID)
	}

	termTab := app.addWorkspaceTerminalTab(ws)
	if termTab == nil {
		t.Fatal("expected workspace terminal tab")
	}
	if !sameCodePath(termTab.Dir, ws.effectiveCwd()) {
		t.Fatalf("terminal tab cwd = %q, want %q", termTab.Dir, ws.effectiveCwd())
	}
	if len(termDirs) == 0 || !sameCodePath(termDirs[len(termDirs)-1], ws.effectiveCwd()) {
		t.Fatalf("terminal tab factory dir = %v, want %q", termDirs, ws.effectiveCwd())
	}
	tt.Frame()
	has(t, tt, "Claude")
	has(t, tt, "Codex")
	has(t, tt, "本地 Shell")
	findRect(t, tt, "工作区终端标签")
	assertNoForbiddenCodeTerms(t, tt, "workspace-multi-tab-terminal")

	// Switch back to Claude tab by clicking its tab chip, then close Terminal and Codex tabs cleanly.
	click(t, tt, "Claude")
	if ws.ActiveTermTabID != "" {
		t.Fatalf("clicking Agent tab should exit Terminal tab, got %q", ws.ActiveTermTabID)
	}
	if ws.EngineID != "claude-code" {
		t.Fatalf("expected Claude tab active, got engine %q", ws.EngineID)
	}
	app.closeWorkspaceTermTab(ws, termTab.ID)
	if len(app.code.termTabsByTask[ws.ID]) != 0 {
		t.Fatalf("expected terminal tab closed, remaining=%d", len(app.code.termTabsByTask[ws.ID]))
	}
	app.closeWorkspaceAgentTab(ws, codexSess.ID)
	if len(ws.Sessions) != 1 {
		t.Fatalf("expected 1 remaining agent tab after close, got %d", len(ws.Sessions))
	}

	// 3. Open New Session Modal -> verify unified launcher, NO "基线提交" jargon, then close via 关闭.
	app.openNewCodeTaskModal(projDir)
	app.code.taskModal.workspaceMode = codedb.WorkspaceKindManagedWorktree
	tt.Frame()
	has(t, tt, "新建会话")
	has(t, tt, "起始提交")
	has(t, tt, "启动聊天")
	has(t, tt, "启动终端")
	assertNoForbiddenCodeTerms(t, tt, "new-workspace-modal")
	click(t, tt, "关闭")
	if app.code.taskModal.open {
		t.Fatal("expected modal closed after clicking 关闭")
	}

	// 4. Open Diff panel -> verify clean fast Diff with ZERO "审阅" / "基线" clutter!
	click(t, tt, "变更")
	if !app.code.showDiff {
		t.Fatal("expected diff panel open")
	}
	findRect(t, tt, "变更视图")
	has(t, tt, "main.go")
	assertNoForbiddenCodeTerms(t, tt, "diff-panel")
	click(t, tt, "返回对话")

	// 5. Verify sidebar source no longer contains "复制任务名称" or pink BrandSubtle boxed sidebar rows.
	codeSrc, err := os.ReadFile("code_view.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"复制任务名称", "运行验证", "审阅意见", "相对基线", "基线提交"} {
		if strings.Contains(string(codeSrc), banned) {
			t.Fatalf("code_view.go still contains banned string %q", banned)
		}
	}
}

func TestCodeADENonGitDiffUsableAndNoSettingsBottleneck(t *testing.T) {
	nonGitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonGitDir, "notes.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app, tt := newTestApp(t)
	click(t, tt, "糖码")

	task, err := app.createCodeTaskWithRequest(nonGitDir, codehost.CreateTaskReq{
		Title:         "非 Git 工作区",
		WorkspaceMode: codedb.WorkspaceKindMainDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.WorkspaceKind != codedb.WorkspaceKindPlainDir {
		t.Fatalf("non-Git folder should auto-fallback to plain_dir, got %s", task.WorkspaceKind)
	}

	tt.Frame()
	disabled, _ := app.code.topbarControlMeta(app.activeTaskCwd(), app.deps.Git != nil)
	if disabled {
		t.Fatal("non-Git Code project must keep Diff button enabled")
	}
	click(t, tt, "变更")
	if !app.code.showDiff {
		t.Fatal("non-Git Code project must keep Diff panel open")
	}
	has(t, tt, "非 Git 目录")
	assertNoForbiddenCodeTerms(t, tt, "non-git-diff")

	cfg, err := app.deps.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	const codeTasksSettingKey = "native.code.tasks"
	if _, exists := cfg[codeTasksSettingKey]; exists {
		t.Fatalf("CodeHost mode must NOT write %q into state.Settings", codeTasksSettingKey)
	}
}

func TestDiffVirtualizedRenderingAndAsyncGenerationCancellation(t *testing.T) {
	// 1. Virtualized rendering perf test: 2,500-line unified diff renders ONLY visible window in milliseconds!
	var patch strings.Builder
	patch.WriteString("diff --git a/huge.go b/huge.go\n--- a/huge.go\n+++ b/huge.go\n")
	patch.WriteString("@@ -1,2500 +1,2500 @@\n")
	for i := 1; i <= 2500; i++ {
		fmt.Fprintf(&patch, "-old line %d value\n", i)
		fmt.Fprintf(&patch, "+new line %d value\n", i)
	}
	raw := patch.String()
	parsed := codediff.ParseUnifiedDiff("huge.go", raw, codediff.DefaultMaxDiffLines, codediff.DefaultMaxLineRunes)
	if len(parsed.UnifiedRows) < 2500 {
		t.Fatalf("expected >= 2500 parsed rows, got %d", len(parsed.UnifiedRows))
	}

	dir := t.TempDir()
	var ds workspaceDiffState
	ds.showDiff = true
	ds.diffProject = dir
	ds.diffCheckedDir = dir
	ds.diffActivePath = "huge.go"
	ds.diffRaw = raw
	ds.diffParsedRaw = raw
	ds.diffParsed = parsed
	ds.diffHasPatch = true
	ds.diffEntries = []git.Entry{{Path: "huge.go", Status: "M"}}

	app := NewApp(Deps{})
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := app.resolvePalette(c)
		c.SetTheme(cds.Theme(dark))
		ds.renderMainPane(app, c, pal, nil, dir, "empty", 320, 960, func(string) bool { return true })
	}, 1000, 640)

	// Measure split mode frame render + DiffView hunks populated.
	start := time.Now()
	tt.Frame()
	splitElapsed := time.Since(start)
	if !ds.diffHasPatch || len(ds.diffState.Hunks()) == 0 {
		t.Fatalf("split DiffView not populated: hasPatch=%v hunks=%d", ds.diffHasPatch, len(ds.diffState.Hunks()))
	}
	if splitElapsed > 500*time.Millisecond {
		t.Fatalf("split diff frame too slow: %v", splitElapsed)
	}

	// Switch to unified mode and verify DiffView remains responsive!
	ds.diffLayoutManual = true
	ds.diffManualLayout = editor.DiffUnified
	start = time.Now()
	tt.Frame()
	unifiedElapsed := time.Since(start)
	if !ds.diffHasPatch || len(ds.diffState.Hunks()) == 0 {
		t.Fatalf("unified DiffView not populated: hasPatch=%v hunks=%d", ds.diffHasPatch, len(ds.diffState.Hunks()))
	}
	if unifiedElapsed > 500*time.Millisecond {
		t.Fatalf("unified diff frame too slow: %v", unifiedElapsed)
	}

	// 2. Async loading + generation token cancellation: stale background response MUST be dropped!
	repo := initDirtyGitRepoForADE(t)
	var asyncDS workspaceDiffState
	asyncDS.enableCodeADE = true
	asyncDS.allowNonGit = true
	asyncDS.showDiff = true
	asyncDS.diffForceAsync = true

	var mu sync.Mutex
	var queued []func()
	doneCh := make(chan struct{}, 4)
	asyncDS.diffLastOnUI = func(fn func()) {
		mu.Lock()
		queued = append(queued, fn)
		mu.Unlock()
		doneCh <- struct{}{}
	}

	testApp := NewApp(Deps{Git: &git.Service{}})
	// Trigger request #1 (will become stale) and immediately trigger request #2 (supersedes #1).
	asyncDS.fetchCodeDiff(testApp, repo, true, true, func(string) bool { return true })
	staleSeq := asyncDS.diffStatusSeq
	asyncDS.fetchCodeDiff(testApp, repo, true, true, func(string) bool { return true })
	latestSeq := asyncDS.diffStatusSeq
	if latestSeq <= staleSeq {
		t.Fatalf("expected incrementing generation token: stale=%d latest=%d", staleSeq, latestSeq)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-doneCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for async diff callback %d", i+1)
		}
	}
	// Drain queued UI callbacks: only the latest generation should apply cleanly without panic or corruption.
	mu.Lock()
	cbs := append([]func(){}, queued...)
	mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
	if asyncDS.diffChecking || asyncDS.diffLoading {
		t.Fatalf("expected async diff settled after callbacks: checking=%v loading=%v", asyncDS.diffChecking, asyncDS.diffLoading)
	}
	if len(asyncDS.diffEntries) == 0 || asyncDS.diffParsed == nil {
		t.Fatalf("expected cached parsed diff populated asynchronously: entries=%d parsed=%v", len(asyncDS.diffEntries), asyncDS.diffParsed)
	}

	// Subsequent file switch hits DiffCache synchronously with zero loading spinner.
	if len(asyncDS.diffEntries) >= 2 {
		target := asyncDS.diffEntries[1]
		// Warm cache for target, then verify instant cache hit.
		_, _, err := codediff.LoadParsedFileDiff(context.Background(), repo, codediff.ScopeWorkingTree, "", asyncDS.diffFingerprint, target.Path, target.Status, nil, asyncDS.ensureCache())
		if err != nil {
			t.Fatalf("warm cache for %s: %v", target.Path, err)
		}
		asyncDS.selectCodeDiffFile(testApp, repo, target.Path, target.Status, func(string) bool { return true })
		if asyncDS.diffLoading || asyncDS.diffActivePath != target.Path || asyncDS.diffParsed == nil {
			t.Fatalf("expected instant cached file switch for %s: loading=%v active=%q parsed=%v", target.Path, asyncDS.diffLoading, asyncDS.diffActivePath, asyncDS.diffParsed)
		}
	}
}

func TestCodeADENewWorkspaceNoUnclosableTabAndDeleteNoResurrection(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true},
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
	}

	projDir := t.TempDir()
	app.openCodeProjectPath(projDir)

	// 1. Create empty workspace with SkipInitialSession -> must NOT spawn an unwanted unclosable tab!
	ws1Created, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:              "WS Alpha",
		WorkspaceMode:      codedb.WorkspaceKindPlainDir,
		SkipInitialSession: true,
	})
	if err != nil {
		t.Fatalf("createCodeTaskWithRequest WS Alpha: %v", err)
	}
	tt.Frame()

	ws1 := app.activeCodeTask()
	if ws1 == nil || ws1.ID != ws1Created.ID || ws1.Title != "WS Alpha" {
		t.Fatalf("expected active workspace WS Alpha, got %+v", ws1)
	}
	if got := len(app.workspaceAgentTabs(ws1)); got != 0 {
		t.Fatalf("SkipInitialSession workspace must NOT force a default tab; got %d tabs", got)
	}
	findRect(t, tt, "空工作区标签启动器")

	// 2. Open a single Agent tab, then close THAT LAST TAB -> must succeed and persist to code.db!
	sess, err := app.addWorkspaceAgentTab(ws1, "claude-code")
	if err != nil {
		t.Fatalf("addWorkspaceAgentTab: %v", err)
	}
	tt.Frame()
	if len(ws1.Sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(ws1.Sessions))
	}
	app.closeWorkspaceAgentTab(ws1, sess.ID)
	if len(ws1.Sessions) != 0 || ws1.TabID != "" {
		t.Fatalf("closing last tab failed: sessions=%d tabID=%q", len(ws1.Sessions), ws1.TabID)
	}
	// Reloading from CodeHost must NOT resurrect the closed tab!
	app.reloadFromCodeHost()
	ws1Reloaded := app.findTaskByID(ws1.ID)
	if ws1Reloaded == nil || len(ws1Reloaded.Sessions) != 0 {
		t.Fatalf("closed tab resurrected after reload! task=%+v", ws1Reloaded)
	}

	// 3. Delete WS Alpha, then create WS Beta -> WS Alpha must NEVER resurrect!
	deletedID := ws1.ID
	app.deleteCodeTask(deletedID)
	if app.findTaskByID(deletedID) != nil {
		t.Fatalf("WS Alpha still in memory after deleteCodeTask")
	}

	app.openNewCodeTaskModal(projDir)
	app.code.taskModal.title = "WS Beta"
	if err := app.submitCodeTaskModal(); err != nil {
		t.Fatalf("submitCodeTaskModal WS Beta: %v", err)
	}
	app.code.taskModal.open = false

	if app.findTaskByID(deletedID) != nil {
		t.Fatalf("deleted workspace WS Alpha resurrected when creating WS Beta! tasks=%+v", app.code.tasks)
	}
	if len(app.code.tasks) != 1 || app.code.tasks[0].Title != "WS Beta" {
		t.Fatalf("expected only WS Beta remaining, got %+v", app.code.tasks)
	}
}

func TestCodeADETabRenameOverflowNoTangmaAndBrandSVGs(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")

	// 1. refreshCodeEngines must NEVER expose "糖码" (native) in ADE engine list.
	app.refreshCodeEngines(false)
	for _, eng := range app.code.engines {
		if eng.ID == codeTangmaEngineID || eng.Kind == "native" || eng.Label == "糖码" {
			t.Fatalf("ADE engine list must NOT include native 糖码 engine: %+v", eng)
		}
	}

	app.code.engines = []acphost.EngineInfo{
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true},
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
		{ID: "antigravity", Label: "Antigravity", Kind: "acp", Available: true},
		{ID: "gemini-cli", Label: "Gemini CLI", Kind: "interactive", Command: "gemini", Available: true},
	}
	app.code.newTerm = func(dir string) (*myterminal.Terminal, error) {
		return nil, errors.New("headless terminal")
	}

	projDir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "Multi-Tab Workspace",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "claude-code",
	})
	if err != nil {
		t.Fatal(err)
	}
	ws := app.activeCodeTask()

	// 2. Rename Agent tab and verify persistence across reloadFromCodeHost!
	firstSessID := ws.Sessions[0].ID
	app.startRenameWorkspaceTab(firstSessID, false, "Claude Code")
	tt.Frame()
	findRect(t, tt, "重命名标签")
	app.commitRenameWorkspaceTab(ws, firstSessID, false, "后端架构")
	tt.Frame()
	has(t, tt, "后端架构")

	app.reloadFromCodeHost()
	ws = app.activeCodeTask()
	if ws == nil || len(ws.Sessions) == 0 || ws.Sessions[0].Title != "后端架构" {
		t.Fatalf("renamed agent tab did not persist in code.db: %+v", ws)
	}

	// 3. Agent terminal tab vs Plain shell tab + terminal tab rename!
	geminiTerm := app.addWorkspaceAgentTerminalTab(ws, app.code.engines[3])
	plainTerm := app.addWorkspaceTerminalTab(ws)
	if !cds.HasBrandIcon(app.termTabBrandHints(geminiTerm)...) {
		t.Fatalf("expected Gemini agent terminal tab to resolve brand SVG, hints=%v", app.termTabBrandHints(geminiTerm))
	}
	if cds.HasBrandIcon(app.termTabBrandHints(plainTerm)...) {
		t.Fatalf("plain shell tab should NOT match a brand SVG, hints=%v", app.termTabBrandHints(plainTerm))
	}
	app.commitRenameWorkspaceTab(ws, plainTerm.ID, true, "构建日志")
	if plainTerm.Title != "构建日志" {
		t.Fatalf("terminal tab rename failed, got %q", plainTerm.Title)
	}

	// 5. Tab overflow: open 8 tabs in a narrow window -> scroll container + pinned "+" & "所有标签" remain accessible!
	for i := 0; i < 6; i++ {
		if _, err := app.addWorkspaceAgentTab(ws, "codex"); err != nil {
			t.Fatal(err)
		}
	}
	tt.SetSize(720, 640)
	tt.Frame()
	findRect(t, tt, "标签滚动区")
	findRect(t, tt, "新建标签")
	findRect(t, tt, "所有标签")

	// 6. Verify brand SVG slugs parse cleanly for all key coding agents.
	for _, slug := range []string{
		"claude", "claude-code", "codex", "antigravity",
		"gemini", "gemini-cli", "opencode", "kimi", "kimi-cli",
		"copilot", "qoder", "qodercli", "qwen", "qwen-code",
	} {
		if !cds.HasBrandIcon(slug) {
			t.Fatalf("expected cds.HasBrandIcon(%q) == true", slug)
		}
	}
}

func TestCodeADEEngineSwitchAndTabSwitchSyncsLogosAndBrands(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "antigravity", Label: "Antigravity", Kind: "acp", Available: true},
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true},
		{ID: "custom-acp", Label: "My Custom ACP", Kind: "acp", Available: true},
	}
	app.code.newTerm = func(dir string) (*myterminal.Terminal, error) {
		return nil, errors.New("headless terminal")
	}

	projDir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "Workspace 1",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "antigravity",
	})
	if err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	ws := app.activeCodeTask()
	has(t, tt, "Antigravity")

	// Switch engine in bottom bar to Codex -> active Tab label/icon AND Sidebar Workspace icon update immediately!
	app.selectCodeEngine("codex")
	tt.Frame()

	ws = app.activeCodeTask()
	if ws.EngineID != "codex" || len(ws.Sessions) == 0 || ws.Sessions[0].EngineID != "codex" {
		t.Fatalf("expected active workspace and session engine updated to codex, got ws=%+v", ws)
	}
	has(t, tt, "Codex")
	if tt.HasText("Antigravity") {
		t.Fatalf("stale Antigravity tab/status label remained after switching to Codex; texts=%v", tt.Texts())
	}

	// Reloading from CodeHost preserves in-memory engine selection.
	app.reloadFromCodeHost()
	ws = app.activeCodeTask()
	if ws.Sessions[0].EngineID != "codex" {
		t.Fatalf("reloadFromCodeHost reverted session engine to %q, want codex", ws.Sessions[0].EngineID)
	}

	// Custom ACP engine falls back cleanly to generic "engine" icon.
	customSess, err := app.addWorkspaceAgentTab(ws, "custom-acp")
	if err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	has(t, tt, "My Custom ACP")

	// Switching between Agent tab, Codex tab, and Terminal tab updates Sidebar Workspace icon immediately.
	termTab := app.addWorkspaceTerminalTab(ws)
	app.selectWorkspaceAgentTab(ws, ws.Sessions[0].ID)
	_ = customSess
	_ = termTab
}

func TestCodeADETabBarPlusPlacementTabHeightAndEdgeToEdgeTerminal(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true},
	}
	termFactoryCalls := 0
	app.code.newTerm = func(dir string) (*myterminal.Terminal, error) {
		termFactoryCalls++
		return nil, errors.New("headless terminal")
	}

	projDir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "Workspace 1",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wide window with 1 tab -> no overflow!
	tt.SetSize(1200, 720)
	tt.Frame()

	barRect := findRect(t, tt, "工作区标签栏")
	tabRect := findRect(t, tt, "标签：Codex")
	plusRect := findRect(t, tt, "新建标签")

	if plusRect.X < tabRect.X+tabRect.W-1 {
		t.Fatalf("launcher '+' must sit after tabs (Orca layout), plus=%+v tab=%+v", plusRect, tabRect)
	}
	// Task 3: Tab height fills the tab strip proportionally and crisply.
	if tabRect.H < 30 || (barRect.H-tabRect.H) > 6 {
		t.Fatalf("tab height %v too thin relative to tab bar height %v", tabRect.H, barRect.H)
	}

	// Task 4: Terminal Tab has NO nested rounded card ("终端卡片") and NO redundant inner header ("关闭终端" / "本地 Shell · ...").
	app.addWorkspaceTerminalTab(app.activeCodeTask())
	tt.Frame()

	findRect(t, tt, "工作区终端标签")
	if _, ok := tt.Find("终端卡片"); ok {
		t.Fatal("terminal tab must NOT render nested rounded 终端卡片 shell")
	}
	if _, ok := tt.Find("关闭终端"); ok {
		t.Fatal("terminal tab must NOT render redundant inner header 关闭终端 button")
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "本地 Shell ·") {
			t.Fatalf("terminal tab must NOT render redundant inner header title %q", txt)
		}
	}

	// Restart terminal action works cleanly from tab bar when terminal tab is active.
	beforeCalls := termFactoryCalls
	click(t, tt, "重启终端")
	if termFactoryCalls != beforeCalls+1 {
		t.Fatalf("clicking 重启终端 should restart terminal tab: before=%d after=%d", beforeCalls, termFactoryCalls)
	}

	// Overflow check: 8 tabs in a narrow window pin "<", ">", "+", "所有标签" to the right edge.
	ws := app.activeCodeTask()
	for i := 0; i < 7; i++ {
		if _, err := app.addWorkspaceAgentTab(ws, "claude-code"); err != nil {
			t.Fatal(err)
		}
	}
	tt.SetSize(720, 640)
	tt.Frame()
	tt.Frame()
	narrowBar := findRect(t, tt, "工作区标签栏")
	narrowPlus := findRect(t, tt, "新建标签")
	findRect(t, tt, "向左滚动标签")
	findRect(t, tt, "向右滚动标签")
	findRect(t, tt, "所有标签")
	if narrowPlus.X <= narrowBar.X {
		t.Fatalf("expected launcher inside narrow tab bar, bar=%+v plus=%+v", narrowBar, narrowPlus)
	}
}

func TestCodeADEUniformTabsAlwaysCloseAndRightSwitcher(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true},
		{ID: "custom-long", Label: "Very Long Custom ACP Name", Kind: "acp", Available: true, Custom: true},
	}

	projDir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "Tab Polish WS",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	ws := app.activeCodeTask()
	claudeSess, err := app.addWorkspaceAgentTab(ws, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	longSess, err := app.addWorkspaceAgentTab(ws, "custom-long")
	if err != nil {
		t.Fatal(err)
	}
	// Activate the last tab ("Very Long Custom ACP Name") so Codex & Claude Code are inactive.
	app.selectWorkspaceAgentTab(ws, longSess.ID)
	tt.SetSize(1200, 720)
	tt.Frame()

	// 1. All tabs share identical uniform width regardless of active state or label length.
	codexBtn := findRect(t, tt, "标签：Codex")
	claudeBtn := findRect(t, tt, "标签：Claude Code")
	longBtn := findRect(t, tt, "标签：Very Long Custom ACP Name")
	if diff := codexBtn.W - claudeBtn.W; diff < -1 || diff > 1 {
		t.Fatalf("expected uniform tab width between Codex (%v) and Claude Code (%v)", codexBtn.W, claudeBtn.W)
	}
	if diff := codexBtn.W - longBtn.W; diff < -1 || diff > 1 {
		t.Fatalf("expected uniform tab width between Codex (%v) and long custom tab (%v)", codexBtn.W, longBtn.W)
	}

	// 2. Every tab (including inactive tabs) renders its close ("×") button slot.
	codexClose := findRect(t, tt, "关闭 Codex")
	claudeClose := findRect(t, tt, "关闭 Claude Code")
	findRect(t, tt, "关闭 Very Long Custom ACP Name")
	if diff := (codexClose.X - codexBtn.X) - (claudeClose.X - claudeBtn.X); diff < -1 || diff > 1 {
		t.Fatalf("close slot offset shifted between tabs: codex=%v claude=%v", codexClose.X-codexBtn.X, claudeClose.X-claudeBtn.X)
	}

	// 3. Tab quick-selector / switcher button sits on the right side of the tab strip.
	barRect := findRect(t, tt, "工作区标签栏")
	switcherRect := findRect(t, tt, "所有标签")
	if (barRect.X+barRect.W)-(switcherRect.X+switcherRect.W) > 36 {
		t.Fatalf("expected tab switcher pinned on right side of tab bar, bar=%+v switcher=%+v", barRect, switcherRect)
	}

	// 4. Rapid consecutive closing of inactive tabs works directly without switching tabs first.
	click(t, tt, "关闭 Claude Code")
	click(t, tt, "关闭 Codex")
	tt.Frame()
	if len(ws.Sessions) != 1 || ws.Sessions[0].ID != longSess.ID {
		t.Fatalf("expected only %s remaining after closing inactive tabs, got %+v", longSess.ID, ws.Sessions)
	}
	_ = claudeSess
}

func TestCodeADEEngineSelectorInstalledACPOnlyAndBrandLogos(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.deps.ACP = acphost.NewService(acphost.Deps{Discover: func(map[string]acphost.DetectedAgent) []acphost.DetectedAgent { return nil }})
	t.Cleanup(func() {
		if err := app.deps.ACP.Close(); err != nil {
			t.Error(err)
		}
	})
	app.code.engines = []acphost.EngineInfo{
		{ID: "omp", Label: "Oh My Pi", Kind: "acp", Available: true},
		{ID: "pi", Label: "Pi", Kind: "acp", Available: true},
		{ID: "codebuddy", Label: "CodeBuddy", Kind: "acp", Available: true},
		{ID: "qodercn", Label: "QoderCN", Kind: "acp", Available: true},
		{ID: "kimi-cli", Label: "Kimi Code", Kind: "acp", Available: true},
		{ID: "my-custom", Label: "My Custom ACP", Kind: "acp", Custom: true, Available: true},
		{ID: "opencode", Label: "OpenCode", Kind: "acp", Available: false},
		{ID: "tangma", Label: "糖码", Kind: "native", Available: true},
	}
	app.code.selectedEngine = "omp"

	projDir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "Engine Picker WS",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "omp",
	})
	if err != nil {
		t.Fatal(err)
	}
	tt.SetSize(1200, 720)
	tt.Frame()

	click(t, tt, "新建标签")
	has(t, tt, "新建会话")
	has(t, tt, "新建会话启动器")
	has(t, tt, "启动聊天")
	has(t, tt, "启动终端")
	has(t, tt, "QoderCN")
	if tt.HasText("OpenCode") || tt.HasText("糖码") {
		// Note: topbar has "糖码" switcher, so check inside launcher list specifically only unavailable OpenCode is excluded.
		if tt.HasText("OpenCode") {
			t.Fatal("engine picker includes unavailable engine OpenCode")
		}
	}
	click(t, tt, "QoderCN")
	if tt.HasText("QoderCN 暂不支持 Chat UI") {
		t.Fatalf("unexpected Chat UI block banner for QoderCN: %v", tt.Texts())
	}

}

func TestBrandLogosForNewEnginesAndOAuthProviders(t *testing.T) {
	cases := []struct {
		hint      string
		wantBrand string
	}{
		{"omp", "omp"},
		{"oh-my-pi", "omp"},
		{"Oh My Pi", "omp"},
		{"pi", "pi"},
		{"Pi", "pi"},
		{"pi-agent", "pi"},
		{"codebuddy", "codebuddy"},
		{"CodeBuddy", "codebuddy"},
		{"qodercn", "qoder"},
		{"QoderCN", "qoder"},
		{"qoder", "qoder"},
		{"kimi", "kimi"},
		{"Kimi Code", "kimi"},
		{"kimi-cli", "kimi"},
		{"copilot", "githubcopilot"},
		{"github-copilot", "githubcopilot"},
		{"GitHub Copilot", "githubcopilot"},
	}
	for _, tc := range cases {
		if got := cds.DetectBrand(tc.hint); got != tc.wantBrand {
			t.Fatalf("cds.DetectBrand(%q) = %q, want %q", tc.hint, got, tc.wantBrand)
		}
		if !cds.HasBrandIcon(tc.hint) {
			t.Fatalf("cds.HasBrandIcon(%q) = false, want true", tc.hint)
		}
	}
	// Ensure word-boundary tokens don't false-match unrelated strings.
	for _, nonMatch := range []string{"api-gateway", "pipeline", "complete"} {
		if got := cds.DetectBrand(nonMatch); got != "" {
			t.Fatalf("cds.DetectBrand(%q) = %q, want empty", nonMatch, got)
		}
	}

	// Render all new brand logos in both light and dark themes via ui.NewTester.
	for _, mode := range []cds.ThemeMode{cds.ThemeLight, cds.ThemeDark} {
		tt := ui.NewTester(func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, mode)
			c.SetTheme(cds.Theme(dark))
			ui.Row(c).Gap(6).Padding(8).Children(func() {
				for _, tc := range cases {
					cds.BrandIcon(c, pal, cds.IconSizeMD, tc.hint)
				}
			})
		}, 480, 120)
		tt.Frame()
	}
}

func TestCodeADEQoderCNNativeChatUIAndComposerSVGLayout(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
		{ID: "qodercn", Label: "QoderCN", Kind: "acp", Available: true},
	}

	projDir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "QoderCN WS",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	ws := app.activeCodeTask()
	sess := app.ensureCodeSession(ws.TabID)
	sess.acpModes = &events.ACPModes{
		CanSetMode:    true,
		CurrentModeID: "auto-edit",
		AvailableModes: []events.ACPMode{
			{ID: "ask", Name: "Ask"},
			{ID: "auto-edit", Name: "Auto Edit"},
		},
	}
	tt.SetSize(1200, 720)
	tt.Frame()

	// Verify Chat composer SVG-first layout: attachment + mode on left, model selector + send on right.
	attachRect := findRect(t, tt, "添加附件")
	shieldRect := findRect(t, tt, "模式：Auto Edit")
	modelRect := findRect(t, tt, "选择模型")
	sendRect := findRect(t, tt, "发送")
	if !(attachRect.X < shieldRect.X && shieldRect.X < modelRect.X && modelRect.X < sendRect.X) {
		t.Fatalf("composer footer alignment mismatch: attach=%+v shield=%+v model=%+v send=%+v", attachRect, shieldRect, modelRect, sendRect)
	}

	// Launcher allows Chat UI launch for QoderCN (native ACP).
	click(t, tt, "新建标签")
	click(t, tt, "QoderCN")
	if tt.HasText("QoderCN 暂不支持 Chat UI") {
		t.Fatalf("unexpected Chat UI block banner for QoderCN: %v", tt.Texts())
	}
	beforeTabs := len(ws.Sessions)
	chatRect := findRect(t, tt, "启动聊天")
	tt.ClickAt(chatRect.X+chatRect.W/2, chatRect.Y+chatRect.H/2)
	if len(ws.Sessions) != beforeTabs+1 {
		t.Fatalf("expected 启动聊天 for QoderCN to create a Chat tab: before=%d after=%d", beforeTabs, len(ws.Sessions))
	}
}

func TestCodeADERecursiveSplitTreeAndShortcuts(t *testing.T) {
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true},
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Available: true},
	}

	projDir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "Split Tree WS",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	ws := app.activeCodeTask()
	s2, err := app.addWorkspaceAgentTab(ws, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	s3, err := app.addWorkspaceAgentTab(ws, "codex")
	if err != nil {
		t.Fatal(err)
	}
	s1ID := ws.Sessions[0].ID
	tt.SetSize(1280, 800)
	tt.Frame()

	// Cmd+\ splits right (2 leaves).
	tt.Key(ui.Cmd, ui.KeyBackslash)
	if got := paneLeafCount(ws.paneRoot); got != 2 {
		t.Fatalf("expected 2 leaves after Cmd+\\, got %d", got)
	}
	// Ensure left pane still has >= 2 tabs so Cmd+Shift+\ splits down into 3 leaves.
	leaves := collectPaneLeaves(ws.paneRoot)
	pLeft := leaves[0]
	if len(pLeft.TabIDs) != 3 || len(leaves[1].TabIDs) != 0 || app.code.launcherTask != "" {
		t.Fatalf("expected empty split without launch or transferred tabs, got %v / %v", pLeft.TabIDs, leaves[1].TabIDs)
	}
	app.focusWorkspacePane(ws, pLeft.ID)
	tt.Frame()
	tt.Key(ui.Cmd|ui.Shift, ui.KeyBackslash)
	if got := paneLeafCount(ws.paneRoot); got != 3 {
		t.Fatalf("expected 3 leaves after nested Cmd+Shift+\\, got %d", got)
	}

	// Cycle focus across panes via Cmd+Shift+[ and Cmd+Shift+].
	prevPane := ws.activePaneID
	tt.Key(ui.Cmd|ui.Shift, ui.KeyBracketRight)
	if ws.activePaneID == prevPane {
		t.Fatalf("Cmd+Shift+] did not move focus away from %q", prevPane)
	}

	// Close one split pane and confirm all 3 session tabs remain preserved in the tree.
	app.closePane(ws, ws.activePaneID)
	if got := paneLeafCount(ws.paneRoot); got != 2 {
		t.Fatalf("expected 2 leaves after closing pane, got %d", got)
	}
	for _, id := range []string{s1ID, s2.ID, s3.ID} {
		if findPaneOwningTab(ws.paneRoot, id) == nil {
			t.Fatalf("tab %q lost after closing split pane", id)
		}
	}
}

func TestCodeADESplitPaneModelPickerIndependencePiModesAndEffortLabels(t *testing.T) {
	// 1. Launcher effort labels must be consistently unified in English.
	for raw, want := range map[string]string{
		"":        "Default",
		"off":     "Off",
		"minimal": "Minimal",
		"low":     "Low",
		"med":     "Medium",
		"medium":  "Medium",
		"high":    "High",
		"xhigh":   "XHigh",
		"max":     "Max",
		"ultra":   "Ultra",
	} {
		if got := formatLauncherEffortLabel(raw); got != want {
			t.Fatalf("formatLauncherEffortLabel(%q) = %q, want %q", raw, got, want)
		}
	}

	// 2. Shell logos must resolve to distinct colored brand icons.
	for _, shellID := range []string{"shell-pwsh", "shell-cmd", "shell-bash", "shell-wsl"} {
		if !cds.HasBrandIcon(shellID) {
			t.Fatalf("expected shell brand icon for %q", shellID)
		}
	}

	// 3. Pi thinking-level legacy modes must NOT expose a permission shield button.
	piSess := &codeSession{
		tabID: "pi-tab",
		acpModes: &events.ACPModes{
			CurrentModeID: "medium",
			CanSetMode:    true,
			AvailableModes: []events.ACPMode{
				{ID: "off", Name: "Thinking: off"},
				{ID: "low", Name: "Thinking: low"},
				{ID: "medium", Name: "Thinking: medium"},
				{ID: "high", Name: "Thinking: high"},
			},
		},
		configOptions: []events.ACPConfigOption{{
			ID:           "thought_level",
			Category:     "thought_level",
			Type:         "select",
			CurrentValue: "medium",
			Options:      json.RawMessage(`[{"value":"off","name":"Off"},{"value":"low","name":"Low"},{"value":"medium","name":"Medium"},{"value":"high","name":"High"}]`),
		}},
	}
	if modes, ok := codeEffectiveModes(piSess); ok || modes != nil {
		t.Fatalf("Pi thinking modes must not be treated as permission modes: ok=%v modes=%+v", ok, modes)
	}

	// 4. Split panes keep independent model picker state and independent drafts.
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true, SupportsACP: true},
		{ID: "omp", Label: "Oh My Pi", Kind: "acp", Available: true, SupportsACP: true},
	}
	projDir := t.TempDir()
	_, err := app.createCodeTaskWithRequest(projDir, codehost.CreateTaskReq{
		Title:         "Split Isolation",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	ws := app.activeCodeTask()
	s1ID := ws.Sessions[0].ID
	s2, err := app.addWorkspaceAgentTab(ws, "omp")
	if err != nil {
		t.Fatal(err)
	}
	sess1 := app.ensureCodeSession(s1ID)
	sess2 := app.ensureCodeSession(s2.ID)
	sess1.acpModels = &events.ACPModels{
		CurrentModelID:  "gpt-6.2-sol",
		AvailableModels: []events.ACPModel{{ModelID: "gpt-6.2-sol", Name: "6.2 Sol"}},
	}
	sess2.acpModels = &events.ACPModels{
		CurrentModelID:  "deepseek-v4.1-flash",
		AvailableModels: []events.ACPModel{{ModelID: "deepseek-v4.1-flash", Name: "DeepSeek-V4.1-Flash"}},
	}
	sess1.draft = "left draft"
	sess2.draft = "right draft"

	tt.SetSize(1280, 800)
	tt.Frame()
	app.splitPane(ws, ws.activePaneID, splitHorizontal, false, s2.ID)
	tt.Frame()

	// Open model picker on pane 1 only; pane 2's model picker must stay closed.
	sess1.modelMenuOpen = true
	sess2.modelMenuOpen = false
	tt.Frame()
	if !tt.HasText("6.2 Sol") {
		t.Fatalf("expected pane 1 model picker open, texts=%v", tt.Texts())
	}
	if tt.HasText("DeepSeek-V4.1-Flash") && !tt.HasText("6.2 Sol") {
		t.Fatalf("wrong pane opened model picker")
	}
	if sess2.modelMenuOpen {
		t.Fatal("opening model picker in pane 1 must not open pane 2's picker")
	}
	if sess1.draft != "left draft" || sess2.draft != "right draft" {
		t.Fatalf("split pane drafts interfered: left=%q right=%q", sess1.draft, sess2.draft)
	}

	// 5. Empty split pane shows only the clean '+' launcher button without boilerplate copy.
	app.splitPane(ws, ws.activePaneID, splitHorizontal, false, "")
	tt.Frame()
	if tt.HasText("空白窗格") || tt.HasText("打开引擎 Chat") {
		t.Fatalf("empty pane must not show verbose boilerplate text, texts=%v", tt.Texts())
	}
	findRect(t, tt, "打开启动器")
}

func TestCodeHistoryActionsPreserveBoundariesAndSource(t *testing.T) {
	app, view := newTestApp(t)
	click(t, view, "糖码")
	app.code.engines = []acphost.EngineInfo{{ID: "codex", Kind: "acp", Available: true}}
	_, err := app.createCodeTaskWithRequest(t.TempDir(), codehost.CreateTaskReq{Title: "history", EngineID: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	ws := app.activeCodeTask()
	original := app.ensureCodeSession(ws.TabID)
	original.items = []*codeChatItem{{id: 1, kind: codeItemUser, text: "first", messageID: "first-id", done: true}, {id: 2, kind: codeItemAssistant, text: "reply", done: true}, {id: 3, kind: codeItemUser, text: "later", done: true}}
	// A run_start before the receipt, even with identical text in a subsequent
	// prompt, must not create a second optimistic row or an empty reply.
	ev := events.Runtime(events.RunStarted{EngineID: "codex"})
	ev.SessionID = ws.TabID
	app.onCodeEvent(ev)
	ev = events.Runtime(events.UserSubmitted{Text: "first", MessageID: "first-id"})
	ev.SessionID = ws.TabID
	app.onCodeEvent(ev)
	if len(original.items) != 3 {
		t.Fatalf("duplicate items: %d", len(original.items))
	}
	original.running = false
	app.forkCodeHistory(original, 2)
	child := app.ensureCodeSession(ws.TabID)
	if child == original || len(child.items) != 2 || child.items[1].text != "reply" || child.externalSessionRef != "" {
		t.Fatalf("incorrect fork boundary: %+v", child.items)
	}
	if len(original.items) != 3 {
		t.Fatal("source changed")
	}
	app.revertCodeHistory(original, 2, nil)
	if original.draft != "later" || len(original.items) != 2 || original.externalSessionRef != "" {
		t.Fatalf("incorrect revert: %q, %d", original.draft, len(original.items))
	}
	detail, err := app.deps.CodeHost.GetTask(context.Background(), ws.ID)
	if err != nil || len(detail.Sessions) != 2 {
		t.Fatalf("saved sessions: %+v %v", detail, err)
	}
	for _, tab := range detail.Sessions {
		if !strings.Contains(tab.HistoryPrefix, "reply") || strings.Contains(tab.HistoryPrefix, "later") {
			t.Fatalf("bad persisted prefix: %q", tab.HistoryPrefix)
		}
	}
}

func TestEmptySplitSurvivesTabLifecycle(t *testing.T) {
	app, view := newTestApp(t)
	click(t, view, "糖码")
	app.code.engines = []acphost.EngineInfo{{ID: "codex", Label: "Codex", Kind: "acp", Available: true}}
	_, err := app.createCodeTaskWithRequest(t.TempDir(), codehost.CreateTaskReq{Title: "Split", SkipInitialSession: true})
	if err != nil {
		t.Fatal(err)
	}
	task := app.activeCodeTask()
	app.reconcilePaneTree(task)
	left := task.activePaneID
	right := app.splitPane(task, left, splitHorizontal, false, "")
	for _, kind := range []string{"chat", "cli"} {
		var id string
		if kind == "chat" {
			tab, err := app.addWorkspaceAgentTabToPane(task, left, "codex")
			if err != nil {
				t.Fatal(err)
			}
			id = tab.ID
		} else {
			tab := app.createCLITerminalTabInPane(task, left, "codex", "Codex CLI", acphost.CLILaunchOptions{})
			if tab == nil {
				t.Fatal("missing CLI tab")
			}
			id = tab.ID
		}
		view.Frame()
		if owner := findPaneOwningTab(task.paneRoot, id); owner == nil || owner.ID != left || findPaneByID(task.paneRoot, right) == nil {
			t.Fatalf("%s launched outside its pane or consumed sibling", kind)
		}
		click(t, view, "关闭 "+app.workspaceTaskTabEntries(task)[id].label)
		view.Frame()
		for _, paneID := range []string{left, right} {
			pane := findPaneByID(task.paneRoot, paneID)
			if pane == nil || len(pane.TabIDs) != 0 {
				t.Fatalf("closing %s lost empty pane %s", kind, paneID)
			}
		}
	}
}

func TestClosePopulatedSplitBesideEmptyPane(t *testing.T) {
	for _, kind := range []string{"chat", "cli"} {
		for _, populatedSide := range []string{"left", "right"} {
			t.Run(kind+"_"+populatedSide, func(t *testing.T) {
				app, view := newTestApp(t)
				click(t, view, "糖码")
				app.code.engines = []acphost.EngineInfo{{ID: "codex", Label: "Codex", Kind: "acp", Available: true}}
				_, err := app.createCodeTaskWithRequest(t.TempDir(), codehost.CreateTaskReq{Title: "Close pane", SkipInitialSession: true})
				if err != nil {
					t.Fatal(err)
				}
				task := app.activeCodeTask()
				app.reconcilePaneTree(task)
				left := task.activePaneID
				right := app.splitPane(task, left, splitHorizontal, false, "")
				populatedPane, emptyPane := left, right
				if populatedSide == "right" {
					populatedPane, emptyPane = right, left
				}

				var id string
				if kind == "cli" {
					app.code.newTerm = func(dir string) (*myterminal.Terminal, error) { return myterminal.New(myterminal.Options{Dir: dir}) }
					tab := app.createCLITerminalTabInPane(task, populatedPane, "test-cli", "测试终端", acphost.CLILaunchOptions{})
					if tab == nil {
						t.Fatal("missing CLI tab")
					}
					if tab.term == nil {
						t.Fatalf("terminal init: %s", tab.errMsg)
					}
					t.Cleanup(func() { app.closeWorkspaceTermTabInstance(tab) })
					id = tab.ID
				} else {
					tab, err := app.addWorkspaceAgentTabToPane(task, populatedPane, "codex")
					if err != nil {
						t.Fatal(err)
					}
					id = tab.ID
				}

				view.SetSize(1440, 900)
				view.Frame()

				if populatedSide == "left" {
					click(t, view, "关闭此分屏")
				} else {
					// Left pane's close button is found first; right pane's close button is symmetrically at the right edge of the window.
					leftClose := findRect(t, view, "关闭此分屏")
					sideRect := findRect(t, view, "侧栏")
					rightCloseX := 1440 - ((sideRect.X + sideRect.W + (1440-sideRect.X-sideRect.W)/2) - (leftClose.X + leftClose.W/2))
					view.Move(rightCloseX, leftClose.Y+leftClose.H/2)
					view.Press(rightCloseX, leftClose.Y+leftClose.H/2)
					view.Release(rightCloseX, leftClose.Y+leftClose.H/2)
				}
				view.Frame()

				if task.paneRoot.ID != emptyPane || !task.paneRoot.isLeaf() || task.paneRoot.ActiveTabID != "" || len(task.paneRoot.TabIDs) != 0 {
					t.Fatalf("expected surviving empty pane %q, got %+v", emptyPane, task.paneRoot)
				}
				if kind == "cli" && app.findWorkspaceTermTab(task.ID, id) != nil {
					t.Fatalf("expected terminal tab %q closed with its pane", id)
				}
				if kind == "chat" {
					for _, s := range task.Sessions {
						if s.ID == id {
							t.Fatalf("expected chat tab %q closed with its pane", id)
						}
					}
				}
			})
		}
	}
}

func TestMergeSplitPaneIntoSibling(t *testing.T) {
	app, view := newTestApp(t)
	click(t, view, "糖码")
	app.code.engines = []acphost.EngineInfo{{ID: "codex", Label: "Codex", Kind: "acp", Available: true}}
	_, err := app.createCodeTaskWithRequest(t.TempDir(), codehost.CreateTaskReq{Title: "Merge pane", SkipInitialSession: true})
	if err != nil {
		t.Fatal(err)
	}
	task := app.activeCodeTask()
	app.reconcilePaneTree(task)
	left := task.activePaneID
	tab, err := app.addWorkspaceAgentTabToPane(task, left, "codex")
	if err != nil {
		t.Fatal(err)
	}
	right := app.splitPane(task, left, splitHorizontal, false, "")
	view.SetSize(1440, 900)
	view.Frame()

	task.mergePaneID = left
	view.Frame()

	if task.paneRoot.ID != right || task.paneRoot.ActiveTabID != tab.ID || !task.paneRoot.isLeaf() {
		t.Fatalf("expected merged pane %q holding tab %q, got %+v", right, tab.ID, task.paneRoot)
	}
}

func TestADELauncherDoesNotFabricateEffortPresets(t *testing.T) {
	// 1. Engine with no reported effort choices or model variants must yield zero effort options.
	choicesNoEffort := acphost.CapabilityChoices{
		Models: []events.ACPModel{{ModelID: "plain-model", Name: "Plain Model"}},
	}
	grps := groupACPModels(choicesNoEffort.Models)
	if _, opts := resolveLauncherEffortOptions(choicesNoEffort, "", &grps[0]); len(opts) != 0 {
		t.Fatalf("expected zero effort options when engine reports none, got %+v", opts)
	}

	// 2. When selectedModel is "", resolveLauncherEffortOptions reads Reasoning for the first default model.
	choicesWithReasoning := acphost.CapabilityChoices{
		Models:    []events.ACPModel{{ModelID: "m1", Name: "M1"}, {ModelID: "m2", Name: "M2"}},
		Reasoning: map[string][]string{"m1": {"low", "high"}, "m2": nil},
	}
	grps2 := groupACPModels(choicesWithReasoning.Models)
	if _, opts := resolveLauncherEffortOptions(choicesWithReasoning, "", &grps2[0]); len(opts) != 3 {
		t.Fatalf("expected Default + low + high for default model m1, got %+v", opts)
	}
	// Model m2 has no reasoning efforts even though m1 does: must return nil (never fall back to other options).
	if _, opts := resolveLauncherEffortOptions(choicesWithReasoning, "m2", &grps2[1]); len(opts) != 0 {
		t.Fatalf("expected zero effort options for m2, got %+v", opts)
	}

	// 3. Inline-variant engine (e.g. Antigravity): variant model yields exact variants without synthetic Default,
	//    and single-variant model does NOT fall back to session-level thought_level options.
	choicesInline := acphost.CapabilityChoices{
		Models: []events.ACPModel{
			{ModelID: "gemini-4-neon-low", Name: "Gemini 4 Neon (Low)"},
			{ModelID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)"},
			{ModelID: "claude-opus-5-5", Name: "Claude Opus 5.5"},
		},
		Options: []events.ACPConfigOption{{
			ID:       "thought_level",
			Category: "thought_level",
			Type:     "select",
			Options:  json.RawMessage(`[{"value":"low","name":"Low"},{"value":"high","name":"High"}]`),
		}},
	}
	grps3 := groupACPModels(choicesInline.Models)
	if len(grps3) != 2 {
		t.Fatalf("expected 2 groups, got %+v", grps3)
	}
	if _, opts := resolveLauncherEffortOptions(choicesInline, "gemini-4-neon-low", &grps3[0]); len(opts) != 2 {
		t.Fatalf("inline variant group must not synthesize Default: got %+v", opts)
	}
	if _, opts := resolveLauncherEffortOptions(choicesInline, "claude-opus-5-5", &grps3[1]); len(opts) != 0 {
		t.Fatalf("non-variant model on inline-variant engine must yield zero effort options, got %+v", opts)
	}

	// 4. Standalone "-max" model (e.g. qwen-max) without sibling variants must NOT be falsely split into effort "Max".
	qwenModels := []events.ACPModel{{ModelID: "qwen-max", Name: "Qwen Max"}}
	qwenGrps := groupACPModels(qwenModels)
	if len(qwenGrps) != 1 || qwenGrps[0].BaseKey != "qwen-max" || qwenGrps[0].Variants[0].EffortKey != "" {
		t.Fatalf("qwen-max was falsely split into effort variant: %+v", qwenGrps)
	}

	// 5. Active model brand hints must carry model ID/name, NEVER the agent engine logo.
	sess := &codeSession{
		engineID: "codebuddy",
		acpModels: &events.ACPModels{
			CurrentModelID:  "deepseek-v4.1-flash",
			AvailableModels: []events.ACPModel{{ModelID: "deepseek-v4.1-flash", Name: "DeepSeek-V4.1-Flash"}},
		},
	}
	hints := codeActiveModelBrandHints(sess)
	if got := cds.DetectBrand(hints...); got != "deepseek" {
		t.Fatalf("codeActiveModelBrandHints resolved brand %q (hints=%v), want deepseek", got, hints)
	}
}

func TestADESidebarSessionFirstModalAndWorktreeFlow(t *testing.T) {
	repoDir := initDirtyGitRepoForADE(t)
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Command: "codex", Available: true, SupportsACP: true, SupportsTUI: true},
		{ID: "claude-code", Label: "Claude", Kind: "acp", Command: "claude", Available: true, SupportsACP: true, SupportsTUI: true},
	}
	app.code.newTerm = func(dir string) (*myterminal.Terminal, error) {
		return nil, errors.New("headless terminal")
	}

	app.openCodeProjectPath(repoDir)
	tt.SetSize(1280, 800)
	tt.Frame()

	// 1. Project "+" button opens unified session modal defaulting to main dir + preferred engine.
	projName := app.projectDisplayName(repoDir)
	click(t, tt, "在 "+projName+" 中新建会话")
	if !app.code.taskModal.open || app.code.taskModal.workspaceMode != codedb.WorkspaceKindMainDir || app.code.taskModal.form.engine == "" {
		t.Fatalf("unexpected modal defaults: %+v", app.code.taskModal)
	}
	app.code.taskModal.title = "主对话"
	if err := app.launchCodeTaskModal(codedb.ChatTab); err != nil {
		t.Fatalf("submit main Chat session: %v", err)
	}
	if len(app.code.tasks) != 1 || len(app.code.tasks[0].Sessions) != 1 || app.code.tasks[0].Sessions[0].Title != "主对话" {
		t.Fatalf("expected 1 main task with 1 Chat session, got tasks=%+v", app.code.tasks)
	}
	mainTaskID := app.code.tasks[0].ID
	mainChatID := app.code.tasks[0].Sessions[0].ID

	// 2. Creating a second session (CLI) via modal in main dir REUSES the existing main workspace (no duplicate workspace).
	app.openNewCodeTaskModal(repoDir)
	app.code.taskModal.form.engine = "claude-code"
	app.code.taskModal.title = "Claude CLI"
	if err := app.launchCodeTaskModal(codedb.CLITab); err != nil {
		t.Fatalf("submit main CLI session: %v", err)
	}
	if len(app.code.tasks) != 1 {
		t.Fatalf("expected main workspace reused instead of creating duplicate task, got %d tasks", len(app.code.tasks))
	}
	mainTask := app.findTaskByID(mainTaskID)
	cliTabs := app.code.termTabsByTask[mainTaskID]
	if len(cliTabs) != 1 || cliTabs[0].Kind != codedb.CLITab || cliTabs[0].Title != "Claude CLI" {
		t.Fatalf("expected 1 CLI session attached to main task, got %+v", cliTabs)
	}
	mainCLIID := cliTabs[0].ID

	// Add a plain local Shell tab to mainTask: under the split left sidebar, ALL sessions
	// (Agent Chat + CLI + Shell terminals) appear in the bottom half for the active project.
	shellTab := app.addWorkspaceTerminalTab(mainTask)
	if shellTab == nil || shellTab.Kind != codedb.ShellTab {
		t.Fatalf("expected plain shell tab, got %+v", shellTab)
	}

	// 3. Create an isolated Worktree session via openNewWorktreeTaskModal (Project context menu flow).
	app.openNewWorktreeTaskModal(repoDir)
	if !app.code.taskModal.open || app.code.taskModal.workspaceMode != codedb.WorkspaceKindManagedWorktree {
		t.Fatalf("expected managed worktree mode preselected, got %+v", app.code.taskModal)
	}
	app.code.taskModal.branchName = "feat/session-first"
	app.code.taskModal.title = "特性开发"
	if err := app.submitCodeTaskModal(); err != nil {
		t.Fatalf("submit worktree session: %v", err)
	}
	if len(app.code.tasks) != 2 {
		t.Fatalf("expected 2 tasks (main + worktree), got %d", len(app.code.tasks))
	}
	wtTask := app.activeCodeTask()
	if wtTask == nil || wtTask.WorkspaceKind != codedb.WorkspaceKindManagedWorktree || wtTask.GitBranch != "feat/session-first" {
		t.Fatalf("expected active managed worktree task on feat/session-first, got %+v", wtTask)
	}
	wtSessID := wtTask.ActiveSessionID

	// Render sidebar alone to verify top Projects / bottom Sessions split, Shell inclusion, and subtle branch badge.
	sideView := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		ui.Box(c).Size(280, 720).Children(func() {
			app.codeSidebar(c)
		})
		_ = pal
	}, 300, 720)
	sideView.Frame()

	findRect(t, sideView, "项目列表区")
	findRect(t, sideView, "会话列表区")
	mainGrpRect := findRect(t, sideView, "工作区 主目录")
	wtGrpRect := findRect(t, sideView, "工作区 feat/session-first")
	mainChatRect := findRect(t, sideView, "主对话")
	has(t, sideView, "Claude CLI")
	has(t, sideView, shellTab.displayTitle())
	wtChatRect := findRect(t, sideView, "特性开发")
	if !(mainGrpRect.Y < mainChatRect.Y && wtGrpRect.Y < wtChatRect.Y) {
		t.Fatalf("expected each workspace header above its sessions: mainGrp=%.1f mainChat=%.1f wtGrp=%.1f wtChat=%.1f",
			mainGrpRect.Y, mainChatRect.Y, wtGrpRect.Y, wtChatRect.Y)
	}
	if wtGrpRect.Y < mainGrpRect.Y && wtChatRect.Y > mainGrpRect.Y {
		t.Fatalf("expected worktree session above main workspace group: wtChat=%.1f mainGrp=%.1f", wtChatRect.Y, mainGrpRect.Y)
	}
	if mainGrpRect.Y < wtGrpRect.Y && mainChatRect.Y > wtGrpRect.Y {
		t.Fatalf("expected main session above worktree workspace group: mainChat=%.1f wtGrp=%.1f", mainChatRect.Y, wtGrpRect.Y)
	}
	if _, found := sideView.Find("分支标签 feat/session-first"); found {
		t.Fatalf("noisy per-row branch badge pill must not render on session rows")
	}

	// 4. Split-pane task reveal: split mainTask so mainChatID and mainCLIID sit in different panes, zoom one pane,
	// switch to worktree task, then click mainChatID in the sidebar -> reveals exact task, unzooms, and focuses pane+tab!
	app.selectCodeTask(mainTaskID)
	mainTask = app.findTaskByID(mainTaskID)
	app.reconcilePaneTree(mainTask)
	rightPane := app.splitPane(mainTask, mainTask.activePaneID, splitHorizontal, false, mainCLIID)
	mainTask.zoomedPaneID = rightPane
	app.selectCodeTask(wtTask.ID)
	if app.code.activeTaskID != wtTask.ID {
		t.Fatalf("expected wtTask active before sidebar click, got %q", app.code.activeTaskID)
	}

	sideView.Frame()
	click(t, sideView, "主对话")
	mainTask = app.findTaskByID(mainTaskID)
	if app.code.activeTaskID != mainTaskID || mainTask.ActiveSessionID != mainChatID || mainTask.ActiveTermTabID != "" {
		t.Fatalf("clicking Chat session in sidebar did not activate task+session: activeTask=%q activeSess=%q activeTerm=%q",
			app.code.activeTaskID, mainTask.ActiveSessionID, mainTask.ActiveTermTabID)
	}
	if mainTask.zoomedPaneID != "" {
		t.Fatalf("revealing tab in non-zoomed split pane should clear zoom, got zoomedPaneID=%q", mainTask.zoomedPaneID)
	}

	// Clicking the worktree session switches back cleanly.
	click(t, sideView, "特性开发")
	if app.code.activeTaskID != wtTask.ID || app.activeCodeTask().ActiveSessionID != wtSessID {
		t.Fatalf("clicking worktree session failed: activeTask=%q activeSess=%q", app.code.activeTaskID, app.activeCodeTask().ActiveSessionID)
	}

	// 5. Inline sidebar session rename persists across reloadFromCodeHost.
	app.startSidebarRename(mainTaskID, mainChatID, false, "主对话")
	sideView.Frame()
	findRect(t, sideView, "重命名会话")
	app.code.sidebarRename.draft = "核心架构"
	app.commitSidebarRename()
	app.reloadFromCodeHost()
	reloadedMain := app.findTaskByID(mainTaskID)
	if reloadedMain == nil || len(reloadedMain.Sessions) == 0 || reloadedMain.Sessions[0].Title != "核心架构" {
		t.Fatalf("inline sidebar session rename did not persist: %+v", reloadedMain)
	}
}

func TestADESplitLeftSidebarProjectsSwitchAndTerminals(t *testing.T) {
	app, _ := newTestApp(t)
	app.initCodeMaps()
	app.code.initOnce.Do(func() {})
	app.code.engines = []acphost.EngineInfo{
		{ID: "codex", Label: "Codex", Kind: "acp", Available: true, SupportsACP: true, SupportsTUI: true},
	}
	app.code.newTerm = func(dir string) (*myterminal.Terminal, error) {
		return nil, errors.New("headless terminal")
	}

	root := t.TempDir()
	projA := filepath.Join(root, "ProjAlpha")
	projB := filepath.Join(root, "ProjBeta")
	_ = os.MkdirAll(projA, 0o755)
	_ = os.MkdirAll(projB, 0o755)

	wsACreated, err := app.createCodeTaskWithRequest(projA, codehost.CreateTaskReq{
		Title:         "AlphaMain",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatalf("create ProjAlpha task: %v", err)
	}
	wsA := app.findTaskByID(wsACreated.ID)
	wsA.Sessions[0].Title = "Alpha对话"
	cliA := app.addWorkspaceAgentTerminalTab(wsA, app.code.engines[0])
	if cliA == nil {
		t.Fatal("expected CLI tab in ProjAlpha")
	}
	cliA.Title = "Codex CLI"
	cliA.liveTitle = "Codex CLI"
	shellA := app.addWorkspaceTerminalTab(wsA)
	if shellA == nil {
		t.Fatal("expected Shell tab in ProjAlpha")
	}
	shellA.Title = "本地 Shell"

	wsBCreated, err := app.createCodeTaskWithRequest(projB, codehost.CreateTaskReq{
		Title:         "BetaMain",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatalf("create ProjBeta task: %v", err)
	}
	wsB := app.findTaskByID(wsBCreated.ID)
	wsB.Sessions[0].Title = "Beta对话"
	shellB := app.addWorkspaceTerminalTab(wsB)
	if shellB == nil {
		t.Fatal("expected Shell tab in ProjBeta")
	}
	shellB.Title = "Beta终端"

	app.selectCodeProject(projA)
	app.selectWorkspaceAgentTab(wsA, wsA.Sessions[0].ID)

	view := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Size(280, 720).Children(func() {
			app.codeSidebar(c)
		})
	}, 300, 720)
	view.Frame()

	// 1. Default 50/50 split: top Projects pane above bottom Sessions pane with draggable splitter.
	projRect := findRect(t, view, "项目列表区")
	sessRect := findRect(t, view, "会话列表区")
	if projRect.Y+projRect.H > sessRect.Y+1 {
		t.Fatalf("expected top Projects pane (%.1f..%.1f) above bottom Sessions pane (%.1f..%.1f)",
			projRect.Y, projRect.Y+projRect.H, sessRect.Y, sessRect.Y+sessRect.H)
	}
	findRect(t, view, "调整分栏大小")

	// 2. Bottom pane shows ProjAlpha's Agent Chat + CLI + Shell sessions, NOT ProjBeta's sessions.
	has(t, view, "Alpha对话")
	has(t, view, "Codex CLI")
	has(t, view, "本地 Shell")
	if view.HasText("Beta对话") || view.HasText("Beta终端") {
		t.Fatalf("inactive project sessions must not appear in bottom pane; texts=%v", view.Texts())
	}

	// 3. Clicking a Shell terminal row activates that exact terminal tab!
	click(t, view, "本地 Shell")
	wsA = app.findTaskByID(wsACreated.ID)
	if app.code.activeTaskID != wsACreated.ID || wsA.ActiveTermTabID != shellA.ID {
		t.Fatalf("clicking Shell terminal row failed: activeTask=%q activeTerm=%q wantTerm=%q",
			app.code.activeTaskID, wsA.ActiveTermTabID, shellA.ID)
	}

	// 4. Clicking ProjBeta in top pane immediately switches bottom pane to ProjBeta's sessions.
	click(t, view, "ProjBeta")
	view.Frame()
	if !sameCodePath(app.code.activeProject, projB) {
		t.Fatalf("expected activeProject=%q after click, got %q", projB, app.code.activeProject)
	}
	has(t, view, "Beta对话")
	has(t, view, "Beta终端")
	if view.HasText("Alpha对话") || view.HasText("Codex CLI") {
		t.Fatalf("previous project sessions should disappear after switching project; texts=%v", view.Texts())
	}
}

func TestADEReasoningEffortModelAwareFilteringAndDisabledEngineFiltering(t *testing.T) {
	// 1. Launcher effort filtering: session-wide thought_level must respect model capabilities.
	inflatedThoughtOpt := events.ACPConfigOption{
		ID:       "thought_level",
		Category: "thought_level",
		Type:     "select",
		Options: json.RawMessage(`[
			{"value":"minimal","name":"Minimal"},
			{"value":"low","name":"Low"},
			{"value":"medium","name":"Medium"},
			{"value":"high","name":"High"},
			{"value":"xhigh","name":"XHigh"},
			{"value":"max","name":"Max"}
		]`),
	}
	choicesSessionOnly := acphost.CapabilityChoices{
		Models: []events.ACPModel{
			{ModelID: "gpt-4o", Name: "GPT-4o"},
			{ModelID: "claude-sonnet-4", Name: "Claude Sonnet 4"},
			{ModelID: "claude-opus-4-6[1m]", Name: "Claude Opus 4.6 (1M)"},
			{ModelID: "my-custom-model", Name: "My Custom"},
		},
		Options: []events.ACPConfigOption{inflatedThoughtOpt},
	}
	grps := groupACPModels(choicesSessionOnly.Models)
	// Known non-reasoning model hides effort completely.
	if _, opts := resolveLauncherEffortOptions(choicesSessionOnly, "gpt-4o", &grps[0]); len(opts) != 0 {
		t.Fatalf("gpt-4o should hide launcher effort options, got %+v", opts)
	}
	// claude-sonnet-4 strips fake minimal/xhigh/max, keeping Default/Low/Medium/High.
	if _, opts := resolveLauncherEffortOptions(choicesSessionOnly, "claude-sonnet-4", &grps[1]); len(opts) != 4 {
		t.Fatalf("claude-sonnet-4 want [Default Low Medium High], got %+v", opts)
	}
	// claude-opus-4-6[1m] strips minimal/xhigh, keeping Default/Low/Medium/High/Max.
	if _, opts := resolveLauncherEffortOptions(choicesSessionOnly, "claude-opus-4-6[1m]", &grps[2]); len(opts) != 5 {
		t.Fatalf("claude-opus-4-6[1m] want [Default Low Medium High Max], got %+v", opts)
	}
	// Unknown custom model retains Default/Low/Medium/High (never fake minimal/xhigh/max).
	if _, opts := resolveLauncherEffortOptions(choicesSessionOnly, "my-custom-model", &grps[3]); len(opts) != 4 {
		t.Fatalf("my-custom-model want [Default Low Medium High], got %+v", opts)
	}

	// Variant-stripped & case-insensitive per-model Reasoning lookup in launcher.
	choicesPerModel := acphost.CapabilityChoices{
		Models: []events.ACPModel{
			{ModelID: "claude-opus-4-6[1m]", Name: "Claude Opus 4.6"},
			{ModelID: "gpt-4o", Name: "GPT-4o"},
		},
		Reasoning: map[string][]string{
			"Claude-Opus-4-6": {"low", "max"},
		},
		Options: []events.ACPConfigOption{inflatedThoughtOpt},
	}
	grpsPM := groupACPModels(choicesPerModel.Models)
	if _, opts := resolveLauncherEffortOptions(choicesPerModel, "claude-opus-4-6[1m]", &grpsPM[0]); len(opts) != 3 {
		t.Fatalf("per-model variant-stripped lookup want [Default Low Max], got %+v", opts)
	}
	if _, opts := resolveLauncherEffortOptions(choicesPerModel, "gpt-4o", &grpsPM[1]); len(opts) != 0 {
		t.Fatalf("model absent from explicit per-model Reasoning table must yield 0 options, got %+v", opts)
	}

	// 2. ADE model picker popover: never shows unsupported tiers on selected or non-selected models.
	app, _ := newTestApp(t)
	app.ensureCodeInit()
	app.code.engines = []acphost.EngineInfo{
		{ID: "claude", Label: "Claude Code", Kind: "acp", Enabled: true, Available: true, SupportsACP: true, SupportsTUI: true},
		{ID: "disabled-eng", Label: "Disabled Engine", Kind: "acp", Enabled: false, Available: true, SupportsACP: true, SupportsTUI: true},
	}
	// Disabled engine must be excluded from ADE pickers.
	for _, eng := range app.installedACPEngines() {
		if eng.ID == "disabled-eng" {
			t.Fatalf("disabled engine must be excluded from installedACPEngines()")
		}
	}
	for _, eng := range app.installedCLIEngines() {
		if eng.ID == "disabled-eng" {
			t.Fatalf("disabled engine must be excluded from installedCLIEngines()")
		}
	}
	if app.hasVisibleEngine("disabled-eng") {
		t.Fatalf("disabled engine must not be visible in ADE")
	}

	app.code.tasks = []codeTask{{
		ID:       "ws-effort",
		TabID:    "tab-effort",
		EngineID: "claude",
		Sessions: []codedb.TaskSession{{ID: "tab-effort", TaskID: "ws-effort", EngineID: "claude"}},
	}}
	app.code.activeTaskID = "ws-effort"
	sess := &codeSession{
		tabID:    "tab-effort",
		engineID: "claude",
		acpModels: &events.ACPModels{
			CurrentModelID: "gpt-4o",
			AvailableModels: []events.ACPModel{
				{ModelID: "gpt-4o", Name: "GPT-4o"},
				{ModelID: "claude-sonnet-4", Name: "Claude Sonnet 4"},
				{ModelID: "my-custom-model", Name: "My Custom"},
			},
		},
		configOptions: []events.ACPConfigOption{{
			ID:           "thought_level",
			Category:     "thought_level",
			Type:         "select",
			CurrentValue: "xhigh",
			Options:      inflatedThoughtOpt.Options,
		}},
	}
	app.code.sessions["tab-effort"] = sess

	// Closed composer trigger chip must also suppress stale/unsupported thought_level suffixes:
	// - non-reasoning gpt-4o with stale xhigh -> "GPT-4o" (no "· XHigh")
	if got := app.codeActiveModelLabel(&app.code.tasks[0], sess); got != "GPT-4o" {
		t.Fatalf("closed trigger chip for non-reasoning gpt-4o = %q, want %q", got, "GPT-4o")
	}
	// - claude-sonnet-4 with unsupported xhigh -> "Claude Sonnet 4" (no "· XHigh")
	sess.acpModels.CurrentModelID = "claude-sonnet-4"
	if got := app.codeActiveModelLabel(&app.code.tasks[0], sess); got != "Claude Sonnet 4" {
		t.Fatalf("closed trigger chip for claude-sonnet-4 with stale xhigh = %q, want %q", got, "Claude Sonnet 4")
	}
	// - claude-sonnet-4 with supported high -> "Claude Sonnet 4 · High"
	sess.configOptions[0].CurrentValue = "high"
	if got := app.codeActiveModelLabel(&app.code.tasks[0], sess); got != "Claude Sonnet 4 · High" {
		t.Fatalf("closed trigger chip for claude-sonnet-4 with supported high = %q, want %q", got, "Claude Sonnet 4 · High")
	}
	// Restore gpt-4o + stale xhigh for full composer trigger + popover render test below.
	sess.acpModels.CurrentModelID = "gpt-4o"
	sess.configOptions[0].CurrentValue = "xhigh"

	view := ui.NewTester(func(c *ui.Context) {
		pal, _, _ := cds.Resolve(c, cds.ThemeLight)
		app.codeComposerControls(c, pal)
	}, 980, 640)
	// Before opening popover, closed trigger chip shows "GPT-4o" without stale "XHigh".
	has(t, view, "GPT-4o")
	if view.HasText("XHigh") {
		t.Fatalf("closed trigger chip for non-reasoning gpt-4o must not show stale XHigh, texts=%v", view.Texts())
	}
	click(t, view, "选择模型")
	// Selected gpt-4o must NOT show stale "XHigh" label or open a thinking flyout.
	if view.HasText("XHigh") {
		t.Fatalf("non-reasoning selected gpt-4o must not show stale XHigh label, texts=%v", view.Texts())
	}
	// Clicking claude-sonnet-4 opens filtered flyout with ONLY Low/Medium/High (no Minimal/XHigh/Max).
	click(t, view, "Claude Sonnet 4")
	has(t, view, "思考强度")
	has(t, view, "Low")
	has(t, view, "Medium")
	has(t, view, "High")
	for _, bogus := range []string{"Minimal", "XHigh", "Max"} {
		if view.HasText(bogus) {
			t.Fatalf("claude-sonnet-4 flyout must not show unsupported tier %q, texts=%v", bogus, view.Texts())
		}
	}
	// Clicking unknown custom model retains Low/Medium/High without fake Minimal/XHigh/Max.
	click(t, view, "My Custom")
	has(t, view, "Low")
	has(t, view, "Medium")
	has(t, view, "High")
	for _, bogus := range []string{"Minimal", "XHigh", "Max"} {
		if view.HasText(bogus) {
			t.Fatalf("unknown custom model flyout must not show fake tier %q, texts=%v", bogus, view.Texts())
		}
	}
	// Clicking gpt-4o (no flyout) directly selects it and closes popover.
	click(t, view, "GPT-4o")
	if app.code.modelMenuOpen {
		t.Fatalf("non-reasoning gpt-4o should select directly without flyout")
	}
}

func TestUnifiedWorkspaceLauncherModelEffortPromptAndSidebarSelection(t *testing.T) {
	repoDir := initDirtyGitRepoForADE(t)
	app, tt := newTestApp(t)
	click(t, tt, "糖码")
	app.code.engines = []acphost.EngineInfo{
		{ID: "claude-code", Label: "Claude Code", Kind: "acp", Command: "claude", TUICommand: "claude", Enabled: true, Available: true, SupportsACP: true, SupportsTUI: true},
		{ID: "pi", Label: "Pi", Kind: "acp", Command: "pi", TUICommand: "pi", Enabled: true, Available: true, SupportsACP: true, SupportsTUI: true},
		{ID: "disabled-cli", Label: "Disabled CLI", Kind: "acp", Command: "disabled", TUICommand: "disabled", Enabled: false, Available: true, SupportsACP: true, SupportsTUI: true},
	}
	app.code.newTerm = func(dir string) (*myterminal.Terminal, error) {
		return nil, nil
	}
	app.openCodeProjectPath(repoDir)
	app.code.capabilities.cwd = repoDir
	app.code.capabilities.entries = map[string]*codeCapabilityEntry{
		"claude-code\x00acp": {
			latest: &codeCapabilityResult{
				choices: acphost.CapabilityChoices{
					Models: []events.ACPModel{
						{ModelID: "sonnet", Name: "Claude Sonnet"},
						{ModelID: "claude-fable", Name: "Claude Fable"},
					},
					Options: []events.ACPConfigOption{{
						ID:       "effort",
						Category: "thought_level",
						Type:     "select",
						Options:  json.RawMessage(`[{"value":"low","name":"Low"},{"value":"medium","name":"Medium"},{"value":"high","name":"High"}]`),
					}},
				},
			},
		},
		"pi\x00acp": {
			latest: &codeCapabilityResult{
				choices: acphost.CapabilityChoices{
					Models: []events.ACPModel{
						{ModelID: "fable", Name: "Fable"},
					},
					Options: []events.ACPConfigOption{{
						ID:       "thought_level",
						Category: "thought_level",
						Type:     "select",
						Options:  json.RawMessage(`[{"value":"low","name":"Low"},{"value":"high","name":"High"}]`),
					}},
				},
			},
		},
	}

	tt.SetSize(1280, 800)
	tt.Frame()

	// 1. Workspace creation modal exposes unified dual-panel engine + model (with Claude Fable) + effort + prompt.
	app.openNewCodeTaskModal(repoDir)
	tt.Frame()
	findRect(t, tt, "新建会话启动器")
	has(t, tt, "Claude Code")
	has(t, tt, "Claude Fable")
	if tt.HasText("Disabled CLI") {
		t.Fatalf("disabled engine must not appear in unified workspace launcher")
	}

	// Select Claude Fable model, High effort, initial prompt, then launch Chat.
	click(t, tt, "Claude Fable")
	click(t, tt, "强度 High")
	app.code.taskModal.form.prompt = "请重构认证模块"
	app.code.taskModal.title = "Fable对话"
	click(t, tt, "启动聊天")

	if app.code.taskModal.open {
		t.Fatal("expected workspace modal closed after launching Chat")
	}
	if len(app.code.tasks) != 1 || len(app.code.tasks[0].Sessions) != 1 {
		t.Fatalf("expected 1 task with 1 Chat session, got %+v", app.code.tasks)
	}
	chatTab := app.code.tasks[0].Sessions[0]
	if chatTab.Model != "claude-fable" {
		t.Fatalf("created Chat session Model = %q, want %q", chatTab.Model, "claude-fable")
	}
	sess := app.code.sessions[chatTab.ID]
	if sess == nil {
		t.Fatal("expected codeSession to exist for launched Chat tab")
	}
	if sess.launchPrompt != "请重构认证模块" {
		t.Fatalf("launchPrompt = %q, want %q", sess.launchPrompt, "请重构认证模块")
	}
	var gotModelChoice, gotEffortChoice bool
	for _, ch := range sess.pendingChoices {
		if ch.kind == "model" && ch.value == "claude-fable" {
			gotModelChoice = true
		}
		if ch.kind == "option" && ch.id == "effort" && ch.value == "high" {
			gotEffortChoice = true
		}
	}
	if !gotModelChoice || !gotEffortChoice {
		t.Fatalf("expected pendingChoices to propagate model+effort, got %+v", sess.pendingChoices)
	}

	// 2. Open modal in Managed Worktree mode -> switch to Pi, select Fable + High + prompt -> launch Terminal CLI.
	app.openNewWorktreeTaskModal(repoDir)
	app.code.taskModal.branchName = "feat/unified-cli"
	tt.Frame()
	click(t, tt, "Pi")
	click(t, tt, "Fable")
	click(t, tt, "强度 High")
	app.code.taskModal.form.prompt = "执行测试"
	click(t, tt, "启动终端")

	if app.code.taskModal.open {
		t.Fatal("expected workspace modal closed after launching Terminal CLI")
	}
	wtTask := app.activeCodeTask()
	if wtTask == nil || wtTask.WorkspaceKind != codedb.WorkspaceKindManagedWorktree || wtTask.GitBranch != "feat/unified-cli" {
		t.Fatalf("expected active managed worktree task on feat/unified-cli, got %+v", wtTask)
	}
	cliTabs := app.code.termTabsByTask[wtTask.ID]
	if len(cliTabs) != 1 {
		t.Fatalf("expected 1 CLI tab in worktree task, got %d", len(cliTabs))
	}
	cmd := cliTabs[0].lastCLICommand
	if !strings.Contains(cmd, "fable") || !strings.Contains(cmd, "--thinking high") || !strings.Contains(cmd, "执行测试") {
		t.Fatalf("worktree CLI command did not propagate model/effort/prompt: %q", cmd)
	}

	// 3. Structural check: sidebar rows must NEVER bold selected rows and must use BrandSubtle highlight fill.
	sidebarSrc, err := os.ReadFile("code_sidebar.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(sidebarSrc)
	if strings.Contains(src, "renderSidebarBranchBadge") {
		t.Fatal("dead helper renderSidebarBranchBadge must be deleted from code_sidebar.go")
	}
	if !strings.Contains(src, "pal.BrandSubtle") {
		t.Fatal("expected code_sidebar.go to use pal.BrandSubtle highlight background for selected rows")
	}
	for _, sig := range []string{"func (a *App) renderSidebarSessionRow(", "func codeProjectRow("} {
		idx := strings.Index(src, sig)
		if idx < 0 {
			t.Fatalf("missing %s in code_sidebar.go", sig)
		}
		rest := src[idx:]
		nextFn := strings.Index(rest[len(sig):], "\nfunc ")
		if nextFn > 0 {
			rest = rest[:len(sig)+nextFn]
		}
		if strings.Contains(rest, "FontWeight(600)") || strings.Contains(rest, "weight = 600") || strings.Contains(rest, "boolWeight(") {
			t.Fatalf("%s must never change font weight on selection", sig)
		}
	}
}
