package acphost

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"tangbao/internal/events"
)

func testDeps() Deps {
	return Deps{
		ResolveProjectPath: func(path string) (string, error) {
			if path == "" {
				return "", errors.New("project path required")
			}
			return filepath.Abs(path)
		},
		PersistChoice: func(string, string, string) error { return nil },
		RestoreChoice: func() (string, string, string, error) { return "", "", "", nil },
		Discover:      func(map[string]DetectedAgent) []DetectedAgent { return nil },
		NewNormalizer: func() UpdateNormalizer { return &testNormalizer{} },
	}
}

func newTestService(deps Deps) *Service {
	if deps.ResolveProjectPath == nil {
		deps.ResolveProjectPath = func(path string) (string, error) { return filepath.Abs(path) }
	}
	return NewService(deps)
}

func frameTypes(frames []AgentUpdateFrame) []string {
	out := make([]string, len(frames))
	for i, f := range frames {
		out[i] = f.Type
	}
	return out
}

type testNormalizer struct{ poisoned bool }

func (n *testNormalizer) Normalize(_ string, raw json.RawMessage) (events.Event, bool) {
	var v struct {
		Update struct {
			Kind   string `json:"sessionUpdate"`
			Text   string `json:"text"`
			Output string `json:"rawOutput"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return events.Event{}, false
	}
	if n.poisoned {
		return events.Runtime(events.TextDelta{Text: "poisoned"}), true
	}
	if v.Update.Output != "" {
		return events.Runtime(events.ToolUpdate("tool", "tool", events.ToolStatusPending, v.Update.Output, events.ToolDetails{})), true
	}
	return events.Runtime(events.TextDelta{Text: v.Update.Text}), v.Update.Text != ""
}

type shutdownPermissionRequester struct {
	entered   chan struct{}
	cancelled chan struct{}
	onceEnter sync.Once
	onceDone  sync.Once
}

func (r *shutdownPermissionRequester) PermissionTimeout() time.Duration { return 30 * time.Second }

func (r *shutdownPermissionRequester) RequestPermission(ctx context.Context, _ map[string]string, emit func(string)) (string, error) {
	if emit != nil {
		emit("approval-1")
	}
	r.onceEnter.Do(func() { close(r.entered) })
	<-ctx.Done()
	r.onceDone.Do(func() { close(r.cancelled) })
	return "", ctx.Err()
}

func watcherFrame(t *testing.T, ch <-chan AgentUpdateFrame) AgentUpdateFrame {
	t.Helper()
	select {
	case frame := <-ch:
		return frame
	case <-time.After(time.Second):
		t.Fatal("watcher timed out")
		return AgentUpdateFrame{}
	}
}

type wireNormalizer struct { ACPUpdateNormalizer }

func (n *wireNormalizer) Normalize(sessionID string, raw json.RawMessage) (AgentUpdateFrame, bool) {
	return normalizeWire(&n.ACPUpdateNormalizer, sessionID, raw)
}

func normalizeWire(n UpdateNormalizer, sessionID string, raw json.RawMessage) (AgentUpdateFrame, bool) {
	event, ok := n.Normalize(sessionID, raw)
	return wire.Frame(event), ok
}

func normalizeWireUpdate(sessionID string, raw json.RawMessage) (AgentUpdateFrame, bool) {
	event, ok := NormalizeACPUpdate(sessionID, raw)
	return wire.Frame(event), ok
}
