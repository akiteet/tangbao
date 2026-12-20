package nativeui

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
)

type projectBadgePreset struct {
	label string
	hex   string
}

var projectBadgePalette = []projectBadgePreset{
	{label: "陶土橙", hex: "#c6613f"},
	{label: "深海蓝", hex: "#2563eb"},
	{label: "翡翠绿", hex: "#059669"},
	{label: "鸢尾紫", hex: "#7c3aed"},
	{label: "玫瑰红", hex: "#e11d48"},
	{label: "琥珀金", hex: "#d97706"},
	{label: "青岚蓝", hex: "#0891b2"},
	{label: "靛青", hex: "#4f46e5"},
	{label: "苔绿", hex: "#65a30d"},
	{label: "岩灰", hex: "#52514e"},
}

type codeProjectDisplayModalState struct {
	open        bool
	projectID   string
	projectPath string
	projectName string
	badgeText   string
	badgeColor  string
	hexDraft    string
	err         string
}

func firstBadgeRune(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r, _ := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return ""
	}
	return string(unicode.ToUpper(r))
}

// deriveProjectBadgeText returns the normalized custom initial or derives a
// single uppercase rune from name (skipping leading separators like '_', '-', '.').
func deriveProjectBadgeText(name, custom string) string {
	if c := firstBadgeRune(custom); c != "" {
		return c
	}
	s := strings.TrimSpace(name)
	if s == "" {
		return "?"
	}
	var first rune
	for i, r := range s {
		if i == 0 {
			first = r
		}
		if r == '_' || r == '-' || r == '.' || unicode.IsSpace(r) {
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return string(unicode.ToUpper(r))
		}
	}
	if first == 0 {
		return "?"
	}
	return string(unicode.ToUpper(first))
}

// deriveProjectBadgeColor returns the validated custom badge color or a
// deterministic palette color derived from key.
func deriveProjectBadgeColor(key, custom string) (ui.Color, string) {
	if strings.TrimSpace(custom) != "" {
		if col, norm, ok := cds.ParseAccentHex(custom); ok {
			return col, norm
		}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(key))))
	preset := projectBadgePalette[int(h.Sum32())%len(projectBadgePalette)]
	return ui.Hex(preset.hex), preset.hex
}

func contrastBadgeText(bg ui.Color) ui.Color {
	ch := func(v uint8) float64 {
		s := float64(v) / 255.0
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	lum := 0.2126*ch(bg.R) + 0.7152*ch(bg.G) + 0.0722*ch(bg.B)
	if lum > 0.42 {
		return cds.Gray900
	}
	return cds.Gray0
}

func renderProjectMonogramBadge(
	c *ui.Context,
	name, projPath, badgeText, badgeColor string,
	size float32,
) ui.Element {
	initial := deriveProjectBadgeText(name, badgeText)
	colorKey := projPath
	if strings.TrimSpace(colorKey) == "" {
		colorKey = name
	}
	bg, _ := deriveProjectBadgeColor(colorKey, badgeColor)
	fg := contrastBadgeText(bg)
	fontSize := size * 0.44
	if fontSize < 12 {
		fontSize = 12
	}
	radius := float32(8)
	if size >= 38 {
		radius = 10
	}
	return ui.Box(c).
		Size(size, size).
		Radius(radius).
		Shrink(0).
		Center().
		Background(bg).
		Children(func() {
			ui.Text(c, initial).
				Font(cds.FontSans).
				FontSize(fontSize).
				FontWeight(cds.UIWeight(cds.WeightSemibold)).
				TextColor(fg).
				SingleLine()
		})
}

func (a *App) openProjectDisplayModal(proj ProjectInfo) {
	name := strings.TrimSpace(proj.Name)
	if name == "" {
		name = a.projectDisplayName(proj.Path)
	}
	a.code.displayModal = codeProjectDisplayModalState{
		open:        true,
		projectID:   a.codeProjectIDByPath(proj.Path),
		projectPath: proj.Path,
		projectName: name,
		badgeText:   firstBadgeRune(proj.BadgeText),
		badgeColor:  strings.TrimSpace(proj.BadgeColor),
		hexDraft:    strings.TrimSpace(proj.BadgeColor),
	}
}

func (a *App) applyProjectDisplayLocal(projectID, projPath, badgeText, badgeColor string) {
	for i := range a.code.projects {
		if sameCodePath(a.code.projects[i].Path, projPath) {
			a.code.projects[i].BadgeText = badgeText
			a.code.projects[i].BadgeColor = badgeColor
		}
	}
	for i := range a.code.projectRecords {
		if (projectID != "" && a.code.projectRecords[i].ID == projectID) || sameCodePath(a.code.projectRecords[i].RootPath, projPath) {
			a.code.projectRecords[i].BadgeText = badgeText
			a.code.projectRecords[i].BadgeColor = badgeColor
		}
	}
}

func (a *App) submitProjectDisplayModal() {
	m := &a.code.displayModal
	text := firstBadgeRune(m.badgeText)
	rawColor := strings.TrimSpace(m.hexDraft)
	normColor := ""
	if rawColor != "" {
		_, norm, ok := cds.ParseAccentHex(rawColor)
		if !ok {
			m.err = "请输入有效的 3 位或 6 位十六进制颜色，例如 #2563eb"
			return
		}
		normColor = norm
	}
	m.err = ""

	projectID := m.projectID
	projPath := m.projectPath
	if projectID == "" {
		projectID = a.codeProjectIDByPath(projPath)
	}

	if a.deps.CodeHost != nil && projectID != "" {
		ch := a.deps.CodeHost
		a.runCodeHostAsync(codeHostRPCTimeout, func(ctx context.Context) error {
			return ch.UpdateProjectDisplay(ctx, projectID, text, normColor)
		}, func(err error) {
			if err != nil {
				a.code.displayModal.err = "保存失败：" + err.Error()
				a.Notify("保存项目显示设置失败：" + err.Error())
				return
			}
			a.applyProjectDisplayLocal(projectID, projPath, text, normColor)
			a.code.displayModal.open = false
			a.invalidateCodeUI()
		})
		return
	}

	a.applyProjectDisplayLocal(projectID, projPath, text, normColor)
	m.open = false
	a.invalidateCodeUI()
}

func (a *App) renderProjectDisplayModal(c *ui.Context, pal cds.Palette) {
	m := &a.code.displayModal
	if !m.open {
		return
	}
	autoInitial := deriveProjectBadgeText(m.projectName, "")
	previewColor := strings.TrimSpace(m.hexDraft)
	if previewColor != "" {
		if _, _, ok := cds.ParseAccentHex(previewColor); !ok {
			previewColor = m.badgeColor
		}
	}
	_, activeHex := deriveProjectBadgeColor(m.projectPath, previewColor)

	cds.ModalShellSized(c, pal, &m.open, "项目显示设置", 380, 0, func() {
		ui.Column(c).FillWidth().Gap(cds.Space3).Children(func() {
			// Live preview row
			ui.Row(c).
				FillWidth().
				AlignItems(ui.Center).
				Gap(cds.Space3).
				Padding(cds.Space2, cds.Space3).
				Radius(cds.RadiusBtn).
				Background(pal.Surface0).
				Border(1, pal.Border).
				Children(func() {
					renderProjectMonogramBadge(c, m.projectName, m.projectPath, m.badgeText, previewColor, 40)
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(c, m.projectName).
							Font(cds.FontSans).
							FontSize(cds.TextBody).
							FontWeight(cds.UIWeight(cds.WeightSemibold)).
							TextColor(pal.TextPrimary).
							SingleLine()
						ui.Text(c, "仅在侧栏折叠时显示彩色首字母徽章").
							FontSize(cds.TextMicro).
							TextColor(pal.TextMuted).
							SingleLine()
					})
				})

			// Single-rune initial input
			var initIn ui.Element
			ui.Column(c).FillWidth().Gap(cds.Space1).Children(func() {
				ui.Text(c, "首字母").
					FontSize(cds.TextCaption).
					FontWeight(cds.UIWeight(cds.WeightMedium)).
					TextColor(pal.TextSecondary)
				ui.Row(c).
					FillWidth().
					Height(cds.ButtonHeightMD).
					PaddingX(10).
					AlignItems(ui.Center).
					Radius(cds.RadiusBtn).
					Background(pal.Surface2).
					Border(1, pal.Border).
					Children(func() {
						initIn = ui.TextInputBase(c, &m.badgeText).
							Label("首字母").
							Placeholder("默认：" + autoInitial).
							PlaceholderColor(pal.TextMuted).
							FontSize(cds.TextFootnote).
							TextColor(pal.TextPrimary).
							Grow(1).
							FocusRing(false)
					})
			})
			if initIn.Submitted() {
				a.submitProjectDisplayModal()
			}

			// Curated color swatches
			ui.Column(c).FillWidth().Gap(cds.Space2).Children(func() {
				ui.Text(c, "徽章颜色").
					FontSize(cds.TextCaption).
					FontWeight(cds.UIWeight(cds.WeightMedium)).
					TextColor(pal.TextSecondary)
				ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
					for _, preset := range projectBadgePalette {
						presetCol := ui.Hex(preset.hex)
						selected := strings.EqualFold(activeHex, preset.hex)
						sw := ui.ButtonBase(c).
							Size(26, 26).
							Radius(cds.RadiusPill).
							Background(presetCol).
							Label("颜色 " + preset.label).
							Tooltip(preset.label + " (" + preset.hex + ")").
							Checked(selected)
						if selected {
							sw.Border(2, pal.TextPrimary)
						} else {
							sw.Border(1, pal.BorderStrong)
						}
						cds.InteractiveCursor(sw)
						sw.Children(func() {
							if selected {
								cds.IconView(c, "check", cds.IconSizeXS, contrastBadgeText(presetCol))
							}
						})
						if sw.Clicked() {
							m.badgeColor = preset.hex
							m.hexDraft = preset.hex
							m.err = ""
						}
					}
				})

				var hexIn ui.Element
				ui.Row(c).
					FillWidth().
					Height(cds.ButtonHeightMD).
					PaddingX(10).
					AlignItems(ui.Center).
					Gap(cds.Space2).
					Radius(cds.RadiusBtn).
					Background(pal.Surface2).
					Border(1, pal.Border).
					Children(func() {
						prevCol, _ := deriveProjectBadgeColor(m.projectPath, previewColor)
						ui.Box(c).Size(14, 14).Radius(4).Background(prevCol).Border(1, pal.BorderStrong).Shrink(0)
						hexIn = ui.TextInputBase(c, &m.hexDraft).
							Label("自定义色值").
							Placeholder("留空使用自动配色，例如 #2563eb").
							PlaceholderColor(pal.TextMuted).
							Font(cds.FontMono).
							FontSize(cds.TextCode).
							TextColor(pal.TextPrimary).
							Grow(1).
							FocusRing(false)
					})
				if hexIn.Submitted() {
					a.submitProjectDisplayModal()
				}
			})

			if m.err != "" {
				cds.BoundedStatusBanner(c, pal, m.err, cds.ToneDanger, 80)
			}

			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(cds.Space2).Children(func() {
				if cds.ButtonSized(c, pal, "恢复默认", cds.ButtonGhost, cds.ButtonMD).Clicked() {
					m.badgeText = ""
					m.badgeColor = ""
					m.hexDraft = ""
					m.err = ""
				}
				ui.Row(c).AlignItems(ui.Center).Gap(cds.Space2).Children(func() {
					if cds.ButtonSized(c, pal, "取消", cds.ButtonSecondary, cds.ButtonMD).Clicked() {
						m.open = false
					}
					if cds.ButtonSized(c, pal, "保存", cds.ButtonPrimary, cds.ButtonMD).Clicked() {
						a.submitProjectDisplayModal()
					}
				})
			})
		})
	})
}
