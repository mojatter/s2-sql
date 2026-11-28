package s2sql

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDialectQ(t *testing.T) {
	const stmt = "SELECT a FROM t WHERE b = ? AND c > ?"
	require.Equal(t, stmt, sqliteDialect.q(stmt))
	require.Equal(t, "SELECT a FROM t WHERE b = $1 AND c > $2", pgxDialect.q(stmt))
}
