package tangma

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"tangbao/agent"
	"tangbao/internal/sessionlog"
)

func TestS3P2TruncateJournalFrom(t *testing.T) {
	prefix := "{\"role\":\"assistant\",\"content\":\"before\",\"msg_id\":\"a\"}\n{\"role\":\"tool\",\"content\":\"result\",\"toolCallID\":\"call\",\"msg_id\":\"t\"}\n"
	user := "{\"role\":\"user\",\"content\":\"edit me\",\"msg_id\":\"target\"}\n"
	after := "{\"role\":\"assistant\",\"content\":\"after\",\"msg_id\":\"b\"}\n"
	for _, tc := range []struct {
		name, data, id string
		fail           bool
	}{
		{"success", prefix + user + after, "target", false},
		{"missing", prefix + user + after, "missing", true},
		{"non-user ID", prefix + user + after, "a", true},
		{"duplicate users", prefix + user + user + after, "target", true},
		{"duplicate other role", prefix + user + "{\"role\":\"assistant\",\"content\":\"duplicate\",\"msg_id\":\"target\"}\n", "target", true},
		{"malformed", prefix + user + "{broken\n", "target", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.jsonl")
			if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			text, remaining, err := TruncateJournalFrom(path, tc.id)
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.fail {
				if err == nil || string(data) != tc.data {
					t.Fatalf("error=%v journal=%q", err, data)
				}
				return
			}
			if err != nil || text != "edit me" || string(data) != prefix || len(remaining) != 2 || remaining[0].Role != "assistant" || remaining[1].Role != "tool" || remaining[1].ToolCallID != "call" {
				t.Fatalf("text=%q remaining=%+v journal=%q error=%v", text, remaining, data, err)
			}
		})
	}
}

func TestS3P2ServiceTruncateSynchronizesHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	messages := []agent.Message{{Role: "assistant", Content: "first", MsgID: "a"}, {Role: "tool", Content: "tool result", ToolCallID: "call", MsgID: "t"}, {Role: "user", Content: "revise", MsgID: "u"}, {Role: "assistant", Content: "later", MsgID: "b"}}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, m := range messages {
		if err := sessionlog.Append(path, m); err != nil {
			t.Fatal(err)
		}
	}
	svc := NewService(Deps{})
	if err := svc.Register("tab", StartedSession{Agent: &agent.Session{Messages: append([]agent.Message(nil), messages...)}}); err != nil {
		t.Fatal(err)
	}
	text, err := svc.TruncateFrom("tab", path, "u")
	if err != nil || text != "revise" {
		t.Fatalf("text=%q error=%v", text, err)
	}
	sess, err := svc.session("tab")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sess.agent.Messages, messages[:2]) {
		t.Fatalf("history=%+v want=%+v", sess.agent.Messages, messages[:2])
	}
	records, malformed, err := sessionlog.Read(path)
	if err != nil || malformed != 0 || len(records) != 2 || !reflect.DeepEqual(records[1].Message, messages[1]) {
		t.Fatalf("records=%+v malformed=%d error=%v", records, malformed, err)
	}
}
