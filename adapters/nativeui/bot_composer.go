package nativeui

import (
	"context"
	"crypto/rand"
	"errors"
	"github.com/egoist/mygo/ui"
	"os"
	"strings"
	"tangbao/adapters/nativeui/cds"
	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/resources"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
	"unicode/utf8"
)

func countInlineObjects(runes []rune) int {
	n := 0
	for _, r := range runes {
		if r == botInlineObjectRune {
			n++
		}
	}
	return n
}

func (th *botThread) clearComposerDraft() {
	th.draft = ""
	th.inlineTokens = nil
	th.inlinePrevDraft = ""
	th.inlineDeletedTokens = nil
	th.inlineLastCaret = 0
}

func (th *botThread) hasComposerContent() bool {
	if len(th.inlineTokens) > 0 {
		return true
	}
	return strings.TrimSpace(strings.ReplaceAll(th.draft, string(botInlineObjectRune), "")) != ""
}

// reconcileInlineTokens keeps th.inlineTokens aligned 1:1 with the U+FFFC runes
// in th.draft across user edits, backspace/delete, selection replacement, and undo.
func (th *botThread) reconcileInlineTokens(selStart, selEnd int) {
	newRunes := []rune(th.draft)
	if th.draft == th.inlinePrevDraft && countInlineObjects(newRunes) == len(th.inlineTokens) {
		th.inlineLastCaret = min(max(selEnd, 0), len(newRunes))
		return
	}

	oldRunes := []rune(th.inlinePrevDraft)
	maxLCP := min(len(oldRunes), len(newRunes))
	if len(newRunes) < len(oldRunes) && selStart == selEnd && selEnd >= 0 && selEnd < maxLCP {
		maxLCP = selEnd
	}
	lcp := 0
	for lcp < maxLCP && oldRunes[lcp] == newRunes[lcp] {
		lcp++
	}
	maxLCS := min(len(oldRunes)-lcp, len(newRunes)-lcp)
	lcs := 0
	for lcs < maxLCS && oldRunes[len(oldRunes)-1-lcs] == newRunes[len(newRunes)-1-lcs] {
		lcs++
	}

	prefixObjs := countInlineObjects(oldRunes[:lcp])
	oldMidObjs := countInlineObjects(oldRunes[lcp : len(oldRunes)-lcs])
	newMidObjs := countInlineObjects(newRunes[lcp : len(newRunes)-lcs])

	if prefixObjs > len(th.inlineTokens) {
		prefixObjs = len(th.inlineTokens)
	}
	oldMidEnd := min(prefixObjs+oldMidObjs, len(th.inlineTokens))
	removed := th.inlineTokens[prefixObjs:oldMidEnd]

	midTokens := make([]botInlineToken, 0, newMidObjs)
	if newMidObjs == 0 && len(removed) > 0 {
		th.inlineDeletedTokens = append(th.inlineDeletedTokens, removed...)
		if len(th.inlineDeletedTokens) > 32 {
			th.inlineDeletedTokens = th.inlineDeletedTokens[len(th.inlineDeletedTokens)-32:]
		}
	} else if newMidObjs > 0 {
		keep := min(newMidObjs, len(removed))
		midTokens = append(midTokens, removed[:keep]...)
		if len(removed) > keep {
			th.inlineDeletedTokens = append(th.inlineDeletedTokens, removed[keep:]...)
			if len(th.inlineDeletedTokens) > 32 {
				th.inlineDeletedTokens = th.inlineDeletedTokens[len(th.inlineDeletedTokens)-32:]
			}
		}
		need := newMidObjs - keep
		if need > 0 && len(th.inlineDeletedTokens) > 0 {
			take := min(need, len(th.inlineDeletedTokens))
			start := len(th.inlineDeletedTokens) - take
			midTokens = append(midTokens, th.inlineDeletedTokens[start:]...)
			th.inlineDeletedTokens = th.inlineDeletedTokens[:start]
			need -= take
		}
		// Strip any orphan U+FFFC runes (e.g. pasted from external clipboard) that have no backing token.
		if need > 0 {
			cleaned := make([]rune, 0, len(newRunes)-need)
			cleaned = append(cleaned, newRunes[:lcp]...)
			keptMid := 0
			for _, r := range newRunes[lcp : len(newRunes)-lcs] {
				if r == botInlineObjectRune {
					if keptMid < len(midTokens) {
						keptMid++
						cleaned = append(cleaned, r)
					}
					continue
				}
				cleaned = append(cleaned, r)
			}
			cleaned = append(cleaned, newRunes[len(newRunes)-lcs:]...)
			newRunes = cleaned
			th.draft = string(newRunes)
		}
	}

	suffixTokens := th.inlineTokens[oldMidEnd:]
	next := make([]botInlineToken, 0, prefixObjs+len(midTokens)+len(suffixTokens))
	next = append(next, th.inlineTokens[:prefixObjs]...)
	next = append(next, midTokens...)
	next = append(next, suffixTokens...)
	th.inlineTokens = next
	th.inlinePrevDraft = th.draft
	th.inlineLastCaret = min(max(selEnd, 0), len(newRunes))
}

// insertInlineToken replaces the rune span [replaceStart, replaceEnd) in th.draft
// with a single U+FFFC object backed by tok, returning the new caret offset right after it.
func (th *botThread) insertInlineToken(replaceStart, replaceEnd int, tok botInlineToken) int {
	n := utf8.RuneCountInString(th.draft)
	th.reconcileInlineTokens(n, n)
	runes := []rune(th.draft)
	replaceStart = min(max(replaceStart, 0), len(runes))
	replaceEnd = min(max(replaceEnd, replaceStart), len(runes))

	prefixObjs := countInlineObjects(runes[:replaceStart])
	replacedObjs := countInlineObjects(runes[replaceStart:replaceEnd])
	if prefixObjs > len(th.inlineTokens) {
		prefixObjs = len(th.inlineTokens)
	}
	replacedEnd := min(prefixObjs+replacedObjs, len(th.inlineTokens))

	nextRunes := make([]rune, 0, len(runes)-(replaceEnd-replaceStart)+1)
	nextRunes = append(nextRunes, runes[:replaceStart]...)
	nextRunes = append(nextRunes, botInlineObjectRune)
	nextRunes = append(nextRunes, runes[replaceEnd:]...)

	nextTokens := make([]botInlineToken, 0, len(th.inlineTokens)-replacedObjs+1)
	nextTokens = append(nextTokens, th.inlineTokens[:prefixObjs]...)
	nextTokens = append(nextTokens, tok)
	nextTokens = append(nextTokens, th.inlineTokens[replacedEnd:]...)

	th.draft = string(nextRunes)
	th.inlineTokens = nextTokens
	th.inlinePrevDraft = th.draft
	newCaret := replaceStart + 1
	th.inlineLastCaret = newCaret
	return newCaret
}

func (th *botThread) prependInlineQuotesAndText(quotes []string, body string, knownSkills []botInlineToken) {
	n := utf8.RuneCountInString(th.draft)
	th.reconcileInlineTokens(n, n)

	var prefixRunes []rune
	var prefixTokens []botInlineToken
	for _, q := range quotes {
		if strings.TrimSpace(q) == "" {
			continue
		}
		prefixRunes = append(prefixRunes, botInlineObjectRune)
		prefixTokens = append(prefixTokens, botInlineToken{
			Kind: botInlineQuote,
			Text: q,
		})
	}
	if body != "" {
		// Restore any known enabled /skill tokens in body back to inline Skill cards.
		skillByLower := make(map[string]botInlineToken, len(knownSkills))
		for _, sk := range knownSkills {
			skillByLower[strings.ToLower(sk.Name)] = sk
		}
		bodyRunes := []rune(body)
		for i := 0; i < len(bodyRunes); {
			if bodyRunes[i] == '/' && (i == 0 || bodyRunes[i-1] == ' ' || bodyRunes[i-1] == '\t' || bodyRunes[i-1] == '\n' || bodyRunes[i-1] == '\r') {
				j := i + 1
				for j < len(bodyRunes) && bodyRunes[j] != ' ' && bodyRunes[j] != '\t' && bodyRunes[j] != '\n' && bodyRunes[j] != '\r' {
					j++
				}
				if j > i+1 {
					if sk, ok := skillByLower[strings.ToLower(string(bodyRunes[i+1:j]))]; ok {
						prefixRunes = append(prefixRunes, botInlineObjectRune)
						prefixTokens = append(prefixTokens, sk)
						// Consume a single separator space if followed by more text.
						if j < len(bodyRunes) && bodyRunes[j] == ' ' {
							j++
						}
						i = j
						continue
					}
				}
			}
			prefixRunes = append(prefixRunes, bodyRunes[i])
			i++
		}
	}
	if len(prefixRunes) == 0 {
		return
	}
	existingRunes := []rune(th.draft)
	if len(existingRunes) > 0 && len(body) > 0 {
		prefixRunes = append(prefixRunes, '\n')
	}
	th.draft = string(append(prefixRunes, existingRunes...))
	th.inlineTokens = append(prefixTokens, th.inlineTokens...)
	th.inlinePrevDraft = th.draft
	end := utf8.RuneCountInString(th.draft)
	th.inlineLastCaret = end
	th.pendingCaret = end
	th.hasPendingCaret = true
}

func (th *botThread) inlineTokenRunePositions() []int {
	if len(th.inlineTokens) == 0 {
		return nil
	}
	positions := make([]int, 0, len(th.inlineTokens))
	i := 0
	for _, r := range th.draft {
		if r == botInlineObjectRune {
			positions = append(positions, i)
		}
		i++
	}
	return positions
}

// composeBotPayload serializes the Bot Composer stream (text + inline Quote & Skill cards)
// into clean user display text (leading Markdown blockquotes + body with /skill references)
// and ordered load_skill instructions for AttachmentText.
func (a *App) composeBotPayload(bz botCompanionEntry, th *botThread, rawText string) (displayText, modelInstruction string, hasContent bool) {
	if rawText != th.draft {
		th.draft = rawText
	}
	n := utf8.RuneCountInString(th.draft)
	th.reconcileInlineTokens(n, n)

	var quotes []string
	var skills []botInlineToken
	var displayBody strings.Builder
	var promptBody strings.Builder

	writeCleanSep := func(b *strings.Builder) {
		if b.Len() == 0 {
			return
		}
		s := b.String()
		last, _ := utf8.DecodeLastRuneInString(s)
		if last != ' ' && last != '\t' && last != '\n' && last != '\r' {
			b.WriteByte(' ')
		}
	}

	tokIdx := 0
	runes := []rune(th.draft)
	for i, r := range runes {
		if r == botInlineObjectRune {
			if tokIdx < len(th.inlineTokens) {
				tok := th.inlineTokens[tokIdx]
				tokIdx++
				switch tok.Kind {
				case botInlineQuote:
					quotes = append(quotes, tok.Text)
				case botInlineSkill:
					skills = append(skills, tok)
					writeCleanSep(&displayBody)
					displayBody.WriteByte('/')
					displayBody.WriteString(tok.Name)
					if i+1 < len(runes) {
						next := runes[i+1]
						if next != ' ' && next != '\t' && next != '\n' && next != '\r' && next != botInlineObjectRune {
							displayBody.WriteByte(' ')
						}
					}
				}
			}
			continue
		}
		displayBody.WriteRune(r)
		promptBody.WriteRune(r)
	}

	bodyText := strings.TrimSpace(displayBody.String())
	cleanPrompt := strings.TrimSpace(promptBody.String())

	if len(skills) > 0 {
		modelInstruction = formatLoadSkillsInstruction(skills, cleanPrompt)
	} else if bodyText != "" {
		// Fallback for manually typed leading `/skill ...` without selecting from palette.
		var inst string
		bodyText, inst, _ = a.splitSlashSkillForSend(bz, bodyText)
		modelInstruction = inst
	}

	if len(quotes) > 0 {
		displayText = draftQuotes(quotes).message(bodyText)
	} else {
		displayText = bodyText
	}
	hasContent = strings.TrimSpace(displayText) != ""
	return displayText, modelInstruction, hasContent
}

func (a *App) renderBotComposer(c *ui.Context, pal cds.Palette, bz botCompanionEntry, thread *botThread, winW float32) {
	tabID := thread.tabID
	c.Key("composer:" + tabID)

	var composerInput ui.Element
	var card ui.Element
	var slashMatches []resources.CodeSkill
	var slashStart, slashEnd int
	var showSkillPicker bool
	var dismissKey string

	ui.Box(c).FillWidth().Children(func() {
		card = cds.ComposerCard(c, pal, cds.RadiusComposer, func() ui.Element {
			cds.ComposerAttachmentBar(c, pal, &thread.attachments)
			services := c.Services()
			input := cds.ComposerInput(c, pal, &thread.draft, "给「"+bz.DisplayName+"」发消息…").
				Bind(&a.botComposerHandle)
			composerInput = input

			if thread.hasPendingCaret {
				caret := min(max(thread.pendingCaret, 0), utf8.RuneCountInString(thread.draft))
				input.Focus().SetTextSelection(caret, caret)
				thread.hasPendingCaret = false
			}
			selStart, selEnd := input.TextSelection()
			thread.reconcileInlineTokens(selStart, selEnd)

			// Measure & attach native U+FFFC inline objects + Atomic TextRanges for all Quote & Skill cards.
			if len(thread.inlineTokens) > 0 {
				availW := input.Bounds().W
				if availW <= 0 {
					availW = max(winW-96, 240)
				}
				maxCardW := min(float32(280), max(availW-24, 140))
				type paintedInlineCard struct {
					spec    cds.ComposerInlineCard
					metrics cds.ComposerInlineCardMetrics
				}
				positions := thread.inlineTokenRunePositions()
				nCards := min(len(positions), len(thread.inlineTokens))
				ranges := make([]ui.TextRange, 0, nCards)
				byRune := make(map[int]paintedInlineCard, nCards)
				for idx := 0; idx < nCards; idx++ {
					pos := positions[idx]
					tok := thread.inlineTokens[idx]
					spec := cds.ComposerInlineCard{Kind: cds.ComposerInlineQuote, Label: tok.Text}
					if tok.Kind == botInlineSkill {
						spec = cds.ComposerInlineCard{Kind: cds.ComposerInlineSkill, Label: tok.Name}
					}
					metrics := cds.MeasureComposerInlineCard(c, pal, spec, maxCardW)
					ranges = append(ranges, ui.TextRange{
						Start:         pos,
						End:           pos + 1,
						ObjectWidth:   metrics.Width,
						ObjectHeight:  metrics.Height,
						ObjectDescent: metrics.Descent,
						Atomic:        true,
					})
					byRune[pos] = paintedInlineCard{spec: spec, metrics: metrics}
				}
				if len(ranges) > 0 {
					input.TextRanges(ranges...)
					input.DrawObjects(func(p *ui.Painter, at int, r ui.Rect) {
						if item, ok := byRune[at]; ok {
							cds.PaintComposerInlineCard(p, pal, item.spec, item.metrics, r)
						}
					})
				}
			}

			// Evaluate `/` command palette trigger at caret (triggers at start or after whitespace/newline/inline-card).
			var hasSlash bool
			if selStart == selEnd {
				slashMatches, slashStart, slashEnd, hasSlash = a.matchingSlashSkills(bz, thread.draft, selEnd)
			} else {
				_ = a.ensureBotSkills(bz.Spec.Slug)
			}
			dismissKey = slashDismissKey(thread.draft, slashStart, slashEnd)
			if a.bot.skillPickerDismissedFor != "" && a.bot.skillPickerDismissedFor != dismissKey {
				a.bot.skillPickerDismissedFor = ""
			}
			showSkillPicker = hasSlash && selStart == selEnd && len(slashMatches) > 0 && a.bot.skillPickerDismissedFor != dismissKey

			input.OnPaste(func(string) bool {
				return thread.attachments.AcceptClipboardImage(services, a.sessionStateRoot())
			})
			isComposing := input.Composing() // The native editor itself gates IME keys between frames.
			input.OnTextKey(func(k ui.TextKey) bool {
				curText := k.Text()
				kStart, kEnd := k.Selection()
				if curText != thread.draft {
					thread.draft = curText
					thread.reconcileInlineTokens(kStart, kEnd)
				}
				kSlashStart, kSlashEnd, kQuery, kHasSlash := 0, 0, "", false
				var kMatches []resources.CodeSkill
				if kStart == kEnd {
					kSlashStart, kSlashEnd, kQuery, kHasSlash = findSlashQueryAtCaret(thread.draft, kEnd)
					if kHasSlash {
						kMatches = a.filterSlashSkills(bz, kQuery)
					}
				}
				kDismiss := slashDismissKey(thread.draft, kSlashStart, kSlashEnd)
				kShowPicker := kHasSlash && kStart == kEnd && len(kMatches) > 0 && a.bot.skillPickerDismissedFor != kDismiss

				if kShowPicker {
					switch k.Key {
					case ui.KeyDown:
						a.bot.skillPickerIdx = (a.bot.skillPickerIdx + 1) % len(kMatches)
						return true
					case ui.KeyUp:
						a.bot.skillPickerIdx = (a.bot.skillPickerIdx - 1 + len(kMatches)) % len(kMatches)
						return true
					case ui.KeyEscape:
						a.bot.skillPickerDismissedFor = kDismiss
						return true
					case ui.KeyTab:
						idx := a.bot.skillPickerIdx
						if idx < 0 || idx >= len(kMatches) {
							idx = 0
						}
						sk := kMatches[idx]
						newCaret := thread.insertInlineToken(kSlashStart, kSlashEnd, botInlineToken{
							Kind: botInlineSkill,
							Name: sk.Name,
							Path: sk.Path,
						})
						a.bot.skillPickerDismissedFor = ""
						k.SetText(thread.draft)
						k.SetSelection(newCaret, newCaret)
						return true
					}
				}
				if k.Key != ui.KeyEnter || k.Mods != 0 {
					return false
				}
				if kShowPicker {
					idx := a.bot.skillPickerIdx
					if idx < 0 || idx >= len(kMatches) {
						idx = 0
					}
					sk := kMatches[idx]
					newCaret := thread.insertInlineToken(kSlashStart, kSlashEnd, botInlineToken{
						Kind: botInlineSkill,
						Name: sk.Name,
						Path: sk.Path,
					})
					a.bot.skillPickerDismissedFor = ""
					k.SetText(thread.draft)
					k.SetSelection(newCaret, newCaret)
					return true
				}
				displayText, modelInst, hasContent := a.composeBotPayload(bz, thread, thread.draft)
				if !hasContent && len(thread.attachments.Files) == 0 {
					return true
				}
				if thread.running {
					if !thread.stopping && !thread.deleting && !thread.retracting && !a.bot.deletingCompanions[bz.Spec.Slug] && a.deps.Tangma != nil {
						if a.steerBotPreparedRun(tabID, displayText, modelInst, &thread.attachments) {
							thread.clearComposerDraft()
							k.SetText("")
						}
					}
				} else if a.sendBotPreparedInput(tabID, displayText, modelInst, &thread.attachments, "", false) {
					thread.clearComposerDraft()
					k.SetText("")
				}
				return true
			})

			cds.ComposerFooter(c, pal, func() {
				cds.ComposerPickAttachment(c, pal, &thread.attachments, a.deps.PickFiles)
			}, func() {
				a.renderBotComposerADEPill(c, pal, bz)
				canSend := (thread.hasComposerContent() || len(thread.attachments.Files) > 0) && !isComposing && !thread.stopping && !thread.deleting && !thread.retracting && !a.bot.deletingCompanions[bz.Spec.Slug] && a.deps.Tangma != nil && (thread.running || thread.turnDone == nil)
				cds.ComposerActions(c, pal, false, canSend, func() {
					displayText, modelInst, hasContent := a.composeBotPayload(bz, thread, thread.draft)
					if !hasContent && len(thread.attachments.Files) == 0 {
						return
					}
					if thread.running {
						if a.steerBotPreparedRun(tabID, displayText, modelInst, &thread.attachments) {
							thread.clearComposerDraft()
						}
					} else {
						if a.sendBotPreparedInput(tabID, displayText, modelInst, &thread.attachments, "", false) {
							thread.clearComposerDraft()
						}
					}
				}, nil)
				if thread.running {
					a.renderStopButton(c, pal, thread.stopping || thread.deleting, func() { a.stopBotRun(tabID) })
				}
			})
			return input
		})
		a.renderBotComposerADEEntry(c, pal, bz)
	})
	thread.attachments.AcceptDrop(card)
	if showSkillPicker {
		a.renderBotSkillPicker(c, pal, thread, composerInput, card, slashMatches, slashStart, slashEnd, dismissKey)
	}
}

func (a *App) renderStopButton(c *ui.Context, pal cds.Palette, stopping bool, onStop func()) {
	tip := "停止当前生成"
	if stopping {
		tip = "正在停止生成…"
	}
	btn := ui.ButtonBase(c).
		Size(cds.ButtonHeightMD, cds.ButtonHeightMD).
		Radius(cds.ButtonHeightMD / 2).
		Shrink(0).
		Center().
		Label("停止生成").
		Tooltip(tip).
		Disabled(stopping)

	bg := pal.TextPrimary
	pressed := !stopping && btn.Pressed()
	if stopping {
		bg = pal.SurfaceHover
	} else if pressed {
		bg = pal.TextPrimary.Alpha(0.78)
	} else if btn.Hovered() {
		bg = pal.TextPrimary.Alpha(0.88)
	}
	cds.InteractiveCursor(btn)
	btn.Background(bg).Transition(cds.ColorTransition(c)).FocusRing(true)
	fg := pal.SheetBg
	if stopping {
		fg = pal.TextMuted
	}
	btn.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			cds.IconView(c, "stop", cds.IconSizeSM, fg)
		})
		cds.ApplyPressVisual(c, wrap, pressed)
	})
	if !stopping && btn.Clicked() {
		onStop()
	}
}

// --- Send / Stop / Steer / Compact ---

func (a *App) sendBotMessage(tabID, text string) bool {
	return a.sendBotInput(tabID, text, &cds.ComposerAttachments{})
}

func (a *App) companionEntryForTab(tabID string) (botCompanionEntry, bool) {
	if slug, _, ok := parseCompanionTabID(tabID); ok {
		for _, bz := range a.bot.companions {
			if bz.Spec.Slug == slug {
				return bz, true
			}
		}
		return botCompanionEntry{}, false
	}
	return a.activeCompanionEntry()
}

func (a *App) sendBotInput(tabID, text string, attachments *cds.ComposerAttachments) bool {
	return a.sendBotInputWithOptions(tabID, text, attachments, "", false)
}

func (a *App) sendBotInputWithOptions(tabID, text string, attachments *cds.ComposerAttachments, msgID string, allowInactive bool) bool {
	text = strings.TrimSpace(text)
	bz, ok := a.companionEntryForTab(tabID)
	if !ok {
		return false
	}
	displayText, modelInstruction, _ := a.splitSlashSkillForSend(bz, text)
	return a.sendBotPreparedInput(tabID, displayText, modelInstruction, attachments, msgID, allowInactive)
}

func (a *App) sendBotPreparedInput(tabID, displayText, modelInstruction string, attachments *cds.ComposerAttachments, msgID string, allowInactive bool) bool {
	displayText = strings.TrimSpace(displayText)
	svc := a.deps.Tangma
	if attachments == nil {
		attachments = &cds.ComposerAttachments{}
	}
	bz, ok := a.companionEntryForTab(tabID)
	if tabID == "" || (!allowInactive && tabID != a.bot.activeTabID) || (displayText == "" && len(attachments.Files) == 0) || !ok || a.bot.deletingCompanions[bz.Spec.Slug] {
		return false
	}
	th := a.ensureThread(tabID)
	if th.stopping || th.deleting || th.retracting || th.turnDone != nil || a.isThreadRunning(tabID) {
		return false
	}
	if svc == nil {
		th.lastError = "对话引擎不可用，暂时无法发送消息。"
		return false
	}

	providerID, model := a.botRunModel(bz.Spec)
	if resolve := svc.Deps.Start.ResolveModel; resolve != nil {
		var err error
		providerID, model, err = resolve(bz.Spec.ProviderID, bz.Spec.Model)
		if err != nil {
			th.lastError, th.lastErrAction = err.Error(), "settings"
			return false
		}
	}
	if providerID == "" && (th.restartSession || !svc.HasSession(tabID)) {
		th.lastError = "尚未配置可用的模型服务商，请前往设置。"
		th.lastErrAction = "settings"
		return false
	}
	if model == "" {
		model = configuredModel(a.bot.providers, providerID, model).ID
	}
	nativeImages := configuredModelSupportsImages(a.bot.providers, providerID, model)
	input, err := attachments.MessageWithVision(displayText, nativeImages, a.hasConfiguredVisionModel())
	if err != nil {
		attachments.Error = err.Error()
		return false
	}
	appendSlashSkillInstruction(&input, modelInstruction)
	*attachments = cds.ComposerAttachments{}
	turnDeps := a.resolveTurnDeps(tabID, svc)
	path, _ := a.resolveSessionPath(tabID)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	th.stopTurn, th.turnDone = cancel, done
	th.loadGen++
	th.loading = false
	first := len(th.messages)
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		msgID = rand.Text()
	}
	input.MsgID = msgID
	th.messages = append(th.messages, botMessage{Role: "user", Content: input.Content, Attachments: input.Attachments, MsgID: msgID, Lane: events.LaneDeep})
	th.invalidateRenderRows()
	a.refreshCompanionLastMessageForTab(tabID)
	if !allowInactive {
		th.clearComposerDraft()
	}
	th.lastError, th.lastErrAction, th.lastNotice = "", "", ""
	th.activeRunID = ""
	th.plan, th.turnInput, th.turnCacheRead, th.turnCacheWrite = nil, 0, 0, 0
	th.running, th.deepActive, th.pinToBottom = true, true, true
	th.list.ScrollToEnd()
	th.streamModel, th.streamLane = model, events.LaneDeep
	restart := th.restartSession
	th.restartSession = false

	go func() {
		defer cancel()
		defer close(done)
		var records []agent.Message
		err := ctx.Err()
		if err == nil {
			err = startBotSession(svc, tabID, providerID, model, restart)
			if err == nil {
				var offset int64
				if info, statErr := os.Stat(path); statErr == nil {
					offset = info.Size()
				}
				err = sendNativeTurn(ctx, svc, tabID, input, turnDeps)
				if path != "" {
					_, _ = sessionlog.Visit(path, func(record sessionlog.Record) error {
						if record.Offset >= offset && record.IsConversation() && record.MsgID != "" {
							records = append(records, record.Message)
						}
						return nil
					})
				}
			}
		}
		a.postBotUI(func() {
			if th.deleting || a.bot.deletingCompanions[bz.Spec.Slug] {
				return
			}
			th.stopTurn, th.turnDone = nil, nil
			if restart && !svc.HasSession(tabID) {
				th.restartSession = true
			}
			stopping := th.stopping
			th.stopping = false
			if th.running {
				var reason string
				switch {
				case stopping:
					reason = string(events.StopReasonAborted)
				case err != nil:
					reason = string(events.StopReasonError)
				}
				a.finishBotRun(th, reason)
				if stopping {
					a.Notify("已停止生成")
				}
			}
			if err != nil && !stopping && th.lastError == "" {
				th.lastError, th.lastErrAction = localizeStartOrSendError(err)
				summary, _ := cds.SummarizeError(th.lastError)
				a.Notify(summary)
			}
			syncBotJournalIDs(th.messages[first:], th.activeRunID, records)
		})
	}()
	return true
}

func isUnpersistedRetractErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "not found")
}

func findRetractableInThread(th *botThread, msgID string) (string, bool) {
	if th == nil || msgID == "" {
		return "", false
	}
	for i := range th.messages {
		if th.messages[i].Role == "user" && th.messages[i].MsgID == msgID {
			return th.messages[i].Content, true
		}
	}
	for i := range th.pendingAsides {
		if th.pendingAsides[i].userMsg.MsgID == msgID {
			return th.pendingAsides[i].userMsg.Content, true
		}
	}
	return "", false
}

func removeRetractedFromThread(th *botThread, msgID string) []agent.Attachment {
	for i := range th.messages {
		if th.messages[i].Role == "user" && th.messages[i].MsgID == msgID {
			files := append([]agent.Attachment(nil), th.messages[i].Attachments...)
			th.messages = th.messages[:i]
			th.pendingAsides = nil
			th.invalidateRenderRows()
			return files
		}
	}
	for i := range th.pendingAsides {
		if th.pendingAsides[i].userMsg.MsgID == msgID {
			files := append([]agent.Attachment(nil), th.pendingAsides[i].userMsg.Attachments...)
			th.pendingAsides = th.pendingAsides[:i]
			return files
		}
	}
	return nil
}

// retractBotMessage stops any active run if needed, truncates the journal from
// msgID (falling back cleanly if the optimistic message was not yet persisted),
// and restores the message text/quotes/attachments into the composer draft.
func (a *App) retractBotMessage(th *botThread, msgID string) {
	if th == nil || th.deleting || th.retracting || msgID == "" {
		return
	}
	path, err := a.resolveSessionPath(th.tabID)
	if err != nil {
		a.Notify("撤回失败：" + localizeBackendError(err))
		return
	}
	th.loadGen++
	th.loading = false
	th.retracting = true
	if th.running && !th.stopping {
		a.stopBotRun(th.tabID)
	}
	waitDone := th.turnDone
	svc, tabID := a.deps.Tangma, th.tabID
	go func() {
		if waitDone != nil {
			<-waitDone
		}
		var text string
		var err error
		if svc != nil && svc.HasSession(tabID) {
			text, err = svc.TruncateFrom(tabID, path, msgID)
		} else {
			text, _, err = tangma.TruncateJournalFrom(path, msgID)
		}
		a.postBotUI(func() {
			th.retracting = false
			if a.bot.threads[tabID] != th || th.deleting {
				return
			}
			if err != nil && isUnpersistedRetractErr(err) {
				if memText, ok := findRetractableInThread(th, msgID); ok {
					text = memText
					err = nil
				}
			}
			if err != nil {
				a.Notify("撤回失败：" + localizeBackendError(err))
				return
			}
			retractedFiles := removeRetractedFromThread(th, msgID)
			if len(th.messages) == 0 {
				th.contextTokens, th.turnTokens = 0, 0
				th.inputTokens, th.cacheReadTokens, th.cacheWriteTokens = 0, 0, 0
				th.lastInputTokens, th.lastCacheReadTokens, th.lastCacheWriteTokens, th.hasLastCache = 0, 0, 0, false
				th.turnInput, th.turnCacheRead, th.turnCacheWrite = 0, 0, 0
				th.compactCount = 0
			} else {
				th.contextTokens = estimateBotMessages(th.messages, th.contextWindow)
			}
			a.refreshCompanionLastMessageForTab(tabID)
			if len(retractedFiles) > 0 {
				var paths []string
				for _, f := range retractedFiles {
					if strings.TrimSpace(f.Path) != "" {
						if _, statErr := os.Stat(f.Path); statErr == nil {
							paths = append(paths, f.Path)
						}
					}
				}
				if len(paths) > 0 {
					th.attachments.AddPaths(paths...)
				}
				if strings.TrimSpace(text) == agent.ImagePlaceholder {
					text = ""
				}
			}
			quotes, body := cds.ParseUserMessageQuotes(text)
			var knownSkills []botInlineToken
			if bz, ok := a.companionEntryForTab(tabID); ok {
				for _, sk := range a.enabledSkillsForCompanion(bz) {
					knownSkills = append(knownSkills, botInlineToken{
						Kind: botInlineSkill,
						Name: sk.Name,
						Path: sk.Path,
					})
				}
			}
			th.prependInlineQuotesAndText(quotes, body, knownSkills)
			a.Notify("已撤回，可修改后重新发送")
		})
	}()
}

// A stop may arrive before Register or before Send acquires the session lock.
// Arm cancellation after registration; Stop also prevents a not-yet-started Send.
func sendNativeTurn(ctx context.Context, svc *tangma.Service, tabID string, input agent.Message, deps tangma.Deps) error {
	stopped := make(chan struct{})
	disarm := context.AfterFunc(ctx, func() {
		svc.Stop(tabID, "user")
		close(stopped)
	})
	err := ctx.Err()
	if err == nil {
		err = svc.SendMessage(tabID, input, deps)
	}
	if !disarm() {
		<-stopped
		_ = svc.Close(tabID)
	}
	return err
}

func (a *App) stopBotRun(tabID string) {
	th := a.bot.threads[tabID]
	if th == nil || !th.running || th.stopping {
		return
	}
	th.stopping = true
	if th.stopTurn != nil {
		th.stopTurn()
		return
	}
	svc := a.deps.Tangma
	if svc == nil {
		th.stopping = false
		a.finishBotRun(th, string(events.StopReasonAborted))
		return
	}
	done := make(chan struct{})
	th.turnDone = done
	go func() {
		defer close(done)
		_ = stopAndCloseBotSession(svc, tabID, "user")
		a.postBotUI(func() {
			if !th.deleting {
				th.stopping, th.turnDone = false, nil
				a.finishBotRun(th, string(events.StopReasonAborted))
			}
		})
	}()
}

func removePendingAsideByID(th *botThread, msgID string) {
	_, _ = takePendingAsideByID(th, msgID)
}

func takePendingAsideByID(th *botThread, msgID string) (botPendingAside, bool) {
	if th == nil || msgID == "" {
		return botPendingAside{}, false
	}
	for i := range th.pendingAsides {
		if th.pendingAsides[i].userMsg.MsgID == msgID {
			item := th.pendingAsides[i]
			th.pendingAsides = append(th.pendingAsides[:i], th.pendingAsides[i+1:]...)
			return item, true
		}
	}
	return botPendingAside{}, false
}

func hasRunningPendingAside(th *botThread) bool {
	if th == nil {
		return false
	}
	for i := range th.pendingAsides {
		if !th.pendingAsides[i].done {
			return true
		}
	}
	return false
}

func hasMessageWithID(messages []botMessage, role, msgID string) bool {
	if msgID == "" {
		return false
	}
	for i := range messages {
		if messages[i].Role == role && messages[i].MsgID == msgID {
			return true
		}
	}
	return false
}

func isExplicitBTWPrompt(text string) bool {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/btw") {
		return false
	}
	after := trimmed[len("/btw"):]
	if after == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(after)
	if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
		return false
	}
	return strings.TrimSpace(after) != ""
}

func findPendingAsideForEvent(th *botThread, replyToMsgID string) *botPendingAside {
	if th == nil || len(th.pendingAsides) == 0 {
		return nil
	}
	if replyToMsgID != "" {
		for i := range th.pendingAsides {
			if th.pendingAsides[i].userMsg.MsgID == replyToMsgID {
				return &th.pendingAsides[i]
			}
		}
		return nil
	}
	for i := len(th.pendingAsides) - 1; i >= 0; i-- {
		if !th.pendingAsides[i].done {
			return &th.pendingAsides[i]
		}
	}
	return &th.pendingAsides[len(th.pendingAsides)-1]
}

func appendSlashSkillInstruction(input *agent.Message, modelInstruction string) {
	if input == nil || strings.TrimSpace(modelInstruction) == "" {
		return
	}
	if strings.TrimSpace(input.AttachmentText) != "" {
		input.AttachmentText = modelInstruction + "\n\n" + input.AttachmentText
	} else {
		input.AttachmentText = modelInstruction
	}
}

func botSteerModeBadge(mode events.SteerMode) (string, cds.Tone) {
	switch mode {
	case events.SteerInject:
		return "已注入主任务", cds.ToneBrand
	case events.SteerPivot:
		return "已切换主任务方向", cds.ToneWarning
	case events.SteerFollowup:
		return "已转交主任务跟进", cds.ToneNeutral
	default:
		return "", cds.ToneNeutral
	}
}

func isTurnEndedSteerError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, tangma.ErrTurnNotAccepting) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "当前轮次尚未开始或已结束") ||
		strings.Contains(msg, "session not found") ||
		strings.Contains(msg, "not running")
}

func restoreBotSteerDraft(th *botThread, text string, files cds.ComposerAttachments) {
	if th == nil {
		return
	}
	if text != "" {
		quotes, body := cds.ParseUserMessageQuotes(text)
		th.prependInlineQuotesAndText(quotes, body, nil)
	}
	if len(files.Files) > 0 {
		th.attachments.Files = append(files.Files, th.attachments.Files...)
	}
}

func (a *App) fallbackSteerToSend(tabID, msgID, text string, files cds.ComposerAttachments) {
	th := a.bot.threads[tabID]
	if th == nil || th.deleting {
		return
	}
	if th.turnDone == nil && !a.isThreadRunning(tabID) {
		if !a.sendBotInputWithOptions(tabID, text, &files, msgID, true) {
			restoreBotSteerDraft(th, text, files)
		}
		return
	}
	if th.turnDone == nil {
		th.deferredSteers = append(th.deferredSteers, botDeferredSteer{msgID: msgID, text: text, files: files})
		return
	}
	done := th.turnDone
	go func() {
		<-done
		a.postBotUI(func() {
			cur := a.bot.threads[tabID]
			if cur == nil || cur.deleting {
				return
			}
			if !a.sendBotInputWithOptions(tabID, text, &files, msgID, true) {
				restoreBotSteerDraft(cur, text, files)
			}
		})
	}()
}

func (a *App) steerBotRun(tabID, text string, attachments *cds.ComposerAttachments) bool {
	text = strings.TrimSpace(text)
	displayText := text
	modelInstruction := ""
	if bz, ok := a.companionEntryForTab(tabID); ok {
		displayText, modelInstruction, _ = a.splitSlashSkillForSend(bz, text)
	}
	return a.steerBotPreparedRun(tabID, displayText, modelInstruction, attachments)
}

func (a *App) steerBotPreparedRun(tabID, displayText, modelInstruction string, attachments *cds.ComposerAttachments) bool {
	displayText = strings.TrimSpace(displayText)
	th, svc := a.bot.threads[tabID], a.deps.Tangma
	if th == nil {
		return false
	}
	if attachments == nil {
		attachments = &cds.ComposerAttachments{}
	}
	if displayText == "" && len(attachments.Files) == 0 {
		return false
	}
	if !th.running || th.stopping || th.deleting || svc == nil {
		a.Notify("补充提示失败：会话不可用")
		return false
	}
	supportsImages := true
	if bz, ok := a.companionEntryForTab(tabID); ok {
		providerID, model := a.botRunModel(bz.Spec)
		if model == "" {
			model = configuredModel(a.bot.providers, providerID, model).ID
		}
		if providerID != "" {
			supportsImages = configuredModelSupportsImages(a.bot.providers, providerID, model)
		}
	}
	input, err := attachments.MessageWithVision(displayText, supportsImages, a.hasConfiguredVisionModel())
	if err != nil {
		attachments.Error = err.Error()
		return false
	}
	appendSlashSkillInstruction(&input, modelInstruction)
	savedFiles := *attachments
	*attachments = cds.ComposerAttachments{}
	th.clearComposerDraft()

	msgID := rand.Text()
	input.MsgID = msgID
	pending := botPendingAside{
		userMsg: botMessage{Role: "user", Content: input.Content, Attachments: input.Attachments, MsgID: msgID, Lane: events.LaneReflex},
		rawText: displayText,
		files:   savedFiles,
		done:    true,
	}
	if svc.SupportsAside(tabID) {
		if isExplicitBTWPrompt(input.Content) {
			pending.done = false
		}
		emit := func(_ string, ev events.Event) {
			if a.deps.Events != nil {
				a.deps.Events.Emit(ev)
				return
			}
			a.onEvent(ev)
		}
		th.pendingAsides = append(th.pendingAsides, pending)
		if err := svc.DispatchAsideMessage(tabID, input, emit); err != nil {
			removePendingAsideByID(th, msgID)
			if isTurnEndedSteerError(err) {
				a.fallbackSteerToSend(tabID, msgID, displayText, savedFiles)
				return true
			}
			restoreBotSteerDraft(th, displayText, savedFiles)
			a.Notify("补充提示失败：" + localizeBackendError(err))
			return false
		}
		th.pinToBottom = true
		th.list.ScrollToEnd()
		return true
	}
	th.pendingAsides = append(th.pendingAsides, pending)
	th.pinToBottom = true
	th.list.ScrollToEnd()
	go func() {
		if err := svc.SteerMessage(tabID, events.SteerInject, input); err != nil {
			a.postBotUI(func() {
				if th.deleting || a.bot.threads[tabID] != th {
					return
				}
				removePendingAsideByID(th, msgID)
				if isTurnEndedSteerError(err) {
					a.fallbackSteerToSend(tabID, msgID, displayText, savedFiles)
					return
				}
				restoreBotSteerDraft(th, displayText, savedFiles)
				a.Notify("补充提示失败：" + localizeBackendError(err))
			})
		}
	}()
	return true
}
