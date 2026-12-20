package nativeui

import (
	"github.com/egoist/mygo/ui"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/provider"
)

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
