package acphost

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tangbao/internal/events"
)

func (s *Service) Start(projectPath, engineID, providerID, model string, frames func(events.Event) error) (string, error) {
	return s.start(projectPath, engineID, providerID, model, "", "", s.channelSink(frames))
}

// StartSession starts (or reuses) the ACP engine belonging to a workspace tab.
func (s *Service) StartSession(tabID, projectID, engineID, model string) (string, error) {
	return s.StartSessionWithProvider(tabID, projectID, engineID, "", model)
}

func (s *Service) StartSessionWithProvider(tabID, projectID, engineID, providerID, model string) (string, error) {
	return s.startTabSession(tabID, projectID, engineID, providerID, model, "", SessionStartOptions{})
}

func (s *Service) StartSessionWithOptions(tabID, projectID, engineID, providerID, model string, opts SessionStartOptions) (string, error) {
	return s.startTabSession(tabID, projectID, engineID, providerID, model, strings.TrimSpace(opts.ResumeSessionID), opts)
}

func (s *Service) ResumeTab(tabID, projectID, engineID, providerID, model, sessionID string) (string, error) {
	return s.ResumeTabWithOptions(tabID, projectID, engineID, providerID, model, sessionID, SessionStartOptions{})
}

func (s *Service) ResumeTabWithOptions(tabID, projectID, engineID, providerID, model, sessionID string, opts SessionStartOptions) (string, error) {
	if sessionID == "" {
		return "", errors.New("该引擎不支持恢复会话")
	}
	return s.startTabSession(tabID, projectID, engineID, providerID, model, sessionID, opts)
}

// Resume relaunches an ACP agent and asks it to restore a previous session.
func (s *Service) Resume(projectID, engineID, providerID, model, sessionID string, frames func(events.Event) error) (string, error) {
	if sessionID == "" {
		return "", errors.New("session id required")
	}
	return s.start(projectID, engineID, providerID, model, sessionID, "", s.channelSink(frames))
}

func (s *Service) startTabSession(tabID, projectID, engineID, providerID, model, resumeID string, opts SessionStartOptions) (string, error) {
	if tabID == "" {
		return "", errors.New("tab id required")
	}
	for {
		s.mu.Lock()
		if s.closing {
			reason := s.closeReasonLocked()
			s.mu.Unlock()
			return "", reason
		}
		if s.stoppingEngines[engineID] {
			s.mu.Unlock()
			return "", errors.New("engine is stopping")
		}
		if s.tabs == nil {
			s.sessionRegistry().initializeTabs(s)
		}
		if tab := s.tabs[tabID]; tab != nil {
			ready := tab.ready
			s.mu.Unlock()
			<-ready
			s.mu.Lock()
			closing := s.closing
			var reason error
			if closing {
				reason = s.closeReasonLocked()
			}
			stopping, id, err := tab.stopping, tab.id, tab.err
			s.mu.Unlock()
			if closing {
				return "", reason
			}
			if stopping {
				<-tab.stopped
				continue
			}
			return id, err
		}
		s.tabSequence++
		tab := &acpTab{
			ready: make(chan struct{}), stopped: make(chan struct{}),
			key: fmt.Sprintf("\x00tab:%d", s.tabSequence), engineID: engineID,
			taskID: opts.TaskID, role: opts.Role, readOnly: opts.ReadOnly,
		}
		s.sessionRegistry().registerTab(tabID, tab)
		s.mu.Unlock()

		startupSink := func(frame events.Event) error {
			if frame.Seq == 0 {
				lock := s.frameLock(tabID)
				lock.Lock()
				defer lock.Unlock()
				s.mu.Lock()
				if s.tabs[tabID] == tab {
					frame = s.publishTaskEventLocked(tabID, frame)
				}
				s.mu.Unlock()
			}
			if sink := s.channelSink(nil); sink != nil {
				return sink(frame)
			}
			return nil
		}
		id, err := s.startDispatch(projectID, engineID, providerID, model, resumeID, opts.ReplayHistory, tab.key, startupSink)
		s.mu.Lock()
		tab.id, tab.err = id, err
		session := s.sessions[tab.key]
		if session != nil {
			session.emitter.SetSink(nil)
			// session/load restores the prefix previously sent to that agent.
			// If load fell back to a new session, seed its first prompt again.
			if resumeID == "" || id != resumeID {
				session.historyPrefix = opts.HistoryPrefix
			}
			session.engineID = engineID
			session.taskID = opts.TaskID
			session.role = opts.Role
			session.readOnly = opts.ReadOnly
		}
		if err != nil && !tab.stopping {
			if s.tabs[tabID] == tab {
				delete(s.snapshots, tabID)
			}
			s.sessionRegistry().unregisterTab(tabID)
		}
		if err != nil && s.tabs[tabID] == tab {
			delete(s.snapshots, tabID)
		}
		close(tab.ready)
		stopping := tab.stopping
		closing := s.closing
		reason := s.closeReason
		if err != nil && (stopping || closing) && session == nil {
			s.sessionRegistry().unregisterTabs(tab)
			select {
			case <-tab.stopped:
			default:
				close(tab.stopped)
			}
		}
		s.mu.Unlock()
		if err == nil && !stopping && !closing {
			s.CommitSnapshot(tabID, tab.key, func(snapshot *events.TaskSnapshot) {
				snapshot.TaskID = opts.TaskID
				snapshot.Role = opts.Role
				snapshot.ReadOnly = opts.ReadOnly
				snapshot.Status = "idle"
				snapshot.StopReason = ""
				snapshot.Termination = ""
				snapshot.Interrupted = false
				snapshot.UnknownTools = nil
				snapshot.PendingApproval = nil
			})
		}
		if (stopping || closing) && err == nil {
			if session != nil {
				_ = s.stopACPSession(session, tab)
			}
			if closing {
				s.closeRemainingACPPools()
				if reason != nil {
					return "", reason
				}
				return "", ErrServiceClosed
			}
			return "", errors.New("engine session stopped during startup")
		}
		if closing && err != nil {
			s.closeRemainingACPPools()
			if reason != nil {
				return "", reason
			}
			return "", ErrServiceClosed
		}
		return id, err
	}
}

func (s *Service) startDispatch(projectPath, engineID, providerID, model, resumeID string, replayHistory bool, key string, frames func(events.Event) error) (string, error) {
	secret := ""
	fail := func(err error) (string, error) {
		message := err.Error()
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
		s.emitFrame(events.Runtime(events.Notice{Text: message, ErrorCode: events.ErrorCodeProviderError}), frames)
		return "", errors.New(message)
	}
	cwd, err := s.resolveProjectPath(projectPath)
	if err != nil {
		return fail(err)
	}
	s.mu.Lock()
	if s.stoppingEngines[engineID] {
		s.mu.Unlock()
		return fail(errors.New("engine is stopping"))
	}
	if s.engineStarts == nil {
		s.engineStarts = make(map[string]*sync.WaitGroup)
	}
	starts := s.engineStarts[engineID]
	if starts == nil {
		starts = &sync.WaitGroup{}
		s.engineStarts[engineID] = starts
	}
	starts.Add(1)
	s.mu.Unlock()
	defer starts.Done()
	entry, found := s.resolveEngineForStart(engineID)
	if !found || !entry.Available {
		return fail(fmt.Errorf("engine %q unavailable", engineID))
	}
	if entry.Kind != "acp" {
		return fail(fmt.Errorf("engine %q does not support ACP", engineID))
	}
	return s.startACP(entry, cwd, projectPath, engineID, providerID, model, resumeID, replayHistory, key, secret, frames, fail)
}

func (s *Service) resolveProjectPath(project string) (string, error) {
	if s.deps.ResolveProjectPath != nil {
		return s.deps.ResolveProjectPath(project)
	}
	if project == "" {
		return "", errors.New("project path required")
	}
	return filepath.Abs(project)
}

func (s *Service) start(projectPath, engineID, providerID, model, resumeID, key string, frames func(events.Event) error) (string, error) {
	if err := s.admissionErr(); err != nil {
		return "", err
	}
	stage := s.newStartupStage(frames)
	defer s.cleanupStartupStage(stage)
	id, err := s.startDispatch(projectPath, engineID, providerID, model, resumeID, false, key, stage.sink)
	if err != nil {
		stage.fail()
		if s.isClosing() {
			s.closeRemainingACPPools()
			return "", s.admissionErr()
		}
		return id, err
	}
	stopKey := key
	if stopKey == "" {
		stopKey = id
	}
	if s.isClosing() {
		stage.fail()
		if stopKey != "" {
			_ = s.Stop(stopKey)
		}
		s.closeRemainingACPPools()
		return "", s.admissionErr()
	}
	if stopKey != "" {
		s.mu.Lock()
		session := s.sessions[stopKey]
		if s.startupStages != nil && session != nil {
			delete(s.startupStages, session)
		}
		s.mu.Unlock()
		lock := s.frameLock(stopKey)
		lock.Lock()
		stage.flush(stopKey)
		lock.Unlock()
		if session != nil {
			session.emitter.SetSink(frames)
		}
	}
	return id, nil
}

func (s *Service) Load(sessionID string) error {
	if err := s.admissionErr(); err != nil {
		return err
	}
	s.mu.Lock()
	key := sessionID
	if tab := s.tabs[sessionID]; tab != nil {
		if tab.stopping {
			s.mu.Unlock()
			return errors.New("unknown engine session")
		}
		key = tab.key
	}
	session := s.sessions[key]
	var reclaimDone <-chan struct{}
	if session != nil && session.pool != nil {
		session.pool.mu.Lock()
		reclaimDone = session.pool.reclaimDone
		session.pool.mu.Unlock()
	}
	if session != nil {
		session.activeRequests++
		session.lastActive = time.Now()
	}
	s.mu.Unlock()
	if session == nil {
		return errors.New("unknown engine session")
	}
	defer func() { s.mu.Lock(); session.activeRequests--; session.lastActive = time.Now(); s.mu.Unlock() }()
	if reclaimDone != nil {
		<-reclaimDone
	}
	if !session.canResume() {
		return errors.New("agent does not support session loading")
	}
	session.replayMu.Lock()
	session.replayActive = true
	session.replayMu.Unlock()
	_, err := session.client.LoadSession(session.requestContext(), session.session)
	if err != nil {
		session.replayMu.Lock()
		session.replayActive = false
		session.replay = nil
		session.replayMu.Unlock()
	}
	return err
}
