package acphost

import (
	"encoding/json"
	"os"
	"path/filepath"
	"tangbao/acp"
	"testing"
)

func TestCatalogRestartPublishesBeforeDiscoveryCompletes(t *testing.T) {
	dir := t.TempDir()
	old := DetectedAgent{ID: "old", Kind: "acp", Available: true, Command: "old", SupportsACP: true}
	first := NewService(Deps{DataDir: dir, Discover: func(map[string]DetectedAgent) []DetectedAgent { return []DetectedAgent{old} }})
	if err := first.BrowseEngines(false, func([]EngineInfo) {}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	release := make(chan struct{})
	next := NewService(Deps{DataDir: dir, Discover: func(map[string]DetectedAgent) []DetectedAgent {
		<-release
		return []DetectedAgent{{ID: "new", Kind: "interactive", Command: "new", Available: true, SupportsTUI: true}}
	}})
	defer next.Close()
	observed := make(chan []EngineInfo, 2)
	done := make(chan error, 1)
	go func() { done <- next.BrowseEngines(false, func(list []EngineInfo) { observed <- list }) }()
	cached := <-observed
	entry, ok := next.resolveEngineForStart("old")
	close(release)
	if !ok || entry.Command != "old" {
		t.Fatalf("launcher published an unresolved engine: %+v", entry)
	}
	if len(cached) != 1 || cached[0].ID != "old" || !cached[0].SupportsACP {
		t.Fatalf("cached catalog: %+v", cached)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	latest := <-observed
	if len(latest) != 1 || latest[0].ID != "new" || !latest[0].SupportsTUI {
		t.Fatalf("refreshed catalog: %+v", latest)
	}
	if err := os.WriteFile(filepath.Join(dir, catalogFilename), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := next.BrowseEngines(false, func([]EngineInfo) {}); err == nil {
		t.Fatal("invalid snapshot accepted")
	}
	if err := next.BrowseEngines(true, func([]EngineInfo) {}); err != nil {
		t.Fatal(err)
	}
}

func TestCapabilityChoicesAreScopedAndExcludeSelections(t *testing.T) {
	dir, cwd := t.TempDir(), t.TempDir()
	s := NewService(Deps{DataDir: dir})
	defer s.Close()
	session := &acpSession{engineID: "engine", cwd: cwd}
	meta := ACPMetadata{Models: &ACPModels{CurrentModelID: "m", AvailableModels: []ACPModel{{ModelID: "m"}}},
		Modes: &ACPModes{CurrentModeID: "ask", AvailableModes: []ACPMode{{ID: "ask"}}}, AvailableCommands: json.RawMessage(`[{"name":"review"}]`)}
	opts := []ACPConfigOption{{ID: "effort", Category: "thought_level", Type: "select", Options: json.RawMessage(`[{"value":"low"}]`), CurrentValue: "low"},
		{ID: "private-config", Type: "select", CurrentValue: "secret"}}
	session.models, session.modes, session.commands, session.configOptions = meta.Models, meta.Modes, meta.AvailableCommands, opts
	if err := s.recordCapabilities(session); err != nil {
		t.Fatal(err)
	}
	cached, found, err := s.CachedCapabilities("engine", cwd)
	if err != nil || !found || len(cached.Models) != 1 || len(cached.Modes) != 1 || len(cached.Options) != 1 || cached.Options[0].CurrentValue != "" || string(cached.Commands) != string(meta.AvailableCommands) {
		t.Fatalf("choices: %+v, %t, %v", cached, found, err)
	}
	if _, found, err := s.CachedCapabilities("engine", t.TempDir()); err != nil || found {
		t.Fatalf("cross-workspace choices: %t, %v", found, err)
	}
	if _, found, err := s.CachedCapabilities("other", cwd); err != nil || found {
		t.Fatalf("cross-engine choices: %t, %v", found, err)
	}
}

func TestLateSessionCatalogReplacesPreviousChoices(t *testing.T) {
	dir := t.TempDir()
	s := NewService(Deps{DataDir: dir})
	defer s.Close()
	session := &acpSession{session: "s", engineID: "e", cwd: dir}
	session.applyConfigOptions(json.RawMessage(`{"configOptions":[{"id":"model","type":"select","options":[{"value":"old"}]}]}`))
	for _, params := range []string{
		`{"sessionId":"s","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"model","type":"select","options":[{"value":"new"}]}]}}`,
		`{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"review"}]}}`,
	} {
		s.emitUpdate(session, acp.Notification{Method: "session/update", Params: json.RawMessage(params)}, nil)
	}
	choices, found, err := s.CachedCapabilities("e", dir)
	if err != nil || !found || len(choices.Models) != 1 || choices.Models[0].ModelID != "new" || string(choices.Commands) != `[{"name":"review"}]` {
		t.Fatalf("cached choices %+v, error %v", choices, err)
	}
}
