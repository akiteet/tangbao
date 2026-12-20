package tangma

import (
	"testing"
)

func TestAllSessionMetadataBatch(t *testing.T) {
	dir := t.TempDir()
	mainTab := "companion:demo:main"
	sideA := "companion:demo:side-a"
	sideB := "companion:demo:side-b"
	otherTab := "code-tab-1"

	if err := UpdateSessionMetadata(dir, mainTab, "", "主对话", "p1", "m1"); err != nil {
		t.Fatalf("update main: %v", err)
	}
	if err := UpdateSessionMetadata(dir, sideA, "", "分支 A", "p1", "m1"); err != nil {
		t.Fatalf("update sideA: %v", err)
	}
	if err := UpdateSessionMetadata(dir, otherTab, "/repo", "独立会话", "p2", "m2"); err != nil {
		t.Fatalf("update otherTab: %v", err)
	}

	got := AllSessionMetadata(dir, []string{mainTab, sideA, sideB, otherTab, ""})
	if len(got) != 3 {
		t.Fatalf("len(AllSessionMetadata) = %d, want 3: %+v", len(got), got)
	}
	if got[mainTab].Title != "主对话" || got[sideA].Title != "分支 A" || got[otherTab].Title != "独立会话" {
		t.Fatalf("unexpected metadata map: %+v", got)
	}
	if _, ok := got[sideB]; ok {
		t.Fatalf("expected missing tab %q omitted", sideB)
	}
	if AllSessionMetadata("", []string{mainTab}) != nil {
		t.Fatal("expected nil for empty stateDir")
	}
	if AllSessionMetadata(dir, nil) != nil {
		t.Fatal("expected nil for empty tabIDs")
	}
}
