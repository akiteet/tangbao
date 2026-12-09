package provider

import "strings"

// EffortOption represents one selectable reasoning/thinking effort level for a model.
type EffortOption struct {
	Value string
	Label string
}

// NormalizeReasoningEffort canonicalizes a user or persisted effort string.
// Unknown values normalize to "".
func NormalizeReasoningEffort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "minimal", "极低":
		return "minimal"
	case "low", "低":
		return "low"
	case "medium", "中":
		return "medium"
	case "high", "高":
		return "high"
	case "xhigh", "extra high", "extra_high", "extra-high", "极高":
		return "xhigh"
	case "max", "最大":
		return "max"
	default:
		return ""
	}
}

var canonicalEffortOrder = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// NormalizeReasoningEfforts canonicalizes, deduplicates, and orders a list of
// reasoning effort tokens in canonical ladder order (minimal..max).
func NormalizeReasoningEfforts(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		if norm := NormalizeReasoningEffort(item); norm != "" {
			seen[norm] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for _, lvl := range canonicalEffortOrder {
		if seen[lvl] {
			out = append(out, lvl)
		}
	}
	return out
}

func standardEffortOptions(levels ...string) []EffortOption {
	labels := map[string]string{
		"minimal": "Minimal",
		"low":     "Low",
		"medium":  "Medium",
		"high":    "High",
		"xhigh":   "XHigh",
		"max":     "Max",
	}
	out := make([]EffortOption, 0, 1+len(levels))
	out = append(out, EffortOption{Value: "", Label: "Default"})
	for _, lvl := range levels {
		if lbl, ok := labels[lvl]; ok {
			out = append(out, EffortOption{Value: lvl, Label: lbl})
		}
	}
	return out
}

// SupportedReasoningEffortsForModel returns the selectable effort ladder for a
// ProviderModel using the 3-tier resolution policy:
//  1. Explicit API declaration (model.ReasoningEfforts) when present.
//  2. Exact table for known mainstream reasoning and non-reasoning models.
//  3. Minimal universal ladder (Default/Low/Medium/High) for unknown custom models.
func SupportedReasoningEffortsForModel(kind string, model ProviderModel) []EffortOption {
	if declared := NormalizeReasoningEfforts(model.ReasoningEfforts); len(declared) > 0 {
		return standardEffortOptions(declared...)
	}
	return SupportedReasoningEfforts(kind, model.ID)
}

// isKnownNonReasoningModel reports whether normalized model ID m is a known
// non-reasoning model that must never show reasoning effort controls.
func isKnownNonReasoningModel(m string) bool {
	if m == "" {
		return true
	}
	if LooksLikeImageGenModel(m) {
		return true
	}
	switch {
	case strings.HasPrefix(m, "whisper"),
		strings.HasPrefix(m, "tts-"),
		strings.HasPrefix(m, "text-embedding-"),
		strings.HasPrefix(m, "omni-moderation-"),
		strings.HasPrefix(m, "babbage-"),
		strings.HasPrefix(m, "davinci-"):
		return true
	case strings.HasPrefix(m, "gpt-5-chat"),
		strings.HasPrefix(m, "gpt-4o"),
		strings.HasPrefix(m, "chatgpt-4o"),
		strings.HasPrefix(m, "gpt-4.1"),
		strings.HasPrefix(m, "gpt-4.5"),
		strings.HasPrefix(m, "gpt-4-"),
		m == "gpt-4",
		strings.HasPrefix(m, "gpt-3.5"),
		m == "o1-mini",
		m == "o1-preview":
		return true
	case strings.HasPrefix(m, "claude-3-5-"),
		strings.HasPrefix(m, "claude-3.5-"),
		strings.HasPrefix(m, "claude-3-opus"),
		strings.HasPrefix(m, "claude-3-sonnet"),
		strings.HasPrefix(m, "claude-3-haiku"),
		strings.HasPrefix(m, "claude-2"),
		strings.HasPrefix(m, "claude-instant"):
		return true
	case strings.HasPrefix(m, "gemini-1."),
		m == "gemini-pro",
		(strings.HasPrefix(m, "gemini-2.0") && !strings.Contains(m, "thinking")):
		return true
	case m == "deepseek-chat",
		m == "deepseek-coder",
		strings.HasPrefix(m, "deepseek-v2"):
		return true
	case strings.HasPrefix(m, "grok-2"),
		m == "grok-3",
		strings.HasPrefix(m, "grok-3-beta"),
		strings.HasPrefix(m, "grok-3-fast"):
		return true
	}
	return false
}

func isClaudeMaxCapableOpus(m string) bool {
	return strings.HasPrefix(m, "claude-opus-4-6") ||
		strings.HasPrefix(m, "claude-opus-4.6") ||
		strings.HasPrefix(m, "claude-opus-4-7") ||
		strings.HasPrefix(m, "claude-opus-4.7") ||
		strings.HasPrefix(m, "claude-opus-4-8") ||
		strings.HasPrefix(m, "claude-opus-4.8") ||
		strings.HasPrefix(m, "claude-opus-4-9") ||
		strings.HasPrefix(m, "claude-opus-4.9") ||
		strings.HasPrefix(m, "claude-opus-5") ||
		strings.HasPrefix(m, "claude-opus-6")
}

func isGPTXHighCapable(m string) bool {
	if strings.Contains(m, "mini") || strings.Contains(m, "nano") {
		return false
	}
	return strings.HasPrefix(m, "gpt-6") ||
		strings.HasPrefix(m, "gpt-5.2") ||
		strings.HasPrefix(m, "gpt-5.3") ||
		strings.HasPrefix(m, "gpt-5.4") ||
		strings.HasPrefix(m, "gpt-5.5") ||
		strings.Contains(m, "-codex")
}

// SupportedReasoningEfforts returns the selectable effort ladder for (kind, model)
// based on the known-model table, falling back to Default/Low/Medium/High for
// unknown custom models. Known non-reasoning models return nil.
func SupportedReasoningEfforts(kind, model string) []EffortOption {
	_ = kind // Reasoning capability belongs to the model, never blanket-assumed by wire protocol.
	m := strings.ToLower(strings.TrimSpace(model))

	// Strip optional provider/vendor prefix (e.g. "openai/gpt-4o", "anthropic/claude-sonnet-4").
	if idx := strings.LastIndexByte(m, '/'); idx >= 0 && idx+1 < len(m) {
		m = m[idx+1:]
	}

	if isKnownNonReasoningModel(m) {
		return nil
	}

	// Known reasoning model families (exact tiers; never invent unsupported xhigh/max).
	switch {
	// Anthropic Claude reasoning models.
	case isClaudeMaxCapableOpus(m):
		return standardEffortOptions("low", "medium", "high", "max")
	case strings.HasPrefix(m, "claude-3-7-"),
		strings.HasPrefix(m, "claude-3.7-"),
		strings.HasPrefix(m, "claude-sonnet-4"),
		strings.HasPrefix(m, "claude-sonnet-5"),
		strings.HasPrefix(m, "claude-opus-4"),
		strings.HasPrefix(m, "claude-haiku-4"),
		strings.HasPrefix(m, "claude-haiku-5"),
		strings.HasPrefix(m, "claude-4"),
		strings.HasPrefix(m, "claude-5"):
		return standardEffortOptions("low", "medium", "high")

	// OpenAI GPT-5 / GPT-6 reasoning models.
	case strings.HasPrefix(m, "gpt-5") || strings.HasPrefix(m, "gpt-6"):
		if isGPTXHighCapable(m) {
			return standardEffortOptions("low", "medium", "high", "xhigh")
		}
		if strings.HasPrefix(m, "gpt-5-mini") || strings.HasPrefix(m, "gpt-5-nano") || m == "gpt-5" || strings.HasPrefix(m, "gpt-5-2025") {
			return standardEffortOptions("minimal", "low", "medium", "high")
		}
		return standardEffortOptions("low", "medium", "high")

	// OpenAI o-series reasoning models.
	case m == "o1",
		strings.HasPrefix(m, "o1-"),
		strings.HasPrefix(m, "o3"),
		strings.HasPrefix(m, "o4"):
		return standardEffortOptions("low", "medium", "high")

	// Google Gemini reasoning models.
	case strings.HasPrefix(m, "gemini-3") && strings.Contains(m, "flash"):
		return standardEffortOptions("minimal", "low", "medium", "high")
	case strings.HasPrefix(m, "gemini-2.5"),
		strings.HasPrefix(m, "gemini-3"),
		strings.HasPrefix(m, "gemini-4"):
		return standardEffortOptions("low", "medium", "high")

	// xAI Grok reasoning models.
	case strings.HasPrefix(m, "grok-3-mini"),
		strings.HasPrefix(m, "grok-4"):
		return standardEffortOptions("low", "medium", "high")

	// Explicit reasoning markers (DeepSeek R1/reasoner, QwQ, thinking variants).
	case strings.Contains(m, "thinking"),
		strings.Contains(m, "reasoner"),
		strings.Contains(m, "-r1"),
		m == "r1",
		strings.Contains(m, "qwq"):
		return standardEffortOptions("low", "medium", "high")

	default:
		// Unknown custom models keep the minimal universal ladder (Low/Medium/High).
		return standardEffortOptions("low", "medium", "high")
	}
}

func resolveEffortWithOptions(opts []EffortOption, raw string) string {
	eff := NormalizeReasoningEffort(raw)
	if eff == "" || len(opts) == 0 {
		return ""
	}
	has := func(target string) bool {
		for _, opt := range opts {
			if opt.Value == target {
				return true
			}
		}
		return false
	}
	if has(eff) {
		return eff
	}
	switch eff {
	case "max":
		for _, fallback := range []string{"xhigh", "high", "medium", "low"} {
			if has(fallback) {
				return fallback
			}
		}
	case "xhigh":
		for _, fallback := range []string{"high", "medium", "low"} {
			if has(fallback) {
				return fallback
			}
		}
	case "minimal":
		for _, fallback := range []string{"low", "medium"} {
			if has(fallback) {
				return fallback
			}
		}
	case "high":
		for _, fallback := range []string{"medium", "low"} {
			if has(fallback) {
				return fallback
			}
		}
	case "low":
		for _, fallback := range []string{"minimal", "medium"} {
			if has(fallback) {
				return fallback
			}
		}
	}
	return ""
}

// ResolveModelReasoningEffort normalizes effort and ensures it is valid for (kind, model),
// degrading unsupported tiers (e.g. xhigh/max -> high, minimal -> low) or returning "" for
// non-reasoning models.
func ResolveModelReasoningEffort(kind, model, raw string) string {
	return resolveEffortWithOptions(SupportedReasoningEfforts(kind, model), raw)
}

// ResolveModelReasoningEffortForModel normalizes effort and validates/degrades it
// against the model's API-declared reasoning efforts (when present) or known table.
func ResolveModelReasoningEffortForModel(kind string, model ProviderModel, raw string) string {
	return resolveEffortWithOptions(SupportedReasoningEffortsForModel(kind, model), raw)
}
