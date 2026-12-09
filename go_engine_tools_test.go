package main

import ("encoding/json"; "sync"; "testing")

// autoResolve returns an ApprovalService whose frame sink resolves the first
// pending approval with the given decision as soon as it appears. It captures
// every emitted frame for assertions.
func autoResolve(t *testing.T, decision string) (*ApprovalService, *[]ApprovalFrame) {
	t.Helper()
	var mu sync.Mutex
	var frames []ApprovalFrame
	var svc *ApprovalService
	svc = &ApprovalService{Send: func(raw string) error {
		var f ApprovalFrame
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			return err
		}
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
		if f.State == "pending_approval" {
			go func(id string) { _ = svc.Resolve(id, decision) }(f.ID)
		}
		return nil
	}}
	return svc, &frames
}

