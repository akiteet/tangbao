package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"tangbao/internal/provider"
)

const (
	maxGeneratedImageBytes    = 25 * 1024 * 1024 // 25 MiB
	maxGeneratedImagesPerTurn = 10
)

type imageGenTool struct{ goToolRoot }

var (
	imageFilenameSafeRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

	imageModelSummaryMu sync.RWMutex
	imageModelSummaryFn func() string
)

// SetImageModelSummary registers a live callback returning a concise summary of
// currently configured image-generation models (e.g. from ProviderService.ImageGenSummary).
// Calling it with nil clears the callback.
func SetImageModelSummary(fn func() string) {
	imageModelSummaryMu.Lock()
	imageModelSummaryFn = fn
	imageModelSummaryMu.Unlock()
}

func currentImageModelSummary() string {
	imageModelSummaryMu.RLock()
	fn := imageModelSummaryFn
	imageModelSummaryMu.RUnlock()
	if fn == nil {
		return ""
	}
	return strings.TrimSpace(fn())
}

func (imageGenTool) Name() string { return "generate_image" }

func (imageGenTool) Description() string {
	base := "Generate an image from a text prompt using the user's configured image generation provider, save it locally, and return its path and ready-to-use Markdown image syntax. Normally pass ONLY prompt (plus optional size/filename) and leave model and provider empty so the user's configured default image model is used automatically. Requires approval."
	if summary := currentImageModelSummary(); summary != "" {
		return base + " Currently configured: " + summary + "."
	}
	return base
}

func (imageGenTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"prompt": {"type": "string", "description": "Detailed visual description of the image to generate."},
			"model": {"type": "string", "description": "Optional configured image model ID. Leave empty to automatically use the user's configured default image model; only set if the user explicitly names a configured model."},
			"provider": {"type": "string", "description": "Optional configured provider ID. Leave empty to automatically use the default image provider."},
			"size": {"type": "string", "description": "Optional image dimensions such as 1024x1024, 1536x1024, or 1024x1536."},
			"filename": {"type": "string", "description": "Optional semantic filename without path (e.g. architecture_overview.png)."}
		},
		"required": ["prompt"]
	}`)
}

func formatMarkdownImage(alt, mdPath string) string {
	cleanAlt := strings.Map(func(r rune) rune {
		switch {
		case r == '[' || r == ']':
			return -1
		case r == '\r' || r == '\n' || r == '\t':
			return ' '
		default:
			return r
		}
	}, alt)
	cleanAlt = strings.Join(strings.Fields(cleanAlt), " ")
	dest := mdPath
	if strings.IndexFunc(dest, func(r rune) bool {
		return unicode.IsSpace(r) || r == '(' || r == ')' || r == '<' || r == '>'
	}) >= 0 {
		dest = "<" + dest + ">"
	}
	return fmt.Sprintf("![%s](%s)", cleanAlt, dest)
}

func validateGeneratedImageFormat(declaredMediaType string, data []byte) (mediaType, ext string, err error) {
	declared := strings.ToLower(strings.TrimSpace(strings.Split(declaredMediaType, ";")[0]))
	if declared == "image/svg+xml" {
		return "", "", errors.New("svg image output is not permitted; only raster bitmap formats (png, jpeg, webp, gif) are allowed")
	}
	detected := http.DetectContentType(data)
	switch detected {
	case "image/png":
		if declared != "" && declared != "image/png" {
			return "", "", fmt.Errorf("image media type %q does not match detected %q", declared, detected)
		}
		return "image/png", ".png", nil
	case "image/jpeg":
		if declared != "" && declared != "image/jpeg" && declared != "image/jpg" {
			return "", "", fmt.Errorf("image media type %q does not match detected %q", declared, detected)
		}
		return "image/jpeg", ".jpg", nil
	case "image/webp":
		if declared != "" && declared != "image/webp" {
			return "", "", fmt.Errorf("image media type %q does not match detected %q", declared, detected)
		}
		return "image/webp", ".webp", nil
	case "image/gif":
		if declared != "" && declared != "image/gif" {
			return "", "", fmt.Errorf("image media type %q does not match detected %q", declared, detected)
		}
		return "image/gif", ".gif", nil
	default:
		return "", "", fmt.Errorf("unsupported generated image format %q (declared %q): only png, jpeg, webp, and gif are allowed", detected, declared)
	}
}

func sanitizeGeneratedImageName(raw, ext string) string {
	base := strings.TrimSpace(filepath.Base(raw))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	base = imageFilenameSafeRe.ReplaceAllString(base, "-")
	base = strings.Trim(base, "-._")
	if base == "" || base == "." || base == ".." {
		base = "generated"
	}
	if len(base) > 48 {
		base = base[:48]
	}
	return fmt.Sprintf("%s-%d%s", base, time.Now().UnixMilli(), ext)
}

func (t imageGenTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	if t.workspace.GenerateImage == nil {
		return "", errors.New("image generation is not configured in this workspace")
	}
	var req struct {
		Prompt   string `json:"prompt"`
		Model    string `json:"model"`
		Provider string `json:"provider"`
		Size     string `json:"size"`
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return "", errors.New("prompt is required")
	}
	if msg, ok, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{
		Tool:    "generate_image",
		Command: prompt,
	})); !ok {
		return msg, err
	}
	if state := ToolState(ctx); state != nil {
		if err := state.RecordImageGeneration(maxGeneratedImagesPerTurn); err != nil {
			return "", err
		}
	}
	res, err := t.workspace.GenerateImage(ctx, provider.ImageGenRequest{
		Prompt:   prompt,
		Provider: req.Provider,
		Model:    req.Model,
		Size:     req.Size,
	})
	if err != nil {
		return "", err
	}
	if len(res.Data) == 0 {
		return "", errors.New("empty image returned by provider")
	}
	if len(res.Data) > maxGeneratedImageBytes {
		return "", fmt.Errorf("generated image exceeds maximum size of %d MiB", maxGeneratedImageBytes/(1024*1024))
	}
	mediaType, ext, err := validateGeneratedImageFormat(res.MediaType, res.Data)
	if err != nil {
		return "", err
	}
	dir := strings.TrimSpace(t.workspace.MediaDir)
	if dir == "" {
		if t.root != "" {
			dir = filepath.Join(t.root, ".tangbao-media")
		} else {
			dir = filepath.Join(os.TempDir(), "tangbao-media")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("prepare media dir: %w", err)
	}
	name := sanitizeGeneratedImageName(req.Filename, ext)
	outPath := filepath.Join(dir, name)
	if err := os.WriteFile(outPath, res.Data, 0o600); err != nil {
		return "", fmt.Errorf("write generated image: %w", err)
	}

	alt := req.Filename
	if strings.TrimSpace(alt) == "" {
		r := []rune(prompt)
		if len(r) > 36 {
			alt = string(r[:36]) + "…"
		} else {
			alt = prompt
		}
	}
	mdPath := filepath.ToSlash(outPath)
	out, err := json.Marshal(struct {
		Path          string `json:"path"`
		MediaType     string `json:"mediaType"`
		Bytes         int    `json:"bytes"`
		Provider      string `json:"provider,omitempty"`
		Model         string `json:"model,omitempty"`
		RevisedPrompt string `json:"revisedPrompt,omitempty"`
		Markdown      string `json:"markdown"`
	}{
		Path:          mdPath,
		MediaType:     mediaType,
		Bytes:         len(res.Data),
		Provider:      res.Provider,
		Model:         res.Model,
		RevisedPrompt: res.RevisedPrompt,
		Markdown:      formatMarkdownImage(alt, mdPath),
	})
	return string(out), err
}
