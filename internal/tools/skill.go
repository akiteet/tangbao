package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type loadSkillTool struct{ goToolRoot }

func (loadSkillTool) Name() string { return "load_skill" }

func (loadSkillTool) Description() string {
	return "Load the full SKILL.md instructions for an available skill by name before following its workflow."
}

func (loadSkillTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Exact name of the skill from the available skills list"}},"required":["name"]}`)
}

func (t loadSkillTool) Run(_ context.Context, input json.RawMessage) (string, error) {
	if t.workspace.LoadSkill == nil {
		return "", errors.New("skill loader unavailable")
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(input, &req); err != nil {
		return "", err
	}
	name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Name), "/"))
	if name == "" {
		return "", errors.New("skill name is required")
	}
	content, path, err := t.workspace.LoadSkill(name)
	if err != nil {
		return "", err
	}
	if path != "" {
		return fmt.Sprintf("Skill: %s\nPath: %s\n\n%s", name, path, content), nil
	}
	return content, nil
}
