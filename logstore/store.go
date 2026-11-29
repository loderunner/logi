// Package logstore keeps log lines in an in-memory DuckDB database. It is the
// only package that writes SQL.
package logstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/duckdb/duckdb-go/v2"
)

// Options configures a Store.
type Options struct {
	// MemoryLimit is DuckDB's memory_limit, such as "1GB". Data over the limit
	// spills to a private temporary directory.
	MemoryLimit string
}

// Store is the log database. It is safe for concurrent use, except that it
// has one Writer at a time.
//
// Each field found in the logs gets a VARCHAR column with a generated name,
// k1, k2 and so on. DuckDB identifiers are case-insensitive and the table
// already has id, ts, raw and vals, so a field such as "ID", "Level" next to
// "level", or "raw" would collide with another column. Callers pass fields, and
// only this package sees the column names.
type Store struct {
	db  *sql.DB
	dir *privateDir

	// mu guards columns, which maps each field to its column name. The Writer
	// adds a field only after the ALTER TABLE that creates its column has
	// committed, so a query never names a column that doesn't exist yet.
	mu      sync.RWMutex
	columns map[string]string
}

// Open removes the temporary directories that crashed runs left behind,
// creates a private one for this run, and opens an empty database. Open
// doesn't check opts.MemoryLimit: DuckDB rejects a bad value, and Open returns
// that error.
func Open(ctx context.Context, opts Options) (*Store, error) {
	root := os.TempDir()

	err := cleanStale(root)
	if err != nil {
		return nil, fmt.Errorf("clean stale directories: %w", err)
	}

	dir, err := newPrivateDir(root)
	if err != nil {
		return nil, err
	}

	connector, err := duckdb.NewConnector(
		"",
		func(execer driver.ExecerContext) error {
			return configure(ctx, execer, opts.MemoryLimit, dir.path)
		},
	)
	if err != nil {
		_ = dir.Close()
		return nil, fmt.Errorf("open duckdb: %w", err)
	}

	db := sql.OpenDB(connector)

	// The connector runs configure on the first connection, so Ping is where
	// a bad memory limit fails. configure's error names the setting, which
	// the person who chose it recognizes: "open duckdb" would only bury it.
	err = db.PingContext(ctx)
	if err != nil {
		_ = db.Close()
		_ = dir.Close()

		return nil, err
	}

	_, err = db.ExecContext(
		ctx,
		"CREATE TABLE logs(id BIGINT, ts BIGINT, raw VARCHAR, vals VARCHAR)",
	)
	if err != nil {
		_ = db.Close()
		_ = dir.Close()

		return nil, fmt.Errorf("create logs table: %w", err)
	}

	return &Store{db: db, dir: dir, columns: make(map[string]string)}, nil
}

// Close closes the database and removes the private directory. Close the
// Writer first.
func (s *Store) Close() error {
	dbErr := s.db.Close()
	dirErr := s.dir.Close()

	return errors.Join(dbErr, dirErr)
}

// configure applies the settings that every connection needs. The connector
// calls it for each new connection.
func configure(
	ctx context.Context,
	execer driver.ExecerContext,
	memoryLimit, tempDir string,
) error {
	// label names the setting in an error, in words that the person who chose
	// the value recognizes.
	settings := []struct{ name, label, value string }{
		{"memory_limit", "memory limit", memoryLimit},
		{"temp_directory", "temporary directory", tempDir},
	}

	for _, s := range settings {
		stmt := fmt.Sprintf("SET %s = %s", s.name, quote(s.value))

		_, err := execer.ExecContext(ctx, stmt, nil)
		if err != nil {
			return fmt.Errorf("invalid %s %q: %w", s.label, s.value, err)
		}
	}

	return nil
}

// quote returns s as a SQL string literal.
func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
