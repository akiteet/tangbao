package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestApplicationLifecycleDefaultTimeoutAndFastCompletion(t *testing.T) {
	quit := make(chan struct{}, 1)
	var relaunchCalls atomic.Int32
	var calls atomic.Int32
	lifecycle := newApplicationLifecycle(func() error {
		calls.Add(1)
		return nil
	}, func() {
		quit <- struct{}{}
	}, func() {
		relaunchCalls.Add(1)
	})

	if lifecycle.timeout != 4*time.Second {
		t.Fatalf("default timeout = %v, want 4s", lifecycle.timeout)
	}

	start := time.Now()
	lifecycle.start()
	select {
	case <-lifecycle.done:
	case <-time.After(time.Second):
		t.Fatal("fast shutdown did not complete promptly")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("fast shutdown took %v, expected prompt completion", elapsed)
	}
	select {
	case <-quit:
	case <-time.After(time.Second):
		t.Fatal("quit was not requested")
	}
	if !lifecycle.ready.Load() || calls.Load() != 1 || relaunchCalls.Load() != 0 {
		t.Fatalf("ready=%v calls=%d relaunchCalls=%d", lifecycle.ready.Load(), calls.Load(), relaunchCalls.Load())
	}
}

func TestLifecycleRequestRelaunchCallsRelaunchNotQuit(t *testing.T) {
	closeEntered := make(chan struct{})
	releaseClose := make(chan struct{})
	relaunchDone := make(chan struct{}, 1)
	var closeCalls, quitCalls, relaunchCalls atomic.Int32
	var readyAtRelaunch atomic.Bool
	var closeCountAtRelaunch atomic.Int32

	var lifecycle *applicationLifecycle
	lifecycle = newApplicationLifecycle(func() error {
		closeCalls.Add(1)
		close(closeEntered)
		<-releaseClose
		return nil
	}, func() {
		quitCalls.Add(1)
	}, func() {
		readyAtRelaunch.Store(lifecycle.ready.Load())
		closeCountAtRelaunch.Store(closeCalls.Load())
		relaunchCalls.Add(1)
		relaunchDone <- struct{}{}
	})

	// requestRelaunch must not block the caller (UI thread safe) while closeEngine runs.
	returned := make(chan struct{})
	go func() {
		lifecycle.requestRelaunch()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("requestRelaunch blocked while closeEngine was still running")
	}

	select {
	case <-closeEntered:
	case <-time.After(time.Second):
		t.Fatal("closeEngine was not started")
	}

	if relaunchCalls.Load() != 0 || quitCalls.Load() != 0 {
		t.Fatalf("relaunch/quit fired before closeEngine completed: relaunch=%d quit=%d", relaunchCalls.Load(), quitCalls.Load())
	}

	close(releaseClose)

	select {
	case <-relaunchDone:
	case <-time.After(time.Second):
		t.Fatal("relaunchFn was not invoked after closeEngine completed")
	}

	if !readyAtRelaunch.Load() {
		t.Fatal("lifecycle.ready must be true before relaunchFn is called so OnBeforeQuit does not PreventDefault")
	}
	if closeCountAtRelaunch.Load() != 1 {
		t.Fatalf("closeEngine calls at relaunch = %d, want 1", closeCountAtRelaunch.Load())
	}
	if quitCalls.Load() != 0 {
		t.Fatalf("quitFn calls = %d, want 0", quitCalls.Load())
	}
	if relaunchCalls.Load() != 1 {
		t.Fatalf("relaunchFn calls = %d, want 1", relaunchCalls.Load())
	}
}

func TestLifecycleConcurrentStartAndRequestRelaunch(t *testing.T) {
	t.Run("relaunch requested while closeEngine in flight", func(t *testing.T) {
		closeEntered := make(chan struct{})
		releaseClose := make(chan struct{})
		relaunchDone := make(chan struct{}, 1)
		var closeCalls, quitCalls, relaunchCalls atomic.Int32

		lifecycle := newApplicationLifecycle(func() error {
			closeCalls.Add(1)
			close(closeEntered)
			<-releaseClose
			return nil
		}, func() {
			quitCalls.Add(1)
		}, func() {
			relaunchCalls.Add(1)
			relaunchDone <- struct{}{}
		})

		lifecycle.start()
		select {
		case <-closeEntered:
		case <-time.After(time.Second):
			t.Fatal("closeEngine did not start")
		}

		lifecycle.requestRelaunch()
		close(releaseClose)

		select {
		case <-relaunchDone:
		case <-time.After(time.Second):
			t.Fatal("relaunchFn was not invoked")
		}
		if closeCalls.Load() != 1 || quitCalls.Load() != 0 || relaunchCalls.Load() != 1 {
			t.Fatalf("close=%d quit=%d relaunch=%d, want 1/0/1", closeCalls.Load(), quitCalls.Load(), relaunchCalls.Load())
		}
	})

	t.Run("relaunch requested after quit already dispatched", func(t *testing.T) {
		quitDone := make(chan struct{}, 1)
		relaunchDone := make(chan struct{}, 1)
		var closeCalls, quitCalls, relaunchCalls atomic.Int32

		lifecycle := newApplicationLifecycle(func() error {
			closeCalls.Add(1)
			return nil
		}, func() {
			quitCalls.Add(1)
			quitDone <- struct{}{}
		}, func() {
			relaunchCalls.Add(1)
			relaunchDone <- struct{}{}
		})

		lifecycle.start()
		select {
		case <-quitDone:
		case <-time.After(time.Second):
			t.Fatal("quitFn did not fire")
		}

		// Calling requestRelaunch after quit was already dispatched still honors relaunch once.
		lifecycle.requestRelaunch()
		lifecycle.requestRelaunch()
		select {
		case <-relaunchDone:
		case <-time.After(time.Second):
			t.Fatal("relaunchFn did not fire after quit dispatch")
		}
		if closeCalls.Load() != 1 || quitCalls.Load() != 1 || relaunchCalls.Load() != 1 {
			t.Fatalf("close=%d quit=%d relaunch=%d, want 1/1/1", closeCalls.Load(), quitCalls.Load(), relaunchCalls.Load())
		}
	})
}

func TestLifecycleIdempotentDuplicateTriggers(t *testing.T) {
	releaseClose := make(chan struct{})
	relaunchDone := make(chan struct{}, 4)
	var closeCalls, quitCalls, relaunchCalls atomic.Int32

	lifecycle := newApplicationLifecycle(func() error {
		closeCalls.Add(1)
		<-releaseClose
		return nil
	}, func() {
		quitCalls.Add(1)
	}, func() {
		relaunchCalls.Add(1)
		relaunchDone <- struct{}{}
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			lifecycle.requestRelaunch()
		}()
		go func() {
			defer wg.Done()
			lifecycle.start()
		}()
	}
	wg.Wait()
	close(releaseClose)

	select {
	case <-relaunchDone:
	case <-time.After(time.Second):
		t.Fatal("relaunchFn was not invoked")
	}
	// Duplicate triggers after completion must not double-close or double-invoke.
	lifecycle.start()
	lifecycle.requestRelaunch()

	if closeCalls.Load() != 1 {
		t.Fatalf("closeEngine calls = %d, want 1", closeCalls.Load())
	}
	if quitCalls.Load() != 0 {
		t.Fatalf("quitFn calls = %d, want 0", quitCalls.Load())
	}
	if relaunchCalls.Load() != 1 {
		t.Fatalf("relaunchFn calls = %d, want 1", relaunchCalls.Load())
	}
}

func TestRelaunchOnBeforeQuitContract(t *testing.T) {
	// Simulates mygo's App.Quit / App.Relaunch + OnBeforeQuit contract:
	// if OnBeforeQuit prevents default, mygo clears a.relaunch = false.
	var mu sync.Mutex
	var mygoRelaunch bool
	var mygoExited bool
	done := make(chan struct{}, 1)

	var lifecycle *applicationLifecycle
	onBeforeQuit := func() (prevented bool) {
		if !lifecycle.ready.Load() {
			lifecycle.start()
			return true
		}
		return false
	}
	mygoQuit := func() {
		mu.Lock()
		defer mu.Unlock()
		if onBeforeQuit() {
			return
		}
		mygoExited = true
		done <- struct{}{}
	}
	mygoRelaunchFn := func() {
		mu.Lock()
		defer mu.Unlock()
		mygoRelaunch = true
		if onBeforeQuit() {
			mygoRelaunch = false
			return
		}
		mygoExited = true
		done <- struct{}{}
	}

	var closeCalls atomic.Int32
	lifecycle = newApplicationLifecycle(func() error {
		closeCalls.Add(1)
		time.Sleep(10 * time.Millisecond)
		return nil
	}, mygoQuit, mygoRelaunchFn)

	// Hot-update "立即重启" / storage migration relaunch path:
	lifecycle.requestRelaunch()
	// Storage migration follows Relaunch with Quit; it must not cancel relaunch.
	lifecycle.start()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("simulated mygo exit did not occur")
	}

	mu.Lock()
	defer mu.Unlock()
	if !mygoExited || !mygoRelaunch {
		t.Fatalf("exited=%v relaunch=%v, want true/true", mygoExited, mygoRelaunch)
	}
	if closeCalls.Load() != 1 {
		t.Fatalf("closeCalls=%d, want 1", closeCalls.Load())
	}
}
