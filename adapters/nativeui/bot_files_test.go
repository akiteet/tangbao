package nativeui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"tangbao/internal/winproc"
)

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	winproc.Hide(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
}

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGitCmd(t, dir, "init")
	runGitCmd(t, dir, "config", "user.name", "Test User")
	runGitCmd(t, dir, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("line 1\nline 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, dir, "add", ".")
	runGitCmd(t, dir, "commit", "-m", "initial")
	return dir
}

func addCompanionWithWorkspace(t *testing.T, app *App, tt *ui.Tester, slug, name, workspaceDir string) {
	t.Helper()
	dir := filepath.Join(app.deps.CompanionDir(), slug)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	persona := "---\nname: " + name + "\npermission_mode: ask\nworkspace_roots:\n  - " + `"` + filepath.ToSlash(workspaceDir) + `"` + "\n---\n"
	if err := os.WriteFile(filepath.Join(dir, "persona.md"), []byte(persona), 0600); err != nil {
		t.Fatal(err)
	}
	app.reloadCompanions()
	app.selectCompanion(slug)
	tt.Frame()
}

func TestS3P6BotTopbarDiffGitRepoAndSharedPanel(t *testing.T) {
	repoDir := initTestGitRepo(t)
	// Create 2 uncommitted changes: 1 modified tracked file + 1 untracked file.
	if err := os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("line 1\nline 2 modified\nline 3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "c.txt"), []byte("new file content\n"), 0600); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestApp(t)
	addCompanionWithWorkspace(t, app, tt, "gitbot", "代码伙伴", repoDir)

	if app.bot.diffNotGit {
		t.Fatalf("expected git repo to be detected, got diffNotGit=true")
	}
	if len(app.bot.diffEntries) != 2 {
		t.Fatalf("expected 2 git entries, got %+v", app.bot.diffEntries)
	}
	disabled, tip := app.bot.topbarControlMeta(repoDir, app.deps.Git != nil)
	if disabled || tip != "变更" {
		t.Fatalf("unexpected topbarControlMeta: disabled=%v tip=%q", disabled, tip)
	}
	if diff := findRect(t, tt, "变更"); diff.W != cds.ButtonHeightSM {
		t.Fatal("unexpected visible diff count")
	}

	diffBtn := findRect(t, tt, "变更")
	termBtn := findRect(t, tt, "终端")
	fileBtn := findRect(t, tt, "文件")
	if !(diffBtn.X < termBtn.X && termBtn.X < fileBtn.X) {
		t.Fatalf("bot topbar toolbar order mismatch: diff=%+v term=%+v files=%+v", diffBtn, termBtn, fileBtn)
	}

	// Open shared diff panel in Bot main pane.
	click(t, tt, "变更")
	if !app.bot.showDiff {
		t.Fatal("expected clicking enabled 变更 button to open Bot diff panel")
	}
	if app.bot.diffState.Font.Family != cds.FontMono {
		t.Fatalf("expected diffState to use cds.FontMono, got %q", app.bot.diffState.Font.Family)
	}
	findRect(t, tt, "变更视图")
	has(t, tt, "a.txt")
	has(t, tt, "c.txt")
	has(t, tt, "返回对话")

	// Switch changed file in the shared file list.
	click(t, tt, "c.txt")
	if app.bot.diffActivePath != "c.txt" {
		t.Fatalf("expected diffActivePath=c.txt, got %q", app.bot.diffActivePath)
	}

	// Toggle side-by-side / inline layout.
	initialLayout := app.bot.diffState.Layout
	if initialLayout == editor.DiffSplit {
		click(t, tt, "切换单栏")
		if app.bot.diffState.Layout != editor.DiffUnified {
			t.Fatalf("expected DiffUnified after clicking 切换单栏, got %v", app.bot.diffState.Layout)
		}
		click(t, tt, "切换分栏")
		if app.bot.diffState.Layout != editor.DiffSplit {
			t.Fatalf("expected DiffSplit after clicking 切换分栏, got %v", app.bot.diffState.Layout)
		}
	} else {
		click(t, tt, "切换分栏")
		if app.bot.diffState.Layout != editor.DiffSplit {
			t.Fatalf("expected DiffSplit after clicking 切换分栏, got %v", app.bot.diffState.Layout)
		}
	}

	// Return to conversation.
	click(t, tt, "返回对话")
	if app.bot.showDiff {
		t.Fatal("expected 返回对话 to close Bot diff panel")
	}
	findRect(t, tt, "对话主区")
}

func TestS3P6BotTopbarDiffNonGitDirDisabled(t *testing.T) {
	nonGitDir := t.TempDir()
	app, tt := newTestApp(t)
	addCompanionWithWorkspace(t, app, tt, "nongit", "普通伙伴", nonGitDir)

	if !app.bot.diffNotGit {
		t.Fatalf("expected non-git dir to set diffNotGit=true")
	}
	disabled, tip := app.bot.topbarControlMeta(nonGitDir, app.deps.Git != nil)
	if !disabled || tip != "非 git 目录" {
		t.Fatalf("expected disabled non-git control with tooltip 非 git 目录, got disabled=%v tip=%q", disabled, tip)
	}

	// Button is present in topbar, disabled, and clicking it must NOT open diff.
	diffRect := findRect(t, tt, "变更")
	tt.ClickAt(diffRect.X+diffRect.W/2, diffRect.Y+diffRect.H/2)
	if app.bot.showDiff {
		t.Fatal("clicking disabled non-git diff button must not open diff panel")
	}
	if _, ok := tt.Find("变更视图"); ok {
		t.Fatal("diff view must not render for non-git directory")
	}
}

func TestS3P6BotMainPaneFilePreviewAndNoDockPreviewCard(t *testing.T) {
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "hello.go"), []byte("package main\n\nfunc main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestApp(t)
	addCompanionWithWorkspace(t, app, tt, "filebot", "文件伙伴", workDir)

	click(t, tt, "文件")
	fileCard := findRect(t, tt, "文件卡片")
	has(t, tt, "hello.go")

	// Clicking a file in Bot file tree opens main-pane preview, NOT a Dock preview card.
	click(t, tt, "hello.go")
	if app.bot.files.selectedPath != "hello.go" {
		t.Fatalf("expected selectedPath=hello.go, got %q", app.bot.files.selectedPath)
	}
	if app.bot.files.previewEditor.Font.Family != cds.FontMono {
		t.Fatalf("expected file preview editor to use cds.FontMono, got %q", app.bot.files.previewEditor.Font.Family)
	}
	previewPane := findRect(t, tt, "文件预览")
	fileCard = findRect(t, tt, "文件卡片")
	if previewPane.X >= fileCard.X || previewPane.W < 400 {
		t.Fatalf("expected main-pane preview to the left of dock file card: preview=%+v fileCard=%+v", previewPane, fileCard)
	}
	has(t, tt, "文件 · hello.go")
	if _, found := tt.Find("返回对话"); found {
		t.Fatal("duplicate preview exit")
	}
	if _, ok := tt.Find("返回文件树"); ok {
		t.Fatal("old Dock preview card back button (返回文件树) must not be rendered")
	}
	if _, ok := tt.Find("关闭文件预览"); ok {
		t.Fatal("old Dock preview card close button (关闭文件预览) must not be rendered")
	}

	// Returning to chat closes preview and restores conversation main area.
	click(t, tt, "关闭预览")
	if app.bot.files.selectedPath != "" {
		t.Fatalf("expected selectedPath cleared after 返回对话, got %q", app.bot.files.selectedPath)
	}
	findRect(t, tt, "对话主区")

	// Static check: renderPreviewCard is deleted from dock_shared.go and bot_drawer.go.
	for _, fname := range []string{"dock_shared.go", "bot_drawer.go"} {
		data, err := os.ReadFile(fname)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "renderPreviewCard") {
			t.Fatalf("%s still references deleted renderPreviewCard", fname)
		}
	}
}

func TestS3P6CodeModeUsesSharedDiffComponent(t *testing.T) {
	repoDir := initTestGitRepo(t)
	if err := os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("line 1\nchanged in code mode\n"), 0600); err != nil {
		t.Fatal(err)
	}

	app, tt := newTestApp(t)
	seedCodeWorkspace(t, app, repoDir, "代码测试")
	click(t, tt, "糖码")

	if len(app.code.diffEntries) != 1 {
		t.Fatalf("expected 1 git entry in Code mode, got %+v", app.code.diffEntries)
	}
	has(t, tt, "1")

	click(t, tt, "变更")
	if !app.code.showDiff {
		t.Fatal("expected Code diff panel open")
	}
	findRect(t, tt, "变更视图")
	has(t, tt, "a.txt")

	click(t, tt, "切换单栏")
	if app.code.diffState.Layout != editor.DiffUnified {
		t.Fatalf("expected Code diff DiffUnified, got %v", app.code.diffState.Layout)
	}
	click(t, tt, "返回对话")
	if app.code.showDiff {
		t.Fatal("expected Code diff panel closed after 返回对话")
	}

	// Verify code_view.go no longer duplicates inline editor.ParsePatch / editor.DiffView.
	codeSrc, err := os.ReadFile("code_view.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(codeSrc), "editor.ParsePatch") || strings.Contains(string(codeSrc), "editor.DiffView") {
		t.Fatal("code_view.go must delegate diff rendering to shared diff_panel.go instead of duplicating editor diff code")
	}
}
