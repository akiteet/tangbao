package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"tangbao/agent"
	"tangbao/internal/sessionlog"
	"tangbao/internal/tangma"
)

const (
	defaultSessionTitle = "新会话"
	forkedTitlePrefix   = "分支·"
)

var chatSessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Session is the lightweight session summary surfaced to the root adapter.
type Session struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	CreatedAt    int64  `json:"createdAt"`
	UpdatedAt    int64  `json:"updatedAt"`
	MessageCount int    `json:"messageCount"`
	Preview      string `json:"preview,omitempty"`
}

// SessionMessage is one conversation line from a tangma native journal.
type SessionMessage struct {
	Role       string   `json:"role"`
	Content    string   `json:"content"`
	Images     []string `json:"images,omitempty"`
	StopReason string   `json:"stopReason,omitempty"`
	TS         int64    `json:"ts,omitempty"`
	Model      string   `json:"model,omitempty"`
}

// SessionService routes host session operations directly to tangma's
// native journal storage (internal/tangma + internal/sessionlog).
type SessionService struct {
	dir string
	mu  sync.Mutex
}

func NewSessionService(dir string, _ *StateService) *SessionService {
	return &SessionService{dir: dir}
}

func validateChatSessionID(id string) error {
	if !chatSessionIDPattern.MatchString(id) {
		return errors.New("invalid session id")
	}
	return nil
}

func newSessionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *SessionService) List() ([]Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := tangma.ListSessions(s.dir)
	if err != nil {
		return nil, err
	}
	out := make([]Session, 0, len(entries))
	for _, entry := range entries {
		id := entry.TabID
		if id == "" {
			id = strings.TrimSuffix(entry.FileRef, ".jsonl")
		}
		path, err := tangma.SessionPath(s.dir, id)
		if err != nil {
			continue
		}
		records, _, err := sessionlog.Read(path)
		if err != nil {
			continue
		}
		out = append(out, summarizeTangmaSession(id, entry, records))
	}
	return out, nil
}

func (s *SessionService) Create(title string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := newSessionID()
	if err != nil {
		return Session{}, err
	}
	path, err := tangma.SessionPath(s.dir, id)
	if err != nil {
		return Session{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return Session{}, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return Session{}, err
	}
	if err := f.Close(); err != nil {
		return Session{}, err
	}
	title = normalizeSessionTitle(title)
	if err := tangma.UpdateSessionMetadata(s.dir, id, "", title, "", ""); err != nil {
		return Session{}, err
	}
	return Session{ID: id, Title: title}, nil
}

func (s *SessionService) Rename(id, title string) (Session, error) {
	if err := validateChatSessionID(id); err != nil {
		return Session{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return Session{}, errors.New("session title required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := tangma.SessionPath(s.dir, id)
	if err != nil {
		return Session{}, err
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Session{}, errors.New("unknown session")
		}
		return Session{}, err
	}
	title = truncateSessionRunes(title, 120)
	if err := tangma.UpdateSessionMetadata(s.dir, id, "", title, "", ""); err != nil {
		return Session{}, err
	}
	records, _, err := sessionlog.Read(path)
	if err != nil {
		return Session{}, err
	}
	return summarizeTangmaSession(id, tangma.SessionEntry{Title: title}, records), nil
}

func (s *SessionService) Delete(id string) error {
	if err := validateChatSessionID(id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := tangma.SessionPath(s.dir, id)
	if err != nil {
		return err
	}
	return tangma.ClearJournal(path, false)
}

func (s *SessionService) Clear() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.dir, "agent-sessions")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".jsonl") && !strings.HasSuffix(entry.Name(), ".tools.jsonl") {
			count++
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return 0, err
	}
	return count, nil
}

func (s *SessionService) Messages(sessionID string) ([]SessionMessage, error) {
	if err := validateChatSessionID(sessionID); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := tangma.SessionPath(s.dir, sessionID)
	if err != nil {
		return nil, err
	}
	records, _, err := sessionlog.Read(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("unknown session")
		}
		return nil, err
	}
	out := make([]SessionMessage, 0, len(records))
	for _, r := range records {
		if !r.Message.IsConversation() {
			continue
		}
		var ts int64
		if len(r.Timestamp) > 0 {
			_ = json.Unmarshal(r.Timestamp, &ts)
		}
		out = append(out, SessionMessage{
			Role:       r.Message.Role,
			Content:    r.Message.Content,
			Images:     sessionlog.LegacyImages(path, r.Message),
			StopReason: string(r.Message.StopReason),
			TS:         ts,
		})
	}
	return out, nil
}

func (s *SessionService) DeleteMessage(sessionID string, content string) error {
	if err := validateChatSessionID(sessionID); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := tangma.SessionPath(s.dir, sessionID)
	if err != nil {
		return err
	}
	_, _, err = tangma.DeleteMessage(path, content)
	return err
}

func (s *SessionService) Fork(sessionID string, replyIndex int, content string) (Session, error) {
	if err := validateChatSessionID(sessionID); err != nil {
		return Session{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sourcePath, err := tangma.SessionPath(s.dir, sessionID)
	if err != nil {
		return Session{}, err
	}
	targetID, err := newSessionID()
	if err != nil {
		return Session{}, err
	}
	if err := tangma.ForkSessionAtReply(s.dir, sourcePath, targetID, replyIndex, content); err != nil {
		return Session{}, err
	}
	sourceTitle := s.lookupTitleLocked(sessionID)
	if sourceTitle == "" {
		sourceTitle = defaultSessionTitle
	}
	forkTitle := forkedTitlePrefix + sourceTitle
	if err := tangma.UpdateSessionMetadata(s.dir, targetID, "", forkTitle, "", ""); err != nil {
		return Session{}, err
	}
	targetPath, err := tangma.SessionPath(s.dir, targetID)
	if err != nil {
		return Session{}, err
	}
	records, _, err := sessionlog.Read(targetPath)
	if err != nil {
		return Session{}, err
	}
	return summarizeTangmaSession(targetID, tangma.SessionEntry{Title: forkTitle}, records), nil
}

func (s *SessionService) appendMessages(id, title string, messages ...SessionMessage) error {
	if err := validateChatSessionID(id); err != nil {
		return err
	}
	if len(messages) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := tangma.SessionPath(s.dir, id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	for _, m := range messages {
		if err := tangma.AppendMessage(path, agent.Message{
			Role:    m.Role,
			Content: m.Content,
			Images:  m.Images,
		}); err != nil {
			return err
		}
	}
	s.preserveOrUpdateTitleLocked(id, title, "", "")
	return nil
}

func (s *SessionService) preserveOrUpdateTitleLocked(id, title, providerID, model string) {
	existing := s.lookupTitleLocked(id)
	if existing != "" && existing != defaultSessionTitle {
		title = existing
	} else if title == "" {
		title = defaultSessionTitle
	}
	_ = tangma.UpdateSessionMetadata(s.dir, id, "", title, providerID, model)
}

func (s *SessionService) lookupTitleLocked(id string) string {
	if entry, ok, err := tangma.SessionMetadata(s.dir, id); err == nil && ok && entry.Title != "" {
		return entry.Title
	}
	return ""
}

func summarizeTangmaSession(id string, entry tangma.SessionEntry, records []sessionlog.Record) Session {
	session := Session{ID: id, Title: entry.Title}
	if !entry.UpdatedAt.IsZero() {
		session.UpdatedAt = entry.UpdatedAt.UnixMilli()
	}
	for _, r := range records {
		if r.Message.Role == "user" || r.Message.Role == "assistant" {
			session.MessageCount++
			if session.Preview == "" && r.Message.Role == "user" && strings.TrimSpace(r.Message.Content) != "" {
				session.Preview = truncateSessionRunes(strings.Join(strings.Fields(r.Message.Content), " "), 80)
			}
		}
	}
	if session.Title == "" {
		session.Title = defaultSessionTitle
	}
	return session
}

func normalizeSessionTitle(title string) string {
	title = truncateSessionRunes(strings.TrimSpace(title), 120)
	if title == "" {
		return defaultSessionTitle
	}
	return title
}

func truncateSessionRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	for i := range text {
		if count == limit {
			return strings.TrimRightFunc(text[:i], unicode.IsSpace)
		}
		count++
	}
	return text
}
