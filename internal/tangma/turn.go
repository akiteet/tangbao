package tangma

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/provider"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tools"
	"time"
)

var turnRunIDSeq atomic.Uint64

func nextTurnRunID(now time.Time) string {
	return fmt.Sprintf("%d-%d", now.UTC().UnixNano(), turnRunIDSeq.Add(1))
}

func (s *Service) send(parent context.Context, session *Session, tabID string, input agent.Message, deps Deps, persistRun bool) (err error) {
	session.mu.Lock()
	if p, ok := session.agent.Provider.(*Provider); ok {
		if p.AcceptsImages() {
			if len(input.Images) == 0 && hasImageAttachments(input.Attachments) {
				input.Images = loadImagesFromAttachments(input.Attachments)
			}
		} else if len(input.Images) != 0 || hasImageAttachments(input.Attachments) {
			visionCheck := resolveVisionChecker(session, deps, s)
			if len(input.Images) != 0 {
				if visionCheck != nil && visionCheck() && hasImageAttachments(input.Attachments) {
					input.Images = nil
				} else {
					session.mu.Unlock()
					return errors.New(provider.UnsupportedImageWithVisionHintMessage)
				}
			} else if !input.Relay && visionCheck != nil && !visionCheck() {
				session.mu.Unlock()
				return errors.New(provider.UnsupportedImageWithVisionHintMessage)
			}
		}
	}
	if session.stopping {
		session.mu.Unlock()
		return errors.New("engine session stopped")
	}
	if session.running || session.compacting {
		session.mu.Unlock()
		return errors.New("engine session busy")
	}
	var runPath string
	var run RunState
	var terminalReason, terminalRaw, terminalTermination string
	var terminal events.RunFinished
	now := time.Now().UTC()
	runID := nextTurnRunID(now)
	companion := session.companion
	if companion == "" {
		companion = "tangma"
	}
	kind := events.SessionKindMain
	if strings.HasPrefix(session.chat, "side-") {
		kind = events.SessionKindSide
	}
	emitEvent := func(payload events.Payload) {
		event := events.Runtime(payload)
		event.SessionID, event.RunID, event.CompanionID = tabID, runID, companion
		event.SessionKind, event.Lane = kind, events.LaneDeep
		event.ReplyToMsgID, event.Mentions = input.ReplyTo, append([]string(nil), input.Mentions...)
		if _, ok := payload.(events.RunSteered); ok {
			event.Lane = events.LaneReflex
		}
		if deps.Emit != nil {
			deps.Emit(tabID, event)
		}
	}
	if persistRun && tabID != "" {
		runPath = session.path
		if runPath == "" {
			runPath, err = SessionPath(deps.StateDir, tabID)
			if err != nil {
				session.mu.Unlock()
				return err
			}
		}
		run = RunState{Status: "running", StopReason: "pending", TurnID: runID, StartedAt: now, UpdatedAt: now}
		if err = WriteRunState(runPath, run); err != nil {
			session.mu.Unlock()
			err = fmt.Errorf("persist run start: %w", err)
			failure := events.Failure(err.Error(), events.ErrorCodeInternal)
			failure.Termination = "persistence_error"
			emitEvent(failure)
			return err
		}
	}
	if deps.SetSystemPrompt != nil {
		deps.SetSystemPrompt(session.systemPrompt)
	}
	ctx, cancel := context.WithCancel(parent)
	initialStep, initialStepCancel := context.WithCancelCause(ctx)
	session.cancel = cancel
	session.runCtx = ctx
	session.stepCancel = initialStepCancel
	session.cancelSource = ""
	session.asideClosing = false
	session.steerEpoch = 0
	session.consumedEpoch = 0
	session.resetSeenMsgIDsLocked(input.MsgID)
	session.pending = nil
	session.next = nil
	session.asidePending = nil
	session.triagePrev = nil
	session.inflightTriage = 0
	session.triageIdleCh = nil
	session.accepting = ctx.Err() == nil
	if session.agent != nil {
		bd := computeSessionBreakdown(session.agent, session.systemPrompt)
		session.healthMu.Lock()
		session.lastBreakdown = bd
		session.hasLastBreakdown = true
		session.healthMu.Unlock()
		session.asideContext = seedAsideContext(session, input)
		session.asideProvider = buildAsideProvider(session.agent.Provider, session.systemPrompt, session.cacheKey)
	}
	session.running = true
	session.done = make(chan struct{})
	session.live = LiveWorkingContext{Phase: "starting", RunID: runID, Goal: liveText(input.Content)}
	session.mu.Unlock()

	appendMessage := session.agent.Append
	opening := false
	stepInput := input
	replyTo := ""
	session.agent.Append = func(m agent.Message) error {
		if m.Name != agent.LedgerMarker {
			m.RunID, m.CompanionID = runID, companion
			if m.Lane == "" {
				m.Lane = string(events.LaneDeep)
			}
			if m.Role == "user" {
				steered := opening && stepInput.Lane == string(events.LaneReflex)
				if opening {
					m.ReplyTo, m.Mentions = stepInput.ReplyTo, stepInput.Mentions
					if steered {
						m.Lane = stepInput.Lane
					}
					opening = false
				}
				replyTo = m.MsgID
			} else if m.IsConversation() && m.ReplyTo == "" {
				m.ReplyTo = replyTo
			}
		}
		if appendMessage != nil {
			return appendMessage(m)
		}
		return nil
	}
	drainPending := func(finishing bool) []agent.Message {
		session.mu.Lock()
		if finishing {
			// A classified steer must reach this safe point before Deep exits.
			session.asideClosing = true
			session.mu.Unlock()
			_ = session.waitForTriage(ctx)
			session.mu.Lock()
		}
		pending := session.pending
		var asideRecords []agent.Message
		if len(pending) > 0 {
			session.asideClosing = false
			// Flush completed read-only aside Q&As ahead of injected user messages so
			// chronological order is preserved and the transcript still ends on a user turn.
			asideRecords = session.asidePending
			session.asidePending = nil
			session.consumedEpoch = session.steerEpoch
		}
		session.pending = nil
		if finishing && len(pending) == 0 && session.live.Phase != "pivoting" {
			session.live.Phase = "finishing"
			session.stepCancel = nil
		}
		session.mu.Unlock()
		for _, message := range pending {
			emitEvent(events.RunSteered{Mode: events.SteerInject, Text: message.Content, Images: message.Images, MessageID: message.MsgID, Source: "reflex"})
		}
		if len(asideRecords) == 0 {
			return pending
		}
		combined := make([]agent.Message, 0, len(asideRecords)+len(pending))
		combined = append(combined, asideRecords...)
		combined = append(combined, pending...)
		return combined
	}
	session.agent.PendingMessages = drainPending
	session.agent.BeforeToolStart = func(call agent.ToolCall, executionID string) (bool, string) {
		// Clear turn-scoped L4 DynamicContext once the turn enters the tool loop
		// so subsequent tool_result rounds are not followed by unrelated <ade_status>
		// or auto-recall blocks at the tail attention position.
		session.agent.DynamicContext = ""
		return session.authorizeToolStart(call, executionID)
	}
	session.agent.AfterToolRun = func(call agent.ToolCall, _ string) {
		session.agent.DynamicContext = ""
		session.finishToolRun(call.ID)
	}
	session.agent.ObserveRound = func(messages []agent.Message) {
		session.mu.Lock()
		session.asideContext = messages
		session.live.AssistantText = ""
		session.mu.Unlock()
	}
	defer func() {
		initialStepCancel(nil)
		session.mu.Lock()
		session.accepting = false
		session.stepCancel = nil
		session.toolState = nil
		session.mu.Unlock()
		_ = session.waitForTriage(ctx)
		session.mu.Lock()
		session.pending = nil
		session.next = nil
		asideRecords := session.asidePending
		session.asidePending = nil
		session.mu.Unlock()
		// Persist completed read-only aside Q&As that were already answered and
		// shown to the user. Unconsumed steering messages on cancellation/error
		// are intentionally NOT silently appended to the journal without execution.
		persistenceFailed := false
		opening = false
		for _, message := range asideRecords {
			if appendErr := session.agent.AppendPending(message); appendErr != nil {
				persistenceFailed = true
				err = errors.Join(err, fmt.Errorf("persist aside message: %w", appendErr))
			}
		}
		session.mu.Lock()
		cancelSource := session.cancelSource
		session.cancel = nil
		session.mu.Unlock()
		if terminalTermination == "cancelled" && cancelSource == "" {
			cancelSource = "internal"
		}
		if persistenceFailed {
			terminalTermination = "persistence_error"
		}
		if runPath != "" {
			run.Status, run.StopReason, run.RawStopReason = "completed", terminalReason, terminalRaw
			run.Termination, run.CancelSource = terminalTermination, cancelSource
			if run.StopReason == "" {
				run.StopReason = "unknown"
			}
			if err != nil {
				run.Status, run.StopReason = "error", "error"
			}
			if terminalTermination == "cancelled" {
				run.Status, run.StopReason = "cancelled", "aborted"
			}
			if err == nil && terminalReason == "error" {
				run.Status = "error"
			}
			if err == nil && terminalReason == "aborted" {
				run.Status = "cancelled"
			}
			run.UpdatedAt = time.Now().UTC()
			if persistErr := WriteRunState(runPath, run); persistErr != nil {
				persistenceFailed = true
				err = errors.Join(err, fmt.Errorf("persist run terminal state: %w", persistErr))
			}
		}
		if persistenceFailed {
			terminal = events.Failure(err.Error(), events.ErrorCodeInternal)
			terminal.Termination = "persistence_error"
		} else if terminal.Status == "" && err != nil {
			terminal = events.Failure(err.Error(), events.ErrorCodeInternal)
		}
		terminal.CancelSource = cancelSource
		if terminal.Status != "" {
			emitEvent(terminal)
		}
		session.agent.PendingMessages = nil
		session.agent.BeforeToolStart = nil
		session.agent.AfterToolRun = nil
		session.agent.ObserveRound = nil
		session.agent.Append = appendMessage
		session.clearPendingWidgets()
		if session.agent != nil {
			session.agent.DynamicContext = ""
			bd := computeSessionBreakdown(session.agent, session.systemPrompt)
			session.healthMu.Lock()
			if bd.DynamicTokens == 0 && session.lastDynamicTokens > 0 {
				bd.DynamicTokens = session.lastDynamicTokens
				bd.TotalTokens += session.lastDynamicTokens
			}
			session.lastBreakdown = bd
			session.hasLastBreakdown = true
			session.healthMu.Unlock()
		}
		session.mu.Lock()
		session.live = LiveWorkingContext{Phase: "idle"}
		session.asideContext, session.asideProvider, session.runCtx = nil, nil, nil
		session.triagePrev, session.triageIdleCh, session.inflightTriage = nil, nil, 0
		session.clearSeenMsgIDsLocked()
		session.asideClosing = false
		session.running = false
		session.cancel = nil
		close(session.done)
		session.done = nil
		session.mu.Unlock()
		session.clearPendingRoundUsage()
		cancel()
	}()

	// Report cumulative usage after every provider round, including turns that
	// subsequently fail or are cancelled.
	var usage events.UsageUpdated
	pending := make(map[string]string)
	var sawReasoning, sawText bool
	var approvalError events.ErrorCode
	toolState := &tools.TurnToolState{}
	session.mu.Lock()
	session.toolState = toolState
	session.mu.Unlock()
	toolState.PermissionRule = func(request tools.ToolApprovalPayload) (string, string, error) {
		session.configMu.RLock()
		mode := session.permissionMode
		session.configMu.RUnlock()
		if mode != "" {
			return mode, "", nil
		}
		grant, err := s.loadGrant(session.companion, session.defaultPermission)
		if err != nil {
			return "", "", err
		}
		rule, err := grantDecision(grant, request, session.root)
		return string(grant.Mode), rule, err
	}
	toolState.RememberPermission = func(request tools.ToolApprovalPayload) error {
		return s.rememberPermission(session, request)
	}
	toolState.PreparingPermission = func() { emitEvent(events.ApprovalPreparing{}) }
	toolState.EmitPermission = func(id string, request tools.ToolApprovalPayload) {
		currentID, currentInput := toolState.Current()
		payload := events.ApprovalRequested{
			ApprovalID: id, Title: request.Tool, ToolName: request.Tool, ToolCallID: currentID,
			ToolInput: currentInput, Options: events.LocalApprovalOptions(),
		}
		if (len(currentInput) != 0 && !json.Valid(currentInput)) || events.Size(events.Runtime(payload)) > events.RetainedBytes-4096 {
			emitEvent(events.Notice{Text: "审批详情过大或无法序列化，任务已取消", ErrorCode: events.ErrorCodeOutputLimit})
			cancel()
			return
		}
		emitEvent(payload)
	}
	toolState.ResolvePermission = func(resolution events.ApprovalResolved) {
		resolution.ToolCallID, _ = toolState.Current()
		switch resolution.Status {
		case events.ApprovalTimedOut:
			approvalError = events.ErrorCodeApprovalTimeout
		case events.ApprovalRejected:
			approvalError = events.ErrorCodePermissionDenied
		}
		emitEvent(resolution)
	}
	toolState.EmitOutput = func(output string) {
		currentID, _ := toolState.Current()
		if output != "" {
			emitEvent(events.ToolOutput{ToolCallID: currentID, ToolName: "bash", Stream: events.ToolOutputCombined, Chunk: output})
		}
	}
	toolState.EmitPlan = func(items []tools.TodoItem) {
		data, _ := json.Marshal(items)
		emitEvent(events.PlanUpdated{Entries: data})
	}
	turnWidgetsSeen := make(map[string]struct{})
	toolState.EmitWidget = func(ref events.WidgetRef) {
		if err := ref.Validate(); err != nil {
			return
		}
		key := ref.Kind + "\x00" + ref.TaskID + "\x00" + ref.SessionID
		session.widgetsMu.Lock()
		_, dup := turnWidgetsSeen[key]
		if !dup {
			turnWidgetsSeen[key] = struct{}{}
			session.pendingWidgets = append(session.pendingWidgets, ref)
		}
		session.widgetsMu.Unlock()
		if !dup {
			callID, _ := toolState.Current()
			emitEvent(events.WidgetAttached{
				TabID:  tabID,
				MsgID:  callID,
				Widget: ref,
			})
		}
	}
	ctx = tools.WithToolState(ctx, toolState)
	started := false
	emit := func(frame agent.Frame) error {
		switch frame.Type {
		case agent.FrameStart:
			if !started {
				started = true
				emitEvent(events.RunStarted{EngineID: "tangma", ProviderID: session.providerID, Model: session.model})
			}
		case agent.FrameContext:
			if frame.Context != nil {
				session.setPendingContext(frame.Context.Tokens, frame.Context.Window)
				emitEvent(events.ContextEstimated(*frame.Context))
			}
		case agent.FrameUsage:
			if frame.Usage != nil {
				session.setPendingRoundUsage(frame.Usage)
				usage.UnreportedInput += frame.Usage.UnreportedInput
				usage.InputTokens += frame.Usage.InputTokens
				usage.OutputTokens += frame.Usage.OutputTokens
				usage.CacheReadTokens += frame.Usage.CacheReadTokens
				usage.CacheWriteTokens += frame.Usage.CacheWriteTokens
				emitEvent(usage)
			}
		case agent.FrameReasoning:
			if frame.Text != "" {
				sawReasoning = true
				emitEvent(events.ReasoningDelta{Text: frame.Text})
			}
		case agent.FrameDelta:
			if frame.Text != "" {
				sawText = true
				session.mu.Lock()
				session.live.AssistantText = liveText(session.live.AssistantText + frame.Text)
				session.mu.Unlock()
				emitEvent(events.TextDelta{Text: frame.Text})
			}
		case agent.FrameSystem:
			emitEvent(events.Notice{Text: frame.Text})
		case agent.FrameToolCall:
			detail := events.ToolDetails{Title: frame.ToolName}
			status := events.ToolStatusSuccess
			if frame.ToolInput != "" {
				detail.Arguments = json.RawMessage(frame.ToolInput)
				toolState.SetCurrent(frame.ToolCallID, detail.Arguments)
				toolState.ResetFailure()
				approvalError = ""
				pending[frame.ToolCallID] = frame.ToolName
				session.mu.Lock()
				session.live.ToolName = frame.ToolName
				session.mu.Unlock()
				status = events.ToolStatusRunning
			} else {
				delete(pending, frame.ToolCallID)
				session.mu.Lock()
				session.live.ToolName = ""
				session.mu.Unlock()
				if frame.Termination == "skipped" {
					status = events.ToolStatusCancelled
				} else if toolState.Failed() || frame.ToolFailed {
					status = events.ToolStatusError
				}
			}
			payload := events.ToolUpdate(frame.ToolCallID, frame.ToolName, status, frame.Output, detail)
			if result, ok := payload.(events.ToolFinished); ok && status == events.ToolStatusError && approvalError != "" {
				result.ErrorCode = approvalError
				payload = result
			}
			emitEvent(payload)
		case agent.FrameDone, agent.FrameError:
			terminalReason, terminalRaw, terminalTermination = string(frame.StopReason), frame.RawStopReason, frame.Termination
			terminal = events.RunFinished{
				Status: events.RunStatusCompleted, StopReason: events.NormalizeStopReason(terminalReason),
				ReportedStopReason: terminalReason, RawStopReason: terminalRaw, Termination: terminalTermination,
			}
			if frame.Type == agent.FrameError || terminal.StopReason == events.StopReasonError {
				terminal.Status, terminal.ErrorCode, terminal.Error = events.RunStatusFailed, nativeErrorCode(terminalTermination), frame.Err
			}
			if terminalTermination == "cancelled" || terminal.StopReason == events.StopReasonAborted {
				terminal.Status, terminal.ErrorCode = events.RunStatusCancelled, events.ErrorCodeCancelled
			}
			if frame.Type == agent.FrameDone {
				emitEvent(events.ContextEstimated(session.agent.EstimateContext()))
				if sawReasoning && !sawText && (terminal.StopReason == events.StopReasonStop || terminal.StopReason == events.StopReasonUnknown) {
					emitEvent(events.Notice{Text: "未产生正文"})
				}
			} else {
				// Settle only cards already shown; transcript recovery belongs to agent.
				for id, name := range pending {
					status := events.ToolStatusError
					if terminal.Status == events.RunStatusCancelled {
						status = events.ToolStatusCancelled
					}
					emitEvent(events.ToolUpdate(id, name, status, frame.Err, events.ToolDetails{Title: name}))
				}
			}
		}
		return nil
	}
	if deps.ConfigureContext != nil {
		if err := deps.ConfigureContext(); err != nil {
			return err
		}
		if session.agent != nil {
			sideProv := buildAsideProvider(session.agent.Provider, session.systemPrompt, session.cacheKey)
			session.mu.Lock()
			session.asideProvider = sideProv
			session.mu.Unlock()
		}
	}
	if strings.TrimSpace(input.Content) == "/compact" && len(input.Images) == 0 && len(input.Attachments) == 0 {
		return s.compactNow(ctx, session.agent, session.memory, emit)
	}
	firstStep := true
	for {
		var step context.Context
		var stepCancel context.CancelCauseFunc
		if firstStep {
			firstStep = false
			step, stepCancel = initialStep, initialStepCancel
		} else {
			step, stepCancel = context.WithCancelCause(ctx)
		}
		// Ensure the step context carries toolState.
		step = tools.WithToolState(step, toolState)

		pivotedBeforeRun := context.Cause(step) == errPivot && ctx.Err() == nil
		if !pivotedBeforeRun {
			seeded := seedAsideContext(session, stepInput)
			session.mu.Lock()
			session.asideClosing = false
			session.accepting = ctx.Err() == nil
			if context.Cause(step) == errPivot {
				pivotedBeforeRun = true
			} else {
				session.stepCancel = stepCancel
				if len(seeded) > 0 {
					session.asideContext = seeded
				}
				session.live = LiveWorkingContext{Phase: "deep", RunID: runID, Goal: liveText(stepInput.Content)}
			}
			session.mu.Unlock()
		}

		if pivotedBeforeRun {
			// A pivot arrived during startup (ConfigureContext / before RunMessage).
			// Record the initial user message once in history, then jump directly to
			// the replacement direction without executing the obsolete prompt.
			opening = true
			if err = session.agent.AppendPending(agent.Message{
				Role:           "user",
				Content:        stepInput.Content,
				Images:         stepInput.Images,
				Attachments:    stepInput.Attachments,
				AttachmentText: stepInput.AttachmentText,
				MsgID:          stepInput.MsgID,
				ReplyTo:        stepInput.ReplyTo,
				Mentions:       stepInput.Mentions,
				Lane:           stepInput.Lane,
			}); err != nil {
				stepCancel(nil)
				return err
			}
			if !started {
				started = true
				emitEvent(events.RunStarted{EngineID: "tangma", ProviderID: session.providerID, Model: session.model})
			}
			err = nil
		} else {
			opening = true
			s.applyAutoRecall(step, session, stepInput.Content)
			s.applyADEStatus(step, session, tabID, deps)
			dynTokens := 0
			if session.agent != nil && session.agent.DynamicContext != "" {
				dynTokens = agent.EstimateContext([]agent.Message{{Role: "user", Content: session.agent.DynamicContext}}, session.agent.ContextWindow).Tokens
			}
			session.healthMu.Lock()
			session.lastDynamicTokens = dynTokens
			session.healthMu.Unlock()
			err = session.agent.RunMessage(step, stepInput, emit)
		}

		session.mu.Lock()
		session.stepCancel = nil
		pivoted := (pivotedBeforeRun || context.Cause(step) == errPivot) && terminalTermination != "persistence_error" && ctx.Err() == nil
		session.live.Phase = "finishing"
		if (err != nil && !pivoted) || ctx.Err() != nil || len(session.next) == 0 {
			session.accepting = false
			session.mu.Unlock()
			stepCancel(nil)
			return err
		}

		// Coalesce contiguous same-mode entries from session.next (plus all
		// pending injects and completed read-only aside Q&As) so multiple rapid
		// corrections/follow-ups converge into a single model decision point.
		firstMode := session.next[0].mode
		split := 1
		for split < len(session.next) && session.next[split].mode == firstMode {
			split++
		}
		batch := append([]steeredMessage(nil), session.next[:split]...)
		session.next = session.next[split:]
		asideRecords := session.asidePending
		session.asidePending = nil
		pendingMsgs := session.pending
		session.pending = nil
		session.consumedEpoch = session.steerEpoch
		session.mu.Unlock()
		stepCancel(nil)

		// Agent.Run closes a cancelled batch before this boundary. Completed
		// aside Q&As and injections accepted during that batch must appear
		// chronologically before the replacement/follow-up step.
		opening = false
		for _, message := range asideRecords {
			if err := session.agent.AppendPending(message); err != nil {
				return err
			}
		}
		for _, message := range pendingMsgs {
			emitEvent(events.RunSteered{Mode: events.SteerInject, Text: message.Content, Images: message.Images, MessageID: message.MsgID, Source: "reflex"})
			if err := session.agent.AppendPending(message); err != nil {
				return err
			}
		}
		clear(pending)
		sawText, sawReasoning = false, false
		terminal, terminalReason, terminalRaw, terminalTermination = events.RunFinished{}, "", "", ""
		for i := 0; i < len(batch)-1; i++ {
			entry := batch[i]
			emitEvent(events.RunSteered{Mode: entry.mode, Text: entry.message.Content, Images: entry.message.Images, MessageID: entry.message.MsgID, Source: "reflex"})
			if err := session.agent.AppendPending(entry.message); err != nil {
				return err
			}
		}
		last := batch[len(batch)-1]
		emitEvent(events.RunSteered{Mode: last.mode, Text: last.message.Content, Images: last.message.Images, MessageID: last.message.MsgID, Source: "reflex"})
		stepInput = last.message
	}
}

func seedAsideContext(session *Session, input agent.Message) []agent.Message {
	if session == nil || session.agent == nil {
		return nil
	}
	snapshot := session.agent.ContextSnapshot()
	seed := make([]agent.Message, 0, len(snapshot)+1)
	seed = append(seed, snapshot...)
	text := input.ModelTextWith(agent.ModelTextOptions{
		AcceptsImages:    true,
		CanInspectImages: false,
		Historical:       false,
	})
	if strings.TrimSpace(text) != "" || len(input.Images) > 0 {
		seed = append(seed, agent.Message{
			Role:    "user",
			Content: text,
			Images:  append([]string(nil), input.Images...),
			MsgID:   input.MsgID,
		})
	}
	return seed
}

func nativeErrorCode(termination string) events.ErrorCode {
	switch termination {
	case "stream_idle":
		return events.ErrorCodeNetworkError
	case "tool_error":
		return events.ErrorCodeToolFailed
	case "persistence_error":
		return events.ErrorCodeInternal
	default:
		return events.ErrorCodeProviderError
	}
}

// applyADEStatus injects an ephemeral <ade_status> block into L4 DynamicContext
// before invoking the model. It is never persisted to sessionlog.
func (s *Service) applyADEStatus(ctx context.Context, session *Session, tabID string, deps Deps) {
	if session == nil || session.agent == nil {
		return
	}
	formatFn := deps.FormatADEStatus
	if formatFn == nil {
		formatFn = s.Deps.FormatADEStatus
	}
	if formatFn == nil {
		return
	}
	path := session.path
	if path == "" && tabID != "" {
		stateDir := deps.StateDir
		if stateDir == "" {
			stateDir = s.Deps.StateDir
		}
		if stateDir == "" {
			stateDir = s.Deps.Start.StateDir
		}
		if stateDir != "" {
			if resolved, err := SessionPath(stateDir, tabID); err == nil {
				path = resolved
			}
		}
	}
	var referencedTaskIDs []string
	var recentActions []events.ADEActionRecord
	if path != "" {
		if records, _, err := sessionlog.Read(path); err == nil {
			referencedTaskIDs, recentActions = extractADEJournalContext(records)
		}
	}
	status := strings.TrimSpace(formatFn(ctx, tabID, referencedTaskIDs, recentActions))
	if status == "" {
		return
	}
	if !strings.Contains(status, "<ade_status>") {
		status = "<ade_status>\n" + status + "\n</ade_status>"
	}
	if strings.TrimSpace(session.agent.DynamicContext) != "" {
		session.agent.DynamicContext = strings.TrimSpace(session.agent.DynamicContext) + "\n\n" + status
	} else {
		session.agent.DynamicContext = status
	}
}

func resolveVisionChecker(session *Session, deps Deps, s *Service) func() bool {
	if deps.Start.VisionAvailable != nil {
		return deps.Start.VisionAvailable
	}
	if session != nil && session.startDeps.VisionAvailable != nil {
		return session.startDeps.VisionAvailable
	}
	if s != nil && s.Deps.Start.VisionAvailable != nil {
		return s.Deps.Start.VisionAvailable
	}
	return nil
}

func hasImageAttachments(attachments []agent.Attachment) bool {
	for _, att := range attachments {
		if att.IsImage() {
			return true
		}
	}
	return false
}

const maxHydratedImageBytes = 20 * 1024 * 1024

func loadImagesFromAttachments(attachments []agent.Attachment) []string {
	var images []string
	for _, att := range attachments {
		if !att.IsImage() || strings.TrimSpace(att.Path) == "" {
			continue
		}
		f, err := os.Open(att.Path)
		if err != nil {
			continue
		}
		info, statErr := f.Stat()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxHydratedImageBytes {
			_ = f.Close()
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(f, maxHydratedImageBytes+1))
		_ = f.Close()
		if readErr != nil || len(data) == 0 || len(data) > maxHydratedImageBytes {
			continue
		}
		mime := http.DetectContentType(data)
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			images = append(images, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
		}
	}
	return images
}
