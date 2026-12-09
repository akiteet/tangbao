package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

type todoTool struct{}

func (todoTool) Name() string { return "todo" }
func (todoTool) Description() string {
	return "Replace the session task plan with the current checklist; update it as work progresses."
}
func (todoTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"object","properties":{"text":{"type":"string"},"status":{"type":"string","enum":["pending","in_progress","completed"]}},"required":["text","status"]}}},"required":["items"]}`)
}
func (todoTool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var req struct {
		Items []TodoItem `json:"items"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	if req.Items == nil {
		return "", errors.New("items required")
	}
	for _, item := range req.Items {
		if strings.TrimSpace(item.Text) == "" || (item.Status != "pending" && item.Status != "in_progress" && item.Status != "completed") {
			return "", errors.New("invalid todo item")
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if state := ToolState(ctx); state != nil && state.EmitPlan != nil {
		state.EmitPlan(req.Items)
	}
	data, err := json.Marshal(req.Items)
	return string(data), err
}

