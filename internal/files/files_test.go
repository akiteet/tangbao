package files

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
)

func TestFilesTreeAndWatch(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	tree, err := (Service{}).Tree(root, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Children) != 1 || tree.Children[0].Name != "a.txt" {
		t.Fatalf("unexpected tree: %#v", tree)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watch, err := mygo.WatchFiles(ctx, root, mygo.FileWatchOptions{Recursive: true, Debounce: 25 * time.Millisecond})
	if err != nil {
		t.Skipf("native MyGo watch unavailable in test context: %v", err)
	}
	defer watch.Close()
	ch := make(chan []mygo.FileEvent, 1)
	go func() {
		ev, e := watch.Next(ctx)
		if e == nil {
			ch <- ev
		}
	}()
	if err = os.WriteFile(filepath.Join(root, "a.txt"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ch:
		found := false
		for _, e := range ev {
			if e.Path == "a.txt" && (e.Op == mygo.FileWrite || e.Op == mygo.FileCreate) {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected write event: %#v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch event timeout")
	}
}

func TestTreeDoesNotFollowSymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	links := []struct{ name, target string }{
		{"outside", outside},
		{"cycle", root},
		{"file", filepath.Join(outside, "secret.txt")},
		{"broken", filepath.Join(outside, "missing")},
	}
	for _, link := range links {
		if err := os.Symlink(link.target, filepath.Join(root, link.name)); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
	}
	tree, err := (Service{}).Tree(root, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Children) != len(links) {
		t.Fatalf("expected link entries, got %#v", tree.Children)
	}
	for _, child := range tree.Children {
		if child.Type != "link" || len(child.Children) != 0 {
			t.Fatalf("link was followed: %#v", child)
		}
	}
	tree, err = (Service{}).Tree(filepath.Join(root, "outside"), 20)
	if err != nil {
		t.Fatal(err)
	}
	if tree.Type != "link" || len(tree.Children) != 0 {
		t.Fatalf("root symlink was followed: %#v", tree)
	}
}

func TestWatchQueueSlowConsumerAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := newWatchQueue(8)
	entered := make(chan struct{})
	release := make(chan struct{})
	delivered := make(chan FsEvent, 8)
	done := make(chan error, 1)
	go func() {
		first := true
		done <- q.run(ctx, func(event FsEvent) error {
			if first {
				first = false
				close(entered)
				select { case <-release: case <-ctx.Done(): return ctx.Err() }
			}
			delivered <- event
			return nil
		})
	}()
	q.add(FsEvent{Type: "modified", Path: "first"})
	select { case <-entered: case <-time.After(time.Second): t.Fatal("consumer did not start") }
	added := make(chan struct{})
	go func() {
		q.add(FsEvent{Type: "created", Path: "a"})
		q.add(FsEvent{Type: "modified", Path: "a"})
		q.add(FsEvent{Type: "renamed", Path: "b", OldPath: "old"})
		q.add(FsEvent{Type: "modified", Path: "b"})
		q.add(FsEvent{Type: "modified", Path: "c"})
		q.add(FsEvent{Type: "removed", Path: "c"})
		close(added)
	}()
	select { case <-added: case <-time.After(time.Second): t.Fatal("producer blocked on consumer") }
	close(release)
	want := []FsEvent{{Type: "modified", Path: "first"}, {Type: "created", Path: "a"}, {Type: "renamed", Path: "b", OldPath: "old"}, {Type: "removed", Path: "c"}}
	for _, expected := range want {
		select {
		case got := <-delivered:
			if got != expected { t.Fatalf("got %#v, want %#v", got, expected) }
		case <-time.After(time.Second): t.Fatal("event delivery timed out")
		}
	}
	cancel()
	select { case err := <-done: if err != nil { t.Fatal(err) }; case <-time.After(time.Second): t.Fatal("worker did not exit") }
}

func TestWatchQueueOverflowSignalsRefresh(t *testing.T) {
	q := newWatchQueue(2)
	q.add(FsEvent{Type: "modified", Path: "a"})
	q.add(FsEvent{Type: "modified", Path: "b"})
	q.add(FsEvent{Type: "removed", Path: "c"})
	event, ok, _, dropped := q.take()
	if !ok || event != (FsEvent{Type: "modified", Path: ".", IsDir: true}) || dropped != 1 {
		t.Fatalf("overflow notification: %#v, ok=%v, dropped=%d", event, ok, dropped)
	}
	for _, path := range []string{"b", "c"} {
		event, ok, _, _ = q.take()
		if !ok || event.Path != path { t.Fatalf("got %#v, want path %s", event, path) }
	}
}

func TestWatchQueueCancelBlockedConsumer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	q := newWatchQueue(1)
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- q.run(ctx, func(FsEvent) error { close(started); <-ctx.Done(); return ctx.Err() })
	}()
	q.add(FsEvent{Type: "modified", Path: "a"})
	select { case <-started: case <-time.After(time.Second): t.Fatal("consumer did not start") }
	cancel()
	select { case err := <-done: if err != nil { t.Fatal(err) }; case <-time.After(time.Second): t.Fatal("blocked consumer did not exit") }
}
