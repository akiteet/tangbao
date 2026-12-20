package nativeui

import (
	"context"
	"errors"
	"fmt"
	"github.com/egoist/mygo/ui"
	"os"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"time"
)

const (
	topbarContextKey  = "topbar.showContext"
	topbarCacheHitKey = "topbar.showCacheHit"
	topbarUsageKey    = "topbar.showUsage"
)

func (a *App) TopbarShowContext() bool  { return a.topbarEnabled(topbarContextKey) }
func (a *App) TopbarShowCacheHit() bool { return a.topbarEnabled(topbarCacheHitKey) }
func (a *App) TopbarShowUsage() bool    { return a.topbarEnabled(topbarUsageKey) }

func (a *App) SetTopbarShowContext(on bool) bool  { return a.setTopbarEnabled(topbarContextKey, on) }
func (a *App) SetTopbarShowCacheHit(on bool) bool { return a.setTopbarEnabled(topbarCacheHitKey, on) }
func (a *App) SetTopbarShowUsage(on bool) bool    { return a.setTopbarEnabled(topbarUsageKey, on) }

func (a *App) readTopbarSettings(cfg map[string]any) {
	a.topbarSettings = make(map[string]any)
	for _, key := range []string{topbarContextKey, topbarCacheHitKey, topbarUsageKey, "autoCompactEnabled", "autoCompactThreshold"} {
		a.topbarSettings[key] = cfg[key]
	}
}

func (a *App) ensureTopbarSettings() {
	if a.topbarSettings != nil {
		return
	}
	var cfg map[string]any
	if a.deps.LoadSettings != nil {
		cfg, _ = a.deps.LoadSettings()
	}
	a.readTopbarSettings(cfg)
}

func (a *App) topbarEnabled(key string) bool {
	a.ensureTopbarSettings()
	on, exists := a.topbarSettings[key].(bool)
	return !exists || on
}

func (a *App) setTopbarEnabled(key string, on bool) bool {
	if !a.settingsSave(key, on) {
		return false
	}
	a.ensureTopbarSettings()
	a.topbarSettings[key] = on
	return true
}

func (a *App) TopbarMetric() string {
	switch {
	case a.TopbarShowContext():
		return "context"
	case a.TopbarShowUsage():
		return "usage"
	case a.TopbarShowCacheHit():
		return "cacheHit"
	default:
		return "context"
	}
}

func (a *App) SetTopbarMetric(metric string) bool {
	showCtx, showCache, showUsage := false, false, false
	switch metric {
	case "cacheHit":
		showCache = true
	case "usage":
		showUsage = true
	default:
		showCtx = true
	}
	if !a.setTopbarEnabled(topbarContextKey, showCtx) {
		return false
	}
	if !a.setTopbarEnabled(topbarCacheHitKey, showCache) {
		return false
	}
	return a.setTopbarEnabled(topbarUsageKey, showUsage)
}

func (a *App) topbarToggles() cds.TopbarStatToggles {
	return cds.TopbarStatToggles{
		ShowContext:  a.TopbarShowContext(),
		ShowCacheHit: a.TopbarShowCacheHit(),
		ShowUsage:    a.TopbarShowUsage(),
	}
}

func (a *App) autoCompactThreshold() int {
	a.ensureTopbarSettings()
	if enabled, ok := a.topbarSettings["autoCompactEnabled"].(bool); ok && !enabled {
		return 0
	}
	if n, ok := settingsIntFromAny(a.topbarSettings["autoCompactThreshold"]); ok && (n == 60 || n == 80 || n == 90) {
		return n
	}
	return 80
}

func (a *App) settingsAppearance(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	cds.SettingsSection(c, pal, "外观", "", func() {
		cds.SettingRow(c, pal, "主题模式", "", func() {
			cds.SegmentedTrack(c, pal, func() {
				for _, item := range []struct {
					label string
					mode  cds.ThemeMode
				}{{"跟随系统", cds.ThemeAuto}, {"浅色", cds.ThemeLight}, {"深色", cds.ThemeDark}} {
					if cds.SegmentedOption(c, pal, item.label, a.themeMode == int(item.mode), a.deps.SaveSetting == nil).Clicked() {
						old, save := a.themeMode, a.deps.SaveSetting
						var saveErr error
						a.deps.SaveSetting = func(key string, value any) error {
							saveErr = save(key, value)
							return saveErr
						}
						a.setThemeMode(int(item.mode))
						a.deps.SaveSetting = save
						if saveErr != nil {
							a.themeMode = old
							s.setCategoryError(settingsCatGeneralAppearance, "保存主题失败："+saveErr.Error())
						} else {
							s.clearCategoryError()
							c.Invalidate()
						}
					}
				}
			})
		})
		cds.SettingRow(c, pal, "主题色", "", func() {
			curHex := a.accentColorHex()
			isPreset := false
			ui.Row(c).AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
				for _, preset := range cds.AccentPresets {
					presetColor := ui.Hex(preset.Hex)
					selected := strings.EqualFold(curHex, preset.Hex)
					if selected {
						isPreset = true
					}
					sw := ui.ButtonBase(c).
						Size(26, 26).
						Radius(cds.RadiusPill).
						Background(presetColor).
						Label("主题色 " + preset.Label).
						Tooltip(preset.Label + " (" + preset.Hex + ")").
						Checked(selected)
					if selected {
						sw.Border(2, pal.TextPrimary)
					} else {
						sw.Border(1, pal.BorderStrong)
					}
					sw.Children(func() {
						if selected {
							checkFg := cds.Gray0
							if presetColor.R > 210 && presetColor.G > 195 && presetColor.B > 130 {
								checkFg = cds.Gray900
							}
							cds.IconView(c, "check", cds.IconSizeXS, checkFg)
						}
					})
					if sw.Clicked() {
						a.accentCustomOpen = false
						if err := a.applyAccentHex(preset.Hex, a.deps.SaveSetting != nil); err != nil {
							s.setCategoryError(settingsCatGeneralAppearance, "保存主题色失败："+err.Error())
						} else {
							s.clearCategoryError()
							c.Invalidate()
						}
					}
				}
				customActive := a.accentCustomOpen || !isPreset
				customBtn := ui.ButtonBase(c).
					Height(26).
					Padding(0, 10).
					Radius(cds.RadiusPill).
					Gap(6).
					AlignItems(ui.Center).
					Label("自定义调色板").
					Tooltip("打开自定义调色板")
				if customActive {
					customBtn.Background(pal.BrandSubtle).Border(1, pal.Brand)
				} else {
					customBtn.Background(pal.Surface2).Border(1, pal.Border)
				}
				customBtn.Children(func() {
					ui.Box(c).Size(12, 12).Radius(cds.RadiusPill).Background(a.accentColorValue()).Border(1, pal.BorderStrong)
					ui.Text(c, "自定义").FontSize(cds.TextMicro).FontWeight(500).TextColor(pal.TextPrimary).SingleLine()
				})
				if customBtn.Clicked() {
					a.accentCustomOpen = !a.accentCustomOpen
				}
				if a.accentCustomOpen {
					ui.PopoverBase(c, customBtn, &a.accentCustomOpen, func(panel ui.Element) {
						panel.Width(300).
							Margin(6, 0, 6, 0).
							Padding(cds.Space3).
							Radius(cds.RadiusModal).
							Background(pal.Surface3).
							Border(1, pal.BorderStrong).
							Shadow(0, 12, 32, 0, pal.ShadowLG).
							Gap(cds.Space2)

						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							ui.Text(c, "自定义主题色 · "+strings.ToUpper(a.accentColorHex())).
								Font(cds.FontMono).
								FontSize(cds.TextCaption).
								FontWeight(600).
								TextColor(pal.TextPrimary)
							if cds.IconAction(c, pal, "rotate-ccw", "恢复默认", cds.ButtonGhost, cds.ButtonXS).Clicked() {
								_ = a.applyAccentHex(cds.DefaultAccentHex, a.deps.SaveSetting != nil)
								a.accentCustomOpen = false
								c.Invalidate()
							}
						})
						picked := a.accentColorValue()
						if ui.ColorPicker(c, &picked).Changed() {
							if err := a.applyAccentHex(cds.ColorHex(picked), a.deps.SaveSetting != nil); err != nil {
								s.setCategoryError(settingsCatGeneralAppearance, "保存主题色失败："+err.Error())
							} else {
								s.clearCategoryError()
								c.Invalidate()
							}
						}
					})
				}
			})
		})
		cds.SettingRow(c, pal, "对话宽度", "", func() {
			cur := a.chatWidthMode()
			cds.SegmentedTrack(c, pal, func() {
				for _, opt := range []struct {
					label string
					width cds.ChatWidth
				}{
					{label: "紧凑", width: cds.ChatWidthCompact},
					{label: "适中", width: cds.ChatWidthMedium},
					{label: "宽敞", width: cds.ChatWidthWide},
				} {
					if cds.SegmentedOption(c, pal, opt.label, cur == opt.width, a.deps.SaveSetting == nil).Clicked() {
						a.setChatWidth(opt.width)
						c.Invalidate()
					}
				}
			})
		})
		cds.SettingRow(c, pal, "界面缩放", "", func() {
			curZoom := a.uiZoom()
			cds.SegmentedTrack(c, pal, func() {
				for _, z := range uiZoomPresets {
					pct := int(z*100 + 0.5)
					label := fmt.Sprintf("%d%%", pct)
					if cds.SegmentedOption(c, pal, label, curZoom >= z-0.01 && curZoom <= z+0.01, false).Clicked() {
						a.setUIZoom(z)
						c.Invalidate()
					}
				}
			})
		})
	})
	cds.SettingsSection(c, pal, "顶栏", "", func() {
		cds.SettingRow(c, pal, "顶栏显示指标", "", func() {
			active := a.TopbarMetric()
			cds.SegmentedTrack(c, pal, func() {
				for _, item := range []struct {
					key   string
					label string
				}{
					{"context", "上下文"},
					{"cacheHit", "缓存命中率"},
					{"usage", "用量"},
				} {
					if cds.SegmentedOption(c, pal, item.label, active == item.key, a.deps.SaveSetting == nil).Clicked() {
						a.SetTopbarMetric(item.key)
						c.Invalidate()
					}
				}
			})
		})
	})
	cds.SettingsSection(c, pal, "糖包对话", "", func() {
		cds.SettingRowWithHelp(c, pal, "显示思考与工具过程", "", "开启后在糖包对话中展开模型思考过程、工具调用步骤与任务清单；关闭时仅展示最终回复，保持自然对话体验。", func() {
			show := a.bot.showProcess
			if ui.Switch(c, &show).Label("显示思考与工具过程开关").Disabled(a.deps.SaveSetting == nil).Changed() {
				a.bot.showProcess = show
				if a.settingsSave("bot.showProcess", show) {
					c.Invalidate()
				}
			}
		})
	})
}

func (a *App) settingsGeneralAppearance(c *ui.Context, pal cds.Palette) {
	a.settingsAppearance(c, pal)
	a.settingsGeneral(c, pal)
}

func (a *App) settingsGeneral(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	a.settingsTerminalSection(c, pal)
	a.settingsStorageSection(c, pal)

	cds.SettingsSection(c, pal, "数据维护", "", func() {
		cds.SettingRow(c, pal, "导出全部数据", "", func() {
			label := "导出"
			if s.busy["export"] {
				label = "正在导出…"
			}
			if settingsIconAction(c, pal, "download", label, cds.ButtonSecondary, s.busy["export"] || a.deps.Memory == nil || a.deps.PickSavePath == nil) {
				path, err := a.deps.PickSavePath("糖包导出-" + time.Now().Format("2006-01-02") + ".zip")
				if err != nil {
					s.setCategoryError(settingsCatGeneralAppearance, "选择导出位置失败："+err.Error())
				} else if path != "" {
					a.settingsJob(c, "export", func() func() {
						f, err := os.Create(path)
						if err == nil {
							err = a.deps.Memory.ExportZIP(f, "")
							if closeErr := f.Close(); err == nil {
								err = closeErr
							}
						}
						return func() {
							if err != nil {
								s.setCategoryError(settingsCatGeneralAppearance, "导出失败："+err.Error())
								a.Notify("导出失败")
							} else {
								s.clearCategoryError()
								a.Notify("导出成功")
							}
						}
					})
				}
			}
		})
		cds.SettingRow(c, pal, "重建索引", "", func() {
			label := "重建索引"
			if s.busy["rebuild"] {
				label = "正在重建…"
			}
			if settingsIconAction(c, pal, "database", label, cds.ButtonGhostDanger, s.busy["rebuild"] || a.deps.RebuildIndex == nil) {
				s.confirm = "rebuild"
			}
		})
	})
}

func (a *App) settingsMigrateDataDir(c *ui.Context, target string) {
	if a.deps.MigrateDataDir == nil || target == "" {
		return
	}
	a.settingsJob(c, "migrate", func() func() {
		err := a.deps.MigrateDataDir(context.Background(), target)
		return func() {
			if err != nil {
				a.settings.setCategoryError(0, "迁移数据目录失败："+err.Error())
				a.Notify("迁移失败")
			} else {
				a.settings.clearCategoryError()
				a.Notify("迁移完成，正在重启")
			}
		}
	})
}

func (a *App) settingsRebuild(c *ui.Context) {
	if a.deps.RebuildIndex == nil {
		return
	}
	a.settingsJob(c, "rebuild", func() func() {
		err := a.deps.RebuildIndex(context.Background())
		return func() {
			if err != nil {
				a.settings.setCategoryError(0, "重建索引失败："+err.Error())
				a.Notify("重建索引失败")
			} else {
				a.settings.clearCategoryError()
				a.Notify("索引重建完成")
			}
		}
	})
}

func (a *App) settingsInstructions(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	cds.SettingsSectionWithHelp(c, pal, "全局指令", "对应数据目录下的 USER.md，对所有伙伴生效。", nil, func() {
		if a.deps.Dir == "" {
			settingsEmptyState(c, pal, "数据目录不可用，无法编辑全局指令。", "", nil)
			return
		}
		ui.Column(c).FillWidth().Padding(cds.Space2, 0).Gap(cds.Space3).Children(func() {
			ui.TextArea(c, &s.instructions).FillWidth().Height(220)
			ui.Row(c).FillWidth().Justify(ui.End).AlignItems(ui.Center).Gap(cds.Space3).Children(func() {
				if s.instructions != s.savedInstructions {
					settingsText(c, pal, "有未保存的指令")
				}
				if cds.IconAction(c, pal, "save", "保存指令", cds.ButtonPrimary, cds.ButtonMD).Clicked() {
					err := a.saveGlobalInstructions(s.instructions)
					if err != nil {
						s.setCategoryError(settingsCatInstructions, "保存指令失败："+err.Error())
					} else {
						s.clearCategoryError()
						s.savedInstructions = s.instructions
						a.Notify("指令已保存")
					}
				}
			})
		})
	})

	a.renderSettingsShortcuts(c, pal)
}

func (a *App) saveGlobalInstructions(value string) error {
	if a.deps.Memory == nil {
		return errors.New("记忆引擎不可用，无法保存全局指令")
	}
	if err := a.deps.Memory.WriteUser(value); err != nil {
		return err
	}
	a.settings.instructions = value
	a.settings.savedInstructions = value
	return nil
}

func appUpdateVersionLabel(ver string) string {
	v := strings.TrimSpace(ver)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		return v
	}
	return "v" + v
}

func (a *App) maybeStartSilentUpdateCheck(c *ui.Context) {
	s := &a.settings
	if s.appUpdateStartupChecked || a.deps.CheckAppUpdate == nil {
		return
	}
	s.appUpdateStartupChecked = true
	a.checkAppUpdate(c, true)
}

func (a *App) checkAppUpdate(c *ui.Context, silent bool) {
	s := &a.settings
	if a.deps.CheckAppUpdate == nil || s.appUpdateChecking || s.appUpdateInstalling {
		return
	}
	s.appUpdateChecking = true
	if !silent {
		s.appUpdateStatus = ""
	}
	a.settingsJob(c, "app-update-check", func() func() {
		res, err := a.deps.CheckAppUpdate(context.Background())
		return func() {
			s.appUpdateChecking = false
			if err != nil {
				if !silent {
					s.appUpdateStatus = "检查失败：" + err.Error()
					a.Notify("检查更新失败")
				}
				return
			}
			if res == nil || (!res.Available && strings.TrimSpace(res.Version) == "") {
				if !s.appUpdateReady {
					s.appUpdate = nil
				}
				if !silent {
					switch {
					case res != nil && res.Disabled:
						s.appUpdateStatus = "当前构建未启用在线更新"
						a.Notify("当前构建未启用在线更新")
					case res != nil && res.Unconfigured:
						s.appUpdateStatus = "暂未发布在线更新源"
						a.Notify("暂未发布在线更新源")
					default:
						s.appUpdateStatus = "当前已是最新版本"
						a.Notify("当前已是最新版本")
					}
				}
				return
			}
			res.Available = true
			s.appUpdate = res
			s.appUpdateReady = false
			ver := appUpdateVersionLabel(res.Version)
			s.appUpdateStatus = "发现新版本 " + ver
			if !silent {
				a.Notify("发现新版本 " + ver)
			}
		}
	})
}

func (a *App) installAppUpdate(c *ui.Context) {
	s := &a.settings
	res := s.appUpdate
	if res == nil || !res.Available || s.appUpdateInstalling {
		return
	}
	if res.Install == nil && res.InstallWithProgress == nil {
		return
	}
	s.appUpdateInstalling = true
	s.appUpdateProgress = ""
	s.appUpdateStatus = "正在下载并安装更新…"
	services := c.Services()
	a.settingsJob(c, "app-update-install", func() func() {
		var err error
		if res.InstallWithProgress != nil {
			lastPct := -1
			err = res.InstallWithProgress(context.Background(), func(downloaded, total int64) {
				if total <= 0 {
					return
				}
				pct := int((downloaded * 100) / total)
				if pct > 100 {
					pct = 100
				}
				if pct == lastPct || (pct < 100 && pct-lastPct < 5) {
					return
				}
				lastPct = pct
				a.postSettingsResult(services, settingsResult{apply: func() {
					if s.appUpdateInstalling {
						s.appUpdateProgress = fmt.Sprintf("正在下载 %d%%…", pct)
						s.appUpdateStatus = s.appUpdateProgress
					}
				}})
			})
		} else {
			err = res.Install(context.Background())
		}
		return func() {
			s.appUpdateInstalling = false
			s.appUpdateProgress = ""
			if err != nil {
				s.appUpdateStatus = "安装更新失败：" + err.Error()
				a.Notify("安装更新失败")
				return
			}
			s.appUpdateReady = true
			s.appUpdate = nil
			s.appUpdateStatus = "更新已就绪，重启应用生效"
			a.Notify("更新已就绪，重启糖包生效")
		}
	})
}

func (a *App) relaunchForUpdate() {
	if a.deps.RelaunchApp == nil {
		return
	}
	if err := a.deps.RelaunchApp(); err != nil {
		a.settings.appUpdateStatus = "重启失败：" + err.Error()
		a.Notify("重启应用失败")
	}
}

func (a *App) settingsAbout(c *ui.Context, pal cds.Palette) {
	s := &a.settings
	version := a.deps.Version
	if version == "" {
		version = "0.1.1"
	}
	cds.SettingsSection(c, pal, "关于糖包", "", func() {
		cds.SettingRow(c, pal, "版本与热更新", version, func() {
			ui.Row(c).AlignItems(ui.Center).Wrap().Gap(cds.Space2).Children(func() {
				if s.appUpdateStatus != "" {
					statusColor := pal.TextMuted
					if s.appUpdateReady {
						statusColor = pal.Success
					} else if s.appUpdate != nil && s.appUpdate.Available {
						statusColor = pal.Brand
					}
					ui.Text(c, s.appUpdateStatus).
						FontSize(cds.TextCaption).
						TextColor(statusColor).
						SingleLine()
				}
				if s.appUpdateReady {
					if settingsIconAction(c, pal, "rotate-ccw", "立即重启", cds.ButtonPrimary, a.deps.RelaunchApp == nil) {
						a.relaunchForUpdate()
					}
				} else if s.appUpdate != nil && s.appUpdate.Available && s.appUpdate.Version != "" && (s.appUpdate.Install != nil || s.appUpdate.InstallWithProgress != nil) {
					lbl := "下载并安装 " + appUpdateVersionLabel(s.appUpdate.Version)
					if s.appUpdateInstalling {
						if s.appUpdateProgress != "" {
							lbl = s.appUpdateProgress
						} else {
							lbl = "正在安装…"
						}
					}
					if settingsIconAction(c, pal, "download", lbl, cds.ButtonPrimary, s.appUpdateInstalling) {
						a.installAppUpdate(c)
					}
				}
				checkLbl := "检查更新"
				if s.appUpdateChecking {
					checkLbl = "检查中…"
				}
				if settingsIconAction(c, pal, "refresh", checkLbl, cds.ButtonSecondary, s.appUpdateChecking || s.appUpdateInstalling || a.deps.CheckAppUpdate == nil) {
					a.checkAppUpdate(c, false)
				}
			})
		})
		if s.appUpdate != nil && s.appUpdate.Available && strings.TrimSpace(s.appUpdate.Notes) != "" {
			ui.Box(c).FillWidth().Padding(cds.Space2, cds.Space3).Radius(cds.RadiusBtn).Background(pal.Surface0).Border(1, pal.Border).Children(func() {
				ui.Text(c, strings.TrimSpace(s.appUpdate.Notes)).
					FontSize(cds.TextMicro).
					LineHeight(cds.LineHeightUI).
					TextColor(pal.TextSecondary).
					MaxLines(4).
					Ellipsis("…")
			})
		}
		cds.SettingRow(c, pal, "构建口径", "原生桌面构建", nil)
		logDir := a.deps.LogDir
		if logDir == "" {
			logDir = "不可用"
		}
		cds.SettingRow(c, pal, "日志目录", logDir, nil)
		dataDir := a.deps.Dir
		if dataDir == "" {
			dataDir = "不可用"
		}
		cds.SettingRow(c, pal, "数据目录", dataDir, nil)
		cds.SettingRow(c, pal, "开源与第三方", "使用开源组件；许可及版权归原开发者所有。", nil)
	})
}

func (a *App) renderSettingsShortcuts(c *ui.Context, pal cds.Palette) {
	catalog := GlobalShortcutCatalog()
	cds.SettingsSectionWithHelp(c, pal, "快捷键参考", "按 Ctrl+/ 或 F1 可随时打开快捷键速查浮层。", nil, func() {
		if len(catalog) == 0 {
			settingsEmptyState(c, pal, "暂无快捷键配置。", "", nil)
			return
		}
		var lastCat ShortcutScope
		for _, spec := range catalog {
			if spec.Category != lastCat {
				lastCat = spec.Category
				ui.Row(c).FillWidth().Padding(cds.Space2, 0, cds.Space1, 0).AlignItems(ui.Center).Children(func() {
					ui.Text(c, string(spec.Category)).
						FontSize(cds.TextMicro).
						FontWeight(600).
						TextColor(pal.TextMuted).
						SingleLine()
				})
			}
			cds.SettingRow(c, pal, spec.Title, "", func() {
				cds.Badge(c, pal, spec.Keys, cds.ToneNeutral)
				if spec.AltKeys != "" {
					cds.Badge(c, pal, spec.AltKeys, cds.ToneNeutral)
				}
			})
		}
	})
}
