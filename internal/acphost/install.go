package acphost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"tangbao/internal/provider/transport"
	"tangbao/internal/winproc"
)

func canInstallEngine(entry EngineInfo) bool {
	if entry.Custom {
		return false
	}
	return len(engineMissingInstallPackages(entry)) > 0
}

var engineInstallMu sync.Mutex

type EngineInstallResult struct {
	Output string `json:"output"`
}

type EngineUpdateStatus struct {
	ID               string `json:"id"`
	InstalledVersion string `json:"installedVersion"`
	LatestVersion    string `json:"latestVersion"`
	Status           string `json:"status"`
	Scope            string `json:"scope,omitempty"` // "engine" | "adapter"
	Message          string `json:"message"`
}

type packageManagers struct {
	npmExec   string
	npmRoot   string
	bunExec   string
	bunBinDir string
	bunRoot   string
}

type engineSource struct {
	manager    string // "npm", "bun", "agy", "qoder-self", "omp-self", "uv", "pip", "self", "custom-cmd"
	pkg        string
	root       string
	execPath   string
	updateArgs []string
	plan       string
	scope      string // "adapter" | "engine"
	reason     string
}

func enginePackageScope(engineID, pkg string) string {
	trimmed := strings.TrimSpace(pkg)
	switch trimmed {
	case "@agentclientprotocol/claude-agent-acp",
		"@zed-industries/claude-code-acp",
		"@agentclientprotocol/codex-acp",
		"@zed-industries/codex-acp",
		"pi-acp",
		"@github/copilot-language-server":
		return "adapter"
	}
	if e, ok := manifestEngineByID(strings.ToLower(strings.TrimSpace(engineID))); ok {
		if e.AdapterPackage != nil && strings.EqualFold(strings.TrimSpace(e.AdapterPackage.Name), trimmed) {
			return "adapter"
		}
		if e.CLIPackage != nil && strings.EqualFold(strings.TrimSpace(e.CLIPackage.Name), trimmed) {
			return "engine"
		}
	}
	return "engine"
}

var pypiLatestURLBase = "https://pypi.org/pypi"

// Install installs or updates an allowlisted ACP adapter using the host's npm/bun executable.
func (s *Service) Install(engineID string) (EngineInstallResult, error) {
	var request struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if json.Unmarshal([]byte(engineID), &request) == nil && request.ID != "" {
		if request.Action != "update" {
			return EngineInstallResult{}, fmt.Errorf("不支持此操作")
		}
		return s.manageEngine(request.ID, "update", "")
	}
	return s.manageEngine(engineID, "install", "")
}

func (s *Service) Uninstall(engineID string) (EngineInstallResult, error) {
	var request struct {
		ID   string `json:"id"`
		Plan string `json:"plan"`
	}
	if json.Unmarshal([]byte(engineID), &request) == nil && request.ID != "" {
		return s.manageEngine(request.ID, "uninstall", request.Plan)
	}
	return EngineInstallResult{}, fmt.Errorf("请先确认卸载计划")
}

// ManagedEngines identifies the adapter actually selected by discovery, not
// merely an unrelated global package with the same engine ID.
func (s *Service) ManagedEngines() (map[string]bool, error) {
	managed := make(map[string]bool)
	entries := s.ListAll()
	for id := range engineInstallPackages {
		managed["install:"+id] = true
	}
	pm := packageManagersFor(entries)
	customSpecs := s.customSpecMap()
	for _, entry := range entries {
		if entry.AdapterOrphaned && !entry.Custom {
			src := resolveEngineSource(entry, pm)
			if src.scope != "" {
				managed["scope:"+entry.ID+":"+src.scope] = true
			}
			if src.manager != "" && src.pkg != "" && src.plan != "" {
				managed["uninstall:"+entry.ID] = true
				managed["plan:"+entry.ID+":"+src.plan] = true
			}
			continue
		}
		if !entry.Available || entry.Kind != "acp" {
			continue
		}
		if entry.Custom {
			if spec, ok := customSpecs[entry.ID]; ok {
				src := resolveCustomEngineSource(entry, spec, pm)
				if src.manager != "" {
					managed[entry.ID] = true
					managed["update:"+entry.ID] = true
				} else if src.reason != "" {
					managed["reason:"+entry.ID+":"+src.reason] = true
				}
			}
			continue
		}
		src := resolveEngineSource(entry, pm)
		if src.scope != "" {
			managed["scope:"+entry.ID+":"+src.scope] = true
		}
		if entry.ID == "antigravity" || src.manager == "qoder-self" || src.manager == "omp-self" {
			managed["update:"+entry.ID] = true
			if src.plan != "" {
				managed["uninstall:"+entry.ID] = true
				managed["plan:"+entry.ID+":"+src.plan] = true
			} else if src.reason != "" {
				managed["reason:"+entry.ID+":"+src.reason] = true
			}
			continue
		}
		if src.manager != "" && src.pkg != "" {
			managed[entry.ID] = true
			managed["update:"+entry.ID] = true
			managed["uninstall:"+entry.ID] = true
			managed["plan:"+entry.ID+":"+src.plan] = true
		} else if src.reason != "" {
			managed["reason:"+entry.ID+":"+src.reason] = true
		}
	}
	return managed, nil
}

func (s *Service) proxyCommandEnv() []string {
	if s == nil || s.deps.ProxyEnv == nil {
		return nil
	}
	extra := s.deps.ProxyEnv()
	if len(extra) == 0 {
		return nil
	}
	return append(os.Environ(), extra...)
}

func formatQoderSelfUpdateError(engineID, detail string) error {
	label := builtinEngineLabel(engineID)
	lower := strings.ToLower(detail)
	if strings.Contains(lower, "timeout: 300000") || strings.Contains(lower, "operation was aborted") {
		cli := "qoderclicn"
		if engineID == "qoder" {
			cli = "qodercli"
		}
		return fmt.Errorf("更新 %s 失败：%s\n提示：%s 安装包约 109 MB，内置更新器硬编码 300 秒下载超时；当前直连速率偏慢易触发中断。建议开启系统代理后重试更新，或在终端手动执行 %s update。", label, detail, label, cli)
	}
	return fmt.Errorf("更新 %s 失败：%s", label, detail)
}

func (s *Service) customSpecMap() map[string]CustomEngineSpec {
	specs := s.ListCustomEngines()
	if len(specs) == 0 {
		return nil
	}
	out := make(map[string]CustomEngineSpec, len(specs))
	for _, spec := range specs {
		out[spec.ID] = spec
	}
	return out
}

// CheckUpdates performs a read-only update check for detected ACP engines.
// Individual check failures are reported per engine rather than as a global error.
func (s *Service) CheckUpdates() ([]EngineUpdateStatus, error) {
	return s.CheckUpdatesFor(s.ListAll())
}

// CheckUpdatesFor checks update status for the provided engine list.
func (s *Service) CheckUpdatesFor(entries []EngineInfo) ([]EngineUpdateStatus, error) {
	pm := packageManagersFor(entries)
	customSpecs := s.customSpecMap()
	var httpRT http.RoundTripper
	if s.deps.HTTPTransport != nil {
		httpRT = s.deps.HTTPTransport()
	}
	results := make([]EngineUpdateStatus, len(entries))
	var wg sync.WaitGroup
	for i, entry := range entries {
		wg.Add(1)
		go func(idx int, item EngineInfo) {
			defer wg.Done()
			if item.Custom {
				spec, hasSpec := customSpecs[item.ID]
				results[idx] = checkCustomEngineUpdate(item, spec, hasSpec, pm, httpRT)
				return
			}
			results[idx] = checkEngineUpdate(item, pm)
		}(i, entry)
	}
	wg.Wait()
	return results, nil
}

func checkEngineUpdate(entry EngineInfo, pm packageManagers) EngineUpdateStatus {
	if entry.Custom {
		return EngineUpdateStatus{ID: entry.ID, Status: "custom", Message: "自定义 ACP 引擎"}
	}
	if !entry.Available || entry.Kind != "acp" {
		return EngineUpdateStatus{ID: entry.ID, Status: "not-installed", Message: "未安装 ACP"}
	}
	if entry.ID == "antigravity" {
		installed := readAgyVersion(entry.Path)
		latest, err := fetchAgyLatestVersion(entry.Path)
		return buildEngineUpdateStatus(entry.ID, "engine", "内置 ACP 服务（agy）", "", installed, latest, err)
	}
	src := resolveEngineSource(entry, pm)
	if src.manager == "qoder-self" || src.manager == "omp-self" {
		installed := entry.Version
		if installed == "" {
			installed = detectEngineVersion(entry.ID, entry.Path)
		}
		latest, err := fetchQoderSelfLatestVersion(entry.Path, installed)
		label := entry.Label
		if label == "" {
			label = builtinEngineLabel(entry.ID)
		}
		return buildEngineUpdateStatus(entry.ID, "engine", label, "（官方自更新）", installed, latest, err)
	}
	if src.manager == "" || src.pkg == "" {
		reason := src.reason
		if reason == "" {
			reason = "未能识别安装来源"
		}
		installed := entry.Version
		if installed == "" {
			installed = detectEngineVersion(entry.ID, entry.Path)
		}
		return EngineUpdateStatus{ID: entry.ID, InstalledVersion: installed, Status: "unavailable", Scope: src.scope, Message: reason}
	}
	installed := readPackageVersion(filepath.Join(src.root, filepath.FromSlash(src.pkg), "package.json"))
	targetPackage := engineUpdatePackage(entry.ID, src.pkg)
	latest, err := fetchLatestVersion(src.manager, targetPackage, src.root, pm)
	targetLabel := fmt.Sprintf("%s（%s）", builtinEngineLabel(entry.ID), targetPackage)
	if src.scope == "adapter" {
		targetLabel = fmt.Sprintf("ACP 适配器（%s）", targetPackage)
	}
	return buildEngineUpdateStatus(entry.ID, src.scope, targetLabel, fmt.Sprintf("（%s）", src.manager), installed, latest, err)
}

func checkCustomEngineUpdate(entry EngineInfo, spec CustomEngineSpec, hasSpec bool, pm packageManagers, httpRT http.RoundTripper) EngineUpdateStatus {
	if !entry.Available || entry.Kind != "acp" {
		return EngineUpdateStatus{ID: entry.ID, InstalledVersion: entry.Version, Status: "custom", Message: "自定义 ACP 引擎"}
	}
	if !hasSpec {
		return EngineUpdateStatus{ID: entry.ID, InstalledVersion: entry.Version, Status: "custom", Message: "自定义 ACP 引擎"}
	}
	src := resolveCustomEngineSource(entry, spec, pm)
	installed := strings.TrimSpace(entry.Version)
	if installed == "" && src.root != "" && src.pkg != "" {
		installed = readPackageVersion(filepath.Join(src.root, filepath.FromSlash(src.pkg), "package.json"))
	}
	if installed == "" && len(spec.VersionArgs) > 0 && entry.Path != "" {
		if safeArgs, vErr := validateVersionArgs(spec.VersionArgs); vErr == nil && len(safeArgs) > 0 {
			if out, err := runReadOnlyCommand(entry.Path, safeArgs, "", 3*time.Second); err == nil {
				installed = parseSemver(out)
			}
		}
	}
	if installed == "" && (src.manager == "uv" || src.manager == "pip") {
		installed = readPythonPackageVersion(src.manager, src.pkg, src.execPath)
	}
	switch src.manager {
	case "":
		us := strings.ToLower(strings.TrimSpace(spec.UpdateSource))
		if us == "" || us == "auto" || us == "none" {
			return EngineUpdateStatus{ID: entry.ID, InstalledVersion: installed, Status: "custom", Message: "自定义 ACP 引擎"}
		}
		reason := src.reason
		if reason == "" {
			reason = "未能识别更新来源"
		}
		return EngineUpdateStatus{ID: entry.ID, InstalledVersion: installed, Status: "unavailable", Message: reason}
	case "npm", "bun":
		latest, err := fetchLatestVersion(src.manager, src.pkg, src.root, pm)
		return buildEngineUpdateStatus(entry.ID, "engine", fmt.Sprintf("自定义引擎（%s）", src.pkg), fmt.Sprintf("（%s）", src.manager), installed, latest, err)
	case "uv", "pip":
		latest, err := fetchPyPILatestVersion(src.pkg, httpRT)
		return buildEngineUpdateStatus(entry.ID, "engine", fmt.Sprintf("自定义引擎（%s）", src.pkg), fmt.Sprintf("（%s）", src.manager), installed, latest, err)
	case "self", "custom-cmd":
		return EngineUpdateStatus{ID: entry.ID, InstalledVersion: installed, Status: "custom", Message: "支持手动执行更新命令"}
	default:
		return EngineUpdateStatus{ID: entry.ID, InstalledVersion: installed, Status: "custom", Message: "自定义 ACP 引擎"}
	}
}

func buildEngineUpdateStatus(engineID, scope, targetLabel, sourceNote, installed, latest string, err error) EngineUpdateStatus {
	if err != nil || latest == "" {
		detail := "未返回版本号"
		if err != nil {
			detail = err.Error()
		}
		return EngineUpdateStatus{
			ID:               engineID,
			InstalledVersion: installed,
			Status:           "unavailable",
			Scope:            scope,
			Message:          fmt.Sprintf("检查失败：无法获取%s最新版本（%s）", targetLabel, detail),
		}
	}
	if installed == "" {
		return EngineUpdateStatus{
			ID:            engineID,
			LatestVersion: latest,
			Status:        "unavailable",
			Scope:         scope,
			Message:       fmt.Sprintf("%s当前版本未知，最新版本 %s%s", targetLabel, latest, sourceNote),
		}
	}
	if isVersionOutdated(installed, latest) {
		return EngineUpdateStatus{
			ID:               engineID,
			InstalledVersion: installed,
			LatestVersion:    latest,
			Status:           "update-available",
			Scope:            scope,
			Message:          fmt.Sprintf("%s可更新至 %s（当前 %s）%s", targetLabel, latest, installed, sourceNote),
		}
	}
	return EngineUpdateStatus{
		ID:               engineID,
		InstalledVersion: installed,
		LatestVersion:    latest,
		Status:           "up-to-date",
		Scope:            scope,
		Message:          fmt.Sprintf("%s已是最新 %s%s", targetLabel, installed, sourceNote),
	}
}

func packageManagersFor(entries []EngineInfo) packageManagers {
	for _, entry := range entries {
		if (entry.Available && entry.Kind == "acp") || entry.AdapterOrphaned {
			return detectPackageManagers()
		}
	}
	return packageManagers{}
}

func detectPackageManagers() packageManagers {
	var pm packageManagers
	pm.npmExec = FindAgentExecutable("npm")
	if pm.npmExec != "" {
		if out, err := runReadOnlyCommand(pm.npmExec, []string{"root", "-g"}, "", 5*time.Second); err == nil {
			pm.npmRoot = strings.TrimSpace(out)
		}
	}
	pm.bunExec = FindAgentExecutable("bun")
	if pm.bunExec != "" {
		if out, err := runReadOnlyCommand(pm.bunExec, []string{"pm", "bin", "-g"}, "", 5*time.Second); err == nil {
			pm.bunBinDir = strings.TrimSpace(out)
		}
		globalDir := strings.TrimSpace(os.Getenv("BUN_INSTALL_GLOBAL_DIR"))
		if globalDir == "" && pm.bunBinDir != "" {
			globalDir = filepath.Join(filepath.Dir(pm.bunBinDir), "install", "global")
		}
		if globalDir == "" {
			if bunInstall := strings.TrimSpace(os.Getenv("BUN_INSTALL")); bunInstall != "" {
				globalDir = filepath.Join(bunInstall, "install", "global")
			} else if home, err := os.UserHomeDir(); err == nil {
				globalDir = filepath.Join(home, ".bun", "install", "global")
			}
		}
		if globalDir != "" {
			pm.bunRoot = filepath.Join(globalDir, "node_modules")
		}
	}
	return pm
}

func resolveEngineSource(entry EngineInfo, pm packageManagers) engineSource {
	if entry.ID == "antigravity" {
		src := engineSource{manager: "agy", scope: "engine"}
		if paths, err := agyRemovalPaths(entry.Path); err == nil {
			src.plan = agyPlan(paths)
		} else {
			src.reason = "无法安全卸载：" + err.Error()
		}
		return src
	}
	pkgs, ok := engineAllowedPackages[entry.ID]
	if !ok {
		return engineSource{reason: "未能识别安装来源：不支持管理此引擎"}
	}
	if npxPkg := npxArgPackage(entry, pkgs); npxPkg != "" {
		if pm.npmRoot != "" && isDir(filepath.Join(pm.npmRoot, filepath.FromSlash(npxPkg))) {
			return engineSource{
				manager: "npm",
				pkg:     npxPkg,
				root:    pm.npmRoot,
				plan:    packageUninstallPlan("npm", npxPkg),
				scope:   enginePackageScope(entry.ID, npxPkg),
			}
		}
		return engineSource{reason: "未能识别安装来源：当前通过 npx 缓存运行，非 npm/bun 全局安装"}
	}
	entryPath := strings.TrimSpace(entry.Path)
	if entryPath == "" {
		entryPath = strings.TrimSpace(entry.ACPPath)
	}
	if pkg := matchBunPackage(entryPath, pkgs, pm); pkg != "" {
		return engineSource{
			manager: "bun",
			pkg:     pkg,
			root:    pm.bunRoot,
			plan:    packageUninstallPlan("bun", pkg),
			scope:   enginePackageScope(entry.ID, pkg),
		}
	}
	if pkg := matchNpmPackage(entryPath, pkgs, pm); pkg != "" {
		return engineSource{
			manager: "npm",
			pkg:     pkg,
			root:    pm.npmRoot,
			plan:    packageUninstallPlan("npm", pkg),
			scope:   enginePackageScope(entry.ID, pkg),
		}
	}
	if isQoderSelfUpdatable(entry) {
		src := engineSource{
			manager:  "qoder-self",
			pkg:      entry.ID,
			execPath: entryPath,
			scope:    "engine",
		}
		if paths, err := qoderRemovalPaths(entry.ID, entryPath); err == nil {
			src.plan = qoderPlan(paths)
		}
		return src
	}
	if isOmpSelfUpdatable(entry) {
		return engineSource{
			manager:  "omp-self",
			pkg:      entry.ID,
			execPath: entry.Path,
			scope:    "engine",
		}
	}
	if pm.npmExec == "" && pm.bunExec == "" {
		return engineSource{reason: "未能识别安装来源：未检测到 npm 或 bun"}
	}
	return engineSource{reason: "未能识别安装来源：当前可执行文件未指向 npm 或 bun 全局管理的受支持 ACP 包"}
}

func isQoderSelfUpdatable(entry EngineInfo) bool {
	if (entry.ID != "qodercn" && entry.ID != "qoder") || strings.TrimSpace(entry.Path) == "" {
		return false
	}
	info, err := os.Stat(entry.Path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(entry.Path), filepath.Ext(entry.Path)))
	switch entry.ID {
	case "qodercn":
		if base != "qoderclicn" && base != "qodercn" {
			return false
		}
	case "qoder":
		if base != "qodercli" && base != "qoder" {
			return false
		}
	default:
		return false
	}
	return isExecutableLive(entry.Path)
}

func isOmpSelfUpdatable(entry EngineInfo) bool {
	if entry.ID != "omp" || strings.TrimSpace(entry.Path) == "" {
		return false
	}
	info, err := os.Stat(entry.Path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(entry.Path), filepath.Ext(entry.Path)))
	return base == "omp"
}

func resolveCustomEngineSource(entry EngineInfo, spec CustomEngineSpec, pm packageManagers) engineSource {
	source := strings.ToLower(strings.TrimSpace(spec.UpdateSource))
	pkgName := strings.TrimSpace(spec.PackageName)
	switch source {
	case "none":
		return engineSource{reason: "已关闭自动更新"}
	case "npm":
		if pkgName == "" || !npmPackageNamePattern.MatchString(pkgName) {
			return engineSource{reason: "未配置有效的 npm 包名"}
		}
		if pm.npmExec == "" {
			return engineSource{reason: "未检测到 npm"}
		}
		return engineSource{manager: "npm", pkg: pkgName, root: pm.npmRoot}
	case "bun":
		if pkgName == "" || !npmPackageNamePattern.MatchString(pkgName) {
			return engineSource{reason: "未配置有效的 bun 包名"}
		}
		if pm.bunExec == "" {
			return engineSource{reason: "未检测到 bun"}
		}
		return engineSource{manager: "bun", pkg: pkgName, root: pm.bunRoot}
	case "uv":
		if pkgName == "" || !pypiPackageNamePattern.MatchString(pkgName) {
			return engineSource{reason: "未配置有效的 uv/PyPI 包名"}
		}
		uvExec := FindAgentExecutable("uv")
		if uvExec == "" {
			return engineSource{reason: "未检测到 uv"}
		}
		return engineSource{manager: "uv", pkg: pkgName, execPath: uvExec}
	case "pip":
		if pkgName == "" || !pypiPackageNamePattern.MatchString(pkgName) {
			return engineSource{reason: "未配置有效的 pip/PyPI 包名"}
		}
		pipExec := findPipExecutable()
		if pipExec == "" {
			return engineSource{reason: "未检测到 pip"}
		}
		return engineSource{manager: "pip", pkg: pkgName, execPath: pipExec}
	case "self":
		if strings.TrimSpace(entry.Path) == "" {
			return engineSource{reason: "未找到可执行文件"}
		}
		args := append([]string(nil), spec.UpdateArgs...)
		if len(args) == 0 {
			args = []string{"update"}
		}
		return engineSource{manager: "self", execPath: entry.Path, updateArgs: args}
	case "custom":
		cmdText := strings.TrimSpace(spec.UpdateCommand)
		if cmdText == "" {
			return engineSource{reason: "未配置自定义更新命令"}
		}
		resolved := resolveCustomCommandPath(cmdText)
		if resolved == "" {
			return engineSource{reason: fmt.Sprintf("找不到更新命令 %q", cmdText)}
		}
		return engineSource{manager: "custom-cmd", execPath: resolved, updateArgs: append([]string(nil), spec.UpdateArgs...)}
	case "", "auto":
		if src := autoDetectCustomNodePackage(entry.Path, pm); src.manager != "" {
			return src
		}
		if pkgName != "" && npmPackageNamePattern.MatchString(pkgName) {
			if pm.bunExec != "" && pm.bunRoot != "" && isDir(filepath.Join(pm.bunRoot, filepath.FromSlash(pkgName))) {
				return engineSource{manager: "bun", pkg: pkgName, root: pm.bunRoot}
			}
			if pm.npmExec != "" {
				return engineSource{manager: "npm", pkg: pkgName, root: pm.npmRoot}
			}
			if pm.bunExec != "" {
				return engineSource{manager: "bun", pkg: pkgName, root: pm.bunRoot}
			}
		}
		return engineSource{reason: "自定义 ACP 引擎"}
	default:
		return engineSource{reason: fmt.Sprintf("不支持的更新来源：%s", source)}
	}
}

func autoDetectCustomNodePackage(entryPath string, pm packageManagers) engineSource {
	entryPath = strings.TrimSpace(entryPath)
	if entryPath == "" {
		return engineSource{}
	}
	if pm.bunExec != "" && pm.bunRoot != "" {
		if pkg := extractNodePackageForRoot(entryPath, pm.bunRoot, pm.bunBinDir, true); pkg != "" {
			return engineSource{manager: "bun", pkg: pkg, root: pm.bunRoot}
		}
	}
	if pm.npmExec != "" && pm.npmRoot != "" {
		if pkg := extractNodePackageForRoot(entryPath, pm.npmRoot, filepath.Dir(pm.npmRoot), false); pkg != "" {
			return engineSource{manager: "npm", pkg: pkg, root: pm.npmRoot}
		}
	}
	return engineSource{}
}

func extractNodePackageForRoot(entryPath, nodeModulesRoot, binDir string, isBun bool) string {
	if nodeModulesRoot == "" || entryPath == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(entryPath); err == nil && isWithinDir(nodeModulesRoot, resolved) {
		if rel, err := filepath.Rel(nodeModulesRoot, resolved); err == nil {
			if pkg := parseNodeModulesRelPackage(rel); pkg != "" && isDir(filepath.Join(nodeModulesRoot, filepath.FromSlash(pkg))) {
				return pkg
			}
		}
	}
	if binDir != "" && !sameDir(filepath.Dir(entryPath), binDir) {
		return ""
	}
	var texts []string
	if isBun && runtime.GOOS == "windows" {
		bunxPath := strings.TrimSuffix(entryPath, filepath.Ext(entryPath)) + ".bunx"
		if data, err := os.ReadFile(bunxPath); err == nil {
			texts = append(texts, decodeBunxShim(data))
		}
	}
	ext := strings.ToLower(filepath.Ext(entryPath))
	if runtime.GOOS != "windows" || ext == ".cmd" || ext == ".bat" {
		if data, err := os.ReadFile(entryPath); err == nil {
			texts = append(texts, string(data))
		}
	}
	for _, text := range texts {
		if pkg := extractPackageNameFromShimText(text); pkg != "" && isDir(filepath.Join(nodeModulesRoot, filepath.FromSlash(pkg))) {
			return pkg
		}
	}
	return ""
}

func parseNodeModulesRelPackage(rel string) string {
	parts := strings.Split(filepath.ToSlash(rel), "/")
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
	if !npmPackageNamePattern.MatchString(pkg) {
		return ""
	}
	return pkg
}

func extractPackageNameFromShimText(text string) string {
	normalized := strings.ReplaceAll(text, "\\", "/")
	idx := strings.Index(strings.ToLower(normalized), "node_modules/")
	if idx < 0 {
		return ""
	}
	rest := normalized[idx+len("node_modules/"):]
	if end := strings.IndexAny(rest, "\"'\r\n \t"); end >= 0 {
		rest = rest[:end]
	}
	return parseNodeModulesRelPackage(rest)
}

func findPipExecutable() string {
	if p := FindAgentExecutable("pip3"); p != "" {
		return p
	}
	return FindAgentExecutable("pip")
}

func npxArgPackage(entry EngineInfo, allowed []string) string {
	base := strings.ToLower(filepath.Base(entry.Path))
	if base != "npx" && base != "npx.cmd" && base != "npx.exe" && base != "npx.bat" {
		return ""
	}
	for i := 0; i < len(entry.Args)-1; i++ {
		if entry.Args[i] == "--no-install" {
			candidate := entry.Args[i+1]
			for _, pkg := range allowed {
				if candidate == pkg {
					return pkg
				}
			}
		}
	}
	return ""
}

func matchBunPackage(entryPath string, pkgs []string, pm packageManagers) string {
	if pm.bunExec == "" || pm.bunRoot == "" || entryPath == "" {
		return ""
	}
	for _, pkg := range pkgs {
		packageDir := filepath.Join(pm.bunRoot, filepath.FromSlash(pkg))
		if !isDir(packageDir) {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(entryPath); err == nil && isWithinDir(packageDir, resolved) {
			return pkg
		}
		if pm.bunBinDir == "" || !sameDir(filepath.Dir(entryPath), pm.bunBinDir) {
			continue
		}
		if runtime.GOOS == "windows" {
			bunxPath := strings.TrimSuffix(entryPath, filepath.Ext(entryPath)) + ".bunx"
			if data, err := os.ReadFile(bunxPath); err == nil && shimReferencesPackage(decodeBunxShim(data), pkg) {
				return pkg
			}
			ext := strings.ToLower(filepath.Ext(entryPath))
			if ext == ".cmd" || ext == ".bat" {
				if data, err := os.ReadFile(entryPath); err == nil && shimReferencesPackage(string(data), pkg) {
					return pkg
				}
			}
		} else if data, err := os.ReadFile(entryPath); err == nil && shimReferencesPackage(string(data), pkg) {
			return pkg
		}
	}
	return ""
}

func matchNpmPackage(entryPath string, pkgs []string, pm packageManagers) string {
	if pm.npmExec == "" || pm.npmRoot == "" || entryPath == "" {
		return ""
	}
	for _, pkg := range pkgs {
		packageDir := filepath.Join(pm.npmRoot, filepath.FromSlash(pkg))
		if !isDir(packageDir) {
			continue
		}
		if runtime.GOOS == "windows" {
			if sameDir(filepath.Dir(entryPath), filepath.Dir(pm.npmRoot)) {
				if data, err := os.ReadFile(entryPath); err == nil && shimReferencesPackage(string(data), pkg) {
					return pkg
				}
			}
		}
		if resolved, err := filepath.EvalSymlinks(entryPath); err == nil && isWithinDir(packageDir, resolved) {
			return pkg
		}
	}
	return ""
}

func decodeBunxShim(data []byte) string {
	// Bun writes Windows .bunx shims in UTF-16LE; keep raw fallback for plain text.
	if len(data) >= 2 && data[1] == 0 {
		u16 := make([]uint16, len(data)/2)
		for i := range u16 {
			u16[i] = uint16(data[2*i]) | uint16(data[2*i+1])<<8
		}
		return string(utf16.Decode(u16))
	}
	return string(data)
}

func shimReferencesPackage(text, pkg string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(text, "\\", "/"))
	return strings.Contains(normalized, "node_modules/"+strings.ToLower(pkg)+"/")
}

func isWithinDir(dir, target string) bool {
	rel, err := filepath.Rel(dir, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func packageUninstallPlan(manager, pkg string) string {
	if manager == "bun" {
		return "执行命令：bun remove -g " + pkg + "\n保留用户配置与凭据。"
	}
	return "执行命令：npm uninstall -g " + pkg + "\n保留用户配置与凭据。"
}

func readPackageVersion(packageJSONPath string) string {
	data, err := os.ReadFile(packageJSONPath)
	if err != nil {
		return ""
	}
	var manifest struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(data, &manifest) != nil {
		return ""
	}
	return strings.TrimSpace(manifest.Version)
}

var (
	semverPattern              = regexp.MustCompile(`(?:^|[\svV/])(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)`)
	agyChangelogVersionPattern = regexp.MustCompile(`(?m)^[ \t]*v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?):(?:\s|$)`)
)

func parseSemver(text string) string {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if matches := semverPattern.FindStringSubmatch(trimmed); len(matches) == 2 {
			return matches[1]
		}
	}
	return ""
}

func readAgyVersion(agyPath string) string {
	if strings.TrimSpace(agyPath) == "" {
		return ""
	}
	out, err := runReadOnlyCommand(agyPath, []string{"--version"}, "", 5*time.Second)
	if err != nil {
		return ""
	}
	return parseSemver(out)
}

func parseAgyChangelogLatest(out string) string {
	normalized := strings.ReplaceAll(out, "\r\n", "\n")
	if matches := agyChangelogVersionPattern.FindStringSubmatch(normalized); len(matches) == 2 {
		return matches[1]
	}
	return ""
}

func fetchAgyLatestVersion(agyPath string) (string, error) {
	if strings.TrimSpace(agyPath) == "" {
		return "", fmt.Errorf("未找到 agy 可执行文件")
	}
	out, err := runReadOnlyCommand(agyPath, []string{"changelog"}, "", 12*time.Second)
	if err != nil {
		return "", err
	}
	latest := parseAgyChangelogLatest(out)
	if latest == "" {
		return "", fmt.Errorf("未在 agy changelog 中找到版本号")
	}
	return latest, nil
}

var (
	qoderArrowVersionPattern  = regexp.MustCompile(`(?:[A-Za-z0-9._-]+/)?v?\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?\s*(?:->|→)\s*(?:[A-Za-z0-9._-]+/)?v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)`)
	qoderLatestVersionPattern = regexp.MustCompile(`(?i)latest(?:\s+version)?\s*[:=]?\s*(?:[A-Za-z0-9._-]+/)?v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)`)
)

func parseQoderUpdateCheck(out, installed string) string {
	normalized := strings.ReplaceAll(out, "\r\n", "\n")
	if m := qoderArrowVersionPattern.FindStringSubmatch(normalized); len(m) == 2 {
		return m[1]
	}
	if m := qoderLatestVersionPattern.FindStringSubmatch(normalized); len(m) == 2 {
		return m[1]
	}
	lower := strings.ToLower(normalized)
	if (strings.Contains(lower, "up to date") || strings.Contains(lower, "up-to-date") || strings.Contains(lower, "no update") || strings.Contains(normalized, "已是最新")) && strings.TrimSpace(installed) != "" {
		return strings.TrimSpace(installed)
	}
	lines := strings.Split(normalized, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if v := parseSemver(lines[i]); v != "" {
			return v
		}
	}
	return ""
}

func fetchQoderSelfLatestVersion(binPath, installed string) (string, error) {
	if strings.TrimSpace(binPath) == "" {
		return "", fmt.Errorf("未找到可执行文件")
	}
	out, err := runReadOnlyCommand(binPath, []string{"update", "--check"}, "", 15*time.Second)
	if err != nil {
		return "", err
	}
	latest := parseQoderUpdateCheck(out, installed)
	if latest == "" {
		return "", fmt.Errorf("未在 update --check 输出中找到版本号")
	}
	return latest, nil
}

func readPythonPackageVersion(manager, pkg, execPath string) string {
	if execPath == "" || pkg == "" {
		return ""
	}
	if manager == "pip" {
		if out, err := runReadOnlyCommand(execPath, []string{"show", pkg}, "", 6*time.Second); err == nil {
			for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "version:") {
					val := strings.TrimSpace(line[strings.IndexByte(line, ':')+1:])
					if val != "" {
						return val
					}
				}
			}
		}
		return ""
	}
	if manager == "uv" {
		if out, err := runReadOnlyCommand(execPath, []string{"tool", "list"}, "", 6*time.Second); err == nil {
			target := strings.ToLower(pkg)
			for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
				fields := strings.Fields(line)
				if len(fields) >= 2 && strings.ToLower(fields[0]) == target {
					if v := parseSemver(fields[1]); v != "" {
						return v
					}
					return strings.TrimPrefix(fields[1], "v")
				}
			}
		}
	}
	return ""
}

func fetchPyPILatestVersion(pkg string, rt http.RoundTripper) (string, error) {
	if !pypiPackageNamePattern.MatchString(pkg) {
		return "", fmt.Errorf("无效的 PyPI 包名：%q", pkg)
	}
	if rt == nil {
		rt = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(pypiLatestURLBase, "/") + "/" + url.PathEscape(pkg) + "/json"
	data, err := (transport.Config{
		Client: &http.Client{Transport: rt, Timeout: 10 * time.Second},
	}).Request(ctx, http.MethodGet, endpoint, nil, nil, 1<<20)
	if err != nil {
		return "", err
	}
	var body struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return "", err
	}
	v := strings.TrimSpace(body.Info.Version)
	if v == "" {
		return "", fmt.Errorf("PyPI 未返回版本号")
	}
	return v, nil
}

func engineUpdatePackage(engineID, installed string) string {
	switch engineID {
	case "claude-code":
		if installed == "@zed-industries/claude-code-acp" {
			return engineInstallPackages[engineID]
		}
	case "codex":
		if installed == "@zed-industries/codex-acp" {
			return engineInstallPackages[engineID]
		}
	case "copilot":
		if installed == "@github/copilot-language-server" {
			return engineInstallPackages[engineID]
		}
	case "opencode":
		if installed == "opencode-ai" {
			return engineInstallPackages[engineID]
		}
	}
	return installed
}

func packageInstallArgs(manager, installed, target string) []string {
	spec := target + "@latest"
	if installed != target {
		// Replace the installed package in place so both generations never compete for the same CLI shim.
		spec = installed + "@npm:" + spec
	}
	if manager == "bun" {
		// Never pass --trust so untrusted npm/bun postinstall scripts are not executed with elevated trust.
		return []string{"add", "-g", spec}
	}
	return []string{"install", "-g", spec}
}

func packageInstallArgsForMany(manager string, pkgs []string) []string {
	specs := make([]string, 0, len(pkgs))
	for _, p := range pkgs {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			specs = append(specs, trimmed+"@latest")
		}
	}
	if manager == "bun" {
		return append([]string{"add", "-g"}, specs...)
	}
	return append([]string{"install", "-g"}, specs...)
}

func fetchLatestVersion(manager, pkg, root string, pm packageManagers) (string, error) {
	var out string
	var err error
	if manager == "bun" {
		// bun pm view requires a directory containing package.json (bun's install/global dir).
		globalDir := filepath.Dir(root)
		out, err = runReadOnlyCommand(pm.bunExec, []string{"pm", "view", pkg + "@latest", "version"}, globalDir, 12*time.Second)
	} else {
		out, err = runReadOnlyCommand(pm.npmExec, []string{"view", pkg + "@latest", "version"}, "", 12*time.Second)
	}
	if err != nil {
		return "", err
	}
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if trimmed := strings.Trim(strings.TrimSpace(lines[i]), "\"'"); trimmed != "" {
			return trimmed, nil
		}
	}
	return "", fmt.Errorf("未返回版本号")
}

func runReadOnlyCommand(execPath string, rawArgs []string, dir string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command, args := AgentLaunchCommand(execPath, rawArgs)
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = sanitizedProbeEnv(nil)
	if dir != "" && isDir(dir) {
		cmd.Dir = dir
	}
	winproc.Hide(cmd)
	output, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(output))
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("命令超时")
		}
		if text != "" {
			return "", fmt.Errorf("%s", text)
		}
		return "", err
	}
	return text, nil
}

func isVersionOutdated(installed, latest string) bool {
	norm := func(v string) (core string, pre bool) {
		v = strings.TrimSpace(v)
		v = strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V")
		if idx := strings.IndexByte(v, '+'); idx >= 0 {
			v = v[:idx]
		}
		if idx := strings.IndexByte(v, '-'); idx >= 0 {
			return v[:idx], true
		}
		return v, false
	}
	ic, ip := norm(installed)
	lc, lp := norm(latest)
	if ic == lc && ip == lp {
		return false
	}
	parseParts := func(core string) ([]int, bool) {
		raw := strings.Split(core, ".")
		parts := make([]int, len(raw))
		for i, s := range raw {
			n, err := strconv.Atoi(s)
			if err != nil {
				return nil, false
			}
			parts[i] = n
		}
		return parts, len(parts) > 0
	}
	iparts, iok := parseParts(ic)
	lparts, lok := parseParts(lc)
	if !iok || !lok {
		return strings.TrimSpace(installed) != strings.TrimSpace(latest)
	}
	maxLen := len(iparts)
	if len(lparts) > maxLen {
		maxLen = len(lparts)
	}
	for i := 0; i < maxLen; i++ {
		iv, lv := 0, 0
		if i < len(iparts) {
			iv = iparts[i]
		}
		if i < len(lparts) {
			lv = lparts[i]
		}
		if lv > iv {
			return true
		}
		if lv < iv {
			return false
		}
	}
	return ip && !lp
}

// Only the dedicated agy/bin installation directory is removable. Resolve
// links before checking containment so a junction cannot escape the home.
func agyRemovalPaths(path string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return nil, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(filepath.Clean(path), filepath.Clean(resolved)) {
		return nil, fmt.Errorf("不支持链接形式的 agy 安装")
	}
	dir := filepath.Dir(path)
	if !strings.EqualFold(filepath.Base(dir), "bin") || !strings.EqualFold(filepath.Base(filepath.Dir(dir)), "agy") {
		return nil, fmt.Errorf("无法安全识别 agy 安装目录")
	}
	for _, candidate := range []string{path, dir} {
		rel, err := filepath.Rel(home, candidate)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return nil, fmt.Errorf("拒绝删除用户目录之外的路径")
		}
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("agy 可执行文件不可用")
	}
	contents, err := os.ReadDir(dir)
	if err != nil || len(contents) != 1 || contents[0].Name() != filepath.Base(path) {
		return nil, fmt.Errorf("安装目录包含其他文件，无法安全卸载")
	}
	return []string{path, dir}, nil
}

func agyPlan(paths []string) string {
	return "将删除可执行文件：" + paths[0] + "；将删除安装目录：" + paths[1] + "；执行命令：无（由应用直接删除）。保留安装目录以外的配置与凭据。"
}

// qoderRemovalPaths identifies the standalone Qoder/QoderCN CLI binary and
// entry dispatcher stubs under ~/.qoder-cn or ~/.qoder while preserving all
// user configuration and credentials.
func qoderRemovalPaths(engineID, execPath string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return nil, err
	}
	absPath, err := filepath.Abs(execPath)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return nil, err
	}
	homeSub, cliName, entryName := ".qoder", "qodercli", "qoder"
	if engineID == "qodercn" {
		homeSub, cliName, entryName = ".qoder-cn", "qoderclicn", "qodercn"
	}
	root := filepath.Join(home, homeSub)
	if !isWithinDir(root, resolved) {
		return nil, fmt.Errorf("未位于 %s 官方安装目录内", root)
	}
	candidates := []string{
		filepath.Join(root, "bin", cliName, cliName+".exe"),
		filepath.Join(root, "bin", cliName, cliName),
		filepath.Join(root, "bin", cliName, "version.txt"),
		filepath.Join(root, "entry", entryName+".cmd"),
		filepath.Join(root, "entry", entryName+"-dispatcher.ps1"),
		filepath.Join(root, "entry", entryName+".ps1"),
	}
	var paths []string
	seen := make(map[string]bool)
	for _, cand := range candidates {
		info, statErr := os.Lstat(cand)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		key := strings.ToLower(filepath.Clean(cand))
		if seen[key] {
			continue
		}
		seen[key] = true
		paths = append(paths, cand)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("未找到可安全删除的 %s 文件", cliName)
	}
	return paths, nil
}

func qoderPlan(paths []string) string {
	return "将删除文件：" + strings.Join(paths, "、") + "；执行命令：无（由应用直接删除）。保留用户配置与凭据。"
}

func (s *Service) manageEngine(engineID, action, plan string) (EngineInstallResult, error) {
	if !engineInstallMu.TryLock() {
		return EngineInstallResult{}, fmt.Errorf("已有引擎安装正在进行")
	}
	defer engineInstallMu.Unlock()
	return s.manageEngineLocked(engineID, action, plan)
}

func (s *Service) manageEngineLocked(engineID, action, plan string) (EngineInstallResult, error) {
	var selected *EngineInfo
	for _, entry := range s.ListAll() {
		if entry.ID == engineID {
			e := entry
			selected = &e
			break
		}
	}
	if selected == nil {
		return EngineInstallResult{}, fmt.Errorf("未找到引擎")
	}
	if selected.Running {
		if action == "update" {
			if s.engineHasBusySessions(engineID) {
				return EngineInstallResult{}, fmt.Errorf("引擎正在执行任务，已跳过升级")
			}
		} else {
			return EngineInstallResult{}, fmt.Errorf("请先停止引擎再操作")
		}
	}
	if action != "install" {
		managed, err := s.ManagedEngines()
		if err != nil || !managed[action+":"+engineID] {
			return EngineInstallResult{}, fmt.Errorf("此安装来源不支持该操作")
		}
		if action == "uninstall" && !managed["plan:"+engineID+":"+plan] {
			return EngineInstallResult{}, fmt.Errorf("卸载计划已变化，请重新检测并确认")
		}
	}
	if selected.Running && action == "update" {
		if s.engineHasBusySessions(engineID) {
			return EngineInstallResult{}, fmt.Errorf("引擎正在执行任务，已跳过升级")
		}
		if _, err := s.StopAll(engineID); err != nil {
			return EngineInstallResult{}, fmt.Errorf("停止空闲引擎失败：%w", err)
		}
	}
	s.BeginEngineChange()
	removed := false
	var installed *EngineInfo
	defer func() { s.EndEngineChange(engineID, installed, removed) }()
	if engineID == "antigravity" && action != "install" {
		if action == "uninstall" {
			paths, err := agyRemovalPaths(selected.Path)
			if err != nil {
				return EngineInstallResult{}, err
			}
			if agyPlan(paths) != plan {
				return EngineInstallResult{}, fmt.Errorf("卸载计划已变化，请重新检测并确认")
			}
			if err := os.Remove(paths[0]); err != nil {
				return EngineInstallResult{}, fmt.Errorf("卸载失败：%w", err)
			}
			removed = true
			if err := os.Remove(paths[1]); err != nil {
				return EngineInstallResult{}, fmt.Errorf("可执行文件已删除，但无法删除安装目录：%w", err)
			}
			s.pruneDisabledOnlyOverrides(engineID)
			return EngineInstallResult{Output: agyPlan(paths)}, nil
		}
		command, args := AgentLaunchCommand(selected.Path, []string{"update"})
		cmd := exec.Command(command, args...)
		if env := s.proxyCommandEnv(); len(env) > 0 {
			cmd.Env = env
		}
		winproc.Hide(cmd)
		output := &installOutput{}
		cmd.Stdout, cmd.Stderr = output, output
		if err := cmd.Run(); err != nil {
			return EngineInstallResult{}, fmt.Errorf("更新内置 ACP 服务（agy）失败（agy update）：%s %w", strings.TrimSpace(output.String()), err)
		}
		return EngineInstallResult{Output: strings.TrimSpace(output.String())}, nil
	}
	if selected.Custom {
		if action != "update" {
			return EngineInstallResult{}, fmt.Errorf("自定义引擎不支持此操作")
		}
		spec, ok := s.findCustomEngineSpec(engineID)
		if !ok {
			return EngineInstallResult{}, fmt.Errorf("未找到自定义引擎配置")
		}
		pm := detectPackageManagers()
		src := resolveCustomEngineSource(*selected, spec, pm)
		var execBin string
		var execArgs []string
		switch src.manager {
		case "bun":
			if pm.bunExec == "" {
				return EngineInstallResult{}, fmt.Errorf("未找到 bun，无法执行该操作")
			}
			execBin = pm.bunExec
			execArgs = packageInstallArgs("bun", src.pkg, src.pkg)
		case "npm":
			if pm.npmExec == "" {
				return EngineInstallResult{}, fmt.Errorf("未找到 npm，无法执行该操作")
			}
			execBin = pm.npmExec
			execArgs = packageInstallArgs("npm", src.pkg, src.pkg)
		case "uv":
			execBin = src.execPath
			execArgs = []string{"tool", "upgrade", src.pkg}
		case "pip":
			execBin = src.execPath
			execArgs = []string{"install", "--upgrade", src.pkg}
		case "self", "custom-cmd":
			execBin = src.execPath
			execArgs = src.updateArgs
		default:
			return EngineInstallResult{}, fmt.Errorf("此安装来源不支持该操作")
		}
		command, args := AgentLaunchCommand(execBin, execArgs)
		cmd := exec.Command(command, args...)
		if env := s.proxyCommandEnv(); len(env) > 0 {
			cmd.Env = env
		}
		winproc.Hide(cmd)
		output := &installOutput{}
		cmd.Stdout, cmd.Stderr = output, output
		if err := cmd.Run(); err != nil {
			detail := strings.TrimSpace(output.String())
			if detail == "" {
				detail = err.Error()
			}
			return EngineInstallResult{}, fmt.Errorf("更新自定义引擎 %s 失败：%s", engineID, detail)
		}
		return EngineInstallResult{Output: strings.TrimSpace(output.String())}, nil
	}
	var pkg, managerExec string
	var rawArgs []string
	if action == "install" {
		if _, ok := engineInstallPackages[engineID]; !ok {
			return EngineInstallResult{}, fmt.Errorf("不支持安装此引擎")
		}
		pkgs := engineMissingInstallPackages(*selected)
		if len(pkgs) == 0 {
			return EngineInstallResult{}, fmt.Errorf("该引擎已完整安装，无需重复安装")
		}
		pkg = strings.Join(pkgs, " ")
		if npm := FindAgentExecutable("npm"); npm != "" {
			managerExec = npm
			rawArgs = packageInstallArgsForMany("npm", pkgs)
		} else if bun := FindAgentExecutable("bun"); bun != "" {
			managerExec = bun
			rawArgs = packageInstallArgsForMany("bun", pkgs)
		} else {
			return EngineInstallResult{}, fmt.Errorf("未找到 npm 或 bun，请先安装 Node.js/npm 或 Bun 并确保位于 PATH 中")
		}
	} else {
		pm := detectPackageManagers()
		src := resolveEngineSource(*selected, pm)
		if src.manager == "qoder-self" && action == "uninstall" {
			entryPath := strings.TrimSpace(selected.Path)
			if entryPath == "" {
				entryPath = strings.TrimSpace(selected.ACPPath)
			}
			paths, err := qoderRemovalPaths(engineID, entryPath)
			if err != nil {
				return EngineInstallResult{}, err
			}
			if qoderPlan(paths) != plan {
				return EngineInstallResult{}, fmt.Errorf("卸载计划已变化，请重新检测并确认")
			}
			for _, p := range paths {
				if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
					return EngineInstallResult{}, fmt.Errorf("卸载失败（无法删除 %s）：%w", p, err)
				}
			}
			removed = true
			s.pruneDisabledOnlyOverrides(engineID)
			return EngineInstallResult{Output: qoderPlan(paths)}, nil
		}
		if (src.manager == "qoder-self" || src.manager == "omp-self") && action == "update" {
			command, args := AgentLaunchCommand(selected.Path, []string{"update"})
			cmd := exec.Command(command, args...)
			if env := s.proxyCommandEnv(); len(env) > 0 {
				cmd.Env = env
			}
			winproc.Hide(cmd)
			output := &installOutput{}
			cmd.Stdout, cmd.Stderr = output, output
			if err := cmd.Run(); err != nil {
				detail := strings.TrimSpace(output.String())
				if detail == "" {
					detail = err.Error()
				}
				if src.manager == "qoder-self" {
					return EngineInstallResult{}, formatQoderSelfUpdateError(engineID, detail)
				}
				return EngineInstallResult{}, fmt.Errorf("更新 %s 失败：%s", builtinEngineLabel(engineID), detail)
			}
			return EngineInstallResult{Output: strings.TrimSpace(output.String())}, nil
		}
		if src.manager == "" || src.pkg == "" {
			return EngineInstallResult{}, fmt.Errorf("此安装来源不支持该操作")
		}
		if action == "uninstall" && src.plan != plan {
			return EngineInstallResult{}, fmt.Errorf("卸载计划已变化，请重新检测并确认")
		}
		pkg = src.pkg
		if action == "update" {
			pkg = engineUpdatePackage(engineID, src.pkg)
		}
		switch src.manager {
		case "bun":
			if pm.bunExec == "" {
				return EngineInstallResult{}, fmt.Errorf("未找到 bun，无法执行该操作")
			}
			managerExec = pm.bunExec
			if action == "update" {
				rawArgs = packageInstallArgs("bun", src.pkg, pkg)
			} else {
				rawArgs = []string{"remove", "-g", pkg}
			}
		case "npm":
			if pm.npmExec == "" {
				return EngineInstallResult{}, fmt.Errorf("未找到 npm，无法执行该操作")
			}
			managerExec = pm.npmExec
			if action == "update" {
				rawArgs = packageInstallArgs("npm", src.pkg, pkg)
			} else {
				rawArgs = []string{"uninstall", "-g", pkg}
			}
		default:
			return EngineInstallResult{}, fmt.Errorf("不支持的安装管理器：%s", src.manager)
		}
	}

	command, args := AgentLaunchCommand(managerExec, rawArgs)
	cmd := exec.Command(command, args...)
	if env := s.proxyCommandEnv(); len(env) > 0 {
		cmd.Env = env
	}
	winproc.Hide(cmd)
	output := &installOutput{}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(output.String())
		if detail == "" {
			detail = err.Error()
		}
		return EngineInstallResult{}, fmt.Errorf("%s %s 失败：%s", action, pkg, detail)
	}
	removed = action == "uninstall"
	if removed {
		s.pruneDisabledOnlyOverrides(engineID)
	}
	// Do not inject a synthetic half-populated EngineInfo here: EndEngineChange
	// clears detectedAt so the subsequent DetectAll() performs real two-layer
	// discovery and version probing for both Agent CLI and ACP adapter.
	return EngineInstallResult{Output: strings.TrimSpace(output.String())}, nil
}

// npm output is diagnostic only; bound memory use even for a noisy installer.
type installOutput struct {
	mu   sync.Mutex
	text string
}

func (o *installOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	const limit = 32768
	o.text += string(p)
	if len(o.text) > limit {
		o.text = o.text[len(o.text)-limit:]
	}
	return len(p), nil
}

func (o *installOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text
}
