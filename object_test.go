package s2sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

var errFlaky = errors.New("flaky: query failed")

// flakyConnector serves the chunk query from chunks, by its seq argument, and fails the next query when failNext is set.
type flakyConnector struct {
	mu       sync.Mutex
	chunks   [][]byte
	failNext bool
}

func (c *flakyConnector) Connect(context.Context) (driver.Conn, error) { return flakyConn{c}, nil }
func (c *flakyConnector) Driver() driver.Driver                        { return nil }

type flakyConn struct{ c *flakyConnector }

func (f flakyConn) Prepare(string) (driver.Stmt, error) { return flakyStmt(f), nil }
func (flakyConn) Close() error                          { return nil }
func (flakyConn) Begin() (driver.Tx, error)             { return nil, errors.New("flaky: no transactions") }

type flakyStmt struct{ c *flakyConnector }

func (flakyStmt) Close() error  { return nil }
func (flakyStmt) NumInput() int { return -1 }
func (flakyStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("flaky: no exec")
}

func (s flakyStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()

	if s.c.failNext {
		s.c.failNext = false
		return nil, errFlaky
	}
	seq, _ := args[len(args)-1].(int64)
	if seq < 0 || seq >= int64(len(s.c.chunks)) {
		return &flakyRows{}, nil
	}
	return &flakyRows{data: s.c.chunks[seq]}, nil
}

type flakyRows struct {
	data []byte
	done bool
}

func (*flakyRows) Columns() []string { return []string{"data"} }
func (*flakyRows) Close() error      { return nil }
func (r *flakyRows) Next(dest []driver.Value) error {
	if r.done || r.data == nil {
		return io.EOF
	}
	dest[0], r.done = r.data, true
	return nil
}

func TestReadAfterFailedRead(t *testing.T) {
	body := []byte("0123456789abcdefghij")
	conn := &flakyConnector{chunks: [][]byte{body[:4], body[4:8], body[8:12], body[12:16], body[16:]}}
	db := sql.OpenDB(conn)
	defer func() { _ = db.Close() }()

	s := &storage{db: db, d: sqliteDialect, chunkSize: 4}
	r := &chunkReader{ctx: context.Background(), s: s, name: "k", key: "k", bodyID: []byte("id"), buf: conn.chunks[0], remaining: int64(len(body))}

	buf := make([]byte, 4)
	_, err := io.ReadFull(r, buf)
	require.NoError(t, err)
	conn.mu.Lock()
	conn.failNext = true
	conn.mu.Unlock()
	_, err = r.Read(buf)
	require.ErrorIs(t, err, errFlaky)

	// The failed chunk is asked for again, not skipped.
	rest, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, body[4:], rest)
}
