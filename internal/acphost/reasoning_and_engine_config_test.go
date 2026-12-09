package acphost

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestCapabilityChoicesReasoningEffortsForModel(t *testing.T) {
	choices := CapabilityChoices{
		Reasoning: map[string][]string{
			"gpt-5.3-codex":   {"low", "medium", "high", "xhigh"},
			"claude-opus-4-6": {"low", "medium", "high", "max"},
			"Claude-Sonnet-4": {"low", "medium", "high"},
		},
	}

	cases := []struct {
		model string
		want  []string
	}{
		{"gpt-5.3-codex", []string{"low", "medium", "high", "xhigh"}},
		{"GPT-5.3-CODEX", []string{"low", "medium", "high", "xhigh"}},
		{"openai/gpt-5.3-codex", []string{"low", "medium", "high", "xhigh"}},
		{"gpt-5.3-codex:high", []string{"low", "medium", "high", "xhigh"}},
		{"gpt-5.3-codex (high)", []string{"low", "medium", "high", "xhigh"}},
		{"claude-opus-4-6[1m]", []string{"low", "medium", "high", "max"}},
		{"anthropic/claude-sonnet-4[1m]", []string{"low", "medium", "high"}},
		{"unknown-model", nil},
		{"", nil},
	}
	for _, tc := range cases {
		got := choices.ReasoningEffortsForModel(tc.model)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ReasoningEffortsForModel(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func TestFilterEffortOptionsForModel(t *testing.T) {
	wideSession := []string{"minimal", "low", "medium", "high", "xhigh", "max"}

	// Priority 1: explicit per-model list is honored verbatim (even if model looks non-reasoning).
	if got := FilterEffortOptionsForModel("gpt-4o", []string{"low", "xhigh"}, wideSession); !reflect.DeepEqual(got, []string{"low", "xhigh"}) {
		t.Fatalf("explicit perModel = %v, want [low xhigh]", got)
	}

	// Known non-reasoning models return nil when only session-wide choices exist.
	for _, nonReasoning := range []string{"gpt-4o", "gpt-4.1", "claude-3-5-sonnet-20241022", "deepseek-chat", "openai/gpt-5-chat-latest"} {
		if got := FilterEffortOptionsForModel(nonReasoning, nil, wideSession); got != nil {
			t.Errorf("FilterEffortOptionsForModel(%q, nil, wide) = %v, want nil", nonReasoning, got)
		}
	}

	// Known reasoning models filter out unsupported tiers from session-wide choices.
	if got := FilterEffortOptionsForModel("claude-sonnet-4[1m]", nil, wideSession); !reflect.DeepEqual(got, []string{"low", "medium", "high"}) {
		t.Fatalf("claude-sonnet-4 filtered = %v, want [low medium high]", got)
	}
	if got := FilterEffortOptionsForModel("claude-opus-4-6[1m]", nil, wideSession); !reflect.DeepEqual(got, []string{"low", "medium", "high", "max"}) {
		t.Fatalf("claude-opus-4-6 filtered = %v, want [low medium high max]", got)
	}
	if got := FilterEffortOptionsForModel("gpt-5.3-codex", nil, wideSession); !reflect.DeepEqual(got, []string{"low", "medium", "high", "xhigh"}) {
		t.Fatalf("gpt-5.3-codex filtered = %v, want [low medium high xhigh]", got)
	}
	if got := FilterEffortOptionsForModel("gpt-5-mini", nil, wideSession); !reflect.DeepEqual(got, []string{"minimal", "low", "medium", "high"}) {
		t.Fatalf("gpt-5-mini filtered = %v, want [minimal low medium high]", got)
	}

	// Unknown custom model falls back to minimal universal ladder (low/medium/high)
	// while keeping neutral toggles like "off" if session provides them.
	if got := FilterEffortOptionsForModel("my-custom-model-v2", nil, []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}); !reflect.DeepEqual(got, []string{"off", "low", "medium", "high"}) {
		t.Fatalf("custom model filtered = %v, want [off low medium high]", got)
	}

	// No per-model and no session choices -> nil.
	if got := FilterEffortOptionsForModel("gpt-5.3-codex", nil, nil); got != nil {
		t.Fatalf("empty choices = %v, want nil", got)
	}
}

func TestBuiltinEngineDefaultsNormalizedAcrossAllStates(t *testing.T) {
	if len(builtinEngineSpecs) != 12 {
		t.Fatalf("expected 12 built-in engines, got %d", len(builtinEngineSpecs))
	}

	// 1. Uninstalled state: EVERY built-in engine still reports canonical non-empty
	// DefaultPath, non-nil DefaultArgs, non-empty DefaultTUICommand, non-nil DefaultTUIArgs.
	uninstalled := DetectAgents(func(string) string { return "" }, func(string, []string, time.Duration) bool { return false })
	for _, agent := range uninstalled {
		info := engineFromDetection(agent)
		if info.Available {
			t.Errorf("%s: unexpectedly available when uninstalled", info.ID)
		}
		if !info.Enabled {
			t.Errorf("%s: built-in engine should be enabled by default", info.ID)
		}
		if info.DefaultPath == "" {
			t.Errorf("%s: uninstalled DefaultPath is blank", info.ID)
		}
		if info.DefaultArgs == nil {
			t.Errorf("%s: uninstalled DefaultArgs is nil", info.ID)
		}
		if info.DefaultTUICommand == "" {
			t.Errorf("%s: uninstalled DefaultTUICommand is blank", info.ID)
		}
		if info.DefaultTUIArgs == nil {
			t.Errorf("%s: uninstalled DefaultTUIArgs is nil", info.ID)
		}
	}

	// 2. Interactive-only fallback state (CLI installed, ACP adapter missing) for claude-code, codex, pi:
	// Available=true, SupportsTUI=true, SupportsACP=false, DefaultPath remains the canonical ACP adapter
	// (NOT polluted by interactive CLI path), and DefaultTUICommand points to the detected TUI binary.
	interactivePaths := map[string]string{
		"claude": "/bin/claude",
		"codex":  "/bin/codex",
		"pi":     "/bin/pi",
	}
	interactive := DetectAgents(func(name string) string { return interactivePaths[name] }, func(string, []string, time.Duration) bool { return false })
	byID := make(map[string]EngineInfo, len(interactive))
	for _, a := range interactive {
		byID[a.ID] = engineFromDetection(a)
	}
	wantFallback := map[string]struct {
		wantAvailable bool
		defaultACP    string
		defaultTUI    string
	}{
		"claude-code": {true, "claude-agent-acp", "/bin/claude"},
		"codex":       {true, "codex-acp", "/bin/codex"},
		"pi":          {true, "pi-acp", "/bin/pi"},
	}
	for id, want := range wantFallback {
		info := byID[id]
		if info.Available != want.wantAvailable || info.SupportsACP || !info.SupportsTUI || info.Kind != "interactive" {
			t.Fatalf("%s interactive fallback state = %+v", id, info)
		}
		if info.DefaultPath != want.defaultACP {
			t.Errorf("%s DefaultPath = %q, want canonical ACP %q", id, info.DefaultPath, want.defaultACP)
		}
		if info.DefaultTUICommand != want.defaultTUI {
			t.Errorf("%s DefaultTUICommand = %q, want %q", id, info.DefaultTUICommand, want.defaultTUI)
		}
		if info.DefaultArgs == nil || info.DefaultTUIArgs == nil {
			t.Errorf("%s DefaultArgs=%#v DefaultTUIArgs=%#v must be non-nil", id, info.DefaultArgs, info.DefaultTUIArgs)
		}
	}
}

func TestSetEngineEnabledBuiltinAndCustomPersistenceAndFiltering(t *testing.T) {
	dir := t.TempDir()
	fakeCustomBin := filepath.Join(dir, "fake-custom")
	if err := os.WriteFile(fakeCustomBin, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	makeSvc := func() *Service {
		return newTestService(Deps{
			DataDir: dir,
			Discover: func(map[string]DetectedAgent) []DetectedAgent {
				return []DetectedAgent{
					{ID: "codex", Label: "Codex", Kind: "acp", Available: true, SupportsACP: true, Path: "/bin/codex-acp", Command: "/bin/codex-acp"},
					{ID: "qoder", Label: "Qoder CLI", Kind: "acp", Available: true, SupportsACP: true, Path: "/bin/qodercli", Command: "/bin/qodercli", LaunchArgs: []string{"--acp"}},
				}
			},
		})
	}

	svc := makeSvc()
	defer svc.Close()

	if err := svc.SaveCustomEngine(CustomEngineSpec{
		ID:      "my-custom",
		Label:   "My Custom",
		Command: fakeCustomBin,
		Enabled: true,
	}); err != nil {
		t.Fatalf("SaveCustomEngine: %v", err)
	}

	// Initially all 3 engines are enabled and returned by List().
	if got := len(svc.List()); got != 3 {
		t.Fatalf("initial List() len = %d, want 3", got)
	}

	// Disable unmodified built-in engine "codex" -> persists cleanly even without launch overrides!
	if err := svc.SetEngineEnabled("codex", false); err != nil {
		t.Fatalf("SetEngineEnabled(codex, false): %v", err)
	}
	// Disable custom engine "my-custom".
	if err := svc.SetEngineEnabled("my-custom", false); err != nil {
		t.Fatalf("SetEngineEnabled(my-custom, false): %v", err)
	}

	// ADE pickers (List, Detect, BrowseEngines, resolveEngineForStart) see ONLY enabled engine "qoder".
	enabledList := svc.List()
	if len(enabledList) != 1 || enabledList[0].ID != "qoder" || !enabledList[0].Enabled {
		t.Fatalf("List() after disabling = %+v, want only qoder", enabledList)
	}
	if _, ok := svc.resolveEngineForStart("codex"); ok {
		t.Fatal("resolveEngineForStart(codex) should return false when disabled")
	}
	if _, ok := svc.resolveEngineForStart("my-custom"); ok {
		t.Fatal("resolveEngineForStart(my-custom) should return false when disabled")
	}
	var browsed []EngineInfo
	if err := svc.BrowseEngines(true, func(list []EngineInfo) { browsed = list }); err != nil {
		t.Fatalf("BrowseEngines: %v", err)
	}
	if len(browsed) != 1 || browsed[0].ID != "qoder" {
		t.Fatalf("BrowseEngines after disabling = %+v, want only qoder", browsed)
	}

	// Settings listing (ListAll / DetectAll) returns ALL 3 engines with accurate Enabled flags.
	all := svc.ListAll()
	if len(all) != 3 {
		t.Fatalf("ListAll() len = %d, want 3: %+v", len(all), all)
	}
	allByID := map[string]EngineInfo{}
	for _, e := range all {
		allByID[e.ID] = e
	}
	if allByID["codex"].Enabled || allByID["codex"].HasOverride {
		t.Fatalf("disabled unmodified codex = %+v, want Enabled=false HasOverride=false", allByID["codex"])
	}
	if !allByID["qoder"].Enabled {
		t.Fatalf("qoder should remain Enabled=true: %+v", allByID["qoder"])
	}
	if allByID["my-custom"].Enabled || !allByID["my-custom"].Custom {
		t.Fatalf("disabled custom engine = %+v, want Enabled=false Custom=true", allByID["my-custom"])
	}

	// Verify persistence across a fresh Service instance.
	svc2 := makeSvc()
	defer svc2.Close()
	if got := svc2.List(); len(got) != 1 || got[0].ID != "qoder" {
		t.Fatalf("reopened List() = %+v, want only qoder", got)
	}
	if got := svc2.ListAll(); len(got) != 3 {
		t.Fatalf("reopened ListAll() len = %d, want 3", len(got))
	}

	// Re-enabling codex removes the now-empty override and restores it to List().
	if err := svc2.SetEngineEnabled("codex", true); err != nil {
		t.Fatalf("SetEngineEnabled(codex, true): %v", err)
	}
	if _, ok, err := svc2.GetBuiltinOverride("codex"); err != nil || ok {
		t.Fatalf("expected empty override to be cleaned up on re-enable, ok=%v err=%v", ok, err)
	}
	if got := len(svc2.List()); got != 2 {
		t.Fatalf("List() after re-enabling codex = %d, want 2", got)
	}

	// Disabling a built-in engine that has custom env preserves its launch override.
	if _, err := svc2.SaveBuiltinOverride(BuiltinEngineOverride{
		ID:  "qoder",
		Env: map[string]string{"FOO": "bar"},
	}); err != nil {
		t.Fatalf("SaveBuiltinOverride: %v", err)
	}
	if err := svc2.SetEngineEnabled("qoder", false); err != nil {
		t.Fatalf("SetEngineEnabled(qoder, false): %v", err)
	}
	ov, ok, err := svc2.GetBuiltinOverride("qoder")
	if err != nil || !ok || !ov.Disabled || ov.Env["FOO"] != "bar" {
		t.Fatalf("override after disabling qoder = %+v (ok=%v err=%v)", ov, ok, err)
	}
}
