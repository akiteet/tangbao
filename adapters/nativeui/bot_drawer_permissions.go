package nativeui

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/egoist/mygo/ui"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/indexdb"
	"tangbao/internal/tangma"
)

func (a *App) renderPermissionDrawerBody(c *ui.Context, pal cds.Palette) {
	bz, ok := a.activeCompanionEntry()
	if !ok {
		ui.Text(c, "请先选择一个伙伴。").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
		return
	}
	if a.bot.permCompanion != bz.Spec.Slug {
		a.syncSettingsDraftFromActiveCompanion()
	}

	if a.bot.permErr != "" {
		cds.BoundedStatusBanner(c, pal, a.bot.permErr, cds.ToneDanger, 100)
	}

	cds.SurfaceCard(c, pal, cds.RadiusPanel).FillWidth().Padding(cds.Space3).Gap(cds.Space2).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
			ui.Text(c, "工具权限模式").
				FontSize(cds.TextCaption).
				FontWeight(600).
				TextColor(pal.TextPrimary)
			cds.HelpTipButton(c, pal, "逐次确认：高风险工具调用前暂停并请求确认\n允许编辑：自动允许工作区内文件修改，其余命令询问\n全部允许：自动允许所有工具调用（仅限受控目录）")
		})

		modes := [3]struct {
			mode  indexdb.PermissionMode
			label string
		}{
			{indexdb.Ask, "逐次确认"},
			{indexdb.AcceptEdits, "允许编辑"},
			{indexdb.BypassPermissions, "全部允许"},
		}
		cds.SegmentedTrack(c, pal, func() {
			for _, m := range modes {
				if cds.SegmentedOption(c, pal, m.label, bz.Spec.PermissionMode == m.mode, false).Grow(1).MinWidth(0).Clicked() && bz.Spec.PermissionMode != m.mode {
					a.updateCompanionPermissionMode(bz, m.mode)
				}
			}
		}).FillWidth()
	})

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Text(c, "能力开关").
			FontSize(cds.TextCaption).
			FontWeight(600).
			TextColor(pal.TextPrimary)

		caps := bz.Spec.Capabilities
		webEnabled := caps.AllowWebAccess()
		shellEnabled := caps.AllowShellExec()
		localEnabled := caps.AllowLocalOpen()
		type capItem struct {
			key   string
			title string
			desc  string
			val   *bool
			apply func(bool)
		}
		capItems := []capItem{
			{"computer", "电脑操控", "允许截屏、键鼠模拟与桌面窗口操控", &caps.ComputerControl, func(v bool) { caps.ComputerControl = v }},
			{"web", "联网检索", "允许访问网页、抓取内容与在线检索", &webEnabled, func(v bool) { caps.DisableWebAccess = !v }},
			{"shell", "终端执行", "允许在工作区内运行本地终端命令", &shellEnabled, func(v bool) { caps.DisableShellExec = !v }},
			{"local", "外部打开", "允许调用系统默认应用打开文件或目录", &localEnabled, func(v bool) { caps.DisableLocalOpen = !v }},
		}
		cds.SettingsTableCard(c, pal, func() {
			for _, item := range capItems {
				it := item
				c.Key("cap:" + it.key)
				ui.Row(c).
					FillWidth().
					Padding(8, 0).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(cds.Space3).
					Tooltip(it.desc).
					Children(func() {
						ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(cds.Space1).Children(func() {
							ui.Text(c, it.title).
								FontSize(cds.TextCaption).
								FontWeight(cds.UIWeight(cds.WeightMedium)).
								TextColor(pal.TextPrimary).
								SingleLine()
							cds.HelpTipButton(c, pal, it.desc)
						})
						if ui.Switch(c, it.val).Label(it.title + "开关").Changed() {
							it.apply(*it.val)
							a.updateCompanionCapabilities(bz, caps, it.title)
						}
					})
			}
		})
	})

	cds.SurfaceCard(c, pal, cds.RadiusPanel).FillWidth().Padding(cds.Space3).Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "工作区目录").
				FontSize(cds.TextCaption).
				FontWeight(600).
				TextColor(pal.TextPrimary)
			ui.Row(c).AlignItems(ui.Center).Gap(2).Children(func() {
				if a.deps.PickProjectDir != nil {
					if a.miniIconAction(c, pal, "folder", "选择目录", false).Clicked() {
						a.pickWorkspaceRootForCompanion(bz)
					}
				}
				if a.miniIconAction(c, pal, "plus", "手动输入路径", false).Clicked() {
					a.bot.permManualRootOpen = !a.bot.permManualRootOpen
				}
			})
		})

		if len(bz.Spec.WorkspaceRoots) == 0 {
			ui.Text(c, "尚未配置工作区目录").
				FontSize(cds.TextMicro).
				TextColor(pal.TextMuted)
		} else {
			for i, root := range bz.Spec.WorkspaceRoots {
				c.Key("root:" + strconv.Itoa(i))
				ui.Row(c).
					FillWidth().
					Padding(6, 8).
					Radius(cds.RadiusBtn).
					Background(pal.Surface0).
					Border(1, pal.Border).
					AlignItems(ui.Center).
					Gap(cds.Space2).
					Children(func() {
						cds.IconView(c, "folder", cds.IconSizeXS, pal.TextMuted)
						ui.Text(c, root).
							Font(cds.FontMono).
							FontSize(cds.TextMicro).
							TextColor(pal.TextPrimary).
							Grow(1).
							MinWidth(0).
							Selectable()
						if a.miniIconAction(c, pal, "x", "移除目录 "+root, true).Clicked() {
							a.removeCompanionWorkspaceRoot(bz, i)
						}
					})
			}
		}

		if a.bot.permManualRootOpen || a.bot.permNewRoot != "" {
			ui.Row(c).FillWidth().Gap(cds.Space2).AlignItems(ui.Center).Children(func() {
				var rootIn ui.Element
				ui.Row(c).
					Grow(1).
					MinWidth(0).
					Height(cds.ButtonHeightSM).
					PaddingX(8).
					AlignItems(ui.Center).
					Radius(cds.RadiusBtn).
					Background(pal.Surface0).
					Border(1, pal.Border).
					Children(func() {
						rootIn = ui.TextInputBase(c, &a.bot.permNewRoot).
							Label("新增工作区目录").
							Placeholder("输入目录绝对路径（回车添加）").
							PlaceholderColor(pal.TextMuted).
							Font(cds.FontMono).
							FontSize(cds.TextMicro).
							TextColor(pal.TextPrimary).
							Grow(1).
							FocusRing(false)
					})
				if a.miniIconAction(c, pal, "check", "添加目录", false).Clicked() || rootIn.Submitted() {
					a.addCompanionWorkspaceRoot(bz, a.bot.permNewRoot)
					if a.bot.permErr == "" {
						a.bot.permManualRootOpen = false
					}
				}
			})
		}
	})
}

func (a *App) updateCompanionCapabilities(bz botCompanionEntry, caps tangma.CompanionCapabilities, label string) {
	if bz.PersonaPath == "" {
		a.bot.permErr = "未找到 persona.md，无法保存能力配置"
		return
	}
	prevSpec := bz.Spec
	updated := bz.Spec
	updated.Capabilities = caps
	content, err := tangma.FormatCompanionPersona(updated)
	if err != nil {
		a.bot.permErr = "能力配置校验失败：" + err.Error()
		return
	}
	if !a.hasLiveWindow() {
		if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
			a.bot.permErr = "写入 persona.md 失败：" + err.Error()
			return
		}
		a.bot.permErr = ""
		a.updateCompanionEntry(updated)
		a.Notify("已更新能力开关：" + label)
		return
	}
	a.bot.permErr = ""
	a.bot.permSaveGen++
	gen := a.bot.permSaveGen
	slug := bz.Spec.Slug
	personaPath := bz.PersonaPath
	a.bot.pendingCompanions[slug]++
	a.updateCompanionEntry(updated)
	go func() {
		writeErr := writeFileAtomic0600(personaPath, []byte(content))
		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			if a.bot.deletingCompanions[slug] {
				return
			}
			if writeErr != nil {
				if a.bot.permSaveGen == gen {
					a.updateCompanionEntry(prevSpec)
					if a.bot.activeCompanion == slug {
						a.bot.permErr = "写入 persona.md 失败：" + writeErr.Error()
						return
					}
				}
				a.Notify("写入 persona.md 失败：" + writeErr.Error())
				return
			}
			a.Notify("已更新能力开关：" + label)
		})
	}()
}

func (a *App) updateCompanionPermissionMode(bz botCompanionEntry, mode indexdb.PermissionMode) {
	prevSpec := bz.Spec
	updated := bz.Spec
	updated.PermissionMode = mode
	content, err := tangma.FormatCompanionPersona(updated)
	if err != nil {
		a.bot.permErr = "权限模式校验失败：" + err.Error()
		return
	}
	svc := a.deps.Tangma
	activeTabID := a.bot.activeTabID
	slug := bz.Spec.Slug
	personaPath := bz.PersonaPath
	if !a.hasLiveWindow() {
		if err := writeFileAtomic0600(personaPath, []byte(content)); err != nil {
			a.bot.permErr = "写入 persona.md 失败：" + err.Error()
			return
		}
		a.bot.permErr = ""
		if err := applyBotPermissionModeForTab(svc, activeTabID, slug, mode); err != nil {
			a.bot.permErr = "已保存人设，但同步权限失败：" + localizeBackendError(err)
		}
		a.updateCompanionEntry(updated)
		if a.bot.permErr == "" {
			a.Notify("已更新权限模式")
		}
		return
	}
	a.bot.permErr = ""
	a.bot.permSaveGen++
	gen := a.bot.permSaveGen
	a.bot.pendingCompanions[slug]++
	a.updateCompanionEntry(updated)
	go func() {
		writeErr := writeFileAtomic0600(personaPath, []byte(content))
		var permErr error
		if writeErr == nil {
			permErr = applyBotPermissionModeForTab(svc, activeTabID, slug, mode)
		}
		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			if a.bot.deletingCompanions[slug] {
				return
			}
			if writeErr != nil {
				if a.bot.permSaveGen == gen {
					a.updateCompanionEntry(prevSpec)
					if a.bot.activeCompanion == slug {
						a.bot.permErr = "写入 persona.md 失败：" + writeErr.Error()
						return
					}
				}
				a.Notify("写入 persona.md 失败：" + writeErr.Error())
				return
			}
			if permErr != nil {
				if a.bot.permSaveGen == gen && a.bot.activeCompanion == slug {
					a.bot.permErr = "已保存人设，但同步权限失败：" + localizeBackendError(permErr)
				} else {
					a.Notify("已保存人设，但同步权限失败：" + localizeBackendError(permErr))
				}
				return
			}
			a.Notify("已更新权限模式")
		})
	}()
}

func (a *App) applyBotPermissionMode(slug string, mode indexdb.PermissionMode) error {
	return applyBotPermissionModeForTab(a.deps.Tangma, a.bot.activeTabID, slug, mode)
}

func applyBotPermissionModeForTab(svc *tangma.Service, activeTabID, slug string, mode indexdb.PermissionMode) error {
	if svc == nil {
		return nil
	}
	if activeTabID != "" && svc.HasSession(activeTabID) {
		if err := svc.SetPermissionMode(activeTabID, string(mode)); err != nil || svc.Deps.Index != nil {
			return err
		}
	}
	if svc.Deps.Index != nil {
		grant, err := svc.Deps.Index.GetGrant(context.Background(), slug)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // With no stored grant, the engine reads the persona default.
		}
		if err != nil {
			return err
		}
		grant.Mode = mode
		return svc.SetCompanionGrant(slug, grant)
	}
	prefix := "companion:" + slug + ":"
	for _, tabID := range svc.Tabs() {
		if tabID != activeTabID && strings.HasPrefix(tabID, prefix) {
			if err := svc.SetPermissionMode(tabID, string(mode)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) addCompanionWorkspaceRoot(bz botCompanionEntry, rawPath string) {
	cleaned := strings.TrimSpace(rawPath)
	if cleaned == "" {
		a.bot.permErr = "请输入目录路径"
		return
	}
	cleaned = filepath.Clean(cleaned)
	if !filepath.IsAbs(cleaned) {
		a.bot.permErr = "请输入目录的绝对路径"
		return
	}
	for _, existing := range bz.Spec.WorkspaceRoots {
		if strings.EqualFold(filepath.Clean(existing), cleaned) {
			a.bot.permErr = "该工作区目录已存在"
			return
		}
	}
	prevSpec := bz.Spec
	updated := bz.Spec
	updated.WorkspaceRoots = append(append([]string(nil), bz.Spec.WorkspaceRoots...), cleaned)
	validateAndWrite := func() error {
		if info, err := os.Stat(cleaned); err != nil || !info.IsDir() {
			return errors.New("请选择一个已存在的工作区目录")
		}
		content, err := tangma.FormatCompanionPersona(updated)
		if err != nil {
			return fmt.Errorf("工作区路径校验失败：%w", err)
		}
		if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
			return fmt.Errorf("写入 persona.md 失败：%w", err)
		}
		return nil
	}
	if !a.hasLiveWindow() {
		if err := validateAndWrite(); err != nil {
			a.bot.permErr = err.Error()
			return
		}
		a.bot.permNewRoot = ""
		a.bot.permErr = ""
		a.bot.invalidateDiffCheck()
		a.invalidateBotSessions(bz.Spec.Slug)
		a.updateCompanionEntry(updated)
		a.Notify("已添加工作区目录")
		return
	}
	a.bot.permErr = ""
	a.bot.permSaveGen++
	gen := a.bot.permSaveGen
	slug := bz.Spec.Slug
	a.bot.pendingCompanions[slug]++
	go func() {
		err := validateAndWrite()
		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			if a.bot.deletingCompanions[slug] {
				return
			}
			if err != nil {
				if a.bot.permSaveGen == gen && a.bot.activeCompanion == slug {
					a.bot.permErr = err.Error()
				} else {
					a.Notify(err.Error())
				}
				return
			}
			// Re-apply onto the latest spec in case another permission edit ran while Stat/Write was in flight.
			for i := range a.bot.companions {
				if a.bot.companions[i].Spec.Slug == slug {
					cur := a.bot.companions[i].Spec
					already := false
					for _, ex := range cur.WorkspaceRoots {
						if strings.EqualFold(filepath.Clean(ex), cleaned) {
							already = true
							break
						}
					}
					if !already {
						cur.WorkspaceRoots = append(append([]string(nil), cur.WorkspaceRoots...), cleaned)
						a.updateCompanionEntry(cur)
					}
					break
				}
			}
			_ = prevSpec
			if a.bot.activeCompanion == slug {
				a.bot.permNewRoot = ""
				a.bot.permErr = ""
				a.bot.permManualRootOpen = false
			}
			a.bot.invalidateDiffCheck()
			a.invalidateBotSessions(slug)
			a.Notify("已添加工作区目录")
		})
	}()
}

func (a *App) pickWorkspaceRootForCompanion(bz botCompanionEntry) {
	if a.deps.PickProjectDir == nil {
		return
	}
	pick := a.deps.PickProjectDir
	slug := bz.Spec.Slug
	go func() {
		dir, err := pick()
		a.postBotUI(func() {
			if err != nil {
				a.bot.permErr = "选择目录失败：" + err.Error()
				return
			}
			dir = strings.TrimSpace(dir)
			if dir == "" {
				return
			}
			if cur, ok := a.activeCompanionEntry(); ok && cur.Spec.Slug == slug {
				a.addCompanionWorkspaceRoot(cur, dir)
			}
		})
	}()
}

func (a *App) removeCompanionWorkspaceRoot(bz botCompanionEntry, idx int) {
	if idx < 0 || idx >= len(bz.Spec.WorkspaceRoots) {
		return
	}
	prevSpec := bz.Spec
	updated := bz.Spec
	roots := make([]string, 0, len(bz.Spec.WorkspaceRoots)-1)
	roots = append(roots, bz.Spec.WorkspaceRoots[:idx]...)
	roots = append(roots, bz.Spec.WorkspaceRoots[idx+1:]...)
	updated.WorkspaceRoots = roots
	content, err := tangma.FormatCompanionPersona(updated)
	if err != nil {
		a.bot.permErr = "保存工作区目录失败：" + err.Error()
		return
	}
	if !a.hasLiveWindow() {
		if err := writeFileAtomic0600(bz.PersonaPath, []byte(content)); err != nil {
			a.bot.permErr = "写入 persona.md 失败：" + err.Error()
			return
		}
		a.bot.permErr = ""
		a.bot.invalidateDiffCheck()
		a.invalidateBotSessions(bz.Spec.Slug)
		a.updateCompanionEntry(updated)
		a.Notify("已移除工作区目录")
		return
	}
	a.bot.permErr = ""
	a.bot.permSaveGen++
	gen := a.bot.permSaveGen
	slug := bz.Spec.Slug
	personaPath := bz.PersonaPath
	a.bot.pendingCompanions[slug]++
	a.updateCompanionEntry(updated)
	go func() {
		writeErr := writeFileAtomic0600(personaPath, []byte(content))
		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			if a.bot.deletingCompanions[slug] {
				return
			}
			if writeErr != nil {
				if a.bot.permSaveGen == gen {
					a.updateCompanionEntry(prevSpec)
					if a.bot.activeCompanion == slug {
						a.bot.permErr = "写入 persona.md 失败：" + writeErr.Error()
						return
					}
				}
				a.Notify("写入 persona.md 失败：" + writeErr.Error())
				return
			}
			a.bot.invalidateDiffCheck()
			a.invalidateBotSessions(slug)
			a.Notify("已移除工作区目录")
		})
	}()
}
