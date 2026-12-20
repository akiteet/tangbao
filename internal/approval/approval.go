package approval

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

type Frame struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Payload string `json:"payload,omitempty"`
	Error   string `json:"error,omitempty"`
}

const maxResolvedEntries = 2048

type waitOutcome struct {
	decision string
	err      error
}

type approvalWait struct {
	record       Record
	payload      string
	isPermission bool
	done         chan waitOutcome
	options      map[string]string
	optionList   []PermissionOption
	optionByID   map[string]PermissionOption
}

type Service struct {
	mu            sync.Mutex
	pending       map[string]*approvalWait
	resolved      map[string]Record
	resolvedOrder []string
	maxResolved   int
	store         PersistenceStore
	Send          func(string) error
	Timeout       time.Duration
}

func (s *Service) resolvedLimitLocked() int {
	if s.maxResolved > 0 {
		return s.maxResolved
	}
	return maxResolvedEntries
}

func (s *Service) recordResolvedLocked(id string, rec Record) {
	if s.resolved == nil {
		s.resolved = make(map[string]Record)
	}
	if _, exists := s.resolved[id]; !exists {
		limit := s.resolvedLimitLocked()
		for len(s.resolvedOrder) >= limit {
			oldest := s.resolvedOrder[0]
			s.resolvedOrder[0] = ""
			s.resolvedOrder = s.resolvedOrder[1:]
			delete(s.resolved, oldest)
		}
		if cap(s.resolvedOrder) > limit*2 && len(s.resolvedOrder) <= limit {
			compacted := make([]string, len(s.resolvedOrder), limit)
			copy(compacted, s.resolvedOrder)
			s.resolvedOrder = compacted
		}
		s.resolvedOrder = append(s.resolvedOrder, id)
	}
	s.resolved[id] = rec
}

func (s *Service) deleteResolvedLocked(id string) {
	if _, exists := s.resolved[id]; !exists {
		return
	}
	delete(s.resolved, id)
	for i, existingID := range s.resolvedOrder {
		if existingID == id {
			copy(s.resolvedOrder[i:], s.resolvedOrder[i+1:])
			s.resolvedOrder[len(s.resolvedOrder)-1] = ""
			s.resolvedOrder = s.resolvedOrder[:len(s.resolvedOrder)-1]
			break
		}
	}
}

// SetStore configures an optional durable PersistenceStore (such as *codedb.DB).
// Passing nil disables durable persistence.
func (s *Service) SetStore(store PersistenceStore) {
	s.mu.Lock()
	s.store = store
	s.mu.Unlock()
}

func (s *Service) send(raw string) error {
	if s.Send != nil {
		return s.Send(raw)
	}
	return nil
}

func (s *Service) Request(payload string) (string, error) {
	return s.RequestContext(context.Background(), payload)
}

// RequestContext is Request with a cancellation deadline. The pending entry is
// removed on cancellation, so a cancelled approval neither leaks a goroutine
// nor leaves a request the renderer can never resolve.
func (s *Service) RequestContext(ctx context.Context, payload string) (string, error) {
	id, _, err := s.waitInternal(ctx, RequestOptions{
		Payload: payload,
	}, 0, true)
	if err != nil {
		if errors.Is(err, ErrRejected) {
			return id, err
		}
		return "", err
	}
	return id, nil
}

// RequestPermission keeps the ACP request pending until an offered option is selected.
func (s *Service) RequestPermission(ctx context.Context, options map[string]string, emit func(string)) (string, error) {
	_, decision, err := s.waitInternal(ctx, RequestOptions{
		Options: options,
		Emit:    emit,
	}, 0, false)
	if err != nil {
		return "", err
	}
	return decision, nil
}

// RequestPermissionOptions keeps an ACP permission request pending until one of
// the ordered agent-offered options is selected by exact option ID or by legacy
// decision kind.
func (s *Service) RequestPermissionOptions(ctx context.Context, options []PermissionOption, emit func(string)) (string, error) {
	_, decision, err := s.waitInternal(ctx, RequestOptions{
		PermissionOptions: options,
		Emit:              emit,
	}, 0, false)
	if err != nil {
		return "", err
	}
	return decision, nil
}

// WaitWithTimeout creates a persistent UUID approval request and waits for a
// user decision.
//   - If timeout <= 0, WaitWithTimeout waits indefinitely until the user decides
//     or ctx is canceled (used for native tangma long-wait approvals).
//   - If timeout > 0 and the timeout elapses before a decision arrives, the
//     approval is transitioned to StateExpired and WaitWithTimeout returns
//     (id, "", ErrApprovalExpired). Subsequent Resolve attempts fail with
//     ErrApprovalExpired.
func (s *Service) WaitWithTimeout(ctx context.Context, req RequestOptions, timeout time.Duration) (string, string, error) {
	return s.waitInternal(ctx, req, timeout, req.Options == nil && len(req.PermissionOptions) == 0)
}

func (s *Service) waitInternal(ctx context.Context, req RequestOptions, timeout time.Duration, frameMode bool) (string, string, error) {
	id := NewUUID()
	now := time.Now().UnixMilli()

	var optionsJSON string
	if len(req.PermissionOptions) > 0 {
		if raw, err := json.Marshal(req.PermissionOptions); err == nil {
			optionsJSON = string(raw)
		}
	} else if len(req.Options) > 0 {
		if raw, err := json.Marshal(req.Options); err == nil {
			optionsJSON = string(raw)
		}
	}

	rec := Record{
		ID:          id,
		TaskID:      req.TaskID,
		SessionID:   req.SessionID,
		RunID:       req.RunID,
		ToolCallID:  req.ToolCallID,
		ToolName:    req.ToolName,
		Title:       req.Title,
		Payload:     req.Payload,
		OptionsJSON: optionsJSON,
		State:       StatePending,
		RequestedAt: now,
	}

	pending := &approvalWait{
		record:       rec,
		payload:      req.Payload,
		isPermission: !frameMode,
		done:         make(chan waitOutcome, 1),
	}
	if !frameMode {
		cp := make(map[string]string, len(req.Options)+len(req.PermissionOptions))
		for k, v := range req.Options {
			cp[k] = v
		}
		var list []PermissionOption
		var byID map[string]PermissionOption
		if len(req.PermissionOptions) > 0 {
			list = make([]PermissionOption, 0, len(req.PermissionOptions))
			byID = make(map[string]PermissionOption, len(req.PermissionOptions))
			for _, opt := range req.PermissionOptions {
				if opt.ID == "" {
					continue
				}
				list = append(list, opt)
				byID[opt.ID] = opt
				if opt.Kind != "" && cp[opt.Kind] == "" {
					cp[opt.Kind] = opt.ID
				}
			}
		}
		pending.options = cp
		pending.optionList = list
		pending.optionByID = byID
	}

	s.mu.Lock()
	if s.pending == nil {
		s.pending = make(map[string]*approvalWait)
	}
	s.pending[id] = pending
	store := s.store
	s.mu.Unlock()

	if store != nil {
		if err := store.InsertApprovalRecord(context.Background(), rec); err != nil {
			s.mu.Lock()
			if s.pending[id] == pending {
				delete(s.pending, id)
			}
			s.mu.Unlock()
			return "", "", err
		}
	}

	if req.Emit != nil {
		req.Emit(id)
	} else if frameMode {
		frame := marshalApproval(Frame{ID: id, State: "pending_approval", Payload: req.Payload})
		if err := s.send(frame); err != nil {
			s.finalizeTerminal(id, pending, StateCancelled, "", "send_error")
			return "", "", err
		}
	}

	var timer *time.Timer
	var timerCh <-chan time.Time
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		defer timer.Stop()
		timerCh = timer.C
	}

	returnOutcome := func(out waitOutcome) (string, string, error) {
		if out.err != nil {
			return id, "", out.err
		}
		if frameMode {
			return id, "approve", nil
		}
		return id, out.decision, nil
	}

	select {
	case out := <-pending.done:
		return returnOutcome(out)
	case <-timerCh:
		if s.finalizeTerminal(id, pending, StateExpired, "", "timeout") {
			return id, "", ErrApprovalExpired
		}
		// A concurrent Resolve won the race just as the timer fired.
		return returnOutcome(<-pending.done)
	case <-ctx.Done():
		termState := StateCancelled
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			termState = StateExpired
		}
		if s.finalizeTerminal(id, pending, termState, "", "context") {
			return id, "", ctx.Err()
		}
		return returnOutcome(<-pending.done)
	}
}

// finalizeTerminal atomically removes pending from s.pending and marks it as
// expired or cancelled. Returns true if this call won the transition.
func (s *Service) finalizeTerminal(id string, pending *approvalWait, state State, decision, actor string) bool {
	now := time.Now().UnixMilli()

	s.mu.Lock()
	if s.pending[id] != pending {
		s.mu.Unlock()
		return false
	}
	delete(s.pending, id)
	rec := pending.record
	rec.State = state
	rec.Decision = decision
	rec.ResolvedBy = actor
	rec.ResolvedAt = now
	s.recordResolvedLocked(id, rec)
	store := s.store
	s.mu.Unlock()

	if store != nil {
		if existing, won, err := store.ResolveApprovalRecord(context.Background(), id, state, decision, actor, now); err == nil && !won {
			s.mu.Lock()
			s.recordResolvedLocked(id, existing)
			s.mu.Unlock()
		}
	}
	return true
}

func (s *Service) Resolve(id, decision string) error {
	_, err := s.ResolveWithActor(id, decision, "")
	return err
}

// ResolveWithActor performs single-winner resolution for an approval ID.
// Duplicate clicks, concurrent clients, or attempts against expired/cancelled
// approvals fail cleanly without re-executing the decision.
func (s *Service) ResolveWithActor(id, decision, actor string) (Record, error) {
	s.mu.Lock()
	pending := s.pending[id]
	if pending == nil {
		if rec, ok := s.resolved[id]; ok {
			s.mu.Unlock()
			return rec, errForTerminalState(rec.State)
		}
		store := s.store
		s.mu.Unlock()
		if store != nil {
			if rec, ok, err := store.GetApprovalRecord(context.Background(), id); err == nil && ok {
				return rec, errForTerminalState(rec.State)
			}
		}
		return Record{}, ErrNotPending
	}

	var (
		selectedOption string
		finalDecision  string
		finalState     State
		isPermission   = pending.isPermission
	)

	if isPermission {
		opt, kind, ok := resolvePermissionOption(pending, decision)
		if !ok {
			s.mu.Unlock()
			return Record{}, ErrDecisionNotOffered
		}
		selectedOption = opt
		finalDecision = decision
		switch kind {
		case "reject_once", "reject_always":
			finalState = StateRejected
		default:
			finalState = StateApproved
		}
	} else {
		norm := decision
		switch decision {
		case "allow_once", "always_allow":
			norm = "approve"
		case "deny":
			norm = "reject"
		}
		if norm != "approve" && norm != "reject" {
			s.mu.Unlock()
			return Record{}, ErrInvalidDecision
		}
		finalDecision = norm
		if norm == "approve" {
			finalState = StateApproved
		} else {
			finalState = StateRejected
		}
	}

	// Single-winner claim in memory.
	delete(s.pending, id)
	now := time.Now().UnixMilli()
	rec := pending.record
	rec.State = finalState
	rec.Decision = finalDecision
	rec.ResolvedBy = actor
	rec.ResolvedAt = now
	s.recordResolvedLocked(id, rec)
	store := s.store
	s.mu.Unlock()

	// Single-winner CAS in durable store (protects against multi-process/replay).
	if store != nil {
		persisted, won, err := store.ResolveApprovalRecord(context.Background(), id, finalState, finalDecision, actor, now)
		if err != nil {
			s.mu.Lock()
			s.deleteResolvedLocked(id)
			s.mu.Unlock()
			pending.done <- waitOutcome{err: err}
			return Record{}, err
		}
		if !won {
			s.mu.Lock()
			s.recordResolvedLocked(id, persisted)
			s.mu.Unlock()
			pending.done <- outcomeForPersisted(pending, persisted)
			return persisted, errForTerminalState(persisted.State)
		}
		rec = persisted
	}

	if isPermission {
		pending.done <- waitOutcome{decision: selectedOption}
		return rec, nil
	}

	if finalDecision == "approve" {
		if err := s.send(marshalApproval(Frame{ID: id, State: "running"})); err != nil {
			pending.done <- waitOutcome{err: err}
			return rec, err
		}
		if err := s.send(marshalApproval(Frame{ID: id, State: "success"})); err != nil {
			pending.done <- waitOutcome{err: err}
			return rec, err
		}
		pending.done <- waitOutcome{decision: "approve"}
		return rec, nil
	}

	err := ErrRejected
	if sendErr := s.send(marshalApproval(Frame{ID: id, State: "error", Error: err.Error()})); sendErr != nil {
		err = sendErr
	}
	pending.done <- waitOutcome{err: err}
	return rec, nil
}

func resolvePermissionOption(pending *approvalWait, decision string) (selectedOption, kind string, ok bool) {
	if opt, found := pending.optionByID[decision]; found {
		return opt.ID, opt.Kind, true
	}
	kind = decision
	switch decision {
	case "always_allow":
		kind = "allow_always"
	case "deny":
		kind = "reject_once"
	}
	option := pending.options[kind]
	if option == "" && decision == "deny" {
		option = pending.options["reject_always"]
		if option != "" {
			kind = "reject_always"
		}
	}
	if option == "" {
		return "", "", false
	}
	return option, kind, true
}

func outcomeForPersisted(pending *approvalWait, persisted Record) waitOutcome {
	switch persisted.State {
	case StateExpired:
		return waitOutcome{err: ErrApprovalExpired}
	case StateCancelled:
		return waitOutcome{err: ErrApprovalCancelled}
	case StateApproved:
		if !pending.isPermission {
			return waitOutcome{decision: "approve"}
		}
		if opt, _, ok := resolvePermissionOption(pending, persisted.Decision); ok {
			return waitOutcome{decision: opt}
		}
		return waitOutcome{err: ErrAlreadyResolved}
	case StateRejected:
		if !pending.isPermission {
			return waitOutcome{err: ErrRejected}
		}
		if opt, _, ok := resolvePermissionOption(pending, persisted.Decision); ok {
			return waitOutcome{decision: opt}
		}
		return waitOutcome{err: ErrRejected}
	default:
		return waitOutcome{err: errForTerminalState(persisted.State)}
	}
}

// marshalApproval keeps all four wire fields and lets encoding/json escape text
// and replace invalid UTF-8 with the Unicode replacement character.
func marshalApproval(frame Frame) string {
	raw, err := json.Marshal(struct {
		ID      string `json:"id"`
		State   string `json:"state"`
		Payload string `json:"payload"`
		Error   string `json:"error"`
	}{frame.ID, frame.State, frame.Payload, frame.Error})
	if err != nil {
		return `{"id":"","state":"error","payload":"","error":"approval serialization failed"}`
	}
	return string(raw)
}

// PendingCount returns the number of unresolved requests.
func (s *Service) PendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}

// SetTimeout updates the permission timeout dynamically in a concurrency-safe manner.
// Passing d <= 0 resets to the default 120s timeout.
func (s *Service) SetTimeout(d time.Duration) {
	s.mu.Lock()
	s.Timeout = d
	s.mu.Unlock()
}

// PermissionTimeout returns the configured timeout or the default (120s).
func (s *Service) PermissionTimeout() time.Duration {
	s.mu.Lock()
	d := s.Timeout
	s.mu.Unlock()
	if d > 0 {
		return d
	}
	return 120 * time.Second
}
