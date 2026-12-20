package tangma

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tools"
	"time"
)

// Session owns the native agent and all per-turn state.
type Session struct {
	Coordinator
	configMu                sync.RWMutex
	healthMu                sync.RWMutex
	agent                   *agent.Session
	systemPrompt            string
	path, root, companion, chat string
	memory                  *memory.Session
	defaultPermission       indexdb.PermissionMode
	permissionMode          string
	providerID, model       string
	reasoningEffort         string
	reasoningEffortSet      bool
	cacheKey                string
	startDeps               StartDeps
	resourceProject         string
	companionName               string
	toolNames               []string
	disabledSkills          []string
	skillsDirty             bool
	skillsRefreshWaiter     chan struct{}
	recalledTopics          []string
	lastDynamicTokens       int
	lastFlushCount          int
	lastCompactedAt         time.Time
	lastBreakdown           agent.ContextBreakdown
	hasLastBreakdown        bool
	usageMu                 sync.Mutex
	pendingUsage            *agent.Usage
	pendingCtxUsed          int
	pendingCtxWindow        int
	widgetsMu               sync.Mutex
	pendingWidgets          []events.WidgetRef
}

func (sess *Session) setPendingRoundUsage(u *agent.Usage) {
	if sess == nil || u == nil {
		return
	}
	sess.usageMu.Lock()
	if sess.pendingUsage == nil {
		copyU := *u
		sess.pendingUsage = &copyU
	} else {
		sess.pendingUsage.UnreportedInput += u.UnreportedInput
		sess.pendingUsage.InputTokens += u.InputTokens
		sess.pendingUsage.OutputTokens += u.OutputTokens
		sess.pendingUsage.CacheReadTokens += u.CacheReadTokens
		sess.pendingUsage.CacheWriteTokens += u.CacheWriteTokens
	}
	sess.usageMu.Unlock()
}

func (sess *Session) setPendingContext(used, window int) {
	if sess == nil {
		return
	}
	sess.usageMu.Lock()
	if used > 0 {
		sess.pendingCtxUsed = used
	}
	if window > 0 {
		sess.pendingCtxWindow = window
	}
	sess.usageMu.Unlock()
}

func (sess *Session) clearPendingRoundUsage() {
	if sess == nil {
		return
	}
	sess.usageMu.Lock()
	sess.pendingUsage = nil
	sess.usageMu.Unlock()
}

func (sess *Session) addPendingWidget(ref events.WidgetRef) {
	if sess == nil {
		return
	}
	sess.widgetsMu.Lock()
	sess.pendingWidgets = append(sess.pendingWidgets, ref)
	sess.widgetsMu.Unlock()
}

func (sess *Session) takePendingWidgets() []events.WidgetRef {
	if sess == nil {
		return nil
	}
	sess.widgetsMu.Lock()
	out := sess.pendingWidgets
	sess.pendingWidgets = nil
	sess.widgetsMu.Unlock()
	return out
}

func (sess *Session) clearPendingWidgets() {
	if sess == nil {
		return
	}
	sess.widgetsMu.Lock()
	sess.pendingWidgets = nil
	sess.widgetsMu.Unlock()
}

func (sess *Session) buildJournalRecord(m agent.Message) sessionlog.Record {
	rec := sessionlog.Record{Message: m}
	if sess == nil {
		return rec
	}
	if m.Role == "tool" || m.Role == "assistant" {
		if widgets := sess.takePendingWidgets(); len(widgets) > 0 {
			rec.Widgets = widgets
		}
	}
	if m.Role != "assistant" {
		return rec
	}
	sess.usageMu.Lock()
	u := sess.pendingUsage
	sess.pendingUsage = nil
	ctxUsed, ctxWindow := sess.pendingCtxUsed, sess.pendingCtxWindow
	sess.usageMu.Unlock()
	if u != nil {
		in := max(0, u.InputTokens)
		out := max(0, u.OutputTokens)
		cr := max(0, u.CacheReadTokens)
		cw := max(0, u.CacheWriteTokens)
		rec.InputTokens = in + cr + cw
		rec.OutputTokens = out
		rec.Usage = &sessionlog.UsageDetail{
			UnreportedInput: &u.UnreportedInput,
			CacheRead:       cr,
			CacheWrite:      cw,
			ContextUsed:     ctxUsed,
			ContextWindow:   ctxWindow,
		}
	}
	return rec
}

// SessionContextHealth is a read-only snapshot of a session's context layers and memory activity.
type SessionContextHealth struct {
	TabID           string                 `json:"tabId"`
	CompanionSlug       string                 `json:"companionSlug"`
	Active          bool                   `json:"active"`
	Busy            bool                   `json:"busy"`
	Breakdown       agent.ContextBreakdown `json:"breakdown"`
	RecalledTopics  []string               `json:"recalledTopics,omitempty"`
	LastFlushCount  int                    `json:"lastFlushCount,omitempty"`
	LastCompactedAt time.Time              `json:"lastCompactedAt,omitempty"`
}

func (s *Service) Register(tabID string, started StartedSession) error {
	if tabID == "" || started.Agent == nil {
		return errors.New("invalid native session")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = make(map[string]*Session)
	}
	if s.sessions[tabID] != nil {
		return errors.New("native session already exists")
	}
	cacheKey := started.CacheKey
	if cacheKey == "" {
		cacheKey = sessionCacheKey(tabID, started.path)
	}
	if tp, ok := started.Agent.Provider.(*Provider); ok {
		if tp.CacheKey == "" {
			tp.CacheKey = cacheKey
		} else if cacheKey == "" {
			cacheKey = tp.CacheKey
		}
	}
	sess := &Session{
		agent: started.Agent, systemPrompt: started.Prompt, providerID: started.ProviderID, model: started.Model,
		reasoningEffort: started.reasoningEffort, reasoningEffortSet: started.reasoningEffortSet,
		path: started.path, root: started.root, companion: started.companion, chat: started.chat, memory: started.memory,
		defaultPermission: started.permission, cacheKey: cacheKey,
		startDeps: started.startDeps, resourceProject: started.resourceProject, companionName: started.companionName,
		toolNames: append([]string(nil), started.toolNames...), disabledSkills: append([]string(nil), started.disabledSkills...),
	}
	if sess.memory != nil {
		s.attachSessionMemory(sess, sess.agent)
	} else if sess.path != "" && sess.agent.Append != nil {
		sess.agent.Append = func(m agent.Message) error {
			return sessionlog.AppendRecord(sess.path, sess.buildJournalRecord(m))
		}
	}
	s.sessions[tabID] = sess
	s.invalidateColdHealth(tabID)
	return nil
}

func (s *Service) invalidateColdHealth(tabID string) {
	s.coldMu.Lock()
	if s.coldHealth != nil {
		delete(s.coldHealth, tabID)
	}
	s.coldMu.Unlock()
}

func (s *Service) attachSessionMemory(sess *Session, a *agent.Session) {
	if sess == nil || sess.memory == nil || a == nil {
		return
	}
	s.attachMemoryWithRecord(a, sess.memory,
		func(flushed int) {
			sess.healthMu.Lock()
			sess.lastFlushCount = flushed
			sess.healthMu.Unlock()
		},
		func() {
			sess.healthMu.Lock()
			sess.lastCompactedAt = time.Now().UTC()
			sess.healthMu.Unlock()
		},
		sess.buildJournalRecord,
	)
}

func (s *Service) session(tabID string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[tabID]
	if session == nil {
		return nil, errors.New("unknown engine session")
	}
	return session, nil
}
func (s *Service) Send(tabID, text string, images []string, deps Deps) error {
	return s.SendMessage(tabID, agent.Message{Content: text, Images: images}, deps)
}
func (s *Service) SendMessage(tabID string, input agent.Message, deps Deps) error {
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	input.Images = append([]string(nil), input.Images...)
	input.Attachments = append([]agent.Attachment(nil), input.Attachments...)
	input.Mentions = append([]string(nil), input.Mentions...)
	for _, mention := range input.Mentions {
		if strings.TrimSpace(mention) == "" {
			return errors.New("empty mention")
		}
	}
	session.mu.Lock()
	if session.skillsDirty && !session.running && !session.stopping && !session.compacting {
		s.applySkillRefreshLocked(session, deps.Start)
	}
	session.mu.Unlock()
	return s.send(context.Background(), session, tabID, input, deps, true)
}
func (s *Service) Inject(tabID, text string, images []string) error {
	return s.Steer(tabID, events.SteerInject, text, images)
}
func (s *Service) Cancel(tabID string) error {
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	return s.cancel(session)
}
func (s *Service) Stop(tabID, source string) <-chan struct{} {
	session, err := s.session(tabID)
	if err != nil {
		return nil
	}
	return s.stop(session, source)
}
func (s *Service) Close(tabID string) error {
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	err = s.close(session)
	s.mu.Lock()
	if s.sessions[tabID] == session {
		delete(s.sessions, tabID)
	}
	s.mu.Unlock()
	return err
}
func (s *Service) SessionModel(tabID string) (string, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[tabID]
	if session == nil {
		return "", "", false
	}
	return session.providerID, session.model, true
}
func (s *Service) HasSession(tabID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[tabID] != nil
}

// AppendADEAction appends a standalone human ADE card action record to the
// append-only sessionlog journal for tabID so subsequent Bot turns can observe
// user approvals, cancellations, or prompts performed directly on ADE cards.
func (s *Service) AppendADEAction(tabID string, rec events.ADEActionRecord) error {
	tabID = strings.TrimSpace(tabID)
	if tabID == "" {
		return errors.New("tab id required")
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	if rec.At == 0 {
		rec.At = time.Now().UTC().UnixMilli()
	}
	var path string
	s.mu.Lock()
	if sess := s.sessions[tabID]; sess != nil && sess.path != "" {
		path = sess.path
	}
	stateDir := s.Deps.StateDir
	if stateDir == "" {
		stateDir = s.Deps.Start.StateDir
	}
	s.mu.Unlock()
	if path == "" {
		if stateDir == "" {
			return errors.New("state directory unavailable")
		}
		var err error
		path, err = SessionPath(stateDir, tabID)
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	cp := rec
	ts, _ := json.Marshal(rec.At)
	return sessionlog.AppendRecord(path, sessionlog.Record{
		ADEAction: &cp,
		Timestamp: ts,
	})
}
func (s *Service) Tabs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	tabs := make([]string, 0, len(s.sessions))
	for tabID := range s.sessions {
		tabs = append(tabs, tabID)
	}
	return tabs
}
func (s *Service) Busy(tabID string) bool {
	session, err := s.session(tabID)
	if err != nil {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.running || session.stopping || session.compacting
}
func (s *Service) SetPermissionMode(tabID, mode string) error {
	if mode == "default" {
		mode = string(indexdb.Ask)
	}
	permission := indexdb.PermissionMode(mode)
	switch permission {
	case indexdb.Ask, indexdb.AcceptEdits, indexdb.BypassPermissions:
	default:
		return errors.New("unknown permission mode")
	}
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	if s.Deps.Index != nil && session.companion != "" {
		s.grantMu.Lock()
		defer s.grantMu.Unlock()
		grant, err := s.loadGrant(session.companion, session.defaultPermission)
		if err != nil {
			return err
		}
		grant.Mode = permission
		return s.Deps.Index.UpsertGrant(context.Background(), session.companion, grant)
	}
	session.configMu.Lock()
	session.permissionMode = mode
	session.configMu.Unlock()
	return nil
}
func (s *Service) FileSnapshots(tabID string) ([]tools.FileSnapshot, error) {
	session, err := s.session(tabID)
	if err != nil {
		return nil, err
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.agent.Tools == nil {
		return nil, errors.New("native write tool unavailable")
	}
	tool, ok := session.agent.Tools.Get("write")
	if !ok {
		return nil, errors.New("native write tool unavailable")
	}
	source, ok := tool.(tools.FileSnapshotSource)
	if !ok {
		return nil, errors.New("native file snapshots unavailable")
	}
	return source.FileSnapshots(), nil
}

// WithIdle serializes journal and model changes against a turn.
func (s *Service) withIdle(tabID string, fn func(*agent.Session) (*agent.Session, error)) error {
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.running || session.stopping || session.compacting {
		return errors.New("engine session busy")
	}
	next, err := fn(session.agent)
	if err == nil && next != nil {
		if session.memory != nil {
			s.attachSessionMemory(session, next)
			s.searchError(session.memory.RefreshJournalIndex(context.Background()))
		}
		session.agent = next
	}
	return err
}

func computeSessionBreakdown(a *agent.Session, sysPrompt string) agent.ContextBreakdown {
	if a == nil {
		return agent.ContextBreakdown{}
	}
	bd := a.ContextBreakdown()
	// tangma passes the base system prompt via Provider.SystemPrompt rather than
	// agent.Session.StaticContext; include it in SystemTokens and TotalTokens so
	// L1 system/persona usage is reported accurately.
	if a.StaticContext == "" && strings.TrimSpace(sysPrompt) != "" {
		sysTok := agent.EstimateContext([]agent.Message{{Role: "system", Content: sysPrompt}}, bd.Window).Tokens
		bd.SystemTokens += sysTok
		bd.TotalTokens += sysTok
	}
	return bd
}

// ContextHealth returns a read-only breakdown of context layers, compaction state,
// and recent memory recall/flush activity for the given tab session.
// When the session is cold/restored (not yet registered in memory), it hydrates a
// cached read-only estimate from persisted journal and memory files.
func (s *Service) ContextHealth(tabID string) SessionContextHealth {
	session, err := s.session(tabID)
	if err != nil {
		return s.coldContextHealth(tabID)
	}
	session.mu.Lock()
	busy := session.running || session.stopping || session.compacting
	companion := session.companion
	var bd agent.ContextBreakdown
	computed := false
	if !busy && session.agent != nil {
		bd = computeSessionBreakdown(session.agent, session.systemPrompt)
		computed = true
		session.healthMu.Lock()
		if bd.DynamicTokens == 0 && session.lastDynamicTokens > 0 {
			bd.DynamicTokens = session.lastDynamicTokens
			bd.TotalTokens += session.lastDynamicTokens
		}
		session.lastBreakdown = bd
		session.hasLastBreakdown = true
		session.healthMu.Unlock()
	}
	session.mu.Unlock()

	session.healthMu.RLock()
	recalled := append([]string(nil), session.recalledTopics...)
	flushed := session.lastFlushCount
	compactedAt := session.lastCompactedAt
	if !computed && session.hasLastBreakdown {
		bd = session.lastBreakdown
	}
	session.healthMu.RUnlock()

	return SessionContextHealth{
		TabID:           tabID,
		CompanionSlug:       companion,
		Active:          true,
		Busy:            busy,
		Breakdown:       bd,
		RecalledTopics:  recalled,
		LastFlushCount:  flushed,
		LastCompactedAt: compactedAt,
	}
}

func (s *Service) coldContextHealth(tabID string) SessionContextHealth {
	if tabID == "" {
		return SessionContextHealth{}
	}
	now := time.Now()
	s.coldMu.Lock()
	if entry, ok := s.coldHealth[tabID]; ok && now.Sub(entry.fetchedAt) < 1500*time.Millisecond {
		s.coldMu.Unlock()
		return entry.health
	}
	s.coldMu.Unlock()

	health := SessionContextHealth{TabID: tabID}
	companion, chat, err := companionChat(tabID)
	if err != nil {
		return health
	}
	health.CompanionSlug = companion

	var messages []agent.Message
	var frozen string
	var sysPrompt string
	window := agent.DefaultContextWindow
	threshold := 80

	if companion != "" && s.Deps.Memory != nil {
		if owner, err := s.Deps.Memory.StartSession(companion, memory.SessionKindCompanion, chat+".jsonl"); err == nil {
			frozen = buildFrozenMemory(owner)
			if loaded, loadErr := LoadSession(owner.LogPath()); loadErr == nil {
				messages = loaded
			}
			if spec, specErr := LoadCompanionSpec(companion, owner.FrozenSnapshot().Persona); specErr == nil {
				if s.Deps.LoadContextSettings != nil {
					if cfg, cfgErr := s.Deps.LoadContextSettings(spec.ProviderID, spec.Model); cfgErr == nil {
						if cfg.ContextWindow > 0 {
							window = cfg.ContextWindow
						}
						if enabled, ok := cfg.Values["autoCompactEnabled"].(bool); ok && !enabled {
							threshold = 0
						} else if th, ok := cfg.Values["autoCompactThreshold"].(float64); ok && (th == 60 || th == 80 || th == 90) {
							threshold = int(th)
						}
					}
				}
			}
		}
	} else if s.Deps.StateDir != "" {
		if path, pathErr := SessionPath(s.Deps.StateDir, tabID); pathErr == nil {
			if loaded, loadErr := LoadSession(path); loadErr == nil {
				messages = loaded
			}
		}
	}

	if s.Deps.Start.GlobalInstructions != nil {
		if gi, giErr := s.Deps.Start.GlobalInstructions(); giErr == nil {
			sysPrompt = gi
		}
	}

	if len(messages) > 0 || frozen != "" || sysPrompt != "" {
		tmp := &agent.Session{
			Messages:             messages,
			StaticContext:        sysPrompt,
			FrozenMemory:         frozen,
			ContextWindow:        window,
			AutoCompactThreshold: threshold,
		}
		health.Breakdown = tmp.ContextBreakdown()
	}

	s.coldMu.Lock()
	if s.coldHealth == nil {
		s.coldHealth = make(map[string]coldHealthEntry)
	}
	s.coldHealth[tabID] = coldHealthEntry{health: health, fetchedAt: now}
	s.coldMu.Unlock()
	return health
}

// RefreshSessionSkills reloads the latest Companion persona disabled_skills and
// skill directory contents for a session and updates its system prompt in place.
// If a turn or compaction is currently in flight, it marks the session dirty and
// schedules an automatic refresh as soon as the turn finishes (and before the
// next turn starts) so toggles are never silently dropped.
func (s *Service) RefreshSessionSkills(tabID string) error {
	s.invalidateColdHealth(tabID)
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.running || session.stopping || session.compacting {
		s.scheduleSkillRefreshLocked(tabID, session)
		return nil
	}
	session.skillsRefreshWaiter = nil
	s.applySkillRefreshLocked(session, session.startDeps)
	return nil
}

func (s *Service) scheduleSkillRefreshLocked(tabID string, session *Session) {
	session.skillsDirty = true
	done := session.done
	if done == nil || session.skillsRefreshWaiter == done {
		return
	}
	session.skillsRefreshWaiter = done
	go func(wait <-chan struct{}) {
		<-wait
		s.flushPendingSkillRefresh(tabID)
	}(done)
}

func (s *Service) flushPendingSkillRefresh(tabID string) {
	s.invalidateColdHealth(tabID)
	session, err := s.session(tabID)
	if err != nil {
		return
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.skillsDirty {
		session.skillsRefreshWaiter = nil
		return
	}
	if session.running || session.stopping || session.compacting {
		if session.done != nil && session.skillsRefreshWaiter != session.done {
			done := session.done
			session.skillsRefreshWaiter = done
			go func(wait <-chan struct{}) {
				<-wait
				s.flushPendingSkillRefresh(tabID)
			}(done)
		}
		return
	}
	session.skillsRefreshWaiter = nil
	s.applySkillRefreshLocked(session, session.startDeps)
}

func (s *Service) applySkillRefreshLocked(session *Session, deps StartDeps) {
	if session == nil || session.agent == nil {
		return
	}
	if deps.CompanionResources == nil && deps.Resources == nil {
		deps = session.startDeps
	}
	if deps.CompanionResources == nil && deps.Resources == nil {
		deps = s.Deps.Start
	}
	if prompt, ok := s.rebuildSessionPrompt(session, deps); ok {
		session.configMu.Lock()
		session.systemPrompt = prompt
		if p, isP := session.agent.Provider.(*Provider); isP {
			p.SystemPrompt = prompt
		}
		session.configMu.Unlock()
		session.skillsDirty = false
		return
	}
	session.configMu.RLock()
	companion := session.companion
	session.configMu.RUnlock()
	if (companion != "" && deps.CompanionResources == nil) || (companion == "" && deps.Resources == nil) {
		session.skillsDirty = false
	}
}

func (s *Service) rebuildSessionPrompt(session *Session, deps StartDeps) (string, bool) {
	if session == nil || session.agent == nil {
		return "", false
	}
	session.configMu.RLock()
	startDeps := session.startDeps
	companion := session.companion
	companionName := session.companionName
	disabledSkills := append([]string(nil), session.disabledSkills...)
	sessionPath := session.path
	resourceProject := session.resourceProject
	root := session.root
	toolNames := append([]string(nil), session.toolNames...)
	session.configMu.RUnlock()

	if deps.CompanionResources == nil && deps.Resources == nil {
		deps = startDeps
	}
	if deps.CompanionResources == nil && deps.Resources == nil {
		deps = s.Deps.Start
	}
	if companion != "" {
		if deps.ComposeCompanionPrompt == nil || deps.CompanionResources == nil {
			return "", false
		}
		personaPath := ""
		if sessionPath != "" {
			personaPath = filepath.Join(filepath.Dir(filepath.Dir(sessionPath)), "persona.md")
		} else if s.Deps.StateDir != "" {
			personaPath = filepath.Join(s.Deps.StateDir, "companions", companion, "persona.md")
		}
		if personaPath != "" {
			if liveSpec, ok := readCompanionSpecFromDisk(companion, personaPath); ok {
				if strings.TrimSpace(liveSpec.Name) != "" {
					companionName = liveSpec.Name
				}
				disabledSkills = liveSpec.DisabledSkills
				session.configMu.Lock()
				session.companionName = companionName
				session.disabledSkills = append([]string(nil), disabledSkills...)
				session.configMu.Unlock()
			}
		}
		res, err := deps.CompanionResources(resourceProject, companion, disabledSkills)
		if err != nil {
			return "", false
		}
		var projInst, globalInst string
		if deps.ProjectInstructions != nil {
			if p, err := deps.ProjectInstructions(root); err == nil {
				projInst = p
			}
		}
		if deps.GlobalInstructions != nil {
			if g, err := deps.GlobalInstructions(); err == nil {
				globalInst = g
			}
		}
		if session.agent.Tools != nil {
			specs := session.agent.ActiveToolSpecs()
			toolNames = make([]string, 0, len(specs))
			for _, sp := range specs {
				toolNames = append(toolNames, sp.Name)
			}
			session.configMu.Lock()
			session.toolNames = append([]string(nil), toolNames...)
			session.configMu.Unlock()
		}
		return deps.ComposeCompanionPrompt(companionName, companion, globalInst, projInst, toolNames, res), true
	}
	if deps.ComposePrompt == nil || deps.Resources == nil {
		return "", false
	}
	res, err := deps.Resources(resourceProject)
	if err != nil {
		return "", false
	}
	var projInst, globalInst string
	if deps.ProjectInstructions != nil {
		if p, err := deps.ProjectInstructions(root); err == nil {
			projInst = p
		}
	}
	if deps.GlobalInstructions != nil {
		if g, err := deps.GlobalInstructions(); err == nil {
			globalInst = g
		}
	}
	if session.agent.Tools != nil {
		specs := session.agent.ActiveToolSpecs()
		toolNames = make([]string, 0, len(specs))
		for _, sp := range specs {
			toolNames = append(toolNames, sp.Name)
		}
		session.configMu.Lock()
		session.toolNames = append([]string(nil), toolNames...)
		session.configMu.Unlock()
	}
	return deps.ComposePrompt(globalInst, projInst, toolNames, res), true
}

// RefreshSessionMemory reloads the L1 frozen snapshot (persona, USER.md, MEMORY.md,
// and topic index) for an idle session after manual edits in the drawer.
func (s *Service) RefreshSessionMemory(tabID string) error {
	s.invalidateColdHealth(tabID)
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.running || session.stopping || session.compacting {
		return errors.New("engine session busy")
	}
	return refreshMemory(session.agent, session.memory)
}
func (s *Service) SetModel(tabID, providerID, model string, provider *Provider, contextWindow int) error {
	if provider == nil {
		return errors.New("provider required")
	}
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.running || session.stopping || session.compacting {
		return errors.New("engine session busy")
	}
	if session.skillsDirty {
		s.applySkillRefreshLocked(session, s.Deps.Start)
	}
	provider.SystemPrompt = session.systemPrompt
	if s.Deps.Start.ImageSupport != nil {
		provider.ImageSupport = func() bool { return s.Deps.Start.ImageSupport(providerID, model) }
	}
	if visionAvail := resolveVisionChecker(session, s.Deps, s); visionAvail != nil {
		provider.VisionInspectAvailable = visionAvail
	}
	if provider.CacheKey == "" {
		if prev, ok := session.agent.Provider.(*Provider); ok && prev.CacheKey != "" {
			provider.CacheKey = prev.CacheKey
		} else {
			provider.CacheKey = session.cacheKey
		}
	}
	session.agent.Provider = provider
	session.agent.MaxOutput = provider.MaxOutput
	if contextWindow <= 0 {
		contextWindow = agent.DefaultContextWindow
	}
	session.agent.ContextWindow = contextWindow
	session.providerID, session.model = providerID, model
	// Recompute active tool exposure (e.g. inspect_image gating) and refresh the
	// system prompt immediately so model switches leave zero stale tool hints.
	if prompt, ok := s.rebuildSessionPrompt(session, s.Deps.Start); ok {
		session.configMu.Lock()
		session.systemPrompt = prompt
		provider.SystemPrompt = prompt
		session.configMu.Unlock()
	} else if session.agent.Tools != nil {
		specs := session.agent.ActiveToolSpecs()
		names := make([]string, 0, len(specs))
		for _, sp := range specs {
			names = append(names, sp.Name)
		}
		session.configMu.Lock()
		session.toolNames = names
		session.configMu.Unlock()
	}
	return nil
}
func (s *Service) ConfigureTurn(tabID string, deps Deps) error {
	session, err := s.session(tabID)
	if err != nil {
		return err
	}
	session.mu.Lock()
	session.skillsDirty = false
	session.mu.Unlock()
	var setReasoning func(string)
	providerKind := ""
	var prov *Provider
	if p, ok := session.agent.Provider.(*Provider); ok {
		prov = p
		providerKind = p.Kind
		setReasoning = func(effort string) { p.ReasoningEffort = effort }
		if deps.Start.OutputLimit != nil {
			if limit := deps.Start.OutputLimit(session.providerID, session.model); limit > 0 {
				p.MaxOutput = limit
			}
		}
		if p.MaxOutput > 0 {
			session.agent.MaxOutput = p.MaxOutput
		} else if session.agent.MaxOutput > 0 {
			p.MaxOutput = session.agent.MaxOutput
		}
	}
	if prompt, ok := s.rebuildSessionPrompt(session, deps.Start); ok {
		session.configMu.Lock()
		session.systemPrompt = prompt
		if prov != nil {
			prov.SystemPrompt = prompt
		}
		session.configMu.Unlock()
	}
	return s.configureContextForSession(session.agent, session.companion, session.reasoningEffort, session.reasoningEffortSet, providerKind, session.providerID, session.model, setReasoning, deps)
}
func (s *Service) SetPrompt(tabID, prompt string) {
	session, err := s.session(tabID)
	if err != nil {
		return
	}
	if provider, ok := session.agent.Provider.(*Provider); ok {
		provider.SystemPrompt = prompt
	}
}
func (s *Service) CompactSession(ctx context.Context, tabID string, emit func(agent.Frame) error) error {
	s.invalidateColdHealth(tabID)
	session, err := s.session(tabID)
	if err != nil {
		return s.compactColdCompanionSession(ctx, tabID, emit)
	}
	session.mu.Lock()
	if session.running || session.stopping || session.compacting {
		session.mu.Unlock()
		return errors.New("engine session busy")
	}
	session.compacting = true
	a := session.agent
	mem := session.memory
	sysPrompt := session.systemPrompt
	if a != nil {
		session.healthMu.RLock()
		hasCached := session.hasLastBreakdown
		session.healthMu.RUnlock()
		if !hasCached {
			bd := computeSessionBreakdown(a, sysPrompt)
			session.healthMu.Lock()
			session.lastBreakdown = bd
			session.hasLastBreakdown = true
			session.healthMu.Unlock()
		}
	}
	session.mu.Unlock()
	defer func() {
		if a != nil {
			bd := computeSessionBreakdown(a, sysPrompt)
			session.healthMu.Lock()
			session.lastBreakdown = bd
			session.hasLastBreakdown = true
			session.healthMu.Unlock()
		}
		session.mu.Lock()
		session.compacting = false
		session.mu.Unlock()
	}()
	return s.compactNow(ctx, a, mem, emit)
}

func (s *Service) compactColdCompanionSession(ctx context.Context, tabID string, emit func(agent.Frame) error) error {
	companion, chat, err := companionChat(tabID)
	if err != nil || companion == "" || s.Deps.Memory == nil {
		return errors.New("unknown engine session")
	}
	// If provider dependencies are configured, start an ephemeral session so LLM
	// summarization and durable memory distillation both run cleanly.
	if s.Deps.Start.Provider != nil && s.Deps.Start.SettingsAvailable {
		if started, startErr := s.Start(tabID, "", "", ""); startErr == nil && started.Agent != nil {
			defer s.invalidateColdHealth(tabID)
			return s.compactNow(ctx, started.Agent, started.memory, emit)
		}
	}
	owner, err := s.Deps.Memory.StartSession(companion, memory.SessionKindCompanion, chat+".jsonl")
	if err != nil {
		return err
	}
	messages, err := LoadSession(owner.LogPath())
	if err != nil {
		return err
	}
	tmp := &agent.Session{
		Messages:      messages,
		ContextWindow: agent.DefaultContextWindow,
	}
	s.attachMemory(tmp, owner, nil, nil)
	defer s.invalidateColdHealth(tabID)
	return s.compactNow(ctx, tmp, owner, emit)
}

func (s *Service) DeleteSessionMessage(tabID, path, content string) ([]string, error) {
	var ids []string
	err := s.withIdle(tabID, func(old *agent.Session) (*agent.Session, error) {
		var messages []agent.Message
		var err error
		ids, messages, err = DeleteMessage(path, content)
		if err != nil {
			return nil, err
		}
		return ReplaceHistory(old, messages), nil
	})
	return ids, err
}
func (s *Service) ClearSession(tabID, path string) error {
	return s.withIdle(tabID, func(old *agent.Session) (*agent.Session, error) {
		if err := ClearJournal(path, true); err != nil {
			return nil, err
		}
		return ReplaceHistory(old, nil), nil
	})
}
func (s *Service) ForkAtReply(tabID, dir, path, target string, replyIndex int, content string) error {
	return s.withIdle(tabID, func(old *agent.Session) (*agent.Session, error) {
		return nil, ForkSessionAtReply(dir, path, target, replyIndex, content)
	})
}
func (s *Service) Stopping(tabID string) bool {
	session, err := s.session(tabID)
	if err != nil {
		return true
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.stopping
}
