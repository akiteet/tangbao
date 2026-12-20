package acphost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tangbao/acp"
	"tangbao/internal/approval"
	"tangbao/internal/events"
	"tangbao/internal/files"
	"tangbao/internal/tools"
)

var acpNewWithOptions = acp.NewWithOptions

// acpPoolKey isolates adapters whose working directory affects project instructions.
type acpPoolKey struct {
	engineID string
	cwd      string
}

// acpPool owns one adapter process per engine and working directory. initDone
// publishes one shared handshake; startMu protects startup admission against
// reclamation, never adapter RPCs. mu protects routing and in-flight startups.
type acpPool struct {
	client       *acp.Client
	driver       *acp.NotificationDriver
	entry        EngineInfo
	cwd          string
	initResponse json.RawMessage
	initDone     chan struct{}
	initErr      error
	startMu      sync.Mutex
	mu           sync.Mutex
	reclaimDone  chan struct{}
	sessions     map[string]*acpSession
	starting     map[*acpSession]bool
	pending      map[string][]acp.Notification
	updates      map[*acpSession]*acpUpdateQueue
	lastUsed     time.Time
}

const (
	acpUpdateQueueLimit     = 256
	maxACPUpdateMergedBytes = 256 * 1024
	maxACPReadBytes         = 4 << 20
)

// pool.mu protects the queue. A blocked callback can retain only its own
// consumer; closing the queue discards work that has not entered the callback
// and immediately unblocks any producer waiting for queue space.
type acpUpdateQueue struct {
	items    []acp.Notification
	wake     chan struct{}
	space    chan struct{}
	closeCh  chan struct{}
	closed   bool
	inFlight bool
}

func acpStateNotification(n acp.Notification) bool {
	var p struct {
		Update struct {
			Kind string `json:"sessionUpdate"`
		} `json:"update"`
	}
	if json.Unmarshal(n.Params, &p) != nil {
		return false
	}
	switch p.Update.Kind {
	case "current_mode_update", "config_option_update", "config_options_update", "available_commands_update":
		return true
	}
	return false
}

func isACPTextChunkKind(kind string) bool {
	return kind == "agent_message_chunk" || kind == "agent_thought_chunk" || kind == "user_message_chunk"
}

func extractACPChunkText(update map[string]json.RawMessage) (string, bool, map[string]json.RawMessage, bool) {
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

func mergeACPTextUpdate(previous *acp.Notification, next acp.Notification, maxBytes int) bool {
	if previous.Method != "session/update" || next.Method != "session/update" {
		return false
	}
	var prevParams, nextParams map[string]json.RawMessage
	var prevUpdate, nextUpdate map[string]json.RawMessage
	if json.Unmarshal(previous.Params, &prevParams) != nil ||
		json.Unmarshal(next.Params, &nextParams) != nil ||
		json.Unmarshal(prevParams["update"], &prevUpdate) != nil ||
		json.Unmarshal(nextParams["update"], &nextUpdate) != nil {
		return false
	}
	var prevSession, nextSession, prevKind, nextKind, prevMsgID, nextMsgID string
	_ = json.Unmarshal(prevParams["sessionId"], &prevSession)
	_ = json.Unmarshal(nextParams["sessionId"], &nextSession)
	_ = json.Unmarshal(prevUpdate["sessionUpdate"], &prevKind)
	_ = json.Unmarshal(nextUpdate["sessionUpdate"], &nextKind)
	if prevSession != nextSession || prevKind != nextKind || !isACPTextChunkKind(nextKind) {
		return false
	}
	_ = json.Unmarshal(prevUpdate["messageId"], &prevMsgID)
	_ = json.Unmarshal(nextUpdate["messageId"], &nextMsgID)
	if prevMsgID != nextMsgID {
		return false
	}
	prevText, prevHasContent, prevContent, ok1 := extractACPChunkText(prevUpdate)
	nextText, _, _, ok2 := extractACPChunkText(nextUpdate)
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
	previous.Params = merged
	return true
}

func compactACPUpdateQueueLocked(q *acpUpdateQueue) bool {
	if len(q.items) < 2 {
		return false
	}
	write := 0
	mergedAny := false
	for read := 1; read < len(q.items); read++ {
		if mergeACPTextUpdate(&q.items[write], q.items[read], maxACPUpdateMergedBytes) {
			mergedAny = true
			continue
		}
		write++
		if write != read {
			q.items[write] = q.items[read]
		}
	}
	if !mergedAny {
		return false
	}
	newLen := write + 1
	for i := newLen; i < len(q.items); i++ {
		q.items[i] = acp.Notification{}
	}
	q.items = q.items[:newLen]
	return true
}

func (s *Service) enqueueACPUpdateLocked(pool *acpPool, session *acpSession, n acp.Notification) {
	if pool.updates == nil {
		pool.updates = make(map[*acpSession]*acpUpdateQueue)
	}
	q := pool.updates[session]
	if q == nil {
		q = &acpUpdateQueue{
			wake:    make(chan struct{}, 1),
			space:   make(chan struct{}, 1),
			closeCh: make(chan struct{}),
		}
		pool.updates[session] = q
		go s.consumeACPUpdates(pool, session, q)
	}
	for {
		if q.closed {
			return
		}
		if len(q.items) == acpUpdateQueueLimit {
			if mergeACPTextUpdate(&q.items[len(q.items)-1], n, maxACPUpdateMergedBytes) {
				select {
				case q.wake <- struct{}{}:
				default:
				}
				return
			}
			if !compactACPUpdateQueueLocked(q) {
				space := q.space
				closeCh := q.closeCh
				var failed <-chan struct{}
				if pool.client != nil {
					failed = pool.client.Failed()
				}
				pool.mu.Unlock()
				select {
				case <-space:
				case <-closeCh:
					pool.mu.Lock()
					return
				case <-failed:
					pool.mu.Lock()
					return
				}
				pool.mu.Lock()
				continue
			}
		}
		q.items = append(q.items, n)
		select {
		case q.wake <- struct{}{}:
		default:
		}
		return
	}
}

func (s *Service) consumeACPUpdates(pool *acpPool, session *acpSession, q *acpUpdateQueue) {
	for {
		pool.mu.Lock()
		if q.closed {
			pool.mu.Unlock()
			return
		}
		if len(q.items) == 0 {
			pool.mu.Unlock()
			<-q.wake
			continue
		}
		n := q.items[0]
		q.items[0] = acp.Notification{}
		q.items = q.items[1:]
		q.inFlight = true
		space := q.space
		pool.mu.Unlock()
		if space != nil {
			select {
			case space <- struct{}{}:
			default:
			}
		}
		session.updateMu.Lock()
		pool.mu.Lock()
		closed := q.closed
		pool.mu.Unlock()
		if closed {
			session.updateMu.Unlock()
			pool.mu.Lock()
			q.inFlight = false
			pool.mu.Unlock()
			return
		}
		s.emitUpdate(session, n, nil)
		session.updateMu.Unlock()
		pool.mu.Lock()
		q.inFlight = false
		pool.mu.Unlock()
	}
}

func closeACPUpdatesLocked(pool *acpPool, session *acpSession) {
	if q := pool.updates[session]; q != nil {
		if !q.closed {
			q.closed = true
			if q.closeCh != nil {
				close(q.closeCh)
			}
		}
		q.items = nil
		delete(pool.updates, session)
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}
}

// waitACPUpdatesDrained waits until the session's ordered update queue is
// empty (or the timeout elapses) so the prompt sink stays installed while
// notifications that arrived just before completion are delivered.
func (s *Service) waitACPUpdatesDrained(session *acpSession, timeout time.Duration) {
	if session == nil || session.pool == nil {
		return
	}
	deadline := time.Now().Add(timeout)
	for {
		session.pool.mu.Lock()
		n := 0
		busy := false
		if q := session.pool.updates[session]; q != nil {
			n = len(q.items)
			busy = q.inFlight
		}
		session.pool.mu.Unlock()
		if n == 0 && !busy {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func (s *Service) routeACPUpdate(pool *acpPool, notification acp.Notification) {
	if notification.Method != "session/update" {
		return
	}
	var params struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(notification.Params, &params) != nil || params.SessionID == "" {
		return
	}
	pool.mu.Lock()
	session := pool.sessions[params.SessionID]
	if session == nil && len(pool.starting) != 0 {
		suppress := false
		for candidate := range pool.starting {
			if candidate.session == params.SessionID && candidate.suppressingReplay.Load() {
				suppress = true
				break
			}
		}
		if !suppress || acpStateNotification(notification) {
			pool.pending[params.SessionID] = append(pool.pending[params.SessionID], notification)
		}
	}
	if session != nil {
		if acpStateNotification(notification) {
			pool.mu.Unlock()
			session.updateMu.Lock()
			s.emitUpdate(session, notification, nil)
			session.updateMu.Unlock()
			return
		}
		s.enqueueACPUpdateLocked(pool, session, notification)
	}
	pool.mu.Unlock()
}

func (s *Service) resolveACPSession(pool *acpPool, sessionID string, allowUniqueStarting bool) *acpSession {
	if pool == nil {
		return nil
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	session := pool.sessions[sessionID]
	if session == nil {
		for candidate := range pool.starting {
			if candidate.session == sessionID {
				return candidate
			}
		}
		if allowUniqueStarting && len(pool.starting) == 1 {
			for candidate := range pool.starting {
				return candidate
			}
		}
	}
	return session
}

func (s *Service) handleACPRequest(pool *acpPool, ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "session/request_permission":
		return s.handleACPPermissionRequest(pool, ctx, raw)
	case "fs/read_text_file":
		return s.handleFSReadTextFile(pool, ctx, raw)
	case "fs/write_text_file":
		return s.handleFSWriteTextFile(pool, ctx, raw)
	default:
		return nil, &acp.RPCError{Code: -32601, Message: fmt.Sprintf("unsupported agent request %q", method)}
	}
}

func (s *Service) handleACPPermissionRequest(pool *acpPool, ctx context.Context, raw json.RawMessage) (any, error) {
	var request struct {
		SessionID string          `json:"sessionId"`
		ToolCall  json.RawMessage `json:"toolCall"`
		Options   []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
			Name     string `json:"name"`
		} `json:"options"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	// A session/new ID is unknown until its response. Never assign an
	// ambiguous early permission request to another concurrently starting tab.
	session := s.resolveACPSession(pool, request.SessionID, true)
	permission := s.permissionRequester()
	if session == nil || permission == nil {
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
	seenOptions := make(map[string]bool)
	valid := len(request.Options) > 0 && len(raw) < events.RetainedBytes-4096
	for _, option := range request.Options {
		if option.OptionID == "" || seenOptions[option.OptionID] || !events.ApprovalDecision(option.Kind).Valid() {
			valid = false
		}
		seenOptions[option.OptionID] = true
	}
	if !valid {
		s.emitSessionFrame(session, events.Runtime(events.Notice{Text: "审批请求无有效选项或详情过大，已取消该请求", ErrorCode: events.ErrorCodeInvalidArgs}))
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
	timeout := permission.PermissionTimeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	options := make(map[string]string)
	for _, option := range request.Options {
		if option.OptionID != "" && options[option.Kind] == "" {
			options[option.Kind] = option.OptionID
		}
	}
	var tool struct {
		ID    string `json:"toolCallId"`
		Title string `json:"title"`
		Name  string `json:"name"`
	}
	_ = json.Unmarshal(request.ToolCall, &tool)
	if tool.Name == "" {
		tool.Name = tool.Title
	}
	if tool.Name == "" {
		tool.Name = "tool"
	}
	choices := make([]events.ApprovalOption, 0, len(request.Options))
	permOpts := make([]approval.PermissionOption, 0, len(request.Options))
	for _, option := range request.Options {
		label := option.Name
		if label == "" {
			label = option.OptionID
		}
		choices = append(choices, events.ApprovalOption{ID: option.OptionID, Label: label, Kind: events.ApprovalDecision(option.Kind)})
		permOpts = append(permOpts, approval.PermissionOption{ID: option.OptionID, Kind: option.Kind, Label: label})
	}
	taskID, sessionID, runID := s.approvalContextForSession(session)
	title := tool.Title
	if title == "" {
		title = tool.Name
	}
	s.emitSessionFrame(session, events.Runtime(events.ApprovalPreparing{}))
	var approvalID string
	emitApproval := func(id string) {
		approvalID = id
		s.emitSessionFrame(session, events.Runtime(events.ApprovalRequested{
			ApprovalID: id, ToolCallID: tool.ID, ToolName: tool.Name, Title: tool.Title, Arguments: request.ToolCall, Options: choices,
		}))
	}
	var (
		selected string
		err      error
	)
	if meta, ok := permission.(MetadataPermissionRequester); ok {
		_, selected, err = meta.WaitWithTimeout(ctx, approval.RequestOptions{
			TaskID:            taskID,
			SessionID:         sessionID,
			RunID:             runID,
			ToolCallID:        tool.ID,
			ToolName:          tool.Name,
			Title:             title,
			Payload:           string(request.ToolCall),
			Options:           options,
			PermissionOptions: permOpts,
			Emit:              emitApproval,
		}, 0)
	} else if dyn, ok := permission.(DynamicPermissionRequester); ok {
		selected, err = dyn.RequestPermissionOptions(ctx, permOpts, emitApproval)
	} else {
		selected, err = permission.RequestPermission(ctx, options, emitApproval)
	}
	s.emitSessionFrame(session, events.Runtime(events.ApprovalOutcome(approvalID, selected, err, choices)))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			s.emitSessionFrame(session, events.Runtime(events.Notice{Text: "ACP permission timeout: " + err.Error(), ErrorCode: events.ErrorCodeApprovalTimeout}))
		}
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
	return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": selected}}, nil
}

func (s *Service) handleFSReadTextFile(pool *acpPool, ctx context.Context, raw json.RawMessage) (any, error) {
	var request struct {
		SessionID string `json:"sessionId"`
		Path      string `json:"path"`
		Line      *int   `json:"line"`
		Limit     *int   `json:"limit"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, &acp.RPCError{Code: -32602, Message: err.Error()}
	}
	if request.Line != nil && *request.Line < 1 {
		return nil, &acp.RPCError{Code: -32602, Message: "line must be >= 1"}
	}
	if request.Limit != nil && *request.Limit < 0 {
		return nil, &acp.RPCError{Code: -32602, Message: "limit must be >= 0"}
	}
	session, root, confined, displayPath, err := s.confineACPSessionPath(pool, request.SessionID, request.Path)
	if err != nil {
		return nil, err
	}
	_ = root
	if err := s.approveFS(ctx, session, "read", displayPath, request.Path); err != nil {
		return nil, err
	}
	info, err := os.Stat(confined)
	if err != nil {
		return nil, &acp.RPCError{Code: -32000, Message: err.Error()}
	}
	if info.IsDir() {
		return nil, &acp.RPCError{Code: -32602, Message: "path is a directory"}
	}
	if info.Size() > maxACPReadBytes {
		return nil, &acp.RPCError{Code: -32000, Message: "file too large"}
	}
	data, err := os.ReadFile(confined)
	if err != nil {
		return nil, &acp.RPCError{Code: -32000, Message: err.Error()}
	}
	if !utf8.Valid(data) || bytes.ContainsRune(data, 0) {
		return nil, &acp.RPCError{Code: -32000, Message: "file is not UTF-8 text"}
	}
	content := sliceTextLines(string(data), request.Line, request.Limit)
	return map[string]any{"content": content}, nil
}

func (s *Service) handleFSWriteTextFile(pool *acpPool, ctx context.Context, raw json.RawMessage) (any, error) {
	var request struct {
		SessionID string `json:"sessionId"`
		Path      string `json:"path"`
		Content   string `json:"content"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, &acp.RPCError{Code: -32602, Message: err.Error()}
	}
	if !utf8.ValidString(request.Content) {
		return nil, &acp.RPCError{Code: -32602, Message: "content must be valid UTF-8 text"}
	}
	session, _, confined, displayPath, err := s.confineACPSessionPath(pool, request.SessionID, request.Path)
	if err != nil {
		return nil, err
	}
	if session.readOnly {
		s.emitSessionFrame(session, events.Runtime(events.Notice{
			Text:      fmt.Sprintf("read-only review session: fs/write_text_file denied (%s)", displayPath),
			ErrorCode: events.ErrorCodePermissionDenied,
		}))
		return nil, &acp.RPCError{Code: -32000, Message: "read-only review session: fs/write_text_file denied"}
	}
	if err := s.approveFS(ctx, session, "write", displayPath, request.Path); err != nil {
		return nil, err
	}
	session.fsMu.Lock()
	if session.snapshots == nil {
		session.snapshots = &tools.FileSnapshots{}
	}
	beforeData, beforeErr := os.ReadFile(confined)
	beforeExists := beforeErr == nil
	if beforeErr != nil && !os.IsNotExist(beforeErr) {
		session.fsMu.Unlock()
		return nil, &acp.RPCError{Code: -32000, Message: beforeErr.Error()}
	}
	if err := session.snapshots.Mutate(confined, displayPath, func() error {
		return (files.Service{}).WriteFileText(confined, request.Content)
	}); err != nil {
		session.fsMu.Unlock()
		return nil, &acp.RPCError{Code: -32000, Message: err.Error()}
	}
	session.fsWriteSeq++
	writeSeq := session.fsWriteSeq
	session.fsMu.Unlock()

	unified := ""
	if !beforeExists || (utf8.Valid(beforeData) && !bytes.ContainsRune(beforeData, 0)) {
		unified = buildUnifiedDiff(displayPath, string(beforeData), beforeExists, request.Content)
	}
	s.emitSessionFrame(session, events.Runtime(events.ToolUpdate(
		fmt.Sprintf("acp-fs-write-%d", writeSeq), "write", events.ToolStatusSuccess,
		fmt.Sprintf("wrote %d bytes to %s", len(request.Content), displayPath),
		events.ToolDetails{Title: "write", Path: displayPath, Unified: unified},
	)))
	return map[string]any{}, nil
}

func (s *Service) confineACPSessionPath(pool *acpPool, sessionID, reqPath string) (*acpSession, string, string, string, error) {
	session := s.resolveACPSession(pool, sessionID, false)
	if session == nil || session.cwd == "" {
		return nil, "", "", "", &acp.RPCError{Code: -32002, Message: "unknown ACP session or project root unavailable"}
	}
	confined, err := tools.ConfinedPath(session.cwd, reqPath)
	if err != nil {
		return nil, "", "", "", &acp.RPCError{Code: -32602, Message: err.Error()}
	}
	displayPath := reqPath
	if root, err := filepath.Abs(session.cwd); err == nil {
		if resolvedRoot, err := filepath.EvalSymlinks(root); err == nil {
			if rel, err := filepath.Rel(resolvedRoot, confined); err == nil {
				displayPath = filepath.ToSlash(rel)
			}
		}
	}
	return session, session.cwd, confined, displayPath, nil
}

func (s *Service) approveFS(ctx context.Context, session *acpSession, op, displayPath, rawPath string) error {
	if err := ctx.Err(); err != nil {
		return &acp.RPCError{Code: -32000, Message: err.Error()}
	}
	session.configMu.RLock()
	mode := ""
	if session.modes != nil {
		mode = session.modes.CurrentModeID
	}
	session.configMu.RUnlock()
	if isFSModeAutoApproved(mode, op, session.readOnly) {
		return nil
	}
	session.fsMu.Lock()
	always := session.fsAlwaysAllowed != nil && session.fsAlwaysAllowed[op]
	session.fsMu.Unlock()
	if always {
		return nil
	}
	permission := s.permissionRequester()
	if permission == nil {
		return &acp.RPCError{Code: -32000, Message: "operation denied: approval service unavailable"}
	}
	timeout := permission.PermissionTimeout()
	approvalCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	options := map[string]string{
		"allow_once":   "allow_once",
		"allow_always": "always_allow",
		"reject_once":  "deny",
	}
	type fsInput struct {
		Path string `json:"path"`
	}
	arguments, err := json.Marshal(fsInput{Path: rawPath})
	if err != nil {
		return err
	}
	choices := events.LocalApprovalOptions()
	permOpts := make([]approval.PermissionOption, 0, len(choices))
	for _, c := range choices {
		permOpts = append(permOpts, approval.PermissionOption{ID: c.ID, Kind: string(c.Kind), Label: c.Label})
	}
	taskID, sessionID, runID := s.approvalContextForSession(session)
	title := op
	if strings.TrimSpace(displayPath) != "" {
		title = op + " " + displayPath
	}
	s.emitSessionFrame(session, events.Runtime(events.ApprovalPreparing{}))
	var approvalID string
	emitApproval := func(id string) {
		approvalID = id
		s.emitSessionFrame(session, events.Runtime(events.ApprovalRequested{
			ApprovalID: id, ToolName: op, Title: op, Path: displayPath, ToolInput: arguments, Options: choices,
		}))
	}
	var selected string
	if meta, ok := permission.(MetadataPermissionRequester); ok {
		_, selected, err = meta.WaitWithTimeout(approvalCtx, approval.RequestOptions{
			TaskID:            taskID,
			SessionID:         sessionID,
			RunID:             runID,
			ToolName:          op,
			Title:             title,
			Payload:           string(arguments),
			Options:           options,
			PermissionOptions: permOpts,
			Emit:              emitApproval,
		}, 0)
	} else {
		selected, err = permission.RequestPermission(approvalCtx, options, emitApproval)
	}
	s.emitSessionFrame(session, events.Runtime(events.ApprovalOutcome(approvalID, selected, err, choices)))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			s.emitSessionFrame(session, events.Runtime(events.Notice{Text: "ACP permission timeout: " + err.Error(), ErrorCode: events.ErrorCodeApprovalTimeout}))
		}
		return &acp.RPCError{Code: -32000, Message: "operation denied: " + err.Error()}
	}
	if selected == "always_allow" {
		session.fsMu.Lock()
		if session.fsAlwaysAllowed == nil {
			session.fsAlwaysAllowed = make(map[string]bool)
		}
		session.fsAlwaysAllowed[op] = true
		session.fsMu.Unlock()
		return nil
	}
	if selected != "allow_once" {
		return &acp.RPCError{Code: -32000, Message: "operation denied by user"}
	}
	return nil
}

func isFSModeAutoApproved(mode, op string, readOnly bool) bool {
	if readOnly && op == "write" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "bypasspermissions", "bypass_permissions", "bypass-permissions", "bypass",
		"yolo",
		"full-access", "full_access", "fullaccess", "agent-full-access", "danger-full-access",
		"dontask", "dont_ask", "dont-ask":
		return op == "read" || op == "write"
	case "acceptedits", "accept_edits", "accept-edits",
		"auto-edit", "auto_edit", "autoedit":
		return op == "read" || op == "write"
	default:
		return false
	}
}

func sliceTextLines(text string, linePtr, limitPtr *int) string {
	if linePtr == nil && limitPtr == nil {
		return text
	}
	startLine := 1
	if linePtr != nil && *linePtr > 1 {
		startLine = *linePtr
	}
	lines := strings.SplitAfter(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	startIdx := startLine - 1
	if startIdx >= len(lines) {
		return ""
	}
	endIdx := len(lines)
	if limitPtr != nil {
		if *limitPtr == 0 {
			return ""
		}
		if startIdx+*limitPtr < endIdx {
			endIdx = startIdx + *limitPtr
		}
	}
	return strings.Join(lines[startIdx:endIdx], "")
}

type diffLine struct {
	kind byte
	text string
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	parts := strings.SplitAfter(text, "\n")
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// buildUnifiedDiff produces a standard git-compatible unified diff with 3 context lines.
func buildUnifiedDiff(displayPath, before string, existed bool, after string) string {
	if existed && before == after {
		return ""
	}
	oldLines := splitDiffLines(before)
	newLines := splitDiffLines(after)

	m, n := len(oldLines), len(newLines)
	// Trim common prefix and suffix to keep DP linear for small edits.
	prefix := 0
	for prefix < m && prefix < n && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for prefix+suffix < m && prefix+suffix < n && oldLines[m-1-suffix] == newLines[n-1-suffix] {
		suffix++
	}

	var diff []diffLine
	for i := 0; i < prefix; i++ {
		diff = append(diff, diffLine{' ', oldLines[i]})
	}
	midOld := oldLines[prefix : m-suffix]
	midNew := newLines[prefix : n-suffix]
	if len(midOld)*len(midNew) <= 1_000_000 {
		om, nm := len(midOld), len(midNew)
		dp := make([][]int, om+1)
		for i := range dp {
			dp[i] = make([]int, nm+1)
		}
		for i := om - 1; i >= 0; i-- {
			for j := nm - 1; j >= 0; j-- {
				if midOld[i] == midNew[j] {
					dp[i][j] = dp[i+1][j+1] + 1
				} else if dp[i+1][j] >= dp[i][j+1] {
					dp[i][j] = dp[i+1][j]
				} else {
					dp[i][j] = dp[i][j+1]
				}
			}
		}
		i, j := 0, 0
		for i < om && j < nm {
			if midOld[i] == midNew[j] {
				diff = append(diff, diffLine{' ', midOld[i]})
				i++
				j++
			} else if dp[i+1][j] >= dp[i][j+1] {
				diff = append(diff, diffLine{'-', midOld[i]})
				i++
			} else {
				diff = append(diff, diffLine{'+', midNew[j]})
				j++
			}
		}
		for ; i < om; i++ {
			diff = append(diff, diffLine{'-', midOld[i]})
		}
		for ; j < nm; j++ {
			diff = append(diff, diffLine{'+', midNew[j]})
		}
	} else {
		for _, l := range midOld {
			diff = append(diff, diffLine{'-', l})
		}
		for _, l := range midNew {
			diff = append(diff, diffLine{'+', l})
		}
	}
	for i := m - suffix; i < m; i++ {
		diff = append(diff, diffLine{' ', oldLines[i]})
	}

	type hunkRange struct{ start, end int }
	var ranges []hunkRange
	for i, dl := range diff {
		if dl.kind == ' ' {
			continue
		}
		start := i - 3
		if start < 0 {
			start = 0
		}
		end := i + 4
		if end > len(diff) {
			end = len(diff)
		}
		if len(ranges) > 0 && start <= ranges[len(ranges)-1].end {
			if end > ranges[len(ranges)-1].end {
				ranges[len(ranges)-1].end = end
			}
		} else {
			ranges = append(ranges, hunkRange{start, end})
		}
	}
	if len(ranges) == 0 {
		return ""
	}

	oldPos := make([]int, len(diff)+1)
	newPos := make([]int, len(diff)+1)
	for i, dl := range diff {
		oldPos[i+1] = oldPos[i]
		newPos[i+1] = newPos[i]
		if dl.kind != '+' {
			oldPos[i+1]++
		}
		if dl.kind != '-' {
			newPos[i+1]++
		}
	}

	oldHeader := "/dev/null"
	if existed {
		oldHeader = "a/" + displayPath
	}
	out := []string{
		fmt.Sprintf("diff --git a/%s b/%s", displayPath, displayPath),
		"--- " + oldHeader,
		"+++ b/" + displayPath,
	}
	for _, r := range ranges {
		oldCount := oldPos[r.end] - oldPos[r.start]
		newCount := newPos[r.end] - newPos[r.start]
		oldStart := oldPos[r.start]
		if oldCount > 0 {
			oldStart++
		}
		newStart := newPos[r.start]
		if newCount > 0 {
			newStart++
		}
		out = append(out, fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount))
		for i := r.start; i < r.end; i++ {
			dl := diff[i]
			hasNL := strings.HasSuffix(dl.text, "\n")
			lineText := strings.TrimSuffix(dl.text, "\n")
			out = append(out, fmt.Sprintf("%c%s", dl.kind, lineText))
			if !hasNL {
				out = append(out, `\ No newline at end of file`)
			}
		}
	}
	return strings.Join(out, "\n")
}

func (s *Service) acquireACPPool(ctx context.Context, entry EngineInfo, cwd string) (*acpPool, error) {
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	key := acpPoolKey{engineID: entry.ID, cwd: cwd}
	for {
		s.acpMu.Lock()
		if s.acpPools == nil {
			s.acpPools = make(map[acpPoolKey]*acpPool)
		}
		pool := s.acpPools[key]
		if pool == nil {
			pool = &acpPool{entry: entry, cwd: cwd, initDone: make(chan struct{}), sessions: make(map[string]*acpSession), starting: make(map[*acpSession]bool), pending: make(map[string][]acp.Notification), lastUsed: time.Now()}
			s.acpPools[key] = pool
			s.acpMu.Unlock()
			pool.driver = acp.NewNotificationDriver(func(n acp.Notification) { s.routeACPUpdate(pool, n) })
			var env []string
			if s.deps.ProxyEnv != nil {
				env = append(env, s.deps.ProxyEnv()...)
			}
			if len(entry.Env) > 0 {
				keys := make([]string, 0, len(entry.Env))
				for k := range entry.Env {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					env = append(env, k+"="+entry.Env[k])
				}
			}
			client, err := acpNewWithOptions(entry.Command, entry.Args, env, acp.NewOptions{
				Dir:                 cwd,
				NotificationHandler: pool.driver.HandleNotification,
				Handler: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
					return s.handleACPRequest(pool, ctx, method, raw)
				},
			})
			pool.client = client
			pool.driver.Client = client
			if err == nil {
				pool.initResponse, err = client.InitializeWith(ctx, acp.ClientInfo{Name: "tangbao", Version: "1"}, nil)
				if err != nil {
					_ = client.Close()
				}
			}
			pool.initErr = err
			if err != nil {
				s.acpMu.Lock()
				if s.acpPools[key] == pool {
					delete(s.acpPools, key)
				}
				s.acpMu.Unlock()
			}
			close(pool.initDone)
			return pool, err
		}
		s.acpMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-pool.initDone:
		}
		if pool.initErr != nil {
			return nil, pool.initErr
		}
		select {
		case <-pool.client.Failed():
			s.acpMu.Lock()
			if s.acpPools[key] == pool {
				delete(s.acpPools, key)
			}
			s.acpMu.Unlock()
			_ = pool.client.Close()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		default:
			return pool, nil
		}
	}
}

const (
	defaultIdleMinutes = 10
	maxIdleMinutes     = 1440
)

// NormalizeIdleMinutes validates an idle reclamation timeout in minutes.
// 0 disables reclamation; positive values 1..1440 are kept; negative or >1440 fall back to 10.
func NormalizeIdleMinutes(value int) int {
	if value < 0 || value > maxIdleMinutes {
		return defaultIdleMinutes
	}
	return value
}

// engineHasBusySessions reports whether engineID has any session currently
// executing a prompt turn, handling an active request, or starting up.
func (s *Service) engineHasBusySessions(engineID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, session := range s.sessions {
		if session == nil || session.engineID != engineID || session.stopped {
			continue
		}
		if session.activeRequests > 0 {
			return true
		}
		session.promptMu.Lock()
		inPrompt := session.promptCancel != nil
		session.promptMu.Unlock()
		if inPrompt {
			return true
		}
	}
	for _, tab := range s.tabs {
		if tab == nil || tab.engineID != engineID || tab.stopping {
			continue
		}
		select {
		case <-tab.ready:
		default:
			return true
		}
	}
	s.acpMu.Lock()
	for key, pool := range s.acpPools {
		if key.engineID != engineID || pool == nil {
			continue
		}
		select {
		case <-pool.initDone:
		default:
			s.acpMu.Unlock()
			return true
		}
		pool.mu.Lock()
		starting := len(pool.starting) > 0
		pool.mu.Unlock()
		if starting {
			s.acpMu.Unlock()
			return true
		}
	}
	s.acpMu.Unlock()
	return false
}

func (s *Service) reclaimIdle() {
	if s.reclaimDone != nil {
		defer close(s.reclaimDone)
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.reclaimStop:
			return
		case <-ticker.C:
		}
		if s.isClosing() {
			return
		}
		minutes := defaultIdleMinutes
		if s.deps.IdleMinutes != nil {
			minutes = NormalizeIdleMinutes(s.deps.IdleMinutes())
		}
		if minutes == 0 {
			continue
		}
		s.reclaimIdlePools(time.Now(), time.Duration(minutes)*time.Minute)
	}
}

func (s *Service) reclaimIdlePools(now time.Time, timeout time.Duration) {
	var closing []struct {
		key  acpPoolKey
		pool *acpPool
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	s.acpMu.Lock()
	for key, pool := range s.acpPools {
		select {
		case <-pool.initDone:
		default:
			continue
		}
		if pool.initErr != nil {
			continue
		}
		if !pool.startMu.TryLock() {
			continue
		}
		pool.mu.Lock()
		lastUsed := pool.lastUsed
		idle := len(pool.starting) == 0 && now.Sub(lastUsed) >= timeout
		pool.mu.Unlock()
		for _, session := range s.sessions {
			if session.pool == pool && (session.activeRequests != 0 || now.Sub(session.lastActive) < timeout) {
				idle = false
				break
			}
		}
		if idle {
			pool.mu.Lock()
			pool.reclaimDone = make(chan struct{})
			pool.mu.Unlock()
			closing = append(closing, struct {
				key  acpPoolKey
				pool *acpPool
			}{key, pool})
		} else {
			pool.startMu.Unlock()
		}
	}
	s.acpMu.Unlock()
	s.mu.Unlock()
	for _, item := range closing {
		_ = s.stopACPPoolSessions(item.pool)
		_ = item.pool.client.Close()
		s.acpMu.Lock()
		if s.acpPools[item.key] == item.pool {
			delete(s.acpPools, item.key)
		}
		s.acpMu.Unlock()
		close(item.pool.reclaimDone)
		item.pool.startMu.Unlock()
	}
}

func (s *Service) closeRemainingACPPools() {
	s.acpMu.Lock()
	var remaining []struct {
		key  acpPoolKey
		pool *acpPool
	}
	for key, pool := range s.acpPools {
		select {
		case <-pool.initDone:
		default:
			continue
		}
		remaining = append(remaining, struct {
			key  acpPoolKey
			pool *acpPool
		}{key: key, pool: pool})
		delete(s.acpPools, key)
	}
	s.acpMu.Unlock()
	for _, item := range remaining {
		if item.pool.client != nil {
			_ = item.pool.client.Close()
		}
	}
}

var (
	acpStartTimeout           = 60 * time.Second
	acpStartWarmRetryDelay    = 250 * time.Millisecond
	acpStartRecycleRetryDelay = 400 * time.Millisecond
)

const acpStartMaxAttempts = 3

func isACPAuthError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "authentication required") || strings.Contains(msg, "auth_required")
}

// isTransientACPStartError identifies transient startup failures such as
// Antigravity's cold-start SQLite/trajectory race (JSON-RPC -32603) or an
// adapter transport closing mid-startup. Auth, invalid-params, unsupported
// methods, and context cancellation/deadline errors are never retried.
func isTransientACPStartError(err error) bool {
	if err == nil || isACPAuthError(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var rpcErr *acp.RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Code == -32603 || rpcErr.Code == -1
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "transport closed") || strings.Contains(msg, "adapter exited")
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func formatACPStartError(engineID string, err error, attempts int, stderr string) error {
	if err == nil {
		return nil
	}
	base := err.Error()
	var details []string
	var rpcErr *acp.RPCError
	if errors.As(err, &rpcErr) && len(rpcErr.Data) > 0 {
		raw := strings.TrimSpace(string(rpcErr.Data))
		if raw != "" && raw != "null" && !strings.Contains(base, raw) {
			if len(raw) > 240 {
				raw = raw[:240] + "…"
			}
			details = append(details, raw)
		}
	}
	if attempts > 1 {
		details = append(details, fmt.Sprintf("retried %d times", attempts-1))
	}
	if trimmed := strings.TrimSpace(stderr); trimmed != "" {
		lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
		tail := ""
		for i := len(lines) - 1; i >= 0; i-- {
			if line := strings.TrimSpace(lines[i]); line != "" {
				tail = line
				break
			}
		}
		if tail != "" && !strings.Contains(base, tail) {
			if len(tail) > 240 {
				tail = tail[:240] + "…"
			}
			details = append(details, "stderr: "+tail)
		}
	}
	if len(details) == 0 {
		return err
	}
	return fmt.Errorf("%w (%s)", err, strings.Join(details, "; "))
}

func (s *Service) evictEmptyACPPool(pool *acpPool) {
	if pool == nil {
		return
	}
	pool.mu.Lock()
	empty := len(pool.sessions) == 0
	pool.mu.Unlock()
	if !empty {
		return
	}
	s.acpMu.Lock()
	for k, candidate := range s.acpPools {
		if candidate == pool {
			delete(s.acpPools, k)
		}
	}
	s.acpMu.Unlock()
	if pool.client != nil {
		_ = pool.client.Close()
	}
}

func (s *Service) evictIfEmptyACPPool(pool *acpPool) {
	if pool == nil {
		return
	}
	// If another goroutine already holds startMu, it is either starting a new
	// session on this pool or reclaiming/closing it (e.g. reclaimIdlePools
	// waiting on stopDone); do not block and deadlock.
	if !pool.startMu.TryLock() {
		return
	}
	pool.mu.Lock()
	empty := len(pool.sessions) == 0 && len(pool.starting) == 0
	pool.mu.Unlock()
	if !empty {
		pool.startMu.Unlock()
		return
	}
	s.acpMu.Lock()
	for k, candidate := range s.acpPools {
		if candidate == pool {
			delete(s.acpPools, k)
		}
	}
	s.acpMu.Unlock()
	pool.startMu.Unlock()
	if pool.client != nil {
		_ = pool.client.Close()
	}
}

func (s *Service) acquireLiveACPPool(ctx context.Context, entry EngineInfo, cwd string) (*acpPool, error) {
	for {
		pool, err := s.acquireACPPool(ctx, entry, cwd)
		if err != nil {
			if isACPAuthError(err) || isTransientACPStartError(err) {
				s.evictEmptyACPPool(pool)
			}
			return nil, err
		}
		pool.startMu.Lock()
		select {
		case <-pool.client.Failed():
			pool.startMu.Unlock()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			continue
		default:
			return pool, nil
		}
	}
}

func (s *Service) startACP(entry EngineInfo, cwd, projectPath, engineID, providerID, model, resumeID string, replayHistory bool, key, secret string, frames func(events.Event) error, fail func(error) (string, error)) (string, error) {
	var err error
	ctx, cancelStart := context.WithTimeout(context.Background(), acpStartTimeout)
	defer cancelStart()
	pool, err := s.acquireLiveACPPool(ctx, entry, cwd)
	if err != nil {
		return fail(err)
	}
	client := pool.client
	sessionCtx, cancelSession := context.WithCancel(context.Background())
	// Every adapter session owns fresh decoders, including resumes that reuse an ID.
	session := &acpSession{
		client:      client,
		pool:        pool,
		session:     resumeID,
		cwd:         cwd,
		normalizer:  s.newNormalizer(),
		ctx:         sessionCtx,
		cancel:      cancelSession,
		secret:      secret,
		canSetModel: true,
		models:      &ACPModels{AvailableModels: []ACPModel{}, CanSetModel: true},
		projectPath: projectPath,
		engineID:    engineID,
		providerID:  providerID,
		model:       model,
		lastActive:  time.Now(),
		snapshots:   &tools.FileSnapshots{},
	}
	session.emitter.SetSink(frames)
	installed := false
	defer func() {
		if !installed {
			cancelSession()
		}
	}()
	bindPool := func(target *acpPool) {
		var capabilities struct {
			AgentCapabilities struct {
				LoadSession bool `json:"loadSession"`
			} `json:"agentCapabilities"`
		}
		_ = json.Unmarshal(target.initResponse, &capabilities)
		session.client = target.client
		session.pool = target
		session.loadSession = capabilities.AgentCapabilities.LoadSession
		session.applyConfigOptions(target.initResponse)
		target.mu.Lock()
		target.starting[session] = true
		target.lastUsed = time.Now()
		target.mu.Unlock()
		target.startMu.Unlock()
	}
	unbindPool := func(target *acpPool) {
		if target == nil {
			return
		}
		target.mu.Lock()
		delete(target.starting, session)
		if len(target.starting) == 0 {
			clear(target.pending)
		}
		target.lastUsed = time.Now()
		target.mu.Unlock()
	}
	bindPool(pool)
	defer func() {
		unbindPool(session.pool)
	}()
	var response json.RawMessage
	var id string
	loaded := false
	if resumeID != "" && session.loadSession {
		if !replayHistory {
			session.suppressingReplay.Store(true)
		} else {
			session.replayMu.Lock()
			session.replayActive = true
			session.replayMu.Unlock()
		}
		if pool.driver != nil {
			response, err = pool.driver.LoadSessionWith(ctx, resumeID, cwd)
		} else {
			response, err = client.LoadSessionWith(ctx, resumeID, cwd)
		}
		if err == nil {
			var result struct {
				SessionID string `json:"sessionId"`
			}
			if err = json.Unmarshal(response, &result); err != nil {
				session.suppressingReplay.Store(false)
				session.replayMu.Lock()
				session.replayActive = false
				session.replayMu.Unlock()
				return fail(err)
			}
			id = resumeID
			if result.SessionID != "" {
				id = result.SessionID
			}
			loaded = true
		} else {
			session.suppressingReplay.Store(false)
			session.replayMu.Lock()
			session.replayActive = false
			session.replayMu.Unlock()
			select {
			case <-client.Failed():
				return fail(err)
			default:
			}
			log.Printf("[acphost] session/load failed for %s: %v; starting a fresh session", resumeID, err)
			pool.mu.Lock()
			delete(pool.pending, resumeID)
			session.session = ""
			pool.mu.Unlock()
		}
	}
	if id == "" {
		var params map[string]any
		if model != "" {
			params = map[string]any{"model": model}
		}
		for attempt := 1; attempt <= acpStartMaxAttempts; attempt++ {
			s.mu.Lock()
			s.newSessionCount++
			s.mu.Unlock()
			if pool.driver != nil {
				response, err = pool.driver.NewSessionWith(ctx, cwd, params)
			} else {
				response, err = client.NewSessionWith(ctx, cwd, params)
			}
			if err == nil {
				break
			}
			stderrText := ""
			if client != nil {
				stderrText = client.Stderr()
			}
			if isACPAuthError(err) {
				s.evictEmptyACPPool(pool)
				return fail(err)
			}
			if !isTransientACPStartError(err) || attempt == acpStartMaxAttempts || ctx.Err() != nil {
				if isTransientACPStartError(err) {
					s.evictEmptyACPPool(pool)
				}
				return fail(formatACPStartError(engineID, err, attempt, stderrText))
			}
			clientFailed := false
			select {
			case <-client.Failed():
				clientFailed = true
			default:
			}
			if attempt == 1 && !clientFailed {
				// First transient -32603 (e.g. Antigravity cold-start trajectory DB race)
				// usually succeeds immediately once the backend finishes warming up.
				log.Printf("[acphost] session/new transient error for %s (attempt %d/%d): %v; retrying on warm pool", engineID, attempt, acpStartMaxAttempts, err)
				if waitErr := sleepWithContext(ctx, acpStartWarmRetryDelay); waitErr != nil {
					return fail(formatACPStartError(engineID, err, attempt, stderrText))
				}
				continue
			}
			// Recycle an empty poisoned/failed adapter process and retry on a fresh pool.
			log.Printf("[acphost] session/new transient error for %s (attempt %d/%d): %v; recycling adapter pool", engineID, attempt, acpStartMaxAttempts, err)
			unbindPool(pool)
			session.pool = nil
			s.evictEmptyACPPool(pool)
			if waitErr := sleepWithContext(ctx, acpStartRecycleRetryDelay); waitErr != nil {
				return fail(formatACPStartError(engineID, err, attempt, stderrText))
			}
			nextPool, acquireErr := s.acquireLiveACPPool(ctx, entry, cwd)
			if acquireErr != nil {
				return fail(formatACPStartError(engineID, acquireErr, attempt, stderrText))
			}
			pool = nextPool
			client = pool.client
			bindPool(pool)
		}
		var result struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(response, &result) != nil || result.SessionID == "" {
			return fail(errors.New("adapter returned no session id"))
		}
		id = result.SessionID
	}
	session.applyConfigOptions(response)
	session.applyModes(response)
	session.applyModels(response)
	pool.mu.Lock()
	session.session = id
	if pool.sessions[id] != nil {
		pool.mu.Unlock()
		return fail(errors.New("adapter returned an already active session id"))
	}
	session.updateMu.Lock()
	s.sessionMappings.registerPoolSession(pool, id, session)
	pending := pool.pending[id]
	delete(pool.pending, id)
	if loaded && resumeID != "" && resumeID != id {
		if extra := pool.pending[resumeID]; len(extra) > 0 {
			pending = append(extra, pending...)
		}
		delete(pool.pending, resumeID)
	}
	pool.mu.Unlock()
	for _, notification := range pending {
		if loaded && !replayHistory {
			session.applyConfigUpdate(notification.Params)
			session.applyModeUpdate(notification.Params)
			session.availableCommands(notification.Params)
		} else {
			s.emitUpdate(session, notification, nil)
		}
	}
	session.updateMu.Unlock()

	if key == "" {
		key = id
	}
	s.mu.Lock()
	s.sessionRegistry().registerSession(key, session)
	s.mu.Unlock()
	installed = true
	if loaded {
		// Drain any non-driver buffered replay notifications while suppressingReplay /
		// replayActive is active so replay either stays suppressed or finishes cleanly
		// before live turns begin.
		s.drainConfigNotifications(session)
		session.suppressingReplay.Store(false)
		session.replayMu.Lock()
		session.replayActive = false
		session.replayMu.Unlock()
	}
	if !strings.HasPrefix(key, "\x00restart:") {
		s.emitSessionFrame(session, events.Runtime(events.SessionChanged{SessionID: id, CanResume: session.canResume()}))
	}
	if models := session.getModels(); models != nil {
		s.emitSessionFrame(session, events.Runtime(events.ModelsUpdated{Models: models}))
	}
	if opts := session.getConfigOptions(); len(opts) > 0 {
		s.emitSessionFrame(session, events.Runtime(events.ConfigUpdated{Options: opts}))
	}
	s.emitSessionFrame(session, events.Runtime(events.ModesUpdated{Modes: session.getModes()}))
	if loaded {
		if commands := session.getCommands(); len(commands) > 0 {
			s.emitSessionFrame(session, events.Runtime(events.CommandsUpdated{Commands: commands}))
		}
	}
	s.drainConfigNotifications(session)
	if err := s.recordCapabilities(session); err != nil {
		return fail(errors.Join(fmt.Errorf("save engine capabilities: %w", err), s.Stop(key)))
	}
	if s.deps.PersistChoice != nil {
		if err := s.deps.PersistChoice(engineID, providerID, model); err != nil {
			_ = s.Stop(key)
			return fail(err)
		}
	}
	return id, nil
}

// restartACP resumes the same adapter session without replacing a concurrently stopped tab.
func (s *Service) restartACP(key string, old *acpSession, frames func(events.Event) error) error {
	s.mu.Lock()
	if s.closing {
		reason := s.closeReasonLocked()
		s.mu.Unlock()
		return reason
	}
	if old.stopped || s.sessions[key] != old {
		s.mu.Unlock()
		return errors.New("unknown engine session")
	}
	s.tabSequence++
	temporaryKey := fmt.Sprintf("\x00restart:%d", s.tabSequence)
	s.mu.Unlock()
	if old.pool != nil {
		old.pool.mu.Lock()
		closeACPUpdatesLocked(old.pool, old)
		s.sessionMappings.unregisterPoolSession(old.pool, old.session, old)
		old.pool.mu.Unlock()
	}
	id, err := s.start(old.projectPath, old.engineID, old.providerID, old.model, old.session, temporaryKey, nil)
	if err != nil {
		if old.pool != nil {
			s.mu.Lock()
			if !old.stopped && old == s.sessions[key] {
				old.pool.mu.Lock()
				if nil == old.pool.sessions[old.session] {
					s.sessionMappings.registerPoolSession(old.pool, old.session, old)
				}
				old.pool.mu.Unlock()
			}
			s.mu.Unlock()
		}
		return err
	}
	s.mu.Lock()
	replacement := s.sessions[temporaryKey]
	if old.stopped || s.sessions[key] != old || replacement == nil {
		s.mu.Unlock()
		if replacement != nil {
			_ = s.stopACPSession(replacement, nil)
		}
		return errors.New("engine session stopped during restart")
	}
	s.sessionRegistry().unregisterSession(temporaryKey)
	replacement.taskID, replacement.role, replacement.readOnly = old.taskID, old.role, old.readOnly
	replacement.historyPrefix = old.historyPrefix
	s.sessionMappings.registerSession(key, replacement)
	for _, tab := range s.tabs {
		if tab.key == key {
			tab.id = id
			break
		}
	}
	s.mu.Unlock()
	if old.cancel != nil {
		old.cancel()
	}
	s.mu.Lock()
	tabID := key
	for id, tab := range s.tabs {
		if tab.key == key {
			tabID = id
			break
		}
	}
	s.mu.Unlock()
	s.EmitTaskEvent(tabID, events.Runtime(events.SessionChanged{SessionID: id, CanResume: replacement.canResume()}), frames)
	return nil
}
