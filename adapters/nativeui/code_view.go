package nativeui

import (
	"context"
	"errors"
	"fmt"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/acphost"
	"tangbao/internal/codedb"
	"tangbao/internal/codediff"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"time"
)

const (
	codeDefaultSplitPct         = float32(52)
	codeDefaultDockSplitPct     = float32(50)
	codeDefaultSidebarSplitPct  = float32(50)
	codeMinSidebarSplitPct      = float32(25)
	codeMaxSidebarSplitPct      = float32(75)
	codeDiffNarrowThresholdDIP  = float32(720)
	codeMinMainWidthDIP         = float32(360)
	codeMinDockWidthDIP         = float32(260)
	maxCodeToolOutputBytes      = 512 * 1024 // 512 KiB cap on toolOutput
	codeToolOutputTruncatedNote = "\n...[输出已截断，超过 512 KiB 上限]"
)

type codeTermState uint8

const (
	codeTermIdle codeTermState = iota
	codeTermLoading
	codeTermReady
	codeTermFailed
)

type codeChatItemKind uint8

const (
	codeItemUser codeChatItemKind = iota
	codeItemAssistant
	codeItemTool
	codeItemApproval
	codeItemNotice
)

type codeTask struct {
	paneRoot        *workspacePaneNode
	closePaneID     string
	mergePaneID     string
	activePaneID    string
	zoomedPaneID    string
	paneSeq         uint64
	splitLoaded     bool
	ID              string               `json:"id"`
	ProjectID       string               `json:"projectId,omitempty"`
	WorkspaceID     string               `json:"workspaceId,omitempty"`
	Title           string               `json:"title"`
	Goal            string               `json:"goal,omitempty"`
	ProjectPath     string               `json:"projectPath"`
	WorkspaceCwd    string               `json:"workspaceCwd,omitempty"`
	WorkspaceKind   codedb.WorkspaceKind `json:"workspaceKind,omitempty"`
	GitBranch       string               `json:"gitBranch,omitempty"`
	BaseCommit      string               `json:"baseCommit,omitempty"`
	EngineID        string               `json:"engineId"`
	ProviderID      string               `json:"providerId,omitempty"`
	Model           string               `json:"model,omitempty"`
	Status          string               `json:"status,omitempty"`
	Archived        bool                 `json:"archived,omitempty"`
	CreatedAt       int64                `json:"createdAt"`
	TabID           string               `json:"tabId"`
	ActiveSessionID string               `json:"activeSessionId,omitempty"`
	ActiveTermTabID string               `json:"-"`
	Sessions        []codedb.TaskSession `json:"sessions,omitempty"`
}

type codeWorkspaceTermTab struct {
	handle         ui.Handle
	loadingFocus   bool
	pendingLine    string
	pendingInput   []byte
	focusOnReady   bool
	launchOpts     acphost.CLILaunchOptions
	lastCLICommand string
	shellFallback  bool
	canResume      bool
	hasUserDraft   bool
	Kind           codedb.TabKind
	ID             string
	Title          string
	liveTitle      string
	Dir            string
	EngineID       string
	Command        []string
	state          codeTermState
	exited         bool
	exitCode       int
	term           *terminal.Terminal
	termTheme      terminalThemeStamp
	errMsg         string
	gen            atomic.Uint64
	pending        atomic.Pointer[terminal.Terminal]
}

func (t codeTask) effectiveCwd() string {
	if strings.TrimSpace(t.WorkspaceCwd) != "" {
		return t.WorkspaceCwd
	}
	return t.ProjectPath
}

func (t codeTask) activeSession() (codedb.TaskSession, bool) {
	if t.ActiveSessionID != "" {
		for _, s := range t.Sessions {
			if s.ID == t.ActiveSessionID {
				return s, true
			}
		}
	}
	if t.TabID != "" {
		for _, s := range t.Sessions {
			if s.ID == t.TabID {
				return s, true
			}
		}
	}
	if len(t.Sessions) > 0 {
		return t.Sessions[0], true
	}
	return codedb.TaskSession{}, false
}

type codeApproval struct {
	ID         string
	ToolCallID string
	ToolName   string
	Title      string
	ArgsJSON   string
	Options    []events.ApprovalOption
	State      cds.ApprovalState
	Decision   string
}

type codeChatItem struct {
	id                uint64
	kind              codeChatItemKind
	messageID         string
	text              string
	textBuf           strings.Builder
	attachments       []agent.Attachment
	thinking          string
	thinkingBuf       strings.Builder
	thinkingOpen      bool
	thinkingStreaming bool
	done              bool
	stopReason        string

	toolCallID          string
	toolName            string
	toolTitle           string
	toolStatus          string
	toolArgs            string
	toolOutput          string
	toolOutputBuf       strings.Builder
	toolOutputTruncated bool
	toolError           string
	toolDiff            string
	toolExpanded        bool

	approval *codeApproval
}

type codeSlashCommandInput struct {
	Hint string `json:"hint,omitempty"`
}

type codeSlashCommand struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Input       *codeSlashCommandInput `json:"input,omitempty"`
}

type codeSession struct {
	historyPrefix                                        string
	revertItem                                           uint64
	draft                                                string
	modelMenuOpen                                        bool
	slashMenuIdx                                         int
	slashMenuDismissedDraft                              string
	slashLastQuery                                       string
	slashReveal                                          bool
	launchPrompt                                         string
	liveCapabilities                                     bool
	applyingChoices                                      bool
	pendingChoices                                       []codeConfigSelection
	preparedEngine                                       string
	catalogResult                                        *codeCapabilityResult
	quotes                                               draftQuotes
	tabID                                                string
	sessionID                                            string
	taskID                                               string
	role                                                 codedb.SessionRole
	readOnly                                             bool
	engineID                                             string
	unread                                               bool
	pendingQuestion                                      bool
	attachments                                          cds.ComposerAttachments
	list                                                 ui.ListState
	items                                                []*codeChatItem
	processOpen                                          map[uint64]bool
	starting                                             bool
	running                                              bool
	turnStartedAt                                        time.Time
	lastError                                            string
	turnID                                               uint64
	stopReason                                           string
	ctxTokens                                            int
	ctxWindow                                            int
	inputTokens                                          int
	outputTokens                                         int
	turnTokens                                           int
	turnInput, turnOutput, turnCacheRead, turnCacheWrite int
	compactCount                                         int
	cacheReadTokens                                      int
	cacheWriteTokens                                     int
	lastInputTokens                                      int
	lastCacheReadTokens                                  int
	lastCacheWriteTokens                                 int
	hasLastCache                                         bool
	acpModels                                            *events.ACPModels
	acpModes                                             *events.ACPModes
	configOptions                                        []events.ACPConfigOption
	availableCommands                                    []codeSlashCommand
	externalSessionRef                                   string
	canResume                                            bool
	plan                                                 []botPlanItem
	lastStreamID                                         uint64
	lastSeq                                              uint64
	watcherAttached                                      bool
	watcherCancel                                        func()
}

type codeSidebarRenameState struct {
	taskID string
	tabID  string // empty when renaming an empty-workspace fallback row
	isTerm bool
	draft  string
}

// codeState holds state owned exclusively by the Tangma code workspace view.
type codeState struct {
	launchForm     tabLaunchForm
	launcherTask   string
	launcherPaneID string
	draggingTab    workspaceTabDrag
	isDraggingTab  bool
	draftTab       string
	drafts         map[string]string
	capabilities   codeCapabilityDirectory
	mapOnce        sync.Once
	initOnce       sync.Once
	seq            atomic.Uint64

	loadingWorkspace bool
	projects         []ProjectInfo
	projectRecords   []codedb.Project
	activeProject    string

	tasks        []codeTask
	activeTaskID string
	sessions     map[string]*codeSession

	// Workspace creation modal, cached state & Paseo multi-tab terminals
	taskModal              codeTaskModalState
	displayModal           codeProjectDisplayModalState
	plainBaselines         map[string]*codediff.TurnBoundarySnapshot
	pendingApprovalTasks   map[string]bool
	termTabsByTask         map[string][]*codeWorkspaceTermTab
	sessionEngineOverrides map[string]string
	splitLayouts           map[string]persistedTaskSplitLayout
	splitLayoutsLoaded     bool
	splitLayoutJSON        map[string]string

	engines               []acphost.EngineInfo
	enginesLoading        bool
	enginesRefreshPending bool
	enginesRefreshForce   bool
	installingID          string
	selectedEngine string
	engineMenuOpen bool
	modelMenuOpen  bool

	slashMenuIdx            int
	slashMenuDismissedDraft string
	slashLastQuery          string // draft the slash list was last matched for; a change resets the highlight
	slashReveal             bool   // scroll the highlighted slash row into view in the next frame
	settingsIdleDraft       string
	settingsIdleSynced      int
	settingsIdleInited      bool

	archivedProjects    map[string]bool
	sidebarRename       codeSidebarRenameState
	renamingTabID       string
	renamingTabIsTerm   bool
	renameTabDraft      string
	tabBarScrolls       map[string]*ui.ScrollState
	scrollTabIntoViewID string
	confirmDeleteID     string

	draft string

	dockTerminal        bool
	dockFiles           bool
	splitPercent        float32
	dockSplitPercent    float32
	sidebarSplitPercent float32

	// Files tab state
	files workspaceFilesState

	// Shared Diff & main-pane preview state
	workspaceDiffState

	// Terminal card state
	dockTerminalHandle ui.Handle
	termState          codeTermState
	term               *terminal.Terminal
	termTheme          terminalThemeStamp
	termErr            string
	termDir            string
	termClosed         atomic.Bool
	termGen            atomic.Uint64
	termPending        atomic.Pointer[terminal.Terminal]
	newTerm            func(dir string) (*terminal.Terminal, error)
	newTermWithOpts    func(opts terminal.Options) (*terminal.Terminal, error)
}

func (a *App) initCodeMaps() {
	a.code.mapOnce.Do(func() {
		a.code.sessions = make(map[string]*codeSession)
		a.code.archivedProjects = make(map[string]bool)
		a.code.plainBaselines = make(map[string]*codediff.TurnBoundarySnapshot)
		a.code.pendingApprovalTasks = make(map[string]bool)
		a.code.termTabsByTask = make(map[string][]*codeWorkspaceTermTab)
		a.code.sessionEngineOverrides = make(map[string]string)
		a.code.tabBarScrolls = make(map[string]*ui.ScrollState)
		a.code.enableCodeADE = true
		a.code.allowNonGit = true
		a.code.diffScope = codediff.ScopeWorkingTree
		a.code.files.ensureInit()
		if a.code.splitPercent <= 0 || a.code.splitPercent >= 100 {
			a.code.splitPercent = codeDefaultSplitPct
		}
		a.code.dockSplitPercent = codeDefaultDockSplitPct
		if a.code.sidebarSplitPercent < codeMinSidebarSplitPct || a.code.sidebarSplitPercent > codeMaxSidebarSplitPct {
			a.code.sidebarSplitPercent = codeDefaultSidebarSplitPct
		}
	})
}

func (a *App) ensureCodeInit() {
	a.code.initOnce.Do(func() {
		a.initCodeMaps()
		a.AddCommandHandler(a.onCodeCommand)
		a.AddCloser(a.closeCode)

		a.loadCodeInitialData()
	})
}

func (a *App) closeCode() {
	a.code.capabilities.close()
	a.code.termClosed.Store(true)
	a.code.termGen.Add(1)
	if pending := a.code.termPending.Swap(nil); pending != nil {
		_ = pending.Close()
	}
	if a.code.term != nil {
		_ = a.code.term.Close()
		a.code.term = nil
	}
	for _, tabs := range a.code.termTabsByTask {
		for _, tt := range tabs {
			a.closeWorkspaceTermTabInstance(tt)
		}
	}
	a.code.termTabsByTask = nil
	for _, sess := range a.code.sessions {
		if sess != nil && sess.watcherCancel != nil {
			sess.watcherCancel()
			sess.watcherCancel = nil
			sess.watcherAttached = false
		}
	}
}

func (a *App) nextCodeID() uint64 {
	return a.code.seq.Add(1)
}

func sameCodePath(a, b string) bool {
	a = filepath.Clean(strings.TrimSpace(a))
	b = filepath.Clean(strings.TrimSpace(b))
	if a == "." {
		a = ""
	}
	if b == "." {
		b = ""
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (a *App) codeProjectIDByPath(rootPath string) string {
	for _, p := range a.code.projectRecords {
		if sameCodePath(p.RootPath, rootPath) {
			return p.ID
		}
	}
	return ""
}

// activeTaskCwd is the single source of truth for the active task's working directory.
// Every action in Code mode (engine start/send, Ghostty terminal, file tree, Git/Diff,
// verification runner) MUST resolve its directory strictly through activeTaskCwd().
func (a *App) activeTaskCwd() string {
	if task := a.activeCodeTask(); task != nil {
		return task.effectiveCwd()
	}
	return ""
}

func (a *App) codeCwdStillActive(dir string) bool {
	if dir == "" {
		return false
	}
	return sameCodePath(a.activeTaskCwd(), dir)
}

func taskDetailToCodeTask(td codehost.TaskDetail, projectRoot string) codeTask {
	projPath := projectRoot
	if projPath == "" {
		projPath = td.Workspace.Cwd
	}
	activeSessID := td.Task.ActiveSessionID
	var engineID, providerID, model string
	for _, s := range td.Sessions {
		if activeSessID == "" {
			activeSessID = s.ID
		}
		if s.ID == activeSessID {
			engineID = s.EngineID
			providerID = s.ProviderID
			model = s.Model
		}
	}
	tabID := activeSessID
	if tabID == "" && len(td.Sessions) > 0 {
		tabID = td.Sessions[0].ID
	}
	return codeTask{
		ID:              td.Task.ID,
		ProjectID:       td.Task.ProjectID,
		WorkspaceID:     td.Task.WorkspaceID,
		Title:           td.Task.Title,
		Goal:            td.Task.Goal,
		ProjectPath:     projPath,
		WorkspaceCwd:    td.Workspace.Cwd,
		WorkspaceKind:   td.Workspace.Kind,
		GitBranch:       td.Workspace.GitBranch,
		BaseCommit:      td.Workspace.BaseCommit,
		EngineID:        engineID,
		ProviderID:      providerID,
		Model:           model,
		Status:          td.Task.Status,
		Archived:        td.Task.Archived,
		CreatedAt:       td.Task.CreatedAt,
		TabID:           tabID,
		ActiveSessionID: activeSessID,
		Sessions:        append([]codedb.TaskSession(nil), td.Sessions...),
	}
}

func isInstalledACPEngine(eng acphost.EngineInfo) bool {
	return eng.SupportsChatUI()
}

func codeEngineSliceHasEnabledFlag(list []acphost.EngineInfo) bool {
	for _, item := range list {
		if item.Enabled {
			return true
		}
	}
	return false
}

func codeEngineEnabledInList(list []acphost.EngineInfo, eng acphost.EngineInfo) bool {
	if eng.Enabled {
		return true
	}
	return !codeEngineSliceHasEnabledFlag(list)
}

func (a *App) isCodeEngineEnabled(eng acphost.EngineInfo) bool {
	if eng.Enabled {
		return true
	}
	if codeEngineSliceHasEnabledFlag(a.code.engines) {
		return false
	}
	if codeEngineSliceHasEnabledFlag(a.settings.engines) {
		for _, item := range a.settings.engines {
			if item.ID == eng.ID && !item.Enabled {
				return false
			}
		}
	}
	return true
}

func (a *App) installedACPEngines() []acphost.EngineInfo {
	out := make([]acphost.EngineInfo, 0, len(a.code.engines))
	for _, eng := range a.code.engines {
		if !isInstalledACPEngine(eng) || !a.isCodeEngineEnabled(eng) {
			continue
		}
		out = append(out, eng)
	}
	return out
}

func (a *App) preferredInstalledACPEngineID() string {
	installed := a.installedACPEngines()
	if cur := strings.TrimSpace(a.code.selectedEngine); cur != "" {
		for _, eng := range installed {
			if eng.ID == cur {
				return eng.ID
			}
		}
	}
	if def := strings.TrimSpace(a.settings.engine); def != "" {
		for _, eng := range installed {
			if eng.ID == def {
				return eng.ID
			}
		}
	}
	if len(installed) > 0 {
		return installed[0].ID
	}
	return ""
}

func codeEngineBrandHints(eng acphost.EngineInfo) []string {
	hints := make([]string, 0, 4)
	if icon := strings.TrimSpace(eng.Icon); icon != "" {
		hints = append(hints, icon)
	}
	if id := strings.TrimSpace(eng.ID); id != "" {
		hints = append(hints, id)
	}
	if label := strings.TrimSpace(eng.Label); label != "" {
		hints = append(hints, label)
	}
	if cmd := strings.TrimSpace(eng.Command); cmd != "" {
		hints = append(hints, filepath.Base(cmd))
	}
	return hints
}

func (a *App) hasVisibleEngine(id string) bool {
	for _, e := range a.code.engines {
		if e.ID == id && e.Available && a.isCodeEngineEnabled(e) {
			return true
		}
	}
	return false
}

func (a *App) pickPreferredVisibleEngine(list []acphost.EngineInfo) string {
	for _, e := range list {
		if isInstalledACPEngine(e) && codeEngineEnabledInList(list, e) {
			return e.ID
		}
	}
	for _, e := range list {
		if e.Available && codeEngineEnabledInList(list, e) {
			return e.ID
		}
	}
	return ""
}

func (a *App) codeEngineByID(id string) (acphost.EngineInfo, bool) {
	for _, e := range a.code.engines {
		if e.ID == id {
			return e, true
		}
	}
	return acphost.EngineInfo{}, false
}

func (a *App) codeActiveEngine(task *codeTask) (acphost.EngineInfo, bool) {
	engineID := a.code.selectedEngine
	if task != nil {
		if ts, ok := task.activeSession(); ok && ts.EngineID != "" {
			engineID = ts.EngineID
		} else if task.EngineID != "" {
			engineID = task.EngineID
		}
	}
	if engineID == "" {
		return acphost.EngineInfo{}, false
	}
	return a.codeEngineByID(engineID)
}

func (a *App) projectDisplayName(path string) string {
	for _, p := range a.code.projects {
		if p.Path == path && strings.TrimSpace(p.Name) != "" {
			return p.Name
		}
	}
	if path == "" {
		return ""
	}
	base := filepath.Base(filepath.Clean(path))
	if base == "." || base == string(filepath.Separator) || base == "" {
		return path
	}
	return base
}

func (a *App) findCodeTaskByID(taskID string) *codeTask {
	for i := range a.code.tasks {
		if a.code.tasks[i].ID == taskID {
			return &a.code.tasks[i]
		}
	}
	return nil
}

func (a *App) activeCodeTask() *codeTask {
	return a.findCodeTaskByID(a.code.activeTaskID)
}

func (a *App) ensureCodeSession(tabID string) *codeSession {
	if tabID == "" {
		return nil
	}
	if a.code.sessions == nil {
		a.code.sessions = make(map[string]*codeSession)
	}
	if s, ok := a.code.sessions[tabID]; ok && s != nil {
		return s
	}
	s := &codeSession{
		tabID: tabID,
		list: ui.ListState{
			FollowEnd: true,
		},
	}
	a.code.sessions[tabID] = s
	return s
}

func (a *App) ensureActiveCodeTask() {
	if cur := a.activeCodeTask(); cur != nil && !cur.Archived && (a.code.activeProject == "" || sameCodePath(cur.ProjectPath, a.code.activeProject)) {
		return
	}
	for i := range a.code.tasks {
		if !a.code.tasks[i].Archived && (a.code.activeProject == "" || sameCodePath(a.code.tasks[i].ProjectPath, a.code.activeProject)) {
			a.code.activeTaskID = a.code.tasks[i].ID
			return
		}
	}
	a.code.activeTaskID = ""
}

func (a *App) addCodeProject() {
	if a.code.loadingWorkspace {
		return
	}
	if a.deps.PickProjectDir == nil {
		a.Notify("当前环境不支持选择项目目录")
		return
	}
	dir, err := a.deps.PickProjectDir()
	if err != nil {
		a.Notify("选择项目目录失败：" + err.Error())
		return
	}
	a.openCodeProjectPath(dir)
}

func (a *App) openCodeProjectPath(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" || a.deps.CodeHost == nil {
		return
	}
	ch := a.deps.CodeHost
	openProj := a.deps.OpenProject
	var proj codedb.Project
	var recordErr error
	a.runCodeHostAsync(codeHostRPCTimeout, func(ctx context.Context) error {
		var err error
		proj, err = ch.OpenProject(ctx, dir)
		if err != nil {
			return err
		}
		if openProj != nil {
			_, recordErr = openProj(proj.RootPath)
		}
		return nil
	}, func(err error) {
		if err != nil {
			a.Notify("打开项目失败：" + err.Error())
			return
		}
		if recordErr != nil {
			a.Notify("记录最近项目失败：" + recordErr.Error())
		}
		a.rememberCodeProject(proj)
		a.selectCodeProject(proj.RootPath)
	})
}

func (a *App) rememberCodeProject(project codedb.Project) {
	a.code.projectRecords = slices.DeleteFunc(a.code.projectRecords, func(p codedb.Project) bool { return p.ID == project.ID })
	a.code.projectRecords = append([]codedb.Project{project}, a.code.projectRecords...)
	a.code.projects = slices.DeleteFunc(a.code.projects, func(p ProjectInfo) bool { return sameCodePath(p.Path, project.RootPath) })
	a.code.projects = append([]ProjectInfo{{Path: project.RootPath, Name: project.Name, BadgeText: project.BadgeText, BadgeColor: project.BadgeColor}}, a.code.projects...)
}

func (a *App) selectCodeProject(path string) {
	if path == "" {
		return
	}
	if sameCodePath(a.code.activeProject, path) {
		a.ensureActiveCodeTask()
		a.code.showDiff = false
		a.code.files.closePreview()
		a.invalidateCodeUI()
		return
	}
	a.code.activeProject = path
	a.ensureActiveCodeTask()
	a.refreshCodePanelsForActiveTask()
	a.invalidateCodeUI()
}

func (a *App) removeCodeProject(path string) {
	if path == "" {
		return
	}
	if a.deps.RemoveProject != nil {
		if err := a.deps.RemoveProject(path); err != nil {
			a.Notify("移除项目失败：" + err.Error())
			return
		}
	}
	filtered := make([]ProjectInfo, 0, len(a.code.projects))
	for _, p := range a.code.projects {
		if !sameCodePath(p.Path, path) {
			filtered = append(filtered, p)
		}
	}
	a.code.projects = filtered
	if sameCodePath(a.code.activeProject, path) {
		if len(a.code.projects) > 0 {
			a.code.activeProject = a.code.projects[0].Path
		} else {
			a.code.activeProject = ""
			a.code.files = workspaceFilesState{previewSeq: a.code.files.previewSeq + 1}
			a.code.resetDiff()
		}
		a.ensureActiveCodeTask()
		a.refreshCodePanelsForActiveTask()
	}
}

func (a *App) canonicalMainWorkspaceTitle(projectPath string) string {
	if name := strings.TrimSpace(a.projectDisplayName(projectPath)); name != "" {
		return name
	}
	return "主工作区"
}

// ensureMainWorkspaceForProject returns the active or existing canonical main-dir
// workspace for projectPath, or creates one named after the project (never "终端").
func (a *App) ensureMainWorkspaceForProject(projectPath string) *codeTask {
	if projectPath == "" {
		projectPath = a.code.activeProject
	}
	if projectPath == "" {
		return nil
	}
	if cur := a.activeCodeTask(); cur != nil && !cur.Archived && sameCodePath(cur.ProjectPath, projectPath) {
		return cur
	}
	if main := a.findReusableTaskForSessionModal(projectPath, codedb.WorkspaceKindMainDir, ""); main != nil {
		a.selectCodeTask(main.ID)
		return main
	}
	for i := range a.code.tasks {
		if !a.code.tasks[i].Archived && sameCodePath(a.code.tasks[i].ProjectPath, projectPath) {
			a.selectCodeTask(a.code.tasks[i].ID)
			return &a.code.tasks[i]
		}
	}
	created, err := a.createCodeTaskWithRequest(projectPath, codehost.CreateTaskReq{
		Title:              a.canonicalMainWorkspaceTitle(projectPath),
		WorkspaceMode:      codedb.WorkspaceKindMainDir,
		SkipInitialSession: true,
	})
	if err != nil {
		a.Notify("创建工作区失败：" + err.Error())
		return nil
	}
	return a.findTaskByID(created.ID)
}

func (a *App) createCodeTask(projectPath string) {
	if projectPath == "" {
		projectPath = a.code.activeProject
	}
	if projectPath == "" {
		a.Notify("请先添加并选择项目目录")
		return
	}
	// Enforce strict 1:1 main-dir workspace invariant: reuse canonical main workspace if present.
	if existing := a.findReusableTaskForSessionModal(projectPath, codedb.WorkspaceKindMainDir, ""); existing != nil {
		a.selectCodeTask(existing.ID)
		return
	}
	req := codehost.CreateTaskReq{
		Title:         a.canonicalMainWorkspaceTitle(projectPath),
		WorkspaceMode: codedb.WorkspaceKindMainDir,
		EngineID:      a.code.selectedEngine,
	}
	if !a.hasAttachedWindow() {
		if _, err := a.createCodeTaskWithRequest(projectPath, req); err != nil {
			a.Notify("创建工作区失败：" + err.Error())
		}
		return
	}
	if a.deps.CodeHost == nil {
		a.Notify("创建工作区失败：工作区主机未就绪")
		return
	}
	a.code.activeProject = projectPath
	if req.EngineID == "" {
		req.EngineID = a.code.selectedEngine
	}
	if req.EngineID == "" {
		req.EngineID = a.pickPreferredVisibleEngine(a.code.engines)
	}
	projID := a.codeProjectIDByPath(projectPath)
	ch := a.deps.CodeHost
	var openedProj *codedb.Project
	var detail codehost.TaskDetail
	a.runCodeHostAsync(codeHostRPCTimeout, func(ctx context.Context) error {
		if projID == "" {
			proj, err := ch.OpenProject(ctx, projectPath)
			if err != nil {
				return err
			}
			projID = proj.ID
			openedProj = &proj
		}
		req.ProjectID = projID
		var err error
		detail, err = ch.CreateTask(ctx, req)
		return err
	}, func(err error) {
		if err != nil {
			a.Notify("创建工作区失败：" + err.Error())
			return
		}
		if openedProj != nil {
			a.rememberCodeProject(*openedProj)
		}
		a.acceptCreatedCodeTask(detail, projectPath, true)
		a.invalidateCodeUI()
	})
}

func (a *App) createCodeTaskWithRequest(projectPath string, req codehost.CreateTaskReq) (codeTask, error) {
	if projectPath == "" {
		projectPath = a.code.activeProject
	}
	if projectPath == "" {
		return codeTask{}, fmt.Errorf("请先添加并选择项目目录")
	}
	a.code.activeProject = projectPath
	if !req.SkipInitialSession {
		if req.EngineID == "" {
			req.EngineID = a.code.selectedEngine
		}
		if req.EngineID == "" {
			req.EngineID = a.pickPreferredVisibleEngine(a.code.engines)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), codeHostRPCTimeout)
	defer cancel()
	projID := req.ProjectID
	if projID == "" {
		projID = a.codeProjectIDByPath(projectPath)
	}
	if projID == "" {
		proj, err := a.deps.CodeHost.OpenProject(ctx, projectPath)
		if err != nil {
			return codeTask{}, err
		}
		projID = proj.ID
		a.rememberCodeProject(proj)
	}
	req.ProjectID = projID
	detail, err := a.deps.CodeHost.CreateTask(ctx, req)
	if err != nil {
		return codeTask{}, err
	}
	return a.acceptCreatedCodeTask(detail, projectPath, true), nil
}

func (a *App) acceptCreatedCodeTask(detail codehost.TaskDetail, path string, activate bool) codeTask {
	ct := taskDetailToCodeTask(detail, path)
	a.code.tasks = append([]codeTask{ct}, a.code.tasks...)
	for _, tab := range detail.Sessions {
		sess := a.ensureCodeSession(tab.ID)
		sess.sessionID, sess.taskID, sess.role, sess.engineID = tab.ID, ct.ID, tab.Role, tab.EngineID
	}
	a.captureInitialPlainBaseline(ct)
	if activate {
		a.code.activeProject = path
		a.code.activeTaskID = ct.ID
		a.refreshCodePanelsForActiveTask()
	}
	return ct
}

func (a *App) captureInitialPlainBaseline(task codeTask) {
	if task.WorkspaceKind != codedb.WorkspaceKindPlainDir {
		return
	}
	cwd := task.effectiveCwd()
	if cwd == "" || task.ID == "" {
		return
	}
	taskID := task.ID
	capture := func() {
		snap, err := codediff.CaptureTurnBoundary(context.Background(), cwd)
		if err != nil || snap.IsGit {
			return
		}
		apply := func() {
			if a.code.plainBaselines == nil {
				a.code.plainBaselines = make(map[string]*codediff.TurnBoundarySnapshot)
			}
			cp := snap
			a.code.plainBaselines[taskID] = &cp
		}
		if a.win == nil {
			apply()
		} else {
			a.runOnUI(apply)
		}
	}
	if a.win == nil {
		capture()
		return
	}
	go capture()
}

func (a *App) selectCodeTask(taskID string) {
	for i := range a.code.tasks {
		if a.code.tasks[i].ID == taskID {
			a.code.activeTaskID = taskID
			a.code.isDraggingTab = false
			a.code.draggingTab = workspaceTabDrag{}
			if a.code.launcherTask != taskID {
				a.code.launcherTask = ""
				a.code.launcherPaneID = ""
			}
			a.reconcilePaneTree(&a.code.tasks[i])
			if a.code.tasks[i].ProjectPath != "" {
				a.code.activeProject = a.code.tasks[i].ProjectPath
			}
			if a.code.tasks[i].EngineID != "" {
				a.code.selectedEngine = a.code.tasks[i].EngineID
			}
			sess := a.ensureCodeSession(a.code.tasks[i].TabID)
			if sess != nil {
				sess.unread = false
			}
			if a.code.tasks[i].ActiveTermTabID != "" {
				if tt := a.findWorkspaceTermTab(a.code.tasks[i].ID, a.code.tasks[i].ActiveTermTabID); tt != nil {
					tt.focusOnReady = true
					tt.loadingFocus = true
				}
			}
			for j := range a.code.tasks[i].Sessions {
				if a.code.tasks[i].Sessions[j].ID == a.code.tasks[i].ActiveSessionID || a.code.tasks[i].Sessions[j].ID == a.code.tasks[i].TabID {
					a.code.tasks[i].Sessions[j].Unread = false
				}
			}
			// Viewing a task ONLY clears unread (MarkSessionRead), NEVER resolves approvals or clears failures!
			if a.deps.CodeHost != nil && a.code.tasks[i].ActiveSessionID != "" {
				ch := a.deps.CodeHost
				sessID := a.code.tasks[i].ActiveSessionID
				a.runCodeHostAsync(codeHostRPCTimeout, func(ctx context.Context) error {
					return ch.MarkSessionRead(ctx, sessID)
				}, nil)
			}
			if a.code.tasks[i].ActiveSessionID != "" {
				a.hydrateLiveACPSession(&a.code.tasks[i], a.code.tasks[i].ActiveSessionID)
			} else if a.code.tasks[i].TabID != "" {
				a.hydrateLiveACPSession(&a.code.tasks[i], a.code.tasks[i].TabID)
			}
			a.refreshCodePanelsForActiveTask()
			a.invalidateCodeUI()
			return
		}
	}
}

func (a *App) commitRenameCodeTask(taskID, newTitle string) {
	title := strings.TrimSpace(newTitle)
	if title != "" {
		for i := range a.code.tasks {
			if a.code.tasks[i].ID == taskID {
				a.code.tasks[i].Title = title
				if a.deps.CodeHost != nil {
					ch := a.deps.CodeHost
					tID := taskID
					tTitle := title
					a.runCodeHostAsync(codeHostRPCTimeout, func(ctx context.Context) error {
						_, err := ch.UpdateTask(ctx, codehost.UpdateTaskReq{
							TaskID: tID,
							Title:  &tTitle,
						})
						return err
					}, nil)
				}
				break
			}
		}
	}
	a.code.sidebarRename = codeSidebarRenameState{}
}

func (a *App) setCodeTaskArchived(taskID string, archived bool) {
	for i := range a.code.tasks {
		if a.code.tasks[i].ID == taskID {
			a.code.tasks[i].Archived = archived
			if a.deps.CodeHost != nil {
				ch := a.deps.CodeHost
				tID := taskID
				arch := archived
				a.runCodeHostAsync(codeHostRPCTimeout, func(ctx context.Context) error {
					_, err := ch.ArchiveTask(ctx, tID, arch)
					return err
				}, nil)
			}
			if archived && a.code.activeTaskID == taskID {
				a.ensureActiveCodeTask()
				a.refreshCodePanelsForActiveTask()
			} else if !archived {
				a.code.activeTaskID = taskID
				a.refreshCodePanelsForActiveTask()
			}
			return
		}
	}
}

func (a *App) deleteCodeTask(taskID string) {
	idx := -1
	var target codeTask
	for i := range a.code.tasks {
		if a.code.tasks[i].ID == taskID {
			idx = i
			target = a.code.tasks[i]
			break
		}
	}
	if idx < 0 {
		return
	}

	sessionIDs := make([]string, 0, len(target.Sessions)+1)
	seenSess := make(map[string]bool, len(target.Sessions)+1)
	addSessID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seenSess[id] {
			return
		}
		seenSess[id] = true
		sessionIDs = append(sessionIDs, id)
	}
	addSessID(target.TabID)
	for _, ts := range target.Sessions {
		addSessID(ts.ID)
	}

	for _, sid := range sessionIDs {
		if sess := a.code.sessions[sid]; sess != nil {
			if sess.watcherCancel != nil {
				sess.watcherCancel()
				sess.watcherCancel = nil
			}
			sess.watcherAttached = false
		}
		if a.deps.ACP != nil {
			tabID := sid
			if a.win != nil {
				acpSvc := a.deps.ACP
				go func() {
					_ = acpSvc.StopSession(tabID)
				}()
			} else {
				_ = a.deps.ACP.StopSession(tabID)
			}
		}
		delete(a.code.sessions, sid)
	}

	if tabs, ok := a.code.termTabsByTask[taskID]; ok {
		for _, tt := range tabs {
			a.closeWorkspaceTermTabInstance(tt)
		}
		delete(a.code.termTabsByTask, taskID)
	}
	delete(a.code.plainBaselines, taskID)
	delete(a.code.pendingApprovalTasks, taskID)

	finalizeDelete := func() {
		curIdx := -1
		for i := range a.code.tasks {
			if a.code.tasks[i].ID == taskID {
				curIdx = i
				break
			}
		}
		if curIdx >= 0 {
			a.code.tasks = append(a.code.tasks[:curIdx], a.code.tasks[curIdx+1:]...)
		}
		if a.code.launcherTask == taskID {
			a.code.launcherTask = ""
			a.code.launcherPaneID = ""
		}
		if a.code.sidebarRename.taskID == taskID {
			a.code.sidebarRename = codeSidebarRenameState{}
		}
		if a.code.activeTaskID == taskID {
			a.ensureActiveCodeTask()
			a.refreshCodePanelsForActiveTask()
		}
		a.invalidateCodeUI()
	}

	if a.deps.CodeHost != nil {
		if lc, ok := a.deps.CodeHost.(codehost.TaskLifecycleClient); ok {
			tID := taskID
			a.runCodeHostAsync(codeHostRPCTimeout, func(ctx context.Context) error {
				return lc.DeleteTask(ctx, tID)
			}, func(err error) {
				if err != nil && !errors.Is(err, codedb.ErrNotFound) {
					a.Notify("删除工作区失败：" + err.Error())
					return
				}
				finalizeDelete()
			})
			return
		}
	}

	finalizeDelete()
}

type codeTaskStatusInfo struct {
	Code    string         // canonical status code
	Dot     cds.StatusKind // semantic CDS dot
	Label   string         // unified Chinese label for sidebar & status bar
	Pending bool           // requires user action (approval / question)
}

func (a *App) sessionHasPendingApproval(sess *codeSession) bool {
	if sess == nil {
		return false
	}
	for _, it := range sess.items {
		if it.kind == codeItemApproval && it.approval != nil && it.approval.State == cds.ApprovalPending {
			return true
		}
	}
	return false
}

func (a *App) resolveSessionStatus(sess *codeSession) codeTaskStatusInfo {
	if a.sessionHasPendingApproval(sess) {
		return codeTaskStatusInfo{Code: "pending_approval", Dot: cds.StatusPending, Label: "待批准", Pending: true}
	}
	if sess != nil && sess.pendingQuestion {
		return codeTaskStatusInfo{Code: "pending_question", Dot: cds.StatusPending, Label: "待回答", Pending: true}
	}
	if sess != nil && (sess.running || sess.starting) {
		return codeTaskStatusInfo{Code: "running", Dot: cds.StatusRunning, Label: "运行中"}
	}
	if sess != nil && sess.lastError != "" {
		return codeTaskStatusInfo{Code: "failed", Dot: cds.StatusError, Label: "出错"}
	}
	if sess != nil {
		if sess.unread {
			return codeTaskStatusInfo{Code: "unread", Dot: cds.StatusActive, Label: "有新结果"}
		}
		switch strings.ToLower(strings.TrimSpace(sess.stopReason)) {
		case string(events.RunStatusCancelled), "aborted":
			return codeTaskStatusInfo{Code: "cancelled", Dot: cds.StatusReady, Label: "已取消"}
		case "interrupted":
			return codeTaskStatusInfo{Code: "interrupted", Dot: cds.StatusPending, Label: "已中断 · 可恢复"}
		case "length":
			return codeTaskStatusInfo{Code: "length", Dot: cds.StatusPending, Label: "输出截断 · 可继续"}
		case "error", "failed":
			return codeTaskStatusInfo{Code: "failed", Dot: cds.StatusError, Label: "出错"}
		case "content_filter":
			return codeTaskStatusInfo{Code: "content_filter", Dot: cds.StatusPending, Label: "输出已过滤"}
		case string(events.RunStatusCompleted), string(events.StopReasonStop), "end_turn":
			return codeTaskStatusInfo{Code: "completed", Dot: cds.StatusActive, Label: "正常结束"}
		}
	}
	return codeTaskStatusInfo{Code: "ready", Dot: cds.StatusReady, Label: "已就绪"}
}

func (a *App) resolveCodeTaskStatus(t codeTask, sess *codeSession) codeTaskStatusInfo {
	if a.taskHasPendingApproval(t) {
		return codeTaskStatusInfo{Code: "pending_approval", Dot: cds.StatusPending, Label: "待批准", Pending: true}
	}
	return a.resolveSessionStatus(sess)
}

func (a *App) taskHasPendingApproval(t codeTask) bool {
	if a.sessionHasPendingApproval(a.code.sessions[t.TabID]) {
		return true
	}
	for _, ts := range t.Sessions {
		if a.sessionHasPendingApproval(a.code.sessions[ts.ID]) {
			return true
		}
	}
	return a.code.pendingApprovalTasks[t.ID]
}

func (a *App) workspaceSessionStatus(t codeTask, ts codedb.TaskSession) codeTaskStatusInfo {
	sess := a.code.sessions[ts.ID]
	if sess != nil {
		st := a.resolveSessionStatus(sess)
		if st.Code != "ready" {
			return st
		}
	}
	if ts.Unread {
		return codeTaskStatusInfo{Code: "unread", Dot: cds.StatusActive, Label: "有新结果"}
	}
	switch strings.ToLower(strings.TrimSpace(ts.StopReason)) {
	case "interrupted":
		return codeTaskStatusInfo{Code: "interrupted", Dot: cds.StatusPending, Label: "已中断 · 可恢复"}
	case "length":
		return codeTaskStatusInfo{Code: "length", Dot: cds.StatusPending, Label: "输出截断 · 可继续"}
	case "error", "failed":
		return codeTaskStatusInfo{Code: "failed", Dot: cds.StatusError, Label: "出错"}
	}
	if ts.Status == "error" || ts.Status == "failed" {
		return codeTaskStatusInfo{Code: "failed", Dot: cds.StatusError, Label: "出错"}
	}
	return codeTaskStatusInfo{Code: "ready", Dot: cds.StatusReady, Label: "已就绪"}
}

func workspaceStatusPriority(st codeTaskStatusInfo) int {
	switch {
	case st.Pending:
		return 6
	case st.Dot == cds.StatusError:
		return 5
	case st.Dot == cds.StatusRunning:
		return 4
	case st.Code == "unread":
		return 3
	case st.Code == "completed":
		return 1
	default:
		return 0
	}
}

func (a *App) resolveWorkspaceAggregatedStatus(t codeTask) codeTaskStatusInfo {
	best := codeTaskStatusInfo{Code: "ready", Dot: cds.StatusReady, Label: "已就绪"}
	bestPri := -1
	consider := func(st codeTaskStatusInfo) {
		if p := workspaceStatusPriority(st); p > bestPri {
			best, bestPri = st, p
		}
	}
	if a.taskHasPendingApproval(t) {
		return codeTaskStatusInfo{Code: "pending_approval", Dot: cds.StatusPending, Label: "待批准", Pending: true}
	}
	if t.TabID != "" {
		if sess := a.code.sessions[t.TabID]; sess != nil {
			consider(a.resolveSessionStatus(sess))
		}
	}
	for _, ts := range t.Sessions {
		consider(a.workspaceSessionStatus(t, ts))
	}
	for _, tt := range a.code.termTabsByTask[t.ID] {
		if tt == nil || !isCLITermTab(tt) {
			continue
		}
		switch {
		case tt.state == codeTermFailed || (tt.exited && tt.exitCode != 0):
			consider(codeTaskStatusInfo{Code: "failed", Dot: cds.StatusError, Label: "会话异常"})
		case tt.state == codeTermLoading:
			consider(codeTaskStatusInfo{Code: "running", Dot: cds.StatusRunning, Label: "会话启动中"})
		}
	}
	return best
}

func (a *App) taskStatusDot(t codeTask) cds.StatusKind {
	return a.resolveWorkspaceAggregatedStatus(t).Dot
}

type projectPendingSummary struct {
	Count        int
	ErrorCount   int
	RunningCount int
	UnreadCount  int
	Reason       string
	FirstTaskID  string
	FirstTabID   string
}

func (a *App) projectPendingSummary(projectPath string) projectPendingSummary {
	var sum projectPendingSummary
	for _, t := range a.code.tasks {
		if t.Archived || !sameCodePath(t.ProjectPath, projectPath) {
			continue
		}
		st := a.resolveWorkspaceAggregatedStatus(t)
		switch {
		case st.Pending:
			sum.Count++
			if sum.FirstTaskID == "" {
				sum.FirstTaskID = t.ID
				sum.Reason = st.Label
			}
		case st.Dot == cds.StatusError:
			sum.ErrorCount++
			if sum.FirstTaskID == "" {
				sum.FirstTaskID = t.ID
				sum.Reason = st.Label
			}
		case st.Dot == cds.StatusRunning:
			sum.RunningCount++
		case st.Code == "unread":
			sum.UnreadCount++
		}
	}
	return sum
}

func (a *App) codeEventSink() func(events.Event) error {
	return func(ev events.Event) error {
		if a.deps.Events != nil {
			a.deps.Events.Emit(ev)
		} else {
			a.onEvent(ev)
		}
		return nil
	}
}

func (a *App) sendCodeMessage(text string) {
	a.sendCodeInput(text, &cds.ComposerAttachments{})
}
