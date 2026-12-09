package tangma

import (
	"os"
	"path/filepath"
	"tangbao/agent"
	"testing"
)

func TestForkAndClonePreserveExistingJournal(t *testing.T) {
	dir := t.TempDir()
	if err := WriteFork(dir, "source", []byte("original\n")); err != nil { t.Fatal(err) }
	if err := CloneSession(dir, "source", "clone"); err != nil { t.Fatal(err) }
	if err := WriteFork(dir, "clone", []byte("replacement\n")); err == nil { t.Fatal("fork overwrote a nonempty journal") }
	if err := CloneSession(dir, "source", "clone"); err == nil { t.Fatal("clone overwrote a nonempty journal") }
	path, err := SessionPath(dir, "clone")
	if err != nil { t.Fatal(err) }
	data, err := os.ReadFile(path)
	if err != nil { t.Fatal(err) }
	if string(data) != "original\n" { t.Fatalf("journal changed: %q", data) }
}
func TestForkSessionAtReplyKeepsMatchingToolResults(t *testing.T) {
    dir := t.TempDir()
    source, err := SessionPath(dir, "source"); if err != nil { t.Fatal(err) }
    if err := os.MkdirAll(filepath.Dir(source), 0700); err != nil { t.Fatal(err) }
    if err := os.WriteFile(source, nil, 0600); err != nil { t.Fatal(err) }
    for _, m := range []agent.Message{
        {Role:"user", Content:"question"},
        {Role:"assistant", Content:"answer", ToolCalls:[]agent.ToolCall{{ID:"call", Name:"tool"}}},
        {Role:"tool", ToolCallID:"call", Content:"result"},
        {Role:"user", Content:"next"},
    } { if err := AppendMessage(source, m); err != nil { t.Fatal(err) } }
    if err := ForkSessionAtReply(dir, source, "target", 0, "answer"); err != nil { t.Fatal(err) }
    target, err := SessionPath(dir, "target"); if err != nil { t.Fatal(err) }
    messages, err := LoadSession(target); if err != nil { t.Fatal(err) }
    if len(messages) != 3 || messages[2].ToolCallID != "call" { t.Fatalf("messages=%#v",messages) }
    if err := ForkSessionAtReply(dir, source, "other", 0, "wrong"); err == nil { t.Fatal("mismatched reply accepted") }
}
