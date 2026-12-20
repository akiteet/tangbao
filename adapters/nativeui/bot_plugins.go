package nativeui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/resources"
	"tangbao/internal/tangma"
)

func (a *App) ensureBotSkills(slug string) []resources.CodeSkill {
	if a.deps.Skills == nil {
		return nil
	}
	if !a.bot.skillsDirty && a.bot.skillsCompanion == slug {
		return a.bot.cachedSkills
	}
	if !a.bot.skillsLoading || a.bot.skillsLoadingSlug != slug {
		a.bot.skillsLoading = true
		a.bot.skillsLoadingSlug = slug
		a.bot.skillsGen++
		gen := a.bot.skillsGen
		svc := a.deps.Skills
		go func() {
			set, err := svc.CodeResourcesForCompanion("", slug)
			a.postBotUI(func() {
				if a.bot.skillsGen != gen {
					return
				}
				a.bot.skillsLoading = false
				if err != nil {
					return
				}
				a.bot.skillsCompanion = slug
				a.bot.skillsDirty = false
				a.bot.cachedSkills = set.Skills
			})
		}()
	}
	if a.bot.skillsCompanion == slug {
		return a.bot.cachedSkills
	}
	return nil
}

// loadBotSkillsSync resolves skills for explicit non-render operations (message send
// or direct unit calls) when the async cache has not yet populated for slug.
func (a *App) loadBotSkillsSync(slug string) []resources.CodeSkill {
	if a.deps.Skills == nil {
		return nil
	}
	if !a.bot.skillsDirty && a.bot.skillsCompanion == slug {
		return a.bot.cachedSkills
	}
	set, err := a.deps.Skills.CodeResourcesForCompanion("", slug)
	if err != nil {
		if a.bot.skillsCompanion == slug {
			return a.bot.cachedSkills
		}
		return nil
	}
	a.bot.skillsCompanion = slug
	a.bot.skillsDirty = false
	a.bot.skillsLoading = false
	a.bot.skillsLoadingSlug = ""
	a.bot.cachedSkills = set.Skills
	return set.Skills
}

func (a *App) ensureDrawerPluginSnapshot(slug string) {
	if a.deps.Skills == nil {
		a.bot.drawerPluginsCompanion = slug
		a.bot.drawerPluginsDirty = false
		a.bot.drawerSkills = nil
		return
	}
	if a.bot.drawerPluginsDirty {
		a.bot.drawerPluginsDirty = false
		if a.bot.skillsCompanion != slug || !a.bot.skillsLoading || a.bot.skillsLoadingSlug != slug {
			a.bot.skillsDirty = true
		}
	}
	skills := a.ensureBotSkills(slug)
	a.bot.drawerPluginsCompanion = slug
	a.bot.drawerSkills = skills
}

func filterEnabledSkills(all []resources.CodeSkill, disabled []string) []resources.CodeSkill {
	if len(all) == 0 {
		return nil
	}
	blocked := make(map[string]bool, len(disabled))
	for _, name := range disabled {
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

func (a *App) enabledSkillsForCompanion(bz botCompanionEntry) []resources.CodeSkill {
	return filterEnabledSkills(a.ensureBotSkills(bz.Spec.Slug), bz.Spec.DisabledSkills)
}

func (a *App) enabledSkillsForSend(bz botCompanionEntry) []resources.CodeSkill {
	return filterEnabledSkills(a.loadBotSkillsSync(bz.Spec.Slug), bz.Spec.DisabledSkills)
}

// findSlashQueryAtCaret detects a `/` command trigger ending at caret.
// It triggers both at the very beginning of the input (index 0) and whenever
// the rune immediately preceding `/` is whitespace/newline or an inline object (U+FFFC).
func findSlashQueryAtCaret(draft string, caret int) (slashStart, caretEnd int, query string, ok bool) {
	runes := []rune(draft)
	if caret < 0 || caret > len(runes) {
		return 0, 0, "", false
	}
	for i := caret - 1; i >= 0; i-- {
		r := runes[i]
		if r == '/' {
			if i == 0 || unicode.IsSpace(runes[i-1]) || runes[i-1] == botInlineObjectRune {
				return i, caret, string(runes[i+1 : caret]), true
			}
			return 0, 0, "", false
		}
		if unicode.IsSpace(r) || r == botInlineObjectRune {
			return 0, 0, "", false
		}
	}
	return 0, 0, "", false
}

func slashDismissKey(draft string, slashStart, slashEnd int) string {
	return strconv.Itoa(slashStart) + ":" + strconv.Itoa(slashEnd) + ":" + draft
}

func (a *App) filterSlashSkills(bz botCompanionEntry, query string) []resources.CodeSkill {
	enabled := a.enabledSkillsForCompanion(bz)
	if len(enabled) == 0 {
		return nil
	}
	q := strings.ToLower(query)
	var matches []resources.CodeSkill
	for _, sk := range enabled {
		if q == "" ||
			strings.Contains(strings.ToLower(sk.Name), q) ||
			strings.Contains(strings.ToLower(sk.Description), q) {
			matches = append(matches, sk)
		}
	}
	return matches
}

func (a *App) matchingSlashSkills(bz botCompanionEntry, draft string, caret int) (matches []resources.CodeSkill, slashStart, slashEnd int, ok bool) {
	// Kick off async skill loading even when no `/` is typed yet so the palette
	// opens instantaneously once the user types `/` after switching companions.
	enabled := a.enabledSkillsForCompanion(bz)
	slashStart, slashEnd, query, ok := findSlashQueryAtCaret(draft, caret)
	if !ok || len(enabled) == 0 {
		return nil, 0, 0, ok
	}
	q := strings.ToLower(query)
	for _, sk := range enabled {
		if q == "" ||
			strings.Contains(strings.ToLower(sk.Name), q) ||
			strings.Contains(strings.ToLower(sk.Description), q) {
			matches = append(matches, sk)
		}
	}
	return matches, slashStart, slashEnd, true
}

func formatLoadSkillsInstruction(skills []botInlineToken, prompt string) string {
	if len(skills) == 0 {
		return ""
	}
	dedup := make([]botInlineToken, 0, len(skills))
	seen := make(map[string]bool, len(skills))
	for _, sk := range skills {
		key := strings.ToLower(strings.TrimSpace(sk.Name))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		dedup = append(dedup, sk)
	}
	if len(dedup) == 0 {
		return ""
	}
	prompt = strings.TrimSpace(prompt)
	if len(dedup) == 1 {
		sk := dedup[0]
		if prompt == "" {
			return fmt.Sprintf("请先调用 `load_skill` 加载技能「%s」（路径：%s），然后向我确认该技能的操作步骤或开始执行。", sk.Name, sk.Path)
		}
		return fmt.Sprintf("请先调用 `load_skill` 加载技能「%s」（路径：%s），并严格按照该技能说明处理以下请求：\n\n%s", sk.Name, sk.Path, prompt)
	}
	var b strings.Builder
	b.WriteString("请按以下顺序依次调用 `load_skill` 加载所选技能：\n")
	for i, sk := range dedup {
		fmt.Fprintf(&b, "%d. 技能「%s」（路径：%s）\n", i+1, sk.Name, sk.Path)
	}
	if prompt == "" {
		b.WriteString("然后向我确认这些技能的操作步骤或开始执行。")
	} else {
		b.WriteString("并严格按照这些技能说明处理以下请求：\n\n")
		b.WriteString(prompt)
	}
	return b.String()
}

func (a *App) splitSlashSkillForSend(bz botCompanionEntry, text string) (displayText, modelInstruction string, matched bool) {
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
	for _, sk := range a.enabledSkillsForSend(bz) {
		if strings.EqualFold(sk.Name, skillToken) {
			inst := formatLoadSkillsInstruction([]botInlineToken{{Kind: botInlineSkill, Name: sk.Name, Path: sk.Path}}, remainder)
			if remainder == "" {
				return "/" + sk.Name, inst, true
			}
			return "/" + sk.Name + " " + remainder, inst, true
		}
	}
	return text, "", false
}

func (a *App) renderBotSkillPicker(c *ui.Context, pal cds.Palette, thread *botThread, anchor, card ui.Element, matches []resources.CodeSkill, slashStart, slashEnd int, dismissKey string) {
	if len(matches) == 0 {
		return
	}
	if a.bot.skillPickerIdx < 0 || a.bot.skillPickerIdx >= len(matches) {
		a.bot.skillPickerIdx = 0
	}
	width := card.Bounds().W
	if width <= 0 {
		width = max(anchor.Bounds().W, 340)
	}
	if width > 520 {
		width = 520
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
			Transition(cds.EnterPop(c)).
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
						Padding(6, 10).
						Radius(cds.RadiusBtnSM).
						AlignItems(ui.Center).
						Justify(ui.Start).
						Gap(cds.Space3).
						KeepFocus().
						Label("技能 " + sk.Name)
					cds.InteractiveCursor(row)
					bg := ui.Transparent
					switch {
					case row.Pressed():
						bg = pal.SurfacePressed
					case active:
						bg = pal.BrandSubtle
					case row.Hovered():
						bg = pal.SurfaceHover
					}
					row.Background(bg).Transition(cds.ColorTransition(c)).Children(func() {
						nameCol := pal.TextPrimary
						if active {
							nameCol = pal.Brand
						}
						ui.Text(c, sk.Name).
							Font(cds.FontSans).
							FontSize(cds.TextCaption).
							FontWeight(cds.UIWeight(cds.WeightSemibold)).
							TextColor(nameCol).
							SingleLine().
							Shrink(0)
						if desc := strings.TrimSpace(sk.Description); desc != "" {
							ui.Text(c, desc).
								Font(cds.FontSans).
								FontSize(cds.TextMicro).
								TextColor(pal.TextMuted).
								SingleLine().
								Ellipsis("…").
								Grow(1).
								MinWidth(0)
						}
					})
					if row.Clicked() {
						newCaret := thread.insertInlineToken(slashStart, slashEnd, botInlineToken{
							Kind: botInlineSkill,
							Name: sk.Name,
							Path: sk.Path,
						})
						thread.pendingCaret = newCaret
						thread.hasPendingCaret = true
						a.bot.skillPickerDismissedFor = ""
					}
				}
			})
	})
	if !open {
		a.bot.skillPickerDismissedFor = dismissKey
	}
}

func (a *App) refreshCompanionSkillsInSessions(slug string) {
	svc := a.deps.Tangma
	if svc == nil || strings.TrimSpace(slug) == "" {
		return
	}
	prefix := "companion:" + slug + ":"
	for _, tabID := range svc.Tabs() {
		if strings.HasPrefix(tabID, prefix) {
			_ = svc.RefreshSessionSkills(tabID)
		}
	}
}

func (a *App) refreshAllCompanionSkillsInSessions() {
	svc := a.deps.Tangma
	if svc == nil {
		return
	}
	for _, tabID := range svc.Tabs() {
		if strings.HasPrefix(tabID, "companion:") {
			_ = svc.RefreshSessionSkills(tabID)
		}
	}
}

func (a *App) toggleCompanionDisabledBinding(
	bz botCompanionEntry,
	current []string,
	item string,
	disable bool,
	apply func(*tangma.CompanionSpec, []string),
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
	content, err := tangma.FormatCompanionPersona(updated)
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
	a.updateCompanionEntry(updated)
	a.invalidateSkillCaches()
	if isSkill {
		a.refreshCompanionSkillsInSessions(bz.Spec.Slug)
		a.Notify("已更新技能绑定")
	}
}

func (a *App) renderPluginsDrawerBody(c *ui.Context, pal cds.Palette, bz botCompanionEntry) {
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

	a.renderCompanionSkillBindings(c, pal, bz)

	if cds.LabeledIconButton(c, pal, "settings", "在设置中管理技能", cds.ButtonSecondary, cds.ButtonSM).FillWidth().Clicked() {
		a.settings.category = settingsCatPlugins
		a.SetSettingsOpen(true)
	}
}

func (a *App) renderCompanionSkillBindings(c *ui.Context, pal cds.Palette, bz botCompanionEntry) {
	q := strings.ToLower(strings.TrimSpace(a.bot.drawerPluginSearch))
	if len(a.bot.drawerSkills) == 0 {
		cds.SettingsTableCard(c, pal, func() {
			ui.Box(c).FillWidth().Padding(cds.Space3, 0).Children(func() {
				msg := "尚未安装任何技能"
				if a.bot.skillsLoading {
					msg = "正在加载技能…"
				}
				ui.Text(c, msg).FontSize(cds.TextCaption).FontWeight(cds.UIWeight(cds.WeightMedium)).TextColor(pal.TextMuted)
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
		ui.Scroll(c).FillWidth().MaxHeight(380).Dividers(1, pal.Border).Children(func() {
			for _, sk := range filtered {
				skill := sk
				c.Key("bz-skill:" + bz.Spec.Slug + ":" + skill.Name)
				enabled := !slices.Contains(bz.Spec.DisabledSkills, skill.Name)
				desc := strings.TrimSpace(skill.Description)
				row := ui.Column(c).FillWidth().Padding(7, 6).Radius(cds.RadiusBtnSM).Gap(2)
				if desc != "" {
					row.Tooltip(desc)
				}
				hovered := row.Hovered()
				if hovered {
					row.Background(pal.SurfaceHover.Alpha(0.55))
				}
				row.Transition(cds.ColorTransition(c)).Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
						nameCol := pal.TextMuted
						if enabled {
							nameCol = pal.TextPrimary
						}
						ui.Text(c, skill.Name).
							Font(cds.FontSans).
							FontSize(cds.TextCaption).
							FontWeight(cds.UIWeight(cds.WeightSemibold)).
							TextColor(nameCol).
							SingleLine().
							Grow(1).
							MinWidth(0)
						ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(4).Children(func() {
							if enabled {
								insertWrap := ui.Box(c).Shrink(0)
								if !hovered {
									insertWrap.Opacity(0)
								}
								insertWrap.Children(func() {
									if a.sidebarMicroAction(c, pal, "send", "插入 "+skill.Name, false).Clicked() {
										if th := a.activeThread(); th != nil {
											at := th.inlineLastCaret
											if n := utf8.RuneCountInString(th.draft); at < 0 || at > n {
												at = n
											}
											newCaret := th.insertInlineToken(at, at, botInlineToken{
												Kind: botInlineSkill,
												Name: skill.Name,
												Path: skill.Path,
											})
											th.pendingCaret = newCaret
											th.hasPendingCaret = true
											a.botComposerHandle.Focus()
										}
									}
								})
							}
							if ui.Switch(c, &enabled).Label("伙伴技能 " + skill.Name).Changed() {
								a.toggleCompanionDisabledBinding(bz, bz.Spec.DisabledSkills, skill.Name, !enabled, func(spec *tangma.CompanionSpec, vals []string) {
									spec.DisabledSkills = vals
								}, "技能", true)
							}
						})
					})
					if desc != "" {
						descCol := pal.TextMuted
						if enabled {
							descCol = pal.TextSecondary
						}
						ui.Text(c, desc).
							Font(cds.FontSans).
							FontSize(cds.TextMicro).
							TextColor(descCol).
							SingleLine().
							Ellipsis("…")
					}
				})
			}
		})
	})
}
