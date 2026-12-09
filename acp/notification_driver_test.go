package acp

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
)

func TestNotificationSequenceWaitDoesNotConsumeQueueCapacity(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var count atomic.Int32
	client := &Client{failed: make(chan struct{}), done: make(chan struct{}), notify: make(chan Notification), notificationHandler: func(Notification) {
		if count.Add(1) == 1 {
			close(entered)
			<-release
		}
	}}
	client.startNotifications()
	defer func() { close(client.failed); <-client.notificationDone }()
	client.enqueueNotification(Notification{Method: "first"})
	<-entered
	chunk := Notification{Method: "session/update", Params: json.RawMessage(`{"sessionId":"other","update":{"sessionUpdate":"agent_message_chunk"}}`)}
	for i := 0; i < notificationQueueLimit; i++ {
		if !client.enqueueNotification(chunk) {
			t.Fatal("queue unexpectedly failed")
		}
	}
	finished := make(chan struct{})
	go func() { client.waitNotifications(); close(finished) }()
	select {
	case <-finished:
		t.Fatal("wait returned before callbacks")
	case <-time.After(50 * time.Millisecond):
	}
	if client.DroppedNotifications() != 0 {
		t.Fatal("wait dropped a queued notification")
	}
	select {
	case <-client.Failed():
		t.Fatal("wait invalidated transport")
	default:
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not finish")
	}
	if got := count.Load(); got != notificationQueueLimit+1 {
		t.Fatalf("callbacks = %d", got)
	}
}

func TestNotificationSequenceWaitForRunningCallbackAfterFailure(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	client := &Client{failed: make(chan struct{}), done: make(chan struct{}), notify: make(chan Notification), notificationHandler: func(Notification) { close(entered); <-release }}
	client.startNotifications()
	client.enqueueNotification(Notification{Method: "first"})
	<-entered
	close(client.failed)
	finished := make(chan struct{})
	go func() { client.waitNotifications(); close(finished) }()
	select {
	case <-finished:
		t.Fatal("wait returned while callback was running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not finish")
	}
	<-client.notificationDone
}
