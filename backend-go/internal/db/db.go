// Package db opens the SQLite database and brings it to the schema of version 0003. The schema is the one the Python
// backend's Alembic migrations made (schema.sql, version 0002); 0003 is the first of this backend: it drops the
// stored events, which this backend writes in its own way, and the sync's memory of what it fetched, so the first sync
// fetches everything again. This backend does not migrate otherwise: an empty database gets the schema, a database at
// 0003 is used as it is, one at 0002 is moved on after a backup, anything else is refused.
package db

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "github.com/mattn/go-sqlite3"

	"github.com/frankandreas/family-planner/backend-go/internal/nightly"
)

const (
	// Head is the schema version this backend works on (in the table alembic_version, named by the tool that began it).
	Head = "0003"
	// pythonHead is the version Python's last migration left: the only one that is moved on.
	pythonHead = "0002"
)

// schema.sql holds the statements Alembic ran up to 0002, so a new database has the same schema as an older one.
//
//go:embed schema.sql
var createSchema string

// Open opens the database of a URL (sqlite:///relative.db, sqlite:////absolute.db), creating its folder. Every
// connection enforces foreign keys and uses write-ahead logging (the screens keep reading while a sync writes); there is
// exactly one connection, which serialises all access (SQLite allows one writer anyway: one handle avoids "database is
// locked" without retries). A transaction takes the write lock at its start (BEGIN IMMEDIATE), waiting up to ten
// seconds for another process (the update script's backup).
func Open(url string) (*sql.DB, error) {
	path, err := file(url)
	if err != nil {
		return nil, err
	}
	dsn := "file::memory:?"
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("db: %w", err)
		}
		// A path with "?" or "#" is not supported (the driver would read it as DSN options)
		dsn = "file:" + path + "?"
	}
	conn, err := sql.Open("sqlite3", dsn+"_foreign_keys=on&_busy_timeout=10000&_txlock=immediate&_journal_mode=WAL")
	if err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	conn.SetMaxOpenConns(1)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("db: %w", err)
	}
	return conn, nil
}

// file is the path of a sqlite:/// URL (or ":memory:").
func file(url string) (string, error) {
	path, ok := strings.CutPrefix(url, "sqlite:///")
	if !ok || path == "" {
		return "", fmt.Errorf("db: DATABASE_URL %q is not a sqlite:/// URL", url)
	}
	return path, nil
}

// Setup brings the database to Head: an empty one gets the schema, one at Head is left alone, one at Python's 0002 gets
// a backup in dataDir/backups first and is then moved on, and anything else is refused with an error naming what it
// found (and left as it is). Nothing slow runs inside the transaction of the step: the backup comes before it.
func Setup(conn *sql.DB, dataDir string) error {
	ctx := context.Background()
	var versioned, tables int
	if err := conn.QueryRowContext(ctx, `SELECT coalesce(sum(name = 'alembic_version'), 0), count(*)
		FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`).Scan(&versioned, &tables); err != nil {
		return fmt.Errorf("db: %w", err)
	}
	switch {
	case tables == 0:
		return upgrade(ctx, conn, "")
	case versioned == 0:
		return errors.New("db: the database has tables but no alembic_version: not a planner database")
	}
	found, err := versions(ctx, conn)
	if err != nil {
		return err
	}
	switch {
	case found == Head:
		return nil
	case found != pythonHead:
		return fmt.Errorf("db: the database is at version %q, this backend needs %s or %s", found, pythonHead, Head)
	}
	if _, err := nightly.MakeIn(conn, dataDir, "before-migration"); err != nil {
		return fmt.Errorf("db: the backup before the migration: %w", err)
	}
	return upgrade(ctx, conn, pythonHead)
}

// versions is the one version in alembic_version, or the several, joined by a comma, or none (""): never accepted.
func versions(ctx context.Context, conn interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (string, error) {
	rows, err := conn.QueryContext(ctx, "SELECT version_num FROM alembic_version")
	if err != nil {
		return "", fmt.Errorf("db: %w", err)
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return "", fmt.Errorf("db: %w", err)
		}
		found = append(found, v)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("db: %w", err)
	}
	return strings.Join(found, ","), nil
}

// upgrade is one transaction: the schema first when the database is new (from == ""), then the step from 0002 to 0003.
// The version is read again once the write lock is held, so a step already done by another process is not done twice.
func upgrade(ctx context.Context, conn *sql.DB, from string) error {
	tx, err := conn.BeginTx(ctx, nil) // BEGIN IMMEDIATE
	if err != nil {
		return fmt.Errorf("db: %w", err)
	}
	defer tx.Rollback()
	if from == "" {
		if _, err := tx.ExecContext(ctx, createSchema); err != nil {
			return fmt.Errorf("db: creating the schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO alembic_version (version_num) VALUES (?)", pythonHead); err != nil {
			return fmt.Errorf("db: %w", err)
		}
	} else if now, err := versions(ctx, tx); err != nil {
		return err
	} else if now == Head {
		return nil
	} else if now != from {
		return fmt.Errorf("db: the database is at version %q, this backend needs %s or %s", now, pythonHead, Head)
	}
	for _, statement := range []string{
		// The stored events are Python's text; this backend writes its own and never reads that
		"DELETE FROM series",
		// So the first sync of each source fetches everything again
		"UPDATE sources SET content_hash = NULL",
		"UPDATE calendars SET ctag = NULL",
		"UPDATE alembic_version SET version_num = '" + Head + "'",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("db: step to %s: %w", Head, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: %w", err)
	}
	return nil
}
