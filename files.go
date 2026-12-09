package main

import (
	"context"
	"fmt"
	"time"

	"github.com/egoist/mygo"
	"tangbao/internal/files"
)

type FileNode = files.FileNode
type FsEvent = files.FsEvent
type FilesService struct { files.Service }

func filesService() files.Service { return files.NewService(hostWatcher{}) }

func (s *FilesService) Watch(ctx context.Context, root string, ch *mygo.Channel[FsEvent]) error {
	defer ch.Close()
	return s.Service.Watch(ctx, root, ch.Send)
}

type hostWatcher struct{}

func (hostWatcher) Watch(ctx context.Context, root string, ignore func(string, bool) bool, emit func(files.FsEvent, error)) (closeWatch func(), err error) {
	defer func() { if recover() != nil { closeWatch = nil; err = fmt.Errorf("workspace watcher unavailable") } }()
	w, err := mygo.WatchFiles(ctx, root, mygo.FileWatchOptions{Recursive: true, Debounce: 75 * time.Millisecond, Ignore: ignore})
	if err != nil { return nil, err }
	go func() {
		for {
			events, err := w.Next(ctx)
			if err != nil { emit(files.FsEvent{}, err); return }
			for _, event := range events {
				kind := map[mygo.FileOp]string{mygo.FileCreate: "created", mygo.FileWrite: "modified", mygo.FileRemove: "removed", mygo.FileRename: "renamed", mygo.FileHint: "hint"}[event.Op]
				if kind != "" { emit(files.FsEvent{Type: kind, Path: event.Path, OldPath: event.OldPath, IsDir: event.IsDir}, nil) }
			}
		}
	}()
	return func() { w.Close() }, nil
}

var ignoredFile = files.Ignored
