package tools

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"tangbao/internal/provider"
)

const (
	// VisionToolName is the canonical name of the on-demand image inspection tool.
	VisionToolName = "inspect_image"

	maxVisionImageBytes       = 20 * 1024 * 1024 // 20 MiB
	defaultVisionCacheEntries = 128
)

type visionCacheKey struct {
	modelKey string
	sha256   string
	question string
}

// VisionCache is a bounded thread-safe in-memory cache of visual observations
// keyed by (visionModelKey, imageSHA256, normalizedQuestion) so retries and
// multi-member group relays avoid redundant vision API calls.
type VisionCache struct {
	mu         sync.Mutex
	maxEntries int
	entries    map[visionCacheKey]provider.VisionInspectResult
	order      []visionCacheKey
}

// NewVisionCache creates a bounded VisionCache. Non-positive maxEntries uses the default.
func NewVisionCache(maxEntries int) *VisionCache {
	if maxEntries <= 0 {
		maxEntries = defaultVisionCacheEntries
	}
	return &VisionCache{
		maxEntries: maxEntries,
		entries:    make(map[visionCacheKey]provider.VisionInspectResult, maxEntries),
	}
}

func normalizeVisionQuestion(q string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(q)), " ")
}

// Get looks up a cached observation for the given vision model, image SHA-256,
// and question.
func (c *VisionCache) Get(modelKey, digest, question string) (provider.VisionInspectResult, bool) {
	if c == nil {
		return provider.VisionInspectResult{}, false
	}
	key := visionCacheKey{
		modelKey: strings.TrimSpace(modelKey),
		sha256:   digest,
		question: normalizeVisionQuestion(question),
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	res, ok := c.entries[key]
	return res, ok
}

// Set stores an observation in the cache, evicting the oldest entry if full.
func (c *VisionCache) Set(modelKey, digest, question string, res provider.VisionInspectResult) {
	if c == nil {
		return
	}
	key := visionCacheKey{
		modelKey: strings.TrimSpace(modelKey),
		sha256:   digest,
		question: normalizeVisionQuestion(question),
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[visionCacheKey]provider.VisionInspectResult, c.maxEntries)
	}
	if _, exists := c.entries[key]; exists {
		c.entries[key] = res
		return
	}
	if c.maxEntries > 0 && len(c.order) >= c.maxEntries {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
	c.entries[key] = res
	c.order = append(c.order, key)
}

type visionTool struct {
	goToolRoot
	cache *VisionCache
}

func (visionTool) Name() string { return VisionToolName }

func (visionTool) Description() string {
	return "Inspect a local image file using the configured Vision Model and return a concise, accurate visual observation (including visible text/OCR, UI elements, layout, and key details). Only for text-only models when an image attachment path is provided. Requires approval."
}

func (visionTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string", "description": "Local file path to the image to inspect (PNG, JPEG, GIF, or WebP)."},
			"question": {"type": "string", "description": "Optional specific question or inspection focus (e.g. extract exact error text, describe UI state, read table values). Omit for a concise general description and OCR."}
		},
		"required": ["path"]
	}`)
}

func supportedVisionMIME(data []byte) string {
	switch mime := http.DetectContentType(data); mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return mime
	default:
		return ""
	}
}

func (t visionTool) resolveImagePath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("path is required")
	}
	if strings.TrimSpace(t.root) == "" {
		return "", errors.New("workspace root is required")
	}
	return t.imagePath(raw)
}

func (t visionTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	if t.workspace.InspectImage == nil {
		return "", errors.New("vision inspection is not configured in this workspace")
	}
	var req struct {
		Path     string `json:"path"`
		Question string `json:"question"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	resolved, err := t.resolveImagePath(req.Path)
	if err != nil {
		return "", err
	}
	if msg, ok, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{
		Tool:    VisionToolName,
		Path:    resolved,
		Command: strings.TrimSpace(req.Question),
	})); !ok {
		return msg, err
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", fmt.Errorf("open image %q: %w", req.Path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat image %q: %w", req.Path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("image path %q is not a regular file", req.Path)
	}
	if info.Size() == 0 {
		return "", fmt.Errorf("image file %q is empty", req.Path)
	}
	if info.Size() > maxVisionImageBytes {
		return "", fmt.Errorf("image file %q exceeds maximum size of %d MiB", req.Path, maxVisionImageBytes/(1024*1024))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxVisionImageBytes+1))
	if err != nil {
		return "", fmt.Errorf("read image %q: %w", req.Path, err)
	}
	if len(data) == 0 {
		return "", fmt.Errorf("image file %q is empty", req.Path)
	}
	if len(data) > maxVisionImageBytes {
		return "", fmt.Errorf("image file %q exceeds maximum size of %d MiB", req.Path, maxVisionImageBytes/(1024*1024))
	}
	mime := supportedVisionMIME(data)
	if mime == "" {
		return "", fmt.Errorf("unsupported image format %q: expected png, jpeg, gif, or webp", http.DetectContentType(data))
	}

	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	question := strings.TrimSpace(req.Question)

	canCache := true
	modelKey := ""
	if t.workspace.VisionModelKey != nil {
		modelKey = strings.TrimSpace(t.workspace.VisionModelKey())
		if modelKey == "" {
			// Vision Model is currently unconfigured/disabled: never serve a stale cache entry.
			canCache = false
		}
	}

	var res provider.VisionInspectResult
	cached := false
	if canCache && t.cache != nil {
		if hit, ok := t.cache.Get(modelKey, digest, question); ok {
			res = hit
			cached = true
		}
	}
	if !cached {
		dataURI := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
		res, err = t.workspace.InspectImage(ctx, provider.VisionInspectRequest{
			ImageDataURI: dataURI,
			Question:     question,
		})
		if err != nil {
			return "", err
		}
		if canCache && t.cache != nil {
			t.cache.Set(modelKey, digest, question, res)
		}
	}

	out, err := json.Marshal(struct {
		Path        string `json:"path"`
		MediaType   string `json:"mediaType"`
		Bytes       int    `json:"bytes"`
		SHA256      string `json:"sha256"`
		Provider    string `json:"provider,omitempty"`
		Model       string `json:"model,omitempty"`
		Cached      bool   `json:"cached,omitempty"`
		Observation string `json:"observation"`
	}{
		Path:        filepath.ToSlash(resolved),
		MediaType:   mime,
		Bytes:       len(data),
		SHA256:      digest,
		Provider:    res.Provider,
		Model:       res.Model,
		Cached:      cached,
		Observation: res.Observation,
	})
	return string(out), err
}
