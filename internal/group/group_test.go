package group

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"tangbao/agent"
	"tangbao/internal/sessionlog"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	return NewStore(dir)
}

func sampleGroup() Group {
	return Group{
		ID:        "test-group",
		Name:      "测试研发群",
		Members:   []BaoziID{"tangbao", "coder", "reviewer"},
		AdminID:   "tangbao",
		CreatedAt: time.Now().UTC(),
	}
}

func sampleNames() map[BaoziID]string {
	return map[BaoziID]string{
		"tangbao":  "糖包",
		"coder":    "研发搭档",
		"reviewer": "代码审查员",
	}
}

func TestParseMentions(t *testing.T) {
	members := []BaoziID{"tangbao", "coder", "reviewer"}
	names := sampleNames()

	// Mention by name and slug
	text := "请 @研发搭档 帮忙看一下，同时也叫上 @reviewer"
	got := ParseMentions(text, members, names, "tangbao")
	if len(got) != 2 || got[0] != "coder" || got[1] != "reviewer" {
		t.Fatalf("unexpected mentions: %v", got)
	}

	if got := ParseMentions("coder@reviewer.dev @coder-extra @coder2 @coder。", members, names, ""); len(got) != 1 || got[0] != "coder" {
		t.Fatalf("unexpected address or partial mention %v", got)
	}

	// Exclude self mention
	textSelf := "@tangbao 你自己来看下"
	gotSelf := ParseMentions(textSelf, members, names, "tangbao")
	if len(gotSelf) != 0 {
		t.Fatalf("expected self-mention to be excluded, got %v", gotSelf)
	}

	// Deduplication and ordering
	textDup := "@coder 请处理，@研发搭档 收到请回复"
	gotDup := ParseMentions(textDup, members, names, "tangbao")
	if len(gotDup) != 1 || gotDup[0] != "coder" {
		t.Fatalf("expected deduped mentions [coder], got %v", gotDup)
	}

	// Spaces in display name and disambiguated @DisplayName(slug) for duplicate display names
	spaceNames := map[BaoziID]string{
		"tangbao":  "糖包",
		"helper-a": "Code Helper",
		"helper-b": "Code Helper",
	}
	spaceMembers := []BaoziID{"tangbao", "helper-a", "helper-b"}
	gotSpace := ParseMentions("请 @Code Helper(helper-b) 和 @Code Helper(helper-a) 核对", spaceMembers, spaceNames, "tangbao")
	if len(gotSpace) != 2 || gotSpace[0] != "helper-b" || gotSpace[1] != "helper-a" {
		t.Fatalf("expected disambiguated mentions [helper-b helper-a], got %v", gotSpace)
	}
	if gotSingle := ParseMentions("请 @Code Helper 看下", []BaoziID{"tangbao", "helper-a"}, spaceNames, "tangbao"); len(gotSingle) != 1 || gotSingle[0] != "helper-a" {
		t.Fatalf("expected spaced display name mention [helper-a], got %v", gotSingle)
	}
}

func TestDefaultRouteToAdmin(t *testing.T) {
	store := newTestStore(t)
	grp := sampleGroup()
	if err := store.Create(grp); err != nil {
		t.Fatal(err)
	}

	var calledTarget BaoziID
	runner := TurnRunnerFunc(func(ctx context.Context, req TurnRequest, onDelta func(string)) (TurnResult, error) {
		calledTarget = req.TargetBaozi
		return TurnResult{
			Content:      "主理包子收到指令",
			InputTokens:  10,
			OutputTokens: 20,
			StopReason:   "stop",
		}, nil
	})

	svc := NewService(store, runner, nil, sampleNames, DefaultConfig())

	msgs, err := svc.SendMessage(context.Background(), grp.ID, "大家早上好", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	if calledTarget != "tangbao" {
		t.Fatalf("expected admin tangbao to be called, got %q", calledTarget)
	}
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages (user + reply), got %d", len(msgs))
	}
	if msgs[1].Sender != "tangbao" || msgs[1].Content != "主理包子收到指令" {
		t.Fatalf("unexpected reply message: %+v", msgs[1])
	}
}

func TestDirectMentionRoute(t *testing.T) {
	store := newTestStore(t)
	grp := sampleGroup()
	if err := store.Create(grp); err != nil {
		t.Fatal(err)
	}

	var calledTarget BaoziID
	runner := TurnRunnerFunc(func(ctx context.Context, req TurnRequest, onDelta func(string)) (TurnResult, error) {
		calledTarget = req.TargetBaozi
		return TurnResult{
			Content:      "coder 处理完成",
			InputTokens:  15,
			OutputTokens: 25,
			StopReason:   "stop",
		}, nil
	})

	svc := NewService(store, runner, nil, sampleNames, DefaultConfig())

	msgs, err := svc.SendMessage(context.Background(), grp.ID, "请 @研发搭档 编写一个测试用例", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	if calledTarget != "coder" {
		t.Fatalf("expected direct mention to call coder, got %q", calledTarget)
	}
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(msgs))
	}
	if msgs[1].Sender != "coder" {
		t.Fatalf("expected sender coder, got %q", msgs[1].Sender)
	}
}

func TestMutualMentionHandoff(t *testing.T) {
	store := newTestStore(t)
	grp := sampleGroup()
	if err := store.Create(grp); err != nil {
		t.Fatal(err)
	}

	var sequence []BaoziID
	runner := TurnRunnerFunc(func(ctx context.Context, req TurnRequest, onDelta func(string)) (TurnResult, error) {
		sequence = append(sequence, req.TargetBaozi)
		switch req.TargetBaozi {
		case "tangbao":
			return TurnResult{
				Content:      "我已经规划好任务，请 @研发搭档 实现后端逻辑",
				InputTokens:  10,
				OutputTokens: 20,
				StopReason:   "stop",
			}, nil
		case "coder":
			return TurnResult{
				Content:      "后端代码已编写完毕，请 @代码审查员 帮忙 Review",
				InputTokens:  20,
				OutputTokens: 30,
				StopReason:   "stop",
			}, nil
		case "reviewer":
			return TurnResult{
				Content:      "代码审查全部通过，无需再交接。",
				InputTokens:  15,
				OutputTokens: 15,
				StopReason:   "stop",
			}, nil
		default:
			return TurnResult{Content: "ok"}, nil
		}
	})

	svc := NewService(store, runner, nil, sampleNames, DefaultConfig())

	msgs, err := svc.SendMessage(context.Background(), grp.ID, "请开始重构用户模块", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(sequence) != 3 || sequence[0] != "tangbao" || sequence[1] != "coder" || sequence[2] != "reviewer" {
		t.Fatalf("unexpected call sequence: %v", sequence)
	}
	if len(msgs) != 4 { // 1 user + 3 assistants
		t.Fatalf("expected 4 messages, got %d", len(msgs))
	}
	if msgs[1].Sender != "tangbao" || msgs[2].Sender != "coder" || msgs[3].Sender != "reviewer" {
		t.Fatalf("unexpected message senders: %+v", msgs)
	}
}

func TestRelayDepthCircuitBreaker(t *testing.T) {
	store := newTestStore(t)
	grp := sampleGroup()
	if err := store.Create(grp); err != nil {
		t.Fatal(err)
	}

	stepCount := 0
	runner := TurnRunnerFunc(func(ctx context.Context, req TurnRequest, onDelta func(string)) (TurnResult, error) {
		stepCount++
		if req.TargetBaozi == "tangbao" {
			return TurnResult{Content: fmt.Sprintf("主理包子回话 (%d)，交给 @coder", stepCount)}, nil
		}
		return TurnResult{Content: fmt.Sprintf("coder 回话 (%d)，交给 @tangbao", stepCount)}, nil
	})

	cfg := DefaultConfig()
	cfg.MaxRelayDepth = 6
	svc := NewService(store, runner, nil, sampleNames, cfg)

	msgs, err := svc.SendMessage(context.Background(), grp.ID, "乒乓互调测试", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Should stop at max depth = 6, plus 1 system notice
	if stepCount != 6 {
		t.Fatalf("expected exactly 6 turn steps before breaker, got %d", stepCount)
	}

	lastMsg := msgs[len(msgs)-1]
	if lastMsg.Role != "system" || !strings.Contains(lastMsg.Content, "最大接力深度") {
		t.Fatalf("expected breaker system notice, got: %+v", lastMsg)
	}
}

func TestTokenBudgetCap(t *testing.T) {
	store := newTestStore(t)
	grp := sampleGroup()
	if err := store.Create(grp); err != nil {
		t.Fatal(err)
	}

	stepCount := 0
	runner := TurnRunnerFunc(func(ctx context.Context, req TurnRequest, onDelta func(string)) (TurnResult, error) {
		stepCount++
		// Each step produces 500 tokens and queues another member.
		next := "@reviewer"
		if req.TargetBaozi == "reviewer" {
			next = "@coder"
		}
		return TurnResult{
			Content:      "请 " + next + " 继续审查",
			InputTokens:  200,
			OutputTokens: 300,
			StopReason:   "stop",
		}, nil
	})

	cfg := DefaultConfig()
	cfg.MaxTurnTokens = 900 // After 2 steps (1000 tokens), should exceed 900 and cap
	svc := NewService(store, runner, nil, sampleNames, cfg)

	msgs, err := svc.SendMessage(context.Background(), grp.ID, "预算上限测试", nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	if stepCount > 2 {
		t.Fatalf("expected at most 2 steps before budget cap reached, got %d", stepCount)
	}

	lastMsg := msgs[len(msgs)-1]
	if lastMsg.Role != "system" || !strings.Contains(lastMsg.Content, "Token 预算上限") {
		t.Fatalf("expected budget cap system notice, got: %+v", lastMsg)
	}
}

func TestStopAllCancellation(t *testing.T) {
	store := newTestStore(t)
	grp := sampleGroup()
	if err := store.Create(grp); err != nil {
		t.Fatal(err)
	}

	var stoppedBaozi BaoziID
	stopper := func(groupID string, baoziID BaoziID) {
		stoppedBaozi = baoziID
	}

	blockChan := make(chan struct{})
	entered := make(chan struct{})

	runner := TurnRunnerFunc(func(ctx context.Context, req TurnRequest, onDelta func(string)) (TurnResult, error) {
		close(entered)
		select {
		case <-ctx.Done():
			return TurnResult{}, ctx.Err()
		case <-blockChan:
			return TurnResult{Content: "finished"}, nil
		}
	})

	svc := NewService(store, runner, stopper, sampleNames, DefaultConfig())

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = svc.SendMessage(context.Background(), grp.ID, "长时间任务", nil, nil)
	}()

	<-entered
	if !svc.IsRunning(grp.ID) {
		t.Fatal("expected service to be running")
	}
	if svc.ActiveSpeaker(grp.ID) != "tangbao" {
		t.Fatalf("expected active speaker tangbao, got %q", svc.ActiveSpeaker(grp.ID))
	}

	svc.StopAll(grp.ID)
	wg.Wait()

	if svc.IsRunning(grp.ID) {
		t.Fatal("expected service to stop running after StopAll")
	}
	if stoppedBaozi != "tangbao" {
		t.Fatalf("expected stopper called for tangbao, got %q", stoppedBaozi)
	}
}

func TestGroupPromptIncludesSharedContextAndHistory(t *testing.T) {
	grp := sampleGroup()
	names := sampleNames()
	trigger := GroupMessage{
		Sender:  SenderUser,
		Content: "请评估此架构改动",
	}
	recent := []GroupMessage{
		{Sender: SenderUser, Content: "上一轮提问"},
		{Sender: "coder", Content: "上一轮回复，无须改动"},
	}
	summary := "• 用户: 初始化项目"

	l4Prompt := BuildTrailingUserPrompt(grp, "tangbao", names, trigger, recent, summary)

	// L4 must contain group context and recent history
	if !strings.Contains(l4Prompt, "[群组协作上下文]") {
		t.Fatal("L4 prompt missing group context header")
	}
	if !strings.Contains(l4Prompt, "测试研发群") {
		t.Fatal("L4 prompt missing group name")
	}
	if !strings.Contains(l4Prompt, "主理包子：糖包 (@tangbao)") {
		t.Fatal("L4 prompt missing admin info")
	}
	if !strings.Contains(l4Prompt, "[前期群聊摘要]") || !strings.Contains(l4Prompt, "初始化项目") {
		t.Fatal("L4 prompt missing summary")
	}
	if !strings.Contains(l4Prompt, "上一轮回复，无须改动") {
		t.Fatal("L4 prompt missing recent message content")
	}
	if !strings.Contains(l4Prompt, "来自 [用户]:\n请评估此架构改动") {
		t.Fatal("L4 prompt missing trigger message")
	}

}

func TestConsecutiveGroupRequestsShareRenderedHistory(t *testing.T) {
	g := Group{Name: "讨论", AdminID: "a", Members: []BaoziID{"a"}}
	one := GroupMessage{MsgID: "first", Sender: SenderUser, Content: "先检查目录"}
	two := GroupMessage{MsgID: "second", Sender: "a", Content: "已检查"}
	first := BuildTrailingUserPrompt(g, "a", nil, one, nil, "")
	next := BuildTrailingUserPrompt(g, "a", nil, two, []GroupMessage{one, two}, "")
	prefix, ok := strings.CutSuffix(first, "\n请回应最后一条消息。")
	if !ok || !strings.HasPrefix(next, prefix) {
		t.Fatal("promoting a trigger into history rewrote the cached prefix")
	}
}

func TestPersistenceRoundtrip(t *testing.T) {
	store := newTestStore(t)
	grp := sampleGroup()
	if err := store.Create(grp); err != nil {
		t.Fatal(err)
	}

	// Read group
	g2, err := store.Get(grp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g2.Name != grp.Name || len(g2.Members) != 3 || g2.AdminID != "tangbao" {
		t.Fatalf("group metadata mismatch: %+v", g2)
	}

	// Append messages
	m1 := GroupMessage{
		MsgID:     "msg-1",
		GroupID:   grp.ID,
		Sender:    SenderUser,
		Role:      "user",
		Content:   "任务启动",
		Mentions:  []BaoziID{"coder"},
		CreatedAt: time.Now().UTC(),
	}
	m2 := GroupMessage{
		MsgID:        "msg-2",
		GroupID:      grp.ID,
		Sender:       "coder",
		Role:         "assistant",
		Content:      "收到，准备执行",
		ReplyTo:      "msg-1",
		InputTokens:  100,
		OutputTokens: 200,
		RelayDepth:   1,
		StopReason:   "stop",
		Tools:        []sessionlog.ToolActivity{{ID: "read-1", Name: "read", Status: "completed", Output: "read result"}},
		CreatedAt:    time.Now().UTC().Add(time.Second),
	}

	if err := store.AppendMessage(m1); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendMessage(m2); err != nil {
		t.Fatal(err)
	}

	// Read messages back
	msgs, err := store.ListMessages(grp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(msgs))
	}
	if msgs[0].MsgID != "msg-1" || msgs[0].Role != "user" || len(msgs[0].Mentions) != 1 || msgs[0].Mentions[0] != "coder" {
		t.Fatalf("msg-1 mismatch: %+v", msgs[0])
	}
	if msgs[1].MsgID != "msg-2" || msgs[1].Sender != "coder" || msgs[1].Role != "assistant" || msgs[1].Content != "收到，准备执行" ||
		msgs[1].RelayDepth != 1 || msgs[1].InputTokens != 100 || msgs[1].OutputTokens != 200 ||
		len(msgs[1].Tools) != 1 || msgs[1].Tools[0].Output != "read result" {
		t.Fatalf("msg-2 mismatch: %+v", msgs[1])
	}

	// List groups
	groups, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].ID != grp.ID {
		t.Fatalf("expected 1 group in list, got %+v", groups)
	}

	// Delete group
	if err := store.Delete(grp.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(grp.ID); err == nil {
		t.Fatal("expected error getting deleted group")
	}
}

func TestRoomPolicyAndQuotedMentions(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.Instructions, g.MaxRelayDepth = "先检查范围", 1
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}
	var called []string
	svc := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		called = append(called, req.TargetBaozi)
		if !strings.Contains(BuildTrailingUserPrompt(req.Group, req.TargetBaozi, nil, req.TriggerMessage, nil, ""), g.Instructions) {
			t.Fatal("missing room instructions")
		}
		return TurnResult{Content: "请 @coder 处理"}, nil
	}), nil, sampleNames, DefaultConfig())
	_, err := svc.SendMessage(context.Background(), g.ID, "> 之前找了 @reviewer\n\n开始", nil, nil)
	if err != nil || len(called) != 1 || called[0] != g.AdminID {
		t.Fatalf("targets %v error %v", called, err)
	}
}

func TestRoutingModesAndRecentWindow(t *testing.T) {
	store := newTestStore(t)

	// 1. mention_only: @coder runs directly, reply @reviewer does NOT relay
	gMention := sampleGroup()
	gMention.ID = "room-mention"
	gMention.RoutingMode = RoutingMentionOnly
	if err := store.Create(gMention); err != nil {
		t.Fatal(err)
	}
	var mentionCalled []string
	svcMention := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		mentionCalled = append(mentionCalled, req.TargetBaozi)
		prompt := BuildTrailingUserPrompt(req.Group, req.TargetBaozi, nil, req.TriggerMessage, nil, "")
		if !strings.Contains(prompt, "仅 @直达") {
			t.Fatalf("expected mention_only rule in prompt, got:\n%s", prompt)
		}
		return TurnResult{Content: "请 @reviewer 继续"}, nil
	}), nil, sampleNames, DefaultConfig())
	if _, err := svcMention.SendMessage(context.Background(), gMention.ID, "@coder 看下这个", nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(mentionCalled) != 1 || mentionCalled[0] != "coder" {
		t.Fatalf("mention_only expected only [coder], got %v", mentionCalled)
	}

	// 2. all: un-mentioned message triggers all members in order; RecentWindow=2 limits history
	gAll := sampleGroup()
	gAll.ID = "room-all"
	gAll.RoutingMode = RoutingAllMembers
	gAll.RecentWindow = 2
	if err := store.Create(gAll); err != nil {
		t.Fatal(err)
	}
	var allCalled []string
	var maxRecent int
	svcAll := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		allCalled = append(allCalled, req.TargetBaozi)
		if len(req.RecentMessages) > maxRecent {
			maxRecent = len(req.RecentMessages)
		}
		return TurnResult{Content: "收到"}, nil
	}), nil, sampleNames, DefaultConfig())
	if _, err := svcAll.SendMessage(context.Background(), gAll.ID, "大家同步一下进度", nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(allCalled) != len(gAll.Members) {
		t.Fatalf("all mode expected %d calls, got %v", len(gAll.Members), allCalled)
	}
	if maxRecent > 2 {
		t.Fatalf("expected RecentWindow=2, got %d messages", maxRecent)
	}

	// 3. Validate rejects invalid routing mode or window
	bad := sampleGroup()
	bad.ID = "room-bad"
	bad.RoutingMode = "invalid"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for invalid routing mode")
	}
	bad.RoutingMode = RoutingAdmin
	bad.RecentWindow = 999
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for invalid recent window")
	}
	bad.RecentWindow = 12
	bad.MaxRespondersPerTurn = 99
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for invalid max responders per turn")
	}
	bad.MaxRespondersPerTurn = 2
	bad.MaxTurnTokens = 999999
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for invalid max turn tokens")
	}
}

func TestGroupSharedContextAndWorkingDirPersistenceAndInjection(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.ID = "room-context"
	g.SharedContext = "项目：糖包原生桌面端\n技术栈：Go 1.24 + MyGo\n约束：所有异步操作必须取消安全"
	g.WorkingDir = "/workspace/tangbao"
	g.RecentWindow = 2
	g.MaxRespondersPerTurn = 3
	g.MaxTurnTokens = 64000
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}

	loaded, err := store.Get(g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SharedContext != g.SharedContext || loaded.WorkingDir != g.WorkingDir ||
		loaded.RecentWindow != 2 || loaded.MaxRespondersPerTurn != 3 || loaded.MaxTurnTokens != 64000 {
		t.Fatalf("persisted group mismatch: %+v", loaded)
	}

	recent := []GroupMessage{
		{Sender: SenderUser, Content: "msg-1-old"},
		{Sender: "coder", Content: "msg-2-mid"},
		{Sender: "reviewer", Content: "msg-3-latest"},
	}
	prompt := BuildTrailingUserPrompt(loaded, "coder", sampleNames(), GroupMessage{Sender: SenderUser, Content: "请给方案"}, recent, "")
	if !strings.Contains(prompt, "[群组共享上下文]") || !strings.Contains(prompt, "技术栈：Go 1.24 + MyGo") {
		t.Fatalf("expected shared context injected into prompt, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "工作目录：/workspace/tangbao") {
		t.Fatalf("expected working dir injected into prompt, got:\n%s", prompt)
	}
	if strings.Contains(prompt, "msg-1-old") {
		t.Fatalf("expected RecentWindow=2 to trim oldest message in prompt, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "msg-2-mid") || !strings.Contains(prompt, "msg-3-latest") {
		t.Fatalf("expected latest 2 messages retained in prompt, got:\n%s", prompt)
	}
}

func TestGroupMaxRespondersPerTurnAndPerGroupTokenBudget(t *testing.T) {
	store := newTestStore(t)

	// 1. MaxRespondersPerTurn caps RoutingAllMembers across 3 members at 2 replies.
	gCap := sampleGroup()
	gCap.ID = "room-cap"
	gCap.RoutingMode = RoutingAllMembers
	gCap.MaxRespondersPerTurn = 2
	if err := store.Create(gCap); err != nil {
		t.Fatal(err)
	}
	var called []BaoziID
	svcCap := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		called = append(called, req.TargetBaozi)
		return TurnResult{Content: "已完成"}, nil
	}), nil, sampleNames, DefaultConfig())
	msgs, err := svcCap.SendMessage(context.Background(), gCap.ID, "大家给建议", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(called) != 2 {
		t.Fatalf("expected exactly 2 responders due to MaxRespondersPerTurn=2, got %v", called)
	}
	last := msgs[len(msgs)-1]
	if last.Role != "system" || !strings.Contains(last.Content, "单轮最多回复数上限") {
		t.Fatalf("expected max responders system notice, got %+v", last)
	}

	// 2. Per-group MaxTurnTokens overrides default config budget.
	gBudget := sampleGroup()
	gBudget.ID = "room-budget"
	gBudget.MaxTurnTokens = 400
	if err := store.Create(gBudget); err != nil {
		t.Fatal(err)
	}
	steps := 0
	svcBudget := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		steps++
		return TurnResult{Content: "交给 @coder", InputTokens: 300, OutputTokens: 150}, nil
	}), nil, sampleNames, DefaultConfig())
	msgs, err = svcBudget.SendMessage(context.Background(), gBudget.ID, "测试预算", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if steps != 1 {
		t.Fatalf("expected 1 step before per-group 400-token cap, got %d", steps)
	}
	last = msgs[len(msgs)-1]
	if last.Role != "system" || !strings.Contains(last.Content, "Token 预算上限（400）") {
		t.Fatalf("expected per-group token budget notice, got %+v", last)
	}
}

func TestParseMentionsAtAllAndDeduplication(t *testing.T) {
	members := []BaoziID{"tangbao", "coder", "reviewer"}
	names := sampleNames()
	got := ParseMentions("请 @all 同步看下", members, names, "tangbao")
	if len(got) != 2 || got[0] != "coder" || got[1] != "reviewer" {
		t.Fatalf("expected @all to expand excluding self, got %v", got)
	}
	gotZh := ParseMentions("@全体 开始评审", members, names, "")
	if len(gotZh) != 3 || gotZh[0] != "tangbao" || gotZh[2] != "reviewer" {
		t.Fatalf("expected @全体 to expand all members in order, got %v", gotZh)
	}
}

func TestFanOutIndependentOfMaxRelayDepthAndErrorResilience(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.ID = "room-fanout"
	g.RoutingMode = RoutingAllMembers
	g.MaxRelayDepth = 2
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}
	var visited []BaoziID
	svc := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		visited = append(visited, req.TargetBaozi)
		if req.TargetBaozi == "coder" {
			return TurnResult{}, errors.New("temporary timeout")
		}
		return TurnResult{Content: "done by " + req.TargetBaozi}, nil
	}), nil, sampleNames, DefaultConfig())
	msgs, err := svc.SendMessage(context.Background(), g.ID, "全员同步执行", nil, nil)
	if err != nil {
		t.Fatalf("expected turn to recover from single member error, got %v", err)
	}
	if len(visited) != 3 || visited[0] != "tangbao" || visited[1] != "coder" || visited[2] != "reviewer" {
		t.Fatalf("expected all 3 depth-1 members visited despite MaxRelayDepth=2 and coder error, got %v", visited)
	}
	hasErrNotice := false
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(m.Content, "执行异常") {
			hasErrNotice = true
		}
	}
	if !hasErrNotice {
		t.Fatal("expected system error notice recorded for failed member")
	}
}

func TestSkipCurrentSpeakerAndMidTurnSteer(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.ID = "room-steer"
	g.RoutingMode = RoutingAllMembers
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}

	startedFirst := make(chan struct{})
	var mu sync.Mutex
	var prompts []string
	var speakers []BaoziID
	var svc *Service
	svc = NewService(store, TurnRunnerFunc(func(ctx context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		mu.Lock()
		speakers = append(speakers, req.TargetBaozi)
		mu.Unlock()
		if req.TargetBaozi == "tangbao" {
			close(startedFirst)
			<-ctx.Done()
			return TurnResult{}, ctx.Err()
		}
		prompt := BuildTrailingUserPrompt(req.Group, req.TargetBaozi, sampleNames(), req.TriggerMessage, req.RecentMessages, req.Summary)
		mu.Lock()
		prompts = append(prompts, prompt)
		mu.Unlock()
		return TurnResult{Content: "ack " + req.TargetBaozi}, nil
	}), nil, sampleNames, DefaultConfig())

	done := make(chan error, 1)
	go func() {
		_, err := svc.SendMessage(context.Background(), g.ID, "开始", nil, nil)
		done <- err
	}()
	<-startedFirst
	if err := svc.Steer(g.ID, agent.Message{Content: "补充：@reviewer 请优先检查并发安全"}); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if !svc.SkipCurrentSpeaker(g.ID) {
		t.Fatal("expected SkipCurrentSpeaker to return true while running")
	}
	if err := <-done; err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(speakers) < 3 {
		t.Fatalf("expected subsequent speakers + steered target to run after skip, got %v", speakers)
	}
	foundSteer := false
	for _, p := range prompts {
		if strings.Contains(p, "补充：@reviewer 请优先检查并发安全") {
			foundSteer = true
		}
	}
	if !foundSteer {
		t.Fatalf("expected steered instruction in downstream prompts, got %v", prompts)
	}
}

func TestBuildTrailingUserPromptDeduplicatesLatestTrigger(t *testing.T) {
	g := sampleGroup()
	trigger := GroupMessage{MsgID: "m2", Sender: SenderUser, Content: "请修复唯一触发消息"}
	recent := []GroupMessage{
		{MsgID: "m1", Sender: "coder", Content: "历史消息"},
		trigger,
	}
	prompt := BuildTrailingUserPrompt(g, "tangbao", sampleNames(), trigger, recent, "")
	if count := strings.Count(prompt, "请修复唯一触发消息"); count != 1 {
		t.Fatalf("expected trigger content exactly once in prompt, got count=%d:\n%s", count, prompt)
	}
	if !strings.Contains(prompt, "历史消息") {
		t.Fatalf("expected prior history retained:\n%s", prompt)
	}
}

func TestGroupSteerInjectsActiveSpeakerLiveAndFallsBack(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.ID = "room-live-steer"
	g.RoutingMode = RoutingAdmin
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}

	inSpeaker := make(chan struct{})
	releaseSpeaker := make(chan struct{})
	var mu sync.Mutex
	var speakers []BaoziID
	var liveDelivered []string

	svc := NewService(store, TurnRunnerFunc(func(ctx context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		mu.Lock()
		speakers = append(speakers, req.TargetBaozi)
		count := len(speakers)
		mu.Unlock()
		if count == 1 {
			close(inSpeaker)
			<-releaseSpeaker
		}
		return TurnResult{Content: "reply-" + req.TargetBaozi}, nil
	}), nil, sampleNames, DefaultConfig())

	failNext := false
	svc.SetMemberSteerer(func(groupID string, baoziID BaoziID, input agent.Message) error {
		mu.Lock()
		defer mu.Unlock()
		if failNext {
			return errors.New("active session finishing")
		}
		liveDelivered = append(liveDelivered, baoziID+":"+input.Content)
		return nil
	})

	done := make(chan error, 1)
	go func() {
		_, err := svc.SendMessage(context.Background(), g.ID, "开始分析", nil, nil)
		done <- err
	}()

	<-inSpeaker
	// 1. Live injection into active speaker (tangbao) should not re-queue tangbao redundantly.
	if err := svc.Steer(g.ID, agent.Message{Content: "顺便检查边界条件"}); err != nil {
		t.Fatalf("live steer failed: %v", err)
	}
	// 2. When MemberSteerer returns an error, router must fall back to queueing tangbao.
	mu.Lock()
	failNext = true
	mu.Unlock()
	if err := svc.Steer(g.ID, agent.Message{Content: "再补充一个例子"}); err != nil {
		t.Fatalf("fallback steer failed: %v", err)
	}
	close(releaseSpeaker)

	if err := <-done; err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(liveDelivered) != 1 || liveDelivered[0] != "tangbao:顺便检查边界条件" {
		t.Fatalf("liveDelivered = %v", liveDelivered)
	}
	if len(speakers) != 2 || speakers[0] != "tangbao" || speakers[1] != "tangbao" {
		t.Fatalf("expected 1 initial turn + 1 fallback queued turn (no duplicate for live-delivered steer), got %v", speakers)
	}
}

func TestGroupSteerPrioritizedAheadOfAutoRelayAndAtomicExit(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.ID = "room-priority"
	g.RoutingMode = RoutingAdmin
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}

	inFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var speakers []BaoziID

	svc := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		mu.Lock()
		speakers = append(speakers, req.TargetBaozi)
		mu.Unlock()
		if req.TargetBaozi == "tangbao" {
			close(inFirst)
			<-releaseFirst
			// Auto-relay to @coder
			return TurnResult{Content: "请 @coder 跟进"}, nil
		}
		return TurnResult{Content: "done " + req.TargetBaozi}, nil
	}), nil, sampleNames, DefaultConfig())

	done := make(chan error, 1)
	go func() {
		_, err := svc.SendMessage(context.Background(), g.ID, "开始", nil, nil)
		done <- err
	}()
	<-inFirst

	// User steers @reviewer while tangbao is speaking (and about to auto-relay @coder).
	if err := svc.Steer(g.ID, agent.Message{Content: "@reviewer 先看这个紧急问题"}); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	close(releaseFirst)

	if err := <-done; err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(speakers) != 3 || speakers[0] != "tangbao" || speakers[1] != "reviewer" || speakers[2] != "coder" {
		t.Fatalf("expected user steer @reviewer prioritized ahead of auto-relay @coder, got %v", speakers)
	}
}

func TestGroupInflightSteerNotDroppedAtExitBoundary(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.ID = "room-exit-race"
	g.RoutingMode = RoutingAdmin
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}

	inSpeaker := make(chan struct{})
	releaseSpeaker := make(chan struct{})
	steererEntered := make(chan struct{})
	releaseSteerer := make(chan struct{})
	var mu sync.Mutex
	var speakers []BaoziID

	svc := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		mu.Lock()
		speakers = append(speakers, req.TargetBaozi)
		first := len(speakers) == 1
		mu.Unlock()
		if first {
			close(inSpeaker)
			<-releaseSpeaker
		}
		return TurnResult{Content: "done"}, nil
	}), nil, sampleNames, DefaultConfig())

	svc.SetMemberSteerer(func(_ string, _ BaoziID, _ agent.Message) error {
		close(steererEntered)
		<-releaseSteerer
		// Simulate active speaker finished while steerer was in-flight -> fall back to queue.
		return errors.New("speaker already done")
	})

	done := make(chan error, 1)
	go func() {
		_, err := svc.SendMessage(context.Background(), g.ID, "第一轮", nil, nil)
		done <- err
	}()
	<-inSpeaker

	steerErr := make(chan error, 1)
	go func() {
		steerErr <- svc.Steer(g.ID, agent.Message{Content: "压哨补充"})
	}()
	<-steererEntered
	// Release speaker BEFORE steerer returns so SendInput hits empty queue while Steer is in-flight!
	close(releaseSpeaker)
	time.Sleep(20 * time.Millisecond)
	close(releaseSteerer)

	if err := <-steerErr; err != nil {
		t.Fatalf("Steer returned error: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("SendMessage error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(speakers) != 2 {
		t.Fatalf("expected in-flight steer to be awaited and executed before exit, got speakers=%v", speakers)
	}
}

// Scenario 7 (docs/personal-agent-conversation.md):
// 群聊中纠正当前成员，同时另一成员返回旧结果 -> 纠正作用于预期成员和任务；不会重复派工或覆盖最新要求。
func TestAcceptanceScenario7_GroupCorrectionSuppressesDuplicateAndStaleOverride(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.ID = "room-scenario-7"
	g.RoutingMode = RoutingAdmin
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}

	inTangbao := make(chan struct{})
	releaseTangbao := make(chan struct{})
	var mu sync.Mutex
	var speakers []BaoziID
	var coderPrompt string

	svc := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		mu.Lock()
		speakers = append(speakers, req.TargetBaozi)
		callNo := len(speakers)
		mu.Unlock()

		if req.TargetBaozi == "tangbao" && callNo == 1 {
			close(inTangbao)
			<-releaseTangbao
			// Stale pre-correction result mentioning @coder (which user already corrected!).
			return TurnResult{Content: "本周旧版数据整理完成，请 @coder 按本周数据发送"}, nil
		}
		if req.TargetBaozi == "coder" {
			prompt := BuildTrailingUserPrompt(req.Group, req.TargetBaozi, sampleNames(), req.TriggerMessage, req.RecentMessages, req.Summary)
			mu.Lock()
			coderPrompt = prompt
			mu.Unlock()
			return TurnResult{Content: "已按上周数据整理草稿（未发送）"}, nil
		}
		return TurnResult{Content: "done"}, nil
	}), nil, sampleNames, DefaultConfig())

	done := make(chan error, 1)
	go func() {
		_, err := svc.SendMessage(context.Background(), g.ID, "整理本周进展", nil, nil)
		done <- err
	}()
	<-inTangbao

	// User corrects @coder mid-run (and simulates duplicate delivery with same MsgID).
	steer := agent.Message{Content: "@coder 改成上周数据，先别发", MsgID: "grp-steer-7"}
	if err := svc.Steer(g.ID, steer); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if err := svc.Steer(g.ID, steer); err != nil {
		t.Fatalf("duplicate Steer: %v", err)
	}
	close(releaseTangbao)

	if err := <-done; err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	// Expected: tangbao finishes once, coder runs ONCE (NOT twice despite stale @coder mention!).
	if len(speakers) != 2 || speakers[0] != "tangbao" || speakers[1] != "coder" {
		t.Fatalf("speakers = %v, want [tangbao coder] (no duplicate dispatch)", speakers)
	}
	// Verify coder's prompt places the user's latest correction AFTER tangbao's stale reply.
	staleIdx := strings.Index(coderPrompt, "本周旧版数据整理完成")
	corrIdx := strings.LastIndex(coderPrompt, "@coder 改成上周数据，先别发")
	if staleIdx < 0 || corrIdx < 0 || corrIdx <= staleIdx {
		t.Fatalf("user correction was overwritten by stale reply in prompt:\n%s", coderPrompt)
	}
}

func TestGroupRoutingAllMembersSteerDoesNotDuplicateQueuedMembers(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.ID = "room-all-steer"
	g.RoutingMode = RoutingAllMembers
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}

	inFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var speakers []BaoziID

	svc := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		mu.Lock()
		speakers = append(speakers, req.TargetBaozi)
		first := len(speakers) == 1
		mu.Unlock()
		if first {
			close(inFirst)
			<-releaseFirst
		}
		return TurnResult{Content: "ok " + req.TargetBaozi}, nil
	}), nil, sampleNames, DefaultConfig())
	svc.SetMemberSteerer(func(_ string, _ BaoziID, _ agent.Message) error { return nil })

	done := make(chan error, 1)
	go func() {
		_, err := svc.SendMessage(context.Background(), g.ID, "大家给建议", nil, nil)
		done <- err
	}()
	<-inFirst

	if err := svc.Steer(g.ID, agent.Message{Content: "只写客户端", MsgID: "all-steer-1"}); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	close(releaseFirst)
	if err := <-done; err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(speakers) != 3 || speakers[0] != "tangbao" || speakers[1] != "coder" || speakers[2] != "reviewer" {
		t.Fatalf("expected each member once in RoutingAllMembers after live steer, got %v", speakers)
	}
}

func TestGroupPostSteerMentionsOverridePreSteerText(t *testing.T) {
	store := newTestStore(t)
	g := sampleGroup()
	g.ID = "room-post-steer-mentions"
	g.RoutingMode = RoutingAdmin
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}

	var speakers []BaoziID
	svc := NewService(store, TurnRunnerFunc(func(_ context.Context, req TurnRequest, _ func(string)) (TurnResult, error) {
		speakers = append(speakers, req.TargetBaozi)
		// Content still contains pre-steer "@reviewer", but runner explicitly computed
		// post-steer Mentions = [] (empty, non-nil), so @reviewer must NOT be relayed!
		return TurnResult{
			Content:  "旧段落：请 @reviewer 处理\n\n纠正后：仅保留草稿，无需转交。",
			Mentions: []BaoziID{},
		}, nil
	}), nil, sampleNames, DefaultConfig())

	if _, err := svc.SendMessage(context.Background(), g.ID, "开始", nil, nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if len(speakers) != 1 || speakers[0] != "tangbao" {
		t.Fatalf("pre-steer @reviewer was erroneously relayed: speakers=%v", speakers)
	}
}
