package cds

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// ModelCapsuleConfig configures a compact pill-style model switcher capsule.
type ModelCapsuleConfig struct {
	Label            string
	Placeholder      string
	AnchorLabel      string
	Width            float32
	AnchorTarget     ui.Element
	CenterAnchor     bool
	KeepOpenOnSelect bool
	EffortLabel      string
	EffortOptions    []SelectOption
	EffortValue      string
	OnEffortSelect   func(string)
}

// ModelCapsule renders the compact capsule-style model switcher pill with
// brand logo, model label, and chevron, opening a popover selector on click.
func ModelCapsule(c *ui.Context, pal Palette, open *bool, selected string, options []SelectOption, cfg ModelCapsuleConfig) (SelectOption, bool) {
	width := cfg.Width
	if width <= 0 {
		width = 340
	}
	placeholder := cfg.Placeholder
	if placeholder == "" {
		placeholder = "默认模型"
	}
	label := cfg.Label
	if label == "" {
		label = placeholder
	}
	anchor := cfg.AnchorLabel
	if anchor == "" {
		anchor = "模型 " + label
	}
	return SelectPopover(c, pal, open, selected, options, SelectPopoverConfig{
		Compact:          true,
		ShowBrand:        true,
		Width:            width,
		TriggerLabel:     label,
		Placeholder:      placeholder,
		AnchorLabel:      anchor,
		AnchorTarget:     cfg.AnchorTarget,
		CenterAnchor:     cfg.CenterAnchor,
		KeepOpenOnSelect: cfg.KeepOpenOnSelect,
		EffortLabel:      cfg.EffortLabel,
		EffortOptions:    cfg.EffortOptions,
		EffortValue:      cfg.EffortValue,
		OnEffortSelect:   cfg.OnEffortSelect,
	})
}

// TopBar renders the 45px window-draggable top header bar directly on pal.CanvasBg,
// forming the upper Arc shell frame aligned flush with the sidebar header.
func TopBar(c *ui.Context, pal Palette, left, right func()) ui.Element {
	bar := c.TitleBar()
	leftPad := bar.Left + Space3
	rightPad := bar.Right + Space3

	row := ui.Row(c).
		FillWidth().
		Height(HeaderHeight).
		Shrink(0).
		Padding(0, rightPad, 0, leftPad).
		AlignItems(ui.Center).
		Gap(Space2).
		Background(ui.Transparent).
		DragWindow()

	row.Children(func() {
		if left != nil {
			ui.Row(c).AlignItems(ui.Center).Gap(Space2).MinWidth(0).Grow(1).Clip().Children(left)
		}
		if right != nil {
			ui.Row(c).AlignItems(ui.Center).Gap(Space2).Shrink(0).Children(right)
		}
	})
	return row
}

// TopBarFullWidth renders the 45px window-draggable shell top bar spanning the
// full window width directly on pal.CanvasBg without extra left padding so the
// far-left SidebarRailWidth slot aligns pixel-for-pixel above the sidebar rail.
func TopBarFullWidth(c *ui.Context, pal Palette, left, right func()) ui.Element {
	bar := c.TitleBar()
	leftPad := bar.Left
	rightPad := bar.Right + Space3

	row := ui.Row(c).
		FillWidth().
		Height(HeaderHeight).
		Shrink(0).
		Padding(0, rightPad, 0, leftPad).
		AlignItems(ui.Center).
		Background(ui.Transparent).
		DragWindow()

	row.Children(func() {
		if left != nil {
			ui.Row(c).AlignItems(ui.Center).MinWidth(0).Grow(1).Clip().Children(left)
		}
		if right != nil {
			ui.Row(c).AlignItems(ui.Center).Gap(Space2).Shrink(0).Children(right)
		}
	})
	return row
}

// WindowControls renders window actions without owning window state.
func WindowControls(c *ui.Context, pal Palette, maximized bool, onMin, onMax, onClose func()) ui.Element {
	return ui.Row(c).AlignItems(ui.Center).Gap(2).Shrink(0).Children(func() {
		if IconButtonSized(c, pal, "minimize", "最小化", 32, false).Clicked() && onMin != nil {
			onMin()
		}
		icon, label := "maximize", "最大化"
		if maximized {
			icon, label = "restore", "还原"
		}
		if IconButtonSized(c, pal, icon, label, 32, false).Clicked() && onMax != nil {
			onMax()
		}
		close := ui.ButtonBase(c).Size(32, 32).Radius(RadiusBtnSM).Shrink(0).Label("关闭").Tooltip("关闭")
		fg := pal.TextSecondary
		if close.Hovered() || close.Pressed() {
			close.Background(pal.DangerSubtle)
			fg = pal.Danger
		}
		close.Children(func() { IconView(c, "close", IconSizeMD, fg) })
		if close.Clicked() && onClose != nil {
			onClose()
		}
	})
}

// Chip renders a compact 24px (XS) pill chip tinted by tone.
func Chip(c *ui.Context, pal Palette, text string, tone Tone) ui.Element {
	return ChipWithIcon(c, pal, "", text, tone)
}

// ChipWithIcon renders a compact 24px (XS) pill chip with an optional 12px leading icon.
func ChipWithIcon(c *ui.Context, pal Palette, icon, text string, tone Tone) ui.Element {
	bg, border, fg := toneColors(pal, tone)
	return ui.Row(c).
		Height(ButtonHeightXS).
		MinWidth(0).
		MaxWidth(260).
		Shrink(0).
		Clip().
		Center().
		Padding(0, 8).
		Gap(Space1).
		Radius(RadiusPill).
		Background(bg).
		Border(1, border).
		Children(func() {
			if icon != "" && Icon(icon) != nil {
				IconView(c, icon, IconSizeXS, fg)
			}
			centeredLabel(c, text, TextCaption, WeightMedium, fg).MinWidth(0).Shrink(1)
		})
}

// ContextStats describes session-level context, compaction, cache, and token
// usage metrics rendered in the Bot topbar and Code status bar.
type ContextStats struct {
	Used                 int
	Window               int
	AutoCompactThreshold int  // >0 = infinite-context mode (default 80); 0 = legacy progress bar
	CompactCount         int  // number of completed compactions in this session
	Compacting           bool // true while actively compacting or about to compact
	HasContextData       bool // true once context estimate or usage has been received
	InputTokens          int  // cumulative session input tokens
	CacheReadTokens      int  // cumulative session cache read tokens
	CacheWriteTokens     int  // cumulative session cache write tokens
	HasCacheData         bool // true once at least one request reported usage
	LastInputTokens      int  // latest turn uncached input tokens
	LastCacheReadTokens  int  // latest turn cache read tokens
	LastCacheWriteTokens int  // latest turn cache write tokens
	HasLastCacheData     bool // true once the latest turn reported cacheable input
	TurnTokens           int  // current/last turn token usage
	HasUsageData         bool // true once usage data has been received
}

// TopbarStatToggles controls which topbar/statusbar stat slots are mounted.
// When a toggle is true, its slot stays mounted with concrete zero-value defaults
// so the topbar never flickers, shifts width, or renders placeholder dashes.
type TopbarStatToggles struct {
	ShowContext  bool
	ShowCacheHit bool
	ShowUsage    bool
}

// FormatCacheHitRate computes the cumulative session cache hit percentage.
func FormatCacheHitRate(input, cacheRead, cacheWrite int, hasData bool) (pct int, ok bool, label string) {
	if !hasData {
		return 0, false, "未上报"
	}
	in := maxInt(0, input)
	cr := maxInt(0, cacheRead)
	cw := maxInt(0, cacheWrite)
	denom := in + cr + cw
	if denom <= 0 {
		return 0, false, "未上报"
	}
	pct = int(float64(cr)*100.0/float64(denom) + 0.5)
	if pct > 100 {
		pct = 100
	}
	return pct, true, fmt.Sprintf("%d%%", pct)
}

func formatTokenCount(n int) string {
	if n <= 0 {
		return "0"
	}
	raw := fmt.Sprintf("%d", n)
	if len(raw) <= 3 {
		return raw
	}
	out := make([]byte, 0, len(raw)+(len(raw)-1)/3)
	rem := len(raw) % 3
	if rem > 0 {
		out = append(out, raw[:rem]...)
	}
	for i := rem; i < len(raw); i += 3 {
		if len(out) > 0 {
			out = append(out, ',')
		}
		out = append(out, raw[i:i+3]...)
	}
	return string(out)
}

// ContextApproachingThreshold reports whether the current turn is compacting or
// approaching/exceeding AutoCompactThreshold in infinite-context mode.
func ContextApproachingThreshold(stats ContextStats) bool {
	if stats.Compacting {
		return true
	}
	if stats.AutoCompactThreshold <= 0 || !stats.HasContextData || stats.Window <= 0 {
		return false
	}
	warnAt := stats.AutoCompactThreshold - 5
	if warnAt < 1 {
		warnAt = 1
	}
	used := maxInt(0, stats.Used)
	return used*100 >= stats.Window*warnAt
}

// TopbarStatsBar shows one compact summary pill, with all enabled statistics in its detail panel.
func TopbarStatsBar(c *ui.Context, pal Palette, stats ContextStats, toggles TopbarStatToggles) ui.Element {
	if !toggles.ShowContext && !toggles.ShowUsage && !toggles.ShowCacheHit {
		return ui.Element{}
	}
	turnTokens := 0
	if stats.HasUsageData && stats.TurnTokens > 0 {
		turnTokens = stats.TurnTokens
	}
	usage := formatTokenCount(turnTokens)
	_, hasCumRate, cumRate := FormatCacheHitRate(stats.InputTokens, stats.CacheReadTokens, stats.CacheWriteTokens, stats.HasCacheData)
	_, hasLastRate, lastRate := FormatCacheHitRate(stats.LastInputTokens, stats.LastCacheReadTokens, stats.LastCacheWriteTokens, stats.HasLastCacheData)
	rate := lastRate

	winLimit := stats.Window
	if winLimit <= 0 {
		winLimit = 128000
	}
	usedTokens := 0
	if stats.HasContextData && stats.Used > 0 {
		usedTokens = stats.Used
	}
	pct := contextUsagePct(usedTokens, winLimit)
	window := fmt.Sprintf("%s / %s（%d%%）", formatTokenCount(usedTokens), formatTokenCount(winLimit), pct)

	label, title := "缓存命中率", "缓存 "+rate
	compacting := toggles.ShowContext && ContextApproachingThreshold(stats)
	if toggles.ShowContext {
		label = "上下文用量"
		if compacting {
			title = "整理中"
		} else {
			title = fmt.Sprintf("%d%%", pct)
		}
	} else if toggles.ShowUsage {
		label, title = "用量", "用量 "+usage
	}

	btn := ui.ButtonBase(c).
		Label(label).
		Height(ButtonHeightXS).
		Shrink(0).
		Radius(RadiusPill).
		Padding(0, 8).
		Center().
		Gap(5)

	bg, border, fg := toneColors(pal, ToneNeutral)
	if compacting {
		bg, border, fg = toneColors(pal, ToneBrand)
	} else if btn.Hovered() {
		bg = pal.Surface2
		border = pal.BorderStrong
		fg = pal.TextPrimary
	}
	btn.Background(bg).Border(1, border).Children(func() {
		iconFg := pal.TextMuted
		if compacting {
			iconFg = fg
		}
		IconView(c, "context", IconSizeXS, iconFg)
		if toggles.ShowContext && !compacting {
			barColor := pal.Brand
			if pct >= 85 {
				barColor = pal.Danger
			} else if pct >= 60 {
				barColor = pal.Warning
			}
			clampedPct := minInt(100, maxInt(0, pct))
			bar := ui.Box(c).
				Width(24).
				Height(4).
				Shrink(0).
				Role(ui.RoleMeter).
				Range(0, 100, float64(clampedPct))
			fillPct := float32(clampedPct)
			if c != nil && !c.Preferences().ReduceMotion {
				fillPct = bar.Animate("gauge-pct", fillPct, 220*time.Millisecond)
			}
			trackBg := pal.TextMuted.Alpha(0.22)
			bar.Draw(func(p *ui.Painter, r ui.Rect) {
				rad := r.H / 2
				p.Fill(r, trackBg, rad)
				if fillPct > 0 {
					w := r.W * min(max(fillPct, 0), 100) / 100
					p.Clip(r, rad, func() {
						p.Fill(ui.Rect{X: r.X, Y: r.Y, W: w, H: r.H}, barColor, rad)
					})
				}
			})
		}
		centeredLabel(c, title, TextMicro, WeightMedium, fg).
			FontFeatures("tnum")
	})

	renderDetails := func(panel ui.Element) {
		panel.Column().
			Width(312).
			Padding(Space3).
			Gap(6).
			Radius(RadiusPanel).
			Background(pal.Surface3).
			Border(1, pal.BorderStrong).
			Shadow(0, 6, 20, 0, pal.ShadowLG).
			Transition(EnterPop(c)).
			Label("统计详情")
		row := func(name, value string) {
			ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(Space3).Children(func() {
				ui.Text(c, name).TextColor(pal.TextSecondary).FontSize(TextCaption).SingleLine().Shrink(0)
				ui.Text(c, value).TextColor(pal.TextPrimary).FontSize(TextCaption).FontWeight(UIWeight(WeightMedium)).FontFeatures("tnum").SingleLine().Shrink(0)
			})
		}
		row("已用 / 窗口", window)
		strategy := "手动管理"
		if stats.AutoCompactThreshold > 0 {
			strategy = fmt.Sprintf("自动整理（%d%%）", stats.AutoCompactThreshold)
		}
		row("上下文策略", strategy)
		row("已整理次数", fmt.Sprintf("%d 次", maxInt(0, stats.CompactCount)))
		row("缓存命中率", rate)
		if hasCumRate {
			row("累计命中率（已上报）", cumRate)
		}
		if hasLastRate {
			row("本轮命中明细", fmt.Sprintf("读 %s · 写 %s · 未命中 %s",
				formatTokenCount(stats.LastCacheReadTokens),
				formatTokenCount(stats.LastCacheWriteTokens),
				formatTokenCount(stats.LastInputTokens)))
		}
		row("最近用量", usage)
	}
	open := ui.Local(btn, "statsOpen", func() bool { return false })
	if btn.Clicked() {
		*open = !*open
	}
	if *open {
		ui.PopoverBase(c, btn, open, renderDetails)
	} else {
		ui.TooltipBase(c, btn, func(tip ui.Element) { tip.Children(func() { renderDetails(tip) }) })
	}
	return btn
}

// ContextStatus displays just the context metric.
func ContextStatus(c *ui.Context, pal Palette, stats ContextStats) ui.Element {
	return TopbarStatsBar(c, pal, stats, TopbarStatToggles{ShowContext: true})
}

// ContextMeter renders a context usage bar (track height >= 12px) with a
// three-tier watermark color ladder: <60% success, 60%-84% warning, >=85% danger.
func ContextMeter(c *ui.Context, pal Palette, used, total int) ui.Element {
	return ContextMeterWithDetail(c, pal, used, total, "")
}

// ContextMeterWithDetail renders a context usage bar and appends an optional
// detail string (such as cache hit rate) to its tooltip without adding topbar clutter.
func ContextMeterWithDetail(c *ui.Context, pal Palette, used, total int, detail string) ui.Element {
	clampedUsed := used
	if clampedUsed < 0 {
		clampedUsed = 0
	}
	hi := total
	if hi < 0 {
		hi = 0
	}
	var frac float32
	if hi > 0 {
		frac = float32(clampedUsed) / float32(hi)
		if frac > 1 {
			frac = 1
		}
	}
	pct := int(frac*100 + 0.5)

	barColor := pal.Success
	textColor := pal.TextSecondary
	switch {
	case frac >= 0.85:
		barColor = pal.Danger
		textColor = pal.Danger
	case frac >= 0.60:
		barColor = pal.Warning
		textColor = pal.Warning
	}

	tip := fmt.Sprintf("上下文用量：%d / %d（%d%%）", clampedUsed, hi, pct)
	if detail != "" {
		tip += " · " + detail
	}
	return ui.Row(c).
		Height(ButtonHeightXS).
		Shrink(0).
		AlignItems(ui.Center).
		Gap(6).
		Tooltip(tip).
		Children(func() {
			IconView(c, "context", IconSizeXS, pal.TextMuted)
			track := ui.Box(c).
				Width(76).
				Height(12).
				Shrink(0).
				Role(ui.RoleMeter).
				Range(0, float64(maxInt(hi, 1)), float64(minInt(clampedUsed, maxInt(hi, 1)))).
				Label("上下文用量")
			track.Draw(func(p *ui.Painter, r ui.Rect) {
				rad := r.H / 2
				p.Fill(r, pal.SurfaceHover, rad)
				if frac > 0 {
					fillW := r.W * frac
					p.Clip(r, rad, func() {
						p.Fill(ui.Rect{X: r.X, Y: r.Y, W: fillW, H: r.H}, barColor, rad)
					})
				}
				p.Stroke(r, pal.Border, rad, 1)
			})
			centeredLabel(c, fmt.Sprintf("%d%%", pct), TextCaption, WeightMedium, textColor).
				FontFeatures("tnum")
		})
}

// RunPhase describes the real-time execution phase displayed in the topbar capsule.
type RunPhase uint8

const (
	RunPhaseIdle RunPhase = iota
	RunPhaseStarting
	RunPhaseThinking
	RunPhaseResponding
	RunPhaseTool
	RunPhasePending
	RunPhaseReflex
	RunPhaseStopping
	RunPhaseWorking
)

// RunPhaseLabel returns the concise Chinese status label for phase.
func RunPhaseLabel(phase RunPhase) string {
	switch phase {
	case RunPhaseStarting:
		return "启动中"
	case RunPhaseThinking:
		return "思考中"
	case RunPhaseResponding:
		return "生成中"
	case RunPhaseTool:
		return "执行工具中"
	case RunPhasePending:
		return "等待确认"
	case RunPhaseReflex:
		return "快速响应中"
	case RunPhaseStopping:
		return "停止中"
	case RunPhaseWorking:
		return "运行中"
	default:
		return ""
	}
}

// RunStatusCapsule renders an active execution capsule reflecting the real
// runtime phase. When detail is non-empty it overrides the default phase label.
// Returns an empty Element when phase == RunPhaseIdle and detail == "".
func RunStatusCapsule(c *ui.Context, pal Palette, phase RunPhase, detail string) ui.Element {
	label := strings.TrimSpace(detail)
	if label == "" {
		label = RunPhaseLabel(phase)
	}
	if label == "" {
		return ui.Element{}
	}
	bg, border, fg := pal.BrandSubtle, pal.Brand.Alpha(0.35), pal.Brand
	if phase == RunPhasePending {
		bg, border, fg = toneColors(pal, ToneWarning)
	}
	return ui.Row(c).
		Height(ButtonHeightXS).
		Shrink(0).
		Center().
		Padding(0, 10).
		Gap(6).
		Radius(RadiusPill).
		Background(bg).
		Border(1, border).
		Transition(EnterPop(c)).
		Role(ui.RoleStatus).
		Children(func() {
			if phase == RunPhasePending {
				StatusIndicator(c, pal, StatusPending)
			} else {
				Spinner(c, pal, IconSizeXS, fg)
			}
			centeredLabel(c, label, TextCaption, WeightMedium, fg)
		})
}

func contextUsagePct(used, window int) int {
	if used <= 0 || window <= 0 {
		return 0
	}
	pct := int(math.Ceil(float64(used) * 100.0 / float64(window)))
	if pct < 1 {
		return 1
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
