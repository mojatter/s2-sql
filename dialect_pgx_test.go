package s2sql

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPostgresURI(t *testing.T) {
	testCases := []struct {
		caseName string
		dsn      string
		env      map[string]string
		want     string
	}{
		{caseName: "url", dsn: "postgres://u:secret@db.example:6543/s2?sslmode=disable", want: "postgres://db.example:6543/s2"},
		{caseName: "url default port", dsn: "postgresql://u@db/s2", want: "postgres://db:5432/s2"},
		{caseName: "url host in query", dsn: "postgres:///s2?host=db", want: "postgres://db:5432/s2"},
		{caseName: "keywords", dsn: "host=db port=6543 dbname=s2 user=u password='p w'", want: "postgres://db:6543/s2"},
		{caseName: "quoted escape", dsn: `host=db dbname='a\'b' password=x`, want: "postgres://db:5432/a%27b"},
		{caseName: "no host", dsn: "dbname=s2"},
		{caseName: "no dbname", dsn: "postgres://db/"},
		{caseName: "several hosts", dsn: "postgres://a,b/s2"},
		{caseName: "socket directory", dsn: "host=/var/run/postgresql dbname=s2"},
		{caseName: "unterminated quote", dsn: "host=db dbname='s2"},
		{caseName: "url search_path", dsn: "postgres://db/s2?search_path=tenant_a"},
		{caseName: "url options with search_path", dsn: "postgres://db/s2?options=-csearch_path%3Dtenant_a"},
		{caseName: "keyword search_path", dsn: "host=db dbname=s2 search_path=tenant_a"},
		{caseName: "keyword options with search_path", dsn: "host=db dbname=s2 options='-c search_path=tenant_a'"},
		{caseName: "keyword upper-case search_path", dsn: "host=db dbname=s2 SEARCH_PATH=tenant_a"},
		{caseName: "url upper-case search_path", dsn: "postgres://db/s2?SEARCH_PATH=tenant_a"},
		{caseName: "options with search-path", dsn: "host=db dbname=s2 options='-c search-path=tenant_a'"},
		{caseName: "options with upper-case search_path", dsn: "postgres://db/s2?options=-cSEARCH_PATH%3Dtenant_a"},
		{caseName: "options without search_path", dsn: "host=db dbname=s2 options='-c statement_timeout=5000'", want: "postgres://db:5432/s2"},
		{caseName: "PGPORT without port", dsn: "postgres://db/s2", env: map[string]string{"PGPORT": "6543"}},
		{caseName: "PGPORT with port", dsn: "postgres://db:6543/s2", env: map[string]string{"PGPORT": "1"}, want: "postgres://db:6543/s2"},
		{caseName: "PGSERVICE without port", dsn: "postgres://db/s2", env: map[string]string{"PGSERVICE": "x"}},
		{caseName: "url service without port", dsn: "postgres://db/s2?service=x"},
		{caseName: "keyword service without port", dsn: "host=db dbname=s2 service=x"},
		{caseName: "service with port", dsn: "postgres://db:1/s2?service=x", want: "postgres://db:1/s2"},
		{caseName: "url host overridden in query", dsn: "postgres://db/s2?host=other", want: "postgres://other:5432/s2"},
		{caseName: "url port in query", dsn: "postgres://db:6000/s2?port=7000", want: "postgres://db:7000/s2"},
		{caseName: "url dbname in query", dsn: "postgres://db/s2?dbname=other", want: "postgres://db:5432/other"},
		{caseName: "url database in query", dsn: "postgres://db/s2?database=other", want: "postgres://db:5432/other"},
		{caseName: "url ipv6", dsn: "postgres://[::1]:6543/s2", want: "postgres://[::1]:6543/s2"},
		{caseName: "keyword ipv6", dsn: "host=::1 dbname=s2", want: "postgres://[::1]:5432/s2"},
		{caseName: "url dbname with slash", dsn: "postgres://db/my%2Fdb"},
		{caseName: "keyword dbname with slash", dsn: "host=db dbname=my/db"},
		{caseName: "url repeated dbname", dsn: "postgres://db/s2?dbname=a&dbname=b", want: "postgres://db:5432/b"},
		{caseName: "url database then dbname", dsn: "postgres://db/s2?database=b&dbname=a", want: "postgres://db:5432/a"},
		{caseName: "url empty port in query", dsn: "postgres://db:6000/s2?port=", want: "postgres://db:5432/s2"},
		{caseName: "url empty host in query", dsn: "postgres://db/s2?host="},
		{caseName: "url empty dbname in query", dsn: "postgres://db/s2?dbname="},
		{caseName: "url hash", dsn: "postgres://db/s2#x"},
		{caseName: "url trailing space", dsn: "postgres://db/s2?dbname=a "},
		{caseName: "url plus", dsn: "postgres://db/s2?dbname=a+b", want: "postgres://db:5432/a+b"},
		{caseName: "url semicolon", dsn: "postgres://db/s2?dbname=a;b", want: "postgres://db:5432/a;b"},
		{caseName: "keyword dbname then database", dsn: "host=db dbname=s2 database=other", want: "postgres://db:5432/other"},
		{caseName: "keyword database", dsn: "host=db database=s2", want: "postgres://db:5432/s2"},
		{caseName: "keyword unquoted backslash", dsn: `host=db dbname=a\ port=6000`},
		{caseName: "keyword carriage return", dsn: "host=db\r\ndbname=s2", want: "postgres://db:5432/s2"},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			// The developer's own environment must not decide the rows that set none.
			t.Setenv("PGPORT", "")
			t.Setenv("PGSERVICE", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			got := postgresURI(tc.dsn)
			require.Equal(t, tc.want, got)
			require.NotContains(t, got, "secret")
		})
	}
}

type stateErr string

func (e stateErr) Error() string    { return "postgres error" }
func (e stateErr) SQLState() string { return string(e) }

func TestPostgresSchemaErr(t *testing.T) {
	testCases := []struct {
		caseName string
		err      error
		want     bool
	}{
		{caseName: "undefined table", err: stateErr("42P01"), want: true},
		{caseName: "wrapped", err: fmt.Errorf("x: %w", stateErr("42703")), want: true},
		{caseName: "connection", err: stateErr("08006")},
		{caseName: "deadline", err: context.DeadlineExceeded},
		{caseName: "plain", err: errors.New("reset")},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			require.Equal(t, tc.want, postgresSchemaErr(tc.err))
		})
	}
}
