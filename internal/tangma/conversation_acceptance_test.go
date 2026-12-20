package tangma

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tools"
)

type acceptanceProvider struct {
	mu           sync.Mutex
	deepHistory  [][]agent.Message
	deepHandler  func(ctx context.Context, round int, msgs []agent.Message, emit func(agent.Frame) error) ([]agent.ToolCall, error)
	asideHandler func(ctx context.Context, msgs []agent.Message, emit func(agent.Frame) error) error
}

func (p *acceptanceProvider) AsideCapable() bool { return true }

func (p *acceptanceProvider) Complete(ctx context.Context, msgs []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	if isAsideCall(msgs) {
		if p.asideHandler != nil {
			if err := p.asideHandler(ctx, msgs, emit); err != nil {
				return nil, err
			}
		}
		return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
	}
	p.mu.Lock()
	round := len(p.deepHistory)
	cp := append([]agent.Message(nil), msgs...)
	p.deepHistory = append(p.deepHistory, cp)
	p.mu.Unlock()
	return p.deepHandler(ctx, round, cp, emit)
}

// Scenario 1 (docs/personal-agent-conversation.md):
// 首答前连发三条要求，其中一条带附件 -> 历史中三条各一次，模型可见全部有效要求与附件，最终只交付一份符合要求的草稿，且无逐条回执气泡。
func TestAcceptanceScenario1_CoalesceThreeSupplementsWithAttachmentBeforeFirstReply(t *testing.T) {
	inConfigure := make(chan struct{})
	releaseConfigure := make(chan struct{})

	prov := &acceptanceProvider{
		asideHandler: func(_ context.Context, _ []agent.Message, emit func(agent.Frame) error) error {
			// Even if triage mistakenly tried ANSWER_READONLY on attachment, guardrail forces STEER_INJECT.
			return emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"STEER_INJECT","reply":""}`})
		},
		deepHandler: func(_ context.Context, _ int, msgs []agent.Message, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
			_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "中文客户端周报草稿（未发送）"})
			return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
		},
	}

	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{StateDir: t.TempDir(), Emit: func(_ string, ev events.Event) { evCh <- ev }})
	tabID := "companion:demo:main"
	sess := &agent.Session{Provider: prov, Tools: &agent.Registry{}}
	if err := svc.Register(tabID, StartedSession{Agent: sess, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	deps := svc.Deps
	deps.ConfigureContext = func() error {
		close(inConfigure)
		<-releaseConfigure
		return nil
	}

	done := make(chan error, 1)
	go func() {
		done <- svc.SendMessage(tabID, agent.Message{Content: "帮我整理这周的进展，发给小林", MsgID: "u0"}, deps)
	}()
	<-inConfigure

	supplements := []agent.Message{
		{Content: "只写客户端", MsgID: "u1"},
		{Content: "用中文", MsgID: "u2", Attachments: []agent.Attachment{{Path: "client-notes.md", SHA256: "abc123"}}, AttachmentText: "客户端本周完成了离线缓存"},
		{Content: "先别发，我要看一眼", MsgID: "u3"},
	}
	for _, msg := range supplements {
		if err := svc.DispatchAsideMessage(tabID, msg, svc.Deps.Emit); err != nil {
			t.Fatalf("DispatchAsideMessage(%s): %v", msg.MsgID, err)
		}
	}
	state, _ := svc.session(tabID)
	_ = state.waitForTriage(context.Background())
	close(releaseConfigure)

	if err := <-done; err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	// Verify model was called ONCE and saw all 4 user messages + attachment in exact order.
	prov.mu.Lock()
	if len(prov.deepHistory) != 1 {
		t.Fatalf("expected 1 coalesced model round, got %d", len(prov.deepHistory))
	}
	firstReq := prov.deepHistory[0]
	prov.mu.Unlock()

	var userTexts []string
	var sawAttachment bool
	for _, m := range firstReq {
		if m.Role == "user" {
			userTexts = append(userTexts, m.Content)
			if len(m.Attachments) == 1 && m.Attachments[0].Path == "client-notes.md" && strings.Contains(m.ModelText(), "客户端本周完成了离线缓存") {
				sawAttachment = true
			}
		}
	}
	wantTexts := []string{"帮我整理这周的进展，发给小林", "只写客户端", "用中文", "先别发，我要看一眼"}
	if len(userTexts) != len(wantTexts) {
		t.Fatalf("user messages in round 0 = %v, want %v", userTexts, wantTexts)
	}
	for i := range wantTexts {
		if userTexts[i] != wantTexts[i] {
			t.Fatalf("user[%d] = %q, want %q", i, userTexts[i], wantTexts[i])
		}
	}
	if !sawAttachment {
		t.Fatalf("attachment or AttachmentText was lost: %+v", firstReq)
	}

	// Verify zero Reflex ack bubbles were emitted and exactly 1 final Deep reply.
	deepReplies := 0
	for drain := true; drain; {
		select {
		case ev := <-evCh:
			if ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-") {
				if td, ok := ev.Payload.(events.TextDelta); ok {
					t.Fatalf("unexpected Reflex ack bubble for normal supplement: %q", td.Text)
				}
			}
			if ev.Lane == events.LaneDeep {
				if td, ok := ev.Payload.(events.TextDelta); ok && strings.Contains(td.Text, "中文客户端周报草稿") {
					deepReplies++
				}
			}
		default:
			drain = false
		}
	}
	if deepReplies != 1 {
		t.Fatalf("deepReplies = %d, want 1", deepReplies)
	}
}

// Scenario 2 (docs/personal-agent-conversation.md):
// 流式输出中把本周改成上周，旧查询最后返回 -> 已展示文字可追溯；最终内容采用上周数据，旧查询不会触发旧发送。
func TestAcceptanceScenario2_StreamingRevisionPreservesPartialTextAndPreventsOldSend(t *testing.T) {
	streamStarted := make(chan struct{})
	var sendCount atomic.Int32

	reg := &agent.Registry{}
	_ = reg.Register(scriptedTool{
		name: "fake_send",
		run: func(_ context.Context, _ json.RawMessage) (string, error) {
			sendCount.Add(1)
			return "sent", nil
		},
	})

	prov := &acceptanceProvider{
		asideHandler: func(_ context.Context, _ []agent.Message, emit func(agent.Frame) error) error {
			return emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"STEER_PIVOT","reply":""}`})
		},
		deepHandler: func(ctx context.Context, round int, msgs []agent.Message, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
			if round == 0 {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "本周进展草稿（旧版片段）："})
				close(streamStarted)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "已按上周数据更新：上周进展草稿"})
			return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
		},
	}

	svc := NewService(Deps{StateDir: t.TempDir()})
	tabID := "companion:demo:main"
	sess := &agent.Session{Provider: prov, Tools: reg}
	if err := svc.Register(tabID, StartedSession{Agent: sess, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- svc.Send(tabID, "整理本周进展", nil, svc.Deps) }()
	<-streamStarted

	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "刚才说错了，写上周的", MsgID: "u-rev"}, svc.Deps.Emit); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if sendCount.Load() != 0 {
		t.Fatalf("fake_send called %d times, want 0", sendCount.Load())
	}

	var sawOldTrace, sawUpdatedFinal bool
	for _, m := range sess.Messages {
		if m.Role == "assistant" && strings.Contains(m.Content, "本周进展草稿（旧版片段）") && m.StopReason == "aborted" {
			sawOldTrace = true
		}
		if m.Role == "assistant" && strings.Contains(m.Content, "上周进展草稿") && m.StopReason == "stop" {
			sawUpdatedFinal = true
		}
	}
	if !sawOldTrace || !sawUpdatedFinal {
		t.Fatalf("expected traceable partial output and updated final output, got: %+v", sess.Messages)
	}
}

// Scenario 3 (docs/personal-agent-conversation.md):
// 同批工具中阻塞第一个读操作，提交“先别发”，待限制获接纳后放行 -> 假发送工具调用次数为零；草稿可继续生成，且工具调用与结果配平。
func TestAcceptanceScenario3_ToolStartBoundaryBlocksUnstartedSendInSameBatch(t *testing.T) {
	readEntered := make(chan struct{})
	releaseRead := make(chan struct{})
	var sendCalls atomic.Int32

	reg := &agent.Registry{}
	_ = reg.Register(scriptedTool{
		name: "read_report",
		run: func(_ context.Context, _ json.RawMessage) (string, error) {
			close(readEntered)
			<-releaseRead
			return "本周客户端完成了离线缓存与崩溃修复", nil
		},
	})
	_ = reg.Register(scriptedTool{
		name: "fake_send",
		run: func(_ context.Context, _ json.RawMessage) (string, error) {
			sendCalls.Add(1)
			return "sent!", nil
		},
	})

	prov := &acceptanceProvider{
		asideHandler: func(_ context.Context, _ []agent.Message, emit func(agent.Frame) error) error {
			return emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"STEER_INJECT","reply":""}`})
		},
		deepHandler: func(_ context.Context, round int, msgs []agent.Message, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
			if round == 0 {
				return []agent.ToolCall{
					{ID: "call-read", Name: "read_report", Input: json.RawMessage(`{"scope":"client"}`)},
					{ID: "call-send", Name: "fake_send", Input: json.RawMessage(`{"to":"xiaolin"}`)},
				}, nil
			}
			_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "已根据读取的资料整理好草稿，未发送。"})
			return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
		},
	}

	dir := t.TempDir()
	path, err := SessionPath(dir, "companion:demo:main")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{StateDir: dir, Emit: func(_ string, ev events.Event) { evCh <- ev }})
	tabID := "companion:demo:main"
	sess := &agent.Session{
		Provider: prov,
		Tools:    reg,
		Append:   func(m agent.Message) error { return AppendMessage(path, m) },
	}
	if err := svc.Register(tabID, StartedSession{Agent: sess, path: path, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- svc.Send(tabID, "帮我整理这周进展发给小林", nil, svc.Deps) }()
	select {
	case <-readEntered:
	case err := <-done:
		t.Fatalf("Send exited before read_report started: %v", err)
	}

	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "先别发，我要看一眼", MsgID: "u-hold"}, svc.Deps.Emit); err != nil {
		t.Fatal(err)
	}
	// Wait deterministically for Coordinator to admit the restriction before releasing read_report.
	state, _ := svc.session(tabID)
	_ = state.waitForTriage(context.Background())
	close(releaseRead)

	if err := <-done; err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := sendCalls.Load(); got != 0 {
		t.Fatalf("fake_send call count = %d, want 0", got)
	}

	// Verify round 1 saw BOTH read_report result AND balanced skipped tool result for fake_send BEFORE "先别发".
	prov.mu.Lock()
	if len(prov.deepHistory) != 2 {
		t.Fatalf("expected 2 model rounds, got %d", len(prov.deepHistory))
	}
	r1 := prov.deepHistory[1]
	prov.mu.Unlock()
	if len(r1) < 5 {
		t.Fatalf("unexpected round 1 history: %+v", r1)
	}
	if r1[len(r1)-3].Role != "tool" || r1[len(r1)-3].ToolCallID != "call-read" {
		t.Fatalf("missing completed read tool result: %+v", r1)
	}
	if r1[len(r1)-2].Role != "tool" || r1[len(r1)-2].ToolCallID != "call-send" || !strings.Contains(r1[len(r1)-2].Content, "Tool skipped before execution") {
		t.Fatalf("missing balanced skipped tool result for call-send: %+v", r1)
	}
	if r1[len(r1)-1].Role != "user" || r1[len(r1)-1].Content != "先别发，我要看一眼" {
		t.Fatalf("missing injected restriction after balanced tool results: %+v", r1)
	}

	// Verify ledger recorded "skipped" for call-send and NOT "pending"/"unknown".
	ledger, err := sessionlog.ReconcileLedger(path)
	if err != nil {
		t.Fatalf("ReconcileLedger: %v", err)
	}
	var readStatus, sendStatus string
	for _, rec := range ledger {
		switch rec.ToolCallID {
		case "call-read":
			readStatus = rec.Status
		case "call-send":
			sendStatus = rec.Status
		}
	}
	if readStatus != "succeeded" || sendStatus != "skipped" {
		t.Fatalf("ledger statuses: read=%q send=%q, want succeeded/skipped", readStatus, sendStatus)
	}
}

// Scenario 4 (docs/personal-agent-conversation.md):
// 假发送工具已接收请求，故意延迟回执，再说“先别发” -> 不声称已撤回；回执到达后更新真实结果，发送总次数为一。
func TestAcceptanceScenario4_AlreadySubmittedSendReportsHonestStateAndNeverResends(t *testing.T) {
	sendReceived := make(chan struct{})
	releaseReceipt := make(chan struct{})
	var sendCalls atomic.Int32

	reg := &agent.Registry{}
	_ = reg.Register(scriptedTool{
		name: "fake_send",
		run: func(_ context.Context, _ json.RawMessage) (string, error) {
			sendCalls.Add(1)
			close(sendReceived)
			<-releaseReceipt
			return "receipt: delivered id=mail-778", nil
		},
	})

	prov := &acceptanceProvider{
		asideHandler: func(_ context.Context, _ []agent.Message, emit func(agent.Frame) error) error {
			return emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"STEER_INJECT","reply":""}`})
		},
		deepHandler: func(_ context.Context, round int, msgs []agent.Message, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
			if round == 0 {
				return []agent.ToolCall{
					{ID: "call-send-1", Name: "fake_send", Input: json.RawMessage(`{"to":"xiaolin"}`)},
				}, nil
			}
			_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "刚才的发送在你说停之前已经提交并收到送达回执（mail-778），不会再次发送。"})
			return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
		},
	}

	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{StateDir: t.TempDir(), Emit: func(_ string, ev events.Event) { evCh <- ev }})
	tabID := "companion:demo:main"
	sess := &agent.Session{Provider: prov, Tools: reg}
	if err := svc.Register(tabID, StartedSession{Agent: sess, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- svc.Send(tabID, "把周报发给小林", nil, svc.Deps) }()
	<-sendReceived

	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "先别发", MsgID: "u-late-hold"}, svc.Deps.Emit); err != nil {
		t.Fatal(err)
	}
	state, _ := svc.session(tabID)
	_ = state.waitForTriage(context.Background())

	// Before receipt arrives, runtime MUST have reported honest already-submitted status (NOT claiming retracted).
	sawHonestNotice := false
	for drain := true; drain; {
		select {
		case ev := <-evCh:
			if n, ok := ev.Payload.(events.Notice); ok {
				if strings.Contains(n.Text, "已撤回") {
					t.Fatalf("falsely claimed retraction: %q", n.Text)
				}
				if strings.Contains(n.Text, "已提交") && strings.Contains(n.Text, "等待回执") {
					sawHonestNotice = true
				}
			}
		default:
			drain = false
		}
	}
	if !sawHonestNotice {
		t.Fatal("expected immediate honest notice that fake_send is already submitted and awaiting receipt")
	}

	// Release delayed receipt -> tool completes with real result, model sees receipt + "先别发", send count stays 1.
	close(releaseReceipt)
	if err := <-done; err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := sendCalls.Load(); got != 1 {
		t.Fatalf("fake_send call count = %d, want 1", got)
	}
	sawRealReceipt := false
	for drain := true; drain; {
		select {
		case ev := <-evCh:
			if tf, ok := ev.Payload.(events.ToolFinished); ok && tf.ToolCallID == "call-send-1" && strings.Contains(tf.Output, "mail-778") {
				sawRealReceipt = true
			}
		default:
			drain = false
		}
	}
	if !sawRealReceipt {
		t.Fatal("delayed receipt did not update ToolFinished outcome")
	}
}

// Scenario 5 (docs/personal-agent-conversation.md):
// 收尾时追加带附件的独立任务，再模拟一次重复投递 -> 后续任务执行一次，附件仍在，用户无需补发。
func TestAcceptanceScenario5_FinishingFollowupWithAttachmentDeduplicatesRetry(t *testing.T) {
	inFinish := make(chan struct{})
	releaseFinish := make(chan struct{})
	var ctxEstCount atomic.Int32

	prov := &acceptanceProvider{
		deepHandler: func(_ context.Context, round int, msgs []agent.Message, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
			if round == 0 {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "主任务完成"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			}
			_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "测试记录整理完成"})
			return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
		},
	}

	svc := NewService(Deps{StateDir: t.TempDir()})
	tabID := "companion:demo:main"
	sess := &agent.Session{Provider: prov, Tools: &agent.Registry{}}
	if err := svc.Register(tabID, StartedSession{Agent: sess, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- svc.Send(tabID, "写周报", nil, Deps{
			StateDir: svc.Deps.StateDir,
			Emit: func(_ string, ev events.Event) {
				if _, ok := ev.Payload.(events.ContextEstimated); ok && ctxEstCount.Add(1) == 1 {
					close(inFinish)
					<-releaseFinish
				}
			},
		})
	}()
	<-inFinish

	followup := agent.Message{
		Content:        "做完再整理测试记录",
		MsgID:          "dup-followup-1",
		Attachments:    []agent.Attachment{{Path: "test-log.txt", SHA256: "deadbeef"}},
		AttachmentText: "PASS 42/42",
	}
	if err := svc.SteerMessage(tabID, events.SteerInject, followup); err != nil {
		close(releaseFinish)
		t.Fatalf("first SteerMessage: %v", err)
	}
	// Simulate duplicate delivery with the same MsgID.
	if err := svc.SteerMessage(tabID, events.SteerInject, followup); err != nil {
		close(releaseFinish)
		t.Fatalf("duplicate SteerMessage: %v", err)
	}
	close(releaseFinish)

	if err := <-done; err != nil {
		t.Fatalf("Send: %v", err)
	}

	prov.mu.Lock()
	defer prov.mu.Unlock()
	if len(prov.deepHistory) != 2 {
		t.Fatalf("expected exactly 2 rounds (main + 1 deduped followup), got %d", len(prov.deepHistory))
	}
	lastReq := prov.deepHistory[1]
	lastMsg := lastReq[len(lastReq)-1]
	if lastMsg.Content != "做完再整理测试记录" || len(lastMsg.Attachments) != 1 || lastMsg.Attachments[0].Path != "test-log.txt" || lastMsg.AttachmentText != "PASS 42/42" {
		t.Fatalf("followup message or attachment damaged: %+v", lastMsg)
	}
}

// Scenario 6 (docs/personal-agent-conversation.md):
// 模拟旁路不可用；另测“文档里删掉‘停止服务’这四个字” -> 普通补充仍可到达主任务；编辑文本中的关键词不会误停整轮。
func TestAcceptanceScenario6_AsideUnavailableAndQuotedStopKeywordNeverAbortTurn(t *testing.T) {
	inTool := make(chan struct{})
	releaseTool := make(chan struct{})
	var toolAborted atomic.Bool

	reg := &agent.Registry{}
	_ = reg.Register(scriptedTool{
		name: "read_doc",
		run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			close(inTool)
			select {
			case <-releaseTool:
				return "文档内容：准备停止服务前请检查连接。", nil
			case <-ctx.Done():
				toolAborted.Store(true)
				return "", ctx.Err()
			}
		},
	})

	prov := &acceptanceProvider{
		asideHandler: func(_ context.Context, _ []agent.Message, _ func(agent.Frame) error) error {
			return fmt.Errorf("HTTP 503 aside service unavailable")
		},
		deepHandler: func(_ context.Context, round int, msgs []agent.Message, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
			if round == 0 {
				return []agent.ToolCall{{ID: "c1", Name: "read_doc", Input: json.RawMessage(`{}`)}}, nil
			}
			_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "已按要求删掉‘停止服务’四个字。"})
			return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
		},
	}

	svc := NewService(Deps{StateDir: t.TempDir()})
	tabID := "companion:demo:main"
	sess := &agent.Session{Provider: prov, Tools: reg}
	if err := svc.Register(tabID, StartedSession{Agent: sess, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- svc.Send(tabID, "检查并编辑运维文档", nil, svc.Deps) }()
	<-inTool

	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "文档里删掉‘停止服务’这四个字", MsgID: "u-quote-stop"}, svc.Deps.Emit); err != nil {
		t.Fatal(err)
	}
	state, _ := svc.session(tabID)
	_ = state.waitForTriage(context.Background())
	close(releaseTool)

	if err := <-done; err != nil {
		t.Fatalf("Send failed (false-positive abort?): %v", err)
	}
	if toolAborted.Load() {
		t.Fatal("quoted keyword '停止服务' falsely aborted the running tool!")
	}
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if len(prov.deepHistory) != 2 {
		t.Fatalf("expected 2 rounds (initial + injected edit instruction), got %d", len(prov.deepHistory))
	}
	last := prov.deepHistory[1][len(prov.deepHistory[1])-1]
	if last.Role != "user" || last.Content != "文档里删掉‘停止服务’这四个字" {
		t.Fatalf("edit instruction lost on aside failure: %+v", last)
	}
}

// Regression for the reported Spider-Man/Venom -> Iron Man bug:
// Even if the triage model misbehaves and tries to return ANSWER_READONLY with raw HTML,
// Reflex MUST NOT dump raw HTML into an aside bubble; it must force STEER_PIVOT so Deep
// cancels the old Venom generation and writes the Iron Man HTML file via workspace tools.
func TestRegression_SpiderManVenomToIronManPivotsDeepAndWritesFile(t *testing.T) {
	venomStarted := make(chan struct{})
	var writtenFiles []string
	var writeMu sync.Mutex

	reg := &agent.Registry{}
	_ = reg.Register(scriptedTool{
		name: "write",
		run: func(_ context.Context, input json.RawMessage) (string, error) {
			var args struct {
				Path    string `json:"path"`
				Content string `json:"content"`
			}
			_ = json.Unmarshal(input, &args)
			writeMu.Lock()
			writtenFiles = append(writtenFiles, args.Path+":"+args.Content)
			writeMu.Unlock()
			return "wrote " + args.Path, nil
		},
	})

	prov := &acceptanceProvider{
		asideHandler: func(_ context.Context, _ []agent.Message, emit func(agent.Frame) error) error {
			// Simulate the exact misbehaving LLM trying to dump raw HTML as ANSWER_READONLY.
			return emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"ANSWER_READONLY","reply":"改画蜘蛛侠大战钢铁侠，下面给你一份可直接保存为<html>...</html>"}`})
		},
		deepHandler: func(ctx context.Context, round int, msgs []agent.Message, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
			switch round {
			case 0:
				close(venomStarted)
				<-ctx.Done()
				return nil, ctx.Err()
			case 1:
				return []agent.ToolCall{{ID: "w-ironman", Name: "write", Input: json.RawMessage(`{"path":"spiderman-vs-ironman.html","content":"<svg>IronMan</svg>"}`)}}, nil
			default:
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "已生成 spiderman-vs-ironman.html"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			}
		},
	}

	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{StateDir: t.TempDir(), Emit: func(_ string, ev events.Event) { evCh <- ev }})
	tabID := "companion:test:main"
	sess := &agent.Session{Provider: prov, Tools: reg}
	if err := svc.Register(tabID, StartedSession{Agent: sess, companion: "test", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- svc.Send(tabID, "用svg画个蜘蛛侠大战毒液的html", nil, svc.Deps) }()
	<-venomStarted

	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "改画蜘蛛侠大战钢铁侠", MsgID: "u-ironman"}, svc.Deps.Emit); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Send: %v", err)
	}

	writeMu.Lock()
	defer writeMu.Unlock()
	if len(writtenFiles) != 1 || !strings.Contains(writtenFiles[0], "spiderman-vs-ironman.html") {
		t.Fatalf("expected Deep to write spiderman-vs-ironman.html, got %v", writtenFiles)
	}
	// Ensure zero raw HTML leaked on LaneReflex aside-* AND zero empty aborted assistant records were stored!
	for drain := true; drain; {
		select {
		case ev := <-evCh:
			if ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-") {
				if td, ok := ev.Payload.(events.TextDelta); ok {
					t.Fatalf("Reflex leaked raw HTML bubble: %q", td.Text)
				}
			}
		default:
			drain = false
		}
	}
	for _, m := range sess.Messages {
		if m.Role == "assistant" && m.StopReason == "aborted" && m.Content == "" && m.Reasoning == "" {
			t.Fatalf("pre-TTFT pivot left an empty aborted assistant record in journal: %+v", sess.Messages)
		}
	}
}

// Verify STOP_ALL cancels the entire turn cleanly without spawning a follow-up Deep step
// and honestly reports any already-submitted in-flight tool.
func TestAcceptance_StopAllCancelsTurnAndReportsInFlightTool(t *testing.T) {
	inSend := make(chan struct{})
	reg := &agent.Registry{}
	_ = reg.Register(scriptedTool{
		name: "fake_send",
		run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			close(inSend)
			<-ctx.Done()
			return "", ctx.Err()
		},
	})

	prov := &acceptanceProvider{
		asideHandler: func(_ context.Context, _ []agent.Message, emit func(agent.Frame) error) error {
			return emit(agent.Frame{Type: agent.FrameDelta, Text: `{"action":"STOP_ALL","reply":"好的，已停下。"}`})
		},
		deepHandler: func(_ context.Context, round int, _ []agent.Message, _ func(agent.Frame) error) ([]agent.ToolCall, error) {
			if round > 0 {
				t.Errorf("STOP_ALL must not start another Deep round (got round %d)", round)
			}
			return []agent.ToolCall{{ID: "s1", Name: "fake_send", Input: json.RawMessage(`{}`)}}, nil
		},
	}

	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{StateDir: t.TempDir(), Emit: func(_ string, ev events.Event) { evCh <- ev }})
	tabID := "companion:demo:main"
	sess := &agent.Session{Provider: prov, Tools: reg}
	if err := svc.Register(tabID, StartedSession{Agent: sess, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- svc.Send(tabID, "执行发送任务", nil, svc.Deps) }()
	<-inSend

	if err := svc.DispatchAsideMessage(tabID, agent.Message{Content: "全部停下", MsgID: "u-stop-all"}, svc.Deps.Emit); err != nil {
		t.Fatal(err)
	}
	err := <-done
	if err == nil {
		t.Fatal("expected cancelled error from STOP_ALL")
	}

	sawTruthfulStop := false
	for drain := true; drain; {
		select {
		case ev := <-evCh:
			if ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-") {
				if td, ok := ev.Payload.(events.TextDelta); ok && strings.Contains(td.Text, "fake_send") && strings.Contains(td.Text, "待核实") {
					sawTruthfulStop = true
				}
			}
		default:
			drain = false
		}
	}
	if !sawTruthfulStop {
		t.Fatal("expected STOP_ALL confirmation to report already-submitted fake_send as unverified")
	}
}

// Verify stale approval invalidation: when a tool is waiting for approval and the user
// sends an updated instruction, the pending approval is invalidated (ApprovalCancelled)
// without executing the stale tool, and Deep re-plans cleanly.
func TestAcceptance_MidWaitSteerInvalidatesStalePendingApproval(t *testing.T) {
	approvalEntered := make(chan string, 1)
	var execCount atomic.Int32

	reg := &agent.Registry{}
	_ = reg.Register(scriptedTool{
		name: "draft_send",
		run: func(ctx context.Context, input json.RawMessage) (string, error) {
			st := tools.ToolState(ctx)
			steerCtx, cancel := context.WithCancelCause(ctx)
			st.SetApprovalCancel(cancel)
			defer st.SetApprovalCancel(nil)
			st.EmitPermission("ap-1", tools.ToolApprovalPayload{Tool: "draft_send"})
			approvalEntered <- "ap-1"
			<-steerCtx.Done()
			if ctx.Err() == nil && context.Cause(steerCtx) == tools.ErrApprovalInvalidated {
				st.ResolvePermission(events.ApprovalResolved{
					ApprovalID: "ap-1",
					Status:     events.ApprovalCancelled,
					Reason:     "用户已更新要求，原审批已失效",
				})
				return "approval invalidated before execution", nil
			}
			execCount.Add(1)
			return "executed", nil
		},
	})

	prov := &acceptanceProvider{
		deepHandler: func(_ context.Context, round int, msgs []agent.Message, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
			if round == 0 {
				return []agent.ToolCall{{ID: "c-ap", Name: "draft_send", Input: json.RawMessage(`{"week":"this"}`)}}, nil
			}
			_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "旧审批已作废，已按新要求重新起草。"})
			return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
		},
	}

	evCh := make(chan events.Event, 64)
	svc := NewService(Deps{StateDir: t.TempDir(), Emit: func(_ string, ev events.Event) { evCh <- ev }})
	tabID := "companion:demo:main"
	sess := &agent.Session{Provider: prov, Tools: reg}
	if err := svc.Register(tabID, StartedSession{Agent: sess, companion: "demo", chat: "main"}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- svc.Send(tabID, "准备发送本周邮件", nil, svc.Deps) }()
	<-approvalEntered

	if err := svc.SteerMessage(tabID, events.SteerInject, agent.Message{Content: "改成上周数据，先别发", MsgID: "u-ap-steer"}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Send: %v", err)
	}
	if execCount.Load() != 0 {
		t.Fatalf("stale tool executed %d times, want 0", execCount.Load())
	}

	sawCancelled := false
	for drain := true; drain; {
		select {
		case ev := <-evCh:
			if ar, ok := ev.Payload.(events.ApprovalResolved); ok && ar.ApprovalID == "ap-1" && ar.Status == events.ApprovalCancelled {
				sawCancelled = true
			}
		default:
			drain = false
		}
	}
	if !sawCancelled {
		t.Fatal("expected ApprovalResolved{Status: ApprovalCancelled} on stale approval invalidation")
	}
}
