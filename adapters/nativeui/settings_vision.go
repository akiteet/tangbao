package nativeui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/provider"
)

type settingsVisionState struct {
	defaultVisionModel     string
	defaultVisionModelOpen bool
}

func (a *App) settingsInitVision(cfg map[string]any) {
	if cfg == nil {
		return
	}
	a.settingsVision.defaultVisionModel, _ = cfg[provider.DefaultVisionModelSetting].(string)
}

func (a *App) visionProviderCatalog() []provider.ProviderInfo {
	if len(a.bot.providers) > 0 {
		return a.bot.providers
	}
	if len(a.settings.providers) > 0 {
		return a.settings.providers
	}
	if a.deps.Providers != nil {
		if list, err := a.deps.Providers.List(); err == nil {
			return list
		}
	}
	return nil
}

// configuredVisionModel returns the resolved (providerID, modelID, ok) for the
// explicitly configured Vision Model supplement. It reads live settings when
// available so changes in Settings take effect immediately without restart.
func (a *App) configuredVisionModel() (string, string, bool) {
	setting := strings.TrimSpace(a.settingsVision.defaultVisionModel)
	if a.deps.LoadSettings != nil {
		if cfg, err := a.deps.LoadSettings(); err == nil && cfg != nil {
			if raw, exists := cfg[provider.DefaultVisionModelSetting]; exists {
				setting, _ = raw.(string)
				a.settingsVision.defaultVisionModel = setting
			}
		}
	}
	return provider.ResolveVisionModel(a.visionProviderCatalog(), setting)
}

func (a *App) hasConfiguredVisionModel() bool {
	_, _, ok := a.configuredVisionModel()
	return ok
}

func collectDefaultVisionModelOptions(providers []provider.ProviderInfo) []settingsDefaultModelOption {
	return collectProviderModelOptions(providers, func(p provider.ProviderInfo, add func(string)) {
		for _, m := range p.Models {
			if m.Images != nil && *m.Images {
				add(m.ID)
			}
		}
	})
}

func (a *App) renderDefaultVisionModelSetting(c *ui.Context, pal cds.Palette) {
	sv := &a.settingsVision
	providers := a.settings.providers
	if len(providers) == 0 {
		providers = a.bot.providers
	}
	options := collectDefaultVisionModelOptions(providers)
	activeLabel := "未配置（关闭）"
	activePID := ""
	activeProvName := ""
	activeVal := strings.TrimSpace(sv.defaultVisionModel)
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
		sv.defaultVisionModelOpen = false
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
				ui.Text(c, "视觉模型").
					FontSize(cds.TextHeading).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					Role(ui.RoleHeading).
					Level(2)
				cds.HelpTipButton(c, pal, "包子模型仅支持文本输入时，按需调用此模型识别图片附件。")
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
				Label("选择视觉模型").
				Expanded(sv.defaultVisionModelOpen && hasOptions).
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
			case sv.defaultVisionModelOpen || hovered:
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
					ui.Text(c, "在下方供应商中开启模型的视觉能力").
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
				sv.defaultVisionModelOpen = !sv.defaultVisionModelOpen
			}

			if sv.defaultVisionModelOpen && hasOptions {
				winW, winH := c.Size()
				panelW := max(float32(300), trigger.Bounds().W)
				if winW > 0 {
					panelW = min(panelW, max(float32(220), winW-cds.Space4))
				}
				maxH := float32(320)
				if winH > 0 {
					maxH = min(maxH, max(float32(180), winH-cds.Space8))
				}
				ui.PopoverBase(c, trigger, &sv.defaultVisionModelOpen, func(panel ui.Element) {
					panel.Width(panelW).
						MaxHeight(maxH).
						Margin(4, 0, 4, 0).
						Radius(12).
						Background(pal.Surface3).
						Border(1, pal.BorderStrong).
						Shadow(0, 12, 32, 0, pal.ShadowLG).
						Clip().
						Label("视觉模型列表")
					ui.Scroll(c).
						FillWidth().
						Grow(1).
						MinHeight(0).
						Padding(6).
						Gap(2).
						Children(func() {
							offSel := activeVal == ""
							offRow := ui.ButtonBase(c).
								FillWidth().
								Height(34).
								Padding(0, 10).
								Radius(cds.RadiusBtn).
								Justify(ui.SpaceBetween).
								AlignItems(ui.Center).
								Gap(cds.Space2).
								Label("未配置（关闭）").
								Checked(offSel)
							offBg := ui.Transparent
							if offRow.Pressed() {
								offBg = pal.SurfacePressed
							} else if offRow.Hovered() {
								offBg = pal.SurfaceHover
							} else if offSel {
								offBg = pal.BrandSubtle
							}
							offRow.Background(offBg).Children(func() {
								ui.Text(c, "未配置（关闭）").FontSize(cds.TextFootnote).FontWeight(boolWeight(offSel)).TextColor(pal.TextPrimary).SingleLine()
								if offSel {
									cds.IconView(c, "check", cds.IconSizeSM, pal.Brand)
								}
							})
							if offRow.Clicked() {
								sv.defaultVisionModelOpen = false
								if a.settingsSave(provider.DefaultVisionModelSetting, "") {
									sv.defaultVisionModel = ""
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
									sv.defaultVisionModelOpen = false
									if a.settingsSave(provider.DefaultVisionModelSetting, opt.Value) {
										sv.defaultVisionModel = opt.Value
									}
								}
							}
						})
				})
			}
		})
}
