package git

import (
	"strings"
	"testing"
)

func TestGitOutsideRepository(t *testing.T) {
	root := t.TempDir()
	if _, err := (Service{}).Status(root); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("Status outside a repository: %v", err)
	}
	if _, err := (Service{}).Diff(root, ""); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("Diff outside a repository: %v", err)
	}
}
