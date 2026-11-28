package s2sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// schemaVersion is the version of the tables this code reads and writes.
const schemaVersion = 1

// DefaultChunkSize is the chunk size a new database is created with; an existing one keeps its own.
const DefaultChunkSize = 1 << 20

// schemaStatements create the tables, in order, for d.
func schemaStatements(d *dialect) []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS s2_schema (
  id         INTEGER NOT NULL PRIMARY KEY,
  version    INTEGER NOT NULL,
  chunk_size INTEGER NOT NULL
)`,
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS s2_objects (
  name          %[1]s NOT NULL PRIMARY KEY,
  body_id       %[1]s NOT NULL UNIQUE,
  length        %[2]s NOT NULL,
  etag          TEXT NOT NULL,
  content_type  %[1]s NOT NULL,
  last_modified %[2]s NOT NULL,
  metadata      TEXT NOT NULL
)`, d.blob, d.bigint),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS s2_chunks (
  body_id %[1]s NOT NULL,
  seq     %[2]s NOT NULL,
  data    %[1]s NOT NULL,
  PRIMARY KEY (body_id, seq)
)`, d.blob, d.bigint),
		d.q(`INSERT INTO s2_schema (id, version, chunk_size) VALUES (1, ?, ?) ON CONFLICT (id) DO NOTHING`),
	}
}

// ensureSchema creates the tables when create is set, then checks the version and returns the database's chunk size.
func ensureSchema(ctx context.Context, db *sql.DB, d *dialect, create bool) (int, error) {
	if create {
		err := createSchema(ctx, db, d)
		switch {
		case err != nil && d.schemaErr(err):
			return 0, fmt.Errorf("%w: create schema: %w", ErrSchema, err)
		case err != nil:
			return 0, fmt.Errorf("s2sql: create schema: %w", err)
		}
	}
	var version, chunkSize int
	err := db.QueryRowContext(ctx, `SELECT version, chunk_size FROM s2_schema WHERE id = 1`).Scan(&version, &chunkSize)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, fmt.Errorf("%w: s2_schema has no row", ErrSchema)
	case err != nil && d.schemaErr(err):
		return 0, fmt.Errorf("%w: read s2_schema: %w", ErrSchema, err)
	case err != nil:
		return 0, fmt.Errorf("s2sql: read s2_schema: %w", err)
	case version != schemaVersion:
		return 0, fmt.Errorf("%w: version %d, this build uses %d", ErrSchema, version, schemaVersion)
	case chunkSize <= 0:
		return 0, fmt.Errorf("%w: chunk_size %d", ErrSchema, chunkSize)
	}
	return chunkSize, nil
}

// createSchema runs schemaStatements in one transaction.
func createSchema(ctx context.Context, db *sql.DB, d *dialect) error {
	tx, err := db.BeginTx(ctx, d.txOptions)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if d.schemaLock != "" {
		if _, err := tx.ExecContext(ctx, d.schemaLock); err != nil {
			return err
		}
	}
	stmts := schemaStatements(d)
	for i, stmt := range stmts {
		var args []any
		if i == len(stmts)-1 {
			args = []any{schemaVersion, DefaultChunkSize}
		}
		if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}
