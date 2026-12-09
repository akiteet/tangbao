package events

import "sync"

const QueueLimit = 256

// Dispatcher delivers events asynchronously to subscribers of one task stream.
// Publishing and detaching never wait for a delivery callback. Publishers and
// subscribers treat event payloads as immutable after publication.
type Dispatcher struct {
	mu sync.Mutex
	watchers map[uint64]map[*subscription]struct{}
}

type queuedEvent struct {
	event Event
	size int
}

type subscription struct {
	queue []queuedEvent
	bytes int
	wake chan struct{}
	done chan struct{}
	closed bool
}

func (d *Dispatcher) Subscribe(key uint64, sink func(Event) error, onClose func(), initial *Event) func() {
	w := &subscription{wake: make(chan struct{}, 1), done: make(chan struct{})}
	d.mu.Lock()
	if d.watchers == nil { d.watchers = make(map[uint64]map[*subscription]struct{}) }
	if d.watchers[key] == nil { d.watchers[key] = make(map[*subscription]struct{}) }
	d.watchers[key][w] = struct{}{}
	if initial != nil { w.enqueue(*initial, Size(*initial)) }
	d.mu.Unlock()
	detach := func() {
		d.mu.Lock()
		d.remove(key, w)
		d.mu.Unlock()
	}
	go func() {
		defer close(w.done)
		if onClose != nil { defer onClose() }
		defer detach()
		for {
			d.mu.Lock()
			if w.closed {
				d.mu.Unlock()
				return
			}
			if len(w.queue) == 0 {
				d.mu.Unlock()
				<-w.wake
				continue
			}
			next := w.queue[0]
			w.queue[0] = queuedEvent{}
			w.queue = w.queue[1:]
			w.bytes -= next.size
			d.mu.Unlock()
			if sink(next.event) != nil { return }
		}
	}()
	return detach
}

func (w *subscription) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *subscription) enqueue(event Event, size int) {
	w.queue = append(w.queue, queuedEvent{event: event, size: size})
	w.bytes += size
	w.signal()
}

func (d *Dispatcher) remove(key uint64, w *subscription) {
	w.closed, w.queue, w.bytes = true, nil, 0
	delete(d.watchers[key], w)
	if len(d.watchers[key]) == 0 { delete(d.watchers, key) }
	w.signal()
}

// Publish coalesces backlogged events into a checkpoint built only when needed.
func (d *Dispatcher) Publish(key uint64, event Event, checkpoint func() Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.watchers[key]) == 0 { return }
	if event.Payload == nil { event = checkpoint() }
	size := Size(event)
	var replacement Event
	var replacementSize int
	if event.Type == EventTaskCheckpoint {
		replacement, replacementSize = event, size
	}
	for w := range d.watchers[key] {
		n := len(w.queue)
		if w.bytes+size > RetainedBytes || n >= QueueLimit ||
			(event.Type == EventTaskCheckpoint && n > 0 && w.queue[n-1].event.Type == EventTaskCheckpoint) {
			if replacement.Payload == nil {
				replacement = checkpoint()
				replacementSize = Size(replacement)
			}
			clear(w.queue)
			w.queue = w.queue[:0]
			w.bytes = 0
			w.enqueue(replacement, replacementSize)
		} else {
			w.enqueue(event, size)
		}
	}
}

// Close detaches matching subscribers and returns the callbacks still draining.
func (d *Dispatcher) Close(key uint64) []<-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	var done []<-chan struct{}
	for id, watchers := range d.watchers {
		if key != 0 && id != key { continue }
		for w := range watchers {
			done = append(done, w.done)
			d.remove(id, w)
		}
	}
	return done
}
