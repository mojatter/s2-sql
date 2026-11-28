package tests

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mojatter/s2"
	s2sql "github.com/mojatter/s2-sql"
	"github.com/stretchr/testify/require"
)

func TestSchema(t *testing.T) {
	ctx := context.Background()
	wrongColumns := func(t *testing.T, db *sql.DB) {
		_, err := db.Exec("DROP TABLE s2_schema")
		require.NoError(t, err)
		_, err = db.Exec("CREATE TABLE s2_schema (id INTEGER PRIMARY KEY)")
		require.NoError(t, err)
	}
	testCases := []struct {
		caseName string
		// prepare runs on the database after a storage created its schema; nil leaves the file absent.
		prepare func(t *testing.T, db *sql.DB)
		create  bool
		wantErr bool
		want    int
	}{
		{caseName: "created", create: true, want: s2sql.DefaultChunkSize},
		{caseName: "not created", wantErr: true},
		{caseName: "existing chunk size kept", create: true, want: 7, prepare: func(t *testing.T, db *sql.DB) {
			_, err := db.Exec("UPDATE s2_schema SET chunk_size = 7")
			require.NoError(t, err)
		}},
		{caseName: "only checked", want: s2sql.DefaultChunkSize, prepare: func(*testing.T, *sql.DB) {}},
		{caseName: "wrong columns", wantErr: true, prepare: wrongColumns},
		{caseName: "wrong columns on create", create: true, wantErr: true, prepare: wrongColumns},
		{caseName: "newer version", create: true, wantErr: true, prepare: func(t *testing.T, db *sql.DB) {
			_, err := db.Exec("UPDATE s2_schema SET version = version + 1")
			require.NoError(t, err)
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			c := s2sql.Config{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "s2.db")}
			if tc.prepare != nil {
				s := newTestStorage(t, c, "")
				tc.prepare(t, s.db)
				require.NoError(t, s.Close())
			}
			c.SchemaCheckOnly = !tc.create
			extra, err := json.Marshal(c)
			require.NoError(t, err)
			strg, err := s2.NewStorage(ctx, s2.Config{Type: s2sql.Type, Extra: extra})
			if tc.wantErr {
				require.ErrorIs(t, err, s2sql.ErrSchema)
				return
			}
			require.NoError(t, err)
			defer func() { _ = strg.(sqlStorage).Close() }()

			// A body one byte past the chunk size takes two chunks.
			require.NoError(t, strg.Put(ctx, s2.NewObjectBytes("k", make([]byte, tc.want+1))))
			db, err := sql.Open(c.Driver, c.DSN)
			require.NoError(t, err)
			defer func() { _ = db.Close() }()

			var chunks int
			require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM s2_chunks").Scan(&chunks))
			require.Equal(t, 2, chunks)
		})
	}
}

func TestCreateSchemaConcurrently(t *testing.T) {
	for _, db := range testDBs(t) {
		t.Run(db.caseName, func(t *testing.T) {
			c := db.extra(t)
			if c.Driver == "pgx" {
				// The shared database must start without tables, so the storages race to create them.
				pg, err := sql.Open(c.Driver, c.DSN)
				require.NoError(t, err)
				defer func() { _ = pg.Close() }()

				_, err = pg.Exec("DROP TABLE IF EXISTS s2_objects, s2_chunks, s2_schema")
				require.NoError(t, err)
			}
			extra, err := json.Marshal(c)
			require.NoError(t, err)
			errs := make(chan error, 4)
			for range cap(errs) {
				go func() {
					strg, err := s2.NewStorage(context.Background(), s2.Config{Type: s2sql.Type, Extra: extra})
					if err == nil {
						err = strg.(sqlStorage).Close()
					}
					errs <- err
				}()
			}
			for range cap(errs) {
				require.NoError(t, <-errs)
			}
		})
	}
}
