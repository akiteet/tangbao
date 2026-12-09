package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestProjectOpenPersistsAndRestoresCurrent(t *testing.T) {
	state := &StateService{dir: t.TempDir()}
	root := filepath.Join(t.TempDir(), "workspace")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	service := NewProjectService(state)
	opened, err := service.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := service.Current(); got != opened {
		t.Fatalf("current = %#v, want %#v", got, opened)
	}
	restored := NewProjectService(state)
	if got := restored.Current(); got != opened {
		t.Fatalf("restored current = %#v, want %#v", got, opened)
	}
}

func TestProjectClearPersistsAndPreservesOtherState(t *testing.T) {
	state := &StateService{dir: t.TempDir()}
	initial, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	initial.Settings = map[string]any{"theme": "dark", "defaultEngine": "tangma"}
	initial.Providers = []map[string]any{{"id": "provider"}}
	initial.Sessions = []map[string]any{{"id": "chat"}}
	initial.PinnedOrder = []string{"chat"}
	initial.Layout = map[string]any{"sidebar": true}
	if _, err := state.Save(initial); err != nil {
		t.Fatal(err)
	}
	service := NewProjectService(state)
	roots := []string{t.TempDir(), t.TempDir()}
	for _, root := range roots {
		if _, err := service.Open(root); err != nil {
			t.Fatal(err)
		}
	}
	want, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	want.Projects = []map[string]any{}
	want.Settings["currentProjectPath"] = ""
	for _, count := range []int{2, 0} {
		if got, err := service.Clear(); err != nil || got != count {
			t.Fatalf("Clear() = %d, %v; want %d, nil", got, err, count)
		}
		got, err := state.Load()
		if err != nil {
			t.Fatal(err)
		}
		want.Revision = got.Revision
		if !reflect.DeepEqual(cloneState(got), cloneState(want)) {
			t.Fatalf("state after clear = %#v, want %#v", got, want)
		}
		if service.Current() != (Project{}) || NewProjectService(state).Current() != (Project{}) {
			t.Fatal("current project survived clear")
		}
		if list, err := service.List(); err != nil || len(list) != 0 {
			t.Fatalf("projects after clear = %#v, %v", list, err)
		}
	}
	for _, root := range roots {
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			t.Fatalf("project directory removed: %q, %v", root, err)
		}
	}
}

func TestEngineProjectPathMustBeRealDirectory(t *testing.T) {
	root := t.TempDir()
	service := &EngineService{state: &StateService{dir: t.TempDir()}}
	got, err := service.resolveProjectPath(root)
	if err != nil || got != root {
		t.Fatalf("resolveProjectPath(%q) = %q, %v", root, got, err)
	}
	if _, err := service.resolveProjectPath(""); err == nil {
		t.Fatal("empty project path accepted")
	}
	if _, err := service.resolveProjectPath(filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing project path accepted")
	}
}

func TestRendererStateSavePreservesHostProjectSelection(t *testing.T) {
	state := &StateService{dir: t.TempDir()}
	root := t.TempDir()
	_, err := NewProjectService(state).Open(root)
	if err != nil {
		t.Fatal(err)
	}
	first, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	_, err = state.Save(State{
		Revision: first.Revision,
		Settings: map[string]any{"defaultEngine": "tangma"},
		Projects: []map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	restored, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if restored.Settings["currentProjectPath"] != root || len(restored.Projects) != 1 || restored.Projects[0]["path"] != root {
		t.Fatalf("host project state was lost: %#v", restored)
	}
}
