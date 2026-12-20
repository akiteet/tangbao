package nativeui

import (
	"context"
	myterminal "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/memory"
	"tangbao/internal/provider"
	"tangbao/internal/resources"
	"tangbao/internal/tangma"
	"time"
)

const (
	botToolOutputMaxBytes   = 32 * 1024
	botDefaultContextWindow = 128000

	cmdBotNewCompanion         = "bot:new-companion"
	cmdBotNewSideChat      = "bot:new-side-chat"
	cmdBotDrawerSoulMemory = "bot:drawer-soul-memory"
	cmdBotDrawerSetting    = "bot:drawer-settings"
	cmdBotDrawerTerm       = "bot:drawer-terminal"
	cmdBotDrawerFiles      = "bot:drawer-files"
	cmdBotSelectPrefix     = "bot:select-companion:"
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
)

type botCompanionEntry struct {
	Spec        tangma.CompanionSpec
	DisplayName string
	PersonaPath string
}

type botChatEntry struct {
	TabID   string
	CompanionID string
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

type botMsgRowSig struct {
	role      string
	lane      events.Lane
	hasADE    bool
	sysIsHide bool
}

type botBaseRowsCache struct {
	valid    bool
	rev      uint64
	msgLen   int
	msgHead  *botMessage
	firstSig botMsgRowSig
	lastSig  botMsgRowSig
	rows     []botRenderRow
}

type botRenderRowsCache struct {
	valid         bool
	baseRowsHead  *botRenderRow
	baseRowsLen   int
	showProcess   bool
	showStreamRow bool
	streamLane    events.Lane
	asideCount    int
	asideHash     uint64
	rows          []botRenderRow
}

const botInlineObjectRune = '\uFFFC'

type botInlineTokenKind uint8

const (
	botInlineQuote botInlineTokenKind = iota
	botInlineSkill
)

type botInlineToken struct {
	Kind botInlineTokenKind
	Text string // full quoted passage for botInlineQuote
	Name string // skill name for botInlineSkill
	Path string // SKILL.md path for botInlineSkill
}

type botThread struct {
	tabID                                    string
	loaded                                   bool
	loading                                  bool
	loadGen                                  uint64
	messages                                 []botMessage
	messagesRev                              uint64
	baseRowsCache                            botBaseRowsCache
	renderRowsCache                          botRenderRowsCache
	draft                                    string
	inlineTokens                             []botInlineToken
	inlinePrevDraft                          string
	inlineLastCaret                          int
	inlineDeletedTokens                      []botInlineToken
	pendingCaret                             int
	hasPendingCaret                          bool
	attachments                              cds.ComposerAttachments
	running                                  bool
	turnStartedAt                            time.Time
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
	streamTextBuf                            strings.Builder
	streamTextSynced                         string
	streamReasoning                          string
	streamReasoningBuf                       strings.Builder
	streamReasoningSynced                    string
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
	userMsg     botMessage
	rawText     string
	files       cds.ComposerAttachments
	reply       string
	replyBuf    *strings.Builder
	replySynced string
	replyID     string
	stop        string
	done        bool
}

func appendStreamString(field *string, buf *strings.Builder, synced *string, delta string) {
	if delta == "" {
		return
	}
	if *field != *synced {
		buf.Reset()
		if *field != "" {
			buf.WriteString(*field)
		}
	}
	buf.WriteString(delta)
	s := buf.String()
	*field = s
	*synced = s
}

func resetStreamString(field *string, buf *strings.Builder, synced *string) {
	buf.Reset()
	*field = ""
	*synced = ""
}

func (th *botThread) appendStreamText(delta string) {
	appendStreamString(&th.streamText, &th.streamTextBuf, &th.streamTextSynced, delta)
}

func (th *botThread) appendStreamReasoning(delta string) {
	appendStreamString(&th.streamReasoning, &th.streamReasoningBuf, &th.streamReasoningSynced, delta)
}

func (th *botThread) resetStreamBuffers() {
	resetStreamString(&th.streamText, &th.streamTextBuf, &th.streamTextSynced)
	resetStreamString(&th.streamReasoning, &th.streamReasoningBuf, &th.streamReasoningSynced)
}

func (aside *botPendingAside) appendReply(delta string) {
	if delta == "" {
		return
	}
	if aside.replyBuf == nil {
		aside.replyBuf = &strings.Builder{}
	}
	appendStreamString(&aside.reply, aside.replyBuf, &aside.replySynced, delta)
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

func msgRowSig(m botMessage) botMsgRowSig {
	return botMsgRowSig{
		role:      m.Role,
		lane:      m.Lane,
		hasADE:    m.ADEAction != nil,
		sysIsHide: m.Role == "system" && (strings.TrimSpace(m.Content) == "" || m.Content == "此前对话已压缩为上下文摘要"),
	}
}

func (th *botThread) invalidateRenderRows() {
	th.messagesRev++
	th.baseRowsCache.valid = false
	th.renderRowsCache.valid = false
}

func (th *botThread) baseRenderRows() []botRenderRow {
	n := len(th.messages)
	var head *botMessage
	var firstSig, lastSig botMsgRowSig
	if n > 0 {
		head = &th.messages[0]
		firstSig = msgRowSig(th.messages[0])
		lastSig = msgRowSig(th.messages[n-1])
	}
	c := &th.baseRowsCache
	if c.valid && c.rev == th.messagesRev && c.msgLen == n && c.msgHead == head && c.firstSig == firstSig && c.lastSig == lastSig {
		return c.rows
	}
	rows := buildBotRenderRows(th.messages)
	c.valid = true
	c.rev = th.messagesRev
	c.msgLen = n
	c.msgHead = head
	c.firstSig = firstSig
	c.lastSig = lastSig
	c.rows = rows
	return rows
}

func (th *botThread) pendingAsidesHash() uint64 {
	if len(th.pendingAsides) == 0 {
		return 0
	}
	var h uint64 = 14695981039346656037
	mix := func(b byte) {
		h ^= uint64(b)
		h *= 1099511628211
	}
	for i := range th.pendingAsides {
		aside := &th.pendingAsides[i]
		for j := 0; j < len(aside.userMsg.MsgID); j++ {
			mix(aside.userMsg.MsgID[j])
		}
		mix(0xff)
		if aside.done {
			mix(1)
		} else {
			mix(0)
		}
		if strings.TrimSpace(aside.reply) != "" {
			mix(1)
		} else {
			mix(0)
		}
	}
	return h
}

func (th *botThread) renderRows() []botRenderRow {
	return th.renderRowsFor(false)
}

func (th *botThread) renderRowsFor(showProcess bool) []botRenderRow {
	base := th.baseRenderRows()
	streamActive := th.running || th.streamText != "" || th.streamReasoning != "" || len(th.streamTools)+len(th.liveApprovals)+len(th.streamWidgets) > 0
	showStreamRow := false
	if streamActive {
		// When Deep has zero visible content and an ANSWER_READONLY/STOP_ALL aside
		// reply is streaming or completed, omit the empty Deep streaming row so a
		// frozen "正在输入…" bubble is never pinned above the aside reply.
		showStreamRow = th.hasVisibleDeepStream(showProcess) || !th.hasAsideReply()
	}
	asideCount := len(th.pendingAsides)
	asideHash := th.pendingAsidesHash()

	var baseHead *botRenderRow
	if len(base) > 0 {
		baseHead = &base[0]
	}
	rc := &th.renderRowsCache
	if rc.valid &&
		rc.baseRowsHead == baseHead &&
		rc.baseRowsLen == len(base) &&
		rc.showProcess == showProcess &&
		rc.showStreamRow == showStreamRow &&
		(!showStreamRow || rc.streamLane == th.streamLane) &&
		rc.asideCount == asideCount &&
		rc.asideHash == asideHash {
		return rc.rows
	}

	var rows []botRenderRow
	if !showStreamRow && asideCount == 0 {
		rows = base
	} else {
		extra := asideCount * 2
		if showStreamRow {
			extra++
		}
		rows = make([]botRenderRow, len(base), len(base)+extra)
		copy(rows, base)
		if showStreamRow {
			end := len(th.messages)
			if len(rows) > 0 && rows[len(rows)-1].kind == botRowAssistantTurn && rows[len(rows)-1].endIdx == end && th.messages[end-1].Lane == th.streamLane {
				rows[len(rows)-1].streaming = true
			} else {
				rows = append(rows, botRenderRow{kind: botRowAssistantTurn, key: "turn-" + strconv.Itoa(end), startIdx: end, endIdx: end, streaming: true})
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
	}

	rc.valid = true
	rc.baseRowsHead = baseHead
	rc.baseRowsLen = len(base)
	rc.showProcess = showProcess
	rc.showStreamRow = showStreamRow
	rc.streamLane = th.streamLane
	rc.asideCount = asideCount
	rc.asideHash = asideHash
	rc.rows = rows
	return rows
}

type botTopicFile struct {
	CompanionSlug string
	CompanionName string
	Path      string
	Name      string
	Content   string
	Expanded  bool
}

type botMemoryDoc struct {
	CompanionSlug   string
	DisplayName string
	Path        string
	Content     string
}

// botState holds state owned exclusively by the Tangbao chat view.
// Never stores ui.Element or *ui.Context across frames.
type botState struct {
	ade                         botADEState
	companionList                   ui.ListState
	companionOrder                  []string
	createAvatar, personaAvatar tangma.CompanionAvatar
	initialized                 bool

	pendingMu sync.Mutex
	pendingUI []func()

	companions            []botCompanionEntry
	activeCompanion       string
	deletingCompanions    map[string]bool
	pendingCompanions     map[string]int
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

	// Model switcher popover state (topbar + drawer, mutually exclusive).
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

	// Remote markdown image click-to-load approvals (session-scoped).
	approvedImagesMu     sync.RWMutex
	approvedRemoteImages map[string]bool

	// Memory drawer state.
	memCompanion         string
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
	memStats         memory.CompanionStats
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
	personaCompanion     string
	personaName      string
	personaText      string
	personaErr       string

	// Memory document preview/edit modal state.
	docOpen     bool
	docLoading  bool
	docSaving   bool
	docGen      uint64
	docTitle    string
	docPath     string
	docContent  string
	docErr      string
	docEditable bool

	memPruning        bool
	memDeletingTopics map[string]bool
	personaSaving     bool
	personaSaveGen    uint64
	permSaving        bool
	permSaveGen       uint64

	// Permissions & settings drawer state.
	permCompanion               string
	permNewRoot             string
	permManualRootOpen      bool
	permErr                 string
	drawerPluginsCompanion      string
	drawerPluginsDirty      bool
	drawerPluginSearch      string
	drawerSkills            []resources.CodeSkill
	skillsCompanion         string
	skillsDirty             bool
	skillsLoading           bool
	skillsLoadingSlug       string
	skillsGen               uint64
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

	deleteCompanionOpen bool
	deleteCompanionSlug string
	deleteCompanionName string

	renameChatOpen  bool
	renameChatTabID string
	renameChatTitle string
	renameChatErr   string

	deleteChatOpen  bool
	deleteChatTabID string
	deleteChatTitle string
	deleteChatMain  bool
}
