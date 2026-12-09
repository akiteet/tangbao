package acp

import (
	"context"
	"errors"
)

// SyncNotifications finishes delivery of protocol events received before the last reply.
func (c *Client) SyncNotifications() error { return c.waitPromptNotifications() }

type CatalogModel struct {
	Model                     string `json:"model"`
	DisplayName               string `json:"displayName"`
	Description               string `json:"description"`
	SupportedReasoningEfforts []struct {
		ReasoningEffort string `json:"reasoningEffort"`
	} `json:"supportedReasoningEfforts"`
}

// CodexModels reads the account-visible model catalog over app-server stdio.
func (c *Client) CodexModels(ctx context.Context) ([]CatalogModel, error) {
	if err := c.request(ctx, "initialize", map[string]any{"clientInfo": ClientInfo{Name: "tangbao", Version: "1"}}, nil); err != nil {
		return nil, err
	}
	if err := c.write(ctx, map[string]any{"method": "initialized"}); err != nil {
		return nil, err
	}
	var models []CatalogModel
	seen := make(map[string]bool)
	params := map[string]any{}
	for {
		var page struct {
			Data []CatalogModel `json:"data"`
			Next *string        `json:"nextCursor"`
		}
		if err := c.request(ctx, "model/list", params, &page); err != nil {
			return nil, err
		}
		if page.Data == nil {
			return nil, errors.New("model/list returned no data")
		}
		for _, m := range page.Data {
			if m.Model == "" {
				return nil, errors.New("model/list returned an empty model identifier")
			}
		}
		models = append(models, page.Data...)
		if page.Next == nil {
			return models, nil
		}
		if seen[*page.Next] {
			return nil, errors.New("model/list repeated its cursor")
		}
		seen[*page.Next] = true
		params["cursor"] = *page.Next
	}
}
