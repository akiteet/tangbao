package indexdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"tangbao/internal/sessionlog"
)

const (
	MaxPageSize   = 100
	MaxQueryRunes = 256
	PreviewRunes  = 240
)

// Sources lists the authoritative Markdown topic files and session JSONL journals.
type Sources struct {
	Topics   []string
	Journals []string
}

// Scope filters by both specified IDs. The zero value searches across all sources.
// When CompanionID is set and IncludeShared is true, global entries with an empty
// companion_id (such as USER.md) are also included.
type Scope struct {
	CompanionID       string
	SessionID     string
	IncludeShared bool
}

// Hit identifies the source file and the byte offset of the matched entry.
// Topic hits have a title and an offset of zero. Message IDs may be empty in old journals.
type Hit struct {
	Path      string
	Offset    int64
	Title     string
	MsgID     string
	Role      string
	Preview   string
	CompanionID   string
	SessionID string
}

type searchIndex struct {
	kind  string
	fts   string
	short string
}

var (
	topicsIndex   = searchIndex{"topic", "topics_fts", "topics_short_fts"}
	messagesIndex = searchIndex{"message", "messages_fts", "messages_short_fts"}
)

// UpsertTopic refreshes the index for one Markdown topic.
func (d *DB) UpsertTopic(ctx context.Context, path string) error {
	return d.upsertSource(ctx, topicsIndex, path)
}

// UpsertMessages replaces the indexed entries for one session journal.
func (d *DB) UpsertMessages(ctx context.Context, path string) error {
	return d.upsertSource(ctx, messagesIndex, path)
}

func (d *DB) upsertSource(ctx context.Context, idx searchIndex, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	return d.write(ctx, func(tx *sql.Tx) error {
		if err := idx.clear(ctx, tx, "kind = ? AND path = ?", idx.kind, abs); err != nil {
			return err
		}
		return idx.addSource(ctx, tx, abs)
	})
}

// Rebuild atomically replaces search data from the provided files.
func (d *DB) Rebuild(ctx context.Context, sources Sources) error {
	return d.write(ctx, func(tx *sql.Tx) error {
		if err := topicsIndex.replaceAll(ctx, tx, sources.Topics); err != nil {
			return err
		}
		return messagesIndex.replaceAll(ctx, tx, sources.Journals)
	})
}

func (idx searchIndex) replaceAll(ctx context.Context, tx *sql.Tx, paths []string) error {
	if err := idx.clear(ctx, tx, "kind = ?", idx.kind); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if _, exists := seen[abs]; exists {
			continue
		}
		seen[abs] = struct{}{}
		if err := idx.addSource(ctx, tx, abs); err != nil {
			return fmt.Errorf("index %s: %w", abs, err)
		}
	}
	return nil
}

func (idx searchIndex) clear(ctx context.Context, tx *sql.Tx, filter string, args ...any) error {
	ids := "SELECT id FROM source_entries WHERE " + filter
	for _, table := range []string{idx.fts, idx.short} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE rowid IN ("+ids+")", args...); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM source_entries WHERE "+filter, args...)
	return err
}

func scopeForPath(path, kind string) Scope {
	var scope Scope
	dir := "topics"
	if kind == "message" {
		scope.SessionID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		dir = "sessions"
	}
	parent := filepath.Dir(path)
	if kind == "topic" && filepath.Base(filepath.Dir(parent)) == "companions" {
		scope.CompanionID = filepath.Base(parent)
	}
	if filepath.Base(parent) == dir || (kind == "topic" && filepath.Base(parent) == ".epochs") {
		companion := filepath.Dir(parent)
		if filepath.Base(filepath.Dir(companion)) == "companions" {
			scope.CompanionID = filepath.Base(companion)
		}
	}
	return scope
}

func (idx searchIndex) addSource(ctx context.Context, tx *sql.Tx, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	scope := scopeForPath(path, idx.kind)
	if idx == topicsIndex {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		body := indexText(string(data))
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		title := name
		for line := range strings.SplitSeq(body, "\n") {
			if heading, ok := strings.CutPrefix(strings.TrimSpace(line), "# "); ok {
				title = strings.TrimSpace(heading)
				break
			}
		}
		hit := Hit{Path: path, Title: truncate(title, 160), Preview: truncate(strings.TrimSpace(body), PreviewRunes),
			CompanionID: scope.CompanionID, SessionID: scope.SessionID}
		if title == name {
			body = name + "\n" + body
		}
		return idx.insert(ctx, tx, hit, body)
	}
	_, err := sessionlog.Visit(path, func(record sessionlog.Record) error {
		return idx.addMessage(ctx, tx, path, scope, record)
	})
	return err
}

func (idx searchIndex) addMessage(ctx context.Context, tx *sql.Tx, path string, scope Scope, record sessionlog.Record) error {
	body := indexText(record.Content)
	companion := record.CompanionID
	if companion == "" {
		companion = scope.CompanionID
	}
	return idx.insert(ctx, tx, Hit{
		Path: path, Offset: record.Offset, MsgID: record.MsgID, Role: record.Role,
		Preview: truncate(strings.TrimSpace(body), PreviewRunes), CompanionID: companion, SessionID: scope.SessionID,
	}, body)
}

// IndexMessage refreshes a committed journal record and any replaced tail.
func (d *DB) IndexMessage(ctx context.Context, path string, record sessionlog.Record) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	idx := messagesIndex
	return d.write(ctx, func(tx *sql.Tx) error {
		if err := idx.clear(ctx, tx, "kind = ? AND path = ? AND byte_offset >= ?", idx.kind, abs, record.Offset); err != nil {
			return err
		}
		return idx.addMessage(ctx, tx, abs, scopeForPath(abs, idx.kind), record)
	})
}

// RemoveTopic removes a deleted Markdown file from the search index.
func (d *DB) RemoveTopic(ctx context.Context, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	return d.write(ctx, func(tx *sql.Tx) error {
		return topicsIndex.clear(ctx, tx, "kind = ? AND path = ?", topicsIndex.kind, abs)
	})
}

func (idx searchIndex) insert(ctx context.Context, tx *sql.Tx, hit Hit, body string) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO source_entries (kind, path, byte_offset, title, msg_id, role, preview, companion_id, session_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, idx.kind, hit.Path, hit.Offset, hit.Title, hit.MsgID, hit.Role, hit.Preview, hit.CompanionID, hit.SessionID)
	if err != nil {
		return err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+idx.fts+" (rowid, body) VALUES (?, ?)", id, body); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO "+idx.short+" (rowid, terms) VALUES (?, ?)", id, shortTerms(body))
	return err
}

// SearchTopics returns up to limit matches in source path and byte offset order.
// Nonpositive limits use a default of 20 and limits above MaxPageSize are capped.
// An optional scope is applied before the limit and offset.
func (d *DB) SearchTopics(ctx context.Context, query string, limit, offset int, scope ...Scope) ([]Hit, error) {
	return d.search(ctx, topicsIndex, query, limit, offset, scope)
}

// SearchMessages uses the same pagination as SearchTopics.
func (d *DB) SearchMessages(ctx context.Context, query string, limit, offset int, scope ...Scope) ([]Hit, error) {
	return d.search(ctx, messagesIndex, query, limit, offset, scope)
}

func (d *DB) search(ctx context.Context, idx searchIndex, query string, limit, offset int, scopes []Scope) ([]Hit, error) {
	if offset < 0 {
		return nil, errors.New("search offset is negative")
	}
	if len(scopes) > 1 {
		return nil, errors.New("expected at most one search scope")
	}
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, MaxPageSize)
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if len(query) > MaxQueryRunes*utf8.UTFMax {
		return nil, fmt.Errorf("search query exceeds %d characters", MaxQueryRunes)
	}
	query = indexText(query)
	runes := utf8.RuneCountInString(query)
	if runes > MaxQueryRunes {
		return nil, fmt.Errorf("search query exceeds %d characters", MaxQueryRunes)
	}
	table := idx.fts
	if runes <= 2 {
		table = idx.short
		query = shortTerm([]rune(query))
	}
	// MATCH quotes are doubled to interpret user input as a literal phrase.
	phrase := `"` + strings.ReplaceAll(query, `"`, `""`) + `"`
	where := ""
	args := []any{phrase}
	if len(scopes) == 1 {
		if scopes[0].CompanionID != "" {
			if scopes[0].IncludeShared {
				where += " AND (s.companion_id = ? OR s.companion_id = '')"
			} else {
				where += " AND s.companion_id = ?"
			}
			args = append(args, scopes[0].CompanionID)
		}
		if scopes[0].SessionID != "" {
			where += " AND s.session_id = ?"
			args = append(args, scopes[0].SessionID)
		}
	}
	args = append(args, limit, offset)
	rows, err := d.db.QueryContext(ctx, `SELECT s.path, s.byte_offset, s.title, s.msg_id, s.role, s.preview, s.companion_id, s.session_id
FROM `+table+` JOIN source_entries AS s ON s.id = `+table+`.rowid
WHERE `+table+` MATCH ?`+where+` ORDER BY s.path, s.byte_offset LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := make([]Hit, 0, limit)
	for rows.Next() {
		var hit Hit
		if err := rows.Scan(&hit.Path, &hit.Offset, &hit.Title, &hit.MsgID, &hit.Role, &hit.Preview, &hit.CompanionID, &hit.SessionID); err != nil {
			return nil, err
		}
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

// The trigram tokenizer cannot match shorter queries. Store distinct one- and
// two-rune terms as encoded tokens so punctuation and CJK stay searchable.
func shortTerms(body string) string {
	var terms strings.Builder
	seen := make(map[string]struct{})
	add := func(token string) {
		if _, exists := seen[token]; exists {
			return
		}
		seen[token] = struct{}{}
		terms.WriteString(token)
		terms.WriteByte(' ')
	}
	var previous rune
	for offset, current := range body {
		add(shortTerm([]rune{current}))
		if offset > 0 {
			add(shortTerm([]rune{previous, current}))
		}
		previous = current
	}
	return terms.String()
}

func shortTerm(runes []rune) string {
	var token [14]byte
	key := token[:0]
	for _, r := range runes {
		key = append(key, 'x')
		key = strconv.AppendInt(key, int64(unicode.ToLower(r)), 16)
	}
	return string(key)
}

func indexText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}

func truncate(s string, n int) string {
	for offset := range s {
		if n == 0 {
			return s[:offset]
		}
		n--
	}
	return s
}
