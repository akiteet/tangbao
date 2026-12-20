package acphost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	if pkgs := engineDefaultInstallPackages(spec.id); len(pkgs) > 0 {
		return "npm " + strings.Join(packageInstallArgsForMany("npm", pkgs), " ")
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

func isExternalACPCandidate(spec builtinEngineSpec, candidate agentCandidate) bool {
	if candidate.name == "npx" {
		return true
	}
	if len(spec.tuiCandidates) == 0 {
		return false
	}
	for _, tc := range spec.tuiCandidates {
		if strings.EqualFold(tc.name, candidate.name) {
			return false
		}
	}
	return true
}

func defaultACPModeForSpec(spec builtinEngineSpec) string {
	if len(spec.candidates) == 0 {
		return ""
	}
	if isExternalACPCandidate(spec, spec.candidates[0]) {
		return ACPModeAdapter
	}
	return ACPModeBuiltin
}

func detectBuiltinSpec(spec builtinEngineSpec, find func(string) string, probe func(string, []string, time.Duration) bool, withVersion bool) DetectedAgent {
	result := DetectedAgent{
		ID:                      spec.id,
		Label:                   spec.label,
		Kind:                    "interactive",
		InstallHint:             spec.installCommand(),
		ChatUIUnsupportedReason: spec.chatUIUnsupportedReason,
		ACPMode:                 defaultACPModeForSpec(spec),
	}

	// Layer 1: Agent CLI (TUI / core coding agent binary).
	for _, tc := range spec.tuiCandidates {
		tuiPath := find(tc.name)
		if tuiPath == "" || !isExecutableLive(tuiPath) {
			continue
		}
		tuiCmd, tuiArgs := AgentLaunchCommand(tuiPath, tc.args)
		result.CLIInstalled = true
		result.CLIPath = tuiPath
		result.SupportsTUI = true
		result.TUIPath = tuiPath
		result.TUICommand = tuiCmd
		result.TUIArgs = tuiArgs
		if len(tc.args) > 0 {
			result.TUILaunchArgs = append([]string(nil), tc.args...)
		} else {
			result.TUILaunchArgs = []string{}
		}
		if withVersion {
			result.CLIVersion = detectEngineVersion(spec.id, tuiPath)
		}
		break
	}

	// Layer 2: ACP Driver (built-in CLI flag or external protocol adapter).
	for _, candidate := range spec.candidates {
		if candidate.name == "npx" && len(spec.tuiCandidates) > 0 && !result.CLIInstalled {
			continue
		}
		path := find(candidate.name)
		if path == "" || !isExecutableLive(path) {
			continue
		}
		command, args := AgentLaunchCommand(path, candidate.args)
		if candidate.name != "npx" || probe(command, args, 2*time.Second) {
			if isExternalACPCandidate(spec, candidate) {
				result.ACPMode = ACPModeAdapter
			} else {
				result.ACPMode = ACPModeBuiltin
			}
			result.ACPInstalled = true
			result.ACPPath = path
			result.Path = path
			result.Command = command
			result.Args = args
			result.LaunchArgs = append([]string(nil), candidate.args...)
			result.ACPCommand = command
			result.ACPArgs = append([]string(nil), args...)
			if withVersion {
				if candidate.name == "npx" {
					result.ACPVersion = detectNpxCandidateVersion(candidate.args)
				} else if result.ACPMode == ACPModeBuiltin && result.CLIPath != "" && strings.EqualFold(filepath.Clean(path), filepath.Clean(result.CLIPath)) {
					result.ACPVersion = result.CLIVersion
				} else {
					result.ACPVersion = detectEngineVersion(spec.id, path)
				}
			}
			break
		}
	}

	// An external ACP adapter (e.g. pi-acp) left behind after uninstalling its
	// underlying Agent CLI (e.g. pi) is orphaned and must not be reported as available.
	result.AdapterOrphaned = result.ACPInstalled && result.ACPMode == ACPModeAdapter && len(spec.tuiCandidates) > 0 && !result.CLIInstalled
	result.SupportsACP = result.ACPInstalled && !result.AdapterOrphaned

	if result.SupportsACP {
		result.Kind = "acp"
	} else {
		result.Kind = "interactive"
		if result.AdapterOrphaned {
			result.ACPCommand = ""
			result.ACPArgs = nil
			result.Command = ""
			result.Args = nil
		}
	}
	result.Available = result.SupportsACP || result.SupportsTUI

	// Legacy Version field: never conflate an external adapter version with the Agent CLI version.
	if result.CLIVersion != "" {
		result.Version = result.CLIVersion
	} else if result.ACPMode != ACPModeAdapter && result.ACPVersion != "" {
		result.Version = result.ACPVersion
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
	if (name == "opencode" || name == "opencode2") && home != "" {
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
	engineVersionCacheMu  sync.RWMutex
	engineVersionCache    = make(map[versionCacheKey]string)
	engineLivenessCacheMu sync.RWMutex
	engineLivenessCache   = make(map[versionCacheKey]bool)
)

// InvalidateLivenessCache clears the cached executable liveness results so the
// next discovery scan re-checks dispatcher stubs and wrapper scripts.
func InvalidateLivenessCache() {
	engineLivenessCacheMu.Lock()
	clear(engineLivenessCache)
	engineLivenessCacheMu.Unlock()
}

func isStdinOnlyACPAdapter(base string) bool {
	return manifestStdinOnlyAdapters[strings.ToLower(strings.TrimSpace(base))]
}

func isKnownVersionCheckCLI(base string) bool {
	b := strings.ToLower(strings.TrimSpace(base))
	if b == "" || isStdinOnlyACPAdapter(b) {
		return false
	}
	return manifestVersionCheckCLIs[b]
}

// isExecutableLive verifies that a discovered executable or dispatcher stub is
// actually runnable rather than an orphaned shim whose target was uninstalled.
// Synthetic test paths that do not exist on disk return true so mock-based unit
// tests remain unaffected.
func isExecutableLive(execPath string) bool {
	execPath = strings.TrimSpace(execPath)
	if execPath == "" {
		return false
	}
	info, err := os.Stat(execPath)
	if err != nil {
		return true
	}
	if !info.Mode().IsRegular() {
		return false
	}
	ext := strings.ToLower(filepath.Ext(execPath))
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(execPath), ext))

	if runtime.GOOS == "windows" && (ext == ".cmd" || ext == ".bat") {
		if info.Size() <= 64*1024 {
			if data, readErr := os.ReadFile(execPath); readErr == nil {
				text := string(data)
				lower := strings.ToLower(text)
				// Fast path 1: standard npm cmd-shim -> verify target under node_modules exists.
				if strings.Contains(text, "SET dp0=%~dp0") && strings.Contains(lower, "node_modules") {
					return checkNpmCmdShimTargetLive(execPath, text)
				}
				// Fast path 2: Qoder / QoderCN dispatcher stub -> verify dispatcher + real binary exist.
				if strings.Contains(lower, "qodercn-dispatcher.ps1") || strings.Contains(lower, "qoder-dispatcher.ps1") {
					return checkQoderDispatcherLive(execPath, lower)
				}
			}
		}
		// Never run --version on stdin-only ACP adapters that may block on stdin.
		if isStdinOnlyACPAdapter(base) || !isKnownVersionCheckCLI(base) {
			return true
		}
		return cachedVersionLivenessCheck(execPath, info)
	}

	if runtime.GOOS != "windows" && isKnownVersionCheckCLI(base) && info.Size() > 0 && info.Size() <= 64*1024 {
		if data, readErr := os.ReadFile(execPath); readErr == nil && bytes.HasPrefix(data, []byte("#!")) {
			lower := strings.ToLower(string(data))
			if strings.Contains(lower, "dispatcher") || base == "qodercn" || base == "qoder" {
				return cachedVersionLivenessCheck(execPath, info)
			}
		}
	}
	return true
}

func checkNpmCmdShimTargetLive(shimPath, text string) bool {
	if _, _, ok := resolveNpmCmdShim(shimPath); ok {
		return true
	}
	if _, ok := resolveDirectExeCmdShim(shimPath); ok {
		return true
	}
	// Fallback: check if any quoted %dp0%\node_modules\... target exists on disk.
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	shimDir := filepath.Dir(shimPath)
	foundRef := false
	for _, line := range lines {
		lower := strings.ToLower(line)
		idx := strings.Index(lower, `"%dp0%\node_modules\`)
		if idx < 0 {
			continue
		}
		rest := line[idx+len(`"%dp0%\`):]
		end := strings.IndexByte(rest, '"')
		if end <= 0 {
			continue
		}
		rel := rest[:end]
		if strings.ContainsAny(rel, `%<>|&`) {
			continue
		}
		foundRef = true
		target := filepath.Join(shimDir, filepath.FromSlash(strings.ReplaceAll(rel, "\\", "/")))
		if fi, err := os.Stat(target); err == nil && fi.Mode().IsRegular() {
			return true
		}
	}
	return !foundRef
}

func checkQoderDispatcherLive(shimPath, lowerText string) bool {
	isCN := strings.Contains(lowerText, "qodercn-dispatcher.ps1")
	scriptName := "qoder-dispatcher.ps1"
	cliName := "qodercli"
	envVar := "QODER_CLI_BIN"
	homeSub := ".qoder"
	if isCN {
		scriptName = "qodercn-dispatcher.ps1"
		cliName = "qoderclicn"
		envVar = "QODERCN_CLI_BIN"
		homeSub = ".qoder-cn"
	}
	shimDir := filepath.Dir(shimPath)
	if fi, err := os.Stat(filepath.Join(shimDir, scriptName)); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if envBin := strings.TrimSpace(os.Getenv(envVar)); envBin != "" {
		if fi, err := os.Stat(envBin); err == nil && fi.Mode().IsRegular() {
			return true
		}
	}
	// Check relative to dispatcher dir (<root>/entry/qodercn.cmd -> <root>/bin/qoderclicn/qoderclicn.exe).
	relTarget := filepath.Join(filepath.Dir(shimDir), "bin", cliName, cliName+".exe")
	if fi, err := os.Stat(relTarget); err == nil && fi.Mode().IsRegular() {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		homeTarget := filepath.Join(home, homeSub, "bin", cliName, cliName+".exe")
		if fi, err := os.Stat(homeTarget); err == nil && fi.Mode().IsRegular() {
			return true
		}
	}
	if found, err := exec.LookPath(cliName); err == nil && found != "" {
		if !strings.EqualFold(filepath.Clean(found), filepath.Clean(shimPath)) {
			if fi, err := os.Stat(found); err == nil && fi.Mode().IsRegular() {
				return true
			}
		}
	}
	return false
}

func cachedVersionLivenessCheck(execPath string, info os.FileInfo) bool {
	key := versionCacheKey{path: execPath, modNano: info.ModTime().UnixNano(), size: info.Size()}
	engineLivenessCacheMu.RLock()
	cached, ok := engineLivenessCache[key]
	engineLivenessCacheMu.RUnlock()
	if ok {
		return cached
	}
	out, err := runReadOnlyCommand(execPath, []string{"--version"}, "", 2*time.Second)
	live := err == nil
	if live {
		if v := parseSemver(out); v != "" {
			engineVersionCacheMu.Lock()
			if len(engineVersionCache) > 256 {
				clear(engineVersionCache)
			}
			engineVersionCache[key] = v
			engineVersionCacheMu.Unlock()
		}
	}
	engineLivenessCacheMu.Lock()
	if len(engineLivenessCache) > 256 {
		clear(engineLivenessCache)
	}
	engineLivenessCache[key] = live
	engineLivenessCacheMu.Unlock()
	return live
}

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
	if isKnownVersionCheckCLI(base) {
		key := versionCacheKey{path: execPath, modNano: info.ModTime().UnixNano(), size: info.Size()}
		engineVersionCacheMu.RLock()
		cached, ok := engineVersionCache[key]
		engineVersionCacheMu.RUnlock()
		if ok {
			return cached
		}
		if out, err := runReadOnlyCommand(execPath, []string{"--version"}, "", 3*time.Second); err == nil {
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

func detectNpxCandidateVersion(args []string) string {
	var pkg string
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--no-install" {
			pkg = strings.TrimSpace(args[i+1])
			break
		}
	}
	if pkg == "" {
		return ""
	}
	for _, root := range candidateGlobalNodeModulesDirs("") {
		if v := readPackageVersion(filepath.Join(root, filepath.FromSlash(pkg), "package.json")); v != "" {
			return v
		}
	}
	return ""
}

// readVersionFromNodeShim extracts the package version from a Windows .cmd/.bat/.ps1/.bunx
// shim or POSIX symlink/wrapper script pointing into node_modules without spawning node/npm.
func readVersionFromNodeShim(execPath string) string {
	dir := filepath.Dir(execPath)
	if resolved, err := filepath.EvalSymlinks(execPath); err == nil && resolved != "" {
		resolvedDir := filepath.Dir(resolved)
		if !sameDir(resolvedDir, dir) || pathContainsNodeModules(resolvedDir) {
			if v := readNearestPackageJSONVersion(resolvedDir); v != "" {
				return v
			}
		}
	}
	if pathContainsNodeModules(dir) {
		if v := readNearestPackageJSONVersion(dir); v != "" {
			return v
		}
	}
	ext := strings.ToLower(filepath.Ext(execPath))
	stem := strings.TrimSuffix(execPath, filepath.Ext(execPath))
	if ext == ".cmd" || ext == ".bat" || ext == ".ps1" {
		if data, err := os.ReadFile(execPath); err == nil {
			if v := readVersionFromShimText(dir, string(data)); v != "" {
				return v
			}
		}
	}
	if runtime.GOOS == "windows" {
		for _, sibling := range []struct {
			path  string
			isBun bool
		}{
			{stem + ".bunx", true},
			{stem + ".cmd", false},
			{stem + ".ps1", false},
		} {
			if strings.EqualFold(sibling.path, execPath) {
				continue
			}
			if data, err := os.ReadFile(sibling.path); err == nil {
				text := string(data)
				if sibling.isBun {
					text = decodeBunxShim(data)
				}
				if v := readVersionFromShimText(dir, text); v != "" {
					return v
				}
			}
		}
	} else {
		// On POSIX, npm/pnpm/yarn/bun/volta shims may be shell wrapper scripts
		// rather than symlinks. Read small text wrappers (<= 64KB) safely.
		if info, err := os.Stat(execPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= 64*1024 {
			if data, err := os.ReadFile(execPath); err == nil && !bytes.ContainsRune(data[:min(len(data), 512)], 0) {
				if v := readVersionFromShimText(dir, string(data)); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func pathContainsNodeModules(p string) bool {
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(p)))
	return strings.Contains(norm, "/node_modules/") || strings.HasSuffix(norm, "/node_modules")
}

func candidateGlobalNodeModulesDirs(shimDir string) []string {
	var dirs []string
	seen := make(map[string]bool)
	add := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		dirs = append(dirs, clean)
	}
	if shimDir != "" {
		parent := filepath.Dir(shimDir)
		add(filepath.Join(shimDir, "node_modules"))
		add(filepath.Join(parent, "lib", "node_modules"))
		add(filepath.Join(parent, "node_modules"))
		add(filepath.Join(parent, "install", "global", "node_modules"))
		add(filepath.Join(shimDir, "global", "5", "node_modules"))
	}
	if appdata := strings.TrimSpace(os.Getenv("APPDATA")); appdata != "" {
		add(filepath.Join(appdata, "npm", "node_modules"))
	}
	if prefix := strings.TrimSpace(os.Getenv("NPM_CONFIG_PREFIX")); prefix != "" {
		add(filepath.Join(prefix, "node_modules"))
		add(filepath.Join(prefix, "lib", "node_modules"))
	}
	if pnpmHome := strings.TrimSpace(os.Getenv("PNPM_HOME")); pnpmHome != "" {
		add(filepath.Join(pnpmHome, "global", "5", "node_modules"))
		add(filepath.Join(pnpmHome, "node_modules"))
	}
	if bunGlobal := strings.TrimSpace(os.Getenv("BUN_INSTALL_GLOBAL_DIR")); bunGlobal != "" {
		add(filepath.Join(bunGlobal, "node_modules"))
	}
	if bunInstall := strings.TrimSpace(os.Getenv("BUN_INSTALL")); bunInstall != "" {
		add(filepath.Join(bunInstall, "install", "global", "node_modules"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".bun", "install", "global", "node_modules"))
		add(filepath.Join(home, ".npm-global", "lib", "node_modules"))
	}
	return dirs
}

func readVersionFromShimText(shimDir, text string) string {
	normalized := strings.ReplaceAll(text, "\\", "/")
	lower := strings.ToLower(normalized)
	searchFrom := 0
	for {
		relIdx := strings.Index(lower[searchFrom:], "node_modules/")
		if relIdx < 0 {
			break
		}
		idx := searchFrom + relIdx
		searchFrom = idx + len("node_modules/")

		// 1. Try resolving an explicit relative/absolute path containing node_modules/
		// (handles pnpm .pnpm store layouts and custom prefix wrappers).
		if resolvedDir := extractShimTargetDir(shimDir, normalized, idx); resolvedDir != "" {
			if v := readNearestPackageJSONVersion(resolvedDir); v != "" {
				return v
			}
		}

		// 2. Extract the package name immediately following node_modules/ and
		// probe standard npm/pnpm/yarn/bun global node_modules locations.
		rest := normalized[idx+len("node_modules/"):]
		if end := strings.IndexAny(rest, "\"'\r\n \t;)|&"); end >= 0 {
			rest = rest[:end]
		}
		pkg := parseNodeModulesRelPackage(rest)
		if pkg == "" {
			continue
		}
		for _, root := range candidateGlobalNodeModulesDirs(shimDir) {
			if v := readPackageVersion(filepath.Join(root, filepath.FromSlash(pkg), "package.json")); v != "" {
				return v
			}
		}
	}
	return ""
}

func extractShimTargetDir(shimDir, normalized string, nodeModulesIdx int) string {
	start := nodeModulesIdx
	for start > 0 {
		ch := normalized[start-1]
		if ch == '"' || ch == '\'' || ch == '\r' || ch == '\n' || ch == ' ' || ch == '\t' || ch == '=' {
			break
		}
		start--
	}
	end := nodeModulesIdx + len("node_modules/")
	for end < len(normalized) {
		ch := normalized[end]
		if ch == '"' || ch == '\'' || ch == '\r' || ch == '\n' || ch == ' ' || ch == '\t' || ch == ';' || ch == ')' || ch == '|' || ch == '&' {
			break
		}
		end++
	}
	token := strings.TrimSpace(normalized[start:end])
	if token == "" {
		return ""
	}
	// Expand common Windows/POSIX shim base-directory placeholders.
	for _, prefix := range []string{"%dp0%/", "%~dp0/", "%~dp0", "$basedir/", "${basedir}/", "$PSScriptRoot/"} {
		if len(token) >= len(prefix) && strings.EqualFold(token[:len(prefix)], prefix) {
			if shimDir == "" {
				return ""
			}
			rel := strings.TrimPrefix(token[len(prefix):], "/")
			full := filepath.Join(shimDir, filepath.FromSlash(rel))
			if info, err := os.Stat(full); err == nil {
				if info.IsDir() {
					return full
				}
				return filepath.Dir(full)
			}
			return ""
		}
	}
	if strings.ContainsAny(token, "%$") {
		return ""
	}
	full := filepath.FromSlash(token)
	if !filepath.IsAbs(full) {
		if shimDir == "" {
			return ""
		}
		full = filepath.Join(shimDir, full)
	}
	if info, err := os.Stat(full); err == nil {
		if info.IsDir() {
			return full
		}
		return filepath.Dir(full)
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

// probeEnvAllowlist restricts passive discovery/version-check subprocesses to
// non-secret OS, path, toolchain, and proxy variables so Tangbao-internal
// secrets and user API keys in the host environment are never exposed.
var probeEnvAllowlist = map[string]bool{
	"PATH":                    true,
	"PATHEXT":                 true,
	"SYSTEMROOT":              true,
	"SYSTEMDRIVE":             true,
	"WINDIR":                  true,
	"COMSPEC":                 true,
	"OS":                      true,
	"NUMBER_OF_PROCESSORS":    true,
	"PROCESSOR_ARCHITECTURE":  true,
	"PROCESSOR_IDENTIFIER":    true,
	"PROCESSOR_LEVEL":         true,
	"PROCESSOR_REVISION":      true,
	"HOME":                    true,
	"USERPROFILE":             true,
	"HOMEDRIVE":               true,
	"HOMEPATH":                true,
	"USER":                    true,
	"LOGNAME":                 true,
	"SHELL":                   true,
	"TERM":                    true,
	"COLORTERM":               true,
	"TMP":                     true,
	"TEMP":                    true,
	"TMPDIR":                  true,
	"APPDATA":                 true,
	"LOCALAPPDATA":            true,
	"PROGRAMDATA":             true,
	"PROGRAMFILES":            true,
	"PROGRAMFILES(X86)":       true,
	"COMMONPROGRAMFILES":      true,
	"COMMONPROGRAMFILES(X86)": true,
	"ALLUSERSPROFILE":         true,
	"XDG_CACHE_HOME":          true,
	"XDG_CONFIG_HOME":         true,
	"XDG_DATA_HOME":           true,
	"XDG_RUNTIME_DIR":         true,
	"XDG_STATE_HOME":          true,
	"LANG":                    true,
	"LC_ALL":                  true,
	"LC_CTYPE":                true,
	"LC_MESSAGES":             true,
	"NPM_CONFIG_PREFIX":       true,
	"NVM_DIR":                 true,
	"NVM_SYMLINK":             true,
	"PNPM_HOME":               true,
	"VOLTA_HOME":              true,
	"FNM_DIR":                 true,
	"BUN_INSTALL":             true,
	"BUN_INSTALL_BIN":         true,
	"BUN_INSTALL_GLOBAL_DIR":  true,
	"CARGO_HOME":              true,
	"RUSTUP_HOME":             true,
	"PYENV_ROOT":              true,
	"UV_TOOL_DIR":             true,
	"UV_PYTHON_INSTALL_DIR":   true,
	"HTTP_PROXY":              true,
	"HTTPS_PROXY":             true,
	"NO_PROXY":                true,
	"ALL_PROXY":               true,
	"SSL_CERT_FILE":           true,
	"SSL_CERT_DIR":            true,
	"NODE_EXTRA_CA_CERTS":     true,
	"TANGBAO_PROBE_HELPER":    true,
}

func sanitizedProbeEnv(extraEnv []string) []string {
	env := make([]string, 0, len(probeEnvAllowlist)+len(extraEnv))
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if probeEnvAllowlist[strings.ToUpper(key)] {
			env = append(env, entry)
		}
	}
	if len(extraEnv) > 0 {
		env = append(env, extraEnv...)
	}
	return env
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
	cmd.Env = sanitizedProbeEnv(extraEnv)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("无法创建标准输入管道：%w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("无法创建标准输出管道：%w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return fmt.Errorf("无法创建标准错误管道：%w", err)
	}
	stderrBuf := &cappedBuffer{limit: 2048}

	job, err := winproc.StartInProcessTree(cmd)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderrPipe.Close()
		return fmt.Errorf("启动进程失败：%w", err)
	}
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(stderrBuf, io.LimitReader(stderrPipe, 2048))
	}()
	waitDone := make(chan error, 1)
	cleanup := func() {
		_ = stdin.Close()
		_ = job.Terminate(1)
		_ = job.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = stdout.Close()
		_ = stderrPipe.Close()
		<-stderrDone
		go func() {
			waitDone <- cmd.Wait()
		}()
		timer := time.NewTimer(1500 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-waitDone:
		case <-timer.C:
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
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
		<-stderrDone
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
				cachedEntry.TUILaunchArgs = append([]string(nil), item.TUILaunchArgs...)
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
			if force {
				InvalidateLivenessCache()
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
		registry[i].TUILaunchArgs = append([]string(nil), registry[i].TUILaunchArgs...)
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
	InvalidateLivenessCache()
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
		entry.TUILaunchArgs = append([]string(nil), entry.TUILaunchArgs...)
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

	tuiLaunchArgs := append([]string(nil), agent.TUILaunchArgs...)
	if tuiLaunchArgs == nil && defaultTUIArgs != nil {
		tuiLaunchArgs = append([]string(nil), defaultTUIArgs...)
	}

	cliInstalled := agent.CLIInstalled || agent.SupportsTUI
	cliPath := strings.TrimSpace(agent.CLIPath)
	if cliPath == "" && cliInstalled {
		cliPath = strings.TrimSpace(agent.TUIPath)
	}
	cliVersion := strings.TrimSpace(agent.CLIVersion)
	acpInstalled := agent.ACPInstalled || hasACP || agent.AdapterOrphaned
	acpPath := strings.TrimSpace(agent.ACPPath)
	if acpPath == "" && acpInstalled {
		acpPath = strings.TrimSpace(agent.Path)
	}
	acpVersion := strings.TrimSpace(agent.ACPVersion)
	acpMode := strings.TrimSpace(agent.ACPMode)
	if acpMode == "" {
		if spec, ok := builtinEngineSpecByID(agent.ID); ok {
			acpMode = defaultACPModeForSpec(spec)
			if acpPath != "" {
				acpBase := strings.ToLower(strings.TrimSuffix(filepath.Base(acpPath), filepath.Ext(acpPath)))
				for _, tc := range spec.tuiCandidates {
					if strings.EqualFold(tc.name, acpBase) {
						acpMode = ACPModeBuiltin
						break
					}
				}
			}
		}
	}
	if cliVersion == "" && cliInstalled && acpMode != ACPModeAdapter && agent.Version != "" {
		cliVersion = agent.Version
	}
	if acpVersion == "" && acpInstalled && acpMode == ACPModeBuiltin && agent.Version != "" {
		acpVersion = agent.Version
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
		TUILaunchArgs:           tuiLaunchArgs,
		DefaultTUICommand:       defaultTUICmd,
		DefaultTUIArgs:          defaultTUIArgs,
		ChatUIUnsupportedReason: agent.ChatUIUnsupportedReason,

		CLIInstalled:    cliInstalled,
		CLIPath:         cliPath,
		CLIVersion:      cliVersion,
		ACPMode:         acpMode,
		ACPInstalled:    acpInstalled,
		ACPPath:         acpPath,
		ACPVersion:      acpVersion,
		AdapterOrphaned: agent.AdapterOrphaned,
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
	var unavailableIDs []string
	for _, agent := range agents {
		entry := engineFromDetection(agent)
		entries = append(entries, entry)
		if !entry.Available && isConfigurableBuiltinEngineID(entry.ID) {
			unavailableIDs = append(unavailableIDs, entry.ID)
		}
	}
	if len(unavailableIDs) > 0 {
		s.pruneDisabledOnlyOverrides(unavailableIDs...)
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
	InvalidateLivenessCache()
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
