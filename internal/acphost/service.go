package acphost

import (
	"context"
	"errors"
	"sync"
	"time"

	"tangbao/internal/events"
)

const defaultCloseTimeout = 10 * time.Second

var ErrServiceClosed = errors.New("engine service closed")

type stopAllOperation struct {
	done chan struct{}
	err  error // Published by closing done.
}

type poolCloseResult struct {
	key acpPoolKey
	err error
}

type Service struct {
	probeWorkers      sync.WaitGroup
	choicesMu         sync.Mutex
	choiceRevisions   map[acpPoolKey]uint64
	engineInvalidated map[string]time.Time
	probeSlots        chan struct{}
	deps            Deps
	mu              sync.Mutex
	acpMu           sync.Mutex
	acpPools        map[acpPoolKey]*acpPool
	stoppingEngines map[string]bool
	stopAllDone     map[string]*stopAllOperation
	engineStarts    map[string]*sync.WaitGroup
	// detectMu protects only the discovery cache; probes never hold service locks.
	detectMu         sync.Mutex
	detectDone       chan struct{}
	progressChanged  chan struct{}
	catalogErr       error
	changeDone       chan struct{}
	detectGeneration uint64
	detectedAt       time.Time
	registry         []EngineInfo
	sessionMappings  sessionRegistry
	sessions         map[string]*acpSession
	tabs             map[string]*acpTab
	tabSequence      uint64
	snapshots        map[string]*events.TaskSnapshot
	dispatcher       events.Dispatcher
	frameLocks       map[string]*sync.Mutex
	startupStages    map[*acpSession]*startupStage
	observerMu       sync.Mutex
	observerSeq      uint64
	observers        map[uint64]*eventObserverEntry
	// Sink is used by package-local callers and tests when no per-call sink is given.
	Sink             func(events.Event) error
	newSessionCount  uint64
	promptTotalCount uint64

	closing        bool
	closeReason    error
	closeOnce      sync.Once
	closeErr       error
	closeTimeout   time.Duration
	shutdownHook   func(context.Context) error
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
	reclaimStop    chan struct{}
	reclaimDone    chan struct{}
	handoffs       []ShutdownResource

	customMu      sync.Mutex
	customLoaded  bool
	customEngines []CustomEngineSpec

	overrideMu       sync.Mutex
	overridesLoaded  bool
	builtinOverrides map[string]BuiltinEngineOverride

	queueMu            sync.Mutex
	queueRunning       *EngineQueueItem
	queueItems         []EngineQueueItem
	queueRecent        map[string]EngineQueueResult
	queueWorkerRunning bool
	queueListeners     map[uint64]func(EngineQueueSnapshot)
	queueListenerSeq   uint64
	queueActionHook    func(engineID, action, plan string) (EngineInstallResult, error)
}

func NewService(deps Deps) *Service {
	mappings := sessionRegistry{sessions: make(map[string]*acpSession), tabs: make(map[string]*acpTab)}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		deps: deps, choiceRevisions: make(map[acpPoolKey]uint64), probeSlots: make(chan struct{}, 2),
		sessionMappings: mappings,
		sessions:        mappings.sessions,
		tabs:            mappings.tabs,
		shutdownCtx:     ctx,
		shutdownCancel:  cancel,
		reclaimStop:     make(chan struct{}),
		reclaimDone:     make(chan struct{}),
	}
	go s.reclaimIdle()
	return s
}

func (s *Service) newNormalizer() UpdateNormalizer {
	if s.deps.NewNormalizer != nil {
		return s.deps.NewNormalizer()
	}
	return &ACPUpdateNormalizer{}
}

func (s *Service) permissionRequester() PermissionRequester {
	if s.deps.Permission != nil {
		return s.deps.Permission()
	}
	return nil
}

func (s *Service) effectiveCloseTimeout() time.Duration {
	if s.closeTimeout > 0 {
		return s.closeTimeout
	}
	return defaultCloseTimeout
}

func (s *Service) isClosing() bool {
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()
	return closing
}

func (s *Service) closeReasonLocked() error {
	if s.closeReason != nil {
		return s.closeReason
	}
	return ErrServiceClosed
}

func (s *Service) admissionErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closing {
		return nil
	}
	return s.closeReasonLocked()
}

func (s *Service) recordHandoff(res ShutdownResource) {
	s.mu.Lock()
	s.handoffs = append(s.handoffs, res)
	s.mu.Unlock()
}

// ShutdownResources returns a snapshot of resources left pending during Close.
func (s *Service) ShutdownResources() []ShutdownResource {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ShutdownResource(nil), s.handoffs...)
}

func (s *Service) channelSink(frames func(events.Event) error) func(events.Event) error {
	if frames != nil {
		return frames
	}
	if s.deps.FallbackSink != nil {
		if sink := s.deps.FallbackSink(); sink != nil {
			return sink
		}
	}
	if s.Sink != nil {
		return s.Sink
	}
	return frames
}
