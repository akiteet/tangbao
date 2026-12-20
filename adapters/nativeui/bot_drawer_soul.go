package nativeui

import (
	"github.com/egoist/mygo/ui"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/tangma"
)

func (a *App) renderSoulMemoryDrawerBody(c *ui.Context, pal cds.Palette, drawerPanel ui.Element) {
	bz, ok := a.activeCompanionEntry()
	if !ok {
		ui.Text(c, "请先选择一个伙伴。").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
		return
	}
	if a.bot.personaCompanion != bz.Spec.Slug {
		a.syncPersonaDraftFromActiveCompanion()
	}
	if a.bot.drawer == botDrawerSoulMemory && a.deps.Memory != nil && (a.bot.memCompanion != bz.Spec.Slug || a.bot.memScopeLoaded != a.bot.memScopeAll || a.bot.memDirty) {
		a.loadMemoryOverview(bz.Spec.Slug)
	}

	heroAvatar := bz.Spec.Avatar
	heroName := bz.DisplayName
	if a.bot.identityEditOpen {
		heroAvatar = a.bot.personaAvatar
		if trimmed := strings.TrimSpace(a.bot.personaName); trimmed != "" {
			heroName = trimmed
		}
	}

	var editBtn ui.Element
	cds.SurfaceCard(c, pal, cds.RadiusCard).
		FillWidth().
		Padding(cds.Space3).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(cds.Space3).Children(func() {
				editBtn = ui.ButtonBase(c).Size(72, 72).Shrink(0).Center().
					Checked(a.bot.identityEditOpen).Label("编辑伙伴身份").Tooltip("配置伙伴信息与形象")
				editBtn.Children(func() {
					companionAvatarAnimated(c, pal, heroAvatar, a.deriveCompanionMascotState(bz.Spec.Slug), bz.Spec.Slug, heroName, 72, 64, editBtn.Hovered())
					badge := ui.Box(c).Absolute().Right(0).Bottom(0).Size(24, 24).Radius(12).Center()
					bg := pal.Surface2
					border := pal.BorderStrong
					fg := pal.TextSecondary
					if a.bot.identityEditOpen {
						bg = pal.BrandSubtle
						border = pal.Brand
						fg = pal.Brand
					} else if editBtn.Hovered() {
						bg = pal.SurfaceHover
						fg = pal.TextPrimary
					}
					badge.Background(bg).Border(1, border).Shadow(0, 2, 6, 0, pal.ShadowSM).Children(func() {
						cds.IconView(c, "edit", cds.IconSizeXS, fg)
					})
				})
				if editBtn.Clicked() {
					if !a.bot.identityEditOpen {
						a.syncPersonaDraftFromActiveCompanion()
					}
					a.bot.identityEditOpen = !a.bot.identityEditOpen
				}

				ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
					ui.Text(c, heroName).
						FontSize(cds.TextBody).
						FontWeight(cds.UIWeight(cds.WeightSemibold)).
						TextColor(pal.TextPrimary).
						SingleLine()
					ui.Text(c, bz.Spec.Slug).
						Font(cds.FontMono).
						FontSize(cds.TextMicro).
						TextColor(pal.TextMuted).
						SingleLine()
					thread := a.activeThread()
					running := thread != nil && thread.running
					a.renderDrawerModelChip(c, pal, bz, thread, running, drawerPanel)
				})
			})
		})

	if a.bot.identityEditOpen {
		a.renderEditCompanionModal(c, pal, bz)
	}

	sessionsActive := a.bot.drawer == botDrawerSessions
	soulMemActive := a.bot.drawer == botDrawerSoulMemory
	pluginsActive := a.bot.drawer == botDrawerPlugins
	permActive := a.bot.drawer == botDrawerPermissions

	cds.SegmentedTrack(c, pal, func() {
		renderDrawerSegmentTab(c, pal, "人设记忆", soulMemActive, func() {
			if a.bot.personaCompanion != bz.Spec.Slug {
				a.syncPersonaDraftFromActiveCompanion()
			}
			a.bot.drawer = botDrawerSoulMemory
			a.bot.lastInspectorTab = botDrawerSoulMemory
			a.loadMemoryOverview(bz.Spec.Slug)
		})
		renderDrawerSegmentTab(c, pal, "技能", pluginsActive, func() {
			a.bot.drawer = botDrawerPlugins
			a.bot.lastInspectorTab = botDrawerPlugins
			a.bot.drawerPluginsDirty = true
		})
		renderDrawerSegmentTab(c, pal, "权限", permActive, func() {
			a.syncSettingsDraftFromActiveCompanion()
			a.bot.drawer = botDrawerPermissions
			a.bot.lastInspectorTab = botDrawerPermissions
		})
		renderDrawerSegmentTab(c, pal, "上下文", sessionsActive, func() {
			a.bot.drawer = botDrawerSessions
			a.bot.lastInspectorTab = botDrawerSessions
			a.reloadChatsForCompanion(bz.Spec.Slug)
		})
	}).FillWidth()

	c.Key(a.bot.drawer)
	bodyCol := ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
		switch {
		case sessionsActive:
			if a.deps.Tangma != nil && a.bot.activeTabID != "" {
				cds.SurfaceCard(c, pal, cds.RadiusPanel).FillWidth().Padding(cds.Space3).Gap(cds.Space2).Children(func() {
					a.renderContextDrawerBody(c, pal, bz)
				})
			} else {
				ui.Text(c, "暂无活动会话上下文").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
			}
		case pluginsActive:
			a.renderPluginsDrawerBody(c, pal, bz)
		case permActive:
			a.renderPermissionDrawerBody(c, pal)
		default:
			a.renderSoulAndMemoryDrawerBody(c, pal, bz)
		}
	})
	cds.ApplyEnter(c, bodyCol, cds.MotionView)
}

func (a *App) renderSoulAndMemoryDrawerBody(c *ui.Context, pal cds.Palette, _ botCompanionEntry) {
	if a.bot.personaErr != "" && !a.bot.identityEditOpen {
		cds.BoundedStatusBanner(c, pal, a.bot.personaErr, cds.ToneDanger, 100)
	}
	a.renderMemoryDrawerBody(c, pal)
}

func renderDrawerSegmentTab(c *ui.Context, pal cds.Palette, label string, active bool, onClick func()) {
	btn := cds.SegmentedOption(c, pal, label, active, false).Grow(1).MinWidth(0).Padding(0, 4)
	if btn.Clicked() && !active && onClick != nil {
		onClick()
	}
}

func (a *App) renderEditCompanionModal(c *ui.Context, pal cds.Palette, bz botCompanionEntry) {
	_, winH := c.Size()
	cds.ModalShellSized(c, pal, &a.bot.identityEditOpen, "编辑伙伴", companionEditModalWidth, 0, func() {
		bannerBudget := float32(0)
		if a.bot.personaErr != "" {
			bannerBudget = 104
		}
		maxBody := float32(540)
		if winH > 0 {
			maxBody = max(160, winH-2*cds.Space6-128-bannerBudget)
		}
		var nameIn ui.Element
		ui.Scroll(c).FillWidth().MaxHeight(maxBody).Shrink(1).MinHeight(0).MinWidth(0).Gap(cds.Space3).Children(func() {
			renderCompanionIdentityHeroAndPicker(
				c, pal, &a.bot.personaAvatar,
				a.deriveCompanionMascotState(bz.Spec.Slug),
				bz.Spec.Slug, a.bot.personaName,
			)
			nameIn = a.renderModalInputField(c, pal, "伙伴名称", &a.bot.personaName, "输入显示名称", false)
		})

		if a.bot.personaErr != "" {
			c.Key("identity-err")
			cds.BoundedStatusBanner(c, pal, a.bot.personaErr, cds.ToneDanger, 90)
		}

		if !nameIn.Composing() {
			a.applyImmediateCompanionIdentity(bz)
		}

		ui.Row(c).FillWidth().Shrink(0).Justify(ui.End).Gap(cds.Space2).Margin(cds.Space2, 0, 0, 0).Children(func() {
			if cds.ButtonSized(c, pal, "完成", cds.ButtonPrimary, cds.ButtonMD).Clicked() || nameIn.Submitted() {
				a.bot.identityEditOpen = false
			}
		})
	})
}

func (a *App) applyImmediateCompanionIdentity(bz botCompanionEntry) {
	if a.bot.deletingCompanions[bz.Spec.Slug] || bz.PersonaPath == "" {
		return
	}
	curName := strings.TrimSpace(bz.Spec.Name)
	if curName == "" {
		curName = strings.TrimSpace(bz.DisplayName)
	}
	wantName := strings.TrimSpace(a.bot.personaName)
	avatarChanged := a.bot.personaAvatar != bz.Spec.Avatar
	nameChanged := wantName != curName

	if !avatarChanged && !nameChanged {
		if wantName != "" && a.bot.personaErr != "" {
			a.bot.personaErr = ""
		}
		return
	}

	saveName := curName
	if nameChanged {
		if wantName == "" {
			a.bot.personaErr = "伙伴名称不能为空"
			if !avatarChanged {
				return
			}
		} else {
			duplicate := false
			for i := range a.bot.companions {
				if a.bot.companions[i].Spec.Slug != bz.Spec.Slug && a.bot.companions[i].DisplayName == wantName {
					duplicate = true
					break
				}
			}
			if duplicate {
				a.bot.personaErr = "已存在同名的伙伴，请换一个名称"
				if !avatarChanged {
					return
				}
			} else {
				saveName = wantName
				a.bot.personaErr = ""
			}
		}
	} else {
		a.bot.personaErr = ""
	}

	prevSpec := bz.Spec
	updated := bz.Spec
	updated.Name = saveName
	updated.Avatar = a.bot.personaAvatar
	content, err := tangma.FormatCompanionPersona(updated)
	if err != nil {
		a.bot.personaErr = "人设格式校验失败：" + err.Error()
		return
	}
	if !a.hasLiveWindow() {
		if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
			a.bot.personaErr = "保存身份失败：" + err.Error()
			return
		}
		a.updateCompanionEntry(updated)
		return
	}
	a.updateCompanionEntry(updated)
	a.bot.personaSaveGen++
	gen := a.bot.personaSaveGen
	slug := bz.Spec.Slug
	personaPath := bz.PersonaPath
	a.bot.pendingCompanions[slug]++
	go func() {
		writeErr := writeFileAtomic0600(personaPath, []byte(content))
		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			if writeErr == nil || a.bot.deletingCompanions[slug] {
				return
			}
			if a.bot.personaSaveGen == gen {
				a.updateCompanionEntry(prevSpec)
				if a.bot.activeCompanion == slug {
					a.bot.personaErr = "保存身份失败：" + writeErr.Error()
					return
				}
			}
			a.Notify("保存身份失败：" + writeErr.Error())
		})
	}()
}

func (a *App) renderSoulWorkspaceCard(c *ui.Context, pal cds.Palette, bz botCompanionEntry) {
	ui.Column(c).
		FillWidth().
		Gap(cds.Space2).
		Children(func() {
			ui.Column(c).
				FillWidth().
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusBtn).
				Background(pal.Surface0).
				Border(1, pal.Border).
				Children(func() {
					ui.TextAreaBase(c, &a.bot.personaText).
						Label("伙伴人设正文").
						Placeholder("编写角色设定、语气与工作准则...").
						PlaceholderColor(pal.TextMuted).
						FillWidth().
						Lines(6, 12).
						FontSize(cds.TextCaption).
						TextColor(pal.TextPrimary).
						FocusRing(false)
				})
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				if a.miniIconAction(c, pal, "undo", "还原修改", false).Clicked() {
					a.syncPersonaDraftFromActiveCompanion()
				}
				saveLabel := "保存人设"
				if a.bot.personaSaving {
					saveLabel = "保存中…"
				}
				if cds.IconAction(c, pal, "save", saveLabel, cds.ButtonPrimary, cds.ButtonSM).Disabled(a.bot.personaSaving).Clicked() && !a.bot.personaSaving {
					a.savePersonaDrawer(bz)
				}
			})
		})
}

func (a *App) syncPersonaDraftFromActiveCompanion() {
	bz, ok := a.activeCompanionEntry()
	if !ok {
		a.bot.personaCompanion = ""
		a.bot.personaName = ""
		a.bot.personaText = ""
		a.bot.personaErr = ""
		return
	}
	a.bot.personaCompanion = bz.Spec.Slug
	a.bot.personaName = bz.Spec.Name
	if a.bot.personaName == "" {
		a.bot.personaName = bz.DisplayName
	}
	a.bot.personaAvatar = bz.Spec.Avatar
	a.bot.personaText = bz.Spec.Persona
	a.bot.personaErr = ""
}

func (a *App) savePersonaDrawer(bz botCompanionEntry) {
	if a.bot.personaSaving {
		return
	}
	name := strings.TrimSpace(a.bot.personaName)
	if name == "" {
		a.bot.personaErr = "伙伴名称不能为空"
		return
	}
	if a.bot.deletingCompanions[bz.Spec.Slug] {
		a.bot.personaErr = "当前伙伴正在删除中"
		return
	}
	for i := range a.bot.companions {
		if a.bot.companions[i].Spec.Slug != bz.Spec.Slug && a.bot.companions[i].DisplayName == name {
			a.bot.personaErr = "已存在同名的伙伴，请换一个名称"
			return
		}
	}
	if bz.PersonaPath == "" {
		a.bot.personaErr = "未找到 persona.md，无法保存"
		return
	}
	prevSpec := bz.Spec
	updated := bz.Spec
	updated.Name = name
	updated.Avatar = a.bot.personaAvatar
	updated.Persona = a.bot.personaText

	content, err := tangma.FormatCompanionPersona(updated)
	if err != nil {
		a.bot.personaErr = "人设格式校验失败：" + err.Error()
		return
	}
	svc := a.deps.Tangma
	tabID := a.bot.activeTabID
	personaPath := bz.PersonaPath
	personaChanged := updated.Persona != bz.Spec.Persona
	slug := updated.Slug

	if !a.hasLiveWindow() {
		if err := writeFileAtomic0600(personaPath, []byte(content)); err != nil {
			a.bot.personaErr = "保存人设失败：" + err.Error()
			return
		}
		a.bot.personaErr = ""
		if personaChanged {
			a.invalidateBotSessions(slug)
		}
		if svc != nil && tabID != "" {
			_ = svc.RefreshSessionMemory(tabID)
		}
		a.updateCompanionEntry(updated)
		a.syncPersonaDraftFromActiveCompanion()
		a.Notify("已保存人设「" + name + "」")
		return
	}

	a.bot.personaSaving = true
	a.bot.personaErr = ""
	a.bot.personaSaveGen++
	gen := a.bot.personaSaveGen
	a.bot.pendingCompanions[slug]++
	a.updateCompanionEntry(updated)
	go func() {
		writeErr := writeFileAtomic0600(personaPath, []byte(content))
		if writeErr == nil && svc != nil && tabID != "" {
			_ = svc.RefreshSessionMemory(tabID)
		}
		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			if a.bot.personaSaveGen == gen {
				a.bot.personaSaving = false
			}
			if a.bot.deletingCompanions[slug] {
				return
			}
			if writeErr != nil {
				if a.bot.personaSaveGen == gen {
					a.updateCompanionEntry(prevSpec)
					if a.bot.activeCompanion == slug {
						a.bot.personaErr = "保存人设失败：" + writeErr.Error()
						return
					}
				}
				a.Notify("保存人设失败：" + writeErr.Error())
				return
			}
			if personaChanged {
				a.invalidateBotSessions(slug)
			}
			if a.bot.activeCompanion == slug && a.bot.personaSaveGen == gen {
				a.bot.personaErr = ""
				a.syncPersonaDraftFromActiveCompanion()
			}
			a.Notify("已保存人设「" + name + "」")
		})
	}()
}

func (a *App) syncSettingsDraftFromActiveCompanion() {
	bz, ok := a.activeCompanionEntry()
	if !ok {
		a.bot.permCompanion = ""
		a.bot.permNewRoot = ""
		a.bot.permErr = ""
		return
	}
	a.bot.permCompanion = bz.Spec.Slug
	a.bot.permNewRoot = ""
	a.bot.permErr = ""
}
