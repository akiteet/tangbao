package nativeui

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
)

type codeModelFlyoutOption struct {
	Key      string
	Label    string
	Selected bool
	OnSelect func()
}

type codeModelFlyoutState struct {
	anchor  ui.Element
	title   string
	options []codeModelFlyoutOption
}

// renderCodeModelFlyout renders the secondary cascading thinking-effort card
// beside the hovered/clicked primary model row (auto-flipping left at window edges).
func (a *App) renderCodeModelFlyout(c *ui.Context, pal cds.Palette, openSubKey *string, sub codeModelFlyoutState, turnRunning bool) {
	if !sub.anchor.Valid() || len(sub.options) == 0 {
		return
	}
	subOpen := true
	ui.PopoverBase(c, sub.anchor, &subOpen, func(subPanel ui.Element) {
		subPanel.AttachTo(sub.anchor, ui.AnchorTopEnd, ui.AnchorTopStart).
			Margin(-4, 0, 0, 4).
			MinWidth(160).
			MaxWidth(220).
			MaxHeight(320).
			Padding(cds.Space1).
			Radius(12).
			Background(pal.Surface3).
			Border(1, pal.BorderStrong).
			Shadow(0, 12, 32, 0, pal.ShadowLG).
			Clip().
			Label(sub.title)

		ui.Row(c).FillWidth().Shrink(0).Padding(6, 10, 4, 10).Children(func() {
			ui.Text(c, sub.title).FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextMuted).SingleLine()
		})
		ui.Scroll(c).FillWidth().Grow(1).MinHeight(0).Gap(2).Children(func() {
			for oi, opt := range sub.options {
				c.Key(fmt.Sprintf("flyout-%d-%s", oi, opt.Key))
				item := ui.ButtonBase(c).
					FillWidth().
					Padding(7, 10).
					Radius(cds.RadiusBtnSM).
					Justify(ui.SpaceBetween).
					AlignItems(ui.Center).
					Gap(cds.Space2).
					Label(sub.title + " " + opt.Label).
					Checked(opt.Selected).
					Disabled(turnRunning)
				itemBg := ui.Transparent
				switch {
				case item.Pressed() && !turnRunning:
					itemBg = pal.SurfacePressed
				case item.Hovered() && !turnRunning:
					itemBg = pal.SurfaceHover
				case opt.Selected:
					itemBg = pal.BrandSubtle
				}
				item.Background(itemBg)
				w := 400
				if opt.Selected {
					w = 600
				}
				item.Children(func() {
					ui.Text(c, opt.Label).FontSize(cds.TextFootnote).FontWeight(w).TextColor(pal.TextPrimary).SingleLine()
					if opt.Selected {
						cds.IconView(c, "check", cds.IconSizeSM, pal.Brand)
					}
				})
				if !turnRunning && item.Clicked() && opt.OnSelect != nil {
					opt.OnSelect()
				}
			}
		})
	})
	if !subOpen {
		*openSubKey = ""
	}
}

func (a *App) renderCodeModelSelectorPopover(
	c *ui.Context,
	pal cds.Palette,
	anchor ui.Element,
	task *codeTask,
	sess *codeSession,
	curEngine string,
	isACP bool,
	turnRunning bool,
) {
	openPtr := &a.code.modelMenuOpen
	if sess != nil {
		if a.code.modelMenuOpen && !sess.modelMenuOpen {
			anyOpen := false
			for _, other := range a.code.sessions {
				if other != nil && other.modelMenuOpen {
					anyOpen = true
					break
				}
			}
			if !anyOpen {
				sess.modelMenuOpen = true
			}
		}
		openPtr = &sess.modelMenuOpen
	}
	ui.PopoverBase(c, anchor, openPtr, func(panel ui.Element) {
		panel.Width(292).
			MaxHeight(400).
			Margin(4, 0, 4, 0).
			Radius(12).
			Background(pal.Surface3).
			Border(1, pal.BorderStrong).
			Shadow(0, 12, 32, 0, pal.ShadowLG).
			Transition(cds.EnterPop(c)).
			Clip()

		// Scroll the currently selected model into view on the first frame the popover opens.
		shown := ui.Local(panel, "shown", func() bool { return false })
		reveal := !*shown
		*shown = true
		openSubKey := ui.Local(panel, "subKey", func() string { return "" })
		lastHoverKey := ui.Local(panel, "hoverKey", func() string { return "" })
		var activeSub codeModelFlyoutState

		ui.Row(c).FillWidth().Shrink(0).Padding(10, 12, 4, 12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "模型").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextMuted).SingleLine()
		})

		renderModelRow := func(
			rowKey, baseName, effortLabel, desc string,
			brandHints []string,
			selected, disabled bool,
			flyoutTitle string,
			flyoutOpts []codeModelFlyoutOption,
			onDirectSelect func(),
		) {
			hasSub := len(flyoutOpts) > 0
			row := ui.ButtonBase(c).
				FillWidth().
				Padding(7, 10).
				Radius(cds.RadiusBtnSM).
				Justify(ui.SpaceBetween).
				AlignItems(ui.Center).
				Gap(cds.Space2).
				Label(baseName).
				Checked(selected).
				Disabled(disabled)
			hovered := row.Hovered() && !disabled
			if hovered && *lastHoverKey != rowKey {
				*lastHoverKey = rowKey
				if hasSub {
					*openSubKey = rowKey
				} else {
					*openSubKey = ""
				}
			}
			if !disabled && row.Clicked() {
				if hasSub {
					*openSubKey = rowKey
					*lastHoverKey = rowKey
				} else if onDirectSelect != nil {
					onDirectSelect()
				}
			}
			subOpen := hasSub && *openSubKey == rowKey
			rowBg := ui.Transparent
			switch {
			case disabled:
				row.Opacity(0.45)
			case row.Pressed():
				rowBg = pal.SurfacePressed
			case hovered || subOpen:
				rowBg = pal.SurfaceHover
			case selected:
				rowBg = pal.BrandSubtle
			}
			row.Background(rowBg)
			weight := 400
			if selected {
				weight = 600
			}
			row.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Grow(1).MinWidth(0).Children(func() {
					if len(brandHints) > 0 {
						cds.BrandIconWithFallback(c, pal, cds.IconSizeMD, "model", pal.TextSecondary, pal.TextPrimary, brandHints...)
					} else {
						cds.IconView(c, "sliders", cds.IconSizeSM, pal.TextSecondary)
					}
					ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).MinWidth(0).Children(func() {
							ui.Text(c, baseName).FontSize(cds.TextFootnote).FontWeight(weight).TextColor(pal.TextPrimary).SingleLine().MinWidth(0).Shrink(1)
							if effortLabel != "" {
								ui.Text(c, effortLabel).FontSize(cds.TextCaption).TextColor(pal.TextMuted).SingleLine().Shrink(0)
							}
						})
						if desc != "" {
							ui.Text(c, desc).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
						}
					})
				})
				ui.Row(c).AlignItems(ui.Center).Gap(4).Shrink(0).Children(func() {
					if selected {
						cds.IconView(c, "check", cds.IconSizeSM, pal.Brand)
					}
					if hasSub {
						cds.IconView(c, "chevron-right", cds.IconSizeXS, pal.TextMuted)
					}
				})
			})
			if selected && reveal {
				row.ScrollIntoView()
			}
			if subOpen {
				activeSub = codeModelFlyoutState{
					anchor:  row,
					title:   flyoutTitle,
					options: flyoutOpts,
				}
			}
		}

		if isACP {
			hasSession := a.deps.ACP != nil && task != nil && task.TabID != "" && a.deps.ACP.HasSession(task.TabID)
			models, currentModelID := codeAvailableACPModels(sess)
			groups := groupACPModels(models)
			hasInlineGroupVariants := false
			for _, grp := range groups {
				if len(grp.Variants) > 1 {
					hasInlineGroupVariants = true
					break
				}
			}

			capChoices := a.codeReasoningCapabilities(curEngine, sess)
			var thoughtChoices []acpConfigChoice
			thoughtOptID, thoughtCur := "", ""
			if !hasInlineGroupVariants {
				if opt := codeACPThoughtLevelOption(sess); opt != nil {
					thoughtChoices = parseACPConfigChoices(opt.Options)
					thoughtOptID, thoughtCur = opt.ID, opt.CurrentValue
				}
			}
			buildThoughtFlyout := func(modelID string, modelSelected bool) []codeModelFlyoutOption {
				allowedChoices := filterACPThoughtChoicesForModel(modelID, capChoices, thoughtChoices)
				if len(allowedChoices) == 0 {
					return nil
				}
				opts := make([]codeModelFlyoutOption, 0, len(allowedChoices))
				for _, ch := range allowedChoices {
					choice := ch
					lbl := formatACPThoughtEffortLabel(choice.Value, choice.Name)
					opts = append(opts, codeModelFlyoutOption{
						Key:      choice.Value,
						Label:    lbl,
						Selected: modelSelected && choice.Value == thoughtCur,
						OnSelect: func() {
							*openPtr = false
							a.code.modelMenuOpen = false
							var selections []codeConfigSelection
							if modelID != "" && !modelSelected {
								selections = append(selections, codeConfigSelection{kind: "model", value: modelID})
							}
							selections = append(selections, codeConfigSelection{kind: "option", id: thoughtOptID, value: choice.Value})
							a.queueCodeSettings(sess, selections...)
						},
					})
				}
				return opts
			}

			ui.Scroll(c).
				FillWidth().
				Grow(1).
				MinHeight(0).
				Padding(cds.Space1).
				Gap(2).
				Children(func() {
					if len(groups) == 0 {
						label := "正在读取引擎能力…"
						if hasSession {
							label = "引擎未上报可切换模型"
						}
						if sess != nil && sess.lastError != "" {
							label = sess.lastError
						}
						ui.Text(c, label).TextColor(pal.TextMuted)
						return
					}

					for gi, grp := range groups {
						rowKey := "acp-mod-grp-" + grp.BaseKey + fmt.Sprintf("-%d", gi)
						c.Key(rowKey)
						if len(grp.Variants) > 1 {
							var activeVariant *acpModelVariant
							for vi := range grp.Variants {
								if grp.Variants[vi].Model.ModelID == currentModelID {
									activeVariant = &grp.Variants[vi]
									break
								}
							}
							isGrpSelected := activeVariant != nil
							effortLbl := ""
							if activeVariant != nil {
								effortLbl = activeVariant.EffortLabel
							}
							flyoutOpts := make([]codeModelFlyoutOption, 0, len(grp.Variants))
							for _, v := range grp.Variants {
								variant := v
								lbl := variant.EffortLabel
								if lbl == "" {
									lbl = variant.Model.Name
								}
								flyoutOpts = append(flyoutOpts, codeModelFlyoutOption{
									Key:      variant.Model.ModelID,
									Label:    lbl,
									Selected: variant.Model.ModelID == currentModelID,
									OnSelect: func() {
										*openPtr = false
										a.code.modelMenuOpen = false
										a.setCodeACPModel(task, sess, variant.Model.ModelID)
									},
								})
							}
							renderModelRow(
								rowKey,
								grp.BaseName,
								effortLbl,
								"",
								[]string{grp.BaseKey, grp.BaseName},
								isGrpSelected,
								turnRunning,
								"思考强度",
								flyoutOpts,
								nil,
							)
							continue
						}

						v := grp.Variants[0]
						itemLabel := strings.TrimSpace(v.Model.Name)
						if itemLabel == "" {
							itemLabel = v.Model.ModelID
						}
						selected := v.Model.ModelID == currentModelID
						effortLbl := ""
						var flyoutOpts []codeModelFlyoutOption
						if !hasInlineGroupVariants && len(thoughtChoices) > 0 {
							flyoutOpts = buildThoughtFlyout(v.Model.ModelID, selected)
							if selected && thoughtCur != "" && len(flyoutOpts) > 0 {
								for _, fo := range flyoutOpts {
									if fo.Selected {
										effortLbl = fo.Label
										break
									}
								}
							}
						}
						modelID := v.Model.ModelID
						renderModelRow(
							rowKey,
							itemLabel,
							effortLbl,
							strings.TrimSpace(v.Model.Description),
							[]string{v.Model.ModelID, itemLabel},
							selected,
							turnRunning,
							"思考强度",
							flyoutOpts,
							func() {
								*openPtr = false
								a.code.modelMenuOpen = false
								a.setCodeACPModel(task, sess, modelID)
							},
						)
					}
				})

			a.renderCodeModelFlyout(c, pal, openSubKey, activeSub, turnRunning)
			return
		}

	})
}
