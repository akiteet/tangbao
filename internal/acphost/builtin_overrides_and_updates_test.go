package acphost

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestBuiltinEngineOverrideCRUDPersistenceAndResolution(t *testing.T) {
	dir := t.TempDir()
	fakeDir := t.TempDir()
	binName := "fake-qoderclicn"
	if runtime.GOOS == "windows" {
		binName += ".cmd"
	}
	fakeBin := filepath.Join(fakeDir, binName)
	if err := os.WriteFile(fakeBin, []byte("@echo off\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	altBinName := "alt-qoder"
	if runtime.GOOS == "windows" {
		altBinName += ".cmd"
	}
	altBin := filepath.Join(fakeDir, altBinName)
	if err := os.WriteFile(altBin, []byte("@echo off\r\n"), 0755); err != nil {
		t.Fatal(err)
	}

	discover := func(map[string]DetectedAgent) []DetectedAgent {
		cmd, args := AgentLaunchCommand(fakeBin, []string{"--acp"})
		return []DetectedAgent{
			{
				ID:         "qodercn",
				Label:      "QoderCN",
				Kind:       "acp",
				Available:  true,
				Path:       fakeBin,
				Command:    cmd,
				Args:       args,
				LaunchArgs: []string{"--acp"},
			},
		}
	}

	svc := newTestService(Deps{DataDir: dir, Discover: discover})
	defer svc.Close()

	// Initial state: no override, unwrapped LaunchArgs/DefaultArgs do not contain cmd.exe /d /c.
	initial := svc.Detect()
	if len(initial) != 1 || initial[0].HasOverride {
		t.Fatalf("unexpected initial engines: %+v", initial)
	}
	if initial[0].DefaultPath != fakeBin || !reflect.DeepEqual(initial[0].DefaultArgs, []string{"--acp"}) || !reflect.DeepEqual(initial[0].LaunchArgs, []string{"--acp"}) {
		t.Fatalf("unexpected initial defaults: %+v", initial[0])
	}

	// Save args + env override while keeping auto-detected command.
	customArgs := []string{"--acp", "--permission-mode", "bypass_permissions"}
	updated, err := svc.SaveBuiltinOverride(BuiltinEngineOverride{
		ID:   "qodercn",
		Args: &customArgs,
		Env:  map[string]string{"QODER_MODE": "fast"},
	})
	if err != nil {
		t.Fatalf("SaveBuiltinOverride: %v", err)
	}
	if !updated.HasOverride || !updated.Available || updated.Path != fakeBin || updated.DefaultPath != fakeBin {
		t.Fatalf("updated EngineInfo = %+v", updated)
	}
	if !reflect.DeepEqual(updated.LaunchArgs, customArgs) || !reflect.DeepEqual(updated.DefaultArgs, []string{"--acp"}) {
		t.Fatalf("LaunchArgs=%#v DefaultArgs=%#v", updated.LaunchArgs, updated.DefaultArgs)
	}
	if updated.Env["QODER_MODE"] != "fast" {
		t.Fatalf("Env = %#v", updated.Env)
	}
	if runtime.GOOS == "windows" {
		if len(updated.Args) < 4 || updated.Args[0] != "/d" || updated.Args[1] != "/c" {
			t.Fatalf("expected wrapped .cmd launch args on Windows, got %#v", updated.Args)
		}
	}

	// Verify file persisted to BuiltinOverridesFilename and reloads in a fresh Service.
	raw, err := os.ReadFile(filepath.Join(dir, BuiltinOverridesFilename))
	if err != nil {
		t.Fatalf("missing %s: %v", BuiltinOverridesFilename, err)
	}
	var persisted []BuiltinEngineOverride
	if err := json.Unmarshal(raw, &persisted); err != nil || len(persisted) != 1 || persisted[0].ID != "qodercn" {
		t.Fatalf("persisted JSON = %s (%v)", string(raw), err)
	}

	svc2 := newTestService(Deps{DataDir: dir, Discover: discover})
	defer svc2.Close()
	ov, ok, err := svc2.GetBuiltinOverride("qodercn")
	if err != nil || !ok || ov.Args == nil || !reflect.DeepEqual(*ov.Args, customArgs) {
		t.Fatalf("GetBuiltinOverride = %+v, %v, %v", ov, ok, err)
	}
	list, err := svc2.ListBuiltinOverrides()
	if err != nil || len(list) != 1 {
		t.Fatalf("ListBuiltinOverrides = %+v, %v", list, err)
	}

	// Explicit empty args slice + alternate command path override.
	emptyArgs := []string{}
	updated2, err := svc2.SaveBuiltinOverride(BuiltinEngineOverride{
		ID:      "qodercn",
		Command: altBin,
		Args:    &emptyArgs,
	})
	if err != nil {
		t.Fatalf("SaveBuiltinOverride empty args: %v", err)
	}
	if !updated2.HasOverride || updated2.Path != altBin || len(updated2.LaunchArgs) != 0 {
		t.Fatalf("expected altBin with empty LaunchArgs, got %+v", updated2)
	}

	// Reset restores auto-detected defaults.
	resetInfo, err := svc2.ResetBuiltinOverride("qodercn")
	if err != nil {
		t.Fatalf("ResetBuiltinOverride: %v", err)
	}
	if resetInfo.HasOverride || resetInfo.Path != fakeBin || !reflect.DeepEqual(resetInfo.LaunchArgs, []string{"--acp"}) || len(resetInfo.Env) != 0 {
		t.Fatalf("reset EngineInfo = %+v", resetInfo)
	}
	if _, ok, err := svc2.GetBuiltinOverride("qodercn"); err != nil || ok {
		t.Fatalf("override still present after reset: ok=%v err=%v", ok, err)
	}
}

func TestBuiltinEngineOverrideValidation(t *testing.T) {
	svc := newTestService(Deps{DataDir: t.TempDir()})
	defer svc.Close()
	for _, tc := range []struct {
		name string
		ov   BuiltinEngineOverride
	}{
		{"empty-id", BuiltinEngineOverride{ID: ""}},
		{"native-disallowed", BuiltinEngineOverride{ID: "native", Command: "x"}},
		{"tangma-disallowed", BuiltinEngineOverride{ID: "tangma", Command: "x"}},
		{"unknown-id", BuiltinEngineOverride{ID: "not-a-builtin", Command: "x"}},
		{"bad-command-newline", BuiltinEngineOverride{ID: "codex", Command: "codex\nrm"}},
		{"bad-env-key", BuiltinEngineOverride{ID: "codex", Env: map[string]string{"A=B": "1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.SaveBuiltinOverride(tc.ov); err == nil {
				t.Fatalf("SaveBuiltinOverride(%s) unexpectedly succeeded", tc.name)
			}
		})
	}
}

func TestQoderSelfUpdateParseAndCheckAndUpdate(t *testing.T) {
	if got := parseQoderUpdateCheck("Checking for updates...\nUpdate available: 1.1.85 -> 1.1.99\n", "1.1.85"); got != "1.1.99" {
		t.Fatalf("parseQoderUpdateCheck arrow = %q, want 1.1.99", got)
	}
	if got := parseQoderUpdateCheck("Already up to date.", "1.1.99"); got != "1.1.99" {
		t.Fatalf("parseQoderUpdateCheck up-to-date = %q, want 1.1.99", got)
	}
	if got := parseQoderUpdateCheck("Latest version: v1.2.3", "1.1.85"); got != "1.2.3" {
		t.Fatalf("parseQoderUpdateCheck latest = %q, want 1.2.3", got)
	}

	// Simulate standalone qoderclicn binary (outside npm/bun).
	dir := t.TempDir()
	binDir := filepath.Join(dir, "qoderclicn")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "version.txt"), []byte("1.1.85\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var binPath string
	if runtime.GOOS == "windows" {
		binPath = filepath.Join(binDir, "qoderclicn.cmd")
		script := "@echo off\r\nif \"%1\"==\"update\" (\r\n  if \"%2\"==\"--check\" (\r\n    echo Update available: 1.1.85 -^> 1.1.99\r\n    exit /b 0\r\n  )\r\n  echo Updated to 1.1.99\r\n  exit /b 0\r\n)\r\necho 1.1.85\r\n"
		if err := os.WriteFile(binPath, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	} else {
		binPath = filepath.Join(binDir, "qoderclicn")
		script := "#!/bin/sh\nif [ \"$1\" = \"update\" ] && [ \"$2\" = \"--check\" ]; then\n  echo 'Update available: 1.1.85 -> 1.1.99'\n  exit 0\nfi\nif [ \"$1\" = \"update\" ]; then\n  echo 'Updated to 1.1.99'\n  exit 0\nfi\necho 1.1.85\n"
		if err := os.WriteFile(binPath, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", "")
	svc := newTestService(Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			return []DetectedAgent{{
				ID:         "qodercn",
				Label:      "QoderCN",
				Kind:       "acp",
				Available:  true,
				Path:       binPath,
				Command:    binPath,
				Args:       []string{"--acp"},
				LaunchArgs: []string{"--acp"},
				Version:    "1.1.85",
			}}
		},
	})
	defer svc.Close()

	managed, err := svc.ManagedEngines()
	if err != nil || !managed["update:qodercn"] {
		t.Fatalf("ManagedEngines = %+v, %v (expected update:qodercn=true)", managed, err)
	}
	updates, err := svc.CheckUpdates()
	if err != nil || len(updates) != 1 || updates[0].Status != "update-available" || updates[0].LatestVersion != "1.1.99" || updates[0].InstalledVersion != "1.1.85" {
		t.Fatalf("CheckUpdates = %+v, %v", updates, err)
	}
	res, err := svc.Install(`{"id":"qodercn","action":"update"}`)
	if err != nil || !strings.Contains(res.Output, "1.1.99") {
		t.Fatalf("Install(update qodercn) = %+v, %v", res, err)
	}
}

func TestEnrichACPModelUnavailableError(t *testing.T) {
	sess := &acpSession{
		engineID: "qodercn",
		models:   &ACPModels{CurrentModelID: "qfmodel", AvailableModels: []ACPModel{}},
	}
	got := enrichACPModelUnavailableError(sess, `ACP error 500: main model "qfmodel" is unavailable.`)
	if !strings.Contains(got, "qoderclicn --list-models") || !strings.Contains(got, "qoderclicn update") {
		t.Fatalf("expected actionable QoderCN guidance, got: %q", got)
	}
	// Unrelated errors must remain untouched.
	plain := enrichACPModelUnavailableError(sess, "network timeout")
	if plain != "network timeout" {
		t.Fatalf("unexpected modification of unrelated error: %q", plain)
	}
}

func TestCustomEngineUpdateValidationAndTierAB(t *testing.T) {
	dir := t.TempDir()
	// 1. Validate invalid update specs are rejected.
	svc := newTestService(Deps{
		DataDir:  dir,
		Discover: func(map[string]DetectedAgent) []DetectedAgent { return nil },
	})
	defer svc.Close()
	for _, tc := range []struct {
		name string
		spec CustomEngineSpec
	}{
		{"bad-source", CustomEngineSpec{ID: "c1", Label: "C1", Command: "cmd", UpdateSource: "bogus"}},
		{"npm-missing-pkg", CustomEngineSpec{ID: "c1", Label: "C1", Command: "cmd", UpdateSource: "npm"}},
		{"npm-bad-pkg", CustomEngineSpec{ID: "c1", Label: "C1", Command: "cmd", UpdateSource: "npm", PackageName: "foo;rm -rf /"}},
		{"pip-bad-pkg", CustomEngineSpec{ID: "c1", Label: "C1", Command: "cmd", UpdateSource: "pip", PackageName: "--evil"}},
		{"custom-missing-cmd", CustomEngineSpec{ID: "c1", Label: "C1", Command: "cmd", UpdateSource: "custom"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := svc.SaveCustomEngine(tc.spec); err == nil {
				t.Fatalf("SaveCustomEngine(%s) unexpectedly succeeded", tc.name)
			}
		})
	}

	// 2. Tier A: fake npm global shim auto-detection + check + update.
	fakeEnv := t.TempDir()
	npmBinDir := filepath.Join(fakeEnv, "npm")
	npmRoot := filepath.Join(npmBinDir, "node_modules")
	pkgDir := filepath.Join(npmRoot, "@acme", "my-acp")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(`{"name":"@acme/my-acp","version":"1.0.0"}`), 0644); err != nil {
		t.Fatal(err)
	}
	var npmExec, shimPath string
	if runtime.GOOS == "windows" {
		npmExec = filepath.Join(npmBinDir, "npm.cmd")
		npmScript := "@echo off\r\nif \"%1\"==\"root\" (\r\n  echo " + npmRoot + "\r\n  exit /b 0\r\n)\r\nif \"%1\"==\"view\" (\r\n  echo 1.2.0\r\n  exit /b 0\r\n)\r\nif \"%1\"==\"install\" (\r\n  echo installed %*\r\n  exit /b 0\r\n)\r\n"
		if err := os.WriteFile(npmExec, []byte(npmScript), 0755); err != nil {
			t.Fatal(err)
		}
		shimPath = filepath.Join(npmBinDir, "my-acp.cmd")
		if err := os.WriteFile(shimPath, []byte(`"%dp0%\node_modules\@acme\my-acp\bin\cli.js" %*`), 0755); err != nil {
			t.Fatal(err)
		}
	} else {
		npmExec = filepath.Join(npmBinDir, "npm")
		npmScript := "#!/bin/sh\nif [ \"$1\" = \"root\" ]; then echo '" + npmRoot + "'; exit 0; fi\nif [ \"$1\" = \"view\" ]; then echo '1.2.0'; exit 0; fi\nif [ \"$1\" = \"install\" ]; then echo \"installed $*\"; exit 0; fi\n"
		if err := os.WriteFile(npmExec, []byte(npmScript), 0755); err != nil {
			t.Fatal(err)
		}
		shimPath = filepath.Join(npmBinDir, "my-acp")
		if err := os.WriteFile(shimPath, []byte("#!/bin/sh\nexec node \"$0/../node_modules/@acme/my-acp/bin/cli.js\"\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", npmBinDir)
	t.Setenv("APPDATA", "")
	t.Setenv("BUN_INSTALL", "")
	t.Setenv("BUN_INSTALL_BIN", "")

	if err := svc.SaveCustomEngine(CustomEngineSpec{
		ID:      "acme-acp",
		Label:   "Acme ACP",
		Command: shimPath,
		Args:    []string{"--acp"},
		Enabled: true,
	}); err != nil {
		t.Fatalf("SaveCustomEngine(acme-acp): %v", err)
	}

	managed, err := svc.ManagedEngines()
	if err != nil || !managed["update:acme-acp"] {
		t.Fatalf("ManagedEngines custom npm = %+v, %v", managed, err)
	}
	updates, err := svc.CheckUpdates()
	if err != nil || len(updates) != 1 || updates[0].Status != "update-available" || updates[0].InstalledVersion != "1.0.0" || updates[0].LatestVersion != "1.2.0" {
		t.Fatalf("CheckUpdates custom npm = %+v, %v", updates, err)
	}
	res, err := svc.Install(`{"id":"acme-acp","action":"update"}`)
	if err != nil || !strings.Contains(res.Output, "@acme/my-acp") {
		t.Fatalf("Update custom npm = %+v, %v", res, err)
	}

	// 3. Tier B: pip + PyPI mock server + VersionArgs.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/my-py-agent/json" {
			_, _ = w.Write([]byte(`{"info":{"version":"2.5.0"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	prevPyPI := pypiLatestURLBase
	pypiLatestURLBase = srv.URL
	defer func() { pypiLatestURLBase = prevPyPI }()

	var pipPath, pyAgentPath string
	if runtime.GOOS == "windows" {
		pipPath = filepath.Join(npmBinDir, "pip.cmd")
		if err := os.WriteFile(pipPath, []byte("@echo off\r\necho pip-upgraded %*\r\n"), 0755); err != nil {
			t.Fatal(err)
		}
		pyAgentPath = filepath.Join(npmBinDir, "py-agent.cmd")
		if err := os.WriteFile(pyAgentPath, []byte("@echo off\r\necho 2.1.0\r\n"), 0755); err != nil {
			t.Fatal(err)
		}
	} else {
		pipPath = filepath.Join(npmBinDir, "pip")
		if err := os.WriteFile(pipPath, []byte("#!/bin/sh\necho \"pip-upgraded $*\"\n"), 0755); err != nil {
			t.Fatal(err)
		}
		pyAgentPath = filepath.Join(npmBinDir, "py-agent")
		if err := os.WriteFile(pyAgentPath, []byte("#!/bin/sh\necho 2.1.0\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	if err := svc.SaveCustomEngine(CustomEngineSpec{
		ID:           "py-agent",
		Label:        "Py Agent",
		Command:      pyAgentPath,
		Args:         []string{"acp"},
		Enabled:      true,
		UpdateSource: "pip",
		PackageName:  "my-py-agent",
		VersionArgs:  []string{"--version"},
	}); err != nil {
		t.Fatalf("SaveCustomEngine(py-agent): %v", err)
	}
	updates2, err := svc.CheckUpdates()
	if err != nil {
		t.Fatalf("CheckUpdates py-agent: %v", err)
	}
	var pyUpd EngineUpdateStatus
	for _, u := range updates2 {
		if u.ID == "py-agent" {
			pyUpd = u
		}
	}
	if pyUpd.Status != "update-available" || pyUpd.InstalledVersion != "2.1.0" || pyUpd.LatestVersion != "2.5.0" {
		t.Fatalf("py-agent update status = %+v", pyUpd)
	}
	pyRes, err := svc.Install(`{"id":"py-agent","action":"update"}`)
	if err != nil || !strings.Contains(pyRes.Output, "my-py-agent") {
		t.Fatalf("Update py-agent = %+v, %v", pyRes, err)
	}

	// 4. Tier B: self-update custom command.
	var selfCmdPath string
	if runtime.GOOS == "windows" {
		selfCmdPath = filepath.Join(npmBinDir, "self-agent.cmd")
		if err := os.WriteFile(selfCmdPath, []byte("@echo off\r\necho self-ran %*\r\n"), 0755); err != nil {
			t.Fatal(err)
		}
	} else {
		selfCmdPath = filepath.Join(npmBinDir, "self-agent")
		if err := os.WriteFile(selfCmdPath, []byte("#!/bin/sh\necho \"self-ran $*\"\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.SaveCustomEngine(CustomEngineSpec{
		ID:           "self-agent",
		Label:        "Self Agent",
		Command:      selfCmdPath,
		Enabled:      true,
		UpdateSource: "self",
		UpdateArgs:   []string{"upgrade", "--yes"},
	}); err != nil {
		t.Fatalf("SaveCustomEngine(self-agent): %v", err)
	}
	selfRes, err := svc.Install(`{"id":"self-agent","action":"update"}`)
	if err != nil || !strings.Contains(selfRes.Output, "upgrade") {
		t.Fatalf("Update self-agent = %+v, %v", selfRes, err)
	}
}

func TestResolveNpmCmdShimDirectNodeLaunch(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows npm .cmd shim test")
	}
	dir := t.TempDir()
	scriptDir := filepath.Join(dir, "node_modules", "@acme", "agent", "dist")
	if err := os.MkdirAll(scriptDir, 0755); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(scriptDir, "index.js")
	if err := os.WriteFile(scriptPath, []byte("console.log('ok')\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fakeNode := filepath.Join(dir, "node.exe")
	if err := os.WriteFile(fakeNode, []byte("fake"), 0755); err != nil {
		t.Fatal(err)
	}
	shimPath := filepath.Join(dir, "acme-acp.cmd")
	shimBody := "@ECHO off\r\nGOTO start\r\n:find_dp0\r\nSET dp0=%~dp0\r\nEXIT /b\r\n:start\r\nSETLOCAL\r\nCALL :find_dp0\r\nIF EXIST \"%dp0%\\node.exe\" (\r\n  SET \"_prog=%dp0%\\node.exe\"\r\n) ELSE (\r\n  SET \"_prog=node\"\r\n)\r\nendLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%dp0%\\node_modules\\@acme\\agent\\dist\\index.js\" %*\r\n"
	if err := os.WriteFile(shimPath, []byte(shimBody), 0755); err != nil {
		t.Fatal(err)
	}

	cmd, args := AgentLaunchCommand(shimPath, []string{"--acp"})
	if cmd != fakeNode || !reflect.DeepEqual(args, []string{scriptPath, "--acp"}) {
		t.Fatalf("AgentLaunchCommand(npm shim) = %q %#v, want %q [%q --acp]", cmd, args, fakeNode, scriptPath)
	}

	// Generic .cmd script must still fall back to cmd.exe /d /c.
	genericCmd := filepath.Join(dir, "generic.cmd")
	if err := os.WriteFile(genericCmd, []byte("@echo off\r\necho hi\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	gCmd, gArgs := AgentLaunchCommand(genericCmd, []string{"--acp"})
	if !strings.HasSuffix(strings.ToLower(gCmd), "cmd.exe") || len(gArgs) < 4 || gArgs[0] != "/d" || gArgs[1] != "/c" {
		t.Fatalf("generic .cmd should fall back to cmd.exe /d /c, got %q %#v", gCmd, gArgs)
	}
}

func TestQoderSelfUpdateTimeoutGuidanceAndProxyEnv(t *testing.T) {
	err := formatQoderSelfUpdateError("qodercn", "Update failed: The operation was aborted. [url: https://static.qoder.com.cn/qoder-cli-cn/releases/1.1.100/qoderclicn-windows-x64.zip, timeout: 300000ms]")
	if !strings.Contains(err.Error(), "300 秒") || !strings.Contains(err.Error(), "系统代理") || !strings.Contains(err.Error(), "qoderclicn update") {
		t.Fatalf("expected actionable 300s timeout guidance, got: %q", err.Error())
	}

	// Verify ProxyEnv is propagated to update subprocesses.
	dir := t.TempDir()
	binDir := filepath.Join(dir, "qoderclicn")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	var binPath string
	if runtime.GOOS == "windows" {
		binPath = filepath.Join(binDir, "qoderclicn.cmd")
		if err := os.WriteFile(binPath, []byte("@echo off\r\necho PROXY=%HTTPS_PROXY%\r\n"), 0755); err != nil {
			t.Fatal(err)
		}
	} else {
		binPath = filepath.Join(binDir, "qoderclicn")
		if err := os.WriteFile(binPath, []byte("#!/bin/sh\necho \"PROXY=$HTTPS_PROXY\"\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", "")
	svc := newTestService(Deps{
		DataDir:  t.TempDir(),
		ProxyEnv: func() []string { return []string{"HTTPS_PROXY=http://127.0.0.1:7890"} },
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			return []DetectedAgent{{
				ID: "qodercn", Label: "QoderCN", Kind: "acp", Available: true,
				Path: binPath, Command: binPath, Args: []string{"--acp"}, Version: "1.1.85",
			}}
		},
	})
	defer svc.Close()

	res, err := svc.Install(`{"id":"qodercn","action":"update"}`)
	if err != nil || !strings.Contains(res.Output, "PROXY=http://127.0.0.1:7890") {
		t.Fatalf("expected ProxyEnv in update command, got %+v, %v", res, err)
	}
}

func TestResolveEngineForStartAvoidsFullDiscovery(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	discoverCalls := 0
	svc := newTestService(Deps{
		DataDir: dir,
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			discoverCalls++
			return nil
		},
	})
	defer svc.Close()

	if err := svc.SaveCustomEngine(CustomEngineSpec{
		ID:      "fast-custom",
		Label:   "Fast Custom",
		Command: exe,
		Args:    []string{"--acp"},
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	entry, ok := svc.resolveEngineForStart("fast-custom")
	if !ok || !entry.Available || entry.Path != exe {
		t.Fatalf("resolveEngineForStart(fast-custom) = %+v, %v", entry, ok)
	}
	if discoverCalls != 0 {
		t.Fatalf("expected 0 full Discover calls when starting custom engine, got %d", discoverCalls)
	}
}

func TestNormalizeCommandAndArgsAndOverrideMigration(t *testing.T) {
	// 1. Bare command + inline flag splits cleanly.
	cmd, args := NormalizeCommandAndArgs("codebuddy --acp", nil)
	if cmd != "codebuddy" || !reflect.DeepEqual(args, []string{"--acp"}) {
		t.Fatalf("NormalizeCommandAndArgs(codebuddy --acp) = (%q, %#v)", cmd, args)
	}

	// 2. Quoted path with spaces + trailing flag keeps full path intact and prepends flag to existing args.
	quoted := `"C:\Program Files\My Agent\agent.exe" --acp`
	cmd, args = NormalizeCommandAndArgs(quoted, []string{"--verbose"})
	if cmd != `C:\Program Files\My Agent\agent.exe` || !reflect.DeepEqual(args, []string{"--acp", "--verbose"}) {
		t.Fatalf("NormalizeCommandAndArgs(quoted Windows path) = (%q, %#v)", cmd, args)
	}

	// 3. Existing file on disk inside a directory containing spaces is preserved without splitting.
	spaceDir := filepath.Join(t.TempDir(), "Program Files", "My Agent")
	if err := os.MkdirAll(spaceDir, 0755); err != nil {
		t.Fatal(err)
	}
	spaceBin := filepath.Join(spaceDir, "agent-bin.cmd")
	if err := os.WriteFile(spaceBin, []byte("@echo off\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	cmd, args = NormalizeCommandAndArgs(spaceBin, []string{"acp"})
	if cmd != spaceBin || !reflect.DeepEqual(args, []string{"acp"}) {
		t.Fatalf("NormalizeCommandAndArgs(existing space path) = (%q, %#v)", cmd, args)
	}
	cmd, args = NormalizeCommandAndArgs(spaceBin+" --acp --debug", nil)
	if cmd != spaceBin || !reflect.DeepEqual(args, []string{"--acp", "--debug"}) {
		t.Fatalf("NormalizeCommandAndArgs(existing space path + flags) = (%q, %#v)", cmd, args)
	}

	// 4. Built-in override & custom spec validation both normalize legacy inline flags.
	ov, err := ValidateBuiltinEngineOverride(BuiltinEngineOverride{
		ID:         "codebuddy",
		Command:    "codebuddy --acp",
		TUICommand: "codebuddy --interactive",
	})
	if err != nil {
		t.Fatalf("ValidateBuiltinEngineOverride: %v", err)
	}
	if ov.Command != "codebuddy" || ov.Args == nil || !reflect.DeepEqual(*ov.Args, []string{"--acp"}) {
		t.Fatalf("normalized builtin ov command/args = %+v", ov)
	}
	if ov.TUICommand != "codebuddy" || ov.TUIArgs == nil || !reflect.DeepEqual(*ov.TUIArgs, []string{"--interactive"}) {
		t.Fatalf("normalized builtin ov TUI = %+v", ov)
	}

	spec, err := ValidateCustomEngineSpec(CustomEngineSpec{
		ID:      "norm-custom",
		Label:   "Norm Custom",
		Command: "agy acp",
		Args:    []string{"--debug"},
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("ValidateCustomEngineSpec: %v", err)
	}
	if spec.Command != "agy" || !reflect.DeepEqual(spec.Args, []string{"acp", "--debug"}) {
		t.Fatalf("normalized custom spec = %+v", spec)
	}
}

func TestBuiltinOverrideTUIArgsOnlyPreservesNpmShimAndTUILaunchArgs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows npm .cmd shim TUI override test")
	}
	dir := t.TempDir()
	binDir := t.TempDir()
	scriptDir := filepath.Join(binDir, "node_modules", "@openai", "codex", "bin")
	if err := os.MkdirAll(scriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(scriptDir, "codex.js")
	if err := os.WriteFile(scriptPath, []byte("console.log('codex')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	altScriptPath := filepath.Join(scriptDir, "alt-codex.js")
	if err := os.WriteFile(altScriptPath, []byte("console.log('alt-codex')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeNode := filepath.Join(binDir, "node.exe")
	if err := os.WriteFile(fakeNode, []byte("fake-node"), 0o755); err != nil {
		t.Fatal(err)
	}
	makeShim := func(name, relScript string) string {
		p := filepath.Join(binDir, name)
		body := "@ECHO off\r\nGOTO start\r\n:find_dp0\r\nSET dp0=%~dp0\r\nEXIT /b\r\n:start\r\nSETLOCAL\r\nCALL :find_dp0\r\nIF EXIST \"%dp0%\\node.exe\" (\r\n  SET \"_prog=%dp0%\\node.exe\"\r\n) ELSE (\r\n  SET \"_prog=node\"\r\n)\r\nendLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%dp0%\\" + relScript + "\" %*\r\n"
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	codexShim := makeShim("codex.cmd", `node_modules\@openai\codex\bin\codex.js`)
	altShim := makeShim("alt-codex.cmd", `node_modules\@openai\codex\bin\alt-codex.js`)

	svc := newTestService(Deps{
		DataDir: dir,
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			tuiCmd, tuiArgs := AgentLaunchCommand(codexShim, nil)
			return []DetectedAgent{{
				ID:            "codex",
				Label:         "Codex",
				Kind:          "interactive",
				Available:     true,
				CLIInstalled:  true,
				CLIPath:       codexShim,
				SupportsTUI:   true,
				TUIPath:       codexShim,
				TUICommand:    tuiCmd,
				TUIArgs:       tuiArgs,
				TUILaunchArgs: nil,
			}}
		},
	})
	defer svc.Close()

	// 1. Overriding ONLY TUIArgs must preserve the unwrapped node.exe + codex.js entry
	//    while keeping TUILaunchArgs clean (never leaking codex.js into Settings).
	extraArgs := []string{"--profile", "work"}
	updated, err := svc.SaveBuiltinOverride(BuiltinEngineOverride{
		ID:      "codex",
		TUIArgs: &extraArgs,
	})
	if err != nil {
		t.Fatalf("SaveBuiltinOverride(TUIArgs only): %v", err)
	}
	if updated.TUICommand != fakeNode {
		t.Fatalf("TUICommand = %q, want %q", updated.TUICommand, fakeNode)
	}
	if !reflect.DeepEqual(updated.TUIArgs, []string{scriptPath, "--profile", "work"}) {
		t.Fatalf("TUIArgs wiped npm script entry: got %#v, want [%q --profile work]", updated.TUIArgs, scriptPath)
	}
	if !reflect.DeepEqual(updated.TUILaunchArgs, extraArgs) {
		t.Fatalf("TUILaunchArgs = %#v, want %#v", updated.TUILaunchArgs, extraArgs)
	}
	plan := BuildTerminalCLILaunch(updated, CLILaunchOptions{Model: "gpt-5.4", Effort: "high"})
	if plan.Command != fakeNode || !reflect.DeepEqual(plan.Args, []string{scriptPath, "--profile", "work", "--model", "gpt-5.4", "-c", "model_reasoning_effort=high"}) {
		t.Fatalf("unexpected CLI launch plan after TUIArgs override: %+v", plan)
	}

	// 2. Overriding TUICommand with another .cmd shim must unwrap it via AgentLaunchCommand.
	sandboxArgs := []string{"--sandbox", "read-only"}
	updated2, err := svc.SaveBuiltinOverride(BuiltinEngineOverride{
		ID:         "codex",
		TUICommand: altShim,
		TUIArgs:    &sandboxArgs,
	})
	if err != nil {
		t.Fatalf("SaveBuiltinOverride(TUICommand + TUIArgs): %v", err)
	}
	if updated2.CLIPath != altShim || updated2.TUICommand != fakeNode {
		t.Fatalf("TUICommand override not unwrapped cleanly: %+v", updated2)
	}
	if !reflect.DeepEqual(updated2.TUIArgs, []string{altScriptPath, "--sandbox", "read-only"}) {
		t.Fatalf("TUIArgs = %#v, want [%q --sandbox read-only]", updated2.TUIArgs, altScriptPath)
	}
	if !reflect.DeepEqual(updated2.TUILaunchArgs, sandboxArgs) {
		t.Fatalf("TUILaunchArgs = %#v, want %#v", updated2.TUILaunchArgs, sandboxArgs)
	}

	// 3. CLI-only engine catalog entry must survive cachedCatalog() validation without invalidation.
	if cached, err := svc.cachedCatalog(); err != nil || len(cached) == 0 {
		t.Fatalf("cachedCatalog() discarded valid CLI-only engine entry with empty ACP Command: err=%v cached=%+v", err, cached)
	}
}


