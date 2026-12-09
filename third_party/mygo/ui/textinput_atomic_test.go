package ui

import (
	"testing"
	"unicode/utf8"
)

func TestTextKeySetSelectionAfterSetText(t *testing.T) {
	draft := "/ans"
	var area *node
	tt := coreNewTester(func(c *context) {
		area = coreTextAreaBase(c, &draft).Width(300).Label("Composer").AutoFocus()
		area.OnTextKey(func(k TextKey) bool {
			if k.Key == KeyTab || k.Key == KeyEnter {
				picked := "/answer-me-with-html "
				k.SetText(picked)
				end := utf8.RuneCountInString(picked)
				k.SetSelection(end, end)
				return true
			}
			return false
		})
	}, 360, 120)

	// Start with caret at end of "/ans" (offset 4).
	area.SetTextSelection(4, 4)
	tt.Frame()

	tt.Key(0, KeyTab)
	tt.Frame()

	want := "/answer-me-with-html "
	if draft != want {
		t.Fatalf("draft = %q, want %q", draft, want)
	}
	wantEnd := utf8.RuneCountInString(want)
	a, b := area.TextSelection()
	if a != wantEnd || b != wantEnd {
		t.Fatalf("selection after Tab = (%d, %d), want (%d, %d)", a, b, wantEnd, wantEnd)
	}
	if area.st.editor.visualSelection {
		t.Errorf("visualSelection should be false after SetSelection")
	}
}

func TestAtomicTextRangeNavigationAndEdits(t *testing.T) {
	newHarness := func(initial string, atomic bool) (*Tester, **node, *string) {
		draft := initial
		var area *node
		tt := coreNewTester(func(c *context) {
			area = coreTextAreaBase(c, &draft).Width(320).Label("Composer").AutoFocus()
			if len(draft) >= 7 && draft[:7] == "/skill " {
				area.TextRanges(
					TextRange{Start: 0, End: 6, Color: RGB(200, 80, 40), Weight: 700},
					TextRange{Start: 0, End: 7, Atomic: atomic},
				)
			}
		}, 380, 120)
		return tt, &area, &draft
	}

	t.Run("Left and Right jump over atomic range", func(t *testing.T) {
		tt, areaPtr, _ := newHarness("/skill hello", true)
		(*areaPtr).SetTextSelection(7, 7)
		tt.Frame()

		// Left from 7 jumps directly to 0.
		tt.Key(0, KeyLeft)
		tt.Frame()
		if a, b := (*areaPtr).TextSelection(); a != 0 || b != 0 {
			t.Fatalf("after Left from 7: got (%d, %d), want (0, 0)", a, b)
		}

		// Right from 0 jumps directly to 7.
		tt.Key(0, KeyRight)
		tt.Frame()
		if a, b := (*areaPtr).TextSelection(); a != 7 || b != 7 {
			t.Fatalf("after Right from 0: got (%d, %d), want (7, 7)", a, b)
		}
	})

	t.Run("Shift+Left and Shift+Right select full atomic range", func(t *testing.T) {
		tt, areaPtr, _ := newHarness("/skill hello", true)
		(*areaPtr).SetTextSelection(7, 7)
		tt.Frame()

		tt.Key(Shift, KeyLeft)
		tt.Frame()
		if a, b := (*areaPtr).TextSelection(); a != 0 || b != 7 {
			t.Fatalf("after Shift+Left from 7: got (%d, %d), want (0, 7)", a, b)
		}

		(*areaPtr).SetTextSelection(0, 0)
		tt.Frame()
		tt.Key(Shift, KeyRight)
		tt.Frame()
		if a, b := (*areaPtr).TextSelection(); a != 0 || b != 7 {
			t.Fatalf("after Shift+Right from 0: got (%d, %d), want (0, 7)", a, b)
		}
	})

	t.Run("Click snaps out of atomic interior and double-click selects full token", func(t *testing.T) {
		tt, areaPtr, _ := newHarness("/skill hello", true)
		tt.Frame()
		ed := (*areaPtr).st.editor

		// Find x coordinate of rune 2 (closer to 0) and rune 5 (closer to 7).
		x2, y2, h2 := ed.area.caretAt(ed, 2, 0)
		ed.press(ed.originX+x2, ed.originY+float32(y2)+h2/2, 1, 0)
		ed.release()
		if a, b := ed.selection(); a != 0 || b != 0 {
			t.Fatalf("click near start (rune 2): got (%d, %d), want (0, 0)", a, b)
		}

		x5, y5, h5 := ed.area.caretAt(ed, 5, 0)
		ed.press(ed.originX+x5, ed.originY+float32(y5)+h5/2, 1, 0)
		ed.release()
		if a, b := ed.selection(); a != 7 || b != 7 {
			t.Fatalf("click near end (rune 5): got (%d, %d), want (7, 7)", a, b)
		}

		// Double-click inside atomic range selects [0, 7).
		ed.press(ed.originX+x2, ed.originY+float32(y2)+h2/2, 2, 0)
		ed.release()
		if a, b := ed.selection(); a != 0 || b != 7 {
			t.Fatalf("double-click inside atomic range: got (%d, %d), want (0, 7)", a, b)
		}
	})

	t.Run("Backspace at end deletes full atomic range", func(t *testing.T) {
		tt, areaPtr, draft := newHarness("/skill hello", true)
		(*areaPtr).SetTextSelection(7, 7)
		tt.Frame()

		tt.Key(0, KeyBackspace)
		tt.Frame()
		if *draft != "hello" {
			t.Fatalf("draft after Backspace at 7 = %q, want %q", *draft, "hello")
		}
		if a, b := (*areaPtr).TextSelection(); a != 0 || b != 0 {
			t.Fatalf("selection after Backspace = (%d, %d), want (0, 0)", a, b)
		}
	})

	t.Run("Delete at start deletes full atomic range", func(t *testing.T) {
		tt, areaPtr, draft := newHarness("/skill hello", true)
		(*areaPtr).SetTextSelection(0, 0)
		tt.Frame()

		tt.Key(0, KeyDelete)
		tt.Frame()
		if *draft != "hello" {
			t.Fatalf("draft after Delete at 0 = %q, want %q", *draft, "hello")
		}
		if a, b := (*areaPtr).TextSelection(); a != 0 || b != 0 {
			t.Fatalf("selection after Delete = (%d, %d), want (0, 0)", a, b)
		}
	})

	t.Run("Typing at boundary does not mutate atomic range", func(t *testing.T) {
		tt, areaPtr, draft := newHarness("/skill hello", true)
		(*areaPtr).SetTextSelection(7, 7)
		tt.Frame()

		tt.Type("!")
		tt.Frame()
		if *draft != "/skill !hello" {
			t.Fatalf("draft after typing at boundary 7 = %q, want %q", *draft, "/skill !hello")
		}
	})

	t.Run("Non-atomic TextRange preserves normal behavior", func(t *testing.T) {
		tt, areaPtr, draft := newHarness("/skill hello", false)
		(*areaPtr).SetTextSelection(7, 7)
		tt.Frame()

		tt.Key(0, KeyLeft)
		tt.Frame()
		if a, b := (*areaPtr).TextSelection(); a != 6 || b != 6 {
			t.Fatalf("non-atomic Left from 7: got (%d, %d), want (6, 6)", a, b)
		}

		tt.Key(0, KeyBackspace)
		tt.Frame()
		if *draft != "/skil hello" {
			t.Fatalf("non-atomic Backspace at 6 = %q, want %q", *draft, "/skil hello")
		}
	})
}
