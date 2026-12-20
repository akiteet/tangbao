package acphost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"tangbao/internal/storage"
)

// BuiltinOverridesFilename is the JSON file inside the active data directory
// that stores user overrides for built-in ACP engine launch commands, args, and env.
const BuiltinOverridesFilename = "builtin_acp_overrides.json"

// BuiltinEngineOverride overrides launch command, arguments, and/or environment
// variables for a built-in ACP engine while preserving its official label and icon.
type BuiltinEngineOverride struct {
	ID         string            `json:"id"`
	Command    string            `json:"command,omitempty"`
	Args       *[]string         `json:"args,omitempty"`
	TUICommand string            `json:"tuiCommand,omitempty"`
	TUIArgs    *[]string         `json:"tuiArgs,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Disabled   bool              `json:"disabled,omitempty"`
}

func builtinEngineSpecByID(id string) (builtinEngineSpec, bool) {
	normalized := strings.ToLower(strings.TrimSpace(id))
	for _, spec := range builtinEngineSpecs {
		if spec.id == normalized {
			return spec, true
		}
	}
	return builtinEngineSpec{}, false
}

func isConfigurableBuiltinEngineID(id string) bool {
	_, ok := builtinEngineSpecByID(id)
	return ok
}

func builtinEngineDefaultCommand(id string) string {
	if spec, ok := builtinEngineSpecByID(id); ok && len(spec.candidates) > 0 {
		return spec.candidates[0].name
	}
	return ""
}

func builtinEngineDefaultArgs(id string) []string {
	if spec, ok := builtinEngineSpecByID(id); ok && len(spec.candidates) > 0 {
		if len(spec.candidates[0].args) == 0 {
			return []string{}
		}
		return append([]string(nil), spec.candidates[0].args...)
	}
	return nil
}

func builtinEngineDefaultTUICommand(id string) string {
	if spec, ok := builtinEngineSpecByID(id); ok && len(spec.tuiCandidates) > 0 {
		return spec.tuiCandidates[0].name
	}
	return ""
}

func builtinEngineDefaultTUIArgs(id string) []string {
	if spec, ok := builtinEngineSpecByID(id); ok && len(spec.tuiCandidates) > 0 {
		if len(spec.tuiCandidates[0].args) == 0 {
			return []string{}
		}
		return append([]string(nil), spec.tuiCandidates[0].args...)
	}
	return nil
}

// SplitCommandArgs splits a command-line string into tokens while preserving
// quoted substrings and Windows backslashes (only \" inside double quotes or \'
// inside single quotes escapes a quote character).
func SplitCommandArgs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	var cur strings.Builder
	var quote rune
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRuneInString(raw[i:])
		if quote != 0 {
			if r == '\\' && i+size < len(raw) {
				next, nextSize := utf8.DecodeRuneInString(raw[i+size:])
				if next == quote {
					cur.WriteRune(next)
					i += size + nextSize
					continue
				}
			}
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			i += size
			continue
		}
		if r == '"' || r == '\'' {
			quote = r
			i += size
			continue
		}
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			i += size
			continue
		}
		cur.WriteRune(r)
		i += size
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func existingCommandFileOnDisk(path string) bool {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return false
	}
	candidates := []string{trimmed}
	if runtime.GOOS == "windows" && filepath.Ext(trimmed) == "" && (filepath.IsAbs(trimmed) || strings.ContainsAny(trimmed, `/\`)) {
		candidates = append(candidates, trimmed+".exe", trimmed+".cmd", trimmed+".bat", trimmed+".com")
	}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func combineNormalizedArgs(prefix, existing []string) []string {
	if len(prefix) == 0 && len(existing) == 0 {
		return nil
	}
	out := make([]string, 0, len(prefix)+len(existing))
	out = append(out, prefix...)
	out = append(out, existing...)
	return out
}

// NormalizeCommandAndArgs ensures rawCmd is a pure executable token without
// inline CLI flags. If rawCmd does not point to an existing file on disk as-is
// and contains multiple tokens (e.g. "workbuddy" CLI "codebuddy --acp" or "\"C:\\Program Files\\app.exe\" --acp"),
// the leading executable is separated and trailing tokens are prepended to existingArgs.
func NormalizeCommandAndArgs(rawCmd string, existingArgs []string) (string, []string) {
	trimmed := strings.TrimSpace(rawCmd)
	if trimmed == "" {
		return "", combineNormalizedArgs(nil, existingArgs)
	}
	if existingCommandFileOnDisk(trimmed) {
		return trimmed, combineNormalizedArgs(nil, existingArgs)
	}
	if !strings.HasPrefix(trimmed, `"`) && !strings.HasPrefix(trimmed, `'`) && (filepath.IsAbs(trimmed) || strings.ContainsAny(trimmed, `/\`)) {
		for i := len(trimmed) - 1; i > 0; i-- {
			if trimmed[i] != ' ' && trimmed[i] != '\t' {
				continue
			}
			prefix := strings.TrimSpace(trimmed[:i])
			if prefix != "" && existingCommandFileOnDisk(prefix) {
				tail := SplitCommandArgs(trimmed[i:])
				return prefix, combineNormalizedArgs(tail, existingArgs)
			}
		}
	}
	tokens := SplitCommandArgs(trimmed)
	if len(tokens) == 0 {
		return "", combineNormalizedArgs(nil, existingArgs)
	}
	if len(tokens) == 1 {
		return tokens[0], combineNormalizedArgs(nil, existingArgs)
	}
	return tokens[0], combineNormalizedArgs(tokens[1:], existingArgs)
}

// ValidateBuiltinEngineOverride normalizes and validates a BuiltinEngineOverride.
func ValidateBuiltinEngineOverride(ov BuiltinEngineOverride) (BuiltinEngineOverride, error) {
	ov.ID = strings.ToLower(strings.TrimSpace(ov.ID))
	ov.Command = strings.TrimSpace(ov.Command)
	ov.TUICommand = strings.TrimSpace(ov.TUICommand)
	if ov.ID == "" {
		return BuiltinEngineOverride{}, errors.New("引擎 ID 不能为空")
	}
	if !isConfigurableBuiltinEngineID(ov.ID) {
		return BuiltinEngineOverride{}, fmt.Errorf("不支持覆盖非内置 ACP 引擎 %q", ov.ID)
	}
	if strings.ContainsAny(ov.Command, "\x00\r\n") {
		return BuiltinEngineOverride{}, errors.New("启动命令包含非法字符")
	}
	if strings.ContainsAny(ov.TUICommand, "\x00\r\n") {
		return BuiltinEngineOverride{}, errors.New("终端启动命令包含非法字符")
	}
	if ov.Args != nil {
		cleaned := make([]string, len(*ov.Args))
		for i, arg := range *ov.Args {
			if strings.ContainsRune(arg, 0) {
				return BuiltinEngineOverride{}, errors.New("启动参数包含非法字符")
			}
			cleaned[i] = arg
		}
		ov.Args = &cleaned
	}
	if ov.Command != "" {
		var existing []string
		if ov.Args != nil {
			existing = *ov.Args
		}
		normCmd, normArgs := NormalizeCommandAndArgs(ov.Command, existing)
		ov.Command = normCmd
		if ov.Args != nil || len(normArgs) > 0 {
			if normArgs == nil {
				normArgs = []string{}
			}
			ov.Args = &normArgs
		}
	}
	if ov.TUIArgs != nil {
		cleaned := make([]string, len(*ov.TUIArgs))
		for i, arg := range *ov.TUIArgs {
			if strings.ContainsRune(arg, 0) {
				return BuiltinEngineOverride{}, errors.New("终端启动参数包含非法字符")
			}
			cleaned[i] = arg
		}
		ov.TUIArgs = &cleaned
	}
	if ov.TUICommand != "" {
		var existing []string
		if ov.TUIArgs != nil {
			existing = *ov.TUIArgs
		}
		normTUI, normTUIArgs := NormalizeCommandAndArgs(ov.TUICommand, existing)
		ov.TUICommand = normTUI
		if ov.TUIArgs != nil || len(normTUIArgs) > 0 {
			if normTUIArgs == nil {
				normTUIArgs = []string{}
			}
			ov.TUIArgs = &normTUIArgs
		}
	}
	cleanedEnv, err := validateEnvMap(ov.Env)
	if err != nil {
		return BuiltinEngineOverride{}, err
	}
	ov.Env = cleanedEnv
	return ov, nil
}

func hasLaunchOverride(ov BuiltinEngineOverride) bool {
	return ov.Command != "" || ov.Args != nil || ov.TUICommand != "" || ov.TUIArgs != nil || len(ov.Env) > 0
}

func isEmptyBuiltinOverride(ov BuiltinEngineOverride) bool {
	return !ov.Disabled && !hasLaunchOverride(ov)
}

func cloneBuiltinEngineOverride(ov BuiltinEngineOverride) BuiltinEngineOverride {
	out := BuiltinEngineOverride{
		ID:         ov.ID,
		Command:    ov.Command,
		TUICommand: ov.TUICommand,
		Env:        cloneStringMap(ov.Env),
		Disabled:   ov.Disabled,
	}
	if ov.Args != nil {
		argsCopy := append([]string{}, (*ov.Args)...)
		out.Args = &argsCopy
	}
	if ov.TUIArgs != nil {
		argsCopy := append([]string{}, (*ov.TUIArgs)...)
		out.TUIArgs = &argsCopy
	}
	return out
}

func (s *Service) builtinOverridesFilePath() (string, error) {
	dir := strings.TrimSpace(s.deps.DataDir)
	if dir == "" {
		var err error
		dir, err = storage.ResolveDataDir()
		if err != nil {
			return "", fmt.Errorf("无法定位数据目录：%w", err)
		}
	}
	return filepath.Join(dir, BuiltinOverridesFilename), nil
}

func (s *Service) ensureBuiltinOverridesLoadedLocked() error {
	if s.overridesLoaded {
		return nil
	}
	path, err := s.builtinOverridesFilePath()
	if err != nil {
		return err
	}
	s.overridesLoaded = true
	s.builtinOverrides = make(map[string]BuiltinEngineOverride)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var rawList []BuiltinEngineOverride
	if json.Unmarshal(data, &rawList) != nil {
		return nil
	}
	for _, raw := range rawList {
		ov, valErr := ValidateBuiltinEngineOverride(raw)
		if valErr != nil || isEmptyBuiltinOverride(ov) {
			continue
		}
		s.builtinOverrides[ov.ID] = ov
	}
	return nil
}

func (s *Service) persistBuiltinOverridesLocked(overrides map[string]BuiltinEngineOverride) error {
	path, err := s.builtinOverridesFilePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("创建数据目录失败：%w", err)
	}
	list := make([]BuiltinEngineOverride, 0, len(overrides))
	for _, ov := range overrides {
		if !isEmptyBuiltinOverride(ov) {
			list = append(list, cloneBuiltinEngineOverride(ov))
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	payload, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化内置引擎覆盖配置失败：%w", err)
	}
	payload = append(payload, '\n')
	if err := atomicWriteFileWithPattern(path, payload, ".builtin_acp_overrides-*.tmp"); err != nil {
		return fmt.Errorf("保存内置引擎覆盖配置失败：%w", err)
	}
	return nil
}

func (s *Service) builtinOverridesMap() map[string]BuiltinEngineOverride {
	s.overrideMu.Lock()
	defer s.overrideMu.Unlock()
	_ = s.ensureBuiltinOverridesLoadedLocked()
	if len(s.builtinOverrides) == 0 {
		return nil
	}
	out := make(map[string]BuiltinEngineOverride, len(s.builtinOverrides))
	for k, v := range s.builtinOverrides {
		out[k] = cloneBuiltinEngineOverride(v)
	}
	return out
}

// ListBuiltinOverrides returns all saved built-in ACP engine overrides sorted by ID.
func (s *Service) ListBuiltinOverrides() ([]BuiltinEngineOverride, error) {
	s.overrideMu.Lock()
	defer s.overrideMu.Unlock()
	if err := s.ensureBuiltinOverridesLoadedLocked(); err != nil {
		return nil, err
	}
	out := make([]BuiltinEngineOverride, 0, len(s.builtinOverrides))
	for _, ov := range s.builtinOverrides {
		out = append(out, cloneBuiltinEngineOverride(ov))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// GetBuiltinOverride returns the saved override for a built-in ACP engine, if any.
func (s *Service) GetBuiltinOverride(id string) (BuiltinEngineOverride, bool, error) {
	targetID := strings.ToLower(strings.TrimSpace(id))
	if targetID == "" {
		return BuiltinEngineOverride{}, false, nil
	}
	s.overrideMu.Lock()
	defer s.overrideMu.Unlock()
	if err := s.ensureBuiltinOverridesLoadedLocked(); err != nil {
		return BuiltinEngineOverride{}, false, err
	}
	ov, ok := s.builtinOverrides[targetID]
	if !ok {
		return BuiltinEngineOverride{}, false, nil
	}
	return cloneBuiltinEngineOverride(ov), true, nil
}

// SaveBuiltinOverride validates, atomically persists, and applies a built-in engine override.
// Idle pools for that engine are recycled so the next launch uses the updated command/args/env.
func (s *Service) SaveBuiltinOverride(ov BuiltinEngineOverride) (EngineInfo, error) {
	normalized, err := ValidateBuiltinEngineOverride(ov)
	if err != nil {
		return EngineInfo{}, err
	}
	if isEmptyBuiltinOverride(normalized) {
		return s.ResetBuiltinOverride(normalized.ID)
	}
	s.overrideMu.Lock()
	if err := s.ensureBuiltinOverridesLoadedLocked(); err != nil {
		s.overrideMu.Unlock()
		return EngineInfo{}, err
	}
	next := make(map[string]BuiltinEngineOverride, len(s.builtinOverrides)+1)
	for k, v := range s.builtinOverrides {
		next[k] = cloneBuiltinEngineOverride(v)
	}
	next[normalized.ID] = cloneBuiltinEngineOverride(normalized)
	if err := s.persistBuiltinOverridesLocked(next); err != nil {
		s.overrideMu.Unlock()
		return EngineInfo{}, err
	}
	s.builtinOverrides = next
	s.overrideMu.Unlock()

	s.recycleIdleEngineIfUnused(normalized.ID)
	s.invalidateDetectionCache()
	return s.findEngineInfoAfterDetect(normalized.ID), nil
}

// ResetBuiltinOverride deletes any saved override for a built-in ACP engine and
// restores auto-detected launch behavior.
func (s *Service) ResetBuiltinOverride(id string) (EngineInfo, error) {
	targetID := strings.ToLower(strings.TrimSpace(id))
	if !isConfigurableBuiltinEngineID(targetID) {
		return EngineInfo{}, fmt.Errorf("不支持重置非内置 ACP 引擎 %q", id)
	}
	s.overrideMu.Lock()
	if err := s.ensureBuiltinOverridesLoadedLocked(); err != nil {
		s.overrideMu.Unlock()
		return EngineInfo{}, err
	}
	if _, exists := s.builtinOverrides[targetID]; exists {
		next := make(map[string]BuiltinEngineOverride, len(s.builtinOverrides))
		for k, v := range s.builtinOverrides {
			if k != targetID {
				next[k] = cloneBuiltinEngineOverride(v)
			}
		}
		if err := s.persistBuiltinOverridesLocked(next); err != nil {
			s.overrideMu.Unlock()
			return EngineInfo{}, err
		}
		s.builtinOverrides = next
	}
	s.overrideMu.Unlock()

	s.recycleIdleEngineIfUnused(targetID)
	s.invalidateDetectionCache()
	return s.findEngineInfoAfterDetect(targetID), nil
}

func (s *Service) recycleIdleEngineIfUnused(engineID string) {
	if !s.engineHasBusySessions(engineID) {
		_, _ = s.StopAll(engineID)
	}
}

// pruneDisabledOnlyOverrides removes stale overrides that only record
// `disabled: true` (no custom command/args/env) for engines confirmed
// unavailable on disk or just uninstalled.
func (s *Service) pruneDisabledOnlyOverrides(ids ...string) {
	if len(ids) == 0 {
		return
	}
	s.overrideMu.Lock()
	defer s.overrideMu.Unlock()
	if err := s.ensureBuiltinOverridesLoadedLocked(); err != nil || len(s.builtinOverrides) == 0 {
		return
	}
	var toRemove []string
	for _, rawID := range ids {
		id := strings.ToLower(strings.TrimSpace(rawID))
		if id == "" {
			continue
		}
		ov, ok := s.builtinOverrides[id]
		if ok && ov.Disabled && !hasLaunchOverride(ov) {
			toRemove = append(toRemove, id)
		}
	}
	if len(toRemove) == 0 {
		return
	}
	next := make(map[string]BuiltinEngineOverride, len(s.builtinOverrides)-len(toRemove))
	removeSet := make(map[string]bool, len(toRemove))
	for _, id := range toRemove {
		removeSet[id] = true
	}
	for k, v := range s.builtinOverrides {
		if !removeSet[k] {
			next[k] = cloneBuiltinEngineOverride(v)
		}
	}
	if err := s.persistBuiltinOverridesLocked(next); err == nil {
		s.builtinOverrides = next
	}
}

// SetEngineEnabled enables or disables any built-in or custom ACP engine.
// Disabling an engine hides it from ADE pickers/default resolution and recycles
// idle pools, while preserving all launch overrides and keeping it visible in
// Settings via ListAll() / DetectAll().
func (s *Service) SetEngineEnabled(id string, enabled bool) error {
	targetID := strings.ToLower(strings.TrimSpace(id))
	if targetID == "" {
		return errors.New("引擎 ID 不能为空")
	}
	if isConfigurableBuiltinEngineID(targetID) {
		s.overrideMu.Lock()
		if err := s.ensureBuiltinOverridesLoadedLocked(); err != nil {
			s.overrideMu.Unlock()
			return err
		}
		ov := BuiltinEngineOverride{ID: targetID}
		if existing, ok := s.builtinOverrides[targetID]; ok {
			ov = cloneBuiltinEngineOverride(existing)
		}
		ov.Disabled = !enabled
		next := make(map[string]BuiltinEngineOverride, len(s.builtinOverrides)+1)
		for k, v := range s.builtinOverrides {
			if k != targetID {
				next[k] = cloneBuiltinEngineOverride(v)
			}
		}
		if !isEmptyBuiltinOverride(ov) {
			next[targetID] = ov
		}
		if err := s.persistBuiltinOverridesLocked(next); err != nil {
			s.overrideMu.Unlock()
			return err
		}
		s.builtinOverrides = next
		s.overrideMu.Unlock()
		if !enabled {
			s.recycleIdleEngineIfUnused(targetID)
		}
		s.invalidateDetectionCache()
		return nil
	}
	if spec, ok := s.findCustomEngineSpec(targetID); ok {
		spec.Enabled = enabled
		if err := s.SaveCustomEngine(spec); err != nil {
			return err
		}
		if !enabled {
			s.recycleIdleEngineIfUnused(targetID)
		}
		return nil
	}
	return fmt.Errorf("未找到引擎 %q", id)
}

func (s *Service) findEngineInfoAfterDetect(engineID string) EngineInfo {
	for _, entry := range s.DetectAll() {
		if entry.ID == engineID {
			return entry
		}
	}
	return EngineInfo{ID: engineID, Label: builtinEngineLabel(engineID), Enabled: true}
}

func applyBuiltinOverrideToEntry(entry EngineInfo, ov BuiltinEngineOverride, withVersion bool) EngineInfo {
	if entry.DefaultPath == "" {
		if entry.SupportsACP && entry.Path != "" {
			entry.DefaultPath = entry.Path
		} else {
			entry.DefaultPath = builtinEngineDefaultCommand(entry.ID)
		}
	}
	if entry.DefaultArgs == nil {
		if entry.SupportsACP && len(entry.LaunchArgs) > 0 {
			entry.DefaultArgs = append([]string(nil), entry.LaunchArgs...)
		} else {
			entry.DefaultArgs = builtinEngineDefaultArgs(entry.ID)
		}
	}
	entry.DefaultPath, entry.DefaultArgs = NormalizeCommandAndArgs(entry.DefaultPath, entry.DefaultArgs)
	if entry.DefaultArgs == nil {
		entry.DefaultArgs = []string{}
	}

	if entry.DefaultTUICommand == "" {
		if entry.SupportsTUI && entry.TUICommand != "" {
			entry.DefaultTUICommand = entry.TUICommand
		} else {
			entry.DefaultTUICommand = builtinEngineDefaultTUICommand(entry.ID)
		}
	}
	if entry.DefaultTUIArgs == nil {
		if entry.SupportsTUI && entry.TUIArgs != nil {
			entry.DefaultTUIArgs = append([]string(nil), entry.TUIArgs...)
		} else {
			entry.DefaultTUIArgs = builtinEngineDefaultTUIArgs(entry.ID)
		}
	}
	entry.DefaultTUICommand, entry.DefaultTUIArgs = NormalizeCommandAndArgs(entry.DefaultTUICommand, entry.DefaultTUIArgs)
	if entry.DefaultTUIArgs == nil {
		entry.DefaultTUIArgs = []string{}
	}

	entry.Enabled = !ov.Disabled
	if !hasLaunchOverride(ov) {
		entry.HasOverride = false
		return entry
	}

	rawCmd := strings.TrimSpace(ov.Command)
	var rawArgs []string
	if rawCmd != "" {
		var extra []string
		if ov.Args != nil {
			extra = *ov.Args
		}
		rawCmd, rawArgs = NormalizeCommandAndArgs(rawCmd, extra)
		if ov.Args == nil && len(rawArgs) == 0 {
			rawArgs = append([]string(nil), entry.DefaultArgs...)
		}
	} else {
		rawCmd = entry.DefaultPath
		if ov.Args != nil {
			rawArgs = append([]string(nil), (*ov.Args)...)
		} else {
			rawArgs = append([]string(nil), entry.DefaultArgs...)
		}
	}
	entry.LaunchArgs = rawArgs
	entry.Env = cloneStringMap(ov.Env)
	entry.HasOverride = true

	resolved := resolveCustomCommandPath(rawCmd)
	if resolved != "" && isExecutableLive(resolved) {
		entry.Kind = "acp"
		entry.ChatUIUnsupportedReason = ""
		entry.Path = resolved
		entry.Command, entry.Args = AgentLaunchCommand(resolved, rawArgs)
		entry.SupportsACP = true
		entry.ACPInstalled = true
		entry.ACPPath = resolved
		entry.ACPCommand = entry.Command
		entry.ACPArgs = append([]string(nil), entry.Args...)
		entry.AdapterOrphaned = false
		entry.ACPVersion = ""
		if withVersion {
			entry.ACPVersion = detectEngineVersion(entry.ID, resolved)
		}
		if entry.ACPMode == ACPModeBuiltin && entry.CLIPath != "" && strings.EqualFold(filepath.Clean(resolved), filepath.Clean(entry.CLIPath)) && entry.CLIVersion == "" {
			entry.CLIVersion = entry.ACPVersion
		}
	} else {
		entry.Kind = "interactive"
		entry.Path = ""
		entry.Command = ""
		entry.Args = nil
		entry.SupportsACP = false
		entry.ACPInstalled = false
		entry.ACPPath = ""
		entry.ACPCommand = ""
		entry.ACPArgs = nil
		entry.ACPVersion = ""
		entry.AdapterOrphaned = false
		entry.Version = ""
	}

	tuiArgs := append([]string(nil), entry.DefaultTUIArgs...)
	if ov.TUIArgs != nil {
		tuiArgs = append([]string(nil), (*ov.TUIArgs)...)
	}
	if tuiCmd := strings.TrimSpace(ov.TUICommand); tuiCmd != "" {
		var splitTUIArgs []string
		if ov.TUIArgs != nil {
			tuiCmd, splitTUIArgs = NormalizeCommandAndArgs(tuiCmd, *ov.TUIArgs)
			tuiArgs = splitTUIArgs
		} else {
			tuiCmd, splitTUIArgs = NormalizeCommandAndArgs(tuiCmd, nil)
			if len(splitTUIArgs) > 0 {
				tuiArgs = splitTUIArgs
			}
		}
		if tuiArgs == nil {
			tuiArgs = []string{}
		}
		if resolvedTUI := resolveCustomCommandPath(tuiCmd); resolvedTUI != "" && isExecutableLive(resolvedTUI) {
			entry.SupportsTUI = true
			entry.CLIInstalled = true
			entry.CLIPath = resolvedTUI
			entry.TUICommand, entry.TUIArgs = AgentLaunchCommand(resolvedTUI, tuiArgs)
			entry.TUILaunchArgs = append([]string(nil), tuiArgs...)
			if withVersion {
				entry.CLIVersion = detectEngineVersion(entry.ID, resolvedTUI)
			}
		} else {
			entry.SupportsTUI = false
			entry.CLIInstalled = false
			entry.CLIPath = ""
			entry.CLIVersion = ""
			entry.TUICommand = tuiCmd
			entry.TUIArgs = append([]string(nil), tuiArgs...)
			entry.TUILaunchArgs = append([]string(nil), tuiArgs...)
		}
	} else if ov.TUIArgs != nil {
		if tuiArgs == nil {
			tuiArgs = []string{}
		}
		entry.TUILaunchArgs = append([]string(nil), tuiArgs...)
		baseTUI := strings.TrimSpace(entry.CLIPath)
		if baseTUI == "" {
			baseTUI = strings.TrimSpace(entry.DefaultTUICommand)
		}
		if baseTUI != "" {
			if resolvedTUI := resolveCustomCommandPath(baseTUI); resolvedTUI != "" && isExecutableLive(resolvedTUI) {
				entry.TUICommand, entry.TUIArgs = AgentLaunchCommand(resolvedTUI, tuiArgs)
			} else if entry.SupportsTUI {
				entry.TUICommand, entry.TUIArgs = AgentLaunchCommand(baseTUI, tuiArgs)
			} else {
				entry.TUIArgs = append([]string(nil), tuiArgs...)
			}
		} else {
			entry.TUIArgs = append([]string(nil), tuiArgs...)
		}
	} else if entry.TUILaunchArgs == nil {
		entry.TUILaunchArgs = append([]string(nil), entry.DefaultTUIArgs...)
	}

	entry.Available = entry.SupportsACP || entry.SupportsTUI
	if !entry.SupportsACP && entry.SupportsTUI {
		entry.Kind = "interactive"
		if withVersion && entry.CLIVersion == "" && entry.CLIPath != "" {
			entry.CLIVersion = detectEngineVersion(entry.ID, entry.CLIPath)
		}
	}
	// Legacy Version field: never conflate an external adapter version with the Agent CLI version.
	if entry.CLIVersion != "" {
		entry.Version = entry.CLIVersion
	} else if entry.ACPMode != ACPModeAdapter && entry.ACPVersion != "" {
		entry.Version = entry.ACPVersion
	} else {
		entry.Version = ""
	}
	entry.CanInstall = canInstallEngine(entry)
	return entry
}
