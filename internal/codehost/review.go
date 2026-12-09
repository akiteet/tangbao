package codehost

import (
	"context"
	"strings"

	"tangbao/internal/codedb"
)

func (s *Service) CreateReviewComment(ctx context.Context, req CreateReviewCommentReq) (codedb.ReviewComment, error) {
	return s.db.CreateReviewComment(ctx, codedb.ReviewComment{
		TaskID:      req.TaskID,
		SessionID:   req.SessionID,
		FilePath:    req.FilePath,
		Side:        req.Side,
		StartLine:   req.StartLine,
		EndLine:     req.EndLine,
		Snippet:     req.Snippet,
		SnippetHash: req.SnippetHash,
		Body:        req.Body,
		Source:      req.Source,
		Status:      req.Status,
	})
}

func (s *Service) UpdateReviewComment(ctx context.Context, req UpdateReviewCommentReq) (codedb.ReviewComment, error) {
	c, err := s.db.GetReviewComment(ctx, req.CommentID)
	if err != nil {
		return codedb.ReviewComment{}, err
	}
	if req.StartLine != nil {
		c.StartLine = *req.StartLine
	}
	if req.EndLine != nil {
		c.EndLine = *req.EndLine
	}
	if req.Snippet != nil {
		c.Snippet = *req.Snippet
	}
	if req.SnippetHash != nil {
		c.SnippetHash = *req.SnippetHash
	}
	if req.Body != nil {
		c.Body = *req.Body
	}
	if req.Status != nil {
		c.Status = *req.Status
	}
	c.UpdatedAt = 0
	if err := s.db.UpdateReviewComment(ctx, c); err != nil {
		return codedb.ReviewComment{}, err
	}
	return s.db.GetReviewComment(ctx, c.ID)
}

func (s *Service) ListReviewComments(ctx context.Context, taskID string) ([]codedb.ReviewComment, error) {
	return s.db.ListReviewCommentsByTask(ctx, taskID)
}

func (s *Service) MarkCommentsSent(ctx context.Context, commentIDs []string) error {
	sent := codedb.ReviewCommentStatusSent
	for _, id := range commentIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, err := s.UpdateReviewComment(ctx, UpdateReviewCommentReq{
			CommentID: id,
			Status:    &sent,
		}); err != nil {
			return err
		}
	}
	return nil
}
