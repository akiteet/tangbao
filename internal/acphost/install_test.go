package acphost

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEngineInstallRejectsUnlistedID(t *testing.T) {
	for _, id := range []string{"", "gemini-cli", "qwen-code", "antigravity", "@zed-industries/codex-acp", "codex;echo unsafe"} {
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
		name, script = "npm.cmd", "@echo off\r\necho %1\r\necho %2\r\necho %3\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for id, pkg := range engineInstallPackages {
		result, err := (&Service{}).Install(id)
		if err != nil {
			t.Fatalf("Install(%q): %v", id, err)
		}
		if got := strings.Fields(result.Output); len(got) != 3 || got[0] != "install" || got[1] != "-g" || got[2] != pkg+"@latest" {
			t.Fatalf("Install(%q) arguments = %q", id, result.Output)
		}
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

func TestParseSemverSlashPrefixedAndGeminiAndPackageMigration(t *testing.T) {
	for input, want := range map[string]string{
		"omp/19.4.9":                  "19.4.9",
		"omp/v19.4.9":                 "19.4.9",
		"cli/2.1.0-beta.1+build.42":   "2.1.0-beta.1+build.42",
		"v1.2.3":                      "1.2.3",
		"2026/12/08":                  "",
		"no version here":             "",
	} {
		if got := parseSemver(input); got != want {
			t.Errorf("parseSemver(%q) = %q, want %q", input, got, want)
		}
	}

	if got := engineInstallPackages["gemini"]; got != "@google/gemini-cli" {
		t.Fatalf("engineInstallPackages[gemini] = %q, want @google/gemini-cli", got)
	}
	if got := packageExecutableNames["@google/gemini-cli"]; got != "gemini" {
		t.Fatalf("packageExecutableNames[@google/gemini-cli] = %q, want gemini", got)
	}
	if got := packageACPArgs["@google/gemini-cli"]; len(got) != 1 || got[0] != "--acp" {
		t.Fatalf("packageACPArgs[@google/gemini-cli] = %#v, want [--acp]", got)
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
