package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"tangbao/internal/provider"
)

func writeTestPNG(t *testing.T, dir, name string, w, h int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestVisionToolConfinesPathsAndRequiresApproval(t *testing.T) {
	root := t.TempDir()
	mediaDir := t.TempDir()
	externalDir := t.TempDir()
	extImg := writeTestPNG(t, externalDir, "secret.png", 4, 4)
	mediaImg := writeTestPNG(t, mediaDir, "attachment.png", 4, 4)
	relImg := writeTestPNG(t, root, "diagram.png", 6, 6)

	var seenURI, seenQuestion string
	var inspectCalls atomic.Int32
	ws := Workspace{
		MediaDir: mediaDir,
		InspectImage: func(_ context.Context, req provider.VisionInspectRequest) (provider.VisionInspectResult, error) {
			inspectCalls.Add(1)
			seenURI = req.ImageDataURI
			seenQuestion = req.Question
			return provider.VisionInspectResult{
				Observation: "Build failed with exit code 2",
				Provider:    "vision-p",
				Model:       "gpt-4o",
			}, nil
		},
		VisionModelKey: func() string { return "vision-p\x00gpt-4o" },
	}

	// 1. Missing approval service fails closed.
	regNoApproval, err := NewWorkspaceRegistry(root, ws, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	toolNoApproval, _ := regNoApproval.Get(VisionToolName)
	rawRel, _ := json.Marshal(map[string]any{"path": filepath.Base(relImg)})
	outNoApproval, err := toolNoApproval.Run(context.Background(), rawRel)
	if err != nil || outNoApproval != "operation denied: approval service unavailable" {
		t.Fatalf("expected fail-closed denial without approval service, got out=%q err=%v", outNoApproval, err)
	}
	if inspectCalls.Load() != 0 {
		t.Fatal("InspectImage must not run without approval")
	}

	// 2. With approving service: external path outside root/Roots/MediaDir is rejected by sandbox.
	approveSvc, _ := autoResolve(t, "approve")
	reg, err := NewWorkspaceRegistry(root, ws, nil, nil, approveSvc, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := reg.Get(VisionToolName)
	if !ok {
		t.Fatalf("expected %s tool to be registered", VisionToolName)
	}

	ctx := WithToolState(context.Background(), &TurnToolState{})
	rawExt, _ := json.Marshal(map[string]any{
		"path":     extImg,
		"question": "Read the error message",
	})
	outExt, err := tool.Run(ctx, rawExt)
	if err != nil {
		t.Fatalf("expected recoverable sandbox error, got hard err: %v", err)
	}
	if !strings.Contains(outExt, "Error:") || !strings.Contains(outExt, "project root") {
		t.Fatalf("expected sandbox rejection for external absolute path, got %q", outExt)
	}
	if inspectCalls.Load() != 0 {
		t.Fatal("InspectImage must not run for external path outside sandbox")
	}

	// 3. Configured MediaDir attachment path succeeds when approved.
	rawMedia, _ := json.Marshal(map[string]any{
		"path":     mediaImg,
		"question": "Read the error message",
	})
	out, err := tool.Run(ctx, rawMedia)
	if err != nil {
		t.Fatalf("inspect_image media attachment failed: %v", err)
	}
	if !strings.HasPrefix(seenURI, "data:image/png;base64,") || seenQuestion != "Read the error message" {
		t.Fatalf("unexpected inspect request: uri=%q question=%q", seenURI, seenQuestion)
	}
	var parsed struct {
		Path        string `json:"path"`
		MediaType   string `json:"mediaType"`
		Bytes       int    `json:"bytes"`
		SHA256      string `json:"sha256"`
		Provider    string `json:"provider"`
		Model       string `json:"model"`
		Cached      bool   `json:"cached"`
		Observation string `json:"observation"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("unmarshal tool output: %v (%s)", err, out)
	}
	if parsed.MediaType != "image/png" || parsed.Bytes <= 0 || len(parsed.SHA256) != 64 || parsed.Cached ||
		parsed.Provider != "vision-p" || parsed.Model != "gpt-4o" || parsed.Observation != "Build failed with exit code 2" {
		t.Fatalf("unexpected parsed output: %+v", parsed)
	}

	// 4. Relative path inside workspace root also works when approved.
	outRel, err := tool.Run(ctx, rawRel)
	if err != nil {
		t.Fatalf("inspect_image relative failed: %v", err)
	}
	if !strings.Contains(outRel, "Build failed with exit code 2") {
		t.Fatalf("unexpected relative output: %s", outRel)
	}

	// 5. User rejection blocks InspectImage.
	denySvc, _ := autoResolve(t, "reject")
	regDeny, err := NewWorkspaceRegistry(root, ws, nil, nil, denySvc, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	toolDeny, _ := regDeny.Get(VisionToolName)
	beforeDeny := inspectCalls.Load()
	outDeny, err := toolDeny.Run(ctx, rawRel)
	if err != nil || !strings.Contains(outDeny, "denied") {
		t.Fatalf("expected user denial, got out=%q err=%v", outDeny, err)
	}
	if inspectCalls.Load() != beforeDeny {
		t.Fatal("InspectImage must not run when user denies approval")
	}
}

func TestVisionToolCachingAcrossRetriesRelaysAndModelChanges(t *testing.T) {
	dir := t.TempDir()
	img := writeTestPNG(t, dir, "shot.png", 3, 3)

	sharedCache := NewVisionCache(2)
	var calls atomic.Int32
	currentModel := "p1\x00gpt-4o"

	makeRegistry := func() (*Workspace, func(string, string) (string, error)) {
		ws := Workspace{
			VisionCache:    sharedCache,
			VisionModelKey: func() string { return currentModel },
			InspectImage: func(_ context.Context, req provider.VisionInspectRequest) (provider.VisionInspectResult, error) {
				if currentModel == "" {
					return provider.VisionInspectResult{}, errors.New(provider.VisionModelNotConfiguredMessage)
				}
				n := calls.Add(1)
				return provider.VisionInspectResult{
					Observation: "obs-" + currentModel + "-" + string(rune('0'+n)),
					Model:       currentModel,
				}, nil
			},
		}
		approveSvc, _ := autoResolve(t, "approve")
		reg, err := NewWorkspaceRegistry(dir, ws, nil, nil, approveSvc, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		tool, _ := reg.Get(VisionToolName)
		return &ws, func(path, q string) (string, error) {
			raw, _ := json.Marshal(map[string]any{"path": path, "question": q})
			return tool.Run(context.Background(), raw)
		}
	}

	_, runA := makeRegistry()
	_, runB := makeRegistry()

	// 1. Initial call populates shared cache.
	out1, err := runA(img, "  check   header  ")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || strings.Contains(out1, `"cached":true`) {
		t.Fatalf("first call should miss cache: calls=%d out=%s", calls.Load(), out1)
	}

	// 2. Second member / retry with normalized equivalent question hits shared cache.
	out2, err := runB(img, "check header")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || !strings.Contains(out2, `"cached":true`) {
		t.Fatalf("expected shared cache hit: calls=%d out=%s", calls.Load(), out2)
	}

	// 3. Different question misses cache.
	if _, err := runB(img, "check footer"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("different question should miss cache: calls=%d", calls.Load())
	}

	// 4. Switching Vision Model in Settings bypasses previous model's cache entries.
	currentModel = "p2\x00claude-sonnet-4"
	out3, err := runA(img, "check header")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || !strings.Contains(out3, "claude-sonnet-4") || strings.Contains(out3, `"cached":true`) {
		t.Fatalf("model switch should miss cache: calls=%d out=%s", calls.Load(), out3)
	}

	// 5. Disabling Vision Model never serves stale cache.
	currentModel = ""
	out4, err := runA(img, "check header")
	if err != nil {
		t.Fatalf("recoverable tool wrapper should return tool error string, got err=%v", err)
	}
	if !strings.Contains(out4, "视觉模型") {
		t.Fatalf("expected unconfigured vision error when disabled, got %q", out4)
	}
}

func TestVisionToolRejectsInvalidFiles(t *testing.T) {
	dir := t.TempDir()
	txtFile := filepath.Join(dir, "secret.env")
	if err := os.WriteFile(txtFile, []byte("API_KEY=secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyFile := filepath.Join(dir, "empty.png")
	if err := os.WriteFile(emptyFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	called := false
	approveSvc, _ := autoResolve(t, "approve")
	reg, err := NewWorkspaceRegistry(dir, Workspace{
		InspectImage: func(_ context.Context, _ provider.VisionInspectRequest) (provider.VisionInspectResult, error) {
			called = true
			return provider.VisionInspectResult{Observation: "should not run"}, nil
		},
	}, nil, nil, approveSvc, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := reg.Get(VisionToolName)

	for _, tc := range []struct {
		name string
		path string
		want string
	}{
		{"empty_path", "", "path is required"},
		{"missing_file", filepath.Join(dir, "missing.png"), "open image"},
		{"directory", dir, "not a regular file"},
		{"empty_file", emptyFile, "empty"},
		{"non_image_secret", txtFile, "unsupported image format"},
		{"relative_traversal", "../outside.png", ".."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"path": tc.path})
			out, err := tool.Run(context.Background(), raw)
			if err != nil {
				t.Fatalf("expected recoverable tool output error, got hard err: %v", err)
			}
			if !strings.Contains(out, "Error:") || !strings.Contains(strings.ToLower(out), strings.ToLower(tc.want)) {
				t.Fatalf("got %q, want substring %q", out, tc.want)
			}
		})
	}
	if called {
		t.Fatal("InspectImage must not be called for invalid files")
	}
}
