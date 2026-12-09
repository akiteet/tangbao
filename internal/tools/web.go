package tools

import (
	"context"
	"encoding/json"
	"strings"

	"tangbao/internal/platform"
	"tangbao/internal/provider/transport"
)

type webSearchTool struct{ goToolRoot }

func (webSearchTool) Name() string { return "web_search" }
func (webSearchTool) Description() string {
	return "Search the public web for up-to-date information, documentation, repositories, or answers. Returns titles, URLs, and snippets."
}
func (webSearchTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":10}},"required":["query"]}`)
}
func (t webSearchTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	if ToolState(ctx) != nil {
		if msg, allowed, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "web_search", Command: strings.TrimSpace(req.Query)})); !allowed {
			return msg, err
		}
	}
	searchFn := t.workspace.WebSearch
	if searchFn == nil {
		searchFn = platform.SearchWeb
	}
	results, err := searchFn(ctx, req.Query, req.Limit)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(struct {
		Query   string                      `json:"query"`
		Results []transport.WebSearchResult `json:"results"`
	}{Query: req.Query, Results: results})
	return string(raw), err
}

type webFetchTool struct{ goToolRoot }

func (webFetchTool) Name() string { return "web_fetch" }
func (webFetchTool) Description() string {
	return "Fetch and read text content from a public http or https URL."
}
func (webFetchTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"},"maxChars":{"type":"integer","minimum":500,"maximum":60000}},"required":["url"]}`)
}
func (t webFetchTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		URL      string `json:"url"`
		MaxChars int    `json:"maxChars"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	if ToolState(ctx) != nil {
		if msg, allowed, err := t.approve(ctx, approvalPayload(ToolApprovalPayload{Tool: "web_fetch", Path: strings.TrimSpace(req.URL)})); !allowed {
			return msg, err
		}
	}
	fetchFn := t.workspace.WebFetch
	if fetchFn == nil {
		fetchFn = platform.FetchWebPage
	}
	res, err := fetchFn(ctx, req.URL, req.MaxChars)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(res)
	return string(raw), err
}
