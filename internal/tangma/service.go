package tangma

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/provider"
	"tangbao/internal/tools"
	"time"
)

// Deps supplies host settings without coupling native execution to its host.
type Deps struct {
	Start               StartDeps
	Memory              *memory.Engine
	Index               *indexdb.DB
	LoadContextSettings func(providerID, model string) (ContextSettings, error)
	StateDir            string
	Emit                func(string, events.Event)
	ConfigureContext    func() error
	SetSystemPrompt     func(string)
	FormatADEStatus     func(ctx context.Context, tabID string, referencedTaskIDs []string, recentActions []events.ADEActionRecord) string
}

type ContextSettings struct {
	Values        map[string]any
	ContextWindow int
}

type coldHealthEntry struct {
	health    SessionContextHealth
	fetchedAt time.Time
}

type Service struct {
	Deps               Deps
	mu                 sync.Mutex
	grantMu            sync.Mutex
	coldMu             sync.Mutex
	coldHealth         map[string]coldHealthEntry
	writes             tools.WorkspaceWrites
	sessions           map[string]*Session
	companionEfforts       map[string]string
	reasoningEffort    string
	reasoningEffortSet bool
}

func normalizeReasoningEffort(effort string) string {
	return provider.NormalizeReasoningEffort(effort)
}

// ReasoningEffort returns the active fallback reasoning effort.
func (s *Service) ReasoningEffort() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reasoningEffort
}

// CompanionReasoningEffort returns the explicit runtime reasoning effort override for a Companion, if set.
func (s *Service) CompanionReasoningEffort(slug string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.companionEfforts == nil {
		return "", false
	}
	eff, ok := s.companionEfforts[strings.TrimSpace(slug)]
	return eff, ok
}

// SetCompanionReasoningEffort sets the reasoning effort override for a specific Companion and updates its idle sessions.
func (s *Service) SetCompanionReasoningEffort(slug, effort string) {
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return
	}
	normalized := normalizeReasoningEffort(effort)
	s.mu.Lock()
	if s.companionEfforts == nil {
		s.companionEfforts = make(map[string]string)
	}
	s.companionEfforts[slug] = normalized
	sessions := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		if sess != nil && sess.companion == slug {
			sessions = append(sessions, sess)
		}
	}
	s.mu.Unlock()
	for _, sess := range sessions {
		sess.mu.Lock()
		sess.reasoningEffort = normalized
		sess.reasoningEffortSet = true
		if !sess.running && !sess.compacting && sess.agent != nil {
			if p, ok := sess.agent.Provider.(*Provider); ok {
				p.ReasoningEffort = provider.ResolveModelReasoningEffort(p.Kind, p.Model, normalized)
			}
		}
		sess.mu.Unlock()
	}
}

// SetReasoningEffort sets the fallback reasoning effort applied to subsequent turns.
// Valid values are "", "minimal", "low", "medium", "high", "xhigh", and "max"; unknown values normalize to "".
func (s *Service) SetReasoningEffort(effort string) {
	normalized := normalizeReasoningEffort(effort)
	s.mu.Lock()
	s.reasoningEffort = normalized
	s.reasoningEffortSet = true
	sessions := make([]*Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		if sess != nil {
			if _, hasCompanionOverride := s.companionEfforts[sess.companion]; !hasCompanionOverride && !sess.reasoningEffortSet && sess.reasoningEffort == "" {
				sessions = append(sessions, sess)
			}
		}
	}
	s.mu.Unlock()
	for _, sess := range sessions {
		sess.mu.Lock()
		if !sess.running && !sess.compacting && sess.agent != nil {
			if p, ok := sess.agent.Provider.(*Provider); ok {
				p.ReasoningEffort = provider.ResolveModelReasoningEffort(p.Kind, p.Model, normalized)
			}
		}
		sess.mu.Unlock()
	}
}

func (s *Service) searchError(err error) {
	if err != nil {
		log.Printf("native search index: %v", err)
	}
}

func NewService(deps Deps) *Service { return &Service{Deps: deps, sessions: make(map[string]*Session)} }

// ConfigureContext takes one settings snapshot for the entire turn.
func (s *Service) ConfigureContext(session *agent.Session, providerID, model string, setReasoning func(string)) error {
	return s.configureContextForSession(session, "", "", false, "", providerID, model, setReasoning, s.Deps)
}

func (s *Service) configureContextForSession(session *agent.Session, companion, companionDefaultEffort string, companionDefaultSet bool, providerKind, providerID, model string, setReasoning func(string), deps Deps) error {
	session.AutoCompactThreshold = 80
	session.ContextWindow = agent.DefaultContextWindow
	s.mu.Lock()
	overrideEffort := s.reasoningEffort
	hasOverride := s.reasoningEffortSet
	companionOverride, hasCompanionOverride := "", false
	if companion != "" && s.companionEfforts != nil {
		companionOverride, hasCompanionOverride = s.companionEfforts[companion]
	}
	s.mu.Unlock()

	resolveEffort := func(eff string) string {
		return provider.ResolveModelReasoningEffort(providerKind, model, eff)
	}

	if setReasoning != nil {
		switch {
		case hasCompanionOverride:
			setReasoning(resolveEffort(companionOverride))
		case companionDefaultSet || companionDefaultEffort != "":
			setReasoning(resolveEffort(companionDefaultEffort))
		case hasOverride:
			setReasoning(resolveEffort(overrideEffort))
		default:
			setReasoning("")
		}
	}
	if deps.LoadContextSettings == nil {
		return nil
	}
	state, err := deps.LoadContextSettings(providerID, model)
	if err != nil {
		return err
	}
	if value, ok := state.Values["maxToolIterations"].(float64); ok && value > 0 && value <= 100000 {
		session.MaxToolIterations = int(value)
	} else {
		session.MaxToolIterations = agent.DefaultMaxToolIterations
	}
	var effort string
	switch {
	case hasCompanionOverride:
		effort = companionOverride
	case companionDefaultSet || companionDefaultEffort != "":
		effort = companionDefaultEffort
	case hasOverride:
		effort = overrideEffort
	default:
		if raw, ok := state.Values["bot.reasoningEffort"].(string); ok {
			effort = normalizeReasoningEffort(raw)
		} else {
			raw, _ = state.Values["codeReasoningEffort"].(string)
			if raw == "" {
				raw, _ = state.Values["reasoningEffort"].(string)
			}
			effort = normalizeReasoningEffort(raw)
		}
	}
	if setReasoning != nil {
		setReasoning(resolveEffort(effort))
	}
	if enabled, ok := state.Values["autoCompactEnabled"].(bool); ok && !enabled {
		session.AutoCompactThreshold = 0
	} else if threshold, ok := state.Values["autoCompactThreshold"].(float64); ok && (threshold == 60 || threshold == 80 || threshold == 90) {
		session.AutoCompactThreshold = int(threshold)
	}
	if state.ContextWindow > 0 {
		session.ContextWindow = state.ContextWindow
	}
	return nil
}

// CompactNow emits the manual command lifecycle around journal-preserving compaction.
func (s *Service) CompactNow(ctx context.Context, session *agent.Session, emit func(agent.Frame) error) error {
	return s.compactNow(ctx, session, nil, emit)
}

func (s *Service) compactNow(ctx context.Context, session *agent.Session, owner *memory.Session, emit func(agent.Frame) error) error {
	if emit == nil {
		emit = func(agent.Frame) error { return nil }
	}
	if err := emit(agent.Frame{Type: agent.FrameStart}); err != nil {
		return err
	}
	flushedDuringCompact := 0
	origFlush := session.OnMemoryFlush
	if origFlush != nil {
		session.OnMemoryFlush = func(fctx context.Context, items []agent.DurableMemory) error {
			flushedDuringCompact += len(items)
			return origFlush(fctx, items)
		}
		defer func() { session.OnMemoryFlush = origFlush }()
	}
	count, err := session.Compact(ctx, emit)
	if err != nil {
		_ = emit(agent.Frame{Type: agent.FrameError, Err: err.Error()})
		return err
	}
	// If compaction skipped (<6 turns) or the summarization model did not emit
	// durable_memories, run a dedicated consolidation pass over pinned facts,
	// rolling summaries, and recent turns so manual consolidation populates MEMORY.md.
	if owner != nil && flushedDuringCompact == 0 {
		if distilled, distillErr := session.DistillMemories(ctx); distillErr != nil {
			s.searchError(distillErr)
		} else if len(distilled) > 0 {
			flushedDuringCompact += len(distilled)
		}
	}
	if count == 0 {
		if err := refreshMemory(session, owner); err != nil {
			_ = emit(agent.Frame{Type: agent.FrameError, Err: err.Error()})
			return err
		}
		notice := "无需压缩：保留最近 6 个完整回合"
		if flushedDuringCompact > 0 {
			notice = fmt.Sprintf("已整理并沉淀 %d 条长期记忆", flushedDuringCompact)
		}
		if err := emit(agent.Frame{Type: agent.FrameSystem, Text: notice}); err != nil {
			return err
		}
	}
	estimate := session.EstimateContext()
	if err := emit(agent.Frame{Type: agent.FrameContext, Context: &estimate}); err != nil {
		return err
	}
	return emit(agent.Frame{Type: agent.FrameDone})
}

// TruncateFrom serializes journal truncation with active turns and replaces session history.
func (s *Service) TruncateFrom(tabID, path, msgID string) (string, error) {
	var text string
	err := s.withIdle(tabID, func(old *agent.Session) (*agent.Session, error) {
		var remaining []agent.Message
		var err error
		text, remaining, err = TruncateJournalFrom(path, msgID)
		if err != nil {
			return nil, err
		}
		return ReplaceHistory(old, remaining), nil
	})
	return text, err
}
