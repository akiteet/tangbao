package codediff

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsKnownUnpreviewableExt(t *testing.T) {
	unpreviewable := []string{
		"assets/logo.png", "photo.JPEG", "bin/app.exe", "lib/core.dll",
		"dist/bundle.zip", "docs/spec.pdf", "fonts/ui.woff2", "data/app.sqlite",
	}
	for _, p := range unpreviewable {
		if !IsKnownUnpreviewableExt(p) {
			t.Errorf("IsKnownUnpreviewableExt(%q) = false, want true", p)
		}
	}

	previewable := []string{
		"main.go", "web/App.tsx", "README.md", "config.json", "Dockerfile", "Makefile", "notes.txt",
	}
	for _, p := range previewable {
		if IsKnownUnpreviewableExt(p) {
			t.Errorf("IsKnownUnpreviewableExt(%q) = true, want false", p)
		}
	}
}

func TestIsUnpreviewableFileSniffAndUTF8Boundary(t *testing.T) {
	dir := t.TempDir()

	// 1. Untracked PNG & EXE by extension.
	if err := os.WriteFile(filepath.Join(dir, "pic.png"), []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tool.exe"), []byte("MZ\x00\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 2. Extensionless file containing a NUL byte.
	if err := os.WriteFile(filepath.Join(dir, "rawblob"), []byte("header\x00payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 3. Extensionless file containing invalid UTF-8 bytes without NUL.
	if err := os.WriteFile(filepath.Join(dir, "badutf8"), []byte{0xff, 0xfe, 0x80, 0x81}, 0o644); err != nil {
		t.Fatal(err)
	}
	// 4. Valid UTF-8 Chinese text file where a 3-byte rune straddles the 4096-byte sniff boundary.
	var cjk bytes.Buffer
	cjk.WriteString(strings.Repeat("a", previewSniffBytes-1))
	cjk.WriteString("糖包中文测试\n")
	if err := os.WriteFile(filepath.Join(dir, "chinese_boundary.txt"), cjk.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	// 5. Empty text file.
	if err := os.WriteFile(filepath.Join(dir, "empty.go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if !IsUnpreviewableFile(dir, "pic.png", "??", false) {
		t.Fatal("expected pic.png to be unpreviewable")
	}
	if !IsUnpreviewableFile(dir, "tool.exe", "??", false) {
		t.Fatal("expected tool.exe to be unpreviewable")
	}
	if !IsUnpreviewableFile(dir, "rawblob", "??", false) {
		t.Fatal("expected NUL-containing rawblob to be unpreviewable")
	}
	if !IsUnpreviewableFile(dir, "badutf8", "??", false) {
		t.Fatal("expected invalid UTF-8 file to be unpreviewable")
	}
	if IsUnpreviewableFile(dir, "chinese_boundary.txt", "??", false) {
		t.Fatal("expected valid UTF-8 CJK file straddling 4096-byte boundary to remain previewable")
	}
	if IsUnpreviewableFile(dir, "empty.go", "??", false) {
		t.Fatal("expected empty.go to remain previewable")
	}
	if !IsUnpreviewableFile(dir, "tracked.dat", "M", true) {
		t.Fatal("expected knownBinary=true to be unpreviewable")
	}
}

func TestListChangesFlagsTrackedAndUntrackedBinaries(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)

	// Commit a tracked binary file, then modify it.
	trackedBin := filepath.Join(repo, "artifact.custom")
	if err := os.WriteFile(trackedBin, []byte{0x00, 0x01, 0x02, 0x03}, 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repo, "add", "artifact.custom")
	mustGit(t, repo, "commit", "-m", "add tracked binary")
	if err := os.WriteFile(trackedBin, []byte{0x00, 0x01, 0x02, 0x04, 0x05}, 0o644); err != nil {
		t.Fatal(err)
	}

	// Modify tracked text file, add untracked text, untracked PNG, untracked EXE, and untracked NUL file.
	writeFile(t, filepath.Join(repo, "shared.txt"), "line1\nchanged\nline3\n")
	writeFile(t, filepath.Join(repo, "notes.md"), "# 变更说明\n")
	if err := os.WriteFile(filepath.Join(repo, "shot.png"), []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "build.exe"), []byte("MZ\x00\x01"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "opaque_file"), []byte("abc\x00def"), 0o644); err != nil {
		t.Fatal(err)
	}

	sum, err := ListChanges(ctx, repo, ScopeWorkingTree, "", nil, NewDiffCache())
	if err != nil {
		t.Fatalf("ListChanges: %v", err)
	}
	byPath := make(map[string]FileSummary, len(sum.Files))
	for _, f := range sum.Files {
		byPath[f.Path] = f
	}

	for _, wantBin := range []string{"artifact.custom", "shot.png", "build.exe", "opaque_file"} {
		f, ok := byPath[wantBin]
		if !ok {
			t.Fatalf("missing expected entry %q in %+v", wantBin, sum.Files)
		}
		if !f.IsBinary {
			t.Errorf("expected %q IsBinary=true, got false", wantBin)
		}
	}
	for _, wantText := range []string{"shared.txt", "notes.md"} {
		f, ok := byPath[wantText]
		if !ok {
			t.Fatalf("missing expected entry %q in %+v", wantText, sum.Files)
		}
		if f.IsBinary {
			t.Errorf("expected %q IsBinary=false, got true", wantText)
		}
	}
}
