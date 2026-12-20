package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tangbao/internal/indexdb"
	"tangbao/internal/tangma"
)

func TestStateRendererPreservesHostCollections(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"settings":{"theme":"dark","providers":[{"id":"host"}]},"providers":[{"id":"host"}],"projects":[{"name":"host"}],"sessions":[{"id":"host"}],"pinnedOrder":["host"]}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	service := &StateService{dir: dir}
	loaded, err := service.Load()
	if err != nil {
		t.Fatal(err)
	}
	// A bridge round trip cannot carry the internal host ownership marker.
	b, _ := json.Marshal(loaded)
	var renderer State
	if err := json.Unmarshal(b, &renderer); err != nil {
		t.Fatal(err)
	}
	renderer.Providers = []map[string]any{{"id": "other"}}
	renderer.Projects, renderer.Sessions = []map[string]any{}, []map[string]any{}
	renderer.PinnedOrder = []string{}
	renderer.Settings = map[string]any{"theme": "light", "providers": []any{}}
	got, err := service.Save(renderer)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Providers) != 1 || got.Providers[0]["id"] != "host" || len(got.Projects) != 1 || len(got.Sessions) != 1 || len(got.PinnedOrder) != 1 || len(got.Settings["providers"].([]any)) != 1 {
		t.Fatalf("host data lost: %#v", got)
	}
}

func TestStateKeyMergesAndStalePartitions(t *testing.T) {
	s := &StateService{dir: t.TempDir()}
	first, err := s.Save(State{Settings: map[string]any{"theme": "dark", "sound": true}, Layout: map[string]any{"width": 100}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	a.Settings["theme"] = "light"
	if _, err = s.Save(a); err != nil {
		t.Fatal(err)
	}
	b.Layout["width"] = 200
	if _, err = s.Save(b); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Save(State{Revision: first.Revision, Settings: map[string]any{"sound": false}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings["theme"] != "light" || got.Settings["sound"] != false || got.Layout["width"] != float64(200) {
		t.Fatalf("merge lost data: %#v", got)
	}
	if _, err = s.Save(State{Revision: first.Revision, Settings: map[string]any{"theme": "system"}}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("same-key conflict: %v", err)
	}
}

func TestStateHostCollectionsIndependent(t *testing.T) {
	s := &StateService{dir: t.TempDir()}
	a, _ := s.Load()
	b, _ := s.Load()
	a.Projects = []map[string]any{{"name": "p"}}
	b.Sessions = []map[string]any{{"id": "s"}}
	if _, err := s.saveProjects(a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.saveSessions(b); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Projects) != 1 || len(got.Sessions) != 1 {
		t.Fatalf("lost partition: %#v", got)
	}
}

func TestStateConcurrentIndependentKeys(t *testing.T) {
	s := &StateService{dir: t.TempDir()}
	base, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	go func() {
		_, err := s.Save(State{Revision: base.Revision, Settings: map[string]any{"one": 1}})
		results <- err
	}()
	go func() {
		_, err := s.Save(State{Revision: base.Revision, Layout: map[string]any{"two": 2}})
		results <- err
	}()
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings["one"] != float64(1) || got.Layout["two"] != float64(2) {
		t.Fatalf("lost concurrent write: %#v", got)
	}
}

func TestStateIndexDBPersistenceAndNoLegacyMigration(t *testing.T) {
	dir := t.TempDir()
	legacyJSON := `{"revision":7,"settings":{"theme":"light","legacyOnly":true},"providers":[{"id":"legacy-p"}],"projects":[{"path":"C:/legacy"}]}`
	legacyPath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	dbPath := filepath.Join(dir, "index.db")
	db, err := indexdb.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}

	state := &StateService{dir: dir, index: db}
	initial, err := state.Load()
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if initial.Revision != 0 || len(initial.Settings) != 0 || len(initial.Providers) != 0 || len(initial.Projects) != 0 {
		_ = db.Close()
		t.Fatalf("state.json was unexpectedly migrated into indexdb: %+v", initial)
	}

	secrets := &SecretsService{dir: dir, keys: newMemoryStore()}
	providers := NewProviderService(state, secrets)
	if _, err := providers.Upsert(ProviderConfig{
		ID: "p1", Name: "Primary", Kind: ProviderKindChatCompletions,
		BaseURL: "https://example.invalid/v1", Model: "m1", Enabled: true,
	}); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := providers.SetKey("p1", "sk-indexdb-secret"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}

	projectDir := t.TempDir()
	projects := NewProjectService(state)
	if _, err := projects.Open(projectDir); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}

	cur, err := state.Load()
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	cur.Settings["theme"] = "dark"
	if _, err := state.Save(cur); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}

	tm := tangma.NewService(tangma.Deps{StateDir: dir, Index: db})
	wantGrant := indexdb.Grant{
		Mode:  indexdb.AcceptEdits,
		Rules: []indexdb.GrantRule{{Tool: "write", PathPattern: "docs/*", Decision: indexdb.RuleAllow}},
	}
	if err := tm.SetCompanionGrant("alpha", wantGrant); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify old state.json was never overwritten when indexdb is active.
	rawLegacy, err := os.ReadFile(legacyPath)
	if err != nil || string(rawLegacy) != legacyJSON {
		t.Fatalf("legacy state.json was modified: %q, %v", rawLegacy, err)
	}

	// Reopen indexdb and verify keyed persistence of settings, providers, projects, grants, and secrets.
	db2, err := indexdb.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	state2 := &StateService{dir: dir, index: db2}
	providers2 := NewProviderService(state2, secrets)
	list, err := providers2.List()
	if err != nil || len(list) != 1 || list[0].ID != "p1" || !list[0].Configured {
		t.Fatalf("providers after reopen: %+v, %v", list, err)
	}
	cfg, key, err := providers2.engineConfig("p1")
	if err != nil || cfg.Model != "m1" || key != "sk-indexdb-secret" {
		t.Fatalf("engineConfig after reopen: %+v, %q, %v", cfg, key, err)
	}
	projects2 := NewProjectService(state2)
	if got := projects2.Current(); got.Path != projectDir {
		t.Fatalf("project after reopen: %+v, want %q", got, projectDir)
	}
	loaded2, err := state2.Load()
	if err != nil || loaded2.Settings["theme"] != "dark" || loaded2.Settings["legacyOnly"] != nil {
		t.Fatalf("settings after reopen: %+v, %v", loaded2, err)
	}
	gotGrant, err := db2.GetGrant(ctx, "alpha")
	if err != nil || gotGrant.Mode != indexdb.AcceptEdits || len(gotGrant.Rules) != 1 || gotGrant.Rules[0].PathPattern != "docs/*" {
		t.Fatalf("grant after reopen: %+v, %v", gotGrant, err)
	}
}

func TestMigrateLegacyCompanionsDir(t *testing.T) {
	dir := t.TempDir()
	legacyPersona := filepath.Join(dir, "baozis", "tangbao", "persona.md")
	if err := os.MkdirAll(filepath.Dir(legacyPersona), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPersona, []byte("legacy persona"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyCompanionsDir(dir); err != nil {
		t.Fatalf("migrateLegacyCompanionsDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "baozis")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected legacy baozis dir removed, stat err=%v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "companions", "tangbao", "persona.md"))
	if err != nil || string(got) != "legacy persona" {
		t.Fatalf("migrated persona = %q, err=%v", string(got), err)
	}

	// Re-running is a no-op, and existing companions dir is never clobbered.
	if err := os.MkdirAll(filepath.Join(dir, "baozis", "stale"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := migrateLegacyCompanionsDir(dir); err != nil {
		t.Fatalf("second migrateLegacyCompanionsDir: %v", err)
	}
	got2, err := os.ReadFile(filepath.Join(dir, "companions", "tangbao", "persona.md"))
	if err != nil || string(got2) != "legacy persona" {
		t.Fatalf("companions dir clobbered: %q, err=%v", string(got2), err)
	}
}

func TestStateMigrateLegacyCompanionOrderSetting(t *testing.T) {
	dir := t.TempDir()
	raw := `{"revision":2,"settings":{"native.ui.baoziOrder":["tangbao","coder"],"theme":"dark"}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	svc := &StateService{dir: dir}
	loaded, err := svc.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Revision != 3 {
		t.Fatalf("expected revision bumped to 3, got %d", loaded.Revision)
	}
	if _, legacyStillThere := loaded.Settings["native.ui.baoziOrder"]; legacyStillThere {
		t.Fatalf("legacy key native.ui.baoziOrder was not deleted: %#v", loaded.Settings)
	}
	order, ok := loaded.Settings["native.ui.companionOrder"].([]any)
	if !ok || len(order) != 2 || order[0] != "tangbao" || order[1] != "coder" {
		t.Fatalf("unexpected migrated native.ui.companionOrder: %#v", loaded.Settings["native.ui.companionOrder"])
	}

	// When native.ui.companionOrder is already present, preserve it and still drop legacy key.
	dir2 := t.TempDir()
	raw2 := `{"revision":1,"settings":{"native.ui.baoziOrder":["old"],"native.ui.companionOrder":["keep"]}}`
	if err := os.WriteFile(filepath.Join(dir2, "state.json"), []byte(raw2), 0600); err != nil {
		t.Fatal(err)
	}
	svc2 := &StateService{dir: dir2}
	loaded2, err := svc2.Load()
	if err != nil {
		t.Fatalf("Load 2: %v", err)
	}
	if _, legacyStillThere := loaded2.Settings["native.ui.baoziOrder"]; legacyStillThere {
		t.Fatalf("legacy key still present: %#v", loaded2.Settings)
	}
	order2, ok := loaded2.Settings["native.ui.companionOrder"].([]any)
	if !ok || len(order2) != 1 || order2[0] != "keep" {
		t.Fatalf("existing native.ui.companionOrder overwritten: %#v", loaded2.Settings["native.ui.companionOrder"])
	}
}
