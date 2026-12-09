package main

import (
    "log"
    "sync"
    "sync/atomic"
    "time"
)

// applicationLifecycle coordinates engine and storage shutdown.
// The deadline also bounds a blocked channel close or persistence operation.
type applicationLifecycle struct {
    once sync.Once
    ready atomic.Bool
    done chan struct{}
    closeEngine func() error
    quit func()
    timeout time.Duration
}

func newApplicationLifecycle(closeEngine func() error, quit func()) *applicationLifecycle {
    return &applicationLifecycle{closeEngine: closeEngine, quit: quit, done: make(chan struct{}), timeout: 11 * time.Second}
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
                if err != nil { log.Printf("shutdown incomplete: %v", err) }
            case <-deadline.C:
                log.Print("shutdown incomplete: deadline exceeded")
            }
            l.ready.Store(true)
            close(l.done)
            l.quit()
        }()
    })
}
