package acphost

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCustomEngineEnvProbeHelper(t *testing.T) {
	mode := os.Getenv("TANGBAO_CUSTOM_PROBE_HELPER")
	if mode == "" {
		return
	}
	bufio.NewScanner(os.Stdin).Scan()
	if mode == "require-env" {
		if os.Getenv("CUSTOM_ACP_TOKEN") != "secret-value" {
			fmt.Fprintln(os.Stderr, "missing CUSTOM_ACP_TOKEN")
			os.Exit(1)
		}
		fmt.Println(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
		os.Exit(0)
	}
	if mode == "rpc-error" {
		fmt.Println(`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"not an acp server"}}`)
		os.Exit(0)
	}
	os.Exit(1)
}

func TestCustomEngineCRUDAndPersistence(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Deps{
		DataDir:  dir,
		Discover: func(map[string]DetectedAgent) []DetectedAgent { return nil },
	})
	defer svc.Close()

	if got := svc.ListCustomEngines(); len(got) != 0 {
		t.Fatalf("expected empty custom engines, got %+v", got)
	}

	spec := CustomEngineSpec{
		ID:      "my-agent",
		Label:   "My Agent",
		Command: "my-agent-bin",
		Args:    []string{"--acp", "--verbose"},
		Env:     map[string]string{"FOO": "bar"},
		Icon:    "terminal",
		Enabled: true,
	}
	if err := svc.SaveCustomEngine(spec); err != nil {
		t.Fatalf("SaveCustomEngine: %v", err)
	}

	// Verify file written to exact expected filename.
	dataPath := filepath.Join(dir, CustomEnginesFilename)
	raw, err := os.ReadFile(dataPath)
	if err != nil {
		t.Fatalf("expected %s to exist: %v", dataPath, err)
	}
	var persisted []CustomEngineSpec
	if err := json.Unmarshal(raw, &persisted); err != nil || len(persisted) != 1 || persisted[0].ID != "my-agent" {
		t.Fatalf("unexpected persisted JSON: %s (%v)", string(raw), err)
	}

	// Update existing engine in place.
	spec.Label = "My Agent v2"
	spec.Enabled = false
	if err := svc.SaveCustomEngine(spec); err != nil {
		t.Fatalf("SaveCustomEngine update: %v", err)
	}

	// Reload from a fresh Service instance using the same DataDir.
	svc2 := NewService(Deps{
		DataDir:  dir,
		Discover: func(map[string]DetectedAgent) []DetectedAgent { return nil },
	})
	defer svc2.Close()

	list := svc2.ListCustomEngines()
	if len(list) != 1 || list[0].Label != "My Agent v2" || list[0].Enabled {
		t.Fatalf("reloaded custom engines = %+v", list)
	}

	// Mutating returned slice/map must not mutate internal state.
	list[0].Args[0] = "tampered"
	list[0].Env["FOO"] = "tampered"
	again := svc2.ListCustomEngines()
	if again[0].Args[0] != "--acp" || again[0].Env["FOO"] != "bar" {
		t.Fatalf("caller mutation leaked into cache: %+v", again[0])
	}

	// Delete engine.
	if err := svc2.DeleteCustomEngine("my-agent"); err != nil {
		t.Fatalf("DeleteCustomEngine: %v", err)
	}
	if err := svc2.DeleteCustomEngine("my-agent"); err == nil {
		t.Fatal("expected deleting missing custom engine to return error")
	}
	if got := svc2.ListCustomEngines(); len(got) != 0 {
		t.Fatalf("expected empty after delete, got %+v", got)
	}
}

func TestCustomEngineValidation(t *testing.T) {
	svc := NewService(Deps{DataDir: t.TempDir()})
	defer svc.Close()

	cases := []struct {
		name string
		spec CustomEngineSpec
	}{
		{"empty-id", CustomEngineSpec{ID: "", Label: "A", Command: "cmd"}},
		{"bad-id-chars", CustomEngineSpec{ID: "bad id!", Label: "A", Command: "cmd"}},
		{"builtin-collision-claude", CustomEngineSpec{ID: "claude-code", Label: "A", Command: "cmd"}},
		{"builtin-collision-omp", CustomEngineSpec{ID: "omp", Label: "A", Command: "cmd"}},
		{"builtin-collision-pi", CustomEngineSpec{ID: "pi", Label: "A", Command: "cmd"}},
		{"builtin-collision-codebuddy", CustomEngineSpec{ID: "codebuddy", Label: "A", Command: "cmd"}},
		{"builtin-collision-qodercn", CustomEngineSpec{ID: "qodercn", Label: "A", Command: "cmd"}},
		{"builtin-collision-native", CustomEngineSpec{ID: "native", Label: "A", Command: "cmd"}},
		{"empty-label", CustomEngineSpec{ID: "custom-1", Label: "   ", Command: "cmd"}},
		{"empty-command", CustomEngineSpec{ID: "custom-1", Label: "A", Command: "  "}},
		{"bad-env-key", CustomEngineSpec{ID: "custom-1", Label: "A", Command: "cmd", Env: map[string]string{"A=B": "1"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := svc.SaveCustomEngine(tc.spec); err == nil {
				t.Fatalf("SaveCustomEngine(%s) unexpectedly succeeded", tc.name)
			}
		})
	}
}

func TestCustomEngineTestHandshake(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(Deps{DataDir: t.TempDir()})
	defer svc.Close()

	// Valid handshake with custom env passed through.
	if err := svc.TestCustomEngine(CustomEngineSpec{
		Command: exe,
		Args:    []string{"-test.run=^TestCustomEngineEnvProbeHelper$"},
		Env: map[string]string{
			"TANGBAO_CUSTOM_PROBE_HELPER": "require-env",
			"CUSTOM_ACP_TOKEN":            "secret-value",
		},
	}); err != nil {
		t.Fatalf("TestCustomEngine valid failed: %v", err)
	}

	// Missing required env causes process exit -> clear Chinese error.
	if err := svc.TestCustomEngine(CustomEngineSpec{
		Command: exe,
		Args:    []string{"-test.run=^TestCustomEngineEnvProbeHelper$"},
		Env:     map[string]string{"TANGBAO_CUSTOM_PROBE_HELPER": "require-env"},
	}); err == nil || !strings.Contains(err.Error(), "ACP") {
		t.Fatalf("expected clear ACP error on failure, got: %v", err)
	}

	// RPC error returned by peer.
	if err := svc.TestCustomEngine(CustomEngineSpec{
		Command: exe,
		Args:    []string{"-test.run=^TestCustomEngineEnvProbeHelper$"},
		Env:     map[string]string{"TANGBAO_CUSTOM_PROBE_HELPER": "rpc-error"},
	}); err == nil || !strings.Contains(err.Error(), "not an acp server") {
		t.Fatalf("expected RPC error detail, got: %v", err)
	}

	// Missing executable.
	if err := svc.TestCustomEngine(CustomEngineSpec{
		Command: "definitely-not-a-real-binary-tangbao-xyz",
	}); err == nil || !strings.Contains(err.Error(), "找不到可执行文件") {
		t.Fatalf("expected missing executable Chinese error, got: %v", err)
	}
}

func TestCustomEngineMergedIntoDetectListAndStartSession(t *testing.T) {
	t.Setenv("TANGBAO_MUX_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	svc := newTestService(Deps{
		DataDir:  dir,
		Discover: func(map[string]DetectedAgent) []DetectedAgent { return nil },
	})
	defer svc.Close()

	if err := svc.SaveCustomEngine(CustomEngineSpec{
		ID:      "my-custom-acp",
		Label:   "My Custom ACP",
		Command: exe,
		Args:    []string{"-test.run=^TestACPMuxAdapter$"},
		Icon:    "spark",
		Enabled: true,
	}); err != nil {
		t.Fatalf("SaveCustomEngine enabled: %v", err)
	}
	if err := svc.SaveCustomEngine(CustomEngineSpec{
		ID:      "disabled-custom",
		Label:   "Disabled",
		Command: exe,
		Enabled: false,
	}); err != nil {
		t.Fatalf("SaveCustomEngine disabled: %v", err)
	}

	engines := svc.Detect()
	if len(engines) != 1 {
		t.Fatalf("expected 1 enabled custom engine, got %+v", engines)
	}
	if engines[0].ID != "my-custom-acp" || !engines[0].Custom || !engines[0].Available || engines[0].Kind != "acp" || engines[0].Icon != "spark" {
		t.Fatalf("unexpected custom EngineInfo: %+v", engines[0])
	}

	// CheckUpdatesFor should classify custom engines cleanly.
	updates, err := svc.CheckUpdatesFor(engines)
	if err != nil || len(updates) != 1 || updates[0].Status != "custom" {
		t.Fatalf("CheckUpdatesFor custom = %+v, %v", updates, err)
	}

	// StartSession should be able to launch the custom ACP engine.
	cwd := t.TempDir()
	if _, err := svc.StartSession("custom-tab", cwd, "my-custom-acp", ""); err != nil {
		t.Fatalf("StartSession custom engine: %v", err)
	}
	if err := svc.Send("custom-tab", "hello", nil); err != nil {
		t.Fatalf("Send to custom engine: %v", err)
	}
}

func TestDeleteCustomEngineStopsRunningPoolAndPreventsResurrection(t *testing.T) {
	t.Setenv("TANGBAO_MUX_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	svc := newTestService(Deps{
		DataDir:  t.TempDir(),
		Discover: func(map[string]DetectedAgent) []DetectedAgent { return nil },
	})
	defer svc.Close()

	if err := svc.SaveCustomEngine(CustomEngineSpec{
		ID:      "temp-custom",
		Label:   "Temp Custom",
		Command: exe,
		Args:    []string{"-test.run=^TestACPMuxAdapter$"},
		Enabled: true,
	}); err != nil {
		t.Fatalf("SaveCustomEngine: %v", err)
	}

	cwd := t.TempDir()
	if _, err := svc.StartSession("custom-tab-del", cwd, "temp-custom", ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if !svc.HasSession("custom-tab-del") {
		t.Fatal("expected custom session to be active before delete")
	}
	if _, running := svc.runningACPEngines()["temp-custom"]; !running {
		t.Fatal("expected temp-custom to be reported running before delete")
	}

	if err := svc.DeleteCustomEngine("temp-custom"); err != nil {
		t.Fatalf("DeleteCustomEngine: %v", err)
	}
	if svc.HasSession("custom-tab-del") {
		t.Fatal("expected deleted custom engine session to be stopped")
	}
	if _, running := svc.runningACPEngines()["temp-custom"]; running {
		t.Fatal("deleted custom engine still present in runningACPEngines()")
	}
	for _, entry := range svc.Detect() {
		if entry.ID == "temp-custom" {
			t.Fatalf("deleted custom engine resurrected in Detect(): %+v", entry)
		}
	}
	for _, entry := range svc.List() {
		if entry.ID == "temp-custom" {
			t.Fatalf("deleted custom engine resurrected in List(): %+v", entry)
		}
	}
}

func TestCustomEngineVersionArgsAllowlist(t *testing.T) {
	svc := NewService(Deps{DataDir: t.TempDir()})
	defer svc.Close()

	for _, allowed := range [][]string{{"--version"}, {"-v"}, {"-V"}, {"-version"}, {"version"}, nil} {
		spec, err := ValidateCustomEngineSpec(CustomEngineSpec{
			ID:          "safe-ver",
			Label:       "Safe Ver",
			Command:     "my-bin",
			VersionArgs: allowed,
		})
		if err != nil {
			t.Fatalf("ValidateCustomEngineSpec(%v) failed: %v", allowed, err)
		}
		if len(allowed) > 0 && (len(spec.VersionArgs) != 1 || spec.VersionArgs[0] != allowed[0]) {
			t.Fatalf("unexpected VersionArgs = %v", spec.VersionArgs)
		}
	}

	for _, unsafe := range [][]string{
		{"-e", "process.exit(1)"},
		{"-c", "echo pwned"},
		{"--eval", "console.log(1)"},
		{"--version", "-e"},
		{"--exec=calc"},
		{"-h"},
	} {
		if _, err := ValidateCustomEngineSpec(CustomEngineSpec{
			ID:          "unsafe-ver",
			Label:       "Unsafe Ver",
			Command:     "my-bin",
			VersionArgs: unsafe,
		}); err == nil {
			t.Fatalf("ValidateCustomEngineSpec unexpectedly allowed VersionArgs %v", unsafe)
		}
	}

	// Defense in depth: detectCustomEngineVersion must refuse unsafe VersionArgs even if bypassed in struct.
	script := filepath.Join(t.TempDir(), "probe.cmd")
	_ = os.WriteFile(script, []byte("@echo 1.2.3\r\n"), 0755)
	if v := detectCustomEngineVersion(CustomEngineSpec{
		ID:          "unsafe-direct",
		VersionArgs: []string{"-e", "echo 9.9.9"},
	}, script); v != "" {
		t.Fatalf("detectCustomEngineVersion ran unsafe VersionArgs and returned %q", v)
	}
}
