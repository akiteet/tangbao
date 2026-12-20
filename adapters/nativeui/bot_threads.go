package nativeui

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/egoist/mygo/ui"
	"os"
	"path/filepath"
	"strings"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

// --- Companion & Session Backend Operations ---

func (a *App) companionRootDir() string {
	if a.deps.CompanionDir != nil {
		if d := strings.TrimSpace(a.deps.CompanionDir()); d != "" {
			return d
		}
	}
	if d := strings.TrimSpace(a.deps.Dir); d != "" {
		return filepath.Join(d, "companions")
	}
	if d := strings.TrimSpace(a.deps.StateDir); d != "" {
		return filepath.Join(d, "companions")
	}
	return ""
}

func (a *App) sessionStateRoot() string {
	if d := strings.TrimSpace(a.deps.StateDir); d != "" {
		return d
	}
	if d := strings.TrimSpace(a.deps.Dir); d != "" {
		return d
	}
	if root := a.companionRootDir(); root != "" {
		return filepath.Dir(root)
	}
	return ""
}

func (a *App) resolveSessionPath(tabID string) (string, error) {
	root := a.sessionStateRoot()
	if root == "" {
		return "", errors.New("未配置会话数据目录")
	}
	path, err := tangma.SessionPath(root, tabID)
	if err != nil {
		return "", err
	}
	if slug, chat, ok := parseCompanionTabID(tabID); ok {
		if companionRoot := a.companionRootDir(); companionRoot != "" {
			return filepath.Join(companionRoot, slug, "sessions", chat+".jsonl"), nil
		}
	}
	return path, nil
}

func (a *App) ensureThread(tabID string) *botThread {
	if a.bot.threads == nil {
		a.bot.threads = make(map[string]*botThread)
	}
	th := a.bot.threads[tabID]
	if th == nil {
		th = &botThread{
			tabID:       tabID,
			pinToBottom: true,
			list: ui.ListState{
				FollowEnd: true,
			},
		}
		a.bot.threads[tabID] = th
	}
	return th
}

func (a *App) resolveCompanionContextWindow(spec tangma.CompanionSpec) int {
	if !a.bot.providersLoaded && a.deps.Providers != nil {
		a.refreshProviders()
	}
	providerID, model := a.botRunModel(spec)
	if entry := configuredModel(a.bot.providers, providerID, model); entry.ContextWindow > 0 {
		return entry.ContextWindow
	}
	return botDefaultContextWindow
}

func (a *App) resolveThreadContextWindow(tabID string) int {
	if slug, _, ok := parseCompanionTabID(tabID); ok {
		for _, bz := range a.bot.companions {
			if bz.Spec.Slug == slug {
				return a.resolveCompanionContextWindow(bz.Spec)
			}
		}
	}
	if bz, ok := a.activeCompanionEntry(); ok {
		return a.resolveCompanionContextWindow(bz.Spec)
	}
	return botDefaultContextWindow
}

func estimateBotMessages(messages []botMessage, window int) int {
	if len(messages) == 0 {
		return 0
	}
	if window <= 0 {
		window = botDefaultContextWindow
	}
	raw := make([]agent.Message, 0, len(messages))
	for _, m := range messages {
		am := agent.Message{
			Role:        m.Role,
			Content:     m.Content,
			Reasoning:   m.Reasoning,
			Attachments: m.Attachments,
		}
		for _, tc := range m.Tools {
			var in json.RawMessage
			if strings.HasPrefix(strings.TrimSpace(tc.Args), "{") && json.Valid([]byte(tc.Args)) {
				in = json.RawMessage(tc.Args)
			}
			am.ToolCalls = append(am.ToolCalls, agent.ToolCall{ID: tc.ID, Name: tc.Name, Input: in})
		}
		raw = append(raw, am)
		for _, tc := range m.Tools {
			if tc.Output != "" {
				raw = append(raw, agent.Message{Role: "tool", ToolCallID: tc.ID, ToolName: tc.Name, Content: tc.Output})
			}
		}
	}
	return agent.EstimateContext(raw, window).Tokens
}

type botLoadedJournal struct {
	botMsgs            []botMessage
	plan               []botPlanItem
	usageStats         tangma.SessionUsageStats
	compactCount       int
	estimatedCtxTokens int
	hasMsgs            bool
	err                error
}

func readBotThreadJournal(path string, running bool, ctxWindow int) botLoadedJournal {
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		return botLoadedJournal{}
	}
	var msgs []agent.Message
	var records []sessionlog.Record
	var usageStats tangma.SessionUsageStats
	var err error
	if running {
		_, err = sessionlog.Visit(path, func(record sessionlog.Record) error {
			if record.Message.IsConversation() || record.Message.Role == "system" {
				msgs = append(msgs, record.Message)
			}
			records = append(records, record)
			return nil
		})
		if err == nil {
			usageStats = tangma.AccumulateSessionUsage(records)
		}
	} else {
		if err = tangma.ReconcileRunState(path); err != nil {
			return botLoadedJournal{err: fmt.Errorf("reconcile native run: %w", err)}
		}
		if _, err = sessionlog.ReconcileLedger(path); err != nil {
			return botLoadedJournal{err: fmt.Errorf("reconcile tool ledger: %w", err)}
		}
		var malformed int
		records, malformed, err = sessionlog.Read(path)
		if err == nil {
			msgs = make([]agent.Message, 0, len(records))
			validRecords := make([]sessionlog.Record, 0, len(records))
			for _, record := range records {
				// Match tangma.LoadSessionWithUsage: skip context summary markers when
				// malformed records could invalidate journal indices, and omit standalone
				// ADE action records from agent messages / usage accumulation while keeping
				// records intact for convertSessionRecords.
				if malformed > 0 && record.Message.Role == "system" && record.Message.Name == agent.ContextSummaryName {
					continue
				}
				if record.ADEAction != nil && !record.Message.IsConversation() {
					continue
				}
				validRecords = append(validRecords, record)
				msgs = append(msgs, record.Message)
			}
			usageStats = tangma.AccumulateSessionUsage(validRecords)
		}
	}
	if err != nil {
		return botLoadedJournal{err: err}
	}

	var botMsgs []botMessage
	if len(records) > 0 {
		botMsgs = convertSessionRecords(records)
	} else {
		botMsgs = convertAgentMessages(msgs)
	}

	var restoredPlan []botPlanItem
	compacts := 0
	for _, m := range msgs {
		switch {
		case m.Role == "user":
			restoredPlan = nil
		case m.Role == "tool" && m.ToolName == "todo":
			trimmed := strings.TrimSpace(m.Content)
			if strings.HasPrefix(trimmed, "[") && json.Valid([]byte(trimmed)) {
				restoredPlan = parsePlanEntries([]byte(trimmed))
			}
		case m.Role == "system" && m.Name == agent.ContextSummaryName:
			compacts++
		}
	}

	estimatedCtxTokens := 0
	if usageStats.ContextUsed == 0 && len(msgs) > 0 {
		w := ctxWindow
		if w <= 0 {
			w = usageStats.ContextWindow
		}
		sess := agent.Session{Messages: msgs, ContextWindow: w}
		estimatedCtxTokens = sess.EstimateContext().Tokens
	}

	return botLoadedJournal{
		botMsgs:            botMsgs,
		plan:               restoredPlan,
		usageStats:         usageStats,
		compactCount:       compacts,
		estimatedCtxTokens: estimatedCtxTokens,
		hasMsgs:            len(msgs) > 0,
	}
}

func (a *App) applyLoadedThreadJournal(th *botThread, res botLoadedJournal, fromAsync bool) {
	if res.err != nil {
		th.lastError = "读取会话记录失败：" + localizeBackendError(res.err)
		return
	}
	if th.inputTokens == 0 && th.cacheReadTokens == 0 && th.cacheWriteTokens == 0 && th.turnTokens == 0 {
		th.inputTokens = res.usageStats.InputTokens
		th.cacheReadTokens = res.usageStats.CacheReadTokens
		th.cacheWriteTokens = res.usageStats.CacheWriteTokens
		th.lastInputTokens = res.usageStats.LastInputTokens
		th.lastCacheReadTokens = res.usageStats.LastCacheReadTokens
		th.lastCacheWriteTokens = res.usageStats.LastCacheWriteTokens
		th.hasLastCache = res.usageStats.HasLastCacheData
		th.turnTokens = res.usageStats.TurnTokens
	}
	if th.contextWindow <= 0 && res.usageStats.ContextWindow > 0 {
		th.contextWindow = res.usageStats.ContextWindow
	}
	if th.contextTokens == 0 && res.usageStats.ContextUsed > 0 {
		th.contextTokens = res.usageStats.ContextUsed
	}
	th.messages = res.botMsgs
	th.invalidateRenderRows()
	for _, m := range th.messages {
		for _, w := range m.Widgets {
			if w.Kind == events.WidgetKindADETask {
				a.ensureADECardHydrated(w.TaskID, w.SessionID)
			}
		}
	}
	th.plan = res.plan
	if th.compactCount == 0 {
		th.compactCount = res.compactCount
	}
	if th.contextTokens == 0 && res.hasMsgs {
		th.contextTokens = res.estimatedCtxTokens
	}
	if fromAsync && len(th.messages) > 0 {
		th.pinToBottom = true
		th.list.ScrollToEnd()
	}
	a.refreshCompanionLastMessageForTab(th.tabID)
}

func (a *App) loadThreadMessages(th *botThread) {
	th.loaded = true
	th.loadGen++
	gen := th.loadGen
	if th.contextWindow <= 0 {
		th.contextWindow = a.resolveThreadContextWindow(th.tabID)
	}
	path, err := a.resolveSessionPath(th.tabID)
	if err != nil || path == "" {
		th.loading = false
		return
	}
	running := a.isThreadRunning(th.tabID)
	ctxWindow := th.contextWindow
	tabID := th.tabID

	if !a.hasLiveWindow() {
		th.loading = false
		res := readBotThreadJournal(path, running, ctxWindow)
		a.applyLoadedThreadJournal(th, res, false)
		return
	}

	th.loading = true
	go func() {
		res := readBotThreadJournal(path, running, ctxWindow)
		a.postBotUI(func() {
			if a.bot.threads[tabID] != th || th.deleting || th.loadGen != gen {
				return
			}
			th.loading = false
			a.applyLoadedThreadJournal(th, res, true)
		})
	}()
}

func (a *App) activeCompanionEntry() (botCompanionEntry, bool) {
	for _, bz := range a.bot.companions {
		if bz.Spec.Slug == a.bot.activeCompanion {
			return bz, true
		}
	}
	return botCompanionEntry{}, false
}

func (a *App) activeChatEntry() (botChatEntry, bool) {
	for _, ch := range a.bot.chatsBySlug[a.bot.activeCompanion] {
		if ch.TabID == a.bot.activeTabID {
			return ch, true
		}
	}
	return botChatEntry{}, false
}

func (a *App) activeThread() *botThread {
	if a.bot.activeTabID == "" {
		return nil
	}
	th := a.ensureThread(a.bot.activeTabID)
	if !th.loaded {
		a.loadThreadMessages(th)
	}
	return th
}

func (a *App) isThreadRunning(tabID string) bool {
	if th := a.bot.threads[tabID]; th != nil && th.running {
		return true
	}
	if a.deps.Tangma != nil && a.deps.Tangma.Busy(tabID) {
		return true
	}
	return false
}
