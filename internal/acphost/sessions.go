package acphost

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"tangbao/acp"
	"tangbao/internal/events"
	"tangbao/internal/tools"
)

type acpSession struct {
	configModelCatalog bool
	configModeCatalog  bool
	client             *acp.Client
	pool               *acpPool
	session            string
	cwd                string
	ctx                context.Context
	cancel             context.CancelFunc
	secret             string
	sendMu             sync.Mutex
	updateMu           sync.Mutex
	promptMu           sync.Mutex
	promptCancel       context.CancelFunc
	stopped            bool
	stopDone           chan struct{}
	stopErr            error
	emitter            Emitter[events.Event]
	// replay holds frames produced while a session is loading (ACP replays
	// history before any observer attaches). Bounded and load-scoped.
	replayMu          sync.Mutex
	replay            []events.Event
	replayActive      bool
	suppressingReplay atomic.Bool
	inPrompt          atomic.Bool
	loadSession       bool
	projectPath       string
	engineID          string
	providerID        string
	model             string
	taskID            string
	role              string
	readOnly          bool
	configMu          sync.RWMutex
	configOptions     []ACPConfigOption
	models            *ACPModels
	modes             *ACPModes
	commands          json.RawMessage
	canSetModel       bool
	normalizer        UpdateNormalizer
	historyPrefix     string
	promptCount       uint64
	lastActive        time.Time
	activeRequests    int
	fsMu              sync.Mutex
	snapshots         *tools.FileSnapshots
	fsAlwaysAllowed   map[string]bool
	fsWriteSeq        uint64
}

func (session *acpSession) requestContext() context.Context {
	if session.ctx != nil {
		return session.ctx
	}
	return context.Background()
}

func (session *acpSession) canResume() bool {
	return session.client != nil && session.loadSession
}

func (session *acpSession) isReplaying() bool {
	session.replayMu.Lock()
	defer session.replayMu.Unlock()
	return session.replayActive
}

func (session *acpSession) configTransport() acpConfigTransport {
	if session.pool != nil && session.pool.driver != nil {
		return session.pool.driver
	}
	if session.client != nil {
		return session.client
	}
	return nil
}

type acpTab struct {
	ready    chan struct{}
	stopped  chan struct{}
	key      string
	engineID string
	taskID   string
	role     string
	readOnly bool
	id       string
	err      error
	stopping bool
}

// Emitter owns a session's sink and stream generation.
type Emitter[T any] struct {
	mu         sync.Mutex
	sink       func(T) error
	generation uint64
}

// SetSink installs the initial sink without advancing the stream generation.
func (e *Emitter[T]) SetSink(sink func(T) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sink = sink
}

// Emit transforms and dispatches an event without holding the session lock during delivery.
func (e *Emitter[T]) Emit(event T, prepare func(T) T, fallback func() bool, emit func(T, func(T) error)) {
	e.mu.Lock()
	event = prepare(event)
	if e.sink == nil && !fallback() {
		e.mu.Unlock()
		return
	}
	sink := e.sink
	e.mu.Unlock()
	emit(event, sink)
}

// Adopt binds a new generation without replaying earlier events.
func (e *Emitter[T]) Adopt(sink func(T) error, conditional, restart, _ bool, _ func(T, func(T) error)) (bool, uint64) {
	e.mu.Lock()
	owner := sink != nil && e.sink == nil && !restart
	if conditional && !owner {
		generation := e.generation
		e.mu.Unlock()
		return false, generation
	}
	e.sink = sink
	e.generation++
	generation := e.generation
	e.mu.Unlock()
	if conditional {
		return owner, generation
	}
	return sink != nil, generation
}

// ClearSink releases only the generation that installed the sink.
func (e *Emitter[T]) ClearSink(generation uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.generation == generation {
		e.sink = nil
	}
}

// --- Session lifecycle ---

func (s *Service) CanResume(tabID string) (bool, error) {
	session, err := s.configSession(tabID)
	if err != nil {
		return false, err
	}
	return session.canResume(), nil
}

// HasSession reports whether tabID is currently active in acphost.
func (s *Service) HasSession(tabID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tab := s.tabs[tabID]; tab != nil {
		return !tab.stopping
	}
	session := s.sessions[tabID]
	return session != nil && !session.stopped
}

func (s *Service) FileSnapshots(tabID string) ([]tools.FileSnapshot, error) {
	session, err := s.configSession(tabID)
	if err != nil {
		return nil, err
	}
	session.fsMu.Lock()
	defer session.fsMu.Unlock()
	if session.snapshots == nil {
		return []tools.FileSnapshot{}, nil
	}
	return session.snapshots.List(), nil
}

// Start launches an ACP engine session for the project.
