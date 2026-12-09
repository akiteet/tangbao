package acphost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"tangbao/internal/winproc"
)

const engineDetectionTTL = 30 * time.Second

type agentCandidate struct {
	name string
	args []string
}

type builtinEngineSpec struct {
	catalogProtocol         string
	id                      string
	label                   string
	installHint             string
	chatUIUnsupportedReason string
	candidates              []agentCandidate
	tuiCandidates           []agentCandidate
}

var builtinEngineSpecs = []builtinEngineSpec{
	{
		catalogProtocol: "claude-control",
		id:              "claude-code",
		label:           "Claude Code",
		candidates: []agentCandidate{
			{"claude-agent-acp", nil},
			{"claude-code-acp", nil},
			{"npx", []string{"--offline", "--no-install", "@agentclientprotocol/claude-agent-acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "claude"},
		},
	},
	{
		catalogProtocol: "app-server",
		id:              "codex",
		label:           "Codex",
		candidates: []agentCandidate{
			{"codex-acp", nil},
			{"npx", []string{"--offline", "--no-install", "@agentclientprotocol/codex-acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "codex"},
		},
	},
	{
		id:          "antigravity",
		label:       "Antigravity",
		installHint: "安装 Antigravity CLI (agy)",
		candidates: []agentCandidate{
			{"agy", []string{"acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "agy"},
		},
	},
	{
		id:    "omp",
		label: "Oh My Pi",
		candidates: []agentCandidate{
			{"omp", []string{"acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "omp"},
		},
	},
	{
		id:    "pi",
		label: "Pi",
		candidates: []agentCandidate{
			{"pi-acp", nil},
			{"npx", []string{"--offline", "--no-install", "pi-acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "pi"},
		},
	},
	{
		id:    "codebuddy",
		label: "CodeBuddy",
		candidates: []agentCandidate{
			{"codebuddy", []string{"--acp"}},
			{"cbc", []string{"--acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "codebuddy"},
			{name: "cbc"},
		},
	},
	{
		id:    "opencode",
		label: "OpenCode",
		candidates: []agentCandidate{
			{"opencode2", []string{"acp"}},
			{"opencode", []string{"acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "opencode2"},
			{name: "opencode"},
		},
	},
	{
		id:    "kimi-cli",
		label: "Kimi Code",
		candidates: []agentCandidate{
			{"kimi", []string{"acp"}},
			{"kimi-cli", []string{"acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "kimi"},
			{name: "kimi-cli"},
		},
	},
	{
		id:    "copilot",
		label: "GitHub Copilot",
		candidates: []agentCandidate{
			{"copilot", []string{"--acp"}},
			{"copilot-language-server", []string{"--acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "copilot"},
		},
	},
	{
		id:    "qoder",
		label: "Qoder CLI",
		candidates: []agentCandidate{
			{"qodercli", []string{"--acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "qodercli"},
		},
	},
	{
		id:          "gemini",
		label:       "Gemini CLI",
		installHint: "npm install -g @google/gemini-cli",
		candidates: []agentCandidate{
			{"gemini", []string{"--acp"}},
			{"gemini-cli", []string{"--acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "gemini"},
			{name: "gemini-cli"},
		},
	},
	{
		id:    "qodercn",
		label: "QoderCN",
		candidates: []agentCandidate{
			{"qoderclicn", []string{"--acp"}},
			{"qodercn", []string{"--acp"}},
		},
		tuiCandidates: []agentCandidate{
			{name: "qoderclicn"},
			{name: "qodercn"},
		},
	},
}

// IsBuiltinEngineID reports whether id is reserved by a built-in engine.
func IsBuiltinEngineID(id string) bool {
	normalized := strings.ToLower(strings.TrimSpace(id))
	if normalized == "native" || normalized == "tangma" {
		return true
	}
	for _, spec := range builtinEngineSpecs {
		if spec.id == normalized {
			return true
		}
	}
	return false
}

func builtinEngineLabel(id string) string {
	for _, spec := range builtinEngineSpecs {
		if spec.id == id {
			return spec.label
		}
	}
	return id
}

func (spec builtinEngineSpec) installCommand() string {
	if pkg := engineInstallPackages[spec.id]; pkg != "" {
		return "npm " + strings.Join(packageInstallArgs("npm", pkg, pkg), " ")
	}
	return spec.installHint
}

func builtinEngineInstallHint(id string) string {
	for _, spec := range builtinEngineSpecs {
		if spec.id == id {
			return spec.installCommand()
		}
	}
	return ""
}

// DetectInstalledAgents reports installed tools separately from ACP-capable tools.
// Dedicated ACP adapters take precedence over the corresponding native CLI.
func DetectInstalledAgents(running map[string]DetectedAgent) []DetectedAgent {
	return DetectAgentsWithRunning(FindAgentExecutable, ProbeAgentACP, running)
}

func DetectAgents(find func(string) string, probe func(string, []string, time.Duration) bool) []DetectedAgent {
	return DetectAgentsWithRunning(find, probe, nil)
}

func DetectAgentsWithRunning(find func(string) string, probe func(string, []string, time.Duration) bool, running map[string]DetectedAgent) []DetectedAgent {
	return scanBuiltinEngines(find, probe, running, nil)
}

func scanBuiltinEngines(find func(string) string, probe func(string, []string, time.Duration) bool, running map[string]DetectedAgent, report func(DetectedAgent)) []DetectedAgent {
	specs := builtinEngineSpecs
	results := make([]DetectedAgent, len(specs))
	var wg sync.WaitGroup
	for i, spec := range specs {
		if existing, ok := running[spec.id]; ok {
			existing.Available = true
			if existing.InstallHint == "" {
				existing.InstallHint = spec.installCommand()
			}
			results[i] = existing
			continue
		}
		wg.Add(1)
		go func(idx int, spec builtinEngineSpec) {
			defer wg.Done()
			results[idx] = detectBuiltinSpec(spec, find, probe, true)
			if report != nil {
				report(results[idx])
			}
		}(i, spec)
	}
	wg.Wait()
	return results
}

func detectBuiltinSpec(spec builtinEngineSpec, find func(string) string, probe func(string, []string, time.Duration) bool, withVersion bool) DetectedAgent {
	result := DetectedAgent{ID: spec.id, Label: spec.label, Kind: "interactive", InstallHint: spec.installCommand(), ChatUIUnsupportedReason: spec.chatUIUnsupportedReason}
	for _, candidate := range spec.candidates {
		path := find(candidate.name)
		if path == "" {
			continue
		}
		command, args := AgentLaunchCommand(path, candidate.args)
		if candidate.name != "npx" || probe(command, args, 2*time.Second) {
			result.Kind, result.Path, result.Command, result.Args = "acp", path, command, args
			result.LaunchArgs = append([]string(nil), candidate.args...)
			result.SupportsACP = true
			result.ACPCommand = command
			result.ACPArgs = append([]string(nil), args...)
			if withVersion {
				result.Version = detectEngineVersion(spec.id, path)
			}
			break
		}
	}
	for _, tc := range spec.tuiCandidates {
		tuiPath := find(tc.name)
		if tuiPath == "" {
			continue
		}
		tuiCmd, tuiArgs := AgentLaunchCommand(tuiPath, tc.args)
		result.SupportsTUI = true
		result.TUIPath = tuiPath
		result.TUICommand = tuiCmd
		result.TUIArgs = tuiArgs
		if len(tc.args) > 0 {
			result.TUILaunchArgs = append([]string(nil), tc.args...)
		} else {
			result.TUILaunchArgs = []string{}
		}
		if withVersion && result.Version == "" {
			result.Version = detectEngineVersion(spec.id, tuiPath)
		}
		break
	}
	result.Available = result.SupportsACP || result.SupportsTUI
	if !result.SupportsACP && result.SupportsTUI {
		result.Kind = "interactive"
	}
	return result
}

func FindAgentExecutable(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		if absolute, err := filepath.Abs(path); err == nil {
			return absolute
		}
		return path
	}
	home, _ := os.UserHomeDir()
	dirs := []string{}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"), filepath.Join(home, ".npm-global", "bin"), filepath.Join(home, ".bun", "bin"))
	}
	if appdata := os.Getenv("APPDATA"); appdata != "" {
		dirs = append(dirs, filepath.Join(appdata, "npm"))
	}
	if prefix := os.Getenv("NPM_CONFIG_PREFIX"); prefix != "" {
		dirs = append(dirs, prefix, filepath.Join(prefix, "bin"))
	}
	if bunInstall := os.Getenv("BUN_INSTALL"); bunInstall != "" {
		dirs = append(dirs, filepath.Join(bunInstall, "bin"))
	}
	if bunBin := os.Getenv("BUN_INSTALL_BIN"); bunBin != "" {
		dirs = append(dirs, bunBin)
	}
	if name == "agy" {
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			dirs = append(dirs, filepath.Join(localAppData, "agy", "bin"))
		}
	}
	if name == "omp" {
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			dirs = append(dirs, filepath.Join(localAppData, "Tern", "omp", "bin"))
		}
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".omp", "bin"))
		}
	}
	if name == "qoderclicn" && home != "" {
		dirs = append(dirs, filepath.Join(home, ".qoder-cn", "bin", "qoderclicn"))
	}
	if name == "qodercn" && home != "" {
		dirs = append(dirs, filepath.Join(home, ".qoder-cn", "entry"))
	}
	if name == "opencode" && home != "" {
		dirs = append(dirs, filepath.Join(home, ".opencode", "bin"))
	}
	if runtime.GOOS != "windows" {
		dirs = append(dirs, "/usr/local/bin", "/opt/homebrew/bin")
	}
	names := []string{name}
	if runtime.GOOS == "windows" {
		names = []string{name + ".exe", name + ".cmd", name + ".bat", name + ".com"}
	}
	for _, dir := range dirs {
		for _, file := range names {
			path := filepath.Join(dir, file)
			info, err := os.Stat(path)
			if err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 != 0) {
				return path
			}
		}
	}
	return ""
}

type versionCacheKey struct {
	path    string
	modNano int64
	size    int64
}

var (
	engineVersionCacheMu sync.RWMutex
	engineVersionCache   = make(map[versionCacheKey]string)
)

// detectEngineVersion resolves the installed engine version without spawning
// slow or stdin-blocking ACP-only adapters. Returns "" for synthetic test paths.
func detectEngineVersion(engineID, execPath string) string {
	execPath = strings.TrimSpace(execPath)
	if execPath == "" {
		return ""
	}
	info, err := os.Stat(execPath)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	// Fast path 1: sibling version.txt (e.g. ~/.qoder-cn/bin/qoderclicn/version.txt).
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(execPath), "version.txt")); err == nil {
		if v := parseSemver(string(data)); v != "" {
			return v
		}
	}
	// Fast path 2: npm/bun shim or symlink -> read package.json directly (zero subprocesses).
	if v := readVersionFromNodeShim(execPath); v != "" {
		return v
	}
	// Fast path 3: only run --version on CLIs known to exit promptly on --version.
	// Never run --version on stdin-only ACP adapters (codex-acp, claude-agent-acp, pi-acp)
	// or generic shims like npx. Cache by (path, mtime, size) so periodic refreshes
	// avoid repeatedly spawning 500ms-2s subprocesses for unchanged binaries.
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(execPath), filepath.Ext(execPath)))
	switch base {
	case "agy", "omp", "qoderclicn", "qodercli", "codebuddy", "cbc", "kimi", "kimi-cli", "opencode", "copilot", "pi", "codex", "gemini", "gemini-cli":
		key := versionCacheKey{path: execPath, modNano: info.ModTime().UnixNano(), size: info.Size()}
		engineVersionCacheMu.RLock()
		cached, ok := engineVersionCache[key]
		engineVersionCacheMu.RUnlock()
		if ok {
			return cached
		}
		if out, err := runReadOnlyCommand(execPath, []string{"--version"}, "", 2*time.Second); err == nil {
			if v := parseSemver(out); v != "" {
				engineVersionCacheMu.Lock()
				if len(engineVersionCache) > 256 {
					clear(engineVersionCache)
				}
				engineVersionCache[key] = v
				engineVersionCacheMu.Unlock()
				return v
			}
		}
	}
	return ""
}

// readVersionFromNodeShim extracts the package version from a Windows .cmd/.bat/.bunx
// shim or POSIX symlink pointing into node_modules without spawning node/npm.
func readVersionFromNodeShim(execPath string) string {
	dir := filepath.Dir(execPath)
	if resolved, err := filepath.EvalSymlinks(execPath); err == nil && resolved != "" {
		if v := readNearestPackageJSONVersion(filepath.Dir(resolved)); v != "" {
			return v
		}
	}
	ext := strings.ToLower(filepath.Ext(execPath))
	if ext == ".cmd" || ext == ".bat" {
		if data, err := os.ReadFile(execPath); err == nil {
			if v := readVersionFromShimText(dir, string(data)); v != "" {
				return v
			}
		}
	}
	if runtime.GOOS == "windows" {
		bunxPath := strings.TrimSuffix(execPath, filepath.Ext(execPath)) + ".bunx"
		if data, err := os.ReadFile(bunxPath); err == nil {
			if v := readVersionFromShimText(dir, decodeBunxShim(data)); v != "" {
				return v
			}
		}
	}
	return ""
}

func readVersionFromShimText(shimDir, text string) string {
	normalized := strings.ReplaceAll(text, "\\", "/")
	idx := strings.Index(strings.ToLower(normalized), "node_modules/")
	if idx < 0 {
		return ""
	}
	rest := normalized[idx+len("node_modules/"):]
	// Cut at whitespace, quote, or end of line.
	end := strings.IndexAny(rest, "\"'\r\n \t")
	if end >= 0 {
		rest = rest[:end]
	}
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		return ""
	}
	pkg := parts[0]
	if strings.HasPrefix(pkg, "@") {
		if len(parts) < 2 || parts[1] == "" {
			return ""
		}
		pkg = parts[0] + "/" + parts[1]
	}
	candidates := []string{
		filepath.Join(shimDir, "node_modules", filepath.FromSlash(pkg), "package.json"),
		filepath.Join(filepath.Dir(shimDir), "install", "global", "node_modules", filepath.FromSlash(pkg), "package.json"),
	}
	for _, candidate := range candidates {
		if v := readPackageVersion(candidate); v != "" {
			return v
		}
	}
	return ""
}

func readNearestPackageJSONVersion(startDir string) string {
	dir := filepath.Clean(startDir)
	for range 6 {
		if v := readPackageVersion(filepath.Join(dir, "package.json")); v != "" {
			return v
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// AgentLaunchCommand resolves standard Windows npm .cmd shims directly to
// node.exe or their bundled native .exe (avoiding an extra cmd.exe spawn and
// intermediary batch wrapper), falling back to cmd.exe /d /c for generic
// .cmd/.bat wrappers.
func AgentLaunchCommand(path string, args []string) (string, []string) {
	if runtime.GOOS == "windows" && (strings.EqualFold(filepath.Ext(path), ".cmd") || strings.EqualFold(filepath.Ext(path), ".bat")) {
		if nodeExec, scriptPath, ok := resolveNpmCmdShim(path); ok {
			out := make([]string, 0, len(args)+1)
			out = append(out, scriptPath)
			out = append(out, args...)
			return nodeExec, out
		}
		if exePath, ok := resolveDirectExeCmdShim(path); ok {
			return exePath, append([]string(nil), args...)
		}
		command := os.Getenv("COMSPEC")
		if command == "" {
			command = filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
		}
		return command, append([]string{"/d", "/c", path}, args...)
	}
	return path, append([]string(nil), args...)
}

// resolveDirectExeCmdShim detects Windows npm .cmd shims that directly invoke a
// bundled native executable (e.g. `"%dp0%\node_modules\...\claude.exe" %*`).
func resolveDirectExeCmdShim(shimPath string) (string, bool) {
	if !strings.EqualFold(filepath.Ext(shimPath), ".cmd") {
		return "", false
	}
	info, err := os.Stat(shimPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 4096 {
		return "", false
	}
	data, err := os.ReadFile(shimPath)
	if err != nil {
		return "", false
	}
	text := string(data)
	if !strings.Contains(text, "SET dp0=%~dp0") {
		return "", false
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if !strings.HasSuffix(line, "%*") {
			return "", false
		}
		target := strings.TrimSpace(strings.TrimSuffix(line, "%*"))
		if !strings.HasPrefix(target, `"%dp0%\`) || !strings.HasSuffix(target, `"`) {
			return "", false
		}
		rel := strings.TrimSuffix(strings.TrimPrefix(target, `"%dp0%\`), `"`)
		if rel == "" || strings.ContainsAny(rel, `"%<>|&`) || !strings.EqualFold(filepath.Ext(rel), ".exe") {
			return "", false
		}
		exePath := filepath.Join(filepath.Dir(shimPath), filepath.FromSlash(strings.ReplaceAll(rel, "\\", "/")))
		if fi, err := os.Stat(exePath); err == nil && fi.Mode().IsRegular() {
			return exePath, true
		}
		return "", false
	}
	return "", false
}

// resolveNpmCmdShim detects standard npm cmd-shim `.cmd` wrappers on Windows
// and extracts the underlying node executable and JS entrypoint path.
func resolveNpmCmdShim(shimPath string) (string, string, bool) {
	if !strings.EqualFold(filepath.Ext(shimPath), ".cmd") {
		return "", "", false
	}
	info, err := os.Stat(shimPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 4096 {
		return "", "", false
	}
	data, err := os.ReadFile(shimPath)
	if err != nil {
		return "", "", false
	}
	text := string(data)
	if !strings.Contains(text, "SET dp0=%~dp0") || !strings.Contains(text, `"%_prog%"`) {
		return "", "", false
	}
	idx := strings.LastIndex(text, `"%_prog%"`)
	if idx < 0 {
		return "", "", false
	}
	tail := strings.TrimSpace(text[idx+len(`"%_prog%"`):])
	// Standard cmd-shim ends with: `"%dp0%\node_modules\..." %*`
	if !strings.HasSuffix(tail, "%*") {
		return "", "", false
	}
	tail = strings.TrimSpace(strings.TrimSuffix(tail, "%*"))
	if !strings.HasPrefix(tail, `"%dp0%\`) || !strings.HasSuffix(tail, `"`) {
		return "", "", false
	}
	rel := strings.TrimSuffix(strings.TrimPrefix(tail, `"%dp0%\`), `"`)
	if rel == "" || strings.ContainsAny(rel, `"%<>|&`) {
		return "", "", false
	}
	shimDir := filepath.Dir(shimPath)
	scriptPath := filepath.Join(shimDir, filepath.FromSlash(strings.ReplaceAll(rel, "\\", "/")))
	scriptInfo, err := os.Stat(scriptPath)
	if err != nil || !scriptInfo.Mode().IsRegular() {
		return "", "", false
	}
	nodeExec := filepath.Join(shimDir, "node.exe")
	if ni, err := os.Stat(nodeExec); err != nil || !ni.Mode().IsRegular() {
		found, err := exec.LookPath("node")
		if err != nil || found == "" {
			return "", "", false
		}
		if abs, err := filepath.Abs(found); err == nil {
			nodeExec = abs
		} else {
			nodeExec = found
		}
	}
	return nodeExec, scriptPath, true
}

// ProbeAgentACP requires a matching successful initialize response, not just a
// process that starts or prints JSON. It never contacts a local network port.
func ProbeAgentACP(command string, args []string, timeout time.Duration) bool {
	return probeAgentACPDetailed(command, args, nil, timeout) == nil
}

func probeAgentACPDetailed(command string, args []string, extraEnv []string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.Command(command, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("无法创建标准输入管道：%w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("无法创建标准输出管道：%w", err)
	}
	stderrBuf := &cappedBuffer{limit: 2048}
	cmd.Stderr = stderrBuf

	job, err := winproc.StartInProcessTree(cmd)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return fmt.Errorf("启动进程失败：%w", err)
	}
	cleanup := func() {
		_ = stdin.Close()
		_ = job.Terminate(1)
		_ = job.Close()
		_ = stdout.Close()
		waitDone := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(1500 * time.Millisecond):
		}
	}
	defer cleanup()

	_, err = stdin.Write([]byte("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{\"protocolVersion\":1,\"clientCapabilities\":{},\"clientInfo\":{\"name\":\"tangbao\",\"version\":\"1\"}}}\n"))
	if err != nil {
		return fmt.Errorf("写入 ACP initialize 请求失败：%w", err)
	}

	type probeOutcome struct {
		err error
	}
	outcomes := make(chan probeOutcome, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 1024*1024)
		for scanner.Scan() {
			var response struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      json.RawMessage `json:"id"`
				Result  *struct {
					ProtocolVersion int `json:"protocolVersion"`
				} `json:"result"`
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(scanner.Bytes(), &response) != nil || response.JSONRPC != "2.0" || string(bytes.TrimSpace(response.ID)) != "1" {
				continue
			}
			if len(response.Error) > 0 && string(bytes.TrimSpace(response.Error)) != "null" {
				var rpcErr struct {
					Message string `json:"message"`
				}
				if json.Unmarshal(response.Error, &rpcErr) == nil && strings.TrimSpace(rpcErr.Message) != "" {
					outcomes <- probeOutcome{err: fmt.Errorf("ACP 握手返回错误：%s", strings.TrimSpace(rpcErr.Message))}
					return
				}
				outcomes <- probeOutcome{err: fmt.Errorf("ACP 握手返回错误：%s", strings.TrimSpace(string(response.Error)))}
				return
			}
			if response.Result != nil {
				if response.Result.ProtocolVersion == 1 {
					outcomes <- probeOutcome{err: nil}
					return
				}
				outcomes <- probeOutcome{err: fmt.Errorf("ACP 协议版本不兼容：收到 v%d（需要 v1）", response.Result.ProtocolVersion)}
				return
			}
		}
		detail := strings.TrimSpace(stderrBuf.String())
		if detail != "" {
			outcomes <- probeOutcome{err: fmt.Errorf("进程已退出且未返回有效的 ACP initialize 响应（stderr: %s）", detail)}
			return
		}
		outcomes <- probeOutcome{err: errors.New("进程已退出且未返回有效的 ACP initialize 响应，请确认该命令支持 ACP 协议")}
	}()

	select {
	case outcome := <-outcomes:
		return outcome.err
	case <-ctx.Done():
		secs := int(timeout.Seconds())
		if secs <= 0 {
			secs = 1
		}
		hint := "请确认该命令支持 ACP 协议并传入正确的启动参数（如 --acp、acp 或 --mode acp）"
		if isOmpRPCArgs(command, args) {
			hint = "检测到 Oh My Pi 使用了非 ACP 参数（如 --mode rpc-ui）；请改为传入 acp（或 --mode acp）"
		}
		return fmt.Errorf("ACP 握手超时（%d 秒内未收到有效的 initialize 响应），%s", secs, hint)
	}
}

func isOmpRPCArgs(command string, args []string) bool {
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(command), filepath.Ext(command)))
	isOmp := base == "omp"
	for _, arg := range args {
		low := strings.ToLower(strings.TrimSpace(arg))
		if strings.HasSuffix(low, "omp.exe") || strings.HasSuffix(low, "/omp") || strings.HasSuffix(low, "\\omp") || low == "omp" {
			isOmp = true
		}
	}
	if !isOmp {
		return false
	}
	for _, arg := range args {
		low := strings.ToLower(strings.TrimSpace(arg))
		if low == "rpc" || low == "rpc-ui" || low == "--mode=rpc" || low == "--mode=rpc-ui" {
			return true
		}
	}
	return false
}

type cappedBuffer struct {
	mu    sync.Mutex
	limit int
	buf   bytes.Buffer
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit > 0 && b.buf.Len() < b.limit {
		remain := b.limit - b.buf.Len()
		if len(p) > remain {
			b.buf.Write(p[:remain])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Detect forces discovery and waits for the shared in-flight probe, returning
// only enabled engines (suitable for ADE pickers and session launch).
// List uses the 30-second cache and refreshes expired results asynchronously.
func (s *Service) Detect() []EngineInfo { return s.detect(true, false) }

func (s *Service) List() []EngineInfo { return s.detect(false, false) }

// DetectAll forces discovery and returns ALL built-in and custom engines,
// including disabled engines (with Enabled: false), for Settings management.
func (s *Service) DetectAll() []EngineInfo { return s.detect(true, true) }

// ListAll returns ALL built-in and custom engines (enabled and disabled) using
// the discovery cache, for Settings management.
func (s *Service) ListAll() []EngineInfo { return s.detect(false, true) }

// resolveEngineForStart resolves a single engine for session startup without
// blocking on full multi-engine discovery or `--version` probes when the cache
// is cold. When a custom Discover hook is injected (tests), it delegates to List.
func (s *Service) resolveEngineForStart(engineID string) (EngineInfo, bool) {
	if entry, ok := s.runningACPEngines()[engineID]; ok {
		return entry, true
	}
	// Fast path 1: check custom engine directly without touching built-in discovery.
	if spec, ok := s.findCustomEngineSpec(engineID); ok {
		if !spec.Enabled {
			return EngineInfo{}, false
		}
		resolved := resolveCustomCommandPath(spec.Command)
		available := resolved != ""
		command := spec.Command
		args := append([]string(nil), spec.Args...)
		if available {
			command, args = AgentLaunchCommand(resolved, spec.Args)
		}
		defaultPath := resolved
		if defaultPath == "" {
			defaultPath = spec.Command
		}
		return EngineInfo{
			ID:          spec.ID,
			Label:       spec.Label,
			Command:     command,
			Args:        args,
			LaunchArgs:  append([]string(nil), spec.Args...),
			DefaultPath: defaultPath,
			DefaultArgs: append([]string(nil), spec.Args...),
			Env:         cloneStringMap(spec.Env),
			Icon:        spec.Icon,
			Custom:      true,
			Enabled:     true,
			Available:   available,
			Kind:        "acp",
			Path:        resolved,
		}, true
	}
	// Fast path 2: read cached built-in entry if present (refresh asynchronously if stale).
	s.detectMu.Lock()
	var cachedEntry EngineInfo
	hasCached := false
	if s.changeDone == nil {
		for _, item := range s.registry {
			if item.ID == engineID {
				cachedEntry = item
				cachedEntry.Args = append([]string(nil), item.Args...)
				cachedEntry.LaunchArgs = append([]string(nil), item.LaunchArgs...)
				cachedEntry.DefaultArgs = append([]string(nil), item.DefaultArgs...)
				cachedEntry.ACPArgs = append([]string(nil), item.ACPArgs...)
				cachedEntry.TUIArgs = append([]string(nil), item.TUIArgs...)
				cachedEntry.Env = cloneStringMap(item.Env)
				hasCached = true
				break
			}
		}
		if hasCached && (s.detectedAt.IsZero() || time.Since(s.detectedAt) >= engineDetectionTTL) && s.detectDone == nil && !s.isClosing() {
			s.beginDetectionLocked()
		}
	}
	s.detectMu.Unlock()
	if hasCached {
		cachedEntry.Enabled = true
		if overrides := s.builtinOverridesMap(); len(overrides) > 0 {
			if ov, ok := overrides[cachedEntry.ID]; ok {
				cachedEntry = applyBuiltinOverrideToEntry(cachedEntry, ov, false)
			}
		}
		if !cachedEntry.Enabled {
			return EngineInfo{}, false
		}
		return cachedEntry, true
	}
	// Fast path 3: cold production start — probe ONLY the requested built-in spec
	// (skipping --version subprocesses) instead of scanning all 12 engines.
	if s.deps.Discover == nil {
		for _, spec := range builtinEngineSpecs {
			if spec.id != engineID {
				continue
			}
			agent := detectBuiltinSpec(spec, FindAgentExecutable, ProbeAgentACP, false)
			entry := engineFromDetection(agent)
			if overrides := s.builtinOverridesMap(); len(overrides) > 0 {
				if ov, ok := overrides[entry.ID]; ok {
					entry = applyBuiltinOverrideToEntry(entry, ov, false)
				}
			}
			if !entry.Enabled {
				return EngineInfo{}, false
			}
			return entry, true
		}
	}
	for _, candidate := range s.List() {
		if candidate.ID == engineID {
			if !candidate.Enabled {
				return EngineInfo{}, false
			}
			return candidate, true
		}
	}
	return EngineInfo{}, false
}

func (s *Service) detect(force, includeDisabled bool) []EngineInfo {
	list, err := s.discoverList(force, includeDisabled, nil, nil)
	if err != nil {
		log.Print(err)
	}
	return list
}

func (s *Service) discoverList(force, includeDisabled bool, diskCatalog []EngineInfo, publish func([]EngineInfo)) ([]EngineInfo, error) {
	s.detectMu.Lock()
	// Publish from the same registry that resolves launches. Disk seeds only a
	// new service; completed probes and local installation changes own it afterwards.
	if s.registry == nil && s.detectGeneration == 0 {
		s.registry = diskCatalog
	}
	for {
		if s.changeDone != nil {
			done := s.changeDone
			s.detectMu.Unlock()
			<-done
			s.detectMu.Lock()
			continue
		}
		cached := !s.detectedAt.IsZero()
		if !force && cached && time.Since(s.detectedAt) < engineDetectionTTL {
			break
		}
		if s.detectDone == nil {
			if s.isClosing() {
				break
			}
			s.beginDetectionLocked()
		}
		if !force && cached && publish == nil {
			break
		}
		done, generation := s.detectDone, s.detectGeneration
		changed := s.progressChanged
		if publish != nil && len(s.registry) > 0 {
			current := append([]EngineInfo(nil), s.registry...)
			s.detectMu.Unlock()
			publish(current)
		} else {
			s.detectMu.Unlock()
		}
		select {
		case <-done:
		case <-changed:
		}
		s.detectMu.Lock()
		if generation == s.detectGeneration && s.detectDone == nil && s.changeDone == nil {
			break
		}
	}
	cacheErr := s.catalogErr
	registry := make([]EngineInfo, len(s.registry))
	copy(registry, s.registry)
	for i := range registry {
		registry[i].Enabled = true
		registry[i].Args = append([]string(nil), registry[i].Args...)
		registry[i].LaunchArgs = append([]string(nil), registry[i].LaunchArgs...)
		registry[i].DefaultArgs = append([]string(nil), registry[i].DefaultArgs...)
		registry[i].ACPArgs = append([]string(nil), registry[i].ACPArgs...)
		registry[i].TUIArgs = append([]string(nil), registry[i].TUIArgs...)
		registry[i].Env = cloneStringMap(registry[i].Env)
	}
	s.detectMu.Unlock()
	if overrides := s.builtinOverridesMap(); len(overrides) > 0 {
		for i := range registry {
			if ov, ok := overrides[registry[i].ID]; ok {
				registry[i] = applyBuiltinOverrideToEntry(registry[i], ov, true)
			}
		}
	}
	disabledIDs := make(map[string]bool)
	if !includeDisabled {
		filtered := registry[:0]
		for _, item := range registry {
			if !item.Enabled {
				disabledIDs[item.ID] = true
				continue
			}
			filtered = append(filtered, item)
		}
		registry = filtered
	}
	for _, custom := range s.customEngineEntries(true, includeDisabled) {
		registry = appendEngineIfMissing(registry, custom)
	}
	for _, running := range s.runningACPEngines() {
		if !includeDisabled && disabledIDs[running.ID] {
			continue
		}
		merged := false
		for i := range registry {
			if registry[i].ID != running.ID {
				continue
			}
			merged = true
			if registry[i].HasOverride || registry[i].Custom || !registry[i].Enabled {
				registry[i].Running = true
				break
			}
			if !registry[i].Available {
				defaultPath := registry[i].DefaultPath
				defaultArgs := registry[i].DefaultArgs
				defaultTUI := registry[i].DefaultTUICommand
				defaultTUIArgs := registry[i].DefaultTUIArgs
				enabled := registry[i].Enabled
				registry[i] = running
				registry[i].Enabled = enabled
				if registry[i].DefaultPath == "" {
					registry[i].DefaultPath = defaultPath
				}
				if len(registry[i].DefaultArgs) == 0 {
					registry[i].DefaultArgs = defaultArgs
				}
				if registry[i].DefaultTUICommand == "" {
					registry[i].DefaultTUICommand = defaultTUI
				}
				if len(registry[i].DefaultTUIArgs) == 0 {
					registry[i].DefaultTUIArgs = defaultTUIArgs
				}
			} else {
				registry[i].Running = true
			}
			break
		}
		if !merged {
			running.Enabled = true
			registry = append(registry, running)
		}
	}
	return registry, cacheErr
}

func (s *Service) invalidateDetectionCache() {
	s.detectMu.Lock()
	s.detectedAt = time.Time{}
	s.detectMu.Unlock()
}

func (s *Service) runningACPEngines() map[string]EngineInfo {
	s.acpMu.Lock()
	defer s.acpMu.Unlock()
	running := make(map[string]EngineInfo, len(s.acpPools))
	for _, pool := range s.acpPools {
		select {
		case <-pool.initDone:
		default:
			continue
		}
		if pool.initErr != nil {
			continue
		}
		select {
		case <-pool.client.Failed():
			continue
		default:
		}
		entry := pool.entry
		entry.Available, entry.Running = true, true
		entry.Args = append([]string(nil), entry.Args...)
		entry.ACPArgs = append([]string(nil), entry.ACPArgs...)
		entry.TUIArgs = append([]string(nil), entry.TUIArgs...)
		entry.Env = cloneStringMap(entry.Env)
		running[entry.ID] = entry
	}
	return running
}

func engineFromDetection(agent DetectedAgent) EngineInfo {
	installHint := agent.InstallHint
	if installHint == "" {
		installHint = builtinEngineInstallHint(agent.ID)
	}
	isBuiltin := isConfigurableBuiltinEngineID(agent.ID)
	hasACP := agent.SupportsACP || (agent.Available && agent.Kind == "acp")

	// Canonical ACP defaults: installed ACP binary + launch args when ACP is
	// installed; otherwise canonical spec defaults (never blank and never
	// polluted by an interactive-only TUI fallback binary).
	var defaultPath string
	var defaultArgs []string
	if hasACP {
		defaultPath = strings.TrimSpace(agent.Path)
		if defaultPath == "" {
			defaultPath = builtinEngineDefaultCommand(agent.ID)
		}
		if len(agent.LaunchArgs) > 0 {
			defaultArgs = append([]string(nil), agent.LaunchArgs...)
		} else if len(agent.Args) > 0 && (agent.Command == "" || agent.Command == agent.Path) {
			defaultArgs = append([]string(nil), agent.Args...)
		} else if isBuiltin {
			defaultArgs = builtinEngineDefaultArgs(agent.ID)
		}
		defaultPath, defaultArgs = NormalizeCommandAndArgs(defaultPath, defaultArgs)
		if isBuiltin && defaultArgs == nil {
			defaultArgs = []string{}
		}
	} else if isBuiltin {
		defaultPath = builtinEngineDefaultCommand(agent.ID)
		defaultArgs = builtinEngineDefaultArgs(agent.ID)
	} else {
		defaultPath, defaultArgs = NormalizeCommandAndArgs(agent.Path, agent.LaunchArgs)
	}

	// Canonical TUI defaults: unwrapped TUI binary path when detected; otherwise
	// canonical spec TUI command and args (never blank for built-ins).
	var defaultTUICmd string
	var defaultTUIArgs []string
	if agent.SupportsTUI {
		defaultTUICmd = strings.TrimSpace(agent.TUIPath)
		if defaultTUICmd == "" {
			defaultTUICmd = strings.TrimSpace(agent.TUICommand)
		}
		if agent.TUILaunchArgs != nil {
			defaultTUIArgs = append([]string{}, agent.TUILaunchArgs...)
		} else if len(agent.TUIArgs) > 0 && (agent.TUICommand == "" || agent.TUICommand == defaultTUICmd) {
			defaultTUIArgs = append([]string{}, agent.TUIArgs...)
		} else if isBuiltin {
			defaultTUIArgs = builtinEngineDefaultTUIArgs(agent.ID)
		}
		defaultTUICmd, defaultTUIArgs = NormalizeCommandAndArgs(defaultTUICmd, defaultTUIArgs)
	} else if isBuiltin {
		defaultTUICmd = builtinEngineDefaultTUICommand(agent.ID)
		defaultTUIArgs = builtinEngineDefaultTUIArgs(agent.ID)
	}
	if defaultTUICmd == "" && isBuiltin {
		defaultTUICmd = builtinEngineDefaultTUICommand(agent.ID)
	}
	if isBuiltin && defaultTUIArgs == nil {
		defaultTUIArgs = []string{}
	}

	launchArgs := append([]string(nil), agent.LaunchArgs...)
	if len(launchArgs) == 0 && len(defaultArgs) > 0 {
		launchArgs = append([]string(nil), defaultArgs...)
	}

	entry := EngineInfo{
		ID:          agent.ID,
		Label:       agent.Label,
		Kind:        agent.Kind,
		Path:        agent.Path,
		DefaultPath: defaultPath,
		Command:     agent.Command,
		Args:        append([]string(nil), agent.Args...),
		LaunchArgs:  launchArgs,
		DefaultArgs: defaultArgs,
		Enabled:     true,
		Available:   agent.Available,
		Version:     agent.Version,
		InstallHint: installHint,

		SupportsACP:             agent.SupportsACP,
		ACPCommand:              agent.ACPCommand,
		ACPArgs:                 append([]string(nil), agent.ACPArgs...),
		SupportsTUI:             agent.SupportsTUI,
		TUICommand:              agent.TUICommand,
		TUIArgs:                 append([]string(nil), agent.TUIArgs...),
		DefaultTUICommand:       defaultTUICmd,
		DefaultTUIArgs:          defaultTUIArgs,
		ChatUIUnsupportedReason: agent.ChatUIUnsupportedReason,
	}
	entry.CanInstall = canInstallEngine(entry)
	return entry
}

func (s *Service) beginDetectionLocked() {
	s.detectDone = make(chan struct{})
	s.progressChanged = make(chan struct{})
	go s.refreshDetection(s.detectGeneration, s.detectDone)
}

func (s *Service) refreshDetection(generation uint64, done chan struct{}) {
	var agents []DetectedAgent
	if s.deps.Discover != nil {
		agents = s.deps.Discover(nil)
	} else {
		agents = scanBuiltinEngines(FindAgentExecutable, ProbeAgentACP, nil, func(agent DetectedAgent) {
			s.detectMu.Lock()
			defer s.detectMu.Unlock()
			if generation == s.detectGeneration {
				s.registry = appendEngineIfMissing(s.registry, engineFromDetection(agent))
				close(s.progressChanged)
				s.progressChanged = make(chan struct{})
			}
		})
	}
	entries := make([]EngineInfo, 0, len(agents))
	for _, agent := range agents {
		entries = append(entries, engineFromDetection(agent))
	}
	s.detectMu.Lock()
	defer s.detectMu.Unlock()
	if generation == s.detectGeneration {
		s.registry, s.detectedAt = entries, time.Now()
		s.catalogErr = s.saveCatalog(agents)
	}
	close(done)
	s.detectDone = nil
}

// BeginEngineChange invalidates in-flight discovery and keeps readers from
// observing a partially changed executable.
func (s *Service) BeginEngineChange() {
	s.detectMu.Lock()
	s.detectGeneration++
	s.changeDone = make(chan struct{})
	s.detectMu.Unlock()
}

func (s *Service) EndEngineChange(engineID string, installed *EngineInfo, removed bool) {
	s.detectMu.Lock()
	if removed {
		for i := range s.registry {
			if s.registry[i].ID == engineID {
				s.registry = append(s.registry[:i], s.registry[i+1:]...)
				break
			}
		}
	}
	if installed != nil {
		s.registry = appendEngineIfMissing(s.registry, *installed)
	}
	s.detectedAt = time.Time{}
	close(s.changeDone)
	s.changeDone = nil
	s.detectMu.Unlock()
}

func appendEngineIfMissing(registry []EngineInfo, candidate EngineInfo) []EngineInfo {
	for i := range registry {
		if registry[i].ID == candidate.ID {
			registry[i] = candidate
			return registry
		}
	}
	return append(registry, candidate)
}
