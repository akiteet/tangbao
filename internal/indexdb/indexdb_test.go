package indexdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestScopedSearchPaginationRebuildAndMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "search.sqlite")
	sources := Sources{}
	for _, companion := range []string{"a", "b", "c"} {
		root := filepath.Join(dir, "companions", companion)
		for _, folder := range []string{"topics", "sessions"} {
			if err := os.MkdirAll(filepath.Join(root, folder), 0700); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 3 {
			topic := filepath.Join(root, "topics", fmt.Sprintf("%d.md", i))
			writeFile(t, topic, "# 中文检索\n数据库")
			sources.Topics = append(sources.Topics, topic)
		}
		journal := filepath.Join(root, "sessions", "same.jsonl")
		writeFile(t, journal, `{"role":"user","content":"中文检索","msg_id":"one"}
{"role":"assistant","content":"中文检索","msg_id":"two"}
{"role":"user","content":"中文检索","msg_id":"three"}`)
		sources.Journals = append(sources.Journals, journal)
	}
	journal := filepath.Join(dir, "other.jsonl")
	writeFile(t, journal, `{"role":"user","content":"额外来源","companion_id":"b"}`)
	sources.Journals = append(sources.Journals, journal)
	verify := func(db *DB) {
		t.Helper()
		for _, query := range []string{"中", "中文", "中文检索"} {
			for offset, id := range []string{"one", "two", "three"} {
				hits, err := db.SearchMessages(ctx, query, 1, offset, Scope{CompanionID: "b", SessionID: "same"})
				if err != nil || len(hits) != 1 || hits[0].MsgID != id || hits[0].CompanionID != "b" || hits[0].SessionID != "same" {
					t.Fatalf("scoped messages for %q at %d: %+v, %v", query, offset, hits, err)
				}
			}
			if hits, err := db.SearchMessages(ctx, query, 1, 3, Scope{CompanionID: "b"}); err != nil || len(hits) != 0 {
				t.Fatalf("scoped message tail: %+v, %v", hits, err)
			}
			for offset := range 3 {
				hits, err := db.SearchTopics(ctx, query, 1, offset, Scope{CompanionID: "b"})
				if err != nil || len(hits) != 1 || hits[0].CompanionID != "b" || hits[0].Path != sources.Topics[3+offset] {
					t.Fatalf("scoped topic at %d: %+v, %v", offset, hits, err)
				}
			}
			if hits, err := db.SearchTopics(ctx, query, 1, 3, Scope{CompanionID: "b"}); err != nil || len(hits) != 0 {
				t.Fatalf("scoped topic tail: %+v, %v", hits, err)
			}
			if hits, err := db.SearchMessages(ctx, query, 100, 0, Scope{SessionID: "same"}); err != nil || len(hits) != 9 {
				t.Fatalf("session scope: %+v, %v", hits, err)
			}
			if hits, err := db.SearchTopics(ctx, query, 100, 0, Scope{}); err != nil || len(hits) != 9 {
				t.Fatalf("global scope: %+v, %v", hits, err)
			}
		}
	}
	open := func() *DB {
		t.Helper()
		db, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	verifyMetadata := func(db *DB) {
		t.Helper()
		hits, err := db.SearchMessages(ctx, "额外来源", 1, 0, Scope{CompanionID: "b", SessionID: "other"})
		if err != nil || len(hits) != 1 || hits[0].Path != journal {
			t.Fatalf("message metadata scope: %+v, %v", hits, err)
		}
	}
	rebuild := func(db *DB) {
		t.Helper()
		if err := db.Rebuild(ctx, sources); err != nil {
			t.Fatal(err)
		}
		verify(db)
		verifyMetadata(db)
	}
	db := open()
	rebuild(db)
	for _, column := range []string{"companion_id", "session_id"} {
		if _, err := db.db.ExecContext(ctx, "ALTER TABLE source_entries DROP COLUMN "+column); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open()
	verify(db)
	verifyMetadata(db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	rebuild(open())
}

func TestListValuesAndGrants(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t, ctx)
	for collection, values := range map[Collection]map[string]string{
		Settings: {"z": "true", "a": `"one"`}, Providers: {"a": `{"name":"provider"}`},
	} {
		for key, value := range values {
			if err := db.UpsertValue(ctx, collection, key, json.RawMessage(value)); err != nil {
				t.Fatal(err)
			}
		}
	}
	values, err := db.ListValues(ctx, Settings)
	if err != nil || len(values) != 2 || string(values["z"]) != "true" || string(values["a"]) != `"one"` {
		t.Fatalf("settings: %+v, %v", values, err)
	}
	if _, err := db.ListValues(ctx, Collection("other")); err == nil {
		t.Fatal("unknown collection accepted")
	}
	want := map[string]Grant{"a": {Mode: Ask}, "b": {Mode: AcceptEdits, Rules: []GrantRule{{Tool: "read", Decision: RuleAllow}}}}
	for key, grant := range want {
		if err := db.UpsertGrant(ctx, key, grant); err != nil {
			t.Fatal(err)
		}
	}
	grants, err := db.ListGrants(ctx)
	if err != nil || !reflect.DeepEqual(grants, want) {
		t.Fatalf("grants: %+v, %v", grants, err)
	}
}

func TestRebuildAfterDeletingDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "search # 中文.sqlite")
	topic := filepath.Join(dir, "topic.md")
	journal := filepath.Join(dir, "session.jsonl")
	long := strings.Repeat("文", 70000)
	writeFile(t, topic, "# 项目话题\n"+long+"数据库与中文检索\n")
	oldLine := `{"role":"user","content":"先前消息"}` + "\n"
	badLine := "{bad}\n"
	newLine := `{"role":"assistant","msg_id":"m-2","content":"` + long + `数据库与中文检索"}`
	writeFile(t, journal, oldLine+badLine+newLine)
	verify := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		db, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.Rebuild(ctx, Sources{Topics: []string{topic, topic}, Journals: []string{journal}}); err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{"数", "数据", "数据库", "数据库与中文检索"} {
			topics, err := db.SearchTopics(ctx, query, 10, 0)
			if err != nil || len(topics) != 1 || topics[0].Path != topic || topics[0].Title != "项目话题" {
				t.Fatalf("topics %q: %+v, %v", query, topics, err)
			}
			messages, err := db.SearchMessages(ctx, query, 10, 0)
			if err != nil || len(messages) != 1 || messages[0].Path != journal || messages[0].MsgID != "m-2" || messages[0].Role != "assistant" || messages[0].Offset != int64(len(oldLine+badLine)) {
				t.Fatalf("messages %q: %+v, %v", query, messages, err)
			}
			for _, hit := range []Hit{topics[0], messages[0]} {
				if !utf8.ValidString(hit.Preview) || utf8.RuneCountInString(hit.Preview) != PreviewRunes {
					t.Fatalf("preview has the wrong length or encoding: %q", hit.Preview)
				}
			}
		}
		for _, table := range []string{"topics_fts", "messages_fts", "topics_short_fts", "messages_short_fts"} {
			var retained int
			err := db.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name = ?", table+"_content").Scan(&retained)
			if err != nil || retained != 0 {
				t.Fatalf("%s retained content: %d, %v", table, retained, err)
			}
		}
		var blobs int
		err = db.db.QueryRowContext(ctx, `SELECT count(*) FROM source_entries WHERE
typeof(kind) = 'blob' OR typeof(path) = 'blob' OR typeof(title) = 'blob' OR
typeof(msg_id) = 'blob' OR typeof(role) = 'blob' OR typeof(preview) = 'blob'`).Scan(&blobs)
		if err != nil || blobs != 0 {
			t.Fatalf("source BLOBs: %d, %v", blobs, err)
		}
	}
	verify()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	verify()
}

func TestUpsertSearchPaginationAndRollback(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t, ctx)
	topic := filepath.Join(dir, "topic.md")
	journal := filepath.Join(dir, "session.jsonl")
	writeFile(t, topic, `# 原来`)
	if err := db.UpsertTopic(ctx, topic); err != nil {
		t.Fatal(err)
	}
	writeFile(t, topic, `# 现在`)
	if err := db.UpsertTopic(ctx, topic); err != nil {
		t.Fatal(err)
	}
	if hits, err := db.SearchTopics(ctx, "原来", 1, 0); err != nil || len(hits) != 0 {
		t.Fatalf("old topic hits: %+v, %v", hits, err)
	}
	var lines strings.Builder
	for i := range MaxPageSize + 2 {
		fmt.Fprintf(&lines, "{\"role\":\"user\",\"msg_id\":\"%d\",\"content\":\"甲\\\"乙 中文消息\"}\n", i)
	}
	writeFile(t, journal, lines.String())
	if err := db.UpsertMessages(ctx, journal); err != nil {
		t.Fatal(err)
	}
	hits, err := db.SearchMessages(ctx, `甲"乙`, MaxPageSize+5, 1)
	if err != nil || len(hits) != MaxPageSize || hits[0].MsgID != "1" || hits[99].MsgID != "100" {
		t.Fatalf("capped page: %+v, %v", hits, err)
	}
	if hits, err := db.SearchMessages(ctx, "中文", 2, MaxPageSize+1); err != nil || len(hits) != 1 || hits[0].MsgID != "101" {
		t.Fatalf("last page: %+v, %v", hits, err)
	}
	writeFile(t, journal, `{"role":"user","content":"其他内容"}`)
	if err := db.UpsertMessages(ctx, journal); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"中", "中文", "中文消息"} {
		if hits, err := db.SearchMessages(ctx, query, 1, 0); err != nil || len(hits) != 0 {
			t.Fatalf("old message hits for %q: %+v, %v", query, hits, err)
		}
	}
	writeFile(t, topic, "# 临时")
	if err := db.Rebuild(ctx, Sources{Topics: []string{topic}, Journals: []string{filepath.Join(dir, "missing.jsonl")}}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rebuild with missing journal = %v", err)
	}
	if hits, err := db.SearchTopics(ctx, "现在", 1, 0); err != nil || len(hits) != 1 {
		t.Fatalf("prior topic after rollback: %+v, %v", hits, err)
	}
	if hits, err := db.SearchMessages(ctx, "其他内容", 1, 0); err != nil || len(hits) != 1 {
		t.Fatalf("prior journal after rollback: %+v, %v", hits, err)
	}
	if err := db.Rebuild(ctx, Sources{}); err != nil {
		t.Fatal(err)
	}
	if hits, err := db.SearchMessages(ctx, "其他内容", 1, 0); err != nil || len(hits) != 0 {
		t.Fatalf("removed journal after rebuild: %+v, %v", hits, err)
	}
}

func TestValuesGrantsAndConnectionPragmas(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t, ctx)
	verifyPragmas := func() {
		t.Helper()
		if got := db.db.Stats().MaxOpenConnections; got != 1 {
			t.Fatalf("max connections = %d", got)
		}
		for name, want := range map[string]int{"cache_size": -2000, "temp_store": 1, "mmap_size": 0, "busy_timeout": 5000, "synchronous": 1} {
			var got int
			if err := db.db.QueryRowContext(ctx, "PRAGMA "+name).Scan(&got); err != nil || got != want {
				t.Fatalf("PRAGMA %s = %d, %v, want %d", name, got, err, want)
			}
		}
		var journalMode string
		if err := db.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil || !strings.EqualFold(journalMode, "wal") {
			t.Fatalf("PRAGMA journal_mode = %q, %v, want wal", journalMode, err)
		}
	}
	verifyPragmas()
	db.db.SetMaxIdleConns(0)
	verifyPragmas()
	db.db.SetMaxIdleConns(1)

	values := map[Collection]json.RawMessage{
		Settings:  json.RawMessage(`false`),
		Providers: json.RawMessage(`{"model":"local"}`),
		Projects:  json.RawMessage(`{"root":"project"}`),
	}
	for collection, value := range values {
		if err := db.UpsertValue(ctx, collection, "same", value); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.UpsertValue(ctx, Settings, "other", json.RawMessage(`"keep"`)); err != nil {
		t.Fatal(err)
	}
	values[Settings] = json.RawMessage(`true`)
	if err := db.UpsertValue(ctx, Settings, "same", values[Settings]); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertValue(ctx, Settings, "same", json.RawMessage(`"`+strings.Repeat("x", MaxValueBytes)+`"`)); err == nil {
		t.Fatal("accepted oversized value")
	}
	grant := Grant{Rules: []GrantRule{
		{Tool: "write", PathPattern: "docs/*", Decision: RuleAllow},
		{Tool: "bash", CommandPrefix: "git push", Decision: RuleDeny},
	}}
	for _, mode := range []PermissionMode{Ask, AcceptEdits, BypassPermissions} {
		grant.Mode = mode
		if err := db.UpsertGrant(ctx, "same", grant); err != nil {
			t.Fatal(err)
		}
		if got, err := db.GetGrant(ctx, "same"); err != nil || !reflect.DeepEqual(got, grant) {
			t.Fatalf("grant = %+v, %v, want %+v", got, err, grant)
		}
	}
	if err := db.UpsertGrant(ctx, "same", Grant{Mode: "invalid"}); err == nil {
		t.Fatal("accepted invalid grant mode")
	}
	var blobs int
	if err := db.db.QueryRowContext(ctx, `SELECT count(*) FROM keyed_values WHERE typeof(value) <> 'text'`).Scan(&blobs); err != nil || blobs != 0 {
		t.Fatalf("non-text config values: %d, %v", blobs, err)
	}
	if err := db.Rebuild(ctx, Sources{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, filepath.Join(dir, "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for collection, want := range values {
		if got, err := db.GetValue(ctx, collection, "same"); err != nil || string(got) != string(want) {
			t.Fatalf("%s = %s, %v, want %s", collection, got, err, want)
		}
	}
	if got, err := db.GetValue(ctx, Settings, "other"); err != nil || string(got) != `"keep"` {
		t.Fatalf("neighbor setting = %s, %v", got, err)
	}
	if got, err := db.GetGrant(ctx, "same"); err != nil || !reflect.DeepEqual(got, grant) {
		t.Fatalf("persisted grant = %+v, %v", got, err)
	}
	if err := db.DeleteGrant(ctx, "same"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetGrant(ctx, "same"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted grant: %v", err)
	}
	if err := db.DeleteValue(ctx, Projects, "same"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetValue(ctx, Projects, "same"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted project: %v", err)
	}
}

func openTestDB(t *testing.T, ctx context.Context) (*DB, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := Open(ctx, filepath.Join(dir, "index.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, dir
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestScopeIncludeSharedAndEpochs(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t, ctx)

	userMD := filepath.Join(dir, "USER.md")
	alphaTopic := filepath.Join(dir, "companions", "alpha", "topics", "note.md")
	alphaEpoch := filepath.Join(dir, "companions", "alpha", ".epochs", "epoch-1.md")
	betaEpoch := filepath.Join(dir, "companions", "beta", ".epochs", "epoch-1.md")
	for _, p := range []string{userMD, alphaTopic, alphaEpoch, betaEpoch} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, userMD, "shared-token in user")
	writeFile(t, alphaTopic, "shared-token in alpha topic")
	writeFile(t, alphaEpoch, "shared-token in alpha epoch")
	writeFile(t, betaEpoch, "shared-token in beta epoch")

	if err := db.Rebuild(ctx, Sources{Topics: []string{userMD, alphaTopic, alphaEpoch, betaEpoch}}); err != nil {
		t.Fatal(err)
	}

	// Companion-only scope excludes USER.md and other Companions, includes own .epochs.
	betaOnly, err := db.SearchTopics(ctx, "shared-token", 10, 0, Scope{CompanionID: "beta"})
	if err != nil || len(betaOnly) != 1 || betaOnly[0].Path != betaEpoch {
		t.Fatalf("beta-only scope: %+v, %v", betaOnly, err)
	}

	// IncludeShared adds USER.md (empty companion_id) without leaking alpha's .epochs.
	betaShared, err := db.SearchTopics(ctx, "shared-token", 10, 0, Scope{CompanionID: "beta", IncludeShared: true})
	if err != nil || len(betaShared) != 2 {
		t.Fatalf("beta shared scope: %+v, %v", betaShared, err)
	}
	for _, hit := range betaShared {
		if strings.Contains(hit.Path, "alpha") {
			t.Fatalf("beta shared scope leaked alpha: %+v", hit)
		}
	}
}

func TestLegacyBaoziColumnMigrationPreservesKeyedValues(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy.sqlite")

	// Seed a legacy SQLite database with source_entries.baozi_id, FTS5 tables,
	// and keyed_values (settings + grants).
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyDDL := `
CREATE TABLE keyed_values (
    collection TEXT NOT NULL CHECK (collection IN ('settings', 'providers', 'projects', 'grants')),
    key TEXT NOT NULL CHECK (key <> ''),
    value TEXT NOT NULL CHECK (json_valid(value) AND octet_length(value) <= 65536),
    PRIMARY KEY (collection, key)
) STRICT, WITHOUT ROWID;
CREATE TABLE source_entries (
    id INTEGER PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('topic', 'message')),
    path TEXT NOT NULL,
    byte_offset INTEGER NOT NULL,
    title TEXT NOT NULL,
    msg_id TEXT NOT NULL,
    role TEXT NOT NULL,
    preview TEXT NOT NULL,
    baozi_id TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    UNIQUE (kind, path, byte_offset)
) STRICT;
CREATE VIRTUAL TABLE topics_fts USING fts5(body, tokenize='trigram', content='', contentless_delete=1);
CREATE VIRTUAL TABLE messages_fts USING fts5(body, tokenize='trigram', content='', contentless_delete=1);
CREATE VIRTUAL TABLE topics_short_fts USING fts5(terms, content='', contentless_delete=1, detail=none);
CREATE VIRTUAL TABLE messages_short_fts USING fts5(terms, content='', contentless_delete=1, detail=none);
INSERT INTO keyed_values (collection, key, value) VALUES ('settings', 'theme', '"dark"');
INSERT INTO keyed_values (collection, key, value) VALUES ('grants', 'tangbao', '{"mode":"acceptEdits"}');
INSERT INTO source_entries (kind, path, byte_offset, title, msg_id, role, preview, baozi_id, session_id)
VALUES ('topic', '/tmp/baozis/tangbao/topics/old.md', 0, 'old', '', '', 'stale', 'tangbao', '');
INSERT INTO topics_fts (rowid, body) VALUES (1, 'stale legacy topic');
`
	if _, err := rawDB.ExecContext(ctx, legacyDDL); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open migrated legacy DB: %v", err)
	}
	defer db.Close()

	// Verify baozi_id column is gone and companion_id column is present.
	var oldCol, newCol, staleRows int
	if err := db.db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('source_entries') WHERE name = 'baozi_id'").Scan(&oldCol); err != nil {
		t.Fatal(err)
	}
	if err := db.db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('source_entries') WHERE name = 'companion_id'").Scan(&newCol); err != nil {
		t.Fatal(err)
	}
	if err := db.db.QueryRowContext(ctx, "SELECT count(*) FROM source_entries").Scan(&staleRows); err != nil {
		t.Fatal(err)
	}
	if oldCol != 0 || newCol != 1 || staleRows != 0 {
		t.Fatalf("unexpected migrated schema/rows: oldCol=%d newCol=%d staleRows=%d", oldCol, newCol, staleRows)
	}

	// Verify keyed_values (settings & grants) survived untouched.
	rawTheme, err := db.GetValue(ctx, Settings, "theme")
	if err != nil || string(rawTheme) != `"dark"` {
		t.Fatalf("settings lost during migration: theme=%q err=%v", string(rawTheme), err)
	}
	grant, err := db.GetGrant(ctx, "tangbao")
	if err != nil || grant.Mode != AcceptEdits {
		t.Fatalf("grants lost during migration: grant=%+v err=%v", grant, err)
	}

	// Verify fresh indexing & scoped search work on recreated tables.
	topicPath := filepath.Join(dir, "companions", "tangbao", "topics", "fresh.md")
	if err := os.MkdirAll(filepath.Dir(topicPath), 0700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, topicPath, "fresh migrated companion note")
	if err := db.Rebuild(ctx, Sources{Topics: []string{topicPath}}); err != nil {
		t.Fatalf("Rebuild after migration: %v", err)
	}
	hits, err := db.SearchTopics(ctx, "migrated", 5, 0, Scope{CompanionID: "tangbao"})
	if err != nil || len(hits) != 1 || hits[0].CompanionID != "tangbao" {
		t.Fatalf("SearchTopics after migration: hits=%+v err=%v", hits, err)
	}
}
