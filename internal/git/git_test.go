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

func TestMarkBinaryEntriesFromNumstat(t *testing.T) {
	entries := []Entry{
		{Path: "README.md", Status: "M"},
		{Path: "assets/logo.bin", Status: "M"},
		{Path: "moved/data.bin", Status: "R"},
	}
	numstat := []byte("2\t1\tREADME.md\x00-\t-\tassets/logo.bin\x00-\t-\t\x00old/data.bin\x00moved/data.bin\x00")
	markBinaryEntriesFromNumstat(entries, numstat)
	if entries[0].IsBinary {
		t.Fatal("expected README.md IsBinary=false")
	}
	if !entries[1].IsBinary {
		t.Fatal("expected assets/logo.bin IsBinary=true")
	}
	if !entries[2].IsBinary {
		t.Fatal("expected renamed moved/data.bin IsBinary=true")
	}
}
