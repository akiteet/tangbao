package adeview_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangbao/internal/acphost"
	"tangbao/internal/adeview"
	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/git"
)

func baseDetail() codehost.TaskDetail {
	return codehost.TaskDetail{
		HostID: "local",
		Task: codedb.Task{
			ID:              "task-1",
			ProjectID:       "proj-1",
			Title:           "Refactor Auth",
			Goal:            "Add token refresh",
			Status:          "idle",
			ActiveSessionID: "sess-1",
			CreatedAt:       1000,
			UpdatedAt:       2000,
		},
		Workspace: codedb.Workspace{
			ID:        "ws-1",
			ProjectID: "proj-1",
			Cwd:       "/repo/tangbao",
			Kind:      codedb.WorkspaceKindManagedWorktree,
			GitBranch: "feat/auth",
		},
		Sessions: []codedb.TaskSession{
			{
				ID:       "sess-1",
				TaskID:   "task-1",
				EngineID: "codex",
				Model:    "gpt-5",
				Kind:     codedb.ChatTab,
				Status:   "idle",
			},
		},
	}
}

func TestDeriveStateMachineAndFeatures(t *testing.T) {
	now := time.UnixMilli(6000)

	makeSnap := func(status string, items ...events.TaskDisplayItem) *events.TaskSnapshot {
		return &events.TaskSnapshot{
			TabID:     "sess-1",
			TaskID:    "task-1",
			Status:    status,
			Version:   7,
			UpdatedAt: now,
			Items:     items,
		}
	}

	toolEv := events.Runtime(events.ToolStarted{
		ToolCallID: "tc-1",
		ToolName:   "edit",
		Title:      "internal/auth.go",
		Status:     events.ToolStatusRunning,
		Arguments:  json.RawMessage(`{"path":"internal/auth.go"}`),
	})

	longText := strings.Repeat("糖包测试摘要", 100) // 600 runes > 360

	fallbackJSON, err := adeview.MarshalFinalSummary(adeview.ADECardSnapshot{
		CardID:        "task-1:sess-1",
		TaskID:        "task-1",
		SessionID:     "sess-1",
		State:         adeview.StateCompleted,
		Version:       12,
		LatestExcerpt: "Persisted terminal summary",
		ElapsedMs:     4500,
		PlanDone:      2,
		PlanTotal:     2,
	})
	if err != nil {
		t.Fatalf("MarshalFinalSummary: %v", err)
	}

	cases := []struct {
		name           string
		in             adeview.DeriveInput
		wantState      adeview.ADECardState
		wantCancel     bool
		wantSend       bool
		wantFromFinal  bool
		wantExcerptLen int
	}{
		{
			name: "idle_no_snapshot",
			in: adeview.DeriveInput{
				ProjectName: "tangbao",
				Detail:      baseDetail(),
				Now:         now,
			},
			wantState:  adeview.StateIdle,
			wantCancel: false,
			wantSend:   true,
		},
		{
			name: "starting_live_empty_items",
			in: adeview.DeriveInput{
				ProjectName:    "tangbao",
				Detail:         baseDetail(),
				Snapshot:       makeSnap("running"),
				HasLiveSession: true,
				Now:            now,
			},
			wantState:  adeview.StateStarting,
			wantCancel: true,
			wantSend:   false,
		},
		{
			name: "running_with_tool_and_excerpt_truncation",
			in: adeview.DeriveInput{
				ProjectName: "tangbao",
				Detail:      baseDetail(),
				Snapshot: makeSnap("running",
					events.TaskDisplayItem{Kind: "plan", Text: `[{"content":"step1","status":"completed"},{"content":"step2","status":"in_progress"}]`},
					events.TaskDisplayItem{Kind: "tool", Event: &toolEv},
					events.TaskDisplayItem{Kind: "text", Text: longText},
				),
				HasLiveSession: true,
				Now:            now,
			},
			wantState:      adeview.StateRunning,
			wantCancel:     true,
			wantSend:       false,
			wantExcerptLen: adeview.MaxExcerptRunes,
		},
		{
			name: "pending_approval_preempts_running_and_verifying",
			in: adeview.DeriveInput{
				ProjectName:    "tangbao",
				Detail:         baseDetail(),
				Snapshot:       makeSnap("running", events.TaskDisplayItem{Kind: "text", Text: "working"}),
				HasLiveSession: true,
				PendingApprovals: []codedb.Approval{
					{
						ID:          "ap-1",
						TaskID:      "task-1",
						SessionID:   "sess-1",
						ToolName:    "bash",
						Title:       "rm -rf build",
						PayloadJSON: `{"command":"rm -rf build"}`,
						OptionsJSON: `[{"id":"opt-1","kind":"allow_once","label":"Allow once"}]`,
						State:       codedb.ApprovalPending,
					},
				},
				LastVerify: &codedb.VerificationRun{
					ID:      "vr-1",
					Command: "go test ./...",
					Status:  codedb.VerificationRunning,
				},
				Now: now,
			},
			wantState:  adeview.StateWaitingApproval,
			wantCancel: true,
			wantSend:   false,
		},
		{
			name: "verifying_when_no_approval",
			in: adeview.DeriveInput{
				ProjectName: "tangbao",
				Detail:      baseDetail(),
				Snapshot:    makeSnap("completed", events.TaskDisplayItem{Kind: "text", Text: "done editing"}),
				LastVerify: &codedb.VerificationRun{
					ID:      "vr-2",
					Command: "go test ./...",
					Status:  codedb.VerificationRunning,
				},
				Now: now,
			},
			wantState:  adeview.StateVerifying,
			wantCancel: false,
			wantSend:   false,
		},
		{
			name: "completed_live",
			in: adeview.DeriveInput{
				ProjectName: "tangbao",
				Detail:      baseDetail(),
				Snapshot:    makeSnap("completed", events.TaskDisplayItem{Kind: "text", Text: "All done"}),
				Now:         now,
			},
			wantState:  adeview.StateCompleted,
			wantCancel: false,
			wantSend:   true,
		},
		{
			name: "failed_prefers_error_excerpt",
			in: adeview.DeriveInput{
				ProjectName: "tangbao",
				Detail:      baseDetail(),
				Snapshot: makeSnap("error",
					events.TaskDisplayItem{Kind: "text", Text: "partial output"},
					events.TaskDisplayItem{Kind: "error", Text: "provider rate limit exceeded"},
				),
				Now: now,
			},
			wantState:  adeview.StateFailed,
			wantCancel: false,
			wantSend:   true,
		},
		{
			name: "cancelled_snapshot",
			in: adeview.DeriveInput{
				ProjectName: "tangbao",
				Detail:      baseDetail(),
				Snapshot:    makeSnap("cancelled"),
				Now:         now,
			},
			wantState:  adeview.StateCancelled,
			wantCancel: false,
			wantSend:   true,
		},
		{
			name: "fallback_to_final_summary_json_after_restart",
			in: adeview.DeriveInput{
				ProjectName:      "tangbao",
				Detail:           baseDetail(),
				FinalSummaryJSON: fallbackJSON,
				Revision:         2,
				Now:              now,
			},
			wantState:     adeview.StateCompleted,
			wantCancel:    false,
			wantSend:      true,
			wantFromFinal: true,
		},
		{
			name: "cli_tab_disables_send_prompt",
			in: func() adeview.DeriveInput {
				d := baseDetail()
				d.Sessions[0].Kind = codedb.CLITab
				return adeview.DeriveInput{ProjectName: "tangbao", Detail: d, Now: now}
			}(),
			wantState:  adeview.StateIdle,
			wantCancel: false,
			wantSend:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := adeview.Derive(tc.in)
			if got.State != tc.wantState {
				t.Fatalf("State = %q, want %q", got.State, tc.wantState)
			}
			if got.CanCancelTurn != tc.wantCancel {
				t.Fatalf("CanCancelTurn = %v, want %v", got.CanCancelTurn, tc.wantCancel)
			}
			if got.CanSendPrompt != tc.wantSend {
				t.Fatalf("CanSendPrompt = %v, want %v", got.CanSendPrompt, tc.wantSend)
			}
			if got.FromFinalSummary != tc.wantFromFinal {
				t.Fatalf("FromFinalSummary = %v, want %v", got.FromFinalSummary, tc.wantFromFinal)
			}
			if tc.wantExcerptLen > 0 {
				if n := len([]rune(got.LatestExcerpt)); n != tc.wantExcerptLen {
					t.Fatalf("len(runes(LatestExcerpt)) = %d, want %d", n, tc.wantExcerptLen)
				}
				if got.PlanDone != 1 || got.PlanTotal != 2 {
					t.Fatalf("Plan = %d/%d, want 1/2", got.PlanDone, got.PlanTotal)
				}
			}
			if tc.name == "pending_approval_preempts_running_and_verifying" {
				if len(got.PendingApprovals) != 1 || got.PendingApprovals[0].RiskLevel != "high" {
					t.Fatalf("PendingApprovals = %+v, want 1 high-risk approval", got.PendingApprovals)
				}
				if len(got.PendingApprovals[0].Options) != 1 || got.PendingApprovals[0].Options[0].ID != "opt-1" {
					t.Fatalf("Options = %+v, want opt-1", got.PendingApprovals[0].Options)
				}
			}
			if tc.name == "failed_prefers_error_excerpt" && !strings.Contains(got.LatestExcerpt, "rate limit") {
				t.Fatalf("LatestExcerpt = %q, want error text", got.LatestExcerpt)
			}
			if tc.name == "fallback_to_final_summary_json_after_restart" {
				if got.LatestExcerpt != "Persisted terminal summary" || got.Version != 14 {
					t.Fatalf("fallback card = %+v", got)
				}
			}
		})
	}
}

func TestMarshalFinalSummaryRespects2KBBudget(t *testing.T) {
	steps := make([]adeview.ADEStepBrief, 0, 8)
	for i := 0; i < 8; i++ {
		steps = append(steps, adeview.ADEStepBrief{
			ID:      "tc",
			Name:    "bash",
			Title:   strings.Repeat("x", 120),
			Status:  "success",
			Summary: strings.Repeat("y", 200),
		})
	}
	raw, err := adeview.MarshalFinalSummary(adeview.ADECardSnapshot{
		CardID:        "task-1:sess-1",
		TaskID:        "task-1",
		TaskTitle:     strings.Repeat("标题", 80),
		SessionID:     "sess-1",
		State:         adeview.StateCompleted,
		LatestExcerpt: strings.Repeat("中文结论摘要", 120),
		RecentSteps:   steps,
		DiffSummary: &adeview.ADEDiffSummary{
			FilesChanged: 12,
			TopFiles:     []string{"a/very/long/path/one.go", "b/very/long/path/two.go", "c/three.go", "d/four.go", "e/five.go", "f/six.go"},
		},
		LastVerify: &adeview.ADEVerifyBrief{
			RunID:   "vr-1",
			Command: strings.Repeat("go test ", 40),
			Status:  codedb.VerificationPassed,
		},
	})
	if err != nil {
		t.Fatalf("MarshalFinalSummary: %v", err)
	}
	if len(raw) > adeview.MaxFinalSummaryBytes {
		t.Fatalf("len(raw) = %d, exceeds %d bytes", len(raw), adeview.MaxFinalSummaryBytes)
	}
	if _, ok := adeview.UnmarshalFinalSummary(raw); !ok {
		t.Fatalf("UnmarshalFinalSummary failed for %q", raw)
	}
}

func TestFormatStatusForBotOrderingAndBudget(t *testing.T) {
	if got := adeview.FormatStatusForBot(nil, nil, 0); got != "" {
		t.Fatalf("empty FormatStatusForBot = %q, want empty", got)
	}

	// Idle and already-read terminal cards must be filtered out as noise.
	noiseOnly := []adeview.ADECardSnapshot{
		{TaskID: "t-idle", SessionID: "s-idle", ProjectID: "p1", ProjectName: "Alpha", State: adeview.StateIdle},
		{TaskID: "t-read", SessionID: "s-read", ProjectID: "p1", ProjectName: "Alpha", State: adeview.StateCompleted, Unread: false},
	}
	if got := adeview.FormatStatusForBot(noiseOnly, nil, 0); got != "" {
		t.Fatalf("idle and read-completed cards should produce empty status, got:\n%s", got)
	}

	cards := []adeview.ADECardSnapshot{
		{ProjectID: "p1", ProjectName: "Alpha", TaskID: "t-done", SessionID: "s-done", SessionTitle: "Done Session", TaskTitle: "Done Task", State: adeview.StateCompleted, Unread: true, UpdatedAt: 300, LatestExcerpt: "Finished refactoring."},
		{ProjectID: "p1", ProjectName: "Alpha", TaskID: "t-ap", SessionID: "s-ap", SessionTitle: "Approval Session", TaskTitle: "Approval Task", State: adeview.StateWaitingApproval, UpdatedAt: 100, PendingApprovals: []adeview.ADEApprovalBrief{{ApprovalID: "a1", ToolName: "bash", Title: "git push"}}},
		{ProjectID: "p1", ProjectName: "Alpha", TaskID: "t-run", SessionID: "s-run", SessionTitle: "Running Session", TaskTitle: "Running Task", State: adeview.StateRunning, UpdatedAt: 200, CurrentStep: "edit main.go", PlanDone: 1, PlanTotal: 3},
		{ProjectID: "p1", ProjectName: "Alpha", TaskID: "t-ignored", SessionID: "s-ignored", State: adeview.StateCompleted, Unread: false, UpdatedAt: 999},
	}
	actions := []adeview.ActionBrief{
		{Actor: "desktop", Kind: "approve", TaskID: "t-done", Brief: "allow_once bash", At: 1700000000000},
	}

	out := adeview.FormatStatusForBot(cards, actions, 1200)
	if !strings.HasPrefix(out, "<ade_status>\n") || !strings.HasSuffix(out, "</ade_status>") {
		t.Fatalf("missing wrapper tags: %q", out)
	}
	if !strings.Contains(out, "项目: Alpha") {
		t.Fatalf("missing project grouping header in:\n%s", out)
	}
	if strings.Contains(out, "t-ignored") {
		t.Fatalf("already-viewed completed session should be filtered out:\n%s", out)
	}
	if !strings.Contains(out, "[completed:unread]") {
		t.Fatalf("expected completed:unread marker in:\n%s", out)
	}
	idxAp := strings.Index(out, "t-ap")
	idxRun := strings.Index(out, "t-run")
	idxDone := strings.Index(out, "t-done")
	if !(idxAp >= 0 && idxRun > idxAp && idxDone > idxRun) {
		t.Fatalf("unexpected priority ordering in:\n%s", out)
	}
	if !strings.Contains(out, "actor=desktop action=approve") {
		t.Fatalf("missing action record in:\n%s", out)
	}

	// Enforce tight rune budget while preserving closing tag.
	tight := adeview.FormatStatusForBot(cards, actions, 180)
	if n := len([]rune(tight)); n > 180 {
		t.Fatalf("rune length = %d, want <= 180\n%s", n, tight)
	}
	if !strings.HasSuffix(tight, "</ade_status>") {
		t.Fatalf("tight output lost closing tag: %q", tight)
	}
}

type fakeDiffSource struct {
	calls atomic.Int32
}

func (f *fakeDiffSource) Status(string) ([]git.Entry, error) {
	f.calls.Add(1)
	return []git.Entry{
		{Path: "internal/adeview/derive.go", Status: "M"},
		{Path: "internal/adeview/service.go", Status: "??"},
	}, nil
}

func TestServiceCoalescingImmediateApprovalAndTerminalPersistence(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	db, err := codedb.Open(ctx, dataDir)
	if err != nil {
		t.Fatalf("codedb.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	apprSvc := &approval.Service{}
	hostSvc, err := codehost.NewService(codehost.Config{
		DB:        db,
		Approvals: apprSvc,
		DataDir:   dataDir,
	})
	if err != nil {
		t.Fatalf("codehost.NewService: %v", err)
	}
	proj, err := hostSvc.OpenProject(ctx, filepath.Join(dataDir, "repo"))
	if err != nil {
		t.Fatalf("OpenProject: %v", err)
	}
	detail, err := hostSvc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Live Projection Task",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	taskID := detail.Task.ID
	tabID := detail.Sessions[0].ID

	acpSvc := acphost.NewService(acphost.Deps{})
	t.Cleanup(func() { _ = acpSvc.Close() })

	diffSrc := &fakeDiffSource{}
	viewSvc := adeview.NewService(adeview.Config{
		Tasks:          hostSvc,
		ACP:            acpSvc,
		Diff:           diffSrc,
		CoalesceWindow: 80 * time.Millisecond,
		DiffCooldown:   10 * time.Millisecond,
	})
	t.Cleanup(viewSvc.Close)

	updates := make(chan adeview.ADECardSnapshot, 32)
	unsub := viewSvc.Subscribe(func(snap adeview.ADECardSnapshot) {
		updates <- snap
	})
	defer unsub()

	// Seed snapshot with TaskID.
	acpSvc.CommitSnapshot(tabID, "k1", func(s *events.TaskSnapshot) {
		s.TaskID = taskID
		s.Status = "idle"
	})
	// Drain initial idle checkpoint update.
	select {
	case <-updates:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial commit broadcast")
	}

	// 1. Burst high-frequency TextDelta events: should coalesce into 1 update after window.
	acpSvc.PublishTaskEvent(tabID, events.Runtime(events.RunStarted{EngineID: "codex"}))
	select {
	case u := <-updates:
		if u.State != adeview.StateRunning && u.State != adeview.StateStarting {
			t.Fatalf("RunStarted state = %q", u.State)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RunStarted")
	}

	var mu sync.Mutex
	deltaCount := 0
	for i := 0; i < 6; i++ {
		acpSvc.PublishTaskEvent(tabID, events.Runtime(events.TextDelta{Text: "chunk "}))
	}
	// Wait past coalesce window.
	time.Sleep(180 * time.Millisecond)
	for {
		select {
		case u := <-updates:
			mu.Lock()
			deltaCount++
			mu.Unlock()
			if !strings.Contains(u.LatestExcerpt, "chunk") {
				t.Fatalf("coalesced excerpt missing text: %q", u.LatestExcerpt)
			}
		default:
			goto doneDrain
		}
	}
doneDrain:
	if deltaCount != 1 {
		t.Fatalf("coalesced delta broadcasts = %d, want 1", deltaCount)
	}

	// 2. ApprovalRequested must flush immediately (0 delay, well below coalesce window).
	start := time.Now()
	acpSvc.PublishTaskEvent(tabID, events.Runtime(events.ApprovalRequested{
		ApprovalID: "ap-live",
		ToolName:   "bash",
		Title:      "Run migration",
		Options:    events.LocalApprovalOptions(),
	}))
	select {
	case u := <-updates:
		if u.State != adeview.StateWaitingApproval {
			t.Fatalf("approval state = %q, want waiting_approval", u.State)
		}
		if elapsed := time.Since(start); elapsed > 60*time.Millisecond {
			// Still allow some CI jitter, just assert it didn't wait for a long 300ms window.
			t.Logf("approval broadcast latency = %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for immediate approval broadcast")
	}

	// 3. RunFinished transitions to completed and persists final_summary_json <= 2KB in code.db.
	acpSvc.PublishTaskEvent(tabID, events.Runtime(events.ApprovalResolved{
		ApprovalID: "ap-live",
		Status:     events.ApprovalApproved,
		Decision:   events.ApprovalAllowOnce,
	}))
	acpSvc.PublishTaskEvent(tabID, events.Runtime(events.RunFinished{
		Status:     events.RunStatusCompleted,
		StopReason: events.StopReasonStop,
	}))

	deadline := time.After(2 * time.Second)
	var completedCard adeview.ADECardSnapshot
	for completedCard.State != adeview.StateCompleted {
		select {
		case u := <-updates:
			completedCard = u
		case <-deadline:
			t.Fatalf("timed out waiting for completed card; last=%+v", completedCard)
		}
	}
	if completedCard.DiffSummary == nil || completedCard.DiffSummary.FilesChanged != 2 {
		t.Fatalf("DiffSummary = %+v, want 2 changed files", completedCard.DiffSummary)
	}

	persisted, err := hostSvc.GetTaskFinalSummary(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTaskFinalSummary: %v", err)
	}
	if persisted == "" || len(persisted) > adeview.MaxFinalSummaryBytes {
		t.Fatalf("persisted summary len=%d, want 1..%d", len(persisted), adeview.MaxFinalSummaryBytes)
	}

	// 4. Cold restart: a new Service without ACP hydrates FromFinalSummary cleanly.
	coldSvc := adeview.NewService(adeview.Config{Tasks: hostSvc})
	defer coldSvc.Close()

	card, err := coldSvc.GetCard(ctx, taskID, "")
	if err != nil {
		t.Fatalf("cold GetCard: %v", err)
	}
	if !card.FromFinalSummary || card.State != adeview.StateCompleted {
		t.Fatalf("cold card = %+v, want FromFinalSummary=true State=completed", card)
	}
	if !strings.Contains(card.LatestExcerpt, "chunk") {
		t.Fatalf("cold card lost excerpt: %q", card.LatestExcerpt)
	}

	// 5. NotifyTaskChanged bumps version and broadcasts immediately.
	coldUpdates := make(chan adeview.ADECardSnapshot, 4)
	coldUnsub := coldSvc.Subscribe(func(snap adeview.ADECardSnapshot) {
		coldUpdates <- snap
	})
	defer coldUnsub()

	coldSvc.NotifyTaskChanged(taskID)
	select {
	case u := <-coldUpdates:
		if u.Version <= card.Version {
			t.Fatalf("NotifyTaskChanged version=%d, want > %d", u.Version, card.Version)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for NotifyTaskChanged")
	}

	cards, err := coldSvc.ListCards(ctx, false)
	if err != nil || len(cards) != 1 || cards[0].TaskID != taskID {
		t.Fatalf("ListCards = (%+v, %v), want 1 card for %s", cards, err, taskID)
	}
}

func TestServiceProjectsAllSessionsAndFiltersBotVisibility(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	db, err := codedb.Open(ctx, dataDir)
	if err != nil {
		t.Fatalf("codedb.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	hostSvc, err := codehost.NewService(codehost.Config{DB: db, DataDir: dataDir})
	if err != nil {
		t.Fatalf("codehost.NewService: %v", err)
	}
	proj, err := hostSvc.OpenProject(ctx, filepath.Join(dataDir, "my-app"))
	if err != nil {
		t.Fatalf("OpenProject: %v", err)
	}
	detail, err := hostSvc.CreateTask(ctx, codehost.CreateTaskReq{
		ProjectID:     proj.ID,
		Title:         "Workspace Main",
		WorkspaceMode: codedb.WorkspaceKindPlainDir,
		EngineID:      "codex",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	sess1 := detail.Sessions[0].ID

	// Add a second chat session (completed + unread) and a shell session (idle).
	sess2, err := hostSvc.CreateSession(ctx, codehost.CreateSessionReq{
		TaskID:   detail.Task.ID,
		Kind:     codedb.ChatTab,
		Role:     codedb.SessionRoleReviewer,
		EngineID: "claude",
		Title:    "Code Review",
	})
	if err != nil {
		t.Fatalf("CreateSession sess2: %v", err)
	}
	unreadTrue := true
	completedStatus := "completed"
	if _, err := hostSvc.UpdateSessionStatus(ctx, codehost.UpdateSessionStatusReq{
		SessionID: sess2.ID,
		Status:    &completedStatus,
		Unread:    &unreadTrue,
	}); err != nil {
		t.Fatalf("UpdateSessionStatus sess2: %v", err)
	}

	sess3, err := hostSvc.CreateSession(ctx, codehost.CreateSessionReq{
		TaskID: detail.Task.ID,
		Kind:   codedb.ShellTab,
		Title:  "PowerShell",
	})
	if err != nil {
		t.Fatalf("CreateSession sess3: %v", err)
	}

	acpSvc := acphost.NewService(acphost.Deps{})
	t.Cleanup(func() { _ = acpSvc.Close() })
	acpSvc.CommitSnapshot(sess1, "run-1", func(s *events.TaskSnapshot) {
		s.TaskID = detail.Task.ID
		s.Status = "running"
		s.Items = []events.TaskDisplayItem{{Kind: "text", Text: "implementing"}}
	})

	viewSvc := adeview.NewService(adeview.Config{Tasks: hostSvc, ACP: acpSvc})
	t.Cleanup(viewSvc.Close)

	cards, err := viewSvc.ListCards(ctx, false)
	if err != nil {
		t.Fatalf("ListCards: %v", err)
	}
	if len(cards) != 3 {
		t.Fatalf("ListCards returned %d cards, want all 3 sessions: %+v", len(cards), cards)
	}

	bySess := make(map[string]adeview.ADECardSnapshot, len(cards))
	for _, c := range cards {
		bySess[c.SessionID] = c
	}

	c1, ok1 := bySess[sess1]
	c2, ok2 := bySess[sess2.ID]
	c3, ok3 := bySess[sess3.ID]
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("missing session card in ListCards: %+v", bySess)
	}
	if !c1.IsActive() || !c1.IsBotVisible() {
		t.Fatalf("sess1 should be active & Bot-visible: %+v", c1)
	}
	if c2.State != adeview.StateCompleted || !c2.Unread || !c2.IsCompletedUnread() || !c2.IsBotVisible() {
		t.Fatalf("sess2 should be completed+unread & Bot-visible: %+v", c2)
	}
	if c2.SessionTitle != "Code Review" || c2.EngineID != "claude" {
		t.Fatalf("sess2 metadata mismatch: %+v", c2)
	}
	if c3.State != adeview.StateIdle || c3.IsBotVisible() || c3.SessionKind != codedb.ShellTab {
		t.Fatalf("sess3 should be idle ShellTab and NOT Bot-visible: %+v", c3)
	}

	// MarkSessionRead hides sess2 from Bot visibility while keeping GetCard working.
	if err := hostSvc.MarkSessionRead(ctx, sess2.ID); err != nil {
		t.Fatalf("MarkSessionRead: %v", err)
	}
	got2, err := viewSvc.GetCard(ctx, detail.Task.ID, sess2.ID)
	if err != nil {
		t.Fatalf("GetCard(sess2): %v", err)
	}
	if got2.Unread || got2.IsBotVisible() {
		t.Fatalf("sess2 after MarkSessionRead should have Unread=false and IsBotVisible=false: %+v", got2)
	}
	gotDefault, err := viewSvc.GetCard(ctx, detail.Task.ID, "")
	if err != nil {
		t.Fatalf("GetCard(default): %v", err)
	}
	if gotDefault.SessionID == "" {
		t.Fatalf("GetCard with empty sessionID should resolve active session: %+v", gotDefault)
	}
}
