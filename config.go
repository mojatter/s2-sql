package s2sql

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"time"

	"github.com/mojatter/s2"
)

// Type is the s2.Type this backend registers.
const Type s2.Type = "sql"

func init() {
	s2.RegisterNewStorageFunc(Type, NewStorage)
}

// Config holds the sql settings decoded from s2.Config.Extra.
type Config struct {
	// Driver is the database/sql driver name, which also selects the dialect: "sqlite" for SQLite and "pgx" for PostgreSQL.
	Driver string `json:"driver"`
	// DSN is the data source name passed to sql.Open.
	DSN string `json:"dsn"`
	// SchemaCheckOnly makes NewStorage check the schema version without creating or changing tables.
	SchemaCheckOnly bool `json:"schema_check_only,omitempty"`
}

// ErrSchema is returned by NewStorage when the database holds no schema, or one this version cannot use.
var ErrSchema = errors.New("s2sql: unusable schema")

// NewStorage creates a SQL storage.
// cfg.Root is a prefix on every stored name, empty for the whole table, and cfg.Extra holds a Config.
func NewStorage(ctx context.Context, cfg s2.Config) (s2.Storage, error) {
	if err := s2.ValidatePrefix(cfg.Root); err != nil {
		return nil, err
	}
	c, err := decodeConfig(cfg.Extra)
	if err != nil {
		return nil, err
	}
	d, err := dialectFor(c.Driver)
	if err != nil {
		return nil, err
	}
	if c.DSN == "" {
		return nil, errors.New("s2sql: extra.dsn is required")
	}
	dsn := c.DSN
	if d.openDSN != nil {
		dsn = d.openDSN(dsn)
	}
	db, err := sql.Open(c.Driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("s2sql: open %s: %w", c.Driver, err)
	}
	// A database that cannot be reached is not reported as ErrSchema.
	if err := ping(ctx, db, d.pingRetry); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("s2sql: connect %s: %w", c.Driver, err)
	}
	chunkSize, err := ensureSchema(ctx, db, d, !c.SchemaCheckOnly)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &storage{
		db:        db,
		d:         d,
		prefix:    path.Join(cfg.Root),
		chunkSize: chunkSize,
		uri:       s2.JoinURI(d.uri(c.DSN), cfg.Root),
	}, nil
}

// decodeConfig decodes extra, refusing keys Config does not have so that a misspelt one is not silently ignored.
func decodeConfig(extra json.RawMessage) (Config, error) {
	var c Config
	if len(extra) == 0 {
		return c, errors.New("s2sql: extra with driver and dsn is required")
	}
	dec := json.NewDecoder(bytes.NewReader(extra))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("s2sql: invalid extra: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return c, errors.New("s2sql: invalid extra: trailing data")
	}
	return c, nil
}

// openRetry bounds how long ping retries; an error that waited out a timeout first is past it and not retried.
const openRetry = time.Second

// ping is db.PingContext, retried while retry reports the error worth it; nil never retries.
func ping(ctx context.Context, db *sql.DB, retry func(err error) bool) error {
	start := time.Now()
	for {
		err := db.PingContext(ctx)
		if err == nil || retry == nil || !retry(err) || time.Since(start) >= openRetry {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(10 * time.Millisecond):
		}
	}
}
