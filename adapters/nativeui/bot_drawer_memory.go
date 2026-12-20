package nativeui

import (
	"context"
	"fmt"
	"github.com/egoist/mygo/ui"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
)

func isEpochMemoryFile(name string) bool {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(name)))
	return strings.HasPrefix(base, "epoch-") || strings.HasPrefix(base, ".epoch")
}

func filterNonEpochHits(hits []indexdb.Hit) []indexdb.Hit {
	if len(hits) == 0 {
		return nil
	}
	out := make([]indexdb.Hit, 0, len(hits))
	for _, h := range hits {
		if isEpochMemoryFile(h.Path) || isEpochMemoryFile(h.Title) {
			continue
		}
		out = append(out, h)
	}
	return out
}

func (a *App) renderMemoryDrawerBody(c *ui.Context, pal cds.Palette) {
	bz, ok := a.activeCompanionEntry()
	if !ok {
		return
	}
	memAvailable := a.deps.Memory != nil
	if memAvailable && (a.bot.memCompanion != bz.Spec.Slug || a.bot.memScopeLoaded != a.bot.memScopeAll || a.bot.memDirty) {
		a.loadMemoryOverview(bz.Spec.Slug)
	}

	// Unified compact top toolbar: search + icon-only memory actions on one clean row.
	if memAvailable {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
			inBox := ui.Row(c).
				Grow(1).
				MinWidth(0).
				Height(cds.ButtonHeightSM).
				PaddingX(8).
				AlignItems(ui.Center).
				Gap(6).
				Radius(cds.RadiusBtn).
				Background(pal.Surface2).
				Border(1, pal.Border)
			var searchIn ui.Element
			inBox.Children(func() {
				cds.IconView(c, "search", cds.IconSizeXS, pal.TextMuted)
				searchIn = ui.TextInputBase(c, &a.bot.memQuery).
					Label("检索记忆关键词").
					Placeholder("搜索记忆…").
					PlaceholderColor(pal.TextMuted).
					FontSize(cds.TextCaption).
					TextColor(pal.TextPrimary).
					Grow(1).
					FocusRing(false)
				if a.bot.memQuery != "" || a.bot.memSearched {
					if a.miniIconAction(c, pal, "close", "清除搜索", false).Clicked() {
						a.clearBotRecall()
					}
				}
			})
			if searchIn.Submitted() && !a.bot.memSearching {
				a.runMemoryRecall(bz.Spec.Slug)
			}
			ui.Row(c).AlignItems(ui.Center).Gap(2).Shrink(0).Children(func() {
				if a.miniIconAction(c, pal, "refresh", "刷新记忆", false).Clicked() {
					a.loadMemoryOverview(bz.Spec.Slug)
				}
				pruneBtn := a.miniIconAction(c, pal, "sliders", "整理去重", false).Disabled(a.bot.memPruning)
				if !a.bot.memPruning && pruneBtn.Clicked() {
					a.pruneCompanionMemory(bz.Spec.Slug)
				}
				expBtn := a.miniIconAction(c, pal, "download", "导出记忆 ZIP", false).Disabled(a.bot.memExporting)
				if !a.bot.memExporting && expBtn.Clicked() {
					a.exportMemoryZIP(bz.Spec.Slug)
				}
			})
		})
	}

	if a.bot.memErr != "" {
		cds.BoundedStatusBanner(c, pal, a.bot.memErr, cds.ToneDanger, 100)
	}

	// Recall results (shown only when user searched)
	if memAvailable && a.bot.memSearched {
		cds.Divider(c, pal)
		topics := filterNonEpochHits(a.bot.memRecall.Topics)
		messages := a.bot.memRecall.Messages
		if a.bot.memSearching {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				cds.Spinner(c, pal, cds.IconSizeXS, pal.Brand)
				ui.Text(c, "检索中…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
			})
		} else if len(topics) == 0 && len(messages) == 0 {
			ui.Text(c, "无匹配条目").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
		} else {
			ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
				if len(topics) > 0 {
					ui.Text(c, fmt.Sprintf("主题 · %d", len(topics))).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
					for i, hit := range topics {
						c.Key("mem-topic:" + strconv.Itoa(i))
						a.renderMemoryHitCard(c, pal, hit, true)
					}
				}
				if len(messages) > 0 {
					ui.Text(c, fmt.Sprintf("消息 · %d", len(messages))).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
					for i, hit := range messages {
						c.Key("mem-msg:" + strconv.Itoa(i))
						a.renderMemoryHitCard(c, pal, hit, false)
					}
				}
			})
		}
		return
	}

	// Uniform accordion stack inside a single CDS card: 人设正文 + 长期记忆 + 主题文件 + 全局用户偏好 + 统计与近期变更
	cds.SettingsTableCard(c, pal, func() {
		soulMeta := "未设定"
		if strings.TrimSpace(a.bot.personaText) != "" {
			soulMeta = "已设定"
		}
		renderDrawerDisclosure(c, pal, "soul-editor", "人设正文", soulMeta, &a.bot.soulEditorExpanded, nil, func() {
			a.renderSoulWorkspaceCard(c, pal, bz)
		})

		if !memAvailable {
			return
		}

		if a.bot.memLoading {
			ui.Row(c).Padding(8, 0).AlignItems(ui.Center).Gap(6).Children(func() {
				cds.Spinner(c, pal, cds.IconSizeXS, pal.Brand)
				ui.Text(c, "加载中…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
			})
			return
		}

		companionDir := ""
		if bz.PersonaPath != "" {
			companionDir = filepath.Dir(bz.PersonaPath)
		} else if root := a.companionRootDir(); root != "" {
			companionDir = filepath.Join(root, bz.Spec.Slug)
		}
		memPath := ""
		if companionDir != "" {
			memPath = filepath.Join(companionDir, "MEMORY.md")
		}
		userPath := ""
		if a.deps.Dir != "" {
			userPath = filepath.Join(a.deps.Dir, "USER.md")
		}

		memTrim := strings.TrimSpace(a.bot.memSnapshot.Memory)
		memMeta := "空"
		if a.bot.memStats.MemoryEntries > 0 {
			memMeta = fmt.Sprintf("%d 条", a.bot.memStats.MemoryEntries)
		} else if memTrim != "" {
			memMeta = "已记录"
		}
		renderDrawerDisclosure(c, pal, "mem-long", "长期记忆", memMeta, &a.bot.memBodyExpanded, func() {
			if memPath != "" {
				if a.miniIconAction(c, pal, "edit", "伙伴长期记忆", false).Clicked() {
					a.openMemoryDoc(memPath, "MEMORY.md", true)
				}
			}
		}, func() {
			a.renderMemorySnippetBox(c, pal, memTrim, "空")
		})

		visibleIdx := make([]int, 0, len(a.bot.memTopics))
		for i := range a.bot.memTopics {
			if !isEpochMemoryFile(a.bot.memTopics[i].Name) && !isEpochMemoryFile(a.bot.memTopics[i].Path) {
				visibleIdx = append(visibleIdx, i)
			}
		}
		topicMeta := "0 个"
		if len(visibleIdx) > 0 {
			topicMeta = fmt.Sprintf("%d 个", len(visibleIdx))
		}
		topicsOpen := a.isDrawerTopicsExpanded(bz.Spec.Slug, len(visibleIdx) > 0)
		renderDrawerDisclosure(c, pal, "mem-topics", "主题文件", topicMeta, &topicsOpen, nil, func() {
			if len(visibleIdx) == 0 {
				a.renderMemorySnippetBox(c, pal, "", "暂无主题文件。")
			} else {
				ui.Column(c).FillWidth().Gap(4).Padding(2, 0, 2, 8).Children(func() {
					for _, i := range visibleIdx {
						tf := &a.bot.memTopics[i]
						topicPath := tf.Path
						if topicPath == "" && companionDir != "" {
							topicPath = filepath.Join(companionDir, "topics", tf.Name)
						}
						displayLabel := tf.Name
						c.Key("topic-file:" + tf.CompanionSlug + ":" + tf.Name)
						ui.Column(c).FillWidth().Gap(4).Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(2).Children(func() {
								hdr := ui.ButtonBase(c).
									Grow(1).
									MinWidth(0).
									Height(26).
									Padding(0, 4).
									Radius(cds.RadiusBtnXS).
									Justify(ui.Start).
									AlignItems(ui.Center).
									Gap(6).
									Label(displayLabel)
								bg := ui.Transparent
								if hdr.Hovered() {
									bg = pal.SurfaceHover
								}
								hdr.Background(bg).Children(func() {
									chev := "chevron-right"
									if tf.Expanded {
										chev = "chevron-down"
									}
									cds.IconView(c, chev, cds.IconSizeXS, pal.TextMuted)
									ui.Text(c, displayLabel).
										FontSize(cds.TextCaption).
										FontWeight(500).
										TextColor(pal.TextPrimary).
										SingleLine().
										Grow(1).
										MinWidth(0)
								})
								if hdr.Clicked() {
									tf.Expanded = !tf.Expanded
								}
								if topicPath != "" && a.miniIconAction(c, pal, "edit", "预览或编辑 "+tf.Name, false).Clicked() {
									a.openMemoryDoc(topicPath, displayLabel, true)
								}
								slug := strings.TrimSuffix(tf.Name, filepath.Ext(tf.Name))
								topicKey := bz.Spec.Slug + "\x00" + slug
								topicDeleting := a.bot.memDeletingTopics[topicKey]
								delBtn := a.miniIconAction(c, pal, "trash", "删除主题 "+tf.Name, true).Disabled(topicDeleting)
								if !topicDeleting && delBtn.Clicked() {
									a.deleteCompanionTopic(bz.Spec.Slug, slug, tf.Name)
								}
							})
							if tf.Expanded {
								a.renderMemorySnippetBox(c, pal, strings.TrimSpace(tf.Content), "（空文件）")
							}
						})
					}
				})
			}
		})
		a.setDrawerTopicsExpanded(bz.Spec.Slug, topicsOpen)

		userTrim := strings.TrimSpace(a.bot.memSnapshot.User)
		userMeta := "空"
		if a.bot.memStats.UserEntries > 0 {
			userMeta = fmt.Sprintf("%d 条", a.bot.memStats.UserEntries)
		} else if userTrim != "" {
			userMeta = "已记录"
		}
		renderDrawerDisclosure(c, pal, "mem-user", "全局用户偏好", userMeta, &a.bot.memUserExpanded, func() {
			if userPath != "" {
				if a.miniIconAction(c, pal, "edit", "编辑全局用户偏好", false).Clicked() {
					a.openMemoryDoc(userPath, "USER.md", true)
				}
			}
		}, func() {
			a.renderMemorySnippetBox(c, pal, userTrim, "尚未记录全局用户偏好。")
		})

		hasStats := a.bot.memStats.Companion != "" || a.bot.memStats.MemoryBytes > 0 || a.bot.memStats.UserBytes > 0 || a.bot.memStats.TopicCount > 0
		metaLabel := "空"
		if len(a.bot.memChanges) > 0 {
			metaLabel = fmt.Sprintf("%d 条变更", len(a.bot.memChanges))
		} else if hasStats {
			metaLabel = "已记录"
		}
		renderDrawerDisclosure(c, pal, "mem-meta", "统计与近期变更", metaLabel, &a.bot.memMetaExpanded, nil, func() {
			ui.Column(c).FillWidth().Gap(cds.Space2).Padding(cds.Space1, 0, 0, 0).Children(func() {
				if hasStats {
					a.renderMemoryStatsStrip(c, pal, a.bot.memStats)
				}
				if len(a.bot.memChanges) > 0 {
					a.renderRecentMemoryChanges(c, pal, a.bot.memChanges)
				}
				if !hasStats && len(a.bot.memChanges) == 0 {
					a.renderMemorySnippetBox(c, pal, "", "暂无统计与近期变更记录。")
				}
			})
		})
	})
}

func (a *App) renderMemorySnippetBox(c *ui.Context, pal cds.Palette, text, emptyHint string) {
	ui.Box(c).
		FillWidth().
		Padding(cds.Space2, cds.Space3).
		Radius(cds.RadiusBtn).
		Background(pal.Surface0).
		Border(1, pal.Border).
		Children(func() {
			if text == "" {
				ui.Text(c, emptyHint).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
				return
			}
			ui.Text(c, text).
				FontSize(cds.TextCaption).
				LineHeight(cds.LineHeightBody).
				TextColor(pal.TextSecondary).
				Selectable()
		})
}

func (a *App) renderMemoryStatsStrip(c *ui.Context, pal cds.Palette, st memory.CompanionStats) {
	if st.Companion == "" && st.MemoryBytes == 0 && st.UserBytes == 0 && st.TopicCount == 0 {
		return
	}
	cds.SurfaceCard(c, pal, cds.RadiusPanel).
		FillWidth().
		Padding(cds.Space2, cds.Space3).
		Gap(cds.Space2).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
				renderMemoryMetric(c, pal, "长期记忆", fmt.Sprintf("%d 条 · %s", st.MemoryEntries, formatByteSize(st.MemoryBytes)))
				renderMemoryMetric(c, pal, "用户偏好", fmt.Sprintf("%d 条 · %s", st.UserEntries, formatByteSize(st.UserBytes)))
				renderMemoryMetric(c, pal, "主题档案", fmt.Sprintf("%d 个", st.TopicCount))
			})
		})
}

func renderMemoryMetric(c *ui.Context, pal cds.Palette, label, val string) {
	ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
		ui.Text(c, label).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
		ui.Text(c, val).Font(cds.FontMono).FontSize(cds.TextMicro).FontWeight(600).TextColor(pal.TextPrimary).SingleLine()
	})
}

func formatByteSize(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	return fmt.Sprintf("%.1fKB", float64(n)/1024)
}

func (a *App) renderRecentMemoryChanges(c *ui.Context, pal cds.Palette, changes []memory.ChangeRecord) {
	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "近期记忆变更").FontSize(cds.TextCaption).FontWeight(600).TextColor(pal.TextSecondary)
			cds.Badge(c, pal, strconv.Itoa(len(changes)), cds.ToneNeutral)
		})
		cds.SurfaceCard(c, pal, cds.RadiusPanel).
			FillWidth().
			Padding(cds.Space2, cds.Space3).
			Gap(6).
			Children(func() {
				for i, ch := range changes {
					c.Key("mem-chg:" + strconv.Itoa(i))
					if i > 0 {
						cds.Divider(c, pal)
					}
					actionLabel := "写入"
					tone := cds.ToneBrand
					switch ch.Action {
					case "forget":
						actionLabel = "遗忘"
						tone = cds.ToneWarning
					case "prune":
						actionLabel = "整理"
						tone = cds.ToneNeutral
					}
					srcLabel := "手动"
					switch ch.Source {
					case "auto_flush":
						srcLabel = "自动沉淀"
					case "tool":
						srcLabel = "工具写入"
					}
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							cds.Badge(c, pal, actionLabel, tone)
							ui.Text(c, srcLabel).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
						})
						if !ch.At.IsZero() {
							ui.Text(c, ch.At.Local().Format("01-02 15:04")).Font(cds.FontMono).FontSize(cds.TextMicro).TextColor(pal.TextMuted).SingleLine()
						}
					})
					if preview := strings.TrimSpace(ch.Preview); preview != "" {
						ui.Text(c, firstLinePreview(preview, 96)).FontSize(cds.TextMicro).TextColor(pal.TextSecondary).SingleLine()
					}
				}
			})
	})
}

func (a *App) pruneCompanionMemory(slug string) {
	if slug == "" || a.deps.Memory == nil || a.bot.memPruning || a.bot.deletingCompanions[slug] {
		return
	}
	memSvc := a.deps.Memory
	applyResult := func(removed int, err error) {
		a.bot.memPruning = false
		if a.bot.deletingCompanions[slug] {
			return
		}
		if err != nil {
			a.Notify("整理记忆失败：" + localizeBackendError(err))
			return
		}
		a.bot.memDirty = true
		if a.bot.activeCompanion == slug || a.bot.memCompanion == slug {
			a.loadMemoryOverview(slug)
		}
		if removed > 0 {
			a.Notify(fmt.Sprintf("已整理记忆，清理 %d 条重复项", removed))
		} else {
			a.Notify("长期记忆已整洁，无需清理")
		}
	}
	if !a.hasLiveWindow() {
		removed, err := memSvc.PruneMemory(slug, memory.TargetCompanion)
		applyResult(removed, err)
		return
	}
	a.bot.memPruning = true
	a.bot.pendingCompanions[slug]++
	go func() {
		removed, err := memSvc.PruneMemory(slug, memory.TargetCompanion)
		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			applyResult(removed, err)
		})
	}()
}

func (a *App) deleteCompanionTopic(companionSlug, topicSlug, fileName string) {
	if companionSlug == "" || topicSlug == "" || a.deps.Memory == nil || a.bot.deletingCompanions[companionSlug] {
		return
	}
	topicKey := companionSlug + "\x00" + topicSlug
	if a.bot.memDeletingTopics[topicKey] {
		return
	}
	memSvc := a.deps.Memory
	applyResult := func(err error) {
		delete(a.bot.memDeletingTopics, topicKey)
		if a.bot.deletingCompanions[companionSlug] {
			return
		}
		if err != nil {
			a.Notify("删除主题失败：" + localizeBackendError(err))
			return
		}
		a.bot.memDirty = true
		if a.bot.activeCompanion == companionSlug || a.bot.memCompanion == companionSlug {
			a.loadMemoryOverview(companionSlug)
		}
		a.Notify("已删除主题「" + fileName + "」")
	}
	if !a.hasLiveWindow() {
		err := memSvc.DeleteTopic(companionSlug, topicSlug)
		applyResult(err)
		return
	}
	if a.bot.memDeletingTopics == nil {
		a.bot.memDeletingTopics = make(map[string]bool)
	}
	a.bot.memDeletingTopics[topicKey] = true
	a.bot.pendingCompanions[companionSlug]++
	go func() {
		err := memSvc.DeleteTopic(companionSlug, topicSlug)
		a.postBotUI(func() {
			a.bot.pendingCompanions[companionSlug]--
			applyResult(err)
		})
	}()
}

func formatRecalledTopicLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "未命名主题"
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "epoch-") {
		rest := strings.TrimPrefix(s[len("epoch-"):], "-")
		runes := []rune(rest)
		if len(runes) > 8 {
			rest = string(runes[:8])
		}
		if rest != "" {
			return "历史归档 · " + rest
		}
		return "历史归档"
	}
	return firstLinePreview(s, 22)
}

func (a *App) compactActiveSession(slug, tabID string) {
	if a.deps.Tangma == nil || tabID == "" || a.bot.memCompacting {
		return
	}
	a.bot.memCompacting = true
	svc := a.deps.Tangma
	go func() {
		err := svc.CompactSession(context.Background(), tabID, nil)
		flushed := svc.ContextHealth(tabID).LastFlushCount
		a.postBotUI(func() {
			a.bot.memCompacting = false
			if err != nil {
				a.Notify("整理上下文失败：" + localizeBackendError(err))
				return
			}
			a.bot.memDirty = true
			a.loadMemoryOverview(slug)
			if flushed > 0 {
				a.Notify(fmt.Sprintf("已整理上下文并沉淀 %d 条长期记忆", flushed))
			} else {
				a.Notify("上下文已整理完成")
			}
		})
	}()
}

func (a *App) renderMemoryHitCard(c *ui.Context, pal cds.Palette, hit indexdb.Hit, isTopic bool) {
	title := hit.Title
	if title == "" {
		if isTopic {
			title = filepath.Base(hit.Path)
		} else {
			title = localizeRole(hit.Role)
		}
	}
	editable := strings.EqualFold(filepath.Ext(hit.Path), ".md")
	icon := "external"
	if editable {
		icon = "edit"
	}
	cds.SurfaceCard(c, pal, cds.RadiusPanel).
		FillWidth().
		Padding(cds.Space2, cds.Space3).
		Gap(cds.Space1).
		Children(func() {
			hdr := ui.ButtonBase(c).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(cds.Space1).
				Radius(cds.RadiusBtnXS).
				Padding(2, 4).
				Label(title)
			bg := ui.Transparent
			if hit.Path != "" && hdr.Hovered() {
				bg = pal.SurfaceHover
			}
			hdr.Background(bg)
			hdr.Children(func() {
				ui.Text(c, title).
					FontSize(cds.TextCaption).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					SingleLine().
					Grow(1).
					MinWidth(0)
				if hit.CompanionID != "" {
					cds.Chip(c, pal, hit.CompanionID, cds.ToneNeutral)
				}
				if hit.Path != "" {
					cds.IconView(c, icon, cds.IconSizeXS, pal.TextMuted)
				}
			})
			if hit.Path != "" && hdr.Clicked() {
				a.openMemoryDoc(hit.Path, title, editable)
			}
			if hit.Preview != "" {
				ui.Text(c, hit.Preview).
					FontSize(cds.TextCaption).
					LineHeight(cds.LineHeightTight).
					TextColor(pal.TextSecondary).
					Selectable()
			}
		})
}

func (a *App) renderMemorySectionCard(c *ui.Context, pal cds.Palette, title, content, emptyHint, docPath, docTitle string, editable bool) {
	cds.SurfaceCard(c, pal, cds.RadiusPanel).
		FillWidth().
		Padding(cds.Space3).
		Gap(cds.Space2).
		Children(func() {
			hdr := ui.ButtonBase(c).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(cds.Space1).
				Radius(cds.RadiusBtnXS).
				Padding(2, 4).
				Label(title)
			bg := ui.Transparent
			if docPath != "" && hdr.Hovered() {
				bg = pal.SurfaceHover
			}
			hdr.Background(bg)
			hdr.Children(func() {
				ui.Text(c, title).
					FontSize(cds.TextCaption).
					FontWeight(600).
					TextColor(pal.TextPrimary).
					SingleLine().
					Grow(1).
					MinWidth(0)
				if docPath != "" {
					cds.IconView(c, "edit", cds.IconSizeXS, pal.TextMuted)
				}
			})
			if docPath != "" && hdr.Clicked() {
				a.openMemoryDoc(docPath, docTitle, editable)
			}
			trimmed := strings.TrimSpace(content)
			if trimmed == "" {
				ui.Text(c, emptyHint).
					FontSize(cds.TextCaption).
					TextColor(pal.TextMuted)
			} else {
				ui.Text(c, trimmed).
					FontSize(cds.TextCaption).
					LineHeight(cds.LineHeightBody).
					TextColor(pal.TextSecondary).
					Selectable()
			}
		})
}

func (a *App) openMemoryDoc(path, title string, editable bool) {
	a.bot.docTitle = title
	a.bot.docPath = path
	a.bot.docEditable = editable && strings.EqualFold(filepath.Ext(path), ".md")
	a.bot.docErr = ""
	a.bot.docContent = ""
	a.bot.docSaving = false
	a.bot.docGen++
	gen := a.bot.docGen
	if path == "" {
		a.bot.docLoading = false
		a.bot.docErr = "文档路径不可用"
		a.bot.docOpen = true
		return
	}
	isEditable := a.bot.docEditable
	applyRead := func(data []byte, err error) {
		a.bot.docLoading = false
		if err != nil {
			if os.IsNotExist(err) && isEditable {
				a.bot.docContent = ""
			} else {
				a.bot.docContent = ""
				a.bot.docErr = "读取文档失败：" + err.Error()
			}
		} else {
			a.bot.docContent = string(data)
		}
	}
	a.bot.docOpen = true
	if !a.hasLiveWindow() {
		a.bot.docLoading = false
		data, err := os.ReadFile(path)
		applyRead(data, err)
		return
	}
	a.bot.docLoading = true
	go func() {
		data, err := os.ReadFile(path)
		a.postBotUI(func() {
			if !a.bot.docOpen || a.bot.docGen != gen || a.bot.docPath != path {
				return
			}
			applyRead(data, err)
		})
	}()
}

func (a *App) saveBotDocModal(title string) {
	if a.bot.docLoading || a.bot.docSaving {
		return
	}
	docPath := a.bot.docPath
	if docPath == "" {
		a.bot.docErr = "文档路径不可用"
		return
	}
	content := a.bot.docContent
	userDocPath := filepath.Join(a.deps.Dir, "USER.md")
	isUserDoc := docPath == userDocPath
	activeSlug := a.bot.activeCompanion
	a.bot.docGen++
	gen := a.bot.docGen

	writeDoc := func() error {
		if err := os.MkdirAll(filepath.Dir(docPath), 0o700); err != nil {
			return fmt.Errorf("创建目录失败：%w", err)
		}
		if err := writeFileAtomic0600(docPath, []byte(content)); err != nil {
			return fmt.Errorf("保存文档失败：%w", err)
		}
		return nil
	}
	applySave := func(err error) {
		a.bot.docSaving = false
		if err != nil {
			if a.bot.docOpen && a.bot.docPath == docPath && a.bot.docGen == gen {
				a.bot.docErr = err.Error()
			} else {
				a.Notify(err.Error())
			}
			return
		}
		if isUserDoc {
			a.settings.instructions = content
			a.settings.savedInstructions = content
		}
		if a.bot.docOpen && a.bot.docPath == docPath && a.bot.docGen == gen {
			a.bot.docErr = ""
			a.bot.docOpen = false
		}
		a.Notify("已保存文档：" + title)
		if activeSlug != "" && a.bot.activeCompanion == activeSlug {
			a.loadMemoryOverview(activeSlug)
			if a.bot.memSearched && strings.TrimSpace(a.bot.memQuery) != "" {
				a.runMemoryRecall(activeSlug)
			}
		}
	}

	if !a.hasLiveWindow() {
		applySave(writeDoc())
		return
	}
	a.bot.docSaving = true
	a.bot.docErr = ""
	go func() {
		err := writeDoc()
		a.postBotUI(func() {
			applySave(err)
		})
	}()
}

func (a *App) renderBotDocModal(c *ui.Context, pal cds.Palette) {
	if !a.bot.docOpen {
		return
	}
	title := a.bot.docTitle
	if title == "" {
		title = filepath.Base(a.bot.docPath)
	}
	if title == "" {
		title = "记忆文档"
	}
	cds.ModalShellSized(c, pal, &a.bot.docOpen, title, 640, 0, func() {
		if a.bot.docPath != "" {
			ui.Text(c, a.bot.docPath).
				Font(cds.FontMono).
				FontSize(cds.TextMicro).
				TextColor(pal.TextMuted).
				FillWidth().
				MinWidth(0).
				Selectable()
		}
		if a.bot.docErr != "" {
			cds.BoundedStatusBanner(c, pal, a.bot.docErr, cds.ToneDanger, 100)
		}
		if a.bot.docLoading {
			ui.Row(c).FillWidth().Padding(cds.Space4, 0).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
				cds.Spinner(c, pal, cds.IconSizeSM, pal.Brand)
				ui.Text(c, "正在读取文档…").FontSize(cds.TextCaption).TextColor(pal.TextMuted)
			})
		} else if a.bot.docEditable {
			_, winH := c.Size()
			editMaxH := float32(420)
			if winH > 0 {
				editMaxH = max(140, winH-240)
			}
			ui.Scroll(c).
				FillWidth().
				MaxHeight(editMaxH).
				Shrink(1).
				MinHeight(0).
				MinWidth(0).
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusBtn).
				Background(pal.Surface0).
				Border(1, pal.Border).
				Children(func() {
					ui.TextAreaBase(c, &a.bot.docContent).
						Label("文档正文").
						Placeholder("输入 Markdown 内容...").
						PlaceholderColor(pal.TextMuted).
						FillWidth().
						Lines(14, 22).
						Font(cds.FontMono).
						FontSize(cds.TextCaption).
						TextColor(pal.TextPrimary).
						FocusRing(false)
				})
		} else {
			_, winH := c.Size()
			maxH := float32(420)
			if winH > 0 {
				maxH = min(float32(420), max(160, winH-240))
			}
			ui.Scroll(c).
				FillWidth().
				MaxHeight(maxH).
				Shrink(1).
				MinHeight(0).
				MinWidth(0).
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusBtn).
				Background(pal.Surface0).
				Border(1, pal.Border).
				Children(func() {
					text := a.bot.docContent
					if strings.TrimSpace(text) == "" {
						text = "（空文件）"
					}
					ui.Text(c, text).
						Font(cds.FontMono).
						FontSize(cds.TextCaption).
						LineHeight(cds.LineHeightBody).
						TextColor(pal.TextSecondary).
						FillWidth().
						MinWidth(0).
						Selectable()
				})
		}

		ui.Row(c).FillWidth().Shrink(0).Justify(ui.End).Gap(cds.Space2).Margin(cds.Space2, 0, 0, 0).Children(func() {
			copyDisabled := a.bot.docLoading
			if cds.IconAction(c, pal, "copy", "复制", cds.ButtonSecondary, cds.ButtonMD).Disabled(copyDisabled).Clicked() && !copyDisabled {
				c.WriteClipboard(a.bot.docContent)
				a.Notify("已复制到剪贴板")
			}
			if a.bot.docEditable {
				saveLabel := "保存"
				if a.bot.docSaving {
					saveLabel = "保存中…"
				}
				saveDisabled := a.bot.docLoading || a.bot.docSaving
				if cds.IconAction(c, pal, "save", saveLabel, cds.ButtonPrimary, cds.ButtonMD).Disabled(saveDisabled).Clicked() && !saveDisabled {
					a.saveBotDocModal(title)
				}
			}
			if cds.IconAction(c, pal, "close", "关闭", cds.ButtonGhost, cds.ButtonMD).Clicked() {
				a.bot.docOpen = false
			}
		})
	})
}

func (a *App) clearBotRecall() {
	a.bot.memRecallGen++
	a.bot.memSearching, a.bot.memSearched = false, false
	a.bot.memRecall = memory.RecallResult{}
	a.bot.memQuery, a.bot.memErr = "", ""
}

func (a *App) loadMemoryOverview(slug string) {
	if slug == "" || a.deps.Memory == nil || a.bot.deletingCompanions[slug] {
		return
	}
	scopeAll := a.bot.memScopeAll
	if a.bot.memCompanion != slug {
		a.clearBotRecall()
		a.bot.memSnapshot = memory.Snapshot{}
		a.bot.memAllDocs = nil
		a.bot.memTopics = nil
	}
	a.bot.memCompanion = slug
	a.bot.memScopeLoaded = scopeAll
	a.bot.memDirty = false
	a.bot.memLoading = true
	a.bot.memErr = ""
	a.bot.memOverviewGen++
	gen := a.bot.memOverviewGen
	a.bot.pendingCompanions[slug]++
	memSvc := a.deps.Memory
	root := a.companionRootDir()
	type companionRef struct {
		slug string
		name string
		dir  string
	}
	var refs []companionRef
	if scopeAll {
		for _, bz := range a.bot.companions {
			dir := ""
			if bz.PersonaPath != "" {
				dir = filepath.Dir(bz.PersonaPath)
			} else if root != "" {
				dir = filepath.Join(root, bz.Spec.Slug)
			}
			refs = append(refs, companionRef{slug: bz.Spec.Slug, name: bz.DisplayName, dir: dir})
		}
	} else if root != "" {
		refs = append(refs, companionRef{slug: slug, dir: filepath.Join(root, slug)})
	}

	readTopics := func(ref companionRef) []botTopicFile {
		if ref.dir == "" {
			return nil
		}
		topicDir := filepath.Join(ref.dir, "topics")
		entries, readErr := os.ReadDir(topicDir)
		if readErr != nil {
			return nil
		}
		var out []botTopicFile
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") || isEpochMemoryFile(e.Name()) {
				continue
			}
			full := filepath.Join(topicDir, e.Name())
			data, fErr := os.ReadFile(full)
			if fErr != nil {
				continue
			}
			out = append(out, botTopicFile{
				CompanionSlug: ref.slug,
				CompanionName: ref.name,
				Path:      full,
				Name:      e.Name(),
				Content:   string(data),
			})
		}
		return out
	}

	go func() {
		sess, err := memSvc.StartSession(slug, memory.SessionKindCompanion, "main.jsonl")
		if err != nil {
			a.postBotUI(func() {
				a.bot.pendingCompanions[slug]--
				if a.bot.memOverviewGen != gen {
					return
				}
				a.bot.memLoading = false
				a.bot.memErr = "加载记忆快照失败：" + localizeBackendError(err)
			})
			return
		}
		snap := sess.FrozenSnapshot()
		stats, _ := memSvc.Stats(slug)
		changes, _ := memSvc.RecentChanges(slug, 6)
		var allDocs []botMemoryDoc
		var topics []botTopicFile
		for _, ref := range refs {
			if scopeAll && ref.dir != "" {
				memPath := filepath.Join(ref.dir, "MEMORY.md")
				content := ""
				if data, rErr := os.ReadFile(memPath); rErr == nil {
					content = string(data)
				}
				allDocs = append(allDocs, botMemoryDoc{
					CompanionSlug:   ref.slug,
					DisplayName: ref.name,
					Path:        memPath,
					Content:     content,
				})
			}
			topics = append(topics, readTopics(ref)...)
		}
		sort.Slice(topics, func(i, j int) bool {
			if topics[i].CompanionSlug != topics[j].CompanionSlug {
				return topics[i].CompanionSlug < topics[j].CompanionSlug
			}
			return topics[i].Name < topics[j].Name
		})

		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			if a.bot.memOverviewGen != gen {
				return
			}
			a.bot.memLoading = false
			a.bot.memSnapshot = snap
			a.bot.memStats = stats
			a.bot.memChanges = changes
			a.bot.memAllDocs = allDocs
			a.bot.memTopics = topics
		})
	}()
}

func (a *App) runMemoryRecall(slug string) {
	if slug == "" || a.deps.Memory == nil || a.bot.deletingCompanions[slug] {
		return
	}
	keyword := strings.TrimSpace(a.bot.memQuery)
	if keyword == "" {
		a.bot.memErr = "请输入检索关键词"
		return
	}
	scope := memory.ScopeCurrentCompanion
	if a.bot.memScopeAll {
		scope = memory.ScopeAll
	}

	a.bot.memSearching = true
	a.bot.memSearched = true
	a.bot.memErr = ""
	a.bot.memRecall = memory.RecallResult{}
	a.bot.memRecallGen++
	gen := a.bot.memRecallGen
	a.bot.pendingCompanions[slug]++
	memSvc := a.deps.Memory

	go func() {
		sess, err := memSvc.StartSession(slug, memory.SessionKindCompanion, "main.jsonl")
		if err != nil {
			a.postBotUI(func() {
				a.bot.pendingCompanions[slug]--
				if a.bot.memRecallGen != gen {
					return
				}
				a.bot.memSearching = false
				a.bot.memErr = "打开记忆会话失败：" + localizeBackendError(err)
			})
			return
		}
		res, recallErr := sess.Recall(context.Background(), memory.RecallRequest{
			Keyword: keyword,
			Scope:   scope,
			Limit:   20,
		})
		a.postBotUI(func() {
			a.bot.pendingCompanions[slug]--
			if a.bot.memRecallGen != gen {
				return
			}
			a.bot.memSearching = false
			if recallErr != nil {
				a.bot.memErr = "记忆检索失败：" + localizeBackendError(recallErr)
				return
			}
			a.bot.memRecall = res
		})
	}()
}

func (a *App) exportMemoryZIP(slug string) {
	if slug == "" || a.deps.Memory == nil || a.bot.memExporting || a.bot.deletingCompanions[slug] {
		return
	}
	if a.deps.PickSavePath == nil {
		a.Notify("当前环境不支持文件保存对话框")
		return
	}
	a.bot.memExporting = true
	memSvc := a.deps.Memory
	pick := a.deps.PickSavePath
	defaultName := fmt.Sprintf("糖包记忆-%s.zip", slug)

	go func() {
		savePath, err := pick(defaultName)
		if err != nil {
			a.postBotUI(func() {
				a.bot.memExporting = false
				a.Notify("选择导出路径失败：" + err.Error())
			})
			return
		}
		savePath = strings.TrimSpace(savePath)
		if savePath == "" {
			a.postBotUI(func() {
				a.bot.memExporting = false
			})
			return
		}

		err = writeBotFileAtomic(savePath, func(w io.Writer) error {
			return memSvc.ExportZIP(w, slug)
		})
		a.postBotUI(func() {
			a.bot.memExporting = false
			if err != nil {
				a.Notify("导出记忆压缩包失败：" + localizeBackendError(err))
				return
			}
			a.Notify("已导出记忆包：" + filepath.Base(savePath))
		})
	}()
}
