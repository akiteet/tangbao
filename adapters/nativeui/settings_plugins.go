package nativeui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/resources"
	"tangbao/internal/tangma"
)

func pluginLabeledAction(c *ui.Context, pal cds.Palette, icon, text string, variant cds.ButtonVariant, disabled bool) bool {
	return cds.LabeledIconButton(c, pal, icon, text, variant, cds.ButtonSM).Disabled(disabled).Clicked()
}

type pluginSettingsState struct {
	pluginSkillsLoaded bool
	pluginSkills       []resources.CodeSkill
	pluginSkillsErr    string
	skillSearch          string
	skillFilter          string // ""/"all" | "enabled" | "disabled"
	expandedSkillPath    string
	expandedSkillBody    string
	expandedSkillErr     string
	skillAvatars         map[string]ui.ImageSource
	skillAvatarFailed    map[string]bool
	pluginEquipPopover   string

	// Skill create / edit modal.
	skillModalOpen      bool
	skillModalIsNew     bool
	skillModalScope     string // "global" | "baozi" | "project" (legacy edit support)
	skillModalOwner     string
	skillModalOrigPath  string
	skillModalAllBaozis bool
	skillModalBaozis    map[string]bool
	skillModalName      string
	skillModalDesc      string
	skillModalBody      string
	skillModalErr       string

	// Skill local ZIP / directory import equip modal.
	skillImportModalOpen bool
	skillImportKind      string // "zip" | "dir"
	skillImportPath      string
	skillImportAllBaozis bool
	skillImportBaozis    map[string]bool
	skillImportErr       string

	// Skill URL / Git import modal.
	skillURLModalOpen bool
	skillURLAllBaozis bool
	skillURLBaozis    map[string]bool
	skillURLDraft     string
	skillURLErr       string

	// Skill external update tracking & local-modify overwrite confirmation.
	skillUpdates           map[string]resources.SkillUpdateStatus
	skillUpdatesChecked    bool
	skillUpdateErr         string
	skillConfirmUpdatePath string
	skillConfirmUpdateName string

	// Skill delete confirmation.
	skillConfirmDeletePath string
	skillConfirmDeleteName string
}

func (a *App) collapsePluginModals() {
	s := &a.settings
	s.pluginSkillsLoaded = false
	s.skillUpdatesChecked = false
	s.skillUpdateErr = ""
	s.skillConfirmUpdatePath = ""
	s.skillConfirmUpdateName = ""
	s.pluginEquipPopover = ""
	s.skillModalOpen = false
	s.skillModalErr = ""
	s.skillModalOrigPath = ""
	s.skillImportModalOpen = false
	s.skillImportPath = ""
	s.skillImportErr = ""
	s.skillURLModalOpen = false
	s.skillURLErr = ""
	s.skillConfirmDeletePath = ""
	s.skillConfirmDeleteName = ""
}

func (a *App) refreshPluginSkills() {
	s := &a.settings
	a.ensureBotInit()
	s.pluginSkillsLoaded = true
	s.pluginSkillsErr = ""
	if a.deps.Skills == nil {
		s.pluginSkills = nil
		return
	}
	slugs := make([]string, 0, len(a.bot.baozis))
	for _, bz := range a.bot.baozis {
		slugs = append(slugs, bz.Spec.Slug)
	}
	set, err := a.deps.Skills.CodeResourcesAllBaozis("", slugs)
	if err != nil {
		s.pluginSkillsErr = err.Error()
		return
	}
	s.pluginSkills = set.Skills
	a.invalidateSkillCaches()
	s.pluginSkillsLoaded = true
}

func (a *App) invalidateSkillCaches() {
	a.bot.skillsDirty = true
	a.bot.drawerPluginsDirty = true
	a.settings.pluginSkillsLoaded = false
}

func settingsMoreMenuButton(c *ui.Context, pal cds.Palette, label string, buildMenu func(*ui.Menu)) {
	moreBtn := ui.ButtonBase(c).
		Size(28, 28).
		Radius(cds.RadiusBtnSM).
		Center().
		Label(label).
		Tooltip("更多操作")
	bg := ui.Transparent
	fg := pal.TextSecondary
	if moreBtn.Pressed() {
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
	} else if moreBtn.Hovered() {
		bg = pal.SurfaceHover
		fg = pal.TextPrimary
	}
	cds.InteractiveCursor(moreBtn)
	moreBtn.Background(bg).Transition(cds.ColorTransition(c)).Children(func() {
		ui.Icon(c, moreHorizontalSVG).Size(cds.IconSizeMD, cds.IconSizeMD).TextColor(fg)
	})
	moreBtn.PopoverMenuButton(buildMenu)
}

func settingsImportSkillArchive(a *App, c *ui.Context) {
	s := &a.settings
	pick := a.deps.PickSkillArchive
	skillsSvc := a.deps.Skills
	if pick == nil || skillsSvc == nil {
		return
	}
	a.settingsJob(c, "skill-import", func() func() {
		archivePath, pickErr := pick()
		if pickErr != nil || strings.TrimSpace(archivePath) == "" {
			return func() {
				if pickErr != nil {
					s.pluginSkillsErr = "选择 ZIP 失败：" + pickErr.Error()
				}
			}
		}
		if len(a.bot.baozis) > 1 {
			return func() {
				s.skillImportModalOpen = true
				s.skillImportKind = "zip"
				s.skillImportPath = archivePath
				s.skillImportAllBaozis = true
				s.skillImportBaozis = nil
				s.skillImportErr = ""
			}
		}
		sk, impErr := skillsSvc.ImportSkill("global", "", archivePath)
		return func() {
			if impErr != nil {
				s.pluginSkillsErr = "导入技能失败：" + impErr.Error()
				return
			}
			s.skillUpdatesChecked = false
			a.refreshPluginSkills()
			a.refreshAllBaoziSkillsInSessions()
			a.Notify("已导入技能 " + sk.Name)
		}
	})
}

func settingsImportSkillDir(a *App, c *ui.Context) {
	s := &a.settings
	pickDir := a.deps.PickSkillDir
	skillsSvc := a.deps.Skills
	if pickDir == nil || skillsSvc == nil {
		return
	}
	a.settingsJob(c, "skill-import", func() func() {
		dirPath, pickErr := pickDir()
		if pickErr != nil || strings.TrimSpace(dirPath) == "" {
			return func() {
				if pickErr != nil {
					s.pluginSkillsErr = "选择目录失败：" + pickErr.Error()
				}
			}
		}
		if len(a.bot.baozis) > 1 {
			return func() {
				s.skillImportModalOpen = true
				s.skillImportKind = "dir"
				s.skillImportPath = dirPath
				s.skillImportAllBaozis = true
				s.skillImportBaozis = nil
				s.skillImportErr = ""
			}
		}
		sk, impErr := skillsSvc.ImportSkillDir("global", "", dirPath)
		return func() {
			if impErr != nil {
				s.pluginSkillsErr = "导入技能目录失败：" + impErr.Error()
				return
			}
			s.skillUpdatesChecked = false
			a.refreshPluginSkills()
			a.refreshAllBaoziSkillsInSessions()
			a.Notify("已导入技能 " + sk.Name)
		}
	})
}

func (a *App) initDefaultBaoziSelection(m *map[string]bool) {
	if *m != nil {
		return
	}
	sel := make(map[string]bool, len(a.bot.baozis))
	if a.bot.activeBaozi != "" {
		sel[a.bot.activeBaozi] = true
	} else {
		for _, bz := range a.bot.baozis {
			sel[bz.Spec.Slug] = true
		}
	}
	*m = sel
}

func (a *App) baoziDisplayName(slug string) string {
	for _, bz := range a.bot.baozis {
		if bz.Spec.Slug == slug {
			return bz.DisplayName
		}
	}
	return slug
}

func (a *App) baoziPluginEquipped(bz botBaoziEntry, itemKey string) bool {
	return !slices.Contains(bz.Spec.DisabledSkills, itemKey)
}

func (a *App) baoziSkillEquipped(bz botBaoziEntry, sk resources.CodeSkill) bool {
	if sk.Source == "baozi" && sk.OwnerBaozi != "" && bz.Spec.Slug != sk.OwnerBaozi {
		return false
	}
	return !slices.Contains(bz.Spec.DisabledSkills, sk.Name)
}

func (a *App) equippedBaoziCountForSkill(sk resources.CodeSkill) (equipped, total int) {
	total = len(a.bot.baozis)
	for _, bz := range a.bot.baozis {
		if a.baoziSkillEquipped(bz, sk) {
			equipped++
		}
	}
	return equipped, total
}

func (a *App) promoteLegacyBaoziSkillIfNeeded(sk resources.CodeSkill, selectedSlugs map[string]bool) bool {
	if sk.Source != "baozi" || a.deps.Skills == nil {
		return true
	}
	// If only the original owner is selected (or none), no promotion needed unless expanding.
	needsPromote := false
	for slug, want := range selectedSlugs {
		if want && slug != sk.OwnerBaozi {
			needsPromote = true
			break
		}
	}
	if !needsPromote {
		return true
	}
	if _, err := a.deps.Skills.PromoteBaoziSkillToGlobal(sk.Path); err != nil {
		a.settings.pluginSkillsErr = "切换技能范围失败：" + err.Error()
		return false
	}
	return true
}

func (a *App) applySkillBaoziSelection(sk resources.CodeSkill, selectedSlugs map[string]bool) {
	if !a.promoteLegacyBaoziSkillIfNeeded(sk, selectedSlugs) {
		return
	}
	a.applyPluginBaoziSelection(sk.Name, selectedSlugs)
}

func (a *App) applyPluginBaoziSelection(itemKey string, selectedSlugs map[string]bool) {
	if strings.TrimSpace(itemKey) == "" {
		return
	}
	changed := false
	for _, bz := range a.bot.baozis {
		if bz.PersonaPath == "" {
			continue
		}
		want := selectedSlugs[bz.Spec.Slug]
		was := a.baoziPluginEquipped(bz, itemKey)
		if want == was {
			continue
		}
		updated := bz.Spec
		list := slices.Clone(updated.DisabledSkills)
		list = slices.DeleteFunc(list, func(v string) bool { return v == itemKey })
		if !want {
			list = append(list, itemKey)
			slices.Sort(list)
		}
		updated.DisabledSkills = list
		content, err := tangma.FormatBaoziPersona(updated)
		if err != nil {
			a.settings.pluginSkillsErr = "保存技能装配失败：" + err.Error()
			return
		}
		if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
			a.settings.pluginSkillsErr = "写入 persona.md 失败：" + err.Error()
			return
		}
		a.updateBaoziEntry(updated)
		a.refreshBaoziSkillsInSessions(bz.Spec.Slug)
		changed = true
	}
	if changed {
		a.bot.invalidateDiffCheck()
		a.invalidateSkillCaches()
		a.refreshPluginSkills()
	}
}

func (a *App) renderBaoziSelectionChecklist(c *ui.Context, pal cds.Palette, selected map[string]bool, disabled bool) {
	if len(a.bot.baozis) == 0 {
		ui.Text(c, "暂无可用包子").FontSize(cds.TextMicro).TextColor(pal.TextMuted)
		return
	}
	ui.Scroll(c).
		FillWidth().
		MaxHeight(136).
		Padding(cds.Space1).
		Radius(cds.RadiusPanel).
		Background(pal.Surface0).
		Border(1, pal.Border).
		Gap(2).
		Children(func() {
			for _, bz := range a.bot.baozis {
				entry := bz
				c.Key("sel-bz:" + entry.Spec.Slug)
				checked := selected[entry.Spec.Slug]
				row := ui.ButtonBase(c).
					FillWidth().
					Height(30).
					Padding(0, cds.Space2).
					Radius(cds.RadiusBtnSM).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(cds.Space2).
					Disabled(disabled).
					Label("装配包子 " + entry.DisplayName)
				bg := ui.Transparent
				if checked {
					bg = pal.BrandSubtle
				} else if row.Hovered() && !disabled {
					bg = pal.SurfaceHover
				}
				cds.InteractiveCursor(row)
				row.Background(bg).Children(func() {
					ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
						baoziAvatarSized(c, pal, entry.Spec.Avatar, entry.Spec.Slug, entry.DisplayName, 20)
						ui.Text(c, entry.DisplayName).
							FontSize(cds.TextCaption).
							FontWeight(boolWeight(checked)).
							TextColor(pal.TextPrimary).
							SingleLine()
					})
					if checked {
						cds.IconView(c, "check", cds.IconSizeXS, pal.Brand)
					}
				})
				if !disabled && row.Clicked() {
					selected[entry.Spec.Slug] = !checked
				}
			}
		})
}

func (a *App) isSkillEffectivelyEnabled(sk resources.CodeSkill) bool {
	if len(a.bot.baozis) == 0 {
		return true
	}
	equipped, _ := a.equippedBaoziCountForSkill(sk)
	return equipped > 0
}

func skillSourceBadgeText(sk resources.CodeSkill) string {
	switch sk.SourceType {
	case "git":
		return "Git"
	case "http-zip", "http-md":
		return "HTTP"
	case "local-zip":
		return "ZIP"
	case "local-dir":
		return "本地目录"
	default:
		return ""
	}
}

func (a *App) renderPluginBaoziEquipPicker(c *ui.Context, pal cds.Palette, popoverKey string, itemKey string, skill *resources.CodeSkill) {
	if len(a.bot.baozis) == 0 {
		return
	}
	s := &a.settings
	equipped := 0
	for _, bz := range a.bot.baozis {
		if skill != nil {
			if a.baoziSkillEquipped(bz, *skill) {
				equipped++
			}
		} else if a.baoziPluginEquipped(bz, itemKey) {
			equipped++
		}
	}
	total := len(a.bot.baozis)
	lbl := fmt.Sprintf("装配 %d/%d", equipped, total)
	if equipped == total {
		lbl = "全部包子"
	} else if equipped == 0 {
		lbl = "未装配"
	}
	open := s.pluginEquipPopover == popoverKey
	btn := ui.ButtonBase(c).
		Height(cds.ButtonHeightXS).
		Padding(0, 8).
		Radius(cds.RadiusBtnXS).
		AlignItems(ui.Center).
		Gap(4).
		Shrink(0).
		Checked(open).
		Label("装配 " + itemKey)
	bg := pal.Surface2
	border := pal.Border
	fg := pal.TextSecondary
	switch {
	case open:
		bg, border, fg = cds.ActiveToggleColors(pal)
	case equipped < total:
		bg = pal.BrandSubtle.Alpha(0.65)
		border = pal.Brand.Alpha(0.28)
		fg = pal.Brand
	case btn.Pressed():
		bg = pal.SurfacePressed
		border = pal.BorderStrong
		fg = pal.TextPrimary
	case btn.Hovered():
		bg = pal.SurfaceHover
		border = pal.BorderStrong
		fg = pal.TextPrimary
	}
	cds.InteractiveCursor(btn)
	btn.Background(bg).Border(1, border).Transition(cds.ColorTransition(c)).Children(func() {
		ui.Text(c, lbl).FontSize(cds.TextMicro).FontWeight(500).TextColor(fg).SingleLine()
		cds.IconView(c, "chevron-down", cds.IconSizeXS, fg)
	})
	if btn.Clicked() {
		if open {
			s.pluginEquipPopover = ""
		} else {
			s.pluginEquipPopover = popoverKey
		}
	}
	if s.pluginEquipPopover != popoverKey {
		return
	}
	popOpen := true
	ui.PopoverBase(c, btn, &popOpen, func(panel ui.Element) {
		panel.Width(252).
			Margin(4, 0, 4, 0).
			Padding(cds.Space2).
			Gap(cds.Space1).
			Radius(cds.RadiusCard).
			Background(pal.Surface3).
			Border(1, pal.BorderStrong).
			Shadow(0, 12, 32, 0, pal.ShadowLG).
			Clip().
			Label("选择装配包子")

		ui.Row(c).FillWidth().Padding(2, 4).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "装配包子").FontSize(cds.TextMicro).FontWeight(600).TextColor(pal.TextMuted).SingleLine()
			ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
				if cds.ButtonSized(c, pal, "全选", cds.ButtonGhost, cds.ButtonXS).Clicked() {
					all := make(map[string]bool, len(a.bot.baozis))
					for _, bz := range a.bot.baozis {
						all[bz.Spec.Slug] = true
					}
					if skill != nil {
						a.applySkillBaoziSelection(*skill, all)
					} else {
						a.applyPluginBaoziSelection(itemKey, all)
					}
				}
				if cds.ButtonSized(c, pal, "清空", cds.ButtonGhost, cds.ButtonXS).Clicked() {
					if skill != nil {
						a.applySkillBaoziSelection(*skill, map[string]bool{})
					} else {
						a.applyPluginBaoziSelection(itemKey, map[string]bool{})
					}
				}
			})
		})
		cds.Divider(c, pal)
		ui.Scroll(c).FillWidth().MaxHeight(220).Gap(2).Children(func() {
			for _, bz := range a.bot.baozis {
				entry := bz
				c.Key("equip:" + popoverKey + ":" + entry.Spec.Slug)
				on := a.baoziPluginEquipped(entry, itemKey)
				if skill != nil {
					on = a.baoziSkillEquipped(entry, *skill)
				}
				row := ui.ButtonBase(c).
					FillWidth().
					Height(30).
					Padding(0, 8).
					Radius(cds.RadiusBtnSM).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(cds.Space2).
					Label(entry.DisplayName)
				rbg := ui.Transparent
				if on {
					rbg = pal.BrandSubtle
				} else if row.Hovered() {
					rbg = pal.SurfaceHover
				}
				cds.InteractiveCursor(row)
				row.Background(rbg).Children(func() {
					ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
						baoziAvatarSized(c, pal, entry.Spec.Avatar, entry.Spec.Slug, entry.DisplayName, 20)
						ui.Text(c, entry.DisplayName).
							FontSize(cds.TextCaption).
							FontWeight(boolWeight(on)).
							TextColor(pal.TextPrimary).
							SingleLine()
					})
					if on {
						cds.IconView(c, "check", cds.IconSizeXS, pal.Brand)
					}
				})
				if row.Clicked() {
					next := make(map[string]bool, len(a.bot.baozis))
					for _, item := range a.bot.baozis {
						if item.Spec.Slug == entry.Spec.Slug {
							next[item.Spec.Slug] = !on
						} else if skill != nil {
							next[item.Spec.Slug] = a.baoziSkillEquipped(item, *skill)
						} else {
							next[item.Spec.Slug] = a.baoziPluginEquipped(item, itemKey)
						}
					}
					if skill != nil {
						a.applySkillBaoziSelection(*skill, next)
					} else {
						a.applyPluginBaoziSelection(itemKey, next)
					}
				}
			}
		})
	})
	if !popOpen {
		s.pluginEquipPopover = ""
	}
}

func (a *App) renderSkillLeadingTile(c *ui.Context, pal cds.Palette, owner string, active bool) {
	s := &a.settings
	owner = strings.TrimSpace(owner)
	tileBg := pal.Surface0
	tileFg := pal.TextMuted
	if active {
		tileBg = pal.BrandSubtle
		tileFg = pal.Brand
	}
	if owner != "" {
		if s.skillAvatars != nil {
			if img, ok := s.skillAvatars[owner]; ok && img != nil {
				ui.Box(c).
					Size(32, 32).
					Radius(cds.RadiusBtn).
					Shrink(0).
					Clip().
					Background(pal.Surface1).
					Border(1, pal.Border).
					Children(func() {
						ui.Image(c, img).Size(32, 32).Fit(ui.Cover)
					})
				return
			}
		}
		jobKey := "skill-avatar:" + owner
		if (s.skillAvatarFailed == nil || !s.skillAvatarFailed[owner]) && !s.busy[jobKey] && a.deps.DownloadBytes != nil {
			dl := a.deps.DownloadBytes
			avatarURL := "https://github.com/" + owner + ".png?size=64"
			a.settingsJob(c, jobKey, func() func() {
				data, err := dl(context.Background(), avatarURL)
				var img ui.ImageSource
				if err == nil && len(data) > 0 {
					if bmp, decErr := ui.DecodeBitmap(data); decErr == nil {
						img = bmp
					}
				}
				return func() {
					if img != nil {
						if s.skillAvatars == nil {
							s.skillAvatars = make(map[string]ui.ImageSource)
						}
						s.skillAvatars[owner] = img
					} else {
						if s.skillAvatarFailed == nil {
							s.skillAvatarFailed = make(map[string]bool)
						}
						s.skillAvatarFailed[owner] = true
					}
				}
			})
		}
		ui.Box(c).Size(32, 32).Radius(cds.RadiusBtn).Center().Shrink(0).Background(tileBg).Children(func() {
			cds.IconView(c, "globe", cds.IconSizeMD, tileFg)
		})
		return
	}
	ui.Box(c).Size(32, 32).Radius(cds.RadiusBtn).Center().Shrink(0).Background(tileBg).Children(func() {
		cds.IconView(c, "book-open", cds.IconSizeMD, tileFg)
	})
}

func (a *App) checkAllSkillUpdatesAsync(c *ui.Context, silent bool) {
	s := &a.settings
	if a.deps.Skills == nil || s.busy["skill-check-updates"] {
		return
	}
	s.skillUpdatesChecked = true
	if !silent {
		s.skillUpdateErr = ""
	}
	slugs := make([]string, 0, len(a.bot.baozis))
	for _, bz := range a.bot.baozis {
		slugs = append(slugs, bz.Spec.Slug)
	}
	skillsSvc := a.deps.Skills
	dl := a.deps.DownloadBytes
	a.settingsJob(c, "skill-check-updates", func() func() {
		statuses, err := skillsSvc.CheckAllSkillUpdates(context.Background(), "", slugs, dl)
		return func() {
			if err != nil {
				if !silent {
					s.skillUpdateErr = "检查技能更新失败：" + err.Error()
				}
				return
			}
			if s.skillUpdates == nil {
				s.skillUpdates = make(map[string]resources.SkillUpdateStatus, len(statuses))
			} else {
				clear(s.skillUpdates)
			}
			updatesAvail := 0
			for _, st := range statuses {
				s.skillUpdates[st.SkillPath] = st
				if st.HasUpdate {
					updatesAvail++
				}
			}
			if !silent {
				if updatesAvail > 0 {
					a.Notify(fmt.Sprintf("发现 %d 个技能有可用更新", updatesAvail))
				} else {
					a.Notify("所有外部技能均为最新版本")
				}
			}
		}
	})
}

func (a *App) applySkillUpdateAsync(c *ui.Context, skillPath, skillName string, force bool) {
	s := &a.settings
	if a.deps.Skills == nil {
		return
	}
	jobKey := "skill-update:" + skillPath
	if s.busy[jobKey] {
		return
	}
	s.skillUpdateErr = ""
	skillsSvc := a.deps.Skills
	dl := a.deps.DownloadBytes
	a.settingsJob(c, jobKey, func() func() {
		sk, err := skillsSvc.UpdateSkill(context.Background(), skillPath, force, dl)
		return func() {
			if err != nil {
				if errors.Is(err, resources.ErrSkillLocallyModified) {
					s.skillConfirmUpdatePath = skillPath
					s.skillConfirmUpdateName = skillName
					return
				}
				s.skillUpdateErr = fmt.Sprintf("更新技能「%s」失败：%v", skillName, err)
				return
			}
			s.skillConfirmUpdatePath = ""
			s.skillConfirmUpdateName = ""
			if s.skillUpdates != nil {
				delete(s.skillUpdates, skillPath)
			}
			a.refreshPluginSkills()
			a.refreshAllBaoziSkillsInSessions()
			a.checkAllSkillUpdatesAsync(c, true)
			a.Notify("已更新技能 " + sk.Name)
		}
	})
}

func (a *App) settingsPlugins(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	a.ensureBotInit()
	if !s.pluginSkillsLoaded {
		a.refreshPluginSkills()
	}
	if !s.skillUpdatesChecked && a.deps.Skills != nil && len(s.pluginSkills) > 0 {
		a.checkAllSkillUpdatesAsync(c, true)
	}

	ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Wrap().Gap(cds.Space3).Children(func() {
		ui.Text(c, "技能管理").
			FontSize(cds.TextHeading).
			FontWeight(600).
			TextColor(pal.TextPrimary)

		ui.Row(c).AlignItems(ui.Center).Wrap().Gap(cds.Space2).Children(func() {
			if pluginLabeledAction(c, pal, "plus", "新建技能", cds.ButtonPrimary, a.deps.Skills == nil) {
				s.skillModalOpen = true
				s.skillModalIsNew = true
				s.skillModalScope = "global"
				s.skillModalOwner = ""
				s.skillModalOrigPath = ""
				s.skillModalAllBaozis = true
				s.skillModalBaozis = nil
				s.skillModalName = ""
				s.skillModalDesc = ""
				s.skillModalBody = ""
				s.skillModalErr = ""
			}
			importBtn := cds.LabeledIconButton(c, pal, "upload", "导入技能", cds.ButtonSecondary, cds.ButtonSM).
				Disabled(a.deps.Skills == nil)
			importBtn.PopoverMenuButton(func(m *ui.Menu) {
				if m.Item("从 ZIP 压缩包导入…").Disabled(a.deps.PickSkillArchive == nil || s.busy["skill-import"]).Chosen() {
					settingsImportSkillArchive(a, c)
				}
				if m.Item("从本地目录导入…").Disabled(a.deps.PickSkillDir == nil || s.busy["skill-import"]).Chosen() {
					settingsImportSkillDir(a, c)
				}
				m.Separator()
				if m.Item("从 URL / Git 仓库安装…").Chosen() {
					s.skillURLModalOpen = true
					s.skillURLAllBaozis = true
					s.skillURLBaozis = nil
					s.skillURLDraft = ""
					s.skillURLErr = ""
				}
			})
			checking := s.busy["skill-check-updates"]
			checkLbl := "检查更新"
			if checking {
				checkLbl = "检查中…"
			}
			if pluginLabeledAction(c, pal, "refresh", checkLbl, cds.ButtonSecondary, checking || a.deps.Skills == nil) {
				a.checkAllSkillUpdatesAsync(c, false)
			}
			if cds.IconButtonSized(c, pal, "refresh", "刷新技能列表", cds.ButtonHeightSM, false).Clicked() {
				a.refreshPluginSkills()
			}
		})
	})

	a.renderSettingsSkillsTab(c, pal)

	a.renderSkillEditModal(c, pal)
	a.renderSkillLocalImportModal(c, pal)
	a.renderSkillURLModal(c, pal)
	a.renderSkillUpdateConfirmModal(c, pal)
}

func (a *App) renderSettingsSkillsTab(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	if s.pluginSkillsErr != "" {
		cds.BoundedStatusBanner(c, pal, s.pluginSkillsErr, cds.ToneDanger, 100)
	}
	if s.skillUpdateErr != "" {
		cds.BoundedStatusBanner(c, pal, s.skillUpdateErr, cds.ToneDanger, 100)
	}

	enabledCount := 0
	for _, sk := range s.pluginSkills {
		if a.isSkillEffectivelyEnabled(sk) {
			enabledCount++
		}
	}

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
				ui.Text(c, fmt.Sprintf("已安装技能 · %d（已启用 %d）", len(s.pluginSkills), enabledCount)).
					FontSize(cds.TextHeading).
					FontWeight(600).
					TextColor(pal.TextPrimary)
				cds.HelpTipButton(c, pal, "可通过「装配包子」随时调整每个技能对哪些包子生效；在单个包子右栏「技能」也可快速单独开关。")
			})
		})

		if a.deps.Skills == nil {
			cds.SettingsTableCard(c, pal, func() {
				settingsEmptyState(c, pal, "技能服务未挂载。", "", nil)
			})
		} else if len(s.pluginSkills) == 0 {
			cds.SettingsTableCard(c, pal, func() {
				settingsEmptyState(c, pal, "暂无已安装技能，可点击右上角「新建技能」或「导入技能」。", "", nil)
			})
		} else {
			ui.Row(c).FillWidth().Gap(cds.Space2).Wrap().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				c.Key("settings-skill-search")
				ui.TextInput(c, &s.skillSearch).
					Label("搜索技能").
					Placeholder("搜索技能名称或简介…").
					Grow(1).
					MinWidth(180)
				cds.SegmentedTrack(c, pal, func() {
					filter := s.skillFilter
					if filter == "" {
						filter = "all"
					}
					for _, opt := range []struct {
						key   string
						label string
					}{
						{"all", "全部"},
						{"enabled", "已启用"},
						{"disabled", "已停用"},
					} {
						if cds.SegmentedOption(c, pal, opt.label, filter == opt.key, false).Clicked() {
							s.skillFilter = opt.key
						}
					}
				})
			})

			query := strings.ToLower(strings.TrimSpace(s.skillSearch))
			var filtered []resources.CodeSkill
			for _, sk := range s.pluginSkills {
				enabled := a.isSkillEffectivelyEnabled(sk)
				if s.skillFilter == "enabled" && !enabled {
					continue
				}
				if s.skillFilter == "disabled" && enabled {
					continue
				}
				if query != "" && !strings.Contains(strings.ToLower(sk.Name), query) && !strings.Contains(strings.ToLower(sk.Description), query) {
					continue
				}
				filtered = append(filtered, sk)
			}

			cds.SettingsTableCard(c, pal, func() {
				if len(filtered) == 0 {
					settingsEmptyState(c, pal, "没有符合筛选条件的技能。", "", nil)
					return
				}
				ui.Scroll(c).FillWidth().MaxHeight(360).Dividers(1, pal.Border).Children(func() {
					for _, sk := range filtered {
						skill := sk
						enabled := a.isSkillEffectivelyEnabled(skill)
						upd, hasUpd := s.skillUpdates[skill.Path]
						updating := s.busy["skill-update:"+skill.Path]
						expanded := s.expandedSkillPath == skill.Path
						c.Key("installed-skill:" + skill.Path)

						ui.Column(c).FillWidth().Padding(14, 0).Gap(cds.Space2).Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space3).Children(func() {
								ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space3).Children(func() {
									a.renderSkillLeadingTile(c, pal, skill.GitHubOwner, enabled)
									ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
										ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(cds.Space2).Children(func() {
											ui.Text(c, skill.Name).
												FontSize(cds.TextFootnote).
												FontWeight(600).
												TextColor(pal.TextPrimary).
												SingleLine()
											ui.Text(c, "/"+skill.Name).
												Font(cds.FontMono).
												FontSize(cds.TextMicro).
												TextColor(pal.Brand).
												SingleLine()
											if skill.GitHubOwner != "" {
												ui.Text(c, "@"+skill.GitHubOwner).
													FontSize(cds.TextMicro).
													TextColor(pal.TextMuted).
													SingleLine()
											}
											if srcBadge := skillSourceBadgeText(skill); srcBadge != "" {
												cds.Badge(c, pal, srcBadge, cds.ToneNeutral)
											}
											if skill.CommitSHA != "" && len(skill.CommitSHA) >= 7 {
												cds.Badge(c, pal, skill.CommitSHA[:7], cds.ToneNeutral)
											}
											if skill.LocalModified || (hasUpd && upd.LocalModified) {
												cds.Badge(c, pal, "已本地修改", cds.ToneWarning)
											}
											if skill.Source == "baozi" {
												ownerLabel := a.baoziDisplayName(skill.OwnerBaozi)
												if ownerLabel != "" {
													cds.Badge(c, pal, "仅 "+ownerLabel, cds.ToneNeutral)
												}
											} else if skill.Source == "project" {
												cds.Badge(c, pal, "项目", cds.ToneNeutral)
											}
										})
										if desc := strings.TrimSpace(skill.Description); desc != "" {
											ui.Text(c, desc).
												FontSize(cds.TextCaption).
												LineHeight(1.42).
												TextColor(pal.TextSecondary).
												MaxLines(2).
												Ellipsis("…")
										}
									})
								})

								ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
									if hasUpd && upd.HasUpdate {
										updLbl := "有更新"
										if updating {
											updLbl = "更新中…"
										}
										if cds.LabeledIconButton(c, pal, "download", updLbl, cds.ButtonPrimary, cds.ButtonXS).
											Label("更新技能 " + skill.Name).
											Disabled(updating).
											Clicked() {
											if upd.LocalModified || skill.LocalModified {
												s.skillConfirmUpdatePath = skill.Path
												s.skillConfirmUpdateName = skill.Name
											} else {
												a.applySkillUpdateAsync(c, skill.Path, skill.Name, false)
											}
										}
									}
									a.renderPluginBaoziEquipPicker(c, pal, "skill:"+skill.Path, skill.Name, &skill)
									if ui.Switch(c, &enabled).Label("启用技能 " + skill.Name).Changed() {
										a.toggleEffectiveSkill(skill, !enabled)
									}
									previewLbl := "预览"
									if expanded {
										previewLbl = "收起"
									}
									if cds.ButtonSized(c, pal, previewLbl, cds.ButtonSecondary, cds.ButtonXS).Clicked() {
										if expanded {
											s.expandedSkillPath = ""
											s.expandedSkillBody = ""
											s.expandedSkillErr = ""
										} else {
											s.expandedSkillPath = skill.Path
											doc, err := resources.ReadSkillDocument(skill.Path)
											if err != nil {
												s.expandedSkillBody = ""
												s.expandedSkillErr = err.Error()
											} else {
												s.expandedSkillBody = doc.Body
												s.expandedSkillErr = ""
											}
										}
									}
									settingsMoreMenuButton(c, pal, "操作 "+skill.Name, func(m *ui.Menu) {
										if m.Item("编辑技能").Chosen() {
											doc, err := resources.ReadSkillDocument(skill.Path)
											if err != nil {
												s.pluginSkillsErr = "读取 SKILL.md 失败：" + err.Error()
											} else {
												s.skillModalOpen = true
												s.skillModalIsNew = false
												s.skillModalOrigPath = skill.Path
												s.skillModalScope = skill.Source
												s.skillModalOwner = skill.OwnerBaozi
												equippedCount, totalCount := a.equippedBaoziCountForSkill(skill)
												s.skillModalAllBaozis = totalCount > 0 && equippedCount == totalCount
												s.skillModalBaozis = make(map[string]bool, len(a.bot.baozis))
												for _, bz := range a.bot.baozis {
													s.skillModalBaozis[bz.Spec.Slug] = a.baoziSkillEquipped(bz, skill)
												}
												s.skillModalName = doc.Name
												s.skillModalDesc = doc.Description
												s.skillModalBody = doc.Body
												s.skillModalErr = ""
											}
										}
										if skill.SourceType != "" && skill.SourceType != "manual" {
											if m.Item("检查更新").Disabled(s.busy["skill-check-updates"]).Chosen() {
												st := a.deps.Skills.CheckSkillUpdate(context.Background(), skill.Path, a.deps.DownloadBytes)
												if s.skillUpdates == nil {
													s.skillUpdates = make(map[string]resources.SkillUpdateStatus)
												}
												s.skillUpdates[skill.Path] = st
												if st.Error != "" {
													s.skillUpdateErr = fmt.Sprintf("检查「%s」更新失败：%s", skill.Name, st.Error)
												} else if st.HasUpdate {
													a.Notify("技能「" + skill.Name + "」有可用更新")
												} else {
													a.Notify("技能「" + skill.Name + "」已是最新版本")
												}
											}
										}
										if a.deps.ShowInFolder != nil && skill.Dir != "" {
											if m.Item("打开目录").Chosen() {
												_ = a.deps.ShowInFolder(skill.Dir)
											}
										}
										if m.Item("复制路径").Chosen() {
											c.WriteClipboard(skill.Path)
											a.Notify("已复制技能路径")
										}
										m.Separator()
										if m.Item("删除技能").Chosen() {
											s.skillConfirmDeletePath = skill.Path
											s.skillConfirmDeleteName = skill.Name
										}
									})
								})
							})

							if expanded {
								ui.Column(c).FillWidth().Padding(cds.Space3).Radius(cds.RadiusPanel).Background(pal.Surface0).Border(1, pal.Border).Gap(cds.Space2).Children(func() {
									ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
										ui.Text(c, skill.Path).Font(cds.FontMono).FontSize(cds.TextMicro).TextColor(pal.TextMuted).Grow(1).MinWidth(0).SingleLine()
										if cds.ButtonSized(c, pal, "复制路径", cds.ButtonGhost, cds.ButtonXS).Clicked() {
											c.WriteClipboard(skill.Path)
											a.Notify("已复制技能路径")
										}
									})
									if s.expandedSkillErr != "" {
										ui.Text(c, "读取正文失败："+s.expandedSkillErr).FontSize(cds.TextMicro).TextColor(pal.Danger)
									} else {
										ui.Scroll(c).FillWidth().MaxHeight(160).Children(func() {
											bodyText := strings.TrimSpace(s.expandedSkillBody)
											if bodyText == "" {
												bodyText = "正文为空"
											}
											ui.Text(c, bodyText).Font(cds.FontMono).FontSize(cds.TextMicro).LineHeight(1.45).TextColor(pal.TextSecondary).Selectable()
										})
									}
								})
							}

							if s.skillConfirmDeletePath == skill.Path {
								ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Padding(cds.Space2, cds.Space3).Radius(cds.RadiusBtn).Background(pal.DangerSubtle).Gap(cds.Space2).Children(func() {
									ui.Text(c, "确认永久删除技能「"+skill.Name+"」目录？").
										FontSize(cds.TextCaption).
										TextColor(pal.Danger).
										Grow(1).
										MinWidth(0)
									ui.Row(c).Shrink(0).Gap(cds.Space1).Children(func() {
										if settingsButton(c, pal, "取消", cds.ButtonGhost, false) {
											s.skillConfirmDeletePath = ""
											s.skillConfirmDeleteName = ""
										}
										if settingsButton(c, pal, "确认删除", cds.ButtonDanger, false) {
											if err := a.deps.Skills.DeleteSkill(skill.Path); err != nil {
												s.pluginSkillsErr = "删除失败：" + err.Error()
											} else {
												s.skillConfirmDeletePath = ""
												s.skillConfirmDeleteName = ""
												if s.expandedSkillPath == skill.Path {
													s.expandedSkillPath = ""
													s.expandedSkillBody = ""
												}
												a.refreshPluginSkills()
												a.refreshAllBaoziSkillsInSessions()
												a.Notify("已删除技能 " + skill.Name)
											}
										}
									})
								})
							}
						})
					}
				})
			})
		}
	})
}

func (a *App) toggleEffectiveSkill(sk resources.CodeSkill, disable bool) {
	if len(a.bot.baozis) == 0 {
		a.refreshPluginSkills()
		a.refreshAllBaoziSkillsInSessions()
		return
	}
	if disable {
		a.applySkillBaoziSelection(sk, map[string]bool{})
		return
	}
	sel := make(map[string]bool, len(a.bot.baozis))
	if sk.Source == "baozi" && sk.OwnerBaozi != "" {
		sel[sk.OwnerBaozi] = true
	} else {
		for _, bz := range a.bot.baozis {
			sel[bz.Spec.Slug] = true
		}
	}
	a.applySkillBaoziSelection(sk, sel)
}

func (a *App) renderSkillEditModal(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	if !s.skillModalOpen {
		return
	}
	title := "编辑技能"
	if s.skillModalIsNew {
		title = "新建技能"
	}
	open := s.skillModalOpen
	cds.ModalShellSized(c, pal, &open, title, 600, 620, func() {
		ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
			if len(a.bot.baozis) > 0 {
				ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
					ui.Text(c, "装配包子").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
					cds.SegmentedTrack(c, pal, func() {
						if cds.SegmentedOption(c, pal, "全部包子", s.skillModalAllBaozis, false).Clicked() {
							s.skillModalAllBaozis = true
						}
						if cds.SegmentedOption(c, pal, "指定包子", !s.skillModalAllBaozis, false).Clicked() {
							s.skillModalAllBaozis = false
							a.initDefaultBaoziSelection(&s.skillModalBaozis)
						}
					})
					if !s.skillModalAllBaozis {
						a.initDefaultBaoziSelection(&s.skillModalBaozis)
						a.renderBaoziSelectionChecklist(c, pal, s.skillModalBaozis, false)
					}
				})
			}

			ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
				ui.Text(c, "技能标识").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
				c.Key("skill-modal-name")
				in := ui.TextInput(c, &s.skillModalName).
					Label("技能标识").
					Placeholder("小写字母、数字和连字符，例如 api-design").
					FillWidth()
				if !s.skillModalIsNew {
					in.ReadOnly(true)
				}
			})

			ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
				ui.Text(c, "简介").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
				c.Key("skill-modal-desc")
				ui.TextInput(c, &s.skillModalDesc).
					Label("技能简介").
					Placeholder("简要说明该技能何时使用及产出内容").
					FillWidth()
			})

			ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
				ui.Text(c, "操作指令正文").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
				c.Key("skill-modal-body")
				ui.TextArea(c, &s.skillModalBody).
					Label("技能操作指令正文").
					Placeholder("输入详细的步骤、规范与注意事项…").
					FillWidth().
					Height(200)
			})

			if s.skillModalErr != "" {
				cds.BoundedStatusBanner(c, pal, s.skillModalErr, cds.ToneDanger, 90)
			}

			ui.Row(c).FillWidth().Justify(ui.End).Gap(cds.Space2).Children(func() {
				if settingsButton(c, pal, "取消", cds.ButtonGhost, false) {
					s.skillModalOpen = false
					return
				}
				if pluginLabeledAction(c, pal, "save", "保存技能", cds.ButtonPrimary, a.deps.Skills == nil) {
					scope := s.skillModalScope
					target := ""
					if !s.skillModalIsNew && scope == "baozi" {
						target = s.skillModalOwner
						if target == "" {
							target = a.bot.activeBaozi
						}
					} else if scope != "project" {
						scope = "global"
					}
					selectedSlugs := make(map[string]bool, len(a.bot.baozis))
					if s.skillModalAllBaozis {
						for _, bz := range a.bot.baozis {
							selectedSlugs[bz.Spec.Slug] = true
						}
					} else {
						for _, bz := range a.bot.baozis {
							selectedSlugs[bz.Spec.Slug] = s.skillModalBaozis[bz.Spec.Slug]
						}
					}
					if !s.skillModalIsNew && scope == "baozi" && s.skillModalOrigPath != "" {
						expand := s.skillModalAllBaozis
						if !expand {
							for slug, want := range selectedSlugs {
								if want && slug != s.skillModalOwner {
									expand = true
									break
								}
							}
						}
						if expand {
							promoted, err := a.deps.Skills.PromoteBaoziSkillToGlobal(s.skillModalOrigPath)
							if err != nil {
								s.skillModalErr = err.Error()
								return
							}
							scope = "global"
							target = ""
							s.skillModalScope = "global"
							s.skillModalOwner = ""
							s.skillModalOrigPath = promoted.Path
						}
					}
					sk, err := a.deps.Skills.SaveSkill(scope, target, s.skillModalName, s.skillModalDesc, s.skillModalBody, !s.skillModalIsNew)
					if err != nil {
						s.skillModalErr = err.Error()
						return
					}
					if len(a.bot.baozis) > 0 {
						a.applyPluginBaoziSelection(sk.Name, selectedSlugs)
					}
					s.skillModalOpen = false
					s.skillModalErr = ""
					s.skillModalOrigPath = ""
					a.refreshPluginSkills()
					a.refreshAllBaoziSkillsInSessions()
					a.Notify("已保存技能 " + sk.Name)
				}
			})
		})
	})
	if !open {
		s.skillModalOpen = false
	}
}

func (a *App) renderSkillLocalImportModal(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	if !s.skillImportModalOpen {
		return
	}
	open := s.skillImportModalOpen
	busy := s.busy["skill-import"]
	title := "从本地目录导入技能"
	if s.skillImportKind == "zip" {
		title = "从 ZIP 压缩包导入技能"
	}
	cds.ModalShellSized(c, pal, &open, title, 520, 380, func() {
		ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
			ui.Text(c, s.skillImportPath).
				Font(cds.FontMono).
				FontSize(cds.TextMicro).
				TextColor(pal.TextMuted).
				MaxLines(2).
				Ellipsis("…")

			if len(a.bot.baozis) > 0 {
				ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
					ui.Text(c, "装配包子").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
					cds.SegmentedTrack(c, pal, func() {
						if cds.SegmentedOption(c, pal, "全部包子", s.skillImportAllBaozis, busy).Clicked() {
							s.skillImportAllBaozis = true
						}
						if cds.SegmentedOption(c, pal, "指定包子", !s.skillImportAllBaozis, busy).Clicked() {
							s.skillImportAllBaozis = false
							a.initDefaultBaoziSelection(&s.skillImportBaozis)
						}
					})
					if !s.skillImportAllBaozis {
						a.initDefaultBaoziSelection(&s.skillImportBaozis)
						a.renderBaoziSelectionChecklist(c, pal, s.skillImportBaozis, busy)
					}
				})
			}

			if s.skillImportErr != "" {
				cds.BoundedStatusBanner(c, pal, s.skillImportErr, cds.ToneDanger, 100)
			}

			ui.Row(c).FillWidth().Justify(ui.End).Gap(cds.Space2).Children(func() {
				if settingsButton(c, pal, "取消", cds.ButtonGhost, busy) {
					s.skillImportModalOpen = false
					return
				}
				lbl := "导入技能"
				if busy {
					lbl = "正在导入…"
				}
				if pluginLabeledAction(c, pal, "upload", lbl, cds.ButtonPrimary, busy || a.deps.Skills == nil) {
					kind := s.skillImportKind
					importPath := s.skillImportPath
					allBaozis := s.skillImportAllBaozis
					selectedBaozis := make(map[string]bool, len(s.skillImportBaozis))
					for k, v := range s.skillImportBaozis {
						selectedBaozis[k] = v
					}
					skillsSvc := a.deps.Skills
					s.skillImportErr = ""
					a.settingsJob(c, "skill-import", func() func() {
						var sk resources.CodeSkill
						var err error
						if kind == "zip" {
							sk, err = skillsSvc.ImportSkill("global", "", importPath)
						} else {
							sk, err = skillsSvc.ImportSkillDir("global", "", importPath)
						}
						return func() {
							if err != nil {
								s.skillImportErr = err.Error()
								return
							}
							if !allBaozis {
								a.applyPluginBaoziSelection(sk.Name, selectedBaozis)
							}
							s.skillImportModalOpen = false
							s.skillImportErr = ""
							s.skillImportPath = ""
							s.skillUpdatesChecked = false
							a.refreshPluginSkills()
							a.refreshAllBaoziSkillsInSessions()
							a.Notify("已导入技能 " + sk.Name)
						}
					})
				}
			})
		})
	})
	if !open {
		s.skillImportModalOpen = false
	}
}

func (a *App) renderSkillURLModal(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	if !s.skillURLModalOpen {
		return
	}
	open := s.skillURLModalOpen
	busy := s.busy["skill-url-import"]
	cds.ModalShellSized(c, pal, &open, "从 URL / Git 仓库安装技能", 540, 420, func() {
		ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
			if len(a.bot.baozis) > 0 {
				ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
					ui.Text(c, "装配包子").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextPrimary)
					cds.SegmentedTrack(c, pal, func() {
						if cds.SegmentedOption(c, pal, "全部包子", s.skillURLAllBaozis, busy).Clicked() {
							s.skillURLAllBaozis = true
						}
						if cds.SegmentedOption(c, pal, "指定包子", !s.skillURLAllBaozis, busy).Clicked() {
							s.skillURLAllBaozis = false
							a.initDefaultBaoziSelection(&s.skillURLBaozis)
						}
					})
					if !s.skillURLAllBaozis {
						a.initDefaultBaoziSelection(&s.skillURLBaozis)
						a.renderBaoziSelectionChecklist(c, pal, s.skillURLBaozis, busy)
					}
				})
			}

			settingsRequiredFieldWithHelp(c, pal, false, "技能地址", "", "支持 Git 仓库地址（含 GitHub /tree/branch/subdir）、.zip 压缩包或 raw SKILL.md 链接。", true, func() {
				c.Key("skill-url-input")
				ui.TextInput(c, &s.skillURLDraft).
					Label("技能 URL 或 Git 仓库地址").
					Placeholder("https://github.com/owner/skill-repo").
					FillWidth()
			})

			if s.skillURLErr != "" {
				cds.BoundedStatusBanner(c, pal, s.skillURLErr, cds.ToneDanger, 100)
			}

			ui.Row(c).FillWidth().Justify(ui.End).Gap(cds.Space2).Children(func() {
				if settingsButton(c, pal, "取消", cds.ButtonGhost, busy) {
					s.skillURLModalOpen = false
					return
				}
				lbl := "开始安装"
				if busy {
					lbl = "正在拉取与解析…"
				}
				if pluginLabeledAction(c, pal, "download", lbl, cds.ButtonPrimary, busy || a.deps.Skills == nil) {
					rawURL := strings.TrimSpace(s.skillURLDraft)
					allBaozis := s.skillURLAllBaozis
					selectedBaozis := make(map[string]bool, len(s.skillURLBaozis))
					for k, v := range s.skillURLBaozis {
						selectedBaozis[k] = v
					}
					skillsSvc := a.deps.Skills
					dl := a.deps.DownloadBytes
					s.skillURLErr = ""
					a.settingsJob(c, "skill-url-import", func() func() {
						sk, err := skillsSvc.ImportSkillFromURL(context.Background(), "global", "", rawURL, dl)
						return func() {
							if err != nil {
								s.skillURLErr = err.Error()
								return
							}
							if !allBaozis {
								a.applyPluginBaoziSelection(sk.Name, selectedBaozis)
							}
							s.skillURLModalOpen = false
							s.skillURLErr = ""
							s.skillURLDraft = ""
							s.skillUpdatesChecked = false
							a.refreshPluginSkills()
							a.refreshAllBaoziSkillsInSessions()
							a.Notify("已安装远程技能 " + sk.Name)
						}
					})
				}
			})
		})
	})
	if !open {
		s.skillURLModalOpen = false
	}
}

func (a *App) renderSkillUpdateConfirmModal(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	if s.skillConfirmUpdatePath == "" {
		return
	}
	open := true
	busy := s.busy["skill-update:"+s.skillConfirmUpdatePath]
	cds.ModalShellSized(c, pal, &open, "确认覆盖本地修改", 460, 230, func() {
		ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
			ui.Text(c, fmt.Sprintf("技能「%s」在安装后已有本地修改。继续更新将用远程/源目录的最新版本覆盖本地改动。", s.skillConfirmUpdateName)).
				FontSize(cds.TextCaption).
				LineHeight(1.5).
				TextColor(pal.TextSecondary)
			ui.Row(c).FillWidth().Justify(ui.End).Gap(cds.Space2).Children(func() {
				if settingsButton(c, pal, "取消", cds.ButtonGhost, busy) {
					s.skillConfirmUpdatePath = ""
					s.skillConfirmUpdateName = ""
					return
				}
				if settingsButton(c, pal, "确认覆盖更新", cds.ButtonDanger, busy) {
					path := s.skillConfirmUpdatePath
					name := s.skillConfirmUpdateName
					s.skillConfirmUpdatePath = ""
					s.skillConfirmUpdateName = ""
					a.applySkillUpdateAsync(c, path, name, true)
				}
			})
		})
	})
	if !open {
		s.skillConfirmUpdatePath = ""
		s.skillConfirmUpdateName = ""
	}
}
