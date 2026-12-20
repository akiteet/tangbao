package tangma

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tools"
)

func TestCompanionSpecWorkspaceConfinedAndGrantsPersistence(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "index.db")
	db, err := indexdb.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}

	allowedRoot := filepath.Join(dir, "allowed")
	outsideRoot := filepath.Join(dir, "outside")
	for _, p := range []string{allowedRoot, outsideRoot} {
		if err := os.MkdirAll(p, 0700); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	personaData := "---\nname: 代码伙伴\nprovider_id: p-spec\nmodel: m-spec\nreasoning_effort: xhigh\npermission_mode: acceptEdits\nworkspace_roots:\n  - " + allowedRoot + "\n---\n专注重构"
	spec, err := LoadCompanionSpec("coder", personaData)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if spec.Name != "代码伙伴" || spec.ProviderID != "p-spec" || spec.Model != "m-spec" || spec.ReasoningEffort != "xhigh" || spec.PermissionMode != indexdb.AcceptEdits || spec.Persona != "专注重构" {
		_ = db.Close()
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if spec.Capabilities != DefaultCompanionCapabilities() {
		_ = db.Close()
		t.Fatalf("expected default capabilities for legacy persona.md, got %+v", spec.Capabilities)
	}
	// Verify capability flags round-trip through FormatCompanionPersona -> LoadCompanionSpec.
	spec.Capabilities.ComputerControl = true
	spec.Capabilities.DisableShellExec = true
	formatted, err := FormatCompanionPersona(spec)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	reloaded, err := LoadCompanionSpec("coder", formatted)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if !reloaded.Capabilities.ComputerControl || reloaded.Capabilities.AllowShellExec() || !reloaded.Capabilities.AllowWebAccess() || !reloaded.Capabilities.AllowLocalOpen() {
		_ = db.Close()
		t.Fatalf("capabilities round-trip mismatch: %+v", reloaded.Capabilities)
	}
	if reloaded.ReasoningEffort != "xhigh" {
		_ = db.Close()
		t.Fatalf("reasoning_effort round-trip mismatch: %q", reloaded.ReasoningEffort)
	}

	root, roots, err := companionWorkspace(spec, "", filepath.Join(dir, "companions", "coder"))
	if err != nil || root != allowedRoot || len(roots) != 1 {
		_ = db.Close()
		t.Fatalf("companionWorkspace = %q, %v, %v", root, roots, err)
	}
	if _, _, err := companionWorkspace(spec, outsideRoot, filepath.Join(dir, "companions", "coder")); err == nil {
		_ = db.Close()
		t.Fatal("accepted project outside workspace_roots")
	}
	if _, err := tools.ConfinedPath(allowedRoot, "../outside/secret.txt"); err == nil {
		_ = db.Close()
		t.Fatal("ConfinedPath escaped workspace root")
	}

	// Persist grant rules in indexdb and verify across DB reopen.
	svc := NewService(Deps{StateDir: dir, Index: db})
	wantGrant := indexdb.Grant{
		Mode: indexdb.AcceptEdits,
		Rules: []indexdb.GrantRule{
			{Tool: "write", PathPattern: "docs/*.md", Decision: indexdb.RuleAllow},
			{Tool: "bash", CommandPrefix: "rm -rf", Decision: indexdb.RuleDeny},
		},
	}
	if err := svc.SetCompanionGrant("coder", wantGrant); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := indexdb.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	svc2 := NewService(Deps{StateDir: dir, Index: db2})
	loaded, err := svc2.loadGrant("coder", indexdb.Ask)
	if err != nil || !reflect.DeepEqual(loaded, wantGrant) {
		t.Fatalf("grant after reopen = %+v, %v", loaded, err)
	}
	if d, err := grantDecision(loaded, tools.ToolApprovalPayload{Tool: "write", Path: filepath.Join(allowedRoot, "docs", "readme.md")}, allowedRoot); err != nil || d != "allow" {
		t.Fatalf("allow rule decision = %q, %v", d, err)
	}
	if d, err := grantDecision(loaded, tools.ToolApprovalPayload{Tool: "bash", Command: "rm -rf /"}, allowedRoot); err != nil || d != "deny" {
		t.Fatalf("deny rule decision = %q, %v", d, err)
	}
}

func TestCompanionMainSideIsolationForkSharedMemoryAndGroupFields(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	workspaceRoot := t.TempDir()
	db, err := indexdb.Open(ctx, filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem, err := memory.Open(dir, db, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()

	if err := os.MkdirAll(filepath.Join(dir, "companions", "helper"), 0700); err != nil {
		t.Fatal(err)
	}
	persona := "---\nname: 助手\npermission_mode: acceptEdits\nworkspace_roots: [" + workspaceRoot + "]\n---\n初始人设\n"
	if err := os.WriteFile(filepath.Join(dir, "companions", "helper", "persona.md"), []byte(persona), 0600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(Deps{StateDir: dir, Memory: mem, Index: db})
	mainTab, err := MainTabID("helper")
	if err != nil {
		t.Fatal(err)
	}

	startFor := func(tabID string, provider agent.Provider) StartedSession {
		t.Helper()
		started, err := svc.StartWithDeps(tabID, "", "p1", "m1", StartDeps{
			StateDir:            dir,
			SettingsAvailable:   true,
			ResolveProjectPath:  func(string) (string, error) { return "", nil },
			ProjectInstructions: func(string) (string, error) { return "", nil },
			GlobalInstructions:  func() (string, error) { return "", nil },
			Resources:           func(string) (any, error) { return nil, nil },
			WorkspaceTools: func(root string, ws tools.Workspace) (*agent.Registry, error) {
				return tools.NewWorkspaceRegistry(root, ws, nil, nil, nil, nil, nil, nil)
			},
			ComposePrompt: func(_, _ string, _ []string, _ any) string { return "base-prompt" },
			Provider: func(string) (ProviderConfig, error) {
				return ProviderConfig{Kind: "custom", BaseURL: "https://example.invalid", APIKey: "k", Model: "m1"}, nil
			},
			NewProvider: func(_ ProviderConfig, _ string) agent.Provider { return provider },
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Register(tabID, started); err != nil {
			t.Fatal(err)
		}
		return started
	}

	mainStarted := startFor(mainTab, &scriptedProvider{
		rounds: []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error){
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "main-reply-1"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
			func(_ context.Context, _ []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "main-reply-2"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
		},
	})

	// Send group-chat fields (reply_to, mentions) on Main Chat and verify JSONL + Event.
	var mainEvents []events.Event
	if err := svc.SendMessage(mainTab, agent.Message{
		Content:  "hello main @peer",
		ReplyTo:  "parent-msg-0",
		Mentions: []string{"peer", "reviewer"},
	}, Deps{
		StateDir: dir,
		Emit:     func(_ string, ev events.Event) { mainEvents = append(mainEvents, ev) },
	}); err != nil {
		t.Fatal(err)
	}
	if len(mainEvents) == 0 || mainEvents[0].CompanionID != "helper" || mainEvents[0].SessionKind != events.SessionKindMain ||
		mainEvents[0].ReplyToMsgID != "parent-msg-0" || !reflect.DeepEqual(mainEvents[0].Mentions, []string{"peer", "reviewer"}) {
		t.Fatalf("main event metadata = %+v", mainEvents[0])
	}

	mainPath, err := SessionPath(dir, mainTab)
	if err != nil {
		t.Fatal(err)
	}
	records, malformed, err := sessionlog.Read(mainPath)
	if err != nil || malformed != 0 || len(records) != 2 {
		t.Fatalf("main records = %d, malformed=%d, err=%v", len(records), malformed, err)
	}
	userRec, assistantRec := records[0], records[1]
	if userRec.MsgID == "" || userRec.ReplyTo != "parent-msg-0" || userRec.RunID == "" ||
		userRec.Lane != string(events.LaneDeep) || userRec.CompanionID != "helper" ||
		!reflect.DeepEqual(userRec.Mentions, []string{"peer", "reviewer"}) {
		t.Fatalf("user group fields = %+v", userRec.Message)
	}
	if assistantRec.MsgID == "" || assistantRec.ReplyTo != userRec.MsgID || assistantRec.RunID != userRec.RunID || assistantRec.CompanionID != "helper" {
		t.Fatalf("assistant group fields = %+v", assistantRec.Message)
	}
	// Verify raw JSONL contains all 6 group-chat fields.
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(userRec.Line, &rawFields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"msg_id", "reply_to", "run_id", "lane", "companion_id", "mentions"} {
		if _, ok := rawFields[field]; !ok {
			t.Fatalf("missing JSONL field %q in %s", field, userRec.Line)
		}
	}

	// Add second turn on Main, then fork a Side Chat at assistantRec.MsgID (turn 1).
	if err := svc.SendMessage(mainTab, agent.Message{Content: "main-only second turn"}, Deps{StateDir: dir}); err != nil {
		t.Fatal(err)
	}

	blankSide, err := svc.CreateSideChat("helper", "", "")
	if err != nil || blankSide.Kind != events.SessionKindSide {
		t.Fatalf("blank side = %+v, %v", blankSide, err)
	}
	forkedSide, err := svc.CreateSideChat("helper", mainTab, assistantRec.MsgID)
	if err != nil || forkedSide.Kind != events.SessionKindSide {
		t.Fatalf("forked side = %+v, %v", forkedSide, err)
	}

	chats, err := svc.ListCompanionChats("helper")
	if err != nil || len(chats) != 3 {
		t.Fatalf("ListCompanionChats = %+v, %v", chats, err)
	}

	// Forked Side Chat must see only prefix through assistantRec.MsgID (2 records), not turn 2.
	var sideObserved []agent.Message
	sideProvider := &scriptedProvider{
		rounds: []func(context.Context, []agent.Message, []agent.Spec, func(agent.Frame) error) ([]agent.ToolCall, error){
			func(_ context.Context, msgs []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
				sideObserved = msgs
				_ = emit(agent.Frame{Type: agent.FrameDelta, Text: "side-reply"})
				return nil, emit(agent.Frame{Type: agent.FrameDone, StopReason: "stop"})
			},
		},
	}
	sideStarted := startFor(forkedSide.TabID, sideProvider)
	if err := svc.SendMessage(forkedSide.TabID, agent.Message{Content: "side question"}, Deps{StateDir: dir}); err != nil {
		t.Fatal(err)
	}
	for _, m := range sideObserved {
		if strings.Contains(m.Content, "main-only second turn") {
			t.Fatalf("side chat leaked main turn 2: %+v", sideObserved)
		}
	}

	// Main and Side share MEMORY.md/topics, and CompactSession refreshes FrozenSnapshot.
	if _, err := sideStarted.memory.Remember(memory.RememberRequest{Text: "共享记忆条目"}); err != nil {
		t.Fatal(err)
	}
	// Before compaction, main's FrozenMemory stays frozen at startup snapshot.
	if strings.Contains(mainStarted.Agent.FrozenMemory, "共享记忆条目") {
		t.Fatal("main frozen memory mutated before compaction")
	}
	if err := svc.CompactSession(ctx, mainTab, func(agent.Frame) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mainStarted.Agent.FrozenMemory, "共享记忆条目") {
		t.Fatalf("main frozen memory not refreshed on compact: %q", mainStarted.Agent.FrozenMemory)
	}
	// Ensure blank side chat has empty journal and shares the same Companion memory.
	blankPath, err := SessionPath(dir, blankSide.TabID)
	if err != nil {
		t.Fatal(err)
	}
	blankRecs, _, err := sessionlog.Read(blankPath)
	if err != nil || len(blankRecs) != 0 {
		t.Fatalf("blank side journal not empty: %d, %v", len(blankRecs), err)
	}
}

func TestDeleteCompanionProtectsBuiltin(t *testing.T) {
	dir := t.TempDir()
	if err := EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	userDir := filepath.Join(dir, "companions", "custom-bot")
	if err := os.MkdirAll(userDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "persona.md"), []byte("---\nname: 自定义\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := DeleteCompanion(dir, DefaultCompanionSlug); err == nil {
		t.Fatal("expected built-in companion deletion to fail")
	}
	if _, err := os.Stat(filepath.Join(dir, "companions", DefaultCompanionSlug, "persona.md")); err != nil {
		t.Fatalf("built-in companion missing after rejected delete: %v", err)
	}
	if err := DeleteCompanion(dir, "custom-bot"); err != nil {
		t.Fatalf("DeleteCompanion(custom-bot) failed: %v", err)
	}
	if _, err := os.Stat(userDir); !os.IsNotExist(err) {
		t.Fatalf("expected user-created companion dir removed, stat err=%v", err)
	}
}

func TestDeleteCompanionWithGrantCleanupFailClosedOrder(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := indexdb.Open(ctx, filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	svc := NewService(Deps{StateDir: dir, Index: db})
	userDir := filepath.Join(dir, "companions", "temp-bot")
	if err := os.MkdirAll(userDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "persona.md"), []byte("---\nname: 临时\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCompanionGrant("temp-bot", indexdb.Grant{Mode: indexdb.BypassPermissions}); err != nil {
		t.Fatal(err)
	}

	// 1. If DB grant deletion fails, directory MUST NOT be removed (fail-closed).
	dbErr := errors.New("simulated index.db failure")
	if err := DeleteCompanionWithGrantCleanup(ctx, dir, "temp-bot", func(context.Context, string) error {
		return dbErr
	}); !errors.Is(err, dbErr) {
		t.Fatalf("expected dbErr, got %v", err)
	}
	if _, err := os.Stat(userDir); err != nil {
		t.Fatalf("companion directory must remain intact when grant cleanup fails: %v", err)
	}

	// 2. Service.DeleteCompanion deletes DB grant FIRST, then removes directory so recreated Companion has default Ask grant.
	if err := svc.DeleteCompanion(ctx, "temp-bot"); err != nil {
		t.Fatalf("Service.DeleteCompanion failed: %v", err)
	}
	if _, err := os.Stat(userDir); !os.IsNotExist(err) {
		t.Fatalf("expected companion dir removed, stat err=%v", err)
	}
	reloaded, err := svc.loadGrant("temp-bot", indexdb.Ask)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Mode != indexdb.Ask || len(reloaded.Rules) != 0 {
		t.Fatalf("orphan grant leaked after DeleteCompanion: %+v", reloaded)
	}
}
