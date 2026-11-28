package s2sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mojatter/s2"
	"github.com/stretchr/testify/require"
)

func TestNewStorageErrors(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "s2.db")
	testCases := []struct {
		caseName string
		root     string
		extra    string
		want     string
		wantIs   error
	}{
		{caseName: "no extra", want: "extra with driver and dsn is required"},
		{caseName: "unknown key", extra: `{"driver":"sqlite","dsn":"x","dns":"y"}`, want: `unknown field "dns"`},
		{caseName: "no driver", extra: `{"dsn":"x"}`, want: "extra.driver is required"},
		{caseName: "unknown driver", extra: `{"driver":"oracle","dsn":"x"}`, want: `unsupported driver "oracle"`},
		{caseName: "sqlite3 driver", extra: `{"driver":"sqlite3","dsn":"x"}`, want: `unsupported driver "sqlite3"`},
		{caseName: "postgres driver", extra: `{"driver":"postgres","dsn":"x"}`, want: `unsupported driver "postgres"`},
		{caseName: "no dsn", extra: `{"driver":"sqlite"}`, want: "extra.dsn is required"},
		{caseName: "second object", extra: `{"driver":"sqlite","dsn":"x"}{"schema_check_only":true}`, want: "invalid extra"},
		{caseName: "trailing brace", extra: `{"driver":"sqlite","dsn":"x"}}`, want: "invalid extra"},
		{caseName: "invalid root", root: "../x", extra: `{"driver":"sqlite","dsn":"` + dsn + `"}`, wantIs: s2.ErrInvalidName},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			_, err := NewStorage(context.Background(), s2.Config{Type: Type, Root: tc.root, Extra: json.RawMessage(tc.extra)})
			require.NotErrorIs(t, err, ErrSchema)
			if tc.wantIs != nil {
				require.ErrorIs(t, err, tc.wantIs)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// busyConnector fails Connect with errs, one each, then connects to an empty schemaConnector.
type busyConnector struct {
	errs     []error
	connects int
}

func (c *busyConnector) Connect(context.Context) (driver.Conn, error) {
	c.connects++
	if len(c.errs) > 0 {
		err := c.errs[0]
		c.errs = c.errs[1:]
		return nil, err
	}
	return schemaConn{&schemaConnector{}}, nil
}
func (c *busyConnector) Driver() driver.Driver { return nil }

func TestPing(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	testCases := []struct {
		caseName     string
		ctx          context.Context
		errs         []error
		retry        func(err error) bool
		wantErr      error
		wantConnects int
	}{
		{caseName: "busy then ok", ctx: context.Background(), errs: []error{codeErr(5)}, retry: sqliteBusyErr, wantConnects: 2},
		{caseName: "extended busy", ctx: context.Background(), errs: []error{codeErr(5 | 1<<8), codeErr(5)}, retry: sqliteBusyErr, wantConnects: 3},
		{caseName: "busy, not sqlite", ctx: context.Background(), errs: []error{codeErr(5)}, wantErr: codeErr(5), wantConnects: 1},
		{caseName: "other error", ctx: context.Background(), errs: []error{codeErr(1)}, retry: sqliteBusyErr, wantErr: codeErr(1), wantConnects: 1},
		{caseName: "cancelled", ctx: cancelled, errs: []error{codeErr(5), codeErr(5)}, retry: sqliteBusyErr, wantErr: context.Canceled},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			conn := &busyConnector{errs: tc.errs}
			db := sql.OpenDB(conn)
			defer func() { _ = db.Close() }()

			err := ping(tc.ctx, db, tc.retry)
			if tc.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.wantErr)
			}
			if tc.wantConnects > 0 {
				require.Equal(t, tc.wantConnects, conn.connects)
			}
		})
	}
}
