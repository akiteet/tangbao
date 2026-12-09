package ui

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/internal/text"
)

type editKind uint8

const (
	editKey editKind = iota
	editInsert
	editCompose
	editCommand
)

type editEvent struct {
	kind  editKind
	mods  Modifiers
	key   Key
	text  string
	caret int
	// replace makes an insertion or a composition take the runes from to
	// to instead of the selection, as an input method asked.
	replace  bool
	from, to int
}

// editor is the state of a text input: the text, the caret, the selection,
// the composition of an input method, undo history and what the last frame
// laid out.
type editor struct {
	buf       buffer
	graphemes graphemes
	editorSelection
	compose            string
	composeCaret       int
	composeSelected    TextInputRange
	compositionActive  bool // one undo transaction for preedit and its commit
	client             *widgetTextInput
	value              *string
	nativeDirty        bool
	nativeValue        string // bound value before the next widget build publishes input
	document           *TextBuffer
	published          TextSnapshot
	bufferDirty        bool
	nativeBufferBefore TextSnapshot
	queue              []editEvent
	multiline          bool
	readOnly           bool   // selectable text: selected and copied, not edited
	source             string // the text of selectable text
	password           bool
	// onPaste sees a paste before it is inserted (OnPaste).
	onPaste func(text string) bool
	// onTextKey sees a key before the editor takes it (OnTextKey).
	onTextKey func(k TextKey) bool
	// keying is set while onTextKey runs, as the TextKey numbered keySeq
	// is valid.
	keying bool
	keySeq uint64
	// leaveEmptyBackspace leaves Backspace to shortcuts while the text is
	// empty, as a token field's input does to take out a token.
	leaveEmptyBackspace bool
	// shown are the options the build before set, of the input the user
	// typed in, which its edits apply by (see withShown).
	shown editorOptions
	// lines are a text area's least and most lines (Lines), as high as its
	// wrapped text between them; zero for the paragraphs, at least three.
	lines       [2]int
	placeholder string
	// Placeholder color is paint-only and reset by each widget build.
	placeholderColor    Color
	placeholderColorSet bool
	// caretWidth is paint-only, in DIPs, and reset by each widget build.
	caretWidth float32
	// ranges style runs of the text (TextRanges): as given until apart is
	// set, then merged into runs apart, sorted by Start (sortRanges).
	ranges []TextRange
	apart  bool
	merge  rangeMerge
	// atomics are the sorted, non-overlapping Atomic TextRanges of this build.
	atomics []text.Range
	// paintStyles, paintSpans and painted hold what rangeSpans returns to
	// paint a text, used again for the next: painting keeps none.
	paintStyles []text.Span
	paintSpans  []Span
	painted     spanPaint
	// layout is what the last frame laid out of a single-line input or a
	// selectable text; area lays out a text area (textarea.go).
	layout           *text.Layout
	layoutVersion    uint64
	layoutGeneration uint64
	layoutCompose    string
	layoutPassword   bool
	area             *area
	// display maps runes of the text to runes of the layout, which shows
	// bullets for passwords and holds the composition.
	scrollX          float32
	originX, originY float32 // content box, relative to the element
	desiredX         float32
	hasDesired       bool
	undo, redo       []undoStep
	lastEdit         time.Time
	// now is the time, the engine's (engine.now), for what depends on it.
	now       func() time.Time
	coalesce  bool
	dragging  bool
	dragUnit  int // 1 rune, 2 word, 3 line
	dragStart [2]int
	pressMods Modifiers
	contentW  float32
}

func newEditor(now func() time.Time) *editor { return &editor{now: now} }

func (ed *editor) String() string { return ed.buf.string() }

// edit replaces the runes from a to z with s, and tells the area.
func (ed *editor) edit(a, z int, s string) {
	first, old, after := ed.buf.replace(a, z, s)
	if len(ed.atomics) > 0 {
		ed.shiftAtomics(a, z, utf8.RuneCountInString(s))
	}
	if ed.area != nil {
		ed.area.edited(&ed.buf, first, old, after)
	}
}

// editorOptions are the options of a text input that its fluent methods
// set in each build and its edits follow.
type editorOptions struct {
	readOnly, password bool
	onPaste            func(text string) bool
	onTextKey          func(k TextKey) bool
	atomics            []text.Range
}

// rebuild starts a build of the input: what the build before set becomes
// the options its pending edits apply by, and this build's start from
// the defaults.
func (ed *editor) rebuild() {
	prevAtomics := ed.shown.atomics[:0]
	ed.shown = editorOptions{ed.readOnly, ed.password, ed.onPaste, ed.onTextKey, ed.atomics}
	ed.readOnly, ed.password, ed.lines, ed.onPaste, ed.onTextKey = false, false, [2]int{}, nil, nil
	ed.atomics = prevAtomics
	ed.placeholderColorSet = false
	ed.caretWidth = 1
}

// withShown runs fn, which applies the user's edits, with the options of
// the build the user typed in: input reaches an input as its constructor
// returns, before this build's ReadOnly or OnPaste, and follows what the
// user saw.
func (ed *editor) withShown(fn func()) {
	now := editorOptions{ed.readOnly, ed.password, ed.onPaste, ed.onTextKey, ed.atomics}
	o := ed.shown
	ed.readOnly, ed.password, ed.onPaste, ed.onTextKey, ed.atomics = o.readOnly, o.password, o.onPaste, o.onTextKey, o.atomics
	fn()
	ed.shown.atomics = ed.atomics
	ed.readOnly, ed.password, ed.onPaste, ed.onTextKey, ed.atomics = now.readOnly, now.password, now.onPaste, now.onTextKey, now.atomics
}

// addAtomic records [start, end) as an atomic range, keeping ed.atomics sorted
// and merging strictly overlapping ranges (adjacent touching ranges stay separate).
func (ed *editor) addAtomic(start, end int) {
	start = max(start, 0)
	end = min(end, ed.buf.n)
	if end <= start {
		return
	}
	r := text.Range{Start: start, End: end}
	ed.atomics = append(ed.atomics, r)
	if len(ed.atomics) < 2 {
		return
	}
	// Insertion sort keeps the common case (1-2 ranges) allocation-free.
	for i := len(ed.atomics) - 1; i > 0 && ed.atomics[i].Start < ed.atomics[i-1].Start; i-- {
		ed.atomics[i], ed.atomics[i-1] = ed.atomics[i-1], ed.atomics[i]
	}
	out := ed.atomics[:1]
	for _, cur := range ed.atomics[1:] {
		last := &out[len(out)-1]
		if cur.Start < last.End {
			last.End = max(last.End, cur.End)
		} else {
			out = append(out, cur)
		}
	}
	ed.atomics = out
}

// shiftAtomics updates ed.atomics after replacing [a, z) with ins runes,
// removing any atomic range touched by the edit and shifting those after z.
func (ed *editor) shiftAtomics(a, z, ins int) {
	delta := ins - (z - a)
	out := ed.atomics[:0]
	for _, r := range ed.atomics {
		if r.End <= a {
			out = append(out, r)
		} else if r.Start >= z {
			r.Start += delta
			r.End += delta
			out = append(out, r)
		}
		// Any range overlapping [a, z) or strictly containing a==z is dropped.
	}
	ed.atomics = out
}

// atomicContaining returns the atomic range strictly containing pos (Start < pos < End).
func (ed *editor) atomicContaining(pos int) (text.Range, bool) {
	for _, r := range ed.atomics {
		if pos <= r.Start {
			break
		}
		if pos < r.End {
			return r, true
		}
	}
	return text.Range{}, false
}

// atomicRangeAt returns the atomic range covering pos (Start <= pos < End).
func (ed *editor) atomicRangeAt(pos int) (text.Range, bool) {
	for _, r := range ed.atomics {
		if pos < r.Start {
			break
		}
		if pos < r.End {
			return r, true
		}
	}
	return text.Range{}, false
}

// snapAtomic snaps pos out of any atomic range interior: dir < 0 snaps to Start,
// dir > 0 snaps to End, and dir == 0 snaps to the closer edge.
func (ed *editor) snapAtomic(pos, dir int) int {
	pos = max(0, min(pos, ed.buf.n))
	r, ok := ed.atomicContaining(pos)
	if !ok {
		return pos
	}
	switch {
	case dir < 0:
		return r.Start
	case dir > 0:
		return r.End
	default:
		if pos-r.Start <= r.End-pos {
			return r.Start
		}
		return r.End
	}
}

// expandAtomicRange expands [a, b) so it never partially overlaps an atomic range.
// For collapsed a == b, it expands only when a is strictly inside (Start, End).
func (ed *editor) expandAtomicRange(a, b int) (int, int) {
	if len(ed.atomics) == 0 {
		return a, b
	}
	for _, r := range ed.atomics {
		if a < r.End && b > r.Start {
			a = min(a, r.Start)
			b = max(b, r.End)
		}
	}
	return a, b
}

func (ed *editor) insert(s string) {
	if ed.readOnly {
		return
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	a, b := ed.selection()
	ranges := ed.selectedRanges()
	if len(ranges) == 0 {
		ea, eb := ed.expandAtomicRange(ed.caret, ed.caret)
		ed.record(ea == eb && a == b && utf8.RuneCountInString(s) == 1)
		ed.replace(ea, eb, s)
	} else {
		ed.record(false)
		if len(ed.atomics) > 0 {
			expanded := make([]text.Range, 0, len(ranges))
			for _, r := range ranges {
				ra, rb := ed.expandAtomicRange(r.Start, r.End)
				if n := len(expanded); n > 0 && ra <= expanded[n-1].End {
					expanded[n-1].End = max(expanded[n-1].End, rb)
				} else {
					expanded = append(expanded, text.Range{Start: ra, End: rb})
				}
			}
			ranges = expanded
		}
		for i := len(ranges) - 1; i >= 0; i-- {
			r := ranges[i]
			insert := ""
			if i == 0 {
				insert = s
			}
			ed.replace(r.Start, r.End, insert)
		}
	}
	ed.hasDesired = false
}

func (ed *editor) deleteRange(a, b int) {
	if a == b || ed.readOnly {
		return
	}
	a, b = ed.expandAtomicRange(a, b)
	ed.record(false)
	ed.replace(a, b, "")
	ed.hasDesired = false
}

func (ed *editor) commitCompose() {
	if ed.compose != "" {
		s := ed.compose
		ed.compose = ""
		ed.replace(ed.caret, ed.caret, s)
		if ed.client != nil {
			ed.client.publish()
		}
	}
	ed.composeCaret, ed.composeSelected = 0, TextInputRange{}
	ed.compositionActive = false
}

// process applies the input queued for the editor.
func (ed *editor) process(c *context, e *node) {
	st := e.st
	// The queue is taken first: a command may draw a nested frame, as GTK's
	// clipboard read does, which must not apply the same input again.
	queue := ed.queue
	ed.queue = nil
	for _, ev := range queue {
		if ev.replace {
			ed.anchor, ed.caret = min(ev.from, ed.buf.n), min(ev.to, ed.buf.n)
		}
		switch ev.kind {
		case editKey:
			ed.commitCompose()
			ed.key(c, st, ev)
		case editInsert:
			ed.compose = ""
			ed.insert(ev.text)
		case editCompose:
			if ed.readOnly {
				break
			}
			if ed.area != nil {
				ed.area.reveal = true
			}
			ed.compose = ev.text
			ed.composeCaret = max(0, min(ev.caret, utf8.RuneCountInString(ev.text)))
			if ev.text != "" {
				a, b := ed.selection()
				if a != b {
					ed.deleteRange(a, b)
				}
			}
		case editCommand:
			ed.commitCompose()
			ed.command(c, ev.text)
		}
	}
	clear(queue)
	if ed.queue == nil {
		ed.queue = queue[:0]
	}
	if ed.dragging && st.pressed {
		rt := c.rt
		x, y := st.local(rt.pointerX, rt.pointerY)
		ed.drag(x, y)
	}
}
