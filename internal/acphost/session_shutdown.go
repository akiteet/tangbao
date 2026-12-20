package acphost

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// CancelTurn aborts only the active prompt turn and any turn-scoped permission
// requests on tabID without closing the ACP session, unregistering the tab, or
// evicting the adapter pool.
func (s *Service) CancelTurn(tabID string) error {
	s.mu.Lock()
	key := tabID
	if tab := s.tabs[tabID]; tab != nil {
		if tab.stopping {
			s.mu.Unlock()
			return nil
		}
		key = tab.key
	}
	session := s.sessions[key]
	if session == nil || session.stopped {
		s.mu.Unlock()
		return nil
	}
	client := session.client
	remoteSessionID := session.session
	s.mu.Unlock()

	session.promptMu.Lock()
	cancelPrompt := session.promptCancel
	session.promptMu.Unlock()

	// Cancel the local prompt immediately so streaming and UI stop without
	// waiting on a potentially stalled adapter stdin pipe.
	if cancelPrompt != nil {
		cancelPrompt()
	}

	if client != nil && remoteSessionID != "" {
		done := make(chan struct{})
		go func() {
			defer close(done)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = client.Cancel(ctx, remoteSessionID)
		}()
		// Allow a healthy adapter a brief window to accept session/cancel
		// before returning, while keeping Stop responsive if stdin is wedged.
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-done:
			timer.Stop()
		case <-timer.C:
		}
	}
	return nil
}

func (s *Service) Stop(sessionID string) error {
	s.mu.Lock()
	key := sessionID
	var tab *acpTab
	if found := s.tabs[sessionID]; found != nil {
		tab = found
		key = found.key
	}
	session := s.sessions[key]
	if session == nil {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	return s.stopACPSession(session, tab)
}

func (s *Service) StopSession(tabID string) (err error) {
	s.mu.Lock()
	stream := s.snapshots[tabID]
	defer func() {
		var done []<-chan struct{}
		s.mu.Lock()
		if stream != nil {
			done = s.dispatcher.Close(stream.StreamID)
		}
		if s.tabs[tabID] == nil && s.snapshots[tabID] == stream {
			delete(s.snapshots, tabID)
			delete(s.frameLocks, tabID)
		}
		s.mu.Unlock()
		err = errors.Join(err, waitWatchers(time.Now().Add(s.effectiveCloseTimeout()), done))
	}()
	tab := s.tabs[tabID]
	if tab == nil {
		s.mu.Unlock()
		return nil
	}
	if tab.stopping {
		stopped := tab.stopped
		s.mu.Unlock()
		timer := time.NewTimer(s.effectiveCloseTimeout())
		defer timer.Stop()
		select {
		case <-stopped:
			return nil
		case <-timer.C:
			return errors.New("engine session stop timed out")
		}
	}
	tab.stopping = true
	s.mu.Unlock()
	if !waitOneBounded(time.Now().Add(s.effectiveCloseTimeout()), tab.ready) {
		return errors.New("engine session stop timed out")
	}
	s.mu.Lock()
	session := s.sessions[tab.key]
	if session == nil {
		s.sessionRegistry().unregisterTabs(tab)
		select {
		case <-tab.stopped:
		default:
			close(tab.stopped)
		}
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	return s.stopACPSession(session, tab)
}

func (s *Service) stopACPSession(session *acpSession, tab *acpTab) error {
	done := s.startStopSession(session, tab)
	timer := time.NewTimer(s.effectiveCloseTimeout())
	defer timer.Stop()
	select {
	case <-done:
		return session.stopErr
	case <-timer.C:
		return errors.New("engine session stop timed out")
	}
}

func (s *Service) notifyCloseSession(session *acpSession) {
	if session.cancel != nil {
		session.cancel()
	}
	session.promptMu.Lock()
	if session.promptCancel != nil {
		session.promptCancel()
	}
	session.promptMu.Unlock()
}

func (s *Service) closeACPSession(session *acpSession) error {
	if session.cancel != nil {
		session.cancel()
	}
	session.promptMu.Lock()
	if session.promptCancel != nil {
		session.promptCancel()
	}
	session.promptMu.Unlock()
	if session.client == nil {
		return nil
	}
	err := session.client.CloseSession(session.session)
	if err != nil {
		select {
		case <-session.client.Failed():
			return nil
		default:
		}
	}
	return err
}

func (s *Service) startStopSession(session *acpSession, tab *acpTab) <-chan struct{} {
	s.mu.Lock()
	if session.stopDone == nil {
		session.stopDone = make(chan struct{})
		session.stopped = true
		if tab == nil {
			for _, current := range s.tabs {
				if session == s.sessions[current.key] {
					tab = current
					break
				}
			}
		}
		if tab != nil {
			tab.stopping = true
		}
		if session.pool != nil {
			session.pool.mu.Lock()
			closeACPUpdatesLocked(session.pool, session)
			s.sessionMappings.unregisterPoolSession(session.pool, session.session, session)
			session.pool.mu.Unlock()
		}
		go func() {
			err := s.closeACPSession(session)
			s.mu.Lock()
			s.sessionRegistry().unregisterSessions(session)
			pool := session.pool
			if pool != nil {
				pool.mu.Lock()
				s.sessionMappings.unregisterPoolSession(pool, session.session, session)
				pool.lastUsed = time.Now()
				pool.mu.Unlock()
			}
			if tab != nil {
				for id, current := range s.tabs {
					if current == tab {
						delete(s.snapshots, id)
						delete(s.frameLocks, id)
					}
				}
				s.sessionRegistry().unregisterTabs(tab)
				select {
				case <-tab.stopped:
				default:
					close(tab.stopped)
				}
			}
			s.mu.Unlock()
			if pool != nil {
				s.evictIfEmptyACPPool(pool)
			}
			s.mu.Lock()
			session.stopErr = err
			close(session.stopDone)
			s.mu.Unlock()
		}()
	}
	done := session.stopDone
	s.mu.Unlock()
	return done
}

func (s *Service) stopACPPoolSessions(pool *acpPool) error {
	s.mu.Lock()
	sessions := make(map[*acpSession]bool)
	for _, session := range s.sessions {
		if session.pool == pool {
			sessions[session] = true
		}
	}
	pool.mu.Lock()
	for _, session := range pool.sessions {
		sessions[session] = true
	}
	pool.mu.Unlock()
	s.mu.Unlock()
	var err error
	for session := range sessions {
		err = errors.Join(err, s.stopACPSession(session, nil))
	}
	return err
}

func (s *Service) StopAll(engineID string) (count int, resultErr error) {
	s.mu.Lock()
	if s.closing {
		reason := s.closeReasonLocked()
		s.mu.Unlock()
		return 0, reason
	}
	if s.stoppingEngines == nil {
		s.stoppingEngines = make(map[string]bool)
	}
	if s.stoppingEngines[engineID] {
		s.mu.Unlock()
		return 0, errors.New("engine is stopping")
	}
	s.stoppingEngines[engineID] = true
	if s.stopAllDone == nil {
		s.stopAllDone = make(map[string]*stopAllOperation)
	}
	operation := &stopAllOperation{done: make(chan struct{})}
	s.stopAllDone[engineID] = operation
	defer func() {
		s.mu.Lock()
		delete(s.stoppingEngines, engineID)
		delete(s.stopAllDone, engineID)
		operation.err = resultErr
		close(operation.done)
		s.mu.Unlock()
	}()
	starts := s.engineStarts[engineID]
	s.mu.Unlock()
	if starts != nil {
		starts.Wait()
	}
	s.mu.Lock()
	var tabs []string
	var pending []<-chan struct{}
	for id, tab := range s.tabs {
		if tab.engineID == engineID {
			tabs = append(tabs, id)
			pending = append(pending, tab.ready)
		}
	}
	s.mu.Unlock()
	for _, ready := range pending {
		<-ready
	}
	s.mu.Lock()
	count = 0
	var keys []string
	owned := make(map[string]bool)
	for _, id := range tabs {
		if tab := s.tabs[id]; tab != nil {
			owned[tab.key] = true
		}
	}
	for key, session := range s.sessions {
		if session.engineID != engineID {
			continue
		}
		if !owned[key] {
			keys = append(keys, key)
		}
	}
	s.mu.Unlock()
	s.acpMu.Lock()
	var pools []*acpPool
	for key, pool := range s.acpPools {
		if key.engineID != engineID {
			continue
		}
		pools = append(pools, pool)
		delete(s.acpPools, key)
	}
	s.acpMu.Unlock()
	var (
		stopErr   error
		stopErrMu sync.Mutex
		countMu   sync.Mutex
		wg        sync.WaitGroup
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		stopErrMu.Lock()
		stopErr = errors.Join(stopErr, err)
		stopErrMu.Unlock()
	}
	for _, id := range tabs {
		tabID := id
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.StopSession(tabID); err != nil {
				s.mu.Lock()
				_, exists := s.tabs[tabID]
				s.mu.Unlock()
				if exists {
					recordErr(err)
				}
			}
		}()
	}
	for _, key := range keys {
		sessionKey := key
		wg.Add(1)
		go func() {
			defer wg.Done()
			recordErr(s.Stop(sessionKey))
		}()
	}
	wg.Wait()
	for _, pool := range pools {
		p := pool
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-p.initDone
			if p.client == nil {
				return
			}
			n := p.client.ProcessCount()
			countMu.Lock()
			count += n
			countMu.Unlock()
			recordErr(s.stopACPPoolSessions(p))
			recordErr(p.client.Close())
		}()
	}
	wg.Wait()
	return count, stopErr
}

// SetShutdownHook installs application-owned resource cleanup before Close starts.
func (s *Service) SetShutdownHook(hook func(context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closing {
		s.shutdownHook = hook
	}
}

func (s *Service) Close() error {
	s.closeOnce.Do(func() {
		s.closeErr = s.close()
	})
	return s.closeErr
}

func (s *Service) close() error {
	deadline := time.Now().Add(s.effectiveCloseTimeout())

	s.mu.Lock()
	s.closing = true
	if s.closeReason == nil {
		s.closeReason = ErrServiceClosed
	}
	for _, tab := range s.tabs {
		if tab != nil {
			tab.stopping = true
		}
	}
	if s.shutdownCancel != nil {
		s.shutdownCancel()
	}
	reclaimStop := s.reclaimStop
	reclaimDone := s.reclaimDone
	if reclaimStop != nil {
		close(reclaimStop)
	}
	stopAllWaits := make([]*stopAllOperation, 0, len(s.stopAllDone))
	for _, operation := range s.stopAllDone {
		stopAllWaits = append(stopAllWaits, operation)
	}
	starts := []*sync.WaitGroup{&s.probeWorkers}
	for _, wg := range s.engineStarts {
		if wg != nil {
			starts = append(starts, wg)
		}
	}
	pendingReady := make([]<-chan struct{}, 0, len(s.tabs))
	for _, tab := range s.tabs {
		if tab != nil && tab.ready != nil {
			pendingReady = append(pendingReady, tab.ready)
		}
	}
	hook := s.shutdownHook
	sessionSnapshot := s.snapshotSessionsLocked()
	for session := range sessionSnapshot {
		session.stopped = true
	}
	s.mu.Unlock()

	var hookResult chan error
	if hook != nil {
		hookResult = make(chan error, 1)
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		go func() { hookResult <- hook(ctx) }()
	}
	s.cancelPendingEngineQueue()
	s.acpMu.Lock()
	poolInits := make([]<-chan struct{}, 0, len(s.acpPools))
	for _, pool := range s.acpPools {
		poolInits = append(poolInits, pool.initDone)
		pool.mu.Lock()
		for _, session := range pool.sessions {
			if _, exists := sessionSnapshot[session]; !exists {
				sessionSnapshot[session] = nil
			}
		}
		pool.mu.Unlock()
	}
	s.acpMu.Unlock()

	s.mu.Lock()
	for session := range sessionSnapshot {
		session.stopped = true
	}
	s.mu.Unlock()

	notified := make(map[*acpSession]bool)
	var notifications []<-chan struct{}
	notify := func(session *acpSession) {
		if notified[session] {
			return
		}
		notified[session] = true
		done := make(chan struct{})
		notifications = append(notifications, done)
		go func() { defer close(done); s.notifyCloseSession(session) }()
	}
	for session := range sessionSnapshot {
		notify(session)
	}

	watchResult := make(chan error, 1)
	go func() { watchResult <- s.CloseWatchers("", deadline) }()
	var closeErr error

	if !waitAllBounded(deadline, starts, append(pendingReady, poolInits...)) {
		closeErr = errors.Join(closeErr, errors.New("engine startup timed out during close"))
		s.recordHandoff(ShutdownResource{
			Kind:   "startup",
			ID:     "in-flight",
			Owner:  "service_startup",
			Reason: "in-flight startup did not settle before close deadline",
		})
	}

	s.mu.Lock()
	for _, tab := range s.tabs {
		if tab == nil {
			continue
		}
		select {
		case <-tab.ready:
		default:
			continue
		}
		if s.sessions[tab.key] == nil {
			s.sessionRegistry().unregisterTabs(tab)
			select {
			case <-tab.stopped:
			default:
				close(tab.stopped)
			}
		}
	}
	allSessions := s.snapshotSessionsLocked()
	s.mu.Unlock()

	s.acpMu.Lock()
	type poolEntry struct {
		key  acpPoolKey
		pool *acpPool
	}
	pools := make([]poolEntry, 0, len(s.acpPools))
	for key, pool := range s.acpPools {
		pools = append(pools, poolEntry{key: key, pool: pool})
		pool.mu.Lock()
		for _, session := range pool.sessions {
			if _, exists := allSessions[session]; !exists {
				allSessions[session] = nil
			}
		}
		pool.mu.Unlock()
	}
	s.acpMu.Unlock()

	s.mu.Lock()
	for session := range allSessions {
		session.stopped = true
	}
	s.mu.Unlock()
	for session := range allSessions {
		notify(session)
	}

	type sessionStopWait struct {
		session *acpSession
		done    <-chan struct{}
	}
	waits := make([]sessionStopWait, 0, len(allSessions))
	for session, tab := range allSessions {
		done := s.startStopSession(session, tab)
		waits = append(waits, sessionStopWait{session: session, done: done})
	}

	poolResults := make(chan poolCloseResult, len(pools))
	pendingPools := make(map[acpPoolKey]struct{})
	for _, item := range pools {
		select {
		case <-item.pool.initDone:
		default:
			closeErr = errors.Join(closeErr, fmt.Errorf("acp pool %s init timed out during close", item.key.engineID))
			s.recordHandoff(ShutdownResource{
				Kind:   "acp_pool",
				ID:     item.key.engineID,
				Owner:  "acp_startup",
				Reason: "pool initialization still in flight at close deadline",
			})
			continue
		}
		s.acpMu.Lock()
		if s.acpPools[item.key] != item.pool {
			s.acpMu.Unlock()
			continue
		}
		delete(s.acpPools, item.key)
		s.acpMu.Unlock()
		if item.pool.client == nil {
			continue
		}
		pendingPools[item.key] = struct{}{}
		go func(key acpPoolKey, pool *acpPool) {
			err := pool.client.Close()
			if err != nil {
				s.recordHandoff(ShutdownResource{Kind: "acp_pool", ID: key.engineID, Owner: "acp_pool", Reason: "pool client close failed: " + err.Error()})
			}
			poolResults <- poolCloseResult{key: key, err: err}
		}(item.key, item.pool)
	}

	for _, w := range waits {
		if waitOneBounded(deadline, w.done) {
			closeErr = errors.Join(closeErr, w.session.stopErr)
			continue
		}
		id := w.session.session
		if id == "" {
			id = w.session.engineID
		}
		closeErr = errors.Join(closeErr, fmt.Errorf("session %s stop timed out", id))
		s.recordHandoff(ShutdownResource{
			Kind:   "session",
			ID:     id,
			Owner:  "session_stop",
			Reason: "session close timed out; mapping retained until completion",
		})
	}

	for len(pendingPools) > 0 {
		res, ok := waitPoolResultBounded(deadline, poolResults)
		if !ok {
			closeErr = errors.Join(closeErr, errors.New("incomplete cleanup: acp pool close timed out"))
			for key := range pendingPools {
				s.recordHandoff(ShutdownResource{
					Kind:   "acp_pool",
					ID:     key.engineID,
					Owner:  "acp_pool",
					Reason: "pool client close continues after close deadline",
				})
			}
			break
		}
		delete(pendingPools, res.key)
		closeErr = errors.Join(closeErr, res.err)
	}

	if !waitChannelsBounded(deadline, notifications) {
		closeErr = errors.Join(closeErr, errors.New("session cancellation notification timed out"))
	}
	for _, operation := range stopAllWaits {
		if !waitOneBounded(deadline, operation.done) {
			closeErr = errors.Join(closeErr, errors.New("engine StopAll cleanup timed out"))
		} else {
			closeErr = errors.Join(closeErr, operation.err)
		}
	}

	if reclaimDone != nil && !waitOneBounded(deadline, reclaimDone) {
		closeErr = errors.Join(closeErr, errors.New("idle reclaimer stop timed out"))
		s.recordHandoff(ShutdownResource{
			Kind:   "reclaimer",
			ID:     "reclaimIdle",
			Owner:  "service",
			Reason: "idle reclaimer did not exit before close deadline",
		})
	}
	s.detectMu.Lock()
	detectDone := s.detectDone
	s.detectMu.Unlock()
	if detectDone != nil && !waitOneBounded(deadline, detectDone) {
		closeErr = errors.Join(closeErr, errors.New("engine detection probe timed out during close"))
		s.recordHandoff(ShutdownResource{
			Kind:   "detection",
			ID:     "refreshDetection",
			Owner:  "service",
			Reason: "detection probe did not exit before close deadline",
		})
	}

	select {
	case err := <-watchResult:
		closeErr = errors.Join(closeErr, err)
	default:
		remaining := time.Until(deadline)
		if remaining > 0 {
			timer := time.NewTimer(remaining)
			select {
			case err := <-watchResult:
				closeErr = errors.Join(closeErr, err)
			case <-timer.C:
				closeErr = errors.Join(closeErr, errors.New("watcher stop timed out"))
			}
			timer.Stop()
		} else {
			closeErr = errors.Join(closeErr, errors.New("watcher stop timed out"))
		}
	}
	if hookResult != nil {
		select {
		case err := <-hookResult:
			closeErr = errors.Join(closeErr, err)
		default:
			remaining := time.Until(deadline)
			if remaining > 0 {
				timer := time.NewTimer(remaining)
				select {
				case err := <-hookResult:
					closeErr = errors.Join(closeErr, err)
				case <-timer.C:
					closeErr = errors.Join(closeErr, errors.New("application resource cleanup timed out"))
				}
				timer.Stop()
			} else {
				closeErr = errors.Join(closeErr, errors.New("application resource cleanup timed out"))
			}
		}
	}
	return closeErr
}

func (s *Service) snapshotSessionsLocked() map[*acpSession]*acpTab {
	sessions := make(map[*acpSession]*acpTab, len(s.sessions))
	byKey := make(map[string]*acpTab, len(s.tabs))
	for _, tab := range s.tabs {
		if tab != nil {
			byKey[tab.key] = tab
		}
	}
	for key, session := range s.sessions {
		if session == nil {
			continue
		}
		if tab := byKey[key]; tab != nil || sessions[session] == nil {
			sessions[session] = tab
		}
	}
	return sessions
}

func waitOneBounded(deadline time.Time, ch <-chan struct{}) bool {
	if ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	default:
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return false
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

func waitChannelsBounded(deadline time.Time, chans []<-chan struct{}) bool {
	allDone := true
	for _, ch := range chans {
		if !waitOneBounded(deadline, ch) {
			allDone = false
		}
	}
	return allDone
}

func waitAllBounded(deadline time.Time, wgs []*sync.WaitGroup, chans []<-chan struct{}) bool {
	for _, wg := range wgs {
		done := make(chan struct{})
		go func(w *sync.WaitGroup) {
			w.Wait()
			close(done)
		}(wg)
		chans = append(chans, done)
	}
	return waitChannelsBounded(deadline, chans)
}

func waitPoolResultBounded(deadline time.Time, ch <-chan poolCloseResult) (poolCloseResult, bool) {
	select {
	case res := <-ch:
		return res, true
	default:
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return poolCloseResult{}, false
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res, true
	case <-timer.C:
		return poolCloseResult{}, false
	}
}

// --- Startup staging ---
