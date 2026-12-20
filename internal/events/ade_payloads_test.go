package events

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestADEWidgetAndCardEventsRoundTrip(t *testing.T) {
	widgetEnv := validEnvelope()
	widgetEv, err := New(widgetEnv, WidgetAttached{
		TabID: "companion:tangbao:main",
		MsgID: "call-1",
		Widget: WidgetRef{
			Kind:      WidgetKindADETask,
			TaskID:    "task-101",
			SessionID: "sess-201",
		},
	})
	if err != nil {
		t.Fatalf("New(WidgetAttached) failed: %v", err)
	}
	raw, err := json.Marshal(widgetEv)
	if err != nil {
		t.Fatalf("Marshal(WidgetAttached) failed: %v", err)
	}
	var decodedWidget Event
	if err := json.Unmarshal(raw, &decodedWidget); err != nil {
		t.Fatalf("Unmarshal(WidgetAttached) failed: %v", err)
	}
	if decodedWidget.Type != EventWidgetAttached {
		t.Fatalf("got type %q, want %q", decodedWidget.Type, EventWidgetAttached)
	}
	if !reflect.DeepEqual(decodedWidget.Payload, widgetEv.Payload) {
		t.Fatalf("payload mismatch: got %+v, want %+v", decodedWidget.Payload, widgetEv.Payload)
	}
	if Size(widgetEv) <= 256 {
		t.Fatalf("expected Size(WidgetAttached) > 256, got %d", Size(widgetEv))
	}

	cardEnv := validEnvelope()
	cardEnv.SessionID = ADECardSessionNamespace
	cardEv, err := New(cardEnv, ADECardUpdated{
		CardID:       "task-101:sess-201",
		TaskID:       "task-101",
		SessionID:    "sess-201",
		Version:      7,
		State:        "running",
		SnapshotJSON: `{"taskId":"task-101","state":"running"}`,
	})
	if err != nil {
		t.Fatalf("New(ADECardUpdated) failed: %v", err)
	}
	cardRaw, err := json.Marshal(cardEv)
	if err != nil {
		t.Fatalf("Marshal(ADECardUpdated) failed: %v", err)
	}
	var decodedCard Event
	if err := json.Unmarshal(cardRaw, &decodedCard); err != nil {
		t.Fatalf("Unmarshal(ADECardUpdated) failed: %v", err)
	}
	if decodedCard.Type != EventADECardUpdated || decodedCard.SessionID != ADECardSessionNamespace {
		t.Fatalf("unexpected decoded card event: %+v", decodedCard)
	}
	if !reflect.DeepEqual(decodedCard.Payload, cardEv.Payload) {
		t.Fatalf("card payload mismatch: got %+v, want %+v", decodedCard.Payload, cardEv.Payload)
	}
	if Size(cardEv) <= 256 {
		t.Fatalf("expected Size(ADECardUpdated) > 256, got %d", Size(cardEv))
	}
}

func TestADEEventValidationAndUserSubmittedSource(t *testing.T) {
	if err := (WidgetRef{TaskID: "t1"}).Validate(); err == nil {
		t.Fatal("expected error for WidgetRef missing kind")
	}
	if err := (WidgetRef{Kind: WidgetKindADETask}).Validate(); err == nil {
		t.Fatal("expected error for WidgetRef missing taskId")
	}
	if err := (ADECardUpdated{TaskID: "t1"}).Validate(); err == nil {
		t.Fatal("expected error for ADECardUpdated missing cardId")
	}
	if err := (ADECardUpdated{CardID: "c1", TaskID: "t1", SnapshotJSON: "{bad"}).Validate(); err == nil {
		t.Fatal("expected error for ADECardUpdated invalid snapshotJson")
	}
	if err := (ADEActionRecord{Actor: "desktop", TaskID: "t1"}).Validate(); err == nil {
		t.Fatal("expected error for ADEActionRecord missing kind")
	}
	if err := (ADEActionRecord{Actor: "desktop", Kind: "approve"}).Validate(); err == nil {
		t.Fatal("expected error for ADEActionRecord missing taskId")
	}

	// Backward-compatible UserSubmitted with and without Source.
	ev, err := New(validEnvelope(), UserSubmitted{
		Text:      "hello from mobile",
		MessageID: "msg-42",
		Status:    "accepted",
		Source:    "mobile:iphone",
	})
	if err != nil {
		t.Fatalf("New(UserSubmitted) failed: %v", err)
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("Marshal(UserSubmitted) failed: %v", err)
	}
	var decoded Event
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal(UserSubmitted) failed: %v", err)
	}
	got, ok := decoded.Payload.(UserSubmitted)
	if !ok || got.MessageID != "msg-42" || got.Source != "mobile:iphone" {
		t.Fatalf("unexpected decoded UserSubmitted: %#v", decoded.Payload)
	}

	legacyRaw := `{"type":"user_submitted","sessionId":"s1","sessionKind":"main","runId":"r1","lane":"deep","replyToMsgId":"","companionId":"b1","mentions":[],"seq":1,"payload":{"text":"legacy","messageId":"m0"}}`
	var legacy Event
	if err := json.Unmarshal([]byte(legacyRaw), &legacy); err != nil {
		t.Fatalf("legacy UserSubmitted unmarshal failed: %v", err)
	}
	if p, ok := legacy.Payload.(UserSubmitted); !ok || p.Text != "legacy" || p.MessageID != "m0" || p.Source != "" {
		t.Fatalf("unexpected legacy UserSubmitted: %#v", legacy.Payload)
	}
}
