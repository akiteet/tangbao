// Package indexdb stores keyed configuration and a rebuildable local search index.
package indexdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"tangbao/internal/sessionlog"
)

type DB struct {
	db *sql.DB
}

// Open creates or opens a database file. Its parent directory must exist.
func Open(ctx context.Context, path string) (*DB, error) {
	if path == "" {
		return nil, errors.New("index database path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}

	uriPath := filepath.ToSlash(abs)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	// The driver applies these settings every time it opens a connection.
	uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: url.Values{
		"_pragma": {
			"journal_mode=WAL",
			"busy_timeout=5000",
			"synchronous=NORMAL",
			"cache_size=-2000",
			"temp_store=FILE",
			"mmap_size=0",
		},
	}.Encode()}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	index := &DB{db: db}
	if err := index.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		return migrateSourceScope(ctx, tx)
	}); err != nil {
		return nil, errors.Join(fmt.Errorf("initialize index database: %w", err), db.Close())
	}
	return index, nil
}

func (d *DB) Close() error {
	return d.db.Close()
}

func (d *DB) write(ctx context.Context, run func(*sql.Tx) error) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateSourceScope(ctx context.Context, tx *sql.Tx) error {
	// One-time boundary migration: legacy databases stored baozi_id and stale
	// baozis/ paths in the rebuildable search index. Recreate the search tables
	// cleanly with companion_id while preserving keyed_values untouched.
	var legacyCol int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('source_entries') WHERE name = 'baozi_id'").Scan(&legacyCol); err != nil {
		return err
	}
	if legacyCol > 0 {
		for _, stmt := range []string{
			"DROP TABLE IF EXISTS source_entries",
			"DROP TABLE IF EXISTS topics_fts",
			"DROP TABLE IF EXISTS messages_fts",
			"DROP TABLE IF EXISTS topics_short_fts",
			"DROP TABLE IF EXISTS messages_short_fts",
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, schema)
		return err
	}

	changed := false
	for _, column := range []string{"companion_id", "session_id"} {
		var present int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('source_entries') WHERE name = ?", column).Scan(&present); err != nil {
			return err
		}
		if present == 0 {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE source_entries ADD COLUMN "+column+" TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
			changed = true
		}
	}
	if !changed {
		return nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT DISTINCT kind, path FROM source_entries")
	if err != nil {
		return err
	}
	defer rows.Close()
	type source struct{ kind, path string }
	var sources []source
	for rows.Next() {
		var item source
		if err := rows.Scan(&item.kind, &item.path); err != nil {
			return err
		}
		sources = append(sources, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range sources {
		scope := scopeForPath(item.path, item.kind)
		if _, err := tx.ExecContext(ctx, `UPDATE source_entries
SET companion_id = ?, session_id = ? WHERE kind = ? AND path = ?`, scope.CompanionID, scope.SessionID, item.kind, item.path); err != nil {
			return err
		}
		if item.kind == messagesIndex.kind {
			// Older rows contain offsets but no Companion ID. Reuse journal metadata
			// when the source is available, and keep path scope for offline sources.
			_, err := sessionlog.Visit(item.path, func(record sessionlog.Record) error {
				if record.CompanionID == "" || record.CompanionID == scope.CompanionID {
					return nil
				}
				_, err := tx.ExecContext(ctx, `UPDATE source_entries SET companion_id = ?
WHERE kind = ? AND path = ? AND byte_offset = ? AND msg_id = ?`,
					record.CompanionID, item.kind, item.path, record.Offset, record.MsgID)
				return err
			})
			if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
				return err
			}
		}
	}
	return nil
}

const schema = `
CREATE TABLE IF NOT EXISTS keyed_values (
    collection TEXT NOT NULL CHECK (collection IN ('settings', 'providers', 'projects', 'grants')),
    key TEXT NOT NULL CHECK (key <> ''),
    value TEXT NOT NULL CHECK (json_valid(value) AND octet_length(value) <= 65536),
    PRIMARY KEY (collection, key)
) STRICT, WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS source_entries (
    id INTEGER PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('topic', 'message')),
    path TEXT NOT NULL,
    byte_offset INTEGER NOT NULL,
    title TEXT NOT NULL,
    msg_id TEXT NOT NULL,
    role TEXT NOT NULL,
    preview TEXT NOT NULL,
    companion_id TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    UNIQUE (kind, path, byte_offset)
) STRICT;

CREATE VIRTUAL TABLE IF NOT EXISTS topics_fts USING fts5(
    body, tokenize='trigram', content='', contentless_delete=1
);
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
    body, tokenize='trigram', content='', contentless_delete=1
);
CREATE VIRTUAL TABLE IF NOT EXISTS topics_short_fts USING fts5(
    terms, content='', contentless_delete=1, detail=none
);
CREATE VIRTUAL TABLE IF NOT EXISTS messages_short_fts USING fts5(
    terms, content='', contentless_delete=1, detail=none
);
`
