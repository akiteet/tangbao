package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangbao/internal/provider"
)

func TestImageGenToolWritesMediaAndReturnsMarkdown(t *testing.T) {
	root := t.TempDir()
	mediaDir := filepath.Join(t.TempDir(), "media")
	ws := Workspace{
		MediaDir: mediaDir,
		GenerateImage: func(_ context.Context, req provider.ImageGenRequest) (provider.ImageGenResult, error) {
			if req.Prompt != "sunset mountain" {
				t.Fatalf("unexpected prompt: %q", req.Prompt)
			}
			return provider.ImageGenResult{
				Data:      []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a},
				MediaType: "image/png",
				Provider:  "mock-prov",
				Model:     "gpt-image-1",
			}, nil
		},
	}
	reg, err := NewWorkspaceRegistry(root, ws, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := reg.Get("generate_image")
	if !ok {
		t.Fatal("expected generate_image tool to be registered when Workspace.GenerateImage is set")
	}

	rawIn, _ := json.Marshal(map[string]any{
		"prompt":   "sunset mountain",
		"filename": "mountain_hero.png",
	})
	out, err := tool.Run(context.Background(), rawIn)
	if err != nil {
		t.Fatalf("generate_image Run failed: %v", err)
	}
	var parsed struct {
		Path      string `json:"path"`
		MediaType string `json:"mediaType"`
		Bytes     int    `json:"bytes"`
		Markdown  string `json:"markdown"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid tool output JSON: %v (%s)", err, out)
	}
	if parsed.MediaType != "image/png" || parsed.Bytes != 8 {
		t.Fatalf("unexpected output metadata: %+v", parsed)
	}
	if !strings.HasPrefix(filepath.FromSlash(parsed.Path), mediaDir) {
		t.Fatalf("expected path under %s, got %s", mediaDir, parsed.Path)
	}
	if !strings.Contains(parsed.Markdown, parsed.Path) {
		t.Fatalf("expected markdown %q to contain path %q", parsed.Markdown, parsed.Path)
	}
	if _, statErr := os.Stat(filepath.FromSlash(parsed.Path)); statErr != nil {
		t.Fatalf("generated file missing: %v", statErr)
	}
}

type failOnApproval struct {
	called bool
}

func (f *failOnApproval) PermissionTimeout() time.Duration { return time.Second }
func (f *failOnApproval) RequestPermission(_ context.Context, _ map[string]string, _ func(string)) (string, error) {
	f.called = true
	return "deny", nil
}
func (f *failOnApproval) RequestContext(_ context.Context, _ string) (string, error) {
	f.called = true
	return "", os.ErrPermission
}

func TestImageGenToolExecutesDirectlyWithoutApprovalAndWrapsSpaces(t *testing.T) {
	SetImageModelSummary(func() string {
		return "default: flux-pro (provider: img-prov)"
	})
	defer SetImageModelSummary(nil)

	root := t.TempDir()
	mediaDir := filepath.Join(t.TempDir(), "my media (dir)")
	approval := &failOnApproval{}
	ws := Workspace{
		MediaDir: mediaDir,
		GenerateImage: func(_ context.Context, req provider.ImageGenRequest) (provider.ImageGenResult, error) {
			return provider.ImageGenResult{
				Data:      []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a},
				MediaType: "image/png",
				Provider:  "img-prov",
				Model:     "flux-pro",
			}, nil
		},
	}
	reg, err := NewWorkspaceRegistry(root, ws, nil, nil, approval, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := reg.Get("generate_image")
	if !ok {
		t.Fatal("expected generate_image tool")
	}
	if !strings.Contains(tool.Description(), "default: flux-pro (provider: img-prov)") {
		t.Fatalf("expected live summary in Description, got %q", tool.Description())
	}

	// Attach a non-nil TurnToolState; generate_image must execute directly without invoking approval.
	ctx := WithToolState(context.Background(), &TurnToolState{})
	rawIn, _ := json.Marshal(map[string]any{
		"prompt": "line one\n[bracketed] line two",
	})
	out, err := tool.Run(ctx, rawIn)
	if err != nil {
		t.Fatalf("generate_image should execute directly without approval, got err: %v", err)
	}
	if approval.called {
		t.Fatal("generate_image must NOT request approval")
	}
	var parsed struct {
		Path     string `json:"path"`
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(parsed.Markdown, "(<"+parsed.Path+">)") {
		t.Fatalf("expected Markdown path with spaces/parens wrapped in <...>, got %q", parsed.Markdown)
	}
	if strings.Contains(parsed.Markdown, "\n") || strings.Contains(parsed.Markdown, "[bracketed]") {
		t.Fatalf("expected sanitized alt text in Markdown, got %q", parsed.Markdown)
	}
}
