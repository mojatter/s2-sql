package s2sql

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
)

// dialect holds what differs between databases; statements are written with "?" placeholders.
type dialect struct {
	// blob and bigint are the column types for bytes and 64-bit integers.
	blob, bigint string
	// numbered rewrites "?" to "$1", "$2", ...
	numbered bool
	// forUpdate and forShare are the row-lock suffixes of a SELECT; empty where a transaction already locks the database.
	forUpdate, forShare string
	// schemaLock serializes concurrent schema creation inside its transaction; empty when none is needed.
	schemaLock string
	// uri returns the database's identity without credentials, or "" when the DSN does not show one.
	uri func(dsn string) string
	// schemaErr reports whether err is the database refusing a statement, such as a missing table, not a failed connection.
	schemaErr func(err error) bool
	// txOptions pin the isolation the row-lock statements rely on, whatever the server's default.
	txOptions *sql.TxOptions
	// openDSN returns the DSN passed to sql.Open; nil passes it as given.
	openDSN func(dsn string) string
	// pingRetry reports whether a failed Ping is worth retrying; nil never retries.
	pingRetry func(err error) bool
}

// dialectFor maps a database/sql driver name to its dialect.
func dialectFor(driver string) (*dialect, error) {
	switch driver {
	case "sqlite":
		return sqliteDialect, nil
	case "pgx":
		return pgxDialect, nil
	case "":
		return nil, fmt.Errorf("s2sql: extra.driver is required")
	}
	return nil, fmt.Errorf("s2sql: unsupported driver %q", driver)
}

// q rewrites a statement's placeholders for d.
func (d *dialect) q(stmt string) string {
	if !d.numbered {
		return stmt
	}
	var b strings.Builder
	n := 0
	for _, r := range stmt {
		if r == '?' {
			n++
			_, _ = b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
