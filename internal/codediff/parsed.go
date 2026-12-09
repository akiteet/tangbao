package codediff

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// DefaultMaxDiffLines caps parsed display rows for a single file so huge
	// generated or lock files never stall UI rendering.
	DefaultMaxDiffLines = 4000
	// DefaultMaxLineRunes caps individual display line lengths so minified
	// single-line bundles never freeze text shaping.
	DefaultMaxLineRunes = 400
)

// DiffLineKind classifies a pre-parsed row for zero-allocation UI rendering.
type DiffLineKind uint8

const (
	DiffLineContext DiffLineKind = iota
	DiffLineAdd
	DiffLineDel
	DiffLineHunk
	DiffLineNotice
	DiffLineEmpty // filler side in split view
)

// UnifiedRow is a display-ready line for unified diff mode.
type UnifiedRow struct {
	Kind    DiffLineKind
	OldLine int
	NewLine int
	OldNum  string
	NewNum  string
	Prefix  string
	Text    string
	Clipped bool
}

// SplitRow is a display-ready side-by-side row for split diff mode.
type SplitRow struct {
	Kind      DiffLineKind // DiffLineHunk / DiffLineNotice for full-width rows; otherwise DiffLineContext
	Header    string
	LeftKind  DiffLineKind
	LeftNum   string
	LeftText  string
	RightKind DiffLineKind
	RightNum  string
	RightText string
}

// ParsedDiff holds the pre-parsed, display-ready rows for a single file patch.
// It is constructed once off the UI thread and reused across frames without
// re-splitting strings or formatting line numbers inside View().
type ParsedDiff struct {
	Path          string
	Binary        bool
	Truncated     bool
	OmittedLines  int
	TotalLines    int
	Additions     int
	Deletions     int
	UnifiedRows   []UnifiedRow
	SplitRows     []SplitRow
}

// ParseUnifiedDiff parses a unified git diff patch once into flat UnifiedRows
// and paired SplitRows with safe line count and line length bounds.
func ParseUnifiedDiff(path, raw string, maxLines, maxLineRunes int) *ParsedDiff {
	if maxLines <= 0 {
		maxLines = DefaultMaxDiffLines
	}
	if maxLineRunes <= 0 {
		maxLineRunes = DefaultMaxLineRunes
	}

	pd := &ParsedDiff{Path: path}
	if strings.TrimSpace(raw) == "" {
		return pd
	}

	lines := strings.Split(raw, "\n")
	inHunk := false
	oldLine, newLine := 0, 0
	var pendingDel []UnifiedRow
	var pendingAdd []UnifiedRow

	flushPairs := func() {
		if len(pendingDel) == 0 && len(pendingAdd) == 0 {
			return
		}
		n := len(pendingDel)
		if len(pendingAdd) > n {
			n = len(pendingAdd)
		}
		for i := 0; i < n; i++ {
			sr := SplitRow{
				Kind:      DiffLineContext,
				LeftKind:  DiffLineEmpty,
				RightKind: DiffLineEmpty,
			}
			if i < len(pendingDel) {
				d := pendingDel[i]
				sr.LeftKind = DiffLineDel
				sr.LeftNum = d.OldNum
				sr.LeftText = d.Text
			}
			if i < len(pendingAdd) {
				a := pendingAdd[i]
				sr.RightKind = DiffLineAdd
				sr.RightNum = a.NewNum
				sr.RightText = a.Text
			}
			pd.SplitRows = append(pd.SplitRows, sr)
		}
		pendingDel = pendingDel[:0]
		pendingAdd = pendingAdd[:0]
	}

	for i := 0; i < len(lines); i++ {
		line := strings.TrimSuffix(lines[i], "\r")

		if strings.HasPrefix(line, "Binary files ") || line == "GIT binary patch" {
			pd.Binary = true
			continue
		}

		if strings.HasPrefix(line, "@@ ") {
			flushPairs()
			os, ns, ok := parseUnifiedHunkStarts(line)
			if !ok {
				continue
			}
			inHunk = true
			oldLine, newLine = os, ns
			pd.TotalLines++
			if len(pd.UnifiedRows) < maxLines {
				header, clipped := clipLineRunes(line, maxLineRunes)
				pd.UnifiedRows = append(pd.UnifiedRows, UnifiedRow{
					Kind:    DiffLineHunk,
					Prefix:  "@@",
					Text:    header,
					Clipped: clipped,
				})
				pd.SplitRows = append(pd.SplitRows, SplitRow{
					Kind:   DiffLineHunk,
					Header: header,
				})
			} else {
				pd.Truncated = true
				pd.OmittedLines++
			}
			continue
		}

		if !inHunk {
			continue
		}

		if strings.HasPrefix(line, "diff --git ") ||
			strings.HasPrefix(line, "--- ") ||
			strings.HasPrefix(line, "+++ ") {
			flushPairs()
			inHunk = false
			continue
		}

		if line == "" {
			if i == len(lines)-1 {
				continue
			}
			// Treat blank line inside hunk as empty context line.
			line = " "
		}

		switch line[0] {
		case '\\':
			// "\ No newline at end of file"
			continue
		case '+':
			pd.Additions++
			pd.TotalLines++
			if len(pd.UnifiedRows) >= maxLines {
				pd.Truncated = true
				pd.OmittedLines++
				newLine++
				continue
			}
			txt, clipped := clipLineRunes(line[1:], maxLineRunes)
			row := UnifiedRow{
				Kind:    DiffLineAdd,
				NewLine: newLine,
				NewNum:  strconv.Itoa(newLine),
				Prefix:  "+",
				Text:    txt,
				Clipped: clipped,
			}
			newLine++
			pd.UnifiedRows = append(pd.UnifiedRows, row)
			pendingAdd = append(pendingAdd, row)
		case '-':
			pd.Deletions++
			pd.TotalLines++
			if len(pd.UnifiedRows) >= maxLines {
				pd.Truncated = true
				pd.OmittedLines++
				oldLine++
				continue
			}
			txt, clipped := clipLineRunes(line[1:], maxLineRunes)
			row := UnifiedRow{
				Kind:    DiffLineDel,
				OldLine: oldLine,
				OldNum:  strconv.Itoa(oldLine),
				Prefix:  "-",
				Text:    txt,
				Clipped: clipped,
			}
			oldLine++
			pd.UnifiedRows = append(pd.UnifiedRows, row)
			pendingDel = append(pendingDel, row)
		case ' ':
			flushPairs()
			pd.TotalLines++
			if len(pd.UnifiedRows) >= maxLines {
				pd.Truncated = true
				pd.OmittedLines++
				oldLine++
				newLine++
				continue
			}
			txt, clipped := clipLineRunes(line[1:], maxLineRunes)
			oStr := strconv.Itoa(oldLine)
			nStr := strconv.Itoa(newLine)
			pd.UnifiedRows = append(pd.UnifiedRows, UnifiedRow{
				Kind:    DiffLineContext,
				OldLine: oldLine,
				NewLine: newLine,
				OldNum:  oStr,
				NewNum:  nStr,
				Prefix:  " ",
				Text:    txt,
				Clipped: clipped,
			})
			pd.SplitRows = append(pd.SplitRows, SplitRow{
				Kind:      DiffLineContext,
				LeftKind:  DiffLineContext,
				LeftNum:   oStr,
				LeftText:  txt,
				RightKind: DiffLineContext,
				RightNum:  nStr,
				RightText: txt,
			})
			oldLine++
			newLine++
		default:
			flushPairs()
			inHunk = false
		}
	}
	flushPairs()

	if pd.Truncated && pd.OmittedLines > 0 {
		notice := fmt.Sprintf("内容较长，已截断省略后 %d 行（共 %d 行）以保持界面流畅", pd.OmittedLines, pd.TotalLines)
		pd.UnifiedRows = append(pd.UnifiedRows, UnifiedRow{
			Kind:   DiffLineNotice,
			Prefix: "!",
			Text:   notice,
		})
		pd.SplitRows = append(pd.SplitRows, SplitRow{
			Kind:   DiffLineNotice,
			Header: notice,
		})
	} else if pd.Binary && len(pd.UnifiedRows) == 0 {
		notice := "二进制文件变更，不显示行级差异"
		pd.UnifiedRows = append(pd.UnifiedRows, UnifiedRow{
			Kind:   DiffLineNotice,
			Prefix: "!",
			Text:   notice,
		})
		pd.SplitRows = append(pd.SplitRows, SplitRow{
			Kind:   DiffLineNotice,
			Header: notice,
		})
	}
	return pd
}

func parseUnifiedHunkStarts(line string) (oldStart, newStart int, ok bool) {
	end := strings.Index(line[3:], " @@")
	if end < 0 {
		return 0, 0, false
	}
	fields := strings.Fields(line[3 : 3+end])
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "-") || !strings.HasPrefix(fields[1], "+") {
		return 0, 0, false
	}
	oPart, _, _ := strings.Cut(fields[0][1:], ",")
	nPart, _, _ := strings.Cut(fields[1][1:], ",")
	os, err1 := strconv.Atoi(oPart)
	ns, err2 := strconv.Atoi(nPart)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	if os <= 0 {
		os = 1
	}
	if ns <= 0 {
		ns = 1
	}
	return os, ns, true
}

func clipLineRunes(s string, maxRunes int) (string, bool) {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s, false
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s, false
	}
	count := 0
	for idx := range s {
		if count == maxRunes {
			return s[:idx] + " …（行过长已截断）", true
		}
		count++
	}
	return s, false
}
