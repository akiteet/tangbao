package acphost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"tangbao/internal/storage"
)

// CustomEnginesFilename is the JSON file inside the active data directory
// that stores user-defined custom ACP engine specifications.
const CustomEnginesFilename = "custom_acp_engines.json"

const defaultCustomEngineProbeTimeout = 8 * time.Second

// CustomEngineSpec defines a user-configured ACP-compatible coding agent.
type CustomEngineSpec struct {
	ID            string            `json:"id"`
	Label         string            `json:"label"`
	Command       string            `json:"command"`
	Args          []string          `json:"args,omitempty"`
	TUICommand    string            `json:"tuiCommand,omitempty"`
	TUIArgs       []string          `json:"tuiArgs,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Icon          string            `json:"icon,omitempty"`
	Enabled       bool              `json:"enabled"`
	UpdateSource  string            `json:"updateSource,omitempty"`
	PackageName   string            `json:"packageName,omitempty"`
	UpdateCommand string            `json:"updateCommand,omitempty"`
	UpdateArgs    []string          `json:"updateArgs,omitempty"`
	VersionArgs   []string          `json:"versionArgs,omitempty"`
}

var (
	customEngineIDPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	npmPackageNamePattern  = regexp.MustCompile(`^(?:@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`)
	pypiPackageNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// ValidateCustomEngineSpec normalizes and validates a CustomEngineSpec before saving.
func ValidateCustomEngineSpec(spec CustomEngineSpec) (CustomEngineSpec, error) {
	spec.ID = strings.ToLower(strings.TrimSpace(spec.ID))
	spec.Label = strings.TrimSpace(spec.Label)
	spec.Command = strings.TrimSpace(spec.Command)
	spec.Icon = strings.TrimSpace(spec.Icon)

	if spec.ID == "" {
		return CustomEngineSpec{}, errors.New("引擎 ID 不能为空")
	}
	if !customEngineIDPattern.MatchString(spec.ID) {
		return CustomEngineSpec{}, errors.New("引擎 ID 只能包含小写字母、数字、短横线或下划线，且须以字母或数字开头（最多 64 位）")
	}
	if IsBuiltinEngineID(spec.ID) {
		return CustomEngineSpec{}, fmt.Errorf("引擎 ID %q 与内置引擎冲突，请使用其他标识", spec.ID)
	}
	if spec.Label == "" {
		return CustomEngineSpec{}, errors.New("引擎名称不能为空")
	}
	if err := validateCustomCommandSpec(&spec); err != nil {
		return CustomEngineSpec{}, err
	}
	if err := validateCustomUpdateSpec(&spec); err != nil {
		return CustomEngineSpec{}, err
	}
	return spec, nil
}

func validateArgsSlice(args []string, label string) ([]string, error) {
	if len(args) == 0 {
		return nil, nil
	}
	cleaned := make([]string, len(args))
	for i, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return nil, fmt.Errorf("%s包含非法字符", label)
		}
		cleaned[i] = arg
	}
	return cleaned, nil
}

func validateEnvMap(env map[string]string) (map[string]string, error) {
	if len(env) == 0 {
		return nil, nil
	}
	cleaned := make(map[string]string, len(env))
	for k, v := range env {
		key := strings.TrimSpace(k)
		if key == "" || strings.ContainsAny(key, "=\x00\r\n") {
			return nil, fmt.Errorf("环境变量名 %q 无效", k)
		}
		if strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("环境变量 %q 的值包含非法字符", key)
		}
		cleaned[key] = v
	}
	return cleaned, nil
}

func validateCustomCommandSpec(spec *CustomEngineSpec) error {
	spec.Command = strings.TrimSpace(spec.Command)
	spec.TUICommand = strings.TrimSpace(spec.TUICommand)
	if strings.ContainsAny(spec.Command, "\x00\r\n") {
		return errors.New("启动命令包含非法字符")
	}
	if strings.ContainsAny(spec.TUICommand, "\x00\r\n") {
		return errors.New("终端启动命令包含非法字符")
	}
	args, err := validateArgsSlice(spec.Args, "启动参数")
	if err != nil {
		return err
	}
	spec.Command, spec.Args = NormalizeCommandAndArgs(spec.Command, args)
	if spec.Command == "" {
		return errors.New("启动命令不能为空")
	}
	tuiArgs, err := validateArgsSlice(spec.TUIArgs, "终端启动参数")
	if err != nil {
		return err
	}
	spec.TUICommand, spec.TUIArgs = NormalizeCommandAndArgs(spec.TUICommand, tuiArgs)
	env, err := validateEnvMap(spec.Env)
	if err != nil {
		return err
	}
	spec.Env = env
	return nil
}

func validateCustomUpdateSpec(spec *CustomEngineSpec) error {
	spec.UpdateSource = strings.ToLower(strings.TrimSpace(spec.UpdateSource))
	spec.PackageName = strings.TrimSpace(spec.PackageName)
	spec.UpdateCommand = strings.TrimSpace(spec.UpdateCommand)

	switch spec.UpdateSource {
	case "", "auto", "npm", "bun", "uv", "pip", "self", "custom", "none":
	default:
		return fmt.Errorf("不支持的更新来源：%q", spec.UpdateSource)
	}
	if strings.ContainsAny(spec.UpdateCommand, "\x00\r\n") {
		return errors.New("更新命令包含非法字符")
	}
	updateArgs, err := validateArgsSlice(spec.UpdateArgs, "更新参数")
	if err != nil {
		return err
	}
	spec.UpdateArgs = updateArgs
	versionArgs, err := validateVersionArgs(spec.VersionArgs)
	if err != nil {
		return err
	}
	spec.VersionArgs = versionArgs

	switch spec.UpdateSource {
	case "npm", "bun":
		if spec.PackageName == "" {
			return fmt.Errorf("更新来源为 %s 时包名不能为空", spec.UpdateSource)
		}
		if !npmPackageNamePattern.MatchString(spec.PackageName) {
			return fmt.Errorf("无效的 %s 包名：%q", spec.UpdateSource, spec.PackageName)
		}
	case "uv", "pip":
		if spec.PackageName == "" {
			return fmt.Errorf("更新来源为 %s 时包名不能为空", spec.UpdateSource)
		}
		if !pypiPackageNamePattern.MatchString(spec.PackageName) {
			return fmt.Errorf("无效的 %s 包名：%q", spec.UpdateSource, spec.PackageName)
		}
	case "custom":
		if spec.UpdateCommand == "" {
			return errors.New("更新来源为 custom 时更新命令不能为空")
		}
	default:
		if spec.PackageName != "" && !npmPackageNamePattern.MatchString(spec.PackageName) && !pypiPackageNamePattern.MatchString(spec.PackageName) {
			return fmt.Errorf("包名格式无效：%q", spec.PackageName)
		}
	}
	return nil
}

func cloneCustomEngineSpec(spec CustomEngineSpec) CustomEngineSpec {
	out := spec
	if len(spec.Args) > 0 {
		out.Args = append([]string(nil), spec.Args...)
	} else {
		out.Args = nil
	}
	if len(spec.TUIArgs) > 0 {
		out.TUIArgs = append([]string(nil), spec.TUIArgs...)
	} else {
		out.TUIArgs = nil
	}
	if len(spec.UpdateArgs) > 0 {
		out.UpdateArgs = append([]string(nil), spec.UpdateArgs...)
	} else {
		out.UpdateArgs = nil
	}
	if len(spec.VersionArgs) > 0 {
		out.VersionArgs = append([]string(nil), spec.VersionArgs...)
	} else {
		out.VersionArgs = nil
	}
	out.Env = cloneStringMap(spec.Env)
	return out
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (s *Service) customEnginesFilePath() (string, error) {
	dir := strings.TrimSpace(s.deps.DataDir)
	if dir == "" {
		var err error
		dir, err = storage.ResolveDataDir()
		if err != nil {
			return "", fmt.Errorf("无法定位数据目录：%w", err)
		}
	}
	return filepath.Join(dir, CustomEnginesFilename), nil
}

func (s *Service) ensureCustomEnginesLoadedLocked() {
	if s.customLoaded {
		return
	}
	s.customLoaded = true
	path, err := s.customEnginesFilePath()
	if err != nil {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var specs []CustomEngineSpec
	if json.Unmarshal(data, &specs) != nil {
		return
	}
	valid := make([]CustomEngineSpec, 0, len(specs))
	seen := make(map[string]bool, len(specs))
	for _, raw := range specs {
		spec, err := ValidateCustomEngineSpec(raw)
		if err != nil || seen[spec.ID] {
			continue
		}
		seen[spec.ID] = true
		valid = append(valid, spec)
	}
	s.customEngines = valid
}

func (s *Service) persistCustomEnginesLocked(specs []CustomEngineSpec) error {
	path, err := s.customEnginesFilePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("创建数据目录失败：%w", err)
	}
	if specs == nil {
		specs = []CustomEngineSpec{}
	}
	payload, err := json.MarshalIndent(specs, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化自定义引擎配置失败：%w", err)
	}
	payload = append(payload, '\n')
	if err := atomicWriteFile(path, payload); err != nil {
		return fmt.Errorf("保存自定义引擎配置失败：%w", err)
	}
	return nil
}

func atomicWriteFile(path string, data []byte) error {
	return atomicWriteFileWithPattern(path, data, ".custom_acp_engines-*.tmp")
}

func atomicWriteFileWithPattern(path string, data []byte, pattern string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// ListCustomEngines returns a copy of all saved custom ACP engine specs.
func (s *Service) ListCustomEngines() []CustomEngineSpec {
	s.customMu.Lock()
	defer s.customMu.Unlock()
	s.ensureCustomEnginesLoadedLocked()
	out := make([]CustomEngineSpec, len(s.customEngines))
	for i, spec := range s.customEngines {
		out[i] = cloneCustomEngineSpec(spec)
	}
	return out
}

// SaveCustomEngine validates, upserts, and atomically persists a custom ACP engine.
func (s *Service) SaveCustomEngine(spec CustomEngineSpec) error {
	normalized, err := ValidateCustomEngineSpec(spec)
	if err != nil {
		return err
	}
	s.customMu.Lock()
	s.ensureCustomEnginesLoadedLocked()
	next := make([]CustomEngineSpec, len(s.customEngines), len(s.customEngines)+1)
	copy(next, s.customEngines)
	replaced := false
	for i := range next {
		if next[i].ID == normalized.ID {
			next[i] = cloneCustomEngineSpec(normalized)
			replaced = true
			break
		}
	}
	if !replaced {
		next = append(next, cloneCustomEngineSpec(normalized))
	}
	if err := s.persistCustomEnginesLocked(next); err != nil {
		s.customMu.Unlock()
		return err
	}
	s.customEngines = next
	s.customMu.Unlock()
	s.invalidateDetectionCache()
	return nil
}

// DeleteCustomEngine deletes a saved custom ACP engine by ID.
func (s *Service) DeleteCustomEngine(id string) error {
	targetID := strings.ToLower(strings.TrimSpace(id))
	if targetID == "" {
		return errors.New("引擎 ID 不能为空")
	}
	s.customMu.Lock()
	s.ensureCustomEnginesLoadedLocked()
	idx := -1
	for i, spec := range s.customEngines {
		if spec.ID == targetID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.customMu.Unlock()
		return fmt.Errorf("未找到自定义引擎 %q", targetID)
	}
	next := make([]CustomEngineSpec, 0, len(s.customEngines)-1)
	next = append(next, s.customEngines[:idx]...)
	next = append(next, s.customEngines[idx+1:]...)
	if err := s.persistCustomEnginesLocked(next); err != nil {
		s.customMu.Unlock()
		return err
	}
	s.customEngines = next
	s.customMu.Unlock()
	_, _ = s.StopAll(targetID)
	s.invalidateDetectionCache()
	return nil
}

func (s *Service) findCustomEngineSpec(id string) (CustomEngineSpec, bool) {
	targetID := strings.ToLower(strings.TrimSpace(id))
	if targetID == "" {
		return CustomEngineSpec{}, false
	}
	for _, spec := range s.ListCustomEngines() {
		if spec.ID == targetID {
			return spec, true
		}
	}
	return CustomEngineSpec{}, false
}

// TestEngineCommand validates a launch command, arguments, and environment
// variables and performs a live ACP initialize handshake with a bounded timeout.
func (s *Service) TestEngineCommand(command string, args []string, envMap map[string]string) error {
	spec := CustomEngineSpec{Command: command, Args: args, Env: envMap}
	if err := validateCustomCommandSpec(&spec); err != nil {
		return err
	}
	resolvedPath := resolveCustomCommandPath(spec.Command)
	if resolvedPath == "" {
		return fmt.Errorf("找不到可执行文件 %q，请检查命令名称或填写完整路径", spec.Command)
	}
	launchCmd, launchArgs := AgentLaunchCommand(resolvedPath, spec.Args)
	var env []string
	if s.deps.ProxyEnv != nil {
		env = append(env, s.deps.ProxyEnv()...)
	}
	if len(spec.Env) > 0 {
		keys := make([]string, 0, len(spec.Env))
		for k := range spec.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			env = append(env, k+"="+spec.Env[k])
		}
	}
	return probeAgentACPDetailed(launchCmd, launchArgs, env, defaultCustomEngineProbeTimeout)
}

// TestCustomEngine validates the command specification and performs a live ACP
// initialize handshake with a bounded timeout, returning a Chinese error if it fails.
func (s *Service) TestCustomEngine(spec CustomEngineSpec) error {
	return s.TestEngineCommand(spec.Command, spec.Args, spec.Env)
}

func detectCustomEngineVersion(spec CustomEngineSpec, resolved string) string {
	if v := detectEngineVersion(spec.ID, resolved); v != "" {
		return v
	}
	if resolved != "" && len(spec.VersionArgs) > 0 {
		if safeArgs, vErr := validateVersionArgs(spec.VersionArgs); vErr == nil && len(safeArgs) > 0 {
			if out, err := runReadOnlyCommand(resolved, safeArgs, "", 3*time.Second); err == nil {
				if v := parseSemver(out); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func (s *Service) customEngineInfos() []EngineInfo { return s.customEngineEntries(true, false) }

func (s *Service) customEngineEntries(withVersion, includeDisabled bool) []EngineInfo {
	specs := s.ListCustomEngines()
	if len(specs) == 0 {
		return nil
	}
	infos := make([]EngineInfo, 0, len(specs))
	for _, spec := range specs {
		if !includeDisabled && !spec.Enabled {
			continue
		}
		resolved := resolveCustomCommandPath(spec.Command)
		supportsACP := resolved != ""
		command := spec.Command
		args := append([]string(nil), spec.Args...)
		var acpCmd string
		var acpArgs []string
		if supportsACP {
			command, args = AgentLaunchCommand(resolved, spec.Args)
			acpCmd = command
			acpArgs = append([]string(nil), args...)
		}
		defaultPath := resolved
		if defaultPath == "" {
			defaultPath = spec.Command
		}
		var supportsTUI bool
		tuiCmd := strings.TrimSpace(spec.TUICommand)
		tuiArgs := append([]string(nil), spec.TUIArgs...)
		defaultTUICmd := tuiCmd
		if tuiCmd != "" {
			if resolvedTUI := resolveCustomCommandPath(tuiCmd); resolvedTUI != "" {
				supportsTUI = true
				defaultTUICmd = resolvedTUI
				tuiCmd, tuiArgs = AgentLaunchCommand(resolvedTUI, spec.TUIArgs)
			}
		}
		kind := "acp"
		if !supportsACP && supportsTUI {
			kind = "interactive"
		}
		var version string
		if withVersion {
			version = detectCustomEngineVersion(spec, resolved)
		}
		acpMode := ACPModeBuiltin
		if supportsACP && supportsTUI {
			acpBase := strings.ToLower(strings.TrimSuffix(filepath.Base(resolved), filepath.Ext(resolved)))
			tuiBase := strings.ToLower(strings.TrimSuffix(filepath.Base(defaultTUICmd), filepath.Ext(defaultTUICmd)))
			if acpBase != tuiBase {
				acpMode = ACPModeAdapter
			}
		} else if supportsACP {
			acpBase := strings.ToLower(strings.TrimSuffix(filepath.Base(resolved), filepath.Ext(resolved)))
			if acpBase == "npx" || strings.HasSuffix(acpBase, "-acp") {
				acpMode = ACPModeAdapter
			}
		}
		var cliPath string
		if supportsTUI {
			cliPath = defaultTUICmd
		}
		infos = append(infos, EngineInfo{
			ID:                spec.ID,
			Label:             spec.Label,
			Command:           command,
			Args:              args,
			LaunchArgs:        append([]string(nil), spec.Args...),
			DefaultPath:       defaultPath,
			DefaultArgs:       append([]string(nil), spec.Args...),
			Env:               cloneStringMap(spec.Env),
			Icon:              spec.Icon,
			Custom:            true,
			Enabled:           spec.Enabled,
			Available:         supportsACP || supportsTUI,
			Kind:              kind,
			Path:              resolved,
			Version:           version,
			SupportsACP:       supportsACP,
			ACPCommand:        acpCmd,
			ACPArgs:           acpArgs,
			SupportsTUI:       supportsTUI,
			TUICommand:        tuiCmd,
			TUIArgs:           tuiArgs,
			TUILaunchArgs:     append([]string(nil), spec.TUIArgs...),
			DefaultTUICommand: defaultTUICmd,
			DefaultTUIArgs:    append([]string(nil), spec.TUIArgs...),
			CLIInstalled:      supportsTUI,
			CLIPath:           cliPath,
			ACPMode:           acpMode,
			ACPInstalled:      supportsACP,
			ACPPath:           resolved,
			ACPVersion:        version,
		})
	}
	return infos
}

var allowedVersionArgFlags = map[string]bool{
	"--version": true,
	"-v":        true,
	"-V":        true,
	"-version":  true,
	"version":   true,
}

func validateVersionArgs(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, nil
	}
	cleaned := make([]string, 0, len(args))
	for _, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return nil, errors.New("版本检查参数包含非法字符")
		}
		trimmed := strings.TrimSpace(arg)
		if trimmed == "" {
			continue
		}
		cleaned = append(cleaned, trimmed)
	}
	if len(cleaned) == 0 {
		return nil, nil
	}
	if len(cleaned) > 1 || !allowedVersionArgFlags[cleaned[0]] {
		return nil, errors.New("版本检查参数仅支持安全参数：--version、-v、-V、-version 或 version")
	}
	return cleaned, nil
}

func resolveCustomCommandPath(command string) string {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return ""
	}
	if filepath.IsAbs(trimmed) || strings.ContainsAny(trimmed, `/\`) {
		candidates := []string{trimmed}
		if runtime.GOOS == "windows" && filepath.Ext(trimmed) == "" {
			candidates = append(candidates, trimmed+".exe", trimmed+".cmd", trimmed+".bat", trimmed+".com")
		}
		for _, candidate := range candidates {
			info, err := os.Stat(candidate)
			if err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 != 0) {
				if abs, err := filepath.Abs(candidate); err == nil {
					return abs
				}
				return candidate
			}
		}
		return ""
	}
	return FindAgentExecutable(trimmed)
}
