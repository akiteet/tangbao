package acphost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"tangbao/acp"
	"tangbao/agent"
)

func TestACPCancelHelper(t *testing.T) {
	mode := os.Getenv("TANGBAO_ACP_CANCEL_HELPER")
	if mode == "" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(2)
		}
		if req.Method != "session/prompt" {
			continue
		}
		switch mode {
		case "failure":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32000,"message":"provider failed"}}`+"\n", req.ID)
		case "response":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"cancelled"}}`+"\n", req.ID)
		}
	}
	os.Exit(0)
}

func TestACPCancelTerminalProjection(t *testing.T) {
	for _, tc := range []struct {
		name, mode, status, source, frameType string
		shutdown                              bool
	}{
		{"user context cancellation", "hang", "cancelled", "user", agent.FrameError, false},
		{"service shutdown", "hang", "cancelled", "app_exit", agent.FrameError, true},
		{"ACP cancelled response", "response", "cancelled", "user", agent.FrameDone, false},
		{"upstream failure", "failure", "error", "", agent.FrameError, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TANGBAO_ACP_CANCEL_HELPER", tc.mode)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			client, err := acp.New(exe, []string{"-test.run=^TestACPCancelHelper$"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			session := &acpSession{client: client, session: "s"}
			s := &Service{sessions: map[string]*acpSession{"tab": session}}
			frames := make(chan AgentUpdateFrame, 4)
			done := make(chan error, 1)
			go func() {
				done <- s.sendACP(session, "tab", "tab", "hello", nil, wire.Sink(func(f AgentUpdateFrame) error { frames <- f; return nil }), false)
			}()
			if tc.mode == "hang" {
				deadline := time.After(5 * time.Second)
				for {
					session.promptMu.Lock()
					cancel := session.promptCancel
					session.promptMu.Unlock()
					if cancel != nil {
						if tc.shutdown {
							s.mu.Lock()
							s.closing = true
							s.mu.Unlock()
						}
						cancel()
						break
					}
					select {
					case <-deadline:
						t.Fatal("prompt did not start")
					case <-time.After(time.Millisecond):
					}
				}
			}
			var sendErr error
			select {
			case sendErr = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("prompt did not finish")
			}
			if tc.mode == "hang" && !errors.Is(sendErr, context.Canceled) {
				t.Fatalf("cancellation error = %v", sendErr)
			}
			if tc.mode == "failure" && (sendErr == nil || errors.Is(sendErr, context.Canceled)) {
				t.Fatalf("failure error = %v", sendErr)
			}
			if tc.mode == "response" && sendErr != nil {
				t.Fatal(sendErr)
			}
			var terminal AgentUpdateFrame
			close(frames)
			for f := range frames {
				if f.Type == agent.FrameError || f.Type == agent.FrameDone {
					terminal = f
				}
			}
			snapshot, err := s.TaskSnapshot("tab")
			if err != nil {
				t.Fatal(err)
			}
			if terminal.Type != tc.frameType || snapshot.Status != tc.status || terminal.CancelSource != tc.source {
				t.Fatalf("frame = %+v, snapshot = %+v", terminal, snapshot)
			}
			if tc.status == "cancelled" && (terminal.StopReason != "aborted" || terminal.Termination != "cancelled" || snapshot.StopReason != terminal.StopReason || snapshot.Termination != terminal.Termination) {
				t.Fatalf("frame = %+v, snapshot = %+v", terminal, snapshot)
			}
		})
	}
}
