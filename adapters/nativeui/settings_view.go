package nativeui

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/provider"
	"tangbao/internal/storage"
)

type settingsResult struct {
	name  string
	apply func()
}

type settingsCategoryMeta struct {
	label       string
	icon        string
	description string
}

type providerModelDraft struct {
	key           uint64
	ID            string
	ContextWindow string
	MaxOutput     string
	Images        bool
}

type providerImageModelDraft struct {
	key uint64
	ID  string
}

var modelRowKeySeq atomic.Uint64

func nextModelRowKey() uint64 {
	return modelRowKeySeq.Add(1)
}

type providerDragPayload struct {
	Index int
}

type modelRowDragPayload struct {
	Index int
}

var gripVerticalSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round"><circle cx="9" cy="6" r="1"/><circle cx="9" cy="12" r="1"/><circle cx="9" cy="18" r="1"/><circle cx="15" cy="6" r="1"/><circle cx="15" cy="12" r="1"/><circle cx="15" cy="18" r="1"/></svg>`))

// settingsGripHandle renders a subtle 6-dot drag handle for reorderable rows.
func settingsGripHandle(c *ui.Context, pal cds.Palette, tooltip, label string) ui.Element {
	if label == "" {
		label = tooltip
	}
	box := ui.Box(c).
		Size(20, 28).
		Radius(cds.RadiusBtnXS).
		Center().
		Shrink(0).
		Cursor(ui.CursorGrab).
		Label(label).
		Tooltip(tooltip)
	fg := pal.TextMuted
	bg := ui.Transparent
	if box.Hovered() {
		fg = pal.TextSecondary
		bg = pal.SurfaceHover
	}
	box.Background(bg).Children(func() {
		ui.Icon(c, gripVerticalSVG).Size(cds.IconSizeSM, cds.IconSizeSM).TextColor(fg)
	})
	return box
}

// reorderSlice moves the element at from to insertion slot to (0..len(s)).
func reorderSlice[S ~[]E, E any](s S, from, to int) S {
	if from < 0 || from >= len(s) || to < 0 || to > len(s) {
		return s
	}
	if from < to {
		to--
	}
	if from == to {
		return s
	}
	item := s[from]
	copy(s[from:], s[from+1:])
	s = s[:len(s)-1]
	s = append(s, item)
	copy(s[to+1:], s[to:])
	s[to] = item
	return s
}

// handleRowDragReorder wires drag source dimming, drop insertion indicator, and drop detection.
func handleRowDragReorder[T any](row ui.Element, pal cds.Palette, idx int, payload T, indexOf func(T) int) (from, to int, dropped bool) {
	row.Drag(payload)
	if row.Dragging() {
		row.Opacity(0.45)
	}
	over, isOver := ui.DragOver[T](row)
	dropVal, isDropped := ui.Drop[T](row)
	if !isOver && !isDropped {
		return 0, 0, false
	}
	_, py, _ := row.PointerPosition()
	bounds := row.Bounds()
	insertAfter := bounds.H > 0 && py >= bounds.H/2
	if isOver && indexOf(over) != idx {
		row.DrawOver(func(p *ui.Painter, r ui.Rect) {
			lineY := r.Y - 1
			if insertAfter {
				lineY = r.Y + r.H - 1
			}
			p.Fill(ui.Rect{X: r.X + 4, Y: lineY, W: r.W - 8, H: 2}, pal.Brand, 1)
			p.Fill(ui.Rect{X: r.X, Y: lineY - 3, W: 8, H: 8}, pal.Brand, 4)
		})
	}
	if isDropped {
		fromIdx := indexOf(dropVal)
		toIdx := idx
		if insertAfter {
			toIdx++
		}
		if fromIdx >= 0 && fromIdx != toIdx {
			return fromIdx, toIdx, true
		}
	}
	return 0, 0, false
}

var providerIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func parseModelWindow(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func settingsIntFromAny(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		if parsed, err := n.Int64(); err == nil {
			return int(parsed), true
		}
	}
	return 0, false
}

const (
	settingsCatGeneralAppearance = iota
	settingsCatModels
	settingsCatEngines
	settingsCatPlugins
	settingsCatInstructions
	settingsCatAbout
)

var settingsCategories = []settingsCategoryMeta{
	{label: "通用与外观", icon: "sliders"},
	{label: "模型与供应商", icon: "model"},
	{label: "编程引擎", icon: "engine"},
	{label: "技能", icon: "puzzle"},
	{label: "指令与快捷键", icon: "keyboard"},
	{label: "关于", icon: "info"},
}

var settingsNavItems = func() []cds.SettingsNavItem {
	items := make([]cds.SettingsNavItem, len(settingsCategories))
	for i, cat := range settingsCategories {
		items[i] = cds.SettingsNavItem{Label: cat.label, Icon: cat.icon}
	}
	return items
}()

// settingsState owns drafts and asynchronous results; no frame objects escape.
type settingsState struct {
	oauthManager            string
	defaultModel            string
	defaultModelOpen        bool
	defaultImageModel       string
	defaultImageModelOpen   bool
	defaultEngineOpen       bool
	providerProtocolOpen    bool
	category                int
	initialized             bool
	errorText               string
	errorCategory           int
	providerModalError      string
	engine                  string
	idleMinutes             int
	acpRefreshGen           uint64
	instructions            string
	savedInstructions       string
	providers               []provider.ProviderInfo
	providerCatalogRevision uint64
	providerDraftRevision   uint64
	engines                 []acphost.EngineInfo
	acpLoaded               bool
	acpManaged              map[string]bool
	acpUpdates              map[string]acphost.EngineUpdateStatus
	acpUpdateErr            bool
	acpQueue                acphost.EngineQueueSnapshot
	acpQueueSubscribed      bool
	acpQueueUnsub           func()
	acpQueueSeenAt          map[string]time.Time
	acpCustom               []acphost.CustomEngineSpec
	acpCustomEditing        bool
	acpCustomIsNew          bool
	acpEngineIsBuiltin      bool
	acpEngineHasOverride    bool
	acpCustomID             string
	acpCustomLabel          string
	acpCustomCommand        string
	acpCustomArgs           string
	acpCustomTUICommand     string
	acpCustomTUIArgs        string
	acpCustomIcon           string
	acpCustomEnv            string
	acpCustomEnabled        bool
	acpCustomUpdateOpen     bool
	acpCustomUpdateSrc      string
	acpCustomPkgName        string
	acpCustomUpdateCmd      string
	acpCustomUpdateArgs     string
	acpCustomVersionArgs    string
	acpIconPickerOpen       bool
	acpIconQuery            string
	acpCustomError          string
	acpCustomTestOK         string
	providerDraft           provider.ProviderConfig
	modelRows               []providerModelDraft
	imageModelRows          []providerImageModelDraft
	keyDraft                string
	sealedKeyDraft          []byte
	keyDraftCipher          cipher.AEAD
	keyReveal               string
	keyVisible              bool
	editing                 bool
	editingNew              bool
	configured              bool
	codexOAuthStatuses      map[string]provider.CodexOAuthStatus
	codexOAuthCancels       map[string]context.CancelFunc
	modelPickerOpen         int
	draftBaseline           provider.ProviderConfig
	baselineModelRows       []providerModelDraft
	baselineImageModelRows  []providerImageModelDraft
	draftPending            bool
	prevCategory            int
	discoveredProviderID    string
	discoveredModels        []string
	hasDiscovered           bool
	discoverModalOpen       bool
	discoverTarget          int // 0: 对话模型, 1: 生图模型
	discoverQuery           string
	discoverSelected        map[string]bool
	confirm                 string
	confirmID               string
	confirmTarget           string
	confirmLabel            string
	confirmPlan             string
	confirmScope            string
	storageInfo             storage.StorageInfo
	storageLoaded           bool
	storageInfoErr          string
	appUpdateChecking       bool
	appUpdateInstalling     bool
	appUpdateReady          bool
	appUpdateStartupChecked bool
	appUpdateStatus         string
	appUpdateProgress       string
	appUpdate               *AppUpdateResult
	pluginSettingsState
	mu      sync.Mutex
	busy    map[string]bool
	results []settingsResult
}

func (s *settingsState) codexOAuthStatus(id string) (provider.CodexOAuthStatus, bool) {
	if s.codexOAuthStatuses == nil {
		return provider.CodexOAuthStatus{}, false
	}
	st, ok := s.codexOAuthStatuses[id]
	return st, ok
}

func (s *settingsState) setCodexOAuthStatus(id string, st provider.CodexOAuthStatus) {
	if id == "" {
		return
	}
	if s.codexOAuthStatuses == nil {
		s.codexOAuthStatuses = make(map[string]provider.CodexOAuthStatus)
	}
	s.codexOAuthStatuses[id] = st
}

func (s *settingsState) codexLoginBusy(id string) bool {
	if id == "" {
		return s.busy["codex-oauth-login"]
	}
	return s.busy["codex-oauth-login:"+id] || (s.codexOAuthCancels != nil && s.codexOAuthCancels[id] != nil)
}

func (a *App) settingsJob(c *ui.Context, name string, work func() func()) {
	s := &a.settings
	if s.busy == nil {
		s.busy = make(map[string]bool)
	}
	if s.busy[name] {
		return
	}
	s.busy[name] = true
	services := c.Services()
	go func() {
		a.postSettingsResult(services, settingsResult{name: name, apply: work()})
	}()
}

func (a *App) postSettingsResult(services ui.Services, result settingsResult) {
	s := &a.settings
	s.mu.Lock()
	s.results = append(s.results, result)
	s.mu.Unlock()
	a.mu.RLock()
	hasWindow := a.win != nil
	a.mu.RUnlock()
	if hasWindow {
		a.runOnUI(a.settingsDrain)
	}
	services.Invalidate()
}

func (a *App) settingsDrain() {
	s := &a.settings
	s.mu.Lock()
	results := s.results
	s.results = nil
	s.mu.Unlock()
	for _, r := range results {
		delete(s.busy, r.name)
		if r.apply != nil {
			r.apply()
		}
	}
}

func (s *settingsState) setCategoryError(cat int, msg string) {
	s.errorText = msg
	s.errorCategory = cat
}

func (s *settingsState) clearCategoryError() {
	s.errorText = ""
}

func (s *settingsState) setProviderModalError(msg string) {
	s.providerModalError = msg
}

func (s *settingsState) clearProviderModalError() {
	s.providerModalError = ""
}

func (a *App) settingsProviders() {
	if a.deps.Providers == nil {
		return
	}
	a.settings.providerCatalogRevision++
	a.applyProviderCatalog(a.deps.Providers.List())
}

func (a *App) applyProviderCatalog(items []provider.ProviderInfo, err error) {
	if err != nil {
		a.settings.setCategoryError(settingsCatModels, "读取供应商失败："+err.Error())
		return
	}
	a.settings.providers = items
	a.bot.providers = items
	a.bot.providersLoaded = true
}

// Read credentials only on the worker. A slower refresh must not overwrite
// a newer account save or another completed login.
func (a *App) reloadProviderCatalog(c *ui.Context) {
	s := &a.settings
	s.providerCatalogRevision++
	revision := s.providerCatalogRevision
	a.settingsJob(c, fmt.Sprintf("oauth-catalog:%d", revision), func() func() {
		items, err := a.deps.Providers.List()
		return func() {
			if s.providerCatalogRevision == revision {
				a.applyProviderCatalog(items, err)
			}
		}
	})
}

func (a *App) settingsInit() {
	s := &a.settings
	if s.initialized {
		return
	}
	s.initialized = true
	s.idleMinutes = 10
	if a.deps.LoadSettings != nil {
		cfg, err := a.deps.LoadSettings()
		if err != nil {
			s.setCategoryError(settingsCatGeneralAppearance, "读取设置失败："+err.Error())
		} else {
			s.defaultModel, _ = cfg[provider.DefaultModelSetting].(string)
			s.defaultImageModel, _ = cfg[provider.DefaultImageModelSetting].(string)
			a.settingsInitVision(cfg)
			if v, ok := cfg["native.code.engine"].(string); ok {
				s.engine = v
			}
			if v, ok := settingsIntFromAny(cfg["engine.idleMinutes"]); ok {
				s.idleMinutes = v
			}
		}
	}
	if a.deps.Dir != "" {
		b, err := os.ReadFile(filepath.Join(a.deps.Dir, "USER.md"))
		if err != nil && !os.IsNotExist(err) {
			s.setCategoryError(settingsCatInstructions, "读取指令失败："+err.Error())
		} else {
			s.instructions = string(b)
			s.savedInstructions = s.instructions
		}
	}
	a.settingsProviders()
	if a.deps.ACP != nil {
		s.engines = a.deps.ACP.ListAll()
	}
	s.prevCategory = s.category
	a.AddCloser(func() {
		a.cancelCodexOAuthLogin()
		s.clearKeyDraft()
		a.maskProviderKey()
	})
	a.AddSettingsCloseHook(func() {
		s.oauthManager = ""
		a.collapseProviderDraft()
		a.collapseEngineModal()
		a.collapsePluginModals()
		if a.deps.Providers != nil {
			a.refreshProviders()

		}
	})
}

func (a *App) collapseProviderDraft() {
	s := &a.settings
	s.clearProviderModalError()
	if !s.editing {
		return
	}
	s.editing = false
	s.providerProtocolOpen = false
	a.maskProviderKey()
	s.draftPending = a.draftDirty()
	if s.keyDraft == "" {
		return
	}

	// Freeze the user's unsaved edit for “continue editing”. The editor and
	// vault reveal buffers are emptied while the modal is closed.
	var key [32]byte
	rand.Read(key[:])
	block, _ := aes.NewCipher(key[:])
	clear(key[:])
	box, _ := cipher.NewGCMWithRandomNonce(block)
	plain := []byte(s.keyDraft)
	s.sealedKeyDraft = box.Seal(nil, nil, plain, nil)
	s.keyDraftCipher = box
	clear(plain)
	s.keyDraft = ""
}

func (s *settingsState) clearKeyDraft() {
	s.keyDraft = ""
	clear(s.sealedKeyDraft)
	s.sealedKeyDraft = nil
	s.keyDraftCipher = nil
}

func (s *settingsState) restoreKeyDraft() {
	if s.keyDraftCipher == nil {
		return
	}
	plain, err := s.keyDraftCipher.Open(nil, nil, s.sealedKeyDraft, nil)
	s.clearKeyDraft()
	if err == nil {
		s.keyDraft = string(plain)
		clear(plain)
	}
}

func settingsText(c *ui.Context, pal cds.Palette, text string) {
	ui.Text(c, text).FontSize(cds.TextCaption).TextColor(pal.TextSecondary)
}

func settingsButton(c *ui.Context, pal cds.Palette, text string, variant cds.ButtonVariant, disabled bool) bool {
	return cds.ButtonSized(c, pal, text, variant, cds.ButtonSM).Disabled(disabled).Clicked()
}

func settingsIconAction(c *ui.Context, pal cds.Palette, icon, tooltip string, variant cds.ButtonVariant, disabled bool) bool {
	return cds.IconAction(c, pal, icon, tooltip, variant, cds.ButtonSM).Disabled(disabled).Clicked()
}

func settingsPageHeader(c *ui.Context, pal cds.Palette, title, description string) {
	ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
		ui.Text(c, title).
			FontSize(cds.TextBody).
			FontWeight(600).
			TextColor(pal.TextPrimary).
			Role(ui.RoleHeading).
			Level(1)
		if description != "" {
			ui.Text(c, description).
				FontSize(cds.TextCaption).
				LineHeight(1.45).
				TextColor(pal.TextMuted)
		}
	})
}

func settingsEmptyState(c *ui.Context, pal cds.Palette, message, actionLabel string, onAction func()) {
	ui.Row(c).
		FillWidth().
		Padding(cds.Space2, 0).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(cds.Space3).
		Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Children(func() {
				ui.Text(c, message).
					FontSize(cds.TextCaption).
					LineHeight(1.45).
					TextColor(pal.TextMuted)
			})
			if actionLabel != "" && onAction != nil {
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Children(func() {
					icon := "plus"
					switch {
					case strings.Contains(actionLabel, "刷新"), strings.Contains(actionLabel, "重试"), strings.Contains(actionLabel, "扫描"):
						icon = "refresh"
					case strings.Contains(actionLabel, "打开"):
						icon = "folder-open"
					}
					if settingsIconAction(c, pal, icon, actionLabel, cds.ButtonSecondary, false) {
						onAction()
					}
				})
			}
		})
}

func (a *App) settingsSave(key string, value any) bool {
	if a.deps.SaveSetting == nil {
		a.settings.setCategoryError(a.settings.category, "设置服务不可用")
		return false
	}
	if err := a.deps.SaveSetting(key, value); err != nil {
		a.settings.setCategoryError(a.settings.category, "保存设置失败："+err.Error())
		return false
	}
	a.settings.clearCategoryError()
	return true
}

func (a *App) resetDiscoverSession() {
	s := &a.settings
	s.discoveredProviderID = ""
	s.discoveredModels = nil
	s.hasDiscovered = false
	s.discoverModalOpen = false
	s.discoverTarget = 0
	s.discoverQuery = ""
	s.discoverSelected = nil
	s.modelPickerOpen = 0
}

func cloneProviderConfig(p provider.ProviderConfig) provider.ProviderConfig {
	out := p
	if p.Models != nil {
		out.Models = append([]provider.ProviderModel(nil), p.Models...)
	}
	if p.ImageModels != nil {
		out.ImageModels = append([]string(nil), p.ImageModels...)
	}
	return out
}

func cloneProviderImageModelRows(rows []providerImageModelDraft) []providerImageModelDraft {
	if rows == nil {
		return nil
	}
	out := make([]providerImageModelDraft, len(rows))
	copy(out, rows)
	return out
}

func providerImageModelRowsEqual(a, b []providerImageModelDraft) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID {
			return false
		}
	}
	return true
}

func cloneProviderModelRows(rows []providerModelDraft) []providerModelDraft {
	if rows == nil {
		return nil
	}
	out := make([]providerModelDraft, len(rows))
	copy(out, rows)
	return out
}

func providerModelsEqual(a, b []provider.ProviderModel) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID ||
			a[i].ContextWindow != b[i].ContextWindow ||
			a[i].MaxOutput != b[i].MaxOutput {
			return false
		}
		aImg := a[i].Images != nil && *a[i].Images
		bImg := b[i].Images != nil && *b[i].Images
		if aImg != bImg {
			return false
		}
	}
	return true
}

func providerModelRowsEqual(a, b []providerModelDraft) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID ||
			a[i].ContextWindow != b[i].ContextWindow ||
			a[i].MaxOutput != b[i].MaxOutput ||
			a[i].Images != b[i].Images {
			return false
		}
	}
	return true
}

func (a *App) syncProviderBaseline() {
	s := &a.settings
	s.providerDraftRevision++
	s.draftBaseline = cloneProviderConfig(s.providerDraft)
	s.baselineModelRows = cloneProviderModelRows(s.modelRows)
	s.baselineImageModelRows = cloneProviderImageModelRows(s.imageModelRows)
}

func (a *App) draftDirty() bool {
	s := &a.settings
	if s.keyDraft != "" {
		return true
	}
	p := s.providerDraft
	b := s.draftBaseline
	if p.ID != b.ID ||
		p.Name != b.Name ||
		p.BaseURL != b.BaseURL ||
		p.Kind != b.Kind ||
		p.AuthMode != b.AuthMode ||
		p.OAuthClientID != b.OAuthClientID ||
		p.Enabled != b.Enabled ||
		!providerModelsEqual(p.Models, b.Models) ||
		!slices.Equal(p.ImageModels, b.ImageModels) {
		return true
	}
	return !providerModelRowsEqual(s.modelRows, s.baselineModelRows) ||
		!providerImageModelRowsEqual(s.imageModelRows, s.baselineImageModelRows)
}

func (a *App) discardProviderDraft() {
	s := &a.settings
	if s.editingNew && s.providerDraft.IsOAuth() {
		a.cancelCodexOAuthLogin()
	}
	s.draftPending = false
	s.editing = false
	s.editingNew = false
	s.providerProtocolOpen = false
	s.providerDraft = provider.ProviderConfig{}
	s.draftBaseline = provider.ProviderConfig{}
	s.modelRows = nil
	s.baselineModelRows = nil
	s.imageModelRows = nil
	s.baselineImageModelRows = nil
	s.clearKeyDraft()
	a.maskProviderKey()
	s.configured = false
	s.clearProviderModalError()
	a.resetDiscoverSession()
}

func (a *App) startNewProvider() {
	s := &a.settings
	s.providerDraft = provider.ProviderConfig{
		Kind:    provider.ProviderKindChatCompletions,
		Enabled: true,
	}
	s.modelRows = []providerModelDraft{{key: nextModelRowKey()}}
	s.imageModelRows = nil
	s.clearKeyDraft()
	a.maskProviderKey()
	s.configured = false
	s.editing = true
	s.editingNew = true
	s.providerProtocolOpen = false
	s.draftPending = false
	s.clearProviderModalError()
	a.resetDiscoverSession()
	a.syncProviderBaseline()
}

func (a *App) nextUniqueOAuthProviderID(base string) string {
	used := make(map[string]bool, len(a.settings.providers))
	for _, existing := range a.settings.providers {
		used[existing.ID] = true
	}
	id := base
	for n := 2; used[id] || a.settings.codexLoginBusy(id); n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	return id
}

func modelRowsFromProviderModels(models []provider.ProviderModel) []providerModelDraft {
	rows := make([]providerModelDraft, 0, len(models))
	for _, m := range models {
		row := providerModelDraft{
			key:    nextModelRowKey(),
			ID:     m.ID,
			Images: m.Images != nil && *m.Images,
		}
		if m.ContextWindow > 0 {
			row.ContextWindow = strconv.Itoa(m.ContextWindow)
		}
		if m.MaxOutput > 0 {
			row.MaxOutput = strconv.Itoa(m.MaxOutput)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		rows = []providerModelDraft{{key: nextModelRowKey()}}
	}
	return rows
}

func (a *App) startNewCodexOAuthProvider() {
	s := &a.settings
	id := a.nextUniqueOAuthProviderID(provider.DefaultCodexProviderID)
	name := provider.DefaultOAuthBaseName(provider.ProviderKindCodexOAuth)
	defaultModels := provider.DefaultCodexModels()
	s.providerDraft = provider.ProviderConfig{
		ID:       id,
		Name:     name,
		Kind:     provider.ProviderKindCodexOAuth,
		AuthMode: provider.AuthModeOAuthCodex,
		BaseURL:  provider.DefaultCodexBaseURL,
		Models:   defaultModels,
		Enabled:  true,
	}
	s.modelRows = modelRowsFromProviderModels(defaultModels)
	s.imageModelRows = nil
	s.clearKeyDraft()
	a.maskProviderKey()
	s.configured = false
	s.editing = true
	s.editingNew = true
	s.providerProtocolOpen = false
	s.draftPending = false
	s.clearProviderModalError()
	a.resetDiscoverSession()
	a.syncProviderBaseline()
}

func (a *App) startEditProvider(p provider.ProviderInfo) {
	s := &a.settings
	kind := p.Kind
	if !p.IsOAuth() && (strings.TrimSpace(kind) == "" || kind == provider.ProviderKindCustom) {
		kind = provider.ProviderKindChatCompletions
	}
	s.providerDraft = provider.ProviderConfig{
		ID:            p.ID,
		Name:          p.Name,
		Kind:          kind,
		AuthMode:      p.AuthMode,
		OAuthClientID: p.OAuthClientID,
		BaseURL:       p.BaseURL,
		Model:         p.Model,
		Models:        append([]provider.ProviderModel(nil), p.Models...),
		ImageModels:   append([]string(nil), p.ImageModels...),
		Order:         p.Order,
		Enabled:       p.Enabled,
	}
	if p.IsCodexOAuth() {
		s.providerDraft.Kind = provider.ProviderKindCodexOAuth
		s.providerDraft.AuthMode = provider.AuthModeOAuthCodex
	}
	s.modelRows = make([]providerModelDraft, 0, len(p.Models))
	for _, m := range p.Models {
		row := providerModelDraft{
			key:    nextModelRowKey(),
			ID:     m.ID,
			Images: m.Images != nil && *m.Images,
		}
		if m.ContextWindow > 0 {
			row.ContextWindow = strconv.Itoa(m.ContextWindow)
		}
		if m.MaxOutput > 0 {
			row.MaxOutput = strconv.Itoa(m.MaxOutput)
		}
		s.modelRows = append(s.modelRows, row)
	}
	if len(s.modelRows) == 0 {
		if p.Model != "" {
			s.modelRows = append(s.modelRows, providerModelDraft{key: nextModelRowKey(), ID: p.Model})
		} else {
			s.modelRows = append(s.modelRows, providerModelDraft{key: nextModelRowKey()})
		}
	}
	s.imageModelRows = make([]providerImageModelDraft, 0, len(p.ImageModels))
	for _, imgID := range p.ImageModels {
		if trimmed := strings.TrimSpace(imgID); trimmed != "" {
			s.imageModelRows = append(s.imageModelRows, providerImageModelDraft{key: nextModelRowKey(), ID: trimmed})
		}
	}
	s.configured = p.Configured
	s.clearKeyDraft()
	a.maskProviderKey()
	s.editing = true
	s.editingNew = false
	s.providerProtocolOpen = false
	s.draftPending = false
	s.clearProviderModalError()
	a.resetDiscoverSession()
	a.syncProviderBaseline()
}

func (a *App) settingsModal(c *ui.Context) {
	a.settingsInit()
	a.settingsDrain()
	s := &a.settings
	collapseOnLeave := func() {
		if s.prevCategory != s.category {
			a.accentCustomOpen = false
			s.clearProviderModalError()
			s.clearCategoryError()
		}
		if s.prevCategory == settingsCatModels && s.category != settingsCatModels {
			a.collapseProviderDraft()
			s.oauthManager = ""
		}
		if s.prevCategory == settingsCatEngines && s.category != settingsCatEngines {
			a.collapseEngineModal()
		}
		if s.prevCategory == settingsCatPlugins && s.category != settingsCatPlugins {
			a.collapsePluginModals()
		}
	}
	collapseOnLeave()
	pal, _, _ := a.resolvePalette(c)

	ui.Row(c).
		Fill().
		MinHeight(0).
		MinWidth(0).
		Background(pal.Surface0).
		AlignItems(ui.Stretch).
		Children(func() {
			cds.SettingsNav(c, pal, settingsNavItems, &s.category)
			collapseOnLeave()
			s.prevCategory = s.category

			ui.Scroll(c).FillWidth().Grow(1).MinWidth(0).FillHeight().Children(func() {
				cat := s.category
				if cat < 0 || cat >= len(settingsCategories) {
					cat = 0
				}
				c.Key("settings-cat:" + strconv.Itoa(cat))
				contentCol := ui.Column(c).FillWidth().MaxWidth(880).Padding(24, 32).Gap(20).
					Label("设置内容").Children(func() {
					meta := settingsCategories[cat]
					settingsPageHeader(c, pal, meta.label, meta.description)

					if s.errorText != "" && s.errorCategory == cat && !(cat == settingsCatModels && s.editing) {
						cds.BoundedStatusBanner(c, pal, s.errorText, cds.ToneDanger, 120)
					}

					switch cat {
					case settingsCatGeneralAppearance:
						a.settingsGeneralAppearance(c, pal)
					case settingsCatModels:
						a.settingsModels(c, pal)
					case settingsCatEngines:
						a.settingsEngines(c, pal)
					case settingsCatPlugins:
						a.settingsPlugins(c, pal)
					case settingsCatInstructions:
						a.settingsInstructions(c, pal)
					case settingsCatAbout:
						a.settingsAbout(c, pal)
					}
				})
				cds.ApplyEnter(c, contentCol, cds.MotionView)
			})
		})

}

func (a *App) removeSettingsProvider(c *ui.Context, id string) {
	if a.deps.Providers == nil || id == "" {
		return
	}
	s := &a.settings
	a.cancelCodexOAuthLoginFor(id)
	a.settingsJob(c, "remove-provider:"+id, func() func() {
		_, err := a.deps.Providers.Remove(id)
		return func() {
			// Invalidate outstanding catalog reads and all status details from
			// this account instance before it can be added again under the same ID.
			delete(s.codexOAuthStatuses, id)
			if err != nil {
				s.setCategoryError(settingsCatModels, "删除供应商失败："+err.Error())
				a.reloadProviderCatalog(c)
				return
			}
			s.clearCategoryError()
			if provider.DefaultModelProvider(s.defaultModel) == id {
				s.defaultModel = ""
			}
			if provider.DefaultModelProvider(a.settingsVision.defaultVisionModel) == id {
				a.settingsVision.defaultVisionModel = ""
			}
			if s.providerDraft.ID == id {
				s.providerDraftRevision++
				a.discardProviderDraft()
			}
			s.providerCatalogRevision++
			items := slices.DeleteFunc(slices.Clone(s.providers), func(p provider.ProviderInfo) bool { return p.ID == id })
			a.applyProviderCatalog(items, nil)
			a.reloadProviderCatalog(c)
			a.Notify("供应商已删除")
		}
	})
}

func (a *App) settingsConfirmModal(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	if s.confirm != "" {
		open := true
		title := "请确认"
		message := "确认继续？"
		danger := false
		switch s.confirm {
		case "rebuild":
			message = "确定重建索引吗？"
		case "migrate":
			message = fmt.Sprintf("确定将全部数据与文档迁移至 %s 吗？将迁移记忆、人设、会话、数据库、技能与相关文档，校验完整性后自动重启应用。", s.confirmTarget)
		case "reset-storage":
			message = fmt.Sprintf("确定将数据与文档迁回默认目录 %s 吗？校验完整性后将自动重启应用。", s.confirmTarget)
		case "delete-custom-acp":
			message = fmt.Sprintf("确定删除自定义 ACP 引擎 %s 吗？", s.confirmID)
			danger = true
		case "uninstall-acp":
			label := strings.TrimSpace(s.confirmLabel)
			if label == "" {
				label = s.confirmID
			}
			plan := strings.TrimSpace(s.confirmPlan)
			if s.confirmScope == "adapter" {
				title = "卸载 ACP 适配器"
				message = fmt.Sprintf("仅卸载 %s 的 ACP 适配器包，不会删除本机原生 CLI 主程序、账号配置与凭据。", label)
			} else {
				title = "卸载引擎 CLI"
				message = fmt.Sprintf("该引擎内置 ACP 支持，无独立适配器。继续将从本机卸载整个 %s CLI 工具（会影响终端及外部使用，但保留个人配置与凭据）。\n\n如果只想在糖包中停用该引擎，可取消后关闭右侧「启用」开关。", label)
				danger = true
			}
			if plan != "" {
				message += "\n\n将执行：\n" + plan
			}
		default:
			message = "确定删除此供应商吗？"
			danger = true
		}
		cds.ConfirmDialog(c, pal, &open, title, message, "确认", "取消", danger, func() {
			kind, id, target, plan := s.confirm, s.confirmID, s.confirmTarget, s.confirmPlan
			s.confirm = ""
			s.confirmID = ""
			s.confirmTarget = ""
			s.confirmLabel = ""
			s.confirmPlan = ""
			s.confirmScope = ""
			switch kind {
			case "rebuild":
				a.settingsRebuild(c)
			case "migrate":
				a.settingsMigrateDataDir(c, target)
			case "reset-storage":
				a.settingsResetDataDir(c)
			case "delete-custom-acp":
				if a.deps.ACP != nil {
					if err := a.deps.ACP.DeleteCustomEngine(id); err != nil {
						s.setCategoryError(settingsCatEngines, "删除自定义引擎失败："+err.Error())
					} else {
						s.clearCategoryError()
						a.deps.ACP.InvalidateCapabilities(id)
						a.code.capabilities.close()
						a.bumpACPRefreshGen()
						delete(s.acpUpdates, id)
						if s.engine == id {
							s.engine = ""
						}
						s.acpCustom = a.deps.ACP.ListCustomEngines()
						s.engines = a.deps.ACP.ListAll()
						a.refreshCodeEngines(false)
						if s.acpCustomEditing && !s.acpEngineIsBuiltin && s.acpCustomID == id {
							a.collapseEngineModal()
						}
						a.Notify("自定义引擎已删除")
					}
				}
			case "uninstall-acp":
				a.enqueueACPEngineAction(id, "uninstall", plan)
			case "delete":
				a.removeSettingsProvider(c, id)
			}
		})
		if !open {
			s.confirm = ""
			s.confirmID = ""
			s.confirmTarget = ""
			s.confirmLabel = ""
			s.confirmPlan = ""
			s.confirmScope = ""
		}
	}
}

const (
	topbarContextKey  = "topbar.showContext"
	topbarCacheHitKey = "topbar.showCacheHit"
	topbarUsageKey    = "topbar.showUsage"
)

func (a *App) TopbarShowContext() bool  { return a.topbarEnabled(topbarContextKey) }
func (a *App) TopbarShowCacheHit() bool { return a.topbarEnabled(topbarCacheHitKey) }
func (a *App) TopbarShowUsage() bool    { return a.topbarEnabled(topbarUsageKey) }

func (a *App) SetTopbarShowContext(on bool) bool  { return a.setTopbarEnabled(topbarContextKey, on) }
func (a *App) SetTopbarShowCacheHit(on bool) bool { return a.setTopbarEnabled(topbarCacheHitKey, on) }
func (a *App) SetTopbarShowUsage(on bool) bool    { return a.setTopbarEnabled(topbarUsageKey, on) }

func (a *App) readTopbarSettings(cfg map[string]any) {
	a.topbarSettings = make(map[string]any)
	for _, key := range []string{topbarContextKey, topbarCacheHitKey, topbarUsageKey, "autoCompactEnabled", "autoCompactThreshold"} {
		a.topbarSettings[key] = cfg[key]
	}
}

func (a *App) ensureTopbarSettings() {
	if a.topbarSettings != nil {
		return
	}
	var cfg map[string]any
	if a.deps.LoadSettings != nil {
		cfg, _ = a.deps.LoadSettings()
	}
	a.readTopbarSettings(cfg)
}

func (a *App) topbarEnabled(key string) bool {
	a.ensureTopbarSettings()
	on, exists := a.topbarSettings[key].(bool)
	return !exists || on
}

func (a *App) setTopbarEnabled(key string, on bool) bool {
	if !a.settingsSave(key, on) {
		return false
	}
	a.ensureTopbarSettings()
	a.topbarSettings[key] = on
	return true
}

func (a *App) TopbarMetric() string {
	switch {
	case a.TopbarShowContext():
		return "context"
	case a.TopbarShowUsage():
		return "usage"
	case a.TopbarShowCacheHit():
		return "cacheHit"
	default:
		return "context"
	}
}

func (a *App) SetTopbarMetric(metric string) bool {
	showCtx, showCache, showUsage := false, false, false
	switch metric {
	case "cacheHit":
		showCache = true
	case "usage":
		showUsage = true
	default:
		showCtx = true
	}
	if !a.setTopbarEnabled(topbarContextKey, showCtx) {
		return false
	}
	if !a.setTopbarEnabled(topbarCacheHitKey, showCache) {
		return false
	}
	return a.setTopbarEnabled(topbarUsageKey, showUsage)
}

func (a *App) topbarToggles() cds.TopbarStatToggles {
	return cds.TopbarStatToggles{
		ShowContext:  a.TopbarShowContext(),
		ShowCacheHit: a.TopbarShowCacheHit(),
		ShowUsage:    a.TopbarShowUsage(),
	}
}

func (a *App) autoCompactThreshold() int {
	a.ensureTopbarSettings()
	if enabled, ok := a.topbarSettings["autoCompactEnabled"].(bool); ok && !enabled {
		return 0
	}
	if n, ok := settingsIntFromAny(a.topbarSettings["autoCompactThreshold"]); ok && (n == 60 || n == 80 || n == 90) {
		return n
	}
	return 80
}

func (a *App) settingsAppearance(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	cds.SettingsSection(c, pal, "外观", "", func() {
		cds.SettingRow(c, pal, "主题模式", "", func() {
			cds.SegmentedTrack(c, pal, func() {
				for _, item := range []struct {
					label string
					mode  cds.ThemeMode
				}{{"跟随系统", cds.ThemeAuto}, {"浅色", cds.ThemeLight}, {"深色", cds.ThemeDark}} {
					if cds.SegmentedOption(c, pal, item.label, a.themeMode == int(item.mode), a.deps.SaveSetting == nil).Clicked() {
						old, save := a.themeMode, a.deps.SaveSetting
						var saveErr error
						a.deps.SaveSetting = func(key string, value any) error {
							saveErr = save(key, value)
							return saveErr
						}
						a.setThemeMode(int(item.mode))
						a.deps.SaveSetting = save
						if saveErr != nil {
							a.themeMode = old
							s.setCategoryError(settingsCatGeneralAppearance, "保存主题失败："+saveErr.Error())
						} else {
							s.clearCategoryError()
							c.Invalidate()
						}
					}
				}
			})
		})
		cds.SettingRow(c, pal, "主题色", "", func() {
			curHex := a.accentColorHex()
			isPreset := false
			ui.Row(c).AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
				for _, preset := range cds.AccentPresets {
					presetColor := ui.Hex(preset.Hex)
					selected := strings.EqualFold(curHex, preset.Hex)
					if selected {
						isPreset = true
					}
					sw := ui.ButtonBase(c).
						Size(26, 26).
						Radius(cds.RadiusPill).
						Background(presetColor).
						Label("主题色 " + preset.Label).
						Tooltip(preset.Label + " (" + preset.Hex + ")").
						Checked(selected)
					if selected {
						sw.Border(2, pal.TextPrimary)
					} else {
						sw.Border(1, pal.BorderStrong)
					}
					sw.Children(func() {
						if selected {
							checkFg := cds.Gray0
							if presetColor.R > 210 && presetColor.G > 195 && presetColor.B > 130 {
								checkFg = cds.Gray900
							}
							cds.IconView(c, "check", cds.IconSizeXS, checkFg)
						}
					})
					if sw.Clicked() {
						a.accentCustomOpen = false
						if err := a.applyAccentHex(preset.Hex, a.deps.SaveSetting != nil); err != nil {
							s.setCategoryError(settingsCatGeneralAppearance, "保存主题色失败："+err.Error())
						} else {
							s.clearCategoryError()
							c.Invalidate()
						}
					}
				}
				customActive := a.accentCustomOpen || !isPreset
				customBtn := ui.ButtonBase(c).
					Height(26).
					Padding(0, 10).
					Radius(cds.RadiusPill).
					Gap(6).
					AlignItems(ui.Center).
					Label("自定义调色板").
					Tooltip("打开自定义调色板")
				if customActive {
					customBtn.Background(pal.BrandSubtle).Border(1, pal.Brand)
				} else {
					customBtn.Background(pal.Surface2).Border(1, pal.Border)
				}
				customBtn.Children(func() {
					ui.Box(c).Size(12, 12).Radius(cds.RadiusPill).Background(a.accentColorValue()).Border(1, pal.BorderStrong)
					ui.Text(c, "自定义").FontSize(cds.TextMicro).FontWeight(500).TextColor(pal.TextPrimary).SingleLine()
				})
				if customBtn.Clicked() {
					a.accentCustomOpen = !a.accentCustomOpen
				}
				if a.accentCustomOpen {
					ui.PopoverBase(c, customBtn, &a.accentCustomOpen, func(panel ui.Element) {
						panel.Width(300).
							Margin(6, 0, 6, 0).
							Padding(cds.Space3).
							Radius(cds.RadiusModal).
							Background(pal.Surface3).
							Border(1, pal.BorderStrong).
							Shadow(0, 12, 32, 0, pal.ShadowLG).
							Gap(cds.Space2)

						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							ui.Text(c, "自定义主题色 · "+strings.ToUpper(a.accentColorHex())).
								Font(cds.FontMono).
								FontSize(cds.TextCaption).
								FontWeight(600).
								TextColor(pal.TextPrimary)
							if cds.IconAction(c, pal, "rotate-ccw", "恢复默认", cds.ButtonGhost, cds.ButtonXS).Clicked() {
								_ = a.applyAccentHex(cds.DefaultAccentHex, a.deps.SaveSetting != nil)
								a.accentCustomOpen = false
								c.Invalidate()
							}
						})
						picked := a.accentColorValue()
						if ui.ColorPicker(c, &picked).Changed() {
							if err := a.applyAccentHex(cds.ColorHex(picked), a.deps.SaveSetting != nil); err != nil {
								s.setCategoryError(settingsCatGeneralAppearance, "保存主题色失败："+err.Error())
							} else {
								s.clearCategoryError()
								c.Invalidate()
							}
						}
					})
				}
			})
		})
		cds.SettingRow(c, pal, "对话宽度", "", func() {
			cur := a.chatWidthMode()
			cds.SegmentedTrack(c, pal, func() {
				for _, opt := range []struct {
					label string
					width cds.ChatWidth
				}{
					{label: "紧凑", width: cds.ChatWidthCompact},
					{label: "适中", width: cds.ChatWidthMedium},
					{label: "宽敞", width: cds.ChatWidthWide},
				} {
					if cds.SegmentedOption(c, pal, opt.label, cur == opt.width, a.deps.SaveSetting == nil).Clicked() {
						a.setChatWidth(opt.width)
						c.Invalidate()
					}
				}
			})
		})
		cds.SettingRow(c, pal, "界面缩放", "", func() {
			curZoom := a.uiZoom()
			cds.SegmentedTrack(c, pal, func() {
				for _, z := range uiZoomPresets {
					pct := int(z*100 + 0.5)
					label := fmt.Sprintf("%d%%", pct)
					if cds.SegmentedOption(c, pal, label, curZoom >= z-0.01 && curZoom <= z+0.01, false).Clicked() {
						a.setUIZoom(z)
						c.Invalidate()
					}
				}
			})
		})
	})
	cds.SettingsSection(c, pal, "顶栏", "", func() {
		cds.SettingRow(c, pal, "顶栏显示指标", "", func() {
			active := a.TopbarMetric()
			cds.SegmentedTrack(c, pal, func() {
				for _, item := range []struct {
					key   string
					label string
				}{
					{"context", "上下文"},
					{"cacheHit", "缓存命中率"},
					{"usage", "用量"},
				} {
					if cds.SegmentedOption(c, pal, item.label, active == item.key, a.deps.SaveSetting == nil).Clicked() {
						a.SetTopbarMetric(item.key)
						c.Invalidate()
					}
				}
			})
		})
	})
	cds.SettingsSection(c, pal, "对话体验", "", func() {
		cds.SettingRowWithHelp(c, pal, "显示思考与工具过程", "", "开启后在糖包对话中展开模型思考过程、工具调用步骤与任务清单；关闭时仅展示最终回复，保持自然对话体验。", func() {
			show := a.bot.showProcess
			if ui.Switch(c, &show).Label("显示思考与工具过程开关").Disabled(a.deps.SaveSetting == nil).Changed() {
				a.bot.showProcess = show
				if a.settingsSave("bot.showProcess", show) {
					c.Invalidate()
				}
			}
		})
	})
}

func (a *App) settingsGeneralAppearance(c *ui.Context, pal cds.Palette) {
	a.settingsAppearance(c, pal)
	a.settingsGeneral(c, pal)
}

func (a *App) settingsGeneral(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	a.settingsStorageSection(c, pal)

	cds.SettingsSection(c, pal, "数据维护", "", func() {
		cds.SettingRow(c, pal, "导出全部数据", "", func() {
			label := "导出"
			if s.busy["export"] {
				label = "正在导出…"
			}
			if settingsIconAction(c, pal, "download", label, cds.ButtonSecondary, s.busy["export"] || a.deps.Memory == nil || a.deps.PickSavePath == nil) {
				path, err := a.deps.PickSavePath("糖包导出-" + time.Now().Format("2006-01-02") + ".zip")
				if err != nil {
					s.setCategoryError(settingsCatGeneralAppearance, "选择导出位置失败："+err.Error())
				} else if path != "" {
					a.settingsJob(c, "export", func() func() {
						f, err := os.Create(path)
						if err == nil {
							err = a.deps.Memory.ExportZIP(f, "")
							if closeErr := f.Close(); err == nil {
								err = closeErr
							}
						}
						return func() {
							if err != nil {
								s.setCategoryError(settingsCatGeneralAppearance, "导出失败："+err.Error())
								a.Notify("导出失败")
							} else {
								s.clearCategoryError()
								a.Notify("导出成功")
							}
						}
					})
				}
			}
		})
		cds.SettingRow(c, pal, "重建索引", "", func() {
			label := "重建索引"
			if s.busy["rebuild"] {
				label = "正在重建…"
			}
			if settingsIconAction(c, pal, "database", label, cds.ButtonGhostDanger, s.busy["rebuild"] || a.deps.RebuildIndex == nil) {
				s.confirm = "rebuild"
			}
		})
	})
}

func (a *App) settingsMigrateDataDir(c *ui.Context, target string) {
	if a.deps.MigrateDataDir == nil || target == "" {
		return
	}
	a.settingsJob(c, "migrate", func() func() {
		err := a.deps.MigrateDataDir(context.Background(), target)
		return func() {
			if err != nil {
				a.settings.setCategoryError(0, "迁移数据目录失败："+err.Error())
				a.Notify("迁移失败")
			} else {
				a.settings.clearCategoryError()
				a.Notify("迁移完成，正在重启")
			}
		}
	})
}

func (a *App) settingsRebuild(c *ui.Context) {
	if a.deps.RebuildIndex == nil {
		return
	}
	a.settingsJob(c, "rebuild", func() func() {
		err := a.deps.RebuildIndex(context.Background())
		return func() {
			if err != nil {
				a.settings.setCategoryError(0, "重建索引失败："+err.Error())
				a.Notify("重建索引失败")
			} else {
				a.settings.clearCategoryError()
				a.Notify("索引重建完成")
			}
		}
	})
}

func (a *App) applyACPRefresh(engines []acphost.EngineInfo, managed map[string]bool, managedErr error, updates []acphost.EngineUpdateStatus, updatesErr error) {
	s := &a.settings
	s.engines = engines
	s.acpLoaded = true
	if managedErr != nil {
		s.setCategoryError(settingsCatEngines, "读取引擎管理状态失败："+managedErr.Error())
	} else {
		s.acpManaged = managed
	}
	if updatesErr != nil {
		s.acpUpdateErr = true
		s.acpUpdates = nil
	} else {
		s.acpUpdateErr = false
		s.acpUpdates = make(map[string]acphost.EngineUpdateStatus, len(updates))
		for _, u := range updates {
			s.acpUpdates[u.ID] = u
		}
	}
}

func (a *App) bumpACPRefreshGen() uint64 {
	return atomic.AddUint64(&a.settings.acpRefreshGen, 1)
}

func (a *App) settingsRefreshACP(c *ui.Context, notify bool) {
	a.settingsRunACPQuery(c, "acp-refresh", true, notify, formatACPRefreshToast)
}

func (a *App) settingsScanACP(c *ui.Context, notify bool) {
	a.settingsRunACPQuery(c, "acp-refresh", false, notify, func(_ []acphost.EngineUpdateStatus, managedErr, _ error) string {
		if managedErr != nil {
			return "重新扫描完成，部分状态获取失败"
		}
		return "已重新扫描本机 ACP 引擎"
	})
}

func (a *App) settingsCheckACPUpdates(c *ui.Context) {
	a.settingsRunACPQuery(c, "acp-updates", true, true, formatACPRefreshToast)
}

func (a *App) settingsRunACPQuery(
	c *ui.Context,
	jobName string,
	checkUpdates bool,
	notify bool,
	toastFn func([]acphost.EngineUpdateStatus, error, error) string,
) {
	if a.deps.ACP == nil {
		return
	}
	gen := a.bumpACPRefreshGen()
	a.settingsJob(c, jobName, func() func() {
		engines := a.deps.ACP.DetectAll()
		managed, managedErr := a.deps.ACP.ManagedEngines()
		var updates []acphost.EngineUpdateStatus
		var updatesErr error
		if checkUpdates {
			updates, updatesErr = a.deps.ACP.CheckUpdatesFor(engines)
		}
		custom := a.deps.ACP.ListCustomEngines()
		return func() {
			if atomic.LoadUint64(&a.settings.acpRefreshGen) != gen {
				return
			}
			if checkUpdates {
				a.applyACPRefresh(engines, managed, managedErr, updates, updatesErr)
			} else {
				a.settings.engines = engines
				a.settings.acpLoaded = true
				a.settings.acpManaged = managed
			}
			a.settings.acpCustom = custom
			a.refreshCodeEngines(false)
			if !notify || toastFn == nil {
				return
			}
			a.Notify(toastFn(updates, managedErr, updatesErr))
		}
	})
}

func formatACPRefreshToast(updates []acphost.EngineUpdateStatus, managedErr, updatesErr error) string {
	if updatesErr != nil || managedErr != nil {
		return "刷新引擎状态完成，部分状态检查失败"
	}
	updatable := 0
	unavailable := 0
	for _, u := range updates {
		switch u.Status {
		case "update-available":
			updatable++
		case "unavailable":
			unavailable++
		}
	}
	switch {
	case updatable > 0:
		return fmt.Sprintf("已刷新：发现 %d 个引擎可更新", updatable)
	case unavailable > 0:
		return "已刷新：当前可检查的引擎均为最新版本"
	default:
		return "已刷新：所有引擎均已是最新版本"
	}
}

func engineSourceReason(managed map[string]bool, id string) string {
	prefix := "reason:" + id + ":"
	for k := range managed {
		if strings.HasPrefix(k, prefix) {
			return strings.TrimPrefix(k, prefix)
		}
	}
	return ""
}

func engineUninstallPlan(managed map[string]bool, id string) string {
	prefix := "plan:" + id + ":"
	for k := range managed {
		if strings.HasPrefix(k, prefix) {
			return strings.TrimPrefix(k, prefix)
		}
	}
	return ""
}

func engineUninstallScope(managed map[string]bool, id string) string {
	if managed["scope:"+id+":adapter"] {
		return "adapter"
	}
	if managed["scope:"+id+":engine"] {
		return "engine"
	}
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "claude-code", "codex", "pi":
		return "adapter"
	default:
		return "engine"
	}
}

type settingsDefaultModelOption struct {
	Value        string
	ProviderID   string
	ProviderName string
	BadgeName    string
	ModelID      string
	Usable       bool
}

func codexStatusAccountLabel(st provider.CodexOAuthStatus) string {
	if email := strings.TrimSpace(st.Email); email != "" {
		return email
	}
	if name := strings.TrimSpace(st.Name); name != "" {
		return name
	}
	return strings.TrimSpace(st.AccountID)
}

func oauthProviderDisplayName(p provider.ProviderInfo) string {
	name := strings.TrimSpace(p.Name)
	if !p.IsOAuth() {
		if name == "" {
			return p.ID
		}
		return name
	}
	base := provider.DefaultOAuthBaseName(p.Kind)
	acct := strings.TrimSpace(p.AccountLabel)
	if name == "" || name == p.ID || name == base || (base != "" && p.ID != "" && name == base+" ("+p.ID+")") {
		return provider.FormatOAuthDisplayName(p.Kind, base, acct, p.ID)
	}
	return name
}

func modelSourceName(p provider.ProviderInfo) string {
	name := strings.TrimSpace(p.Name)
	if p.IsOAuth() {
		if acct := strings.TrimSpace(p.AccountLabel); acct != "" {
			base := provider.DefaultOAuthBaseName(p.Kind)
			if name == "" || name == p.ID || (base != "" && p.ID != "" && name == base+" ("+p.ID+")") {
				return provider.FormatOAuthDisplayName(p.Kind, base, acct, p.ID)
			}
		}
	}
	if name == "" {
		return p.ID
	}
	return name
}

// buildProviderDisplayNames computes dropdown group headers and clean trigger badge
// names for enabled providers. Account labels are appended to group headers only when
// 2+ enabled OAuth providers share the same display name; trigger badges never include
// account identity.
func buildProviderDisplayNames(providers []provider.ProviderInfo) (groupNames, badgeNames map[string]string) {
	oauthNameCounts := make(map[string]int)
	for _, p := range providers {
		if p.Enabled && p.IsOAuth() {
			oauthNameCounts[modelSourceName(p)]++
		}
	}
	rawGroup := make(map[string]string, len(providers))
	badgeNames = make(map[string]string, len(providers))
	groupCounts := make(map[string]int, len(providers))
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		base := modelSourceName(p)
		badgeNames[p.ID] = base
		group := base
		if p.IsOAuth() && oauthNameCounts[base] >= 2 {
			account := strings.TrimSpace(p.AccountLabel)
			if account == "" {
				account = p.ID
			}
			if group != account {
				group = group + " · " + account
			}
		}
		rawGroup[p.ID] = group
		groupCounts[group]++
	}
	groupNames = make(map[string]string, len(rawGroup))
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		group := rawGroup[p.ID]
		if groupCounts[group] > 1 {
			group += " (" + p.ID + ")"
		}
		groupNames[p.ID] = group
	}
	return groupNames, badgeNames
}

func collectProviderModelOptions(providers []provider.ProviderInfo, extract func(provider.ProviderInfo, func(string))) []settingsDefaultModelOption {
	var out []settingsDefaultModelOption
	seen := make(map[string]bool)
	groupNames, badgeNames := buildProviderDisplayNames(providers)
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		groupName := groupNames[p.ID]
		badgeName := badgeNames[p.ID]
		add := func(model string) {
			model = strings.TrimSpace(model)
			value := p.ID + "\x00" + model
			if model == "" || seen[value] {
				return
			}
			seen[value] = true
			out = append(out, settingsDefaultModelOption{
				Value:        value,
				ProviderID:   p.ID,
				ProviderName: groupName,
				BadgeName:    badgeName,
				ModelID:      model,
				Usable:       p.Configured,
			})
		}
		extract(p, add)
	}
	return out
}

func collectDefaultModelOptions(providers []provider.ProviderInfo) []settingsDefaultModelOption {
	return collectProviderModelOptions(providers, func(p provider.ProviderInfo, add func(string)) {
		if len(p.Models) == 0 {
			add(p.Model)
			return
		}
		for _, m := range p.Models {
			add(m.ID)
		}
	})
}

func providerModelCount(p provider.ProviderInfo) int {
	count := 0
	for _, m := range p.Models {
		if strings.TrimSpace(m.ID) != "" {
			count++
		}
	}
	if count == 0 && strings.TrimSpace(p.Model) != "" {
		return 1
	}
	return count
}

func providerBrandHints(p provider.ProviderInfo) []string {
	firstModel := strings.TrimSpace(p.Model)
	if firstModel == "" {
		for _, m := range p.Models {
			if mid := strings.TrimSpace(m.ID); mid != "" {
				firstModel = mid
				break
			}
		}
	}
	return []string{p.Name, p.ID, firstModel, p.Kind}
}

func (a *App) renderDefaultModelSetting(c *ui.Context, pal cds.Palette) {
	s := &a.settings

	totalModels := 0
	for _, p := range s.providers {
		totalModels += providerModelCount(p)
	}

	effPID, effModel, resolveErr := provider.ResolveModel(s.providers, s.defaultModel, "", "")
	options := collectDefaultModelOptions(s.providers)
	hasUsable := resolveErr == nil && effPID != "" && effModel != ""
	effProvName := effPID
	activeValue := ""
	if hasUsable {
		activeValue = effPID + "\x00" + effModel
		for _, opt := range options {
			if opt.Value == activeValue {
				effProvName = opt.BadgeName
				break
			}
		}
	} else {
		s.defaultModelOpen = false
	}

	ui.Row(c).
		FillWidth().
		Padding(cds.Space1, 0).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(cds.Space4).
		Wrap().
		Children(func() {
			ui.Row(c).Grow(1).MinWidth(200).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
				ui.Text(c, "全局默认模型").
					FontSize(cds.TextHeading).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					Role(ui.RoleHeading).
					Level(2)
			})

			trigger := ui.ButtonBase(c).
				Height(36).
				MinWidth(248).
				MaxWidth(360).
				Padding(0, 12).
				Radius(cds.RadiusBtn).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(cds.Space2).
				Shrink(0).
				Label("选择全局默认模型").
				Expanded(s.defaultModelOpen && hasUsable).
				Disabled(!hasUsable)

			hovered := hasUsable && trigger.Hovered()
			pressed := hasUsable && trigger.Pressed()
			bg := pal.Surface2
			border := pal.Border
			switch {
			case !hasUsable:
				bg = pal.Surface1
				border = pal.Border
			case pressed:
				bg = pal.SurfacePressed
				border = pal.BorderStrong
			case s.defaultModelOpen || hovered:
				bg = pal.SurfaceHover
				border = pal.BorderStrong
			}
			trigger.Background(bg).Border(1, border)
			if hasUsable {
				trigger.Shadow(0, 1, 2, 0, pal.ShadowSM)
				trigger.FocusRing(true)
			}

			trigger.Children(func() {
				if !hasUsable {
					emptyMsg := "请先在下方添加供应商与模型"
					if totalModels > 0 {
						emptyMsg = "请先在下方启用并配置供应商密钥"
					}
					ui.Text(c, emptyMsg).
						FontSize(cds.TextCaption).
						TextColor(pal.TextMuted).
						SingleLine()
					cds.IconView(c, "chevron-down", cds.IconSizeSM, pal.TextMuted.Alpha(0.5))
					return
				}

				ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Grow(1).MinWidth(0).Children(func() {
					cds.BrandIcon(c, pal, cds.IconSizeMD, effPID, effProvName, effModel)
					ui.Text(c, effModel).
						FontSize(cds.TextFootnote).
						FontWeight(500).
						TextColor(pal.TextPrimary).
						SingleLine().
						MinWidth(0).
						Shrink(1)
					if effProvName != "" {
						ui.Row(c).
							Height(20).
							Padding(0, 6).
							Radius(cds.RadiusBtnXS).
							Background(pal.SurfaceHover).
							AlignItems(ui.Center).
							Shrink(0).
							Children(func() {
								ui.Text(c, effProvName).
									FontSize(cds.TextMicro).
									TextColor(pal.TextMuted).
									SingleLine()
							})
					}
				})
				cds.IconView(c, "chevron-down", cds.IconSizeSM, pal.TextMuted)
			})

			if hasUsable && trigger.Clicked() {
				s.defaultModelOpen = !s.defaultModelOpen
			}

			if s.defaultModelOpen && hasUsable {
				winW, winH := c.Size()
				panelW := max(float32(300), trigger.Bounds().W)
				if winW > 0 {
					panelW = min(panelW, max(float32(220), winW-cds.Space4))
				}
				maxH := float32(340)
				if winH > 0 {
					maxH = min(maxH, max(float32(180), winH-cds.Space8))
				}

				ui.PopoverBase(c, trigger, &s.defaultModelOpen, func(panel ui.Element) {
					panel.Width(panelW).
						MaxHeight(maxH).
						Margin(4, 0, 4, 0).
						Radius(12).
						Background(pal.Surface3).
						Border(1, pal.BorderStrong).
						Shadow(0, 12, 32, 0, pal.ShadowLG).
						Clip().
						Label("全局默认模型列表")

					ui.Scroll(c).
						FillWidth().
						Grow(1).
						MinHeight(0).
						Padding(6).
						Gap(2).
						Children(func() {
							lastPID := ""
							for i, opt := range options {
								c.Key(i)
								if opt.ProviderID != lastPID {
									lastPID = opt.ProviderID
									topPad := float32(4)
									if i > 0 {
										topPad = 10
									}
									ui.Row(c).
										FillWidth().
										Padding(topPad, 8, 4, 8).
										AlignItems(ui.Center).
										Children(func() {
											ui.Text(c, opt.ProviderName).
												FontSize(cds.TextMicro).
												FontWeight(600).
												TextColor(pal.TextMuted).
												SingleLine()
										})
								}

								isSelected := opt.Value == activeValue
								row := ui.ButtonBase(c).
									FillWidth().
									Height(34).
									Padding(0, 10).
									Radius(cds.RadiusBtn).
									Justify(ui.SpaceBetween).
									AlignItems(ui.Center).
									Gap(cds.Space2).
									Label(opt.ModelID).
									Checked(isSelected).
									Disabled(!opt.Usable)
								row.FocusRing(true)

								rowBg := ui.Transparent
								switch {
								case !opt.Usable:
									row.Opacity(0.45)
								case row.Pressed():
									rowBg = pal.SurfacePressed
								case row.Hovered():
									rowBg = pal.SurfaceHover
								case isSelected:
									rowBg = pal.BrandSubtle
								}
								row.Background(rowBg)

								weight := 400
								if isSelected {
									weight = 600
								}

								row.Children(func() {
									ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Grow(1).MinWidth(0).Children(func() {
										cds.BrandIcon(c, pal, cds.IconSizeMD, opt.ProviderID, opt.ProviderName, opt.ModelID)
										ui.Text(c, opt.ModelID).
											FontSize(cds.TextFootnote).
											FontWeight(weight).
											TextColor(pal.TextPrimary).
											SingleLine().
											MinWidth(0).
											Shrink(1)
									})
									if isSelected {
										cds.IconView(c, "check", cds.IconSizeSM, pal.Brand)
									}
								})

								if opt.Usable && row.Clicked() {
									s.defaultModelOpen = false
									if a.settingsSave(provider.DefaultModelSetting, opt.Value) {
										s.defaultModel = opt.Value
									}
								}
							}
						})
				})
			}
		})
}

func collectDefaultImageModelOptions(providers []provider.ProviderInfo) []settingsDefaultModelOption {
	return collectProviderModelOptions(providers, func(p provider.ProviderInfo, add func(string)) {
		if !p.SupportsImageGeneration() {
			return
		}
		for _, m := range p.ImageModels {
			add(m)
		}
		for _, m := range p.Models {
			if provider.LooksLikeImageGenModel(m.ID) {
				add(m.ID)
			}
		}
	})
}

func (a *App) renderDefaultImageModelSetting(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	options := collectDefaultImageModelOptions(s.providers)
	activeLabel := "自动选择"
	activePID := ""
	activeProvName := ""
	activeVal := strings.TrimSpace(s.defaultImageModel)
	foundActive := false
	for _, opt := range options {
		if opt.Value == activeVal && opt.Usable {
			activeLabel = opt.ModelID
			activePID = opt.ProviderID
			activeProvName = opt.BadgeName
			foundActive = true
			break
		}
	}
	if !foundActive && activeVal != "" {
		activeVal = ""
	}
	hasOptions := len(options) > 0
	if !hasOptions {
		s.defaultImageModelOpen = false
	}

	ui.Row(c).
		FillWidth().
		Padding(cds.Space1, 0).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(cds.Space4).
		Wrap().
		Children(func() {
			ui.Row(c).Grow(1).MinWidth(200).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
				ui.Text(c, "默认生图模型").
					FontSize(cds.TextHeading).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					Role(ui.RoleHeading).
					Level(2)
				cds.HelpTipButton(c, pal, "OAuth 供应商（如 OpenAI Codex）仅提供对话与识图接口，不支持生图模型拉取，如需生图请配置 API Key 供应商（如 OpenAI / Gemini）。")
			})

			trigger := ui.ButtonBase(c).
				Height(36).
				MinWidth(248).
				MaxWidth(360).
				Padding(0, 12).
				Radius(cds.RadiusBtn).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(cds.Space2).
				Shrink(0).
				Label("选择默认生图模型").
				Expanded(s.defaultImageModelOpen && hasOptions).
				Disabled(!hasOptions)

			hovered := hasOptions && trigger.Hovered()
			pressed := hasOptions && trigger.Pressed()
			bg := pal.Surface2
			border := pal.Border
			switch {
			case !hasOptions:
				bg = pal.Surface1
				border = pal.Border
			case pressed:
				bg = pal.SurfacePressed
				border = pal.BorderStrong
			case s.defaultImageModelOpen || hovered:
				bg = pal.SurfaceHover
				border = pal.BorderStrong
			}
			trigger.Background(bg).Border(1, border)
			if hasOptions {
				trigger.Shadow(0, 1, 2, 0, pal.ShadowSM)
				trigger.FocusRing(true)
			}

			trigger.Children(func() {
				if !hasOptions {
					ui.Text(c, "在下方供应商中配置生图模型").
						FontSize(cds.TextCaption).
						TextColor(pal.TextMuted).
						SingleLine()
					cds.IconView(c, "chevron-down", cds.IconSizeSM, pal.TextMuted.Alpha(0.5))
					return
				}
				ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Grow(1).MinWidth(0).Children(func() {
					if activePID != "" {
						cds.BrandIcon(c, pal, cds.IconSizeMD, activePID, activeProvName, activeLabel)
					} else {
						cds.IconView(c, "model", cds.IconSizeSM, pal.TextSecondary)
					}
					ui.Text(c, activeLabel).
						FontSize(cds.TextFootnote).
						FontWeight(500).
						TextColor(pal.TextPrimary).
						SingleLine().
						MinWidth(0).
						Shrink(1)
					if activeProvName != "" {
						ui.Row(c).
							Height(20).
							Padding(0, 6).
							Radius(cds.RadiusBtnXS).
							Background(pal.SurfaceHover).
							AlignItems(ui.Center).
							Shrink(0).
							Children(func() {
								ui.Text(c, activeProvName).
									FontSize(cds.TextMicro).
									TextColor(pal.TextMuted).
									SingleLine()
							})
					}
				})
				cds.IconView(c, "chevron-down", cds.IconSizeSM, pal.TextMuted)
			})

			if hasOptions && trigger.Clicked() {
				s.defaultImageModelOpen = !s.defaultImageModelOpen
			}

			if s.defaultImageModelOpen && hasOptions {
				winW, winH := c.Size()
				panelW := max(float32(300), trigger.Bounds().W)
				if winW > 0 {
					panelW = min(panelW, max(float32(220), winW-cds.Space4))
				}
				maxH := float32(320)
				if winH > 0 {
					maxH = min(maxH, max(float32(180), winH-cds.Space8))
				}
				ui.PopoverBase(c, trigger, &s.defaultImageModelOpen, func(panel ui.Element) {
					panel.Width(panelW).
						MaxHeight(maxH).
						Margin(4, 0, 4, 0).
						Radius(12).
						Background(pal.Surface3).
						Border(1, pal.BorderStrong).
						Shadow(0, 12, 32, 0, pal.ShadowLG).
						Clip().
						Label("默认生图模型列表")
					ui.Scroll(c).
						FillWidth().
						Grow(1).
						MinHeight(0).
						Padding(6).
						Gap(2).
						Children(func() {
							autoSel := activeVal == ""
							autoRow := ui.ButtonBase(c).
								FillWidth().
								Height(34).
								Padding(0, 10).
								Radius(cds.RadiusBtn).
								Justify(ui.SpaceBetween).
								AlignItems(ui.Center).
								Gap(cds.Space2).
								Label("自动选择").
								Checked(autoSel)
							autoBg := ui.Transparent
							if autoRow.Pressed() {
								autoBg = pal.SurfacePressed
							} else if autoRow.Hovered() {
								autoBg = pal.SurfaceHover
							} else if autoSel {
								autoBg = pal.BrandSubtle
							}
							autoRow.Background(autoBg).Children(func() {
								ui.Text(c, "自动选择").FontSize(cds.TextFootnote).FontWeight(boolWeight(autoSel)).TextColor(pal.TextPrimary).SingleLine()
								if autoSel {
									cds.IconView(c, "check", cds.IconSizeSM, pal.Brand)
								}
							})
							if autoRow.Clicked() {
								s.defaultImageModelOpen = false
								if a.settingsSave(provider.DefaultImageModelSetting, "") {
									s.defaultImageModel = ""
								}
							}

							lastPID := ""
							for i, opt := range options {
								c.Key(i)
								if opt.ProviderID != lastPID {
									lastPID = opt.ProviderID
									ui.Row(c).
										FillWidth().
										Padding(10, 8, 4, 8).
										AlignItems(ui.Center).
										Children(func() {
											ui.Text(c, opt.ProviderName).
												FontSize(cds.TextMicro).
												FontWeight(600).
												TextColor(pal.TextMuted).
												SingleLine()
										})
								}
								isSelected := opt.Value == activeVal
								row := ui.ButtonBase(c).
									FillWidth().
									Height(34).
									Padding(0, 10).
									Radius(cds.RadiusBtn).
									Justify(ui.SpaceBetween).
									AlignItems(ui.Center).
									Gap(cds.Space2).
									Label(opt.ModelID).
									Checked(isSelected).
									Disabled(!opt.Usable)
								rowBg := ui.Transparent
								switch {
								case !opt.Usable:
									row.Opacity(0.45)
								case row.Pressed():
									rowBg = pal.SurfacePressed
								case row.Hovered():
									rowBg = pal.SurfaceHover
								case isSelected:
									rowBg = pal.BrandSubtle
								}
								row.Background(rowBg).Children(func() {
									ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Grow(1).MinWidth(0).Children(func() {
										cds.BrandIcon(c, pal, cds.IconSizeMD, opt.ProviderID, opt.ProviderName, opt.ModelID)
										ui.Text(c, opt.ModelID).
											FontSize(cds.TextFootnote).
											FontWeight(boolWeight(isSelected)).
											TextColor(pal.TextPrimary).
											SingleLine().
											MinWidth(0).
											Shrink(1)
									})
									if isSelected {
										cds.IconView(c, "check", cds.IconSizeSM, pal.Brand)
									}
								})
								if opt.Usable && row.Clicked() {
									s.defaultImageModelOpen = false
									if a.settingsSave(provider.DefaultImageModelSetting, opt.Value) {
										s.defaultImageModel = opt.Value
									}
								}
							}
						})
				})
			}
		})
}

func (a *App) renderCompactProviderCard(
	c *ui.Context,
	pal cds.Palette,
	grow bool,
	brandHints []string,
	title, sub, badgeText string,
	badgeTone cds.Tone,
	onEdit, onDelete func(),
	prefixControl func(),
) ui.Element {
	card := cds.SurfaceCard(c, pal, cds.RadiusPanel).
		Padding(cds.Space3, cds.Space4).
		Gap(cds.Space2)
	if grow {
		card.Grow(1).MinWidth(0)
	} else {
		card.FillWidth()
	}
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
			ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
				if prefixControl != nil {
					prefixControl()
				}
				ui.Box(c).
					Size(32, 32).
					Radius(cds.RadiusBtn).
					Background(pal.Surface1).
					Border(1, pal.Border).
					Center().
					Shrink(0).
					Children(func() {
						cds.BrandIcon(c, pal, cds.IconSizeMD, brandHints...)
					})
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, title).
						FontSize(cds.TextFootnote).
						FontWeight(600).
						TextColor(pal.TextPrimary).
						SingleLine()
					ui.Text(c, sub).
						FontSize(cds.TextMicro).
						TextColor(pal.TextMuted).
						SingleLine()
				})
			})
			ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
				if badgeText != "" {
					cds.Badge(c, pal, badgeText, badgeTone)
				}
				if onEdit != nil {
					if cds.IconButton(c, pal, "edit", "编辑 "+title, false).Clicked() {
						onEdit()
					}
				}
				if onDelete != nil {
					if cds.IconButtonDanger(c, pal, "trash", "删除 "+title).Clicked() {
						onDelete()
					}
				}
			})
		})
	})
	return card
}

func subscriptionName(p provider.ProviderInfo) string {
	if p.IsCodexOAuth() {
		return "OpenAI Codex"
	}
	return ""
}

func (a *App) oauthAccountStatus(p provider.ProviderInfo) (string, string, cds.Tone) {
	s := &a.settings
	account := p.AccountLabel
	connecting := s.codexLoginBusy(p.ID)
	connected := p.Configured
	if connecting {
		return account, "等待授权", cds.ToneWarning
	}
	if connected {
		return account, "已登录", cds.ToneSuccess
	}
	return account, "未登录", cds.ToneNeutral
}

func (a *App) renderOAuthManager(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	title := s.oauthManager
	var providers []provider.ProviderInfo
	for _, p := range s.providers {
		if subscriptionName(p) == title {
			providers = append(providers, p)
		}
	}
	add := a.startNewCodexOAuthProvider
	open := true
	cds.ModalShellSized(c, pal, &open, title+" 账号", 480, 420, func() {
		ui.Scroll(c).FillWidth().MaxHeight(245).Shrink(1).Children(func() {
			if len(providers) == 0 {
				settingsText(c, pal, "尚未添加账号")
			}
			ui.Column(c).FillWidth().Dividers(1, pal.Border).Children(func() {
				for _, p := range providers {
					c.Key(p.ID)
					name := oauthProviderDisplayName(p)
					account, status, tone := a.oauthAccountStatus(p)
					sub := fmt.Sprintf("%d 个模型", providerModelCount(p))
					if account != "" && !strings.Contains(name, account) {
						sub = account + " · " + sub
					}
					ui.Row(c).FillWidth().Padding(cds.Space2, 0).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
						ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Text(c, name).
								FontSize(cds.TextCaption).
								FontWeight(500).
								TextColor(pal.TextPrimary).
								SingleLine()
							ui.Text(c, sub).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
						})
						ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
							cds.Badge(c, pal, status, tone)
							if cds.IconButton(c, pal, "edit", "编辑 "+name, false).Clicked() {
								a.startEditProvider(p)
							}
							if cds.IconButtonDanger(c, pal, "trash", "删除 "+name).Disabled(s.busy["remove-provider:"+p.ID] || s.busy["save-provider"]).Clicked() {
								s.confirm = "delete"
								s.confirmID = p.ID
							}
						})
					})
				}
			})
		})
		ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
			if settingsIconAction(c, pal, "user-plus", "添加账号", cds.ButtonPrimary, a.deps.Providers == nil) {
				add()
			}
		})
	})
	if !open {
		s.oauthManager = ""
	}
}

func (a *App) renderOAuthLoginModule(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	w, _ := c.Size()
	twoCol := w == 0 || w >= 860

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
			ui.Text(c, "OAuth 登录").
				FontSize(cds.TextHeading).
				FontWeight(600).
				TextColor(pal.TextPrimary).
				Role(ui.RoleHeading).
				Level(2)

		})

		renderCards := func() {
			for _, title := range []string{"OpenAI Codex"} {
				count := 0
				for _, p := range s.providers {
					if subscriptionName(p) == title {
						count++
					}
				}
				c.Key("oauth:" + title)
				card := ui.ButtonBase(c).FillWidth().Height(60).Padding(0, cds.Space3).AlignItems(ui.Center).Gap(cds.Space2).Label("编辑 " + title)
				bg := pal.Surface1
				if card.Hovered() {
					bg = pal.SurfaceHover
				}
				card.Background(bg).Border(1, pal.Border).Radius(cds.RadiusPanel).Children(func() {
					cds.BrandIcon(c, pal, cds.IconSizeMD, title)
					ui.Text(c, title).Grow(1).MinWidth(0).SingleLine().FontSize(cds.TextFootnote).FontWeight(600).TextColor(pal.TextPrimary)
					ui.Text(c, fmt.Sprintf("%d 个账号", count)).SingleLine().FontSize(cds.TextMicro).TextColor(pal.TextMuted)
					cds.IconView(c, "chevron-right", cds.IconSizeXS, pal.TextMuted)
				})
				if card.Clicked() {
					s.oauthManager = title
				}
			}
		}

		if twoCol {
			ui.Grid(c).Columns(2).FillWidth().Gap(cds.Space3).Children(renderCards)
		} else {
			ui.Column(c).FillWidth().Gap(cds.Space3).Children(renderCards)
		}
	})
}

func (a *App) settingsModels(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	a.renderDefaultModelSetting(c, pal)
	a.renderDefaultImageModelSetting(c, pal)
	a.renderDefaultVisionModelSetting(c, pal)
	cds.Divider(c, pal)

	a.renderOAuthLoginModule(c, pal)

	var apiKeyProviders []provider.ProviderInfo
	var oauthProviders []provider.ProviderInfo
	for _, p := range s.providers {
		if p.IsOAuth() {
			oauthProviders = append(oauthProviders, p)
			continue
		}
		apiKeyProviders = append(apiKeyProviders, p)
	}

	w, _ := c.Size()
	twoCol := w == 0 || w >= 860

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space3).Children(func() {
			ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
				ui.Text(c, "API Key 供应商").
					FontSize(cds.TextHeading).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					Role(ui.RoleHeading).
					Level(2)

			})
			if a.deps.Providers != nil {
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Children(func() {
					if settingsIconAction(c, pal, "plus", "添加供应商", cds.ButtonSecondary, false) {
						a.startNewProvider()
					}
				})
			}
		})

		if a.deps.Providers == nil {
			cds.SurfaceCard(c, pal, cds.RadiusPanel).FillWidth().Padding(cds.Space3, cds.Space4).Children(func() {
				settingsEmptyState(c, pal, "供应商服务不可用", "", nil)
			})
		} else if len(apiKeyProviders) == 0 {
			cds.SurfaceCard(c, pal, cds.RadiusPanel).FillWidth().Padding(cds.Space3, cds.Space4).Children(func() {
				settingsEmptyState(c, pal, "暂无供应商", "添加供应商", a.startNewProvider)
			})
		} else {
			moveFrom, moveTo := -1, -1
			renderAPIKeyCard := func(i int, p provider.ProviderInfo, grow bool) {
				c.Key("provider:" + p.ID)
				title := strings.TrimSpace(p.Name)
				if title == "" {
					title = p.ID
				}
				modelCount := providerModelCount(p)
				imgCount := len(p.ImageModels)
				sub := p.ID
				switch {
				case modelCount > 0 && imgCount > 0:
					sub = fmt.Sprintf("%s · %d 对话 · %d 生图", p.ID, modelCount, imgCount)
				case modelCount > 0:
					sub = fmt.Sprintf("%s · %d 个模型", p.ID, modelCount)
				case imgCount > 0:
					sub = fmt.Sprintf("%s · %d 生图模型", p.ID, imgCount)
				}
				badgeText, badgeTone := "未配置", cds.ToneNeutral
				switch {
				case !p.Enabled:
					badgeText, badgeTone = "已停用", cds.ToneNeutral
				case p.Configured:
					badgeText, badgeTone = "已配置", cds.ToneSuccess
				}
				card := a.renderCompactProviderCard(
					c, pal, grow, providerBrandHints(p), title, sub, badgeText, badgeTone,
					func() { a.startEditProvider(p) },
					func() {
						s.confirm = "delete"
						s.confirmID = p.ID
					},
					func() {
						settingsGripHandle(c, pal, "拖拽调整供应商顺序", "拖拽调整供应商顺序："+title)
					},
				)
				if from, to, ok := handleRowDragReorder(card, pal, i, providerDragPayload{Index: i}, func(v providerDragPayload) int { return v.Index }); ok {
					moveFrom, moveTo = from, to
				}
			}

			if twoCol {
				ui.Grid(c).Columns(2).FillWidth().Gap(cds.Space3).Children(func() {
					for i, p := range apiKeyProviders {
						renderAPIKeyCard(i, p, false)
					}
				})
			} else {
				ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
					for i, p := range apiKeyProviders {
						renderAPIKeyCard(i, p, false)
					}
				})
			}

			if moveFrom >= 0 {
				reorderedAPI := reorderSlice(append([]provider.ProviderInfo(nil), apiKeyProviders...), moveFrom, moveTo)
				reordered := make([]provider.ProviderInfo, 0, len(reorderedAPI)+len(oauthProviders))
				reordered = append(reordered, reorderedAPI...)
				reordered = append(reordered, oauthProviders...)
				ids := make([]string, len(reordered))
				for idx, item := range reordered {
					ids[idx] = item.ID
				}
				s.providers = reordered
				if err := a.deps.Providers.Reorder(ids); err != nil {
					s.setCategoryError(settingsCatModels, "调整供应商顺序失败："+err.Error())
					a.settingsProviders()
				} else {
					s.clearCategoryError()
					a.settingsProviders()

				}
			}
		}
	})

	if s.draftPending && !s.editing && a.deps.Providers != nil {
		cds.SurfaceCard(c, pal, cds.RadiusBtn).
			FillWidth().
			Padding(cds.Space2, cds.Space3).
			Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space3).Children(func() {
					ui.Text(c, "存在未保存草稿").
						FontSize(cds.TextCaption).
						TextColor(pal.TextPrimary)
					ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
						if settingsButton(c, pal, "继续编辑", cds.ButtonSecondary, false) {
							s.restoreKeyDraft()
							s.editing = true
							s.draftPending = false
						}
						if settingsButton(c, pal, "丢弃", cds.ButtonGhostDanger, false) {
							a.discardProviderDraft()
						}
					})
				})
			})
	}

}

func (a *App) settingsInstructions(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	cds.SettingsSectionWithHelp(c, pal, "全局指令", "对应数据目录下的 USER.md，对所有包子生效。", nil, func() {
		if a.deps.Dir == "" {
			settingsEmptyState(c, pal, "数据目录不可用，无法编辑全局指令。", "", nil)
			return
		}
		ui.Column(c).FillWidth().Padding(cds.Space2, 0).Gap(cds.Space3).Children(func() {
			ui.TextArea(c, &s.instructions).FillWidth().Height(220)
			ui.Row(c).FillWidth().Justify(ui.End).AlignItems(ui.Center).Gap(cds.Space3).Children(func() {
				if s.instructions != s.savedInstructions {
					settingsText(c, pal, "有未保存的指令")
				}
				if cds.IconAction(c, pal, "save", "保存指令", cds.ButtonPrimary, cds.ButtonMD).Clicked() {
					err := a.saveGlobalInstructions(s.instructions)
					if err != nil {
						s.setCategoryError(settingsCatInstructions, "保存指令失败："+err.Error())
					} else {
						s.clearCategoryError()
						s.savedInstructions = s.instructions
						a.Notify("指令已保存")
					}
				}
			})
		})
	})

	a.renderSettingsShortcuts(c, pal)
}

func (a *App) saveGlobalInstructions(value string) error {
	if err := writeFileAtomic0600(filepath.Join(a.deps.Dir, "USER.md"), []byte(value)); err != nil {
		return err
	}
	a.settings.instructions = value
	a.settings.savedInstructions = value
	return nil
}

func (a *App) renderProviderKeyVisibilityButton(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	eyeIcon := "eye"
	eyeTip := "显示密钥"
	if s.keyVisible {
		eyeIcon = "eye-off"
		eyeTip = "隐藏密钥"
	}
	if cds.IconButton(c, pal, eyeIcon, eyeTip, s.keyVisible).Clicked() {
		a.toggleProviderKey()
	}
}

func appUpdateVersionLabel(ver string) string {
	v := strings.TrimSpace(ver)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		return v
	}
	return "v" + v
}

func (a *App) maybeStartSilentUpdateCheck(c *ui.Context) {
	s := &a.settings
	if s.appUpdateStartupChecked || a.deps.CheckAppUpdate == nil {
		return
	}
	s.appUpdateStartupChecked = true
	a.checkAppUpdate(c, true)
}

func (a *App) checkAppUpdate(c *ui.Context, silent bool) {
	s := &a.settings
	if a.deps.CheckAppUpdate == nil || s.appUpdateChecking || s.appUpdateInstalling {
		return
	}
	s.appUpdateChecking = true
	if !silent {
		s.appUpdateStatus = ""
	}
	a.settingsJob(c, "app-update-check", func() func() {
		res, err := a.deps.CheckAppUpdate(context.Background())
		return func() {
			s.appUpdateChecking = false
			if err != nil {
				if !silent {
					s.appUpdateStatus = "检查失败：" + err.Error()
					a.Notify("检查更新失败")
				}
				return
			}
			if res == nil || (!res.Available && strings.TrimSpace(res.Version) == "") {
				if !s.appUpdateReady {
					s.appUpdate = nil
				}
				if !silent {
					switch {
					case res != nil && res.Disabled:
						s.appUpdateStatus = "当前构建未启用在线更新"
						a.Notify("当前构建未启用在线更新")
					case res != nil && res.Unconfigured:
						s.appUpdateStatus = "暂未发布在线更新源"
						a.Notify("暂未发布在线更新源")
					default:
						s.appUpdateStatus = "当前已是最新版本"
						a.Notify("当前已是最新版本")
					}
				}
				return
			}
			res.Available = true
			s.appUpdate = res
			s.appUpdateReady = false
			ver := appUpdateVersionLabel(res.Version)
			s.appUpdateStatus = "发现新版本 " + ver
			if !silent {
				a.Notify("发现新版本 " + ver)
			}
		}
	})
}

func (a *App) installAppUpdate(c *ui.Context) {
	s := &a.settings
	res := s.appUpdate
	if res == nil || !res.Available || s.appUpdateInstalling {
		return
	}
	if res.Install == nil && res.InstallWithProgress == nil {
		return
	}
	s.appUpdateInstalling = true
	s.appUpdateProgress = ""
	s.appUpdateStatus = "正在下载并安装更新…"
	services := c.Services()
	a.settingsJob(c, "app-update-install", func() func() {
		var err error
		if res.InstallWithProgress != nil {
			lastPct := -1
			err = res.InstallWithProgress(context.Background(), func(downloaded, total int64) {
				if total <= 0 {
					return
				}
				pct := int((downloaded * 100) / total)
				if pct > 100 {
					pct = 100
				}
				if pct == lastPct || (pct < 100 && pct-lastPct < 5) {
					return
				}
				lastPct = pct
				a.postSettingsResult(services, settingsResult{apply: func() {
					if s.appUpdateInstalling {
						s.appUpdateProgress = fmt.Sprintf("正在下载 %d%%…", pct)
						s.appUpdateStatus = s.appUpdateProgress
					}
				}})
			})
		} else {
			err = res.Install(context.Background())
		}
		return func() {
			s.appUpdateInstalling = false
			s.appUpdateProgress = ""
			if err != nil {
				s.appUpdateStatus = "安装更新失败：" + err.Error()
				a.Notify("安装更新失败")
				return
			}
			s.appUpdateReady = true
			s.appUpdate = nil
			s.appUpdateStatus = "更新已就绪，重启应用生效"
			a.Notify("更新已就绪，重启糖包生效")
		}
	})
}

func (a *App) relaunchForUpdate() {
	if a.deps.RelaunchApp == nil {
		return
	}
	if err := a.deps.RelaunchApp(); err != nil {
		a.settings.appUpdateStatus = "重启失败：" + err.Error()
		a.Notify("重启应用失败")
	}
}

func (a *App) settingsAbout(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	version := a.deps.Version
	if version == "" {
		version = "0.1.0"
	}
	cds.SettingsSection(c, pal, "关于糖包", "", func() {
		cds.SettingRow(c, pal, "版本与热更新", version, func() {
			ui.Row(c).AlignItems(ui.Center).Wrap().Gap(cds.Space2).Children(func() {
				if s.appUpdateStatus != "" {
					statusColor := pal.TextMuted
					if s.appUpdateReady {
						statusColor = pal.Success
					} else if s.appUpdate != nil && s.appUpdate.Available {
						statusColor = pal.Brand
					}
					ui.Text(c, s.appUpdateStatus).
						FontSize(cds.TextCaption).
						TextColor(statusColor).
						SingleLine()
				}
				if s.appUpdateReady {
					if settingsIconAction(c, pal, "rotate-ccw", "立即重启", cds.ButtonPrimary, a.deps.RelaunchApp == nil) {
						a.relaunchForUpdate()
					}
				} else if s.appUpdate != nil && s.appUpdate.Available && s.appUpdate.Version != "" && (s.appUpdate.Install != nil || s.appUpdate.InstallWithProgress != nil) {
					lbl := "下载并安装 " + appUpdateVersionLabel(s.appUpdate.Version)
					if s.appUpdateInstalling {
						if s.appUpdateProgress != "" {
							lbl = s.appUpdateProgress
						} else {
							lbl = "正在安装…"
						}
					}
					if settingsIconAction(c, pal, "download", lbl, cds.ButtonPrimary, s.appUpdateInstalling) {
						a.installAppUpdate(c)
					}
				}
				checkLbl := "检查更新"
				if s.appUpdateChecking {
					checkLbl = "检查中…"
				}
				if settingsIconAction(c, pal, "refresh", checkLbl, cds.ButtonSecondary, s.appUpdateChecking || s.appUpdateInstalling || a.deps.CheckAppUpdate == nil) {
					a.checkAppUpdate(c, false)
				}
			})
		})
		if s.appUpdate != nil && s.appUpdate.Available && strings.TrimSpace(s.appUpdate.Notes) != "" {
			ui.Box(c).FillWidth().Padding(cds.Space2, cds.Space3).Radius(cds.RadiusBtn).Background(pal.Surface0).Border(1, pal.Border).Children(func() {
				ui.Text(c, strings.TrimSpace(s.appUpdate.Notes)).
					FontSize(cds.TextMicro).
					LineHeight(1.45).
					TextColor(pal.TextSecondary).
					MaxLines(4).
					Ellipsis("…")
			})
		}
		cds.SettingRow(c, pal, "构建口径", "原生桌面构建", nil)
		logDir := a.deps.LogDir
		if logDir == "" {
			logDir = "不可用"
		}
		cds.SettingRow(c, pal, "日志目录", logDir, nil)
		dataDir := a.deps.Dir
		if dataDir == "" {
			dataDir = "不可用"
		}
		cds.SettingRow(c, pal, "数据目录", dataDir, nil)
		cds.SettingRow(c, pal, "开源与第三方", "使用开源组件；许可及版权归原开发者所有。", nil)
	})
}

func (a *App) renderSettingsShortcuts(c *ui.Context, pal cds.Palette) {
	catalog := GlobalShortcutCatalog()
	cds.SettingsSectionWithHelp(c, pal, "快捷键参考", "按 Ctrl+/ 或 F1 可随时打开快捷键速查浮层。", nil, func() {
		if len(catalog) == 0 {
			settingsEmptyState(c, pal, "暂无快捷键配置。", "", nil)
			return
		}
		var lastCat ShortcutScope
		for _, spec := range catalog {
			if spec.Category != lastCat {
				lastCat = spec.Category
				ui.Row(c).FillWidth().Padding(cds.Space2, 0, cds.Space1, 0).AlignItems(ui.Center).Children(func() {
					ui.Text(c, string(spec.Category)).
						FontSize(cds.TextMicro).
						FontWeight(600).
						TextColor(pal.TextMuted).
						SingleLine()
				})
			}
			cds.SettingRow(c, pal, spec.Title, "", func() {
				cds.Badge(c, pal, spec.Keys, cds.ToneNeutral)
				if spec.AltKeys != "" {
					cds.Badge(c, pal, spec.AltKeys, cds.ToneNeutral)
				}
			})
		}
	})
}
