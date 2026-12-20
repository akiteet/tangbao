package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"tangbao/agent/dialect"
	"tangbao/internal/provider/transport"
	"time"
)

// LedgerMarker is carried through the existing persistence callback, not the model journal.
const LedgerMarker = "tool_execution_ledger"

type ToolLedgerRecord struct {
	ExecutionID   string    `json:"executionId"`
	ToolCallID    string    `json:"toolCallId"`
	ToolName      string    `json:"toolName"`
	InputHash     string    `json:"inputHash"`
	InputLength   int       `json:"inputLength"`
	StartedAt     time.Time `json:"startedAt"`
	Status        string    `json:"status"`
	ResultHash    string    `json:"resultHash,omitempty"`
	ResultLength  int       `json:"resultLength,omitempty"`
	ErrorCategory string    `json:"errorCategory,omitempty"`
	FilePath      string    `json:"filePath,omitempty"`
	ExpectedHash  string    `json:"expectedHash,omitempty"`
}

func ledgerHash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func (s *Session) ledger(record ToolLedgerRecord) error {
	if s.Append == nil {
		return nil
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := s.Append(Message{Role: "system", Name: LedgerMarker, Content: string(data)}); err != nil {
		return fmt.Errorf("%w: %w", errPersistence, err)
	}
	return nil
}

// DefaultMaxToolIterations is a runaway safety ceiling, not a normal step budget.
const DefaultMaxToolIterations = 100

var errPersistence = errors.New("agent persistence error")
var errTool = errors.New("agent tool error")

var ErrIterationLimit = errors.New("agent tool iteration limit reached")

// ErrToolCircuitBreaker signals that the same tool call failed identically too many consecutive times.
var ErrToolCircuitBreaker = errors.New("agent tool failure circuit breaker triggered")

// ErrEmptyResponse signals that a provider finished without emitting any body
// text or tool calls when a response was expected (e.g. after tool execution).
var ErrEmptyResponse = errors.New("未产生正文")

const (
	truncatedToolCallFeedback        = "Tool call was not executed because the response was truncated by the output limit. Do NOT resend the same oversized payload. Instead, split large file writes into smaller chunks using `write` with `append: true` (or use `edit` incrementally) and smaller tool calls."
	maxConsecutiveToolTruncations    = 2
	maxConsecutiveIdenticalToolFails = 3
	maxPlainTextContinuations        = 2
	plainTextContinuationCue         = "请从刚才被输出长度截断的位置直接继续输出剩余内容，不要重复前文。"
	emptyAfterToolNudge              = "工具已执行完毕。请直接基于上面的工具结果继续执行下一步工具调用，或直接用正文回答用户，不要返回空响应。"
)

// Provider streams text, reasoning, and usage frames and returns complete tool calls.
// It must honor ctx and propagate emit errors. Calls to emit must be synchronous.
type Provider interface {
	Complete(ctx context.Context, messages []Message, tools []Spec, emit func(Frame) error) ([]ToolCall, error)
}

// Session is not safe for concurrent Run calls. Append can persist each message;
// a resumed session may set Messages from its persistence store before Run.
type Session struct {
	Provider Provider
	Tools    *Registry
	// ToolAllowed optionally gates which registered tools are exposed to the
	// model and callable during execution (for example, hiding inspect_image
	// when the active model natively supports vision).
	ToolAllowed       func(name string) bool
	MaxToolIterations int
	Append            func(Message) error
	Messages          []Message
	// Compaction changes the model view while preserving conversation messages.
	ContextWindow        int
	MaxOutput            int
	AutoCompactThreshold int
	StaticContext        string
	FrozenMemory         string
	DynamicContext       string
	PinnedFacts          []string
	// MaxEpochs limits the visible chain when ArchiveEpoch is configured.
	MaxEpochs int
	// ArchiveEpoch should be idempotent by epoch. A failed journal append can
	// cause a successfully archived epoch to be offered again on retry.
	ArchiveEpoch func(context.Context, Message) error
	// OnMemoryFlush persists high-signal durable memories distilled before
	// compaction drops older turns. Errors are non-fatal to compaction.
	OnMemoryFlush    func(context.Context, []DurableMemory) error
	contextLoaded    bool
	contextEpochs    []Message
	contextMarkerAt  []int
	archivedThrough  int
	lastCompactLen   int
	contextStart     int
	maskedToolRounds int
	// PendingMessages runs only on the loop goroutine, after all tool results
	// in a batch (never between an assistant tool call and its results).
	// finishing is true before done; an empty drain must atomically close
	// admission so a concurrent injection cannot be accepted and then lost.
	PendingMessages func(finishing bool) []Message
	// BeforeToolStart runs on the loop goroutine right before a tool call
	// begins execution (and before writing a pending ledger record or calling
	// tool.Run). Returning proceed=false skips execution, records a "skipped"
	// ledger entry, and appends a balanced synthetic tool result so the model
	// can re-evaluate with newly admitted steering.
	BeforeToolStart func(call ToolCall, executionID string) (proceed bool, skipReason string)
	// AfterToolRun runs on the loop goroutine immediately after a started tool
	// finishes executing (whether it succeeded, failed, or was interrupted).
	AfterToolRun func(call ToolCall, executionID string)
	// ObserveRound receives the immutable model context used for each tool round.
	ObserveRound func([]Message)
}

func (s *Session) append(m Message) error {
	if m.IsConversation() && m.MsgID == "" {
		m.MsgID = rand.Text()
	}
	if s.Append != nil {
		if err := s.Append(cloneMessage(m)); err != nil {
			return fmt.Errorf("%w: %w", errPersistence, err)
		}
	}
	s.Messages = append(s.Messages, cloneMessage(m))
	return nil
}

// AppendPending persists an accepted injected message through the session journal.
func (s *Session) AppendPending(m Message) error { return s.append(m) }

func (s *Session) completeInterrupted(cause error) error {
	return s.completeInterruptedWithStarted(cause, nil)
}

func (s *Session) completeInterruptedWithStarted(cause error, started map[string]string) error {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Role != "assistant" {
			continue
		}
		if len(s.Messages[i].ToolCalls) == 0 {
			break
		}
		_, completed := toolBatch(s.Messages, i)
		for _, call := range s.Messages[i].ToolCalls {
			if _, ok := completed[call.ID]; ok {
				continue
			}
			output := "Tool interrupted: execution outcome unknown; " + cause.Error()
			if s.Messages[i].StopReason == dialect.StopLength {
				output = truncatedToolCallFeedback
			} else if started != nil {
				if execID, wasStarted := started[call.ID]; wasStarted {
					output = fmt.Sprintf("Tool interrupted: already submitted (execution_id=%s), outcome unverified; verify original request status before retrying; %s", execID, cause.Error())
				} else {
					output = "Tool interrupted: not started (skipped before execution); " + cause.Error()
				}
			}
			if err := s.append(Message{Role: "tool", ToolCallID: call.ID, ToolName: call.Name, Content: output}); err != nil {
				return err
			}
			completed[call.ID] = len(s.Messages) - 1
		}
		break
	}
	return nil
}

// Run emits tool_call twice: first with ToolInput, then with Output after execution.
// Cancellation emits an error frame and never done. An emit failure is returned;
// the consumer is no longer called when it rejects a frame.
func (s *Session) Run(ctx context.Context, userText string, emit func(Frame) error) (err error) {
	return s.RunWithImages(ctx, userText, nil, emit)
}

func (s *Session) RunWithImages(ctx context.Context, userText string, images []string, emit func(Frame) error) error {
	return s.RunMessage(ctx, Message{Content: userText, Images: images}, emit)
}

func (s *Session) RunMessage(ctx context.Context, input Message, emit func(Frame) error) (err error) {
	if emit == nil {
		return errors.New("nil frame emitter")
	}
	s.restoreContext()
	failedEmit := false
	var startedCalls map[string]string
	send := func(f Frame) error {
		e := emit(f)
		if e != nil {
			failedEmit = true
		}
		return e
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("agent panic: %v", recovered)
		}
		if err != nil {
			if recoveryErr := s.completeInterruptedWithStarted(err, startedCalls); recoveryErr != nil {
				err = errors.Join(err, fmt.Errorf("persist interrupted tool result: %w", recoveryErr))
			}
			reason, termination, raw := dialect.StopError, "transport_error", ""
			var providerErr *dialect.ProviderError
			if errors.As(err, &providerErr) {
				termination, raw = "provider_rejected", providerErr.Raw
			}
			if errors.Is(err, transport.ErrStreamIdle) {
				termination = "stream_idle"
			}
			if errors.Is(err, errTool) {
				termination = "tool_error"
			}
			if errors.Is(err, errPersistence) {
				termination = "persistence_error"
			}
			if (errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)) && !errors.Is(err, errPersistence) {
				reason, termination = dialect.StopAborted, "cancelled"
			}
			if !failedEmit {
				_ = send(Frame{Type: FrameError, Err: err.Error(), StopReason: reason, RawStopReason: raw, Termination: termination})
			}
		}
	}()
	if err = s.completeInterrupted(errors.New("previous turn did not complete")); err != nil {
		return fmt.Errorf("persist interrupted tool result: %w", err)
	}
	if err = send(Frame{Type: FrameStart}); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if s.Provider == nil || s.Tools == nil {
		return errors.New("agent requires provider and registry")
	}
	input.Role = "user"
	if err = s.append(input); err != nil {
		return err
	}
	limit := s.MaxToolIterations
	if limit <= 0 {
		limit = DefaultMaxToolIterations
	}
	drainPending := func(finishing bool) (bool, error) {
		if s.PendingMessages == nil {
			return false, nil
		}
		messages := s.PendingMessages(finishing)
		for _, message := range messages {
			if err := s.append(message); err != nil {
				return false, err
			}
		}
		return len(messages) > 0, nil
	}
	if _, err = drainPending(false); err != nil {
		return err
	}
	completeOnce := func(reqMessages []Message, tools []Spec, text, reasoning *strings.Builder, thinkingBlocks *[]dialect.ThinkingBlock) ([]ToolCall, dialect.StopReason, string, error) {
		reason, rawReason := dialect.StopUnknown, ""
		calls, e := s.Provider.Complete(ctx, reqMessages, tools, func(f Frame) error {
			if e := ctx.Err(); e != nil {
				return e
			}
			switch f.Type {
			case FrameDelta:
				text.WriteString(f.Text)
			case FrameReasoning:
				reasoning.WriteString(f.Text)
			case FrameThinkingBlock:
				if f.ThinkingBlock != nil && f.ThinkingBlock.Valid() {
					*thinkingBlocks = append(*thinkingBlocks, *f.ThinkingBlock)
				}
				return nil
			case FrameUsage:
			case FrameDone:
				reason, rawReason = f.StopReason, f.RawStopReason
				if reason == "" {
					reason = dialect.StopUnknown
				}
				return nil
			default:
				return fmt.Errorf("invalid provider frame %q", f.Type)
			}
			return send(f)
		})
		if e == nil {
			e = ctx.Err()
		}
		return calls, reason, rawReason, e
	}
	consecutiveToolTruncations := 0
	var lastFailedSig string
	consecutiveIdenticalFails := 0
outer:
	for iterations := 0; ; {
		if err := s.prepareContext(ctx, send); err != nil {
			return err
		}
		retried := false
		imageFallback := false
		for {
			var text, reasoning strings.Builder
			var thinkingBlocks []dialect.ThinkingBlock
			request := s.ContextSnapshot()
			if imageFallback {
				for i := range request {
					request[i].DropImages()
				}
			} else if provider, ok := s.Provider.(interface{ AcceptsImages() bool }); ok && !provider.AcceptsImages() {
				for i := range request {
					request[i].DropImages()
				}
			}
			if s.ObserveRound != nil {
				s.ObserveRound(request)
			}
			calls, reason, rawReason, e := completeOnce(request, s.ActiveToolSpecs(), &text, &reasoning, &thinkingBlocks)
			if e != nil && !failedEmit && ctx.Err() == nil && !imageFallback && imageRequestRejected(e, request) {
				imageFallback = true
				if err := send(Frame{Type: FrameSystem, Text: "当前模型拒绝图像输入，已仅在本次重试请求中移除图片；历史会话中的图片已保留。"}); err != nil {
					return err
				}
				continue
			}
			if !failedEmit && ctx.Err() == nil && isContextOverflow(e) {
				if retried {
					if text.Len() > 0 || reasoning.Len() > 0 || len(thinkingBlocks) > 0 {
						if appendErr := s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, StopReason: dialect.StopError}); appendErr != nil {
							return errors.Join(e, appendErr)
						}
					}
					return fmt.Errorf("context recovery failed after one retry: %v (stop reason %s)", e, reason)
				}
				count, compactErr := s.compact(ctx, send, true)
				if compactErr != nil || count == 0 {
					failureReason := dialect.StopError
					if errors.Is(ctx.Err(), context.Canceled) {
						failureReason = dialect.StopAborted
					}
					if text.Len() > 0 || reasoning.Len() > 0 || len(thinkingBlocks) > 0 {
						if appendErr := s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, StopReason: failureReason}); appendErr != nil {
							return errors.Join(e, compactErr, appendErr)
						}
					}
					if compactErr != nil {
						return fmt.Errorf("context recovery compaction failed: %w", compactErr)
					}
					return fmt.Errorf("context recovery failed: no safe compaction boundary (stop reason %s): %v", reason, e)
				}
				if text.Len() > 0 || reasoning.Len() > 0 || len(thinkingBlocks) > 0 {
					if appendErr := s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, StopReason: dialect.StopError}); appendErr != nil {
						return errors.Join(e, appendErr)
					}
				}
				retried = true
				continue
			}
			emptyAfterTool := false
			if !failedEmit && ctx.Err() == nil {
				if errors.Is(e, ErrEmptyResponse) {
					emptyAfterTool = true
				} else if e == nil && (reason == dialect.StopStop || reason == dialect.StopUnknown) &&
					len(calls) == 0 && strings.TrimSpace(text.String()) == "" &&
					len(s.Messages) > 0 && s.Messages[len(s.Messages)-1].Role == "tool" {
					emptyAfterTool = true
				}
			}
			if emptyAfterTool {
				if s.PendingMessages != nil {
					if pending := s.PendingMessages(false); len(pending) > 0 {
						if reasoning.Len() > 0 || len(thinkingBlocks) > 0 {
							if err = s.append(Message{Role: "assistant", Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, StopReason: reason, RawStopReason: rawReason}); err != nil {
								return err
							}
						}
						for _, message := range pending {
							if err = s.append(message); err != nil {
								return err
							}
						}
						continue outer
					}
				}
				firstErr := e
				base := s.ContextSnapshot()
				nudgeMessages := make([]Message, 0, len(base)+1)
				nudgeMessages = append(nudgeMessages, base...)
				nudgeMessages = append(nudgeMessages, Message{Role: "user", Content: emptyAfterToolNudge})
				retryCalls, retryReason, retryRaw, retryErr := completeOnce(nudgeMessages, s.ActiveToolSpecs(), &text, &reasoning, &thinkingBlocks)
				if retryErr != nil {
					e = retryErr
				} else if len(retryCalls) == 0 && strings.TrimSpace(text.String()) == "" {
					calls, reason, rawReason = nil, retryReason, retryRaw
					e = firstErr
				} else {
					calls, reason, rawReason, e = retryCalls, retryReason, retryRaw, nil
				}
			}
			if e != nil {
				failureReason, failureRaw := dialect.StopError, ""
				var providerErr *dialect.ProviderError
				if errors.As(e, &providerErr) {
					failureRaw = providerErr.Raw
				}
				if errors.Is(e, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
					failureReason = dialect.StopAborted
				}
				if text.Len() > 0 || reasoning.Len() > 0 || len(thinkingBlocks) > 0 {
					if appendErr := s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, StopReason: failureReason, RawStopReason: failureRaw}); appendErr != nil {
						return errors.Join(e, appendErr)
					}
				}
				return e
			}
			if reason == dialect.StopContentFilter || reason == dialect.StopError || reason == dialect.StopAborted {
				consecutiveToolTruncations = 0
				// A terminal refusal or failure must not dispatch any emitted calls.
				if reason == dialect.StopContentFilter || text.Len() > 0 || reasoning.Len() > 0 || len(thinkingBlocks) > 0 {
					if err = s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, StopReason: reason, RawStopReason: rawReason}); err != nil {
						return err
					}
				}
				if pending, err := drainPending(true); err != nil {
					return err
				} else if pending {
					continue outer
				}
				return send(Frame{Type: FrameDone, StopReason: reason, RawStopReason: rawReason, Termination: dialect.Termination(reason)})
			}
			if reason == dialect.StopLength && len(calls) > 0 {
				// The journal requires valid JSON; replace incomplete argument objects
				// with placeholders while returning a failure for every call.
				assignToolCallIDs(calls)
				for i := range calls {
					if strings.TrimSpace(calls[i].Name) == "" {
						calls[i].Name = "unknown_tool"
					}
					input := bytes.TrimSpace(calls[i].Input)
					if len(input) == 0 || input[0] != '{' || !json.Valid(input) {
						calls[i].Input = json.RawMessage("{}")
					}
				}
				if err = s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, ToolCalls: calls, StopReason: reason, RawStopReason: rawReason}); err != nil {
					return err
				}
				for _, call := range calls {
					output := truncatedToolCallFeedback
					if err = s.append(Message{Role: "tool", Content: output, ToolCallID: call.ID, ToolName: call.Name}); err != nil {
						return err
					}
					if err = send(Frame{Type: FrameToolCall, ToolCallID: call.ID, ToolName: call.Name, ToolInput: string(call.Input)}); err != nil {
						return err
					}
					if err = send(Frame{Type: FrameToolCall, ToolCallID: call.ID, ToolName: call.Name, Output: output, ToolFailed: true}); err != nil {
						return err
					}
				}
				consecutiveToolTruncations++
				if consecutiveToolTruncations >= maxConsecutiveToolTruncations {
					if err = send(Frame{Type: FrameSystem, Text: "工具调用连续因输出长度上限被截断，已停止自动重试。请拆分任务或缩小单次写入体积后继续。"}); err != nil {
						return err
					}
					if pending, err := drainPending(true); err != nil {
						return err
					} else if pending {
						consecutiveToolTruncations = 0
						continue outer
					}
					return send(Frame{Type: FrameDone, StopReason: dialect.StopLength, RawStopReason: rawReason, Termination: dialect.Termination(dialect.StopLength)})
				}
				iterations++
				if iterations >= limit {
					return ErrIterationLimit
				}
				if _, err = drainPending(false); err != nil {
					return err
				}
				continue outer
			}
			consecutiveToolTruncations = 0
			calls, invalidCalls := validateToolCalls(calls)
			needsFeedback := invalidCalls > 0
			for cont := 0; cont < maxPlainTextContinuations && reason == dialect.StopLength && len(calls) == 0 && !needsFeedback && text.Len() > 0; cont++ {
				if s.PendingMessages != nil {
					if pending := s.PendingMessages(false); len(pending) > 0 {
						if err = s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, StopReason: reason, RawStopReason: rawReason}); err != nil {
							return err
						}
						for _, message := range pending {
							if err = s.append(message); err != nil {
								return err
							}
						}
						continue outer
					}
				}
				base := s.ContextSnapshot()
				contMessages := make([]Message, 0, len(base)+2)
				contMessages = append(contMessages, base...)
				contMessages = append(contMessages,
					Message{Role: "assistant", Content: text.String(), ThinkingBlocks: append([]dialect.ThinkingBlock(nil), thinkingBlocks...)},
					Message{Role: "user", Content: plainTextContinuationCue},
				)
				var contText strings.Builder
				contReason, contRaw := dialect.StopUnknown, ""
				contCalls, contErr := s.Provider.Complete(ctx, contMessages, s.ActiveToolSpecs(), func(f Frame) error {
					if e := ctx.Err(); e != nil {
						return e
					}
					switch f.Type {
					case FrameDelta:
						contText.WriteString(f.Text)
						text.WriteString(f.Text)
					case FrameReasoning:
						reasoning.WriteString(f.Text)
					case FrameThinkingBlock:
						if f.ThinkingBlock != nil && f.ThinkingBlock.Valid() {
							thinkingBlocks = append(thinkingBlocks, *f.ThinkingBlock)
						}
						return nil
					case FrameUsage:
					case FrameDone:
						contReason, contRaw = f.StopReason, f.RawStopReason
						if contReason == "" {
							contReason = dialect.StopUnknown
						}
						return nil
					default:
						return fmt.Errorf("invalid provider frame %q", f.Type)
					}
					return send(f)
				})
				if contErr == nil {
					contErr = ctx.Err()
				}
				if contErr != nil {
					if failedEmit || ctx.Err() != nil || contText.Len() > 0 {
						failureReason, failureRaw := dialect.StopError, ""
						var providerErr *dialect.ProviderError
						if errors.As(contErr, &providerErr) {
							failureRaw = providerErr.Raw
						}
						if errors.Is(contErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
							failureReason = dialect.StopAborted
						}
						if appendErr := s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, StopReason: failureReason, RawStopReason: failureRaw}); appendErr != nil {
							return errors.Join(contErr, appendErr)
						}
						return contErr
					}
					break
				}
				reason, rawReason = contReason, contRaw
				if reason == dialect.StopContentFilter || reason == dialect.StopError || reason == dialect.StopAborted {
					break
				}
				if reason == dialect.StopLength && len(contCalls) > 0 {
					break
				}
				if len(contCalls) > 0 {
					calls, invalidCalls = validateToolCalls(contCalls)
					needsFeedback = invalidCalls > 0
					break
				}
				if contText.Len() == 0 {
					break
				}
			}
			if limit > 0 && (len(calls) > 0 || needsFeedback) && iterations >= limit {
				if text.Len() > 0 || reasoning.Len() > 0 || len(thinkingBlocks) > 0 {
					if err = s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, StopReason: reason, RawStopReason: rawReason}); err != nil {
						return err
					}
				}
				if err = s.append(Message{Role: "user", Content: "已达到工具调用步数上限。不要调用工具，请总结已完成的工作、结果和未完成事项。"}); err != nil {
					return err
				}
				var summary, summaryReasoning strings.Builder
				var summaryThinkingBlocks []dialect.ThinkingBlock
				summaryReason, summaryRaw := dialect.StopUnknown, ""
				if err := s.prepareContext(ctx, send); err != nil {
					return err
				}
				_, e := s.Provider.Complete(ctx, s.ContextSnapshot(), nil, func(f Frame) error {
					if e := ctx.Err(); e != nil {
						return e
					}
					switch f.Type {
					case FrameDelta:
						summary.WriteString(f.Text)
					case FrameReasoning:
						summaryReasoning.WriteString(f.Text)
					case FrameThinkingBlock:
						if f.ThinkingBlock != nil && f.ThinkingBlock.Valid() {
							summaryThinkingBlocks = append(summaryThinkingBlocks, *f.ThinkingBlock)
						}
						return nil
					case FrameUsage:
					case FrameDone:
						summaryReason, summaryRaw = f.StopReason, f.RawStopReason
						if summaryReason == "" {
							summaryReason = dialect.StopUnknown
						}
						return nil
					default:
						return fmt.Errorf("invalid provider frame %q", f.Type)
					}
					return send(f)
				})
				if summary.Len() > 0 || summaryReasoning.Len() > 0 || len(summaryThinkingBlocks) > 0 || e == nil {
					if err = s.append(Message{Role: "assistant", Content: summary.String(), Reasoning: summaryReasoning.String(), ThinkingBlocks: summaryThinkingBlocks, StopReason: summaryReason, RawStopReason: summaryRaw}); err != nil {
						return err
					}
				}
				if e != nil {
					return e
				}
				if err = ctx.Err(); err != nil {
					return err
				}
				if err = send(Frame{Type: FrameDelta, Text: "\n\n已达到步数上限。"}); err != nil {
					return err
				}
				if pending, err := drainPending(true); err != nil {
					return err
				} else if pending {
					continue outer
				}
				return send(Frame{Type: FrameDone, StopReason: summaryReason, RawStopReason: summaryRaw, Termination: dialect.Termination(summaryReason)})
			}
			if err = s.append(Message{Role: "assistant", Content: text.String(), Reasoning: reasoning.String(), ThinkingBlocks: thinkingBlocks, ToolCalls: calls, StopReason: reason, RawStopReason: rawReason}); err != nil {
				return err
			}
			if len(calls) == 0 && !needsFeedback {
				if err = ctx.Err(); err != nil {
					return err
				}
				if pending, err := drainPending(true); err != nil {
					return err
				} else if pending {
					continue outer
				}
				return send(Frame{Type: FrameDone, StopReason: reason, RawStopReason: rawReason, Termination: dialect.Termination(reason)})
			}
			iterations++
			startedCalls = make(map[string]string, len(calls))
			for _, call := range calls {
				if err = ctx.Err(); err != nil {
					return err
				}
				var id [16]byte
				if _, err = rand.Read(id[:]); err != nil {
					return err
				}
				execID := hex.EncodeToString(id[:])
				if s.BeforeToolStart != nil {
					if proceed, skipReason := s.BeforeToolStart(call, execID); !proceed {
						if strings.TrimSpace(skipReason) == "" {
							skipReason = "Tool skipped before execution: user sent a new instruction."
						}
						record := ToolLedgerRecord{
							ExecutionID:   execID,
							ToolCallID:    call.ID,
							ToolName:      call.Name,
							InputHash:     ledgerHash(call.Input),
							InputLength:   len(call.Input),
							StartedAt:     time.Now().UTC(),
							Status:        "skipped",
							ErrorCategory: "steered_before_start",
							ResultHash:    ledgerHash([]byte(skipReason)),
							ResultLength:  len(skipReason),
						}
						if err = s.ledger(record); err != nil {
							return fmt.Errorf("persist skipped tool execution: %w", err)
						}
						if err = s.append(Message{Role: "tool", Content: skipReason, ToolCallID: call.ID, ToolName: call.Name}); err != nil {
							return err
						}
						if err = send(Frame{Type: FrameToolCall, ToolCallID: call.ID, ToolName: call.Name, ToolInput: string(call.Input)}); err != nil {
							return err
						}
						if err = send(Frame{Type: FrameToolCall, ToolCallID: call.ID, ToolName: call.Name, Output: skipReason, ToolFailed: true, Termination: "skipped"}); err != nil {
							return err
						}
						continue
					}
				}
				if err = send(Frame{Type: FrameToolCall, ToolCallID: call.ID, ToolName: call.Name, ToolInput: string(call.Input)}); err != nil {
					if s.AfterToolRun != nil {
						s.AfterToolRun(call, execID)
					}
					return err
				}
				tool, ok := s.lookupTool(call.Name)
				record := ToolLedgerRecord{ExecutionID: execID, ToolCallID: call.ID, ToolName: call.Name, InputHash: ledgerHash(call.Input), InputLength: len(call.Input), StartedAt: time.Now().UTC(), Status: "pending"}
				if metadata, ok := tool.(interface {
					LedgerFile(json.RawMessage) (string, string)
				}); ok {
					record.FilePath, record.ExpectedHash = metadata.LedgerFile(call.Input)
				}
				if err = s.ledger(record); err != nil {
					if s.AfterToolRun != nil {
						s.AfterToolRun(call, execID)
					}
					return fmt.Errorf("persist pending tool execution: %w", err)
				}
				startedCalls[call.ID] = execID
				var output string
				var toolErr error
				if !ok {
					names := make([]string, 0)
					for _, spec := range s.ActiveToolSpecs() {
						names = append(names, spec.Name)
					}
					output = fmt.Sprintf("unknown tool: %s; available: %s", call.Name, strings.Join(names, ", "))
				} else {
					output, toolErr = tool.Run(ctx, call.Input)
				}
				if s.AfterToolRun != nil {
					s.AfterToolRun(call, execID)
				}
				record.Status = "succeeded"
				if !ok {
					record.Status, record.ErrorCategory = "failed", "unknown_tool"
				}
				if toolErr != nil {
					record.Status, record.ErrorCategory = "failed", "tool_error"
				}
				if ctx.Err() != nil {
					record.Status, record.ErrorCategory = "unverified", "interrupted"
				}
				record.ResultHash, record.ResultLength = ledgerHash([]byte(output)), len(output)
				if err = s.ledger(record); err != nil {
					return fmt.Errorf("persist tool execution outcome: %w", err)
				}
				if err = ctx.Err(); err != nil {
					return err
				}
				if toolErr != nil {
					return fmt.Errorf("%w: tool %s: %w", errTool, call.Name, toolErr)
				}
				toolFailed := !ok || isRecoverableToolFailure(output)
				breakerTripped := false
				if toolFailed {
					sig := toolFailureSignature(call.Name, call.Input, output)
					if sig == lastFailedSig {
						consecutiveIdenticalFails++
					} else {
						lastFailedSig = sig
						consecutiveIdenticalFails = 1
					}
					if consecutiveIdenticalFails >= maxConsecutiveIdenticalToolFails {
						breakerTripped = true
						output = strings.TrimSpace(output) + fmt.Sprintf("\n[Circuit breaker: tool %q failed %d consecutive times with identical arguments and error; stopping retry loop.]", call.Name, consecutiveIdenticalFails)
					}
				} else {
					lastFailedSig = ""
					consecutiveIdenticalFails = 0
				}
				if err = s.append(Message{Role: "tool", Content: output, ToolCallID: call.ID, ToolName: call.Name}); err != nil {
					return err
				}
				if err = send(Frame{Type: FrameToolCall, ToolCallID: call.ID, ToolName: call.Name, Output: output, ToolFailed: toolFailed}); err != nil {
					return err
				}
				if breakerTripped {
					notice := fmt.Sprintf("工具 %s 使用相同参数连续 %d 次返回相同错误，已熔断停止重试：%s", call.Name, consecutiveIdenticalFails, firstNonEmptyLine(output))
					if sendErr := send(Frame{Type: FrameSystem, Text: notice}); sendErr != nil {
						return sendErr
					}
					return fmt.Errorf("%w: %w: %s", errTool, ErrToolCircuitBreaker, notice)
				}
			}
			startedCalls = nil
			if needsFeedback {
				if err = s.append(Message{Role: "user", Content: "The previous response indicated a tool call, but one or more calls were missing or malformed and could not be executed. Please explain what happened or retry with a valid tool call."}); err != nil {
					return err
				}
			}
			if _, err = drainPending(false); err != nil {
				return err
			}
			break
		}
	}
}

func validateToolCalls(calls []ToolCall) ([]ToolCall, int) {
	validCalls := make([]ToolCall, 0, len(calls))
	invalidCalls := 0
	for index, call := range calls {
		if call.ID == "__dialect_missing_tool_calls__" && call.Name == "" {
			log.Print("provider indicated tool calls but returned none")
			invalidCalls++
			continue
		}
		input := bytes.TrimSpace(call.Input)
		if len(input) == 0 || bytes.Equal(input, []byte("null")) || bytes.Equal(input, []byte(`""`)) {
			call.Input = json.RawMessage("{}")
		} else if !json.Valid(input) || input[0] != '{' {
			log.Printf("invalid provider tool call at index %d: arguments are not a JSON object", index)
			invalidCalls++
			continue
		}
		if strings.TrimSpace(call.Name) == "" {
			log.Printf("invalid provider tool call at index %d: missing name", index)
			invalidCalls++
			continue
		}
		validCalls = append(validCalls, call)
	}
	assignToolCallIDs(validCalls)
	return validCalls, invalidCalls
}

func assignToolCallIDs(calls []ToolCall) {
	reserved := make(map[string]bool, len(calls))
	for _, call := range calls {
		reserved[call.ID] = true
	}
	seen := make(map[string]bool, len(calls))
	for i := range calls {
		if calls[i].ID == "" || seen[calls[i].ID] {
			id := fmt.Sprintf("call_%d", i)
			for reserved[id] {
				id += "_"
			}
			calls[i].ID = id
			reserved[id] = true
		}
		seen[calls[i].ID] = true
	}
}

func isContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, phrase := range []string{"context_length_exceeded", "context window exceeded", "context window is too small", "maximum context length", "maximum context window", "prompt is too long", "input is too long", "too many tokens", "context overflow"} {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}

func imageRequestRejected(err error, request []Message) bool {
	if err == nil {
		return false
	}
	hasImage := false
	for _, m := range request {
		if len(m.Images) > 0 {
			hasImage = true
			break
		}
	}
	if !hasImage {
		return false
	}
	detail := strings.ToLower(err.Error())
	for _, explicit := range []string{
		"does not support image",
		"does not support vision",
		"image input not supported",
		"images are not supported",
		"vision is not supported",
		"multimodal is not supported",
		"multimodal input",
		"unsupported image",
		"unsupported media_type",
		"image_url is not supported",
		"input_image is not supported",
	} {
		if strings.Contains(detail, explicit) {
			return true
		}
	}
	hasRequestReject := strings.Contains(detail, "http 400") ||
		strings.Contains(detail, "invalid request") ||
		strings.Contains(detail, "invalid_request") ||
		strings.Contains(detail, "bad request") ||
		strings.Contains(detail, "unsupported")
	if !hasRequestReject {
		return false
	}
	for _, cue := range []string{"vision", "image", "multimodal", "media_type", "image_url", "input_image"} {
		if strings.Contains(detail, cue) {
			return true
		}
	}
	return false
}

func isRecoverableToolFailure(output string) bool {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "Error:") || strings.Contains(output, "\nError:") {
		return true
	}
	if strings.HasPrefix(trimmed, "operation denied") ||
		strings.HasPrefix(trimmed, "approval invalidated") ||
		trimmed == "审批超时，未执行" {
		return true
	}
	return false
}

func toolFailureSignature(name string, input json.RawMessage, output string) string {
	var compacted bytes.Buffer
	trimmedInput := bytes.TrimSpace(input)
	if len(trimmedInput) == 0 {
		compacted.WriteString("{}")
	} else if err := json.Compact(&compacted, trimmedInput); err != nil {
		compacted.Reset()
		compacted.Write(trimmedInput)
	}
	return name + "\x00" + compacted.String() + "\x00" + strings.TrimSpace(output)
}

func firstNonEmptyLine(text string) string {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// ActiveToolSpecs returns all registered tool specifications that are currently
// allowed for this session in deterministic ascending order by name.
func (s *Session) ActiveToolSpecs() []Spec {
	if s == nil || s.Tools == nil {
		return nil
	}
	specs := s.Tools.Specs()
	if s.ToolAllowed == nil {
		return specs
	}
	out := make([]Spec, 0, len(specs))
	for _, sp := range specs {
		if s.ToolAllowed(sp.Name) {
			out = append(out, sp)
		}
	}
	return out
}

func (s *Session) lookupTool(name string) (Tool, bool) {
	if s == nil || s.Tools == nil {
		return nil, false
	}
	if s.ToolAllowed != nil && !s.ToolAllowed(name) {
		return nil, false
	}
	return s.Tools.Get(name)
}
