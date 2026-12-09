package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tangbao/internal/tangma"
)

func newTestSessions(t *testing.T) (*SessionService, string) {
	t.Helper()
	dir := t.TempDir()
	return NewSessionService(dir, &StateService{dir: dir}), dir
}

func TestSessionCreateListRenameDeleteAndClear(t *testing.T) {
	sessions, dir := newTestSessions(t)
	empty, err := sessions.List()
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty = %#v, %v", empty, err)
	}

	created, err := sessions.Create("First chat")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !chatSessionIDPattern.MatchString(created.ID) || created.Title != "First chat" {
		t.Fatalf("created = %#v", created)
	}
	path, err := tangma.SessionPath(dir, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("tangma session file missing: %v", err)
	}
	if err := sessions.appendMessages(created.ID, "", SessionMessage{Role: "user", Content: "hello"}); err != nil {
		t.Fatal(err)
	}

	blank, err := sessions.Create("   ")
	if err != nil || blank.Title != defaultSessionTitle {
		t.Fatalf("blank = %#v, %v", blank, err)
	}
	if err := sessions.appendMessages(blank.ID, "", SessionMessage{Role: "user", Content: "second"}); err != nil {
		t.Fatal(err)
	}

	list, err := sessions.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %#v, %v", list, err)
	}

	renamed, err := sessions.Rename(created.ID, "Renamed")
	if err != nil || renamed.Title != "Renamed" {
		t.Fatalf("rename = %#v, %v", renamed, err)
	}
	fresh := NewSessionService(dir, nil)
	reloaded, err := fresh.List()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range reloaded {
		if s.ID == created.ID && s.Title == "Renamed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("renamed session missing after reload: %#v", reloaded)
	}

	if err := sessions.Delete(created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("deleted journal survived")
	}
	if _, err := sessions.Messages(created.ID); err == nil {
		t.Fatal("deleted session still returned messages")
	}
	if _, err := sessions.Rename(created.ID, "ghost"); err == nil {
		t.Fatal("rename of deleted session succeeded")
	}

	if n, err := sessions.Clear(); err != nil || n != 1 {
		t.Fatalf("Clear() = %d, %v; want 1", n, err)
	}
	if list, err := sessions.List(); err != nil || len(list) != 0 {
		t.Fatalf("after clear = %#v, %v", list, err)
	}
}

func TestSessionForkAndDeleteMessage(t *testing.T) {
	sessions, _ := newTestSessions(t)
	source, err := sessions.Create("source")
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.appendMessages(source.ID, "",
		SessionMessage{Role: "user", Content: "first"},
		SessionMessage{Role: "assistant", Content: "answer"},
		SessionMessage{Role: "user", Content: "later"},
		SessionMessage{Role: "assistant", Content: "later answer"},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.Fork(source.ID, 0, "stale"); err == nil {
		t.Fatal("stale fork succeeded")
	}
	fork, err := sessions.Fork(source.ID, 0, "answer")
	if err != nil {
		t.Fatal(err)
	}
	if fork.ID == source.ID || fork.MessageCount != 2 || fork.Title != "分支·source" {
		t.Fatalf("fork = %#v", fork)
	}
	msgs, err := sessions.Messages(fork.ID)
	if err != nil || len(msgs) != 2 || msgs[0].Content != "first" || msgs[1].Content != "answer" {
		t.Fatalf("fork messages = %#v, %v", msgs, err)
	}
	if err := sessions.DeleteMessage(source.ID, "later answer"); err != nil {
		t.Fatalf("DeleteMessage: %v", err)
	}
	srcMsgs, err := sessions.Messages(source.ID)
	if err != nil || len(srcMsgs) != 3 {
		t.Fatalf("source after DeleteMessage = %#v, %v", srcMsgs, err)
	}
}

func TestSessionLargeImageHistory(t *testing.T) {
	sessions, _ := newTestSessions(t)
	created, err := sessions.Create("图片")
	if err != nil {
		t.Fatal(err)
	}
	image := "data:image/png;base64," + strings.Repeat("a", 17*1024*1024)
	if err := sessions.appendMessages(created.ID, created.Title, SessionMessage{Role: "user", Images: []string{image}}); err != nil {
		t.Fatal(err)
	}
	messages, err := sessions.Messages(created.ID)
	if err != nil || len(messages) != 1 || !reflect.DeepEqual(messages[0].Images, []string{image}) {
		t.Fatalf("large image lost: %v", err)
	}
}

func TestSessionRejectsBadIDs(t *testing.T) {
	sessions, dir := newTestSessions(t)
	for _, id := range []string{"", "..", "a/b", "a\\b", "id with space", strings.Repeat("a", 65)} {
		if _, err := sessions.Messages(id); err == nil {
			t.Fatalf("Messages(%q) = nil error", id)
		}
		if _, err := sessions.Rename(id, "x"); err == nil {
			t.Fatalf("Rename(%q) = nil error", id)
		}
		if err := sessions.Delete(id); err == nil {
			t.Fatalf("Delete(%q) = nil error", id)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "agent-sessions", "escape.jsonl")); !os.IsNotExist(err) {
		t.Fatal("traversal created a file")
	}
}
