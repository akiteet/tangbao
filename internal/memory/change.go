package memory

import (
	"context"
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Target string

const (
	TargetUser  Target = "user"
	TargetCompanion Target = "companion"
)

type RememberRequest struct {
	Text   string `json:"text"`
	Target Target `json:"target,omitempty"`
	Topic  string `json:"topic,omitempty"`
	Source string `json:"source,omitempty"`
}

type RememberResult struct {
	ID           string `json:"id,omitempty"`
	Path         string `json:"path"`
	Warning      string `json:"warning,omitempty"`
	Deduplicated bool   `json:"deduplicated,omitempty"`
}

type ForgetRequest struct {
	ID    string `json:"id,omitempty"`
	Topic string `json:"topic,omitempty"`
}

// ChangeRecord is a single auditable memory mutation from journal.jsonl.
type ChangeRecord struct {
	At      time.Time `json:"timestamp"`
	Action  string    `json:"action"`
	Path    string    `json:"path"`
	ID      string    `json:"id,omitempty"`
	Preview string    `json:"preview,omitempty"`
	Source  string    `json:"source,omitempty"`
}

type journalEntry = ChangeRecord

var (
	shortIDPattern = regexp.MustCompile(`^\[[UB][1-9][0-9]*\]$`)
	shortEntry     = regexp.MustCompile(`^(?:- )?(\[[UB][1-9][0-9]*\])(?:[ \t\r\n]|$)`)
)

func (s *Session) Remember(request RememberRequest) (RememberResult, error) {
	if strings.TrimSpace(request.Text) == "" || !utf8.ValidString(request.Text) || strings.ContainsRune(request.Text, 0) {
		return RememberResult{}, errors.New("memory text must be nonempty UTF-8 text")
	}
	if request.Target == "" {
		request.Target = TargetCompanion
	}
	if request.Target != TargetCompanion && request.Target != TargetUser {
		return RememberResult{}, fmt.Errorf("invalid memory target %q", request.Target)
	}

	e := s.engine
	e.mu.Lock()
	defer e.mu.Unlock()

	source := strings.TrimSpace(request.Source)
	if source == "" {
		source = "tool"
	}

	if request.Topic != "" {
		if request.Target == TargetUser || !validSlug(request.Topic) || strings.HasPrefix(request.Topic, "epoch-") {
			return RememberResult{}, fmt.Errorf("invalid Companion topic %q for target %q", request.Topic, request.Target)
		}
		name := s.path("topics", request.Topic+".md")
		before, err := e.readText(name)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return RememberResult{}, err
		}
		result := RememberResult{Path: filepath.ToSlash(name)}
		if hasDuplicateParagraph(string(before), request.Text) {
			result.Deduplicated = true
			return result, nil
		}
		after := string(before)
		if after != "" && !strings.HasSuffix(after, "\n\n") {
			after = strings.TrimSuffix(after, "\n") + "\n\n"
		}
		after += strings.TrimSuffix(request.Text, "\n") + "\n"
		if err := s.commit(name, before, []byte(after), journalEntry{
			Action:  "remember",
			Path:    result.Path,
			Preview: previewText(request.Text, 120),
			Source:  source,
		}); err != nil {
			return RememberResult{}, err
		}
		return result, nil
	}

	name := s.path("MEMORY.md")
	prefix, quota := byte('B'), e.quotas.CompanionQuotaBytes
	if request.Target == TargetUser {
		name, prefix, quota = userFile, 'U', e.quotas.UserQuotaBytes
	}
	before, err := e.readText(name)
	if err != nil {
		return RememberResult{}, err
	}
	if existingID, ok := findDuplicateShortEntry(string(before), request.Text); ok {
		return RememberResult{
			ID:           existingID,
			Path:         filepath.ToSlash(name),
			Deduplicated: true,
		}, nil
	}
	id, err := s.nextID(prefix, string(before))
	if err != nil {
		return RememberResult{}, err
	}
	after := string(before)
	if after != "" && !strings.HasSuffix(after, "\n") {
		after += "\n"
	}
	text := strings.TrimRight(request.Text, "\r\n")
	after += "- " + id + " " + strings.ReplaceAll(text, "\n", "\n  ") + "\n"

	result := RememberResult{ID: id, Path: filepath.ToSlash(name)}
	if len(after) >= quota-quota/5 {
		result.Warning = "Memory is at or above 80% of its quota. Put long details in topics/<slug>.md."
	}
	if len(after) > quota {
		return RememberResult{Warning: result.Warning}, fmt.Errorf("%s exceeds its %d-byte quota", result.Path, quota)
	}
	if err := s.commit(name, before, []byte(after), journalEntry{
		Action:  "remember",
		Path:    result.Path,
		ID:      id,
		Preview: previewText(text, 120),
		Source:  source,
	}); err != nil {
		return RememberResult{}, err
	}
	return result, nil
}

func (s *Session) Forget(request ForgetRequest) error {
	return s.forgetWithSource(request, "tool")
}

func (s *Session) forgetWithSource(request ForgetRequest, source string) error {
	if (request.Topic == "") == (request.ID == "") {
		return errors.New("forget requires exactly one short ID or topic")
	}
	e := s.engine
	e.mu.Lock()
	defer e.mu.Unlock()
	if request.Topic != "" {
		if !validSlug(request.Topic) || strings.HasPrefix(request.Topic, "epoch-") {
			return fmt.Errorf("invalid topic %q", request.Topic)
		}
		name := s.path("topics", request.Topic+".md")
		before, err := e.readText(name)
		if err != nil {
			return err
		}
		return s.commit(name, before, nil, journalEntry{
			Action:  "forget",
			Path:    filepath.ToSlash(name),
			Preview: previewText(string(before), 120),
			Source:  source,
		})
	}
	id := request.ID
	if !shortIDPattern.MatchString(id) {
		return fmt.Errorf("invalid memory ID %q", id)
	}
	name := s.path("MEMORY.md")
	if id[1] == 'U' {
		name = userFile
	}
	before, err := e.readText(name)
	if err != nil {
		return err
	}
	text := string(before)
	offset := 0
	for line := range strings.SplitAfterSeq(text, "\n") {
		match := shortEntry.FindStringSubmatch(line)
		if match != nil && match[1] == id {
			end := offset + len(line)
			for continuation := range strings.SplitAfterSeq(text[end:], "\n") {
				if !strings.HasPrefix(continuation, "  ") {
					break
				}
				end += len(continuation)
			}
			removed := strings.TrimSpace(text[offset:end])
			after := []byte(text[:offset] + text[end:])
			return s.commit(name, before, after, journalEntry{
				Action:  "forget",
				Path:    filepath.ToSlash(name),
				ID:      id,
				Preview: previewText(removed, 120),
				Source:  source,
			})
		}
		offset += len(line)
	}
	return fmt.Errorf("memory %s: %w", id, os.ErrNotExist)
}

// ForgetEntry removes a short-ID entry from USER.md or companions/<companion>/MEMORY.md
// with full audit logging and index update.
func (e *Engine) ForgetEntry(companion, id string) error {
	s, err := e.StartSession(companion, SessionKindCompanion, "")
	if err != nil {
		return err
	}
	return s.forgetWithSource(ForgetRequest{ID: id}, "user")
}

// DeleteTopic removes a user-facing topic file for a Companion with audit logging and index update.
func (e *Engine) DeleteTopic(companion, slug string) error {
	s, err := e.StartSession(companion, SessionKindCompanion, "")
	if err != nil {
		return err
	}
	return s.forgetWithSource(ForgetRequest{Topic: slug}, "user")
}

// PruneMemory deduplicates short-ID entries and collapses excess blank lines in
// MEMORY.md or USER.md, returning the number of removed duplicate entries.
func (e *Engine) PruneMemory(companion string, target Target) (int, error) {
	if target == "" {
		target = TargetCompanion
	}
	if target != TargetCompanion && target != TargetUser {
		return 0, fmt.Errorf("invalid memory target %q", target)
	}
	s, err := e.StartSession(companion, SessionKindCompanion, "")
	if err != nil {
		return 0, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	name := s.path("MEMORY.md")
	if target == TargetUser {
		name = userFile
	}
	before, err := e.readText(name)
	if err != nil {
		return 0, err
	}
	cleaned, removed := pruneMemoryMarkdown(string(before))
	if removed == 0 && cleaned == string(before) {
		return 0, nil
	}
	if err := s.commit(name, before, []byte(cleaned), journalEntry{
		Action:  "prune",
		Path:    filepath.ToSlash(name),
		Preview: fmt.Sprintf("removed %d duplicate entries", removed),
		Source:  "user",
	}); err != nil {
		return 0, err
	}
	return removed, nil
}

// RecentChanges returns up to limit recent audit records for a Companion, newest first.
func (e *Engine) RecentChanges(companion string, limit int) ([]ChangeRecord, error) {
	if !validSlug(companion) {
		return nil, fmt.Errorf("invalid Companion slug %q", companion)
	}
	if limit <= 0 {
		limit = 20
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var all []ChangeRecord
	journalPath := filepath.Join("companions", companion, "journal.jsonl")
	if err := e.visitJournalRecords(journalPath, func(rec ChangeRecord) error {
		all = append(all, rec)
		return nil
	}); err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, nil
	}
	n := min(limit, len(all))
	out := make([]ChangeRecord, 0, n)
	for i := len(all) - 1; i >= len(all)-n; i-- {
		out = append(out, all[i])
	}
	return out, nil
}

func normalizeMemoryText(s string) string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(s)))
	return strings.Join(fields, " ")
}

func previewText(s string, maxRunes int) string {
	fields := strings.Fields(strings.TrimSpace(s))
	compact := strings.Join(fields, " ")
	if maxRunes <= 0 {
		return compact
	}
	count := 0
	for i := range compact {
		if count == maxRunes {
			return compact[:i] + "…"
		}
		count++
	}
	return compact
}

func hasDuplicateParagraph(existing, candidate string) bool {
	norm := normalizeMemoryText(candidate)
	if norm == "" {
		return false
	}
	for para := range strings.SplitSeq(strings.ReplaceAll(existing, "\r\n", "\n"), "\n\n") {
		if normalizeMemoryText(para) == norm {
			return true
		}
	}
	return false
}

func parseShortEntries(text string) []struct {
	id   string
	body string
	raw  string
} {
	var out []struct {
		id   string
		body string
		raw  string
	}
	offset := 0
	lines := strings.SplitAfter(text, "\n")
	for i := 0; i < len(lines); {
		line := lines[i]
		match := shortEntry.FindStringSubmatch(line)
		if match == nil {
			offset += len(line)
			i++
			continue
		}
		id := match[1]
		end := offset + len(line)
		j := i + 1
		for j < len(lines) && strings.HasPrefix(lines[j], "  ") {
			end += len(lines[j])
			j++
		}
		raw := text[offset:end]
		body := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(raw, "- "), id))
		out = append(out, struct {
			id   string
			body string
			raw  string
		}{id: id, body: body, raw: raw})
		offset = end
		i = j
	}
	return out
}

func findDuplicateShortEntry(existing, candidate string) (string, bool) {
	norm := normalizeMemoryText(candidate)
	if norm == "" {
		return "", false
	}
	for _, entry := range parseShortEntries(existing) {
		if normalizeMemoryText(entry.body) == norm {
			return entry.id, true
		}
	}
	return "", false
}

func pruneMemoryMarkdown(text string) (string, int) {
	if text == "" {
		return "", 0
	}
	lines := strings.SplitAfter(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	seen := make(map[string]bool)
	var out strings.Builder
	removed := 0
	blankRun := 0
	for i := 0; i < len(lines); {
		line := lines[i]
		if line == "" {
			i++
			continue
		}
		if match := shortEntry.FindStringSubmatch(line); match != nil {
			id := match[1]
			var block strings.Builder
			block.WriteString(line)
			j := i + 1
			for j < len(lines) && strings.HasPrefix(lines[j], "  ") {
				block.WriteString(lines[j])
				j++
			}
			raw := block.String()
			body := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(raw, "- "), id))
			norm := normalizeMemoryText(body)
			if norm != "" && seen[norm] {
				removed++
				i = j
				continue
			}
			if norm != "" {
				seen[norm] = true
			}
			blankRun = 0
			out.WriteString(raw)
			i = j
			continue
		}
		if strings.TrimSpace(line) == "" {
			blankRun++
			if blankRun > 1 {
				i++
				continue
			}
		} else {
			blankRun = 0
		}
		out.WriteString(line)
		i++
	}
	return out.String(), removed
}

// Short IDs stay stable across deletes and restarts. USER.md is shared, so
// its ID history includes the journal of every Companion that changed it.
func (s *Session) nextID(prefix byte, text string) (string, error) {
	var highest uint64
	record := func(id string) error {
		if !shortIDPattern.MatchString(id) || id[1] != prefix {
			return nil
		}
		n, err := strconv.ParseUint(id[2:len(id)-1], 10, 64)
		highest = max(highest, n)
		return err
	}
	for line := range strings.SplitSeq(text, "\n") {
		if match := shortEntry.FindStringSubmatch(line); match != nil {
			if err := record(match[1]); err != nil {
				return "", err
			}
		}
	}
	companions := []string{s.companion}
	if prefix == 'U' {
		var err error
		companions, err = s.engine.companionSlugs()
		if err != nil {
			return "", err
		}
	}
	for _, companion := range companions {
		if err := s.engine.visitJournal(filepath.Join("companions", companion, "journal.jsonl"), record); err != nil {
			return "", err
		}
	}
	if highest == ^uint64(0) {
		return "", errors.New("memory IDs exhausted")
	}
	return fmt.Sprintf("[%c%d]", prefix, highest+1), nil
}

func (e *Engine) visitJournal(name string, record func(string) error) error {
	return e.visitJournalRecords(name, func(entry ChangeRecord) error {
		return record(entry.ID)
	})
}

func (e *Engine) visitJournalRecords(name string, record func(ChangeRecord) error) error {
	if _, err := e.confinedPath(name); err != nil {
		return err
	}
	f, err := e.root.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var entry ChangeRecord
		if len(strings.TrimSpace(scanner.Text())) == 0 {
			continue
		}
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			return fmt.Errorf("read memory journal %s: %w", name, err)
		}
		if err := record(entry); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// commit changes a text file and appends its audit entry. If the append fails,
// restore the text and truncate any partial audit entry.
func (s *Session) commit(name string, before, after []byte, entry journalEntry) error {
	e := s.engine
	journal := s.path("journal.jsonl")
	if _, err := e.confinedPath(journal); err != nil {
		return err
	}
	entry.At = time.Now().UTC()
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	f, err := e.root.OpenFile(journal, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if end > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], end-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	if err := e.replaceText(name, after); err != nil {
		return err
	}
	delete(e.indexed, name)
	_, err = f.Write(append(line, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		return errors.Join(err, f.Truncate(end), f.Sync(), e.replaceText(name, before))
	}
	e.indexChangedText(context.Background(), name, after == nil)
	return nil
}

func (e *Engine) replaceText(name string, data []byte) error {
	if _, err := e.confinedPath(name); err != nil {
		return err
	}
	if data == nil {
		return e.root.Remove(name)
	}
	temp := filepath.Join(filepath.Dir(name), ".memory-"+rand.Text()+".tmp")
	f, err := e.root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer e.root.Remove(temp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return e.root.Rename(temp, name)
}

// ReadUser returns the shared USER.md text; a missing file reads as empty.
func (e *Engine) ReadUser() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	data, err := e.readText(userFile)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

// WriteUser replaces the shared USER.md text atomically and refreshes its index.
func (e *Engine) WriteUser(text string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.replaceText(userFile, []byte(text)); err != nil {
		return err
	}
	delete(e.indexed, userFile)
	e.indexChangedText(context.Background(), userFile, false)
	return nil
}
