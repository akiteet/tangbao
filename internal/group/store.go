package group

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"tangbao/agent"
	"tangbao/agent/dialect"
	"tangbao/internal/events"
	"tangbao/internal/sessionlog"
)

type Store struct {
	mu      sync.RWMutex
	rootDir string
}

func NewStore(rootDir string) *Store {
	return &Store{rootDir: rootDir}
}

func (s *Store) groupDir(id string) string {
	return filepath.Join(s.rootDir, "rooms", id)
}

func (s *Store) groupJSONPath(id string) string {
	return filepath.Join(s.groupDir(id), "group.json")
}

func (s *Store) messagesPath(id string) string {
	return filepath.Join(s.groupDir(id), "messages.jsonl")
}

func (s *Store) Create(g Group) error {
	if err := g.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	dir := s.groupDir(g.ID)
	if _, err := os.Stat(s.groupJSONPath(g.ID)); err == nil {
		return errors.New("group already exists")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create group dir: %w", err)
	}

	if g.CreatedAt.IsZero() {
		g.CreatedAt = time.Now().UTC()
	}
	g.UpdatedAt = g.CreatedAt

	if err := writeJSONAtomic(s.groupJSONPath(g.ID), g); err != nil {
		return err
	}

	// Ensure empty messages.jsonl
	msgPath := s.messagesPath(g.ID)
	f, err := os.OpenFile(msgPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err == nil {
		_ = f.Close()
	} else if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create messages log: %w", err)
	}

	return nil
}

func (s *Store) Update(g Group) error {
	if err := g.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	path := s.groupJSONPath(g.ID)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return errors.New("group not found")
	}

	g.UpdatedAt = time.Now().UTC()
	return writeJSONAtomic(path, g)
}

func (s *Store) Get(id string) (Group, error) {
	if !ValidGroupID(id) {
		return Group{}, errors.New("invalid group id")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.readGroupUnlocked(id)
}

func (s *Store) readGroupUnlocked(id string) (Group, error) {
	data, err := os.ReadFile(s.groupJSONPath(id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Group{}, errors.New("group not found")
		}
		return Group{}, err
	}
	var g Group
	if err := json.Unmarshal(data, &g); err != nil {
		return Group{}, fmt.Errorf("unmarshal group %s: %w", id, err)
	}
	return g, nil
}

func (s *Store) List() ([]Group, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	roomsDir := filepath.Join(s.rootDir, "rooms")
	entries, err := os.ReadDir(roomsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var groups []Group
	for _, entry := range entries {
		if !entry.IsDir() || !ValidGroupID(entry.Name()) {
			continue
		}
		g, err := s.readGroupUnlocked(entry.Name())
		if err != nil {
			continue
		}
		groups = append(groups, g)
	}

	sort.Slice(groups, func(i, j int) bool {
		return groups[i].CreatedAt.Before(groups[j].CreatedAt)
	})
	return groups, nil
}

func (s *Store) Delete(id string) error {
	if !ValidGroupID(id) {
		return errors.New("invalid group id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	dir := s.groupDir(id)
	return os.RemoveAll(dir)
}

func (s *Store) AppendMessage(msg GroupMessage) error {
	if !ValidGroupID(msg.GroupID) {
		return errors.New("invalid group id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	dir := s.groupDir(msg.GroupID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}

	m := agent.Message{
		Content: msg.Content, Attachments: msg.Attachments,
		Reasoning:  msg.Reasoning,
		MsgID:      msg.MsgID,
		ReplyTo:    msg.ReplyTo,
		RunID:      msg.RunID,
		StopReason: dialect.StopReason(msg.StopReason),
		Mentions:   append([]string(nil), msg.Mentions...),
	}

	switch msg.Role {
	case "user":
		m.Role = "user"
	case "assistant":
		m.Role = "assistant"
		m.BaoziID = msg.Sender
		m.Name = msg.Sender
	case "system":
		m.Role = "assistant"
		m.BaoziID = SenderSystem
		m.Name = SenderSystem
	default:
		m.Role = "user"
	}

	if m.Role == "assistant" && m.BaoziID == "" {
		m.BaoziID = msg.Sender
		m.Name = msg.Sender
	}

	ts, _ := json.Marshal(msg.CreatedAt.UTC().Format(time.RFC3339Nano))
	var adeAction *events.ADEActionRecord
	if msg.ADEAction != nil {
		cp := *msg.ADEAction
		adeAction = &cp
	}
	rec := sessionlog.Record{
		Message: m, Usage: msg.Usage,
		Timestamp:    ts,
		RelayDepth:   msg.RelayDepth,
		InputTokens:  msg.InputTokens,
		OutputTokens: msg.OutputTokens,
		ToolActivity: msg.Tools,
		Widgets:      append([]events.WidgetRef(nil), msg.Widgets...),
		ADEAction:    adeAction,
	}

	path := s.messagesPath(msg.GroupID)
	return sessionlog.AppendRecord(path, rec)
}

// AppendADEAction appends a standalone human ADE card action record to the group transcript.
func (s *Store) AppendADEAction(groupID string, rec events.ADEActionRecord) (GroupMessage, error) {
	if !ValidGroupID(groupID) {
		return GroupMessage{}, errors.New("invalid group id")
	}
	if err := rec.Validate(); err != nil {
		return GroupMessage{}, err
	}
	if rec.At == 0 {
		rec.At = time.Now().UTC().UnixMilli()
	}
	cp := rec
	msg := GroupMessage{
		MsgID:     randomID(),
		GroupID:   groupID,
		Sender:    SenderSystem,
		Role:      "system",
		Content:   rec.Brief,
		CreatedAt: time.UnixMilli(rec.At).UTC(),
		ADEAction: &cp,
	}
	if err := s.AppendMessage(msg); err != nil {
		return GroupMessage{}, err
	}
	return msg, nil
}

func (s *Store) ListMessages(groupID string) ([]GroupMessage, error) {
	if !ValidGroupID(groupID) {
		return nil, errors.New("invalid group id")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	path := s.messagesPath(groupID)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	records, _, err := sessionlog.Read(path)
	if err != nil {
		return nil, fmt.Errorf("read group messages: %w", err)
	}

	messages := make([]GroupMessage, 0, len(records))
	for _, rec := range records {
		m := rec.Message
		var adeAction *events.ADEActionRecord
		if rec.ADEAction != nil {
			cp := *rec.ADEAction
			adeAction = &cp
		}
		gm := GroupMessage{
			MsgID:   m.MsgID,
			GroupID: groupID,
			Content: m.Content, Attachments: m.Attachments, Usage: rec.Usage,
			Reasoning:    m.Reasoning,
			Mentions:     append([]string(nil), m.Mentions...),
			ReplyTo:      m.ReplyTo,
			RunID:        m.RunID,
			StopReason:   string(m.StopReason),
			RelayDepth:   rec.RelayDepth,
			InputTokens:  rec.InputTokens,
			OutputTokens: rec.OutputTokens,
			Tools:        rec.ToolActivity,
			Widgets:      append([]events.WidgetRef(nil), rec.Widgets...),
			ADEAction:    adeAction,
		}

		if len(rec.Timestamp) > 0 {
			var tsStr string
			if json.Unmarshal(rec.Timestamp, &tsStr) == nil {
				if t, err := time.Parse(time.RFC3339Nano, tsStr); err == nil {
					gm.CreatedAt = t
				}
			}
		}

		switch m.Role {
		case "user":
			gm.Role = "user"
			gm.Sender = SenderUser
		case "assistant":
			if m.BaoziID == SenderSystem || m.Name == SenderSystem {
				gm.Role = "system"
				gm.Sender = SenderSystem
			} else {
				gm.Role = "assistant"
				gm.Sender = m.BaoziID
				if gm.Sender == "" {
					gm.Sender = m.Name
				}
			}
		case "system":
			gm.Role = "system"
			gm.Sender = SenderSystem
		default:
			gm.Role = m.Role
			gm.Sender = m.BaoziID
		}

		messages = append(messages, gm)
	}

	return messages, nil
}

func (s *Store) ClearMessages(groupID string) error {
	if !ValidGroupID(groupID) {
		return errors.New("invalid group id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	path := s.messagesPath(groupID)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

func writeJSONAtomic(path string, val any) error {
	data, err := json.MarshalIndent(val, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".group-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)

	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
