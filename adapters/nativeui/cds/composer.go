package cds

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"tangbao/agent"
)

// ComposerCard renders the single-closed-border composer container.
// Structural invariant: ComposerCard is the ONLY element in the composer stack
// that draws a border; inner inputs must use ComposerInput (ui.TextAreaBase)
// so double rings never occur.
func ComposerCard(c *ui.Context, pal Palette, radius float32, body func() ui.Element) ui.Element {
	if radius <= 0 {
		radius = RadiusComposer
	}
	card := ui.Column(c).
		FillWidth().
		Background(pal.Surface2).
		Radius(radius).
		Padding(Space3, Space3, Space2, Space3).
		Gap(Space2)
	borderColor := pal.Border
	shadowColor := pal.ShadowSM
	if card.FocusWithin() {
		borderColor = pal.BorderStrong
		shadowColor = pal.ShadowMD
	}
	card.Border(1, borderColor).Shadow(0, 2, 10, 0, shadowColor)
	if body != nil {
		card.Children(func() {
			input := body()
			card.OnClick(func() { input.Focus() })
		})
	}
	return card
}

// ComposerInput renders a borderless multiline text area inside ComposerCard
// using ui.TextAreaBase with accessibility Label("输入") and Chinese placeholder.
func ComposerInput(c *ui.Context, pal Palette, value *string, placeholder string) ui.Element {
	if placeholder == "" {
		placeholder = "输入消息，Enter 发送，Shift+Enter 换行..."
	}
	// Keyed so the input's identity (focus, caret) survives quotes and
	// attachment rows appearing above it inside the card.
	c.Key("composer-input")
	return ui.TextAreaBase(c, value).
		Label("输入").
		Placeholder(placeholder).
		PlaceholderColor(pal.TextMuted).
		FillWidth().
		Padding(0, 3).
		Lines(1, 8).
		Font(FontSans).FontSize(TextConversation).
		LineHeight(LineHeightConversation).
		TextColor(pal.TextPrimary).
		FocusRing(false)
}

// ParseLeadingSlashCommand parses a leading `/command` token at the start of text.
// Paths containing additional slashes (e.g. `/usr/bin/env`) are rejected so file
// paths are never misidentified as slash commands.
// rest preserves any separator and trailing text after `/<cmdName>`.
func ParseLeadingSlashCommand(text string) (cmdName, rest string, hasSpace, ok bool) {
	if len(text) < 2 || text[0] != '/' {
		return "", "", false, false
	}
	i := 1
	for i < len(text) {
		b := text[i]
		isWord := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '_' || b == '-' || b == '.' || b == ':'
		if !isWord {
			break
		}
		i++
	}
	if i == 1 {
		return "", "", false, false
	}
	first := text[1]
	if !((first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') || (first >= '0' && first <= '9') || first == '_') {
		return "", "", false, false
	}
	if i < len(text) {
		sep := text[i]
		if sep != ' ' && sep != '\t' && sep != '\r' && sep != '\n' {
			return "", "", false, false
		}
		return text[1:i], text[i:], true, true
	}
	return text[1:i], "", false, true
}

// SlashSkillFontSize matches body conversation typography so committed /skill
// tokens in the composer align cleanly on the native baseline without shrinking.
const SlashSkillFontSize float32 = TextConversation

// SlashSkillSpan returns the styled ui.Span for a leading skill token
// rendered cleanly inline without a raw "/" prefix or background pill box.
func SlashSkillSpan(pal Palette, cmdName string) ui.Span {
	return ui.Span{
		Text:   cmdName,
		Size:   SlashSkillFontSize,
		Weight: UIWeight(WeightSemibold),
		Color:  pal.Brand,
	}
}

// ComposerSlashHighlightRanges returns the MyGo TextRanges for a committed
// leading `/command ` token: muted leading `/` trigger char, clean brand
// semibold emphasis on `command` (no background box), plus an atomic range
// covering `/command ` (including the trailing space) so caret navigation and
// deletion treat it as a single unit.
func ComposerSlashHighlightRanges(pal Palette, text string) []ui.TextRange {
	cmdName, _, hasSpace, ok := ParseLeadingSlashCommand(text)
	if !ok || !hasSpace {
		return nil
	}
	endRune := utf8.RuneCountInString("/" + cmdName)
	return []ui.TextRange{
		{
			Start: 0,
			End:   1,
			Color: pal.TextMuted.Alpha(0.55),
			Size:  SlashSkillFontSize,
		},
		{
			Start:  1,
			End:    endRune,
			Color:  pal.Brand,
			Size:   SlashSkillFontSize,
			Weight: UIWeight(WeightSemibold),
		},
		{
			Start:  0,
			End:    endRune + 1,
			Atomic: true,
		},
	}
}

// ApplyComposerSlashHighlight styles a committed leading `/command ` token
// inline with body-sized brand highlight (matching SlashSkillFontSize) directly
// inside the composer TextArea via MyGo's native TextRanges and marks the
// finalized `/command ` token (including its trailing space) atomic.
func ApplyComposerSlashHighlight(input ui.Element, pal Palette, text string) {
	if ranges := ComposerSlashHighlightRanges(pal, text); len(ranges) > 0 {
		input.TextRanges(ranges...)
	}
}

// ComposerInlineCardKind distinguishes embedded inline cards inside a composer text stream.
type ComposerInlineCardKind uint8

const (
	ComposerInlineQuote ComposerInlineCardKind = iota
	ComposerInlineSkill
)

// ComposerInlineCard describes an inline Quote or Skill card embedded on a U+FFFC rune.
type ComposerInlineCard struct {
	Kind  ComposerInlineCardKind
	Label string
}

// ComposerInlineCardMetrics stores layout metrics and truncated display text for an inline card.
type ComposerInlineCardMetrics struct {
	Width   float32
	Height  float32
	Descent float32
	Label   string
}

const (
	composerInlineCardMarginX    float32 = 2.5
	composerInlineQuotePadL      float32 = 7
	composerInlineQuotePadR      float32 = 8
	composerInlineQuoteIconSize  float32 = IconSizeXS
	composerInlineQuoteIconGap   float32 = 4
	composerInlineSkillPadX      float32 = 8
	composerInlineCardObjHeight  float32 = 17
	composerInlineCardObjDescent float32 = 5
	composerInlineCardRadius     float32 = 6
	composerInlineQuoteMaxWidth  float32 = 280
	composerInlineSkillMaxWidth  float32 = 240
)

func composerInlineCardLabelSpan(pal Palette, kind ComposerInlineCardKind, label string) ui.Span {
	if kind == ComposerInlineSkill {
		fg := pal.Brand
		if pal.Dark {
			fg = pal.BrandHover
		}
		return ui.Span{
			Text:   label,
			Font:   FontSans,
			Size:   TextConversation,
			Weight: UIWeight(WeightSemibold),
			Color:  fg,
		}
	}
	return ui.Span{
		Text:   label,
		Font:   FontSans,
		Size:   TextConversation,
		Weight: UIWeight(WeightRegular),
		Color:  pal.TextSecondary,
	}
}

// MeasureComposerInlineCard measures and truncates a borderless inline Quote or Skill card
// so it can be embedded cleanly on a U+FFFC TextRange inside ComposerInput.
func MeasureComposerInlineCard(c *ui.Context, pal Palette, card ComposerInlineCard, maxWidth float32) ComposerInlineCardMetrics {
	label := strings.Join(strings.Fields(card.Label), " ")
	if label == "" {
		if card.Kind == ComposerInlineSkill {
			label = "skill"
		} else {
			label = "引用"
		}
	}
	capW := composerInlineQuoteMaxWidth
	chromeW := 2*composerInlineCardMarginX + composerInlineQuotePadL + composerInlineQuoteIconSize + composerInlineQuoteIconGap + composerInlineQuotePadR
	if card.Kind == ComposerInlineSkill {
		capW = composerInlineSkillMaxWidth
		chromeW = 2*composerInlineCardMarginX + 2*composerInlineSkillPadX
	}
	if maxWidth > 0 && maxWidth < capW {
		capW = maxWidth
	}
	if capW < 72 {
		capW = 72
	}
	maxLabelW := max(capW-chromeW, 24)

	measure := func(s string) float32 {
		w, _ := c.MeasureText(0, composerInlineCardLabelSpan(pal, card.Kind, s))
		return w
	}

	lw := measure(label)
	display := label
	if lw > maxLabelW {
		runes := []rune(label)
		lo, hi := 0, len(runes)
		for lo < hi {
			mid := (lo + hi + 1) / 2
			cand := strings.TrimSpace(string(runes[:mid])) + "…"
			if measure(cand) <= maxLabelW {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		if lo > 0 {
			display = strings.TrimSpace(string(runes[:lo])) + "…"
		} else {
			display = "…"
		}
		lw = measure(display)
	}

	totalW := min(capW, chromeW+lw+1)
	return ComposerInlineCardMetrics{
		Width:   totalW,
		Height:  composerInlineCardObjHeight,
		Descent: composerInlineCardObjDescent,
		Label:   display,
	}
}

// PaintComposerInlineCard paints a clean, borderless inline Quote or Skill card
// inside the object rectangle supplied by ui.Element.DrawObjects.
func PaintComposerInlineCard(p *ui.Painter, pal Palette, card ComposerInlineCard, m ComposerInlineCardMetrics, r ui.Rect) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	cardRect := ui.Rect{
		X: r.X + composerInlineCardMarginX,
		Y: r.Y + 0.5,
		W: max(r.W-2*composerInlineCardMarginX, 0),
		H: max(r.H-1, 0),
	}
	var bg ui.Color
	textX := cardRect.X + composerInlineSkillPadX
	if card.Kind == ComposerInlineSkill {
		if pal.Dark {
			bg = pal.Brand.Alpha(0.20)
		} else {
			bg = pal.Brand.Alpha(0.11)
		}
		p.Fill(cardRect, bg, composerInlineCardRadius)
	} else {
		var iconColor ui.Color
		if pal.Dark {
			bg = pal.SurfaceHover
			iconColor = pal.BrandHover
		} else {
			bg = pal.UserBubble
			iconColor = pal.Brand
		}
		p.Fill(cardRect, bg, composerInlineCardRadius)
		if svg := Icon("quote"); svg != nil {
			iconRect := ui.Rect{
				X: cardRect.X + composerInlineQuotePadL,
				Y: cardRect.Y + (cardRect.H-composerInlineQuoteIconSize)/2,
				W: composerInlineQuoteIconSize,
				H: composerInlineQuoteIconSize,
			}
			p.Icon(svg, iconRect, iconColor)
		}
		textX = cardRect.X + composerInlineQuotePadL + composerInlineQuoteIconSize + composerInlineQuoteIconGap
	}

	span := composerInlineCardLabelSpan(pal, card.Kind, m.Label)
	_, th := p.MeasureText(0, span)
	textY := cardRect.Y + (cardRect.H-th)/2
	p.RichText(textX, textY, 0, span)
}

// ComposerFooter aligns left composer controls and right ComposerActions.
func ComposerFooter(c *ui.Context, pal Palette, left, right func()) ui.Element {
	return ui.Row(c).
		FillWidth().
		AlignItems(ui.Center).
		Gap(Space2).
		Children(func() {
			if left != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(Space2).Shrink(0).Children(left)
			}
			ui.Spacer(c)
			if right != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(Space2).Shrink(0).Children(right)
			}
		})
}

// ComposerActions renders the 32x32 (MD/r8) send or stop action button.
// Primary send uses solid clay (#c6613f) with white vector icon (contrast >= 3:1).
func ComposerActions(c *ui.Context, pal Palette, streaming, canSend bool, onSend, onStop func()) ui.Element {
	if streaming {
		stopBtn := ui.ButtonBase(c).
			Size(ButtonHeightMD, ButtonHeightMD).
			Radius(ButtonHeightMD / 2).
			Shrink(0).
			Label("停止生成").
			Tooltip("停止生成")
		bg := pal.TextPrimary
		pressed := stopBtn.Pressed()
		if pressed {
			bg = pal.TextPrimary.Alpha(0.78)
		} else if stopBtn.Hovered() {
			bg = pal.TextPrimary.Alpha(0.88)
		}
		InteractiveCursor(stopBtn)
		stopBtn.Background(bg).Transition(ColorTransition(c))
		stopBtn.FocusRing(true)
		stopBtn.Children(func() {
			wrap := ui.Box(c).Center().Children(func() {
				IconView(c, "stop", IconSizeSM, pal.SheetBg)
			})
			ApplyPressVisual(c, wrap, pressed)
		})
		if stopBtn.Clicked() && onStop != nil {
			onStop()
		}
		return stopBtn
	}

	sendBtn := ui.ButtonBase(c).
		Size(ButtonHeightMD, ButtonHeightMD).
		Radius(ButtonHeightMD / 2).
		Shrink(0).
		Label("发送").
		Tooltip("发送").
		Disabled(!canSend)

	bg := pal.SurfaceHover
	fg := pal.TextMuted
	pressed := canSend && sendBtn.Pressed()
	if canSend {
		bg = pal.Brand
		fg = pal.BrandText
		if pressed {
			bg = pal.BrandPressed
		} else if sendBtn.Hovered() {
			bg = pal.BrandHover
		}
	}
	InteractiveCursor(sendBtn)
	sendBtn.Background(bg).Transition(ColorTransition(c))
	sendBtn.FocusRing(true)
	sendBtn.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			IconView(c, "send", IconSizeMD, fg)
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	if canSend && sendBtn.Clicked() && onSend != nil {
		onSend()
	}
	return sendBtn
}

const inlineAttachmentLimit = 256 * 1024

type ComposerAttachment struct {
	Path    string
	Preview *ui.Bitmap
}

type ComposerAttachments struct {
	Files       []ComposerAttachment
	Error       string
	previewPath string
}

// AddPaths attaches existing local file paths, decoding image thumbnails when applicable.
func (a *ComposerAttachments) AddPaths(paths ...string) {
	a.add(paths...)
}

func (a *ComposerAttachments) add(paths ...string) {
	for _, path := range paths {
		path, err := filepath.Abs(path)
		if err != nil {
			a.Error = "无法解析附件路径"
			continue
		}
		if slices.ContainsFunc(a.Files, func(file ComposerAttachment) bool { return file.Path == path }) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			a.Error = "请选择可读取的文件"
			continue
		}
		file := ComposerAttachment{Path: path}
		if info.Size() <= 4*1024*1024 {
			if data, err := os.ReadFile(path); err == nil && imageMediaType(data) != "" {
				file.Preview, _ = ui.DecodeBitmap(data)
			}
		}
		a.Files = append(a.Files, file)
		a.Error = ""
	}
}

func imageMediaType(data []byte) string {
	switch mime := http.DetectContentType(data); mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return mime
	default:
		return ""
	}
}

const unsupportedImageErrorMessage = "当前模型不支持图像输入，请切换到支持视觉的模型，或在「设置 → 模型与供应商 → 视觉模型」中配置视觉补充模型"

func (a *ComposerAttachments) Message(text string, supportsImages bool) (agent.Message, error) {
	return a.MessageWithVision(text, supportsImages, false)
}

// MessageWithVision builds an agent.Message from the attached files.
// When nativeImages is true, image attachments are base64-encoded into Images.
// When nativeImages is false and visionFallback is true, raw Images are omitted
// and image attachment paths + inspect_image guidance are surfaced for the text-only
// model to inspect on demand.
func (a *ComposerAttachments) MessageWithVision(text string, nativeImages, visionFallback bool) (agent.Message, error) {
	msg := agent.Message{Content: text}
	var attachmentText strings.Builder
	for _, file := range a.Files {
		ref, image, content, err := readAttachment(file.Path, nativeImages, visionFallback)
		if err != nil {
			return agent.Message{}, err
		}
		msg.Attachments = append(msg.Attachments, ref)
		if image != "" {
			msg.Images = append(msg.Images, image)
		}
		if content != "" {
			if attachmentText.Len() > 0 {
				attachmentText.WriteString("\n\n")
			}
			attachmentText.WriteString(content)
		}
	}
	msg.AttachmentText = attachmentText.String()
	return msg, nil
}

func readAttachment(path string, nativeImages, visionFallback bool) (agent.Attachment, string, string, error) {
	name := filepath.Base(path)
	f, err := os.Open(path)
	if err != nil {
		return agent.Attachment{}, "", "", fmt.Errorf("无法读取附件 %q：%w", name, err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return agent.Attachment{}, "", "", fmt.Errorf("附件 %q 不是可读取的普通文件", name)
	}
	reader := bufio.NewReader(f)
	header, err := reader.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) {
		return agent.Attachment{}, "", "", fmt.Errorf("无法读取附件 %q：%w", name, err)
	}
	mime := imageMediaType(header)
	if mime != "" && !nativeImages && !visionFallback {
		return agent.Attachment{}, "", "", errors.New(unsupportedImageErrorMessage)
	}
	hash := sha256.New()
	stream := io.TeeReader(reader, hash)
	if mime != "" {
		if nativeImages {
			var data strings.Builder
			data.WriteString("data:" + mime + ";base64,")
			encoder := base64.NewEncoder(base64.StdEncoding, &data)
			if _, err := io.Copy(encoder, stream); err != nil {
				_ = encoder.Close()
				return agent.Attachment{}, "", "", fmt.Errorf("无法读取附件 %q：%w", name, err)
			}
			if err := encoder.Close(); err != nil {
				return agent.Attachment{}, "", "", err
			}
			ref := agent.Attachment{Path: path, SHA256: hex.EncodeToString(hash.Sum(nil)), MediaType: mime}
			return ref, data.String(), "", nil
		}
		if _, err := io.Copy(io.Discard, stream); err != nil {
			return agent.Attachment{}, "", "", fmt.Errorf("无法读取附件 %q：%w", name, err)
		}
		ref := agent.Attachment{Path: path, SHA256: hex.EncodeToString(hash.Sum(nil)), MediaType: mime}
		return ref, "", fmt.Sprintf("图片附件 %q。当前模型仅支持文本输入，如需查看图片内容，请调用 inspect_image 工具并传入该 path。", path), nil
	}
	data, err := io.ReadAll(io.LimitReader(stream, inlineAttachmentLimit+1))
	if err != nil {
		return agent.Attachment{}, "", "", fmt.Errorf("无法读取附件 %q：%w", name, err)
	}
	if _, err := io.Copy(io.Discard, stream); err != nil {
		return agent.Attachment{}, "", "", fmt.Errorf("无法读取附件 %q：%w", name, err)
	}
	ref := agent.Attachment{Path: path, SHA256: hex.EncodeToString(hash.Sum(nil))}
	if len(data) > inlineAttachmentLimit || !utf8.Valid(data) || bytes.IndexFunc(data, func(r rune) bool { return unicode.IsControl(r) && !unicode.IsSpace(r) }) >= 0 {
		return ref, "", fmt.Sprintf("附件 %q。如需查看，请使用 read 工具。", path), nil
	}
	// Pick a fence the contents can't close.
	tick := string(rune(96))
	fence := strings.Repeat(tick, 3)
	for strings.Contains(string(data), fence) {
		fence += tick
	}
	return ref, "", fmt.Sprintf("附件 %q\n%s\n%s\n%s", path, fence, data, fence), nil
}

// ComposerAttachmentBar is shared by Bot and Code. The whole composer is a
// file drop target, and clipboard reads are scoped to its focused text input.
// Image attachments render as compact thumbnails without filename text, with a
// top-right delete button and click-to-enlarge preview lightbox.
func ComposerAttachmentBar(c *ui.Context, pal Palette, a *ComposerAttachments) {
	if len(a.Files) > 0 {
		ui.Row(c).FillWidth().Wrap().Gap(Space2).Children(func() {
			imgIndex := 0
			for i, file := range a.Files {
				c.Key(file.Path)
				name := filepath.Base(file.Path)
				if file.Preview != nil {
					imgIndex++
					idxLabel := strconv.Itoa(imgIndex)
					filePath := file.Path
					tile := ui.Box(c).Size(56, 56).Shrink(0).Transition(EnterPop(c))
					tile.Children(func() {
						thumbBtn := ui.ButtonBase(c).
							Fill().
							Radius(RadiusBtnSM).
							Background(pal.Surface1).
							Clip().
							Label("预览图片 " + idxLabel).
							Tooltip("点击放大预览")
						if thumbBtn.Hovered() {
							thumbBtn.Shadow(0, 2, 8, 0, pal.ShadowSM)
						} else {
							thumbBtn.Shadow(0, 1, 3, 0, pal.ShadowSM)
						}
						thumbBtn.FocusRing(true)
						thumbBtn.Children(func() {
							ui.Image(c, file.Preview).Fill().Fit(ui.Cover)
						})
						thumbBtn.ContextMenu(func(m *ui.Menu) {
							if m.Item("放大预览").Chosen() {
								a.previewPath = filePath
							}
							if m.Item("复制图片").Chosen() {
								_ = CopyImageFileToClipboard(filePath)
							}
							if m.Item("复制文件路径").Chosen() {
								c.WriteClipboard(filePath)
							}
							m.Separator()
							if m.Item("移除图片").Chosen() {
								a.Files = slices.Delete(a.Files, i, i+1)
								a.Error = ""
								if a.previewPath == filePath {
									a.previewPath = ""
								}
							}
						})

						removeBtn := ui.ButtonBase(c).
							Size(18, 18).
							Radius(RadiusPill).
							Center().
							Absolute().
							Top(3).
							Right(3).
							Label("移除图片 " + idxLabel).
							Tooltip("移除图片")
						removeBg := ui.RGBA(20, 20, 20, 0.72)
						if removeBtn.Pressed() {
							removeBg = pal.Danger
						} else if removeBtn.Hovered() {
							removeBg = pal.Danger.Alpha(0.92)
						}
						removeBtn.Background(removeBg)
						removeBtn.Children(func() {
							IconView(c, "close", 10, Gray0)
						})

						if removeBtn.Clicked() {
							a.Files = slices.Delete(a.Files, i, i+1)
							a.Error = ""
							if a.previewPath == file.Path {
								a.previewPath = ""
							}
							return
						}
						if thumbBtn.Clicked() {
							a.previewPath = file.Path
						}
					})
					continue
				}
				docPath := file.Path
				docChip := ui.Row(c).MaxWidth(240).Radius(RadiusBtn).Padding(3, 6).Gap(Space1).
					AlignItems(ui.Center).Background(pal.SurfaceHover).Tooltip(file.Path).Transition(EnterPop(c)).Children(func() {
					IconView(c, "file", IconSizeSM, pal.TextMuted)
					ui.Text(c, name).FontSize(TextCaption).TextColor(pal.TextPrimary).SingleLine().MinWidth(0)
					if IconButtonSized(c, pal, "close", "移除附件 "+name, ButtonHeightXS, false).Clicked() {
						a.Files = slices.Delete(a.Files, i, i+1)
						a.Error = ""
					}
				})
				docChip.ContextMenu(func(m *ui.Menu) {
					if m.Item("复制文件路径").Chosen() {
						c.WriteClipboard(docPath)
					}
					if m.Item("移除附件").Chosen() {
						a.Files = slices.Delete(a.Files, i, i+1)
						a.Error = ""
					}
				})
			}
		})
	}
	if a.previewPath != "" {
		var previewBmp *ui.Bitmap
		for _, file := range a.Files {
			if file.Path == a.previewPath && file.Preview != nil {
				previewBmp = file.Preview
				break
			}
		}
		if previewBmp != nil {
			open := true
			ImageLightboxWithPath(c, pal, &open, previewBmp, a.previewPath)
			if !open {
				a.previewPath = ""
			}
		} else {
			a.previewPath = ""
		}
	}
	if a.Error != "" {
		ui.Text(c, a.Error).FontSize(TextCaption).TextColor(pal.Danger)
	}
}

func ComposerPickAttachment(c *ui.Context, pal Palette, a *ComposerAttachments, pick func() ([]string, error)) {
	if IconButtonSized(c, pal, "paperclip", "添加附件", ButtonHeightSM, false).Disabled(pick == nil).Clicked() {
		paths, err := pick()
		if err != nil {
			a.Error = "无法打开文件选择器"
		} else {
			a.add(paths...)
		}
	}
}

func (a *ComposerAttachments) AcceptDrop(card ui.Element) {
	a.add(card.DroppedFiles()...)
}

func (a *ComposerAttachments) AcceptClipboardImage(services ui.Services, stateDir string) bool {
	if !slices.Contains(services.ClipboardFormats(), transfer.PNG) {
		return false
	}
	data, err := services.ReadClipboardData(transfer.PNG).Read(transfer.PNG)
	if err != nil || imageMediaType(data) != "image/png" {
		a.Error = "无法读取剪贴板图片"
		return true
	}
	dir := filepath.Join(stateDir, "attachments")
	if stateDir == "" || os.MkdirAll(dir, 0700) != nil {
		a.Error = "无法保存剪贴板图片"
		return true
	}
	path := filepath.Join(dir, fmt.Sprintf("粘贴图片-%x.png", sha256.Sum256(data)))
	if err := os.WriteFile(path, data, 0600); err != nil {
		a.Error = "无法保存剪贴板图片"
		return true
	}
	a.add(path)
	return true
}
