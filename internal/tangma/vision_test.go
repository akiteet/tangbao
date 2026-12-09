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
	"tangbao/internal/events"
	"tangbao/internal/group"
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

func TestTextOnlyBaoziAutonomouslyCallsInspectImageTool(t *testing.T) {
	dir := t.TempDir()
	imgPath := writeVisionTestPNG(t, dir, "error_dialog.png")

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
	if err := EnsureDefaultBaozi(dir); err != nil {
		t.Fatal(err)
	}

	visionEnabled := true
	var visionCalls atomic.Int32
	visionCache := tools.NewVisionCache(16)
	var finalText string
	var sawToolFinished bool

	svc := NewService(Deps{
		Memory:   mem,
		Index:    db,
		StateDir: dir,
		Emit: func(_ string, ev events.Event) {
			switch p := ev.Payload.(type) {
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
				return tools.NewWorkspaceRegistry(root, ws, nil, nil, nil, nil, nil, nil)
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

	tabID, err := MainTabID(DefaultBaoziSlug)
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

func TestHeterogeneousGroupRelaysVisionAndTextOnlyMembers(t *testing.T) {
	dir := t.TempDir()
	imgPath := writeVisionTestPNG(t, dir, "ui_bug.png")

	var mu sync.Mutex
	seenByModel := map[string][]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		seenByModel[req.Model] = append(seenByModel[req.Model], string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if req.Model == "text-model" {
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"我先初步分析，请 @vision-helper 复核截图细节\"}\n\n"+
				"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"原生视觉已复核截图\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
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

	for _, bz := range []struct {
		slug, name, model string
	}{
		{"text-admin", "纯文主理", "text-model"},
		{"vision-helper", "视觉搭档", "vision-model"},
	} {
		bDir := filepath.Join(dir, "baozis", bz.slug)
		if err := os.MkdirAll(bDir, 0o700); err != nil {
			t.Fatal(err)
		}
		persona := fmt.Sprintf("---\nname: %s\nprovider: p1\nmodel: %s\nworkspace_roots:\n  - %q\n---\n你是%s。\n", bz.name, bz.model, dir, bz.name)
		if err := os.WriteFile(filepath.Join(bDir, "persona.md"), []byte(persona), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	visionEnabled := true
	svc := NewService(Deps{
		Memory:   mem,
		Index:    db,
		StateDir: dir,
		Start: StartDeps{
			StateDir:          dir,
			SettingsAvailable: true,
			ResolveModel: func(pid, model string) (string, string, error) {
				if pid == "" {
					pid = "p1"
				}
				return pid, model, nil
			},
			Provider: func(string) (ProviderConfig, error) {
				return ProviderConfig{Kind: "responses", BaseURL: server.URL, APIKey: "sk-test", Model: "text-model"}, nil
			},
			ImageSupport: func(_ string, model string) bool {
				return model == "vision-model"
			},
			VisionAvailable:     func() bool { return visionEnabled },
			ProjectInstructions: func(string) (string, error) { return "", nil },
			GlobalInstructions:  func() (string, error) { return "", nil },
			Resources:           func(string) (any, error) { return nil, nil },
			Tools:               func(string) (*agent.Registry, error) { return &agent.Registry{}, nil },
			ComposePrompt:       func(_, _ string, _ []string, _ any) string { return "sys" },
			NewProvider: func(cfg ProviderConfig, prompt string) agent.Provider {
				return &Provider{
					Kind: cfg.Kind, BaseURL: cfg.BaseURL, ApiKey: cfg.APIKey, Model: cfg.Model,
					SystemPrompt: prompt, HttpTransport: func() http.RoundTripper { return server.Client().Transport },
				}
			},
		},
	})

	names := func() map[group.BaoziID]string {
		return map[group.BaoziID]string{
			"text-admin":    "纯文主理",
			"vision-helper": "视觉搭档",
		}
	}
	store := group.NewStore(dir)
	if err := store.Create(group.Group{
		ID:      "hetero",
		Name:    "异构群",
		AdminID: "text-admin",
		Members: []group.BaoziID{"text-admin", "vision-helper"},
	}); err != nil {
		t.Fatal(err)
	}
	runner := group.TurnRunnerFunc(func(ctx context.Context, req group.TurnRequest, _ func(string)) (group.TurnResult, error) {
		prompt := group.BuildTrailingUserPrompt(req.Group, req.TargetBaozi, names(), req.TriggerMessage, req.RecentMessages, req.Summary)
		input := req.Input
		input.Content = prompt
		var text strings.Builder
		err := svc.RunGroupMemberInput(ctx, req.Group.ID, req.TargetBaozi, input, func(ev events.Event) {
			if d, ok := ev.Payload.(events.TextDelta); ok {
				text.WriteString(d.Text)
			}
		})
		return group.TurnResult{Content: text.String(), StopReason: "stop"}, err
	})
	groupSvc := group.NewService(store, runner, svc.StopGroupMember, names, group.DefaultConfig())

	// Depth 1: text-admin (no raw Images, gets attachment path + inspect_image hint)
	// Depth 2: @vision-helper (hydrates native input_image from carried attachment!)
	produced, err := groupSvc.SendInput(ctx, "hetero", agent.Message{
		Content:     "帮我排查这张截图",
		Attachments: []agent.Attachment{{Path: imgPath, SHA256: "abc", MediaType: "image/png"}},
	}, nil, nil)
	if err != nil {
		t.Fatalf("heterogeneous group SendInput failed: %v", err)
	}
	if len(produced) != 3 {
		t.Fatalf("expected user + text-admin + vision-helper messages, got %d", len(produced))
	}

	mu.Lock()
	textReqs := append([]string(nil), seenByModel["text-model"]...)
	visionReqs := append([]string(nil), seenByModel["vision-model"]...)
	mu.Unlock()
	if len(textReqs) != 1 || len(visionReqs) != 1 {
		t.Fatalf("expected 1 request per member, got text=%d vision=%d", len(textReqs), len(visionReqs))
	}
	if strings.Contains(textReqs[0], "input_image") {
		t.Fatalf("text-only admin should not receive raw input_image: %s", textReqs[0])
	}
	if !strings.Contains(textReqs[0], "ui_bug.png") || !strings.Contains(textReqs[0], "inspect_image") {
		t.Fatalf("text-only admin missing image attachment path or inspect_image guidance: %s", textReqs[0])
	}
	if !strings.Contains(visionReqs[0], "input_image") {
		t.Fatalf("vision-capable depth>1 member did not hydrate native input_image: %s", visionReqs[0])
	}
	if strings.Contains(visionReqs[0], "inspect_image") {
		t.Fatalf("vision-capable group member must never see inspect_image in tools or prompt: %s", visionReqs[0])
	}

	// Verify depth>1 relay to text-only member ALSO succeeds when Vision Model is NOT configured
	// (after vision-capable admin already saw the image natively at depth 1).
	visionEnabled = false
	if err := svc.RunGroupMemberInput(ctx, "hetero", "text-admin", agent.Message{
		Content:     "[群组协作上下文]\n视觉搭档已描述图片，请给建议",
		Attachments: []agent.Attachment{{Path: imgPath, SHA256: "abc", MediaType: "image/png"}},
		Relay:       true,
	}, nil); err != nil {
		t.Fatalf("depth>1 relay to text-only member should not fail when vision model is unconfigured: %v", err)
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
	if err := EnsureDefaultBaozi(dir); err != nil {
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
				BaoziResources:      func(_, _ string, _ []string) (any, error) { return nil, nil },
				WorkspaceTools: func(root string, ws tools.Workspace) (*agent.Registry, error) {
					ws.InspectImage = func(_ context.Context, _ provider.VisionInspectRequest) (provider.VisionInspectResult, error) {
						return provider.VisionInspectResult{Observation: "obs"}, nil
					}
					return tools.NewWorkspaceRegistry(root, ws, nil, nil, nil, nil, nil, nil)
				},
				ComposePrompt: func(_, _ string, names []string, _ any) string {
					return "tools:" + strings.Join(names, ",")
				},
				ComposeBaoziPrompt: func(_, _, _, _ string, names []string, _ any) string {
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

	tabID, err := MainTabID(DefaultBaoziSlug)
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
