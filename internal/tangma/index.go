package tangma

import (
 "encoding/hex"
 "encoding/json"
 "errors"
 "os"
 "path/filepath"
 "sort"
 "strings"
 "sync"
 "tangbao/internal/sessionlog"
 "time"
)

func decodeSessionIndex(data []byte) (map[string]SessionEntry, error) {
 var entries map[string]SessionEntry
 err := json.Unmarshal(data, &entries)
 return entries, err
}

// SessionEntry is a discovery-only view of an existing journal.
// Empty metadata fields mean that the legacy journal did not record them.
type SessionEntry struct {
	FileRef     string    `json:"fileRef"`
	TabID       string    `json:"tabID"`
	ProjectPath string    `json:"projectPath"`
	Title       string    `json:"title"`
	ProviderID  string    `json:"providerID"`
	Model       string    `json:"model"`
	UpdatedAt   time.Time `json:"updatedAt"`
	Messages    int       `json:"messages"`
}

var indexMu sync.Mutex

func indexRead(dir string) map[string]SessionEntry {
	data, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil { return make(map[string]SessionEntry) }
	entries, err := decodeSessionIndex(data)
	if err != nil || entries == nil { return make(map[string]SessionEntry) }
	return entries
}

func indexWrite(dir string, entries map[string]SessionEntry) error {
	if err := os.MkdirAll(dir, 0700); err != nil { return err }
	data, err := json.Marshal(entries)
	if err != nil { return err }
	f, err := os.CreateTemp(dir, ".index-*.tmp")
	if err != nil { return err }
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil { _, err = f.Write(data) }
	if err == nil { err = f.Sync() }
	closeErr := f.Close()
	if err != nil { return err }
	if closeErr != nil { return closeErr }
	return os.Rename(name, filepath.Join(dir, "index.json"))
}

// SessionMetadata returns the stored index entry for tabID, if any.
func SessionMetadata(stateDir, tabID string) (SessionEntry, bool, error) {
	path, err := SessionPath(stateDir, tabID)
	if err != nil {
		return SessionEntry{}, false, err
	}
	dir, key := filepath.Dir(path), filepath.Base(path)
	indexMu.Lock()
	defer indexMu.Unlock()
	index := indexRead(dir)
	entry, ok := index[key]
	return entry, ok, nil
}

// AllSessionMetadata returns stored index entries for tabIDs using a single
// lock acquisition and reading each session directory's index.json at most once.
func AllSessionMetadata(stateDir string, tabIDs []string) map[string]SessionEntry {
	if stateDir == "" || len(tabIDs) == 0 {
		return nil
	}
	type target struct {
		tabID string
		dir   string
		key   string
	}
	targets := make([]target, 0, len(tabIDs))
	for _, tabID := range tabIDs {
		path, err := SessionPath(stateDir, tabID)
		if err != nil {
			continue
		}
		targets = append(targets, target{
			tabID: tabID,
			dir:   filepath.Dir(path),
			key:   filepath.Base(path),
		})
	}
	if len(targets) == 0 {
		return nil
	}
	indexMu.Lock()
	defer indexMu.Unlock()
	byDir := make(map[string]map[string]SessionEntry)
	out := make(map[string]SessionEntry, len(targets))
	for _, t := range targets {
		index, ok := byDir[t.dir]
		if !ok {
			index = indexRead(t.dir)
			byDir[t.dir] = index
		}
		if entry, exists := index[t.key]; exists {
			out[t.tabID] = entry
		}
	}
	return out
}

// UpdateNativeSessionMetadata stores non-journal metadata for a tab.
func UpdateSessionMetadata(stateDir, tabID, projectPath, title, providerID, model string) error {
	path, err := SessionPath(stateDir, tabID)
	if err != nil { return err }
	dir, key := filepath.Dir(path), filepath.Base(path)
	indexMu.Lock()
	defer indexMu.Unlock()
	index := indexRead(dir)
	entry := index[key]
	entry.FileRef, entry.TabID, entry.ProjectPath, entry.Title, entry.ProviderID, entry.Model = key, tabID, projectPath, title, providerID, model
	if info, err := os.Stat(path); err == nil { entry.UpdatedAt = info.ModTime() }
	if records, _, err := sessionlog.Read(path); err == nil {
		entry.Messages = 0
		for _, record := range records { if record.Message.Role == "user" || record.Message.Role == "assistant" { entry.Messages++ } }
	}
	index[key] = entry
	return indexWrite(dir, index)
}


// ListNativeSessions reads journals directly; it does not depend on an index.
func ListSessions(stateDir string) ([]SessionEntry, error) {
	dir := filepath.Join(stateDir, "agent-sessions")
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) { return []SessionEntry{}, nil }
	if err != nil { return nil, err }
	indexMu.Lock()
	index := indexRead(dir)
	indexMu.Unlock()
	entries := make([]SessionEntry, 0)
	for _, file := range files {
		name := file.Name()
		if file.IsDir() || len(name) != 64+len(".jsonl") || !strings.HasSuffix(name, ".jsonl") { continue }
		if _, err := hex.DecodeString(strings.TrimSuffix(name, ".jsonl")); err != nil { continue }
		info, err := file.Info()
		if err != nil { return nil, err }
		if !info.Mode().IsRegular() { continue }
		records, _, err := sessionlog.Read(filepath.Join(dir, name))
		if err != nil { return nil, err }
		entry := index[name]
		entry.FileRef, entry.UpdatedAt, entry.Messages = name, info.ModTime(), 0
		for _, record := range records {
			m := record.Message
			if m.Role == "user" || m.Role == "assistant" { entry.Messages++ }
			if entry.Title == "" && m.Role == "user" {
				title := []rune(strings.Join(strings.Fields(m.Content), " "))
				if len(title) > 80 { title = append(title[:80], '…') }
				entry.Title = string(title)
			}
		}
		if entry.Messages == 0 { continue }
		if entry.Title == "" { entry.Title = "未命名会话" }
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].UpdatedAt.After(entries[j].UpdatedAt) })
	return entries, nil
}

