package transport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"tangbao/agent/dialect"
)

// DefaultCodexClientVersion is the client_version query parameter required by
// ChatGPT's /backend-api/codex/models endpoint.
const DefaultCodexClientVersion = "0.174.0"

// DiscoveredModel holds a model identifier and any window/output/image/reasoning
// capabilities advertised by a provider's /models endpoint.
type DiscoveredModel struct {
	ID               string   `json:"id"`
	ContextWindow    int      `json:"contextWindow,omitempty"`
	MaxOutput        int      `json:"maxOutput,omitempty"`
	Images           *bool    `json:"images,omitempty"`
	ReasoningEfforts []string `json:"reasoningEfforts,omitempty"`
}

func (t Config) DiscoverModels(ctx context.Context) ([]string, error) {
	specs, err := t.DiscoverModelSpecs(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(specs))
	for _, spec := range specs {
		ids = append(ids, spec.ID)
	}
	return ids, nil
}

// DiscoverModelSpecs fetches GET {baseUrl}/models and extracts model IDs
// along with optional context window, output token limits, and image support.
func (t Config) DiscoverModelSpecs(ctx context.Context) ([]DiscoveredModel, error) {
	endpoint, headers, err := modelListRequest(t)
	if err != nil {
		return nil, err
	}
	raw, err := t.Request(ctx, http.MethodGet, endpoint, headers, nil, 2<<20)
	if err != nil {
		return nil, err
	}
	return parseModelSpecs(raw)
}

func (t Config) Probe(ctx context.Context, model string) error {
	if model == "" {
		return errors.New("provider model required")
	}
	req := dialect.Request{Model: model, MaxTokens: 16, Messages: []dialect.Message{{Role: "user", Content: "ping"}}}
	return t.Stream(ctx, req, "", 16, func(dialect.Event) error { return nil })
}

// modelListRequest builds GET {baseUrl}/models with per-kind auth headers.
func modelListRequest(cfg Config) (string, map[string]string, error) {
	p, err := generationProtocol(cfg.Kind)
	if err != nil {
		return "", nil, err
	}
	endpoint, err := p.endpoint(cfg.BaseURL, true)
	if err != nil {
		return "", nil, err
	}
	headers := cfg.headers()
	headers["Accept"] = "application/json"
	if cfg.Kind == "codex-oauth" {
		endpoint = appendCodexClientVersion(endpoint, DefaultCodexClientVersion)
	}
	return endpoint, headers, nil
}

func appendCodexClientVersion(rawURL, clientVersion string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	if strings.TrimSpace(q.Get("client_version")) == "" {
		q.Set("client_version", clientVersion)
		u.RawQuery = q.Encode()
	}
	return u.String()
}

type discoveredModelCapabilities struct {
	Type            string          `json:"type"`
	ReasoningLevels json.RawMessage `json:"reasoning_levels"`
	Supports        *struct {
		Vision           *bool           `json:"vision"`
		ReasoningEffort  json.RawMessage `json:"reasoning_effort"`
		ReasoningEfforts json.RawMessage `json:"reasoning_efforts"`
		EffortLevels     json.RawMessage `json:"effort_levels"`
	} `json:"supports"`
	Limits *struct {
		MaxContextWindowTokens int `json:"max_context_window_tokens"`
		MaxPromptTokens        int `json:"max_prompt_tokens"`
		MaxOutputTokens        int `json:"max_output_tokens"`
	} `json:"limits"`
}

type discoveredModelItem struct {
	ID                       string                       `json:"id"`
	Slug                     string                       `json:"slug"`
	Name                     string                       `json:"name"`
	Visibility               string                       `json:"visibility"`
	SupportedInAPI           *bool                        `json:"supported_in_api"`
	Priority                 *int                         `json:"priority"`
	ModelPickerEnabled       *bool                        `json:"model_picker_enabled"`
	InputModalities          []string                     `json:"input_modalities"`
	SupportedReasoningLevels json.RawMessage              `json:"supported_reasoning_levels"`
	SupportedEffortLevels    json.RawMessage              `json:"supported_effort_levels"`
	ReasoningLevels          json.RawMessage              `json:"reasoning_levels"`
	ReasoningEfforts         json.RawMessage              `json:"reasoning_efforts"`
	Capabilities             *discoveredModelCapabilities `json:"capabilities"`
	ContextLength            int                          `json:"context_length"`
	ContextLengthCamel       int                          `json:"contextLength"`
	ContextWindow            int                          `json:"context_window"`
	ContextWindowCamel       int                          `json:"contextWindow"`
	MaxContextWindow         int                          `json:"max_context_window"`
	InputTokenLimit          int                          `json:"input_token_limit"`
	InputTokenLimitCamel     int                          `json:"inputTokenLimit"`
	MaxOutputTokens          int                          `json:"max_output_tokens"`
	MaxOutputCamel           int                          `json:"maxOutputTokens"`
	MaxCompletionTokens      int                          `json:"max_completion_tokens"`
	MaxCompletionCamel       int                          `json:"maxCompletionTokens"`
	OutputTokenLimit         int                          `json:"output_token_limit"`
	OutputTokenCamel         int                          `json:"outputTokenLimit"`
}

var canonicalTransportEffortOrder = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

func normalizeTransportEffort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "minimal":
		return "minimal"
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "extra high", "extra_high", "extra-high":
		return "xhigh"
	case "max":
		return "max"
	default:
		return ""
	}
}

// parseReasoningEffortList extracts canonical effort levels from common /models
// shapes: []string{"low","high"}, []{"effort":"low"}, []{"value":"low"}, etc.
func parseReasoningEffortList(raws ...json.RawMessage) []string {
	found := make(map[string]bool)
	for _, raw := range raws {
		if len(raw) == 0 {
			continue
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" || trimmed == "null" || trimmed[0] != '[' {
			continue
		}
		var strList []string
		if json.Unmarshal(raw, &strList) == nil {
			for _, s := range strList {
				if norm := normalizeTransportEffort(s); norm != "" {
					found[norm] = true
				}
			}
			if len(found) > 0 {
				break
			}
		}
		var objList []struct {
			Effort string `json:"effort"`
			Value  string `json:"value"`
			Level  string `json:"level"`
			ID     string `json:"id"`
		}
		if json.Unmarshal(raw, &objList) == nil {
			for _, item := range objList {
				for _, cand := range []string{item.Effort, item.Value, item.Level, item.ID} {
					if norm := normalizeTransportEffort(cand); norm != "" {
						found[norm] = true
						break
					}
				}
			}
			if len(found) > 0 {
				break
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	out := make([]string, 0, len(found))
	for _, lvl := range canonicalTransportEffortOrder {
		if found[lvl] {
			out = append(out, lvl)
		}
	}
	return out
}

func firstPositiveInt(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func (item discoveredModelItem) toSpec(id string) DiscoveredModel {
	var capCtx, capPrompt, capOut int
	var images *bool
	var capEfforts []json.RawMessage
	if item.Capabilities != nil {
		if item.Capabilities.Limits != nil {
			capCtx = item.Capabilities.Limits.MaxContextWindowTokens
			capPrompt = item.Capabilities.Limits.MaxPromptTokens
			capOut = item.Capabilities.Limits.MaxOutputTokens
		}
		if item.Capabilities.Supports != nil {
			if item.Capabilities.Supports.Vision != nil {
				v := *item.Capabilities.Supports.Vision
				images = &v
			}
			capEfforts = append(capEfforts,
				item.Capabilities.Supports.ReasoningEffort,
				item.Capabilities.Supports.ReasoningEfforts,
				item.Capabilities.Supports.EffortLevels,
			)
		}
		capEfforts = append(capEfforts, item.Capabilities.ReasoningLevels)
	}
	effortSources := append([]json.RawMessage{
		item.SupportedReasoningLevels,
		item.SupportedEffortLevels,
		item.ReasoningLevels,
		item.ReasoningEfforts,
	}, capEfforts...)
	if images == nil && len(item.InputModalities) > 0 {
		hasImage := false
		for _, mod := range item.InputModalities {
			if strings.EqualFold(strings.TrimSpace(mod), "image") {
				hasImage = true
				break
			}
		}
		images = &hasImage
	}
	return DiscoveredModel{
		ID: id,
		ContextWindow: firstPositiveInt(
			item.ContextWindow, item.ContextWindowCamel,
			item.MaxContextWindow,
			capCtx, capPrompt,
			item.ContextLength, item.ContextLengthCamel,
			item.InputTokenLimit, item.InputTokenLimitCamel,
		),
		MaxOutput: firstPositiveInt(
			item.MaxOutputTokens, item.MaxOutputCamel,
			capOut,
			item.MaxCompletionTokens, item.MaxCompletionCamel,
			item.OutputTokenLimit, item.OutputTokenCamel,
		),
		Images:           images,
		ReasoningEfforts: parseReasoningEffortList(effortSources...),
	}
}

// parseModelSpecs accepts the common shapes: {"data":[{"id":...}]} (OpenAI),
// {"models":[{"slug":...}]} (Codex), {"models":[{"name":"models/x"}]} (Google)
// and a bare string array.
func parseModelSpecs(raw []byte) ([]DiscoveredModel, error) {
	var openai struct {
		Data []discoveredModelItem `json:"data"`
	}
	if json.Unmarshal(raw, &openai) == nil && len(openai.Data) > 0 {
		hasPickerFlag := false
		for _, item := range openai.Data {
			if item.ModelPickerEnabled != nil && *item.ModelPickerEnabled {
				hasPickerFlag = true
				break
			}
		}
		specs := make([]DiscoveredModel, 0, len(openai.Data))
		seen := make(map[string]struct{}, len(openai.Data))
		for _, item := range openai.Data {
			id := strings.TrimSpace(item.ID)
			if id == "" {
				continue
			}
			if item.Capabilities != nil && item.Capabilities.Type != "" &&
				!strings.EqualFold(item.Capabilities.Type, "chat") &&
				!strings.EqualFold(item.Capabilities.Type, "image") &&
				!strings.EqualFold(item.Capabilities.Type, "images") {
				continue
			}
			if hasPickerFlag && item.ModelPickerEnabled != nil && !*item.ModelPickerEnabled {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			specs = append(specs, item.toSpec(id))
		}
		if len(specs) > 0 {
			return specs, nil
		}
	}
	var modelsWrap struct {
		Models []discoveredModelItem `json:"models"`
	}
	if json.Unmarshal(raw, &modelsWrap) == nil && len(modelsWrap.Models) > 0 {
		type rankedItem struct {
			item discoveredModelItem
			spec DiscoveredModel
		}
		items := make([]rankedItem, 0, len(modelsWrap.Models))
		seen := make(map[string]struct{}, len(modelsWrap.Models))
		hasPriority := false
		for _, item := range modelsWrap.Models {
			vis := strings.ToLower(strings.TrimSpace(item.Visibility))
			if vis == "hide" || vis == "hidden" {
				continue
			}
			if item.SupportedInAPI != nil && !*item.SupportedInAPI {
				continue
			}
			name := strings.TrimSpace(item.Slug)
			if name == "" {
				name = strings.TrimSpace(item.ID)
			}
			if name == "" {
				name = strings.TrimPrefix(strings.TrimSpace(item.Name), "models/")
			}
			if name == "" {
				continue
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			if item.Priority != nil {
				hasPriority = true
			}
			items = append(items, rankedItem{item: item, spec: item.toSpec(name)})
		}
		if hasPriority {
			sort.SliceStable(items, func(i, j int) bool {
				pi, pj := items[i].item.Priority, items[j].item.Priority
				if (pi != nil) != (pj != nil) {
					return pi != nil
				}
				if pi != nil && *pi != *pj {
					return *pi < *pj
				}
				return false
			})
		}
		if len(items) > 0 {
			specs := make([]DiscoveredModel, 0, len(items))
			for _, it := range items {
				specs = append(specs, it.spec)
			}
			return specs, nil
		}
	}
	var plain []string
	if json.Unmarshal(raw, &plain) == nil && len(plain) > 0 {
		specs := make([]DiscoveredModel, 0, len(plain))
		for _, id := range plain {
			if id = strings.TrimSpace(id); id != "" {
				specs = append(specs, DiscoveredModel{ID: id})
			}
		}
		if len(specs) > 0 {
			return specs, nil
		}
	}
	return nil, errors.New("model list not recognised")
}
