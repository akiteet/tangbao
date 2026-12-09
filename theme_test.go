package main

import (
	"testing"

	"github.com/egoist/mygo"
)

func TestThemeServicePersistsAndApplies(t *testing.T) {
	state := &StateService{dir: t.TempDir()}
	initial, err := state.Save(State{Settings: map[string]any{"soundEnabled": true}, Layout: map[string]any{"sidebarWidth": 288}})
	if err != nil {
		t.Fatal(err)
	}
	var applied []mygo.ThemeSource
	service := &ThemeService{state: state, apply: func(source mygo.ThemeSource) { applied = append(applied, source) }}
	for _, mode := range []string{"dark", "light", "system"} {
		revision, err := service.SetMode(mode)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := (&StateService{dir: state.dir}).Load()
		if err != nil {
			t.Fatal(err)
		}
		if revision <= initial.Revision || stored.Revision != revision || stored.Settings["theme"] != mode || stored.Layout["theme"] != mode || persistedTheme(stored) != mygo.ThemeSource(mode) {
			t.Fatalf("mode %q: revision %d, state %#v", mode, revision, stored)
		}
		if stored.Settings["soundEnabled"] != true || stored.Layout["sidebarWidth"] != float64(288) {
			t.Fatal("unrelated preferences lost")
		}
	}
	if len(applied) != 3 || applied[0] != mygo.ThemeDark || applied[1] != mygo.ThemeLight || applied[2] != mygo.ThemeSystem {
		t.Fatalf("applied: %v", applied)
	}
	if _, err := service.SetMode("invalid"); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if len(applied) != 3 {
		t.Fatal("invalid mode applied")
	}
}

func TestPersistedThemeFallback(t *testing.T) {
	if got := persistedTheme(State{Settings: map[string]any{"theme": "invalid"}, Layout: map[string]any{"theme": "dark"}}); got != mygo.ThemeDark {
		t.Fatal(got)
	}
	if got := persistedTheme(State{}); got != mygo.ThemeSystem {
		t.Fatal(got)
	}
}
