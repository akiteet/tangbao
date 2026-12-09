package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangbao/agent/dialect"
)

type idleRoundTripper func(*http.Request) (*http.Response, error)

func (f idleRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type idleTestBody struct {
	*io.PipeReader
	started chan struct{}
	startOnce sync.Once
	closed atomic.Bool
	onClose func()
}

func (b *idleTestBody) Read(p []byte) (int, error) {
	b.startOnce.Do(func() { close(b.started) })
	return b.PipeReader.Read(p)
}

func (b *idleTestBody) Close() error {
	b.closed.Store(true)
	if b.onClose != nil { b.onClose() }
	return b.PipeReader.Close()
}

func idleTestConfig(t *testing.T, timeout time.Duration) (Config, *idleTestBody, *io.PipeWriter, *atomic.Int32) {
	t.Helper()
	reader, writer := io.Pipe()
	body := &idleTestBody{PipeReader: reader, started: make(chan struct{})}
	requests := &atomic.Int32{}
	// Bound failures without relying on the watchdog under test to unblock Read.
	fallback := time.AfterFunc(3*time.Second, func() { reader.Close() })
	t.Cleanup(func() { fallback.Stop(); reader.Close(); writer.Close() })
	config := Config{
		Kind: "chat-completions", BaseURL: "https://provider.invalid/stream", IdleTimeout: timeout,
		Client: &http.Client{Transport: idleRoundTripper(func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: body, Header: http.Header{"Content-Type":[]string{"text/event-stream"}}}, nil
		})},
	}
	return config, body, writer, requests
}

func idleStream(config Config, ctx context.Context, emit func(dialect.Event) error) error {
	return config.Stream(ctx, dialect.Request{Model: "m", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}, "", 0, emit)
}

func TestProviderStreamIdlePausesDuringConsumerBackpressure(t *testing.T) {
	config, body, writer, requests := idleTestConfig(t, 40*time.Millisecond)
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n")
		if err == nil {
			<-release
			_, err = io.WriteString(writer, "data: {\"choices\":[{\"delta\":{\"content\":\"second\"}}]}\n\n"+terminalFixture("chat-completions"))
		}
		if err == nil { err = writer.Close() }
		written <- err
	}()
	result := make(chan error, 1)
	var text strings.Builder
	go func() {
		result <- idleStream(config, context.Background(), func(event dialect.Event) error {
			if event.Kind == dialect.KindText {
				text.WriteString(event.Text)
				if event.Text == "first" { close(entered); <-release }
			}
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(3*time.Second): t.Fatal("first delta was not emitted")
	}
	time.Sleep(120*time.Millisecond)
	closedEarly := body.closed.Load()
	unblock()
	select {
	case err := <-result:
		if err != nil { t.Errorf("stream failed after consumer resumed: %v", err) }
	case <-time.After(3*time.Second): t.Fatal("stream did not finish")
	}
	if err := <-written; err != nil { t.Errorf("provider write failed: %v", err) }
	if closedEarly { t.Error("watchdog closed body while consumer was blocked") }
	if text.String() != "firstsecond" { t.Errorf("text = %q, want firstsecond", text.String()) }
	if requests.Load() != 1 { t.Errorf("requests = %d, want 1", requests.Load()) }
}

func TestProviderStreamIdleTimeout(t *testing.T) {
	for _, kind := range []string{"chat-completions", "messages", "responses"} {
		t.Run(kind, func(t *testing.T) {
			config, body, _, requests := idleTestConfig(t, 30*time.Millisecond)
			config.Kind = kind
			err := idleStream(config, context.Background(), func(dialect.Event) error { return nil })
			if !errors.Is(err, ErrStreamIdle) || err.Error() != "provider stream idle timeout" {
				t.Fatalf("error = %v, want provider stream idle timeout", err)
			}
			if !body.closed.Load() { t.Fatal("idle timeout did not close response body") }
			if requests.Load() != 1 { t.Fatalf("requests = %d, want 1", requests.Load()) }
		})
	}
}

func TestProviderStreamIdleAfterDeltaNoRetry(t *testing.T) {
	config, body, writer, requests := idleTestConfig(t, 50*time.Millisecond)
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		written <- err
	}()
	var text strings.Builder
	err := idleStream(config, context.Background(), func(event dialect.Event) error {
		if event.Kind == dialect.KindText { text.WriteString(event.Text) }
		return nil
	})
	if writeErr := <-written; writeErr != nil { t.Fatal(writeErr) }
	if !errors.Is(err, ErrStreamIdle) { t.Fatalf("error = %v, want idle timeout", err) }
	if text.String() != "partial" { t.Fatalf("text = %q, want partial", text.String()) }
	if !body.closed.Load() { t.Fatal("response body not closed") }
	if requests.Load() != 1 { t.Fatalf("requests = %d, want no retry after delta", requests.Load()) }
}

func TestProviderStreamIdleResetOnBytes(t *testing.T) {
	config, body, writer, _ := idleTestConfig(t, 150*time.Millisecond)
	written := make(chan error, 1)
	go func() {
		// No complete SSE frame arrives until the end. Raw byte progress must
		// keep the request alive well beyond one idle interval.
		for _, b := range []byte(": keepalive keepalive keepalive\n\n") {
			if _, err := writer.Write([]byte{b}); err != nil { written <- err; return }
			time.Sleep(15*time.Millisecond)
		}
		if _, err := writer.Write([]byte(terminalFixture("chat-completions"))); err != nil { written <- err; return }
		written <- writer.Close()
	}()
	err := idleStream(config, context.Background(), func(dialect.Event) error { return nil })
	if writeErr := <-written; writeErr != nil { t.Fatal(writeErr) }
	if err != nil { t.Fatalf("continuously active stream failed: %v", err) }
	if !body.closed.Load() { t.Fatal("completed response body not closed") }
}

func TestProviderStreamIdleContextCancellation(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "cancel"
		if deadline { name = "deadline" }
		t.Run(name, func(t *testing.T) {
			config, body, _, requests := idleTestConfig(t, time.Second)
			ctx, cancel := context.WithCancel(context.Background())
			want := context.Canceled
			if deadline {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 30*time.Millisecond)
				want = context.DeadlineExceeded
			}
			defer cancel()
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				select {
				case <-body.started:
					if !deadline { cancel() }
				case <-ctx.Done():
				}
			}()
			err := idleStream(config, ctx, func(dialect.Event) error { return nil })
			<-stopped
			if !errors.Is(err, want) { t.Fatalf("error = %v, want %v", err, want) }
			if !body.closed.Load() { t.Fatal("context cancellation did not close response body") }
			if requests.Load() != 1 { t.Fatalf("requests = %d, want 1", requests.Load()) }
		})
	}
}

func TestProviderStreamIdleContextWinsTimeout(t *testing.T) {
	config, body, _, _ := idleTestConfig(t, 30*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Make caller cancellation observable while the idle watchdog closes the
	// body. Even when both causes are present, the caller's error wins.
	body.onClose = cancel
	err := idleStream(config, ctx, func(dialect.Event) error { return nil })
	if !errors.Is(err, context.Canceled) { t.Fatalf("error = %v, want context canceled", err) }
	if !body.closed.Load() { t.Fatal("response body not closed") }
}
