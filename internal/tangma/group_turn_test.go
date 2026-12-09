package tangma

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
)

func TestGroupMemberUsesMainPrefixWithoutMainJournal(t *testing.T) {
	requests := make(chan []byte, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- body
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
	}))
	defer server.Close()
	ctx := context.Background()
	dir := t.TempDir()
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
	empty := func() (string, error) { return "", nil }
	svc := NewService(Deps{
		Memory: mem, Index: db, StateDir: dir,
		Start: StartDeps{
			StateDir: dir, SettingsAvailable: true,
			RestoreProvider: func() string { return "provider" },
			Provider: func(string) (ProviderConfig, error) {
				return ProviderConfig{Kind: "responses", BaseURL: server.URL, APIKey: "test-key", Model: "test-model"}, nil
			},
			ProjectInstructions: func(string) (string, error) { return empty() },
			GlobalInstructions:  empty,
			Resources:           func(string) (any, error) { return nil, nil },
			Tools:               func(string) (*agent.Registry, error) { return &agent.Registry{}, nil },
			ComposePrompt:       func(_, _ string, _ []string, _ any) string { return "shared system prefix" },
			NewProvider: func(cfg ProviderConfig, prompt string) agent.Provider {
				return &Provider{Kind: cfg.Kind, BaseURL: cfg.BaseURL, ApiKey: cfg.APIKey, Model: cfg.Model,
					SystemPrompt: prompt, HttpTransport: func() http.RoundTripper { return server.Client().Transport }}
			},
		},
	})
	main, err := MainTabID(DefaultBaoziSlug)
	if err != nil {
		t.Fatal(err)
	}
	started, err := svc.Start(main, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Register(main, started); err != nil {
		t.Fatal(err)
	}
	defer svc.Close(main)
	if err := svc.Send(main, "single chat only", nil, svc.Deps); err != nil {
		t.Fatal(err)
	}
	mainBefore, err := os.ReadFile(started.path)
	if err != nil {
		t.Fatal(err)
	}
	var groupText string
	if err := svc.RunGroupMemberInput(ctx, "room", DefaultBaoziSlug, agent.Message{Content: "[群组协作上下文]\nroom-only", AttachmentText: "attached-file-content", Images: []string{"data:image/png;base64,aW1hZ2U="}}, func(ev events.Event) {
		if ev.SessionID != "group:room" {
			t.Errorf("group run event targeted %q", ev.SessionID)
		}
		if d, ok := ev.Payload.(events.TextDelta); ok {
			groupText += d.Text
		}
	}); err != nil {
		t.Fatal(err)
	}
	if groupText != "ok" {
		t.Fatalf("group delta = %q", groupText)
	}
	mainAfter, err := os.ReadFile(started.path)
	if err != nil || !bytes.Equal(mainBefore, mainAfter) {
		t.Fatalf("group wrote to main journal: %v", err)
	}
	read := func() map[string]json.RawMessage {
		t.Helper()
		select {
		case body := <-requests:
			var req map[string]json.RawMessage
			if err := json.Unmarshal(body, &req); err != nil {
				t.Fatal(err)
			}
			return req
		default:
			t.Fatal("missing runtime request")
			return nil
		}
	}
	mainReq, groupReq := read(), read()
	for _, field := range []string{"instructions", "tools", "prompt_cache_key"} {
		if len(mainReq[field]) == 0 || !bytes.Equal(mainReq[field], groupReq[field]) {
			t.Fatalf("%s prefix changed", field)
		}
	}
	var mainInput, groupInput []json.RawMessage
	if err := json.Unmarshal(mainReq["input"], &mainInput); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(groupReq["input"], &groupInput); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(groupReq["instructions"]), "你是糖包") {
		t.Fatal("frozen persona is missing from the shared instructions")
	}
	if len(groupInput) < 1 || len(mainInput) != len(groupInput) {
		t.Fatalf("unexpected prefix/input sizes: %d / %d", len(mainInput), len(groupInput))
	}
	for i := range groupInput[:len(groupInput)-1] {
		if !bytes.Equal(mainInput[i], groupInput[i]) {
			t.Fatal("member's frozen memory prefix changed")
		}
	}
	tail := string(groupInput[len(groupInput)-1])
	if !strings.Contains(tail, "input_image") || !strings.Contains(tail, "attached-file-content") || !strings.Contains(tail, "room-only") || strings.Contains(string(groupReq["input"]), "single chat only") {
		t.Fatal("group context was not isolated in the trailing user message")
	}
}
