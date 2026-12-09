package acphost

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"tangbao/internal/provider"
)

// CapabilityChoices records the last choices reported in this workspace.
// Current model, permission grants, session IDs and prompts belong to the live session.
type CapabilityChoices struct {
	Models    []ACPModel          `json:"models,omitempty"`
	Modes     []ACPMode           `json:"modes,omitempty"`
	Options   []ACPConfigOption   `json:"options,omitempty"`
	Reasoning map[string][]string `json:"reasoning,omitempty"`
	Commands  json.RawMessage     `json:"commands,omitempty"`
}

// stripModelVariant extracts the canonical base model identifier by removing
// optional vendor prefixes (e.g. "openai/gpt-5") and trailing variant markers
// (e.g. "claude-opus-4-6[1m]", "gpt-5.3-codex:high", "gpt-5.3-codex (high)").
func stripModelVariant(modelID string) string {
	m := strings.TrimSpace(modelID)
	if m == "" {
		return ""
	}
	if idx := strings.LastIndexByte(m, '/'); idx >= 0 && idx+1 < len(m) {
		m = strings.TrimSpace(m[idx+1:])
	}
	for {
		trimmed := m
		if idx := strings.IndexByte(trimmed, '['); idx > 0 {
			trimmed = strings.TrimSpace(trimmed[:idx])
		}
		if idx := strings.IndexByte(trimmed, '('); idx > 0 {
			trimmed = strings.TrimSpace(trimmed[:idx])
		}
		if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
			trimmed = strings.TrimSpace(trimmed[:idx])
		}
		if trimmed == m {
			break
		}
		m = trimmed
	}
	return m
}

func cleanEffortSlice(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		val := strings.TrimSpace(item)
		if val == "" {
			continue
		}
		key := NormalizeEffortValue(val)
		if key == "" {
			key = strings.ToLower(val)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, val)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ReasoningEffortsForModel looks up per-model reasoning effort levels from
// c.Reasoning using exact ID, case-insensitive match, and variant-stripped base ID.
func (c CapabilityChoices) ReasoningEffortsForModel(modelID string) []string {
	if len(c.Reasoning) == 0 {
		return nil
	}
	raw := strings.TrimSpace(modelID)
	if raw == "" {
		return nil
	}
	if exact, ok := c.Reasoning[raw]; ok && len(exact) > 0 {
		return cleanEffortSlice(exact)
	}
	for k, v := range c.Reasoning {
		if len(v) > 0 && strings.EqualFold(strings.TrimSpace(k), raw) {
			return cleanEffortSlice(v)
		}
	}
	base := stripModelVariant(raw)
	if base != "" && !strings.EqualFold(base, raw) {
		if exact, ok := c.Reasoning[base]; ok && len(exact) > 0 {
			return cleanEffortSlice(exact)
		}
		for k, v := range c.Reasoning {
			if len(v) > 0 && strings.EqualFold(strings.TrimSpace(k), base) {
				return cleanEffortSlice(v)
			}
		}
	}
	if base != "" {
		for k, v := range c.Reasoning {
			if len(v) > 0 && strings.EqualFold(stripModelVariant(k), base) {
				return cleanEffortSlice(v)
			}
		}
	}
	return nil
}

// FilterEffortOptionsForModel computes the valid reasoning effort options for
// modelID given optional explicit per-model declarations and session-wide
// thought_level/reasoning_effort choices:
//  1. If perModel is non-empty, explicit per-model declarations are honored verbatim.
//  2. Otherwise, if sessionChoices is non-empty, provider.SupportedReasoningEfforts
//     acts as a secondary filter so known non-reasoning models hide effort controls
//     and known models never show unsupported tiers (e.g. fake xhigh/max), while
//     unknown custom models retain low/medium/high.
func FilterEffortOptionsForModel(modelID string, perModel []string, sessionChoices []string) []string {
	if cleaned := cleanEffortSlice(perModel); len(cleaned) > 0 {
		return cleaned
	}
	session := cleanEffortSlice(sessionChoices)
	if len(session) == 0 {
		return nil
	}
	base := stripModelVariant(modelID)
	if base == "" {
		return session
	}
	supported := provider.SupportedReasoningEfforts("", base)
	if len(supported) == 0 {
		return nil
	}
	allowed := make(map[string]bool, len(supported))
	for _, opt := range supported {
		if opt.Value != "" {
			allowed[opt.Value] = true
		}
	}
	filtered := make([]string, 0, len(session))
	hasReasoningLevel := false
	for _, choice := range session {
		norm := provider.NormalizeReasoningEffort(choice)
		if norm != "" {
			if allowed[norm] {
				filtered = append(filtered, choice)
				hasReasoningLevel = true
			}
			continue
		}
		// Preserve neutral toggle values (e.g. "off", "none", "auto", "default")
		// alongside supported reasoning tiers.
		switch NormalizeEffortValue(choice) {
		case "", "off", "auto":
			filtered = append(filtered, choice)
		}
	}
	if !hasReasoningLevel {
		return nil
	}
	return filtered
}

func capabilityFile(dir, engine, cwd string) string {
	key := sha256.Sum256([]byte(engine + "\x00" + filepath.Clean(cwd)))
	return filepath.Join(dir, "engine-capabilities", fmt.Sprintf("%x.json", key))
}

// CachedCapabilities distinguishes an engine with no reported choices from a
// workspace where the engine has never reported capabilities.
func (s *Service) CachedCapabilities(engine, cwd string) (CapabilityChoices, bool, error) {
	var choices CapabilityChoices
	if s.deps.DataDir == "" {
		return choices, false, nil
	}
	data, err := os.ReadFile(capabilityFile(s.deps.DataDir, engine, cwd))
	if errors.Is(err, os.ErrNotExist) {
		return choices, false, nil
	}
	if err != nil {
		return choices, false, err
	}
	if err = json.Unmarshal(data, &choices); err != nil {
		return choices, false, err
	}
	return choices, true, nil
}

func (s *Service) recordCapabilities(session *acpSession) error {
	if s.deps.DataDir == "" {
		return nil
	}
	s.choicesMu.Lock()
	defer s.choicesMu.Unlock()
	meta, options := session.capabilities()
	s.choiceRevisions[acpPoolKey{engineID: session.engineID, cwd: session.cwd}]++
	return s.saveChoices(session.engineID, session.cwd, choicesFromMetadata(meta, options))
}

func choicesFromMetadata(meta ACPMetadata, options []ACPConfigOption) CapabilityChoices {
	choices := CapabilityChoices{Commands: meta.AvailableCommands}
	if meta.Models != nil {
		choices.Models = meta.Models.AvailableModels
	}
	if meta.Modes != nil {
		choices.Modes = meta.Modes.AvailableModes
	}
	for _, opt := range options {
		if opt.Type != "select" || opt.ID == "__acp_mode" {
			continue
		}
		if !choiceCategory(opt.Category) && !choiceCategory(opt.ID) {
			continue
		}
		opt.CurrentValue = ""
		choices.Options = append(choices.Options, opt)
	}
	return choices
}

func (s *Service) saveChoices(engine, cwd string, choices CapabilityChoices) error {
	if s.deps.DataDir == "" {
		return nil
	}
	data, err := json.Marshal(choices)
	if err != nil {
		return err
	}
	path := capabilityFile(s.deps.DataDir, engine, cwd)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteFileWithPattern(path, data, ".capabilities-*.tmp")
}

func choiceCategory(id string) bool {
	switch id {
	case "model", "mode", "thought_level", "reasoning_effort":
		return true
	}
	return false
}
