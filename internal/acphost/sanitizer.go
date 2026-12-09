package acphost

import (
	"log"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// ChatOutputSanitizer decodes and removes terminal controls across output chunks.
// A separate instance is required for each independent stream. It is not concurrent-safe.
type ChatOutputSanitizer struct {
	pending []byte
	state   byte
	bad     int
}

// Write consumes raw output bytes and returns the safe, decoded chat text.
func (s *ChatOutputSanitizer) Write(data []byte) string {
	s.pending = append(s.pending, data...)
	return s.decode(false)
}

// Flush finishes decoding at end of stream and discards unfinished escape sequences.
func (s *ChatOutputSanitizer) Flush() string {
	text := s.decode(true)
	s.logBad()
	s.state = 0
	return text
}

func (s *ChatOutputSanitizer) logBad() {
	if s.bad > 0 {
		log.Printf("chat output: dropped %d consecutive U+FFFD characters", s.bad)
		s.bad = 0
	}
}

func (s *ChatOutputSanitizer) decode(final bool) string {
	var out strings.Builder
	i := 0
	for i < len(s.pending) {
		data := s.pending[i:]
		if !final && !utf8.FullRune(data) {
			break
		}
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size == 1 && data[0] >= 0x81 && data[0] <= 0xfe {
			if len(data) < 2 && !final {
				break
			}
			if len(data) >= 2 {
				decoded, err := simplifiedchinese.GBK.NewDecoder().Bytes(data[:2])
				if err == nil {
					gbkRune, n := utf8.DecodeRune(decoded)
					if gbkRune != utf8.RuneError && n == len(decoded) {
						r, size = gbkRune, 2
					}
				}
			}
		}
		i += size
		if r == utf8.RuneError {
			s.bad++
			continue
		}
		s.logBad()
		s.consume(&out, r)
	}
	s.pending = append(s.pending[:0], s.pending[i:]...)
	return out.String()
}

// state: normal, ESC, CSI, OSC, OSC-ESC, other string, string-ESC, ESC intermediate.
func (s *ChatOutputSanitizer) consume(out *strings.Builder, r rune) {
	switch s.state {
	case 0:
		switch {
		case r == 0x1b:
			s.state = 1
		case r == 0x9b:
			s.state = 2
		case r == 0x9d:
			s.state = 3
		case r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f:
			s.state = 5
		case r == '\n' || r == '\t' || r >= 0x20 && !(r >= 0x7f && r <= 0x9f):
			out.WriteRune(r)
		}
	case 1:
		switch r {
		case '[':
			s.state = 2
		case ']':
			s.state = 3
		case 'P', 'X', '^', '_':
			s.state = 5
		default:
			if r >= 0x20 && r <= 0x2f {
				s.state = 7
			} else if r != 0x1b {
				s.state = 0
			}
		}
	case 2:
		if r == 0x1b {
			s.state = 1
		} else if r >= 0x40 && r <= 0x7e {
			s.state = 0
		}
	case 3, 5:
		if r == 0x1b {
			s.state++
		} else if r == 0x9c || r == 0x07 && s.state == 3 {
			s.state = 0
		}
	case 4, 6:
		if r == '\\' || r == 0x07 && s.state == 4 {
			s.state = 0
		} else if r != 0x1b {
			s.state--
		}
	case 7:
		if r == 0x1b {
			s.state = 1
		} else if r >= 0x30 && r <= 0x7e {
			s.state = 0
		}
	}
}

