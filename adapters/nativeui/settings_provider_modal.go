package nativeui

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/provider"
)

const apiKeyMaskedPlaceholder = "••••••••••••"

// isMaskedAPIKey reports whether raw looks like a masked placeholder string
// (only bullet/asterisk mask characters) so saving never overwrites a stored key.
func isMaskedAPIKey(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	for _, r := range trimmed {
		if r != '•' && r != '*' {
			return false
		}
	}
	return true
}

func settingsFieldLabel(c *ui.Context, pal cds.Palette, label string, required bool) {
	settingsFieldLabelWithHelp(c, pal, label, required, "")
}

func settingsFieldLabelWithHelp(c *ui.Context, pal cds.Palette, label string, required bool, helpText string) {
	ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
		ui.Text(c, label).
			FontSize(cds.TextCaption).
			FontWeight(500).
			TextColor(pal.TextPrimary).
			SingleLine()
		if required {
			ui.Text(c, "*").
				FontSize(cds.TextCaption).
				FontWeight(600).
				TextColor(pal.Danger).
				SingleLine()
		}
		if helpText != "" {
			cds.HelpTipButton(c, pal, helpText)
		}
	})
}

func settingsRequiredField(c *ui.Context, pal cds.Palette, grow bool, label, hint string, required bool, control func()) {
	settingsRequiredFieldWithHelp(c, pal, grow, label, hint, "", required, control)
}

func settingsRequiredFieldWithHelp(c *ui.Context, pal cds.Palette, grow bool, label, hint, helpText string, required bool, control func()) {
	col := ui.Column(c).MinWidth(0).Gap(cds.Space1)
	if grow {
		col.Grow(1)
	} else {
		col.FillWidth()
	}
	col.Children(func() {
		settingsFieldLabelWithHelp(c, pal, label, required, helpText)
		if hint != "" {
			ui.Text(c, hint).
				FontSize(cds.TextCaption).
				TextColor(pal.TextMuted)
		}
		if control != nil {
			control()
		}
	})
}

func (a *App) draftIsCodexOAuth() bool {
	return a.settings.providerDraft.IsCodexOAuth()
}

func (a *App) draftIsOAuth() bool {
	return a.settings.providerDraft.IsOAuth()
}

func (a *App) syncDraftOAuthDisplayName(accountLabel string) {
	s := &a.settings
	if !s.providerDraft.IsOAuth() {
		return
	}
	acct := strings.TrimSpace(accountLabel)
	if acct == "" {
		return
	}
	base := provider.DefaultOAuthBaseName(s.providerDraft.Kind)
	id := strings.TrimSpace(s.providerDraft.ID)
	cur := strings.TrimSpace(s.providerDraft.Name)
	isAuto := cur == "" || cur == id || cur == base || (base != "" && id != "" && cur == base+" ("+id+")")
	if !isAuto {
		return
	}
	formatted := provider.FormatOAuthDisplayName(s.providerDraft.Kind, base, acct, id)
	if formatted == "" {
		return
	}
	wasClean := s.providerDraft.Name == s.draftBaseline.Name
	s.providerDraft.Name = formatted
	if wasClean {
		s.draftBaseline.Name = formatted
	}
}

func (a *App) cancelCodexOAuthLoginFor(id string) {
	s := &a.settings
	id = strings.TrimSpace(id)
	if id == "" {
		id = "openai-codex"
	}
	if s.codexOAuthCancels != nil {
		if cancel := s.codexOAuthCancels[id]; cancel != nil {
			cancel()
			delete(s.codexOAuthCancels, id)
		}
	}
	if a.deps.Providers != nil {
		a.deps.Providers.CancelCodexOAuthLogin(id)
	}
}

func (a *App) cancelCodexOAuthLogin() {
	if id := strings.TrimSpace(a.settings.providerDraft.ID); id != "" {
		a.cancelCodexOAuthLoginFor(id)
	}
}

func (a *App) loadOAuthStatus(c *ui.Context, id string, codex bool) {
	if !codex || id == "" || a.deps.Providers == nil {
		return
	}
	s := &a.settings
	revision := s.providerDraftRevision
	current := func() bool { return s.editing && s.providerDraft.ID == id && s.providerDraftRevision == revision }
	a.settingsJob(c, "oauth-status:"+id, func() func() {
		status := a.deps.Providers.CodexOAuthStatus(id)
		return func() {
			if current() {
				s.setCodexOAuthStatus(id, status)
			}
		}
	})
}

func (a *App) startCodexOAuthLogin(c *ui.Context) {
	s := &a.settings
	if a.deps.Providers == nil {
		s.setProviderModalError("供应商服务不可用")
		return
	}
	id := strings.TrimSpace(s.providerDraft.ID)
	if id == "" {
		id = "openai-codex"
		s.providerDraft.ID = id
	}
	if !providerIDPattern.MatchString(id) {
		s.setProviderModalError("供应商标识需为 1–64 位字母、数字、点、下划线或短横线")
		return
	}
	s.clearProviderModalError()
	ctx, cancel := context.WithCancel(context.Background())
	if s.codexOAuthCancels == nil {
		s.codexOAuthCancels = make(map[string]context.CancelFunc)
	}
	s.codexOAuthCancels[id] = cancel
	services := c.Services()
	a.settingsJob(c, "codex-oauth-login:"+id, func() func() {
		defer cancel()
		status, err := a.deps.Providers.StartCodexOAuthLogin(ctx, id, func(pending provider.CodexOAuthStatus) {
			a.postSettingsResult(services, settingsResult{apply: func() {
				if ctx.Err() == nil {
					s.setCodexOAuthStatus(id, pending)
				}
			}})
		})
		cancelled := ctx.Err() == context.Canceled
		return func() {
			if s.codexOAuthCancels != nil {
				delete(s.codexOAuthCancels, id)
			}
			s.setCodexOAuthStatus(id, status)
			if err == nil {
				a.reloadProviderCatalog(c)
			}
			if !s.editing || strings.TrimSpace(s.providerDraft.ID) != id {
				return
			}
			if err != nil {
				if cancelled {
					s.clearProviderModalError()
					a.Notify("已取消 OpenAI 登录")
					return
				}
				s.setProviderModalError("OpenAI OAuth 登录失败：" + err.Error())
				a.Notify("OpenAI OAuth 登录失败")
				return
			}
			s.clearProviderModalError()
			s.configured = status.Connected
			a.syncDraftOAuthDisplayName(codexStatusAccountLabel(status))

			a.Notify("OpenAI Codex 登录成功")
		}
	})
}

func (a *App) importLocalCodexAuth(c *ui.Context) {
	s := &a.settings
	if a.deps.Providers == nil {
		s.setProviderModalError("供应商服务不可用")
		return
	}
	id := strings.TrimSpace(s.providerDraft.ID)
	if id == "" {
		id = "openai-codex"
		s.providerDraft.ID = id
	}
	if !providerIDPattern.MatchString(id) {
		s.setProviderModalError("供应商标识需为 1–64 位字母、数字、点、下划线或短横线")
		return
	}
	s.clearProviderModalError()
	a.settingsJob(c, "codex-oauth-import:"+id, func() func() {
		status, err := a.deps.Providers.ImportLocalCodexAuth(id)
		return func() {
			if err == nil {
				s.setCodexOAuthStatus(id, status)
				a.reloadProviderCatalog(c)
			}
			if !s.editing || strings.TrimSpace(s.providerDraft.ID) != id {
				return
			}
			if err != nil {
				s.setProviderModalError("导入本地 Codex 认证失败：" + err.Error())
				a.Notify("导入本地 Codex 认证失败")
				return
			}
			s.configured = status.Connected
			a.syncDraftOAuthDisplayName(codexStatusAccountLabel(status))
			s.clearProviderModalError()

			a.Notify("已导入本地 ~/.codex/auth.json")
		}
	})
}

func (a *App) logoutOAuth(c *ui.Context, id string, codex bool) {
	if !codex || a.deps.Providers == nil || id == "" {
		return
	}
	s := &a.settings
	a.settingsJob(c, "oauth-logout:"+id, func() func() {
		err := a.deps.Providers.LogoutCodexOAuth(id)
		return func() {
			if err != nil {
				s.setProviderModalError("退出登录失败：" + err.Error())
				return
			}
			delete(s.codexOAuthStatuses, id)
			if s.providerDraft.ID == id {
				s.configured = false
				s.clearProviderModalError()
			}
			a.reloadProviderCatalog(c)
			a.Notify("已退出登录")
		}
	})
}

func (a *App) renderCodexOAuthSection(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	id := strings.TrimSpace(s.providerDraft.ID)
	st, ok := s.codexOAuthStatus(id)
	if !ok {
		st.Connected = s.configured
		for _, p := range s.providers {
			if p.ID == id {
				st.Email = p.AccountLabel
				break
			}
		}
		a.loadOAuthStatus(c, id, true)
	}
	loggingIn := s.codexLoginBusy(id) || st.LoggingIn
	importing := s.busy["codex-oauth-import:"+id] || s.busy["oauth-status:"+id] || s.busy["oauth-logout:"+id]

	cds.SurfaceCard(c, pal, cds.RadiusBtn).FillWidth().Padding(cds.Space3).Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Wrap().Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
				ui.Text(c, "OpenAI Codex 账号认证").
					FontSize(cds.TextFootnote).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					SingleLine()

			})

			switch {
			case loggingIn:
				cds.Badge(c, pal, "登录中...", cds.ToneWarning)
			case st.Connected:
				acct := codexStatusAccountLabel(st)
				if acct == "" {
					acct = "OpenAI 账号"
				}
				cds.Badge(c, pal, "已登录 · "+acct, cds.ToneSuccess)
			default:
				cds.Badge(c, pal, "未登录", cds.ToneNeutral)
			}
		})

		if loggingIn && st.UserCode != "" {
			settingsText(c, pal, "复制下方设备码，打开 Codex 认证页，粘贴设备码并确认登录。完成后回到糖包。")
			ui.Text(c, st.UserCode).Font(cds.FontMono).FontSize(cds.TextHeading).Selectable()
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Wrap().Children(func() {
				if settingsButton(c, pal, "复制设备码", cds.ButtonSecondary, false) {
					c.WriteClipboard(st.UserCode)
				}
				if settingsButton(c, pal, "打开 Codex 认证页", cds.ButtonPrimary, false) {
					if a.deps.OpenURL == nil || a.deps.OpenURL(st.AuthURL) != nil {
						c.WriteClipboard(st.AuthURL)
						a.Notify("认证地址已复制")
					}
				}
			})
		}
		if st.Connected {
			var meta []string
			switch st.Source {
			case "codex_cli":
				meta = append(meta, "来源：本地 ~/.codex/auth.json")
			case "device":
				meta = append(meta, "来源：Codex 设备认证")
			default:
				meta = append(meta, "来源：浏览器 OAuth (PKCE)")
			}
			if !st.ExpiresAt.IsZero() {
				meta = append(meta, "令牌有效期至 "+st.ExpiresAt.Local().Format("2006-01-02 15:04"))
			}
			settingsText(c, pal, strings.Join(meta, " · "))
		}

		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Wrap().Children(func() {
			if loggingIn {
				cds.ButtonSized(c, pal, "登录中...", cds.ButtonPrimary, cds.ButtonSM).Disabled(true)
				if settingsButton(c, pal, "取消登录", cds.ButtonGhost, false) {
					a.cancelCodexOAuthLogin()
				}
			} else {
				loginVariant := cds.ButtonPrimary
				if st.Connected {
					loginVariant = cds.ButtonSecondary
				}
				if settingsButton(c, pal, "使用 Codex 设备码登录", loginVariant, importing || a.deps.Providers == nil) {
					a.startCodexOAuthLogin(c)
				}
				if st.LocalAuthAvailable {
					importLabel := "导入本地 ~/.codex/auth.json"
					if importing {
						importLabel = "正在导入…"
					}
					if settingsButton(c, pal, importLabel, cds.ButtonSecondary, importing || a.deps.Providers == nil) {
						a.importLocalCodexAuth(c)
					}
				}
				if st.Connected {
					if settingsButton(c, pal, "退出登录", cds.ButtonGhostDanger, importing || a.deps.Providers == nil) {
						a.logoutOAuth(c, id, true)
					}
				}
			}
		})
	})
}

func (a *App) prepareProviderDraft(requireModels bool) (provider.ProviderConfig, string, bool) {
	s := &a.settings
	if a.deps.Providers == nil {
		s.setProviderModalError("供应商服务不可用")
		return provider.ProviderConfig{}, "", false
	}
	p := s.providerDraft
	isCodexOAuth := a.draftIsCodexOAuth()
	isOAuth := isCodexOAuth
	id := strings.TrimSpace(p.ID)
	name := strings.TrimSpace(p.Name)
	baseURL := strings.TrimSpace(p.BaseURL)
	if isCodexOAuth && baseURL == "" {
		baseURL = provider.DefaultCodexBaseURL
	}
	if !providerIDPattern.MatchString(id) {
		msg := "供应商标识需为 1–64 位字母、数字、点、下划线或短横线"
		s.setProviderModalError(msg)
		a.Notify(msg)
		return provider.ProviderConfig{}, "", false
	}
	if !isOAuth && baseURL == "" {
		msg := "接口地址不能为空"
		s.setProviderModalError(msg)
		a.Notify(msg)
		return provider.ProviderConfig{}, "", false
	}
	if name == "" {
		name = id
	}
	models := make([]provider.ProviderModel, 0, len(s.modelRows))
	for _, row := range s.modelRows {
		mid := strings.TrimSpace(row.ID)
		if mid == "" {
			continue
		}
		m := provider.ProviderModel{
			ID:            mid,
			ContextWindow: parseModelWindow(row.ContextWindow),
			MaxOutput:     parseModelWindow(row.MaxOutput),
		}
		if row.Images {
			v := true
			m.Images = &v
		}
		models = append(models, m)
	}
	var imageModels []string
	if p.SupportsImageGeneration() {
		imageModels = make([]string, 0, len(s.imageModelRows))
		for _, row := range s.imageModelRows {
			if mid := strings.TrimSpace(row.ID); mid != "" {
				imageModels = append(imageModels, mid)
			}
		}
	}
	if len(models) == 0 && len(imageModels) == 0 {
		if requireModels {
			s.setProviderModalError("请至少填写一条对话模型或生图模型")
			return provider.ProviderConfig{}, "", false
		}
		if !s.editingNew {
			if len(p.Models) > 0 {
				models = append([]provider.ProviderModel(nil), p.Models...)
			} else {
				for _, existing := range s.providers {
					if existing.ID == id {
						models = append([]provider.ProviderModel(nil), existing.Models...)
						if len(models) == 0 && existing.Model != "" {
							models = []provider.ProviderModel{{ID: existing.Model}}
						}
						if p.SupportsImageGeneration() && len(imageModels) == 0 && len(existing.ImageModels) > 0 {
							imageModels = append([]string(nil), existing.ImageModels...)
						}
						break
					}
				}
			}
		}
	}
	key := strings.TrimSpace(s.keyDraft)
	if isMaskedAPIKey(key) {
		key = ""
	}
	if !isOAuth && s.editingNew && !s.configured && key == "" {
		s.setProviderModalError("新建供应商必须填写 API Key")
		return provider.ProviderConfig{}, "", false
	}

	p.ID = id
	p.Name = name
	p.BaseURL = baseURL
	if isCodexOAuth {
		p.Kind = provider.ProviderKindCodexOAuth
		p.AuthMode = provider.AuthModeOAuthCodex
	} else {
		if strings.TrimSpace(p.Kind) == "" {
			p.Kind = provider.ProviderKindChatCompletions
		}
		p.AuthMode = provider.AuthModeAPIKey
	}
	p.Models = models
	p.ImageModels = imageModels
	if len(models) > 0 {
		p.Model = models[0].ID
	} else {
		p.Model = ""
	}

	return p, key, true
}

func (a *App) saveProviderDraft(c *ui.Context, closeEditor bool, onSaved func()) {
	s := &a.settings
	if s.busy["save-provider"] {
		return
	}
	cfg, key, valid := a.prepareProviderDraft(closeEditor)
	if !valid {
		return
	}
	s.providerCatalogRevision++
	revision := s.providerCatalogRevision
	draftRevision := s.providerDraftRevision
	a.settingsJob(c, "save-provider", func() func() {
		info, err := a.deps.Providers.Upsert(cfg)
		if err == nil && cfg.IsAPIKey() && key != "" {
			err = a.deps.Providers.SetKey(cfg.ID, key)
			info.Configured = err == nil
		}
		items, listErr := a.deps.Providers.List()
		return func() {
			if s.providerCatalogRevision == revision {
				a.applyProviderCatalog(items, listErr)
			} else {
				a.reloadProviderCatalog(c)
			}
			if !s.editing || s.providerDraftRevision != draftRevision || strings.TrimSpace(s.providerDraft.ID) != cfg.ID {
				return
			}
			if err != nil {
				s.setProviderModalError("保存供应商失败：" + err.Error())
				return
			}
			s.providerDraft = cfg
			s.editingNew = false
			s.configured = info.Configured
			s.clearKeyDraft()
			a.maskProviderKey()
			s.clearProviderModalError()
			if closeEditor {
				s.editing = false
				s.draftPending = false
				a.syncProviderBaseline()
			}
			if onSaved != nil {
				onSaved()
			}
		}
	})
}

func (a *App) maskProviderKey() {
	a.settings.keyVisible = false
	a.settings.keyReveal = ""
}

func (a *App) toggleProviderKey() {
	s := &a.settings
	if s.keyVisible {
		a.maskProviderKey()
		return
	}
	if s.keyDraft == "" && s.configured {
		if a.deps.GetSecret == nil {
			s.setProviderModalError("密钥读取不可用")
			return
		}
		key, err := a.deps.GetSecret(s.draftBaseline.ID)
		if err != nil || key == "" {
			s.setProviderModalError("读取密钥失败")
			return
		}
		s.keyReveal = key
	}
	s.clearProviderModalError()
	s.keyVisible = true
}

func (a *App) renderProviderModal(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	p := &s.providerDraft
	open := s.editing
	title := "编辑供应商"
	if s.editingNew {
		title = "添加供应商"
	}
	if s.discoverModalOpen {
		title = "拉取模型"
	}
	width, height := c.Size()
	cds.ModalShellSized(c, pal, &open, title, min(float32(760), max(1, width-2*cds.Space6)), 620, func() {
		ui.Column(c).FillWidth().Grow(1).MinHeight(0).MinWidth(0).Gap(cds.Space3).Children(func() {
			modalErr := s.providerModalError
			if modalErr == "" {
				modalErr = s.errorText
			}
			effH := float32(620)
			if height > 0 {
				effH = min(effH, max(200, height-2*cds.Space6))
			}
			bannerBudget := float32(0)
			if modalErr != "" {
				bannerBudget = 136
			}
			scrollH := max(120, min(float32(460), effH-168-bannerBudget))
			if s.discoverModalOpen {
				selectedCount := a.renderDiscoverInlineBody(c, pal, scrollH)
				if modalErr != "" {
					cds.BoundedStatusBanner(c, pal, modalErr, cds.ToneDanger, 120)
				}
				a.renderDiscoverFooter(c, pal, selectedCount)
				return
			}

			ui.Scroll(c).FillWidth().MaxHeight(scrollH).Shrink(1).MinHeight(0).MinWidth(0).Padding(0, cds.Space4, 0, 0).Gap(cds.Space3).Children(func() {
				ui.Column(c).FillWidth().Disabled(s.busy["save-provider"]).Children(func() {
					a.settingsProviderForm(c, pal)
				})
			})
			if modalErr != "" {
				cds.BoundedStatusBanner(c, pal, modalErr, cds.ToneDanger, 120)
			}

			ui.Row(c).FillWidth().Shrink(0).Justify(ui.End).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
				if !s.editingNew && settingsIconAction(c, pal, "trash", "删除", cds.ButtonGhostDanger, false) {
					s.confirm = "delete"
					s.confirmID = p.ID
				}
				if cds.IconAction(c, pal, "save", "保存", cds.ButtonPrimary, cds.ButtonMD).Disabled(s.busy["save-provider"] || s.codexLoginBusy(p.ID)).Clicked() {
					a.saveProviderDraft(c, true, func() { a.Notify("供应商已保存") })
				}
			})
		})
	})
	if !open {
		a.collapseProviderDraft()
	}
}

func (a *App) renderProviderEnabledControl(c *ui.Context, pal cds.Palette, enabled *bool) {
	ui.Column(c).Shrink(0).Gap(cds.Space1).Children(func() {
		settingsFieldLabel(c, pal, "启用", false)
		ui.Row(c).Height(32).AlignItems(ui.Center).Children(func() {
			ui.Switch(c, enabled).Label("启用")
		})
	})
}

func (a *App) renderProviderProtocolControl(c *ui.Context, pal cds.Palette, kindPtr *string, grow bool) {
	cur := strings.TrimSpace(*kindPtr)
	if cur == "" || cur == provider.ProviderKindCustom {
		cur = provider.ProviderKindChatCompletions
	}
	opts := []cds.SelectOption{
		{Value: provider.ProviderKindChatCompletions, Label: "OpenAI Chat Completions"},
		{Value: provider.ProviderKindResponses, Label: "OpenAI Responses"},
		{Value: provider.ProviderKindMessages, Label: "Anthropic Messages"},
	}
	renderSelect := func() {
		if chosen, changed := cds.SelectPopover(c, pal, &a.settings.providerProtocolOpen, cur, opts, cds.SelectPopoverConfig{
			Placeholder: "选择协议",
			AnchorLabel: "协议",
			Width:       240,
		}); changed {
			*kindPtr = chosen.Value
		}
	}
	if grow {
		ui.Box(c).Width(240).Shrink(0).Children(func() {
			settingsRequiredField(c, pal, false, "协议", "", false, renderSelect)
		})
		return
	}
	settingsRequiredField(c, pal, false, "协议", "", false, renderSelect)
}

func (a *App) settingsProviderForm(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	p := &s.providerDraft
	width, _ := c.Size()
	singleCol := width > 0 && width < 720

	isOAuth := a.draftIsOAuth()
	baseURLPlaceholder := "https://api.example.com/v1"

	ui.Column(c).FillWidth().Padding(cds.Space1, 0).Gap(cds.Space3).Children(func() {
		// Fields are keyed so their focus and caret survive the layout
		// switching between one and two columns when the window is resized.
		if singleCol {
			c.Key("prov-id-row")
			ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(cds.Space3).Children(func() {
				c.Key("prov-id")
				settingsRequiredField(c, pal, true, "ID", "", true, func() {
					ui.TextInput(c, &p.ID).Label("ID").Placeholder("例如 openai、apizh").FillWidth()
				})
				c.Key("prov-enabled")
				a.renderProviderEnabledControl(c, pal, &p.Enabled)
			})
			c.Key("prov-name")
			settingsRequiredField(c, pal, false, "显示名称", "", false, func() {
				ui.TextInput(c, &p.Name).Label("显示名称").Placeholder("可选，留空自动使用 ID").FillWidth()
			})
			if !isOAuth {
				c.Key("prov-baseurl")
				settingsRequiredField(c, pal, false, "接口地址", "", true, func() {
					ui.TextInput(c, &p.BaseURL).Label("接口地址").Placeholder(baseURLPlaceholder).FillWidth()
				})
				c.Key("prov-protocol")
				a.renderProviderProtocolControl(c, pal, &p.Kind, false)
			}
		} else {
			c.Key("prov-id-row")
			ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(cds.Space3).Children(func() {
				c.Key("prov-id")
				settingsRequiredField(c, pal, true, "ID", "", true, func() {
					ui.TextInput(c, &p.ID).Label("ID").Placeholder("例如 openai、apizh").FillWidth()
				})
				c.Key("prov-name")
				settingsRequiredField(c, pal, true, "显示名称", "", false, func() {
					ui.TextInput(c, &p.Name).Label("显示名称").Placeholder("可选，留空自动使用 ID").FillWidth()
				})
				c.Key("prov-enabled")
				a.renderProviderEnabledControl(c, pal, &p.Enabled)
			})
			if !isOAuth {
				c.Key("prov-baseurl-row")
				ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(cds.Space3).Children(func() {
					c.Key("prov-baseurl")
					settingsRequiredField(c, pal, true, "接口地址", "", true, func() {
						ui.TextInput(c, &p.BaseURL).Label("接口地址").Placeholder(baseURLPlaceholder).FillWidth()
					})
					c.Key("prov-protocol")
					a.renderProviderProtocolControl(c, pal, &p.Kind, true)
				})
			}
		}

		if a.draftIsCodexOAuth() {
			a.renderCodexOAuthSection(c, pal)
		} else {
			keyStatus := "未配置"
			if s.configured {
				keyStatus = "已配置"
			}
			vaultText := "密钥库状态不可用"
			vaultNeedsWarn := false
			if a.deps.SecretsStatus != nil {
				status, err := a.deps.SecretsStatus()
				if err != nil {
					s.setProviderModalError("读取密钥库状态失败：" + err.Error())
					vaultText = "读取密钥库状态失败"
					vaultNeedsWarn = true
				} else if status.NeedsRecovery {
					vaultText = "密钥库需要恢复"
					vaultNeedsWarn = true
				} else if status.Recovered {
					vaultText = "密钥库已恢复"
				} else if status.VaultExists {
					vaultText = "密钥库可用"
				} else {
					vaultText = "密钥库尚未创建"
				}
			}

			ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
					settingsFieldLabelWithHelp(c, pal, "API Key", true, "密钥保存在系统凭据密钥库中。\n当前状态："+vaultText)
					settingsText(c, pal, keyStatus)
				})
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
					binding := &s.keyDraft
					if s.keyVisible && s.keyDraft == "" && s.keyReveal != "" {
						binding = &s.keyReveal
					}
					input := ui.TextInput(c, binding).Label("API Key").Grow(1).MinWidth(0)
					if binding == &s.keyReveal {
						input.ReadOnly(true)
					}
					if !s.keyVisible {
						input.Password()
						if s.configured && s.keyDraft == "" {
							input.Placeholder(apiKeyMaskedPlaceholder).PlaceholderColor(pal.TextSecondary)
						} else {
							input.Placeholder("输入 API Key").PlaceholderColor(pal.TextMuted)
						}
					} else if *binding == "" {
						input.Placeholder("输入 API Key").PlaceholderColor(pal.TextMuted)
					} else {
						input.Placeholder("")
					}
					a.renderProviderKeyVisibilityButton(c, pal)
					if cds.IconButton(c, pal, "copy", "复制密钥", false).Disabled(!s.keyVisible || *binding == "").Clicked() {
						c.WriteClipboard(*binding)
					}
				})
				if vaultNeedsWarn {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.Start).Children(func() {
						ui.Text(c, vaultText).FontSize(cds.TextCaption).TextColor(pal.Warning)
					})
				}
			})
		}

		ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Wrap().Gap(cds.Space1).Children(func() {
				if p.SupportsImageGeneration() {
					settingsFieldLabel(c, pal, "模型", true)
				} else {
					settingsFieldLabelWithHelp(c, pal, "模型", true, "该 OAuth 供应商仅提供对话与识图接口，不支持生图模型配置。")
				}
				ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Wrap().Children(func() {
					label := "测试连接"
					if s.busy["test"] {
						label = "正在测试…"
					}
					if settingsButton(c, pal, label, cds.ButtonSecondary, s.busy["test"]) {
						a.saveProviderDraft(c, false, func() {
							id := s.providerDraft.ID
							a.settingsJob(c, "test", func() func() {
								result, err := a.deps.Providers.Test(id)
								return func() {
									if !s.editing || s.providerDraft.ID != id {
										return
									}
									if err != nil {
										s.setProviderModalError("连接测试失败：" + err.Error())
										a.Notify("连接测试失败")
									} else if !result.OK {
										s.setProviderModalError("连接测试失败：" + result.Error)
										a.Notify("连接测试失败")
									} else {
										s.clearProviderModalError()
										a.Notify(fmt.Sprintf("连接成功，耗时 %d 毫秒", result.LatencyMs))
									}
								}
							})
						})
					}
					label = "拉取模型"
					if s.busy["discover"] {
						label = "正在拉取…"
					}
					if settingsButton(c, pal, label, cds.ButtonSecondary, s.busy["discover"]) {
						a.openDiscoverModelsModal(c, 0)
					}
					if settingsIconAction(c, pal, "plus", "添加模型", cds.ButtonSecondary, false) {
						s.modelRows = append(s.modelRows, providerModelDraft{key: nextModelRowKey()})
					}
				})
			})

			ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
				removeIdx := -1
				moveFrom, moveTo := -1, -1
				for i := range s.modelRows {
					row := &s.modelRows[i]
					if row.key == 0 {
						row.key = nextModelRowKey()
					}
					c.Key(row.key)
					brand := cds.DetectBrand(p.Name, p.ID, row.ID)
					var rowOpts []cds.SelectOption
					if len(s.discoveredModels) > 0 {
						usedByOther := make(map[string]bool, len(s.modelRows))
						for j, other := range s.modelRows {
							if j != i {
								if oid := strings.TrimSpace(other.ID); oid != "" {
									usedByOther[oid] = true
								}
							}
						}
						rowOpts = make([]cds.SelectOption, 0, len(s.discoveredModels))
						for _, mid := range s.discoveredModels {
							if !usedByOther[mid] {
								rowOpts = append(rowOpts, cds.SelectOption{Value: mid, Label: mid})
							}
						}
					}
					renderRowPicker := func() {
						if len(s.discoveredModels) == 0 {
							return
						}
						btn := cds.IconButtonSized(c, pal, "chevron-down", "从已拉取模型选择", cds.ButtonHeightSM, false)
						btn.PopoverMenuButton(func(m *ui.Menu) {
							if len(rowOpts) == 0 {
								m.Item("暂无其他可选模型").Disabled(true)
								return
							}
							for _, opt := range rowOpts {
								if m.Item(opt.Value).Radio(opt.Value == row.ID).Chosen() {
									row.ID = opt.Value
								}
							}
						})
					}
					rowGripLabel := "拖拽调整模型顺序：" + strings.TrimSpace(row.ID)
					if strings.TrimSpace(row.ID) == "" {
						rowGripLabel = fmt.Sprintf("拖拽调整模型顺序：%d", i+1)
					}
					card := cds.SurfaceCard(c, pal, cds.RadiusBtn).
						FillWidth().
						Padding(cds.Space2, cds.Space3).
						Gap(cds.Space2).
						Children(func() {
							if singleCol {
								ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
									settingsGripHandle(c, pal, "拖拽调整模型顺序", rowGripLabel)
									cds.BrandIcon(c, pal, cds.IconSizeSM, brand)
									ui.TextInput(c, &row.ID).Label("模型 ID").Placeholder("模型 ID").Grow(1).MinWidth(0)
									renderRowPicker()
									if settingsIconAction(c, pal, "trash", "删除", cds.ButtonGhostDanger, false) {
										removeIdx = i
									}
								})
								ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Wrap().Children(func() {
									ui.TextInput(c, &row.ContextWindow).Label("上下文").Placeholder("上下文").Grow(1).MinWidth(96)
									ui.TextInput(c, &row.MaxOutput).Label("最大输出").Placeholder("最大输出").Grow(1).MinWidth(96)
									ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
										ui.Text(c, "图像").FontSize(cds.TextCaption).TextColor(pal.TextSecondary)
										ui.Switch(c, &row.Images)
									})
								})
							} else {
								ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
									settingsGripHandle(c, pal, "拖拽调整模型顺序", rowGripLabel)
									cds.BrandIcon(c, pal, cds.IconSizeSM, brand)
									ui.TextInput(c, &row.ID).Label("模型 ID").Placeholder("模型 ID").Grow(1).MinWidth(100)
									renderRowPicker()
									ui.TextInput(c, &row.ContextWindow).Label("上下文").Placeholder("上下文").Width(96)
									ui.TextInput(c, &row.MaxOutput).Label("最大输出").Placeholder("最大输出").Width(96)
									ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
										ui.Text(c, "图像").FontSize(cds.TextCaption).TextColor(pal.TextSecondary)
										ui.Switch(c, &row.Images)
									})
									if settingsIconAction(c, pal, "trash", "删除", cds.ButtonGhostDanger, false) {
										removeIdx = i
									}
								})
							}
						})
					if from, to, ok := handleRowDragReorder(card, pal, i, modelRowDragPayload{Index: i}, func(v modelRowDragPayload) int { return v.Index }); ok {
						moveFrom, moveTo = from, to
					}
				}
				if removeIdx >= 0 {
					s.modelRows = append(s.modelRows[:removeIdx], s.modelRows[removeIdx+1:]...)
					s.modelPickerOpen = 0
				} else if moveFrom >= 0 {
					s.modelRows = reorderSlice(s.modelRows, moveFrom, moveTo)
				}
			})
		})

		if p.SupportsImageGeneration() {
			a.renderProviderImageModelsSection(c, pal, p)
		}
	})
}

func (a *App) openDiscoverModelsModal(c *ui.Context, target int) {
	s := &a.settings
	if target == 1 && !s.providerDraft.SupportsImageGeneration() {
		target = 0
	}
	s.discoverTarget = target
	a.saveProviderDraft(c, false, func() {
		id := s.providerDraft.ID
		if s.hasDiscovered && s.discoveredProviderID == id {
			s.discoverQuery = ""
			s.discoverSelected = make(map[string]bool)
			a.maskProviderKey()
			s.discoverModalOpen = true
		} else {
			a.settingsJob(c, "discover", func() func() {
				models, err := a.deps.Providers.DiscoverModels(id)
				return func() {
					if !s.editing || s.providerDraft.ID != id {
						return
					}
					if err != nil {
						s.setProviderModalError("拉取模型失败：" + err.Error())
						a.Notify("拉取模型失败")
					} else {
						s.clearProviderModalError()
						s.discoveredModels = models
						s.discoveredProviderID = id
						s.hasDiscovered = true
						s.discoverQuery = ""
						s.discoverSelected = make(map[string]bool)
						a.maskProviderKey()
						s.discoverModalOpen = true
					}
				}
			})
		}
	})
}

func (a *App) renderProviderImageModelsSection(c *ui.Context, pal cds.Palette, p *provider.ProviderConfig) {
	s := &a.settings
	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Wrap().Gap(cds.Space1).Children(func() {
			settingsFieldLabelWithHelp(c, pal, "生图模型", false, "配置该供应商用于图像生成（generate_image）的模型 ID，如 gpt-image-1、dall-e-3、gemini-2.5-flash-image 或 flux-*。\n未单独配置生图模型，将在调用时自动匹配。")
			ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Wrap().Children(func() {
				lbl := "从拉取列表导入"
				if s.busy["discover"] {
					lbl = "正在拉取…"
				}
				if settingsButton(c, pal, lbl, cds.ButtonSecondary, s.busy["discover"]) {
					a.openDiscoverModelsModal(c, 1)
				}
				if settingsIconAction(c, pal, "plus", "添加生图模型", cds.ButtonSecondary, false) {
					s.imageModelRows = append(s.imageModelRows, providerImageModelDraft{key: nextModelRowKey()})
				}
			})
		})

		if len(s.imageModelRows) == 0 {
			return
		}

		ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
			removeIdx := -1
			for i := range s.imageModelRows {
				row := &s.imageModelRows[i]
				if row.key == 0 {
					row.key = nextModelRowKey()
				}
				c.Key("img-mod:" + fmt.Sprintf("%d", row.key))
				brand := cds.DetectBrand(p.Name, p.ID, row.ID)
				var rowOpts []cds.SelectOption
				if len(s.discoveredModels) > 0 {
					used := make(map[string]bool, len(s.imageModelRows))
					for j, other := range s.imageModelRows {
						if j != i {
							if oid := strings.TrimSpace(other.ID); oid != "" {
								used[oid] = true
							}
						}
					}
					for _, mid := range s.discoveredModels {
						if !used[mid] {
							rowOpts = append(rowOpts, cds.SelectOption{Value: mid, Label: mid})
						}
					}
				}
				cds.SurfaceCard(c, pal, cds.RadiusBtn).
					FillWidth().
					Padding(cds.Space2, cds.Space3).
					Children(func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
							cds.BrandIcon(c, pal, cds.IconSizeSM, brand)
							ui.TextInput(c, &row.ID).Label("生图模型 ID").Placeholder("例如 gpt-image-1、dall-e-3、gemini-2.5-flash-image").Grow(1).MinWidth(0)
							if len(s.discoveredModels) > 0 {
								btn := cds.IconButtonSized(c, pal, "chevron-down", "从已拉取模型选择生图模型", cds.ButtonHeightSM, false)
								btn.PopoverMenuButton(func(m *ui.Menu) {
									if len(rowOpts) == 0 {
										m.Item("暂无其他可选模型").Disabled(true)
										return
									}
									for _, opt := range rowOpts {
										if m.Item(opt.Value).Radio(opt.Value == row.ID).Chosen() {
											row.ID = opt.Value
										}
									}
								})
							}
							if settingsIconAction(c, pal, "trash", "删除生图模型", cds.ButtonGhostDanger, false) {
								removeIdx = i
							}
						})
					})
			}
			if removeIdx >= 0 {
				s.imageModelRows = append(s.imageModelRows[:removeIdx], s.imageModelRows[removeIdx+1:]...)
			}
		})
	})
}

func (a *App) discoverTargetExistingSet() map[string]bool {
	s := &a.settings
	existing := make(map[string]bool)
	if s.discoverTarget == 1 {
		for _, row := range s.imageModelRows {
			if id := strings.TrimSpace(row.ID); id != "" {
				existing[id] = true
			}
		}
		return existing
	}
	for _, row := range s.modelRows {
		if id := strings.TrimSpace(row.ID); id != "" {
			existing[id] = true
		}
	}
	return existing
}

func (a *App) renderDiscoverInlineBody(c *ui.Context, pal cds.Palette, scrollH float32) int {
	s := &a.settings
	if s.discoverSelected == nil {
		s.discoverSelected = make(map[string]bool)
	}
	if !s.providerDraft.SupportsImageGeneration() {
		s.discoverTarget = 0
	}

	ui.Column(c).FillWidth().Grow(1).MinHeight(0).Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space2).Wrap().Children(func() {
			ui.TextInput(c, &s.discoverQuery).Placeholder("搜索模型 ID…").Grow(1).MinWidth(180)
			if s.providerDraft.SupportsImageGeneration() {
				cds.SegmentedTrack(c, pal, func() {
					if cds.SegmentedOption(c, pal, "对话模型", s.discoverTarget != 1, false).Clicked() {
						s.discoverTarget = 0
					}
					if cds.SegmentedOption(c, pal, "生图模型", s.discoverTarget == 1, false).Clicked() {
						s.discoverTarget = 1
					}
				})
			}
		})

		existing := a.discoverTargetExistingSet()
		q := strings.ToLower(strings.TrimSpace(s.discoverQuery))
		visible := make([]string, 0, len(s.discoveredModels))
		selectable := make([]string, 0, len(s.discoveredModels))
		for _, id := range s.discoveredModels {
			if q != "" && !strings.Contains(strings.ToLower(id), q) {
				continue
			}
			visible = append(visible, id)
			if !existing[id] {
				selectable = append(selectable, id)
			}
		}

		allSelected := len(selectable) > 0
		for _, id := range selectable {
			if !s.discoverSelected[id] {
				allSelected = false
				break
			}
		}
		totalSelected := 0
		for _, id := range s.discoveredModels {
			if !existing[id] && s.discoverSelected[id] {
				totalSelected++
			}
		}

		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
			toggleAll := allSelected
			ui.Checkbox(c, &toggleAll, "全选").Disabled(len(selectable) == 0)
			if toggleAll != allSelected {
				for _, id := range selectable {
					s.discoverSelected[id] = toggleAll
				}
			}
			settingsText(c, pal, fmt.Sprintf("可见 %d 项 · 已选 %d 项", len(visible), totalSelected))
		})

		listH := max(120, scrollH-96)
		ui.Scroll(c).FillWidth().MaxHeight(listH).Shrink(1).MinHeight(0).Padding(cds.Space2).Radius(cds.RadiusPanel).Background(pal.Surface0).Border(1, pal.Border).Gap(cds.Space1).Children(func() {
			if len(visible) == 0 {
				settingsText(c, pal, "没有匹配的模型")
				return
			}
			for i, id := range visible {
				c.Key(i)
				isExisting := existing[id]
				ui.Row(c).FillWidth().Padding(cds.Space1, 0).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
					if isExisting {
						checked := true
						ui.Checkbox(c, &checked, id).Disabled(true)
						cds.Badge(c, pal, "已添加", cds.ToneNeutral)
					} else {
						checked := s.discoverSelected[id]
						ui.Checkbox(c, &checked, id)
						if checked != s.discoverSelected[id] {
							s.discoverSelected[id] = checked
						}
					}
				})
			}
		})
	})

	existing := a.discoverTargetExistingSet()
	totalSelected := 0
	for _, id := range s.discoveredModels {
		if !existing[id] && s.discoverSelected[id] {
			totalSelected++
		}
	}
	return totalSelected
}

func (a *App) renderDiscoverFooter(c *ui.Context, pal cds.Palette, totalSelected int) {
	s := &a.settings
	ui.Row(c).FillWidth().Shrink(0).Justify(ui.End).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
		if settingsButton(c, pal, "返回", cds.ButtonGhost, false) {
			s.discoverModalOpen = false
			return
		}
		if cds.LabeledIconButton(c, pal, "check", "导入所选", cds.ButtonPrimary, cds.ButtonMD).Disabled(totalSelected == 0).Clicked() {
			existing := a.discoverTargetExistingSet()
			added := 0
			for _, id := range s.discoveredModels {
				if s.discoverSelected[id] && !existing[id] {
					if s.discoverTarget == 1 {
						s.imageModelRows = append(s.imageModelRows, providerImageModelDraft{key: nextModelRowKey(), ID: id})
					} else {
						s.modelRows = append(s.modelRows, providerModelDraft{key: nextModelRowKey(), ID: id})
					}
					existing[id] = true
					added++
				}
			}
			s.discoverModalOpen = false
			if added > 0 {
				kind := "对话"
				if s.discoverTarget == 1 {
					kind = "生图"
				}
				a.Notify(fmt.Sprintf("已导入 %d 个%s模型，请保存配置", added, kind))
			}
		}
	})
}
