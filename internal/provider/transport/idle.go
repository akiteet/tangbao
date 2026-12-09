package transport

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// ErrStreamIdle identifies a provider response that stopped delivering bytes.
var ErrStreamIdle = errors.New("provider stream idle timeout")

// providerIdleReader bounds time spent waiting for each body read. The watchdog
// closes the body to unblock Read, including for clients that ignore context.
// Stream must close it when parsing ends to join the watchdog and stop its timer.
type providerIdleReader struct {
	ctx context.Context
	cancel context.CancelFunc
	body io.ReadCloser
	timeout time.Duration
	timer *time.Timer
	stop chan struct{}
	done chan struct{}
	bodyOnce sync.Once
	mu sync.Mutex
	readStarted time.Time
	reading bool
	timedOut bool
}

func newProviderIdleReader(ctx context.Context, cancel context.CancelFunc, body io.ReadCloser, timeout time.Duration) *providerIdleReader {
	if timeout <= 0 { timeout = 90 * time.Second }
	r := &providerIdleReader{
		ctx: ctx, cancel: cancel, body: body, timeout: timeout,
		timer: time.NewTimer(timeout), stop: make(chan struct{}), done: make(chan struct{}),
	}
	r.timer.Stop()
	go r.watch()
	return r
}

func (r *providerIdleReader) watch() {
	defer close(r.done)
	defer r.timer.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-r.ctx.Done():
			r.closeBody()
			return
		case <-r.timer.C:
			r.mu.Lock()
			if !r.reading {
				r.mu.Unlock()
				continue
			}
			remaining := r.timeout - time.Since(r.readStarted)
			if remaining > 0 {
				// A read may have reset the timer after this tick was queued.
				r.timer.Reset(remaining)
				r.mu.Unlock()
				continue
			}
			r.timedOut = r.ctx.Err() == nil
			r.mu.Unlock()
			r.cancel()
			r.closeBody()
			return
		}
	}
}

func (r *providerIdleReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	if r.timedOut { r.mu.Unlock(); return 0, ErrStreamIdle }
	if err := r.ctx.Err(); err != nil { r.mu.Unlock(); return 0, err }
	r.reading = true
	r.readStarted = time.Now()
	r.timer.Reset(r.timeout)
	r.mu.Unlock()
	n, err := r.body.Read(p)
	r.mu.Lock()
	r.reading = false
	r.timer.Stop()
	timedOut := r.timedOut
	r.mu.Unlock()
	if timedOut { return n, ErrStreamIdle }
	if r.ctx.Err() != nil { return n, r.ctx.Err() }
	return n, err
}

func (r *providerIdleReader) expired() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.timedOut
}

func (r *providerIdleReader) closeBody() {
	r.bodyOnce.Do(func() { r.body.Close() })
}

func (r *providerIdleReader) close() {
	close(r.stop)
	<-r.done
	r.closeBody()
}
