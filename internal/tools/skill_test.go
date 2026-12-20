package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestLoadSkillToolRegistrationAndExecution(t *testing.T) {
	root := t.TempDir()

	// Omitted when Workspace.LoadSkill is nil.
	regWithout, err := NewWorkspaceRegistry(root, Workspace{}, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range regWithout.Specs() {
		if spec.Name == "load_skill" {
			t.Fatal("did not expect load_skill when Workspace.LoadSkill is nil")
		}
	}

	// Registered and executable when Workspace.LoadSkill is configured.
	var seenName string
	regWith, err := NewWorkspaceRegistry(root, Workspace{
		LoadSkill: func(name string) (string, string, error) {
			seenName = name
			if name == "disabled-skill" {
				return "", "", errors.New(`skill "disabled-skill" is disabled for this companion`)
			}
			return "# Skill " + name + "\nDo the work.", "/tmp/skills/" + name + "/SKILL.md", nil
		},
	}, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := regWith.Get("load_skill")
	if !ok {
		t.Fatal("expected load_skill to be registered")
	}
	out, err := tool.Run(context.Background(), json.RawMessage(`{"name":" /web-summary "}`))
	if err != nil {
		t.Fatal(err)
	}
	if seenName != "web-summary" || !strings.Contains(out, "Skill: web-summary") || !strings.Contains(out, "Do the work.") {
		t.Fatalf("unexpected load_skill output (seen=%q):\n%s", seenName, out)
	}
	if errOut, err := tool.Run(context.Background(), json.RawMessage(`{"name":"/"}`)); err != nil || !strings.Contains(errOut, "skill name is required") {
		t.Fatalf("expected empty slash name error output, got out=%q err=%v", errOut, err)
	}
	if errOut, err := tool.Run(context.Background(), json.RawMessage(`{"name":"/disabled-skill"}`)); err != nil || !strings.Contains(errOut, "disabled for this companion") {
		t.Fatalf("expected propagated disabled error output, got out=%q err=%v", errOut, err)
	}
}
