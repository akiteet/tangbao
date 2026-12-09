package codediff

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustGit(t, dir, "init")
	mustGit(t, dir, "config", "user.email", "test@example.com")
	mustGit(t, dir, "config", "user.name", "Test User")
	writeFile(t, filepath.Join(dir, "README.md"), "# Project\nv1\n")
	writeFile(t, filepath.Join(dir, "shared.txt"), "line1\nbase\nline3\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-m", "initial")
	return dir
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestTurnAttributionFiltersUpstreamMergeOnlyFiles(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)

	// Create an upstream branch that adds upstream.txt and edits shared.txt.
	mustGit(t, repo, "checkout", "-b", "upstream")
	writeFile(t, filepath.Join(repo, "upstream.txt"), "from-upstream-only\n")
	writeFile(t, filepath.Join(repo, "shared.txt"), "line1\nupstream-version\nline3\n")
	mustGit(t, repo, "add", ".")
	mustGit(t, repo, "commit", "-m", "upstream changes")

	// Return to main branch and make a conflicting local commit on shared.txt.
	mustGit(t, repo, "checkout", "-")
	writeFile(t, filepath.Join(repo, "shared.txt"), "line1\nlocal-version\nline3\n")
	mustGit(t, repo, "add", "shared.txt")
	mustGit(t, repo, "commit", "-m", "local shared edit")

	// Capture turn start boundary.
	before, err := CaptureTurnBoundary(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureTurnBoundary before: %v", err)
	}

	// Merge upstream: causes conflict on shared.txt, brings in upstream.txt cleanly.
	mergeCmd := exec.Command("git", "-C", repo, "merge", "upstream")
	_ = mergeCmd.Run() // expected non-zero exit due to conflict on shared.txt

	// Resolve conflict in shared.txt and commit merge.
	writeFile(t, filepath.Join(repo, "shared.txt"), "line1\nresolved-local+upstream\nline3\n")
	mustGit(t, repo, "add", "shared.txt")
	mustGit(t, repo, "commit", "--no-edit")

	// Also make a local uncommitted edit to README.md during the turn.
	writeFile(t, filepath.Join(repo, "README.md"), "# Project\nv2-local-edit\n")

	after, err := CaptureTurnBoundary(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureTurnBoundary after: %v", err)
	}

	res, err := ComputeDiff(ctx, DiffRequest{
		Cwd:   repo,
		Scope: ScopeTurnAttributed,
		Turn: &TurnAttributionInput{
			Cwd:              repo,
			Before:           before,
			After:            after,
			IsolatedWorktree: true,
		},
	})
	if err != nil {
		t.Fatalf("ComputeDiff turn attributed: %v", err)
	}
	if res.Degraded {
		t.Fatalf("expected Degraded=false in isolated worktree, got reason=%q", res.DegradedReason)
	}

	got := make(map[string]bool)
	for _, f := range res.Files {
		got[f.Path] = true
	}
	if !got["README.md"] {
		t.Fatalf("expected README.md in attributed files, got %+v", res.Files)
	}
	if !got["shared.txt"] {
		t.Fatalf("expected conflict-resolved shared.txt in attributed files, got %+v", res.Files)
	}
	if got["upstream.txt"] {
		t.Fatalf("upstream.txt was brought in solely by merge and MUST be excluded, got %+v", res.Files)
	}
}

func TestTurnAttributionHonestDegradationOnSharedDirectoryExternalEdits(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)

	before, err := CaptureTurnBoundary(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureTurnBoundary before: %v", err)
	}

	// Tool wrote README.md; an external editor edited shared.txt without tool evidence.
	writeFile(t, filepath.Join(repo, "README.md"), "# Project\ntool-edit\n")
	writeFile(t, filepath.Join(repo, "shared.txt"), "external-editor-change\n")

	after, err := CaptureTurnBoundary(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureTurnBoundary after: %v", err)
	}

	res, err := ComputeDiff(ctx, DiffRequest{
		Cwd:   repo,
		Scope: ScopeTurnAttributed,
		Turn: &TurnAttributionInput{
			Cwd:              repo,
			Before:           before,
			After:            after,
			ToolWritePaths:   []string{"README.md"},
			IsolatedWorktree: false, // shared directory
		},
	})
	if err != nil {
		t.Fatalf("ComputeDiff shared dir: %v", err)
	}
	if !res.Degraded || res.DegradedReason == "" {
		t.Fatalf("expected Degraded=true with reason, got %+v", res)
	}
	if len(res.Files) != 1 || res.Files[0].Path != "README.md" || res.Files[0].Tier != TierToolEvidence {
		t.Fatalf("expected only README.md as TierToolEvidence, got %+v", res.Files)
	}
	if len(res.UnattributedFiles) != 1 || res.UnattributedFiles[0].Path != "shared.txt" || res.UnattributedFiles[0].Tier != TierUnattributed {
		t.Fatalf("expected shared.txt in UnattributedFiles, got %+v", res.UnattributedFiles)
	}
}

func TestTaskBaselineAndWorkingTreeScopesPreserveRealIndex(t *testing.T) {
	ctx := context.Background()
	repo := initRepo(t)
	baseCommit := strings.TrimSpace(mustGit(t, repo, "rev-parse", "HEAD"))

	// Make a commit on top of baseCommit, plus an untracked file and a binary file.
	writeFile(t, filepath.Join(repo, "README.md"), "# Project\ncommitted-on-task\n")
	mustGit(t, repo, "add", "README.md")
	mustGit(t, repo, "commit", "-m", "task commit")

	writeFile(t, filepath.Join(repo, "untracked.txt"), "hello-untracked\n")
	if err := os.WriteFile(filepath.Join(repo, "bin.dat"), []byte{0x00, 0x01, 0x02, 0xff}, 0o644); err != nil {
		t.Fatalf("write bin.dat: %v", err)
	}

	indexBefore, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatalf("read index before: %v", err)
	}

	baseRes, err := ComputeDiff(ctx, DiffRequest{
		Cwd:        repo,
		Scope:      ScopeTaskBaseline,
		BaseCommit: baseCommit,
	})
	if err != nil {
		t.Fatalf("ScopeTaskBaseline: %v", err)
	}
	paths := make(map[string]FileChange)
	for _, f := range baseRes.Files {
		paths[f.Path] = f
	}
	if _, ok := paths["README.md"]; !ok {
		t.Fatalf("ScopeTaskBaseline missing committed README.md: %+v", baseRes.Files)
	}
	if _, ok := paths["untracked.txt"]; !ok {
		t.Fatalf("ScopeTaskBaseline missing untracked.txt: %+v", baseRes.Files)
	}
	if bin, ok := paths["bin.dat"]; !ok || !bin.IsBinary {
		t.Fatalf("ScopeTaskBaseline expected binary flag on bin.dat: %+v", bin)
	}

	wtRes, err := ComputeDiff(ctx, DiffRequest{
		Cwd:   repo,
		Scope: ScopeWorkingTree,
	})
	if err != nil {
		t.Fatalf("ScopeWorkingTree: %v", err)
	}
	for _, f := range wtRes.Files {
		if f.Path == "README.md" {
			t.Fatalf("ScopeWorkingTree should not include already-committed README.md")
		}
	}

	indexAfter, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatalf("read index after: %v", err)
	}
	if !bytes.Equal(indexBefore, indexAfter) {
		t.Fatalf("real .git/index was modified by ComputeDiff")
	}
}

func TestNonGitDirectoryDiffAndTurnAttribution(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "keep.txt"), "v1\n")
	writeFile(t, filepath.Join(dir, "remove.txt"), "bye\n")

	before, err := CaptureTurnBoundary(ctx, dir)
	if err != nil {
		t.Fatalf("CaptureTurnBoundary non-git before: %v", err)
	}
	if before.IsGit {
		t.Fatalf("expected IsGit=false")
	}

	// Modify keep.txt (tool), delete remove.txt (external), add added.txt (tool).
	writeFile(t, filepath.Join(dir, "keep.txt"), "v2\n")
	_ = os.Remove(filepath.Join(dir, "remove.txt"))
	writeFile(t, filepath.Join(dir, "added.txt"), "new-file\n")

	wtRes, err := ComputeDiff(ctx, DiffRequest{
		Cwd:           dir,
		Scope:         ScopeWorkingTree,
		PlainBaseline: &before,
	})
	if err != nil {
		t.Fatalf("non-git ScopeWorkingTree: %v", err)
	}
	if wtRes.IsGit || len(wtRes.Files) != 3 {
		t.Fatalf("expected 3 non-git changes, got %+v", wtRes.Files)
	}

	after, err := CaptureTurnBoundary(ctx, dir)
	if err != nil {
		t.Fatalf("CaptureTurnBoundary non-git after: %v", err)
	}
	turnRes, err := ComputeDiff(ctx, DiffRequest{
		Cwd:   dir,
		Scope: ScopeTurnAttributed,
		Turn: &TurnAttributionInput{
			Cwd:            dir,
			Before:         before,
			After:          after,
			ToolWritePaths: []string{"keep.txt", "added.txt"},
		},
	})
	if err != nil {
		t.Fatalf("non-git ScopeTurnAttributed: %v", err)
	}
	if !turnRes.Degraded || len(turnRes.Files) != 2 || len(turnRes.UnattributedFiles) != 1 || turnRes.UnattributedFiles[0].Path != "remove.txt" {
		t.Fatalf("unexpected non-git turn attribution: %+v", turnRes)
	}
}

func TestReanchorCommentExactRelocatedAmbiguousAndDeleted(t *testing.T) {
	orig := "line1\nfunc foo() {\n\treturn 1\n}\nline5\n"
	snippet := "func foo() {\n\treturn 1\n}"
	input := AnchorInput{
		FilePath:    "foo.go",
		StartLine:   2,
		EndLine:     4,
		Snippet:     snippet,
		SnippetHash: HashSnippet(snippet),
	}

	// 1. Exact match.
	exact := ReanchorComment(input, orig)
	if exact.State != AnchorExact || exact.NewStartLine != 2 || exact.NewEndLine != 4 {
		t.Fatalf("expected AnchorExact L2-L4, got %+v", exact)
	}

	// 2. Relocated down by 3 lines.
	shifted := "a\nb\nc\n" + orig
	reloc := ReanchorComment(input, shifted)
	if reloc.State != AnchorRelocated || reloc.NewStartLine != 5 || reloc.NewEndLine != 7 {
		t.Fatalf("expected AnchorRelocated L5-L7, got %+v", reloc)
	}

	// 3. Ambiguous duplicate match after lines shifted -> stale, never mis-attached.
	dup := "header1\nheader2\nheader3\n" + snippet + "\nmiddle\n" + snippet + "\nfooter\n"
	amb := ReanchorComment(input, dup)
	if amb.State != AnchorStale || amb.OriginalSnippet != snippet {
		t.Fatalf("expected AnchorStale on ambiguous duplicate, got %+v", amb)
	}

	// 4. Deleted/modified snippet -> stale preserving original snippet.
	deleted := "line1\nfunc bar() {}\n"
	stale := ReanchorComment(input, deleted)
	if stale.State != AnchorStale || stale.OriginalSnippet != snippet {
		t.Fatalf("expected AnchorStale on deleted code, got %+v", stale)
	}

	// 5. BuildReviewHandoffPrompt formats comments cleanly.
	prompt := BuildReviewHandoffPrompt([]ReviewCommentItem{
		{
			ID:          "c1",
			FilePath:    "foo.go",
			StartLine:   5,
			EndLine:     7,
			Snippet:     snippet,
			Body:        "Handle error return instead of ignoring it.",
			AnchorState: AnchorRelocated,
		},
	}, ScopeTurnAttributed, "go test ./... passed")
	for _, want := range []string{"turn_attributed", "go test ./... passed", "foo.go:L5-L7", "func foo()", "Handle error return"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("handoff prompt missing %q:\n%s", want, prompt)
		}
	}
}
