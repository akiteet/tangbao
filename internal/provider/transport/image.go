package transport

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
)

const (
	maxGeneratedImageBytes = 20 << 20

	// DefaultGeminiImageModel is the fallback Gemini image model when no model is explicitly configured.
	DefaultGeminiImageModel = "gemini-2.5-flash-image"
	// DefaultOpenAIImageModel is the fallback OpenAI-compatible image model when no model is explicitly configured.
	DefaultOpenAIImageModel = "gpt-image-1"
)

// FallbackGeminiImageModel returns TANGBAO_GEMINI_IMAGE_MODEL if configured,
// otherwise DefaultGeminiImageModel.
func FallbackGeminiImageModel() string {
	if v := strings.TrimSpace(os.Getenv("TANGBAO_GEMINI_IMAGE_MODEL")); v != "" {
		return strings.TrimPrefix(v, "models/")
	}
	return DefaultGeminiImageModel
}

// FallbackOpenAIImageModel returns TANGBAO_OPENAI_IMAGE_MODEL if configured,
// otherwise DefaultOpenAIImageModel.
func FallbackOpenAIImageModel() string {
	if v := strings.TrimSpace(os.Getenv("TANGBAO_OPENAI_IMAGE_MODEL")); v != "" {
		return v
	}
	return DefaultOpenAIImageModel
}

var (
	dataImageURIRe = regexp.MustCompile(`data:image/[a-zA-Z0-9.+-]+;base64,[A-Za-z0-9+/=_-]+`)
	mdImageURLRe   = regexp.MustCompile(`!\[[^\]]*\]\((https?://[^)\s]+)\)`)
)

// ImageRequest configures an image generation call against a configured provider.
type ImageRequest struct {
	Prompt  string
	Model   string
	Size    string
	Quality string
}

// ImageResult holds the raw generated image bytes and metadata.
type ImageResult struct {
	Data          []byte
	MediaType     string
	RevisedPrompt string
}

func (t Config) sanitizeErrorBody(data []byte) string {
	summary := strings.TrimSpace(string(data))
	if t.Key != "" {
		summary = strings.ReplaceAll(summary, t.Key, "[redacted]")
	}
	summary = sensitiveProviderField.ReplaceAllString(summary, `${1}[redacted]${2}`)
	return sensitiveBearer.ReplaceAllString(summary, "Bearer [redacted]")
}

// IsOfficialGeminiHost reports whether baseURL points to the official HTTPS Gemini API host.
func IsOfficialGeminiHost(baseURL string) bool {
	return isOfficialGeminiHost(baseURL)
}

func isOfficialGeminiHost(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") &&
		u.User == nil &&
		strings.EqualFold(strings.TrimSpace(u.Hostname()), "generativelanguage.googleapis.com")
}

func isGeminiNativeBaseURL(baseURL string) bool {
	low := strings.ToLower(strings.TrimSpace(baseURL))
	if isOfficialGeminiHost(low) || strings.Contains(low, "/models/") {
		return true
	}
	u, err := url.Parse(low)
	if err != nil {
		return false
	}
	p := strings.TrimRight(u.Path, "/")
	return (p == "/v1beta" || strings.HasSuffix(p, "/v1beta")) && !strings.Contains(p, "/openai")
}

func isGeminiImageModel(model string) bool {
	m := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(model), "models/"))
	return strings.HasPrefix(m, "imagen-") || (strings.HasPrefix(m, "gemini-") && strings.Contains(m, "image"))
}

func isAuthImageError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "HTTP 403")
}

func (t Config) openaiImageHeaders() map[string]string {
	if t.Kind == "messages" {
		if strings.TrimSpace(t.Key) != "" {
			return map[string]string{"Authorization": "Bearer " + t.Key}
		}
		return map[string]string{}
	}
	return t.headers()
}

func imageGenerationEndpoint(baseURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", errors.New("供应商接口地址无效")
	}
	prefix := strings.TrimRight(u.EscapedPath(), "/")
	if prefix == "" {
		prefix = "/v1"
	}
	for _, suffix := range []string{string(chatProtocol), string(messagesProtocol), string(responsesProtocol), "/models", "/images/generations"} {
		if strings.HasSuffix(prefix, suffix) {
			prefix = strings.TrimSuffix(prefix, suffix)
			break
		}
	}
	u.RawPath = prefix + "/images/generations"
	path, err := url.PathUnescape(u.RawPath)
	if err != nil {
		return "", errors.New("供应商接口地址无效")
	}
	u.Path = path
	return u.String(), nil
}

func chatImageEndpoint(baseURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", errors.New("供应商接口地址无效")
	}
	prefix := strings.TrimRight(u.EscapedPath(), "/")
	if prefix == "" {
		prefix = "/v1"
	}
	for _, suffix := range []string{string(chatProtocol), string(messagesProtocol), string(responsesProtocol), "/models", "/images/generations"} {
		if strings.HasSuffix(prefix, suffix) {
			prefix = strings.TrimSuffix(prefix, suffix)
			break
		}
	}
	u.RawPath = prefix + string(chatProtocol)
	path, err := url.PathUnescape(u.RawPath)
	if err != nil {
		return "", errors.New("供应商接口地址无效")
	}
	u.Path = path
	return u.String(), nil
}

func geminiImageEndpoint(baseURL, model string) (string, bool, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", false, errors.New("供应商接口地址无效")
	}
	trimmedModel := strings.TrimPrefix(strings.TrimSpace(model), "models/")
	if trimmedModel == "" {
		trimmedModel = FallbackGeminiImageModel()
	}
	isImagen := strings.HasPrefix(strings.ToLower(trimmedModel), "imagen-")
	action := ":generateContent"
	if isImagen {
		action = ":predict"
	}
	prefix := strings.TrimRight(u.EscapedPath(), "/")
	if idx := strings.Index(prefix, "/models/"); idx >= 0 {
		prefix = prefix[:idx]
	}
	for _, suffix := range []string{string(chatProtocol), string(messagesProtocol), string(responsesProtocol), "/images/generations", "/models", "/openai"} {
		if strings.HasSuffix(strings.ToLower(prefix), suffix) {
			prefix = prefix[:len(prefix)-len(suffix)]
			prefix = strings.TrimRight(prefix, "/")
		}
	}
	if prefix == "" {
		prefix = "/v1beta"
	}
	u.RawPath = prefix + "/models/" + url.PathEscape(trimmedModel) + action
	path, err := url.PathUnescape(u.RawPath)
	if err != nil {
		return "", false, errors.New("供应商接口地址无效")
	}
	u.Path = path
	return u.String(), isImagen, nil
}

// GenerateImage invokes image generation across official Gemini, OpenAI-compatible
// /images/generations, and multimodal /chat/completions endpoints with clean fallback.
func (t Config) GenerateImage(ctx context.Context, req ImageRequest) (ImageResult, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return ImageResult{}, errors.New("prompt is required")
	}
	client, err := t.client()
	if err != nil {
		return ImageResult{}, err
	}
	if isGeminiNativeBaseURL(t.BaseURL) {
		return t.generateGeminiImage(ctx, client, req)
	}

	// OpenAI-compatible or relay endpoint: try /images/generations first.
	res, primaryErr := t.generateOpenAIImage(ctx, client, req)
	if primaryErr == nil {
		return res, nil
	}
	if ctx.Err() != nil || isAuthImageError(primaryErr) {
		return ImageResult{}, primaryErr
	}

	// If the model looks like a Gemini/Imagen model on a relay, also try Gemini native path.
	if isGeminiImageModel(req.Model) {
		if gRes, gErr := t.generateGeminiImage(ctx, client, req); gErr == nil {
			return gRes, nil
		}
		if ctx.Err() != nil {
			return ImageResult{}, ctx.Err()
		}
	}

	// Finally, fall back to OpenAI /chat/completions multimodal image generation
	// (used by OpenRouter and OneAPI/NewAPI Gemini image channels).
	if cRes, cErr := t.generateChatCompletionsImage(ctx, client, req); cErr == nil {
		return cRes, nil
	}
	return ImageResult{}, primaryErr
}

func (t Config) postJSONWithHeaders(ctx context.Context, client http.Client, endpoint string, baseHeaders, extraHeaders map[string]string, body []byte) ([]byte, int, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, errors.New("invalid provider request")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	for k, v := range baseHeaders {
		httpReq.Header.Set(k, v)
	}
	for k, v := range extraHeaders {
		httpReq.Header.Set(k, v)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, errors.New("provider connection failed")
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxGeneratedImageBytes))
	if readErr != nil {
		return nil, resp.StatusCode, errors.New("provider response unreadable")
	}
	return data, resp.StatusCode, nil
}

func (t Config) generateOpenAIImage(ctx context.Context, client http.Client, req ImageRequest) (ImageResult, error) {
	endpoint, err := imageGenerationEndpoint(t.BaseURL)
	if err != nil {
		return ImageResult{}, err
	}
	payload := map[string]any{
		"prompt":          strings.TrimSpace(req.Prompt),
		"n":               1,
		"response_format": "b64_json",
	}
	if model := strings.TrimSpace(req.Model); model != "" {
		payload["model"] = model
	}
	if size := strings.TrimSpace(req.Size); size != "" {
		payload["size"] = size
	}
	if quality := strings.TrimSpace(req.Quality); quality != "" {
		payload["quality"] = quality
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return ImageResult{}, err
	}
	headers := t.openaiImageHeaders()
	data, status, err := t.postJSONWithHeaders(ctx, client, endpoint, headers, nil, rawBody)
	if err != nil {
		return ImageResult{}, err
	}
	if status == http.StatusBadRequest {
		// Some OpenAI-compatible gateways reject response_format, quality, or size; retry once with minimal payload.
		delete(payload, "response_format")
		delete(payload, "quality")
		delete(payload, "size")
		if retryBody, mErr := json.Marshal(payload); mErr == nil {
			data, status, err = t.postJSONWithHeaders(ctx, client, endpoint, headers, nil, retryBody)
			if err != nil {
				return ImageResult{}, err
			}
		}
	}
	if status < 200 || status >= 300 {
		if summary := t.sanitizeErrorBody(data); summary != "" {
			return ImageResult{}, fmt.Errorf("provider HTTP %d: %s", status, summary)
		}
		return ImageResult{}, fmt.Errorf("provider HTTP %d", status)
	}
	var parsed struct {
		Data []struct {
			B64JSON       string `json:"b64_json"`
			URL           string `json:"url"`
			RevisedPrompt string `json:"revised_prompt"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return ImageResult{}, errors.New("invalid image response JSON")
	}
	if len(parsed.Data) == 0 {
		return ImageResult{}, errors.New("provider returned no images")
	}
	first := parsed.Data[0]
	if b64 := strings.TrimSpace(first.B64JSON); b64 != "" {
		rawImg, err := decodeImageBase64(b64)
		if err != nil {
			return ImageResult{}, err
		}
		return ImageResult{
			Data:          rawImg,
			MediaType:     detectImageMediaType(rawImg, ""),
			RevisedPrompt: strings.TrimSpace(first.RevisedPrompt),
		}, nil
	}
	if rawURL := strings.TrimSpace(first.URL); rawURL != "" {
		imgBytes, media, dlErr := t.downloadGeneratedImage(ctx, client, rawURL)
		if dlErr != nil {
			return ImageResult{}, dlErr
		}
		return ImageResult{
			Data:          imgBytes,
			MediaType:     media,
			RevisedPrompt: strings.TrimSpace(first.RevisedPrompt),
		}, nil
	}
	return ImageResult{}, errors.New("provider returned empty image payload")
}

func (t Config) generateChatCompletionsImage(ctx context.Context, client http.Client, req ImageRequest) (ImageResult, error) {
	endpoint, err := chatImageEndpoint(t.BaseURL)
	if err != nil {
		return ImageResult{}, err
	}
	payload := map[string]any{
		"messages": []map[string]any{{
			"role":    "user",
			"content": strings.TrimSpace(req.Prompt),
		}},
		"modalities": []string{"image", "text"},
		"stream":     false,
	}
	if model := strings.TrimSpace(req.Model); model != "" {
		payload["model"] = model
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return ImageResult{}, err
	}
	headers := t.openaiImageHeaders()
	data, status, err := t.postJSONWithHeaders(ctx, client, endpoint, headers, nil, rawBody)
	if err != nil {
		return ImageResult{}, err
	}
	if status == http.StatusBadRequest {
		// Some relays reject the modalities field and infer image output from the model ID.
		delete(payload, "modalities")
		if retryBody, mErr := json.Marshal(payload); mErr == nil {
			data, status, err = t.postJSONWithHeaders(ctx, client, endpoint, headers, nil, retryBody)
			if err != nil {
				return ImageResult{}, err
			}
		}
	}
	if status < 200 || status >= 300 {
		if summary := t.sanitizeErrorBody(data); summary != "" {
			return ImageResult{}, fmt.Errorf("provider HTTP %d: %s", status, summary)
		}
		return ImageResult{}, fmt.Errorf("provider HTTP %d", status)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content any `json:"content"`
				Images  []struct {
					URL      string `json:"url"`
					B64JSON  string `json:"b64_json"`
					ImageURL *struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"images"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return ImageResult{}, errors.New("invalid chat image response JSON")
	}
	for _, choice := range parsed.Choices {
		for _, img := range choice.Message.Images {
			if b64 := strings.TrimSpace(img.B64JSON); b64 != "" {
				if rawImg, decErr := decodeImageBase64(b64); decErr == nil {
					return ImageResult{Data: rawImg, MediaType: detectImageMediaType(rawImg, "")}, nil
				}
			}
			u := strings.TrimSpace(img.URL)
			if u == "" && img.ImageURL != nil {
				u = strings.TrimSpace(img.ImageURL.URL)
			}
			if res, ok, resErr := t.resolveChatImageRef(ctx, client, u); ok {
				return res, resErr
			}
		}
		switch content := choice.Message.Content.(type) {
		case string:
			if match := dataImageURIRe.FindString(content); match != "" {
				if rawImg, decErr := decodeImageBase64(match); decErr == nil {
					return ImageResult{Data: rawImg, MediaType: detectImageMediaType(rawImg, "")}, nil
				}
			}
			if sub := mdImageURLRe.FindStringSubmatch(content); len(sub) > 1 {
				if res, ok, resErr := t.resolveChatImageRef(ctx, client, sub[1]); ok {
					return res, resErr
				}
			}
		case []any:
			for _, item := range content {
				obj, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if iu, ok := obj["image_url"].(map[string]any); ok {
					if u, _ := iu["url"].(string); u != "" {
						if res, found, resErr := t.resolveChatImageRef(ctx, client, u); found {
							return res, resErr
						}
					}
				}
				if u, _ := obj["url"].(string); u != "" {
					if res, found, resErr := t.resolveChatImageRef(ctx, client, u); found {
						return res, resErr
					}
				}
				if txt, _ := obj["text"].(string); txt != "" {
					if match := dataImageURIRe.FindString(txt); match != "" {
						if rawImg, decErr := decodeImageBase64(match); decErr == nil {
							return ImageResult{Data: rawImg, MediaType: detectImageMediaType(rawImg, "")}, nil
						}
					}
				}
			}
		}
	}
	return ImageResult{}, errors.New("provider returned no images")
}

func (t Config) resolveChatImageRef(ctx context.Context, client http.Client, raw string) (ImageResult, bool, error) {
	ref := strings.TrimSpace(raw)
	if ref == "" {
		return ImageResult{}, false, nil
	}
	if strings.HasPrefix(strings.ToLower(ref), "data:image/") {
		rawImg, err := decodeImageBase64(ref)
		if err != nil {
			return ImageResult{}, true, err
		}
		return ImageResult{Data: rawImg, MediaType: detectImageMediaType(rawImg, "")}, true, nil
	}
	if strings.HasPrefix(strings.ToLower(ref), "http://") || strings.HasPrefix(strings.ToLower(ref), "https://") {
		imgBytes, media, err := t.downloadGeneratedImage(ctx, client, ref)
		if err != nil {
			return ImageResult{}, true, err
		}
		return ImageResult{Data: imgBytes, MediaType: media}, true, nil
	}
	return ImageResult{}, false, nil
}

func (t Config) generateGeminiImage(ctx context.Context, client http.Client, req ImageRequest) (ImageResult, error) {
	endpoint, isImagen, err := geminiImageEndpoint(t.BaseURL, req.Model)
	if err != nil {
		return ImageResult{}, err
	}
	var payload any
	if isImagen {
		payload = map[string]any{
			"instances": []map[string]any{{"prompt": strings.TrimSpace(req.Prompt)}},
			"parameters": map[string]any{
				"sampleCount": 1,
			},
		}
	} else {
		payload = map[string]any{
			"contents": []map[string]any{{
				"parts": []map[string]any{{"text": strings.TrimSpace(req.Prompt)}},
			}},
			"generationConfig": map[string]any{
				"responseModalities": []string{"IMAGE", "TEXT"},
			},
		}
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return ImageResult{}, err
	}
	extra := map[string]string{}
	if t.Key != "" {
		extra["x-goog-api-key"] = t.Key
	}
	data, status, err := t.postJSONWithHeaders(ctx, client, endpoint, t.openaiImageHeaders(), extra, rawBody)
	if err != nil {
		return ImageResult{}, err
	}
	if status < 200 || status >= 300 {
		if summary := t.sanitizeErrorBody(data); summary != "" {
			return ImageResult{}, fmt.Errorf("provider HTTP %d: %s", status, summary)
		}
		return ImageResult{}, fmt.Errorf("provider HTTP %d", status)
	}
	if isImagen {
		var parsed struct {
			Predictions []struct {
				BytesBase64Encoded string `json:"bytesBase64Encoded"`
				MimeType           string `json:"mimeType"`
			} `json:"predictions"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			return ImageResult{}, errors.New("invalid imagen response JSON")
		}
		for _, p := range parsed.Predictions {
			if strings.TrimSpace(p.BytesBase64Encoded) == "" {
				continue
			}
			rawImg, err := decodeImageBase64(p.BytesBase64Encoded)
			if err != nil {
				return ImageResult{}, err
			}
			return ImageResult{Data: rawImg, MediaType: detectImageMediaType(rawImg, p.MimeType)}, nil
		}
		return ImageResult{}, errors.New("provider returned no images")
	}

	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text       string `json:"text"`
					InlineData *struct {
						MimeType string `json:"mimeType"`
						Data     string `json:"data"`
					} `json:"inlineData"`
					InlineDataSnake *struct {
						MimeType string `json:"mime_type"`
						Data     string `json:"data"`
					} `json:"inline_data"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return ImageResult{}, errors.New("invalid gemini image response JSON")
	}
	var textNote strings.Builder
	for _, cand := range parsed.Candidates {
		for _, part := range cand.Content.Parts {
			if part.Text != "" {
				if textNote.Len() > 0 {
					textNote.WriteByte(' ')
				}
				textNote.WriteString(strings.TrimSpace(part.Text))
			}
			var b64, mimeType string
			if part.InlineData != nil && part.InlineData.Data != "" {
				b64, mimeType = part.InlineData.Data, part.InlineData.MimeType
			} else if part.InlineDataSnake != nil && part.InlineDataSnake.Data != "" {
				b64, mimeType = part.InlineDataSnake.Data, part.InlineDataSnake.MimeType
			}
			if b64 != "" {
				rawImg, err := decodeImageBase64(b64)
				if err != nil {
					return ImageResult{}, err
				}
				return ImageResult{
					Data:          rawImg,
					MediaType:     detectImageMediaType(rawImg, mimeType),
					RevisedPrompt: strings.TrimSpace(textNote.String()),
				}, nil
			}
		}
	}
	return ImageResult{}, errors.New("provider returned no images")
}

func (t Config) downloadGeneratedImage(ctx context.Context, client http.Client, rawURL string) ([]byte, string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, "", errors.New("invalid generated image URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", errors.New("invalid image download request")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", errors.New("failed to download generated image")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("image download HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxGeneratedImageBytes))
	if err != nil {
		return nil, "", errors.New("failed to read generated image")
	}
	return data, detectImageMediaType(data, resp.Header.Get("Content-Type")), nil
}

func decodeImageBase64(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if idx := strings.Index(trimmed, ","); strings.HasPrefix(trimmed, "data:") && idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	data, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(trimmed)
	}
	if err != nil || len(data) == 0 {
		return nil, errors.New("invalid base64 image payload")
	}
	return data, nil
}

func detectImageMediaType(data []byte, hinted string) string {
	sniffed := strings.ToLower(strings.TrimSpace(http.DetectContentType(data)))
	if strings.HasPrefix(sniffed, "image/") {
		return sniffed
	}
	if h := strings.ToLower(strings.TrimSpace(strings.Split(hinted, ";")[0])); strings.HasPrefix(h, "image/") {
		return h
	}
	return "image/png"
}
