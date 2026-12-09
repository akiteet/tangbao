package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestFakeAdapterProtocol(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate test source")
	}
	packageDir, err := filepath.Abs(filepath.Dir(source))
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Dir(packageDir)
	fakeAdapter := filepath.Join(repoRoot, "testdata", "fakeacp")
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(goExe, []string{"run", fakeAdapter}, []string{"GO111MODULE=on", "FAKEACP_TEST=1"})
	if err != nil {
		t.Fatal(err)
	}
	client.cmd.Dir = repoRoot
	var permissionCalls atomic.Int32
	client.SetHandler(func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "session/request_permission" {
			t.Errorf("unexpected server request %q", method)
		}
		permissionCalls.Add(1)
		return map[string]any{"outcome": "selected", "optionId": "allow_once"}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := client.Initialize(ctx, ClientInfo{Name: "test", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.NewSession(ctx, "."); err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]int)
	updates := 0
	for updates < 4 {
		select {
		case notification, ok := <-client.Notifications():
			if !ok {
				t.Fatal("notification channel closed early")
			}
			if notification.Method == "session/update" {
				updates++
				var body struct {
					Update struct {
						Kind string `json:"sessionUpdate"`
					} `json:"update"`
				}
				if err := json.Unmarshal(notification.Params, &body); err != nil {
					t.Fatal(err)
				}
				seen[body.Update.Kind]++
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if seen["agent_message_chunk"] != 2 || seen["agent_thought_chunk"] != 1 || seen["tool_call"] != 1 {
		t.Fatalf("unexpected updates: %#v", seen)
	}
	deadline := time.Now().Add(3 * time.Second)
	for permissionCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if permissionCalls.Load() != 1 {
		t.Fatal("permission request did not reach handler")
	}
	if got := client.Malformed(); got != 1 {
		t.Fatalf("Malformed() = %d, want 1", got)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-client.done:
	case <-time.After(time.Second):
		t.Fatal("adapter process did not exit")
	}
}

type testWriteCloser struct{ bytes.Buffer }

func (w *testWriteCloser) Close() error { return nil }

func TestReadLoopLargeNotificationAfterMalformedLine(t *testing.T) {
	reader, writer := io.Pipe()
	notifications := make(chan Notification, 1)
	client := &Client{
		notify: make(chan Notification),
		done: make(chan struct{}),
		failed: make(chan struct{}),
		notificationHandler: func(notification Notification) { notifications <- notification },
	}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		client.readLoop(reader)
	}()
	defer func() {
		_ = writer.Close()
		_ = reader.Close()
		<-readerDone
	}()

	payload := bytes.Repeat([]byte("x"), 4*1024*1024+1)
	line := append([]byte("invalid json\n{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"text\":\""), payload...)
	line = append(line, []byte("\"}}\n")...)
	writeDone := make(chan error, 1)
	go func() {
		_, err := writer.Write(line)
		writeDone <- err
	}()
	select {
	case notification := <-notifications:
		var params struct {
			Text string `json:"text"`
		}
		if notification.Method != "session/update" {
			t.Fatalf("unexpected method: %s", notification.Method)
		}
		if err := json.Unmarshal(notification.Params, &params); err != nil || !bytes.Equal([]byte(params.Text), payload) {
			t.Fatalf("incorrect notification payload: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("notification not received")
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if got := client.Malformed(); got != 1 {
		t.Fatalf("Malformed() = %d, want 1", got)
	}
	select {
	case <-client.Failed():
		t.Fatal("client invalidated while stream is open")
	default:
	}
}

func TestCancelNotifiesAndCancelsRequests(t *testing.T) {
	stdin := &testWriteCloser{}
	c := &Client{stdin: stdin, requests: make(map[string]map[uint64]context.CancelFunc), done: make(chan struct{})}
	ctx, cancel, _, _ := c.registerRequest(json.RawMessage(`{"sessionId":"one"}`))
	defer cancel()
	other, cancelOther, _, _ := c.registerRequest(json.RawMessage(`{"sessionId":"two"}`))
	defer cancelOther()
	if err := c.Cancel(context.Background(), "one"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("request was not cancelled")
	}
	select {
	case <-other.Done():
		t.Fatal("unrelated request was cancelled")
	default:
	}
	var msg Message
	if err := json.Unmarshal(bytes.TrimSpace(stdin.Bytes()), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Method != "session/cancel" || len(msg.ID) != 0 {
		t.Fatalf("not a cancel notification: %+v", msg)
	}
	var params struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(msg.Params, &params); err != nil || params.SessionID != "one" {
		t.Fatalf("unexpected params: %s", msg.Params)
	}
}

func TestSetModelRPC(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response string
		wantErr  bool
	}{
		{name: "success", response: `"result":{"accepted":true}`},
		{name: "method not found", response: `"error":{"code":-32601,"message":"Method not found"}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requestReader, requestWriter := io.Pipe()
			responseReader, responseWriter := io.Pipe()
			client := &Client{stdin: requestWriter, pending: make(map[string]pendingCall), notify: make(chan Notification), done: make(chan struct{}), failed: make(chan struct{})}
			readerDone := make(chan struct{})
			go func() {
				defer close(readerDone)
				client.readLoop(responseReader)
			}()
			requests := make(chan Message, 1)
			serverErr := make(chan error, 1)
			serverDone := make(chan struct{})
			defer func() {
				// Unblock both peers before waiting, including on assertion failure.
				_ = requestWriter.Close()
				_ = requestReader.Close()
				<-serverDone
				_ = responseWriter.Close()
				<-readerDone
				_ = responseReader.Close()
			}()
			go func() {
				defer close(serverDone)
				scanner := bufio.NewScanner(requestReader)
				if !scanner.Scan() {
					serverErr <- scanner.Err()
					return
				}
				var request Message
				if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
					serverErr <- err
					return
				}
				requests <- request
				_, err := responseWriter.Write([]byte(`{"jsonrpc":"2.0","id":` + string(request.ID) + `,` + tc.response + "}\n"))
				serverErr <- err
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			result, err := client.SetModel(ctx, "session-1", "model-2")
			if tc.wantErr {
				var rpcErr *RPCError
				if !errors.As(err, &rpcErr) || rpcErr.Code != -32601 || rpcErr.Message != "Method not found" {
					t.Fatalf("SetModel error = %v, want method-not-found RPC error", err)
				}
			} else if err != nil || string(result) != `{"accepted":true}` {
				t.Fatalf("SetModel result = %s, error = %v", result, err)
			}
			select {
			case request := <-requests:
				if request.JSONRPC != "2.0" || request.Method != "session/set_model" || len(request.ID) == 0 {
					t.Fatalf("unexpected request: %+v", request)
				}
				var params map[string]string
				if err := json.Unmarshal(request.Params, &params); err != nil || len(params) != 2 || params["sessionId"] != "session-1" || params["modelId"] != "model-2" {
					t.Fatalf("unexpected params: %s", request.Params)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if err := <-serverErr; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestACPStderrRetainsBoundedTail(t *testing.T) {
	client := &Client{}
	want := ""
	for _, size := range []int{0, 17, stderrLimit - 20, 71, 2*stderrLimit + 13, 1, 4093, stderrLimit} {
		chunk := make([]byte, size)
		for i := range chunk { chunk[i] = byte('!' + (i+size)%90) }
		n, err := client.stderr.Write(chunk)
		if err != nil || n != size { t.Fatalf("Write(%d) = %d, %v", size, n, err) }
		want += string(chunk)
		if len(want) > stderrLimit { want = want[len(want)-stderrLimit:] }
		if got := client.Stderr(); got != want { t.Fatalf("diagnostic tail differs after writing %d bytes: got %d bytes, want %d", size, len(got), len(want)) }
	}
	chunk := bytes.Repeat([]byte("diagnostic\n"), 401)
	if allocs := testing.AllocsPerRun(10000, func() { _, _ = client.stderr.Write(chunk) }); allocs != 0 {
		t.Fatalf("long stderr stream allocates storage: %g allocations/write", allocs)
	}
	if got := client.Stderr(); len(got) != stderrLimit || got[len(got)-len(chunk):] != string(chunk) {
		t.Fatal("long stderr stream did not retain exactly the last 64 KiB")
	}
}

func TestInitializeDeclaresFSCapabilities(t *testing.T) {
	requestReader, requestWriter := io.Pipe()
	responseReader, responseWriter := io.Pipe()
	client := &Client{stdin: requestWriter, pending: make(map[string]pendingCall), notify: make(chan Notification), done: make(chan struct{}), failed: make(chan struct{})}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		client.readLoop(responseReader)
	}()
	requests := make(chan Message, 1)
	serverDone := make(chan struct{})
	defer func() {
		_ = requestWriter.Close()
		_ = requestReader.Close()
		<-serverDone
		_ = responseWriter.Close()
		<-readerDone
		_ = responseReader.Close()
	}()
	go func() {
		defer close(serverDone)
		scanner := bufio.NewScanner(requestReader)
		if !scanner.Scan() {
			return
		}
		var req Message
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			return
		}
		requests <- req
		_, _ = responseWriter.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"protocolVersion":1}}` + "\n"))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := client.Initialize(ctx, ClientInfo{Name: "tangbao", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	req := <-requests
	var params struct {
		ClientCapabilities struct {
			FS struct {
				ReadTextFile  bool `json:"readTextFile"`
				WriteTextFile bool `json:"writeTextFile"`
			} `json:"fs"`
		} `json:"clientCapabilities"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		t.Fatal(err)
	}
	if !params.ClientCapabilities.FS.ReadTextFile || !params.ClientCapabilities.FS.WriteTextFile {
		t.Fatalf("clientCapabilities.fs = %+v, want readTextFile=true writeTextFile=true", params.ClientCapabilities.FS)
	}
}

func TestPromptMixedTextAndImageBlocksJSON(t *testing.T) {
	requestReader, requestWriter := io.Pipe()
	responseReader, responseWriter := io.Pipe()
	client := &Client{stdin: requestWriter, pending: make(map[string]pendingCall), notify: make(chan Notification), done: make(chan struct{}), failed: make(chan struct{})}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		client.readLoop(responseReader)
	}()
	requests := make(chan Message, 1)
	serverDone := make(chan struct{})
	defer func() {
		_ = requestWriter.Close()
		_ = requestReader.Close()
		<-serverDone
		_ = responseWriter.Close()
		<-readerDone
		_ = responseReader.Close()
	}()
	go func() {
		defer close(serverDone)
		scanner := bufio.NewScanner(requestReader)
		if !scanner.Scan() {
			return
		}
		var req Message
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			return
		}
		requests <- req
		_, _ = responseWriter.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"stopReason":"end_turn"}}` + "\n"))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	blocks := []PromptBlock{
		{Type: "text", Text: "look at this"},
		{Type: "image", Data: "aGVsbG8=", MimeType: "image/png"},
	}
	if _, err := client.Prompt(ctx, "sess-img", blocks); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	req := <-requests
	if req.Method != "session/prompt" {
		t.Fatalf("method = %q, want session/prompt", req.Method)
	}
	var params struct {
		SessionID string           `json:"sessionId"`
		Prompt    []map[string]any `json:"prompt"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		t.Fatal(err)
	}
	if params.SessionID != "sess-img" || len(params.Prompt) != 2 {
		t.Fatalf("unexpected params: %s", string(req.Params))
	}
	if params.Prompt[0]["type"] != "text" || params.Prompt[0]["text"] != "look at this" {
		t.Fatalf("unexpected text block: %+v", params.Prompt[0])
	}
	if _, hasData := params.Prompt[0]["data"]; hasData {
		t.Fatalf("text block unexpectedly serialized data field: %+v", params.Prompt[0])
	}
	if params.Prompt[1]["type"] != "image" || params.Prompt[1]["data"] != "aGVsbG8=" || params.Prompt[1]["mimeType"] != "image/png" {
		t.Fatalf("unexpected image block: %+v", params.Prompt[1])
	}
	if _, hasText := params.Prompt[1]["text"]; hasText {
		t.Fatalf("image block unexpectedly serialized text field: %+v", params.Prompt[1])
	}
}

func TestACPCloseHelperSleep(t *testing.T) {
	if os.Getenv("TANGBAO_ACP_CLOSE_SLEEP") == "" {
		return
	}
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

func TestClientCloseTerminatesProcessTreeFast(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(exe, []string{"-test.run=^TestACPCloseHelperSleep$"}, []string{"TANGBAO_ACP_CLOSE_SLEEP=1"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	elapsed := time.Since(start)
	select {
	case <-client.Done():
	default:
		t.Fatal("client.Done() not closed after Close()")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Close() took too long: %v", elapsed)
	}
	t.Logf("Client.Close() terminated process tree in %v", elapsed)
}

type blockingWriteCloser struct{ unblock chan struct{} }

func (b *blockingWriteCloser) Write(p []byte) (int, error) {
	<-b.unblock
	return 0, io.ErrClosedPipe
}
func (b *blockingWriteCloser) Close() error {
	select {
	case <-b.unblock:
	default:
		close(b.unblock)
	}
	return nil
}

func TestCloseSessionUsesShortTimeout(t *testing.T) {
	bw := &blockingWriteCloser{unblock: make(chan struct{})}
	defer bw.Close()
	c := &Client{
		stdin:    bw,
		requests: make(map[string]map[uint64]context.CancelFunc),
		done:     make(chan struct{}),
		failed:   make(chan struct{}),
	}
	start := time.Now()
	err := c.CloseSession("sess-blocked")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CloseSession err = %v, want DeadlineExceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("CloseSession took too long (%v), expected ~%v", elapsed, closeSessionTimeout)
	}
}
