package acphost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sync"
	"tangbao/acp"
	"testing"
	"time"
)

func TestSendACPModeReplyWaitsForNotifications(t *testing.T) {
	t.Setenv("TANGBAO_STARTUP_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		mode string
		code int
	}{{"plan", -32000}, {"unsupported", -32601}} {
		t.Run(test.mode, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			driver := acp.NewNotificationDriver(func(notification acp.Notification) {
				var params struct {
					Update struct {
						Kind string `json:"sessionUpdate"`
					} `json:"update"`
				}
				if json.Unmarshal(notification.Params, &params) == nil && params.Update.Kind == "current_mode_update" {
					close(entered)
					<-release
				}
			})
			client, err := acp.NewWithOptions(exe, []string{"-test.run=^TestACPStartupHelper$"}, nil, acp.NewOptions{NotificationHandler: driver.HandleNotification})
			if err != nil {
				t.Fatal(err)
			}
			driver.Client = client
			t.Cleanup(func() { unblock(); _ = client.Close() })
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := driver.SetMode(ctx, "s", test.mode)
				result <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("mode notification did not reach the callback")
			}
			// A second response proves the protocol reader remains free while
			// the earlier notification callback is blocked.
			if _, err := client.SetModel(ctx, "s", "a"); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-result:
				t.Fatalf("mode reply overtook its notification: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			unblock()
			select {
			case err := <-result:
				var rpcErr *acp.RPCError
				if !errors.As(err, &rpcErr) || rpcErr.Code != test.code {
					t.Fatalf("mode error = %v; want RPC code %d", err, test.code)
				}
			case <-ctx.Done():
				t.Fatal("mode reply did not finish after notification callback")
			}
		})
	}
}

func TestSendImagesInvalidRejectsWithoutLeakingRequests(t *testing.T) {
	session := &acpSession{client: &acp.Client{}}
	service := &Service{sessions: map[string]*acpSession{"tab": session}}
	err := service.sendWithImages("tab", "hello", []string{"nonexistent-image-path"}, wire.Sink(func(frame AgentUpdateFrame) error {
		t.Fatalf("invalid image emitted a frame: %+v", frame)
		return nil
	}), true)
	if err == nil {
		t.Fatalf("expected invalid image send to fail")
	}
	if session.activeRequests != 0 {
		t.Fatalf("active request leaked: %d", session.activeRequests)
	}
}

func TestSendACPModeBarrierOutlivesRequestContext(t *testing.T) {
	t.Setenv("TANGBAO_STARTUP_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	driver := acp.NewNotificationDriver(func(notification acp.Notification) {
		var params struct {
			Update struct {
				Kind string `json:"sessionUpdate"`
			} `json:"update"`
		}
		if json.Unmarshal(notification.Params, &params) == nil && params.Update.Kind == "current_mode_update" {
			close(entered)
			<-release
		}
	})
	client, err := acp.NewWithOptions(exe, []string{"-test.run=^TestACPStartupHelper$"}, nil, acp.NewOptions{NotificationHandler: driver.HandleNotification})
	if err != nil {
		t.Fatal(err)
	}
	driver.Client = client
	t.Cleanup(func() { unblock(); _ = client.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := driver.SetMode(ctx, "s", "plan"); result <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("notification did not arrive")
	}
	// A subsequent response ensures the reader has received the mode reply.
	if _, err := client.SetModel(context.Background(), "s", "a"); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-result:
		t.Fatalf("returned before callback finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	select {
	case err := <-result:
		var rpcErr *acp.RPCError
		if !errors.Is(err, context.Canceled) && (!errors.As(err, &rpcErr) || rpcErr.Code != -32000) {
			t.Fatalf("mode error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("mode did not finish")
	}
}

func TestACPSessionCapabilities(t *testing.T) {
	for _, test := range []struct {
		name      string
		session   *acpSession
		canResume bool
	}{
		{"ACP with load", &acpSession{client: &acp.Client{}, loadSession: true}, true},
		{"ACP without load", &acpSession{client: &acp.Client{}}, false},
		{"unknown", &acpSession{loadSession: true}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := &Service{sessions: map[string]*acpSession{"session": test.session}}
			canResume, err := service.CanResume("session")
			if err != nil || canResume != test.canResume {
				t.Fatalf("CanResume = %v, %v; want %v", canResume, err, test.canResume)
			}
			if !test.canResume {
				if err := service.Load("session"); err == nil || err.Error() != "agent does not support session loading" {
					t.Fatalf("unsupported Load = %v", err)
				}
			}
		})
	}
}

func TestSendUnknownSessionRejectsWithoutFrames(t *testing.T) {
	session := &acpSession{}
	service := &Service{sessions: map[string]*acpSession{"session": session}}
	for _, images := range [][]string{nil, {"image"}} {
		err := service.sendWithImages("session", "hello", images, wire.Sink(func(frame AgentUpdateFrame) error {
			t.Fatalf("unknown session emitted a frame: %+v", frame)
			return nil
		}), true)
		if err == nil || err.Error() != "unknown engine session" {
			t.Fatalf("unknown session send = %v", err)
		}
		if session.activeRequests != 0 {
			t.Fatalf("unknown session leaked an active request: %d", session.activeRequests)
		}
	}
}

func TestEmitterDropsEventsWithoutSink(t *testing.T) {
	var emitter Emitter[[]byte]
	if _, exists := reflect.TypeOf((*Emitter[[]byte])(nil)).Elem().FieldByName("pending"); exists {
		t.Fatal("emitter retains a pending queue")
	}
	delivered := 0
	for i := 0; i < 10000; i++ {
		emitter.Emit(make([]byte, 1024), func(v []byte) []byte { return v }, func() bool { return false }, func([]byte, func([]byte) error) { delivered++ })
	}
	if delivered != 0 {
		t.Fatalf("delivered %d events without a sink", delivered)
	}
	emitter.Adopt(func([]byte) error { return nil }, false, false, false, func([]byte, func([]byte) error) { delivered++ })
	if delivered != 0 {
		t.Fatalf("adoption replayed %d discarded events", delivered)
	}
	emitter.Emit([]byte("new"), func(v []byte) []byte { return v }, func() bool { return false }, func(v []byte, sink func([]byte) error) {
		delivered++
		if string(v) != "new" || sink == nil {
			t.Errorf("unexpected new event or sink: %q", v)
		}
	})
	if delivered != 1 {
		t.Fatalf("delivered %d new events", delivered)
	}
}

func TestEmitterEmitDoesNotHoldLockDuringDelivery(t *testing.T) {
	var emitter Emitter[int]
	emitter.SetSink(func(int) error { return nil })
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		emitter.Emit(1, func(v int) int { return v }, func() bool { return false }, func(int, func(int) error) {
			close(entered)
			<-release
		})
	}()
	<-entered
	cleared := make(chan struct{})
	go func() { emitter.ClearSink(0); close(cleared) }()
	select {
	case <-cleared:
	case <-time.After(time.Second):
		close(release)
		<-done
		t.Fatal("delivery held emitter lock")
	}
	close(release)
	<-done
}
