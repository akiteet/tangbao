// Package codedb provides the dedicated SQLite database (code.db) for Code mode
// projects, workspaces, tasks, task sessions, verification runs, persistent
// approvals, and review comments.
package codedb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const DefaultDBFilename = "code.db"

// DB manages the code.db SQLite connection and schema migrations.
type DB struct {
	db   *sql.DB
	path string
}

// Open opens or creates code.db inside dataDir. It creates dataDir if needed,
// configures WAL mode, busy_timeout=5000, synchronous=NORMAL, and foreign_keys=ON,
// and runs any pending schema migrations.
func Open(ctx context.Context, dataDir string) (*DB, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("codedb: data directory is empty")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("codedb: create data directory: %w", err)
	}
	return OpenFile(ctx, filepath.Join(dataDir, DefaultDBFilename))
}

// OpenFile opens or creates a SQLite database at the exact path dbPath.
func OpenFile(ctx context.Context, dbPath string) (*DB, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("codedb: database path is empty")
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("codedb: resolve path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("codedb: create parent directory: %w", err)
	}
	file, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("codedb: ensure database file: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("codedb: close initial file handle: %w", err)
	}

	uriPath := filepath.ToSlash(abs)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	uri := url.URL{
		Scheme: "file",
		Path:   uriPath,
		RawQuery: url.Values{
			"_pragma": {
				"journal_mode=WAL",
				"busy_timeout=5000",
				"synchronous=NORMAL",
				"foreign_keys=ON",
			},
		}.Encode(),
	}

	sqlDB, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("codedb: open sqlite: %w", err)
	}
	// Serialize in-process writes on a single connection while WAL + busy_timeout
	// allow safe concurrent multi-process access (e.g. desktop + tangbaod).
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	d := &DB{db: sqlDB, path: abs}
	if err := d.configurePragmas(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("codedb: configure pragmas: %w", err), sqlDB.Close())
	}
	if err := d.runMigrations(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("codedb: run migrations: %w", err), sqlDB.Close())
	}
	return d, nil
}

func (d *DB) configurePragmas(ctx context.Context) error {
	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
	}
	for _, p := range pragmas {
		if _, err := d.db.ExecContext(ctx, p); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

// Close closes the underlying SQLite database connection.
func (d *DB) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}

// Path returns the absolute path to the opened SQLite database file.
func (d *DB) Path() string {
	if d == nil {
		return ""
	}
	return d.path
}

// SQLDB returns the underlying *sql.DB handle for diagnostics or custom queries.
func (d *DB) SQLDB() *sql.DB {
	if d == nil {
		return nil
	}
	return d.db
}

func (d *DB) write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// GenerateID returns a cryptographically random RFC 4122 UUIDv4 string.
func GenerateID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("codedb: crypto/rand failed: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40 // Version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
