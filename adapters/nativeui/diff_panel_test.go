package nativeui

import (
	"image/png"
	"os"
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
}
