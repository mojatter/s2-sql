package s2sql

import (
	"database/sql"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
)

var pgxDialect = &dialect{
	blob:       "BYTEA",
	bigint:     "BIGINT",
	numbered:   true,
	forUpdate:  " FOR UPDATE",
	forShare:   " FOR SHARE",
	schemaLock: "SELECT pg_advisory_xact_lock(7302135)",
	uri:        postgresURI,
	schemaErr:  postgresSchemaErr,
	txOptions:  &sql.TxOptions{Isolation: sql.LevelReadCommitted},
}

// postgresSchemaErr matches SQLSTATE class 42, such as an undefined table or column, or no privilege.
func postgresSchemaErr(err error) bool {
	var e interface{ SQLState() string }
	return errors.As(err, &e) && strings.HasPrefix(e.SQLState(), "42")
}

// postgresURI is "postgres://<host>:<port>/<dbname>", taken from a URL or keyword/value DSN;
// "" when the DSN leaves host, port or dbname to the environment, or picks a schema, which the identity cannot show.
func postgresURI(dsn string) string {
	var kv map[string]string
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		// pgx keeps '#' and refuses or trims spaces, where net/url reads them otherwise.
		u, err := url.Parse(dsn)
		if err != nil || strings.ContainsAny(dsn, "# ") {
			return ""
		}
		kv = map[string]string{"host": u.Hostname(), "port": u.Port(), "database": strings.TrimPrefix(u.Path, "/")}
		// Query parameters win over the URL's own parts, and a repeated one wins over itself, as pgx reads them.
		for pair := range strings.SplitSeq(u.RawQuery, "&") {
			k, v, _ := strings.Cut(pair, "=")
			if k, err = url.PathUnescape(k); err != nil {
				return ""
			}
			if v, err = url.PathUnescape(v); err != nil {
				return ""
			}
			if k != "" {
				kv[pgKey(k)] = v
			}
		}
	} else {
		var ok bool
		if kv, ok = parseKeywords(dsn); !ok {
			return ""
		}
	}
	host, port, db := kv["host"], kv["port"], kv["database"]
	searchPath, options, service := hasKeyFold(kv, "search_path"), kv["options"], kv["service"]
	// The tables live in the schema search_path picks, so two schemas of one database would share the URI.
	// PostgreSQL matches setting names case-insensitively and reads '-' as '_' in options.
	if searchPath || strings.Contains(strings.ReplaceAll(strings.ToLower(options), "-", "_"), "search_path") {
		return ""
	}
	// Several hosts, a socket directory or an unnamed database leave the identity to the driver.
	// A "/" in the database name would read as a Root.
	if host == "" || db == "" || strings.ContainsAny(host, ",/") || strings.Contains(db, "/") {
		return ""
	}
	if port == "" {
		// The driver takes a missing port from PGPORT or a service file.
		if service != "" || os.Getenv("PGPORT") != "" || os.Getenv("PGSERVICE") != "" {
			return ""
		}
		port = "5432"
	}
	return (&url.URL{Scheme: "postgres", Host: net.JoinHostPort(host, port), Path: "/" + db}).String()
}

// pgKey is the key pgx stores a DSN setting under: dbname and database are one setting.
func pgKey(k string) string {
	if k == "dbname" {
		return "database"
	}
	return k
}

// hasKeyFold reports whether m has key, ignoring case.
func hasKeyFold[V any](m map[string]V, key string) bool {
	for k := range m {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// pgSpace is the whitespace pgx and libpq separate keyword/value pairs with.
const pgSpace = " \t\n\r\v\f"

// parseKeywords parses a libpq keyword/value string; ok is false for one it cannot read, or an unquoted backslash.
func parseKeywords(s string) (map[string]string, bool) {
	kv := map[string]string{}
	for s = strings.Trim(s, pgSpace); s != ""; s = strings.TrimLeft(s, pgSpace) {
		key, rest, found := strings.Cut(s, "=")
		if !found {
			return nil, false
		}
		key = strings.Trim(key, pgSpace)
		rest = strings.TrimLeft(rest, pgSpace)
		var val strings.Builder
		if strings.HasPrefix(rest, "'") {
			i := 1
			for ; i < len(rest) && rest[i] != '\''; i++ {
				if rest[i] == '\\' && i+1 < len(rest) {
					i++
				}
				val.WriteByte(rest[i])
			}
			if i == len(rest) {
				return nil, false
			}
			rest = rest[i+1:]
		} else {
			end := strings.IndexAny(rest, pgSpace)
			if end < 0 {
				end = len(rest)
			}
			if strings.Contains(rest[:end], "\\") {
				return nil, false
			}
			val.WriteString(rest[:end])
			rest = rest[end:]
		}
		kv[pgKey(key)] = val.String()
		s = rest
	}
	return kv, true
}
