package tests

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/mojatter/s2"
	s2sql "github.com/mojatter/s2-sql"
	"github.com/mojatter/s2/s2test"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// envPostgresDSN names a PostgreSQL database the suite may empty; unset skips the PostgreSQL runs.
const envPostgresDSN = "S2_SQL_TEST_POSTGRES_DSN"

// testDB is a database the suite runs against.
type testDB struct {
	caseName string
	// extra returns the settings for a fresh, empty database.
	extra func(t testing.TB) s2sql.Config
}

func testDBs(t testing.TB) []testDB {
	dbs := []testDB{{caseName: "sqlite", extra: func(t testing.TB) s2sql.Config {
		return s2sql.Config{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "s2.db")}
	}}}
	dsn := os.Getenv(envPostgresDSN)
	if dsn == "" {
		t.Logf("%s is unset; PostgreSQL is skipped", envPostgresDSN)
		return dbs
	}
	pg := func(dsn string) func(t testing.TB) s2sql.Config {
		return func(t testing.TB) s2sql.Config {
			c := s2sql.Config{Driver: "pgx", DSN: dsn}
			emptyTables(t, c)
			return c
		}
	}
	// The row locks must hold whatever isolation the server defaults to.
	rr := dsn + " default_transaction_isolation='repeatable read'"
	if strings.Contains(dsn, "://") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		rr = dsn + sep + "default_transaction_isolation=repeatable%20read"
	}
	return append(dbs, testDB{caseName: "postgres", extra: pg(dsn)}, testDB{caseName: "postgres repeatable read", extra: pg(rr)})
}

// emptyTables deletes every row of a shared database before a case and restores the default chunk size.
func emptyTables(t testing.TB, c s2sql.Config) {
	t.Helper()
	strg := newTestStorage(t, c, "")
	for _, stmt := range []string{
		"DELETE FROM s2_objects",
		"DELETE FROM s2_chunks",
		fmt.Sprintf("UPDATE s2_schema SET chunk_size = %d", s2sql.DefaultChunkSize),
	} {
		_, err := strg.db.Exec(stmt)
		require.NoError(t, err)
	}
}

// sqlStorage is what an s2-sql storage implements.
type sqlStorage interface {
	s2.Storage
	s2.Uploader
	s2.Mover
	s2.Opener
	s2.Counter
	Close() error
}

// testStorage is a storage with a second handle on its database, for the checks a Storage cannot answer.
type testStorage struct {
	sqlStorage
	db   *sql.DB
	cfg  s2sql.Config
	root string
}

// newTestStorage opens a storage on c rooted at root and closes it with the test.
func newTestStorage(t testing.TB, c s2sql.Config, root string) *testStorage {
	t.Helper()
	extra, err := json.Marshal(c)
	require.NoError(t, err)
	strg, err := s2.NewStorage(context.Background(), s2.Config{Type: s2sql.Type, Root: root, Extra: extra})
	require.NoError(t, err)
	s, ok := strg.(sqlStorage)
	require.True(t, ok, "%T lacks an optional interface", strg)
	t.Cleanup(func() { _ = s.Close() })
	db, err := sql.Open(c.Driver, c.DSN)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return &testStorage{sqlStorage: s, db: db, cfg: c, root: root}
}

// withChunkSize stores n as the database's chunk size and reopens s, which reads it only when opened.
func withChunkSize(t testing.TB, s *testStorage, n int) *testStorage {
	t.Helper()
	_, err := s.db.Exec(fmt.Sprintf("UPDATE s2_schema SET chunk_size = %d", n))
	require.NoError(t, err)
	return newTestStorage(t, s.cfg, s.root)
}

// chunkSizeOf reads the chunk size the database was given.
func chunkSizeOf(t testing.TB, db *sql.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.QueryRow("SELECT chunk_size FROM s2_schema").Scan(&n))
	return n
}

func TestS2Test(t *testing.T) {
	ctx := context.Background()
	testCases := []struct {
		caseName string
		run      func(s2.Storage) error
	}{
		{caseName: "GetPut", run: func(s s2.Storage) error { return s2test.TestStorageGetPut(ctx, s) }},
		{caseName: "GetNotExist", run: func(s s2.Storage) error { return s2test.TestStorageGetNotExist(ctx, s) }},
		{caseName: "Exists", run: func(s s2.Storage) error { return s2test.TestStorageExists(ctx, s) }},
		{caseName: "UploadConditions", run: func(s s2.Storage) error { return s2test.TestStorageUploadConditions(ctx, s) }},
		{caseName: "OpenSinceGet", run: func(s s2.Storage) error { return s2test.TestStorageOpenSinceGet(ctx, s) }},
		{caseName: "Open", run: func(s s2.Storage) error { return s2test.TestStorageOpen(ctx, s) }},
		{caseName: "Stat", run: func(s s2.Storage) error { return s2test.TestStorageStat(ctx, s) }},
		{caseName: "CopyMove", run: func(s s2.Storage) error { return s2test.TestStorageCopyMove(ctx, s) }},
		{caseName: "Delete", run: func(s s2.Storage) error { return s2test.TestStorageDelete(ctx, s) }},
		{caseName: "PutMetadata", run: func(s s2.Storage) error { return s2test.TestStoragePutMetadata(ctx, s) }},
		{caseName: "NameEscape", run: func(s s2.Storage) error { return s2test.TestStorageNameEscape(ctx, s) }},
		{caseName: "SubConsistency", run: func(s s2.Storage) error { return s2test.TestStorageSubConsistency(ctx, s) }},
		{caseName: "DirMarker", run: func(s s2.Storage) error { return s2test.TestStorageDirMarker(ctx, s) }},
		{caseName: "DirMarkerBesideObject", run: func(s s2.Storage) error { return s2test.TestStorageDirMarkerBesideObject(ctx, s) }},
		{caseName: "ListRecursivePrefix", run: func(s s2.Storage) error { return s2test.TestStorageListRecursivePrefix(ctx, s) }},
		{caseName: "ListPaging", run: func(s s2.Storage) error { return s2test.TestStorageListPaging(ctx, s) }},
		{caseName: "ListDefaultPage", run: func(s s2.Storage) error { return s2test.TestStorageListDefaultPage(ctx, s) }},
		{caseName: "Count", run: func(s s2.Storage) error { return s2test.TestStorageCount(ctx, s) }},
		{caseName: "ObjectConcurrency", run: func(s s2.Storage) error { return s2test.TestStorageObjectConcurrency(ctx, s) }},
		{caseName: "List", run: func(s s2.Storage) error {
			for _, name := range []string{"a.txt", "b.txt", "cc/c1.txt", "cc/c2.txt"} {
				if err := s.Put(ctx, s2.NewObjectBytes(name, []byte(name))); err != nil {
					return err
				}
			}
			if err := s2test.TestStorageListRecursive(ctx, s, "a.txt", "b.txt", "cc/c1.txt", "cc/c2.txt"); err != nil {
				return err
			}
			if err := s2test.TestStorageListWithPrefixes(ctx, s, "", []string{"cc/"}, "a.txt", "b.txt"); err != nil {
				return err
			}
			return s2test.TestStorageList(ctx, s, "cc", "cc/c1.txt", "cc/c2.txt")
		}},
	}
	for _, db := range testDBs(t) {
		for _, prefix := range []string{"", "pfx", "p/q"} {
			for _, tc := range testCases {
				t.Run(fmt.Sprintf("%s/%s/prefix=%q", db.caseName, tc.caseName, prefix), func(t *testing.T) {
					strg := newTestStorage(t, db.extra(t), prefix)
					require.NoError(t, tc.run(strg.sqlStorage))
					requireConsistent(t, strg)
				})
			}
		}
	}
}

// requireConsistent checks that every chunk belongs to a row and every row has exactly its body's chunks.
func requireConsistent(t *testing.T, s *testStorage) {
	t.Helper()
	size := chunkSizeOf(t, s.db)
	var orphans int
	require.NoError(t, s.db.QueryRow(`SELECT COUNT(*) FROM s2_chunks c WHERE NOT EXISTS (SELECT 1 FROM s2_objects o WHERE o.body_id = c.body_id)`).Scan(&orphans))
	require.Zero(t, orphans, "chunks no row names")

	rows, err := s.db.Query(`SELECT o.name, o.length, COUNT(c.seq), COALESCE(SUM(LENGTH(c.data)), 0) FROM s2_objects o
LEFT JOIN s2_chunks c ON c.body_id = o.body_id GROUP BY o.name, o.length`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var name []byte
		var length, chunks, stored int64
		require.NoError(t, rows.Scan(&name, &length, &chunks, &stored))
		require.Equal(t, length, stored, "stored bytes of %q", name)
		require.Equal(t, (length+size-1)/size, chunks, "chunks of %q", name)
	}
	require.NoError(t, rows.Err())
}

// eachDB runs fn on a fresh storage of every test database, rooted at root.
func eachDB(t *testing.T, root string, fn func(t *testing.T, s *testStorage)) {
	for _, db := range testDBs(t) {
		t.Run(db.caseName, func(t *testing.T) {
			s := newTestStorage(t, db.extra(t), root)
			fn(t, s)
			requireConsistent(t, s)
		})
	}
}

func TestListByteOrder(t *testing.T) {
	ctx := context.Background()
	// Go string order is byte order, which no collation may change.
	names := []string{"a.txt", "A.txt", "a/b", "a.", "a\x00b", "é", "z", "日本", "a0", "B"}
	want := slices.Clone(names)
	slices.Sort(want)
	eachDB(t, "", func(t *testing.T, s *testStorage) {
		for _, name := range names {
			require.NoError(t, s.Put(ctx, s2.NewObjectBytes(name, []byte(name))))
		}
		res, err := s.List(ctx, s2.ListOptions{Recursive: true})
		require.NoError(t, err)
		got := make([]string, 0, len(res.Objects))
		for _, o := range res.Objects {
			got = append(got, o.Name())
		}
		require.Equal(t, want, got)

		// "A.txt" and "a.txt" are two keys.
		o, err := s.Get(ctx, "A.txt")
		require.NoError(t, err)
		require.Equal(t, "A.txt", o.Name())
		b, err := readAll(o)
		require.NoError(t, err)
		require.Equal(t, "A.txt", b)
	})
}

// failingReader yields n bytes and then fails with err, or errBody when err is nil.
type failingReader struct {
	n   int
	err error
}

var errBody = errors.New("body failed")

func (r *failingReader) Read(p []byte) (int, error) {
	if r.n == 0 {
		if r.err != nil {
			return 0, r.err
		}
		return 0, errBody
	}
	n := min(len(p), r.n)
	r.n -= n
	return n, nil
}

func TestListMaxLimit(t *testing.T) {
	testCases := []struct {
		caseName  string
		names     []string
		opts      s2.ListOptions
		want      []string
		wantPfxes []string
	}{
		{caseName: "empty range", opts: s2.ListOptions{Prefix: "none/", Recursive: true}},
		{caseName: "recursive with objects", names: []string{"a", "d/b"}, opts: s2.ListOptions{Recursive: true}, want: []string{"a", "d/b"}},
		{caseName: "with a common prefix", names: []string{"a", "d/b"}, want: []string{"a"}, wantPfxes: []string{"d/"}},
	}
	for _, tc := range testCases {
		t.Run(tc.caseName, func(t *testing.T) {
			eachDB(t, "", func(t *testing.T, s *testStorage) {
				// A regression loops, so it fails on the deadline instead of hanging.
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()

				for _, name := range tc.names {
					require.NoError(t, s.Put(ctx, s2.NewObjectBytes(name, nil)))
				}
				opts := tc.opts
				opts.Limit = math.MaxInt
				res, err := s.List(ctx, opts)
				require.NoError(t, err)
				got := make([]string, 0, len(res.Objects))
				for _, o := range res.Objects {
					got = append(got, o.Name())
				}
				require.Equal(t, tc.want, nilIfEmpty(got))
				require.Equal(t, tc.wantPfxes, nilIfEmpty(res.CommonPrefixes))
				require.Empty(t, res.NextAfter)
			})
		})
	}
}

// nilIfEmpty lets a table leave an empty expectation unset.
func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

func TestCountUpTo(t *testing.T) {
	ctx := context.Background()
	testCases := []struct {
		caseName string
		upTo     int64
		want     int64
	}{
		{caseName: "no cap", want: 3},
		// The storage itself stops one past UpTo; s2.Count caps the rest.
		{caseName: "below the count", upTo: 1, want: 2},
		{caseName: "at the count", upTo: 3, want: 3},
		{caseName: "largest", upTo: math.MaxInt64, want: 3},
	}
	eachDB(t, "", func(t *testing.T, s *testStorage) {
		for _, name := range []string{"a", "b", "c"} {
			require.NoError(t, s.Put(ctx, s2.NewObjectBytes(name, nil)))
		}
		for _, tc := range testCases {
			t.Run(tc.caseName, func(t *testing.T) {
				res, err := s.Count(ctx, s2.CountOptions{UpTo: tc.upTo})
				require.NoError(t, err)
				require.Equal(t, tc.want, res.Objects)
			})
		}
	})
}

func TestListBatchAroundPrefixes(t *testing.T) {
	ctx := context.Background()
	// Prefixes holding more keys than the 16-row batch List reads after a common prefix (minListBatch), between runs of more objects than it.
	const minListBatch = 16
	var names, want []string
	for i := range 3 {
		for j := range minListBatch + 5 {
			names = append(names, fmt.Sprintf("d%d/k%03d", i, j))
		}
		want = append(want, fmt.Sprintf("d%d/", i))
		for j := range 2*minListBatch + 3 {
			name := fmt.Sprintf("d%d_%03d", i, j)
			names = append(names, name)
			want = append(want, name)
		}
	}
	testCases := []struct {
		caseName string
		limit    int
	}{
		{caseName: "one page", limit: 1000},
		{caseName: "small pages", limit: 7},
	}
	eachDB(t, "", func(t *testing.T, s *testStorage) {
		for _, name := range names {
			require.NoError(t, s.Put(ctx, s2.NewObjectBytes(name, nil)))
		}
		for _, tc := range testCases {
			t.Run(tc.caseName, func(t *testing.T) {
				var got []string
				for after := ""; ; {
					res, err := s.List(ctx, s2.ListOptions{After: after, Limit: tc.limit})
					require.NoError(t, err)
					for _, o := range res.Objects {
						got = append(got, o.Name())
					}
					got = append(got, res.CommonPrefixes...)
					if res.NextAfter == "" {
						break
					}
					after = res.NextAfter
				}
				slices.Sort(got)
				require.Equal(t, want, got)
			})
		}
	})
}

func TestFailedPutLeavesNoChunks(t *testing.T) {
	ctx := context.Background()
	testCases := []struct {
		caseName string
		err      error
	}{
		{caseName: "body error", err: errBody},
		// A source cut off part-way, such as an HTTP body, reports io.ErrUnexpectedEOF itself.
		{caseName: "unexpected EOF", err: io.ErrUnexpectedEOF},
	}
	eachDB(t, "", func(t *testing.T, s *testStorage) {
		s = withChunkSize(t, s, 4)
		for _, tc := range testCases {
			t.Run(tc.caseName, func(t *testing.T) {
				obj := s2.NewObjectReader("k", io.NopCloser(&failingReader{n: 10, err: tc.err}), 20)
				require.ErrorIs(t, s.Put(ctx, obj), tc.err)
				var n int
				require.NoError(t, s.db.QueryRow("SELECT COUNT(*) FROM s2_chunks").Scan(&n))
				require.Zero(t, n)
				exists, err := s.Exists(ctx, "k")
				require.NoError(t, err)
				require.False(t, exists)
			})
		}
	})
}

func TestConcurrentConditionalUploads(t *testing.T) {
	ctx := context.Background()
	const writers = 8
	eachDB(t, "", func(t *testing.T, s *testStorage) {
		// Bodies differ across rounds too: rewriting the body a condition names keeps its ETag.
		race := func(round string, opts func(i int) s2.UploadOptions) (won int, etags []string) {
			var errs []error
			var mu sync.Mutex
			var wg sync.WaitGroup
			for i := range writers {
				wg.Go(func() {
					res, err := s.Upload(ctx, s2.NewObjectBytes("k", fmt.Appendf(nil, "%s %d", round, i)), opts(i))
					mu.Lock()
					defer mu.Unlock()

					if err == nil {
						won++
						etags = append(etags, res.ETag)
						return
					}
					errs = append(errs, err)
				})
			}
			wg.Wait()
			// A failure must be reported from the test goroutine.
			for _, err := range errs {
				require.ErrorIs(t, err, s2.ErrPreconditionFailed)
			}
			return won, etags
		}

		won, etags := race("create", func(int) s2.UploadOptions { return s2.UploadOptions{IfNoneMatch: "*"} })
		require.Equal(t, 1, won, "IfNoneMatch winners")

		// Every writer holds the same ETag; one replaces it and the rest find it changed.
		won, _ = race("replace", func(int) s2.UploadOptions { return s2.UploadOptions{IfMatch: etags[0]} })
		require.Equal(t, 1, won, "IfMatch winners")

		// Unconditional writers to one existing key all succeed.
		won, _ = race("overwrite", func(int) s2.UploadOptions { return s2.UploadOptions{} })
		require.Equal(t, writers, won, "unconditional winners")
	})
}

func TestKeyLength(t *testing.T) {
	ctx := context.Background()
	eachDB(t, "pfx", func(t *testing.T, s *testStorage) {
		// The cap counts the root: "pfx/" plus the name.
		fits := strings.Repeat("a", s2sql.MaxKeyLength-len("pfx/"))
		require.NoError(t, s.Put(ctx, s2.NewObjectBytes(fits, nil)))
		err := s.Put(ctx, s2.NewObjectBytes(fits+"a", nil))
		require.ErrorIs(t, err, s2.ErrInvalidName)
		_, err = s.Get(ctx, fits+"a")
		require.ErrorIs(t, err, s2.ErrInvalidName)
	})
}

func TestConditionalUploadErrorName(t *testing.T) {
	eachDB(t, "pfx", func(t *testing.T, s *testStorage) {
		require.NoError(t, s.Close())
		_, err := s.Upload(context.Background(), s2.NewObjectBytes("k", nil), s2.UploadOptions{IfNoneMatch: "*"})
		// The error names what the caller passed, not the stored key.
		require.ErrorContains(t, err, `"k"`)
		require.NotContains(t, err.Error(), "pfx/k")
	})
}

func TestSignedURL(t *testing.T) {
	eachDB(t, "", func(t *testing.T, s *testStorage) {
		_, err := s.SignedURL(context.Background(), s2.SignedURLOptions{Name: "k"})
		require.ErrorIs(t, err, errors.ErrUnsupported)
	})
}

func quotedMD5(b []byte) string {
	sum := md5.Sum(b)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// BenchmarkChunkSize writes and reads back one 32 MiB body per chunk size.
func BenchmarkChunkSize(b *testing.B) {
	ctx := context.Background()
	body := make([]byte, 32<<20)
	for i := range body {
		body[i] = byte(i * 7)
	}
	for _, db := range testDBs(b) {
		for _, size := range []int{256 << 10, 1 << 20, 4 << 20, 16 << 20} {
			b.Run(fmt.Sprintf("%s/%dKiB", db.caseName, size>>10), func(b *testing.B) {
				s := withChunkSize(b, newTestStorage(b, db.extra(b), ""), size)
				b.SetBytes(int64(2 * len(body)))
				for b.Loop() {
					require.NoError(b, s.Put(ctx, s2.NewObjectBytes("k", body)))
					rc, err := s.Open(ctx, "k")
					require.NoError(b, err)
					n, err := io.Copy(io.Discard, rc)
					require.NoError(b, err)
					require.Equal(b, int64(len(body)), n)
					_ = rc.Close()
				}
			})
		}
	}
}
