// Command fakesidecar is a minimal fake 糖码 sidecar used by
// pi_engine_test.go. It speaks the same stdio JSONL JSON-RPC 2.0 protocol
// as sidecar/tangma/main.js (ACP-compatible) so the host engine adapter
// can be tested without node or the Pi package. Logs go to stderr only.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func write(value any) {
	data, _ := json.Marshal(value)
	fmt.Println(string(data))
}

const fakeSession = "fake-pi-session"

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req request
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": 1}})
		case "session/new":
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": fakeSession}})
		case "session/prompt":
			// Stream three deltas, then settle the prompt. The cancel
			// test relies on cancel arriving while this goroutine is
			// still streaming.
			go func(id json.RawMessage) {
				for _, chunk := range []map[string]any{
					{"sessionUpdate": "agent_message_chunk", "text": "你好"},
					{"sessionUpdate": "agent_message_chunk", "text": "，"},
					{"sessionUpdate": "agent_message_chunk", "text": "世界"},
				} {
					write(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": fakeSession, "update": chunk}})
					time.Sleep(30 * time.Millisecond)
				}
				write(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
			}(req.ID)
		case "session/cancel":
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		case "shutdown":
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
			return
		default:
			if len(req.ID) > 0 {
				write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
			}
		}
	}
	// stdin EOF is a shutdown signal.
}
