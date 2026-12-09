package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestApplySessionPatchesInReverseOrderAndOnConflict(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "letter.txt")
	patch := func(before, after string) string {
		return "diff --git a/letter.txt b/letter.txt\n--- a/letter.txt\n+++ b/letter.txt\n@@ -1 +1 @@\n-" + before + "\n+" + after + "\n"
	}
	patches := []string{patch("a", "b"), patch("b", "c")}
	for _, want := range []string{"c", "edited"} {
		if err := os.WriteFile(path, []byte(want+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		err := ApplySessionPatches(context.Background(), dir, patches, true)
		got, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if want == "c" && (err != nil || string(got) != "a\n") {
			t.Fatalf("reverse got %q, %v", got, err)
		}
		if want == "edited" && (err == nil || string(got) != "edited\n") {
			t.Fatalf("conflict got %q, %v", got, err)
		}
	}
}
