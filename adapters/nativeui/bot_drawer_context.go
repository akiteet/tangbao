package nativeui

import (
	"fmt"
	"github.com/egoist/mygo/ui"
	"strconv"
	"strings"
	"tangbao/adapters/nativeui/cds"
)

func (a *App) renderContextDrawerBody(c *ui.Context, pal cds.Palette, bz botCompanionEntry) {
	if a.deps.Tangma == nil || a.bot.activeTabID == "" {
		return
	}
	health := a.deps.Tangma.ContextHealth(a.bot.activeTabID)
	bd := health.Breakdown
	if bd.Window <= 0 {
		bd.Window = a.resolveCompanionContextWindow(bz.Spec)
	}

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, "上下文健康度").FontSize(cds.TextCaption).FontWeight(cds.UIWeight(cds.WeightSemibold)).TextColor(pal.TextPrimary)
			pct := 0
			if bd.Window > 0 {
				pct = (bd.TotalTokens * 100) / bd.Window
				if pct > 100 {
					pct = 100
				}
			}
			ui.Text(c, fmt.Sprintf("%d%% · %d / %d", pct, bd.TotalTokens, bd.Window)).
				Font(cds.FontMono).
				FontSize(cds.TextMicro).
				TextColor(pal.TextMuted)
		})
		cds.ContextMeter(c, pal, bd.TotalTokens, bd.Window)
		summaryParts := []string{
			fmt.Sprintf("活跃 %d 条", bd.LiveMessages),
			fmt.Sprintf("已压缩 %d 次", bd.CompactionCount),
		}
		if bd.PinnedFactCount > 0 {
			summaryParts = append(summaryParts, fmt.Sprintf("置顶 %d", bd.PinnedFactCount))
		}
		if health.LastFlushCount > 0 {
			summaryParts = append(summaryParts, fmt.Sprintf("已沉淀 %d 条", health.LastFlushCount))
		}
		ui.Text(c, strings.Join(summaryParts, " · ")).FontSize(cds.TextMicro).TextColor(pal.TextMuted)
	})

	cds.Divider(c, pal)

	ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
		ui.Text(c, "分层上下文构成").FontSize(cds.TextCaption).FontWeight(cds.UIWeight(cds.WeightSemibold)).TextColor(pal.TextPrimary)
		renderContextLayerRow(c, pal, "系统与人设", bd.SystemTokens, bd.TotalTokens, pal.Brand)
		renderContextLayerRow(c, pal, "冻结记忆", bd.MemoryTokens, bd.TotalTokens, pal.Brand.Alpha(0.65))
		renderContextLayerRow(c, pal, "滚动摘要", bd.SummaryTokens, bd.TotalTokens, pal.Warning)
		renderContextLayerRow(c, pal, "近期对话", bd.LiveMessageTokens, bd.TotalTokens, pal.Success)
		renderContextLayerRow(c, pal, "工具输出", bd.LiveToolTokens, bd.TotalTokens, pal.TextMuted)
	})

	if len(health.RecalledTopics) > 0 {
		cds.Divider(c, pal)
		renderDrawerDisclosure(c, pal, "ctx-topics", "本轮动态召回主题", strconv.Itoa(len(health.RecalledTopics)), &a.bot.ctxTopicExpanded, nil, func() {
			ui.Row(c).FillWidth().MinWidth(0).Wrap().Gap(6).Padding(4, 0, 0, 0).Children(func() {
				for i, topic := range health.RecalledTopics {
					c.Key("recalled-topic:" + strconv.Itoa(i))
					cds.Chip(c, pal, formatRecalledTopicLabel(topic), cds.ToneNeutral)
				}
			})
		})
	}

	cds.Divider(c, pal)

	ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
		ui.Text(c, "整理与沉淀").FontSize(cds.TextCaption).FontWeight(cds.UIWeight(cds.WeightSemibold)).TextColor(pal.TextPrimary).Grow(1).MinWidth(0)
		canCompact := health.Active && !health.Busy && !a.bot.memCompacting && bd.TotalMessages > 0
		label := "立即整理"
		if a.bot.memCompacting {
			label = "整理中…"
		}
		if cds.IconButtonSized(c, pal, "sliders", label, cds.ButtonHeightXS, a.bot.memCompacting).Disabled(!canCompact).Clicked() {
			a.compactActiveSession(bz.Spec.Slug, a.bot.activeTabID)
		}
	})
}

func renderContextLayerRow(c *ui.Context, pal cds.Palette, label string, tokens, total int, dotColor ui.Color) {
	pct := 0
	if total > 0 && tokens > 0 {
		pct = (tokens * 100) / total
	}
	ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(6).Grow(1).MinWidth(0).Children(func() {
			ui.Box(c).Size(7, 7).Radius(4).Background(dotColor).Shrink(0)
			ui.Text(c, label).FontSize(cds.TextMicro).TextColor(pal.TextSecondary).SingleLine().Top(cds.OpticalTextOffset(cds.TextMicro))
		})
		ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Shrink(0).Children(func() {
			ui.Row(c).Width(72).Justify(ui.End).AlignItems(ui.Center).Children(func() {
				ui.Text(c, fmt.Sprintf("%d 词元", tokens)).
					Font(cds.FontMono).
					FontSize(cds.TextMicro).
					TextColor(pal.TextPrimary).
					SingleLine().
					Top(cds.OpticalTextOffset(cds.TextMicro))
			})
			ui.Row(c).Width(44).Justify(ui.End).AlignItems(ui.Center).Children(func() {
				ui.Text(c, fmt.Sprintf("(%d%%)", pct)).
					Font(cds.FontMono).
					FontSize(cds.TextMicro).
					TextColor(pal.TextMuted).
					SingleLine().
					Top(cds.OpticalTextOffset(cds.TextMicro))
			})
		})
	})
}
