package s2sql

import (
	"errors"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

var sqliteDialect = &dialect{
	blob:      "BLOB",
	bigint:    "INTEGER",
	uri:       sqliteURI,
	schemaErr: sqliteSchemaErr,
	openDSN:   sqliteDefaults,
	// The first switch of a new file to WAL fails with SQLITE_BUSY at once, without waiting for the busy timeout.
	pingRetry: sqliteBusyErr,
}

// sqliteURI is "sqlite:///<absolute file>"; "" for an in-memory or temporary database, or a name it cannot read.
func sqliteURI(dsn string) string {
	rest, isURI := strings.CutPrefix(dsn, "file:")
	file, query, _ := strings.Cut(rest, "?")
	if q, err := url.ParseQuery(query); err != nil || slices.Contains(q["mode"], "memory") || q.Has("vfs") {
		return ""
	}
	if isURI {
		// SQLite reads a file: name as a URI: the authority is empty or localhost, and %HH is decoded.
		file, _, _ = strings.Cut(file, "#")
		if after, ok := strings.CutPrefix(file, "//"); ok {
			host, p, _ := strings.Cut(after, "/")
			if host != "" && host != "localhost" {
				return ""
			}
			file = "/" + p
		}
		var err error
		if file, err = url.PathUnescape(file); err != nil {
			return ""
		}
	}
	if file == "" || file == ":memory:" {
		return ""
	}
	if runtime.GOOS == "windows" {
		file = trimDriveSlash(file)
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return ""
	}
	return sqliteFileURI(filepath.ToSlash(abs))
}

// trimDriveSlash drops the "/" before a Windows drive letter, as SQLite does.
func trimDriveSlash(file string) string {
	if len(file) >= 3 && file[0] == '/' && file[2] == ':' && ('a' <= file[1]|0x20 && file[1]|0x20 <= 'z') {
		return file[1:]
	}
	return file
}

// sqliteFileURI is sqlite:// and the absolute slash path, which gains a leading "/" before a Windows drive.
func sqliteFileURI(file string) string {
	if !strings.HasPrefix(file, "/") {
		file = "/" + file
	}
	return (&url.URL{Scheme: "sqlite", Path: file}).String()
}

// sqliteSchemaErr matches SQLITE_ERROR, which a missing table or column carries.
func sqliteSchemaErr(err error) bool {
	var e interface{ Code() int }
	return errors.As(err, &e) && e.Code()&0xff == 1
}

// sqliteBusyErr matches SQLITE_BUSY.
func sqliteBusyErr(err error) bool {
	var e interface{ Code() int }
	return errors.As(err, &e) && e.Code()&0xff == 5
}

// sqliteDefaults adds to a modernc.org/sqlite DSN the settings concurrent writers need, unless the DSN sets them itself.
func sqliteDefaults(dsn string) string {
	base, query, _ := strings.Cut(dsn, "?")
	q, err := url.ParseQuery(query)
	if err != nil {
		// The driver reports the malformed DSN better.
		return dsn
	}
	// Pragma names are case-insensitive; the driver's shorthand keys set the same pragmas, the alias wins, and an empty one sets nothing.
	pragmas := strings.ToLower(strings.Join(q["_pragma"], ","))
	var add []string
	if !strings.Contains(pragmas, "busy_timeout") && sqliteShorthand(q, "_busy_timeout", "_timeout") == "" {
		add = append(add, "_pragma=busy_timeout(10000)")
	}
	if !strings.Contains(pragmas, "journal_mode") && sqliteShorthand(q, "_journal_mode", "_journal") == "" {
		add = append(add, "_pragma=journal_mode(WAL)")
	}
	// A write lock taken at BEGIN cannot fail on upgrade from a read.
	if q.Get("_txlock") == "" {
		add = append(add, "_txlock=immediate")
	}
	if len(add) == 0 {
		return dsn
	}
	// Defaults go first: the driver reads the first _txlock, and an empty one would hide a later value.
	if query != "" {
		add = append(add, query)
	}
	return base + "?" + strings.Join(add, "&")
}

// sqliteShorthand is the value the driver takes for a shorthand key: the alias when present, even empty, else the key.
func sqliteShorthand(q url.Values, key, alias string) string {
	if q.Has(alias) {
		return q.Get(alias)
	}
	return q.Get(key)
}
