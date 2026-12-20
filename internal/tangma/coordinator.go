package tangma

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/tools"
)

var (
	errPivot = errors.New("Deep step replaced by Reflex pivot")

	// ErrTurnNotAccepting indicates the session is not currently accepting mid-turn steers.
	ErrTurnNotAccepting = errors.New("当前轮次尚未开始或已结束，请重新发送")
)

// InFlightTool records a tool call that has passed the tool-start boundary gate
// and begun executing (potentially already submitted to an external system).
type InFlightTool struct {
	CallID      string
	Name        string
	ExecutionID string
	StartedAt   time.Time
}

// LiveWorkingContext is a detached view of the active Deep step.
type LiveWorkingContext struct {
	Phase         string
	RunID         string
	Goal          string
	AssistantText string
	ToolName      string
	InFlightTool  *InFlightTool
}

type steeredMessage struct {
	message agent.Message
	mode    events.SteerMode
}

const maxSeenMsgIDs = 1024

// Coordinator owns admission, epoch-ordered tool gating, and cancellation for a
// single chat. Reflex sees a detached snapshot and can enqueue steering. Deep
// owns the agent and journal.
type Coordinator struct {
	mu                                       sync.Mutex
	cancel                                   context.CancelFunc
	stepCancel                               context.CancelCauseFunc
	cancelSource                             string
	running, stopping, accepting, compacting bool
	done                                     chan struct{}
	steerEpoch                               uint64
	consumedEpoch                            uint64
	seenMsgIDs                               map[string]struct{}
	seenMsgOrder                             []string
	seenMsgHead                              int
	pending                                  []agent.Message
	next                                     []steeredMessage
	asidePending                             []agent.Message
	asideContext                             []agent.Message
	asideProvider                            agent.Provider
	triagePrev                               chan struct{}
	inflightTriage                           int
	triageIdleCh                             chan struct{}
	asideClosing                             bool
	runCtx                                   context.Context
	toolState                                *tools.TurnToolState
	live                                     LiveWorkingContext
}

func (s *Service) LiveContext(tabID string) (LiveWorkingContext, error) {
	session, err := s.session(tabID)
	if err != nil {
		return LiveWorkingContext{}, err
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.liveSnapshotLocked(), nil
}

func (c *Coordinator) liveSnapshotLocked() LiveWorkingContext {
	out := c.live
	if c.live.InFlightTool != nil {
		cp := *c.live.InFlightTool
		out.InFlightTool = &cp
	}
	return out
}

func (s *Service) Steer(tabID string, mode events.SteerMode, text string, images []string) error {
	return s.SteerMessage(tabID, mode, agent.Message{Content: text, Images: images})
}

func (s *Service) SteerMessage(tabID string, mode events.SteerMode, input agent.Message) error {
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	return session.steerMessage(mode, input)
}

func (c *Coordinator) steerMessage(mode events.SteerMode, input agent.Message) error {
	if err := mode.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(input.Content) == "" && len(input.Images) == 0 && len(input.Attachments) == 0 {
		return errors.New("message is empty")
	}
	c.mu.Lock()
	if !c.running || !c.accepting || c.cancel == nil {
		c.mu.Unlock()
		return ErrTurnNotAccepting
	}
	msgID := strings.TrimSpace(input.MsgID)
	if msgID == "" {
		msgID = rand.Text()
	}
	if c.markMsgIDSeenLocked(msgID) {
		c.mu.Unlock()
		return nil
	}

	message := input
	message.Role = "user"
	message.Images = append([]string(nil), input.Images...)
	if len(input.Attachments) > 0 {
		message.Attachments = append(input.Attachments[:0:0], input.Attachments...)
	}
	if len(input.Mentions) > 0 {
		message.Mentions = append([]string(nil), input.Mentions...)
	}
	message.MsgID = msgID
	message.Lane = string(events.LaneReflex)
	if c.live.Phase == "finishing" {
		mode = events.SteerFollowup
	}

	var toolState *tools.TurnToolState
	switch mode {
	case events.SteerInject:
		c.steerEpoch++
		c.pending = append(c.pending, message)
		toolState = c.toolState
	case events.SteerPivot:
		c.steerEpoch++
		toolState = c.toolState
		if c.stepCancel == nil {
			mode = events.SteerFollowup
		} else {
			c.stepCancel(errPivot)
			c.stepCancel = nil
			c.live.Phase = "pivoting"
		}
		c.next = append(c.next, steeredMessage{message, mode})
	case events.SteerFollowup:
		c.next = append(c.next, steeredMessage{message, mode})
	}
	c.mu.Unlock()

	if toolState != nil {
		toolState.CancelPendingApproval(tools.ErrApprovalInvalidated)
	}
	return nil
}

// authorizeToolStart atomically verifies that no unconsumed steering epoch was
// admitted since the model planned this tool batch. If clear, it grants an
// execution permit by recording InFlightTool under the same mutex so concurrent
// restrictions see a strict happens-before ordering.
func (c *Coordinator) authorizeToolStart(call agent.ToolCall, execID string) (bool, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.steerEpoch > c.consumedEpoch || c.live.Phase == "pivoting" {
		return false, "Tool skipped before execution: user sent a new instruction while this batch was in progress; review the new user message below before deciding whether to execute this tool."
	}
	c.live.ToolName = call.Name
	c.live.InFlightTool = &InFlightTool{
		CallID:      call.ID,
		Name:        call.Name,
		ExecutionID: execID,
		StartedAt:   time.Now().UTC(),
	}
	return true, ""
}

func (c *Coordinator) finishToolRun(callID string) {
	c.mu.Lock()
	if c.live.InFlightTool != nil && c.live.InFlightTool.CallID == callID {
		c.live.InFlightTool = nil
	}
	c.live.ToolName = ""
	c.mu.Unlock()
}

func (c *Coordinator) enterTriageLocked() (prev, done chan struct{}) {
	c.inflightTriage++
	prev = c.triagePrev
	done = make(chan struct{})
	c.triagePrev = done
	return prev, done
}

func (c *Coordinator) leaveTriage(done chan struct{}) {
	close(done)
	c.mu.Lock()
	c.inflightTriage--
	if c.inflightTriage <= 0 {
		c.inflightTriage = 0
		if ch := c.triageIdleCh; ch != nil {
			c.triageIdleCh = nil
			close(ch)
		}
	}
	c.mu.Unlock()
}

func (c *Coordinator) resetSeenMsgIDsLocked(initialMsgID string) {
	c.seenMsgIDs = make(map[string]struct{})
	c.seenMsgOrder = c.seenMsgOrder[:0]
	c.seenMsgHead = 0
	if id := strings.TrimSpace(initialMsgID); id != "" {
		c.markMsgIDSeenLocked(id)
	}
}

func (c *Coordinator) clearSeenMsgIDsLocked() {
	c.seenMsgIDs = nil
	c.seenMsgOrder = nil
	c.seenMsgHead = 0
}

func (c *Coordinator) markMsgIDSeenLocked(msgID string) bool {
	if c.seenMsgIDs == nil {
		c.seenMsgIDs = make(map[string]struct{})
	}
	if _, dup := c.seenMsgIDs[msgID]; dup {
		return true
	}
	if len(c.seenMsgOrder) < maxSeenMsgIDs {
		c.seenMsgOrder = append(c.seenMsgOrder, msgID)
	} else {
		evict := c.seenMsgOrder[c.seenMsgHead]
		delete(c.seenMsgIDs, evict)
		c.seenMsgOrder[c.seenMsgHead] = msgID
		c.seenMsgHead = (c.seenMsgHead + 1) % maxSeenMsgIDs
	}
	c.seenMsgIDs[msgID] = struct{}{}
	return false
}

func (c *Coordinator) waitForTriage(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		c.mu.Lock()
		if c.inflightTriage <= 0 {
			c.mu.Unlock()
			return nil
		}
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return err
		}
		waitCh := c.triageIdleCh
		if waitCh == nil {
			waitCh = make(chan struct{})
			c.triageIdleCh = waitCh
		}
		c.mu.Unlock()
		select {
		case <-waitCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func liveText(text string) string {
	const max = 4096
	if len(text) <= max {
		return text
	}
	text = text[len(text)-max:]
	for len(text) > 0 && !utf8.RuneStart(text[0]) {
		text = text[1:]
	}
	return text
}
