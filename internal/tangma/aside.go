package tangma

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"tangbao/agent"
	"tangbao/internal/events"
)

// AsideProvider marks custom test providers that support parallel non-blocking
// side triage and read-only answers while a Deep run is active.
type AsideProvider interface {
	AsideCapable() bool
}

type triageAction string

const (
	triageAnswerReadOnly triageAction = "ANSWER_READONLY"
	triageSteerInject    triageAction = "STEER_INJECT"
	triageSteerPivot     triageAction = "STEER_PIVOT"
	triageSteerFollowup  triageAction = "STEER_FOLLOWUP"
	triageStopAll        triageAction = "STOP_ALL"
)

type triageResult struct {
	Action triageAction `json:"action"`
	Reply  string       `json:"reply"`
}

const (
	asideMaxOutputTokens    = 1024
	triageMaxOutputTokens   = 384
	asideTimeout            = 35 * time.Second
	asideMaxToolArgRunes    = 160
	asideMaxToolResultRunes = 1800
	asideMaxToolCallsPerMsg = 6
)

// SupportsAside reports whether the active session can run non-interrupting
// parallel /btw replies and structured mid-run triage without blocking Deep.
func (s *Service) SupportsAside(tabID string) bool {
	session, err := s.session(tabID)
	if err != nil {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.running || !session.accepting || session.asideClosing || session.agent == nil || session.agent.Provider == nil {
		return false
	}
	if _, ok := session.agent.Provider.(*Provider); ok {
		return true
	}
	if ap, ok := session.agent.Provider.(AsideProvider); ok {
		return ap.AsideCapable()
	}
	return false
}

// DispatchAside handles user input sent while a Deep turn is running.
func (s *Service) DispatchAside(tabID, text string, images []string, emit func(string, events.Event)) error {
	return s.DispatchAsideMessage(tabID, agent.Message{Content: text, Images: images}, emit)
}

// DispatchAsideMessage handles mid-run user input while preserving MsgID,
// attachments, images, and metadata:
//   - Explicit `/btw <question>` streams a read-only answer directly on LaneReflex.
//   - Normal mid-run messages run a non-streaming structured 5-way triage:
//     ANSWER_READONLY | STEER_INJECT | STEER_PIVOT | STEER_FOLLOWUP | STOP_ALL.
//   - Deep remains the sole task worker. Supplements, pivots, and follow-ups are
//     silent by default (no chatty ack bubble); only read-only Q&A, explicit stop
//     confirmations, and already-submitted external-action notices speak immediately.
func (s *Service) DispatchAsideMessage(tabID string, input agent.Message, emit func(string, events.Event)) error {
	text := input.Content
	images := input.Images
	trimmed := strings.TrimSpace(text)
	if trimmed == "" && len(images) == 0 && len(input.Attachments) == 0 {
		return errors.New("message is empty")
	}
	session, err := s.session(tabID)
	if err != nil {
		return err
	}

	explicitBTW, question := parseBTWPrefix(text, trimmed)
	asideRunID := "aside-" + rand.Text()
	userMsgID := strings.TrimSpace(input.MsgID)
	if userMsgID == "" {
		userMsgID = rand.Text()
	}
	replyMsgID := rand.Text()

	steerMsg := input
	steerMsg.MsgID = userMsgID
	steerMsg.Images = append([]string(nil), images...)
	if len(input.Attachments) > 0 {
		steerMsg.Attachments = append(input.Attachments[:0:0], input.Attachments...)
	}
	if len(input.Mentions) > 0 {
		steerMsg.Mentions = append([]string(nil), input.Mentions...)
	}

	session.mu.Lock()
	if !session.running || !session.accepting || session.agent == nil || session.agent.Provider == nil {
		session.mu.Unlock()
		return ErrTurnNotAccepting
	}
	companion := session.companion
	if companion == "" {
		companion = "tangma"
	}
	kind := events.SessionKindMain
	if strings.HasPrefix(session.chat, "side-") {
		kind = events.SessionKindSide
	}
	model := session.model
	provID := session.providerID
	fire := func(payload events.Payload) {
		if emit == nil {
			return
		}
		ev := events.Runtime(payload)
		ev.SessionID = tabID
		ev.RunID = asideRunID
		ev.CompanionID = companion
		ev.SessionKind = kind
		ev.Lane = events.LaneReflex
		ev.ReplyToMsgID = userMsgID
		emit(tabID, ev)
	}

	if session.asideClosing {
		session.mu.Unlock()
		if explicitBTW {
			return errors.New("当前轮次即将结束，请稍后发送")
		}
		action := fallbackTriageAction(question)
		if action == triageStopAll {
			_ = s.cancel(session)
			return nil
		}
		return s.SteerMessage(tabID, events.SteerFollowup, steerMsg)
	}

	sideProv := session.asideProvider
	if sideProv == nil {
		sideProv = buildAsideProvider(session.agent.Provider, session.systemPrompt, session.cacheKey)
	}
	runCtx := session.runCtx
	previous, done := session.enterTriageLocked()
	session.mu.Unlock()

	go func() {
		defer session.leaveTriage(done)
		if previous != nil {
			select {
			case <-previous:
			case <-runCtx.Done():
				fire(events.RunFinished{
					Status:      events.RunStatusCancelled,
					StopReason:  events.StopReasonAborted,
					ErrorCode:   events.ErrorCodeCancelled,
					Termination: "turn_ended",
				})
				return
			}
		}

		session.mu.Lock()
		live := session.liveSnapshotLocked()
		asideCtx := append([]agent.Message(nil), session.asideContext...)
		asidePending := append([]agent.Message(nil), session.asidePending...)
		if session.asideProvider != nil {
			sideProv = session.asideProvider
		}
		session.mu.Unlock()

		ctx, cancel := context.WithTimeout(runCtx, asideTimeout)
		defer cancel()

		trailing := agent.Message{
			Role:           "user",
			Content:        buildAsideUserPrompt(question, live, explicitBTW),
			Images:         append([]string(nil), images...),
			Attachments:    append([]agent.Attachment(nil), steerMsg.Attachments...),
			AttachmentText: steerMsg.AttachmentText,
			MsgID:          userMsgID,
			Lane:           string(events.LaneReflex),
		}
		msgs := buildAsideMessages(asideCtx, asidePending, trailing)

		if explicitBTW {
			fire(events.RunStarted{EngineID: "tangma", ProviderID: provID, Model: model})
			var replyBuf strings.Builder
			_, callErr := sideProv.Complete(ctx, msgs, nil, func(frame agent.Frame) error {
				if frame.Type == agent.FrameUsage && frame.Usage != nil {
					emitAsideUsage(fire, frame.Usage)
					return nil
				}
				if frame.Type != agent.FrameDelta || frame.Text == "" {
					return nil
				}
				replyBuf.WriteString(frame.Text)
				fire(events.TextDelta{Text: frame.Text, MessageID: replyMsgID})
				return nil
			})
			if callErr != nil {
				if runCtx.Err() != nil {
					fire(events.RunFinished{
						Status:      events.RunStatusCancelled,
						StopReason:  events.StopReasonAborted,
						ErrorCode:   events.ErrorCodeCancelled,
						Termination: "turn_ended",
					})
					return
				}
				fire(events.Failure(callErr.Error(), events.ErrorCodeProviderError))
				return
			}
			replyText := strings.TrimSpace(replyBuf.String())
			if replyText == "" {
				fire(events.Failure("旁路回复为空", events.ErrorCodeProviderError))
				return
			}
			recordAsideQA(session, steerMsg, replyMsgID, replyText)
			fire(events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop})
			return
		}

		// Non-streaming structured triage: NEVER stream raw triage text to UI.
		triageProv := buildTriageProvider(sideProv)
		var rawBuf strings.Builder
		_, callErr := triageProv.Complete(ctx, msgs, nil, func(frame agent.Frame) error {
			if frame.Type == agent.FrameUsage && frame.Usage != nil {
				emitAsideUsage(fire, frame.Usage)
				return nil
			}
			if frame.Type == agent.FrameDelta && frame.Text != "" {
				rawBuf.WriteString(frame.Text)
			}
			return nil
		})

		if callErr != nil && runCtx.Err() != nil {
			fire(events.RunFinished{
				Status:      events.RunStatusCancelled,
				StopReason:  events.StopReasonAborted,
				ErrorCode:   events.ErrorCodeCancelled,
				Termination: "turn_ended",
			})
			return
		}

		var res triageResult
		if callErr != nil {
			res.Action = fallbackTriageAction(question)
		} else {
			res = parseTriageResponse(rawBuf.String(), question)
		}

		// Guardrail: attachments or images are task inputs for Deep, never read-only side answers.
		if res.Action == triageAnswerReadOnly && (len(steerMsg.Attachments) > 0 || len(steerMsg.Images) > 0) {
			res.Action = triageSteerInject
			res.Reply = ""
		}
		// Guardrail: never allow empty read-only replies or shadow task-work replies.
		if res.Action == triageAnswerReadOnly && (strings.TrimSpace(res.Reply) == "" || looksLikeTaskReplacement(question)) {
			if looksLikeTaskReplacement(question) {
				res.Action = triageSteerPivot
			} else {
				res.Action = triageSteerInject
			}
			res.Reply = ""
		}

		// Re-read live state right before acting so in-flight tool notices are truthful.
		session.mu.Lock()
		liveNow := session.liveSnapshotLocked()
		session.mu.Unlock()

		switch res.Action {
		case triageAnswerReadOnly:
			replyText := strings.TrimSpace(res.Reply)
			fire(events.RunStarted{EngineID: "tangma", ProviderID: provID, Model: model})
			fire(events.TextDelta{Text: replyText, MessageID: replyMsgID})
			recordAsideQA(session, steerMsg, replyMsgID, replyText)
			fire(events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop})

		case triageStopAll:
			replyText := strings.TrimSpace(res.Reply)
			if liveNow.InFlightTool != nil {
				replyText = fmt.Sprintf("已停止当前任务；操作「%s」在停止前已提交，结果待核实（未声称撤回）。", liveNow.InFlightTool.Name)
			} else if replyText == "" {
				replyText = "已停止当前任务。"
			}
			_ = s.cancel(session)
			fire(events.RunStarted{EngineID: "tangma", ProviderID: provID, Model: model})
			fire(events.TextDelta{Text: replyText, MessageID: replyMsgID})
			recordAsideQA(session, steerMsg, replyMsgID, replyText)
			fire(events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.StopReasonStop})

		case triageSteerInject, triageSteerPivot, triageSteerFollowup:
			mode := events.SteerInject
			switch res.Action {
			case triageSteerPivot:
				mode = events.SteerPivot
			case triageSteerFollowup:
				mode = events.SteerFollowup
			}
			if steerErr := s.SteerMessage(tabID, mode, steerMsg); steerErr != nil {
				if errors.Is(steerErr, ErrTurnNotAccepting) {
					fire(events.RunFinished{
						Status:      events.RunStatusCancelled,
						StopReason:  events.StopReasonAborted,
						ErrorCode:   events.ErrorCodeCancelled,
						Termination: "turn_ended",
					})
					return
				}
				fire(events.Failure(steerErr.Error(), events.ErrorCodeInternal))
				return
			}
			// Silent by default for supplements/pivots/follow-ups.
			// Exception: if user prohibited an action that is ALREADY submitted/in-flight
			// (non-read-only tool), report the truthful state immediately without claiming retraction.
			if mode == events.SteerInject && liveNow.InFlightTool != nil && !isReadOnlyToolName(liveNow.InFlightTool.Name) && looksLikeActionProhibition(question) {
				fire(events.Notice{
					Text: fmt.Sprintf("操作「%s」已提交并正在等待回执，无法撤回；已阻止后续未开始操作。", liveNow.InFlightTool.Name),
				})
			}
		}
	}()
	return nil
}

func emitAsideUsage(fire func(events.Payload), u *agent.Usage) {
	if u == nil {
		return
	}
	fire(events.UsageUpdated{
		UnreportedInput:  u.UnreportedInput,
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
	})
}

func recordAsideQA(session *Session, userInput agent.Message, replyMsgID, replyText string) {
	session.mu.Lock()
	session.asidePending = append(session.asidePending,
		agent.Message{
			Role:           "user",
			Content:        userInput.Content,
			Images:         append([]string(nil), userInput.Images...),
			Attachments:    append([]agent.Attachment(nil), userInput.Attachments...),
			AttachmentText: userInput.AttachmentText,
			MsgID:          userInput.MsgID,
			Lane:           string(events.LaneReflex),
		},
		agent.Message{
			Role:       "assistant",
			Content:    replyText,
			MsgID:      replyMsgID,
			ReplyTo:    userInput.MsgID,
			Lane:       string(events.LaneReflex),
			StopReason: "stop",
		},
	)
	session.mu.Unlock()
}

func parseBTWPrefix(raw, trimmed string) (bool, string) {
	if !strings.HasPrefix(trimmed, "/btw") {
		return false, raw
	}
	after := trimmed[len("/btw"):]
	if after == "" {
		return false, raw
	}
	r, _ := utf8.DecodeRuneInString(after)
	if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
		return false, raw
	}
	rest := strings.TrimSpace(after)
	if rest == "" {
		return false, raw
	}
	return true, rest
}

// buildAsideProvider creates a detached provider copy suitable for fast parallel
// tool-free aside calls across Anthropic, OpenAI Chat/Responses, and Codex OAuth.
func buildAsideProvider(prov agent.Provider, sysPrompt, cacheKey string) agent.Provider {
	p, ok := prov.(*Provider)
	if !ok || p == nil {
		return prov
	}
	copyP := *p
	if copyP.MaxOutput <= 0 || copyP.MaxOutput > asideMaxOutputTokens {
		copyP.MaxOutput = asideMaxOutputTokens
	}
	// Disable reasoning effort on aside so thinking budgets never starve short replies.
	copyP.ReasoningEffort = ""
	if copyP.SystemPrompt == "" {
		copyP.SystemPrompt = sysPrompt
	}
	if copyP.CacheKey == "" {
		copyP.CacheKey = cacheKey
	}
	// codex-oauth binds session_id, x-client-request-id, and turn-state tracking to CacheKey;
	// isolate the aside key so concurrent side calls never collide with the streaming Deep turn.
	if copyP.Kind == "codex-oauth" && copyP.CacheKey != "" && !strings.HasSuffix(copyP.CacheKey, ":aside") {
		copyP.CacheKey += ":aside"
	}
	return &copyP
}

func buildTriageProvider(prov agent.Provider) agent.Provider {
	p, ok := prov.(*Provider)
	if !ok || p == nil {
		return prov
	}
	copyP := *p
	if copyP.MaxOutput <= 0 || copyP.MaxOutput > triageMaxOutputTokens {
		copyP.MaxOutput = triageMaxOutputTokens
	}
	copyP.ReasoningEffort = ""
	return &copyP
}

// buildAsideMessages builds a protocol-clean, tool-free message list for aside calls:
//   - System messages are preserved verbatim so L1/L2 prefix caching stays hot.
//   - Assistant tool calls are converted into concise text annotations (ToolCalls = nil).
//   - Tool result messages are converted into bounded user text notes.
//   - Consecutive non-system messages with the same role are merged.
//   - The first non-system message is guaranteed to be role "user", and the list ends on trailing "user".
func buildAsideMessages(asideCtx, asidePending []agent.Message, trailing agent.Message) []agent.Message {
	systems := make([]agent.Message, 0, 4)
	convo := make([]agent.Message, 0, len(asideCtx)+len(asidePending)+2)

	appendConvo := func(role, text string, images []string) {
		text = strings.TrimSpace(text)
		if text == "" && len(images) == 0 {
			return
		}
		if len(convo) > 0 && convo[len(convo)-1].Role == role {
			if text != "" {
				if convo[len(convo)-1].Content != "" {
					convo[len(convo)-1].Content += "\n\n" + text
				} else {
					convo[len(convo)-1].Content = text
				}
			}
			if role == "user" && len(images) > 0 {
				convo[len(convo)-1].Images = append(convo[len(convo)-1].Images, images...)
			}
			return
		}
		msg := agent.Message{
			Role:    role,
			Content: text,
		}
		if role == "user" && len(images) > 0 {
			msg.Images = append([]string(nil), images...)
		}
		convo = append(convo, msg)
	}

	ingest := func(list []agent.Message) {
		for _, m := range list {
			switch m.Role {
			case "system":
				systems = append(systems, m)
			case "user":
				appendConvo("user", m.ModelTextWith(agent.ModelTextOptions{AcceptsImages: true, CanInspectImages: false, Historical: true}), m.Images)
			case "assistant":
				text := strings.TrimSpace(m.Content)
				if len(m.ToolCalls) > 0 {
					summary := summarizeAsideToolCalls(m.ToolCalls)
					if text != "" && summary != "" {
						text = text + "\n" + summary
					} else if summary != "" {
						text = summary
					}
				}
				appendConvo("assistant", text, nil)
			case "tool":
				label := strings.TrimSpace(m.Name)
				if label == "" {
					label = strings.TrimSpace(m.ToolName)
				}
				if label == "" {
					label = "tool"
				}
				body := truncateRunes(strings.TrimSpace(m.Content), asideMaxToolResultRunes)
				if body == "" {
					body = "(空输出)"
				}
				appendConvo("user", fmt.Sprintf("[工具结果 %s]: %s", label, body), nil)
			}
		}
	}

	ingest(asideCtx)
	ingest(asidePending)
	appendConvo("user", trailing.ModelTextWith(agent.ModelTextOptions{AcceptsImages: true, CanInspectImages: false, Historical: false}), trailing.Images)

	if len(convo) > 0 && convo[0].Role != "user" {
		convo = append([]agent.Message{{Role: "user", Content: "[继续当前对话]"}}, convo...)
	}

	out := make([]agent.Message, 0, len(systems)+len(convo))
	out = append(out, systems...)
	out = append(out, convo...)
	return out
}

func summarizeAsideToolCalls(calls []agent.ToolCall) string {
	if len(calls) == 0 {
		return ""
	}
	limit := len(calls)
	if limit > asideMaxToolCallsPerMsg {
		limit = asideMaxToolCallsPerMsg
	}
	parts := make([]string, 0, limit+1)
	for i := 0; i < limit; i++ {
		c := calls[i]
		name := strings.TrimSpace(c.Name)
		if name == "" {
			name = "tool"
		}
		arg := truncateRunes(strings.TrimSpace(string(c.Input)), asideMaxToolArgRunes)
		if arg != "" && arg != "{}" {
			parts = append(parts, fmt.Sprintf("%s(%s)", name, arg))
		} else {
			parts = append(parts, name)
		}
	}
	if len(calls) > limit {
		parts = append(parts, fmt.Sprintf("...+%d", len(calls)-limit))
	}
	return "[已调用工具: " + strings.Join(parts, "; ") + "]"
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

func parseTriageResponse(raw, question string) triageResult {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return triageResult{Action: fallbackTriageAction(question)}
	}
	// Strip optional markdown code fences around JSON.
	candidate := trimmed
	if strings.HasPrefix(candidate, "```") {
		if nl := strings.IndexByte(candidate, '\n'); nl >= 0 {
			candidate = candidate[nl+1:]
		}
		if end := strings.LastIndex(candidate, "```"); end >= 0 {
			candidate = candidate[:end]
		}
		candidate = strings.TrimSpace(candidate)
	}
	if start := strings.IndexByte(candidate, '{'); start >= 0 {
		if end := strings.LastIndexByte(candidate, '}'); end > start {
			var parsed triageResult
			if err := json.Unmarshal([]byte(candidate[start:end+1]), &parsed); err == nil {
				if norm, ok := normalizeTriageAction(string(parsed.Action)); ok {
					parsed.Action = norm
					parsed.Reply = strings.TrimSpace(parsed.Reply)
					return parsed
				}
			}
		}
	}
	// Also tolerate single-line directive format: ACTION: <NAME>\nREPLY: <TEXT>
	firstLine, rest, _ := strings.Cut(trimmed, "\n")
	cleanFirst := strings.TrimSpace(strings.Trim(firstLine, "*`_[] "))
	cleanFirst = strings.TrimPrefix(strings.ToUpper(cleanFirst), "ACTION:")
	cleanFirst = strings.TrimSpace(cleanFirst)
	if norm, ok := normalizeTriageAction(cleanFirst); ok {
		reply := strings.TrimSpace(rest)
		if strings.HasPrefix(strings.ToUpper(reply), "REPLY:") {
			reply = strings.TrimSpace(reply[len("REPLY:"):])
		}
		return triageResult{Action: norm, Reply: reply}
	}
	return triageResult{Action: fallbackTriageAction(question)}
}

func normalizeTriageAction(raw string) (triageAction, bool) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "ANSWER_READONLY", "DIRECT":
		return triageAnswerReadOnly, true
	case "STEER_INJECT", "INJECT", "STEER":
		return triageSteerInject, true
	case "STEER_PIVOT", "PIVOT":
		return triageSteerPivot, true
	case "STEER_FOLLOWUP", "FOLLOWUP":
		return triageSteerFollowup, true
	case "STOP_ALL", "STOP":
		return triageStopAll, true
	default:
		return "", false
	}
}

// stripQuotedSpans removes text enclosed in ASCII or CJK quotation marks so
// keywords quoted as editing targets (e.g. "文档里删掉‘停止服务’这四个字")
// never trigger stop/pivot fallbacks.
func stripQuotedSpans(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pairs := map[rune]rune{
		'"':  '"',
		'\'': '\'',
		'`':  '`',
		'“':  '”',
		'‘':  '’',
		'「':  '」',
		'『':  '』',
		'《':  '》',
	}
	var closeRune rune
	for _, r := range s {
		if closeRune != 0 {
			if r == closeRune {
				closeRune = 0
			}
			continue
		}
		if end, ok := pairs[r]; ok {
			closeRune = end
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func fallbackTriageAction(question string) triageAction {
	unquoted := strings.TrimSpace(stripQuotedSpans(question))
	if unquoted == "" {
		return triageSteerInject
	}
	if isStandaloneStopCommand(unquoted) {
		return triageStopAll
	}
	return triageSteerInject
}

func isStandaloneStopCommand(unquoted string) bool {
	lower := strings.ToLower(strings.TrimSpace(unquoted))
	// Any editing/content verb indicates a task instruction, not a full stop.
	for _, editVerb := range []string{"删", "改", "写", "画", "换", "加", "保留", "文档", "文件", "代码", "标题", "按钮", "字段", "日志", "edit", "delete", "remove", "change", "replace", "write"} {
		if strings.Contains(lower, editVerb) {
			return false
		}
	}
	cleaned := strings.Trim(lower, " \t\r\n。！!？?，,、；;~～")
	for _, prefix := range []string{"请", "先", "帮我", "麻烦", "立刻", "马上", "please "} {
		cleaned = strings.TrimSpace(strings.TrimPrefix(cleaned, prefix))
	}
	for _, suffix := range []string{"吧", "一下", "了", "now"} {
		cleaned = strings.TrimSpace(strings.TrimSuffix(cleaned, suffix))
	}
	switch cleaned {
	case "全部停下", "全部停止", "全都停下", "都停下", "都停", "停下", "停止", "停",
		"别做了", "不要做了", "不用做了", "不用做", "算了", "取消", "中止", "中断",
		"stop", "stop all", "abort", "cancel", "cancel all":
		return true
	default:
		return false
	}
}

func looksLikeTaskReplacement(question string) bool {
	unquoted := strings.ToLower(strings.TrimSpace(stripQuotedSpans(question)))
	if unquoted == "" {
		return false
	}
	for _, cue := range []string{"改画", "改写", "改成", "改做", "换成", "换个方向", "换方向", "重画", "重写", "重做", "刚才说错了", "instead draw", "instead write", "switch to", "pivot to"} {
		if strings.Contains(unquoted, cue) {
			return true
		}
	}
	return false
}

func looksLikeActionProhibition(question string) bool {
	unquoted := strings.ToLower(strings.TrimSpace(stripQuotedSpans(question)))
	if unquoted == "" {
		return false
	}
	for _, cue := range []string{"先别发", "别发", "不要发", "别送", "不要送", "先别提交", "别提交", "别删", "不要删", "don't send", "do not send", "hold off on sending"} {
		if strings.Contains(unquoted, cue) {
			return true
		}
	}
	return false
}

func isReadOnlyToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "read", "list", "ls", "grep", "glob", "search", "find", "git_status", "git_diff", "web_search", "web_fetch", "todo", "load_skill", "memory_search", "memory_read":
		return true
	}
	for _, prefix := range []string{"read_", "list_", "get_", "query_", "search_", "fetch_", "lookup_"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func buildAsideUserPrompt(question string, live LiveWorkingContext, explicitBTW bool) string {
	var b strings.Builder
	b.WriteString("[并行旁路（Reflex）上下文 — 不得调用任何工具；不得代替主任务生成代码/HTML/文档或执行工作]\n")
	if live.Goal != "" {
		b.WriteString("当前主任务目标：")
		b.WriteString(live.Goal)
		b.WriteByte('\n')
	}
	if live.InFlightTool != nil {
		fmt.Fprintf(&b, "主任务正在执行的工具：%s（已提交，正在等待回执，execution_id=%s）\n", live.InFlightTool.Name, live.InFlightTool.ExecutionID)
	} else if live.ToolName != "" {
		b.WriteString("主任务正在执行的工具：")
		b.WriteString(live.ToolName)
		b.WriteByte('\n')
	}
	if live.AssistantText != "" {
		b.WriteString("主任务已生成的最近输出片段：\n")
		b.WriteString(live.AssistantText)
		b.WriteByte('\n')
	}
	if explicitBTW {
		b.WriteString("指令：用户使用了 /btw 旁路提问，请依据以上会话记录、已完成工具结果和当前状态简洁作答，不要打断或修改主任务。缺少依据时直接说明。\n")
	} else {
		b.WriteString(`指令：请严格仅输出一个 JSON 对象（不要输出 Markdown 代码块或任何额外文本）：
{"action":"ANSWER_READONLY"|"STEER_INJECT"|"STEER_PIVOT"|"STEER_FOLLOWUP"|"STOP_ALL","reply":""}

分类规则（主任务 Deep 是唯一执行者，旁路绝不可代做主任务）：
1. ANSWER_READONLY：仅当用户在纯只读提问（如询问当前进度“查到哪了？”、确认状态、查询已知上下文事实），且完全不改动主任务目标、不增删约束、不要求生成/修改任何代码、HTML、文档或产物。reply 填写基于当前状态与已知工具结果的简短如实回答。
2. STEER_INJECT：用户在补充条件/细节、回答主任务提问、撤回某一步后续授权（如“先别发，我要看一眼”——保留草稿任务、阻止后续发送），或修改文本中包含引号内关键词（如“文档里删掉‘停止服务’这四个字”）。reply 必须为空字符串 ""。
3. STEER_PIVOT：用户明确推翻/替换当前主任务目标、主题、时间范围或方向（如“改画蜘蛛侠大战钢铁侠”、“刚才说错了，写上周的”、“换个方案做B”），应立即中断当前步骤并改按新方向由主任务重做。reply 必须为空字符串 ""。
4. STEER_FOLLOWUP：用户明确要求在当前主任务完成后再执行另一项独立工作（如“做完再整理测试记录”）。reply 必须为空字符串 ""。
5. STOP_ALL：用户明确要求停掉整个当前轮次且无新方向（如“全部停下”、“算了不用做了”）。reply 留空或给出一句简短确认。
`)
	}
	b.WriteString("\n用户输入：\n")
	b.WriteString(question)
	return b.String()
}
