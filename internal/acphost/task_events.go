package acphost

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"tangbao/internal/events"
)

func (s *Service) WatchTask(ctx context.Context, tabID string, sink func(events.Event) error) error {
	if sink == nil { return errors.New("watch sink required") }
	closed := make(chan struct{})
	failure := make(chan error, 1)
	detach, err := s.attachWatcher(tabID, func(event events.Event) error {
		err := sink(event)
		if err != nil { failure <- err }
		return err
	}, func() { close(closed) }, true)
	if err != nil { return err }
	defer detach()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-closed:
		select {
		case err := <-failure:
			return err
		default:
			return nil
		}
	}
}

func (s *Service) AttachWatcher(tabID string, sink func(events.Event) error) (func(), error) {
	return s.AttachWatcherWithClose(tabID, sink, nil)
}

func (s *Service) AttachWatcherWithClose(tabID string, sink func(events.Event) error, onClose func()) (func(), error) {
	return s.attachWatcher(tabID, sink, onClose, false)
}

func (s *Service) attachWatcher(tabID string, sink func(events.Event) error, onClose func(), initial bool) (func(), error) {
	if tabID == "" || sink == nil { return nil, errors.New("tab id and sink required") }
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := s.snapshots[tabID]
	if snapshot == nil || s.closing || (s.tabs[tabID] != nil && s.tabs[tabID].stopping) {
		return nil, errors.New("unknown engine session")
	}
	var first *events.Event
	if initial {
		event := snapshot.Checkpoint()
		first = &event
	}
	return s.dispatcher.Subscribe(snapshot.StreamID, sink, onClose, first), nil
}

func (s *Service) CloseWatchers(tabID string, deadline time.Time) error {
	s.mu.Lock()
	var done []<-chan struct{}
	if tabID == "" {
		done = s.dispatcher.Close(0)
	} else if snapshot := s.snapshots[tabID]; snapshot != nil {
		done = s.dispatcher.Close(snapshot.StreamID)
	}
	s.mu.Unlock()
	if tabID == "" {
		done = append(done, s.closeAllObservers()...)
	}
	return waitWatchers(deadline, done)
}

func waitWatchers(deadline time.Time, done []<-chan struct{}) error {
	for _, ch := range done {
		if !waitOneBounded(deadline, ch) { return errors.New("watcher stop timed out") }
	}
	return nil
}

func (s *Service) DropTask(tabID string, deadline time.Time) error {
	s.mu.Lock()
	var done []<-chan struct{}
	if snapshot := s.snapshots[tabID]; snapshot != nil {
		done = s.dispatcher.Close(snapshot.StreamID)
	}
	delete(s.snapshots, tabID)
	delete(s.frameLocks, tabID)
	s.mu.Unlock()
	return waitWatchers(deadline, done)
}

func (s *Service) frameLock(tabID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.frameLocks == nil { s.frameLocks = make(map[string]*sync.Mutex) }
	if s.frameLocks[tabID] == nil { s.frameLocks[tabID] = &sync.Mutex{} }
	return s.frameLocks[tabID]
}

func (s *Service) taskLocked(tabID, key string) *events.TaskSnapshot {
	if s.snapshots == nil { s.snapshots = make(map[string]*events.TaskSnapshot) }
	snapshot := s.snapshots[tabID]
	if snapshot == nil {
		snapshot = &events.TaskSnapshot{TabID: tabID, StreamID: events.NextID()}
		s.snapshots[tabID] = snapshot
	}
	if tab := s.tabs[tabID]; tab != nil {
		if tab.taskID != "" && snapshot.TaskID == "" { snapshot.TaskID = tab.taskID }
		if tab.role != "" && snapshot.Role == "" { snapshot.Role = tab.role }
		if tab.readOnly { snapshot.ReadOnly = true }
	}
	if key != "" { snapshot.Key = key }
	return snapshot
}

func (s *Service) PublishTaskEvent(tabID string, event events.Event) events.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.publishTaskEventLocked(tabID, event)
}

func (s *Service) publishTaskEventLocked(tabID string, event events.Event) events.Event {
	snapshot := s.taskLocked(tabID, "")
	if event.Type == events.EventRunStarted && event.RunID == "" {
		event.RunID = fmt.Sprintf("run-%d", events.NextID())
	}
	oldProjectionError := snapshot.ProjectionError
	snapshot.Advance()
	event = snapshot.Route(event)
	if started, ok := event.Payload.(events.RunStarted); ok { event.CompanionID = started.EngineID }
	snapshot.Apply(event)
	if (snapshot.ProjectionError != "" && oldProjectionError == "") || event.Type == events.EventUserMessageChunk {
		s.publishCheckpointLocked(snapshot)
	} else {
		s.dispatcher.Publish(snapshot.StreamID, event, snapshot.Checkpoint)
	}
	s.notifyObservers(tabID, event, snapshot.Copy())
	return event
}

func (s *Service) publishCheckpointLocked(snapshot *events.TaskSnapshot) {
	s.dispatcher.Publish(snapshot.StreamID, events.Event{}, snapshot.Checkpoint)
}

func (s *Service) EmitTaskEvent(tabID string, event events.Event, sink func(events.Event) error) {
	if tabID != "" {
		lock := s.frameLock(tabID)
		lock.Lock()
		defer lock.Unlock()
	}
	s.mu.Lock()
	var session *acpSession
	if tab := s.tabs[tabID]; tab != nil {
		session = s.sessions[tab.key]
	}
	s.mu.Unlock()
	if session != nil {
		for _, pending := range session.takeReplay() { s.emitFrame(pending, sink) }
	}
	if tabID != "" && event.Seq == 0 { event = s.PublishTaskEvent(tabID, event) }
	s.emitFrame(event, sink)
}

func (s *Service) CommitSnapshot(tabID, key string, change func(*events.TaskSnapshot)) {
	s.commitTaskSnapshot(tabID, key, change, true)
}

func (s *Service) CommitSnapshotForStart(tabID, key string, change func(*events.TaskSnapshot)) {
	s.commitTaskSnapshot(tabID, key, change, false)
}

func (s *Service) commitTaskSnapshot(tabID, key string, change func(*events.TaskSnapshot), publish bool) {
	if tabID == "" { return }
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := s.taskLocked(tabID, key)
	change(snapshot)
	snapshot.EnforceLimit()
	snapshot.Advance()
	if publish {
		s.publishCheckpointLocked(snapshot)
		s.notifyObservers(tabID, snapshot.Checkpoint(), snapshot.Copy())
	}
}

func (s *Service) TaskSnapshot(tabID string) (events.TaskSnapshot, error) {
	if tabID == "" { return events.TaskSnapshot{}, errors.New("tab id required") }
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := s.snapshots[tabID]
	if snapshot == nil { return events.TaskSnapshot{}, errors.New("unknown engine session") }
	return snapshot.Copy(), nil
}

func (s *Service) RecordRestore(tabID string, restore events.RestoredTask) {
	if tabID == "" { return }
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := s.taskLocked(tabID, "")
	if snapshot.Restore(restore) {
		snapshot.Advance()
		s.publishCheckpointLocked(snapshot)
		s.notifyObservers(tabID, snapshot.Checkpoint(), snapshot.Copy())
	}
}

const maxObserverQueue = 512

type observerNotification struct {
	tabID string
	ev    events.Event
	snap  events.TaskSnapshot
}

type eventObserverEntry struct {
	id     uint64
	fn     func(tabID string, ev events.Event, snap events.TaskSnapshot)
	mu     sync.Mutex
	queue  []observerNotification
	wake   chan struct{}
	done   chan struct{}
	closed bool
}

func (e *eventObserverEntry) enqueue(n observerNotification) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	if len(e.queue) >= maxObserverQueue {
		// Drop the oldest queued notification to keep the latest state moving
		// without blocking the publisher.
		copy(e.queue, e.queue[1:])
		e.queue[len(e.queue)-1] = n
	} else {
		e.queue = append(e.queue, n)
	}
	e.mu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *eventObserverEntry) close() {
	e.mu.Lock()
	e.closed = true
	e.queue = nil
	e.mu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// AddEventObserver registers a global non-blocking observer that receives every
// task event and snapshot commit across all ACP sessions. Callbacks always run
// on a dedicated goroutine outside s.mu, so observers may safely call read
// methods on Service without risking deadlock.
func (s *Service) AddEventObserver(fn func(tabID string, ev events.Event, snap events.TaskSnapshot)) func() {
	if fn == nil {
		return func() {}
	}
	entry := &eventObserverEntry{
		fn:   fn,
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	s.observerMu.Lock()
	s.observerSeq++
	id := s.observerSeq
	entry.id = id
	if s.observers == nil {
		s.observers = make(map[uint64]*eventObserverEntry)
	}
	s.observers[id] = entry
	s.observerMu.Unlock()

	go func() {
		defer close(entry.done)
		for {
			entry.mu.Lock()
			if entry.closed {
				entry.mu.Unlock()
				return
			}
			if len(entry.queue) == 0 {
				entry.mu.Unlock()
				<-entry.wake
				continue
			}
			next := entry.queue[0]
			entry.queue[0] = observerNotification{}
			entry.queue = entry.queue[1:]
			entry.mu.Unlock()
			entry.fn(next.tabID, next.ev, next.snap)
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			s.observerMu.Lock()
			if cur, ok := s.observers[id]; ok && cur == entry {
				delete(s.observers, id)
			}
			s.observerMu.Unlock()
			entry.close()
		})
	}
}

func (s *Service) notifyObservers(tabID string, ev events.Event, snap events.TaskSnapshot) {
	s.observerMu.Lock()
	if len(s.observers) == 0 {
		s.observerMu.Unlock()
		return
	}
	list := make([]*eventObserverEntry, 0, len(s.observers))
	for _, obs := range s.observers {
		list = append(list, obs)
	}
	s.observerMu.Unlock()

	n := observerNotification{tabID: tabID, ev: ev, snap: snap}
	for _, obs := range list {
		obs.enqueue(n)
	}
}

func (s *Service) closeAllObservers() []<-chan struct{} {
	s.observerMu.Lock()
	if len(s.observers) == 0 {
		s.observerMu.Unlock()
		return nil
	}
	done := make([]<-chan struct{}, 0, len(s.observers))
	list := make([]*eventObserverEntry, 0, len(s.observers))
	for id, obs := range s.observers {
		list = append(list, obs)
		done = append(done, obs.done)
		delete(s.observers, id)
	}
	s.observerMu.Unlock()
	for _, obs := range list {
		obs.close()
	}
	return done
}

func (s *Service) approvalContextForSession(session *acpSession) (taskID, sessionID, runID string) {
	if session == nil {
		return "", "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tabID := s.sessionTabIDLocked(session)
	taskID = session.taskID
	if tab := s.tabs[tabID]; tab != nil && taskID == "" {
		taskID = tab.taskID
	}
	sessionID = tabID
	if sessionID == "" {
		sessionID = session.session
	}
	if tabID != "" {
		if snap := s.snapshots[tabID]; snap != nil {
			if taskID == "" {
				taskID = snap.TaskID
			}
			runID = snap.Route(events.Event{}).RunID
		}
	}
	return taskID, sessionID, runID
}
