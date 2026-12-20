package tangma

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"tangbao/agent"
	"tangbao/internal/approval"
	"tangbao/internal/events"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/provider"
	"tangbao/internal/tools"
)

func writeVisionTestPNG(t *testing.T, dir, name string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTextOnlyCompanionAutonomouslyCallsInspectImageTool(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(mediaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	imgPath := writeVisionTestPNG(t, mediaDir, "error_dialog.png")

	var mu sync.Mutex
	var llmRequests []string
	var round atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		llmRequests = append(llmRequests, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if round.Add(1) == 1 {
			// Round 1: text-only model sees image attachment path and autonomously calls inspect_image.
			argsJSON, _ := json.Marshal(map[string]any{
				"path":     imgPath,
				"question": "提取弹窗中的报错信息",
			})
			argsEscaped, _ := json.Marshal(string(argsJSON))
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_vis_1\",\"type\":\"function\",\"function\":{\"name\":\"inspect_image\",\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", argsEscaped)
			return
		}
		// Round 2: model receives tool result and answers user.
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"截图显示报错为：ECONNREFUSED 127.0.0.1:5432\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	ctx := context.Background()
	db, err := indexdb.Open(ctx, filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem, err := memory.Open(dir, db, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()
	if err := EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}

	visionEnabled := true
	var visionCalls atomic.Int32
	visionCache := tools.NewVisionCache(16)
	approveSvc := &approval.Service{}
	var finalText string
	var sawToolFinished bool

	svc := NewService(Deps{
		Memory:   mem,
		Index:    db,
		StateDir: dir,
		Emit: func(_ string, ev events.Event) {
			switch p := ev.Payload.(type) {
			case events.ApprovalRequested:
				go func(id string) { _ = approveSvc.Resolve(id, "allow_once") }(p.ApprovalID)
			case events.TextDelta:
				finalText += p.Text
			case events.ToolFinished:
				if p.ToolName == tools.VisionToolName && p.Status == events.ToolStatusSuccess {
					sawToolFinished = true
				}
			}
		},
		Start: StartDeps{
			StateDir:          dir,
			SettingsAvailable: true,
			RestoreProvider:   func() string { return "text-prov" },
			Provider: func(string) (ProviderConfig, error) {
				return ProviderConfig{Kind: "chat-completions", BaseURL: server.URL + "/v1", APIKey: "sk-text", Model: "deepseek-reasoner"}, nil
			},
			ImageSupport:    func(string, string) bool { return false },
			VisionAvailable: func() bool { return visionEnabled },
			ProjectInstructions: func(string) (string, error) {
				return "", nil
			},
			GlobalInstructions: func() (string, error) { return "", nil },
			Resources:          func(string) (any, error) { return nil, nil },
			WorkspaceTools: func(root string, ws tools.Workspace) (*agent.Registry, error) {
				ws.MediaDir = mediaDir
				ws.VisionCache = visionCache
				ws.VisionModelKey = func() string {
					if !visionEnabled {
						return ""
					}
					return "vis-prov\x00gpt-4o"
				}
				ws.InspectImage = func(_ context.Context, req provider.VisionInspectRequest) (provider.VisionInspectResult, error) {
					visionCalls.Add(1)
					if !strings.HasPrefix(req.ImageDataURI, "data:image/png;base64,") {
						t.Errorf("unexpected ImageDataURI: %q", req.ImageDataURI)
					}
					return provider.VisionInspectResult{
						Observation: "弹窗标题：数据库连接失败；正文：ECONNREFUSED 127.0.0.1:5432",
						Provider:    "vis-prov",
						Model:       "gpt-4o",
					}, nil
				}
				return tools.NewWorkspaceRegistry(root, ws, nil, nil, approveSvc, nil, nil, nil)
			},
			ComposePrompt: func(_, _ string, _ []string, _ any) string { return "sys" },
			NewProvider: func(cfg ProviderConfig, prompt string) agent.Provider {
				return &Provider{
					Kind: cfg.Kind, BaseURL: cfg.BaseURL, ApiKey: cfg.APIKey, Model: cfg.Model,
					SystemPrompt: prompt, HttpTransport: func() http.RoundTripper { return server.Client().Transport },
				}
			},
		},
	})

	tabID, err := MainTabID(DefaultCompanionSlug)
	if err != nil {
		t.Fatal(err)
	}
	started, err := svc.Start(tabID, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Register(tabID, started); err != nil {
		t.Fatal(err)
	}
	defer svc.Close(tabID)

	// Send with raw Images AND Attachment metadata to verify tangma strips raw Images for text-only provider.
	input := agent.Message{
		Content:     "这个报错怎么修？",
		Images:      []string{"data:image/png;base64,iVBORw0KGgo="},
		Attachments: []agent.Attachment{{Path: imgPath, SHA256: "abc", MediaType: "image/png"}},
	}
	if err := svc.SendMessage(tabID, input, svc.Deps); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	if visionCalls.Load() != 1 {
		t.Fatalf("visionCalls = %d, want 1", visionCalls.Load())
	}
	if !sawToolFinished {
		t.Fatal("expected inspect_image ToolFinished event")
	}
	if !strings.Contains(finalText, "ECONNREFUSED 127.0.0.1:5432") {
		t.Fatalf("unexpected final reply: %q", finalText)
	}
	mu.Lock()
	reqs := append([]string(nil), llmRequests...)
	mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 LLM rounds, got %d", len(reqs))
	}
	if strings.Contains(reqs[0], "image_url") || strings.Contains(reqs[0], "data:image/png;base64") {
		t.Fatalf("text-only provider unexpectedly received raw image payload: %s", reqs[0])
	}
	if !strings.Contains(reqs[0], "inspect_image") || !strings.Contains(reqs[0], "error_dialog.png") {
		t.Fatalf("text-only provider missing inspect_image hint or attachment path: %s", reqs[0])
	}
	if !strings.Contains(reqs[1], "ECONNREFUSED 127.0.0.1:5432") {
		t.Fatalf("round 2 missing tool observation: %s", reqs[1])
	}

	// Disabling Vision Model dynamically causes subsequent image sends to fail with actionable Settings hint.
	visionEnabled = false
	err = svc.SendMessage(tabID, agent.Message{
		Content:     "再看这张图",
		Attachments: []agent.Attachment{{Path: imgPath, SHA256: "abc", MediaType: "image/png"}},
	}, svc.Deps)
	if err == nil || !strings.Contains(err.Error(), "设置 → 模型与供应商 → 视觉模型") {
		t.Fatalf("expected actionable vision settings error when disabled, got %v", err)
	}
}

func TestNativeVisionReloadedHistoryAndModelSwitchInspectImageGating(t *testing.T) {
	dir := t.TempDir()
	oldImg := writeVisionTestPNG(t, dir, "old_session_img.png")
	newImg := writeVisionTestPNG(t, dir, "new_turn_img.png")

	var mu sync.Mutex
	var llmRequests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		llmRequests = append(llmRequests, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"收到图片\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	ctx := context.Background()
	db, err := indexdb.Open(ctx, filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem, err := memory.Open(dir, db, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()
	if err := EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}

	makeService := func() *Service {
		return NewService(Deps{
			Memory:   mem,
			Index:    db,
			StateDir: dir,
			Start: StartDeps{
				StateDir:          dir,
				SettingsAvailable: true,
				RestoreProvider:   func() string { return "p1" },
				Provider: func(string) (ProviderConfig, error) {
					return ProviderConfig{Kind: "chat-completions", BaseURL: server.URL + "/v1", APIKey: "sk-test", Model: "vision-model"}, nil
				},
				ImageSupport: func(_ string, model string) bool {
					return model == "vision-model"
				},
				VisionAvailable:     func() bool { return true },
				ProjectInstructions: func(string) (string, error) { return "", nil },
				GlobalInstructions:  func() (string, error) { return "", nil },
				Resources:           func(string) (any, error) { return nil, nil },
				CompanionResources:      func(_, _ string, _ []string) (any, error) { return nil, nil },
				WorkspaceTools: func(root string, ws tools.Workspace) (*agent.Registry, error) {
					ws.InspectImage = func(_ context.Context, _ provider.VisionInspectRequest) (provider.VisionInspectResult, error) {
						return provider.VisionInspectResult{Observation: "obs"}, nil
					}
					return tools.NewWorkspaceRegistry(root, ws, nil, nil, nil, nil, nil, nil)
				},
				ComposePrompt: func(_, _ string, names []string, _ any) string {
					return "tools:" + strings.Join(names, ",")
				},
				ComposeCompanionPrompt: func(_, _, _, _ string, names []string, _ any) string {
					return "tools:" + strings.Join(names, ",")
				},
				NewProvider: func(cfg ProviderConfig, prompt string) agent.Provider {
					return &Provider{
						Kind: cfg.Kind, BaseURL: cfg.BaseURL, ApiKey: cfg.APIKey, Model: cfg.Model,
						SystemPrompt: prompt, HttpTransport: func() http.RoundTripper { return server.Client().Transport },
					}
				},
			},
		})
	}

	tabID, err := MainTabID(DefaultCompanionSlug)
	if err != nil {
		t.Fatal(err)
	}

	// Session 1: native-vision model sends oldImg (persisted to journal with Images stripped).
	svc1 := makeService()
	started1, err := svc1.Start(tabID, "", "p1", "vision-model")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(started1.Prompt, tools.VisionToolName) {
		t.Fatalf("native-vision initial prompt must not list inspect_image: %q", started1.Prompt)
	}
	if err := svc1.Register(tabID, started1); err != nil {
		t.Fatal(err)
	}
	if err := svc1.SendMessage(tabID, agent.Message{
		Content:     "第一张图",
		Attachments: []agent.Attachment{{Path: oldImg, SHA256: "old", MediaType: "image/png"}},
	}, svc1.Deps); err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}
	svc1.Close(tabID)

	// Session 2: reload journal on native-vision model and send newImg.
	svc2 := makeService()
	started2, err := svc2.Start(tabID, "", "p1", "vision-model")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc2.Register(tabID, started2); err != nil {
		t.Fatal(err)
	}
	defer svc2.Close(tabID)

	if err := svc2.SendMessage(tabID, agent.Message{
		Content:     "第二张图",
		Attachments: []agent.Attachment{{Path: newImg, SHA256: "new", MediaType: "image/png"}},
	}, svc2.Deps); err != nil {
		t.Fatalf("turn 2 failed: %v", err)
	}

	mu.Lock()
	req2 := llmRequests[len(llmRequests)-1]
	mu.Unlock()
	if strings.Contains(req2, "inspect_image") {
		t.Fatalf("native-vision reloaded turn must never expose or mention inspect_image: %s", req2)
	}
	if strings.Contains(req2, "仅支持文本输入") || strings.Contains(req2, "old_session_img.png") {
		t.Fatalf("native-vision reloaded turn leaked text-only hint for old image: %s", req2)
	}
	if !strings.Contains(req2, "data:image/png;base64,") {
		t.Fatalf("native-vision turn 2 should send new image natively: %s", req2)
	}

	// Switch running session from native-vision -> text-only model via SetModel.
	if err := svc2.SetModel(tabID, "p1", "text-only-model", &Provider{
		Kind: "chat-completions", BaseURL: server.URL + "/v1", ApiKey: "sk-test", Model: "text-only-model",
		HttpTransport: func() http.RoundTripper { return server.Client().Transport },
	}, 128000); err != nil {
		t.Fatalf("SetModel to text-only failed: %v", err)
	}
	if err := svc2.SendMessage(tabID, agent.Message{
		Content:     "纯文模型看新图",
		Attachments: []agent.Attachment{{Path: newImg, SHA256: "new", MediaType: "image/png"}},
	}, svc2.Deps); err != nil {
		t.Fatalf("turn 3 (text-only) failed: %v", err)
	}
	mu.Lock()
	req3 := llmRequests[len(llmRequests)-1]
	mu.Unlock()
	if !strings.Contains(req3, `"name":"inspect_image"`) {
		t.Fatalf("switched text-only model should expose inspect_image tool spec: %s", req3)
	}
	if !strings.Contains(req3, "new_turn_img.png") {
		t.Fatalf("switched text-only model should include current-turn image path: %s", req3)
	}
	if strings.Contains(req3, "old_session_img.png") {
		t.Fatalf("switched text-only model must not prompt re-inspecting old session image: %s", req3)
	}

	// Switch back to native-vision model: inspect_image must disappear cleanly again.
	if err := svc2.SetModel(tabID, "p1", "vision-model", &Provider{
		Kind: "chat-completions", BaseURL: server.URL + "/v1", ApiKey: "sk-test", Model: "vision-model",
		HttpTransport: func() http.RoundTripper { return server.Client().Transport },
	}, 128000); err != nil {
		t.Fatalf("SetModel back to vision failed: %v", err)
	}
	if err := svc2.SendMessage(tabID, agent.Message{Content: "切回原生视觉后问候"}, svc2.Deps); err != nil {
		t.Fatalf("turn 4 (back to vision) failed: %v", err)
	}
	mu.Lock()
	req4 := llmRequests[len(llmRequests)-1]
	mu.Unlock()
	if strings.Contains(req4, "inspect_image") {
		t.Fatalf("switching back to native-vision left stale inspect_image in tools/prompt: %s", req4)
	}
}
