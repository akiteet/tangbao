package nativeui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/resources"
	"tangbao/internal/tangma"
)

func (a *App) ensureBotSkills(slug string) []resources.CodeSkill {
	if a.deps.Skills == nil {
		return nil
	}
	if !a.bot.skillsDirty && a.bot.skillsBaozi == slug {
		return a.bot.cachedSkills
	}
	set, err := a.deps.Skills.CodeResourcesForBaozi("", slug)
	if err != nil {
		return a.bot.cachedSkills
	}
	a.bot.skillsBaozi = slug
	a.bot.skillsDirty = false
	a.bot.cachedSkills = set.Skills
	return set.Skills
}

func (a *App) ensureDrawerPluginSnapshot(slug string) {
	if !a.bot.drawerPluginsDirty && a.bot.drawerPluginsBaozi == slug {
		return
	}
	a.bot.drawerPluginsBaozi = slug
	a.bot.drawerPluginsDirty = false
	if a.deps.Skills != nil {
		if set, err := a.deps.Skills.CodeResourcesForBaozi("", slug); err == nil {
			a.bot.drawerSkills = set.Skills
		}
	} else {
		a.bot.drawerSkills = nil
	}
}

func (a *App) enabledSkillsForBaozi(bz botBaoziEntry) []resources.CodeSkill {
	all := a.ensureBotSkills(bz.Spec.Slug)
	if len(all) == 0 {
		return nil
	}
	blocked := make(map[string]bool, len(bz.Spec.DisabledSkills))
	for _, name := range bz.Spec.DisabledSkills {
		blocked[name] = true
	}
	out := make([]resources.CodeSkill, 0, len(all))
	for _, sk := range all {
		if blocked[sk.Name] {
			continue
		}
		out = append(out, sk)
	}
	return out
}

func (a *App) matchingSlashSkills(bz botBaoziEntry, draft string) (matches []resources.CodeSkill, isSlashPrefix bool) {
	enabled := a.enabledSkillsForBaozi(bz)
	if len(enabled) == 0 {
		return nil, false
	}
	if strings.HasPrefix(draft, "/") && !strings.ContainsAny(draft, " \t\r\n") {
		query := strings.ToLower(strings.TrimPrefix(draft, "/"))
		for _, sk := range enabled {
			if query == "" ||
				strings.Contains(strings.ToLower(sk.Name), query) ||
				strings.Contains(strings.ToLower(sk.Description), query) {
				matches = append(matches, sk)
			}
		}
		return matches, true
	}
	return nil, false
}

func (a *App) splitSlashSkillForSend(bz botBaoziEntry, text string) (displayText, modelInstruction string, matched bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return text, "", false
	}
	restToken := trimmed[1:]
	skillToken := restToken
	remainder := ""
	if idx := strings.IndexAny(restToken, " \t\r\n"); idx >= 0 {
		skillToken = restToken[:idx]
		remainder = strings.TrimSpace(restToken[idx+1:])
	}
	if skillToken == "" {
		return text, "", false
	}
	for _, sk := range a.enabledSkillsForBaozi(bz) {
		if strings.EqualFold(sk.Name, skillToken) {
			if remainder == "" {
				return "/" + sk.Name, fmt.Sprintf("请先调用 `load_skill` 加载技能「%s」（路径：%s），然后向我确认该技能的操作步骤或开始执行。", sk.Name, sk.Path), true
			}
			return "/" + sk.Name + " " + remainder, fmt.Sprintf("请先调用 `load_skill` 加载技能「%s」（路径：%s），并严格按照该技能说明处理以下请求：\n\n%s", sk.Name, sk.Path, remainder), true
		}
	}
	return text, "", false
}

func (a *App) renderBotSkillPicker(c *ui.Context, pal cds.Palette, thread *botThread, anchor, card ui.Element, matches []resources.CodeSkill) {
	if len(matches) == 0 {
		return
	}
	if a.bot.skillPickerIdx < 0 || a.bot.skillPickerIdx >= len(matches) {
		a.bot.skillPickerIdx = 0
	}
	width := card.Bounds().W
	if width <= 0 {
		width = max(anchor.Bounds().W, 320)
	}
	open := true
	ui.PopoverBase(c, anchor, &open, func(panel ui.Element) {
		panel.AttachTo(anchor, ui.AnchorTopStart, ui.AnchorBottomStart).
			Margin(6, 0).
			Width(width).
			Padding(cds.Space1).
			Radius(cds.RadiusCard).
			Background(pal.Surface3).
			Border(1, pal.BorderStrong).
			Shadow(0, 8, 24, 0, pal.ShadowLG).
			Clip().
			Label("技能快捷列表")
		ui.Scroll(c).
			FillWidth().
			MaxHeight(212).
			Gap(2).
			Children(func() {
				maxItems := min(len(matches), 8)
				for i := 0; i < maxItems; i++ {
					sk := matches[i]
					active := i == a.bot.skillPickerIdx
					c.Key("slash-skill:" + sk.Name)
					row := ui.ButtonBase(c).
						FillWidth().
						Padding(6, cds.Space2).
						Radius(cds.RadiusBtnSM).
						AlignItems(ui.Center).
						Gap(cds.Space2).
						KeepFocus().
						Label("技能 " + sk.Name)
					bg := ui.Transparent
					if active {
						bg = pal.BrandSubtle
					} else if row.Hovered() {
						bg = pal.SurfaceHover
					}
					row.Background(bg).Children(func() {
						ui.Text(c, "/"+sk.Name).
							Font(cds.FontMono).
							FontSize(cds.TextCaption).
							FontWeight(600).
							TextColor(pal.Brand).
							SingleLine().
							Shrink(0)
						ui.Text(c, sk.Description).
							FontSize(cds.TextMicro).
							TextColor(pal.TextSecondary).
							Grow(1).
							MinWidth(0).
							SingleLine()
					})
					if row.Clicked() {
						thread.draft = "/" + sk.Name + " "
						a.bot.skillPickerDismissedFor = ""
						a.quoteFocus = &thread.draft
					}
				}
			})
	})
	if !open {
		a.bot.skillPickerDismissedFor = thread.draft
	}
}

func (a *App) refreshBaoziSkillsInSessions(slug string) {
	svc := a.deps.Tangma
	if svc == nil || strings.TrimSpace(slug) == "" {
		return
	}
	prefix := "baozi:" + slug + ":"
	for _, tabID := range svc.Tabs() {
		if strings.HasPrefix(tabID, prefix) {
			_ = svc.RefreshSessionSkills(tabID)
		}
	}
}

func (a *App) refreshAllBaoziSkillsInSessions() {
	svc := a.deps.Tangma
	if svc == nil {
		return
	}
	for _, tabID := range svc.Tabs() {
		if strings.HasPrefix(tabID, "baozi:") {
			_ = svc.RefreshSessionSkills(tabID)
		}
	}
}

func (a *App) toggleBaoziDisabledBinding(
	bz botBaoziEntry,
	current []string,
	item string,
	disable bool,
	apply func(*tangma.BaoziSpec, []string),
	label string,
	isSkill bool,
) {
	next := slices.Clone(current)
	next = slices.DeleteFunc(next, func(s string) bool { return s == item })
	if disable {
		next = append(next, item)
		slices.Sort(next)
	}
	updated := bz.Spec
	apply(&updated, next)
	content, err := tangma.FormatBaoziPersona(updated)
	if err != nil {
		a.bot.permErr = "保存" + label + "绑定失败：" + err.Error()
		return
	}
	if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
		a.bot.permErr = "写入 persona.md 失败：" + err.Error()
		return
	}
	a.bot.permErr = ""
	a.bot.invalidateDiffCheck()
	a.updateBaoziEntry(updated)
	a.invalidateSkillCaches()
	if isSkill {
		a.refreshBaoziSkillsInSessions(bz.Spec.Slug)
		a.Notify("已更新技能绑定")
	}
}

func (a *App) renderPluginsDrawerBody(c *ui.Context, pal cds.Palette, bz botBaoziEntry) {
	a.ensureDrawerPluginSnapshot(bz.Spec.Slug)
	if a.bot.permErr != "" {
		cds.BoundedStatusBanner(c, pal, a.bot.permErr, cds.ToneDanger, 90)
	}

	enabledSkills := 0
	for _, sk := range a.bot.drawerSkills {
		if !slices.Contains(bz.Spec.DisabledSkills, sk.Name) {
			enabledSkills++
		}
	}

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, fmt.Sprintf("技能 (%d/%d)", enabledSkills, len(a.bot.drawerSkills))).
				FontSize(cds.TextCaption).
				FontWeight(600).
				TextColor(pal.TextPrimary).
				SingleLine()
		})

		c.Key("drawer-plugins-search")
		ui.TextInput(c, &a.bot.drawerPluginSearch).
			Label("筛选技能").
			Placeholder("搜索名称或描述…").
			FillWidth()
	})

	a.renderBaoziSkillBindings(c, pal, bz)

	if cds.LabeledIconButton(c, pal, "settings", "在设置中管理技能", cds.ButtonSecondary, cds.ButtonSM).FillWidth().Clicked() {
		a.settings.category = settingsCatPlugins
		a.SetSettingsOpen(true)
	}
}

func (a *App) renderBaoziSkillBindings(c *ui.Context, pal cds.Palette, bz botBaoziEntry) {
	q := strings.ToLower(strings.TrimSpace(a.bot.drawerPluginSearch))
	if len(a.bot.drawerSkills) == 0 {
		cds.SettingsTableCard(c, pal, func() {
			ui.Column(c).FillWidth().Padding(cds.Space3, 0).Gap(cds.Space1).Children(func() {
				ui.Text(c, "尚未安装任何技能").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
				ui.Text(c, "点击下方按钮前往设置页创建或导入技能。").
					FontSize(cds.TextMicro).
					LineHeight(1.45).
					TextColor(pal.TextMuted)
			})
		})
		return
	}

	var filtered []resources.CodeSkill
	for _, sk := range a.bot.drawerSkills {
		if q != "" && !strings.Contains(strings.ToLower(sk.Name), q) && !strings.Contains(strings.ToLower(sk.Description), q) {
			continue
		}
		filtered = append(filtered, sk)
	}

	cds.SettingsTableCard(c, pal, func() {
		if len(filtered) == 0 {
			ui.Box(c).FillWidth().Padding(cds.Space3, 0).Children(func() {
				ui.Text(c, "没有匹配的技能").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
			})
			return
		}
		ui.Scroll(c).FillWidth().MaxHeight(360).Dividers(1, pal.Border).Children(func() {
			for _, sk := range filtered {
				skill := sk
				c.Key("bz-skill:" + bz.Spec.Slug + ":" + skill.Name)
				enabled := !slices.Contains(bz.Spec.DisabledSkills, skill.Name)
				ui.Column(c).FillWidth().Padding(10, 0).Gap(cds.Space1).Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
						ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Text(c, "/"+skill.Name).
								Font(cds.FontMono).
								FontSize(cds.TextCaption).
								FontWeight(600).
								TextColor(pal.TextPrimary).
								SingleLine()
						})
						if ui.Switch(c, &enabled).Label("包子技能 " + skill.Name).Changed() {
							a.toggleBaoziDisabledBinding(bz, bz.Spec.DisabledSkills, skill.Name, !enabled, func(spec *tangma.BaoziSpec, vals []string) {
								spec.DisabledSkills = vals
							}, "技能", true)
						}
					})
					if desc := strings.TrimSpace(skill.Description); desc != "" {
						ui.Text(c, desc).FontSize(cds.TextMicro).LineHeight(1.45).TextColor(pal.TextSecondary).MaxLines(2).Ellipsis("…")
					}
					if enabled {
						ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
							if cds.LabeledIconButton(c, pal, "code", "插入 /"+skill.Name, cds.ButtonGhost, cds.ButtonXS).Clicked() {
								if th := a.activeThread(); th != nil {
									th.draft = "/" + skill.Name + " "
									a.quoteFocus = &th.draft
									a.botComposerHandle.Focus()
								}
							}
						})
					}
				})
			}
		})
	})
}
