package main

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestApplicationLifecycleIsAsyncAndBounded(t *testing.T) {
    release := make(chan struct{})
    quit := make(chan struct{}, 1)
    var calls atomic.Int32
    lifecycle := newApplicationLifecycle(func() error { calls.Add(1); <-release; return nil }, func() { quit <- struct{}{} }, nil)
    lifecycle.timeout = 30 * time.Millisecond
    lifecycle.start()
    lifecycle.start()
    select { case <-lifecycle.done: case <-time.After(time.Second): t.Fatal("shutdown exceeded deadline") }
    select { case <-quit: case <-time.After(time.Second): t.Fatal("quit was not requested") }
    if !lifecycle.ready.Load() || calls.Load() != 1 { t.Fatalf("ready=%v calls=%d", lifecycle.ready.Load(), calls.Load()) }
    close(release)
}
