package provider

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"tangbao/internal/provider/transport"
)

// ImageGenRequest describes a request to generate an image using a configured provider.
type ImageGenRequest struct {
	Prompt   string
	Provider string
	Model    string
	Size     string
	Quality  string
}

// ImageGenResult holds the generated image payload and the resolved provider/model metadata.
type ImageGenResult struct {
	Data          []byte
	MediaType     string
	Provider      string
	Model         string
	RevisedPrompt string
}

// GenerateImage resolves a suitable enabled provider with stored credentials and invokes
// its image generation API via internal/provider/transport.
func (s *ProviderService) GenerateImage(ctx context.Context, client *http.Client, req ImageGenRequest) (ImageGenResult, error) {
	if s == nil {
		return ImageGenResult{}, errors.New("provider service unavailable")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return ImageGenResult{}, errors.New("prompt is required")
	}
	list, err := s.List()
	if err != nil {
		return ImageGenResult{}, err
	}
	preferred := ""
	if s.state != nil {
		if st, stErr := s.state.Load(); stErr == nil {
			preferred, _ = st.Settings[DefaultImageModelSetting].(string)
		}
	}
	chosenID, chosenModel := pickImageProviderAndModelWithDefault(list, preferred, req.Provider, req.Model)
	if chosenID == "" {
		return ImageGenResult{}, errors.New("没有可用的已配置图像生成供应商，请先在「模型与供应商」中配置 API Key")
	}
	cfg, key, accountID, err := s.EngineCredentials(ctx, chosenID)
	if err != nil {
		return ImageGenResult{}, err
	}
	if !cfg.SupportsImageGeneration() {
		return ImageGenResult{}, errors.New("当前所选 OAuth 供应商不支持图像生成接口，请改用支持图像生成的 API Key 供应商")
	}
	if strings.TrimSpace(key) == "" {
		return ImageGenResult{}, errors.New("所选供应商尚未配置凭证")
	}
	if client == nil {
		client = s.client
	}
	tcfg := transport.Config{
		Kind:      cfg.Kind,
		BaseURL:   cfg.BaseURL,
		Key:       key,
		AccountID: accountID,
		Client:    client,
	}
	res, err := tcfg.GenerateImage(ctx, transport.ImageRequest{
		Prompt:  req.Prompt,
		Model:   chosenModel,
		Size:    req.Size,
		Quality: req.Quality,
	})
	if err != nil {
		return ImageGenResult{}, err
	}
	return ImageGenResult{
		Data:          res.Data,
		MediaType:     res.MediaType,
		Provider:      chosenID,
		Model:         chosenModel,
		RevisedPrompt: res.RevisedPrompt,
	}, nil
}

// ImageGenSummary returns a deterministic, concise summary of the currently
// configured default and available image-generation models for tool descriptions.
// Returns "" when no provider has image models configured.
func (s *ProviderService) ImageGenSummary() string {
	if s == nil {
		return ""
	}
	list, err := s.List()
	if err != nil || len(list) == 0 {
		return ""
	}
	preferred := ""
	if s.state != nil {
		if st, stErr := s.state.Load(); stErr == nil {
			preferred, _ = st.Settings[DefaultImageModelSetting].(string)
		}
	}
	var available []string
	seen := make(map[string]bool)
	for _, p := range list {
		if !p.Enabled || !p.Configured || !p.SupportsImageGeneration() {
			continue
		}
		for _, m := range p.ImageModels {
			m = strings.TrimSpace(m)
			if m != "" && !seen[m] {
				seen[m] = true
				available = append(available, m)
			}
		}
		for _, m := range p.Models {
			id := strings.TrimSpace(m.ID)
			if id != "" && LooksLikeImageGenModel(id) && !seen[id] {
				seen[id] = true
				available = append(available, id)
			}
		}
	}
	if len(available) == 0 {
		return ""
	}
	defPID, defModel := pickImageProviderAndModelWithDefault(list, preferred, "", "")
	if defPID == "" || defModel == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("default: ")
	b.WriteString(defModel)
	b.WriteString(" (provider: ")
	b.WriteString(defPID)
	b.WriteString(")")
	if len(available) > 1 {
		b.WriteString("; available: ")
		b.WriteString(strings.Join(available, ", "))
	}
	return b.String()
}

// LooksLikeImageGenModel reports whether model ID looks like an image-generation model.
func LooksLikeImageGenModel(id string) bool {
	low := strings.ToLower(strings.TrimSpace(id))
	if low == "" {
		return false
	}
	for _, token := range []string{
		"dall-e",
		"gpt-image",
		"imagen",
		"image",
		"flux",
		"sdxl",
		"stable-diffusion",
		"seedream",
		"kolors",
		"wanx",
		"cogview",
		"recraft",
		"ideogram",
		"hidream",
		"jimeng",
		"midjourney",
		"aurora",
		"nano-banana",
		"playground-v",
		"hunyuan-dit",
		"pixart",
		"janus-pro",
	} {
		if strings.Contains(low, token) {
			return true
		}
	}
	return false
}

func providerHasExplicitImageCapability(p ProviderInfo) bool {
	for _, m := range p.ImageModels {
		if strings.TrimSpace(m) != "" {
			return true
		}
	}
	for _, m := range p.Models {
		if LooksLikeImageGenModel(m.ID) {
			return true
		}
	}
	return false
}

func providerHasConfiguredImageModel(p ProviderInfo, model string) (string, bool) {
	if model == "" {
		return "", false
	}
	for _, m := range p.ImageModels {
		if strings.TrimSpace(m) == model {
			return model, true
		}
	}
	for _, m := range p.Models {
		if strings.TrimSpace(m.ID) == model && LooksLikeImageGenModel(m.ID) {
			return model, true
		}
	}
	return "", false
}

func pickImageProviderAndModel(list []ProviderInfo, wantedProvider, wantedModel string) (string, string) {
	return pickImageProviderAndModelWithDefault(list, "", wantedProvider, wantedModel)
}

func pickImageProviderAndModelWithDefault(list []ProviderInfo, preferredDefault, wantedProvider, wantedModel string) (string, string) {
	wp := strings.TrimSpace(wantedProvider)
	wm := strings.TrimSpace(wantedModel)

	// 0. Explicit provider override: honor only if that provider is enabled, configured,
	// and either explicitly declares wantedModel or actually has image capability.
	// Never let a hallucinated model ID overwrite the provider's configured image model.
	if wp != "" {
		for _, p := range list {
			if !p.Enabled || !p.Configured || !p.SupportsImageGeneration() || p.ID != wp {
				continue
			}
			if matched, ok := providerHasConfiguredImageModel(p, wm); ok {
				return p.ID, matched
			}
			if providerHasExplicitImageCapability(p) {
				return p.ID, resolveImageModelForProvider(p, "")
			}
			break
		}
	}

	// 1. Explicit model override: honor ONLY if it actually matches a configured
	// image model on an enabled, configured provider (ImageModels first, then
	// image-like Models). Unconfigured/hallucinated model names are ignored so they
	// never overwrite the user's configured default image model.
	if wm != "" {
		for _, p := range list {
			if !p.Enabled || !p.Configured || !p.SupportsImageGeneration() {
				continue
			}
			for _, m := range p.ImageModels {
				if strings.TrimSpace(m) == wm {
					return p.ID, wm
				}
			}
		}
		for _, p := range list {
			if !p.Enabled || !p.Configured || !p.SupportsImageGeneration() {
				continue
			}
			for _, m := range p.Models {
				if strings.TrimSpace(m.ID) == wm && LooksLikeImageGenModel(m.ID) {
					return p.ID, wm
				}
			}
		}
	}

	// 2. Respect user-selected default image generation model if its provider is enabled and configured.
	if pref := strings.TrimSpace(preferredDefault); pref != "" {
		defPID, defModel, ok := strings.Cut(pref, "\x00")
		if !ok {
			defPID, defModel, ok = strings.Cut(pref, "/")
		}
		if ok {
			defPID = strings.TrimSpace(defPID)
			defModel = strings.TrimSpace(defModel)
			for _, p := range list {
				if p.Enabled && p.Configured && p.SupportsImageGeneration() && p.ID == defPID && defModel != "" {
					return p.ID, defModel
				}
			}
		}
	}

	// 3. Prefer an enabled, configured provider with explicitly configured ImageModels.
	for _, p := range list {
		if !p.Enabled || !p.Configured || !p.SupportsImageGeneration() || len(p.ImageModels) == 0 {
			continue
		}
		for _, m := range p.ImageModels {
			if trimmed := strings.TrimSpace(m); trimmed != "" {
				return p.ID, trimmed
			}
		}
	}

	// 4. Backward-compatible fallback: provider whose chat model list includes an image-generation model.
	for _, p := range list {
		if !p.Enabled || !p.Configured || !p.SupportsImageGeneration() {
			continue
		}
		for _, m := range p.Models {
			if LooksLikeImageGenModel(m.ID) {
				return p.ID, m.ID
			}
		}
	}

	// 5. Last-resort fallback: explicit API-key provider (if given) or first enabled,
	// configured API-key provider (chat-completions / responses / custom).
	if wp != "" {
		for _, p := range list {
			if !p.Enabled || !p.Configured || !p.IsAPIKey() || p.ID != wp {
				continue
			}
			if canonicalProviderKind(p.Kind) == ProviderKindMessages {
				continue
			}
			return p.ID, resolveImageModelForProvider(p, "")
		}
	}
	for _, p := range list {
		if !p.Enabled || !p.Configured || !p.IsAPIKey() {
			continue
		}
		kind := canonicalProviderKind(p.Kind)
		if kind == ProviderKindMessages {
			continue
		}
		return p.ID, resolveImageModelForProvider(p, "")
	}
	return "", ""
}

func resolveImageModelForProvider(p ProviderInfo, wantedModel string) string {
	if matched, ok := providerHasConfiguredImageModel(p, strings.TrimSpace(wantedModel)); ok {
		return matched
	}
	for _, m := range p.ImageModels {
		if trimmed := strings.TrimSpace(m); trimmed != "" {
			return trimmed
		}
	}
	for _, m := range p.Models {
		if LooksLikeImageGenModel(m.ID) {
			return m.ID
		}
	}
	if trimmed := strings.TrimSpace(p.Model); LooksLikeImageGenModel(trimmed) {
		return trimmed
	}
	if transport.IsOfficialGeminiHost(p.BaseURL) {
		return transport.FallbackGeminiImageModel()
	}
	return transport.FallbackOpenAIImageModel()
}
