package provider

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"tangbao/agent/dialect"
	"tangbao/internal/provider/transport"
)

const (
	// VisionModelNotConfiguredMessage is the user-actionable guidance shown when
	// a text-only model needs image inspection but no Vision Model is configured.
	VisionModelNotConfiguredMessage = "未配置可用的视觉模型，请前往「设置 → 模型与供应商 → 视觉模型」选择一个支持图像输入的模型"

	// UnsupportedImageWithVisionHintMessage directs the user to either switch to a
	// native vision model or configure the Vision Model supplement in Settings.
	UnsupportedImageWithVisionHintMessage = "当前模型不支持图像输入，请切换到支持视觉的模型，或在「设置 → 模型与供应商 → 视觉模型」中配置视觉补充模型"

	visionSystemPrompt = "You are a precise visual inspection assistant. Report only what is directly visible in the image without guessing or inventing details. Preserve exact visible text, error messages, numbers, UI labels, layout relationships, and code snippets accurately and concisely."

	defaultVisionQuestion = "请简洁准确地描述这张图片的关键内容：包括主要主体/界面结构、所有清晰可读的文字/代码/报错信息（原样提取）、关键数值与视觉状态。"

	defaultVisionMaxOutput = 4096
)

// VisionInspectRequest describes an on-demand image inspection request.
type VisionInspectRequest struct {
	ImageDataURI string
	Question     string
}

// VisionInspectResult holds the concise visual observation produced by the
// configured Vision Model.
type VisionInspectResult struct {
	Observation string
	Provider    string
	Model       string
}

// VisionModelKey resolves the currently configured Vision Model dynamically from
// persisted state and returns "<providerID>\x00<modelID>", or "" when unconfigured
// or pointing to a disabled/unconfigured/non-vision model.
func (s *ProviderService) VisionModelKey() string {
	pid, mid, ok := s.resolveActiveVisionModel()
	if !ok {
		return ""
	}
	return pid + "\x00" + mid
}

// HasVisionModel reports whether a valid, enabled, configured vision-capable
// model is explicitly selected under DefaultVisionModelSetting.
func (s *ProviderService) HasVisionModel() bool {
	return s.VisionModelKey() != ""
}

func (s *ProviderService) resolveActiveVisionModel() (string, string, bool) {
	if s == nil {
		return "", "", false
	}
	setting := ""
	if s.state != nil {
		st, err := s.state.Load()
		if err != nil {
			return "", "", false
		}
		setting, _ = st.Settings[DefaultVisionModelSetting].(string)
	}
	if strings.TrimSpace(setting) == "" {
		return "", "", false
	}
	list, err := s.List()
	if err != nil {
		return "", "", false
	}
	return ResolveVisionModel(list, setting)
}

// InspectImage dynamically resolves the configured Vision Model and invokes it
// via the shared internal/provider/transport stack to inspect req.ImageDataURI.
func (s *ProviderService) InspectImage(ctx context.Context, client *http.Client, req VisionInspectRequest) (VisionInspectResult, error) {
	if s == nil {
		return VisionInspectResult{}, errors.New("provider service unavailable")
	}
	imageURI := strings.TrimSpace(req.ImageDataURI)
	if imageURI == "" {
		return VisionInspectResult{}, errors.New("image data URI is required")
	}
	chosenID, chosenModel, ok := s.resolveActiveVisionModel()
	if !ok {
		return VisionInspectResult{}, errors.New(VisionModelNotConfiguredMessage)
	}
	cfg, key, accountID, err := s.EngineCredentials(ctx, chosenID)
	if err != nil {
		return VisionInspectResult{}, err
	}
	if strings.TrimSpace(key) == "" {
		return VisionInspectResult{}, errors.New("所选视觉模型供应商尚未配置凭证")
	}
	if client == nil {
		client = s.client
	}
	question := strings.TrimSpace(req.Question)
	if question == "" {
		question = defaultVisionQuestion
	}
	maxOut := ModelOutputLimit(cfg.Models, chosenModel)
	if maxOut <= 0 || maxOut > defaultVisionMaxOutput {
		maxOut = defaultVisionMaxOutput
	}
	tcfg := transport.Config{
		Kind:      cfg.Kind,
		BaseURL:   cfg.BaseURL,
		Key:       key,
		AccountID: accountID,
		Client:    client,
	}
	dreq := dialect.Request{
		Model:               chosenModel,
		System:              visionSystemPrompt,
		MaxTokens:           maxOut,
		DisableCacheControl: true,
		Messages: []dialect.Message{
			{
				Role:    "user",
				Content: question,
				Images:  []string{imageURI},
			},
		},
	}
	var out strings.Builder
	if err := tcfg.Stream(ctx, dreq, "", maxOut, func(ev dialect.Event) error {
		if ev.Kind == dialect.KindText && ev.Text != "" {
			out.WriteString(ev.Text)
		}
		return nil
	}); err != nil {
		return VisionInspectResult{}, err
	}
	observation := strings.TrimSpace(out.String())
	if observation == "" {
		return VisionInspectResult{}, errors.New("视觉模型未返回有效描述")
	}
	return VisionInspectResult{
		Observation: observation,
		Provider:    chosenID,
		Model:       chosenModel,
	}, nil
}
