package approval_test

import (
	"sync"
	"testing"
	"time"

	"tangbao/internal/approval"
)

func TestServiceTimeoutDynamicAndConcurrent(t *testing.T) {
	svc := &approval.Service{}
	if got := svc.PermissionTimeout(); got != 120*time.Second {
		t.Fatalf("default PermissionTimeout() = %v, want 120s", got)
	}

	svc.SetTimeout(10 * time.Minute)
	if got := svc.PermissionTimeout(); got != 10*time.Minute {
		t.Fatalf("PermissionTimeout() after SetTimeout(10m) = %v, want 10m", got)
	}

	svc.SetTimeout(0)
	if got := svc.PermissionTimeout(); got != 120*time.Second {
		t.Fatalf("PermissionTimeout() after reset(0) = %v, want 120s", got)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				svc.SetTimeout(time.Duration(n+j+1) * time.Second)
			}
		}(i)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if d := svc.PermissionTimeout(); d <= 0 {
					t.Errorf("non-positive timeout %v", d)
				}
			}
		}()
	}
	wg.Wait()
}
