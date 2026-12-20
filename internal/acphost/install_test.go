package acphost

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEngineInstallRejectsUnlistedID(t *testing.T) {
	for _, id := range []string{"", "gemini", "gemini-cli", "qwen-code", "antigravity", "@zed-industries/codex-acp", "codex;echo unsafe"} {
		if _, err := (&Service{}).Install(id); err == nil {
			t.Fatalf("Install(%q) accepted an unlisted engine", id)
		}
	}
}

func TestEngineInstallPackagesHaveValidMetadata(t *testing.T) {
	for id, pkg := range engineInstallPackages {
		if !IsBuiltinEngineID(id) {
			t.Fatalf("engineInstallPackages[%q] is not a built-in engine ID", id)
		}
		if packageExecutableNames[pkg] == "" {
			t.Fatalf("packageExecutableNames missing executable for %q (%q)", id, pkg)
		}
		allowed := engineAllowedPackages[id]
		found := false
		for _, p := range allowed {
			if p == pkg {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("engineAllowedPackages[%q] does not include install package %q", id, pkg)
		}
	}
}

func TestEngineInstallNpmShim(t *testing.T) {
	dir := t.TempDir()
	name, script := "npm", "#!/bin/sh\nprintf '%s\\n' \"$@\"\n"
	if runtime.GOOS == "windows" {
		name, script = "npm.cmd", "@echo off\r\nfor %%A in (%*) do echo %%A\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("LOCALAPPDATA", dir)
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("BUN_INSTALL", "")
	t.Setenv("BUN_INSTALL_BIN", "")
	t.Setenv("USERPROFILE", dir)
	t.Setenv("HOME", dir)

	for id := range engineInstallPackages {
		wantPkgs := engineDefaultInstallPackages(id)
		wantArgs := packageInstallArgsForMany("npm", wantPkgs)
		svc := newTestService(Deps{
			DataDir: t.TempDir(),
			Discover: func(map[string]DetectedAgent) []DetectedAgent {
				return []DetectedAgent{{ID: id, Label: builtinEngineLabel(id), Available: false}}
			},
		})
		result, err := svc.Install(id)
		_ = svc.Close()
		if err != nil {
			t.Fatalf("Install(%q): %v", id, err)
		}
		got := strings.Fields(result.Output)
		if len(got) != len(wantArgs) {
			t.Fatalf("Install(%q) arguments = %v, want %v", id, got, wantArgs)
		}
		for i := range wantArgs {
			if got[i] != wantArgs[i] {
				t.Fatalf("Install(%q) arg[%d] = %q, want %q (all=%v)", id, i, got[i], wantArgs[i], got)
			}
		}
	}
}

func TestTwoLayerInstallMissingAdapterOnlyAndCLIOnly(t *testing.T) {
	dir := t.TempDir()
	name, script := "npm", "#!/bin/sh\nprintf '%s\\n' \"$@\"\n"
	if runtime.GOOS == "windows" {
		name, script = "npm.cmd", "@echo off\r\nfor %%A in (%*) do echo %%A\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("BUN_INSTALL", "")
	t.Setenv("BUN_INSTALL_BIN", "")

	cases := []struct {
		name     string
		detected DetectedAgent
		wantArgs []string
	}{
		{
			name:     "claude-code missing installs both CLI and ACP adapter",
			detected: DetectedAgent{ID: "claude-code", Label: "Claude Code", ACPMode: ACPModeAdapter},
			wantArgs: []string{"install", "-g", "@anthropic-ai/claude-code@latest", "@agentclientprotocol/claude-agent-acp@latest"},
		},
		{
			name: "claude-code adapter-only installs missing CLI",
			detected: DetectedAgent{
				ID: "claude-code", Label: "Claude Code",
				ACPMode: ACPModeAdapter, ACPInstalled: true, ACPPath: "claude-agent-acp", AdapterOrphaned: true,
			},
			wantArgs: []string{"install", "-g", "@anthropic-ai/claude-code@latest"},
		},
		{
			name: "claude-code cli-only installs missing ACP adapter",
			detected: DetectedAgent{
				ID: "claude-code", Label: "Claude Code",
				Available: true, Kind: "interactive",
				CLIInstalled: true, SupportsTUI: true, CLIPath: "claude", ACPMode: ACPModeAdapter,
			},
			wantArgs: []string{"install", "-g", "@agentclientprotocol/claude-agent-acp@latest"},
		},
		{
			name:     "codex missing installs both CLI and ACP adapter",
			detected: DetectedAgent{ID: "codex", Label: "Codex", ACPMode: ACPModeAdapter},
			wantArgs: []string{"install", "-g", "@openai/codex@latest", "@agentclientprotocol/codex-acp@latest"},
		},
		{
			name: "copilot adapter-only installs @github/copilot",
			detected: DetectedAgent{
				ID: "copilot", Label: "GitHub Copilot",
				ACPMode: ACPModeAdapter, ACPInstalled: true, ACPPath: "copilot-language-server", AdapterOrphaned: true,
			},
			wantArgs: []string{"install", "-g", "@github/copilot@latest"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newTestService(Deps{
				DataDir: t.TempDir(),
				Discover: func(map[string]DetectedAgent) []DetectedAgent {
					return []DetectedAgent{tc.detected}
				},
			})
			defer svc.Close()
			res, err := svc.Install(tc.detected.ID)
			if err != nil {
				t.Fatalf("Install(%q): %v", tc.detected.ID, err)
			}
			got := strings.Fields(res.Output)
			if len(got) != len(tc.wantArgs) {
				t.Fatalf("got args %v, want %v", got, tc.wantArgs)
			}
			for i := range tc.wantArgs {
				if got[i] != tc.wantArgs[i] {
					t.Fatalf("arg[%d] = %q, want %q (all=%v)", i, got[i], tc.wantArgs[i], got)
				}
			}
		})
	}
}

func TestEngineInstallOutputIsBounded(t *testing.T) {
	var output installOutput
	input := strings.Repeat("x", 40000) + "end"
	if n, err := output.Write([]byte(input)); err != nil || n != len(input) {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if got := output.String(); len(got) != 32768 || !strings.HasSuffix(got, "end") {
		t.Fatalf("unexpected retained output: length %d", len(got))
	}
}

func TestEnginePackageScopeClassification(t *testing.T) {
	if got := enginePackageScope("codex", "@agentclientprotocol/codex-acp"); got != "adapter" {
		t.Fatalf("codex adapter scope = %q, want adapter", got)
	}
	if got := enginePackageScope("pi", "pi-acp"); got != "adapter" {
		t.Fatalf("pi adapter scope = %q, want adapter", got)
	}
	if got := enginePackageScope("copilot", "@github/copilot-language-server"); got != "adapter" {
		t.Fatalf("copilot language server scope = %q, want adapter", got)
	}
	if got := enginePackageScope("copilot", "@github/copilot"); got != "engine" {
		t.Fatalf("copilot CLI scope = %q, want engine", got)
	}
	if got := enginePackageScope("codebuddy", "@tencent-ai/codebuddy-code"); got != "engine" {
		t.Fatalf("codebuddy CLI scope = %q, want engine", got)
	}
	if got := enginePackageScope("qodercn", "@qodercn-ai/qoderclicn"); got != "engine" {
		t.Fatalf("qodercn CLI scope = %q, want engine", got)
	}
}

func TestParseSemverSlashPrefixedAndPackageMigration(t *testing.T) {
	for input, want := range map[string]string{
		"omp/19.4.9":                "19.4.9",
		"omp/v19.4.9":               "19.4.9",
		"cli/2.1.0-beta.1+build.42": "2.1.0-beta.1+build.42",
		"v1.2.3":                    "1.2.3",
		"2026/12/08":                "",
		"no version here":           "",
	} {
		if got := parseSemver(input); got != want {
			t.Errorf("parseSemver(%q) = %q, want %q", input, got, want)
		}
	}

	if got := engineInstallPackages["copilot"]; got != "@github/copilot" {
		t.Fatalf("engineInstallPackages[copilot] = %q, want @github/copilot", got)
	}

	migrations := []struct {
		id, installed, want string
	}{
		{"claude-code", "@zed-industries/claude-code-acp", "@agentclientprotocol/claude-agent-acp"},
		{"claude-code", "@agentclientprotocol/claude-agent-acp", "@agentclientprotocol/claude-agent-acp"},
		{"codex", "@zed-industries/codex-acp", "@agentclientprotocol/codex-acp"},
		{"codex", "@agentclientprotocol/codex-acp", "@agentclientprotocol/codex-acp"},
		{"copilot", "@github/copilot-language-server", "@github/copilot"},
		{"copilot", "@github/copilot", "@github/copilot"},
		{"opencode", "opencode-ai", "@opencode/cli"},
		{"opencode", "@opencode/cli", "@opencode/cli"},
	}
	for _, tc := range migrations {
		if got := engineUpdatePackage(tc.id, tc.installed); got != tc.want {
			t.Errorf("engineUpdatePackage(%q, %q) = %q, want %q", tc.id, tc.installed, got, tc.want)
		}
	}
	for _, id := range []string{"claude-code", "codex"} {
		allowed := engineAllowedPackages[id]
		hasLegacy := false
		for _, p := range allowed {
			if strings.HasPrefix(p, "@zed-industries/") {
				hasLegacy = true
			}
		}
		if !hasLegacy {
			t.Errorf("engineAllowedPackages[%q] must retain legacy @zed-industries package for update migration", id)
		}
	}
}

func TestOmpSelfUpdateParseCheckAndUpdate(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "Tern", "omp", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	var binPath string
	if runtime.GOOS == "windows" {
		binPath = filepath.Join(binDir, "omp.cmd")
		script := "@echo off\r\nif \"%1\"==\"--version\" (\r\n  echo omp/19.4.9\r\n  exit /b 0\r\n)\r\nif \"%1\"==\"update\" (\r\n  if \"%2\"==\"--check\" (\r\n    echo Update available: omp/19.4.9 -^> omp/19.5.0\r\n    exit /b 0\r\n  )\r\n  echo Updated omp/19.4.9 to omp/19.5.0\r\n  exit /b 0\r\n)\r\n"
		if err := os.WriteFile(binPath, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	} else {
		binPath = filepath.Join(binDir, "omp")
		script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'omp/19.4.9'; exit 0; fi\nif [ \"$1\" = \"update\" ] && [ \"$2\" = \"--check\" ]; then echo 'Update available: omp/19.4.9 -> omp/19.5.0'; exit 0; fi\nif [ \"$1\" = \"update\" ]; then echo 'Updated omp/19.4.9 to omp/19.5.0'; exit 0; fi\n"
		if err := os.WriteFile(binPath, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}

	if v := detectEngineVersion("omp", binPath); v != "19.4.9" {
		t.Fatalf("detectEngineVersion(omp) = %q, want 19.4.9", v)
	}

	t.Setenv("PATH", "")
	t.Setenv("APPDATA", "")
	t.Setenv("BUN_INSTALL", "")
	t.Setenv("BUN_INSTALL_BIN", "")

	svc := newTestService(Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			return []DetectedAgent{{
				ID:          "omp",
				Label:       "Oh My Pi",
				Kind:        "acp",
				Available:   true,
				SupportsACP: true,
				Path:        binPath,
				Command:     binPath,
				Args:        []string{"acp"},
				LaunchArgs:  []string{"acp"},
				Version:     "19.4.9",
			}}
		},
	})
	defer svc.Close()

	managed, err := svc.ManagedEngines()
	if err != nil || !managed["update:omp"] {
		t.Fatalf("ManagedEngines = %+v, %v (expected update:omp=true)", managed, err)
	}
	updates, err := svc.CheckUpdates()
	if err != nil || len(updates) != 1 || updates[0].Status != "update-available" || updates[0].InstalledVersion != "19.4.9" || updates[0].LatestVersion != "19.5.0" {
		t.Fatalf("CheckUpdates(omp) = %+v, %v", updates, err)
	}
	res, err := svc.Install(`{"id":"omp","action":"update"}`)
	if err != nil || !strings.Contains(res.Output, "19.5.0") {
		t.Fatalf("Install(update omp) = %+v, %v", res, err)
	}
}

func TestPackageInstallArgsNoBunTrust(t *testing.T) {
	for _, tc := range []struct {
		installed string
		target    string
	}{
		{"@opencode/cli", "@opencode/cli"},
		{"opencode-ai", "@opencode/cli"},
		{"@agentclientprotocol/codex-acp", "@agentclientprotocol/codex-acp"},
	} {
		args := packageInstallArgs("bun", tc.installed, tc.target)
		for _, a := range args {
			if a == "--trust" {
				t.Fatalf("packageInstallArgs(bun, %q, %q) unexpectedly included --trust: %v", tc.installed, tc.target, args)
			}
		}
		if len(args) != 3 || args[0] != "add" || args[1] != "-g" {
			t.Fatalf("unexpected bun install args: %v", args)
		}
	}
}
