package nativeui

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"github.com/egoist/mygo/ui"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/acphost"
	"tangbao/internal/provider"
	"tangbao/internal/storage"
	"time"
)

type settingsResult struct {
	name  string
	apply func()
}

type settingsCategoryMeta struct {
	label string
	icon  string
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
		var b []byte
		var err error
		if a.deps.Memory != nil {
			var text string
			text, err = a.deps.Memory.ReadUser()
			b = []byte(text)
		} else {
			b, err = os.ReadFile(filepath.Join(a.deps.Dir, "USER.md"))
		}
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

func settingsPageHeader(c *ui.Context, pal cds.Palette, title string) {
	ui.Text(c, title).
		FontSize(cds.TextBody).
		FontWeight(600).
		TextColor(pal.TextPrimary).
		Role(ui.RoleHeading).
		Level(1)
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
					LineHeight(cds.LineHeightUI).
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
					settingsPageHeader(c, pal, meta.label)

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
