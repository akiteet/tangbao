package codeipc

import (
	"encoding/json"
	"sync"
	"time"

	"tangbao/internal/codehost"
)

// EventFrame is a monotonically sequenced event in a stream, carrying HostID
// for R3 multi-host aggregation and IsSnapshot for automatic cursor catch-up.
type EventFrame struct {
	HostID     string          `json:"hostId"`
	StreamID   string          `json:"streamId"`
	Seq        uint64          `json:"seq"`
	Kind       string          `json:"kind"`
	IsSnapshot bool            `json:"isSnapshot,omitempty"`
	Payload    json.RawMessage `json:"payload,omitempty"`
	Timestamp  int64           `json:"timestamp"`
}

// SnapshotProvider returns the current state snapshot for streamID when a
// reconnecting subscriber's lastSeq fell behind the retention window.
type SnapshotProvider func(streamID string) (json.RawMessage, error)

type streamState struct {
	nextSeq uint64
	buffer  []EventFrame
	subs    map[uint64]chan EventFrame
}

// EventHub manages per-stream monotonic event cursors, bounded ring buffers,
// snapshot fallback on cursor lag, and live fan-out to subscribers.
type EventHub struct {
	mu               sync.Mutex
	hostID           string
	retentionLimit   int
	snapshotProvider SnapshotProvider
	streams          map[string]*streamState
	nextSubID        uint64
}

// NewEventHub creates an EventHub with the given retention window size per stream.
func NewEventHub(hostID string, retentionLimit int, provider SnapshotProvider) *EventHub {
	if hostID == "" {
		hostID = codehost.DefaultHostID
	}
	if retentionLimit <= 0 {
		retentionLimit = 256
	}
	return &EventHub{
		hostID:           hostID,
		retentionLimit:   retentionLimit,
		snapshotProvider: provider,
		streams:          make(map[string]*streamState),
	}
}

// Publish appends an event to streamID, assigning the next monotonic sequence
// number and delivering it to all active subscribers.
func (h *EventHub) Publish(streamID, kind string, payload any) EventFrame {
	var raw json.RawMessage
	if payload != nil {
		if b, err := json.Marshal(payload); err == nil {
			raw = b
		}
	}

	h.mu.Lock()
	st := h.getOrCreateStreamLocked(streamID)
	st.nextSeq++
	frame := EventFrame{
		HostID:    h.hostID,
		StreamID:  streamID,
		Seq:       st.nextSeq,
		Kind:      kind,
		Payload:   raw,
		Timestamp: time.Now().UnixMilli(),
	}
	st.buffer = append(st.buffer, frame)
	if len(st.buffer) > h.retentionLimit {
		st.buffer = st.buffer[len(st.buffer)-h.retentionLimit:]
	}
	for _, ch := range st.subs {
		select {
		case ch <- frame:
		default:
			// Slow subscriber drops live frame; next reconnect will trigger snapshot catch-up.
		}
	}
	h.mu.Unlock()
	return frame
}

// Subscribe subscribes to streamID starting strictly after lastSeq.
// If lastSeq fell behind the ring buffer's oldest retained event, a fresh
// snapshot frame (IsSnapshot=true) is emitted first, followed by any newer
// buffered events and live deltas.
func (h *EventHub) Subscribe(streamID string, lastSeq uint64) (<-chan EventFrame, func()) {
	h.mu.Lock()
	st := h.getOrCreateStreamLocked(streamID)

	var oldestSeq uint64
	if len(st.buffer) > 0 {
		oldestSeq = st.buffer[0].Seq
	}
	headSeq := st.nextSeq

	needsSnapshot := false
	if len(st.buffer) > 0 && oldestSeq > 1 && lastSeq < oldestSeq-1 {
		needsSnapshot = true
	}

	var backlog []EventFrame
	if needsSnapshot && h.snapshotProvider != nil {
		if snap, err := h.snapshotProvider(streamID); err == nil {
			backlog = append(backlog, EventFrame{
				HostID:     h.hostID,
				StreamID:   streamID,
				Seq:        headSeq,
				Kind:       "snapshot",
				IsSnapshot: true,
				Payload:    snap,
				Timestamp:  time.Now().UnixMilli(),
			})
		}
	} else {
		for _, f := range st.buffer {
			if f.Seq > lastSeq {
				backlog = append(backlog, f)
			}
		}
	}

	ch := make(chan EventFrame, len(backlog)+64)
	for _, f := range backlog {
		ch <- f
	}

	h.nextSubID++
	subID := h.nextSubID
	st.subs[subID] = ch
	h.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			if cur, ok := h.streams[streamID]; ok {
				if subCh, exists := cur.subs[subID]; exists {
					delete(cur.subs, subID)
					close(subCh)
				}
			}
			h.mu.Unlock()
		})
	}
	return ch, cancel
}

// HeadSeq returns the latest sequence number published on streamID.
func (h *EventHub) HeadSeq(streamID string) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st, ok := h.streams[streamID]; ok {
		return st.nextSeq
	}
	return 0
}

func (h *EventHub) getOrCreateStreamLocked(streamID string) *streamState {
	st, ok := h.streams[streamID]
	if !ok {
		st = &streamState{
			subs: make(map[uint64]chan EventFrame),
		}
		h.streams[streamID] = st
	}
	return st
}
