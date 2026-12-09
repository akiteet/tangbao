package codehost

import (
	"context"
	"errors"
	"strings"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
)

func (s *Service) ListPendingApprovals(ctx context.Context, taskID string) ([]codedb.Approval, error) {
	if strings.TrimSpace(taskID) == "" {
		return s.db.ListPendingApprovals(ctx)
	}
	all, err := s.db.ListApprovalsByTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	var out []codedb.Approval
	for _, a := range all {
		if a.State == codedb.ApprovalPending {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *Service) ResolveApproval(ctx context.Context, approvalID, decision, actor string) (ResolveApprovalResult, error) {
	if s.approvals != nil {
		rec, err := s.approvals.ResolveWithActor(approvalID, decision, actor)
		res := ResolveApprovalResult{
			HostID: s.hostID,
			Record: rec,
		}
		if err != nil {
			switch {
			case errors.Is(err, approval.ErrAlreadyResolved):
				res.AlreadyResolved = true
			case errors.Is(err, approval.ErrApprovalExpired):
				res.Expired = true
			case errors.Is(err, approval.ErrApprovalCancelled):
				res.Cancelled = true
			}
			return res, err
		}
		return res, nil
	}

	// Headless DB-only fallback when no live approval.Service is attached.
	targetState := codedb.ApprovalApproved
	switch strings.TrimSpace(decision) {
	case "reject", "deny", "reject_once", "reject_always":
		targetState = codedb.ApprovalRejected
	}
	a, won, err := s.db.ResolveApprovalAtomic(ctx, approvalID, targetState, decision, actor, 0)
	if err != nil {
		return ResolveApprovalResult{}, err
	}
	rec := approval.Record{
		ID:          a.ID,
		TaskID:      a.TaskID,
		SessionID:   a.SessionID,
		RunID:       a.RunID,
		ToolCallID:  a.ToolCallID,
		ToolName:    a.ToolName,
		Title:       a.Title,
		Payload:     a.PayloadJSON,
		OptionsJSON: a.OptionsJSON,
		State:       approval.State(a.State),
		Decision:    a.Decision,
		ResolvedBy:  a.ResolvedBy,
		RequestedAt: a.RequestedAt,
		ResolvedAt:  a.ResolvedAt,
	}
	res := ResolveApprovalResult{
		HostID: s.hostID,
		Record: rec,
	}
	if !won {
		switch a.State {
		case codedb.ApprovalExpired:
			res.Expired = true
			return res, approval.ErrApprovalExpired
		case codedb.ApprovalCancelled:
			res.Cancelled = true
			return res, approval.ErrApprovalCancelled
		default:
			res.AlreadyResolved = true
			return res, approval.ErrAlreadyResolved
		}
	}
	return res, nil
}
