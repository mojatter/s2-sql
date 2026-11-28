package s2sql

import (
	"strings"
	"testing"

	"github.com/mojatter/s2"
	"github.com/stretchr/testify/require"
)

func TestRangeCond(t *testing.T) {
	testCases := []struct {
		caseName string
		prefix   string
		cond     string
		args     []any
	}{
		{caseName: "whole table", prefix: "", cond: "1 = 1"},
		{caseName: "directory", prefix: "a/", cond: "name >= ? AND name < ?", args: []any{[]byte("a/"), []byte("a0")}},
		{caseName: "partial name", prefix: "ab", cond: "name >= ? AND name < ?", args: []any{[]byte("ab"), []byte("ac")}},
		{caseName: "multibyte last rune", prefix: "é", cond: "name >= ? AND name < ?", args: []any{[]byte("é"), []byte("\xc3\xaa")}},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			cond, args := rangeCond(tc.prefix)
			require.Equal(t, tc.cond, cond)
			require.Equal(t, tc.args, args)
		})
	}
}

func TestCommonPrefix(t *testing.T) {
	testCases := []struct {
		caseName  string
		full      string
		key       string
		recursive bool
		want      string
	}{
		{caseName: "object", full: "p/", key: "p/a"},
		{caseName: "directory", full: "p/", key: "p/a/b", want: "p/a/"},
		{caseName: "nested directory", full: "p/", key: "p/a/b/c", want: "p/a/"},
		{caseName: "marker", full: "p/", key: "p/a/", want: "p/a/"},
		{caseName: "partial prefix", full: "p/a", key: "p/ab/c", want: "p/ab/"},
		{caseName: "whole table", full: "", key: "a/b", want: "a/"},
		{caseName: "recursive", full: "p/", key: "p/a/b", recursive: true},
		{caseName: "outside full", full: "p/", key: "q/a/b"},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			got, ok := commonPrefix(tc.full, tc.key, tc.recursive)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.want != "", ok)
			if ok {
				// The seek key sorts after every key under the prefix and before the next sibling.
				skip := skipPrefix(got)
				require.Greater(t, skip, got+"\xff")
				require.Less(t, skip, got[:len(got)-1]+"1")
			}
		})
	}
}

func TestKey(t *testing.T) {
	testCases := []struct {
		caseName string
		prefix   string
		name     string
		want     string
		wantErr  bool
	}{
		{caseName: "no prefix", name: "a/b", want: "a/b"},
		{caseName: "prefix", prefix: "p/q", name: "a", want: "p/q/a"},
		{caseName: "invalid name", name: "../a", wantErr: true},
		{caseName: "longest", name: strings.Repeat("a", MaxKeyLength), want: strings.Repeat("a", MaxKeyLength)},
		{caseName: "too long", name: strings.Repeat("a", MaxKeyLength+1), wantErr: true},
		{caseName: "too long with prefix", prefix: "p", name: strings.Repeat("a", MaxKeyLength-1), wantErr: true},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			s := &storage{prefix: tc.prefix}
			got, err := s.key(tc.name)
			if tc.wantErr {
				require.ErrorIs(t, err, s2.ErrInvalidName)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.name, s.rel(got))
		})
	}
}
