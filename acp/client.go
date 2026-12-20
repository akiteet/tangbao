package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Message is a JSON-RPC 2.0 request, response, or notification.
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is the error object returned by a JSON-RPC peer.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("ACP error %d: %s", e.Code, e.Message) }

type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type PromptBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type Notification struct {
	Method string
	Params json.RawMessage
}

type Handler func(context.Context, string, json.RawMessage) (any, error)

type pendingCall struct {
	result chan Message
}

const (
	notificationQueueLimit  = 1024
	maxMergedTextChunkBytes = 256 * 1024
	stderrLimit             = 64 * 1024
	// Control requests and individual writes are bounded; prompts may stream indefinitely.
	requestTimeout      = 30 * time.Second
	writeTimeout        = 30 * time.Second
	closeSessionTimeout = 500 * time.Millisecond
)

type queuedNotification struct {
	sequence     uint64
	notification Notification
	sessionID    string
	kind         string
	toolCallID   string
}

// Client communicates with an ACP adapter over its standard input and output.
type Client struct {
	appServerStdio        bool
	cmd                   *exec.Cmd
	tree                  *processTreeHandle
	stdin                 io.WriteCloser
	writeOnce             sync.Once
	writeGate             chan struct{}
	pendingMu             sync.Mutex
	pending               map[string]pendingCall
	seq                   atomic.Uint64
	notify                chan Notification
	handlerMu             sync.RWMutex
	handler               Handler
	notificationHandler   func(Notification)
	notificationOnce      sync.Once
	notificationMu        sync.Mutex
	notificationQueue     []queuedNotification
	notificationHead      int
	notificationCount     int
	notificationSequence  uint64
	notificationCompleted uint64
	notificationProgress  chan struct{}
	notificationWake      chan struct{}
	notificationSpace     chan struct{}
	notificationDone      chan struct{}
	droppedNotifications  atomic.Uint64
	requestsMu            sync.Mutex
	requests              map[string]map[uint64]context.CancelFunc
	requestSeq            atomic.Uint64
	malformed             atomic.Int64
	stderr                lockedBuffer
	done                  chan struct{}
	closeOnce             sync.Once
	failed                chan struct{}
	failOnce              sync.Once
}

func withoutNestedSessionEnv(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		key := entry
		if index := strings.IndexByte(entry, '='); index >= 0 {
			key = entry[:index]
		}
		switch strings.ToUpper(key) {
		case "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT":
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func New(command string, args []string, env []string) (*Client, error) {
	return newClient(command, args, env, NewOptions{})
}

func newClient(command string, args []string, env []string, opts NewOptions) (*Client, error) {
	cmd := exec.Command(command, args...)
	hideConsoleWindow(cmd)
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	// ACP agents embed their own CLI; when 糖包 itself was launched from a
	// Claude Code session the inherited CLAUDECODE marker makes the adapter
	// refuse to start ("nested session"). Strip it for the child only.
	cmd.Env = withoutNestedSessionEnv(os.Environ())
	cmd.Env = append(cmd.Env, env...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	c := &Client{appServerStdio: opts.AppServerStdio, cmd: cmd, stdin: stdin, pending: make(map[string]pendingCall), requests: make(map[string]map[uint64]context.CancelFunc), notify: make(chan Notification, 64), done: make(chan struct{}), failed: make(chan struct{}), handler: opts.Handler, notificationHandler: opts.NotificationHandler}
	cmd.Stderr = &c.stderr
	tree, err := startProcessTree(cmd)
	if err != nil {
		return nil, err
	}
	c.tree = tree
	c.startNotifications()
	go c.readLoop(stdout)
	go func() {
		_ = cmd.Wait()
		if c.tree != nil {
			c.tree.release()
		}
		c.invalidate()
		close(c.done)
	}()
	return c, nil
}

// NewOptions customizes New beyond the command line.
type NewOptions struct {
	// AppServerStdio selects the Codex stdio envelope, which omits jsonrpc.
	AppServerStdio bool
	// Dir is the working directory of the adapter process.
	Dir string
	// Handler and NotificationHandler are installed before the process starts.
	// Notifications run serially, off the protocol reader. The callback must
	// return to let its worker exit; Close cannot interrupt arbitrary user code.
	Handler             Handler
	NotificationHandler func(Notification)
}

// NewWithOptions starts an adapter like New with additional options.
func NewWithOptions(command string, args []string, env []string, opts NewOptions) (*Client, error) {
	return newClient(command, args, env, opts)
}

// lockedBuffer retains only the diagnostic tail in fixed-size storage.
type lockedBuffer struct {
	mu   sync.Mutex
	data [stderrLimit]byte
	head int
	size int
}

func (w *lockedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if n >= stderrLimit {
		copy(w.data[:], p[n-stderrLimit:])
		w.head, w.size = 0, stderrLimit
		return n, nil
	}
	tail := (w.head + w.size) % stderrLimit
	first := copy(w.data[tail:], p)
	copy(w.data[:], p[first:])
	if excess := w.size + n - stderrLimit; excess > 0 {
		w.head = (w.head + excess) % stderrLimit
		w.size = stderrLimit
	} else {
		w.size += n
	}
	return n, nil
}

func (w *lockedBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var text strings.Builder
	text.Grow(w.size)
	first := min(w.size, stderrLimit-w.head)
	text.Write(w.data[w.head : w.head+first])
	text.Write(w.data[:w.size-first])
	return text.String()
}

func (c *Client) Notifications() <-chan Notification { return c.notify }
func (c *Client) Malformed() int                     { return int(c.malformed.Load()) }

// DroppedNotifications counts agent_message_chunk updates discarded under backpressure.
// Other notifications are retained or the transport fails explicitly on overflow.
func (c *Client) DroppedNotifications() uint64 { return c.droppedNotifications.Load() }

// Done reports the channel closed when the adapter process has exited.
func (c *Client) Done() <-chan struct{} { return c.done }
func (c *Client) ProcessCount() int {
	select {
	case <-c.done:
		return 0
	default:
		return processTreeCount(c.cmd)
	}
}

// Failed closes when the transport can no longer carry requests.
func (c *Client) Failed() <-chan struct{} { return c.failed }
func (c *Client) invalidate()             { c.failOnce.Do(func() { close(c.failed) }) }
func (c *Client) Stderr() string          { return c.stderr.String() }
func (c *Client) SetHandler(handler Handler) {
	c.handlerMu.Lock()
	c.handler = handler
	c.handlerMu.Unlock()
}

// startNotifications also supports clients with an in-memory transport in tests.
func (c *Client) startNotifications() {
	c.notificationOnce.Do(func() {
		c.notificationQueue = make([]queuedNotification, notificationQueueLimit)
		c.notificationWake = make(chan struct{}, 1)
		c.notificationSpace = make(chan struct{}, 1)
		c.notificationProgress = make(chan struct{})
		c.notificationDone = make(chan struct{})
		go c.notificationLoop()
	})
}

func (c *Client) notificationLoop() {
	defer close(c.notificationDone)
	defer close(c.notify)
	defer func() {
		c.notificationMu.Lock()
		clear(c.notificationQueue)
		c.notificationCount = 0
		c.notificationMu.Unlock()
	}()
	for {
		select {
		case <-c.failed:
			return
		case <-c.done:
			return
		default:
		}
		c.notificationMu.Lock()
		if c.notificationCount == 0 {
			c.notificationMu.Unlock()
			select {
			case <-c.notificationWake:
			case <-c.failed:
				return
			case <-c.done:
				return
			}
			continue
		}
		queued := c.notificationQueue[c.notificationHead]
		c.notificationQueue[c.notificationHead] = queuedNotification{}
		c.notificationHead = (c.notificationHead + 1) % notificationQueueLimit
		c.notificationCount--
		space := c.notificationSpace
		c.notificationMu.Unlock()
		if space != nil {
			select {
			case space <- struct{}{}:
			default:
			}
		}
		c.handlerMu.RLock()
		handler := c.notificationHandler
		c.handlerMu.RUnlock()
		if handler != nil {
			handler(queued.notification)
		} else {
			select {
			case c.notify <- queued.notification:
			case <-c.failed:
				return
			case <-c.done:
				return
			}
		}
		c.notificationMu.Lock()
		c.notificationCompleted = queued.sequence
		close(c.notificationProgress)
		c.notificationProgress = make(chan struct{})
		c.notificationMu.Unlock()
	}
}

// waitNotifications waits for callbacks already queued or running at this point.
// On transport shutdown, the worker discards queued callbacks but must finish
// any callback already running before notificationDone closes.
func (c *Client) waitNotifications() {
	c.notificationMu.Lock()
	target := c.notificationSequence
	for c.notificationCompleted < target {
		progress := c.notificationProgress
		c.notificationMu.Unlock()
		select {
		case <-progress:
		case <-c.notificationDone:
			return
		}
		c.notificationMu.Lock()
	}
	c.notificationMu.Unlock()
}

// waitPromptNotifications preserves callback order while the transport is live.
// A failed transport must not leave a prompt waiting on another session's sink.
func (c *Client) waitPromptNotifications() error {
	c.notificationMu.Lock()
	target := c.notificationSequence
	for c.notificationCompleted < target {
		progress := c.notificationProgress
		c.notificationMu.Unlock()
		select {
		case <-progress:
		case <-c.failed:
			return errors.New("ACP adapter transport closed")
		case <-c.notificationDone:
			return errors.New("ACP adapter transport closed")
		}
		c.notificationMu.Lock()
	}
	c.notificationMu.Unlock()
	select {
	case <-c.failed:
		return errors.New("ACP adapter transport closed")
	default:
		return nil
	}
}

func (c *Client) enqueueNotification(notification Notification) bool {
	c.startNotifications()
	queued := queuedNotification{notification: notification}
	if notification.Method == "session/update" {
		var body struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				Kind       string `json:"sessionUpdate"`
				ToolCallID string `json:"toolCallId"`
			} `json:"update"`
		}
		if json.Unmarshal(notification.Params, &body) == nil {
			queued.sessionID = body.SessionID
			queued.kind = body.Update.Kind
			queued.toolCallID = body.Update.ToolCallID
		}
	}
	c.notificationMu.Lock()
	for {
		select {
		case <-c.failed:
			c.notificationMu.Unlock()
			return false
		case <-c.done:
			c.notificationMu.Unlock()
			return false
		default:
		}
		if c.notificationCount == notificationQueueLimit {
			// Coalesce adjacent same-session text chunks or tool patches without
			// reordering across other events or dropping any characters.
			tail := (c.notificationHead + c.notificationCount - 1) % notificationQueueLimit
			if mergeTextNotification(&c.notificationQueue[tail], queued, maxMergedTextChunkBytes) ||
				mergeToolNotification(&c.notificationQueue[tail], queued) {
				c.notificationSequence++
				c.notificationQueue[tail].sequence = c.notificationSequence
				c.notificationMu.Unlock()
				select {
				case c.notificationWake <- struct{}{}:
				default:
				}
				return true
			}
			// Compact adjacent coalesceable updates already in the queue to free
			// slots losslessly before applying backpressure.
			if !c.compactNotificationQueueLocked() {
				space := c.notificationSpace
				c.notificationMu.Unlock()
				select {
				case <-space:
				case <-c.failed:
					return false
				case <-c.done:
					return false
				}
				c.notificationMu.Lock()
				continue
			}
		}
		c.notificationSequence++
		queued.sequence = c.notificationSequence
		tail := (c.notificationHead + c.notificationCount) % notificationQueueLimit
		c.notificationQueue[tail] = queued
		c.notificationCount++
		c.notificationMu.Unlock()
		select {
		case c.notificationWake <- struct{}{}:
		default:
		}
		return true
	}
}

func (c *Client) compactNotificationQueueLocked() bool {
	if c.notificationCount < 2 {
		return false
	}
	write := 0
	mergedAny := false
	for read := 1; read < c.notificationCount; read++ {
		dstIdx := (c.notificationHead + write) % notificationQueueLimit
		srcIdx := (c.notificationHead + read) % notificationQueueLimit
		if mergeTextNotification(&c.notificationQueue[dstIdx], c.notificationQueue[srcIdx], maxMergedTextChunkBytes) ||
			mergeToolNotification(&c.notificationQueue[dstIdx], c.notificationQueue[srcIdx]) {
			c.notificationQueue[dstIdx].sequence = c.notificationQueue[srcIdx].sequence
			mergedAny = true
			continue
		}
		write++
		if write != read {
			nextDst := (c.notificationHead + write) % notificationQueueLimit
			c.notificationQueue[nextDst] = c.notificationQueue[srcIdx]
		}
	}
	if !mergedAny {
		return false
	}
	newCount := write + 1
	for i := newCount; i < c.notificationCount; i++ {
		c.notificationQueue[(c.notificationHead+i)%notificationQueueLimit] = queuedNotification{}
	}
	c.notificationCount = newCount
	return true
}

func isTextChunkKind(kind string) bool {
	return kind == "agent_message_chunk" || kind == "agent_thought_chunk" || kind == "user_message_chunk"
}

func extractChunkText(update map[string]json.RawMessage) (string, bool, map[string]json.RawMessage, bool) {
	if rawContent, exists := update["content"]; exists {
		var content map[string]json.RawMessage
		if json.Unmarshal(rawContent, &content) != nil {
			return "", false, nil, false
		}
		var typ, text string
		if json.Unmarshal(content["type"], &typ) != nil || typ != "text" {
			return "", false, nil, false
		}
		if json.Unmarshal(content["text"], &text) != nil {
			return "", false, nil, false
		}
		return text, true, content, true
	}
	if rawText, exists := update["text"]; exists {
		var text string
		if json.Unmarshal(rawText, &text) != nil {
			return "", false, nil, false
		}
		return text, false, nil, true
	}
	return "", false, nil, false
}

func mergeTextNotification(previous *queuedNotification, next queuedNotification, maxBytes int) bool {
	if previous.notification.Method != "session/update" || next.notification.Method != "session/update" ||
		!isTextChunkKind(next.kind) || previous.kind != next.kind || previous.sessionID != next.sessionID {
		return false
	}
	var prevParams, nextParams map[string]json.RawMessage
	var prevUpdate, nextUpdate map[string]json.RawMessage
	if json.Unmarshal(previous.notification.Params, &prevParams) != nil ||
		json.Unmarshal(next.notification.Params, &nextParams) != nil ||
		json.Unmarshal(prevParams["update"], &prevUpdate) != nil ||
		json.Unmarshal(nextParams["update"], &nextUpdate) != nil {
		return false
	}
	var prevMsgID, nextMsgID string
	_ = json.Unmarshal(prevUpdate["messageId"], &prevMsgID)
	_ = json.Unmarshal(nextUpdate["messageId"], &nextMsgID)
	if prevMsgID != nextMsgID {
		return false
	}
	prevText, prevHasContent, prevContent, ok1 := extractChunkText(prevUpdate)
	nextText, _, _, ok2 := extractChunkText(nextUpdate)
	if !ok1 || !ok2 {
		return false
	}
	if maxBytes > 0 && len(prevText)+len(nextText) > maxBytes {
		return false
	}
	combined := prevText + nextText
	if prevHasContent {
		prevContent["text"], _ = json.Marshal(combined)
		prevUpdate["content"], _ = json.Marshal(prevContent)
	} else {
		prevUpdate["text"], _ = json.Marshal(combined)
	}
	prevParams["update"], _ = json.Marshal(prevUpdate)
	merged, err := json.Marshal(prevParams)
	if err != nil {
		return false
	}
	previous.notification.Params = merged
	return true
}

func mergeToolNotification(previous *queuedNotification, next queuedNotification) bool {
	if next.kind != "tool_call_update" || next.toolCallID == "" ||
		(previous.kind != "tool_call" && previous.kind != "tool_call_update") ||
		previous.sessionID != next.sessionID || previous.toolCallID != next.toolCallID {
		return false
	}
	var params, patch map[string]json.RawMessage
	var update, fields map[string]json.RawMessage
	if json.Unmarshal(previous.notification.Params, &params) != nil ||
		json.Unmarshal(next.notification.Params, &patch) != nil ||
		json.Unmarshal(params["update"], &update) != nil ||
		json.Unmarshal(patch["update"], &fields) != nil {
		return false
	}
	for key, value := range fields {
		if key != "sessionUpdate" {
			update[key] = value
		}
	}
	for key, value := range patch {
		if key != "update" {
			params[key] = value
		}
	}
	// RawMessage preserves omitted versus explicit empty/null patch fields.
	params["update"], _ = json.Marshal(update)
	previous.notification.Params, _ = json.Marshal(params)
	return true
}
func (c *Client) readLoop(r io.Reader) {
	c.startNotifications()
	defer c.invalidate()
	reader := bufio.NewReader(r)
	var readErr error
	for readErr == nil {
		var line []byte
		line, readErr = reader.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			c.malformed.Add(1)
		}
		if len(line) == 0 {
			break
		}
		var msg Message
		version := "2.0"
		if c.appServerStdio {
			version = ""
		}
		if err := json.Unmarshal(line, &msg); err != nil || msg.JSONRPC != version {
			c.malformed.Add(1)
			continue
		}
		if msg.Method != "" {
			if len(msg.ID) != 0 && string(msg.ID) != "null" {
				ctx, cancel, sessionID, requestID := c.registerRequest(msg.Params)
				go c.handleRequest(ctx, cancel, sessionID, requestID, msg)
				continue
			}
			if !c.enqueueNotification(Notification{Method: msg.Method, Params: msg.Params}) {
				break
			}
			continue
		}
		key := string(msg.ID)
		c.pendingMu.Lock()
		pending, ok := c.pending[key]
		if ok {
			delete(c.pending, key)
		}
		c.pendingMu.Unlock()
		if ok {
			pending.result <- msg
		}
	}
	c.invalidate()
	c.pendingMu.Lock()
	for id, p := range c.pending {
		delete(c.pending, id)
		p.result <- Message{Error: &RPCError{Code: -1, Message: "adapter process exited"}}
	}
	c.pendingMu.Unlock()
}

func (c *Client) registerRequest(params json.RawMessage) (context.Context, context.CancelFunc, string, uint64) {
	var body struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(params, &body)
	ctx, cancel := context.WithCancel(context.Background())
	id := c.requestSeq.Add(1)
	c.requestsMu.Lock()
	if c.requests[body.SessionID] == nil {
		c.requests[body.SessionID] = make(map[uint64]context.CancelFunc)
	}
	c.requests[body.SessionID][id] = cancel
	c.requestsMu.Unlock()
	return ctx, cancel, body.SessionID, id
}

func (c *Client) cancelRequests(sessionID string) {
	c.requestsMu.Lock()
	defer c.requestsMu.Unlock()
	for _, cancel := range c.requests[sessionID] {
		cancel()
	}
}

func (c *Client) handleRequest(ctx context.Context, cancel context.CancelFunc, sessionID string, requestID uint64, msg Message) {
	defer func() {
		cancel()
		c.requestsMu.Lock()
		delete(c.requests[sessionID], requestID)
		if len(c.requests[sessionID]) == 0 {
			delete(c.requests, sessionID)
		}
		c.requestsMu.Unlock()
	}()
	go func() {
		select {
		case <-c.done:
			cancel()
		case <-c.failed:
			cancel()
		case <-ctx.Done():
		}
	}()
	c.handlerMu.RLock()
	handler := c.handler
	c.handlerMu.RUnlock()
	var result any
	var rpcErr *RPCError
	if handler == nil {
		rpcErr = &RPCError{Code: -32601, Message: "method not handled"}
	} else {
		var err error
		result, err = handler(ctx, msg.Method, msg.Params)
		if err != nil {
			if !errors.As(err, &rpcErr) {
				rpcErr = &RPCError{Code: -32000, Message: err.Error()}
			}
		}
	}
	response := map[string]any{"jsonrpc": "2.0", "id": msg.ID}
	if rpcErr != nil {
		response["error"] = rpcErr
	} else {
		response["result"] = result
	}
	// A cancelled permission request must still be answered on the live transport.
	ctx, cancelWrite := context.WithTimeout(context.Background(), writeTimeout)
	defer cancelWrite()
	_ = c.write(ctx, response)
}

func (c *Client) write(ctx context.Context, value any) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeOnce.Do(func() { c.writeGate = make(chan struct{}, 1) })
	select {
	case c.writeGate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.failed:
		return errors.New("ACP adapter transport closed")
	}
	select {
	case <-ctx.Done():
		<-c.writeGate
		return ctx.Err()
	case <-c.failed:
		<-c.writeGate
		return errors.New("ACP adapter transport closed")
	default:
	}
	result := make(chan error, 1)
	go func() {
		n, err := c.stdin.Write(data)
		if err == nil && n != len(data) {
			err = io.ErrShortWrite
		}
		if err != nil {
			c.invalidate()
		}
		<-c.writeGate
		result <- err
	}()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		// Closing the pipe interrupts an OS write blocked by an adapter that stopped reading.
		// A partial JSON-RPC frame cannot be reused safely.
		c.invalidate()
		_ = c.stdin.Close()
		return ctx.Err()
	case <-c.failed:
		_ = c.stdin.Close()
		return errors.New("ACP adapter transport closed")
	}
}

func (c *Client) request(ctx context.Context, method string, params any, result any) error {
	if method != "session/prompt" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, requestTimeout)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := fmt.Sprint(c.seq.Add(1))
	idJSON, _ := json.Marshal(id)
	p := &pendingCall{result: make(chan Message, 1)}
	c.pendingMu.Lock()
	c.pending[string(idJSON)] = *p
	c.pendingMu.Unlock()
	request := map[string]any{"id": id, "method": method, "params": params}
	if !c.appServerStdio {
		request["jsonrpc"] = "2.0"
	}
	if err := c.write(ctx, request); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, string(idJSON))
		c.pendingMu.Unlock()
		return err
	}
	select {
	case response := <-p.result:
		if response.Error != nil {
			return response.Error
		}
		if result != nil {
			return json.Unmarshal(response.Result, result)
		}
		return nil
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, string(idJSON))
		c.pendingMu.Unlock()
		return ctx.Err()
	case <-c.failed:
		c.pendingMu.Lock()
		delete(c.pending, string(idJSON))
		c.pendingMu.Unlock()
		return errors.New("ACP adapter transport closed")
	case <-c.done:
		c.pendingMu.Lock()
		delete(c.pending, string(idJSON))
		c.pendingMu.Unlock()
		return errors.New("ACP adapter exited")
	}
}

func (c *Client) Initialize(ctx context.Context, info ClientInfo) (json.RawMessage, error) {
	return c.InitializeWith(ctx, info, nil)
}

// InitializeWith sends initialize with extra top-level params merged into the
// standard handshake. clientCapabilities may be supplied in extra.
// Extras must never carry credentials: adapters read secrets from their environment.
func (c *Client) InitializeWith(ctx context.Context, info ClientInfo, extra map[string]any) (json.RawMessage, error) {
	params := map[string]any{
		"protocolVersion": 1,
		"clientInfo":      info,
		"clientCapabilities": map[string]any{
			"fs": map[string]any{
				"readTextFile":  true,
				"writeTextFile": true,
			},
		},
	}
	for key, value := range extra {
		if key == "protocolVersion" || key == "clientInfo" {
			continue
		}
		params[key] = value
	}
	var result json.RawMessage
	err := c.request(ctx, "initialize", params, &result)
	return result, err
}
func (c *Client) NewSession(ctx context.Context, cwd string) (json.RawMessage, error) {
	return c.NewSessionWith(ctx, cwd, nil)
}

// NewSessionWith sends session/new with extra top-level params.
// The host does not manage MCP clients or subprocesses; adapters receive no host-provided servers.
func (c *Client) NewSessionWith(ctx context.Context, cwd string, extra map[string]any) (json.RawMessage, error) {
	params := map[string]any{"cwd": cwd, "mcpServers": []any{}}
	for key, value := range extra {
		if key == "cwd" || key == "mcpServers" {
			continue
		}
		params[key] = value
	}
	var result json.RawMessage
	err := c.request(ctx, "session/new", params, &result)
	return result, err
}
func (c *Client) LoadSession(ctx context.Context, id string) (json.RawMessage, error) {
	return c.LoadSessionWith(ctx, id, "")
}

// LoadSessionWith resumes a previous session, optionally overriding the
// working directory the adapter had recorded.
func (c *Client) LoadSessionWith(ctx context.Context, id, cwd string) (json.RawMessage, error) {
	params := map[string]any{"sessionId": id, "mcpServers": []any{}}
	if cwd != "" {
		params["cwd"] = cwd
	}
	var result json.RawMessage
	err := c.request(ctx, "session/load", params, &result)
	return result, err
}

// SetConfigOption applies an agent-provided session configuration option.
func (c *Client) SetConfigOption(ctx context.Context, sessionID, configID string, value any) (json.RawMessage, error) {
	var result json.RawMessage
	err := c.request(ctx, "session/set_config_option", map[string]any{"sessionId": sessionID, "configId": configID, "value": value}, &result)
	return result, err
}

// SetModel uses the older ACP session model selection method.
func (c *Client) SetModel(ctx context.Context, sessionID, modelID string) (json.RawMessage, error) {
	var result json.RawMessage
	err := c.request(ctx, "session/set_model", map[string]any{"sessionId": sessionID, "modelId": modelID}, &result)
	return result, err
}

// SetMode changes the session's advertised permission mode.
func (c *Client) SetMode(ctx context.Context, sessionID, modeID string) (json.RawMessage, error) {
	var result json.RawMessage
	err := c.request(ctx, "session/set_mode", map[string]any{"sessionId": sessionID, "modeId": modeID}, &result)
	return result, err
}

func (c *Client) Prompt(ctx context.Context, sessionID string, blocks []PromptBlock) (json.RawMessage, error) {
	var result json.RawMessage
	err := c.request(ctx, "session/prompt", map[string]any{"sessionId": sessionID, "prompt": blocks}, &result)
	return result, err
}
func (c *Client) Cancel(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.cancelRequests(sessionID)
	return c.write(ctx, map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sessionID}})
}

// CloseSession cancels a session without terminating the shared adapter.
// ACP does not define a general session disposal method, so the caller must
// also release its local session mapping.
func (c *Client) CloseSession(sessionID string) error {
	if sessionID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeSessionTimeout)
	defer cancel()
	return c.Cancel(ctx, sessionID)
}

// Close terminates the adapter process tree.
func (c *Client) Close() error {
	// Release an idle worker or one blocked sending to Notifications before
	// waiting for the process. An executing callback must return on its own.
	c.invalidate()
	c.closeOnce.Do(func() {
		closeProcessTree(c.cmd, c.tree)
		_ = c.stdin.Close()
		<-c.done
	})
	return nil
}
