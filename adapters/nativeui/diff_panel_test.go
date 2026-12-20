package nativeui

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/codediff"
	"tangbao/internal/git"
)

func TestDiffPanelCompactLineHeightAndVisualRender(t *testing.T) {
	// Guard against regressing LineHeight to a pixel value (e.g. 20 -> 260 DIPs/line!).
	// mygo/ui/editor.DiffState.LineHeight is a font-size multiplier (default 1.5).
	if diffLineHeightRatio < 1.2 || diffLineHeightRatio > 2.0 {
		t.Fatalf("diffLineHeightRatio = %v, must be a multiplier in [1.2, 2.0]", diffLineHeightRatio)
	}

	oldHTML := strings.Join([]string{
		"<!DOCTYPE html>",
		"<html lang=\"en\">",
		"<head>",
		"  <meta charset=\"UTF-8\">",
		"  <title>Old Page</title>",
		"</head>",
		"<body>",
		"  <h1>Hello</h1>",
		"  <p>Original paragraph.</p>",
		"</body>",
		"</html>",
	}, "\n")
	newHTML := strings.Join([]string{
		"<!DOCTYPE html>",
		"<html lang=\"zh-CN\">",
		"<head>",
		"  <meta charset=\"UTF-8\">",
		"  <meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">",
		"  <title>New Page</title>",
		"</head>",
		"<body>",
		"  <h1>Tangbao Diff</h1>",
		"  <p>Compact, readable, syntax-highlighted diff.</p>",
		"  <script src=\"app.js\"></script>",
		"</body>",
		"</html>",
	}, "\n")

	app := NewApp(Deps{})
	app.bot.showDiff = true
	app.bot.diffProject = "/tmp/demo"
	app.bot.diffCheckedDir = "/tmp/demo"
	app.bot.diffEntries = []git.Entry{
		{Path: "_frame.html", Status: "??"},
		{Path: "index.html", Status: " M"},
	}
	app.bot.diffFileStats = map[string]codediff.FileSummary{
		"_frame.html": {Path: "_frame.html", Status: "??", Additions: 13},
		"index.html":  {Path: "index.html", Status: " M", Additions: 6, Deletions: 4},
	}
	app.bot.setActiveDiffData("index.html", "", oldHTML, newHTML, false, nil)

	view := func(c *ui.Context) {
		pal, motion, dark := app.resolvePalette(c)
		cds.ApplyMotion(c, motion)
		cds.EnsureOverlayHost(c)
		c.SetTheme(cds.ThemeWithAccent(dark, app.accentColorValue()))

		app.bot.renderMainPane(app, c, pal, nil, "/tmp/demo", "未选择目录", 320, 1080, nil)
	}

	tt := ui.NewTester(view, 1120, 620)
	tt.Advance(300 * time.Millisecond)

	if app.bot.diffState.LineHeight != diffLineHeightRatio {
		t.Fatalf("diffState.LineHeight = %v, want %v", app.bot.diffState.LineHeight, diffLineHeightRatio)
	}
	if app.bot.diffState.Layout != editor.DiffSplit {
		t.Fatalf("expected DiffSplit at 1080px width, got %v", app.bot.diffState.Layout)
	}
	if len(app.bot.diffState.Hunks()) == 0 {
		t.Fatal("expected non-zero hunks for modified file")
	}

	// Switch to unified layout and back.
	if err := tt.Click("切换单栏"); err != nil {
		t.Fatalf("click 切换单栏: %v", err)
	}
	if app.bot.diffState.Layout != editor.DiffUnified {
		t.Fatalf("expected DiffUnified after toggle, got %v", app.bot.diffState.Layout)
	}
	if err := tt.Click("切换分栏"); err != nil {
		t.Fatalf("click 切换分栏: %v", err)
	}

	// Untracked/added-only file should default to DiffUnified (no 50% empty hatch).
	app.bot.diffLayoutManual = false
	app.bot.setActiveDiffData("_frame.html", "", "", newHTML, false, nil)
	tt.Frame()
	if app.bot.diffState.Layout != editor.DiffUnified {
		t.Fatalf("expected DiffUnified for added-only file, got %v", app.bot.diffState.Layout)
	}

	// Restore modified file split view for optional visual screenshot export.
	app.bot.setActiveDiffData("index.html", "", oldHTML, newHTML, false, nil)
	tt.Frame()
	if outPath := os.Getenv("TANGBAO_CAPTURE_DIFF_PNG"); outPath != "" {
		tt.Advance(300 * time.Millisecond)
		f, err := os.Create(outPath)
		if err != nil {
			t.Fatalf("create png: %v", err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatalf("encode png: %v", err)
		}
	}
}

func TestDiffPanelRendersMaterialFileTreeIcons(t *testing.T) {
	app := NewApp(Deps{})
	app.bot.showDiff = true
	app.bot.diffProject = "/tmp/demo"
	app.bot.diffCheckedDir = "/tmp/demo"
	app.bot.diffEntries = []git.Entry{
		{Path: "adapters/nativeui/diff_panel.go", Status: " M"},
		{Path: "web/app.tsx", Status: "A "},
		{Path: "README.md", Status: " M"},
		{Path: "Dockerfile", Status: "??"},
	}
	app.bot.diffFileStats = map[string]codediff.FileSummary{
		"adapters/nativeui/diff_panel.go": {Path: "adapters/nativeui/diff_panel.go", Status: " M", Additions: 12, Deletions: 3},
		"web/app.tsx":                     {Path: "web/app.tsx", Status: "A ", Additions: 40},
		"README.md":                       {Path: "README.md", Status: " M", Additions: 2, Deletions: 1},
		"Dockerfile":                      {Path: "Dockerfile", Status: "??", Additions: 18},
	}
	app.bot.setActiveDiffData("adapters/nativeui/diff_panel.go", "", "package nativeui\n", "package nativeui\n// updated\n", false, nil)

	tt := ui.NewTester(func(c *ui.Context) {
		pal, motion, dark := app.resolvePalette(c)
		cds.ApplyMotion(c, motion)
		cds.EnsureOverlayHost(c)
		c.SetTheme(cds.ThemeWithAccent(dark, app.accentColorValue()))
		app.bot.renderMainPane(app, c, pal, nil, "/tmp/demo", "未选择目录", 320, 1080, nil)
	}, 1120, 620)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.Frame()

	for _, path := range []string{"adapters/nativeui/diff_panel.go", "web/app.tsx", "README.md", "Dockerfile"} {
		if _, ok := tt.Find(path); !ok {
			t.Fatalf("expected diff file row %q rendered with Material icon; texts=%v", path, tt.Texts())
		}
	}
	// Verify Material icon keys resolve cleanly for every entry.
	if got := cds.ResolveMaterialIconKey("diff_panel.go", false, false); got != "file-go" {
		t.Fatalf("go icon key = %q, want file-go", got)
	}
	if got := cds.ResolveMaterialIconKey("app.tsx", false, false); got == "file-default" || got == "" {
		t.Fatalf("tsx icon key = %q, want specific Material icon key", got)
	}
	if got := cds.ResolveMaterialIconKey("Dockerfile", false, false); got == "file-default" || got == "" {
		t.Fatalf("Dockerfile icon key = %q, want specific Material icon key", got)
	}
	if _, ok := tt.Find("变更 · 4"); !ok {
		t.Fatalf("expected file list header '变更 · 4'; texts=%v", tt.Texts())
	}
	if app.bot.diffState.Indicators != editor.DiffClassic {
		t.Fatalf("expected DiffClassic indicators, got %v", app.bot.diffState.Indicators)
	}
	firstTheme := app.bot.diffState.Theme
	tt.Frame()
	if app.bot.diffState.Theme != firstTheme {
		t.Fatal("expected diff editor theme to be cached across frames")
	}
	if firstTheme.Background != cds.LightPalette().SheetBg {
		t.Fatalf("expected diff editor background unified with SheetBg %+v, got %+v", cds.LightPalette().SheetBg, firstTheme.Background)
	}
	if !app.bot.diffHunkCountValid || app.bot.diffHunkCount != 1 {
		t.Fatalf("expected cached hunk count 1, got valid=%v count=%d", app.bot.diffHunkCountValid, app.bot.diffHunkCount)
	}
}

func TestDiffPanelFiltersUnpreviewableFilesWithCollapsibleFooter(t *testing.T) {
	app := NewApp(Deps{})
	app.bot.showDiff = true
	app.bot.diffProject = "/tmp/demo"
	app.bot.diffCheckedDir = "/tmp/demo"
	app.bot.diffEntries = []git.Entry{
		{Path: "assets/logo.png", Status: "??", IsBinary: true},
		{Path: "dist/app.exe", Status: "??"},
		{Path: "data/blob.custom", Status: " M", IsBinary: true},
		{Path: "main.go", Status: " M"},
		{Path: "docs/notes.md", Status: "??"},
	}
	app.bot.diffFileStats = map[string]codediff.FileSummary{
		"assets/logo.png":  {Path: "assets/logo.png", Status: "??", IsBinary: true},
		"dist/app.exe":     {Path: "dist/app.exe", Status: "??"},
		"data/blob.custom": {Path: "data/blob.custom", Status: " M", IsBinary: true},
		"main.go":          {Path: "main.go", Status: " M", Additions: 3, Deletions: 1},
		"docs/notes.md":    {Path: "docs/notes.md", Status: "??", Additions: 5},
	}
	app.bot.setActiveDiffData("main.go", "", "package main\n", "package main\nfunc main() {}\n", false, nil)

	tt := ui.NewTester(func(c *ui.Context) {
		pal, motion, dark := app.resolvePalette(c)
		cds.ApplyMotion(c, motion)
		cds.EnsureOverlayHost(c)
		c.SetTheme(cds.ThemeWithAccent(dark, app.accentColorValue()))
		app.bot.renderMainPane(app, c, pal, nil, "/tmp/demo", "未选择目录", 320, 1080, nil)
	}, 1120, 620)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.Frame()

	// Primary tree shows only previewable text files (count = 2) and hides the 3 unpreviewable files.
	if !tt.HasText("变更 · 2") {
		t.Fatalf("expected header '变更 · 2'; texts=%v", tt.Texts())
	}
	for _, visible := range []string{"main.go", "docs/notes.md"} {
		if _, ok := tt.Find(visible); !ok {
			t.Fatalf("expected previewable file %q in primary tree; texts=%v", visible, tt.Texts())
		}
	}
	for _, hidden := range []string{"assets/logo.png", "dist/app.exe", "data/blob.custom"} {
		if _, ok := tt.Find(hidden); ok {
			t.Fatalf("expected unpreviewable file %q hidden before expanding footer", hidden)
		}
	}
	if !tt.HasText("已隐藏 3 个不可预览文件") {
		t.Fatalf("expected collapsible footer '已隐藏 3 个不可预览文件'; texts=%v", tt.Texts())
	}

	// Expanding the footer reveals all 3 hidden files.
	if err := tt.Click("已隐藏 3 个不可预览文件"); err != nil {
		t.Fatalf("click hidden footer to expand: %v", err)
	}
	if !app.bot.showHiddenDiffFiles {
		t.Fatal("expected showHiddenDiffFiles=true after clicking footer")
	}
	for _, hidden := range []string{"assets/logo.png", "dist/app.exe", "data/blob.custom"} {
		if _, ok := tt.Find(hidden); !ok {
			t.Fatalf("expected hidden file %q visible after expanding footer; texts=%v", hidden, tt.Texts())
		}
	}

	// Collapsing the footer hides them again.
	if err := tt.Click("已隐藏 3 个不可预览文件"); err != nil {
		t.Fatalf("click hidden footer to collapse: %v", err)
	}
	if app.bot.showHiddenDiffFiles {
		t.Fatal("expected showHiddenDiffFiles=false after collapsing footer")
	}
	if _, ok := tt.Find("assets/logo.png"); ok {
		t.Fatal("expected hidden file collapsed again")
	}
}

func TestDiffPanelAllUnpreviewableKnownExtShowsBinaryNotice(t *testing.T) {
	dir := t.TempDir()
	pdfPath := filepath.Join(dir, "spec.pdf")
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.7 plain ascii stub without nul bytes"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Non-git codediff plain listing marks extension-based unpreviewable file as binary.
	baseSnap, snapErr := codediff.CaptureTurnBoundary(context.Background(), dir)
	if snapErr != nil {
		t.Fatalf("CaptureTurnBoundary: %v", snapErr)
	}
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.7 updated ascii stub without nul bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	sum, err := codediff.ListChanges(context.Background(), dir, codediff.ScopeWorkingTree, "", &baseSnap, codediff.NewDiffCache())
	if err != nil {
		t.Fatalf("ListChanges: %v", err)
	}
	foundPDF := false
	for _, f := range sum.Files {
		if f.Path == "spec.pdf" {
			foundPDF = true
			if !f.IsBinary {
				t.Fatalf("expected non-git ListChanges to mark spec.pdf IsBinary=true, got %+v", f)
			}
		}
	}
	if !foundPDF {
		t.Fatalf("expected spec.pdf in ListChanges summary: %+v", sum.Files)
	}

	// 2. loadFilePayload and setActiveDiffData force known-unpreviewable extension to binary (no raw content leak).
	payload := loadFilePayload(context.Background(), dir, codediff.ScopeWorkingTree, "", sum.Fingerprint, "spec.pdf", "M", &baseSnap, codediff.NewDiffCache())
	if !payload.isBinary || payload.oldText != "" || payload.newText != "" {
		t.Fatalf("expected loadFilePayload binary with empty text for spec.pdf, got %+v", payload)
	}

	app := NewApp(Deps{})
	app.bot.showDiff = true
	app.bot.diffProject = dir
	app.bot.diffCheckedDir = dir
	app.bot.diffEntries = []git.Entry{{Path: "spec.pdf", Status: " M"}}
	app.bot.diffFileStats = map[string]codediff.FileSummary{"spec.pdf": {Path: "spec.pdf", Status: " M", IsBinary: true}}
	app.bot.setActiveDiffData("spec.pdf", "", "OLD_RAW", "NEW_RAW", false, nil)
	if !app.bot.diffIsBinary || app.bot.diffOldText != "" || app.bot.diffNewText != "" {
		t.Fatalf("expected setActiveDiffData to force binary for spec.pdf, got bin=%v old=%q new=%q", app.bot.diffIsBinary, app.bot.diffOldText, app.bot.diffNewText)
	}

	tt := ui.NewTester(func(c *ui.Context) {
		pal, motion, dark := app.resolvePalette(c)
		cds.ApplyMotion(c, motion)
		cds.EnsureOverlayHost(c)
		c.SetTheme(cds.ThemeWithAccent(dark, app.accentColorValue()))
		app.bot.renderMainPane(app, c, pal, nil, dir, "未选择目录", 320, 1080, nil)
	}, 1120, 620)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.Frame()
	if !tt.HasText("二进制文件") {
		t.Fatalf("expected binary notice for spec.pdf; texts=%v", tt.Texts())
	}
	if tt.HasText("NEW_RAW") || tt.HasText("PDF-1.7") {
		t.Fatalf("raw unpreviewable file contents leaked into diff viewer; texts=%v", tt.Texts())
	}
}

func TestDiffPanelNoGreenScrollbarStripOnAddedFile(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 80; i++ {
		sb.WriteString("package demo\n// added line\n")
	}
	app := NewApp(Deps{})
	app.bot.showDiff = true
	app.bot.fileTreeCollapsed = true
	app.bot.diffProject = "/tmp/demo"
	app.bot.diffCheckedDir = "/tmp/demo"
	app.bot.diffEntries = []git.Entry{{Path: "added.go", Status: "??"}}
	app.bot.diffFileStats = map[string]codediff.FileSummary{
		"added.go": {Path: "added.go", Status: "??", Additions: 160},
	}
	app.bot.setActiveDiffData("added.go", "", "", sb.String(), false, nil)

	tt := ui.NewTester(func(c *ui.Context) {
		pal, motion, dark := app.resolvePalette(c)
		cds.ApplyMotion(c, motion)
		cds.EnsureOverlayHost(c)
		c.SetTheme(cds.ThemeWithAccent(dark, app.accentColorValue()))
		app.bot.renderMainPane(app, c, pal, nil, "/tmp/demo", "未选择目录", 320, 1080, nil)
	}, 1120, 620)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.Frame()

	if !app.bot.diffState.NoScrollbarMarks {
		t.Fatal("expected diffState.NoScrollbarMarks=true")
	}
	img := tt.Image()
	if img == nil {
		t.Fatal("nil diff panel image")
	}
	added := app.bot.diffState.Theme.Added
	bg := app.bot.diffState.Theme.Background
	bounds := img.Bounds()
	// Check right-edge scrollbar column inside the diff card (accounting for outer padding/border).
	foundAddedHighlight := false
	for y := 80; y < bounds.Max.Y-24; y++ {
		for x := bounds.Max.X - 36; x < bounds.Max.X; x++ {
			px := img.RGBAAt(x, y)
			if px.R == added.R && px.G == added.G && px.B == added.B {
				t.Fatalf("unexpected green scrollbar overview mark %v at (%d,%d)", px, x, y)
			}
		}
		// Sample empty right portion of added lines inside the diff viewer to confirm highlight tint remains.
		if !foundAddedHighlight {
			midPx := img.RGBAAt(bounds.Max.X-200, y)
			if (midPx.R != bg.R || midPx.G != bg.G || midPx.B != bg.B) && midPx.G > midPx.R && midPx.G > midPx.B {
				foundAddedHighlight = true
			}
		}
	}
	if !foundAddedHighlight {
		t.Fatalf("expected added-line green tint preserved inside diff content area (hasPatch=%v, bg=%v, added=%v, sample=%v)",
			app.bot.diffHasPatch, bg, added, img.RGBAAt(bounds.Max.X-200, 150))
	}
}
