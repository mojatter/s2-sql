package s2sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// schemaConnector answers every query with one s2_schema row, no row when row is nil, or err; Begin fails with beginErr.
type schemaConnector struct {
	row      []driver.Value
	err      error
	beginErr error
}

func (c *schemaConnector) Connect(context.Context) (driver.Conn, error) { return schemaConn{c}, nil }
func (c *schemaConnector) Driver() driver.Driver                        { return nil }

type schemaConn struct{ c *schemaConnector }

func (s schemaConn) Prepare(string) (driver.Stmt, error) { return s, nil }
func (schemaConn) Close() error                          { return nil }
func (schemaConn) NumInput() int                         { return -1 }
func (s schemaConn) Begin() (driver.Tx, error) {
	if s.c.beginErr != nil {
		return nil, s.c.beginErr
	}
	return nil, errors.New("schema: no transactions")
}
func (schemaConn) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("schema: no exec")
}

func (s schemaConn) Query([]driver.Value) (driver.Rows, error) {
	if s.c.err != nil {
		return nil, s.c.err
	}
	return &schemaRows{row: s.c.row}, nil
}

type schemaRows struct{ row []driver.Value }

func (*schemaRows) Columns() []string { return []string{"version", "chunk_size"} }
func (*schemaRows) Close() error      { return nil }
func (r *schemaRows) Next(dest []driver.Value) error {
	if r.row == nil {
		return io.EOF
	}
	copy(dest, r.row)
	r.row = nil
	return nil
}

func TestEnsureSchemaErrors(t *testing.T) {
	testCases := []struct {
		caseName   string
		conn       *schemaConnector
		create     bool
		want       int
		wantSchema bool
		wantErr    error
	}{
		{caseName: "current", conn: &schemaConnector{row: []driver.Value{int64(schemaVersion), int64(7)}}, want: 7},
		{caseName: "no row", conn: &schemaConnector{}, wantSchema: true},
		{caseName: "other version", conn: &schemaConnector{row: []driver.Value{int64(schemaVersion + 1), int64(7)}}, wantSchema: true},
		{caseName: "zero chunk size", conn: &schemaConnector{row: []driver.Value{int64(schemaVersion), int64(0)}}, wantSchema: true},
		{caseName: "missing table", conn: &schemaConnector{err: codeErr(1)}, wantSchema: true, wantErr: codeErr(1)},
		{caseName: "busy", conn: &schemaConnector{err: codeErr(5)}, wantErr: codeErr(5)},
		{caseName: "deadline", conn: &schemaConnector{err: context.DeadlineExceeded}, wantErr: context.DeadlineExceeded},
		{caseName: "create refused", conn: &schemaConnector{beginErr: codeErr(1)}, create: true, wantSchema: true, wantErr: codeErr(1)},
		{caseName: "create busy", conn: &schemaConnector{beginErr: codeErr(5)}, create: true, wantErr: codeErr(5)},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			db := sql.OpenDB(tc.conn)
			defer func() { _ = db.Close() }()

			got, err := ensureSchema(context.Background(), db, sqliteDialect, tc.create)
			if !tc.wantSchema && tc.wantErr == nil {
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
				return
			}
			require.Equal(t, tc.wantSchema, errors.Is(err, ErrSchema))
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			}
		})
	}
}

func TestREADMESchema(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	require.NoError(t, err)

	stmts := schemaStatements(pgxDialect)
	for _, stmt := range stmts[:len(stmts)-1] {
		require.Contains(t, string(readme), stmt+";")
	}
	insert := strings.NewReplacer("$1", fmt.Sprint(schemaVersion), "$2", fmt.Sprint(DefaultChunkSize)).Replace(stmts[len(stmts)-1])
	require.Contains(t, string(readme), insert+";")
}
