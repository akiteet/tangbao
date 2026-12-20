package tangma

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangbao/agent"
	"tangbao/internal/events"
)

type blockingAsideProvider struct {
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (p *blockingAsideProvider) AsideCapable() bool { return true }

func (p *blockingAsideProvider) Complete(ctx context.Context, msgs []agent.Message, tools []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	n := p.calls.Add(1)
	if n == 1 && len(tools) >= 0 && len(msgs) == 1 && msgs[0].Content == "deep task" {
		select {
		case p.entered <- struct{}{}:
		default:
		}
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "deep done"})
		return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
	}
	last := msgs[len(msgs)-1].Content
	if strings.Contains(last, "改用蓝色") {
		_ = emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"STEER_INJECT","reply":""}`})
		return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
	}
	_ = emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"ANSWER_READONLY","reply":"听到了，我正在后台绘制中。"}`})
	return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
}

func TestAsideParallelAnswerDoesNotInterruptDeepAndSteerIsSilent(t *testing.T) {
	prov := &blockingAsideProvider{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{
		StateDir: t.TempDir(),
		Emit:     func(_ string, ev events.Event) { evCh <- ev },
	})
	tabID := "companion:demo:main"
	if err := svc.Register(tabID, StartedSession{
		Agent: &agent.Session{Provider: prov, Tools: &agent.Registry{}},
		companion: "demo",
		chat:  "main",
	}); err != nil {
		t.Fatal(err)
	}

	deepDone := make(chan error, 1)
	go func() {
		deepDone <- svc.Send(tabID, "deep task", nil, svc.Deps)
	}()
	select {
	case <-prov.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("deep run did not start")
	}
	defer func() {
		select {
		case <-prov.release:
		default:
			close(prov.release)
		}
		<-deepDone
	}()

	if !svc.SupportsAside(tabID) {
		t.Fatal("expected SupportsAside=true")
	}
	// 1. Read-only status question answers on LaneReflex BEFORE deep finishes.
	if err := svc.DispatchAside(tabID, "查到哪了？听到了吗", nil, svc.Deps.Emit); err != nil {
		t.Fatalf("DispatchAside direct: %v", err)
	}

	deadline := time.After(3 * time.Second)
	var directReply strings.Builder
	gotDirectFinish := false
	for !gotDirectFinish {
		select {
		case ev := <-evCh:
			if ev.Lane != events.LaneReflex {
				continue
			}
			switch p := ev.Payload.(type) {
			case events.TextDelta:
				directReply.WriteString(p.Text)
			case events.RunFinished:
				if strings.HasPrefix(ev.RunID, "aside-") {
					gotDirectFinish = true
				}
			case events.RunSteered:
				t.Fatalf("read-only question should not steer deep run: %+v", p)
			}
		case <-deadline:
			t.Fatal("timed out waiting for parallel read-only answer")
		}
	}
	if !strings.Contains(directReply.String(), "听到了") {
		t.Fatalf("unexpected read-only reply=%q", directReply.String())
	}

	// 2. Normal supplement is SILENT (no Reflex ack bubble) and triggers SteerInject at safe point.
	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "改用蓝色", MsgID: "m-blue"}, svc.Deps.Emit); err != nil {
		t.Fatalf("DispatchAside steer: %v", err)
	}
	// Wait for triage to admit the steer before releasing deep.
	state, _ := svc.session(tabID)
	_ = state.waitForTriage(context.Background())

	close(prov.release)
	gotSteered := false
	for !gotSteered {
		select {
		case ev := <-evCh:
			if ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-") && ev.ReplyToMsgID == "m-blue" {
				if td, ok := ev.Payload.(events.TextDelta); ok {
					t.Fatalf("silent STEER_INJECT must not emit Reflex ack text delta: %q", td.Text)
				}
			}
			if rs, ok := ev.Payload.(events.RunSteered); ok && rs.Text == "改用蓝色" && rs.MessageID == "m-blue" {
				gotSteered = true
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for RunSteered on safe point")
		}
	}
}

func TestAsidePreservesSystemPromptCacheKeyAndFrozenMemory(t *testing.T) {
	deepEntered := make(chan struct{}, 1)
	deepRelease := make(chan struct{})
	var releaseDeep sync.Once
	followupEntered, followupRelease := make(chan struct{}), make(chan struct{})
	var releaseFollowup sync.Once
	var mu sync.Mutex
	var bodies []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		n := len(bodies)
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 0 {
			select {
			case deepEntered <- struct{}{}:
			default:
			}
			<-deepRelease
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"deep ok\"}\n\n"+
				"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
			return
		}
		if n == 2 {
			close(followupEntered)
			<-followupRelease
		}
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"aside ok\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
	}))
	defer server.Close()

	const basePrompt = "STATIC_BASE_SYSTEM_PROMPT"
	prov := &Provider{
		Kind:          "responses",
		BaseURL:       server.URL,
		ApiKey:        "k",
		Model:         "m",
		SystemPrompt:  basePrompt,
		CacheKey:      "stable-cache-key-123",
		MaxOutput:     4096,
		HttpTransport: func() http.RoundTripper { return http.DefaultTransport },
	}
	evCh := make(chan events.Event, 32)
	svc := NewService(Deps{
		StateDir: t.TempDir(),
		Emit:     func(_ string, ev events.Event) { evCh <- ev },
	})
	tabID := "companion:demo:main"
	sess := &agent.Session{
		Provider:     prov,
		Tools:        &agent.Registry{},
		FrozenMemory: "Persona\nfrozen-memory-block",
		Messages: []agent.Message{
			{Role: "user", Content: "prior turn evidence"},
			{Role: "assistant", Content: "prior turn response"},
		},
		PinnedFacts: []string{"pinned topic evidence"},
	}
	if err := svc.Register(tabID, StartedSession{
		Prompt: basePrompt,
		Agent:  sess,
		companion:  "demo",
		chat:   "main",
	}); err != nil {
		t.Fatal(err)
	}

	deepDone := make(chan error, 1)
	go func() {
		deepDone <- svc.Send(tabID, "main goal", nil, svc.Deps)
	}()
	select {
	case <-deepEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("deep run did not start")
	}
	defer func() {
		releaseDeep.Do(func() { close(deepRelease) })
		releaseFollowup.Do(func() { close(followupRelease) })
		if err := <-deepDone; err != nil {
			t.Error(err)
		}
		if len(sess.Messages) < 2 || sess.Messages[len(sess.Messages)-2].Content != "/btw follow-up" {
			t.Errorf("accepted aside was lost at the deep completion boundary")
		}
	}()

	state, err := svc.session(tabID)
	if err != nil {
		t.Fatal(err)
	}
	state.mu.Lock()
	state.live.ToolName = "volatile_tool_name"
	state.live.AssistantText = "volatile partial output"
	state.mu.Unlock()

	if err := svc.DispatchAside(tabID, "/btw what is status?", nil, svc.Deps.Emit); err != nil {
		t.Fatalf("DispatchAside: %v", err)
	}

	deadline := time.After(3 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-evCh:
			if ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-") {
				if _, ok := ev.Payload.(events.RunFinished); ok {
					done = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for aside completion")
		}
	}

	if err := svc.DispatchAside(tabID, "/btw follow-up", nil, svc.Deps.Emit); err != nil {
		t.Fatal(err)
	}
	select {
	case <-followupEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("follow-up did not start")
	}
	releaseDeep.Do(func() { close(deepRelease) })
	deadlineClose := time.Now().Add(3 * time.Second)
	for {
		state.mu.Lock()
		closing := state.asideClosing
		state.mu.Unlock()
		if closing {
			break
		}
		if time.Now().After(deadlineClose) {
			t.Fatal("Deep did not wait for accepted side reply")
		}
		time.Sleep(time.Millisecond)
	}
	releaseFollowup.Do(func() { close(followupRelease) })

	for done := false; !done; {
		select {
		case ev := <-evCh:
			if _, ok := ev.Payload.(events.RunFinished); ok && ev.Lane == events.LaneReflex {
				done = true
			}
		case <-time.After(3 * time.Second):
			t.Fatal("follow-up did not finish")
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 3 {
		t.Fatalf("expected 3 provider requests, got %d", len(bodies))
	}
	for _, want := range []string{"prior turn evidence", "prior turn response", "pinned topic evidence"} {
		if !strings.Contains(bodies[1], want) {
			t.Errorf("first aside lost %q", want)
		}
	}
	for _, want := range []string{"what is status?", "aside ok", "follow-up"} {
		if !strings.Contains(bodies[2], want) {
			t.Errorf("second aside lost %q", want)
		}
	}
	var deepReq, asideReq struct {
		Instructions   string `json:"instructions"`
		PromptCacheKey string `json:"prompt_cache_key"`
		Input          []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &deepReq); err != nil {
		t.Fatalf("unmarshal deep body: %v", err)
	}
	if err := json.Unmarshal([]byte(bodies[1]), &asideReq); err != nil {
		t.Fatalf("unmarshal aside body: %v", err)
	}
	wantInstructions := basePrompt + "\n\nPersona\nfrozen-memory-block\n\nPinned Facts:\n- pinned topic evidence"
	if deepReq.Instructions != wantInstructions {
		t.Fatalf("deep instructions = %q, want %q", deepReq.Instructions, wantInstructions)
	}
	if asideReq.Instructions != deepReq.Instructions {
		t.Fatalf("aside instructions != deep instructions!\naside: %q\ndeep:  %q", asideReq.Instructions, deepReq.Instructions)
	}
	for _, volatile := range []string{"volatile_tool_name", "volatile partial output", "what is status?"} {
		if strings.Contains(asideReq.Instructions, volatile) {
			t.Fatalf("aside instructions leaked volatile content %q: %q", volatile, asideReq.Instructions)
		}
	}
	if asideReq.PromptCacheKey != "stable-cache-key-123" || asideReq.PromptCacheKey != deepReq.PromptCacheKey {
		t.Fatalf("aside prompt_cache_key = %q, deep = %q, want %q", asideReq.PromptCacheKey, deepReq.PromptCacheKey, "stable-cache-key-123")
	}
	lastJSON, _ := json.Marshal(asideReq.Input[len(asideReq.Input)-1])
	lastStr := string(lastJSON)
	for _, want := range []string{"main goal", "volatile_tool_name", "volatile partial output", "what is status?"} {
		if !strings.Contains(lastStr, want) {
			t.Fatalf("trailing user message missing %q: %s", want, lastStr)
		}
	}
}

func TestStructuredFiveWayTriageParserAndSafeFallback(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		question   string
		wantAction triageAction
		wantReply  string
	}{
		{
			name:       "json_readonly",
			raw:        `{"action":"ANSWER_READONLY","reply":"正在读取客户端周报数据。"}`,
			question:   "查到哪了？",
			wantAction: triageAnswerReadOnly,
			wantReply:  "正在读取客户端周报数据。",
		},
		{
			name:       "json_inject_fenced",
			raw:        "```json\n{\"action\":\"STEER_INJECT\",\"reply\":\"\"}\n```",
			question:   "只写客户端",
			wantAction: triageSteerInject,
		},
		{
			name:       "json_pivot",
			raw:        `{"action":"STEER_PIVOT","reply":""}`,
			question:   "改画蜘蛛侠大战钢铁侠",
			wantAction: triageSteerPivot,
		},
		{
			name:       "json_followup",
			raw:        `{"action":"STEER_FOLLOWUP","reply":""}`,
			question:   "做完再整理测试记录",
			wantAction: triageSteerFollowup,
		},
		{
			name:       "json_stop_all",
			raw:        `{"action":"STOP_ALL","reply":"已停下。"}`,
			question:   "全部停下",
			wantAction: triageStopAll,
			wantReply:  "已停下。",
		},
		{
			name:       "unstructured_quoted_stop_keyword_falls_back_to_inject",
			raw:        "无法解析的非结构化输出",
			question:   "文档里删掉‘停止服务’这四个字",
			wantAction: triageSteerInject,
		},
		{
			name:       "unstructured_standalone_stop_falls_back_to_stop_all",
			raw:        "",
			question:   "全部停下！",
			wantAction: triageStopAll,
		},
		{
			name:       "unstructured_partial_prohibition_falls_back_to_inject",
			raw:        "",
			question:   "先别发，我要看一眼",
			wantAction: triageSteerInject,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseTriageResponse(tc.raw, tc.question)
			if got.Action != tc.wantAction {
				t.Fatalf("action = %q, want %q", got.Action, tc.wantAction)
			}
			if tc.wantReply != "" && got.Reply != tc.wantReply {
				t.Fatalf("reply = %q, want %q", got.Reply, tc.wantReply)
			}
		})
	}
}

type pivotAsideProvider struct {
	mu        sync.Mutex
	deepCalls [][]agent.Message
	asideFn   func(context.Context, []agent.Message, func(agent.Frame) error) error
}

func (p *pivotAsideProvider) AsideCapable() bool { return true }

func isAsideCall(msgs []agent.Message) bool {
	return len(msgs) > 0 && strings.Contains(msgs[len(msgs)-1].Content, "[并行旁路")
}

func (p *pivotAsideProvider) Complete(ctx context.Context, msgs []agent.Message, specs []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	if isAsideCall(msgs) {
		if p.asideFn != nil {
			if err := p.asideFn(ctx, msgs, emit); err != nil {
				return nil, err
			}
		}
		return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
	}
	p.mu.Lock()
	idx := len(p.deepCalls)
	p.deepCalls = append(p.deepCalls, append([]agent.Message(nil), msgs...))
	p.mu.Unlock()

	if idx == 0 {
		return []agent.ToolCall{{ID: "call-slow", Name: "slow", Input: json.RawMessage(`{}`)}}, nil
	}
	_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "pivoted final"})
	return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
}

func TestAsidePivotPreemptsDeepSilentlyAndPopulatesMessageID(t *testing.T) {
	inTool := make(chan struct{})
	reg := &agent.Registry{}
	if err := reg.Register(scriptedTool{
		name: "slow",
		run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			close(inTool)
			<-ctx.Done()
			return "", ctx.Err()
		},
	}); err != nil {
		t.Fatal(err)
	}

	prov := &pivotAsideProvider{
		asideFn: func(_ context.Context, _ []agent.Message, emit func(agent.Frame) error) error {
			return emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"STEER_PIVOT","reply":""}`})
		},
	}

	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{
		StateDir: t.TempDir(),
		Emit:     func(_ string, ev events.Event) { evCh <- ev },
	})
	tabID := "companion:demo:main"
	if err := svc.Register(tabID, StartedSession{
		Agent: &agent.Session{Provider: prov, Tools: reg},
		companion: "demo",
		chat:  "main",
	}); err != nil {
		t.Fatal(err)
	}

	deepDone := make(chan error, 1)
	go func() {
		deepDone <- svc.Send(tabID, "old slow task", nil, svc.Deps)
	}()
	select {
	case <-inTool:
	case err := <-deepDone:
		t.Fatalf("deep exited before slow tool started: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("slow tool did not start")
	}

	if err := svc.DispatchAsideMessage(tabID, agent.Message{
		Content: "换个方向，改做方案B",
		MsgID:   "msg-pivot-42",
	}, svc.Deps.Emit); err != nil {
		t.Fatalf("DispatchAsideMessage: %v", err)
	}

	select {
	case err := <-deepDone:
		if err != nil {
			t.Fatalf("deep run failed after pivot: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deep run was not preempted by STEER_PIVOT")
	}

	var sawPivotSteered, sawDeepCompleted bool
	for drain := true; drain; {
		select {
		case ev := <-evCh:
			switch p := ev.Payload.(type) {
			case events.TextDelta:
				if ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-") {
					t.Fatalf("STEER_PIVOT must be silent (no Reflex ack bubble), got %q", p.Text)
				}
			case events.RunSteered:
				if p.Mode == events.SteerPivot && p.Text == "换个方向，改做方案B" && p.MessageID == "msg-pivot-42" {
					sawPivotSteered = true
				}
			case events.RunFinished:
				if ev.Lane == events.LaneDeep && p.Status == events.RunStatusCompleted {
					sawDeepCompleted = true
				}
			}
		default:
			drain = false
		}
	}
	if !sawPivotSteered || !sawDeepCompleted {
		t.Fatalf("sawPivotSteered=%v sawDeepCompleted=%v", sawPivotSteered, sawDeepCompleted)
	}

	prov.mu.Lock()
	defer prov.mu.Unlock()
	if len(prov.deepCalls) != 2 {
		t.Fatalf("expected 2 deep calls (initial + pivot), got %d", len(prov.deepCalls))
	}
	second := prov.deepCalls[1]
	hasInterrupted, hasPivot := false, false
	for _, m := range second {
		if m.Role == "tool" && strings.HasPrefix(m.Content, "Tool interrupted: already submitted") {
			hasInterrupted = true
		}
		if m.Role == "user" && m.Content == "换个方向，改做方案B" {
			hasPivot = true
		}
	}
	if !hasInterrupted || !hasPivot {
		t.Fatalf("pivot history malformed: %+v", second)
	}
}

func TestAsideProtocolCleanAnthropicAndCodexCacheKey(t *testing.T) {
	codexAside := buildAsideProvider(&Provider{
		Kind:            "codex-oauth",
		CacheKey:        "sess-xyz",
		ReasoningEffort: "high",
		MaxOutput:       8192,
	}, "sys", "sess-xyz").(*Provider)
	if codexAside.CacheKey != "sess-xyz:aside" {
		t.Fatalf("codex-oauth aside CacheKey = %q, want %q", codexAside.CacheKey, "sess-xyz:aside")
	}
	if codexAside.ReasoningEffort != "" || codexAside.MaxOutput != asideMaxOutputTokens {
		t.Fatalf("codex-oauth aside effort=%q maxOutput=%d", codexAside.ReasoningEffort, codexAside.MaxOutput)
	}
	respAside := buildAsideProvider(&Provider{
		Kind:            "responses",
		CacheKey:        "sess-xyz",
		ReasoningEffort: "high",
		MaxOutput:       8192,
	}, "sys", "sess-xyz").(*Provider)
	if respAside.CacheKey != "sess-xyz" {
		t.Fatalf("responses aside CacheKey = %q, want %q", respAside.CacheKey, "sess-xyz")
	}
	if respAside.ReasoningEffort != "" || respAside.MaxOutput != asideMaxOutputTokens {
		t.Fatalf("responses aside effort=%q maxOutput=%d", respAside.ReasoningEffort, respAside.MaxOutput)
	}

	deepEntered := make(chan struct{}, 1)
	deepRelease := make(chan struct{})
	var mu sync.Mutex
	var asideBody []byte
	reqNum := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		n := reqNum
		reqNum++
		if n == 1 {
			asideBody = raw
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 0 {
			select {
			case deepEntered <- struct{}{}:
			default:
			}
			<-deepRelease
			fmt.Fprint(w,
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"done\"}}\n\n"+
					"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"+
					"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		fmt.Fprint(w,
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"{\\\"action\\\":\\\"ANSWER_READONLY\\\",\\\"reply\\\":\\\"看到工具输出了\\\"}\"}}\n\n"+
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"+
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer server.Close()

	prov := &Provider{
		Kind:            "messages",
		BaseURL:         server.URL,
		ApiKey:          "k",
		Model:           "claude-sonnet-4-5",
		SystemPrompt:    "BASE_SYSTEM",
		ReasoningEffort: "high",
		MaxOutput:       8192,
		HttpTransport:   func() http.RoundTripper { return http.DefaultTransport },
	}
	evCh := make(chan events.Event, 32)
	svc := NewService(Deps{
		StateDir: t.TempDir(),
		Emit:     func(_ string, ev events.Event) { evCh <- ev },
	})
	tabID := "companion:demo:main"
	sess := &agent.Session{
		Provider: prov,
		Tools:    &agent.Registry{},
		Messages: []agent.Message{
			{Role: "user", Content: "先读文件"},
			{Role: "assistant", Content: "好的我来读", ToolCalls: []agent.ToolCall{{ID: "t1", Name: "read", Input: json.RawMessage(`{"path":"a.go"}`)}}},
			{Role: "tool", ToolCallID: "t1", Name: "read", Content: "package main // evidence"},
			{Role: "assistant", Content: "读取完成"},
		},
	}
	if err := svc.Register(tabID, StartedSession{Prompt: "BASE_SYSTEM", Agent: sess, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	deepDone := make(chan error, 1)
	go func() { deepDone <- svc.Send(tabID, "开始重构", nil, svc.Deps) }()
	select {
	case <-deepEntered:
	case err := <-deepDone:
		t.Fatalf("deep exited early: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("deep did not start")
	}
	defer func() {
		close(deepRelease)
		if err := <-deepDone; err != nil {
			t.Error(err)
		}
	}()

	if err := svc.DispatchAside(tabID, "刚才读的文件内容是什么？", nil, svc.Deps.Emit); err != nil {
		t.Fatalf("DispatchAside: %v", err)
	}
	for done := false; !done; {
		select {
		case ev := <-evCh:
			if ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-") {
				if rf, ok := ev.Payload.(events.RunFinished); ok {
					if rf.Status != events.RunStatusCompleted {
						t.Fatalf("aside failed: %+v", rf)
					}
					done = true
				}
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for anthropic aside")
		}
	}

	mu.Lock()
	raw := string(asideBody)
	mu.Unlock()
	if strings.Contains(raw, `"tool_use"`) || strings.Contains(raw, `"tool_result"`) || strings.Contains(raw, `"tools"`) {
		t.Fatalf("anthropic aside leaked tool blocks or tools field: %s", raw)
	}
	if strings.Contains(raw, `"thinking"`) || strings.Contains(raw, `"output_config"`) {
		t.Fatalf("anthropic aside leaked reasoning effort config: %s", raw)
	}
	if !strings.Contains(raw, "package main // evidence") || !strings.Contains(raw, "read") {
		t.Fatalf("anthropic aside lost normalized tool history: %s", raw)
	}
	var payload struct {
		MaxTokens int `json:"max_tokens"`
		Messages  []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("unmarshal anthropic aside body: %v", err)
	}
	if payload.MaxTokens != triageMaxOutputTokens {
		t.Fatalf("max_tokens = %d, want %d", payload.MaxTokens, triageMaxOutputTokens)
	}
	if len(payload.Messages) == 0 || payload.Messages[0].Role != "user" || payload.Messages[len(payload.Messages)-1].Role != "user" {
		t.Fatalf("messages must start and end with user: %+v", payload.Messages)
	}
	for i := 1; i < len(payload.Messages); i++ {
		if payload.Messages[i].Role == payload.Messages[i-1].Role {
			t.Fatalf("adjacent same-role messages at %d: %+v", i, payload.Messages)
		}
	}
}

func TestAsideStartupWindowAndChronologicalFlush(t *testing.T) {
	inConfigure := make(chan struct{})
	releaseConfigure := make(chan struct{})

	var mu sync.Mutex
	var deepMsgs [][]agent.Message
	wrapper := &startupTestProvider{
		asideFn: func(_ context.Context, msgs []agent.Message, emit func(agent.Frame) error) error {
			last := msgs[len(msgs)-1].Content
			if strings.Contains(last, "改用绿色") {
				return emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"STEER_INJECT","reply":""}`})
			}
			return emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"ANSWER_READONLY","reply":"已启动任务，正在准备上下文。"}`})
		},
		onDeep: func(msgs []agent.Message) {
			mu.Lock()
			deepMsgs = append(deepMsgs, append([]agent.Message(nil), msgs...))
			mu.Unlock()
		},
	}

	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{
		StateDir: t.TempDir(),
		Emit:     func(_ string, ev events.Event) { evCh <- ev },
	})
	tabID := "companion:demo:main"
	if err := svc.Register(tabID, StartedSession{
		Agent: &agent.Session{
			Provider: wrapper,
			Tools:    &agent.Registry{},
			Messages: []agent.Message{
				{Role: "user", Content: "历史问题"},
				{Role: "assistant", Content: "历史回答"},
			},
		},
		companion: "demo",
		chat:  "main",
	}); err != nil {
		t.Fatal(err)
	}

	deps := svc.Deps
	deps.ConfigureContext = func() error {
		close(inConfigure)
		<-releaseConfigure
		return nil
	}

	deepDone := make(chan error, 1)
	go func() {
		deepDone <- svc.Send(tabID, "开始主任务", nil, deps)
	}()

	select {
	case <-inConfigure:
	case err := <-deepDone:
		t.Fatalf("deep exited before ConfigureContext: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("ConfigureContext did not start")
	}
	if !svc.SupportsAside(tabID) {
		t.Fatal("expected SupportsAside=true immediately during startup ConfigureContext window")
	}
	// 1. Read-only aside during startup window.
	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "启动了吗？", MsgID: "m-direct-start"}, svc.Deps.Emit); err != nil {
		t.Fatalf("startup direct aside: %v", err)
	}
	for done := false; !done; {
		select {
		case ev := <-evCh:
			if ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-") {
				if _, ok := ev.Payload.(events.RunFinished); ok {
					done = true
				}
			}
		case <-time.After(3 * time.Second):
			t.Fatal("startup direct aside timed out")
		}
	}
	// 2. Silent inject during startup window — MUST be drained BEFORE round 0!
	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "改用绿色", MsgID: "m-inject-start"}, svc.Deps.Emit); err != nil {
		t.Fatalf("startup inject aside: %v", err)
	}
	state, _ := svc.session(tabID)
	_ = state.waitForTriage(context.Background())

	close(releaseConfigure)
	if err := <-deepDone; err != nil {
		t.Fatalf("deep err: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	// Because loop.go drains PendingMessages(false) before round 0, Deep completes in ONE round!
	if len(deepMsgs) != 1 {
		t.Fatalf("expected 1 coalesced deep round (startup inject drained before round 0), got %d", len(deepMsgs))
	}
	first := deepMsgs[0]
	n := len(first)
	if n < 3 ||
		first[n-3].Role != "user" || first[n-3].Content != "启动了吗？" ||
		first[n-2].Role != "assistant" || !strings.Contains(first[n-2].Content, "已启动任务") ||
		first[n-1].Role != "user" || first[n-1].Content != "改用绿色" {
		t.Fatalf("chronological flush order mismatch: %+v", first)
	}
}

type startupTestProvider struct {
	asideFn func(context.Context, []agent.Message, func(agent.Frame) error) error
	onDeep  func([]agent.Message)
}

func (p *startupTestProvider) AsideCapable() bool { return true }

func (p *startupTestProvider) Complete(ctx context.Context, msgs []agent.Message, specs []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	if isAsideCall(msgs) {
		if err := p.asideFn(ctx, msgs, emit); err != nil {
			return nil, err
		}
		return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
	}
	p.onDeep(msgs)
	_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "deep reply"})
	return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
}

func TestAsideClosingRaceDegradesToFollowupSilently(t *testing.T) {
	deepEntered := make(chan struct{}, 1)
	deepRelease := make(chan struct{})
	firstAsideEntered := make(chan struct{}, 1)
	firstAsideRelease := make(chan struct{})

	var asideCount atomic.Int32
	prov := &startupTestProvider{
		asideFn: func(_ context.Context, _ []agent.Message, emit func(agent.Frame) error) error {
			if asideCount.Add(1) == 1 {
				select {
				case firstAsideEntered <- struct{}{}:
				default:
				}
				<-firstAsideRelease
			}
			return emit(agent.Frame{Type: agent.FrameDelta, Text: "first btw"})
		},
		onDeep: func(_ []agent.Message) {
			select {
			case deepEntered <- struct{}{}:
				<-deepRelease
			default:
			}
		},
	}

	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{StateDir: t.TempDir(), Emit: func(_ string, ev events.Event) { evCh <- ev }})
	tabID := "companion:demo:main"
	if err := svc.Register(tabID, StartedSession{Agent: &agent.Session{Provider: prov, Tools: &agent.Registry{}}, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	deepDone := make(chan error, 1)
	go func() { deepDone <- svc.Send(tabID, "main", nil, svc.Deps) }()
	select {
	case <-deepEntered:
	case err := <-deepDone:
		t.Fatalf("deep exited early: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("deep did not start")
	}

	if err := svc.DispatchAside(tabID, "/btw slow question", nil, svc.Deps.Emit); err != nil {
		t.Fatal(err)
	}
	<-firstAsideEntered
	close(deepRelease)

	state, _ := svc.session(tabID)
	deadline := time.Now().Add(3 * time.Second)
	for {
		state.mu.Lock()
		closing := state.asideClosing
		state.mu.Unlock()
		if closing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Deep did not enter asideClosing")
		}
		time.Sleep(time.Millisecond)
	}

	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "收尾前再补一句", MsgID: "m-closing"}, svc.Deps.Emit); err != nil {
		t.Fatalf("DispatchAsideMessage during asideClosing failed: %v", err)
	}
	close(firstAsideRelease)

	if err := <-deepDone; err != nil {
		t.Fatalf("deep err: %v", err)
	}
	gotSteered := false
	for drain := true; drain; {
		select {
		case ev := <-evCh:
			if rs, ok := ev.Payload.(events.RunSteered); ok && rs.Text == "收尾前再补一句" && rs.MessageID == "m-closing" {
				gotSteered = true
			}
		default:
			drain = false
		}
	}
	if !gotSteered {
		t.Fatal("follow-up during asideClosing was not executed by Deep")
	}
}
