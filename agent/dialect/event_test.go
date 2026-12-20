package dialect

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestSSELongData(t *testing.T) {
	text := strings.Repeat("中文", (4<<20)/len("中文")+1)
	for name, tc := range map[string]struct {
		dialect Dialect
		prefix  string
		suffix  string
		done    string
	}{
		"chat_completions": {
			dialect: &ChatCompletions{},
			prefix:  `{"choices":[{"delta":{"content":"`,
			suffix:  `"}}]}`,
			done:    "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
		},
		"messages": {
			dialect: &Messages{},
			prefix:  `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"`,
			suffix:  `"}}`,
			done:    "data: {\"type\":\"message_stop\"}\n\n",
		},
		"responses": {
			dialect: &Responses{},
			prefix:  `{"type":"response.output_text.delta","delta":"`,
			suffix:  `"}`,
			done:    "data: {\"type\":\"response.completed\",\"response\":{}}\n\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			body := "data: " + tc.prefix + text + tc.suffix + "\n\n" +
				"data: invalid-json\n\n" +
				"data: " + tc.prefix + "后续" + tc.suffix + "\n\n" + tc.done
			events := collect(t, tc.dialect, body)
			if len(events) != 3 {
				t.Fatalf("got %d events, want long text, subsequent text, done", len(events))
			}
			if events[0].Kind != KindText || events[0].Text != text {
				t.Fatalf("long event corrupted: kind=%v, text bytes=%d", events[0].Kind, len(events[0].Text))
			}
			if events[1].Kind != KindText || events[1].Text != "后续" || events[2].Kind != KindDone {
				t.Fatalf("subsequent events = %v", summarize(events[1:]))
			}
			if got := Skipped(tc.dialect); got != 1 {
				t.Fatalf("skipped = %d, want 1", got)
			}
		})
	}
}

func TestSSEFraming(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		want    []string
		skipped int
	}{
		{name: "empty"},
		{name: "blank and metadata", body: "\n\r\n: 注释\nevent: message\nid: 1\nretry: 10\n\n"},
		{name: "multiline CRLF and EOF", body: ": 注释\r\ndata: 中文\r\ndata:第二行\r\n\r\ndata: 尾行", want: []string{"中文\n第二行", "尾行"}},
		{name: "empty data and one leading space", body: "data:\ndata:  保留空格\ndata:\n\n", want: []string{"\n 保留空格\n"}},
		{name: "EOF after newline", body: "data: 尾行\n", want: []string{"尾行"}},
		{name: "EOF after CR", body: "data: 尾行\r", want: []string{"尾行"}},
		{name: "malformed line and payload", body: "broken line\ndata: first\n\ndata: bad\n\ndata: last", want: []string{"first", "last"}, skipped: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			skipped, err := parseSSE(strings.NewReader(tc.body), func(data string) error {
				if data == "bad" {
					return errSkipEvent
				}
				got = append(got, data)
				return nil
			})
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("payloads = %q, want %q", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("payload %d = %q, want %q", i, got[i], tc.want[i])
				}
			}
			if skipped != tc.skipped {
				t.Fatalf("skipped = %d, want %d", skipped, tc.skipped)
			}
		})
	}
}

func TestSSELongDataAtEOF(t *testing.T) {
	text := strings.Repeat("长", (4<<20)/len("长")+1)
	skipped, err := parseSSE(strings.NewReader("data: "+text+"\ndata: 尾行"), func(data string) error {
		if data != text+"\n尾行" {
			t.Fatalf("long multiline payload corrupted: %d bytes", len(data))
		}
		return errStopStream
	})
	if !errors.Is(err, errStopStream) || skipped != 0 {
		t.Fatalf("parse = (%d, %v), want (0, %v)", skipped, err, errStopStream)
	}
}

type sseErrorReader struct {
	err error
}

func (r sseErrorReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestSSEReadError(t *testing.T) {
	readErr := errors.New("stream interrupted")
	reader := io.MultiReader(strings.NewReader("data: complete\n\ndata: partial"), sseErrorReader{err: readErr})
	var got []string
	skipped, err := parseSSE(reader, func(data string) error {
		got = append(got, data)
		return nil
	})
	if !errors.Is(err, readErr) || skipped != 0 {
		t.Fatalf("parse = (%d, %v), want wrapped read error", skipped, err)
	}
	if len(got) != 1 || got[0] != "complete" {
		t.Fatalf("payloads = %q, want only the complete event", got)
	}
}

func TestSSELineAndEventCaps(t *testing.T) {
	t.Run("rejects single line exceeding maxSSELineBytes", func(t *testing.T) {
		oversizedLine := "data: " + strings.Repeat("x", maxSSELineBytes+1) + "\n\n"
		_, err := parseSSE(strings.NewReader(oversizedLine), func(string) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "SSE line exceeds") {
			t.Fatalf("expected SSE line size error, got %v", err)
		}
	})

	t.Run("rejects multiline event exceeding maxSSEEventBytes", func(t *testing.T) {
		chunk := "data: " + strings.Repeat("y", 4<<20) + "\n"
		// 5 lines * 4 MiB = 20 MiB > maxSSEEventBytes (16 MiB)
		oversizedEvent := strings.Repeat(chunk, 5) + "\n"
		_, err := parseSSE(strings.NewReader(oversizedEvent), func(string) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "SSE event exceeds") {
			t.Fatalf("expected SSE event size error, got %v", err)
		}
	})

	t.Run("allows multiple separate events totaling over maxSSEEventBytes", func(t *testing.T) {
		event := "data: " + strings.Repeat("z", 4<<20) + "\n\n"
		// 5 separate events * 4 MiB = 20 MiB total, each < 16 MiB.
		stream := strings.Repeat(event, 5)
		count := 0
		_, err := parseSSE(strings.NewReader(stream), func(string) error {
			count++
			return nil
		})
		if err != nil || count != 5 {
			t.Fatalf("count=%d err=%v, want 5 and nil", count, err)
		}
	})
}
