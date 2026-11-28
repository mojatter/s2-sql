package s2sql

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSQLiteDefaults(t *testing.T) {
	const all = "_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_txlock=immediate"
	testCases := []struct {
		caseName string
		dsn      string
		want     string
	}{
		{caseName: "bare file", dsn: "s2.db", want: "s2.db?" + all},
		{caseName: "other query kept", dsn: "file:s2.db?mode=rwc", want: "file:s2.db?" + all + "&mode=rwc"},
		{caseName: "own busy timeout", dsn: "s2.db?_pragma=busy_timeout(1)", want: "s2.db?_pragma=journal_mode(WAL)&_txlock=immediate&_pragma=busy_timeout(1)"},
		{caseName: "own txlock", dsn: "s2.db?_txlock=deferred&_pragma=journal_mode(DELETE)", want: "s2.db?_pragma=busy_timeout(10000)&_txlock=deferred&_pragma=journal_mode(DELETE)"},
		{caseName: "all set", dsn: "s2.db?" + all, want: "s2.db?" + all},
		{caseName: "upper-case pragmas", dsn: "s2.db?_pragma=BUSY_TIMEOUT(1)&_pragma=JOURNAL_MODE(DELETE)", want: "s2.db?_txlock=immediate&_pragma=BUSY_TIMEOUT(1)&_pragma=JOURNAL_MODE(DELETE)"},
		{caseName: "shorthand busy timeout", dsn: "s2.db?_busy_timeout=1", want: "s2.db?_pragma=journal_mode(WAL)&_txlock=immediate&_busy_timeout=1"},
		{caseName: "timeout alias", dsn: "s2.db?_timeout=1", want: "s2.db?_pragma=journal_mode(WAL)&_txlock=immediate&_timeout=1"},
		{caseName: "shorthand journal mode", dsn: "s2.db?_journal_mode=DELETE", want: "s2.db?_pragma=busy_timeout(10000)&_txlock=immediate&_journal_mode=DELETE"},
		{caseName: "journal alias", dsn: "s2.db?_journal=DELETE", want: "s2.db?_pragma=busy_timeout(10000)&_txlock=immediate&_journal=DELETE"},
		{caseName: "empty txlock", dsn: "s2.db?_txlock=", want: "s2.db?" + all + "&_txlock="},
		{caseName: "empty txlock before txlock", dsn: "s2.db?_txlock=&_txlock=deferred", want: "s2.db?" + all + "&_txlock=&_txlock=deferred"},
		{caseName: "empty busy timeout", dsn: "s2.db?_busy_timeout=", want: "s2.db?" + all + "&_busy_timeout="},
		{caseName: "empty journal mode", dsn: "s2.db?_journal_mode=", want: "s2.db?" + all + "&_journal_mode="},
		{caseName: "empty timeout alias beside busy timeout", dsn: "s2.db?_busy_timeout=5000&_timeout=", want: "s2.db?" + all + "&_busy_timeout=5000&_timeout="},
		{caseName: "empty journal alias beside journal mode", dsn: "s2.db?_journal_mode=DELETE&_journal=", want: "s2.db?" + all + "&_journal_mode=DELETE&_journal="},
		{caseName: "timeout alias beside empty busy timeout", dsn: "s2.db?_busy_timeout=&_timeout=5", want: "s2.db?_pragma=journal_mode(WAL)&_txlock=immediate&_busy_timeout=&_timeout=5"},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			require.Equal(t, tc.want, sqliteDefaults(tc.dsn))
		})
	}
}

func TestSQLiteURI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("expectations are Unix paths")
	}
	abs, err := filepath.Abs("s2.db")
	require.NoError(t, err)
	testCases := []struct {
		caseName string
		dsn      string
		want     string
	}{
		{caseName: "relative file", dsn: "s2.db", want: "sqlite://" + filepath.ToSlash(abs)},
		{caseName: "file URI with query", dsn: "file:/var/lib/s2.db?_txlock=immediate", want: "sqlite:///var/lib/s2.db"},
		{caseName: "memory", dsn: ":memory:"},
		{caseName: "memory mode", dsn: "file:x?mode=memory"},
		{caseName: "temporary", dsn: ""},
		{caseName: "file URI localhost", dsn: "file://localhost/var/lib/s2.db", want: "sqlite:///var/lib/s2.db"},
		{caseName: "file URI empty authority", dsn: "file:///var/lib/s2.db", want: "sqlite:///var/lib/s2.db"},
		{caseName: "file URI escape", dsn: "file:/var/lib/my%20db.db", want: "sqlite:///var/lib/my%20db.db"},
		{caseName: "plain name with space", dsn: "/var/lib/my db.db", want: "sqlite:///var/lib/my%20db.db"},
		{caseName: "file URI other host", dsn: "file://otherhost/x.db"},
		{caseName: "file URI bad escape", dsn: "file:/var/lib/%zz.db"},
		{caseName: "later memory mode", dsn: "file:x.db?mode=rwc&mode=memory"},
		{caseName: "earlier memory mode", dsn: "file:x.db?mode=memory&mode=rwc"},
		{caseName: "empty vfs before vfs", dsn: "file:x.db?vfs=&vfs=memdb"},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			require.Equal(t, tc.want, sqliteURI(tc.dsn))
		})
	}
}

func TestSQLiteFileURI(t *testing.T) {
	testCases := []struct {
		caseName string
		file     string
		want     string
	}{
		{caseName: "unix", file: "/var/lib/s2.db", want: "sqlite:///var/lib/s2.db"},
		{caseName: "windows drive", file: "C:/x/s2.db", want: "sqlite:///C:/x/s2.db"},
		{caseName: "space", file: "/var/lib/my db.db", want: "sqlite:///var/lib/my%20db.db"},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			require.Equal(t, tc.want, sqliteFileURI(tc.file))
		})
	}
}

func TestTrimDriveSlash(t *testing.T) {
	testCases := []struct {
		caseName string
		file     string
		want     string
	}{
		{caseName: "drive", file: "/C:/data/s2.db", want: "C:/data/s2.db"},
		{caseName: "lower-case drive", file: "/c:x", want: "c:x"},
		{caseName: "unix", file: "/var/lib/s2.db", want: "/var/lib/s2.db"},
		{caseName: "no slash", file: "C:/x", want: "C:/x"},
		{caseName: "digit", file: "/1:/x", want: "/1:/x"},
		{caseName: "short", file: "/C", want: "/C"},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			require.Equal(t, tc.want, trimDriveSlash(tc.file))
		})
	}
}

type codeErr int

func (e codeErr) Error() string { return "sqlite error" }
func (e codeErr) Code() int     { return int(e) }

func TestSQLiteSchemaErr(t *testing.T) {
	testCases := []struct {
		caseName string
		err      error
		want     bool
	}{
		{caseName: "error", err: codeErr(1), want: true},
		{caseName: "wrapped", err: fmt.Errorf("x: %w", codeErr(1)), want: true},
		{caseName: "extended code", err: codeErr(1 | 2<<8), want: true},
		{caseName: "busy", err: codeErr(5)},
		{caseName: "deadline", err: context.DeadlineExceeded},
		{caseName: "plain", err: errors.New("reset")},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			require.Equal(t, tc.want, sqliteSchemaErr(tc.err))
		})
	}
}
