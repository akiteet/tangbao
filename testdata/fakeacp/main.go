package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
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

func main() {
	fmt.Println("this is malformed")
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req request
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		if req.Method == "" && len(req.ID) > 0 {
			write(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "fake-session", "update": map[string]any{"sessionUpdate": "tool_call", "toolCallId": "tool-1", "title": "Run tool", "status": "completed"}}})
			write(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "fake-session", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "text": "done"}}})
			continue
		}
		switch req.Method {
		case "initialize":
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": 1}})
		case "session/new":
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": "fake-session"}})
			for _, update := range []map[string]any{
				{"sessionUpdate": "agent_message_chunk", "text": "hello"},
				{"sessionUpdate": "agent_thought_chunk", "text": "thinking"},
			} {
				write(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "fake-session", "update": update}})
			}
			write(map[string]any{"jsonrpc": "2.0", "id": "permission-1", "method": "session/request_permission", "params": map[string]any{"sessionId": "fake-session", "toolCall": map[string]any{"toolCallId": "tool-1", "title": "Run tool"}}})
		case "session/cancel":
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		case "session/prompt":
			write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"stopReason": "end_turn"}})
		default:
			if req.Method != "" && len(req.ID) > 0 {
				write(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
			}
		}
	}
}
