package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"tangbao/agent"
	"tangbao/internal/sessionlog"
)

// IndexCommittedMessage updates search after the runtime has synced its journal.
func (s *Session) IndexCommittedMessage(ctx context.Context, record sessionlog.Record) error {
	e := s.engine
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.index == nil {
		return nil
	}
	path, err := e.confinedPath(s.logName)
	if err != nil {
		return err
	}
	old := e.indexed[s.logName]
	delete(e.indexed, s.logName)
	if err := e.index.IndexMessage(ctx, path, record); err != nil {
		return err
	}
	// An unknown or replaced prefix is refreshed from disk by Recall.
	if old != nil && old.Size() == record.Offset {
		info, err := e.root.Stat(s.logName)
		if err != nil {
			return err
		}
		if os.SameFile(old, info) {
			e.indexed[s.logName] = info
		}
	}
	return nil
}

func (s *Session) RefreshJournalIndex(ctx context.Context) error {
	e := s.engine
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.index == nil {
		return nil
	}
	delete(e.indexed, s.logName)
	_, err := e.updateIndex(ctx, []string{s.logName})
	return err
}

// ArchiveEpoch keeps the original epoch range, summary and pinned facts in a
// hidden internal epoch directory for recall. Its content address makes a retry
// safe after an append failure, without polluting user-facing topics/.
func (s *Session) ArchiveEpoch(ctx context.Context, marker agent.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	id := strings.TrimSuffix(filepath.Base(s.logName), ".jsonl")
	if id == "" || id == "." {
		id = "session"
	}
	hash := sha256.Sum256(append([]byte(id+"\n"), raw...))
	dir := s.path(".epochs")
	name := s.path(".epochs", fmt.Sprintf("epoch-%x.md", hash[:16]))
	body := marker.Content
	if len(marker.PinnedFacts) != 0 {
		body += "\n\n## Pinned facts\n\n- " + strings.Join(marker.PinnedFacts, "\n- ")
	}
	data := []byte(fmt.Sprintf("# %s · Epoch %d\n\n%s\n", id, marker.Epoch, body))
	e := s.engine
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.prepare([]string{dir}, nil); err != nil {
		return err
	}
	before, err := e.readText(name)
	switch {
	case err == nil && bytes.Equal(before, data):
	case err == nil:
		return fmt.Errorf("archive already exists with different content: %s", name)
	case errors.Is(err, os.ErrNotExist):
		if err := e.replaceText(name, data); err != nil {
			return err
		}
	default:
		return err
	}
	e.indexChangedText(ctx, name, false)
	return nil
}

// Search is derived. A failed update leaves the file eligible for refresh.
func (e *Engine) indexChangedText(ctx context.Context, name string, deleted bool) {
	delete(e.indexed, name)
	if e.index == nil {
		return
	}
	var err error
	if deleted {
		var path string
		path, err = e.confinedPath(name)
		if err == nil {
			err = e.index.RemoveTopic(ctx, path)
		}
	} else {
		_, err = e.updateIndex(ctx, []string{name})
	}
	if err != nil {
		log.Printf("memory index update %s: %v", name, err)
	}
}
