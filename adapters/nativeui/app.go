package nativeui

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/events"
)

const (
	notifyDuration        = 3 * time.Second
	eventCoalesceInterval = 8 * time.Millisecond
	settingSaveDebounce   = 250 * time.Millisecond
	codeHostRPCTimeout    = 5 * time.Second
)

// App owns the native UI shell state machine, runtime dependencies, event bus
// marshaling, theme persistence, and view state roots for Tangbao.
// App must never store ui.Element or *ui.Context across frames.
type App struct {
	quoteFocus         *string
	win                *mygo.Window
	deps               Deps
	workspace          cds.Workspace
	sidebarCollapsed   bool
	sidebarWidth       float32
	settingsOpen       bool
	settingsCloseHooks []func()
	commandOpen        bool
	commandQuery       string
	shortcutsOpen      bool
	botComposerHandle  ui.Handle
	codeComposerHandle ui.Handle
	themeMode           int
	lastDark            bool
	lastDarkValid       bool
	lastSyncedTermTheme terminalThemeStamp
	chatWidth          cds.ChatWidth
	accentHex          string
	accentColor        ui.Color
	accentCustomOpen   bool
	themeObserver      func(string)
	zoomFactor         float32

	bot            botState
	code           codeState
	settings       settingsState
	settingsVision settingsVisionState
	topbarSettings map[string]any

	mu                  sync.RWMutex
	started             bool
	closed              bool
	cachedThemeValid    bool
	cachedThemeDark     bool
	cachedThemeAccent   string
	cachedPalette       cds.Palette
	cachedUITheme       *ui.Theme
	eventHandlers       []func(events.Event) bool
	commandHandlers     []func(id string) bool
	closers             []func()
	pendingToasts       []string
	eventQueue          []events.Event
	eventTimer          *time.Timer
	eventFlushScheduled bool
	eventCoalesceWindow time.Duration
	dispatchUI          func(func())

	settingWriteMu        sync.Mutex
	settingMu             sync.Mutex
	pendingSettings       map[string]any
	settingTimer          *time.Timer
	settingDebounceWindow time.Duration
}

// NewApp constructs the native UI App bound to the host-provided Deps.
func NewApp(deps Deps) *App {
	a := &App{
		deps:       deps,
		workspace:  cds.WorkspaceChat,
		themeMode:  int(cds.ThemeAuto),
		chatWidth:  cds.ChatWidthMedium,
		zoomFactor: 1.0,
	}
	a.initCodeMaps()
	a.AddEventHandler(a.onCodeEvent)
	a.AddEventHandler(a.onADECardEvent)
	return a
}

// SetThemeObserver registers a callback for the persisted window theme.
func (a *App) SetThemeObserver(fn func(string)) {
	a.mu.Lock()
	a.themeObserver = fn
	a.mu.Unlock()
}

// AddSettingsCloseHook registers a callback invoked when settings closes.
func (a *App) AddSettingsCloseHook(fn func()) {
	if fn == nil {
		return
	}
	a.mu.Lock()
	if !a.closed {
		a.settingsCloseHooks = append(a.settingsCloseHooks, fn)
	}
	a.mu.Unlock()
}

// SetSettingsOpen updates the settings modal and runs close hooks once per transition.
func (a *App) SetSettingsOpen(open bool) {
	a.mu.Lock()
	wasOpen := a.settingsOpen
	a.settingsOpen = open
	if !open {
		a.accentCustomOpen = false
	}
	var hooks []func()
	if wasOpen && !open && len(a.settingsCloseHooks) > 0 {
		hooks = make([]func(), len(a.settingsCloseHooks))
		copy(hooks, a.settingsCloseHooks)
	}
	a.mu.Unlock()

	if !wasOpen && open {
		a.invalidateSkillCaches()
	}
	for _, hook := range hooks {
		if hook != nil {
			hook()
		}
	}
}

// AttachWindow binds the live MyGo window so background callbacks marshal UI
// state mutations through win.Update. Passing nil detaches the window.
func (a *App) AttachWindow(win *mygo.Window) {
	a.mu.Lock()
	a.win = win
	a.mu.Unlock()
}

func (a *App) hasAttachedWindow() bool {
	a.mu.RLock()
	has := a.win != nil || a.dispatchUI != nil
	a.mu.RUnlock()
	return has
}

// Start initializes the event bus sink and loads initial shell settings such
// as the persisted theme mode. Calling Start more than once is a no-op.
func (a *App) Start() {
	a.mu.Lock()
	if a.started || a.closed {
		a.mu.Unlock()
		return
	}
	a.started = true
	a.mu.Unlock()

	if a.deps.Events != nil {
		a.deps.Events.SetSink(a.onEvent)
	}

	a.loadShellSettings(true)
}

func (a *App) loadShellSettings(applyThemeSource bool) {
	a.mu.RLock()
	mode := a.themeMode
	a.mu.RUnlock()
	accentHex := ""
	chatWidth := cds.ChatWidthMedium
	sidebarWidth := float32(0)
	botRightPct := float32(0)
	codeRightPct := float32(0)
	zoomFactor := float32(1.0)
	showProcess := false
	var companionOrder []string
	if a.deps.LoadSettings != nil {
		if cfg, err := a.deps.LoadSettings(); err == nil && cfg != nil {
			a.readTopbarSettings(cfg)
			a.settingsInitVision(cfg)
			chatWidth = cds.ParseChatWidth(cfg["chatWidth"])
			sidebarWidth = parseSidebarWidth(cfg["native.ui.sidebarWidth"])
			botRightPct = parseSplitPercent(cfg["native.ui.botRightPercent"], 15, 65)
			codeRightPct = parseSplitPercent(cfg["native.ui.codeRightPercent"], 15, 70)
			companionOrder = parseStringListSetting(cfg["native.ui.companionOrder"])
			if rawShow, ok := cfg["bot.showProcess"].(bool); ok {
				showProcess = rawShow
			}
			if raw, ok := cfg["theme"]; ok {
				mode = parseThemeMode(raw)
			}
			if rawAccent, ok := cfg["accentColor"].(string); ok {
				if _, norm, okHex := cds.ParseAccentHex(rawAccent); okHex {
					accentHex = norm
				}
			}
			if rawZoom, ok := cfg["uiZoom"]; ok {
				if z, ok := parseUIZoom(rawZoom); ok {
					zoomFactor = z
				}
			}
		}
	}
	a.runOnUI(func() {
		a.mu.Lock()
		a.themeMode = mode
		a.chatWidth = chatWidth
		if zoomFactor > 0 {
			a.zoomFactor = clampUIZoom(zoomFactor)
		}
		obs := a.themeObserver
		a.mu.Unlock()

		a.bot.showProcess = showProcess
		if sidebarWidth > 0 {
			a.sidebarWidth = sidebarWidth
		}
		if botRightPct > 0 {
			a.bot.drawerPercent = botRightPct
			a.bot.drawerMainPct = 100 - botRightPct
		}
		if codeRightPct > 0 {
			a.code.splitPercent = 100 - codeRightPct
		}
		if len(companionOrder) > 0 {
			a.bot.companionOrder = companionOrder
			a.applyCompanionOrder()
		}
		if accentHex != "" {
			a.applyAccentHex(accentHex, false)
		}
		themeVal := themeSettingValue(mode)
		if applyThemeSource {
			mygo.Theme.SetSource(mygo.ThemeSource(themeVal))
		}
		if obs != nil {
			obs(themeVal)
		}
	})
}

var uiZoomPresets = []float32{0.80, 0.90, 1.00, 1.10, 1.20}

func clampUIZoom(z float32) float32 {
	if z <= 0 {
		return 1.0
	}
	minZ := uiZoomPresets[0]
	maxZ := uiZoomPresets[len(uiZoomPresets)-1]
	if z < minZ {
		return minZ
	}
	if z > maxZ {
		return maxZ
	}
	return z
}

func parseUIZoom(v any) (float32, bool) {
	switch val := v.(type) {
	case float32:
		return clampUIZoom(val), true
	case float64:
		return clampUIZoom(float32(val)), true
	case int:
		return clampUIZoom(float32(val)), true
	case int64:
		return clampUIZoom(float32(val)), true
	case json.Number:
		if f, err := val.Float64(); err == nil {
			return clampUIZoom(float32(f)), true
		}
	case string:
		s := strings.TrimSpace(strings.TrimSuffix(val, "%"))
		if f, err := strconv.ParseFloat(s, 32); err == nil {
			if f > 10.0 {
				f /= 100.0
			}
			return clampUIZoom(float32(f)), true
		}
	}
	return 1.0, false
}

func (a *App) uiZoom() float32 {
	a.mu.RLock()
	z := a.zoomFactor
	a.mu.RUnlock()
	if z <= 0 {
		return 1.0
	}
	return z
}

func (a *App) setUIZoom(z float32) {
	clamped := clampUIZoom(z)
	a.mu.Lock()
	a.zoomFactor = clamped
	a.mu.Unlock()
	_ = a.settingsSave("uiZoom", clamped)
	a.runOnUI(func() {})
}

func parseSplitPercent(v any, minVal, maxVal float32) float32 {
	var f float64
	switch val := v.(type) {
	case float32:
		f = float64(val)
	case float64:
		f = val
	case int:
		f = float64(val)
	case int64:
		f = float64(val)
	case json.Number:
		parsed, err := val.Float64()
		if err != nil {
			return 0
		}
		f = parsed
	default:
		return 0
	}
	pct := float32(f)
	if pct <= 0 || pct >= 100 {
		return 0
	}
	if pct < minVal {
		pct = minVal
	}
	if pct > maxVal {
		pct = maxVal
	}
	return pct
}

func parseStringListSetting(v any) []string {
	switch list := v.(type) {
	case []string:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(list))
		for _, raw := range list {
			if s, ok := raw.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	}
	return nil
}

func (a *App) stepUIZoom(delta int) {
	cur := a.uiZoom()
	if delta > 0 {
		for _, p := range uiZoomPresets {
			if p > cur+0.01 {
				a.setUIZoom(p)
				return
			}
		}
		a.setUIZoom(uiZoomPresets[len(uiZoomPresets)-1])
	} else if delta < 0 {
		for i := len(uiZoomPresets) - 1; i >= 0; i-- {
			p := uiZoomPresets[i]
			if p < cur-0.01 {
				a.setUIZoom(p)
				return
			}
		}
		a.setUIZoom(uiZoomPresets[0])
	}
}

func (a *App) resetUIZoom() {
	a.setUIZoom(1.00)
}

// Close detaches the event sink and runs view-owned teardown hooks once without
// closing host-owned runtime services. Repeated calls are safe no-ops.
func (a *App) Close() {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	if a.eventTimer != nil {
		a.eventTimer.Stop()
		a.eventTimer = nil
	}
	a.eventQueue = nil
	a.eventFlushScheduled = false
	closers := a.closers
	a.closers = nil
	a.eventHandlers = nil
	a.commandHandlers = nil
	a.settingsCloseHooks = nil
	a.pendingToasts = nil
	a.mu.Unlock()

	if a.deps.Events != nil {
		a.deps.Events.SetSink(nil)
	}

	a.FlushSettings()

	for i := len(closers) - 1; i >= 0; i-- {
		if closers[i] != nil {
			closers[i]()
		}
	}
}

// AddEventHandler registers an event handler invoked on the UI thread.
// Returning true marks the event consumed and stops propagation.
// Registered handlers persist across workspace switches and clear on Close.
func (a *App) AddEventHandler(fn func(events.Event) bool) {
	if fn == nil {
		return
	}
	a.mu.Lock()
	if !a.closed {
		a.eventHandlers = append(a.eventHandlers, fn)
	}
	a.mu.Unlock()
}

// AddCommandHandler registers a handler for view-contributed CommandPalette
// item IDs. Returning true marks the command handled.
func (a *App) AddCommandHandler(fn func(id string) bool) {
	if fn == nil {
		return
	}
	a.mu.Lock()
	if !a.closed {
		a.commandHandlers = append(a.commandHandlers, fn)
	}
	a.mu.Unlock()
}

// AddCloser registers a view-owned subscription or terminal cleanup hook to be
// executed once when App.Close runs.
func (a *App) AddCloser(fn func()) {
	if fn == nil {
		return
	}
	a.mu.Lock()
	alreadyClosed := a.closed
	if !alreadyClosed {
		a.closers = append(a.closers, fn)
	}
	a.mu.Unlock()
	if alreadyClosed {
		fn()
	}
}

// Notify shows a Chinese floating toast notification for 3 seconds.
// Safe to call from both UI and background goroutines.
func (a *App) Notify(text string) {
	msg := strings.TrimSpace(text)
	if msg == "" {
		return
	}
	a.runOnUI(func() {
		a.mu.Lock()
		if !a.closed {
			a.pendingToasts = append(a.pendingToasts, msg)
		}
		a.mu.Unlock()
	})
}

func (a *App) takePendingToasts() []string {
	a.mu.Lock()
	if len(a.pendingToasts) == 0 {
		a.mu.Unlock()
		return nil
	}
	out := a.pendingToasts
	a.pendingToasts = nil
	a.mu.Unlock()
	return out
}

// runOnUI marshals fn onto the MyGo UI thread via win.Update when a window is
// attached, or runs fn synchronously in headless tests (ui.NewTester).
func (a *App) runOnUI(fn func()) {
	if fn == nil {
		return
	}
	a.mu.RLock()
	win := a.win
	dispatchUI := a.dispatchUI
	closed := a.closed
	a.mu.RUnlock()
	if closed {
		return
	}
	if dispatchUI != nil {
		dispatchUI(func() {
			a.mu.RLock()
			isClosed := a.closed
			a.mu.RUnlock()
			if isClosed {
				return
			}
			fn()
		})
		return
	}
	if win != nil {
		win.Update(func() {
			a.mu.RLock()
			isClosed := a.closed
			a.mu.RUnlock()
			if isClosed {
				return
			}
			fn()
		})
		return
	}
	fn()
}

// runCodeHostAsync executes a CodeHost RPC with a bounded timeout.
// When a live window is attached, work runs on a background goroutine and
// onDone is marshaled back onto the UI thread via runOnUI.
// In headless tests (no attached window), work and onDone execute synchronously
// with the same bounded timeout for deterministic test behavior.
func (a *App) runCodeHostAsync(timeout time.Duration, work func(ctx context.Context) error, onDone func(err error)) {
	if work == nil {
		return
	}
	if timeout <= 0 {
		timeout = codeHostRPCTimeout
	}
	if !a.hasAttachedWindow() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := work(ctx)
		cancel()
		if onDone != nil {
			onDone(err)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := work(ctx)
		cancel()
		if onDone != nil {
			a.runOnUI(func() {
				onDone(err)
			})
		}
	}()
}

func isImmediateUIEvent(ev events.Event) bool {
	switch ev.Payload.(type) {
	case events.RunStarted, events.RunFinished, events.ApprovalRequested, events.ApprovalResolved:
		return true
	default:
		return false
	}
}

func (a *App) onEvent(ev events.Event) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	hasLiveUI := a.win != nil || a.dispatchUI != nil
	if !hasLiveUI {
		a.mu.Unlock()
		a.dispatchEvent(ev)
		return
	}
	a.eventQueue = append(a.eventQueue, ev)
	if isImmediateUIEvent(ev) {
		if a.eventTimer != nil {
			a.eventTimer.Stop()
			a.eventTimer = nil
		}
		if !a.eventFlushScheduled {
			a.eventFlushScheduled = true
			a.mu.Unlock()
			a.runOnUI(a.flushQueuedEvents)
			return
		}
		a.mu.Unlock()
		return
	}
	if a.eventTimer == nil && !a.eventFlushScheduled {
		interval := a.eventCoalesceWindow
		if interval <= 0 {
			interval = eventCoalesceInterval
		}
		a.eventTimer = time.AfterFunc(interval, a.onEventFlushTimer)
	}
	a.mu.Unlock()
}

func (a *App) onEventFlushTimer() {
	a.mu.Lock()
	a.eventTimer = nil
	if a.closed || len(a.eventQueue) == 0 || a.eventFlushScheduled {
		a.mu.Unlock()
		return
	}
	a.eventFlushScheduled = true
	a.mu.Unlock()
	a.runOnUI(a.flushQueuedEvents)
}

func (a *App) flushQueuedEvents() {
	a.mu.Lock()
	a.eventFlushScheduled = false
	if a.closed || len(a.eventQueue) == 0 {
		a.eventQueue = nil
		a.mu.Unlock()
		return
	}
	batch := a.eventQueue
	a.eventQueue = nil
	a.mu.Unlock()

	for _, ev := range batch {
		a.dispatchEvent(ev)
	}
}

func (a *App) dispatchEvent(ev events.Event) {
	a.mu.RLock()
	if a.closed || len(a.eventHandlers) == 0 {
		a.mu.RUnlock()
		return
	}
	handlers := make([]func(events.Event) bool, len(a.eventHandlers))
	copy(handlers, a.eventHandlers)
	a.mu.RUnlock()

	for _, h := range handlers {
		if h(ev) {
			return
		}
	}
}

func (a *App) setThemeMode(mode int) {
	var normalized int
	switch cds.ThemeMode(mode) {
	case cds.ThemeLight:
		normalized = int(cds.ThemeLight)
	case cds.ThemeDark:
		normalized = int(cds.ThemeDark)
	default:
		normalized = int(cds.ThemeAuto)
	}
	a.mu.Lock()
	a.themeMode = normalized
	obs := a.themeObserver
	win := a.win
	a.mu.Unlock()

	val := themeSettingValue(normalized)
	if a.deps.SaveSetting != nil {
		if err := a.deps.SaveSetting("theme", val); err != nil {
			a.Notify("保存主题设置失败")
			return
		}
	}
	mygo.Theme.SetSource(mygo.ThemeSource(val))
	if obs != nil {
		obs(val)
	}
	if win != nil {
		win.Invalidate()
	}
}

// syncAllTerminalThemes propagates light/dark and accent theme changes to every
// live embedded terminal (including hidden docks, inactive workspace tabs, and
// terminals in the non-active workspace) with O(1) cost on steady-state frames.
func (a *App) syncAllTerminalThemes(pal cds.Palette) {
	if a.lastSyncedTermTheme.synced &&
		a.lastSyncedTermTheme.dark == pal.Dark &&
		a.lastSyncedTermTheme.bg == pal.SheetBg &&
		a.lastSyncedTermTheme.brand == pal.Brand {
		return
	}
	if a.bot.term != nil {
		syncTerminalTheme(a.bot.term, pal, &a.bot.termTheme)
	}
	if a.code.term != nil {
		syncTerminalTheme(a.code.term, pal, &a.code.termTheme)
	}
	for _, tabs := range a.code.termTabsByTask {
		for _, tt := range tabs {
			if tt != nil && tt.term != nil {
				syncTerminalTheme(tt.term, pal, &tt.termTheme)
			}
		}
	}
	a.lastSyncedTermTheme = newTerminalThemeStamp(pal)
}

func parseThemeMode(raw any) int {
	s, ok := raw.(string)
	if !ok {
		return int(cds.ThemeAuto)
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "light":
		return int(cds.ThemeLight)
	case "dark":
		return int(cds.ThemeDark)
	case "system", "auto", "":
		return int(cds.ThemeAuto)
	default:
		return int(cds.ThemeAuto)
	}
}

func themeSettingValue(mode int) string {
	switch cds.ThemeMode(mode) {
	case cds.ThemeLight:
		return "light"
	case cds.ThemeDark:
		return "dark"
	default:
		return "system"
	}
}

func (a *App) accentColorValue() ui.Color {
	a.mu.RLock()
	col := a.accentColor
	a.mu.RUnlock()
	if col.A == 0 {
		return cds.ClayEmphasized
	}
	return col
}

func (a *App) accentColorHex() string {
	a.mu.RLock()
	hex := a.accentHex
	a.mu.RUnlock()
	if hex != "" {
		return hex
	}
	return cds.DefaultAccentHex
}

// saveSettingDebounced persists a setting through deps.SaveSetting, coalescing
// bursts on a background debounce timer when a live window is attached so high-
// frequency UI interactions (such as splitter drags) never block the UI thread.
func (a *App) saveSettingDebounced(key string, value any) {
	if a.deps.SaveSetting == nil {
		return
	}
	a.settingMu.Lock()
	delay := a.settingDebounceWindow
	useAsync := a.hasAttachedWindow() || delay > 0
	if !useAsync {
		a.settingMu.Unlock()
		_ = a.deps.SaveSetting(key, value)
		return
	}
	if a.pendingSettings == nil {
		a.pendingSettings = make(map[string]any)
	}
	a.pendingSettings[key] = value
	if delay <= 0 {
		delay = settingSaveDebounce
	}
	if a.settingTimer == nil {
		a.settingTimer = time.AfterFunc(delay, a.FlushSettings)
	} else {
		a.settingTimer.Reset(delay)
	}
	a.settingMu.Unlock()
}

// FlushSettings synchronously flushes any pending debounced setting writes.
// Called deterministically from App.Close so no settings are lost on exit.
func (a *App) FlushSettings() {
	a.settingWriteMu.Lock()
	defer a.settingWriteMu.Unlock()

	a.settingMu.Lock()
	if a.settingTimer != nil {
		a.settingTimer.Stop()
		a.settingTimer = nil
	}
	if len(a.pendingSettings) == 0 {
		a.settingMu.Unlock()
		return
	}
	batch := a.pendingSettings
	a.pendingSettings = nil
	a.settingMu.Unlock()

	saveFn := a.deps.SaveSetting
	if saveFn == nil {
		return
	}
	for k, v := range batch {
		_ = saveFn(k, v)
	}
}

func (a *App) resolvePalette(c *ui.Context) (cds.Palette, cds.Motion, bool) {
	pal, _, motion, dark := a.resolvePaletteAndTheme(c)
	return pal, motion, dark
}

func (a *App) resolvePaletteAndTheme(c *ui.Context) (cds.Palette, *ui.Theme, cds.Motion, bool) {
	a.mu.RLock()
	mode := cds.ThemeMode(a.themeMode)
	col := a.accentColor
	hex := a.accentHex
	if hex == "" {
		hex = cds.DefaultAccentHex
	}
	dark := false
	switch mode {
	case cds.ThemeLight:
		dark = false
	case cds.ThemeDark:
		dark = true
	default:
		if c != nil {
			dark = c.Theme().Dark
		}
	}
	if a.cachedThemeValid && a.cachedThemeDark == dark && a.cachedThemeAccent == hex && a.cachedUITheme != nil {
		pal := a.cachedPalette
		th := a.cachedUITheme
		a.mu.RUnlock()
		return pal, th, cds.EffectiveMotion(c), dark
	}
	a.mu.RUnlock()

	if col.A == 0 {
		col = cds.ClayEmphasized
	}
	pal := cds.LightPaletteWithAccent(col)
	if dark {
		pal = cds.DarkPaletteWithAccent(col)
	}
	th := cds.ThemeWithAccent(dark, col)

	a.mu.Lock()
	a.cachedThemeValid = true
	a.cachedThemeDark = dark
	a.cachedThemeAccent = hex
	a.cachedPalette = pal
	a.cachedUITheme = th
	a.mu.Unlock()
	return pal, th, cds.EffectiveMotion(c), dark
}

func (a *App) applyAccentHex(raw string, persist bool) error {
	col, norm, ok := cds.ParseAccentHex(raw)
	if !ok {
		col = cds.ClayEmphasized
		norm = cds.DefaultAccentHex
	}
	if persist && a.deps.SaveSetting != nil {
		if err := a.deps.SaveSetting("accentColor", norm); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.accentColor = col
	a.accentHex = norm
	a.mu.Unlock()
	return nil
}

func (a *App) chatWidthMode() cds.ChatWidth {
	a.mu.RLock()
	w := a.chatWidth
	a.mu.RUnlock()
	return w
}

func (a *App) chatColumn(c *ui.Context, body func()) ui.Element {
	return cds.ChatColumn(c, a.chatWidthMode(), body)
}

func (a *App) chatPadX(padX float32) float32 {
	minPad := cds.Space6
	if a.chatWidthMode() == cds.ChatWidthWide {
		minPad = cds.Space8
	}
	if padX < minPad {
		return minPad
	}
	return padX
}

func (a *App) setChatWidth(width cds.ChatWidth) {
	a.mu.Lock()
	a.chatWidth = width
	a.mu.Unlock()
	if a.deps.SaveSetting != nil {
		if err := a.deps.SaveSetting("chatWidth", width.String()); err != nil {
			a.Notify("保存对话宽度失败")
		}
	}
}
