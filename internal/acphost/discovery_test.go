package acphost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangbao/acp"
)

func TestAgentProbeHelper(t *testing.T) {
	mode := os.Getenv("TANGBAO_PROBE_HELPER")
	if mode == "" {
		return
	}
	if mode == "hang" {
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	bufio.NewScanner(os.Stdin).Scan()
	switch mode {
	case "valid":
		fmt.Println(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
	case "wrong-id":
		fmt.Println(`{"jsonrpc":"2.0","id":2,"result":{"protocolVersion":1}}`)
	case "error":
		fmt.Println(`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"unsupported"}}`)
	case "wrong-version":
		fmt.Println(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":2}}`)
	}
	os.Exit(0)
}

func TestProbeAgentACP(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode string
		want bool
	}{{"valid", true}, {"wrong-id", false}, {"error", false}, {"wrong-version", false}, {"hang", false}} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("TANGBAO_PROBE_HELPER", tc.mode)
			timeout := 2 * time.Second
			if tc.mode == "hang" {
				timeout = 300 * time.Millisecond
			}
			if got := ProbeAgentACP(exe, []string{"-test.run=^TestAgentProbeHelper$"}, timeout); got != tc.want {
				t.Fatalf("probe = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFindAgentExecutableCommonDirectories(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", "")
	t.Setenv("NPM_CONFIG_PREFIX", "")
	dir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	name := "tangbao-detection-test"
	file := name
	if runtime.GOOS == "windows" {
		file += ".cmd"
	}
	path := filepath.Join(dir, file)
	if err := os.WriteFile(path, []byte("test"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := FindAgentExecutable(name); got != path {
		t.Fatalf("path = %q, want %q", got, path)
	}
	if got := FindAgentExecutable(name + "-missing"); got != "" {
		t.Fatalf("unexpected path %q", got)
	}
}

func TestAgentLaunchCommand(t *testing.T) {
	path := filepath.Join("some directory", "agent.cmd")
	command, args := AgentLaunchCommand(path, []string{"--acp"})
	if runtime.GOOS == "windows" {
		if command == "" || len(args) != 4 || args[0] != "/d" || args[1] != "/c" || args[2] != path || args[3] != "--acp" {
			t.Fatalf("bad script invocation: %q %#v", command, args)
		}
	} else if command != path || len(args) != 1 || args[0] != "--acp" {
		t.Fatalf("bad invocation: %q %#v", command, args)
	}
}

func TestDetectAgentsPreferenceAndFallback(t *testing.T) {
	paths := map[string]string{
		"claude-code-acp": "adapter-claude", "claude": "native-claude",
		"codex-acp": "adapter-codex", "codex": "native-codex",
		"agy":    "native-agy",
		"omp":    "native-omp",
		"pi-acp": "adapter-pi", "pi": "native-pi",
		"codebuddy":  "native-codebuddy",
		"opencode":   "native-opencode",
		"kimi":       "native-kimi",
		"copilot":    "native-copilot",
		"qodercli":   "native-qoder",
		"qoderclicn": "native-qodercn", "qodercn": "wrapper-qodercn",
	}
	find := func(name string) string { return paths[name] }
	var probed int
	probe := func(command string, args []string, timeout time.Duration) bool {
		probed++
		return command == "adapter-claude" || command == "native-agy" && len(args) == 1 && args[0] == "acp"
	}
	got := DetectAgents(find, probe)
	if len(got) != len(builtinEngineSpecs) {
		t.Fatalf("got %d agents, want %d", len(got), len(builtinEngineSpecs))
	}
	if probed != 0 {
		t.Fatalf("expected direct adapter/CLI ACP flags not to spawn probes during detection, got %d probes", probed)
	}
	byID := make(map[string]DetectedAgent, len(got))
	for _, a := range got {
		byID[a.ID] = a
	}
	if _, ok := byID["gemini-cli"]; ok {
		t.Fatal("removed engine gemini-cli still present")
	}
	if _, ok := byID["qwen-code"]; ok {
		t.Fatal("removed engine qwen-code still present")
	}
	want := []struct {
		id, label, path string
		args            []string
	}{
		{"claude-code", "Claude Code", "adapter-claude", nil},
		{"codex", "Codex", "adapter-codex", nil},
		{"antigravity", "Antigravity", "native-agy", []string{"acp"}},
		{"omp", "Oh My Pi", "native-omp", []string{"acp"}},
		{"pi", "Pi", "adapter-pi", nil},
		{"codebuddy", "CodeBuddy", "native-codebuddy", []string{"--acp"}},
		{"opencode", "OpenCode", "native-opencode", []string{"acp"}},
		{"kimi-cli", "Kimi Code", "native-kimi", []string{"acp"}},
		{"copilot", "GitHub Copilot", "native-copilot", []string{"--acp"}},
		{"qoder", "Qoder CLI", "native-qoder", []string{"--acp"}},
	}
	for _, w := range want {
		a, ok := byID[w.id]
		if !ok {
			t.Fatalf("missing agent %q", w.id)
		}
		if !a.Available || a.Kind != "acp" || a.Label != w.label || a.Path != w.path || !reflect.DeepEqual(a.Args, w.args) || a.InstallHint == "" {
			t.Fatalf("agent %q = %#v, want available acp label=%q path=%q args=%#v with InstallHint", w.id, a, w.label, w.path, w.args)
		}
	}
	if a := byID["qodercn"]; !a.Available || a.Kind != "acp" || a.Path != "native-qodercn" || !reflect.DeepEqual(a.Args, []string{"--acp"}) || !a.SupportsACP || !a.SupportsTUI || a.ChatUIUnsupportedReason != "" {
		t.Fatalf("qodercn = %#v, want available acp with --acp and TUI support", a)
	}
}

func TestDetectAgentsSecondaryCandidates(t *testing.T) {
	paths := map[string]string{
		"kimi-cli":                "alt-kimi",
		"copilot-language-server": "alt-copilot-ls",
		"cbc":                     "alt-codebuddy",
		"qodercn":                 "alt-qodercn",
		"pi":                      "interactive-pi",
	}
	got := DetectAgents(func(name string) string { return paths[name] }, func(string, []string, time.Duration) bool {
		t.Fatal("unexpected probe")
		return false
	})
	byID := make(map[string]DetectedAgent, len(got))
	for _, a := range got {
		byID[a.ID] = a
	}
	if a := byID["kimi-cli"]; !a.Available || a.Kind != "acp" || a.Label != "Kimi Code" || a.Path != "alt-kimi" || !reflect.DeepEqual(a.Args, []string{"acp"}) {
		t.Fatalf("kimi-cli fallback = %#v", a)
	}
	if a := byID["copilot"]; !a.Available || a.Kind != "acp" || a.Path != "alt-copilot-ls" || !reflect.DeepEqual(a.Args, []string{"--acp"}) {
		t.Fatalf("copilot fallback = %#v", a)
	}
	if a := byID["codebuddy"]; !a.Available || a.Kind != "acp" || a.Path != "alt-codebuddy" || !reflect.DeepEqual(a.Args, []string{"--acp"}) {
		t.Fatalf("codebuddy fallback = %#v", a)
	}
	if a := byID["qodercn"]; !a.Available || a.Kind != "acp" || a.Path != "alt-qodercn" || !reflect.DeepEqual(a.Args, []string{"--acp"}) || !a.SupportsACP || !a.SupportsTUI {
		t.Fatalf("qodercn fallback = %#v", a)
	}
	if a := byID["pi"]; !a.Available || a.Kind != "interactive" || a.SupportsACP || !a.SupportsTUI || a.TUIPath != "interactive-pi" || a.Path != "" {
		t.Fatalf("pi interactive fallback = %#v", a)
	}
	if a := byID["omp"]; a.Available {
		t.Fatalf("uninstalled omp unexpectedly available: %#v", a)
	}
}

func TestDetectEngineMetadataVersionAndCanInstall(t *testing.T) {
	dir := t.TempDir()
	// Simulate qoderclicn with sibling version.txt
	qoderDir := filepath.Join(dir, "qoderclicn")
	if err := os.MkdirAll(qoderDir, 0755); err != nil {
		t.Fatal(err)
	}
	qoderBin := filepath.Join(qoderDir, "qoderclicn.exe")
	if err := os.WriteFile(qoderBin, []byte("bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(qoderDir, "version.txt"), []byte("1.1.85\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Simulate npm .cmd shim pointing to node_modules/@tencent-ai/codebuddy-code/package.json
	npmDir := filepath.Join(dir, "npm")
	cbPkgDir := filepath.Join(npmDir, "node_modules", "@tencent-ai", "codebuddy-code")
	if err := os.MkdirAll(cbPkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cbPkgDir, "package.json"), []byte(`{"name":"@tencent-ai/codebuddy-code","version":"2.187.0"}`), 0644); err != nil {
		t.Fatal(err)
	}
	cbCmd := filepath.Join(npmDir, "codebuddy.cmd")
	if err := os.WriteFile(cbCmd, []byte(`"%dp0%\node_modules\@tencent-ai\codebuddy-code\bin\codebuddy" %*`), 0755); err != nil {
		t.Fatal(err)
	}

	if v := detectEngineVersion("qodercn", qoderBin); v != "1.1.85" {
		t.Fatalf("qoderclicn version = %q, want 1.1.85", v)
	}
	if v := detectEngineVersion("codebuddy", cbCmd); v != "2.187.0" {
		t.Fatalf("codebuddy version = %q, want 2.187.0", v)
	}

	service := newTestService(Deps{
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			return []DetectedAgent{
				{ID: "kimi-cli", Label: "Kimi Code", Kind: "interactive", Available: false},
				{ID: "qodercn", Label: "QoderCN", Kind: "acp", Available: true, Path: qoderBin, Version: "1.1.85"},
				{ID: "pi", Label: "Pi", Kind: "interactive", Available: true, Path: "pi"},
			}
		},
	})
	defer service.Close()
	engines := service.Detect()
	byID := make(map[string]EngineInfo, len(engines))
	for _, e := range engines {
		byID[e.ID] = e
	}
	if e := byID["kimi-cli"]; !e.CanInstall || e.InstallHint == "" || e.Label != "Kimi Code" {
		t.Fatalf("kimi-cli EngineInfo = %+v", e)
	}
	if e := byID["qodercn"]; e.CanInstall || e.Version != "1.1.85" {
		t.Fatalf("qodercn EngineInfo = %+v", e)
	}
	if e := byID["pi"]; !e.CanInstall || e.InstallHint == "" {
		t.Fatalf("pi interactive EngineInfo should allow installing pi-acp: %+v", e)
	}
	if !isOmpRPCArgs("C:/Users/18860/AppData/Local/Tern/omp/bin/omp.exe", []string{"--mode", "rpc-ui"}) {
		t.Fatal("expected isOmpRPCArgs to recognize omp --mode rpc-ui")
	}
	if isOmpRPCArgs("omp", []string{"acp"}) {
		t.Fatal("omp acp should not be flagged as RPC args")
	}
}

func TestACPAdapterPreferred(t *testing.T) {
	for _, tc := range []struct {
		name, adapter, native, firstPackage string
		index                               int
	}{
		{"claude", "claude-code-acp", "claude", "@agentclientprotocol/claude-agent-acp", 0},
		{"codex", "codex-acp", "codex", "@agentclientprotocol/codex-acp", 1},
		{"pi", "pi-acp", "pi", "pi-acp", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"installed", "npx", "fallback"} {
				t.Run(mode, func(t *testing.T) {
					paths := map[string]string{"npx": "npx-path", tc.native: "native-path"}
					if mode == "installed" {
						paths[tc.adapter] = "adapter-path"
					}
					var probes []string
					var probedPackages []string
					find := func(name string) string { return paths[name] }
					probe := func(command string, args []string, timeout time.Duration) bool {
						if command == "npx-path" && len(args) == 3 {
							probedPackages = append(probedPackages, args[2])
							if args[2] != tc.firstPackage {
								return false
							}
						}
						probes = append(probes, command)
						if command == "npx-path" {
							if len(args) != 3 || args[0] != "--offline" || args[1] != "--no-install" {
								t.Fatalf("npx arguments = %#v", args)
							}
							return mode == "npx"
						}
						return command == "adapter-path"
					}
					got := DetectAgents(find, probe)[tc.index]
					for _, pkg := range probedPackages {
						if strings.HasPrefix(pkg, "@zed-industries/") {
							t.Fatalf("deprecated package %q must not be probed by DetectAgents", pkg)
						}
					}
					wantKind, wantPath := "acp", "adapter-path"
					var wantProbes []string
					if mode == "npx" {
						wantPath, wantProbes = "npx-path", []string{"npx-path"}
					} else if mode == "fallback" {
						wantKind, wantPath = "interactive", ""
						wantProbes = []string{"npx-path"}
					}
					if mode == "fallback" {
						if !got.Available || got.Kind != "interactive" || got.SupportsACP || !got.SupportsTUI || got.TUIPath != "native-path" || got.Path != "" || !reflect.DeepEqual(probes, wantProbes) {
							t.Fatalf("CLI-only fallback must keep ACP unpopulated and set interactive TUI: %#v, probes %#v", got, probes)
						}
						return
					}
					if !got.Available || got.Kind != wantKind || got.Path != wantPath || !reflect.DeepEqual(probes, wantProbes) {
						t.Fatalf("agent = %#v, probes = %#v; want %s %s and %#v", got, probes, wantKind, wantPath, wantProbes)
					}
				})
			}
		})
	}
}

func TestDetectAgentsProbeConcurrently(t *testing.T) {
	entered, release := make(chan string, 3), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	done := make(chan []DetectedAgent, 1)
	go func() {
		done <- DetectAgents(func(name string) string {
			if name == "npx" || name == "agy" {
				return name
			}
			return ""
		}, func(_ string, args []string, _ time.Duration) bool {
			entered <- args[2]
			<-release
			return true
		})
	}()
	seen := make(map[string]bool)
	for len(seen) < 3 {
		select {
		case name := <-entered:
			seen[name] = true
		case <-time.After(3 * time.Second):
			t.Fatal("npx probes were serialized")
		}
	}
	if !seen["@agentclientprotocol/claude-agent-acp"] || !seen["@agentclientprotocol/codex-acp"] || !seen["pi-acp"] {
		t.Fatalf("unexpected probes: %v", seen)
	}
	once.Do(func() { close(release) })
	wantAvailable := map[string]bool{"claude-code": true, "codex": true, "antigravity": true, "pi": true}
	for _, entry := range <-done {
		if wantAvailable[entry.ID] && (!entry.Available || entry.Kind != "acp") {
			t.Fatalf("discovery failed for %s: %+v", entry.ID, entry)
		}
	}
}

func TestDetectRunningEngineSkipsProbe(t *testing.T) {
	var finds, probes atomic.Int32
	running := make(map[string]DetectedAgent, len(builtinEngineSpecs))
	for _, spec := range builtinEngineSpecs {
		running[spec.id] = DetectedAgent{ID: spec.id, Command: "running-" + spec.id}
	}
	got := DetectAgentsWithRunning(func(string) string { finds.Add(1); return "" }, func(string, []string, time.Duration) bool {
		probes.Add(1)
		return false
	}, running)
	if finds.Load() != 0 || probes.Load() != 0 {
		t.Fatal("running adapters were probed again")
	}
	for _, entry := range got {
		if !entry.Available || entry.Command == "" {
			t.Fatalf("running adapter unavailable: %+v", entry)
		}
	}
}

func TestDetectCacheAndForceRefresh(t *testing.T) {
	var calls atomic.Int32
	service := &Service{deps: Deps{Discover: func(map[string]DetectedAgent) []DetectedAgent {
		call := calls.Add(1)
		return []DetectedAgent{{ID: "codex", Kind: "acp", Available: call > 1, Args: []string{"acp"}}}
	}}}
	first, second := service.List(), service.List()
	if calls.Load() != 1 || first[0].Available || second[0].Available {
		t.Fatalf("List did not reuse discovery: calls=%d, first=%+v, second=%+v", calls.Load(), first, second)
	}
	first[0].Args[0] = "mutated"
	if service.List()[0].Args[0] != "acp" {
		t.Fatal("caller mutated the cached command arguments")
	}
	refreshed := service.Detect()
	if calls.Load() != 2 || !refreshed[0].Available || !service.List()[0].Available {
		t.Fatalf("Detect did not replace the cache: calls=%d, engines=%+v", calls.Load(), refreshed)
	}
}

func TestDetectExpiredCacheRefreshesAsynchronously(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	service := &Service{
		registry:   []EngineInfo{{ID: "codex", Available: false}},
		detectedAt: time.Now().Add(-engineDetectionTTL),
		deps: Deps{Discover: func(map[string]DetectedAgent) []DetectedAgent {
			close(entered)
			<-release
			return []DetectedAgent{{ID: "codex", Available: true}}
		}},
	}
	listed := make(chan []EngineInfo, 1)
	go func() { listed <- service.List() }()
	select {
	case got := <-listed:
		if got[0].Available {
			t.Fatal("expected the previous discovery while refreshing")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("expired List blocked on a process probe")
	}
	<-entered
	service.detectMu.Lock()
	done := service.detectDone
	service.detectMu.Unlock()
	for i := 0; i < 2; i++ {
		if service.List()[0].Available {
			t.Fatal("in-flight refresh unexpectedly completed")
		}
	}
	once.Do(func() { close(release) })
	<-done
	if !service.List()[0].Available {
		t.Fatal("asynchronous discovery did not replace the cache")
	}
}

func TestLoadAdapter(t *testing.T) {
	if os.Getenv("TANGBAO_LOAD_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(2)
		}
		if req.Method == "session/load" {
			if req.Params.SessionID == "hang" {
				continue
			}
			if req.Params.SessionID != "adapter-session" {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"wrong ACP session id"}}`+"\n", req.ID)
				continue
			}
		}
		fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{}}`+"\n", req.ID)
	}
	os.Exit(0)
}

func loadTestService(t *testing.T) (*Service, *acpSession) {
	t.Helper()
	t.Setenv("TANGBAO_LOAD_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := acp.New(exe, []string{"-test.run=^TestLoadAdapter$"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	session := &acpSession{client: client, session: "adapter-session", loadSession: true}
	return &Service{sessions: map[string]*acpSession{"host-key": session}}, session
}

func TestLoadUsesAdapterSessionID(t *testing.T) {
	service, _ := loadTestService(t)
	if err := service.Load("host-key"); err != nil {
		t.Fatal(err)
	}
}

func TestLoadPreservesCapabilityCheck(t *testing.T) {
	service, session := loadTestService(t)
	session.loadSession = false
	if err := service.Load("host-key"); err == nil || err.Error() != "agent does not support session loading" {
		t.Fatalf("unsupported load = %v", err)
	}
	if err := service.Load("missing"); err == nil {
		t.Fatal("unknown session was accepted")
	}
}

func TestLoadHonorsSessionDeadline(t *testing.T) {
	service, session := loadTestService(t)
	session.session = "hang"
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	session.ctx = ctx
	if err := service.Load("host-key"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("load deadline = %v", err)
	}
}

func TestDetectDoesNotBlockStartOrSend(t *testing.T) {
	t.Setenv("TANGBAO_MUX_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var discoverFn func(map[string]DetectedAgent) []DetectedAgent
	service := newTestService(Deps{
		Discover: func(running map[string]DetectedAgent) []DetectedAgent {
			if discoverFn != nil {
				return discoverFn(running)
			}
			return nil
		},
	})
	entry := EngineInfo{ID: "codex", Command: exe, Args: []string{"-test.run=^TestACPMuxAdapter$"}, Kind: "acp"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cwd := t.TempDir()
	pool, err := service.acquireACPPool(ctx, entry, cwd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID) })
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	discoverFn = func(running map[string]DetectedAgent) []DetectedAgent {
		close(entered)
		<-release
		return []DetectedAgent{running[entry.ID]}
	}
	detected := make(chan []EngineInfo, 1)
	go func() { detected <- service.Detect() }()
	<-entered
	completed := make(chan error, 1)
	go func() {
		_, err := service.StartSession("tab", cwd, entry.ID, "")
		if err == nil {
			err = service.Send("tab", "hello", nil)
		}
		completed <- err
	}()
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("discovery blocked Start/Send")
	}
	once.Do(func() { close(release) })
	for _, result := range <-detected {
		if result.ID == entry.ID && (!result.Available || !result.Running) {
			t.Fatalf("running pool unavailable: %+v", result)
		}
	}
	if err := pool.client.Close(); err != nil {
		t.Fatal(err)
	}
	for _, result := range service.List() {
		if result.ID == entry.ID && result.Running {
			t.Fatal("failed pool still reported running")
		}
	}
}

func TestDetectDualModeAndPreserveTUIAcrossOverrides(t *testing.T) {
	paths := map[string]string{
		"claude-agent-acp": "adapter-claude",
		"claude":           "native-claude",
		"codex-acp":        "adapter-codex",
		"codex":            "native-codex",
		"agy":              "native-agy",
	}
	agents := DetectAgents(func(name string) string { return paths[name] }, func(string, []string, time.Duration) bool { return true })
	byID := make(map[string]DetectedAgent, len(agents))
	for _, a := range agents {
		byID[a.ID] = a
	}
	for _, id := range []string{"claude-code", "codex", "antigravity"} {
		a := byID[id]
		if !a.SupportsACP || !a.SupportsTUI || a.ACPCommand == "" || a.TUICommand == "" {
			t.Fatalf("expected dual-mode detection for %s, got %+v", id, a)
		}
	}

	nativeCmd := filepath.Join(t.TempDir(), "native-claude.exe")
	if err := os.WriteFile(nativeCmd, []byte("stub"), 0755); err != nil {
		t.Fatal(err)
	}
	base := EngineInfo{
		ID:          "claude-code",
		Label:       "Claude Code",
		Kind:        "acp",
		Available:   true,
		Path:        "adapter-claude",
		Command:     "adapter-claude",
		SupportsACP: true,
		ACPCommand:  "adapter-claude",
		SupportsTUI: true,
		TUICommand:  nativeCmd,
	}
	ov := applyBuiltinOverrideToEntry(base, BuiltinEngineOverride{
		ID:      "claude-code",
		Command: nativeCmd,
	}, false)
	if !ov.SupportsTUI || ov.TUICommand != nativeCmd {
		t.Fatalf("expected SupportsTUI preserved across override, got %+v", ov)
	}
	if !ov.SupportsACP || ov.ACPCommand == "" {
		t.Fatalf("expected SupportsACP updated on resolved override, got %+v", ov)
	}
}
