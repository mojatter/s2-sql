package tests

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mojatter/s2"
	s2sql "github.com/mojatter/s2-sql"
	"github.com/stretchr/testify/require"
)

func TestNewStorageErrors(t *testing.T) {
	dir := t.TempDir()
	testCases := []struct {
		caseName string
		extra    string
		want     string
	}{
		{caseName: "unreachable with schema check only", extra: `{"driver":"sqlite","dsn":"` + filepath.Join(dir, "missing", "s2.db") + `","schema_check_only":true}`, want: "s2sql: connect sqlite"},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			_, err := s2.NewStorage(context.Background(), s2.Config{Type: s2sql.Type, Extra: json.RawMessage(tc.extra)})
			require.NotErrorIs(t, err, s2sql.ErrSchema)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
