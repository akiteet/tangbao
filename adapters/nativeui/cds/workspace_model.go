package cds

import "github.com/egoist/mygo/ui"

// WorkspaceModelButton renders the compact model selector trigger inside the ADE composer footer.
func WorkspaceModelButton(c *ui.Context, p Palette, label string, disabled bool, brandHints ...string) ui.Element {
	b := ui.ButtonBase(c).
		Height(28).
		Padding(0, 8).
		Radius(RadiusBtnSM).
		AlignItems(ui.Center).
		Gap(6).
		Disabled(disabled).
		Label("选择模型").
		Tooltip("选择模型与思考强度")
	if !disabled {
		if b.Pressed() {
			b.Background(p.SurfacePressed)
		} else if b.Hovered() {
			b.Background(p.SurfaceHover)
		}
	}
	fg := p.TextPrimary
	if disabled {
		fg = p.TextMuted
	}
	b.Children(func() {
		BrandIconWithFallback(c, p, IconSizeSM, "model", p.TextSecondary, fg, brandHints...)
		ui.Text(c, label).
			FontSize(TextCaption).
			FontWeight(500).
			TextColor(fg).
			SingleLine()
		IconView(c, "chevron-down", IconSizeXS, p.TextMuted)
	})
	return b
}
