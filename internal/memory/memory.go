// Package memory stores Companion memory as Markdown and keeps a frozen copy for
// each active session.
package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"tangbao/internal/indexdb"
)

type SessionKind string

const (
	SessionKindCompanion SessionKind = "companion"
	SessionKindRoom  SessionKind = "room" // Reserved for room sessions.

	DefaultUserQuotaBytes  = 8 * 1024
	DefaultCompanionQuotaBytes = 8 * 1024

	userFile = "USER.md"
)

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Options struct {
	UserQuotaBytes  int
	CompanionQuotaBytes int
}

// Engine serializes memory mutations for the data root while allowing
// concurrent read/recall operations. Share it across the sessions using that
// root. The caller owns the search index.
type Engine struct {
	mu        sync.RWMutex
	root      *os.Root
	rootDir   string
	index     *indexdb.DB
	indexMu   sync.Mutex
	indexed   map[string]os.FileInfo
	syncMu    sync.Mutex
	syncCalls map[string]*recallSyncCall
	quotas    Options
}

type recallSyncCall struct {
	done chan struct{}
	err  error
}

// Open prepares the global file and the Companion and room directories. A nil
// index is valid when keyword recall is unused.
func Open(rootDir string, index *indexdb.DB, options Options) (*Engine, error) {
	if rootDir == "" {
		return nil, errors.New("memory root is required")
	}
	if options.UserQuotaBytes < 0 || options.CompanionQuotaBytes < 0 {
		return nil, errors.New("memory quotas must be nonnegative")
	}
	if options.UserQuotaBytes == 0 {
		options.UserQuotaBytes = DefaultUserQuotaBytes
	}
	if options.CompanionQuotaBytes == 0 {
		options.CompanionQuotaBytes = DefaultCompanionQuotaBytes
	}
	if err := os.MkdirAll(rootDir, 0700); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		root:      root,
		rootDir:   abs,
		index:     index,
		indexed:   make(map[string]os.FileInfo),
		syncCalls: make(map[string]*recallSyncCall),
		quotas:    options,
	}
	if err := e.prepare([]string{"companions", "rooms"}, []string{userFile}); err != nil {
		return nil, errors.Join(err, root.Close())
	}
	return e, nil
}

func (e *Engine) Close() error {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.root.Close()
}

type Session struct {
	engine   *Engine
	companion    string
	logName  string
	snapshot Snapshot
}

// StartSession freezes the L1 files. logName is an optional .jsonl basename
// within this Companion's sessions directory. The runtime owns the session log.
func (e *Engine) StartSession(companion string, kind SessionKind, logName string) (*Session, error) {
	if !validSlug(companion) {
		return nil, fmt.Errorf("invalid Companion slug %q", companion)
	}
	if kind != SessionKindCompanion {
		return nil, fmt.Errorf("unsupported memory session kind %q", kind)
	}
	s := &Session{engine: e, companion: companion}
	if logName != "" {
		if !validFilename(logName, ".jsonl") {
			return nil, fmt.Errorf("invalid session log name %q", logName)
		}
		s.logName = s.path("sessions", logName)
	}

	e.mu.RLock()
	defer e.mu.RUnlock()
	if err := e.prepare(
		[]string{s.path("topics"), s.path("sessions")},
		[]string{s.path("persona.md"), s.path("MEMORY.md"), s.path("journal.jsonl")},
	); err != nil {
		return nil, err
	}
	if s.logName != "" {
		if _, err := e.confinedPath(s.logName); err != nil {
			return nil, err
		}
	}
	if err := s.migrateLegacyEpochs(); err != nil {
		return nil, err
	}
	if err := s.refreshSnapshot(); err != nil {
		return nil, err
	}
	return s, nil
}

// isEpochFile reports whether a Markdown filename is an internal compaction epoch snapshot.
func isEpochFile(name string) bool {
	return strings.HasPrefix(name, "epoch-") && strings.HasSuffix(name, ".md")
}

// ListTopics returns sorted user-facing topic filenames in companions/<companion>/topics,
// excluding any internal epoch-*.md snapshots.
func (e *Engine) ListTopics(companion string) ([]string, error) {
	if !validSlug(companion) {
		return nil, fmt.Errorf("invalid Companion slug %q", companion)
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	folder := filepath.Join("companions", companion, "topics")
	entries, err := e.directory(folder)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && validFilename(name, ".md") && !isEpochFile(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// TopicSummary describes a single user-facing topic Markdown file (excluding epoch-*).
type TopicSummary struct {
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	Title     string    `json:"title"`
	Path      string    `json:"path"`
	Bytes     int64     `json:"bytes"`
	UpdatedAt time.Time `json:"updatedAt"`
	Preview   string    `json:"preview"`
}

// CompanionStats summarizes memory storage, quota usage, topics, and audit activity for a Companion.
type CompanionStats struct {
	Companion             string         `json:"companion"`
	UserBytes         int            `json:"userBytes"`
	UserQuotaBytes    int            `json:"userQuotaBytes"`
	UserEntries       int            `json:"userEntries"`
	MemoryBytes       int            `json:"memoryBytes"`
	MemoryQuotaBytes  int            `json:"memoryQuotaBytes"`
	MemoryEntries     int            `json:"memoryEntries"`
	TopicCount        int            `json:"topicCount"`
	Topics            []TopicSummary `json:"topics,omitempty"`
	EpochArchiveCount int            `json:"epochArchiveCount"`
	JournalEntries    int            `json:"journalEntries"`
}

// Stats returns a read-only overview of USER.md, MEMORY.md, clean topics,
// archived epochs, and audit journal size for the given Companion.
func (e *Engine) Stats(companion string) (CompanionStats, error) {
	if !validSlug(companion) {
		return CompanionStats{}, fmt.Errorf("invalid Companion slug %q", companion)
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	stats := CompanionStats{
		Companion:            companion,
		UserQuotaBytes:   e.quotas.UserQuotaBytes,
		MemoryQuotaBytes: e.quotas.CompanionQuotaBytes,
	}
	if data, err := e.readText(userFile); err == nil {
		stats.UserBytes = len(data)
		stats.UserEntries = countMemoryEntries(string(data))
	} else if !errors.Is(err, os.ErrNotExist) {
		return CompanionStats{}, err
	}
	memRel := filepath.Join("companions", companion, "MEMORY.md")
	if data, err := e.readText(memRel); err == nil {
		stats.MemoryBytes = len(data)
		stats.MemoryEntries = countMemoryEntries(string(data))
	} else if !errors.Is(err, os.ErrNotExist) {
		return CompanionStats{}, err
	}
	topicsDir := filepath.Join("companions", companion, "topics")
	if entries, err := e.directory(topicsDir); err != nil {
		return CompanionStats{}, err
	} else {
		for _, entry := range entries {
			name := entry.Name()
			if !entry.Type().IsRegular() || !validFilename(name, ".md") || isEpochFile(name) {
				continue
			}
			rel := filepath.Join(topicsDir, name)
			info, statErr := e.root.Stat(rel)
			if statErr != nil {
				continue
			}
			body, _ := e.readText(rel)
			slug := strings.TrimSuffix(name, ".md")
			stats.Topics = append(stats.Topics, TopicSummary{
				Slug:      slug,
				Name:      name,
				Title:     extractMarkdownTitle(string(body), slug),
				Path:      filepath.ToSlash(rel),
				Bytes:     info.Size(),
				UpdatedAt: info.ModTime().UTC(),
				Preview:   previewText(string(body), 160),
			})
		}
		sort.Slice(stats.Topics, func(i, j int) bool {
			if !stats.Topics[i].UpdatedAt.Equal(stats.Topics[j].UpdatedAt) {
				return stats.Topics[i].UpdatedAt.After(stats.Topics[j].UpdatedAt)
			}
			return stats.Topics[i].Slug < stats.Topics[j].Slug
		})
		stats.TopicCount = len(stats.Topics)
	}
	epochsDir := filepath.Join("companions", companion, ".epochs")
	if entries, err := e.directory(epochsDir); err == nil {
		for _, entry := range entries {
			if entry.Type().IsRegular() && validFilename(entry.Name(), ".md") && isEpochFile(entry.Name()) {
				stats.EpochArchiveCount++
			}
		}
	}
	journalRel := filepath.Join("companions", companion, "journal.jsonl")
	_ = e.visitJournalRecords(journalRel, func(_ ChangeRecord) error {
		stats.JournalEntries++
		return nil
	})
	return stats, nil
}

func countMemoryEntries(text string) int {
	if n := len(parseShortEntries(text)); n > 0 {
		return n
	}
	count := 0
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			count++
		}
	}
	return count
}

func extractMarkdownTitle(body, fallback string) string {
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if heading, ok := strings.CutPrefix(trimmed, "# "); ok {
			if h := strings.TrimSpace(heading); h != "" {
				return h
			}
		}
	}
	return fallback
}

// migrateLegacyEpochs moves legacy epoch-*.md snapshots from user-facing topics/
// into the hidden internal .epochs/ directory.
func (s *Session) migrateLegacyEpochs() error {
	e := s.engine
	topicsDir := s.path("topics")
	entries, err := e.directory(topicsDir)
	if err != nil {
		return err
	}
	var legacy []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && validFilename(name, ".md") && isEpochFile(name) {
			legacy = append(legacy, name)
		}
	}
	if len(legacy) == 0 {
		return nil
	}
	epochsDir := s.path(".epochs")
	if err := e.prepare([]string{epochsDir}, nil); err != nil {
		return err
	}
	for _, name := range legacy {
		oldRel := s.path("topics", name)
		newRel := s.path(".epochs", name)
		oldData, err := e.readText(oldRel)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		existing, err := e.readText(newRel)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if _, err := e.confinedPath(newRel); err != nil {
				return err
			}
			if err := e.root.Rename(oldRel, newRel); err != nil {
				if writeErr := e.replaceText(newRel, oldData); writeErr != nil {
					return writeErr
				}
				if rmErr := e.root.Remove(oldRel); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
					return rmErr
				}
			}
		case err == nil && bytes.Equal(existing, oldData):
			if rmErr := e.root.Remove(oldRel); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return rmErr
			}
		case err == nil:
			// Destination exists with different content; keep it and avoid overwriting.
			continue
		default:
			return err
		}
		e.indexChangedText(context.Background(), oldRel, true)
		e.indexChangedText(context.Background(), newRel, false)
	}
	return nil
}

// LogPath gives the runtime the path to its JSONL session log.
func (s *Session) LogPath() string {
	if s.logName == "" {
		return ""
	}
	return filepath.Join(s.engine.rootDir, s.logName)
}

// Companion returns the Companion slug owning this memory session.
func (s *Session) Companion() string {
	return s.companion
}

// TopicSlugs returns sorted user-facing topic slugs (without .md) for this Companion.
func (s *Session) TopicSlugs() ([]string, error) {
	files, err := s.engine.ListTopics(s.companion)
	if err != nil {
		return nil, err
	}
	slugs := make([]string, 0, len(files))
	for _, f := range files {
		slugs = append(slugs, strings.TrimSuffix(f, ".md"))
	}
	return slugs, nil
}

type Snapshot struct {
	User    string
	Persona string
	Memory  string
}

func (s *Session) FrozenSnapshot() Snapshot {
	s.engine.mu.Lock()
	defer s.engine.mu.Unlock()
	return s.snapshot
}

// RefreshSnapshot reloads all three L1 files. Call it at a compact boundary
// or when the caller explicitly requests a refresh.
func (s *Session) RefreshSnapshot() error {
	s.engine.mu.Lock()
	defer s.engine.mu.Unlock()
	return s.refreshSnapshot()
}

func (s *Session) refreshSnapshot() error {
	var snapshot Snapshot
	files := []struct {
		name string
		text *string
	}{
		{userFile, &snapshot.User},
		{s.path("persona.md"), &snapshot.Persona},
		{s.path("MEMORY.md"), &snapshot.Memory},
	}
	for _, file := range files {
		data, err := s.engine.readText(file.name)
		if err != nil {
			return err
		}
		*file.text = string(data)
	}
	s.snapshot = snapshot
	return nil
}

func (s *Session) path(parts ...string) string {
	return filepath.Join(append([]string{"companions", s.companion}, parts...)...)
}

func validSlug(slug string) bool {
	return slugPattern.MatchString(slug) && filepath.IsLocal(slug)
}

func validFilename(name, extension string) bool {
	base, ok := strings.CutSuffix(name, extension)
	return ok && validSlug(base)
}

// confinedPath verifies each component to prevent aliases between Companions and
// traversal through symlinks. Root operations also enforce the data boundary.
func (e *Engine) confinedPath(name string) (string, error) {
	if !filepath.IsLocal(name) || filepath.Clean(name) != name || name == "." {
		return "", fmt.Errorf("invalid memory path %q", name)
	}
	var prefix string
	for component := range strings.SplitSeq(filepath.ToSlash(name), "/") {
		prefix = filepath.Join(prefix, component)
		info, err := e.root.Lstat(prefix)
		if errors.Is(err, os.ErrNotExist) {
			return filepath.Join(e.rootDir, name), nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("symlink in memory path %q", prefix)
		}
		if prefix != name && !info.IsDir() {
			return "", fmt.Errorf("invalid memory directory %q", prefix)
		}
		if prefix == name && !info.IsDir() && !info.Mode().IsRegular() {
			return "", fmt.Errorf("invalid memory file %q", prefix)
		}
	}
	return filepath.Join(e.rootDir, name), nil
}

func (e *Engine) prepare(dirs, files []string) error {
	for _, name := range dirs {
		if _, err := e.confinedPath(name); err != nil {
			return err
		}
		if err := e.root.MkdirAll(name, 0700); err != nil {
			return err
		}
	}
	for _, name := range files {
		if _, err := e.confinedPath(name); err != nil {
			return err
		}
		f, err := e.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			info, statErr := e.root.Lstat(name)
			if statErr != nil {
				return statErr
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("invalid memory file %q", name)
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) readText(name string) ([]byte, error) {
	if _, err := e.confinedPath(name); err != nil {
		return nil, err
	}
	return e.root.ReadFile(name)
}
