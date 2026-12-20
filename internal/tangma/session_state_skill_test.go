package tangma

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tangbao/agent"
	"tangbao/internal/memory"
	"tangbao/internal/resources"
)

type turnSyncProvider struct {
	mu       sync.Mutex
	turn     int
	entered1 chan struct{}
	release1 chan struct{}
}

func (p *turnSyncProvider) Complete(ctx context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	p.mu.Lock()
	p.turn++
	turn := p.turn
	p.mu.Unlock()

	if turn == 1 {
		select {
		case <-p.entered1:
		default:
			close(p.entered1)
		}
		select {
		case <-p.release1:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := emit(agent.Frame{Type: agent.FrameDelta, Text: "ok"}); err != nil {
		return nil, err
	}
	return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
}

func TestRefreshSessionSkillsDuringBusyTurnAppliesAfterFinishAndNextTurn(t *testing.T) {
	dir := t.TempDir()
	eng, err := memory.Open(dir, nil, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	skillSvc := &resources.Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return map[string]any{}, nil },
	}
	if _, err := skillSvc.SaveSkill("global", "", "alpha-skill", "Alpha skill desc", "alpha body", false); err != nil {
		t.Fatal(err)
	}
	if _, err := skillSvc.SaveSkill("global", "", "beta-skill", "Beta skill desc", "beta body", false); err != nil {
		t.Fatal(err)
	}

	companionDir := filepath.Join(dir, "companions", "coder")
	if err := os.MkdirAll(filepath.Join(companionDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	personaPath := filepath.Join(companionDir, "persona.md")
	writePersona := func(disabled ...string) {
		t.Helper()
		content, err := FormatCompanionPersona(CompanionSpec{
			Slug:           "coder",
			Name:           "Coder",
			DisabledSkills: disabled,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(personaPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Start with beta-skill disabled for coder.
	writePersona("beta-skill")

	memSess, err := eng.StartSession("coder", memory.SessionKindCompanion, "main.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memSess.LogPath(), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	syncProv := &turnSyncProvider{
		entered1: make(chan struct{}),
		release1: make(chan struct{}),
	}
	var seenPrompts []string
	var promptMu sync.Mutex

	svc := NewService(Deps{
		StateDir: dir,
		Memory:   eng,
		Start: StartDeps{
			StateDir:          dir,
			SettingsAvailable: true,
			ResolveProjectPath: func(project string) (string, error) {
				return project, nil
			},
			ProjectInstructions: func(string) (string, error) { return "", nil },
			GlobalInstructions:  func() (string, error) { return "", nil },
			CompanionResources: func(id, slug string, disabled []string) (any, error) {
				set, err := skillSvc.CodeResourcesForCompanion(id, slug)
				if err != nil {
					return nil, err
				}
				return resources.FilterCodeResources(set, disabled), nil
			},
			LoadSkill: func(id, slug, name string, disabled []string) (string, string, error) {
				return skillSvc.GetSkillContentForCompanion(id, slug, name, disabled)
			},
			ComposeCompanionPrompt: func(name, slug, global, project string, names []string, res any) string {
				return resources.ComposeCompanionPromptWithTools(name, slug, global, project, names, res.(resources.CodeResourceSet))
			},
		},
	})

	tabID := "companion:coder:main"
	a := &agent.Session{Provider: syncProv, Tools: &agent.Registry{}}
	initialSet, err := skillSvc.CodeResourcesForCompanion("", "coder")
	if err != nil {
		t.Fatal(err)
	}
	initialRes := resources.FilterCodeResources(initialSet, []string{"beta-skill"})
	initialPrompt := resources.ComposeCompanionPromptWithTools("Coder", "coder", "", "", nil, initialRes)
	if err := svc.Register(tabID, StartedSession{
		Agent:          a,
		Prompt:         initialPrompt,
		companion:          "coder",
		companionName:      "Coder",
		chat:           "main",
		memory:         memSess,
		path:           memSess.LogPath(),
		startDeps:      svc.Deps.Start,
		disabledSkills: []string{"beta-skill"},
	}); err != nil {
		t.Fatal(err)
	}

	turnDeps := svc.Deps
	turnDeps.SetSystemPrompt = func(prompt string) {
		promptMu.Lock()
		seenPrompts = append(seenPrompts, prompt)
		promptMu.Unlock()
	}

	turn1Done := make(chan error, 1)
	go func() {
		turn1Done <- svc.SendMessage(tabID, agent.Message{Content: "turn 1"}, turnDeps)
	}()

	select {
	case <-syncProv.entered1:
	case <-time.After(3 * time.Second):
		t.Fatal("turn 1 never entered provider")
	}

	// While turn 1 is running (busy), enable beta-skill and disable alpha-skill on disk and call RefreshSessionSkills.
	writePersona("alpha-skill")
	if err := svc.RefreshSessionSkills(tabID); err != nil {
		close(syncProv.release1)
		t.Fatalf("RefreshSessionSkills during busy turn failed: %v", err)
	}

	// Complete turn 1.
	close(syncProv.release1)
	select {
	case err := <-turn1Done:
		if err != nil {
			t.Fatalf("turn 1 failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("turn 1 did not finish")
	}

	// Wait briefly for the post-turn deferred refresh goroutine to apply.
	sess, err := svc.session(tabID)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sess.configMu.RLock()
		curPrompt := sess.systemPrompt
		sess.configMu.RUnlock()
		if strings.Contains(curPrompt, "beta-skill") && !strings.Contains(curPrompt, "alpha-skill") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	sess.configMu.RLock()
	postTurnPrompt := sess.systemPrompt
	sess.configMu.RUnlock()
	if !strings.Contains(postTurnPrompt, "beta-skill") || strings.Contains(postTurnPrompt, "alpha-skill") {
		t.Fatalf("expected post-turn prompt refresh to include beta-skill and exclude alpha-skill, got:\n%s", postTurnPrompt)
	}

	// Now also test immediate next-turn SendMessage when skillsDirty is still pending (e.g. during compaction or before waiter runs).
	writePersona() // enable both alpha-skill and beta-skill
	sess.mu.Lock()
	sess.skillsDirty = true
	sess.mu.Unlock()
	if err := svc.SendMessage(tabID, agent.Message{Content: "turn 2"}, turnDeps); err != nil {
		t.Fatalf("turn 2 failed: %v", err)
	}

	promptMu.Lock()
	defer promptMu.Unlock()
	if len(seenPrompts) != 2 {
		t.Fatalf("expected 2 SetSystemPrompt calls, got %d", len(seenPrompts))
	}
	if !strings.Contains(seenPrompts[1], "alpha-skill") || !strings.Contains(seenPrompts[1], "beta-skill") {
		t.Fatalf("expected turn 2 prompt to include both skills after dirty flush, got:\n%s", seenPrompts[1])
	}
}
