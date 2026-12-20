package nativeui

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
)

func selectedPassage(parts []ui.SelectedText) string {
	lines := make([]string, 0, len(parts))
	for _, part := range parts {
		r := []rune(part.Text)
		start := min(max(part.Start, 0), len(r))
		end := min(max(part.End, start), len(r))
		lines = append(lines, string(r[start:end]))
	}
	return strings.Join(lines, "\n")
}

type draftQuotes []string

func (q draftQuotes) message(body string) string {
	var parts []string
	for _, passage := range q {
		parts = append(parts, "> "+strings.ReplaceAll(passage, "\n", "\n> "))
	}
	if body != "" {
		parts = append(parts, body)
	}
	return strings.Join(parts, "\n\n")
}

func (q *draftQuotes) render(c *ui.Context, pal cds.Palette) {
	if len(*q) == 0 {
		return
	}
	removeIdx := -1
	ui.Row(c).
		FillWidth().
		Wrap().
		AlignItems(ui.Center).
		Gap(6).
		Children(func() {
			for i, text := range *q {
				c.Key("quote:" + strconv.Itoa(i))
				preview := strings.Join(strings.Fields(text), " ")
				ui.Row(c).
					AlignItems(ui.Center).
					Gap(6).
					Tooltip(text).
					Children(func() {
						ui.Box(c).
							Width(2.5).
							Height(14).
							Radius(1.25).
							Background(pal.Brand.Alpha(0.65)).
							Shrink(0)
						ui.Text(c, preview).
							Font(cds.FontSans).
							FontSize(cds.TextConversation).
							LineHeight(cds.LineHeightUI).
							TextColor(pal.TextSecondary).
							SingleLine().
							Ellipsis("…").
							MaxWidth(260)
						btn := ui.ButtonBase(c).
							Size(16, 16).
							Radius(cds.RadiusBtnXS).
							Shrink(0).
							Center().
							KeepFocus().
							Label("移除引用").
							Tooltip("移除引用")
						cds.InteractiveCursor(btn)
						fg := pal.TextMuted
						if btn.Pressed() {
							btn.Background(pal.SurfacePressed)
							fg = pal.TextPrimary
						} else if btn.Hovered() {
							btn.Background(pal.SurfaceHover)
							fg = pal.TextPrimary
						}
						btn.Transition(cds.ColorTransition(c)).Children(func() {
							cds.IconView(c, "close", 10, fg)
						})
						if btn.Clicked() {
							removeIdx = i
						}
					})
			}
		})
	if removeIdx >= 0 && removeIdx < len(*q) {
		*q = append((*q)[:removeIdx], (*q)[removeIdx+1:]...)
	}
}

func (a *App) quotePassage(c *ui.Context, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if a.workspace == cds.WorkspaceCode {
		task := a.activeCodeTask()
		if task == nil {
			return
		}
		sess := a.ensureCodeSession(task.TabID)
		sess.quotes = append(sess.quotes, normalized)
		a.quoteFocus = &sess.draft
		c.Invalidate()
		return
	}
	th := a.activeThread()
	if th == nil {
		return
	}
	at := th.inlineLastCaret
	if n := utf8.RuneCountInString(th.draft); at < 0 || at > n {
		at = n
	}
	newCaret := th.insertInlineToken(at, at, botInlineToken{
		Kind: botInlineQuote,
		Text: normalized,
	})
	th.pendingCaret = newCaret
	th.hasPendingCaret = true
	c.Invalidate()
}

func (a *App) focusQuotedDraft(input ui.Element, draft *string) {
	if a.quoteFocus == draft {
		end := utf8.RuneCountInString(*draft)
		input.Focus().SetTextSelection(end, end)
		a.quoteFocus = nil
	}
}

// Keep Markdown's formatted clipboard and keyboard commands. The selection
// action lives in an overlay so its appearance cannot reflow the selected text.
func (a *App) selectionAction(c *ui.Context, pal cds.Palette, root ui.Element) {
	if !root.FocusWithin() {
		return
	}
	parts := root.SelectedTexts()
	if len(parts) == 0 {
		return
	}
	passage := selectedPassage(parts)
	if strings.TrimSpace(passage) == "" {
		return
	}
	type anchor struct {
		first, last uint64
		start, end  int
		x, y        float32
	}
	at := ui.Local(root, "quote-anchor", func() anchor { return anchor{} })
	first, last := parts[0], parts[len(parts)-1]
	if at.first != first.ID || at.last != last.ID || at.start != first.Start || at.end != last.End {
		x, y, over := root.PointerPosition()
		if !over {
			x, y = 8, 0
		}
		*at = anchor{first.ID, last.ID, first.Start, last.End, x, y}
	}
	rect := root.Bounds()
	w, h := c.Size()
	if rect.Y+at.y < 0 || rect.Y+at.y > h {
		return
	}
	ui.Overlay(c, func() {
		btn := ui.ButtonBase(c).
			Absolute().
			Left(max(4, min(w-34, rect.X+at.x-14))).
			Top(max(4, min(h-32, rect.Y+at.y-34))).
			Size(28, 28).
			Center().
			KeepFocus().
			Radius(cds.RadiusBtnSM).
			Background(pal.Surface3).
			Border(1, pal.BorderStrong).
			Shadow(0, 2, 8, 0, pal.ShadowLG).
			Label("引用选中文本").
			Tooltip("引用")
		fg := pal.TextSecondary
		if btn.Hovered() {
			btn.Background(pal.SurfaceHover)
			fg = pal.TextPrimary
		}
		btn.Children(func() {
			cds.IconView(c, "quote", cds.IconSizeSM, fg)
		})
		if btn.Clicked() {
			a.quotePassage(c, passage)
		}
	})
}

func (a *App) messageMenu(c *ui.Context, m *ui.Menu, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if m.Item("引用整条消息").Chosen() {
		a.quotePassage(c, text)
	}
	if m.Item("复制整条消息").Chosen() {
		c.WriteClipboard(text)
	}
}

func (a *App) userBubble(c *ui.Context, pal cds.Palette, text string) {
	a.userBubbleWithAttachments(c, pal, text, nil)
}

func (a *App) userBubbleWithAttachments(c *ui.Context, pal cds.Palette, text string, attachments []agent.Attachment) {
	root := cds.UserBubbleWidthWithAttachments(c, pal, text, attachments, a.chatWidthMode())
	root.ContextMenu(func(m *ui.Menu) {
		selected := selectedPassage(root.SelectedTexts())
		if m.Item("引用选中文本").Disabled(strings.TrimSpace(selected) == "").Chosen() {
			a.quotePassage(c, selected)
		}
		a.messageMenu(c, m, text)
		m.Separator()
		m.EditItems()
	})
	a.selectionAction(c, pal, root)
}

func (a *App) chatMarkdown(c *ui.Context, pal cds.Palette, text string, live bool) {
	a.bot.mdServices = c.Services()
	opts := a.ensureBotMarkdownOpts(pal)
	var root ui.Element
	if live {
		root = markdown.Stream(c, text, opts)
	} else {
		root = markdown.View(c, text, opts)
	}
	root.FillWidth().MinWidth(0)
	a.selectionAction(c, pal, root)
}

func (a *App) chatMarkdownInBubble(c *ui.Context, pal cds.Palette, text string, live bool) {
	a.bot.mdServices = c.Services()
	opts := a.ensureBotMarkdownOpts(pal)
	var root ui.Element
	if live {
		root = markdown.Stream(c, text, opts)
	} else {
		root = markdown.View(c, text, opts)
	}
	root.MinWidth(0)
	a.selectionAction(c, pal, root)
}

func (a *App) renderBotMarkdownBlock(c *ui.Context, d *parser.Document, i int) bool {
	b := d.Block(i)
	if b.Kind == parser.Paragraph && a.renderBotImageBlock(c, d, i) {
		return true
	}
	if b.Kind != parser.Paragraph && b.Kind != parser.Heading {
		return false
	}
	inlines := d.Inlines(i)
	hasLink := false
	for _, in := range inlines {
		if in.Kind == parser.Link {
			hasLink = true
			break
		}
	}
	if !hasLink {
		return false
	}

	pal := a.bot.mdPal
	const baseBodySize float32 = 15
	fontSize := baseBodySize
	lineHeight := float32(1.6)
	baseBold := false
	if b.Kind == parser.Heading {
		baseBold = true
		scales := [6]float32{1.42, 1.24, 1.10, 1.0, 1.0, 1.0}
		lvl := b.Level
		if lvl < 1 {
			lvl = 1
		} else if lvl > 6 {
			lvl = 6
		}
		fontSize = baseBodySize * scales[lvl-1]
		lineHeight = 1.35
	}
	el := ui.RichText(c).
		Font(cds.FontSans).
		FontSize(fontSize).
		LineHeight(lineHeight).
		TextColor(pal.TextPrimary)
	if b.Kind == parser.Heading {
		el.FontWeight(600).Role(ui.RoleHeading).Level(b.Level)
	}

	var emitInlines func(start, end int, bold, italic, strike, inLink bool)
	emitInlines = func(start, end int, bold, italic, strike, inLink bool) {
		for idx := start; idx < end; {
			in := inlines[idx]
			next := in.Next
			if next <= idx {
				next = idx + 1
			}
			switch in.Kind {
			case parser.Text:
				t := ui.Text(c, in.Text)
				if bold {
					t.FontWeight(600)
				}
				if italic {
					t.Italic()
				}
				if strike {
					t.Strikethrough()
				}
				if inLink {
					t.TextColor(pal.AccentBlue)
				}
			case parser.SoftBreak:
				ui.Text(c, " ")
			case parser.LineBreak:
				ui.Text(c, "\n")
			case parser.Code:
				t := ui.Text(c, in.Text).Font(cds.FontMono).FontSize(fontSize * 0.875).Radius(4)
				if inLink {
					t.TextColor(pal.AccentBlue)
				} else {
					t.TextColor(pal.TextPrimary).Background(pal.SurfaceHover)
				}
			case parser.Strong:
				emitInlines(idx+1, next, true, italic, strike, inLink)
			case parser.Emphasis:
				emitInlines(idx+1, next, bold, true, strike, inLink)
			case parser.Strikethrough:
				emitInlines(idx+1, next, bold, italic, true, inLink)
			case parser.Link:
				dest := in.Dest
				pending := in.Pending
				l := ui.Link(c, "", "").TextColor(pal.AccentBlue)
				if !pending {
					// Claim primary pointer-down on the inline link so the parent
					// Selectable markdown view does not convert link clicks into
					// text-selection drags before Link.Clicked() can fire.
					l.HandleInput(func(ev ui.InputEvent) bool {
						return ev.Kind == ui.InputPointerDown && ev.Button == 0
					})
				}
				if in.Title != "" {
					l.Tooltip(in.Title)
				} else if !in.Auto && !pending && dest != "" && !strings.HasPrefix(dest, "#") {
					l.Tooltip(dest)
				}
				l.Children(func() {
					emitInlines(idx+1, next, bold, italic, strike, true)
				})
				if !pending && l.Clicked() {
					a.openMarkdownLink(dest)
				}
			case parser.Image:
				emitInlines(idx+1, next, bold, italic, strike, inLink)
			case parser.HTML, parser.Math, parser.FootnoteRef:
				ui.Text(c, in.Text)
			}
			idx = next
		}
	}

	el.Children(func() {
		emitInlines(0, len(inlines), baseBold, false, false, false)
	})
	return true
}

func isAlphaScheme(s string) bool {
	if len(s) < 2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		isAlpha := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
		isExtra := i > 0 && ((b >= '0' && b <= '9') || b == '+' || b == '-' || b == '.')
		if !isAlpha && !isExtra {
			return false
		}
	}
	return true
}

func pathToFileURL(absPath string) string {
	slashed := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

func parseFileSchemePath(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 5 || !strings.EqualFold(trimmed[:5], "file:") {
		return "", false
	}
	normalized := strings.ReplaceAll(trimmed, `\`, "/")
	u, err := url.Parse(normalized)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return "", false
	}
	p := u.Path
	if p == "" && u.Opaque != "" {
		p = u.Opaque
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		if runtime.GOOS == "windows" && len(u.Host) == 2 && u.Host[1] == ':' &&
			((u.Host[0] >= 'a' && u.Host[0] <= 'z') || (u.Host[0] >= 'A' && u.Host[0] <= 'Z')) {
			p = u.Host + p
		} else {
			p = "//" + u.Host + p
		}
	}
	if unescaped, err := url.PathUnescape(p); err == nil {
		p = unescaped
	}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p), true
}

func (a *App) activeLinkWorkspaceRoots() []string {
	var roots []string
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		for _, existing := range roots {
			if existing == dir {
				return
			}
		}
		roots = append(roots, dir)
	}
	if a.workspace == cds.WorkspaceCode {
		if task := a.activeCodeTask(); task != nil {
			add(task.effectiveCwd())
		}
	} else {
		add(a.resolveTerminalCwd())
		if bz, ok := a.activeCompanionEntry(); ok {
			for _, r := range bz.Spec.WorkspaceRoots {
				if !filepath.IsAbs(r) && bz.PersonaPath != "" {
					r = filepath.Join(filepath.Dir(bz.PersonaPath), r)
				}
				add(r)
			}
		}
	}
	add(a.deps.Dir)
	return roots
}

func (a *App) resolveMarkdownFileTarget(dest string) (string, bool) {
	candidate := strings.TrimSpace(dest)
	if candidate == "" {
		return "", false
	}
	if parsed, ok := parseFileSchemePath(candidate); ok {
		candidate = parsed
	}
	tryStat := func(p string) (string, bool) {
		if p == "" {
			return "", false
		}
		if filepath.IsAbs(p) {
			if _, err := os.Stat(p); err == nil {
				return filepath.Clean(p), true
			}
			return "", false
		}
		for _, root := range a.activeLinkWorkspaceRoots() {
			joined := filepath.Clean(filepath.Join(root, p))
			if _, err := os.Stat(joined); err == nil {
				return joined, true
			}
		}
		if abs, err := filepath.Abs(p); err == nil {
			if _, err := os.Stat(abs); err == nil {
				return filepath.Clean(abs), true
			}
		}
		return "", false
	}

	variants := []string{filepath.FromSlash(candidate)}
	if base, _, hasFrag := strings.Cut(candidate, "#"); hasFrag && base != "" {
		variants = append(variants, filepath.FromSlash(base))
	}
	if base, _, hasQuery := strings.Cut(candidate, "?"); hasQuery && base != "" {
		variants = append(variants, filepath.FromSlash(base))
	}
	if unescaped, err := url.PathUnescape(candidate); err == nil && unescaped != candidate {
		variants = append(variants, filepath.FromSlash(unescaped))
	}
	for _, v := range variants {
		if resolved, ok := tryStat(v); ok {
			return resolved, true
		}
	}
	return "", false
}

func (a *App) openMarkdownLink(dest string) {
	dest = strings.TrimSpace(dest)
	if dest == "" || strings.HasPrefix(dest, "#") {
		return
	}
	if ui.SafeToOpen(dest) {
		lower := strings.ToLower(dest)
		if (strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) && a.deps.OpenURL != nil {
			if a.win == nil {
				if err := a.deps.OpenURL(dest); err != nil {
					a.Notify("打开链接失败：" + err.Error())
				}
				return
			}
			go func() {
				if err := a.deps.OpenURL(dest); err != nil {
					a.Notify("打开链接失败：" + err.Error())
				}
			}()
			return
		}
		a.bot.mdServices.OpenURL(dest)
		return
	}
	if scheme, _, hasScheme := strings.Cut(dest, ":"); hasScheme && isAlphaScheme(scheme) && !strings.EqualFold(scheme, "file") {
		a.Notify("不支持打开该链接协议：" + scheme)
		return
	}
	resolved, ok := a.resolveMarkdownFileTarget(dest)
	if !ok {
		a.Notify("未找到文件：" + dest)
		return
	}
	if a.deps.OpenPath != nil {
		if a.win == nil {
			if err := a.deps.OpenPath(resolved); err != nil {
				a.Notify("打开文件失败：" + err.Error())
			}
			return
		}
		go func() {
			if err := a.deps.OpenPath(resolved); err != nil {
				a.Notify("打开文件失败：" + err.Error())
			}
		}()
		return
	}
	if a.win == nil {
		a.bot.mdServices.OpenURL(pathToFileURL(resolved))
		return
	}
	go func() {
		if err := mygo.Shell.OpenPath(resolved); err != nil {
			a.Notify("打开文件失败：" + err.Error())
		}
	}()
}

func (a *App) toolMenu(c *ui.Context, row ui.Element, args, output, errText string) {
	row.ContextMenu(func(m *ui.Menu) {
		if m.Item("复制工具参数").Disabled(args == "").Chosen() {
			c.WriteClipboard(args)
		}
		if m.Item("复制工具输出").Disabled(output == "").Chosen() {
			c.WriteClipboard(output)
		}
		if errText != "" && m.Item("复制错误信息").Chosen() {
			c.WriteClipboard(errText)
		}
		if m.Item("引用工具输出").Disabled(output == "").Chosen() {
			a.quotePassage(c, output)
		}
	})
}

func (a *App) thinkingBlock(c *ui.Context, pal cds.Palette, open *bool, live bool, text string) {
	root := cds.ThinkingAccordion(c, pal, open, live, text)
	a.selectionAction(c, pal, root)
}
