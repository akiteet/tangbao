package nativeui

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/adeview"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

const mascotDoneCelebrateDuration = 3500 * time.Millisecond

// botADEState holds live ADE session projections and Bot UI interaction state.
// Never stores ui.Element or *ui.Context across frames.
type botADEState struct {
	cards              map[string]adeview.ADECardSnapshot // keyed by CardKey (SessionID if non-empty, else TaskID)
	missingKeys        map[string]bool                    // confirmed deleted / not found
	loadingKeys        map[string]bool                    // hydration in-flight
	panelOpen          bool                               // composer-top-right floating ADE popover
	cardsLoaded        bool                               // initial listADECards hydration complete
	cardsLoading       bool                               // listADECards hydration in-flight
	highlightTaskID    string                             // highlighted target when jumping from an anchor
	frameWidgetOwners  map[string]int                     // per-frame taskID -> first row index (ephemeral)
	frameRowIdx        int                                // per-frame current row index (ephemeral)
	mascotLastRawState CompanionState                     // last raw mascot state seen for transition detection
	mascotHadActive    bool                               // tracks active ADE/Bot work to trigger brief completion celebration
	mascotDoneUntil    time.Time                          // brief celebration expiry before settling back to calm Idle
}

func (s *botADEState) ensureInit() {
	if s.cards == nil {
		s.cards = make(map[string]adeview.ADECardSnapshot)
	}
	if s.missingKeys == nil {
		s.missingKeys = make(map[string]bool)
	}
	if s.loadingKeys == nil {
		s.loadingKeys = make(map[string]bool)
	}
}

func (s *botADEState) upsertSnapshot(snap adeview.ADECardSnapshot) {
	key := snap.CardKey()
	if key == "" {
		return
	}
	s.ensureInit()
	snap.TaskID = strings.TrimSpace(snap.TaskID)
	snap.SessionID = strings.TrimSpace(snap.SessionID)
	if prev, ok := s.cards[key]; ok {
		if prev.Version > snap.Version && snap.Version > 0 && !prev.FromFinalSummary {
			return
		}
		if snap.ProjectID == "" {
			snap.ProjectID = prev.ProjectID
		}
		if snap.ProjectName == "" {
			snap.ProjectName = prev.ProjectName
		}
		if snap.TaskTitle == "" {
			snap.TaskTitle = prev.TaskTitle
		}
		if snap.SessionID == "" {
			snap.SessionID = prev.SessionID
		}
		if snap.SessionTitle == "" {
			snap.SessionTitle = prev.SessionTitle
		}
		if snap.SessionKind == "" {
			snap.SessionKind = prev.SessionKind
		}
		if snap.EngineID == "" {
			snap.EngineID = prev.EngineID
		}
		if snap.Branch == "" {
			snap.Branch = prev.Branch
		}
	}
	// If a task-only placeholder existed before SessionID arrived, replace it cleanly.
	if snap.SessionID != "" && snap.TaskID != "" && snap.SessionID != snap.TaskID {
		delete(s.cards, snap.TaskID)
	}
	s.cards[key] = snap
	delete(s.missingKeys, key)
	if snap.TaskID != "" {
		delete(s.missingKeys, adeview.CardIDFor(snap.TaskID, snap.SessionID))
		delete(s.missingKeys, snap.TaskID)
	}
}

func (s *botADEState) lookupCard(taskID, sessionID string) (adeview.ADECardSnapshot, bool) {
	if len(s.cards) == 0 {
		return adeview.ADECardSnapshot{}, false
	}
	sessionID = strings.TrimSpace(sessionID)
	taskID = strings.TrimSpace(taskID)
	if sessionID != "" {
		if card, ok := s.cards[sessionID]; ok {
			return card, true
		}
	}
	if taskID != "" {
		if card, ok := s.cards[taskID]; ok {
			return card, true
		}
		var best adeview.ADECardSnapshot
		found := false
		for _, card := range s.cards {
			if card.TaskID != taskID {
				continue
			}
			if !found {
				best, found = card, true
				continue
			}
			if card.IsBotVisible() && !best.IsBotVisible() {
				best = card
				continue
			}
			if card.IsBotVisible() == best.IsBotVisible() && card.UpdatedAt > best.UpdatedAt {
				best = card
			}
		}
		if found {
			return best, true
		}
	}
	return adeview.ADECardSnapshot{}, false
}

func (s *botADEState) markSessionReadLocal(taskID, sessionID string) {
	if len(s.cards) == 0 {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	taskID = strings.TrimSpace(taskID)
	if sessionID != "" {
		if card, ok := s.cards[sessionID]; ok {
			card.Unread = false
			s.cards[sessionID] = card
		}
	}
	if taskID != "" {
		for k, card := range s.cards {
			if card.TaskID == taskID && (sessionID == "" || card.SessionID == sessionID) {
				card.Unread = false
				s.cards[k] = card
			}
		}
	}
}

func (s *botADEState) visibleCards() []adeview.ADECardSnapshot {
	if len(s.cards) == 0 {
		return nil
	}
	out := make([]adeview.ADECardSnapshot, 0, len(s.cards))
	for _, card := range s.cards {
		if card.IsBotVisible() {
			out = append(out, card)
		}
	}
	return out
}

type adeProjectGroup struct {
	key      string
	name     string
	bestPri  int
	latestAt int64
	sessions []adeview.ADECardSnapshot
}

func groupADECardsByProject(cards []adeview.ADECardSnapshot) []adeProjectGroup {
	if len(cards) == 0 {
		return nil
	}
	byKey := make(map[string]*adeProjectGroup)
	groups := make([]*adeProjectGroup, 0, len(cards))
	for _, card := range cards {
		if !card.IsBotVisible() {
			continue
		}
		name := strings.TrimSpace(card.ProjectName)
		if name == "" {
			name = strings.TrimSpace(card.ProjectID)
		}
		if name == "" {
			name = "未命名项目"
		}
		key := strings.TrimSpace(card.ProjectID)
		if key == "" {
			key = name
		}
		g := byKey[key]
		if g == nil {
			g = &adeProjectGroup{
				key:     key,
				name:    name,
				bestPri: adeCardPriority(card),
			}
			byKey[key] = g
			groups = append(groups, g)
		}
		if p := adeCardPriority(card); p < g.bestPri {
			g.bestPri = p
		}
		if card.UpdatedAt > g.latestAt {
			g.latestAt = card.UpdatedAt
		}
		g.sessions = append(g.sessions, card)
	}
	if len(groups) == 0 {
		return nil
	}
	for _, g := range groups {
		sort.SliceStable(g.sessions, func(i, j int) bool {
			pi, pj := adeCardPriority(g.sessions[i]), adeCardPriority(g.sessions[j])
			if pi != pj {
				return pi < pj
			}
			if g.sessions[i].UpdatedAt != g.sessions[j].UpdatedAt {
				return g.sessions[i].UpdatedAt > g.sessions[j].UpdatedAt
			}
			return g.sessions[i].CardKey() < g.sessions[j].CardKey()
		})
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].bestPri != groups[j].bestPri {
			return groups[i].bestPri < groups[j].bestPri
		}
		if groups[i].latestAt != groups[j].latestAt {
			return groups[i].latestAt > groups[j].latestAt
		}
		if groups[i].name != groups[j].name {
			return groups[i].name < groups[j].name
		}
		return groups[i].key < groups[j].key
	})
	out := make([]adeProjectGroup, len(groups))
	for i, g := range groups {
		out[i] = *g
	}
	return out
}

func adeCardPriority(card adeview.ADECardSnapshot) int {
	if len(card.PendingApprovals) > 0 || card.State == adeview.StateWaitingApproval {
		return 0
	}
	switch card.State {
	case adeview.StateVerifying:
		return 1
	case adeview.StateRunning, adeview.StateStarting:
		return 2
	case adeview.StateFailed:
		return 3
	case adeview.StateCompleted, adeview.StateCancelled:
		return 4
	default:
		return 5
	}
}

func countVisibleADEStates(cards []adeview.ADECardSnapshot) (activeCount, unreadCount, pendingCount int) {
	for _, c := range cards {
		if c.IsActive() {
			activeCount++
			if len(c.PendingApprovals) > 0 {
				pendingCount += len(c.PendingApprovals)
			} else if c.State == adeview.StateWaitingApproval {
				pendingCount++
			}
		} else if c.IsCompletedUnread() {
			unreadCount++
		}
	}
	return activeCount, unreadCount, pendingCount
}

// --- Event Handling & Service Dispatch ---

// onADECardEvent consumes ADECardUpdated broadcasts published on the
// events.ADECardSessionNamespace ("ade:card") namespace without blocking onCodeEvent.
func (a *App) onADECardEvent(ev events.Event) bool {
	p, ok := ev.Payload.(events.ADECardUpdated)
	if !ok {
		return false
	}
	a.bot.ade.ensureInit()
	var snap adeview.ADECardSnapshot
	parsed := false
	if raw := strings.TrimSpace(p.SnapshotJSON); raw != "" {
		if err := json.Unmarshal([]byte(raw), &snap); err == nil && strings.TrimSpace(snap.TaskID) != "" {
			parsed = true
		}
	}
	if !parsed {
		snap = adeview.ADECardSnapshot{
			CardID:    p.CardID,
			TaskID:    p.TaskID,
			SessionID: p.SessionID,
			Version:   p.Version,
			State:     adeview.ADECardState(p.State),
			UpdatedAt: time.Now().UnixMilli(),
		}
	}
	if snap.CardID == "" {
		snap.CardID = p.CardID
	}
	if snap.TaskID == "" {
		snap.TaskID = p.TaskID
	}
	if snap.SessionID == "" {
		snap.SessionID = p.SessionID
	}
	if snap.Version == 0 {
		snap.Version = p.Version
	}
	if snap.State == "" && p.State != "" {
		snap.State = adeview.ADECardState(p.State)
	}
	a.bot.ade.upsertSnapshot(snap)
	if !parsed && snap.TaskID != "" {
		a.refreshADECard(snap.TaskID, snap.SessionID)
	}
	return true
}

func (a *App) notifyADETaskChanged(taskID string) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" || a.deps.ADEView == nil {
		return
	}
	svc := a.deps.ADEView
	if a.win == nil {
		svc.NotifyTaskChanged(taskID)
		return
	}
	go svc.NotifyTaskChanged(taskID)
}

func (a *App) listADECards(ctx context.Context, includeArchived bool) ([]adeview.ADECardSnapshot, error) {
	if a.deps.ListADECards != nil {
		return a.deps.ListADECards(ctx, includeArchived)
	}
	if a.deps.ADEView != nil {
		return a.deps.ADEView.ListCards(ctx, includeArchived)
	}
	return nil, nil
}

func (a *App) getADECard(ctx context.Context, taskID, sessionID string) (adeview.ADECardSnapshot, error) {
	if a.deps.GetADECard != nil {
		snap, err := a.deps.GetADECard(ctx, taskID, sessionID)
		if err == nil {
			return snap, nil
		}
		if fb, ok := a.fallbackFinalSummaryCard(ctx, taskID, sessionID); ok {
			return fb, nil
		}
		return adeview.ADECardSnapshot{}, err
	}
	if a.deps.ADEView != nil {
		snap, err := a.deps.ADEView.GetCard(ctx, taskID, sessionID)
		if err == nil {
			return snap, nil
		}
		if fb, ok := a.fallbackFinalSummaryCard(ctx, taskID, sessionID); ok {
			return fb, nil
		}
		return adeview.ADECardSnapshot{}, err
	}
	if fb, ok := a.fallbackFinalSummaryCard(ctx, taskID, sessionID); ok {
		return fb, nil
	}
	return adeview.ADECardSnapshot{}, codedb.ErrNotFound
}

func (a *App) fallbackFinalSummaryCard(ctx context.Context, taskID, sessionID string) (adeview.ADECardSnapshot, bool) {
	if a.deps.CodeHost == nil || strings.TrimSpace(taskID) == "" {
		return adeview.ADECardSnapshot{}, false
	}
	sc, ok := a.deps.CodeHost.(codehost.TaskSummaryClient)
	if !ok {
		return adeview.ADECardSnapshot{}, false
	}
	raw, err := sc.GetTaskFinalSummary(ctx, taskID)
	if err != nil || strings.TrimSpace(raw) == "" {
		return adeview.ADECardSnapshot{}, false
	}
	snap, ok := adeview.UnmarshalFinalSummary(raw)
	if !ok {
		return adeview.ADECardSnapshot{}, false
	}
	if snap.TaskID == "" {
		snap.TaskID = taskID
	}
	if snap.SessionID == "" {
		snap.SessionID = sessionID
	}
	snap.FromFinalSummary = true
	return snap, true
}

// --- Hydration Helpers ---

func (a *App) ensureADECardsLoaded() {
	a.bot.ade.ensureInit()
	if a.bot.ade.cardsLoaded || a.bot.ade.cardsLoading {
		return
	}
	a.refreshADECardsList()
}

func (a *App) refreshADECardsList() {
	a.bot.ade.ensureInit()
	if a.bot.ade.cardsLoading {
		return
	}
	if a.deps.ListADECards == nil && a.deps.ADEView == nil {
		return
	}
	a.bot.ade.cardsLoading = true
	apply := func(cards []adeview.ADECardSnapshot, err error) {
		a.bot.ade.cardsLoading = false
		a.bot.ade.cardsLoaded = true
		if err != nil {
			return
		}
		for _, card := range cards {
			a.bot.ade.upsertSnapshot(card)
		}
	}
	if a.win == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cards, err := a.listADECards(ctx, false)
		apply(cards, err)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cards, err := a.listADECards(ctx, false)
		a.postBotUI(func() {
			apply(cards, err)
		})
	}()
}

func (a *App) ensureADECardHydrated(taskID, sessionID string) {
	taskID = strings.TrimSpace(taskID)
	sessionID = strings.TrimSpace(sessionID)
	if taskID == "" {
		return
	}
	a.bot.ade.ensureInit()
	if _, ok := a.bot.ade.lookupCard(taskID, sessionID); ok {
		return
	}
	reqKey := adeview.CardIDFor(taskID, sessionID)
	if a.bot.ade.missingKeys[reqKey] || a.bot.ade.loadingKeys[reqKey] {
		return
	}
	a.refreshADECard(taskID, sessionID)
}

func (a *App) refreshADECard(taskID, sessionID string) {
	taskID = strings.TrimSpace(taskID)
	sessionID = strings.TrimSpace(sessionID)
	if taskID == "" {
		return
	}
	a.bot.ade.ensureInit()
	reqKey := adeview.CardIDFor(taskID, sessionID)
	if a.bot.ade.loadingKeys[reqKey] {
		return
	}
	a.bot.ade.loadingKeys[reqKey] = true
	apply := func(snap adeview.ADECardSnapshot, err error) {
		delete(a.bot.ade.loadingKeys, reqKey)
		if err == nil && strings.TrimSpace(snap.TaskID) != "" {
			a.bot.ade.upsertSnapshot(snap)
			return
		}
		if _, exists := a.bot.ade.lookupCard(taskID, sessionID); !exists {
			a.bot.ade.missingKeys[reqKey] = true
		}
	}
	if a.win == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		snap, err := a.getADECard(ctx, taskID, sessionID)
		apply(snap, err)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		snap, err := a.getADECard(ctx, taskID, sessionID)
		a.postBotUI(func() {
			apply(snap, err)
		})
	}()
}

// --- Widget Helpers, History Conversion & Same-Session Dedup ---

func appendUniqueWidget(list *[]events.WidgetRef, ref events.WidgetRef) {
	if err := ref.Validate(); err != nil {
		return
	}
	for i := range *list {
		if (*list)[i].Kind == ref.Kind && (*list)[i].TaskID == ref.TaskID && (*list)[i].SessionID == ref.SessionID {
			return
		}
		if (*list)[i].Kind == ref.Kind && (*list)[i].TaskID == ref.TaskID && ((*list)[i].SessionID == "" || ref.SessionID == "") {
			if (*list)[i].SessionID == "" && ref.SessionID != "" {
				(*list)[i].SessionID = ref.SessionID
			}
			return
		}
	}
	*list = append(*list, ref)
}

func collectTurnWidgets(msgs []botMessage) []events.WidgetRef {
	var out []events.WidgetRef
	for _, m := range msgs {
		for _, w := range m.Widgets {
			if w.Kind == events.WidgetKindADETask && strings.TrimSpace(w.TaskID) != "" {
				appendUniqueWidget(&out, w)
			}
		}
	}
	return out
}

// computeBotThreadWidgetOwnership returns taskID -> first row index in rows
// that references taskID. Only that first row renders the inline card; any
// subsequent row referencing the same taskID renders a lightweight anchor chip.
func computeBotThreadWidgetOwnership(rows []botRenderRow, messages []botMessage, streamWidgets []events.WidgetRef) map[string]int {
	owners := make(map[string]int)
	for rowIdx, row := range rows {
		if row.kind != botRowAssistantTurn {
			continue
		}
		for i := row.startIdx; i < row.endIdx && i < len(messages); i++ {
			for _, w := range messages[i].Widgets {
				if w.Kind == events.WidgetKindADETask && w.TaskID != "" {
					if _, exists := owners[w.TaskID]; !exists {
						owners[w.TaskID] = rowIdx
					}
				}
			}
		}
		if row.streaming {
			for _, w := range streamWidgets {
				if w.Kind == events.WidgetKindADETask && w.TaskID != "" {
					if _, exists := owners[w.TaskID]; !exists {
						owners[w.TaskID] = rowIdx
					}
				}
			}
		}
	}
	return owners
}

// convertSessionRecords converts sessionlog records (preserving Widgets and
// standalone ADEAction records) into UI botMessages.
func convertSessionRecords(records []sessionlog.Record) []botMessage {
	out := make([]botMessage, 0, len(records))
	for _, rec := range records {
		if rec.ADEAction != nil && !rec.Message.IsConversation() {
			cp := *rec.ADEAction
			out = append(out, botMessage{
				Role:      "ade_action",
				Content:   cp.Brief,
				ADEAction: &cp,
			})
			continue
		}
		m := rec.Message
		switch m.Role {
		case "user":
			out = append(out, botMessage{
				Role:        "user",
				Content:     m.Content,
				Attachments: m.Attachments,
				Reasoning:   m.Reasoning,
				MsgID:       m.MsgID,
				Lane:        events.Lane(m.Lane),
			})
		case "assistant":
			bm := botMessage{
				Role:         "assistant",
				Content:      m.Content,
				Reasoning:    m.Reasoning,
				ThinkingOpen: false,
				MsgID:        m.MsgID,
				StopReason:   string(m.StopReason),
				Lane:         events.Lane(m.Lane),
			}
			for _, tc := range m.ToolCalls {
				bm.Tools = append(bm.Tools, botToolCall{
					ID:     tc.ID,
					Name:   tc.Name,
					Status: events.ToolStatusSuccess,
					Args:   compactRawJSON(tc.Input),
				})
			}
			for _, w := range rec.Widgets {
				appendUniqueWidget(&bm.Widgets, w)
			}
			out = append(out, bm)
		case "tool":
			if len(out) > 0 && out[len(out)-1].Role == "assistant" {
				last := &out[len(out)-1]
				if idx := findToolIndex(last.Tools, m.ToolCallID); idx >= 0 {
					last.Tools[idx].Output = truncateToolOutput(m.Content)
				} else {
					name := m.ToolName
					if name == "" {
						name = "工具"
					}
					last.Tools = append(last.Tools, botToolCall{
						ID:     m.ToolCallID,
						Name:   name,
						Status: events.ToolStatusSuccess,
						Output: truncateToolOutput(m.Content),
					})
				}
				for _, w := range rec.Widgets {
					appendUniqueWidget(&last.Widgets, w)
				}
			}
		case "system":
			continue
		}
	}
	return out
}

// --- Persistent Composer-Top-Right Bot ADE Entry & Model-Selector-Style Popover ---

// resolveMascotState derives the entrance mascot's animation state with brief
// (~3.5s) celebratory feedback when work finishes, then settling back into calm
// Idle so completed chats never bounce endlessly.
func (s *botADEState) resolveMascotState(rawState CompanionState, activeCount, pendingCount int, now time.Time) CompanionState {
	rawState = normalizeCompanionState(rawState)
	if pendingCount > 0 {
		s.mascotHadActive = true
		s.mascotDoneUntil = time.Time{}
		s.mascotLastRawState = rawState
		return CompanionStateConfused
	}
	if activeCount > 0 {
		s.mascotHadActive = true
		s.mascotDoneUntil = time.Time{}
		s.mascotLastRawState = rawState
		if isWorkingCompanionState(rawState) {
			return rawState
		}
		return CompanionStateWorking
	}
	if isWorkingCompanionState(rawState) {
		if isActiveWorkingCompanionState(rawState) {
			s.mascotHadActive = true
			s.mascotDoneUntil = time.Time{}
		}
		s.mascotLastRawState = rawState
		return rawState
	}

	justFinishedActive := s.mascotHadActive
	justEnteredDone := (rawState == CompanionStateDone || rawState == CompanionStateHappy) &&
		s.mascotLastRawState != "" &&
		s.mascotLastRawState != CompanionStateDone &&
		s.mascotLastRawState != CompanionStateHappy
	if justFinishedActive || justEnteredDone {
		s.mascotDoneUntil = now.Add(mascotDoneCelebrateDuration)
	}
	s.mascotHadActive = false
	s.mascotLastRawState = rawState

	if !s.mascotDoneUntil.IsZero() && now.Before(s.mascotDoneUntil) {
		return CompanionStateHappy
	}
	s.mascotDoneUntil = time.Time{}
	return CompanionStateIdle
}

func (a *App) resolveADEEntryMascot(activeCount, pendingCount int, now time.Time) (botCompanionEntry, CompanionState) {
	bz, state := a.mainBotEntry()
	return bz, a.bot.ade.resolveMascotState(state, activeCount, pendingCount, now)
}

func formatBotADETooltip(activeCount, unreadCount, pendingCount int) string {
	switch {
	case pendingCount > 0:
		return fmt.Sprintf("ADE 会话 · %d 个进行中 · %d 项待审批", activeCount, pendingCount)
	case activeCount > 0 && unreadCount > 0:
		return fmt.Sprintf("ADE 会话 · %d 个进行中 · %d 个待查看", activeCount, unreadCount)
	case activeCount > 0:
		return fmt.Sprintf("ADE 会话 · %d 个进行中", activeCount)
	case unreadCount > 0:
		return fmt.Sprintf("ADE 会话 · %d 个待查看", unreadCount)
	default:
		return "ADE 会话 · 点击查看进行中与待查看会话"
	}
}

// renderBotComposerADEEntry mounts the frameless entrance Bot desktop-pet
// mascot perched cleanly on the top-right edge of the composer ONLY for the
// built-in first 「糖包」 instance, toggling the floating ADE popover.
func (a *App) renderBotComposerADEEntry(c *ui.Context, pal cds.Palette, bz botCompanionEntry) {
	if !tangma.IsBuiltinCompanion(bz.Spec.Slug) {
		return
	}
	a.ensureADECardsLoaded()
	visible := a.bot.ade.visibleCards()
	activeCount, unreadCount, pendingCount := countVisibleADEStates(visible)
	petBz, mascotState := a.resolveADEEntryMascot(activeCount, pendingCount, time.Now())
	tip := formatBotADETooltip(activeCount, unreadCount, pendingCount)

	ui.Box(c).
		Attach(ui.AnchorTopRight, ui.AnchorBottomRight).
		Right(10).
		Top(5).
		Shrink(0).
		Children(func() {
			entryBtn := renderDesktopPetMascot(c, pal, desktopPetOptions{
				Avatar:       petBz.Spec.Avatar,
				State:        mascotState,
				Slug:         petBz.Spec.Slug,
				Name:         petBz.DisplayName,
				Label:        "ADE 任务入口",
				AvatarLabel:  "ADE 助手形象",
				Tooltip:      tip,
				ActiveCount:  activeCount + unreadCount,
				PendingCount: pendingCount,
				Expanded:     a.bot.ade.panelOpen,
				Width:        desktopPetDefaultW,
				Height:       desktopPetDefaultH,
			})

			if entryBtn.Clicked() {
				a.bot.ade.panelOpen = !a.bot.ade.panelOpen
				if a.bot.ade.panelOpen {
					a.refreshADECardsList()
					visible = a.bot.ade.visibleCards()
				}
			}

			if a.bot.ade.panelOpen {
				a.renderBotADEPanel(c, pal, entryBtn, visible)
			}
		})
}

// renderBotComposerADEPill shows a minimal subtle ADE status entry in the
// composer footer for non-builtin instances ONLY when there are active, unread,
// or pending ADE cards (keeping non-builtin composers completely uncluttered
// when idle).
func (a *App) renderBotComposerADEPill(c *ui.Context, pal cds.Palette, bz botCompanionEntry) {
	if tangma.IsBuiltinCompanion(bz.Spec.Slug) {
		return
	}
	a.ensureADECardsLoaded()
	visible := a.bot.ade.visibleCards()
	activeCount, unreadCount, pendingCount := countVisibleADEStates(visible)
	if activeCount == 0 && unreadCount == 0 && pendingCount == 0 && !a.bot.ade.panelOpen {
		return
	}

	labelText := "ADE"
	dotKind := cds.StatusReady
	switch {
	case pendingCount > 0:
		labelText = fmt.Sprintf("ADE · %d 待审批", pendingCount)
		dotKind = cds.StatusPending
	case activeCount > 0:
		labelText = fmt.Sprintf("ADE · %d 运行中", activeCount)
		dotKind = cds.StatusRunning
	case unreadCount > 0:
		labelText = fmt.Sprintf("ADE · %d 待查看", unreadCount)
		dotKind = cds.StatusActive
	}
	tip := formatBotADETooltip(activeCount, unreadCount, pendingCount)

	entryBtn := ui.ButtonBase(c).
		Height(cds.ButtonHeightSM).
		Padding(0, 8).
		Radius(cds.RadiusBtnSM).
		Shrink(0).
		AlignItems(ui.Center).
		Gap(5).
		Expanded(a.bot.ade.panelOpen).
		Label("ADE 任务入口").
		Tooltip(tip)
	cds.InteractiveCursor(entryBtn)
	bg := ui.Transparent
	fg := pal.TextMuted
	border := ui.Transparent
	if a.bot.ade.panelOpen {
		bg = pal.SurfaceHover
		fg = pal.TextPrimary
		border = pal.Border
	} else if pendingCount > 0 {
		bg = pal.WarningSubtle
		fg = pal.Warning
		border = pal.Warning.Alpha(0.30)
	} else if activeCount > 0 {
		bg = pal.BrandSubtle
		fg = pal.Brand
		border = pal.Brand.Alpha(0.28)
	} else if entryBtn.Pressed() {
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
	} else if entryBtn.Hovered() {
		bg = pal.SurfaceHover
		fg = pal.TextPrimary
	}
	entryBtn.Background(bg).Border(1, border).Transition(cds.ColorTransition(c)).FocusRing(true)
	entryBtn.Children(func() {
		cds.StatusIndicator(c, pal, dotKind)
		ui.Text(c, labelText).
			FontSize(cds.TextMicro).
			FontWeight(cds.WeightMedium).
			TextColor(fg).
			SingleLine()
	})

	if entryBtn.Clicked() {
		a.bot.ade.panelOpen = !a.bot.ade.panelOpen
		if a.bot.ade.panelOpen {
			a.refreshADECardsList()
			visible = a.bot.ade.visibleCards()
		}
	}

	if a.bot.ade.panelOpen {
		a.renderBotADEPanel(c, pal, entryBtn, visible)
	}
}

func (a *App) renderBotADEPanel(
	c *ui.Context,
	pal cds.Palette,
	anchor ui.Element,
	visible []adeview.ADECardSnapshot,
) {
	winW, winH := c.Size()
	panelW := float32(340)
	if winW > 0 {
		availW := winW - cds.Space4
		if availW < 200 {
			availW = 200
		}
		if panelW > availW {
			panelW = availW
		}
	}
	maxH := float32(320)
	if winH > 0 {
		availH := winH - cds.Space8
		if availH < 160 {
			availH = 160
		}
		if maxH > availH {
			maxH = availH
		}
	}

	groups := groupADECardsByProject(visible)

	ui.PopoverBase(c, anchor, &a.bot.ade.panelOpen, func(panel ui.Element) {
		panel.AttachTo(anchor, ui.AnchorTopEnd, ui.AnchorBottomEnd).
			Margin(0, 0, 4, 0).
			Width(panelW).
			MaxHeight(maxH).
			Radius(12).
			Background(pal.Surface3).
			Border(1, pal.BorderStrong).
			Shadow(0, 12, 32, 0, pal.ShadowLG).
			Transition(cds.EnterPop(c)).
			Clip().
			Label("ADE 任务面板")

		ui.Scroll(c).
			FillWidth().
			Grow(1).
			MinHeight(0).
			Padding(6).
			Gap(2).
			Label("ADE 会话列表").
			Children(func() {
				if len(groups) == 0 {
					ui.Box(c).FillWidth().Padding(cds.Space4).Center().Children(func() {
						ui.Text(c, "暂无进行中或待查看的会话").
							FontSize(cds.TextCaption).
							TextColor(pal.TextMuted)
					})
					return
				}
				a.renderADEProjectGroups(c, pal, groups, "panel")
			})

		cds.Divider(c, pal)
		ui.Row(c).
			FillWidth().
			Shrink(0).
			Padding(cds.Space1).
			Children(func() {
				fBtn := ui.ButtonBase(c).
					FillWidth().
					Padding(8, 10).
					Radius(cds.RadiusBtn).
					Justify(ui.Start).
					AlignItems(ui.Center).
					Gap(cds.Space2).
					Label("打开糖码工作区")
				fBtn.FocusRing(true)
				cds.InteractiveCursor(fBtn)
				if fBtn.Pressed() {
					fBtn.Background(pal.SurfacePressed)
				} else if fBtn.Hovered() {
					fBtn.Background(pal.SurfaceHover)
				}
				fBtn.Children(func() {
					cds.IconView(c, "code", cds.IconSizeSM, pal.TextSecondary)
					ui.Text(c, "打开糖码工作区").
						FontSize(cds.TextCaption).
						FontWeight(500).
						TextColor(pal.TextSecondary).
						SingleLine()
				})
				if fBtn.Clicked() {
					a.bot.ade.panelOpen = false
					a.workspace = cds.WorkspaceCode
					a.SetSettingsOpen(false)
				}
			})
	})
}

// --- Shared Project-Grouped Single-Line Session Rendering (SelectPopover Style) ---

func (a *App) renderADEProjectGroups(c *ui.Context, pal cds.Palette, groups []adeProjectGroup, keyPrefix string) {
	sessionIndex := 0
	for gi, g := range groups {
		c.Key(fmt.Sprintf("%s:proj:%d:%s", keyPrefix, gi, g.key))
		topPad := float32(4)
		if gi > 0 {
			topPad = 10
		}
		ui.Row(c).
			FillWidth().
			Padding(topPad, 8, 4, 8).
			AlignItems(ui.Center).
			Children(func() {
				ui.Text(c, g.name).
					FontSize(cds.TextMicro).
					FontWeight(600).
					TextColor(pal.TextMuted).
					SingleLine()
			})

		for _, snap := range g.sessions {
			c.Key(fmt.Sprintf("%s:sess:%d:%s", keyPrefix, sessionIndex, snap.CardKey()))
			sessionIndex++
			a.renderADESessionRow(c, pal, snap)
		}
	}
}

func (a *App) renderADESessionRow(c *ui.Context, pal cds.Palette, snap adeview.ADECardSnapshot) {
	name := a.adeSessionDisplayName(snap)
	stageLabel, stageColor, dotKind := adeSessionStageMeta(pal, snap)

	row := ui.ButtonBase(c).
		FillWidth().
		Height(34).
		Padding(0, 10).
		Radius(cds.RadiusBtn).
		Gap(cds.Space2).
		Justify(ui.SpaceBetween).
		AlignItems(ui.Center).
		Label("打开 ADE 会话 " + name).
		Tooltip(name + " · " + stageLabel)
	row.FocusRing(true)
	cds.InteractiveCursor(row)

	rowBg := ui.Transparent
	switch {
	case row.Pressed():
		rowBg = pal.SurfacePressed
	case row.Hovered():
		rowBg = pal.SurfaceHover
	}
	row.Background(rowBg)

	row.Children(func() {
		ui.Row(c).
			Grow(1).
			MinWidth(0).
			Gap(cds.Space2).
			AlignItems(ui.Center).
			Children(func() {
				a.renderADESessionLogo(c, pal, snap)
				ui.Text(c, name).
					FontSize(cds.TextFootnote).
					FontWeight(400).
					TextColor(pal.TextPrimary).
					SingleLine().
					MinWidth(0).
					Shrink(1)
			})

		ui.Row(c).
			Shrink(0).
			AlignItems(ui.Center).
			Gap(cds.Space1).
			Children(func() {
				cds.StatusDotAnimated(c, pal, dotKind)
				ui.Text(c, stageLabel).
					FontSize(cds.TextMicro).
					FontWeight(500).
					TextColor(stageColor).
					SingleLine().
					MaxWidth(120)
			})
	})

	if row.Clicked() {
		a.openADESessionFromBot(snap)
	}
}

// --- Inline Widgets Rendering (SelectPopover-Style Session List + Deduplicated Anchor) ---

func (a *App) renderInlineADEWidgets(
	c *ui.Context,
	pal cds.Palette,
	_ string,
	_ bool,
	widgets []events.WidgetRef,
	rowIdx int,
	owners map[string]int,
	onFocusOwner func(ownerRow int),
) {
	if len(widgets) == 0 {
		return
	}
	a.bot.ade.ensureInit()

	var visibleSnaps []adeview.ADECardSnapshot
	seenCardKeys := make(map[string]bool)
	var loadingRefs []events.WidgetRef
	highlighted := false

	for _, ref := range widgets {
		if ref.Kind != events.WidgetKindADETask || strings.TrimSpace(ref.TaskID) == "" {
			continue
		}
		a.ensureADECardHydrated(ref.TaskID, ref.SessionID)
		ownerRow, hasOwner := owners[ref.TaskID]
		isPrimary := !hasOwner || ownerRow == rowIdx
		snap, hasSnap := a.bot.ade.lookupCard(ref.TaskID, ref.SessionID)

		if !isPrimary {
			if hasSnap && snap.IsBotVisible() {
				c.Key(fmt.Sprintf("ade-anchor:%d:%s", rowIdx, ref.TaskID))
				a.renderADECardAnchor(c, pal, ref, snap, ownerRow, onFocusOwner)
			}
			continue
		}

		if hasSnap {
			if snap.IsBotVisible() {
				k := snap.CardKey()
				if !seenCardKeys[k] {
					seenCardKeys[k] = true
					visibleSnaps = append(visibleSnaps, snap)
				}
				if a.bot.ade.highlightTaskID != "" && a.bot.ade.highlightTaskID == snap.TaskID {
					highlighted = true
				}
			}
			continue
		}

		reqKey := adeview.CardIDFor(ref.TaskID, ref.SessionID)
		if !a.bot.ade.missingKeys[reqKey] {
			loadingRefs = append(loadingRefs, ref)
		}
	}

	groups := groupADECardsByProject(visibleSnaps)
	if len(groups) > 0 {
		card := ui.Column(c).
			FillWidth().
			MaxWidth(440).
			Padding(6).
			Gap(2).
			Radius(12).
			Background(pal.Surface1).
			Border(1, pal.Border).
			Label("ADE 会话状态卡")
		if highlighted {
			card.ScrollIntoView()
			a.bot.ade.highlightTaskID = ""
		}
		card.Children(func() {
			a.renderADEProjectGroups(c, pal, groups, fmt.Sprintf("inline-%d", rowIdx))
		})
	}

	if len(loadingRefs) > 0 {
		c.Key(fmt.Sprintf("ade-loading:%d:%s", rowIdx, loadingRefs[0].TaskID))
		ui.Row(c).
			FillWidth().
			MaxWidth(440).
			Height(34).
			Padding(0, 10).
			Radius(12).
			Background(pal.Surface1).
			Border(1, pal.Border).
			AlignItems(ui.Center).
			Gap(cds.Space2).
			Children(func() {
				cds.Spinner(c, pal, cds.IconSizeXS, pal.Brand)
				ui.Text(c, "正在加载会话状态…").
					FontSize(cds.TextCaption).
					TextColor(pal.TextMuted).
					SingleLine()
			})
	}
}

func (a *App) renderADECardAnchor(
	c *ui.Context,
	pal cds.Palette,
	ref events.WidgetRef,
	snap adeview.ADECardSnapshot,
	ownerRow int,
	onFocusOwner func(int),
) {
	title := a.adeSessionDisplayName(snap)
	stageLabel, stageColor, dotKind := adeSessionStageMeta(pal, snap)

	btn := ui.ButtonBase(c).
		Height(26).
		Padding(0, 8).
		Radius(cds.RadiusPill).
		AlignItems(ui.Center).
		Justify(ui.Start).
		Gap(6).
		Background(pal.Surface1).
		Border(1, pal.Border).
		Label("定位到会话卡片 " + title)
	if btn.Hovered() {
		btn.Background(pal.SurfaceHover)
	}
	cds.InteractiveCursor(btn)
	btn.Children(func() {
		cds.StatusDotAnimated(c, pal, dotKind)
		ui.Text(c, "↑ "+title).
			FontSize(cds.TextMicro).
			TextColor(pal.TextSecondary).
			SingleLine()
		ui.Text(c, stageLabel).
			FontSize(cds.TextMicro).
			FontWeight(500).
			TextColor(stageColor).
			SingleLine()
	})
	if btn.Clicked() {
		a.bot.ade.highlightTaskID = ref.TaskID
		if onFocusOwner != nil {
			onFocusOwner(ownerRow)
		}
	}
}

// renderADEActionNotice renders a persisted human action on an ADE card
// as a compact left-aligned status line in the conversation transcript.
func (a *App) renderADEActionNotice(c *ui.Context, pal cds.Palette, act events.ADEActionRecord) {
	text := formatADEActionRecordText(act)
	ui.Row(c).
		FillWidth().
		Justify(ui.Start).
		AlignItems(ui.Center).
		Padding(2, 2).
		Gap(5).
		Label("ADE 操作记录 " + text).
		Children(func() {
			cds.IconView(c, adeActionIcon(act.Kind), cds.IconSizeXS, pal.TextMuted)
			ui.Text(c, text).
				FontSize(cds.TextMicro).
				TextColor(pal.TextMuted).
				SingleLine().
				MinWidth(0).
				Shrink(1)
		})
}

// --- Navigation & Read-State Synchronization ---

func (a *App) openADESessionFromBot(snap adeview.ADECardSnapshot) {
	a.bot.ade.markSessionReadLocal(snap.TaskID, snap.SessionID)
	if snap.SessionID != "" && a.deps.CodeHost != nil {
		_ = a.deps.CodeHost.MarkSessionRead(context.Background(), snap.SessionID)
	}
	a.OpenCodeTask(snap.ProjectID, snap.TaskID, snap.SessionID)
	a.notifyADETaskChanged(snap.TaskID)
}

// OpenCodeTask switches the native shell to WorkspaceCode, closes any open
// Bot ADE popover, expands and focuses the matching project, selects the task,
// and activates the exact session (agent chat or terminal tab).
func (a *App) OpenCodeTask(projectID, taskID, sessionID string) {
	a.bot.ade.panelOpen = false
	a.workspace = cds.WorkspaceCode
	a.SetSettingsOpen(false)
	a.ensureCodeInit()

	projectID = strings.TrimSpace(projectID)
	taskID = strings.TrimSpace(taskID)
	sessionID = strings.TrimSpace(sessionID)

	findTask := func() *codeTask {
		for i := range a.code.tasks {
			if a.code.tasks[i].ID == taskID {
				return &a.code.tasks[i]
			}
		}
		return nil
	}

	var matched *codeTask
	if taskID != "" {
		matched = findTask()
	}
	hasSession := sessionID == ""
	if matched != nil && sessionID != "" {
		for _, ts := range matched.Sessions {
			if ts.ID == sessionID {
				hasSession = true
				break
			}
		}
		if !hasSession && a.findWorkspaceTermTab(matched.ID, sessionID) != nil {
			hasSession = true
		}
	}
	if (matched == nil && taskID != "") || !hasSession || (projectID != "" && len(a.code.projectRecords) == 0) {
		if a.deps.CodeHost != nil {
			if projects, tasks, err := readCodeWorkspace(a.deps.CodeHost); err == nil {
				a.mergeCodeWorkspace(projects, tasks)
				if taskID != "" {
					matched = findTask()
				}
			}
		}
	}

	projPath := ""
	if matched != nil && matched.ProjectPath != "" {
		projPath = matched.ProjectPath
	} else if projectID != "" {
		for _, rec := range a.code.projectRecords {
			if rec.ID == projectID && rec.RootPath != "" {
				projPath = rec.RootPath
				break
			}
		}
	}
	if projPath != "" {
		a.code.activeProject = projPath
	}

	if taskID != "" {
		if matched != nil {
			a.selectCodeTask(taskID)
		} else {
			a.code.activeTaskID = taskID
		}
	}
	if sessionID != "" {
		if task := a.activeCodeTask(); task != nil && (taskID == "" || task.ID == taskID) {
			if a.findWorkspaceTermTab(task.ID, sessionID) != nil {
				a.selectWorkspaceTermTab(task, sessionID)
			} else {
				a.selectWorkspaceAgentTab(task, sessionID)
			}
		}
	}
}

// --- Session Logo, Display Name & Stage Formatting Helpers ---

func (a *App) renderADESessionLogo(c *ui.Context, pal cds.Palette, snap adeview.ADECardSnapshot) ui.Element {
	if snap.SessionKind == codedb.ShellTab {
		return cds.BrandIconWithFallback(c, pal, cds.IconSizeMD, "terminal", pal.TextSecondary, pal.TextPrimary, adeShellBrandHints(snap)...)
	}
	fallback := "engine"
	if snap.SessionKind == codedb.CLITab {
		fallback = "terminal"
	}
	var hints []string
	if eid := strings.TrimSpace(snap.EngineID); eid != "" {
		if eng, ok := a.codeEngineByID(eid); ok {
			if strings.TrimSpace(eng.Icon) != "" {
				hints = append(hints, eng.Icon)
			}
			hints = append(hints, eid)
			if eng.Label != "" {
				hints = append(hints, eng.Label)
			}
			if strings.TrimSpace(eng.Command) != "" {
				hints = append(hints, filepath.Base(eng.Command))
			}
		} else {
			hints = append(hints, eid)
		}
	}
	if m := strings.TrimSpace(snap.Model); m != "" {
		hints = append(hints, m)
	}
	if t := strings.TrimSpace(snap.SessionTitle); t != "" {
		hints = append(hints, t)
	}
	return cds.BrandIconWithFallback(c, pal, cds.IconSizeMD, fallback, pal.TextSecondary, pal.TextPrimary, hints...)
}

func adeShellBrandHints(snap adeview.ADECardSnapshot) []string {
	var hints []string
	if icon := shellBrandIconForCmd(snap.EngineID, nil); icon != "" {
		hints = append(hints, icon)
	}
	if eid := strings.TrimSpace(snap.EngineID); eid != "" {
		hints = append(hints, eid)
	}
	if t := strings.TrimSpace(snap.SessionTitle); t != "" {
		hints = append(hints, t)
	}
	return hints
}

func (a *App) adeSessionDisplayName(snap adeview.ADECardSnapshot) string {
	if s := strings.TrimSpace(snap.SessionTitle); s != "" {
		return s
	}
	if t := strings.TrimSpace(snap.TaskTitle); t != "" && t != "未命名任务" {
		return t
	}
	if eid := strings.TrimSpace(snap.EngineID); eid != "" {
		if lbl := strings.TrimSpace(a.codeEngineSelectorLabel(eid)); lbl != "" {
			return lbl
		}
		return eid
	}
	if snap.SessionKind == codedb.ShellTab {
		return "本地终端"
	}
	return "未命名会话"
}

func adeSessionStageMeta(pal cds.Palette, snap adeview.ADECardSnapshot) (label string, color ui.Color, dot cds.StatusKind) {
	if len(snap.PendingApprovals) > 0 || snap.State == adeview.StateWaitingApproval {
		return "待审批", pal.Warning, cds.StatusPending
	}
	switch snap.State {
	case adeview.StateVerifying:
		return "验证中", pal.Brand, cds.StatusRunning
	case adeview.StateStarting:
		return "启动中", pal.Brand, cds.StatusRunning
	case adeview.StateRunning:
		stage := compactADEStageStep(snap.CurrentStep)
		if stage == "" {
			stage = "执行中"
		}
		return stage, pal.Brand, cds.StatusRunning
	case adeview.StateCompleted:
		return "待查看", pal.Success, cds.StatusActive
	case adeview.StateFailed:
		return "失败·待查看", pal.Danger, cds.StatusError
	case adeview.StateCancelled:
		return "已中止·待查看", pal.TextMuted, cds.StatusReady
	default:
		return "已就绪", pal.TextMuted, cds.StatusReady
	}
}

func compactADEStageStep(step string) string {
	s := strings.TrimSpace(step)
	switch s {
	case "", "正在执行…", "正在执行":
		return "执行中"
	case "正在思考…", "正在思考":
		return "思考中"
	case "正在启动引擎会话…":
		return "启动中"
	}
	runes := []rune(s)
	if len(runes) > 16 {
		return strings.TrimSpace(string(runes[:15])) + "…"
	}
	return s
}

func formatADEActionRecordText(act events.ADEActionRecord) string {
	if b := strings.TrimSpace(act.Brief); b != "" {
		return b
	}
	switch strings.ToLower(strings.TrimSpace(act.Kind)) {
	case "approve":
		return "你批准了任务 " + act.TaskID + " 的审批请求"
	case "reject":
		return "你拒绝了任务 " + act.TaskID + " 的审批请求"
	case "cancel":
		return "你中断了任务 " + act.TaskID + " 的当前轮次"
	case "prompt":
		return "你向任务 " + act.TaskID + " 发送了追问"
	case "verify":
		return "你运行了任务 " + act.TaskID + " 的验证"
	default:
		return "你操作了任务 " + act.TaskID
	}
}

func adeActionIcon(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "approve":
		return "shield-check"
	case "reject":
		return "shield-off"
	case "cancel":
		return "stop"
	case "verify":
		return "check-circle"
	default:
		return "code"
	}
}
