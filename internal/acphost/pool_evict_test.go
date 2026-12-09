package acphost

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestACPPiStartupHelper runs as a child ACP adapter emitting an unsolicited
// whitespace agent_message_chunk immediately after session/new, matching pi-acp.
func TestACPPiStartupHelper(t *testing.T) {
	if os.Getenv("TANGBAO_PI_STARTUP_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(2)
		}
		switch req.Method {
		case "initialize":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}`+"\n", req.ID)
		case "session/new":
			sid := "pi-s1"
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":%q}}`+"\n", req.ID, sid)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"\n"}}}}`+"\n", sid)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"compact","description":"Compact"}]}}}`+"\n", sid)
		case "session/prompt":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"}}}}`+"\n", req.Params.SessionID)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", req.ID)
		}
	}
	os.Exit(0)
}

func TestStopSessionEvictsEmptyPoolImmediately(t *testing.T) {
	t.Setenv("TANGBAO_MUX_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	deps := testDeps()
	deps.NewNormalizer = nil
	deps.Discover = func(running map[string]DetectedAgent) []DetectedAgent {
		item := DetectedAgent{ID: "mux-test", Label: "MuxTest", Kind: "acp", Available: true, Command: exe, Args: []string{"-test.run=^TestACPMuxAdapter$"}}
		return []DetectedAgent{item}
	}
	cwd := t.TempDir()
	service := newTestService(deps)
	t.Cleanup(func() { _ = service.Close() })

	if _, err := service.StartSession("tab-1", cwd, "mux-test", ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if running := service.runningACPEngines(); len(running) == 0 {
		t.Fatal("expected running engine after StartSession")
	}
	if err := service.StopSession("tab-1"); err != nil {
		t.Fatalf("StopSession: %v", err)
	}

	service.acpMu.Lock()
	poolCount := len(service.acpPools)
	service.acpMu.Unlock()
	if poolCount != 0 {
		t.Fatalf("expected empty acpPools evicted immediately on StopSession, got %d", poolCount)
	}
	if running := service.runningACPEngines(); len(running) != 0 {
		t.Fatalf("expected no running engines after StopSession, got %+v", running)
	}
}

func TestUnsolicitedStartupMessageChunkDroppedOutsidePrompt(t *testing.T) {
	t.Setenv("TANGBAO_PI_STARTUP_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	deps := testDeps()
	deps.NewNormalizer = nil
	deps.Discover = func(running map[string]DetectedAgent) []DetectedAgent {
		return []DetectedAgent{{ID: "pi", Label: "Pi", Kind: "acp", Available: true, Command: exe, Args: []string{"-test.run=^TestACPPiStartupHelper$"}}}
	}
	cwd := t.TempDir()
	service := newTestService(deps)
	t.Cleanup(func() { _ = service.Close() })

	if _, err := service.StartSession("tab-pi", cwd, "pi", ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		meta, _, err := service.SessionCapabilities("tab-pi")
		if err == nil && len(meta.AvailableCommands) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	snap, err := service.TaskSnapshot("tab-pi")
	if err != nil {
		t.Fatalf("TaskSnapshot: %v", err)
	}
	for _, item := range snap.Items {
		if item.Kind == "text" || item.Kind == "assistant" {
			t.Fatalf("unexpected unsolicited text item on startup: %+v", snap.Items)
		}
	}

	// Verify real prompt turn still streams normally.
	if err := service.Send("tab-pi", "hi", nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	found := false
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, err = service.TaskSnapshot("tab-pi")
		if err != nil {
			t.Fatalf("TaskSnapshot after send: %v", err)
		}
		for _, item := range snap.Items {
			if (item.Kind == "text" || item.Kind == "assistant") && strings.TrimSpace(item.Text) == "hello" {
				found = true
				break
			}
		}
		if found {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !found {
		t.Fatalf("expected assistant text 'hello' after prompt, got %+v", snap.Items)
	}
}
