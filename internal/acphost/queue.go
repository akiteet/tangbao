package acphost

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// EngineQueueItem represents a single queued or currently running engine
// install/update/uninstall action.
type EngineQueueItem struct {
	EngineID  string    `json:"engineId"`
	Action    string    `json:"action"` // "install" | "update" | "uninstall"
	Plan      string    `json:"plan,omitempty"`
	QueuedAt  time.Time `json:"queuedAt"`
	StartedAt time.Time `json:"startedAt,omitempty"`
}

// EngineQueueResult captures the latest status/output for an engine in the queue.
type EngineQueueResult struct {
	EngineID  string    `json:"engineId"`
	Action    string    `json:"action"`
	Status    string    `json:"status"` // "idle" | "queued" | "running" | "done" | "failed"
	Message   string    `json:"message,omitempty"`
	Output    string    `json:"output,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// EngineQueueSnapshot is an immutable point-in-time view of the engine queue.
type EngineQueueSnapshot struct {
	Running       *EngineQueueItem             `json:"running,omitempty"`
	Queued        []EngineQueueItem            `json:"queued,omitempty"`
	RecentResults map[string]EngineQueueResult `json:"recentResults,omitempty"`
}

// StatusFor returns the status ("idle" | "queued" | "running" | "done" | "failed"),
// 1-based queue position (when queued, otherwise 0), and latest result for engineID.
func (snap EngineQueueSnapshot) StatusFor(engineID string) (string, int, EngineQueueResult) {
	if snap.Running != nil && snap.Running.EngineID == engineID {
		res := snap.RecentResults[engineID]
		if res.EngineID == "" {
			res = EngineQueueResult{
				EngineID:  engineID,
				Action:    snap.Running.Action,
				Status:    "running",
				UpdatedAt: snap.Running.StartedAt,
			}
		}
		res.Status = "running"
		return "running", 0, res
	}
	for i, item := range snap.Queued {
		if item.EngineID == engineID {
			res := snap.RecentResults[engineID]
			if res.EngineID == "" {
				res = EngineQueueResult{
					EngineID:  engineID,
					Action:    item.Action,
					Status:    "queued",
					UpdatedAt: item.QueuedAt,
				}
			}
			res.Status = "queued"
			return "queued", i + 1, res
		}
	}
	if res, ok := snap.RecentResults[engineID]; ok {
		return res.Status, 0, res
	}
	return "idle", 0, EngineQueueResult{EngineID: engineID, Status: "idle"}
}

// HasPending reports whether any engine action is currently running or queued.
func (snap EngineQueueSnapshot) HasPending() bool {
	return snap.Running != nil || len(snap.Queued) > 0
}

// EnqueueEngineAction queues an engine action ("install", "update", or "uninstall")
// for sequential background execution. For "uninstall", callers may pass a JSON
// payload `{"id": "...", "plan": "..."}` as engineID or use EnqueueEngineActionWithPlan.
// If the same engine is already running or queued, it returns the current snapshot
// without duplicating the item.
func (s *Service) EnqueueEngineAction(engineID, action string) (EngineQueueSnapshot, error) {
	id := strings.TrimSpace(engineID)
	act := strings.ToLower(strings.TrimSpace(action))
	plan := ""

	// Support JSON payload in engineID for parity with Install/Uninstall.
	if strings.HasPrefix(id, "{") {
		var payload struct {
			ID     string `json:"id"`
			Action string `json:"action"`
			Plan   string `json:"plan"`
		}
		if json.Unmarshal([]byte(id), &payload) == nil && payload.ID != "" {
			id = strings.TrimSpace(payload.ID)
			if act == "" && payload.Action != "" {
				act = strings.ToLower(strings.TrimSpace(payload.Action))
			}
			plan = payload.Plan
		}
	}
	return s.EnqueueEngineActionWithPlan(id, act, plan)
}

// EnqueueEngineActionWithPlan queues an engine action with an optional uninstall plan.
func (s *Service) EnqueueEngineActionWithPlan(engineID, action, plan string) (EngineQueueSnapshot, error) {
	if err := s.admissionErr(); err != nil {
		return s.EngineQueueStatus(), err
	}
	id := strings.TrimSpace(engineID)
	act := strings.ToLower(strings.TrimSpace(action))
	if id == "" {
		return s.EngineQueueStatus(), errors.New("引擎 ID 不能为空")
	}
	switch act {
	case "install":
		if _, ok := engineInstallPackages[id]; !ok {
			return s.EngineQueueStatus(), errors.New("不支持安装此引擎")
		}
	case "update":
		if !IsBuiltinEngineID(id) {
			if _, ok := s.findCustomEngineSpec(id); !ok {
				return s.EngineQueueStatus(), errors.New("此引擎不支持自动更新")
			}
		}
	case "uninstall":
		if strings.TrimSpace(plan) == "" {
			return s.EngineQueueStatus(), errors.New("请先确认卸载计划")
		}
	default:
		return s.EngineQueueStatus(), fmt.Errorf("不支持的操作类型：%s", action)
	}

	s.queueMu.Lock()
	if s.queueRunning != nil && s.queueRunning.EngineID == id {
		snap := s.engineQueueSnapshotLocked()
		s.queueMu.Unlock()
		return snap, nil
	}
	for _, existing := range s.queueItems {
		if existing.EngineID == id {
			snap := s.engineQueueSnapshotLocked()
			s.queueMu.Unlock()
			return snap, nil
		}
	}

	now := time.Now()
	item := EngineQueueItem{
		EngineID: id,
		Action:   act,
		Plan:     plan,
		QueuedAt: now,
	}
	s.queueItems = append(s.queueItems, item)
	if s.queueRecent == nil {
		s.queueRecent = make(map[string]EngineQueueResult)
	}
	s.queueRecent[id] = EngineQueueResult{
		EngineID:  id,
		Action:    act,
		Status:    "queued",
		Message:   "排队中",
		UpdatedAt: now,
	}
	startWorker := !s.queueWorkerRunning
	if startWorker {
		s.queueWorkerRunning = true
	}
	snap := s.engineQueueSnapshotLocked()
	listeners := s.copyQueueListenersLocked()
	s.queueMu.Unlock()

	notifyQueueListeners(listeners, snap)
	if startWorker {
		go s.runEngineQueueWorker()
	}
	return snap, nil
}

// EngineQueueStatus returns a thread-safe snapshot of the current engine queue.
func (s *Service) EngineQueueStatus() EngineQueueSnapshot {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	return s.engineQueueSnapshotLocked()
}

// OnEngineQueueChange registers a callback invoked whenever the engine queue
// state changes (item enqueued, started, finished, or failed). It returns an
// unsubscribe function.
func (s *Service) OnEngineQueueChange(fn func(EngineQueueSnapshot)) func() {
	if fn == nil {
		return func() {}
	}
	s.queueMu.Lock()
	if s.queueListeners == nil {
		s.queueListeners = make(map[uint64]func(EngineQueueSnapshot))
	}
	s.queueListenerSeq++
	id := s.queueListenerSeq
	s.queueListeners[id] = fn
	s.queueMu.Unlock()
	return func() {
		s.queueMu.Lock()
		delete(s.queueListeners, id)
		s.queueMu.Unlock()
	}
}

func (s *Service) engineQueueSnapshotLocked() EngineQueueSnapshot {
	var snap EngineQueueSnapshot
	if s.queueRunning != nil {
		running := *s.queueRunning
		snap.Running = &running
	}
	if len(s.queueItems) > 0 {
		snap.Queued = make([]EngineQueueItem, len(s.queueItems))
		copy(snap.Queued, s.queueItems)
	}
	if len(s.queueRecent) > 0 {
		snap.RecentResults = make(map[string]EngineQueueResult, len(s.queueRecent))
		for k, v := range s.queueRecent {
			snap.RecentResults[k] = v
		}
	}
	return snap
}

func (s *Service) copyQueueListenersLocked() []func(EngineQueueSnapshot) {
	if len(s.queueListeners) == 0 {
		return nil
	}
	out := make([]func(EngineQueueSnapshot), 0, len(s.queueListeners))
	for _, fn := range s.queueListeners {
		out = append(out, fn)
	}
	return out
}

func notifyQueueListeners(listeners []func(EngineQueueSnapshot), snap EngineQueueSnapshot) {
	for _, fn := range listeners {
		fn(cloneEngineQueueSnapshot(snap))
	}
}

func cloneEngineQueueSnapshot(snap EngineQueueSnapshot) EngineQueueSnapshot {
	out := EngineQueueSnapshot{}
	if snap.Running != nil {
		r := *snap.Running
		out.Running = &r
	}
	if len(snap.Queued) > 0 {
		out.Queued = make([]EngineQueueItem, len(snap.Queued))
		copy(out.Queued, snap.Queued)
	}
	if len(snap.RecentResults) > 0 {
		out.RecentResults = make(map[string]EngineQueueResult, len(snap.RecentResults))
		for k, v := range snap.RecentResults {
			out.RecentResults[k] = v
		}
	}
	return out
}

func (s *Service) runEngineQueueWorker() {
	for {
		s.queueMu.Lock()
		if len(s.queueItems) == 0 || s.isClosing() {
			if s.isClosing() && len(s.queueItems) > 0 {
				now := time.Now()
				if s.queueRecent == nil {
					s.queueRecent = make(map[string]EngineQueueResult)
				}
				for _, pending := range s.queueItems {
					s.queueRecent[pending.EngineID] = EngineQueueResult{
						EngineID:  pending.EngineID,
						Action:    pending.Action,
						Status:    "failed",
						Message:   "服务正在关闭，已取消排队操作",
						UpdatedAt: now,
					}
				}
				s.queueItems = nil
				snap := s.engineQueueSnapshotLocked()
				listeners := s.copyQueueListenersLocked()
				s.queueWorkerRunning = false
				s.queueMu.Unlock()
				notifyQueueListeners(listeners, snap)
				return
			}
			s.queueWorkerRunning = false
			s.queueMu.Unlock()
			return
		}
		item := s.queueItems[0]
		s.queueItems = s.queueItems[1:]
		item.StartedAt = time.Now()
		s.queueRunning = &item
		if s.queueRecent == nil {
			s.queueRecent = make(map[string]EngineQueueResult)
		}
		s.queueRecent[item.EngineID] = EngineQueueResult{
			EngineID:  item.EngineID,
			Action:    item.Action,
			Status:    "running",
			Message:   engineActionRunningMessage(item.Action),
			UpdatedAt: item.StartedAt,
		}
		hook := s.queueActionHook
		snap := s.engineQueueSnapshotLocked()
		listeners := s.copyQueueListenersLocked()
		s.queueMu.Unlock()

		notifyQueueListeners(listeners, snap)

		var res EngineInstallResult
		var err error
		if hook != nil {
			res, err = hook(item.EngineID, item.Action, item.Plan)
		} else {
			engineInstallMu.Lock()
			res, err = s.manageEngineLocked(item.EngineID, item.Action, item.Plan)
			engineInstallMu.Unlock()
		}

		now := time.Now()
		result := EngineQueueResult{
			EngineID:  item.EngineID,
			Action:    item.Action,
			Output:    res.Output,
			UpdatedAt: now,
		}
		if err != nil {
			result.Status = "failed"
			result.Message = err.Error()
		} else {
			result.Status = "done"
			result.Message = engineActionDoneMessage(item.Action)
		}

		s.queueMu.Lock()
		s.queueRunning = nil
		if s.queueRecent == nil {
			s.queueRecent = make(map[string]EngineQueueResult)
		}
		s.queueRecent[item.EngineID] = result
		snap = s.engineQueueSnapshotLocked()
		listeners = s.copyQueueListenersLocked()
		s.queueMu.Unlock()

		notifyQueueListeners(listeners, snap)
	}
}

func (s *Service) cancelPendingEngineQueue() {
	s.queueMu.Lock()
	if len(s.queueItems) == 0 {
		s.queueMu.Unlock()
		return
	}
	now := time.Now()
	if s.queueRecent == nil {
		s.queueRecent = make(map[string]EngineQueueResult)
	}
	for _, pending := range s.queueItems {
		s.queueRecent[pending.EngineID] = EngineQueueResult{
			EngineID:  pending.EngineID,
			Action:    pending.Action,
			Status:    "failed",
			Message:   "服务正在关闭，已取消排队操作",
			UpdatedAt: now,
		}
	}
	s.queueItems = nil
	snap := s.engineQueueSnapshotLocked()
	listeners := s.copyQueueListenersLocked()
	s.queueMu.Unlock()
	notifyQueueListeners(listeners, snap)
}

func engineActionRunningMessage(action string) string {
	switch action {
	case "install":
		return "正在安装…"
	case "update":
		return "正在更新…"
	case "uninstall":
		return "正在卸载…"
	default:
		return "正在执行…"
	}
}

func engineActionDoneMessage(action string) string {
	switch action {
	case "install":
		return "引擎安装完成"
	case "update":
		return "引擎更新完成"
	case "uninstall":
		return "引擎卸载完成"
	default:
		return "操作完成"
	}
}
