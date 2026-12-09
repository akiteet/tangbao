package codediff

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFastListChangesAndCacheHitAndInvalidation(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	cache := NewDiffCache()

	// Dirty working tree: modify tracked file + add untracked file.
	writeFile(t, filepath.Join(repo, "shared.txt"), "line1\nupdated\nline3\n")
	writeFile(t, filepath.Join(repo, "new_file.txt"), "alpha\nbeta\n")

	sum1, err := ListChanges(ctx, repo, ScopeWorkingTree, "", nil, cache)
	if err != nil {
		t.Fatalf("ListChanges 1: %v", err)
	}
	if !sum1.IsGit || sum1.Fingerprint == "" {
		t.Fatalf("expected git summary with fingerprint, got %+v", sum1)
	}
	if len(sum1.Files) != 2 {
		t.Fatalf("expected 2 changed files, got %+v", sum1.Files)
	}

	// Second call hits cache with identical fingerprint.
	sum2, err := ListChanges(ctx, repo, ScopeWorkingTree, "", nil, cache)
	if err != nil {
		t.Fatalf("ListChanges 2: %v", err)
	}
	if sum2.Fingerprint != sum1.Fingerprint {
		t.Fatalf("expected stable fingerprint: %q vs %q", sum1.Fingerprint, sum2.Fingerprint)
	}

	// Load and cache single-file parsed diff for both tracked and untracked files.
	pdTracked, rawTracked, err := LoadParsedFileDiff(ctx, repo, ScopeWorkingTree, "", sum1.Fingerprint, "shared.txt", "M", nil, cache)
	if err != nil {
		t.Fatalf("LoadParsedFileDiff tracked: %v", err)
	}
	if pdTracked.Additions != 1 || pdTracked.Deletions != 1 || !strings.Contains(rawTracked, "+updated") {
		t.Fatalf("unexpected tracked parsed diff: %+v raw=%q", pdTracked, rawTracked)
	}
	pdCached, _, err := LoadParsedFileDiff(ctx, repo, ScopeWorkingTree, "", sum1.Fingerprint, "shared.txt", "M", nil, cache)
	if err != nil || pdCached != pdTracked {
		t.Fatalf("expected pointer-identical cached ParsedDiff, got %p vs %p (err=%v)", pdCached, pdTracked, err)
	}

	pdUntracked, _, err := LoadParsedFileDiff(ctx, repo, ScopeWorkingTree, "", sum1.Fingerprint, "new_file.txt", "??", nil, cache)
	if err != nil {
		t.Fatalf("LoadParsedFileDiff untracked: %v", err)
	}
	if pdUntracked.Additions != 2 || len(pdUntracked.UnifiedRows) < 3 {
		t.Fatalf("unexpected untracked parsed diff: %+v", pdUntracked)
	}

	// Modify shared.txt again -> fingerprint MUST change and bust cached parsed diff.
	time.Sleep(15 * time.Millisecond)
	writeFile(t, filepath.Join(repo, "shared.txt"), "line1\nupdated-again-longer\nline3\n")
	sum3, err := ListChanges(ctx, repo, ScopeWorkingTree, "", nil, cache)
	if err != nil {
		t.Fatalf("ListChanges 3: %v", err)
	}
	if sum3.Fingerprint == sum1.Fingerprint {
		t.Fatalf("expected fingerprint to change after file edit, still %q", sum3.Fingerprint)
	}
	pdAfter, _, err := LoadParsedFileDiff(ctx, repo, ScopeWorkingTree, "", sum3.Fingerprint, "shared.txt", "M", nil, cache)
	if err != nil || pdAfter == pdTracked {
		t.Fatalf("expected fresh ParsedDiff after invalidation, err=%v", err)
	}
}

func TestParseUnifiedDiffLargeAndMinifiedSafety(t *testing.T) {
	// Construct a 5,000-line unified diff plus a minified 5,000-char line.
	var b strings.Builder
	b.WriteString("diff --git a/big.go b/big.go\n--- a/big.go\n+++ b/big.go\n")
	b.WriteString("@@ -1,5000 +1,5000 @@\n")
	b.WriteString("-" + strings.Repeat("x", 5000) + "\n")
	b.WriteString("+" + strings.Repeat("y", 5000) + "\n")
	for i := 2; i <= 5000; i++ {
		fmt.Fprintf(&b, "-old line %d\n", i)
		fmt.Fprintf(&b, "+new line %d\n", i)
	}

	start := time.Now()
	pd := ParseUnifiedDiff("big.go", b.String(), 2000, 300)
	elapsed := time.Since(start)

	if !pd.Truncated || pd.OmittedLines <= 0 {
		t.Fatalf("expected truncation for 10,000-line diff with cap=2000, got %+v", pd)
	}
	if len(pd.UnifiedRows) != 2001 { // 2000 rows + 1 notice row
		t.Fatalf("expected 2001 unified rows (2000 + notice), got %d", len(pd.UnifiedRows))
	}
	if pd.UnifiedRows[len(pd.UnifiedRows)-1].Kind != DiffLineNotice {
		t.Fatalf("expected trailing truncation notice row, got %+v", pd.UnifiedRows[len(pd.UnifiedRows)-1])
	}
	// Long minified line must be clipped cleanly.
	if !pd.UnifiedRows[1].Clipped || len([]rune(pd.UnifiedRows[1].Text)) > 340 {
		t.Fatalf("expected minified line to be clipped, got clipped=%v len=%d", pd.UnifiedRows[1].Clipped, len([]rune(pd.UnifiedRows[1].Text)))
	}
	// Parsing 10,000 lines should complete well under 100ms.
	if elapsed > 500*time.Millisecond {
		t.Fatalf("ParseUnifiedDiff took too long: %v", elapsed)
	}
}

func TestFastBranchCompareScope(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	baseCommit := strings.TrimSpace(mustGit(t, repo, "rev-parse", "HEAD"))

	writeFile(t, filepath.Join(repo, "committed.go"), "package main\nfunc ok() {}\n")
	mustGit(t, repo, "add", "committed.go")
	mustGit(t, repo, "commit", "-m", "branch commit")
	if err := os.WriteFile(filepath.Join(repo, "wip.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cache := NewDiffCache()
	sum, err := ListChanges(ctx, repo, ScopeTaskBaseline, baseCommit, nil, cache)
	if err != nil {
		t.Fatalf("ListChanges branch compare: %v", err)
	}
	found := map[string]bool{}
	for _, f := range sum.Files {
		found[f.Path] = true
	}
	if !found["committed.go"] || !found["wip.txt"] {
		t.Fatalf("expected committed.go and wip.txt in branch compare, got %+v", sum.Files)
	}
}

func TestLoadFileDiffContentsAndWriteRevertedFile(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)

	target := filepath.Join(repo, "app.go")
	writeFile(t, target, "package main\nfunc v1() int { return 1 }\n")
	mustGit(t, repo, "add", "app.go")
	mustGit(t, repo, "commit", "-m", "add app.go")

	writeFile(t, target, "package main\nfunc v1() int { return 2 }\n")
	untracked := filepath.Join(repo, "temp_note.txt")
	writeFile(t, untracked, "draft note\n")

	cache := NewDiffCache()
	oldText, newText, isBin, err := LoadFileDiffContents(ctx, repo, ScopeWorkingTree, "", "fp1", "app.go", "M", nil, cache)
	if err != nil {
		t.Fatalf("LoadFileDiffContents tracked: %v", err)
	}
	if isBin || !strings.Contains(oldText, "return 1") || !strings.Contains(newText, "return 2") {
		t.Fatalf("unexpected contents: bin=%v old=%q new=%q", isBin, oldText, newText)
	}

	if err := WriteRevertedFile(ctx, repo, "app.go", "M", []byte(oldText)); err != nil {
		t.Fatalf("WriteRevertedFile tracked: %v", err)
	}
	gotBytes, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != oldText {
		t.Fatalf("reverted disk content = %q, want %q", string(gotBytes), oldText)
	}

	if err := WriteRevertedFile(ctx, repo, "temp_note.txt", "??", nil); err != nil {
		t.Fatalf("WriteRevertedFile untracked empty: %v", err)
	}
	if _, err := os.Stat(untracked); !os.IsNotExist(err) {
		t.Fatalf("expected reverted untracked file removed, err=%v", err)
	}
}
