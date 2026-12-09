package events

import (
	"strings"
	"testing"
	"time"
)

func TestWatcherQueueBytesAreBounded(t *testing.T) {
	var dispatcher Dispatcher
	snapshot := TaskSnapshot{TabID: "tab", StreamID: 1}
	snapshot.Advance()
	initial := snapshot.Checkpoint()
	entered, release := make(chan struct{}), make(chan struct{})
	detach := dispatcher.Subscribe(snapshot.StreamID, func(event Event) error {
		if event.Seq == initial.Seq {
			close(entered)
			<-release
		}
		return nil
	}, nil, &initial)
	defer detach()
	defer close(release)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("watcher did not receive initial checkpoint")
	}
	for i := 0; i < 20; i++ {
		event := Runtime(EngineOutput{Text: strings.Repeat("x", 512*1024)})
		snapshot.Advance()
		event = snapshot.Route(event)
		snapshot.Apply(event)
		dispatcher.Publish(snapshot.StreamID, event, snapshot.Checkpoint)
	}
	dispatcher.mu.Lock()
	defer dispatcher.mu.Unlock()
	for watcher := range dispatcher.watchers[snapshot.StreamID] {
		if watcher.bytes > RetainedBytes {
			t.Fatalf("queue retained %d bytes, want at most %d", watcher.bytes, RetainedBytes)
		}
		if watcher.queue[0].event.Type != EventTaskCheckpoint {
			t.Fatalf("queue starts with %s after saturation", watcher.queue[0].event.Type)
		}
	}
}
