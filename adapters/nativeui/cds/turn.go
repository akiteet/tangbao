package cds

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// ProcessItemKind identifies a normalized entry inside a turn's process area.
type ProcessItemKind uint8

const (
	ProcessThinking ProcessItemKind = iota
	ProcessTool
	ProcessText
)

// ProcessItem is a single thinking, tool, or intermediate text entry in a turn process list.
type ProcessItem struct {
	Kind      ProcessItemKind
	Key       string
	Text      string
	Streaming bool
	MsgIndex  int
	ToolIndex int
}

// TrimMarkdown removes leading and trailing whitespace-only lines/paragraphs
// while preserving internal Markdown formatting and indentation.
func TrimMarkdown(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if start >= end {
		return ""
	}
	return strings.TrimRight(strings.Join(lines[start:end], "\n"), " \t")
}

// NormalizeProcessItems filters out empty/whitespace-only text and thinking items
// and merges adjacent text fragments into a single trimmed block so the turn
// process column never renders empty gaps between tool cards.
func NormalizeProcessItems(items []ProcessItem) []ProcessItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]ProcessItem, 0, len(items))
	for _, it := range items {
		switch it.Kind {
		case ProcessText:
			trimmed := TrimMarkdown(it.Text)
			if trimmed == "" {
				continue
			}
			if len(out) > 0 && out[len(out)-1].Kind == ProcessText {
				out[len(out)-1].Text += "\n\n" + trimmed
				continue
			}
			it.Text = trimmed
			out = append(out, it)
		case ProcessThinking:
			trimmed := strings.TrimSpace(it.Text)
			if trimmed == "" && !it.Streaming {
				continue
			}
			it.Text = trimmed
			out = append(out, it)
		case ProcessTool:
			out = append(out, it)
		}
	}
	return out
}

// TurnStatusPhase classifies the live execution phase rendered by TurnStatusRow.
type TurnStatusPhase uint8

const (
	TurnPhaseWaiting TurnStatusPhase = iota
	TurnPhaseStarting
	TurnPhaseThinking
	TurnPhaseTool
	TurnPhaseResponding
)

// TurnStatus describes the live streaming status strip shared by Bot and ADE.
type TurnStatus struct {
	Phase     TurnStatusPhase
	Label     string
	Detail    string
	StepCount int
	Elapsed   time.Duration
}

const (
	turnStatusHeight      float32 = 26
	turnStatusPadX        float32 = 4
	turnStatusShimmerW    float32 = 28
	turnStatusShimmerH    float32 = 3.5
	turnStatusShimmerMs           = 1500 * time.Millisecond
	turnStatusDetailRunes         = 72
)

func defaultTurnStatusLabel(phase TurnStatusPhase) string {
	switch phase {
	case TurnPhaseStarting:
		return "正在启动…"
	case TurnPhaseThinking:
		return "正在思考…"
	case TurnPhaseTool:
		return "正在执行工具…"
	case TurnPhaseResponding:
		return "正在生成回复…"
	default:
		return "正在等待响应…"
	}
}

func compactTurnStatusDetail(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	out := strings.Join(fields, " ")
	if runes := []rune(out); len(runes) > turnStatusDetailRunes {
		return string(runes[:turnStatusDetailRunes]) + "…"
	}
	return out
}

func formatTurnElapsed(d time.Duration) string {
	secs := int(d / time.Second)
	if secs < 1 {
		return ""
	}
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	return fmt.Sprintf("%dm%02ds", secs/60, secs%60)
}

func renderTurnShimmerBar(c *ui.Context, pal Palette) {
	animated := c != nil && !c.Preferences().ReduceMotion
	bar := ui.Box(c).Size(turnStatusShimmerW, turnStatusShimmerH).Shrink(0)
	bar.Draw(func(p *ui.Painter, r ui.Rect) {
		rad := r.H / 2
		p.Fill(r, pal.Border.Alpha(0.55), rad)
		if !animated {
			p.Fill(ui.Rect{X: r.X, Y: r.Y, W: r.W * 0.45, H: r.H}, pal.Brand.Alpha(0.45), rad)
			return
		}
		u := paintPhase(p, turnStatusShimmerMs)
		sweep := float32(0.5 - 0.5*math.Cos(float64(u)*2*math.Pi))
		segW := r.W * 0.44
		segX := r.X + (r.W-segW)*sweep
		p.Fill(ui.Rect{X: segX, Y: r.Y, W: segW, H: r.H}, pal.Brand.Alpha(0.58), rad)
	})
}

// TurnStatusRow renders the unified compact left-aligned live streaming status
// strip shared by Bot and ADE turns: a phase-appropriate animated indicator
// (ThinkingWave for thinking/responding, Spinner for tool/starting/waiting),
// phase label, truncating inline muted mono detail, subtle animated shimmer
// bar, and tabular-num step count + elapsed time.
func TurnStatusRow(c *ui.Context, pal Palette, status TurnStatus) ui.Element {
	label := strings.TrimSpace(status.Label)
	if label == "" {
		label = defaultTurnStatusLabel(status.Phase)
	}
	detail := compactTurnStatusDetail(status.Detail)
	elapsedText := formatTurnElapsed(status.Elapsed)

	return ui.Row(c).
		AlignSelf(ui.Start).
		MinWidth(0).
		Height(turnStatusHeight).
		Padding(0, turnStatusPadX).
		AlignItems(ui.Center).
		Justify(ui.Start).
		Gap(Space2).
		Role(ui.RoleStatus).
		Children(func() {
			switch status.Phase {
			case TurnPhaseThinking, TurnPhaseResponding:
				ThinkingWave(c, pal, pal.Brand)
			default:
				Spinner(c, pal, IconSizeXS, pal.Brand)
			}
			ui.Text(c, label).
				Font(FontSans).
				FontSize(TextCaption).
				FontWeight(UIWeight(WeightMedium)).
				TextColor(pal.TextPrimary).
				SingleLine().
				Shrink(0).
				Top(OpticalTextOffset(TextCaption))
			if detail != "" {
				ui.Text(c, "·").
					Font(FontSans).
					FontSize(TextCaption).
					TextColor(pal.TextMuted.Alpha(0.65)).
					SingleLine().
					Shrink(0)
				ui.Text(c, detail).
					Font(FontMono).
					FontSize(TextMicro).
					TextColor(pal.TextMuted).
					SingleLine().
					Ellipsis("…").
					MinWidth(0).
					Shrink(1).
					Top(OpticalTextOffset(TextMicro))
			}
			renderTurnShimmerBar(c, pal)
			if status.StepCount > 0 {
				ui.Text(c, fmt.Sprintf("%d 步", status.StepCount)).
					Font(FontMono).
					FontSize(TextBadge).
					FontWeight(UIWeight(WeightMedium)).
					FontFeatures("tnum").
					TextColor(pal.TextMuted).
					SingleLine().
					Shrink(0).
					Top(OpticalTextOffset(TextBadge))
			}
			if elapsedText != "" {
				ui.Text(c, elapsedText).
					Font(FontMono).
					FontSize(TextBadge).
					FontWeight(UIWeight(WeightMedium)).
					FontFeatures("tnum").
					TextColor(pal.TextMuted).
					SingleLine().
					Shrink(0).
					Top(OpticalTextOffset(TextBadge))
			}
		})
}

// TurnProcess renders a collapsible turn-level process summary (reasoning and
// tool steps) directly on the reading canvas. Any turn with tool calls or multiple
// process steps folds cleanly and expands in transcript order. A solitary thinking block
// already provides its own disclosure and height cap.
func TurnProcess(c *ui.Context, pal Palette, open *bool, thinkingCount, toolCount int, streaming bool, body func()) ui.Element {
	if open == nil {
		return ui.Element{}
	}
	total := thinkingCount + toolCount
	if total == 0 {
		if body != nil {
			return ui.Column(c).FillWidth().MinWidth(0).Children(body)
		}
		return ui.Element{}
	}
	if toolCount == 0 && thinkingCount == 1 {
		if body == nil {
			return ui.Element{}
		}
		return ui.Column(c).FillWidth().MinWidth(0).Gap(1).Children(body)
	}

	var parts []string
	if thinkingCount == 1 {
		parts = append(parts, "已思考")
	} else if thinkingCount > 1 {
		parts = append(parts, fmt.Sprintf("已思考 %d 次", thinkingCount))
	}
	if toolCount > 0 {
		parts = append(parts, fmt.Sprintf("调用 %d 项工具", toolCount))
	}
	label := strings.Join(parts, " · ")
	if label == "" {
		label = "处理过程"
	}

	isOpen := *open
	root := ui.Column(c).FillWidth()
	scrollState := ui.Local(root, "processScroll", func() ui.ScrollState { return ui.ScrollState{Y: math.MaxFloat32} })
	prevCount := ui.Local(root, "processPrevCount", func() int { return -1 })
	wasOpen := ui.Local(root, "processWasOpen", func() bool { return isOpen })
	root.Children(func() {
		header := ui.ButtonBase(c).
			FillWidth().
			Height(26).
			Padding(0, 4).
			Radius(6).
			Justify(ui.Start).
			AlignItems(ui.Center).
			Gap(6).
			Cursor(ui.CursorPointer).
			Role(ui.RoleDisclosure).
			Expanded(isOpen).
			Label(label)
		hovered := header.Hovered()
		if hovered {
			header.Background(pal.SurfaceHover)
		} else {
			header.Background(ui.Transparent)
		}
		header.FocusRing(true).Transition(ColorTransition(c))

		header.Children(func() {
			chev := "chevron-right"
			if isOpen {
				chev = "chevron-down"
			}
			fg := pal.TextMuted
			if hovered || streaming {
				fg = pal.TextSecondary
			}
			if streaming {
				Spinner(c, pal, IconSizeXS, pal.Brand)
				ui.Text(c, label).
					Font(FontSans).
					FontSize(TextCaption).
					FontWeight(WeightMedium).
					TextColor(fg).
					SingleLine()
				IconView(c, chev, IconSizeXS, pal.TextMuted.Alpha(0.75))
			} else {
				IconView(c, chev, IconSizeXS, pal.TextMuted)
				ui.Text(c, label).
					Font(FontSans).
					FontSize(TextCaption).
					FontWeight(WeightMedium).
					TextColor(fg).
					SingleLine()
			}
		})

		if header.Clicked() {
			*open = !*open
			isOpen = *open
			header.Expanded(isOpen)
		}

		if isOpen && body != nil {
			// Only use a bounded scroll container for very long traces (>8 steps)
			// so short traces never create nested wheel-scroll traps.
			if total > 8 {
				if scrollState != nil && prevCount != nil && wasOpen != nil {
					justOpened := !*wasOpen
					countChanged := *prevCount != total
					if justOpened || (countChanged && (streaming || *prevCount < 0 || scrollState.Y >= scrollState.MaxY-4)) {
						scrollState.Y = math.MaxFloat32
					}
					*prevCount = total
				}
				ui.Box(c).FillWidth().Padding(2, 0, 2, 8).Children(func() {
					sc := ui.Scroll(c).
						FillWidth().
						MaxHeight(360).
						MinWidth(0).
						Gap(2).
						Padding(2, 4, 2, 10).
						BorderWidth(0, 0, 0, 1.5).
						BorderColor(pal.Border).
						Transition(EnterAccordion(c)).
						Label("过程内容")
					if scrollState != nil {
						sc.TrackScroll(scrollState)
					}
					sc.Children(body)
				})
			} else {
				ui.Box(c).FillWidth().Padding(2, 0, 2, 8).Children(func() {
					ui.Column(c).
						FillWidth().
						MinWidth(0).
						Gap(2).
						Padding(2, 4, 2, 10).
						BorderWidth(0, 0, 0, 1.5).
						BorderColor(pal.Border).
						Transition(EnterAccordion(c)).
						Label("过程内容").
						Children(body)
				})
			}
		}
		if wasOpen != nil {
			*wasOpen = isOpen
		}
	})
	return root
}

// PlanEntry describes one task item rendered by PlanChecklist.
type PlanEntry struct {
	Text   string
	Status StatusKind
}

// PlanChecklist renders a compact, collapsible task checklist card with a
// circular progress ring and compact counter (e.g. "2/3") aligned on the right.
func PlanChecklist(c *ui.Context, pal Palette, entries []PlanEntry) ui.Element {
	if len(entries) == 0 {
		return ui.Element{}
	}
	done := 0
	current := ""
	hasActive := false
	for _, it := range entries {
		switch it.Status {
		case StatusSuccess:
			done++
		case StatusRunning:
			hasActive = true
			if current == "" {
				current = it.Text
			}
		case StatusPending:
			hasActive = true
		}
	}
	allDone := done == len(entries)
	progress := float32(done) / float32(len(entries))

	card := Panel(c, pal, RadiusPanel).FillWidth().Clip()
	if hasActive {
		card.Border(1, pal.Brand.Alpha(0.28))
	}
	open := ui.Local(card, "showPlan", func() bool { return !allDone })
	card.Children(func() {
		btn := ui.ButtonBase(c).
			FillWidth().
			Height(28).
			Padding(0, Space2).
			AlignItems(ui.Center).
			Justify(ui.Start).
			Gap(6).
			Role(ui.RoleDisclosure).
			Expanded(*open).
			Label("任务清单")
		if !*open {
			btn.Radius(RadiusPanel - 1)
		}
		if btn.Hovered() {
			btn.Background(pal.SurfaceHover)
		} else {
			btn.Background(ui.Transparent)
		}
		btn.FocusRing(true).Transition(ColorTransition(c))
		btn.Children(func() {
			chev := "chevron-right"
			if *open {
				chev = "chevron-down"
			}
			IconView(c, chev, IconSizeXS, pal.TextMuted)
			ui.Text(c, "任务清单").
				FontSize(TextMicro).
				FontWeight(UIWeight(WeightSemibold)).
				TextColor(pal.TextPrimary).
				SingleLine().
				Shrink(0)
			if !*open && current != "" {
				ui.Text(c, current).
					Grow(1).
					MinWidth(0).
					SingleLine().
					FontSize(TextBadge).
					TextColor(pal.TextMuted)
			} else {
				ui.Spacer(c)
			}
			ringColor := pal.Brand
			countColor := pal.TextSecondary
			if allDone {
				ringColor = pal.Success
				countColor = pal.Success
			} else if !hasActive {
				ringColor = pal.TextMuted
			}
			ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(5).Children(func() {
				ProgressRing(c, pal, 14, 1.8, progress, ringColor, pal.BorderStrong.Alpha(0.45))
				ui.Text(c, fmt.Sprintf("%d/%d", done, len(entries))).
					Font(FontMono).
					FontSize(TextBadge).
					FontWeight(WeightMedium).
					FontFeatures("tnum").
					TextColor(countColor).
					SingleLine()
			})
		})
		if btn.Clicked() {
			*open = !*open
			btn.Expanded(*open)
		}

		if *open {
			Divider(c, pal)
			ui.Scroll(c).
				FillWidth().
				MaxHeight(152).
				Padding(4, Space2).
				Gap(2).
				Transition(EnterAccordion(c)).
				Children(func() {
					for i, it := range entries {
						c.Key(i)
						row := ui.Row(c).
							FillWidth().
							Padding(3, 6).
							Radius(RadiusBtnXS).
							AlignItems(ui.Center).
							Gap(6)
						textCol := pal.TextSecondary
						textWeight := 400
						switch it.Status {
						case StatusRunning:
							row.Background(pal.BrandSubtle)
							textCol = pal.TextPrimary
							textWeight = 500
						case StatusSuccess:
							textCol = pal.TextMuted
						case StatusError:
							textCol = pal.Danger
						}
						row.Children(func() {
							switch it.Status {
							case StatusSuccess:
								ui.Box(c).
									Size(13, 13).
									Radius(RadiusPill).
									Background(pal.SuccessSubtle).
									Center().
									Shrink(0).
									Children(func() {
										IconView(c, "check", 9, pal.Success)
									})
							case StatusRunning:
								Spinner(c, pal, 12, pal.Brand)
							case StatusError:
								ui.Box(c).
									Size(13, 13).
									Radius(RadiusPill).
									Background(pal.DangerSubtle).
									Center().
									Shrink(0).
									Children(func() {
										IconView(c, "close", 9, pal.Danger)
									})
							default:
								ui.Box(c).
									Size(12, 12).
									Radius(RadiusPill).
									Border(1, pal.BorderStrong).
									Shrink(0)
							}
							ui.Text(c, it.Text).
								Grow(1).
								MinWidth(0).
								FontSize(TextMicro).
								FontWeight(textWeight).
								TextColor(textCol)
						})
					}
				})
		}
	})
	return card
}
