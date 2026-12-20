package cds

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestMaterialIconsAllRegisteredAndValid(t *testing.T) {
	keys := MaterialIconKeys()
	if len(keys) < 60 {
		t.Fatalf("expected rich Material Icon Theme registry (>=60 icons), got %d", len(keys))
	}
	for _, k := range keys {
		svg := MaterialIcon(k)
		if svg == nil {
			t.Fatalf("MaterialIcon(%q) returned nil", k)
		}
		w, h := svg.Size()
		if w != 24 || h != 24 {
			t.Fatalf("MaterialIcon(%q) size = (%v, %v), want (24, 24)", k, w, h)
		}
	}
}

func TestResolveMaterialIconKeyFoldersAndFiles(t *testing.T) {
	cases := []struct {
		name     string
		isDir    bool
		expanded bool
		want     string
	}{
		// Folders (closed & open)
		{"misc", true, false, "folder"},
		{"misc", true, true, "folder-open"},
		{"src", true, false, "folder-src"},
		{"src", true, true, "folder-src-open"},
		{"cmd", true, false, "folder-cmd"},
		{"internal", true, false, "folder-pkg"},
		{"pkg", true, true, "folder-pkg-open"},
		{"docs", true, false, "folder-docs"},
		{"__tests__", true, false, "folder-test"},
		{"assets", true, true, "folder-assets-open"},
		{".config", true, false, "folder-config"},
		{"dist", true, false, "folder-dist"},
		{"scripts", true, false, "folder-scripts"},
		{"adapters", true, false, "folder-adapters"},
		{"cds", true, true, "folder-ui-open"},
		{"third_party", true, false, "folder-vendor"},
		{"node_modules", true, false, "folder-node"},
		{".git", true, false, "folder-git"},
		{".github", true, true, "folder-github-open"},
		{".vscode", true, false, "folder-vscode"},

		// Exact filenames & prefixes
		{"go.mod", false, false, "file-go-mod"},
		{"go.sum", false, false, "file-go-mod"},
		{"package.json", false, false, "file-npm"},
		{"pnpm-lock.yaml", false, false, "file-npm"},
		{"Dockerfile", false, false, "file-docker"},
		{"prod.dockerfile", false, false, "file-docker"},
		{"docker-compose.yml", false, false, "file-docker"},
		{"Makefile", false, false, "file-makefile"},
		{"CMakeLists.txt", false, false, "file-makefile"},
		{".gitignore", false, false, "file-git"},
		{"LICENSE", false, false, "file-license"},
		{"LICENSE.md", false, false, "file-license"},
		{".env", false, false, "file-env"},
		{".env.local", false, false, "file-env"},

		// Extensions
		{"main.go", false, false, "file-go"},
		{"app.ts", false, false, "file-ts"},
		{"App.tsx", false, false, "file-react"},
		{"index.jsx", false, false, "file-react"},
		{"bundle.mjs", false, false, "file-js"},
		{"train.py", false, false, "file-py"},
		{"lib.rs", false, false, "file-rust"},
		{"util.h", false, false, "file-c"},
		{"engine.cpp", false, false, "file-cpp"},
		{"Main.java", false, false, "file-java"},
		{"app.rb", false, false, "file-ruby"},
		{"index.php", false, false, "file-php"},
		{"View.swift", false, false, "file-swift"},
		{"Main.kt", false, false, "file-kotlin"},
		{"build.zig", false, false, "file-zig"},
		{"init.lua", false, false, "file-lua"},
		{"main.dart", false, false, "file-dart"},
		{"index.html", false, false, "file-html"},
		{"style.css", false, false, "file-css"},
		{"theme.scss", false, false, "file-scss"},
		{"App.vue", false, false, "file-vue"},
		{"Card.svelte", false, false, "file-svelte"},
		{"tsconfig.jsonc", false, false, "file-json"},
		{"config.yaml", false, false, "file-yaml"},
		{"Cargo.toml", false, false, "file-toml"},
		{"pom.xml", false, false, "file-xml"},
		{"app.ini", false, false, "file-config"},
		{"schema.sql", false, false, "file-sql"},
		{"README.md", false, false, "file-md"},
		{"notes.txt", false, false, "file-txt"},
		{"spec.pdf", false, false, "file-pdf"},
		{"logo.svg", false, false, "file-svg"},
		{"hero.png", false, false, "file-image"},
		{"clip.mp4", false, false, "file-media"},
		{"deploy.sh", false, false, "file-shell"},
		{"setup.ps1", false, false, "file-powershell"},
		{"release.tar.gz", false, false, "file-archive"},
		{"tangbao.exe", false, false, "file-binary"},
		{"unknown.xyz", false, false, "file-default"},
	}

	for _, tc := range cases {
		got := ResolveMaterialIconKey(tc.name, tc.isDir, tc.expanded)
		if got != tc.want {
			t.Errorf("ResolveMaterialIconKey(%q, isDir=%v, expanded=%v) = %q, want %q",
				tc.name, tc.isDir, tc.expanded, got, tc.want)
		}
		if MaterialIcon(got) == nil {
			t.Errorf("resolved key %q has no registered SVG", got)
		}
	}
}

func TestFileTreeIconRendersInUI(t *testing.T) {
	samples := []struct {
		name     string
		isDir    bool
		expanded bool
	}{
		{"adapters", true, true},
		{"internal", true, false},
		{"main.go", false, false},
		{"App.tsx", false, false},
		{"README.md", false, false},
		{"Dockerfile", false, false},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		pal, _, dark := Resolve(c, ThemeLight)
		c.SetTheme(Theme(dark))
		ui.Column(c).Fill().Gap(4).Children(func() {
			for _, s := range samples {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					FileTreeIcon(c, pal, s.name, s.isDir, s.expanded, IconSizeMD)
					ui.Text(c, s.name).FontSize(TextCaption)
				})
			}
		})
	}, 320, 240)
	tt.Frame()
	for _, s := range samples {
		if !tt.HasText(s.name) {
			t.Fatalf("expected file tree row %q to render", s.name)
		}
	}
}

func TestSlashSkillSpanCompactFontStyling(t *testing.T) {
	pal := LightPalette()
	span := SlashSkillSpan(pal, "review")
	if span.Text != "review" {
		t.Fatalf("SlashSkillSpan text = %q, want review (stripped leading '/')", span.Text)
	}
	if span.Size != TextConversation {
		t.Fatalf("SlashSkillSpan size = %v, want TextConversation (%v)", span.Size, TextConversation)
	}
	if span.BaselineShift != 0 {
		t.Fatalf("SlashSkillSpan BaselineShift = %v, want 0 (native baseline alignment)", span.BaselineShift)
	}
	if span.Color != pal.Brand {
		t.Fatalf("SlashSkillSpan color = %v, want pal.Brand (%v)", span.Color, pal.Brand)
	}
	if span.Weight != UIWeight(WeightSemibold) {
		t.Fatalf("SlashSkillSpan weight = %d, want %d", span.Weight, UIWeight(WeightSemibold))
	}
	if span.Background.A != 0 || span.Radius != 0 {
		t.Fatalf("SlashSkillSpan must not render a boxed background pill, got bg=%v radius=%v", span.Background, span.Radius)
	}
}

func TestComposerSlashHighlightCompactFontAndPill(t *testing.T) {
	pal := LightPalette()
	ranges := ComposerSlashHighlightRanges(pal, "/review fix lint")
	if len(ranges) != 3 {
		t.Fatalf("expected 3 TextRanges (muted '/', brand cmdName, atomic trailing space), got %+v", ranges)
	}
	slashRange, nameRange, atomic := ranges[0], ranges[1], ranges[2]
	if slashRange.Start != 0 || slashRange.End != 1 {
		t.Fatalf("slash range = [%d,%d), want [0,1)", slashRange.Start, slashRange.End)
	}
	if slashRange.Background.A != 0 || slashRange.Radius != 0 {
		t.Fatalf("slash range must not paint background box, got bg=%v radius=%v", slashRange.Background, slashRange.Radius)
	}
	if nameRange.Start != 1 || nameRange.End != len("/review") {
		t.Fatalf("name range = [%d,%d), want [1,%d)", nameRange.Start, nameRange.End, len("/review"))
	}
	if nameRange.Size != TextConversation || nameRange.BaselineShift != 0 {
		t.Fatalf("name Size/BaselineShift = (%v, %v), want (%v, 0)", nameRange.Size, nameRange.BaselineShift, TextConversation)
	}
	if nameRange.Weight != UIWeight(WeightSemibold) || nameRange.Color != pal.Brand {
		t.Fatalf("name weight/color = (%d, %v), want (%d, %v)", nameRange.Weight, nameRange.Color, UIWeight(WeightSemibold), pal.Brand)
	}
	if nameRange.Background.A != 0 || nameRange.Radius != 0 {
		t.Fatalf("name range must not paint background box, got bg=%v radius=%v", nameRange.Background, nameRange.Radius)
	}
	if !atomic.Atomic || atomic.Start != 0 || atomic.End != len("/review ") {
		t.Fatalf("atomic range = %+v, want atomic [0,%d)", atomic, len("/review "))
	}

	if got := ComposerSlashHighlightRanges(pal, "/review"); len(got) != 0 {
		t.Fatalf("uncommitted /review without trailing space should not highlight, got %+v", got)
	}
	if got := ComposerSlashHighlightRanges(pal, "/usr/bin/env foo"); len(got) != 0 {
		t.Fatalf("file path /usr/bin/env should not highlight as slash skill, got %+v", got)
	}
}
