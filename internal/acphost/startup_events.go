package acphost

import (
	"sync"

	"tangbao/internal/events"
)

const (
	sessionReplayLimit = 512
	startupFrameLimit  = 64
)

type startupStage struct {
	service         *Service
	userSink        func(events.Event) error
	sink            func(events.Event) error
	mu              sync.Mutex
	staged          []events.Event
	projection      events.TaskSnapshot
	overflow        bool
	stagedBytes     int
	lastError       *events.Event
	tabID           string
	flushed         bool
	closed          bool
}

type startupStageAck struct {
	stage *startupStage
}

func (e *startupStageAck) Error() string { return "startup frame staged" }

func (s *Service) newStartupStage(userSink func(events.Event) error) *startupStage {
	st := &startupStage{
		service:  s,
		userSink: userSink,
	}
	st.sink = func(frame events.Event) error {
		return st.handleFrame(frame)
	}
	return st
}

func (st *startupStage) handleFrame(frame events.Event) error {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return nil
	}
	if !st.flushed {
		st.projection.Apply(frame)
		switch payload := frame.Payload.(type) {
		case events.RunFinished:
			if payload.Status == events.RunStatusFailed { st.lastError = &frame }
		case events.Notice:
			if payload.ErrorCode != "" { st.lastError = &frame }
		}
		size := events.Size(frame)
		if !st.overflow && len(st.staged) < startupFrameLimit && st.stagedBytes+size <= events.RetainedBytes {
			st.staged = append(st.staged, frame)
			st.stagedBytes += size
		} else {
			st.overflow = true
		}
		st.mu.Unlock()
		return &startupStageAck{stage: st}
	}
	tabID := st.tabID
	userSink := st.userSink
	st.mu.Unlock()

	if frame.Seq == 0 && tabID != "" {
		st.service.mu.Lock()
		active := st.service.tabs[tabID] != nil || st.service.sessions[tabID] != nil
		st.service.mu.Unlock()
		if active {
			lock := st.service.frameLock(tabID)
			lock.Lock()
			frame = st.service.PublishTaskEvent(tabID, frame)
			lock.Unlock()
		}
	}
	st.service.emitFrame(frame, userSink)
	return nil
}

func (st *startupStage) flush(tabID string) {
	st.mu.Lock()
	if st.closed || st.flushed {
		st.mu.Unlock()
		return
	}
	pending := st.staged
	projection, overflow := st.projection, st.overflow
	st.staged = nil
	st.stagedBytes = 0
	st.projection = events.TaskSnapshot{}
	st.lastError = nil
	st.tabID = tabID
	st.flushed = true
	userSink := st.userSink
	st.mu.Unlock()
	if overflow {
		st.service.mu.Lock()
		snapshot := st.service.taskLocked(tabID, "")
		snapshot.Advance()
		snapshot.MergeStartup(projection)
		frame := snapshot.Checkpoint()
		st.service.dispatcher.Publish(snapshot.StreamID, frame, func() events.Event { return frame })
		st.service.mu.Unlock()
		st.service.emitFrame(frame, userSink)
		return
	}

	for _, frame := range pending {
		if frame.Seq == 0 {
			frame = st.service.PublishTaskEvent(tabID, frame)
		}
		st.service.emitFrame(frame, userSink)
	}
}

func (st *startupStage) fail() {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return
	}
	flushed := st.flushed
	errFrame := st.lastError
	userSink := st.userSink
	st.staged = nil
	st.stagedBytes = 0
	st.projection = events.TaskSnapshot{}
	st.lastError = nil
	st.closed = true
	st.mu.Unlock()

	if !flushed && errFrame != nil {
		st.service.emitFrame(*errFrame, userSink)
	}
}

func (s *Service) bindStartupStage(session *acpSession, st *startupStage) {
	s.mu.Lock()
	tabID := s.sessionTabIDLocked(session)
	if tabID == "" {
		st.mu.Lock()
		closed := st.closed
		flushed := st.flushed
		st.mu.Unlock()
		if !closed && !flushed {
			if s.startupStages == nil {
				s.startupStages = make(map[*acpSession]*startupStage)
			}
			s.startupStages[session] = st
		}
		s.mu.Unlock()
		return
	}
	if s.startupStages != nil {
		delete(s.startupStages, session)
	}
	s.mu.Unlock()

	lock := s.frameLock(tabID)
	lock.Lock()
	st.flush(tabID)
	lock.Unlock()
}

func (s *Service) cleanupStartupStage(st *startupStage) {
	s.mu.Lock()
	for session, candidate := range s.startupStages {
		if candidate == st {
			delete(s.startupStages, session)
		}
	}
	s.mu.Unlock()
}
