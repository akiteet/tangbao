package adeview

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/git"
)

const (
	defaultCoalesceWindow = 300 * time.Millisecond
	defaultDiffCooldown   = 1 * time.Second
)

// TaskSource is the minimal codehost read surface required by Service.
// *codehost.Service satisfies TaskSource directly.
type TaskSource interface {
	ListProjects(ctx context.Context) ([]codedb.Project, error)
	GetTask(ctx context.Context, taskID string) (codehost.TaskDetail, error)
	ListTasks(ctx context.Context, projectID string, includeArchived bool) ([]codehost.TaskDetail, error)
	ListPendingApprovals(ctx context.Context, taskID string) ([]codedb.Approval, error)
	ListVerificationRuns(ctx context.Context, taskID string) ([]codedb.VerificationRun, error)
}

// ACPSource is the minimal acphost surface required by Service.
// *acphost.Service satisfies ACPSource directly.
type ACPSource interface {
	HasSession(tabID string) bool
	TaskSnapshot(tabID string) (events.TaskSnapshot, error)
	AddEventObserver(fn func(tabID string, ev events.Event, snap events.TaskSnapshot)) func()
}

// DiffSource computes workspace git status entries for diff summary projection.
// git.Service satisfies DiffSource directly.
type DiffSource interface {
	Status(root string) ([]git.Entry, error)
}

// Config configures an adeview.Service instance.
type Config struct {
	Tasks          TaskSource
	Summaries      codehost.TaskSummaryClient // optional; auto-detected from Tasks if nil
	ACP            ACPSource
	Diff           DiffSource
	CoalesceWindow time.Duration
	DiffCooldown   time.Duration
	Now            func() time.Time
}

type subscriberEntry struct {
	id     uint64
	fn     func(ADECardSnapshot)
	mu     sync.Mutex
	queue  []ADECardSnapshot
	wake   chan struct{}
	done   chan struct{}
	closed bool
}

func (s *subscriberEntry) enqueue(snap ADECardSnapshot) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	// Coalesce back-to-back updates for the same card when subscriber lags.
	if n := len(s.queue); n > 0 && s.queue[n-1].CardID == snap.CardID {
		s.queue[n-1] = snap
	} else if n >= 256 {
		copy(s.queue, s.queue[1:])
		s.queue[n-1] = snap
	} else {
		s.queue = append(s.queue, snap)
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *subscriberEntry) close() {
	s.mu.Lock()
	s.closed = true
	s.queue = nil
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

type pendingFlush struct {
	taskID    string
	sessionID string
	snap      *events.TaskSnapshot
	needDiff  bool
	timer     *time.Timer
}

type diffCacheEntry struct {
	summary   *ADEDiffSummary
	fetchedAt time.Time
}

// Service maintains live ADECardSnapshot projections by observing acphost
// events and explicit task-change notifications.
type Service struct {
	tasks          TaskSource
	summaries      codehost.TaskSummaryClient
	acp            ACPSource
	diff           DiffSource
	coalesceWindow time.Duration
	diffCooldown   time.Duration
	nowFn          func() time.Time

	detachACP func()

	mu            sync.Mutex
	closed        bool
	revisions     map[string]uint64
	cards         map[string]ADECardSnapshot
	persistedVer  map[string]uint64
	pending       map[string]*pendingFlush
	diffCache     map[string]diffCacheEntry
	sessionToTask map[string]string
	subSeq        uint64
	subs          map[uint64]*subscriberEntry
}

// NewService constructs a projection Service and attaches to ACPSource if set.
func NewService(cfg Config) *Service {
	window := cfg.CoalesceWindow
	if window <= 0 {
		window = defaultCoalesceWindow
	}
	cooldown := cfg.DiffCooldown
	if cooldown <= 0 {
		cooldown = defaultDiffCooldown
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	summaries := cfg.Summaries
	if summaries == nil && cfg.Tasks != nil {
		if sc, ok := cfg.Tasks.(codehost.TaskSummaryClient); ok {
			summaries = sc
		}
	}

	s := &Service{
		tasks:          cfg.Tasks,
		summaries:      summaries,
		acp:            cfg.ACP,
		diff:           cfg.Diff,
		coalesceWindow: window,
		diffCooldown:   cooldown,
		nowFn:          nowFn,
		revisions:      make(map[string]uint64),
		cards:          make(map[string]ADECardSnapshot),
		persistedVer:   make(map[string]uint64),
		pending:        make(map[string]*pendingFlush),
		diffCache:      make(map[string]diffCacheEntry),
		sessionToTask:  make(map[string]string),
		subs:           make(map[uint64]*subscriberEntry),
	}
	if cfg.ACP != nil {
		s.detachACP = cfg.ACP.AddEventObserver(s.onACPEvent)
	}
	return s
}

// Close detaches from ACPSource, stops pending coalescing timers, and closes
// all subscriber workers.
func (s *Service) Close() {
	if s.detachACP != nil {
		s.detachACP()
		s.detachACP = nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	for k, p := range s.pending {
		if p.timer != nil {
			p.timer.Stop()
		}
		delete(s.pending, k)
	}
	subs := make([]*subscriberEntry, 0, len(s.subs))
	for id, sub := range s.subs {
		subs = append(subs, sub)
		delete(s.subs, id)
	}
	s.mu.Unlock()

	for _, sub := range subs {
		sub.close()
	}
}

// Subscribe registers a callback for projected ADECardSnapshot updates.
// Callbacks run asynchronously outside Service locks.
func (s *Service) Subscribe(fn func(ADECardSnapshot)) func() {
	if fn == nil {
		return func() {}
	}
	sub := &subscriberEntry{
		fn:   fn,
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return func() {}
	}
	s.subSeq++
	id := s.subSeq
	sub.id = id
	s.subs[id] = sub
	s.mu.Unlock()

	go func() {
		defer close(sub.done)
		for {
			sub.mu.Lock()
			if sub.closed {
				sub.mu.Unlock()
				return
			}
			if len(sub.queue) == 0 {
				sub.mu.Unlock()
				<-sub.wake
				continue
			}
			next := sub.queue[0]
			sub.queue[0] = ADECardSnapshot{}
			sub.queue = sub.queue[1:]
			sub.mu.Unlock()
			sub.fn(next)
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if cur, ok := s.subs[id]; ok && cur == sub {
				delete(s.subs, id)
			}
			s.mu.Unlock()
			sub.close()
		})
	}
}

// NotifyTaskChanged triggers an immediate (0-delay) projection refresh and
// broadcast for taskID (e.g. after CreateTask, RunVerification, or approval change).
func (s *Service) NotifyTaskChanged(taskID string) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" || s.tasks == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.revisions[taskID]++
	s.mu.Unlock()

	s.flushImmediate(taskID, "", nil, true)
}

// ListCards derives current ADECardSnapshots for every session across all projects.
func (s *Service) ListCards(ctx context.Context, includeArchived bool) ([]ADECardSnapshot, error) {
	if s.tasks == nil {
		return nil, nil
	}
	projects, err := s.tasks.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	var out []ADECardSnapshot
	for _, proj := range projects {
		details, err := s.tasks.ListTasks(ctx, proj.ID, includeArchived)
		if err != nil {
			return nil, err
		}
		for _, detail := range details {
			out = append(out, s.deriveTaskCards(ctx, proj.Name, detail, false)...)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := cardPriority(out[i].State), cardPriority(out[j].State)
		if pi != pj {
			return pi < pj
		}
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].CardKey() < out[j].CardKey()
	})
	return out, nil
}

// GetCard derives the current ADECardSnapshot for a single task (and optional sessionID).
func (s *Service) GetCard(ctx context.Context, taskID, sessionID string) (ADECardSnapshot, error) {
	if s.tasks == nil {
		return ADECardSnapshot{}, errors.New("adeview: task source unavailable")
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ADECardSnapshot{}, errors.New("adeview: taskID is required")
	}
	detail, err := s.tasks.GetTask(ctx, taskID)
	if err != nil {
		return ADECardSnapshot{}, err
	}
	projName := s.lookupProjectName(ctx, detail.Task.ProjectID)
	return s.deriveFromDetail(ctx, projName, detail, sessionID, nil, false), nil
}

func (s *Service) onACPEvent(tabID string, ev events.Event, snap events.TaskSnapshot) {
	taskID := strings.TrimSpace(snap.TaskID)
	if taskID == "" {
		taskID = s.resolveTaskIDForSession(tabID)
	}
	if taskID == "" {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.sessionToTask[tabID] = taskID
	s.mu.Unlock()

	cp := snap.Copy()
	needDiff := shouldRefreshDiff(ev)
	if isHighFrequencyEvent(ev.Type) {
		s.scheduleCoalesced(taskID, tabID, &cp, needDiff)
		return
	}
	s.flushImmediate(taskID, tabID, &cp, needDiff)
}

func isHighFrequencyEvent(t events.EventType) bool {
	switch t {
	case events.EventTextDelta, events.EventReasoningDelta, events.EventToolOutput,
		events.EventEngineOutput, events.EventUserMessageChunk:
		return true
	default:
		return false
	}
}

func shouldRefreshDiff(ev events.Event) bool {
	switch p := ev.Payload.(type) {
	case events.RunFinished:
		return true
	case events.ToolFinished:
		name := strings.ToLower(p.ToolName)
		if p.Diff != nil || p.Details.Unified != "" {
			return true
		}
		for _, kw := range []string{"write", "edit", "delete", "move", "bash", "shell", "patch", "apply"} {
			if strings.Contains(name, kw) {
				return true
			}
		}
	}
	return false
}

func (s *Service) scheduleCoalesced(taskID, sessionID string, snap *events.TaskSnapshot, needDiff bool) {
	key := CardIDFor(taskID, sessionID)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if cur, ok := s.pending[key]; ok {
		cur.snap = snap
		cur.needDiff = cur.needDiff || needDiff
		if cur.timer != nil {
			cur.timer.Reset(s.coalesceWindow)
		}
		s.mu.Unlock()
		return
	}
	p := &pendingFlush{
		taskID:    taskID,
		sessionID: sessionID,
		snap:      snap,
		needDiff:  needDiff,
	}
	p.timer = time.AfterFunc(s.coalesceWindow, func() {
		s.mu.Lock()
		cur, ok := s.pending[key]
		if !ok || cur != p || s.closed {
			s.mu.Unlock()
			return
		}
		delete(s.pending, key)
		s.mu.Unlock()
		s.recomputeAndBroadcast(cur.taskID, cur.sessionID, cur.snap, cur.needDiff)
	})
	s.pending[key] = p
	s.mu.Unlock()
}

func (s *Service) flushImmediate(taskID, sessionID string, snap *events.TaskSnapshot, needDiff bool) {
	key := CardIDFor(taskID, sessionID)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if cur, ok := s.pending[key]; ok {
		if cur.timer != nil {
			cur.timer.Stop()
		}
		needDiff = needDiff || cur.needDiff
		if snap == nil {
			snap = cur.snap
		}
		delete(s.pending, key)
	}
	s.mu.Unlock()

	s.recomputeAndBroadcast(taskID, sessionID, snap, needDiff)
}

func (s *Service) recomputeAndBroadcast(taskID, sessionID string, liveSnap *events.TaskSnapshot, needDiff bool) {
	if s.tasks == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	detail, err := s.tasks.GetTask(ctx, taskID)
	if err != nil {
		return
	}
	projName := s.lookupProjectName(ctx, detail.Task.ProjectID)

	var cards []ADECardSnapshot
	if strings.TrimSpace(sessionID) != "" {
		cards = []ADECardSnapshot{s.deriveFromDetail(ctx, projName, detail, sessionID, liveSnap, needDiff)}
	} else {
		cards = s.deriveTaskCards(ctx, projName, detail, needDiff)
	}

	for _, card := range cards {
		// Persist compact terminal summary once per terminal version for the primary session.
		isPrimary := card.SessionID == "" || card.SessionID == detail.Task.ActiveSessionID || len(detail.Sessions) <= 1
		if card.State.IsTerminal() && isPrimary && s.summaries != nil {
			s.mu.Lock()
			lastPersisted, exists := s.persistedVer[card.CardID]
			shouldPersist := !exists || card.Version > lastPersisted
			if shouldPersist {
				s.persistedVer[card.CardID] = card.Version
			}
			s.mu.Unlock()
			if shouldPersist {
				if raw, err := MarshalFinalSummary(card); err == nil {
					_ = s.summaries.SetTaskFinalSummary(ctx, card.TaskID, raw)
				}
			}
		}
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	for _, card := range cards {
		s.cards[card.CardID] = card
	}
	subs := make([]*subscriberEntry, 0, len(s.subs))
	for _, sub := range s.subs {
		subs = append(subs, sub)
	}
	s.mu.Unlock()

	for _, card := range cards {
		for _, sub := range subs {
			sub.enqueue(card)
		}
	}
}

type taskProjectionExtras struct {
	pending    []codedb.Approval
	lastVerify *codedb.VerificationRun
	diff       *ADEDiffSummary
	rev        uint64
	now        time.Time
}

func (s *Service) loadTaskExtras(ctx context.Context, detail codehost.TaskDetail, forceDiff bool) taskProjectionExtras {
	pending, _ := s.tasks.ListPendingApprovals(ctx, detail.Task.ID)
	var lastVerify *codedb.VerificationRun
	if runs, err := s.tasks.ListVerificationRuns(ctx, detail.Task.ID); err == nil && len(runs) > 0 {
		r := runs[0]
		lastVerify = &r
	}
	diffSummary := s.getDiffSummary(detail.Task.ID, detail.Workspace.Cwd, forceDiff)

	s.mu.Lock()
	rev := s.revisions[detail.Task.ID]
	s.mu.Unlock()

	return taskProjectionExtras{
		pending:    pending,
		lastVerify: lastVerify,
		diff:       diffSummary,
		rev:        rev,
		now:        s.nowFn(),
	}
}

func (s *Service) deriveSessionCard(
	projectName string,
	detail codehost.TaskDetail,
	sessionID string,
	liveSnap *events.TaskSnapshot,
	extras taskProjectionExtras,
) ADECardSnapshot {
	sess, hasSess := resolveSession(detail, sessionID)
	if sessionID == "" && hasSess {
		sessionID = sess.ID
	}

	var hasLive bool
	if s.acp != nil && sessionID != "" {
		hasLive = s.acp.HasSession(sessionID)
		if liveSnap == nil {
			if snap, err := s.acp.TaskSnapshot(sessionID); err == nil {
				liveSnap = &snap
			}
		}
	}

	return Derive(DeriveInput{
		ProjectName:      projectName,
		Detail:           detail,
		SessionID:        sessionID,
		Snapshot:         liveSnap,
		HasLiveSession:   hasLive,
		PendingApprovals: extras.pending,
		LastVerify:       extras.lastVerify,
		Diff:             extras.diff,
		FinalSummaryJSON: detail.Task.FinalSummaryJSON,
		Revision:         extras.rev,
		Now:              extras.now,
	})
}

func (s *Service) deriveTaskCards(
	ctx context.Context,
	projectName string,
	detail codehost.TaskDetail,
	forceDiff bool,
) []ADECardSnapshot {
	extras := s.loadTaskExtras(ctx, detail, forceDiff)
	if len(detail.Sessions) == 0 {
		return []ADECardSnapshot{
			s.deriveSessionCard(projectName, detail, detail.Task.ActiveSessionID, nil, extras),
		}
	}
	cards := make([]ADECardSnapshot, 0, len(detail.Sessions))
	for _, sess := range detail.Sessions {
		cards = append(cards, s.deriveSessionCard(projectName, detail, sess.ID, nil, extras))
	}
	return cards
}

func (s *Service) deriveFromDetail(
	ctx context.Context,
	projectName string,
	detail codehost.TaskDetail,
	sessionID string,
	liveSnap *events.TaskSnapshot,
	forceDiff bool,
) ADECardSnapshot {
	extras := s.loadTaskExtras(ctx, detail, forceDiff)
	return s.deriveSessionCard(projectName, detail, sessionID, liveSnap, extras)
}

func (s *Service) getDiffSummary(taskID, cwd string, force bool) *ADEDiffSummary {
	if s.diff == nil || strings.TrimSpace(cwd) == "" {
		return nil
	}
	now := s.nowFn()
	s.mu.Lock()
	cached, ok := s.diffCache[taskID]
	s.mu.Unlock()
	if ok && (!force || now.Sub(cached.fetchedAt) < s.diffCooldown) {
		return cached.summary
	}
	if !force && !ok {
		return nil
	}

	entries, err := s.diff.Status(cwd)
	if err != nil {
		return cached.summary
	}
	summary := buildDiffSummary(entries)
	s.mu.Lock()
	s.diffCache[taskID] = diffCacheEntry{summary: summary, fetchedAt: now}
	s.mu.Unlock()
	return summary
}

func buildDiffSummary(entries []git.Entry) *ADEDiffSummary {
	if len(entries) == 0 {
		return &ADEDiffSummary{FilesChanged: 0}
	}
	top := make([]string, 0, min(len(entries), MaxDiffTopFiles))
	added, deleted := 0, 0
	for _, e := range entries {
		if len(top) < MaxDiffTopFiles && e.Path != "" {
			top = append(top, e.Path)
		}
		switch {
		case strings.Contains(e.Status, "D"):
			deleted++
		case strings.Contains(e.Status, "A"), strings.Contains(e.Status, "?"):
			added++
		}
	}
	return &ADEDiffSummary{
		FilesChanged: len(entries),
		Added:        added,
		Deleted:      deleted,
		TopFiles:     top,
	}
}

func (s *Service) lookupProjectName(ctx context.Context, projectID string) string {
	if s.tasks == nil || projectID == "" {
		return ""
	}
	projects, err := s.tasks.ListProjects(ctx)
	if err != nil {
		return ""
	}
	for _, p := range projects {
		if p.ID == projectID {
			return p.Name
		}
	}
	return ""
}

func (s *Service) resolveTaskIDForSession(sessionID string) string {
	s.mu.Lock()
	if id, ok := s.sessionToTask[sessionID]; ok {
		s.mu.Unlock()
		return id
	}
	s.mu.Unlock()
	if s.tasks == nil || sessionID == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	projects, err := s.tasks.ListProjects(ctx)
	if err != nil {
		return ""
	}
	for _, p := range projects {
		details, err := s.tasks.ListTasks(ctx, p.ID, true)
		if err != nil {
			continue
		}
		for _, d := range details {
			for _, sess := range d.Sessions {
				if sess.ID == sessionID {
					s.mu.Lock()
					s.sessionToTask[sessionID] = d.Task.ID
					s.mu.Unlock()
					return d.Task.ID
				}
			}
		}
	}
	return ""
}
