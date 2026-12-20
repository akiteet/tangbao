package nativeui

import (
	"fmt"
	"github.com/egoist/mygo/ui"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/provider"
)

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
	ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
		ui.Text(c, "糖包默认模型").
			FontSize(cds.TextCaption).
			FontWeight(500).
			TextColor(pal.TextSecondary)
		a.renderDefaultModelSetting(c, pal)
		a.renderDefaultImageModelSetting(c, pal)
		a.renderDefaultVisionModelSetting(c, pal)
	})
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
