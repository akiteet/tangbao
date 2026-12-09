package nativeui

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	myterminal "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/memory"
	"tangbao/internal/provider"
	"tangbao/internal/resources"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

const (
	botToolOutputMaxBytes   = 32 * 1024
	botDefaultContextWindow = 128000

	cmdBotNewBaozi         = "bot:new-baozi"
	cmdBotNewSideChat      = "bot:new-side-chat"
	cmdBotDrawerSoulMemory = "bot:drawer-soul-memory"
	cmdBotDrawerSetting    = "bot:drawer-settings"
	cmdBotDrawerTerm       = "bot:drawer-terminal"
	cmdBotDrawerFiles      = "bot:drawer-files"
	cmdBotSelectPrefix     = "bot:select-baozi:"
)

func soulIconName() string {
	if cds.Icon("fingerprint") != nil {
		return "fingerprint"
	}
	return "chat"
}

var (
	botSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

type botDrawerKind uint8

const (
	botDrawerNone botDrawerKind = iota
	botDrawerSessions
	botDrawerSoulMemory
	botDrawerPlugins
	botDrawerPermissions
	botDrawerGroup
)

type botBaoziEntry struct {
	Spec        tangma.BaoziSpec
	DisplayName string
	PersonaPath string
}

type botChatEntry struct {
	TabID   string
	BaoziID string
	Kind    events.SessionKind
	Title   string
}

type botToolCall struct {
	ID     string
	Name   string
	Title  string
	Status events.ToolStatus
	Args   string
	Output string
	Error  string
}

type botApprovalItem struct {
	ID         string
	ToolCallID string
	ToolName   string
	Title      string
	ArgsJSON   string
	State      cds.ApprovalState
	Options    []events.ApprovalOption
}

type botPlanItem struct {
	Text   string
	Status string
}

type botMessage struct {
	Role         string
	Content      string
	Attachments  []agent.Attachment
	Reasoning    string
	ThinkingOpen bool
	Tools        []botToolCall
	Approvals    []botApprovalItem
	Widgets      []events.WidgetRef
	ADEAction    *events.ADEActionRecord
	Model        string
	StopReason   string
	MsgID        string
	Lane         events.Lane
	SteerMode    events.SteerMode
}

type botThread struct {
	quotes                                   draftQuotes
	tabID                                    string
	loaded                                   bool
	messages                                 []botMessage
	draft                                    string
	attachments                              cds.ComposerAttachments
	running                                  bool
	stopping                                 bool
	deleting                                 bool
	retracting                               bool
	stopTurn                                 context.CancelFunc
	turnDone                                 <-chan struct{}
	restartSession                           bool
	deepActive                               bool
	reflexActive                             bool
	activeRunID                              string
	activeModel                              string
	streamText                               string
	streamReasoning                          string
	reasoningStreaming                       bool
	thinkingOpen                             bool
	streamTools                              []botToolCall
	liveApprovals                            []botApprovalItem
	streamWidgets                            []events.WidgetRef
	streamModel                              string
	streamLane                               events.Lane
	streamMsgID                              string
	pendingAsides                            []botPendingAside
	deferredSteers                           []botDeferredSteer
	contextTokens                            int
	contextWindow                            int
	compactCount                             int
	turnTokens                               int
	turnInput, turnCacheRead, turnCacheWrite int
	inputTokens                              int
	cacheReadTokens                          int
	cacheWriteTokens                         int
	lastInputTokens                          int
	lastCacheReadTokens                      int
	lastCacheWriteTokens                     int
	hasLastCache                             bool
	lastNotice                               string
	lastError                                string
	lastErrAction                            string // "settings" | "workspace" | ""
	plan                                     []botPlanItem
	list                                     ui.ListState
	pinToBottom                              bool
	processOpen                              map[string]bool
}

type botPendingAside struct {
	userMsg botMessage
	rawText string
	files   cds.ComposerAttachments
	reply   string
	replyID string
	stop    string
	done    bool
}

type botDeferredSteer struct {
	msgID string
	text  string
	files cds.ComposerAttachments
}

type botRowKind uint8

const (
	botRowUser botRowKind = iota
	botRowAssistantTurn
	botRowSystem
	botRowADEAction
	botRowAsideUser
	botRowAsideReply
)

type botRenderRow struct {
	kind      botRowKind
	key       string
	startIdx  int
	endIdx    int
	asideIdx  int
	streaming bool
}

func buildBotRenderRows(messages []botMessage) []botRenderRow {
	rows := make([]botRenderRow, 0, len(messages))
	for i := 0; i < len(messages); {
		m := messages[i]
		if m.ADEAction != nil || m.Role == "ade_action" {
			rows = append(rows, botRenderRow{
				kind:     botRowADEAction,
				key:      "ade-action-" + strconv.Itoa(i),
				startIdx: i,
				endIdx:   i + 1,
			})
			i++
			continue
		}
		switch m.Role {
		case "user":
			rows = append(rows, botRenderRow{
				kind:     botRowUser,
				key:      "user-" + strconv.Itoa(i),
				startIdx: i,
				endIdx:   i + 1,
			})
			i++
		case "system":
			if strings.TrimSpace(m.Content) == "" || m.Content == "此前对话已压缩为上下文摘要" {
				i++
				continue
			}
			rows = append(rows, botRenderRow{
				kind:     botRowSystem,
				key:      "system-" + strconv.Itoa(i),
				startIdx: i,
				endIdx:   i + 1,
			})
			i++
		default:
			start := i
			lane := m.Lane
			i++
			for i < len(messages) && messages[i].Role == "assistant" && messages[i].Lane == lane {
				i++
			}
			rows = append(rows, botRenderRow{
				kind:     botRowAssistantTurn,
				key:      "turn-" + strconv.Itoa(start),
				startIdx: start,
				endIdx:   i,
			})
		}
	}
	return rows
}

// A provider can complete many tool rounds in one assistant turn. Extend the
// same disclosure with the in-flight round so earlier tools keep their place.
func (th *botThread) hasAsideReply() bool {
	for i := range th.pendingAsides {
		if strings.TrimSpace(th.pendingAsides[i].reply) != "" || !th.pendingAsides[i].done {
			return true
		}
	}
	return false
}

func (th *botThread) hasVisibleDeepStream(showProcess bool) bool {
	if len(th.streamWidgets) > 0 {
		return true
	}
	if len(th.streamTools) == 0 && cds.TrimMarkdown(th.streamText) != "" {
		return true
	}
	for _, ap := range th.liveApprovals {
		if showProcess || ap.State == cds.ApprovalPending {
			return true
		}
	}
	if showProcess {
		if strings.TrimSpace(th.streamReasoning) != "" || len(th.streamTools) > 0 || cds.TrimMarkdown(th.streamText) != "" {
			return true
		}
	}
	return false
}

func (th *botThread) renderRows() []botRenderRow {
	return th.renderRowsFor(false)
}

func (th *botThread) renderRowsFor(showProcess bool) []botRenderRow {
	rows := buildBotRenderRows(th.messages)
	if th.running || th.streamText != "" || th.streamReasoning != "" || len(th.streamTools)+len(th.liveApprovals)+len(th.streamWidgets) > 0 {
		// When Deep has zero visible content and an ANSWER_READONLY/STOP_ALL aside
		// reply is streaming or completed, omit the empty Deep streaming row so a
		// frozen "正在输入…" bubble is never pinned above the aside reply.
		if th.hasVisibleDeepStream(showProcess) || !th.hasAsideReply() {
			end := len(th.messages)
			if len(rows) > 0 && rows[len(rows)-1].kind == botRowAssistantTurn && rows[len(rows)-1].endIdx == end && th.messages[end-1].Lane == th.streamLane {
				rows[len(rows)-1].streaming = true
			} else {
				rows = append(rows, botRenderRow{kind: botRowAssistantTurn, key: "turn-" + strconv.Itoa(end), startIdx: end, endIdx: end, streaming: true})
			}
		}
	}
	for i := range th.pendingAsides {
		aside := &th.pendingAsides[i]
		keyBase := aside.userMsg.MsgID
		if keyBase == "" {
			keyBase = strconv.Itoa(i)
		}
		rows = append(rows, botRenderRow{kind: botRowAsideUser, key: "aside-u-" + keyBase, asideIdx: i})
		if strings.TrimSpace(aside.reply) != "" || !aside.done {
			rows = append(rows, botRenderRow{kind: botRowAsideReply, key: "aside-r-" + keyBase, asideIdx: i, streaming: !aside.done})
		}
	}
	return rows
}

type botTopicFile struct {
	BaoziSlug string
	BaoziName string
	Path      string
	Name      string
	Content   string
	Expanded  bool
}

type botMemoryDoc struct {
	BaoziSlug   string
	DisplayName string
	Path        string
	Content     string
}

// botState holds state owned exclusively by the Tangbao chat view.
// Never stores ui.Element or *ui.Context across frames.
type botState struct {
	groups                      botGroupState
	ade                         botADEState
	navCollapsed                [2]bool
	navLists                    [2]ui.ListState
	baoziOrder                  []string
	groupOrder                  []string
	createAvatar, personaAvatar tangma.BaoziAvatar
	initialized                 bool

	pendingMu sync.Mutex
	pendingUI []func()

	baozis            []botBaoziEntry
	activeBaozi       string
	deletingBaozis    map[string]bool
	pendingBaozis     map[string]int
	chatsBySlug       map[string][]botChatEntry
	lastMessageBySlug map[string]string
	activeTabID       string
	threads           map[string]*botThread

	// Cached provider availability snapshot (refreshed lazily).
	providersLoaded bool
	providers       []provider.ProviderInfo

	// Right drawer (collapsed by default, mutually exclusive).
	drawer             botDrawerKind
	lastInspectorTab   botDrawerKind
	drawerOpen         bool
	drawerPercent      float32
	drawerMainPct      float32
	soulEditorExpanded bool

	// Model switcher popover state (topbar + drawer).
	modelMenuOpen       bool
	drawerModelMenuOpen bool
	reasoningEffort     string
	showProcess         bool

	// Shared Markdown options for message views and streams.
	mdOpts        *markdown.Options
	mdServices    ui.Services
	mdPal         cds.Palette
	mdDarkMode    bool
	mdSurface     ui.Color
	mdAccent      ui.Color
	mdThemed      bool
	imageCache    *botImageCache
	loadingImages map[string]bool
	lightboxOpen  bool
	lightboxSrc   ui.ImageSource
	lightboxPath  string
	lightboxURL   string
	lightboxAlt   string
	lightboxRaw   []byte

	// Memory drawer state.
	memBaozi         string
	memDirty         bool
	memLoading       bool
	memSearching     bool
	memExporting     bool
	memQuery         string
	memScopeAll      bool
	memScopeLoaded   bool
	memSearched      bool
	memErr           string
	memSnapshot      memory.Snapshot
	memStats         memory.BaoziStats
	memChanges       []memory.ChangeRecord
	memCompacting    bool
	memAllDocs       []botMemoryDoc
	memTopics        []botTopicFile
	memRecall        memory.RecallResult
	memOverviewGen   uint64
	memRecallGen     uint64
	memBodyExpanded  bool
	memUserExpanded  bool
	memMetaExpanded  bool
	contextExpanded  bool
	ctxTopicExpanded bool

	// Persona / Soul identity drawer state.
	identityEditOpen bool
	personaBaozi     string
	personaName      string
	personaText      string
	personaErr       string

	// Memory document preview/edit modal state.
	docOpen     bool
	docTitle    string
	docPath     string
	docContent  string
	docErr      string
	docEditable bool

	// Permissions & settings drawer state.
	permBaozi               string
	permNewRoot             string
	permManualRootOpen      bool
	permErr                 string
	drawerPluginsBaozi      string
	drawerPluginsDirty      bool
	drawerPluginSearch      string
	drawerSkills            []resources.CodeSkill
	skillsBaozi             string
	skillsDirty             bool
	cachedSkills            []resources.CodeSkill
	skillPickerIdx          int
	skillPickerDismissedFor string

	// Async terminal, file dock & shared diff/preview state (aligned with Code workspace).
	dockTerminal     bool
	dockFiles        bool
	dockSplitPercent float32
	files            workspaceFilesState
	workspaceDiffState
	dockTerminalHandle ui.Handle
	term               *myterminal.Terminal
	termTheme          terminalThemeStamp
	termLoading        bool
	termErr            string
	termCwd            string
	termGen            uint64

	// Modals.
	createModalOpen bool
	createName      string
	createSlug      string
	createErr       string

	deleteBaoziOpen bool
	deleteBaoziSlug string
	deleteBaoziName string

	renameChatOpen  bool
	renameChatTabID string
	renameChatTitle string
	renameChatErr   string

	deleteChatOpen  bool
	deleteChatTabID string
	deleteChatTitle string
	deleteChatMain  bool
}

// --- Initialization & UI-thread marshaling ---

func (a *App) ensureBotInit() {
	if a.bot.initialized {
		return
	}
	a.bot.initialized = true
	if a.deps.LoadSettings != nil {
		if cfg, err := a.deps.LoadSettings(); err == nil {
			a.settings.defaultModel, _ = cfg[provider.DefaultModelSetting].(string)
			a.settingsInitVision(cfg)
			if rawEffort, ok := cfg["bot.reasoningEffort"].(string); ok {
				a.bot.reasoningEffort = normalizeBotReasoningEffort(rawEffort)
			}
			if rawShow, ok := cfg["bot.showProcess"].(bool); ok {
				a.bot.showProcess = rawShow
			}
		}
	}
	if a.deps.Tangma != nil {
		a.deps.Tangma.SetReasoningEffort(a.bot.reasoningEffort)
	}
	a.bot.chatsBySlug = make(map[string][]botChatEntry)
	a.bot.deletingBaozis = make(map[string]bool)
	a.bot.pendingBaozis = make(map[string]int)
	a.bot.threads = make(map[string]*botThread)
	if a.bot.drawerPercent <= 0 || a.bot.drawerPercent >= 100 {
		a.bot.drawerPercent = 30
	}
	a.bot.drawerMainPct = 100 - a.bot.drawerPercent
	a.bot.dockSplitPercent = dockDefaultVertSplitPct
	a.bot.files.ensureInit()
	a.bot.mdOpts = &markdown.Options{
		Reveal:    &markdown.Reveal{Unit: markdown.ByWord},
		OnLink:    a.openMarkdownLink,
		LoadImage: a.loadBotMarkdownImage,
		Block:     a.renderBotMarkdownBlock,
	}

	a.AddEventHandler(a.onBotEvent)
	a.AddCommandHandler(a.onBotCommand)
	a.AddCloser(a.closeBotView)

	a.refreshProviders()
	a.reloadBaozis()
	a.reloadBotGroups()
}

func (a *App) closeBotView() {
	for id, thread := range a.bot.groups.threads {
		if thread.cancel != nil {
			a.stopAllBotGroup(id)
		}
	}
	a.stopBotTerminal()
}

// postBotUI delivers background goroutine mutations onto the UI thread when a
// live window is attached, or into a mutex-protected queue drained at frame
// boundaries in headless mode so concurrent goroutines never race with View.
func (a *App) postBotUI(fn func()) bool {
	if fn == nil {
		return false
	}
	a.mu.RLock()
	hasWin := a.win != nil
	closed := a.closed
	a.mu.RUnlock()
	if closed {
		return false
	}
	if hasWin {
		a.runOnUI(fn)
		return true
	}
	a.bot.pendingMu.Lock()
	a.bot.pendingUI = append(a.bot.pendingUI, fn)
	a.bot.pendingMu.Unlock()
	return true
}

func (a *App) drainBotUI() {
	a.bot.pendingMu.Lock()
	if len(a.bot.pendingUI) == 0 {
		a.bot.pendingMu.Unlock()
		return
	}
	fns := a.bot.pendingUI
	a.bot.pendingUI = nil
	a.bot.pendingMu.Unlock()
	for _, fn := range fns {
		if fn != nil {
			fn()
		}
	}
}

// --- Shell contract methods ---

func (a *App) botTopbarTitle() string {
	a.ensureBotInit()
	if room, ok := a.activeBotGroup(); ok {
		return fmt.Sprintf("%s · %d 成员", room.Name, len(room.Members))
	}
	a.drainBotUI()
	bz, ok := a.activeBaoziEntry()
	if !ok {
		return "糖包"
	}
	if ch, ok := a.activeChatEntry(); ok && ch.Title != "" {
		return bz.DisplayName + " · " + ch.Title
	}
	return bz.DisplayName
}

func (a *App) botTopbarStatus(c *ui.Context) {
	a.ensureBotInit()
	a.drainBotUI()
	c.OnShortcut(0, ui.KeyEscape, func() {
		if a.shortcutsOpen || a.commandOpen || a.settingsOpen {
			return
		}
		if a.bot.ade.panelOpen {
			a.bot.ade.panelOpen = false
			return
		}
		if a.bot.drawer != botDrawerNone || a.bot.dockTerminal || a.bot.dockFiles {
			a.closeBotDrawer()
		}
	})
	pal, _, _ := a.resolvePalette(c)
	if room, ok := a.activeBotGroup(); ok {
		a.botGroupTopbar(c, pal, room)
		return
	}
	winW, _ := c.Size()
	compact := winW > 0 && winW < 1450

	bz, hasBaozi := a.activeBaoziEntry()
	thread := a.activeThread()
	running := thread != nil && thread.running

	if running {
		phase, toolName := a.resolveBotRunPhase(thread)
		if a.bot.showProcess {
			cds.RunStatusCapsule(c, pal, phase, "")
			if toolName != "" && !compact {
				cds.ChipWithIcon(c, pal, "terminal", toolName, cds.ToneNeutral).MaxWidth(130).Clip()
			}
		} else {
			detail := "正在输入…"
			switch phase {
			case cds.RunPhasePending:
				detail = ""
			case cds.RunPhaseStopping:
				detail = "正在停止…"
			}
			cds.RunStatusCapsule(c, pal, phase, detail)
		}
	}

	if hasBaozi {
		a.renderTopbarModelChip(c, pal, bz, thread, running)
	}

	if thread != nil {
		if thread.contextWindow <= 0 {
			thread.contextWindow = a.resolveThreadContextWindow(thread.tabID)
		}
		if thread.contextTokens == 0 && len(thread.messages) > 0 {
			thread.contextTokens = estimateBotMessages(thread.messages, thread.contextWindow)
		}
		if botThreadHasUsage(thread) {
			stats := cds.ContextStats{
				AutoCompactThreshold: a.autoCompactThreshold(),
				Used:                 thread.contextTokens,
				Window:               thread.contextWindow,
				HasContextData:       thread.contextWindow > 0,
				InputTokens:          thread.inputTokens,
				CacheReadTokens:      thread.cacheReadTokens,
				CacheWriteTokens:     thread.cacheWriteTokens,
				LastInputTokens:      thread.lastInputTokens,
				LastCacheReadTokens:  thread.lastCacheReadTokens,
				LastCacheWriteTokens: thread.lastCacheWriteTokens,
				HasLastCacheData:     thread.hasLastCache,
				TurnTokens:           thread.turnTokens,
				HasUsageData:         thread.turnTokens > 0,
				HasCacheData:         thread.inputTokens+thread.cacheReadTokens+thread.cacheWriteTokens > 0,
				CompactCount:         thread.compactCount,
			}
			c.Key("topbar-stats:" + thread.tabID)
			cds.TopbarStatsBar(c, pal, stats, a.topbarToggles())
		}
	}

	statusKind := cds.StatusReady
	switch {
	case running:
		statusKind = cds.StatusRunning
	case thread != nil && thread.lastError != "":
		statusKind = cds.StatusError
	}
	cds.StatusDot(c, pal, statusKind)

	if a.bot.activeBaozi == "" {
		return
	}

	soulActive := a.isBotInspectorDrawerOpen()
	if cds.IconButton(c, pal, soulIconName(), "包子详情", soulActive).Clicked() {
		a.toggleSoulMemoryDrawer()
	}
	a.botWorkspaceTools(c, pal)
}

func botThreadHasUsage(th *botThread) bool {
	if th == nil {
		return false
	}
	return th.contextTokens > 0 || th.turnTokens > 0 || th.inputTokens > 0 || th.cacheReadTokens > 0 || th.cacheWriteTokens > 0
}

func (a *App) botWorkspaceTools(c *ui.Context, pal cds.Palette) {
	ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Label("工作区工具栏").Children(func() {
		a.renderBotTopbarDiffButton(c, pal)
		ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Shrink(0).Children(func() {
			if cds.IconButton(c, pal, "terminal", "终端", a.bot.dockTerminal).Clicked() {
				a.toggleBotTerminal()
			}
			if cds.IconButton(c, pal, "folder", "文件", a.bot.dockFiles).Clicked() {
				a.toggleBotFiles()
			}
		})
	})
}

func (a *App) botModelOptions() []cds.SelectOption {
	opts := modelOptions(a.bot.providers)
	if len(opts) > 0 && opts[0].Value == "" {
		if defPID, defModel, err := provider.ResolveModel(a.bot.providers, a.settings.defaultModel, "", ""); err == nil && (defPID != "" || defModel != "") {
			var hints []string
			for _, p := range a.bot.providers {
				if p.ID == defPID {
					if strings.TrimSpace(p.Name) != "" {
						hints = append(hints, p.Name)
					}
					break
				}
			}
			if defPID != "" {
				hints = append(hints, defPID)
			}
			if defModel != "" {
				hints = append(hints, defModel)
			}
			opts[0].BrandHint = strings.Join(hints, " ")
		} else if def := strings.TrimSpace(a.settings.defaultModel); def != "" {
			opts[0].BrandHint = def
		}
	}
	return opts
}

func modelOptions(list []provider.ProviderInfo) []cds.SelectOption {
	options := []cds.SelectOption{{Value: "", Label: "跟随全局默认", Group: "默认"}}
	for _, model := range collectDefaultModelOptions(list) {
		options = append(options, cds.SelectOption{Value: model.Value, Label: model.ModelID, Group: model.ProviderName, BrandHint: model.ProviderName + " " + model.ProviderID + " " + model.ModelID})
	}
	return options
}

func botModelValue(bz botBaoziEntry) string {
	if bz.Spec.ProviderID == "" && bz.Spec.Model == "" {
		return ""
	}
	return bz.Spec.ProviderID + "\x00" + bz.Spec.Model
}

func (a *App) chooseBotModel(bz botBaoziEntry, value string, closeMenu bool) {
	providerID, model, _ := strings.Cut(value, "\x00")
	a.selectBaoziModel(bz, providerID, model, closeMenu)
}

func normalizeBotReasoningEffort(raw string) string {
	return provider.NormalizeReasoningEffort(raw)
}

func botEffortOptionsForModel(kind, model string) []cds.SelectOption {
	return botEffortOptionsForModelSpec(kind, provider.ProviderModel{ID: model})
}

func botEffortOptionsForModelSpec(kind string, model provider.ProviderModel) []cds.SelectOption {
	supported := provider.SupportedReasoningEffortsForModel(kind, model)
	if len(supported) == 0 {
		return nil
	}
	out := make([]cds.SelectOption, len(supported))
	for i, opt := range supported {
		out[i] = cds.SelectOption{Value: opt.Value, Label: opt.Label}
	}
	return out
}

func providerModelSpec(p provider.ProviderInfo, modelID string) provider.ProviderModel {
	id := strings.TrimSpace(modelID)
	if id == "" {
		id = strings.TrimSpace(p.Model)
	}
	for _, entry := range p.Models {
		if strings.EqualFold(strings.TrimSpace(entry.ID), id) {
			return entry
		}
	}
	return provider.ProviderModel{ID: id}
}

func (a *App) activeBaoziEffectiveProviderAndModel(bz botBaoziEntry) (provider.ProviderInfo, string) {
	if !a.bot.providersLoaded && a.deps.Providers != nil {
		a.refreshProviders()
	}
	effPID, effModel, err := provider.ResolveModel(a.bot.providers, a.settings.defaultModel, bz.Spec.ProviderID, bz.Spec.Model)
	if err != nil {
		effPID = strings.TrimSpace(bz.Spec.ProviderID)
		effModel = strings.TrimSpace(bz.Spec.Model)
	}
	for _, p := range a.bot.providers {
		if p.ID == effPID {
			return p, effModel
		}
	}
	return provider.ProviderInfo{ID: effPID}, effModel
}

func (a *App) effectiveBotReasoningEffortForModel(bz botBaoziEntry, prov provider.ProviderInfo, model string) string {
	raw := bz.Spec.ReasoningEffort
	if !bz.Spec.ReasoningEffortSet {
		raw = a.bot.reasoningEffort
	}
	return provider.ResolveModelReasoningEffortForModel(prov.Kind, providerModelSpec(prov, model), raw)
}

func (a *App) effectiveBotReasoningEffort(bz botBaoziEntry, kind, model string) string {
	effProv, effModel := a.activeBaoziEffectiveProviderAndModel(bz)
	if strings.EqualFold(effProv.Kind, kind) && strings.EqualFold(strings.TrimSpace(effModel), strings.TrimSpace(model)) {
		return a.effectiveBotReasoningEffortForModel(bz, effProv, model)
	}
	raw := bz.Spec.ReasoningEffort
	if !bz.Spec.ReasoningEffortSet {
		raw = a.bot.reasoningEffort
	}
	return provider.ResolveModelReasoningEffort(kind, model, raw)
}

func (a *App) setBaoziReasoningEffort(bz botBaoziEntry, effort string) {
	effProv, effModel := a.activeBaoziEffectiveProviderAndModel(bz)
	effort = provider.ResolveModelReasoningEffortForModel(effProv.Kind, providerModelSpec(effProv, effModel), effort)
	if a.bot.deletingBaozis[bz.Spec.Slug] {
		return
	}
	updated := bz.Spec
	updated.ReasoningEffort = effort
	updated.ReasoningEffortSet = true
	if bz.PersonaPath != "" {
		content, err := serializeBaoziPersona(updated)
		if err != nil {
			a.bot.permErr = "保存思考强度失败：" + err.Error()
			a.Notify(a.bot.permErr)
			return
		}
		if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
			a.bot.permErr = "保存思考强度失败：" + err.Error()
			a.Notify(a.bot.permErr)
			return
		}
	}
	a.bot.permErr = ""
	a.updateBaoziEntry(updated)
	if a.deps.Tangma != nil {
		a.deps.Tangma.SetBaoziReasoningEffort(bz.Spec.Slug, effort)
	}
	running := false
	if th := a.activeThread(); th != nil && th.running {
		running = true
	}
	if running {
		a.Notify("已切换思考强度，下轮对话后生效")
	}
}

func (a *App) renderModelCapsule(c *ui.Context, pal cds.Palette, bz botBaoziEntry, thread *botThread, running bool, menuOpen *bool, placeholder, anchorPrefix string, width float32, anchorTarget ui.Element, centerAnchor bool) {
	baseLabel := strings.TrimSpace(a.botDisplayModel(bz, thread))
	if baseLabel == "" {
		baseLabel = placeholder
	}
	label := baseLabel
	effProv, effModel := a.activeBaoziEffectiveProviderAndModel(bz)
	options := a.botModelOptions()
	if running && thread != nil && thread.restartSession {
		label += " · 下轮生效"
	}
	if anchorPrefix == "" {
		anchorPrefix = "模型 "
	}
	wasOpen := *menuOpen
	effSpec := providerModelSpec(effProv, effModel)
	effortOpts := botEffortOptionsForModelSpec(effProv.Kind, effSpec)
	effortVal := a.effectiveBotReasoningEffortForModel(bz, effProv, effModel)
	chosen, changed := cds.ModelCapsule(c, pal, menuOpen, botModelValue(bz), options, cds.ModelCapsuleConfig{
		Label:            label,
		Placeholder:      placeholder,
		AnchorLabel:      anchorPrefix + label,
		Width:            width,
		AnchorTarget:     anchorTarget,
		CenterAnchor:     centerAnchor,
		KeepOpenOnSelect: true,
		EffortLabel:      "思考强度",
		EffortOptions:    effortOpts,
		EffortValue:      effortVal,
		OnEffortSelect: func(val string) {
			a.setBaoziReasoningEffort(bz, val)
		},
	})
	if !wasOpen && *menuOpen && a.deps.Providers != nil {
		a.reloadProviderCatalog(c)
	}
	if changed {
		a.chooseBotModel(bz, chosen.Value, false)
	}
}

func (a *App) renderTopbarModelChip(c *ui.Context, pal cds.Palette, bz botBaoziEntry, thread *botThread, running bool) {
	a.renderModelCapsule(c, pal, bz, thread, running, &a.bot.modelMenuOpen, "默认模型", "模型 ", 340, ui.Element{}, false)
}

func (a *App) botDisplayModel(bz botBaoziEntry, thread *botThread) string {
	if thread != nil && thread.running && !thread.restartSession && strings.TrimSpace(thread.activeModel) != "" {
		return strings.TrimSpace(thread.activeModel)
	}
	if !a.bot.providersLoaded && a.deps.Providers != nil {
		a.refreshProviders()
	}
	if len(a.bot.providers) == 0 && a.deps.Providers == nil {
		return bz.Spec.Model
	}
	_, m, err := provider.ResolveModel(a.bot.providers, a.settings.defaultModel, bz.Spec.ProviderID, bz.Spec.Model)
	if err != nil && bz.Spec.Model != "" {
		return "请重新选择模型"
	}
	return m
}

func (a *App) selectBaoziModel(bz botBaoziEntry, providerID, model string, closeMenu bool) {
	if a.bot.deletingBaozis[bz.Spec.Slug] {
		return
	}
	providerID = strings.TrimSpace(providerID)
	model = strings.TrimSpace(model)
	updated := bz.Spec
	updated.ProviderID = providerID
	updated.Model = model
	if bz.PersonaPath == "" {
		a.bot.permErr = "保存模型配置失败：未找到 persona.md"
		a.Notify(a.bot.permErr)
		return
	}
	content, err := serializeBaoziPersona(updated)
	if err != nil {
		a.bot.permErr = "切换模型失败：" + err.Error()
		a.Notify(a.bot.permErr)
		return
	}
	if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
		a.bot.permErr = "保存模型配置失败：" + err.Error()
		a.Notify(a.bot.permErr)
		return
	}
	a.bot.permErr = ""
	a.updateBaoziEntry(updated)
	activeRunning := false
	if th := a.activeThread(); th != nil {
		activeRunning = th.running
		if !th.running {
			th.activeModel = model
			th.streamModel = model
			th.contextWindow = a.resolveBaoziContextWindow(updated)
		}
	}
	if bz.Spec.ProviderID != providerID || bz.Spec.Model != model {
		a.invalidateBotSessions(bz.Spec.Slug)
	}
	if closeMenu {
		a.bot.modelMenuOpen = false
		a.bot.drawerModelMenuOpen = false
	}
	suffix := ""
	if activeRunning {
		suffix = "，下轮对话后生效"
	}
	if model != "" {
		a.Notify("已切换模型：" + model + suffix)
	} else {
		a.Notify("已恢复跟随默认模型" + suffix)
	}
}

func (a *App) botPaletteItems() []cds.CommandItem {
	a.ensureBotInit()
	a.drainBotUI()
	items := []cds.CommandItem{
		{
			ID:       cmdBotNewBaozi,
			Title:    "新建包子",
			Subtitle: "创建一个新的糖包包子并生成 persona.md",
			Category: "糖包",
			Icon:     "plus",
		},
	}
	if a.bot.activeBaozi != "" {
		items = append(items,
			cds.CommandItem{
				ID:       cmdBotNewSideChat,
				Title:    "新建侧边会话",
				Subtitle: "在当前包子下创建空白侧边对话",
				Category: "糖包",
				Icon:     "branch",
			},
			cds.CommandItem{
				ID:       cmdBotDrawerSoulMemory,
				Title:    "打开人设与记忆",
				Subtitle: "管理包子身份、人设与长期记忆",
				Category: "抽屉",
				Icon:     soulIconName(),
			},
			cds.CommandItem{
				ID:       cmdBotDrawerSetting,
				Title:    "打开权限抽屉",
				Subtitle: "配置权限模式与工作区目录",
				Category: "抽屉",
				Icon:     "shield",
			},
			cds.CommandItem{
				ID:       cmdBotDrawerTerm,
				Title:    "切换终端面板",
				Subtitle: "在当前包子工作区中打开或关闭嵌入式终端",
				Category: "抽屉",
				Icon:     "terminal",
			},
			cds.CommandItem{
				ID:       cmdBotDrawerFiles,
				Title:    "切换文件面板",
				Subtitle: "在右栏查看当前包子工作区文件树",
				Category: "抽屉",
				Icon:     "folder",
			},
		)
	}
	for _, bz := range a.bot.baozis {
		items = append(items, cds.CommandItem{
			ID:       cmdBotSelectPrefix + bz.Spec.Slug,
			Title:    "切换到包子：" + bz.DisplayName,
			Subtitle: bz.Spec.Slug,
			Category: "包子",
			Icon:     "chat",
		})
	}
	return items
}

func (a *App) onBotCommand(id string) bool {
	a.ensureBotInit()
	a.drainBotUI()
	switch id {
	case cmdBotNewBaozi:
		a.workspace = cds.WorkspaceChat
		a.openCreateBaoziModal()
		return true
	case cmdBotNewSideChat:
		a.workspace = cds.WorkspaceChat
		if a.bot.activeBaozi != "" {
			a.createSideChat(a.bot.activeBaozi, "", "")
		}
		return true
	case cmdBotDrawerSoulMemory:
		a.workspace = cds.WorkspaceChat
		a.toggleSoulMemoryDrawer()
		return true
	case cmdBotDrawerSetting:
		a.workspace = cds.WorkspaceChat
		a.toggleBotDrawer(botDrawerPermissions)
		return true
	case cmdBotDrawerTerm:
		a.workspace = cds.WorkspaceChat
		a.toggleBotTerminal()
		return true
	case cmdBotDrawerFiles:
		a.workspace = cds.WorkspaceChat
		a.toggleBotFiles()
		return true
	}
	if slug, ok := strings.CutPrefix(id, cmdBotSelectPrefix); ok && slug != "" {
		a.workspace = cds.WorkspaceChat
		a.selectBaozi(slug)
		return true
	}
	return false
}

// --- Main Workspace ---

func resolveProcessOpen[K comparable](overrides map[K]bool, key K, live bool) bool {
	if overrides != nil {
		if v, ok := overrides[key]; ok {
			return v
		}
	}
	return live
}

func (a *App) botMain(c *ui.Context) {
	a.ensureBotInit()
	a.drainBotUI()
	c.OnShortcut(0, ui.KeyEscape, func() {
		if a.shortcutsOpen || a.commandOpen || a.settingsOpen {
			return
		}
		if a.bot.ade.panelOpen {
			a.bot.ade.panelOpen = false
			return
		}
		if a.bot.drawer != botDrawerNone {
			a.closeBotDrawer()
		}
	})
	pal, _, _ := a.resolvePalette(c)
	if room, ok := a.activeBotGroup(); ok {
		winW, _ := c.Size()
		a.renderBotWorkspaceWithDrawer(c, pal, winW, func() {
			if a.bot.hasMainOverlay(&a.bot.files) {
				a.renderBotDiffOrPreviewPane(c, pal)
			} else {
				a.botGroupMain(c, pal, room)
			}
		})
		a.renderBotModals(c, pal)
		return
	}
	winW, _ := c.Size()
	padX := cds.PagePadding
	if winW > 0 && winW < 760 {
		padX = cds.Space5
	}
	padX = a.chatPadX(padX)

	bz, hasBaozi := a.activeBaoziEntry()
	if !hasBaozi {
		cds.FloatingSheet(c, pal).
			Justify(ui.Center).
			AlignItems(ui.Center).
			Padding(padX).
			Gap(cds.Space3).
			Label("对话主区").
			Children(func() {
				a.chatColumn(c, func() {
					cds.EmptyState(c, pal, "还没有包子", "")
					ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
						if cds.IconAction(c, pal, "plus", "新建包子", cds.ButtonPrimary, cds.ButtonLG).Clicked() {
							a.openCreateBaoziModal()
						}
					})
				})
			})
		a.renderBotModals(c, pal)
		return
	}

	thread := a.activeThread()
	if thread == nil {
		a.renderBotWorkspaceWithDrawer(c, pal, winW, func() {
			if a.bot.hasMainOverlay(&a.bot.files) {
				a.renderBotDiffOrPreviewPane(c, pal)
				return
			}
			ui.Column(c).
				Fill().
				MinWidth(0).
				MinHeight(0).
				Justify(ui.Center).
				AlignItems(ui.Center).
				Padding(padX).
				Label("对话主区").
				Children(func() {
					a.chatColumn(c, func() {
						cds.EmptyState(c, pal, "未选择会话", "")
					})
				})
		})
		a.renderBotModals(c, pal)
		return
	}

	hasContent := len(thread.messages) > 0 ||
		thread.running ||
		thread.streamText != "" ||
		len(thread.pendingAsides) > 0 ||
		thread.streamReasoning != "" ||
		len(thread.streamTools) > 0 ||
		len(thread.liveApprovals) > 0 ||
		len(thread.streamWidgets) > 0

	a.renderBotWorkspaceWithDrawer(c, pal, winW, func() {
		if a.bot.hasMainOverlay(&a.bot.files) {
			a.renderBotDiffOrPreviewPane(c, pal)
			return
		}
		ui.Column(c).
			Fill().
			MinWidth(0).
			MinHeight(0).
			Label("对话主区").
			Children(func() {
				// Inline error or notice banners
				a.renderBotBanners(c, pal, thread, padX)

				// Optional active plan summary strip
				if a.bot.showProcess && len(thread.plan) > 0 {
					a.renderBotPlanBar(c, pal, thread.plan, padX)
				}

				if !hasContent {
					a.renderBotEmptyState(c, pal, bz, thread, padX, winW)
				} else {
					rows := thread.renderRowsFor(a.bot.showProcess)
					a.bot.ade.frameWidgetOwners = computeBotThreadWidgetOwnership(rows, thread.messages, thread.streamWidgets)
					defer func() { a.bot.ade.frameWidgetOwners = nil }()
					thread.list.FollowEnd = true
					thread.list.Key = func(row int) any { return rows[row].key }
					if thread.pinToBottom {
						thread.list.ScrollToEnd()
						thread.pinToBottom = false
					}

					ui.List(c, &thread.list, len(rows), func(i int) {
						ui.Box(c).FillWidth().Padding(cds.Space2, padX).Children(func() {
							a.chatColumn(c, func() {
								a.renderBotRow(c, pal, bz.Spec.Slug, thread, rows, i)
							})
						})
					}).Grow(1).FillWidth().MinHeight(0)

					if len(rows) > 0 && !thread.list.AtEnd() {
						cds.JumpToLatest(c, pal, padX, func() {
							thread.pinToBottom = true
							thread.list.ScrollToEnd()
						})
					}

					// Bottom pinned composer
					ui.Column(c).
						FillWidth().
						Shrink(0).
						Padding(cds.Space2, padX, cds.Space4, padX).
						Children(func() {
							a.chatColumn(c, func() {
								a.renderBotComposer(c, pal, bz, thread, winW)
							})
						})
				}
			})
	})

	a.renderBotModals(c, pal)
}

func (a *App) renderBotEmptyState(c *ui.Context, pal cds.Palette, bz botBaoziEntry, thread *botThread, padX, winW float32) {
	ui.Column(c).
		FillWidth().
		Grow(1).
		MinHeight(0).
		Justify(ui.Center).
		AlignItems(ui.Center).
		Padding(cds.Space6, padX).
		Children(func() {
			a.chatColumn(c, func() {
				ui.Column(c).
					FillWidth().
					AlignItems(ui.Center).
					Gap(cds.Space5).
					Children(func() {
						state := a.deriveBotThreadMascotState(thread)
						baoziAvatarStateSized(c, pal, bz.Spec.Avatar, state, bz.Spec.Slug, bz.DisplayName, 64)

						if a.isProviderUnconfigured(bz.Spec) {
							a.renderUnconfiguredProviderNotice(c, pal)
						}

						a.chatColumn(c, func() {
							a.renderBotComposer(c, pal, bz, thread, winW)
						})
					})
			})
		})
}

func (a *App) renderBotBanners(c *ui.Context, pal cds.Palette, thread *botThread, padX float32) {
	if thread.lastError != "" {
		ui.Box(c).
			FillWidth().
			Shrink(0).
			Padding(cds.Space2, padX, 0, padX).
			Children(func() {
				a.chatColumn(c, func() {
					cds.ErrorBanner(c, pal, thread.lastError, func() {
						switch thread.lastErrAction {
						case "settings":
							if cds.IconButtonSized(c, pal, "settings", "前往设置", cds.ButtonHeightXS, false).Clicked() {
								a.openSettings()
							}
						case "workspace":
							if cds.IconButtonSized(c, pal, "folder", "配置工作区", cds.ButtonHeightXS, false).Clicked() {
								a.openBotDrawer(botDrawerPermissions)
							}
						}
					}, func() {
						thread.lastError = ""
						thread.lastErrAction = ""
					})
				})
			})
	}
	if thread.lastNotice != "" {
		ui.Box(c).
			FillWidth().
			Shrink(0).
			Padding(cds.Space2, padX, 0, padX).
			Children(func() {
				a.chatColumn(c, func() {
					ui.Row(c).
						FillWidth().
						Padding(cds.Space2, cds.Space3).
						Radius(cds.RadiusPanel).
						Background(pal.Surface1).
						Border(1, pal.Border).
						AlignItems(ui.Center).
						Gap(cds.Space2).
						Children(func() {
							cds.IconView(c, "chat", cds.IconSizeXS, pal.TextMuted)
							ui.Text(c, thread.lastNotice).
								FontSize(cds.TextCaption).
								TextColor(pal.TextSecondary).
								Grow(1).
								MinWidth(0)
							if a.miniIconAction(c, pal, "close", "关闭提示", false).Clicked() {
								thread.lastNotice = ""
							}
						})
				})
			})
	}
}

func (a *App) renderUnconfiguredProviderNotice(c *ui.Context, pal cds.Palette) {
	ui.Row(c).
		FillWidth().
		Padding(cds.Space2, cds.Space3).
		Radius(cds.RadiusPanel).
		Background(pal.WarningSubtle).
		Border(1, pal.Warning.Alpha(0.35)).
		AlignItems(ui.Center).
		Gap(cds.Space2).
		Wrap().
		Children(func() {
			cds.IconView(c, "warning", cds.IconSizeSM, pal.Warning)
			ui.Text(c, "尚未配置模型服务商").
				FontSize(cds.TextCaption).
				TextColor(pal.TextPrimary).
				Grow(1).
				MinWidth(0)
			if cds.IconButtonSized(c, pal, "settings", "前往设置", cds.ButtonHeightXS, false).Clicked() {
				a.openSettings()
			}
		})
}

func (a *App) renderBotPlanBar(c *ui.Context, pal cds.Palette, plan []botPlanItem, padX float32) {
	if len(plan) == 0 {
		return
	}
	entries := make([]cds.PlanEntry, 0, len(plan))
	for _, it := range plan {
		entries = append(entries, cds.PlanEntry{
			Text:   it.Text,
			Status: planStatusKind(it.Status),
		})
	}
	ui.Column(c).FillWidth().Shrink(0).Padding(cds.Space1, padX).Children(func() {
		a.chatColumn(c, func() {
			cds.PlanChecklist(c, pal, entries)
		})
	})
}

func (a *App) renderBotRow(c *ui.Context, pal cds.Palette, slug string, thread *botThread, rows []botRenderRow, rowIdx int) {
	a.bot.ade.frameRowIdx = rowIdx
	row := rows[rowIdx]
	switch row.kind {
	case botRowUser, botRowSystem:
		a.renderCommittedMessage(c, pal, slug, thread, &thread.messages[row.startIdx])
	case botRowADEAction:
		if row.startIdx >= 0 && row.startIdx < len(thread.messages) && thread.messages[row.startIdx].ADEAction != nil {
			a.renderADEActionNotice(c, pal, *thread.messages[row.startIdx].ADEAction)
		}
	case botRowAsideUser:
		if row.asideIdx >= 0 && row.asideIdx < len(thread.pendingAsides) {
			a.renderBotUserMessage(c, pal, slug, thread, &thread.pendingAsides[row.asideIdx].userMsg, false)
		}
	case botRowAsideReply:
		if row.asideIdx >= 0 && row.asideIdx < len(thread.pendingAsides) {
			aside := &thread.pendingAsides[row.asideIdx]
			state := BaoziStateWorking
			if !row.streaming {
				state = BaoziStateDone
			}
			ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(cds.Space3).Children(func() {
				a.renderBaoziChatAvatarState(c, pal, slug, state)
				col := ui.Column(c).Grow(1).MinWidth(0).Gap(cds.Space1)
				col.Children(func() {
					if strings.TrimSpace(aside.reply) != "" {
						cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
							a.chatMarkdownInBubble(c, pal, aside.reply, row.streaming)
						})
						if !row.streaming {
							a.renderTurnFooter(c, pal, aside.stop, false, aside.reply, false, nil, nil, nil)
						}
					} else if row.streaming {
						label := "正在输入…"
						if a.bot.showProcess {
							label = "正在生成回复…"
						}
						cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
							a.renderStreamingIndicator(c, pal, label)
						})
					}
				})
				if !row.streaming && strings.TrimSpace(aside.reply) != "" {
					col.ContextMenu(func(m *ui.Menu) {
						a.messageMenu(c, m, aside.reply)
					})
				}
			})
		}
	case botRowAssistantTurn:
		a.renderAssistantTurn(c, pal, slug, thread, row, rowIdx == len(rows)-1)
	}
}

func (a *App) renderBotUserMessage(c *ui.Context, pal cds.Palette, slug string, thread *botThread, msg *botMessage, canBranch bool) {
	ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
		a.userBubbleWithAttachments(c, pal, msg.Content, msg.Attachments)
		if !thread.deleting && !thread.retracting {
			ui.Row(c).FillWidth().Justify(ui.End).Gap(cds.Space1).Children(func() {
				if a.miniIconAction(c, pal, "copy", "复制消息", false).Clicked() {
					c.WriteClipboard(msg.Content)
					a.Notify("已复制到剪贴板")
				}
				if msg.MsgID != "" && a.miniIconAction(c, pal, "undo", "撤回并编辑", false).Clicked() {
					a.retractBotMessage(thread, msg.MsgID)
				}
				if canBranch && msg.MsgID != "" && !thread.running && thread.turnDone == nil && a.miniIconAction(c, pal, "branch", "从此分支", false).Clicked() {
					a.createSideChat(slug, thread.tabID, msg.MsgID)
				}
			})
		}
	})
}

func (a *App) renderCommittedMessage(c *ui.Context, pal cds.Palette, slug string, thread *botThread, msg *botMessage) {
	switch msg.Role {
	case "user":
		a.renderBotUserMessage(c, pal, slug, thread, msg, true)
	case "system":
		ui.Row(c).FillWidth().Justify(ui.Center).Padding(cds.Space1, 0).Children(func() {
			cds.Chip(c, pal, msg.Content, cds.ToneNeutral)
		})
	}
}

func isSearchingToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range []string{"search", "grep", "find", "glob", "web", "fetch", "lookup", "read", "ls", "list", "memory"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func (a *App) deriveBotThreadMascotState(th *botThread) BaoziState {
	if th == nil {
		return BaoziStateIdle
	}
	if th.running {
		if hasPendingApprovals(th) {
			return BaoziStateConfused
		}
		for i := len(th.streamTools) - 1; i >= 0; i-- {
			st := th.streamTools[i].Status
			if st == events.ToolStatusRunning || st == events.ToolStatusPending {
				if isSearchingToolName(th.streamTools[i].Name) {
					return BaoziStateSearching
				}
				return BaoziStateWorking
			}
		}
		if th.reasoningStreaming || (strings.TrimSpace(th.streamReasoning) != "" && strings.TrimSpace(th.streamText) == "") {
			return BaoziStateThinking
		}
		return BaoziStateWorking
	}
	if strings.TrimSpace(th.lastError) != "" {
		return BaoziStateFailed
	}
	for i := len(th.messages) - 1; i >= 0; i-- {
		m := th.messages[i]
		if m.Role != "assistant" {
			continue
		}
		switch normalizeStopKind(m.StopReason) {
		case "error":
			return BaoziStateFailed
		case "aborted", "length":
			return BaoziStateConfused
		}
		if strings.TrimSpace(m.Content) != "" {
			return BaoziStateDone
		}
		break
	}
	return BaoziStateIdle
}

func (a *App) deriveBaoziMascotState(slug string) BaoziState {
	if slug == "" {
		return BaoziStateIdle
	}
	if slug == a.bot.activeBaozi {
		if th := a.bot.threads[a.bot.activeTabID]; th != nil {
			return a.deriveBotThreadMascotState(th)
		}
	}
	prefix := "baozi:" + slug + ":"
	for tabID, th := range a.bot.threads {
		if strings.HasPrefix(tabID, prefix) && th != nil && th.running {
			return a.deriveBotThreadMascotState(th)
		}
	}
	for _, room := range a.bot.groups.rooms {
		if a.deps.Groups != nil && a.deps.Groups.ActiveSpeaker(room.ID) == slug {
			return BaoziStateWorking
		}
	}
	return BaoziStateIdle
}

func (a *App) renderBaoziChatAvatarState(c *ui.Context, pal cds.Palette, slug string, state BaoziState) ui.Element {
	avatar := tangma.BaoziAvatar{}
	displayName := slug
	for _, bz := range a.bot.baozis {
		if bz.Spec.Slug == slug {
			avatar = bz.Spec.Avatar
			if strings.TrimSpace(bz.DisplayName) != "" {
				displayName = bz.DisplayName
			}
			break
		}
	}
	if displayName == "" {
		displayName = "糖包"
	}
	return ui.Box(c).Shrink(0).Margin(2, 0, 0, 0).Children(func() {
		baoziAvatarStateSized(c, pal, avatar, state, slug, displayName, 28)
	})
}

func (a *App) renderAssistantTurn(c *ui.Context, pal cds.Palette, slug string, thread *botThread, row botRenderRow, isLastRow bool) {
	group := thread.messages[row.startIdx:row.endIdx:row.endIdx]
	if row.streaming {
		group = append(group, thread.streamMessage())
	}
	if len(group) == 0 {
		return
	}

	finalIdx := len(group) - 1
	var process []cds.ProcessItem
	for mi, msg := range group {
		process = append(process, cds.ProcessItem{Kind: cds.ProcessThinking, MsgIndex: mi, Text: msg.Reasoning})
		if mi != finalIdx || len(msg.Tools) > 0 {
			process = append(process, cds.ProcessItem{Kind: cds.ProcessText, MsgIndex: mi, Text: msg.Content})
		}
		for ti := range msg.Tools {
			process = append(process, cds.ProcessItem{Kind: cds.ProcessTool, MsgIndex: mi, ToolIndex: ti})
		}
	}
	process = cds.NormalizeProcessItems(process)
	thinkingCount, toolCount := 0, 0
	for _, item := range process {
		switch item.Kind {
		case cds.ProcessThinking:
			thinkingCount++
		case cds.ProcessTool:
			toolCount++
		}
	}

	live := thread.running && (row.streaming || isLastRow)
	open := resolveProcessOpen(thread.processOpen, row.key, live)

	final := &group[finalIdx]
	prose := cds.TrimMarkdown(final.Content)
	if len(final.Tools) > 0 {
		prose = ""
	}

	turnState := BaoziStateIdle
	switch normalizeStopKind(final.StopReason) {
	case "error":
		turnState = BaoziStateFailed
	case "aborted", "length":
		turnState = BaoziStateConfused
	default:
		if isLastRow && !thread.running && prose != "" {
			turnState = BaoziStateDone
		}
	}

	if live {
		turnState = a.deriveBotThreadMascotState(thread)
	}
	hasVisibleApproval := false
	for mi := range group {
		for ai := range group[mi].Approvals {
			if a.bot.showProcess || group[mi].Approvals[ai].State == cds.ApprovalPending {
				hasVisibleApproval = true
				break
			}
		}
		if hasVisibleApproval {
			break
		}
	}
	turnWidgets := collectTurnWidgets(group)
	if !a.bot.showProcess && !live && prose == "" && !hasVisibleApproval && len(turnWidgets) == 0 && normalizeStopKind(final.StopReason) == "" {
		return
	}

	ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(cds.Space3).Children(func() {
		a.renderBaoziChatAvatarState(c, pal, slug, turnState)

		col := ui.Column(c).Grow(1).MinWidth(0).Gap(cds.Space1)
		col.Children(func() {
			if a.bot.showProcess && len(process) > 0 {
				wasOpen := open
				cds.TurnProcess(c, pal, &open, thinkingCount, toolCount, live, func() {
					a.renderBotProcessItems(c, pal, row.key, process, func(item cds.ProcessItem) *botToolCall {
						return &group[item.MsgIndex].Tools[item.ToolIndex]
					}, func(item cds.ProcessItem) {
						if row.streaming && item.MsgIndex == finalIdx {
							a.thinkingBlock(c, pal, &thread.thinkingOpen, thread.reasoningStreaming, item.Text)
						} else {
							a.thinkingBlock(c, pal, &thread.messages[row.startIdx+item.MsgIndex].ThinkingOpen, false, item.Text)
						}
					}, func(item cds.ProcessItem) {
						a.chatMarkdown(c, pal, item.Text, false)
					})
				})
				if open != wasOpen {
					if thread.processOpen == nil {
						thread.processOpen = make(map[string]bool)
					}
					thread.processOpen[row.key] = open
				}
			}

			for mi := range group {
				for ai := range group[mi].Approvals {
					if !a.bot.showProcess && group[mi].Approvals[ai].State != cds.ApprovalPending {
						continue
					}
					c.Key("ap:" + strconv.Itoa(mi) + ":" + strconv.Itoa(ai) + ":" + group[mi].Approvals[ai].ID)
					a.renderBotApprovalCard(c, pal, thread.tabID, &group[mi].Approvals[ai])
				}
			}

			if prose != "" {
				cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
					a.chatMarkdownInBubble(c, pal, prose, live)
				})
				if final.Lane == events.LaneReflex && final.SteerMode != "" {
					label, tone := botSteerModeBadge(final.SteerMode)
					if label != "" {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
							cds.Badge(c, pal, label, tone)
						})
					}
				}
			}
			// Live ADE status cards are never hidden or folded by bot.showProcess == false.
			if len(turnWidgets) > 0 {
				a.renderInlineADEWidgets(c, pal, thread.tabID, false, turnWidgets, a.bot.ade.frameRowIdx, a.bot.ade.frameWidgetOwners, func(ownerRow int) {
					thread.list.ScrollIntoView(ownerRow)
				})
			}
			if live {
				if !a.bot.showProcess {
					if !hasVisibleApproval && len(turnWidgets) == 0 && prose == "" {
						label := "正在输入…"
						if thread.stopping {
							label = "正在停止…"
						}
						cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
							a.renderStreamingIndicator(c, pal, label)
						})
					}
					return
				}
				if len(process) == 0 && len(final.Approvals) == 0 && len(turnWidgets) == 0 && prose == "" {
					label := "正在生成回复…"
					if thread.stopping {
						label = "正在停止…"
					}
					cds.AssistantBubbleWidth(c, pal, a.chatWidthMode(), func() {
						a.renderStreamingIndicator(c, pal, label)
					})
				}
				return
			}

			canRecover := !thread.running && thread.turnDone == nil
			hasStopBadge := normalizeStopKind(final.StopReason) != ""
			if prose != "" || hasStopBadge {
				copyText := ""
				if prose != "" {
					copyText = final.Content
				}
				canBranch := prose != "" && final.MsgID != "" && canRecover
				a.renderTurnFooter(
					c,
					pal,
					final.StopReason,
					canRecover,
					copyText,
					canBranch,
					func() { a.sendBotMessage(thread.tabID, continueTruncatedPrompt) },
					func() {
						if prompt := nearestPrecedingBotUserPrompt(thread.messages, row.startIdx); prompt != "" {
							a.sendBotMessage(thread.tabID, prompt)
						} else {
							a.Notify("未找到可重试的用户消息")
						}
					},
					func() { a.createSideChat(slug, thread.tabID, final.MsgID) },
				)
			}
		})
		if prose != "" {
			col.ContextMenu(func(m *ui.Menu) {
				a.messageMenu(c, m, final.Content)
				if final.MsgID != "" && m.Item("从此分支").Disabled(thread.running || thread.turnDone != nil).Chosen() {
					a.createSideChat(slug, thread.tabID, final.MsgID)
				}
			})
		}
	})
}

func nearestPrecedingBotUserPrompt(messages []botMessage, beforeIdx int) string {
	if beforeIdx > len(messages) {
		beforeIdx = len(messages)
	}
	for i := beforeIdx - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			if text := strings.TrimSpace(messages[i].Content); text != "" {
				return text
			}
		}
	}
	return ""
}

func (a *App) renderBotApprovalCard(c *ui.Context, pal cds.Palette, tabID string, ap *botApprovalItem) {
	apID := ap.ID
	cds.ApprovalCard(c, pal, ap.Title, ap.ToolName, ap.ArgsJSON, ap.State, func(decision string) {
		a.resolveBotApproval(tabID, apID, decision)
	})
}

func (a *App) renderStreamingIndicator(c *ui.Context, pal cds.Palette, label string) {
	row := ui.Row(c).
		AlignItems(ui.Center).
		Gap(cds.Space2).
		Padding(cds.Space1, 0).
		Role(ui.RoleStatus)

	row.Children(func() {
		cds.ThinkingWave(c, pal, pal.Brand)
		ui.Text(c, label).
			FontSize(cds.TextCaption).
			TextColor(pal.TextMuted).
			SingleLine()
	})
}

func summarizeToolArgs(title, rawArgs, errText string) string {
	return summarizeToolCall(&botToolCall{Title: title, Args: rawArgs, Error: errText})
}

func summarizeToolCall(tool *botToolCall) string {
	if tool == nil {
		return ""
	}
	if tool.Status == events.ToolStatusCancelled {
		return "已取消"
	}
	if strings.TrimSpace(tool.Error) != "" {
		return firstLinePreview(tool.Error, 64)
	}
	if t := strings.TrimSpace(tool.Title); t != "" && !strings.HasPrefix(t, "{") && t != tool.Name {
		return firstLinePreview(t, 64)
	}
	rawArgs := strings.TrimSpace(tool.Args)
	var m map[string]any
	if strings.HasPrefix(rawArgs, "{") {
		_ = json.Unmarshal([]byte(rawArgs), &m)
	}

	switch tool.Name {
	case "bash_output":
		id := extractMapString(m, "id", "shell_id", "bash_id")
		var outMap map[string]any
		if strings.HasPrefix(strings.TrimSpace(tool.Output), "{") && json.Unmarshal([]byte(tool.Output), &outMap) == nil {
			if id == "" {
				id = extractMapString(outMap, "id")
			}
			prefix := ""
			if id != "" {
				prefix = "#" + id
			}
			outStr := extractMapString(outMap, "output")
			running, hasRunning := outMap["running"].(bool)
			if hasRunning && running {
				if outStr != "" {
					if prefix != "" {
						return firstLinePreview(prefix+" · "+firstLinePreview(outStr, 44), 64)
					}
					return firstLinePreview(outStr, 64)
				}
				if prefix != "" {
					return prefix + " · 运行中"
				}
				return "运行中"
			}
			if code, ok := outMap["exitCode"].(float64); ok && int(code) != 0 {
				if prefix != "" {
					return fmt.Sprintf("%s · 退出码 %d", prefix, int(code))
				}
				return fmt.Sprintf("退出码 %d", int(code))
			}
			if outStr != "" {
				if prefix != "" {
					return firstLinePreview(prefix+" · "+firstLinePreview(outStr, 44), 64)
				}
				return firstLinePreview(outStr, 64)
			}
			if prefix != "" {
				return prefix
			}
			return ""
		}
		if id != "" {
			return "#" + id
		}
	case "bash_kill", "kill_bash":
		if id := extractMapString(m, "id", "shell_id", "bash_id"); id != "" {
			return "#" + id
		}
	case "move":
		src := extractMapString(m, "source", "from", "path")
		dst := extractMapString(m, "destination", "to", "target")
		if src != "" && dst != "" {
			return firstLinePreview(src+" → "+dst, 64)
		}
	case "grep", "search":
		pat := extractMapString(m, "pattern", "query")
		path := extractMapString(m, "path", "dir")
		if pat != "" && path != "" {
			return firstLinePreview(pat+" · "+path, 64)
		}
	case "todo":
		for _, k := range []string{"todos", "items", "entries"} {
			if arr, ok := m[k].([]any); ok && len(arr) > 0 {
				return fmt.Sprintf("%d 项任务", len(arr))
			}
		}
		if strings.HasPrefix(strings.TrimSpace(tool.Output), "[") {
			var arr []any
			if json.Unmarshal([]byte(tool.Output), &arr) == nil && len(arr) > 0 {
				return fmt.Sprintf("%d 项任务", len(arr))
			}
		}
	}

	if m != nil {
		for _, key := range []string{"command", "cmd", "path", "file", "target", "destination", "pattern", "glob", "query", "keyword", "url", "id", "title"} {
			if val := extractMapString(m, key); val != "" {
				return firstLinePreview(val, 64)
			}
		}
	} else if rawArgs != "" && !strings.HasPrefix(rawArgs, "{") {
		return firstLinePreview(rawArgs, 64)
	}

	if tool.Status == events.ToolStatusError && tool.Output != "" {
		return firstLinePreview(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(tool.Output), "Error:")), 64)
	}
	if outTrim := strings.TrimSpace(tool.Output); outTrim != "" && !strings.HasPrefix(outTrim, "{") && !strings.HasPrefix(outTrim, "[") {
		return firstLinePreview(outTrim, 64)
	}
	return ""
}

func extractMapString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if val, ok := m[k].(string); ok && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func isTodoToolName(name string) bool {
	base := strings.TrimSpace(name)
	if idx := strings.LastIndex(base, "__"); idx >= 0 && idx+2 < len(base) {
		base = base[idx+2:]
	}
	if idx := strings.LastIndexByte(base, '/'); idx >= 0 && idx+1 < len(base) {
		base = base[idx+1:]
	}
	switch strings.ToLower(base) {
	case "todo", "todo_write", "todo_read", "update_plan", "plan":
		return true
	}
	return false
}

func parseTodoToolEntries(tool *botToolCall) []cds.PlanEntry {
	if tool == nil {
		return nil
	}
	var items []botPlanItem
	if trimmed := strings.TrimSpace(tool.Output); strings.HasPrefix(trimmed, "[") && json.Valid([]byte(trimmed)) {
		items = parsePlanEntries([]byte(trimmed))
	}
	if len(items) == 0 && strings.HasPrefix(strings.TrimSpace(tool.Args), "{") {
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(tool.Args), &m) == nil {
			for _, k := range []string{"items", "todos", "entries"} {
				if raw, ok := m[k]; ok {
					items = parsePlanEntries(raw)
					if len(items) > 0 {
						break
					}
				}
			}
		}
	}
	if len(items) == 0 {
		return nil
	}
	entries := make([]cds.PlanEntry, 0, len(items))
	for _, it := range items {
		entries = append(entries, cds.PlanEntry{
			Text:   it.Text,
			Status: planStatusKind(it.Status),
		})
	}
	return entries
}

func renderTodoToolChecklist(c *ui.Context, pal cds.Palette, entries []cds.PlanEntry) {
	sc := ui.Scroll(c).
		FillWidth().
		MaxHeight(168).
		Padding(cds.Space1, cds.Space2).
		Gap(2).
		Radius(cds.RadiusBtnSM).
		Background(pal.Surface0).
		Border(1, pal.Border).
		Label("任务清单记录")
	sc.Children(func() {
		for i, it := range entries {
			c.Key(i)
			ui.Row(c).
				FillWidth().
				Padding(3, 6).
				Radius(cds.RadiusBtnSM).
				AlignItems(ui.Center).
				Gap(cds.Space2).
				Children(func() {
					textCol := pal.TextSecondary
					switch it.Status {
					case cds.StatusSuccess:
						cds.IconView(c, "check", cds.IconSizeXS, pal.Success)
						textCol = pal.TextMuted
					case cds.StatusRunning:
						cds.Spinner(c, pal, 11, pal.Brand)
						textCol = pal.TextPrimary
					case cds.StatusError:
						cds.IconView(c, "close", cds.IconSizeXS, pal.Danger)
						textCol = pal.Danger
					default:
						ui.Box(c).Size(10, 10).Radius(cds.RadiusPill).Border(1, pal.BorderStrong).Shrink(0)
					}
					ui.Text(c, it.Text).
						Grow(1).
						MinWidth(0).
						FontSize(cds.TextMicro).
						TextColor(textCol).
						Selectable()
				})
		}
	})
}

func (a *App) renderBotProcessItems(
	c *ui.Context,
	pal cds.Palette,
	groupKey string,
	items []cds.ProcessItem,
	resolveTool func(cds.ProcessItem) *botToolCall,
	renderThinking func(cds.ProcessItem),
	renderText func(cds.ProcessItem),
) {
	var todoIndices []int
	for i, item := range items {
		if item.Kind == cds.ProcessTool && resolveTool != nil {
			if tool := resolveTool(item); tool != nil && isTodoToolName(tool.Name) {
				todoIndices = append(todoIndices, i)
			}
		}
	}
	foldTodos := len(todoIndices) >= 2
	lastTodoIdx := -1
	if foldTodos {
		lastTodoIdx = todoIndices[len(todoIndices)-1]
	}

	for i, item := range items {
		c.Key(fmt.Sprintf("%s:%d:%d:%d:%d", groupKey, i, item.Kind, item.MsgIndex, item.ToolIndex))
		switch item.Kind {
		case cds.ProcessThinking:
			if renderThinking != nil {
				renderThinking(item)
			}
		case cds.ProcessText:
			if renderText != nil {
				renderText(item)
			}
		case cds.ProcessTool:
			if resolveTool == nil {
				continue
			}
			tool := resolveTool(item)
			if tool == nil {
				continue
			}
			if foldTodos && isTodoToolName(tool.Name) {
				if i != lastTodoIdx {
					continue
				}
				a.renderCollapsedTodoUpdatesGroup(c, pal, groupKey, items, todoIndices, resolveTool)
				continue
			}
			a.renderBotToolRow(c, pal, tool)
		}
	}
}

func (a *App) renderCollapsedTodoUpdatesGroup(
	c *ui.Context,
	pal cds.Palette,
	groupKey string,
	items []cds.ProcessItem,
	todoIndices []int,
	resolveTool func(cds.ProcessItem) *botToolCall,
) {
	latest := resolveTool(items[todoIndices[len(todoIndices)-1]])
	summary := fmt.Sprintf("共 %d 次更新", len(todoIndices))
	if latestSummary := summarizeToolCall(latest); latestSummary != "" {
		summary = fmt.Sprintf("共 %d 次更新 · %s", len(todoIndices), latestSummary)
	}
	status := "success"
	if latest != nil {
		status = mapToolStatusForCDS(latest.Status)
	}
	col := ui.Column(c).FillWidth().Gap(cds.Space1)
	open := ui.Local(col, "todo-group:"+groupKey, func() bool { return false })
	col.Children(func() {
		row := cds.ToolRowCollapsible(c, pal, "todo", status, summary, true, *open)
		row.Label("任务清单更新记录")
		if row.Clicked() {
			*open = !*open
		}
		if *open {
			ui.Column(c).
				FillWidth().
				Gap(2).
				Margin(0, 0, 0, cds.Space2).
				Padding(0, 0, 0, cds.Space2).
				BorderWidth(0, 0, 0, 1.5).
				BorderColor(pal.Border).
				Children(func() {
					for ti, idx := range todoIndices {
						c.Key("todo-step:" + strconv.Itoa(ti))
						if step := resolveTool(items[idx]); step != nil {
							a.renderBotToolRow(c, pal, step)
						}
					}
				})
		}
	})
}

func (a *App) renderBotToolRow(c *ui.Context, pal cds.Palette, tool *botToolCall) {
	statusStr := mapToolStatusForCDS(tool.Status)
	summary := summarizeToolCall(tool)
	todoEntries := parseTodoToolEntries(tool)
	hasDetails := tool.Args != "" || tool.Output != "" || tool.Error != "" || len(todoEntries) > 0

	col := ui.Column(c).FillWidth().Gap(cds.Space1)
	expanded := ui.Local(col, "details:"+tool.ID, func() bool { return false })
	col.Children(func() {
		row := cds.ToolRowCollapsible(c, pal, tool.Name, statusStr, summary, hasDetails, *expanded)
		a.toolMenu(c, row, tool.Args, tool.Output, tool.Error)
		if hasDetails && row.Clicked() {
			*expanded = !*expanded
		}
		if hasDetails && *expanded {
			if isTodoToolName(tool.Name) && len(todoEntries) > 0 {
				renderTodoToolChecklist(c, pal, todoEntries)
				return
			}
			var parts []string
			if tool.Args != "" {
				parts = append(parts, "参数："+tool.Args)
			}
			if tool.Output != "" {
				parts = append(parts, tool.Output)
			}
			if tool.Error != "" {
				parts = append(parts, "错误："+tool.Error)
			}
			detail := strings.Join(parts, "\n")
			ui.Scroll(c).
				FillWidth().
				MaxHeight(220).
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusPanel).
				Background(pal.Surface0).
				Border(1, pal.Border).
				Transition(cds.EnterAccordion(c)).
				Children(func() {
					ui.Text(c, detail).
						Font(cds.FontMono).
						FontSize(cds.TextCaption).
						LineHeight(cds.LineHeightCode).
						TextColor(pal.TextSecondary).
						Selectable()
				})
		}
	})
}

func (a *App) renderBotComposer(c *ui.Context, pal cds.Palette, bz botBaoziEntry, thread *botThread, winW float32) {
	tabID := thread.tabID
	c.Key("composer:" + tabID)

	if thread.draft != a.bot.skillPickerDismissedFor {
		a.bot.skillPickerDismissedFor = ""
	}
	slashMatches, isSlashPrefix := a.matchingSlashSkills(bz, thread.draft)
	showSkillPicker := len(slashMatches) > 0 && isSlashPrefix && a.bot.skillPickerDismissedFor != thread.draft

	var composerInput ui.Element
	var card ui.Element
	ui.Box(c).FillWidth().Children(func() {
		card = cds.ComposerCard(c, pal, cds.RadiusComposer, func() ui.Element {
		thread.quotes.render(c, pal)
		cds.ComposerAttachmentBar(c, pal, &thread.attachments)
		services := c.Services()
		input := cds.ComposerInput(c, pal, &thread.draft, "给「"+bz.DisplayName+"」发消息…").
			Bind(&a.botComposerHandle)
		cds.ApplyComposerSlashHighlight(input, pal, thread.draft)
		composerInput = input
		a.focusQuotedDraft(input, &thread.draft)
		input.OnPaste(func(string) bool {
			return thread.attachments.AcceptClipboardImage(services, a.sessionStateRoot())
		})
		isComposing := input.Composing() // The native editor itself gates IME keys between frames.
		input.OnTextKey(func(k ui.TextKey) bool {
			if showSkillPicker && len(slashMatches) > 0 {
				switch k.Key {
				case ui.KeyDown:
					a.bot.skillPickerIdx = (a.bot.skillPickerIdx + 1) % len(slashMatches)
					return true
				case ui.KeyUp:
					a.bot.skillPickerIdx = (a.bot.skillPickerIdx - 1 + len(slashMatches)) % len(slashMatches)
					return true
				case ui.KeyEscape:
					a.bot.skillPickerDismissedFor = k.Text()
					return true
				case ui.KeyTab:
					idx := a.bot.skillPickerIdx
					if idx < 0 || idx >= len(slashMatches) {
						idx = 0
					}
					picked := "/" + slashMatches[idx].Name + " "
					thread.draft = picked
					a.bot.skillPickerDismissedFor = ""
					k.SetText(picked)
					end := utf8.RuneCountInString(picked)
					k.SetSelection(end, end)
					return true
				}
			}
			if k.Key != ui.KeyEnter || k.Mods != 0 {
				return false
			}
			text := thread.quotes.message(strings.TrimSpace(k.Text()))
			if text == "" && len(thread.attachments.Files) == 0 {
				return true
			}
			if showSkillPicker && isSlashPrefix && len(slashMatches) > 0 && len(thread.attachments.Files) == 0 {
				idx := a.bot.skillPickerIdx
				if idx < 0 || idx >= len(slashMatches) {
					idx = 0
				}
				picked := "/" + slashMatches[idx].Name + " "
				thread.draft = picked
				a.bot.skillPickerDismissedFor = ""
				k.SetText(picked)
				end := utf8.RuneCountInString(picked)
				k.SetSelection(end, end)
				return true
			}
			if thread.running {
				if !thread.stopping && !thread.deleting && !thread.retracting && !a.bot.deletingBaozis[bz.Spec.Slug] && a.deps.Tangma != nil {
					if a.steerBotRun(tabID, text, &thread.attachments) {
						thread.quotes = nil
						k.SetText("")
					}
				}
			} else if a.sendBotInput(tabID, text, &thread.attachments) {
				thread.quotes = nil
				k.SetText("")
			}
			return true
		})

		cds.ComposerFooter(c, pal, func() {
			cds.ComposerPickAttachment(c, pal, &thread.attachments, a.deps.PickFiles)
		}, func() {
			canSend := (strings.TrimSpace(thread.draft) != "" || len(thread.attachments.Files) > 0 || len(thread.quotes) > 0) && !isComposing && !thread.stopping && !thread.deleting && !thread.retracting && !a.bot.deletingBaozis[bz.Spec.Slug] && a.deps.Tangma != nil && (thread.running || thread.turnDone == nil)
			cds.ComposerActions(c, pal, false, canSend, func() {
				if thread.running {
					text := thread.quotes.message(strings.TrimSpace(thread.draft))
					if a.steerBotRun(tabID, text, &thread.attachments) {
						thread.quotes = nil
					}
				} else {
					if a.sendBotInput(tabID, thread.quotes.message(strings.TrimSpace(thread.draft)), &thread.attachments) {
						thread.quotes = nil
					}
				}
			}, nil)
			if thread.running {
				a.renderStopButton(c, pal, thread.stopping || thread.deleting, func() { a.stopBotRun(tabID) })
			}
		})
		return input
		})
		a.renderBotComposerADEEntry(c, pal, tabID, false)
	})
	thread.attachments.AcceptDrop(card)
	if showSkillPicker {
		a.renderBotSkillPicker(c, pal, thread, composerInput, card, slashMatches)
	}
}

func (a *App) renderStopButton(c *ui.Context, pal cds.Palette, stopping bool, onStop func()) {
	tip := "停止当前生成"
	if stopping {
		tip = "正在停止生成…"
	}
	btn := ui.ButtonBase(c).
		Size(cds.ButtonHeightMD, cds.ButtonHeightMD).
		Radius(cds.RadiusBtnMD).
		Shrink(0).
		Label("停止生成").
		Tooltip(tip).
		Disabled(stopping)

	bg := pal.Danger
	if btn.Pressed() {
		bg = pal.Danger.Alpha(0.85)
	} else if btn.Hovered() {
		bg = pal.Danger.Alpha(0.92)
	}
	btn.Background(bg)
	btn.Children(func() {
		cds.IconView(c, "stop", cds.IconSizeMD, pal.BrandText)
	})
	if !stopping && btn.Clicked() {
		onStop()
	}
}

// --- Baozi & Session Backend Operations ---

func (a *App) baoziRootDir() string {
	if a.deps.BaoziDir != nil {
		if d := strings.TrimSpace(a.deps.BaoziDir()); d != "" {
			return d
		}
	}
	if d := strings.TrimSpace(a.deps.Dir); d != "" {
		return filepath.Join(d, "baozis")
	}
	if d := strings.TrimSpace(a.deps.StateDir); d != "" {
		return filepath.Join(d, "baozis")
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
	if root := a.baoziRootDir(); root != "" {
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
	if slug, chat, ok := parseBaoziTabID(tabID); ok {
		if baoziRoot := a.baoziRootDir(); baoziRoot != "" {
			return filepath.Join(baoziRoot, slug, "sessions", chat+".jsonl"), nil
		}
	}
	return path, nil
}

func (a *App) ensureBotMarkdownOpts(pal cds.Palette) *markdown.Options {
	a.bot.mdPal = pal
	if a.bot.mdOpts == nil {
		a.bot.mdOpts = &markdown.Options{
			Reveal:    &markdown.Reveal{Unit: markdown.ByWord},
			OnLink:    a.openMarkdownLink,
			LoadImage: a.loadBotMarkdownImage,
			Block:     a.renderBotMarkdownBlock,
		}
	} else {
		if a.bot.mdOpts.OnLink == nil {
			a.bot.mdOpts.OnLink = a.openMarkdownLink
		}
		if a.bot.mdOpts.LoadImage == nil {
			a.bot.mdOpts.LoadImage = a.loadBotMarkdownImage
		}
		if a.bot.mdOpts.Block == nil {
			a.bot.mdOpts.Block = a.renderBotMarkdownBlock
		}
	}
	if !a.bot.mdThemed || a.bot.mdDarkMode != pal.Dark || a.bot.mdSurface != pal.Surface0 || a.bot.mdAccent != pal.Brand || a.bot.mdOpts.Theme == nil {
		a.bot.mdOpts.Theme = &markdown.Theme{
			FontSize:            cds.TextConversation,
			CodeSize:            1,
			BlockSpacing:        0.55,
			Font:                cds.FontSans,
			CodeFont:            cds.FontMono,
			LineHeight:          cds.LineHeightConversation,
			CodeLineHeight:      cds.LineHeightCode,
			Text:                pal.TextPrimary,
			Muted:               pal.TextMuted,
			Link:                pal.AccentBlue,
			Strong:              pal.TextPrimary,
			StrongWeight:        600,
			Code:                pal.TextPrimary,
			CodeBackground:      pal.SurfaceHover,
			QuoteBar:            pal.BorderStrong,
			QuoteText:           pal.TextSecondary,
			Rule:                pal.Border,
			CodeBlockBackground: pal.Surface0,
			CodeBlockBorder:     pal.Border,
			CodeBlockRadius:     cds.RadiusPanel,
			TableBorder:         pal.Border,
			TableHeader:         pal.Surface1,
			Checkbox:            pal.Brand,
		}
		for i := range a.bot.mdOpts.Theme.Headings {
			a.bot.mdOpts.Theme.Headings[i] = markdown.HeadingStyle{Size: 1, Weight: 650, Top: 0.6, Bottom: 0.25}
		}
		a.bot.mdDarkMode = pal.Dark
		a.bot.mdSurface = pal.Surface0
		a.bot.mdAccent = pal.Brand
		a.bot.mdThemed = true
	}
	return a.bot.mdOpts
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

func (a *App) resolveBaoziContextWindow(spec tangma.BaoziSpec) int {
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
	if slug, _, ok := parseBaoziTabID(tabID); ok {
		for _, bz := range a.bot.baozis {
			if bz.Spec.Slug == slug {
				return a.resolveBaoziContextWindow(bz.Spec)
			}
		}
	}
	if bz, ok := a.activeBaoziEntry(); ok {
		return a.resolveBaoziContextWindow(bz.Spec)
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

func (a *App) loadThreadMessages(th *botThread) {
	th.loaded = true
	if th.contextWindow <= 0 {
		th.contextWindow = a.resolveThreadContextWindow(th.tabID)
	}
	path, err := a.resolveSessionPath(th.tabID)
	if err != nil || path == "" {
		return
	}
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		return
	}
	var msgs []agent.Message
	var records []sessionlog.Record
	var usageStats tangma.SessionUsageStats
	if a.isThreadRunning(th.tabID) {
		_, err = sessionlog.Visit(path, func(record sessionlog.Record) error {
			if record.Message.IsConversation() || record.Message.Role == "system" {
				msgs = append(msgs, record.Message)
			}
			records = append(records, record)
			return nil
		})
		usageStats = tangma.AccumulateSessionUsage(records)
	} else {
		msgs, usageStats, err = tangma.LoadSessionWithUsage(path)
		if err == nil {
			records, _, _ = sessionlog.Read(path)
		}
	}
	if err != nil {
		th.lastError = "读取会话记录失败：" + localizeBackendError(err)
		return
	}
	if th.inputTokens == 0 && th.cacheReadTokens == 0 && th.cacheWriteTokens == 0 && th.turnTokens == 0 {
		th.inputTokens = usageStats.InputTokens
		th.cacheReadTokens = usageStats.CacheReadTokens
		th.cacheWriteTokens = usageStats.CacheWriteTokens
		th.lastInputTokens = usageStats.LastInputTokens
		th.lastCacheReadTokens = usageStats.LastCacheReadTokens
		th.lastCacheWriteTokens = usageStats.LastCacheWriteTokens
		th.hasLastCache = usageStats.HasLastCacheData
		th.turnTokens = usageStats.TurnTokens
	}
	if th.contextWindow <= 0 && usageStats.ContextWindow > 0 {
		th.contextWindow = usageStats.ContextWindow
	}
	if th.contextTokens == 0 && usageStats.ContextUsed > 0 {
		th.contextTokens = usageStats.ContextUsed
	}
	if len(records) > 0 {
		th.messages = convertSessionRecords(records)
	} else {
		th.messages = convertAgentMessages(msgs)
	}
	for _, m := range th.messages {
		for _, w := range m.Widgets {
			if w.Kind == events.WidgetKindADETask {
				a.ensureADECardHydrated(w.TaskID, w.SessionID)
			}
		}
	}
	var restoredPlan []botPlanItem
	for _, m := range msgs {
		if m.Role == "user" {
			restoredPlan = nil
			continue
		}
		if m.Role == "tool" && m.ToolName == "todo" {
			trimmed := strings.TrimSpace(m.Content)
			if strings.HasPrefix(trimmed, "[") && json.Valid([]byte(trimmed)) {
				restoredPlan = parsePlanEntries([]byte(trimmed))
			}
		}
	}
	th.plan = restoredPlan
	if th.compactCount == 0 {
		compacts := 0
		for _, m := range msgs {
			if m.Role == "system" && m.Name == agent.ContextSummaryName {
				compacts++
			}
		}
		th.compactCount = compacts
	}
	if th.contextTokens == 0 && len(msgs) > 0 {
		sess := agent.Session{Messages: msgs, ContextWindow: th.contextWindow}
		th.contextTokens = sess.EstimateContext().Tokens
	}
	a.refreshBaoziLastMessageForTab(th.tabID)
}

func (a *App) activeBaoziEntry() (botBaoziEntry, bool) {
	for _, bz := range a.bot.baozis {
		if bz.Spec.Slug == a.bot.activeBaozi {
			return bz, true
		}
	}
	return botBaoziEntry{}, false
}

func (a *App) activeChatEntry() (botChatEntry, bool) {
	for _, ch := range a.bot.chatsBySlug[a.bot.activeBaozi] {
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

// --- Send / Stop / Steer / Compact ---

func (a *App) sendBotMessage(tabID, text string) bool {
	return a.sendBotInput(tabID, text, &cds.ComposerAttachments{})
}

func (a *App) baoziEntryForTab(tabID string) (botBaoziEntry, bool) {
	if slug, _, ok := parseBaoziTabID(tabID); ok {
		for _, bz := range a.bot.baozis {
			if bz.Spec.Slug == slug {
				return bz, true
			}
		}
		return botBaoziEntry{}, false
	}
	return a.activeBaoziEntry()
}

func (a *App) sendBotInput(tabID, text string, attachments *cds.ComposerAttachments) bool {
	return a.sendBotInputWithOptions(tabID, text, attachments, "", false)
}

func (a *App) sendBotInputWithOptions(tabID, text string, attachments *cds.ComposerAttachments, msgID string, allowInactive bool) bool {
	text = strings.TrimSpace(text)
	svc := a.deps.Tangma
	if attachments == nil {
		attachments = &cds.ComposerAttachments{}
	}
	bz, ok := a.baoziEntryForTab(tabID)
	if tabID == "" || (!allowInactive && tabID != a.bot.activeTabID) || (text == "" && len(attachments.Files) == 0) || !ok || a.bot.deletingBaozis[bz.Spec.Slug] {
		return false
	}
	displayText, modelInstruction, _ := a.splitSlashSkillForSend(bz, text)
	th := a.ensureThread(tabID)
	if th.stopping || th.deleting || th.retracting || th.turnDone != nil || a.isThreadRunning(tabID) {
		return false
	}
	if svc == nil {
		th.lastError = "对话引擎不可用，暂时无法发送消息。"
		return false
	}

	providerID, model := a.botRunModel(bz.Spec)
	if resolve := svc.Deps.Start.ResolveModel; resolve != nil {
		var err error
		providerID, model, err = resolve(bz.Spec.ProviderID, bz.Spec.Model)
		if err != nil {
			th.lastError, th.lastErrAction = err.Error(), "settings"
			return false
		}
	}
	if providerID == "" && (th.restartSession || !svc.HasSession(tabID)) {
		th.lastError = "尚未配置可用的模型服务商，请前往设置。"
		th.lastErrAction = "settings"
		return false
	}
	if model == "" {
		model = configuredModel(a.bot.providers, providerID, model).ID
	}
	nativeImages := configuredModelSupportsImages(a.bot.providers, providerID, model)
	input, err := attachments.MessageWithVision(displayText, nativeImages, a.hasConfiguredVisionModel())
	if err != nil {
		attachments.Error = err.Error()
		return false
	}
	appendSlashSkillInstruction(&input, modelInstruction)
	*attachments = cds.ComposerAttachments{}
	turnDeps := a.resolveTurnDeps(tabID, svc)
	path, _ := a.resolveSessionPath(tabID)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	th.stopTurn, th.turnDone = cancel, done
	first := len(th.messages)
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		msgID = rand.Text()
	}
	input.MsgID = msgID
	th.messages = append(th.messages, botMessage{Role: "user", Content: input.Content, Attachments: input.Attachments, MsgID: msgID, Lane: events.LaneDeep})
	a.refreshBaoziLastMessageForTab(tabID)
	if !allowInactive {
		th.draft = ""
	}
	th.lastError, th.lastErrAction, th.lastNotice = "", "", ""
	th.activeRunID = ""
	th.plan, th.turnInput, th.turnCacheRead, th.turnCacheWrite = nil, 0, 0, 0
	th.running, th.deepActive, th.pinToBottom = true, true, true
	th.list.ScrollToEnd()
	th.streamModel, th.streamLane = model, events.LaneDeep
	restart := th.restartSession
	th.restartSession = false

	go func() {
		defer cancel()
		defer close(done)
		var records []agent.Message
		err := ctx.Err()
		if err == nil {
			err = startBotSession(svc, tabID, providerID, model, restart)
			if err == nil {
				var offset int64
				if info, statErr := os.Stat(path); statErr == nil {
					offset = info.Size()
				}
				err = sendNativeTurn(ctx, svc, tabID, input, turnDeps)
				if path != "" {
					_, _ = sessionlog.Visit(path, func(record sessionlog.Record) error {
						if record.Offset >= offset && record.IsConversation() && record.MsgID != "" {
							records = append(records, record.Message)
						}
						return nil
					})
				}
			}
		}
		a.postBotUI(func() {
			if th.deleting || a.bot.deletingBaozis[bz.Spec.Slug] {
				return
			}
			th.stopTurn, th.turnDone = nil, nil
			if restart && !svc.HasSession(tabID) {
				th.restartSession = true
			}
			stopping := th.stopping
			th.stopping = false
			if th.running {
				var reason string
				switch {
				case stopping:
					reason = string(events.StopReasonAborted)
				case err != nil:
					reason = string(events.StopReasonError)
				}
				a.finishBotRun(th, reason)
				if stopping {
					a.Notify("已停止生成")
				}
			}
			if err != nil && !stopping && th.lastError == "" {
				th.lastError, th.lastErrAction = localizeStartOrSendError(err)
				summary, _ := cds.SummarizeError(th.lastError)
				a.Notify(summary)
			}
			syncBotJournalIDs(th.messages[first:], th.activeRunID, records)
		})
	}()
	return true
}

func isUnpersistedRetractErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "not found")
}

func findRetractableInThread(th *botThread, msgID string) (string, bool) {
	if th == nil || msgID == "" {
		return "", false
	}
	for i := range th.messages {
		if th.messages[i].Role == "user" && th.messages[i].MsgID == msgID {
			return th.messages[i].Content, true
		}
	}
	for i := range th.pendingAsides {
		if th.pendingAsides[i].userMsg.MsgID == msgID {
			return th.pendingAsides[i].userMsg.Content, true
		}
	}
	return "", false
}

func removeRetractedFromThread(th *botThread, msgID string) []agent.Attachment {
	for i := range th.messages {
		if th.messages[i].Role == "user" && th.messages[i].MsgID == msgID {
			files := append([]agent.Attachment(nil), th.messages[i].Attachments...)
			th.messages = th.messages[:i]
			th.pendingAsides = nil
			return files
		}
	}
	for i := range th.pendingAsides {
		if th.pendingAsides[i].userMsg.MsgID == msgID {
			files := append([]agent.Attachment(nil), th.pendingAsides[i].userMsg.Attachments...)
			th.pendingAsides = th.pendingAsides[:i]
			return files
		}
	}
	return nil
}

// retractBotMessage stops any active run if needed, truncates the journal from
// msgID (falling back cleanly if the optimistic message was not yet persisted),
// and restores the message text/quotes/attachments into the composer draft.
func (a *App) retractBotMessage(th *botThread, msgID string) {
	if th == nil || th.deleting || th.retracting || msgID == "" {
		return
	}
	path, err := a.resolveSessionPath(th.tabID)
	if err != nil {
		a.Notify("撤回失败：" + localizeBackendError(err))
		return
	}
	th.retracting = true
	if th.running && !th.stopping {
		a.stopBotRun(th.tabID)
	}
	waitDone := th.turnDone
	svc, tabID := a.deps.Tangma, th.tabID
	go func() {
		if waitDone != nil {
			<-waitDone
		}
		var text string
		var err error
		if svc != nil && svc.HasSession(tabID) {
			text, err = svc.TruncateFrom(tabID, path, msgID)
		} else {
			text, _, err = tangma.TruncateJournalFrom(path, msgID)
		}
		a.postBotUI(func() {
			th.retracting = false
			if a.bot.threads[tabID] != th || th.deleting {
				return
			}
			if err != nil && isUnpersistedRetractErr(err) {
				if memText, ok := findRetractableInThread(th, msgID); ok {
					text = memText
					err = nil
				}
			}
			if err != nil {
				a.Notify("撤回失败：" + localizeBackendError(err))
				return
			}
			retractedFiles := removeRetractedFromThread(th, msgID)
			if len(th.messages) == 0 {
				th.contextTokens, th.turnTokens = 0, 0
				th.inputTokens, th.cacheReadTokens, th.cacheWriteTokens = 0, 0, 0
				th.lastInputTokens, th.lastCacheReadTokens, th.lastCacheWriteTokens, th.hasLastCache = 0, 0, 0, false
				th.turnInput, th.turnCacheRead, th.turnCacheWrite = 0, 0, 0
				th.compactCount = 0
			} else {
				th.contextTokens = estimateBotMessages(th.messages, th.contextWindow)
			}
			a.refreshBaoziLastMessageForTab(tabID)
			if len(retractedFiles) > 0 {
				var paths []string
				for _, f := range retractedFiles {
					if strings.TrimSpace(f.Path) != "" {
						if _, statErr := os.Stat(f.Path); statErr == nil {
							paths = append(paths, f.Path)
						}
					}
				}
				if len(paths) > 0 {
					th.attachments.AddPaths(paths...)
				}
				if strings.TrimSpace(text) == agent.ImagePlaceholder {
					text = ""
				}
			}
			quotes, body := cds.ParseUserMessageQuotes(text)
			if len(quotes) > 0 {
				th.quotes = append(quotes, th.quotes...)
				text = body
			}
			if text != "" {
				if th.draft != "" {
					th.draft = text + "\n" + th.draft
				} else {
					th.draft = text
				}
			}
			a.Notify("已撤回，可修改后重新发送")
		})
	}()
}

// A stop may arrive before Register or before Send acquires the session lock.
// Arm cancellation after registration; Stop also prevents a not-yet-started Send.
func sendNativeTurn(ctx context.Context, svc *tangma.Service, tabID string, input agent.Message, deps tangma.Deps) error {
	stopped := make(chan struct{})
	disarm := context.AfterFunc(ctx, func() {
		svc.Stop(tabID, "user")
		close(stopped)
	})
	err := ctx.Err()
	if err == nil {
		err = svc.SendMessage(tabID, input, deps)
	}
	if !disarm() {
		<-stopped
		_ = svc.Close(tabID)
	}
	return err
}

func (a *App) stopBotRun(tabID string) {
	th := a.bot.threads[tabID]
	if th == nil || !th.running || th.stopping {
		return
	}
	th.stopping = true
	if th.stopTurn != nil {
		th.stopTurn()
		return
	}
	svc := a.deps.Tangma
	if svc == nil {
		th.stopping = false
		a.finishBotRun(th, string(events.StopReasonAborted))
		return
	}
	done := make(chan struct{})
	th.turnDone = done
	go func() {
		defer close(done)
		_ = stopAndCloseBotSession(svc, tabID, "user")
		a.postBotUI(func() {
			if !th.deleting {
				th.stopping, th.turnDone = false, nil
				a.finishBotRun(th, string(events.StopReasonAborted))
			}
		})
	}()
}

func removePendingAsideByID(th *botThread, msgID string) {
	_, _ = takePendingAsideByID(th, msgID)
}

func takePendingAsideByID(th *botThread, msgID string) (botPendingAside, bool) {
	if th == nil || msgID == "" {
		return botPendingAside{}, false
	}
	for i := range th.pendingAsides {
		if th.pendingAsides[i].userMsg.MsgID == msgID {
			item := th.pendingAsides[i]
			th.pendingAsides = append(th.pendingAsides[:i], th.pendingAsides[i+1:]...)
			return item, true
		}
	}
	return botPendingAside{}, false
}

func hasRunningPendingAside(th *botThread) bool {
	if th == nil {
		return false
	}
	for i := range th.pendingAsides {
		if !th.pendingAsides[i].done {
			return true
		}
	}
	return false
}

func hasMessageWithID(messages []botMessage, role, msgID string) bool {
	if msgID == "" {
		return false
	}
	for i := range messages {
		if messages[i].Role == role && messages[i].MsgID == msgID {
			return true
		}
	}
	return false
}

func isExplicitBTWPrompt(text string) bool {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/btw") {
		return false
	}
	after := trimmed[len("/btw"):]
	if after == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(after)
	if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
		return false
	}
	return strings.TrimSpace(after) != ""
}

func findPendingAsideForEvent(th *botThread, replyToMsgID string) *botPendingAside {
	if th == nil || len(th.pendingAsides) == 0 {
		return nil
	}
	if replyToMsgID != "" {
		for i := range th.pendingAsides {
			if th.pendingAsides[i].userMsg.MsgID == replyToMsgID {
				return &th.pendingAsides[i]
			}
		}
		return nil
	}
	for i := len(th.pendingAsides) - 1; i >= 0; i-- {
		if !th.pendingAsides[i].done {
			return &th.pendingAsides[i]
		}
	}
	return &th.pendingAsides[len(th.pendingAsides)-1]
}

func appendSlashSkillInstruction(input *agent.Message, modelInstruction string) {
	if input == nil || strings.TrimSpace(modelInstruction) == "" {
		return
	}
	if strings.TrimSpace(input.AttachmentText) != "" {
		input.AttachmentText = modelInstruction + "\n\n" + input.AttachmentText
	} else {
		input.AttachmentText = modelInstruction
	}
}

func botSteerModeBadge(mode events.SteerMode) (string, cds.Tone) {
	switch mode {
	case events.SteerInject:
		return "已注入主任务", cds.ToneBrand
	case events.SteerPivot:
		return "已切换主任务方向", cds.ToneWarning
	case events.SteerFollowup:
		return "已转交主任务跟进", cds.ToneNeutral
	default:
		return "", cds.ToneNeutral
	}
}

func isTurnEndedSteerError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, tangma.ErrTurnNotAccepting) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "当前轮次尚未开始或已结束") ||
		strings.Contains(msg, "session not found") ||
		strings.Contains(msg, "not running")
}

func restoreBotSteerDraft(th *botThread, text string, files cds.ComposerAttachments) {
	if th == nil {
		return
	}
	if text != "" {
		if th.draft == "" {
			th.draft = text
		} else {
			th.draft = text + "\n" + th.draft
		}
	}
	if len(files.Files) > 0 {
		th.attachments.Files = append(files.Files, th.attachments.Files...)
	}
}

func (a *App) fallbackSteerToSend(tabID, msgID, text string, files cds.ComposerAttachments) {
	th := a.bot.threads[tabID]
	if th == nil || th.deleting {
		return
	}
	if th.turnDone == nil && !a.isThreadRunning(tabID) {
		if !a.sendBotInputWithOptions(tabID, text, &files, msgID, true) {
			restoreBotSteerDraft(th, text, files)
		}
		return
	}
	if th.turnDone == nil {
		th.deferredSteers = append(th.deferredSteers, botDeferredSteer{msgID: msgID, text: text, files: files})
		return
	}
	done := th.turnDone
	go func() {
		<-done
		a.postBotUI(func() {
			cur := a.bot.threads[tabID]
			if cur == nil || cur.deleting {
				return
			}
			if !a.sendBotInputWithOptions(tabID, text, &files, msgID, true) {
				restoreBotSteerDraft(cur, text, files)
			}
		})
	}()
}

func (a *App) steerBotRun(tabID, text string, attachments *cds.ComposerAttachments) bool {
	text = strings.TrimSpace(text)
	th, svc := a.bot.threads[tabID], a.deps.Tangma
	if th == nil {
		return false
	}
	if attachments == nil {
		attachments = &cds.ComposerAttachments{}
	}
	if text == "" && len(attachments.Files) == 0 {
		return false
	}
	if !th.running || th.stopping || th.deleting || svc == nil {
		a.Notify("补充提示失败：会话不可用")
		return false
	}
	displayText := text
	modelInstruction := ""
	supportsImages := true
	if bz, ok := a.baoziEntryForTab(tabID); ok {
		displayText, modelInstruction, _ = a.splitSlashSkillForSend(bz, text)
		providerID, model := a.botRunModel(bz.Spec)
		if model == "" {
			model = configuredModel(a.bot.providers, providerID, model).ID
		}
		if providerID != "" {
			supportsImages = configuredModelSupportsImages(a.bot.providers, providerID, model)
		}
	}
	input, err := attachments.MessageWithVision(displayText, supportsImages, a.hasConfiguredVisionModel())
	if err != nil {
		attachments.Error = err.Error()
		return false
	}
	appendSlashSkillInstruction(&input, modelInstruction)
	savedFiles := *attachments
	*attachments = cds.ComposerAttachments{}
	th.draft = ""

	msgID := rand.Text()
	input.MsgID = msgID
	pending := botPendingAside{
		userMsg: botMessage{Role: "user", Content: input.Content, Attachments: input.Attachments, MsgID: msgID, Lane: events.LaneReflex},
		rawText: text,
		files:   savedFiles,
		done:    true,
	}
	if svc.SupportsAside(tabID) {
		if isExplicitBTWPrompt(input.Content) {
			pending.done = false
		}
		emit := func(_ string, ev events.Event) {
			if a.deps.Events != nil {
				a.deps.Events.Emit(ev)
				return
			}
			a.onEvent(ev)
		}
		th.pendingAsides = append(th.pendingAsides, pending)
		if err := svc.DispatchAsideMessage(tabID, input, emit); err != nil {
			removePendingAsideByID(th, msgID)
			if isTurnEndedSteerError(err) {
				a.fallbackSteerToSend(tabID, msgID, text, savedFiles)
				return true
			}
			restoreBotSteerDraft(th, text, savedFiles)
			a.Notify("补充提示失败：" + localizeBackendError(err))
			return false
		}
		th.pinToBottom = true
		th.list.ScrollToEnd()
		return true
	}
	th.pendingAsides = append(th.pendingAsides, pending)
	th.pinToBottom = true
	th.list.ScrollToEnd()
	go func() {
		if err := svc.SteerMessage(tabID, events.SteerInject, input); err != nil {
			a.postBotUI(func() {
				if th.deleting || a.bot.threads[tabID] != th {
					return
				}
				removePendingAsideByID(th, msgID)
				if isTurnEndedSteerError(err) {
					a.fallbackSteerToSend(tabID, msgID, text, savedFiles)
					return
				}
				restoreBotSteerDraft(th, text, savedFiles)
				a.Notify("补充提示失败：" + localizeBackendError(err))
			})
		}
	}()
	return true
}

func startBotSession(svc *tangma.Service, tabID, providerID, model string, restart bool) error {
	pid, current, exists := svc.SessionModel(tabID)
	if restart || (exists && providerID != "" && (pid != providerID || (model != "" && model != current))) {
		if err := stopAndCloseBotSession(svc, tabID, "configuration_changed"); err != nil {
			return err
		}
	}
	if svc.HasSession(tabID) {
		return nil
	}
	started, err := svc.Start(tabID, "", providerID, model)
	if err != nil {
		return err
	}
	return svc.Register(tabID, started)
}

func stopAndCloseBotSession(svc *tangma.Service, tabID, source string) error {
	if svc == nil || !svc.HasSession(tabID) {
		return nil
	}
	if done := svc.Stop(tabID, source); done != nil {
		<-done
	}
	return svc.Close(tabID)
}

func (a *App) invalidateBotSessions(slug string) {
	svc := a.deps.Tangma
	if svc == nil {
		return
	}
	prefix := "baozi:" + slug + ":"
	for tabID, th := range a.bot.threads {
		if strings.HasPrefix(tabID, prefix) {
			th.restartSession = true
		}
	}
	for _, tabID := range svc.Tabs() {
		if strings.HasPrefix(tabID, prefix) {
			a.ensureThread(tabID).restartSession = true
		}
	}
}

func (a *App) botRunModel(spec tangma.BaoziSpec) (providerID, model string) {
	if a.deps.Providers != nil {
		p, m, _ := provider.ResolveModel(a.bot.providers, a.settings.defaultModel, spec.ProviderID, spec.Model)
		return p, m
	}
	providerID, model = strings.TrimSpace(spec.ProviderID), strings.TrimSpace(spec.Model)
	if providerID == "" && a.deps.Tangma != nil {
		if restore := a.deps.Tangma.Deps.Start.RestoreProvider; restore != nil {
			providerID = strings.TrimSpace(restore())
		}
	}
	if providerID == "" {
		return a.resolveFallbackProvider(model)
	}
	return providerID, model
}

func (a *App) resolveTurnDeps(tabID string, svc *tangma.Service) tangma.Deps {
	turnDeps := svc.Deps
	if a.deps.TangmaTurnDeps != nil {
		td := a.deps.TangmaTurnDeps(tabID)
		if td.Emit == nil {
			td.Emit = svc.Deps.Emit
		}
		if td.StateDir == "" {
			td.StateDir = svc.Deps.StateDir
		}
		if td.Memory == nil {
			td.Memory = svc.Deps.Memory
		}
		if td.Index == nil {
			td.Index = svc.Deps.Index
		}
		turnDeps = td
	}
	return turnDeps
}

func (a *App) refreshProviders() {
	if a.deps.Providers == nil {
		a.bot.providersLoaded = false
		a.bot.providers = nil
		return
	}
	if list, err := a.deps.Providers.List(); err == nil {
		a.bot.providersLoaded = true
		a.bot.providers = list
	}
}

func (a *App) resolveFallbackProvider(currentModel string) (string, string) {
	a.refreshProviders()
	for _, p := range a.bot.providers {
		if p.Enabled && p.Configured {
			m := currentModel
			if m == "" {
				m = p.Model
			}
			return p.ID, m
		}
	}
	return "", currentModel
}

func (a *App) isProviderUnconfigured(spec tangma.BaoziSpec) bool {
	if strings.TrimSpace(spec.ProviderID) != "" {
		return false
	}
	if a.deps.Providers == nil {
		return false
	}
	if !a.bot.providersLoaded {
		a.refreshProviders()
	}
	for _, p := range a.bot.providers {
		if p.Enabled && p.Configured {
			return false
		}
	}
	if a.deps.Tangma != nil && a.deps.Tangma.Deps.Start.RestoreProvider != nil {
		if strings.TrimSpace(a.deps.Tangma.Deps.Start.RestoreProvider()) != "" {
			return false
		}
	}
	return true
}

func (a *App) resolveBotRunPhase(th *botThread) (cds.RunPhase, string) {
	if th == nil || !th.running {
		return cds.RunPhaseIdle, ""
	}
	if th.stopping || th.deleting {
		return cds.RunPhaseStopping, ""
	}
	if hasPendingApprovals(th) {
		return cds.RunPhasePending, ""
	}

	var toolName, livePhase string
	for i := len(th.streamTools) - 1; i >= 0; i-- {
		st := th.streamTools[i].Status
		if st == events.ToolStatusRunning || st == events.ToolStatusPending {
			toolName = strings.TrimSpace(th.streamTools[i].Title)
			if toolName == "" {
				toolName = strings.TrimSpace(th.streamTools[i].Name)
			}
			break
		}
	}
	if a.deps.Tangma != nil && a.deps.Tangma.HasSession(th.tabID) {
		if live, err := a.deps.Tangma.LiveContext(th.tabID); err == nil {
			if toolName == "" {
				toolName = strings.TrimSpace(live.ToolName)
			}
			livePhase = live.Phase
		}
	}
	if toolName != "" {
		return cds.RunPhaseTool, toolName
	}
	if th.reasoningStreaming {
		return cds.RunPhaseThinking, ""
	}
	if cds.TrimMarkdown(th.streamText) != "" {
		return cds.RunPhaseResponding, ""
	}
	if th.reflexActive && !th.deepActive {
		return cds.RunPhaseReflex, ""
	}
	if livePhase == "pivoting" {
		return cds.RunPhaseReflex, ""
	}
	if livePhase == "starting" {
		return cds.RunPhaseStarting, ""
	}
	return cds.RunPhaseWorking, ""
}

// --- Event Bus Handler ---

// onBotEvent handles runtime events marshaled onto the UI thread by App.onEvent.
// Mutates botState directly without re-scheduling win.Update.
func (a *App) onBotEvent(ev events.Event) bool {
	if a.onBotGroupEvent(ev) {
		return true
	}
	if ev.Type == events.EventMemoryChanged {
		slug := a.bot.activeBaozi
		if slug != "" && !a.bot.deletingBaozis[slug] && (ev.BaoziID == "" || ev.BaoziID == slug) {
			a.bot.memDirty = true
			if a.bot.drawer == botDrawerSoulMemory {
				a.loadMemoryOverview(slug)
			}
		}
		return true
	}

	if strings.TrimSpace(ev.SessionID) == "" {
		return false
	}
	th := a.bot.threads[ev.SessionID]
	if th == nil {
		slug, _, ok := parseBaoziTabID(ev.SessionID)
		if !ok || a.bot.deletingBaozis[slug] {
			return false
		}
		if len(a.bot.chatsBySlug[slug]) == 0 {
			for _, bz := range a.bot.baozis {
				if bz.Spec.Slug == slug {
					a.reloadChatsForBaozi(slug)
					break
				}
			}
		}
		found := false
		for _, ch := range a.bot.chatsBySlug[slug] {
			if ch.TabID == ev.SessionID {
				found = true
				break
			}
		}
		if !found {
			return false
		}
		th = a.ensureThread(ev.SessionID)
	}
	isAsideRun := ev.Lane == events.LaneReflex && strings.HasPrefix(ev.RunID, "aside-")
	if th.deleting || (!isAsideRun && ev.RunID != "" && th.activeRunID != "" && ev.RunID != th.activeRunID && th.running) {
		return true
	}

	switch p := ev.Payload.(type) {
	case events.RunStarted:
		if isAsideRun {
			th.reflexActive = true
			if aside := findPendingAsideForEvent(th, ev.ReplyToMsgID); aside != nil {
				aside.done = false
			}
			return true
		}
		if !th.running {
			a.commitStreamBuffer(th, "")
			th.plan, th.turnInput, th.turnCacheRead, th.turnCacheWrite = nil, 0, 0, 0
		}
		th.running = true
		th.lastError = ""
		th.lastErrAction = ""
		th.activeRunID = ev.RunID
		if ev.Lane == events.LaneReflex {
			th.reflexActive = true
		} else {
			th.deepActive = true
		}
		if p.Model != "" {
			th.activeModel = p.Model
			th.streamModel = p.Model
		}
		th.streamLane = ev.Lane
		th.pinToBottom = true
		th.list.ScrollToEnd()
		return true

	case events.ReasoningDelta:
		if isAsideRun {
			return true
		}
		a.beginBotDelta(th, p.MessageID)
		th.running = true
		if ev.Lane == events.LaneReflex {
			th.reflexActive = true
		} else {
			th.deepActive = true
		}
		th.streamReasoning += p.Text
		th.reasoningStreaming = true
		if p.MessageID != "" {
			th.streamMsgID = p.MessageID
		}
		return true

	case events.TextDelta:
		if isAsideRun {
			th.reflexActive = true
			if aside := findPendingAsideForEvent(th, ev.ReplyToMsgID); aside != nil {
				aside.reply += p.Text
				if p.MessageID != "" {
					aside.replyID = p.MessageID
				}
			}
			return true
		}
		a.beginBotDelta(th, p.MessageID)
		th.running = true
		if ev.Lane == events.LaneReflex {
			th.reflexActive = true
		} else {
			th.deepActive = true
		}
		th.reasoningStreaming = false
		th.streamText += p.Text
		if p.MessageID != "" {
			th.streamMsgID = p.MessageID
		}
		return true

	case events.ToolStarted:
		th.running = true
		th.reasoningStreaming = false
		upsertToolCall(&th.streamTools, botToolCall{
			ID:     p.ToolCallID,
			Name:   p.ToolName,
			Title:  p.Title,
			Status: p.Status,
			Args:   compactRawJSON(p.Arguments),
			Output: truncateToolOutput(p.Output),
		})
		return true

	case events.ToolOutput:
		idx := findToolIndex(th.streamTools, p.ToolCallID)
		if idx < 0 {
			name := p.ToolName
			if name == "" {
				name = "工具"
			}
			th.streamTools = append(th.streamTools, botToolCall{
				ID:     p.ToolCallID,
				Name:   name,
				Status: events.ToolStatusRunning,
				Output: truncateToolOutput(p.Chunk),
			})
		} else {
			th.streamTools[idx].Status = events.ToolStatusRunning
			th.streamTools[idx].Output = truncateToolOutput(th.streamTools[idx].Output + p.Chunk)
		}
		return true

	case events.ToolFinished:
		idx := findToolIndex(th.streamTools, p.ToolCallID)
		if idx < 0 {
			th.streamTools = append(th.streamTools, botToolCall{
				ID:     p.ToolCallID,
				Name:   p.ToolName,
				Status: p.Status,
				Output: truncateToolOutput(p.Output),
				Error:  p.Error,
			})
		} else {
			if p.ToolName != "" {
				th.streamTools[idx].Name = p.ToolName
			}
			th.streamTools[idx].Status = p.Status
			if p.Output != "" {
				th.streamTools[idx].Output = truncateToolOutput(p.Output)
			}
			if p.Error != "" {
				th.streamTools[idx].Error = p.Error
			}
		}
		return true

	case events.ApprovalRequested:
		ap := botApprovalItem{
			ID:         p.ApprovalID,
			ToolCallID: p.ToolCallID,
			ToolName:   p.ToolName,
			Title:      p.Title,
			ArgsJSON:   formatApprovalArgs(p),
			State:      cds.ApprovalPending,
			Options:    append([]events.ApprovalOption(nil), p.Options...),
		}
		upsertApprovalItem(&th.liveApprovals, ap)
		if p.ToolCallID != "" {
			if idx := findToolIndex(th.streamTools, p.ToolCallID); idx >= 0 {
				th.streamTools[idx].Status = events.ToolStatusPending
			}
		}
		th.pinToBottom = true
		th.list.ScrollToEnd()
		if ev.SessionID != a.bot.activeTabID {
			if cur := a.bot.threads[a.bot.activeTabID]; cur == nil || (len(cur.messages) == 0 && !cur.running && cur.streamText == "" && cur.streamReasoning == "" && len(cur.streamTools) == 0 && len(cur.liveApprovals) == 0) {
				if slug, _, ok := parseBaoziTabID(ev.SessionID); ok && !a.bot.deletingBaozis[slug] {
					a.bot.activeBaozi = slug
					a.selectChat(ev.SessionID)
				}
			}
		}
		return true

	case events.ApprovalResolved:
		state := mapApprovalResolution(p.Status, p.Decision)
		updateApprovalState(th, p.ApprovalID, state)
		if p.ToolCallID != "" {
			if idx := findToolIndex(th.streamTools, p.ToolCallID); idx >= 0 {
				switch p.Status {
				case events.ApprovalApproved:
					th.streamTools[idx].Status = events.ToolStatusRunning
				case events.ApprovalCancelled:
					th.streamTools[idx].Status = events.ToolStatusCancelled
				default:
					th.streamTools[idx].Status = events.ToolStatusError
				}
			}
		}
		return true

	case events.ContextEstimated:
		th.contextTokens = p.Tokens
		if p.Window > 0 {
			th.contextWindow = p.Window
		} else if th.contextWindow <= 0 {
			th.contextWindow = a.resolveThreadContextWindow(th.tabID)
		}
		return true

	case events.UsageUpdated:
		if ev.Lane == events.LaneReflex {
			return true
		}
		in := max(0, p.InputTokens)
		out := max(0, p.OutputTokens)
		cr := max(0, p.CacheReadTokens)
		cw := max(0, p.CacheWriteTokens)
		th.turnTokens = in + cr + cw + out
		in = max(0, in-p.UnreportedInput)
		th.inputTokens += max(0, in-th.turnInput)
		th.cacheReadTokens += max(0, cr-th.turnCacheRead)
		th.cacheWriteTokens += max(0, cw-th.turnCacheWrite)
		th.turnInput, th.turnCacheRead, th.turnCacheWrite = in, cr, cw
		if p.InputTokens+cr+cw > 0 {
			th.lastInputTokens = in
			th.lastCacheReadTokens = cr
			th.lastCacheWriteTokens = cw
			th.hasLastCache = in+cr+cw > 0
		}
		if p.ContextUsed != nil {
			th.contextTokens = *p.ContextUsed
		}
		if p.ContextWindow != nil && *p.ContextWindow > 0 {
			th.contextWindow = *p.ContextWindow
		} else if th.contextWindow <= 0 {
			th.contextWindow = a.resolveThreadContextWindow(th.tabID)
		}
		return true

	case events.Notice:
		if strings.HasPrefix(p.Text, "已压缩 ") {
			th.compactCount++
		}
		if text := strings.TrimSpace(p.Text); text != "" {
			th.lastNotice = text
			a.Notify(text)
		}
		return true

	case events.PlanUpdated:
		th.plan = parsePlanEntries(p.Entries)
		return true

	case events.WidgetAttached:
		if p.Widget.Kind == events.WidgetKindADETask && strings.TrimSpace(p.Widget.TaskID) != "" {
			appendUniqueWidget(&th.streamWidgets, p.Widget)
			a.ensureADECardHydrated(p.Widget.TaskID, p.Widget.SessionID)
			th.pinToBottom = true
			th.list.ScrollToEnd()
		}
		return true

	case events.RunSteered:
		if p.Text != "" || p.MessageID != "" {
			// Commit the active Deep stream BEFORE appending the steered user message
			// so chronological order is always: prior Deep output -> user message ->
			// settled Reflex aside confirmation (if any) -> next Deep turn.
			stopReason := ""
			if p.Mode == events.SteerPivot {
				stopReason = string(events.StopReasonAborted)
			}
			a.commitStreamBuffer(th, stopReason)
			var matched *botPendingAside
			for i := range th.pendingAsides {
				u := &th.pendingAsides[i].userMsg
				isMatch := false
				if p.MessageID != "" {
					isMatch = u.MsgID == p.MessageID
				} else if p.Text != "" {
					isMatch = u.Content == p.Text
				}
				if isMatch {
					cp := th.pendingAsides[i]
					if p.MessageID != "" {
						cp.userMsg.MsgID = p.MessageID
					}
					matched = &cp
					th.pendingAsides = append(th.pendingAsides[:i], th.pendingAsides[i+1:]...)
					break
				}
			}
			if matched != nil {
				if !hasMessageWithID(th.messages, "user", matched.userMsg.MsgID) {
					th.messages = append(th.messages, matched.userMsg)
				}
				if trimmed := strings.TrimSpace(matched.reply); trimmed != "" {
					if !hasMessageWithID(th.messages, "assistant", matched.replyID) {
						th.messages = append(th.messages, botMessage{
							Role:       "assistant",
							Content:    trimmed,
							MsgID:      matched.replyID,
							Model:      th.activeModel,
							StopReason: matched.stop,
							Lane:       events.LaneReflex,
							SteerMode:  p.Mode,
						})
					}
				}
			} else if !hasMessageWithID(th.messages, "user", p.MessageID) {
				th.messages = append(th.messages, botMessage{Role: "user", Content: p.Text, MsgID: p.MessageID, Lane: events.LaneReflex})
			}
			th.reflexActive = hasRunningPendingAside(th)
			th.deepActive = true
			th.streamLane = events.LaneDeep
			th.pinToBottom = true
			th.list.ScrollToEnd()
		}
		return true
	case events.RunFinished:
		if isAsideRun {
			if p.Status == events.RunStatusCancelled && p.ErrorCode == events.ErrorCodeCancelled && p.Termination == "turn_ended" && ev.ReplyToMsgID != "" {
				if removed, ok := takePendingAsideByID(th, ev.ReplyToMsgID); ok {
					th.reflexActive = hasRunningPendingAside(th)
					text := removed.rawText
					if text == "" {
						text = removed.userMsg.Content
					}
					a.fallbackSteerToSend(th.tabID, removed.userMsg.MsgID, text, removed.files)
					return true
				}
			}
			if p.Status == events.RunStatusFailed {
				a.Notify("旁路回复失败：" + localizeBackendError(errors.New(p.Error)))
			}
			if aside := findPendingAsideForEvent(th, ev.ReplyToMsgID); aside != nil {
				aside.done = true
				aside.stop = string(p.StopReason)
			}
			th.reflexActive = hasRunningPendingAside(th)
			return true
		}
		stopReason := string(p.StopReason)
		if p.Status == events.RunStatusCancelled && stopReason == "" {
			stopReason = string(events.StopReasonAborted)
		}
		if p.Status == events.RunStatusFailed && stopReason == "" {
			stopReason = string(events.StopReasonError)
		}
		a.finishBotRun(th, stopReason)

		switch p.Status {
		case events.RunStatusFailed:
			if strings.TrimSpace(p.Error) != "" {
				th.lastError, th.lastErrAction = localizeStartOrSendError(errors.New(p.Error))
				summary, _ := cds.SummarizeError(th.lastError)
				a.Notify("执行失败：" + summary)
			}
		case events.RunStatusCancelled:
			a.Notify("已停止生成")
		}
		a.refreshBotDiffStatus()
		return true
	}

	// All other event types are intentionally ignored.
	return false
}

func (a *App) beginBotDelta(th *botThread, messageID string) {
	if len(th.streamTools) > 0 || (messageID != "" && th.streamMsgID != "" && messageID != th.streamMsgID) {
		// A new provider message follows the tool results; keep its journal ID separate.
		a.commitStreamBuffer(th, "")
	}
}

func (a *App) finishBotRun(th *botThread, stopReason string) {
	th.running, th.deepActive, th.reflexActive = false, false, false
	th.reasoningStreaming = false
	for i := range th.liveApprovals {
		if th.liveApprovals[i].State == cds.ApprovalPending {
			th.liveApprovals[i].State = cds.ApprovalDenied
		}
	}
	for i := range th.streamTools {
		switch th.streamTools[i].Status {
		case events.ToolStatusPending, events.ToolStatusRunning:
			if stopReason == string(events.StopReasonAborted) {
				th.streamTools[i].Status = events.ToolStatusCancelled
			} else {
				th.streamTools[i].Status = events.ToolStatusError
			}
		}
	}
	a.commitStreamBuffer(th, stopReason)
	for _, aside := range th.pendingAsides {
		if !hasMessageWithID(th.messages, "user", aside.userMsg.MsgID) {
			th.messages = append(th.messages, aside.userMsg)
		}
		if trimmed := strings.TrimSpace(aside.reply); trimmed != "" {
			if !hasMessageWithID(th.messages, "assistant", aside.replyID) {
				th.messages = append(th.messages, botMessage{
					Role:       "assistant",
					Content:    trimmed,
					MsgID:      aside.replyID,
					Model:      th.activeModel,
					StopReason: aside.stop,
					Lane:       events.LaneReflex,
				})
			}
		}
	}
	th.pendingAsides = nil
	a.refreshBaoziLastMessageForTab(th.tabID)
	th.thinkingOpen = false
	if len(th.processOpen) > 0 {
		rows := buildBotRenderRows(th.messages)
		start := 0
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].kind == botRowUser {
				start = i + 1
				break
			}
		}
		for i := start; i < len(rows); i++ {
			if rows[i].kind == botRowAssistantTurn {
				delete(th.processOpen, rows[i].key)
			}
		}
	}
	if len(th.deferredSteers) > 0 && !th.deleting {
		next := th.deferredSteers[0]
		th.deferredSteers = th.deferredSteers[1:]
		a.fallbackSteerToSend(th.tabID, next.msgID, next.text, next.files)
	}
}

func (a *App) commitStreamBuffer(th *botThread, stopReason string) {
	if th.streamText == "" && th.streamReasoning == "" && len(th.streamTools) == 0 && len(th.liveApprovals) == 0 && len(th.streamWidgets) == 0 {
		return
	}
	msg := th.streamMessage()
	msg.StopReason = stopReason
	th.messages = append(th.messages, msg)
	a.refreshBaoziLastMessageForTab(th.tabID)
	th.streamText = ""
	th.streamReasoning = ""
	th.thinkingOpen = false
	th.streamTools = nil
	th.liveApprovals = nil
	th.streamWidgets = nil
	th.streamMsgID = ""
}

func (th *botThread) streamMessage() botMessage {
	return botMessage{
		Role:         "assistant",
		Content:      th.streamText,
		Reasoning:    th.streamReasoning,
		ThinkingOpen: th.thinkingOpen,
		Tools:        th.streamTools,
		Approvals:    th.liveApprovals,
		Widgets:      append([]events.WidgetRef(nil), th.streamWidgets...),
		Model:        th.streamModel,
		MsgID:        th.streamMsgID,
		Lane:         th.streamLane,
	}
}

func syncBotJournalIDs(messages []botMessage, runID string, persisted []agent.Message) {
	if runID == "" {
		return
	}
	for i := range messages {
		for j, m := range persisted {
			if m.RunID == runID && m.Role == messages[i].Role && m.MsgID != "" &&
				(messages[i].MsgID == m.MsgID || (messages[i].MsgID == "" && messages[i].Content == m.Content && len(messages[i].Tools) == len(m.ToolCalls))) {
				messages[i].MsgID = m.MsgID
				persisted = persisted[j+1:]
				break
			}
		}
	}
}

// --- Approval Resolution ---

func (a *App) resolveBotApproval(tabID, approvalID, decision string) {
	if approvalID == "" {
		return
	}
	targetState := cds.ApprovalApproved
	wireDecision := decision
	switch decision {
	case cds.DecisionAllowAlways:
		targetState = cds.ApprovalAlways
		// approval.Service accepts "always_allow" in both RequestPermission and RequestContext.
		wireDecision = "always_allow"
	case cds.DecisionDeny:
		targetState = cds.ApprovalDenied
		wireDecision = "deny"
	default:
		targetState = cds.ApprovalApproved
		wireDecision = "allow_once"
	}

	th := a.bot.threads[tabID]
	if th == nil || th.deleting {
		return
	}
	if a.deps.Approval == nil {
		a.Notify("审批服务不可用，无法提交决定")
		return
	}
	if err := a.deps.Approval.Resolve(approvalID, wireDecision); err != nil {
		a.Notify("审批提交失败：" + localizeBackendError(err))
		return
	}
	updateApprovalState(th, approvalID, targetState)
}

// --- Pure Helpers & Atomic File I/O ---

func serializeBaoziPersona(spec tangma.BaoziSpec) (string, error) {
	return tangma.FormatBaoziPersona(spec)
}

func writeFileAtomic0600(path string, data []byte) error {
	// BaoziSpec only models the fields used by the app. Retain any other
	// frontmatter blocks already present in the file when rewriting it.
	original, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && strings.HasPrefix(string(data), "---\n") {
		raw := strings.ReplaceAll(strings.TrimPrefix(string(original), "\ufeff"), "\r\n", "\n")
		if strings.HasPrefix(raw, "---\n") {
			var extra strings.Builder
			keep := false
			for _, line := range strings.Split(raw[len("---\n"):], "\n") {
				if line == "---" {
					break
				}
				if line != "" && line[0] != ' ' && line[0] != '\t' && !strings.HasPrefix(line, "#") {
					key, _, ok := strings.Cut(line, ":")
					if ok {
						switch strings.TrimSpace(key) {
						case "name", "avatar_shape", "avatar_color", "avatar_glyph", "provider_id", "model", "reasoning_effort", "permission_mode", "workspace_roots",
							"cap_computer_control", "cap_web_access", "cap_shell_exec", "cap_local_open",
							"disabled_skills":
							keep = false
						default:
							keep = true
						}
					}
				}
				if keep {
					extra.WriteString(line)
					extra.WriteByte('\n')
				}
			}
			if extra.Len() > 0 {
				data = []byte("---\n" + extra.String() + string(data[len("---\n"):]))
			}
		}
	}
	return writeBotFileAtomic(path, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

func writeBotFileAtomic(path string, write func(io.Writer) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tangbao-*.tmp")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	defer os.Remove(tmpName)
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if err := write(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return nil
}

func parseBaoziTabID(tabID string) (slug, chat string, ok bool) {
	if !strings.HasPrefix(tabID, "baozi:") {
		return "", "", false
	}
	parts := strings.Split(tabID, ":")
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func defaultSideChatTitle(tabID string) string {
	_, chat, ok := parseBaoziTabID(tabID)
	if !ok {
		return "侧边会话"
	}
	suffix := strings.TrimPrefix(chat, "side-")
	if len(suffix) > 6 {
		suffix = suffix[:6]
	}
	if suffix == "" {
		return "侧边会话"
	}
	return "侧边会话 · " + suffix
}

func convertAgentMessages(msgs []agent.Message) []botMessage {
	out := make([]botMessage, 0, len(msgs))
	for _, m := range msgs {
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
			}
		case "system":
			// Seamless infinite context: hide context_summary and pinned_facts system markers from chat transcript.
			continue
		}
	}
	return out
}

func upsertToolCall(list *[]botToolCall, item botToolCall) {
	for i := range *list {
		if (*list)[i].ID == item.ID {
			if item.Name != "" {
				(*list)[i].Name = item.Name
			}
			if item.Title != "" {
				(*list)[i].Title = item.Title
			}
			if item.Status != "" {
				(*list)[i].Status = item.Status
			}
			if item.Args != "" {
				(*list)[i].Args = item.Args
			}
			if item.Output != "" {
				(*list)[i].Output = item.Output
			}
			return
		}
	}
	*list = append(*list, item)
}

func findToolIndex(list []botToolCall, id string) int {
	if id == "" {
		return -1
	}
	for i := range list {
		if list[i].ID == id {
			return i
		}
	}
	return -1
}

func upsertApprovalItem(list *[]botApprovalItem, item botApprovalItem) {
	for i := range *list {
		if (*list)[i].ID == item.ID {
			(*list)[i] = item
			return
		}
	}
	*list = append(*list, item)
}

func updateApprovalState(th *botThread, approvalID string, state cds.ApprovalState) {
	for i := range th.liveApprovals {
		if th.liveApprovals[i].ID == approvalID {
			th.liveApprovals[i].State = state
		}
	}
	for mi := range th.messages {
		for ai := range th.messages[mi].Approvals {
			if th.messages[mi].Approvals[ai].ID == approvalID {
				th.messages[mi].Approvals[ai].State = state
			}
		}
	}
}

func hasPendingApprovals(th *botThread) bool {
	for _, ap := range th.liveApprovals {
		if ap.State == cds.ApprovalPending {
			return true
		}
	}
	return false
}

func mapApprovalResolution(status events.ApprovalResolution, decision events.ApprovalDecision) cds.ApprovalState {
	switch status {
	case events.ApprovalApproved:
		if decision == events.ApprovalAllowAlways {
			return cds.ApprovalAlways
		}
		return cds.ApprovalApproved
	case events.ApprovalCancelled:
		return cds.ApprovalCancelled
	default:
		return cds.ApprovalDenied
	}
}

func mapToolStatusForCDS(status events.ToolStatus) string {
	switch status {
	case events.ToolStatusPending:
		return "pending"
	case events.ToolStatusRunning:
		return "running"
	case events.ToolStatusSuccess:
		return "success"
	case events.ToolStatusError, events.ToolStatusCancelled:
		return "error"
	default:
		return "running"
	}
}

func formatApprovalArgs(p events.ApprovalRequested) string {
	if len(p.ToolInput) > 0 {
		return prettyJSON(p.ToolInput)
	}
	if len(p.Arguments) > 0 {
		return prettyJSON(p.Arguments)
	}
	if strings.TrimSpace(p.Payload) != "" {
		return p.Payload
	}
	if strings.TrimSpace(p.Path) != "" {
		return "路径：" + p.Path
	}
	return ""
}

func prettyJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var out bytes.Buffer
	if err := json.Indent(&out, trimmed, "", "  "); err == nil {
		return out.String()
	}
	return string(trimmed)
}

func compactRawJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var out bytes.Buffer
	s := string(trimmed)
	if err := json.Compact(&out, trimmed); err == nil {
		s = out.String()
	}
	runes := []rune(s)
	if len(runes) > 512 {
		return string(runes[:512]) + "…"
	}
	return s
}

func truncateToolOutput(s string) string {
	if len(s) <= botToolOutputMaxBytes {
		return s
	}
	trimmed := s[len(s)-botToolOutputMaxBytes:]
	for len(trimmed) > 0 && !utf8.RuneStart(trimmed[0]) {
		trimmed = trimmed[1:]
	}
	return "…（输出已截断）\n" + trimmed
}

func firstLinePreview(s string, maxRunes int) string {
	for line := range strings.SplitSeq(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		runes := []rune(t)
		if len(runes) > maxRunes {
			return string(runes[:maxRunes]) + "…"
		}
		return t
	}
	return ""
}

func parsePlanEntries(raw json.RawMessage) []botPlanItem {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var entries []struct {
		Text    string `json:"text"`
		Content string `json:"content"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	out := make([]botPlanItem, 0, len(entries))
	for _, e := range entries {
		text := strings.TrimSpace(e.Text)
		if text == "" {
			text = strings.TrimSpace(e.Content)
		}
		if text == "" {
			continue
		}
		out = append(out, botPlanItem{
			Text:   text,
			Status: strings.TrimSpace(e.Status),
		})
	}
	return out
}

func planStatusKind(status string) cds.StatusKind {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done":
		return cds.StatusSuccess
	case "in_progress", "running":
		return cds.StatusRunning
	case "failed", "error":
		return cds.StatusError
	default:
		return cds.StatusPending
	}
}

func localizeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "user":
		return "用户"
	case "assistant":
		return "助手"
	case "tool":
		return "工具"
	case "system":
		return "系统"
	default:
		return "消息"
	}
}

func localizeStartOrSendError(err error) (string, string) {
	raw := err.Error()
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "no provider selected"),
		strings.Contains(lower, "no api key"),
		strings.Contains(lower, "no model configured"),
		strings.Contains(lower, "provider resolver unavailable"),
		strings.Contains(lower, "provider not found"):
		return "尚未配置可用的模型服务商、密钥或默认模型，请前往设置完成配置。", "settings"
	case strings.Contains(lower, "workspace_roots"),
		strings.Contains(lower, "select a workspace"),
		strings.Contains(lower, "workspace root"):
		return "当前包子尚未配置有效的工作区目录，请在右侧「权限」中添加工作区目录。", "workspace"
	default:
		return localizeBackendError(err), ""
	}
}

func localizeBackendError(err error) string {
	if err == nil {
		return ""
	}
	raw := err.Error()
	lower := strings.ToLower(raw)
	switch {
	case errors.Is(err, os.ErrPermission):
		return "没有访问权限"
	case errors.Is(err, os.ErrNotExist):
		return "文件或目录不存在"
	case strings.Contains(lower, "msg_id") && strings.Contains(lower, "not found"):
		return "找不到分支起点，消息可能已被清理"
	case strings.Contains(lower, "decision not offered"):
		return "当前审批请求不支持此操作"
	case strings.Contains(lower, "memory engine unavailable"):
		return "记忆引擎不可用"
	case strings.Contains(lower, "engine session busy"), strings.Contains(lower, "source chat is busy"):
		return "当前会话正在运行，请等待完成后重试"
	case strings.Contains(lower, "approval not pending"):
		return "该审批请求已处理或已过期"
	case strings.Contains(lower, "terminal working directory unavailable"),
		strings.Contains(lower, "terminal working directory required"):
		return "终端工作目录不可用，请检查工作区目录配置"
	case strings.Contains(lower, "no supported terminal shell found"):
		return "未检测到可用的本地终端程序"
	case strings.Contains(lower, "keyword recall requires a search index"):
		return "记忆搜索索引未启用"
	default:
		return raw
	}
}

func configuredModel(providers []provider.ProviderInfo, id, model string) provider.ProviderModel {
	for _, p := range providers {
		if p.ID != id || !p.Enabled {
			continue
		}
		if model == "" {
			model = p.Model
		}
		for _, entry := range p.Models {
			if entry.ID == model {
				return entry
			}
		}
		return provider.ProviderModel{ID: model}
	}
	return provider.ProviderModel{ID: model}
}

func configuredModelSupportsImages(providers []provider.ProviderInfo, id, model string) bool {
	entry := configuredModel(providers, id, model)
	return entry.Images != nil && *entry.Images
}
