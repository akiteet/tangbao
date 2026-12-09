package approval

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestApprovalPermissionOptions(t *testing.T) {
	for _, tc := range []struct {
		decision string
		options map[string]string
		want string
	}{
		{"allow_once", map[string]string{"allow_once": "one"}, "one"},
		{"always_allow", map[string]string{"allow_always": "all"}, "all"},
		{"deny", map[string]string{"reject_once": "no", "reject_always": "never"}, "no"},
		{"deny", map[string]string{"reject_always": "never"}, "never"},
	} {
		t.Run(tc.decision+tc.want, func(t *testing.T) {
			svc := &Service{}
			got, err := svc.RequestPermission(context.Background(), tc.options, func(id string) {
				if err := svc.Resolve(id, "not-offered"); err == nil { t.Error("unoffered decision accepted") }
				if err := svc.Resolve(id, tc.decision); err != nil { t.Error(err) }
			})
			if err != nil || got != tc.want { t.Fatalf("got %q, %v; want %q", got, err, tc.want) }
		})
	}
}

func TestApprovalPermissionTimeoutCleansUp(t *testing.T) {
	svc := &Service{Timeout: time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), svc.PermissionTimeout())
	defer cancel()
	var id string
	_, err := svc.RequestPermission(ctx, map[string]string{"allow_once": "one"}, func(value string) { id = value })
	if !errors.Is(err, context.DeadlineExceeded) { t.Fatalf("got %v", err) }
	if err := svc.Resolve(id, "allow_once"); err == nil { t.Fatal("timed-out approval still resolvable") }
}

func TestApprovalRequestPermissionOptionsDynamicAndFallback(t *testing.T) {
	opts := []PermissionOption{
		{ID: "opt-once", Kind: "allow_once", Label: "Allow once"},
		{ID: "opt-session", Kind: "allow_always", Label: "Allow for session"},
		{ID: "opt-prefix", Kind: "allow_always", Label: "Allow command prefix"},
		{ID: "opt-deny", Kind: "reject_once", Label: "Reject once"},
		{ID: "opt-never", Kind: "reject_always", Label: "Always reject"},
	}

	for _, tc := range []struct {
		name     string
		decision string
		want     string
	}{
		{"exact second allow_always ID", "opt-prefix", "opt-prefix"},
		{"exact first allow_always ID", "opt-session", "opt-session"},
		{"exact reject_always ID", "opt-never", "opt-never"},
		{"legacy allow_once fallback", "allow_once", "opt-once"},
		{"legacy always_allow fallback", "always_allow", "opt-session"},
		{"legacy deny fallback", "deny", "opt-deny"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &Service{}
			got, err := svc.RequestPermissionOptions(context.Background(), opts, func(id string) {
				if err := svc.Resolve(id, "unknown-option-id"); !errors.Is(err, ErrDecisionNotOffered) {
					t.Errorf("unoffered decision err = %v, want ErrDecisionNotOffered", err)
				}
				if err := svc.Resolve(id, tc.decision); err != nil {
					t.Errorf("Resolve(%q) = %v", tc.decision, err)
				}
			})
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
