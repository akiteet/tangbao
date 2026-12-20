package main

import (
	"log"
	"sync"
	"sync/atomic"
	"time"
)

const defaultShutdownTimeout = 4 * time.Second

// applicationLifecycle coordinates engine and storage shutdown and owns the
// single terminal quit-vs-relaunch transition.
// The deadline also bounds a blocked channel close or persistence operation.
type applicationLifecycle struct {
	once        sync.Once
	ready       atomic.Bool
	relaunch    atomic.Bool
	done        chan struct{}
	closeEngine func() error
	quitFn      func()
	relaunchFn  func()
	timeout     time.Duration

	mu         sync.Mutex
	dispatched bool
	relaunched bool
}

func newApplicationLifecycle(closeEngine func() error, quitFn, relaunchFn func()) *applicationLifecycle {
	return &applicationLifecycle{
		closeEngine: closeEngine,
		quitFn:      quitFn,
		relaunchFn:  relaunchFn,
		done:        make(chan struct{}),
		timeout:     defaultShutdownTimeout,
	}
}

func (l *applicationLifecycle) start() {
	l.once.Do(func() {
		go func() {
			deadline := time.NewTimer(l.timeout)
			defer deadline.Stop()
			finished := make(chan error, 1)
			go func() { finished <- shutdown(l.closeEngine) }()
			select {
			case err := <-finished:
				if err != nil {
					log.Printf("shutdown incomplete: %v", err)
				}
			case <-deadline.C:
				log.Print("shutdown incomplete: deadline exceeded")
			}
			l.ready.Store(true)
			close(l.done)

			l.mu.Lock()
			l.dispatched = true
			wantRelaunch := l.relaunch.Load()
			if wantRelaunch {
				l.relaunched = true
			}
			l.mu.Unlock()

			if wantRelaunch {
				l.invokeRelaunch()
			} else if l.quitFn != nil {
				l.quitFn()
			}
		}()
	})
}

// requestRelaunch records relaunch intent and starts shutdown without blocking
// the caller (safe to invoke from the UI thread). If shutdown is already in
// progress or quit was already dispatched, relaunch is still honored once
// shutdown completes.
func (l *applicationLifecycle) requestRelaunch() {
	l.mu.Lock()
	l.relaunch.Store(true)
	callNow := l.dispatched && !l.relaunched
	if callNow {
		l.relaunched = true
	}
	l.mu.Unlock()

	if callNow {
		l.invokeRelaunch()
		return
	}
	l.start()
}

func (l *applicationLifecycle) invokeRelaunch() {
	if l.relaunchFn != nil {
		l.relaunchFn()
	} else if l.quitFn != nil {
		l.quitFn()
	}
}
