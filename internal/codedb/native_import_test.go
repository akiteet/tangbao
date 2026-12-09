package codedb_test

import (
	"context"
	"testing"

	"tangbao/internal/codedb"
)

func TestNativeImportRetriesAndOnlyReadsSourceOnceAfterSuccess(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	reads := 0
	source := func() (string, []codedb.LegacyProject, error) {
		reads++
		if reads == 1 {
			return "{", nil, nil
		}
		return "[]", []codedb.LegacyProject{{RootPath: t.TempDir()}}, nil
	}
	if err := db.ImportLegacyOnce(ctx, source); err == nil {
		t.Fatal("invalid legacy JSON accepted")
	}
	for i := 0; i < 2; i++ {
		if err := db.ImportLegacyOnce(ctx, source); err != nil {
			t.Fatal(err)
		}
	}
	projects, err := db.ListProjects(ctx)
	if err != nil || len(projects) != 1 || reads != 2 {
		t.Fatalf("projects=%v reads=%d err=%v", projects, reads, err)
	}
}
