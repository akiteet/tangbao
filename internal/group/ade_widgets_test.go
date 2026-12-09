package group

import (
	"context"
	"testing"

	"tangbao/internal/events"
)

func TestGroupWidgetsAndADEActionPersistence(t *testing.T) {
	store := NewStore(t.TempDir())
	g := Group{
		ID:      "dev-room",
		Name:    "Dev Room",
		Members: []BaoziID{"tangbao"},
		AdminID: "tangbao",
	}
	if err := store.Create(g); err != nil {
		t.Fatal(err)
	}

	runner := TurnRunnerFunc(func(_ context.Context, _ TurnRequest, _ func(string)) (TurnResult, error) {
		return TurnResult{
			Content: "已派发 ADE 任务",
			Widgets: []events.WidgetRef{{Kind: events.WidgetKindADETask, TaskID: "task-g1", SessionID: "sess-g1"}},
		}, nil
	})
	svc := NewService(store, runner, nil, func() map[BaoziID]string { return map[BaoziID]string{"tangbao": "糖包"} }, DefaultConfig())

	produced, err := svc.SendMessage(context.Background(), g.ID, "请帮我修一下", nil, nil)
	if err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	if len(produced) != 2 || len(produced[1].Widgets) != 1 || produced[1].Widgets[0].TaskID != "task-g1" {
		t.Fatalf("unexpected produced messages: %+v", produced)
	}

	actionMsg, err := svc.AppendADEAction(g.ID, events.ADEActionRecord{
		Actor:     "desktop",
		Kind:      "approve",
		TaskID:    "task-g1",
		SessionID: "sess-g1",
		Brief:     "已批准运行测试",
	})
	if err != nil {
		t.Fatalf("AppendADEAction failed: %v", err)
	}
	if actionMsg.ADEAction == nil || actionMsg.ADEAction.TaskID != "task-g1" || actionMsg.ADEAction.At == 0 {
		t.Fatalf("unexpected actionMsg: %+v", actionMsg)
	}

	msgs, err := store.ListMessages(g.ID)
	if err != nil {
		t.Fatalf("ListMessages failed: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(msgs))
	}
	if len(msgs[1].Widgets) != 1 || msgs[1].Widgets[0].SessionID != "sess-g1" {
		t.Fatalf("persisted widget mismatch: %+v", msgs[1].Widgets)
	}
	if msgs[2].ADEAction == nil || msgs[2].ADEAction.Kind != "approve" || msgs[2].ADEAction.Actor != "desktop" {
		t.Fatalf("persisted ADEAction mismatch: %+v", msgs[2].ADEAction)
	}
}
