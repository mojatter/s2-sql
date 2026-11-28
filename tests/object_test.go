package tests

import (
	"context"
	"errors"
	"io"
	"math"
	"testing"
	"time"

	"github.com/mojatter/s2"
	"github.com/stretchr/testify/require"
)

func readAll(o s2.Object) (string, error) {
	rc, err := o.Open()
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()

	b, err := io.ReadAll(rc)
	return string(b), err
}

func TestChunkedBody(t *testing.T) {
	ctx := context.Background()
	body := make([]byte, 7*5+3)
	for i := range body {
		body[i] = byte(i)
	}
	eachDB(t, "", func(t *testing.T, s *testStorage) {
		s = withChunkSize(t, s, 7)
		require.NoError(t, s.Put(ctx, s2.NewObjectBytes("big", body)))
		o, err := s.Get(ctx, "big")
		require.NoError(t, err)
		require.Equal(t, quotedMD5(body), o.ETag())
		got, err := readAll(o)
		require.NoError(t, err)
		require.Equal(t, string(body), got)

		testCases := []struct {
			caseName       string
			offset, length uint64
			want           []byte
		}{
			{caseName: "inside one chunk", offset: 1, length: 3, want: body[1:4]},
			{caseName: "across chunks", offset: 5, length: 20, want: body[5:25]},
			{caseName: "chunk boundary", offset: 14, length: 7, want: body[14:21]},
			{caseName: "to the end", offset: 30, length: 100, want: body[30:]},
			{caseName: "past the end", offset: 100, length: 5, want: []byte{}},
			{caseName: "zero length", offset: 3, length: 0, want: []byte{}},
			{caseName: "offset past MaxInt64", offset: 1 << 63, length: 10, want: []byte{}},
			{caseName: "max offset and length", offset: math.MaxUint64, length: math.MaxUint64, want: []byte{}},
		}
		for _, tc := range testCases {
			t.Run(tc.caseName, func(t *testing.T) {
				rc, err := o.OpenRange(tc.offset, tc.length)
				require.NoError(t, err)
				defer func() { _ = rc.Close() }()

				b, err := io.ReadAll(rc)
				require.NoError(t, err)
				require.Equal(t, tc.want, b)
			})
		}

		// Copy duplicates every chunk; Move keeps them.
		require.NoError(t, s.Copy(ctx, "big", "copy"))
		require.NoError(t, s.Move(ctx, "copy", "moved"))
		m, err := s.Get(ctx, "moved")
		require.NoError(t, err)
		got, err = readAll(m)
		require.NoError(t, err)
		require.Equal(t, string(body), got)
	})
}

// errOther stands for an error that wraps neither s2.ErrModified nor s2.ErrNotExist.
var errOther = errors.New("another error")

func TestReplacedWhileReading(t *testing.T) {
	ctx := context.Background()
	body := []byte("0123456789abcdefghij")
	testCases := []struct {
		caseName string
		change   func(s *testStorage) error
		// wantPinned is what Object.Open's reader reports; wantUnpinned is Storage.Open's, which never wraps s2.ErrModified.
		// Nil means the read finishes with the rest of the body it started; errOther, an error that is neither sentinel.
		wantPinned, wantUnpinned error
	}{
		{
			caseName:     "replaced",
			change:       func(s *testStorage) error { return s.Put(ctx, s2.NewObjectBytes("k", []byte("new"))) },
			wantPinned:   s2.ErrModified,
			wantUnpinned: errOther,
		},
		{
			caseName:     "deleted",
			change:       func(s *testStorage) error { return s.Delete(ctx, "k") },
			wantPinned:   s2.ErrNotExist,
			wantUnpinned: s2.ErrNotExist,
		},
		{
			caseName: "deleted and written again",
			change: func(s *testStorage) error {
				if err := s.Delete(ctx, "k"); err != nil {
					return err
				}
				return s.Put(ctx, s2.NewObjectBytes("k", body))
			},
			wantPinned:   s2.ErrModified,
			wantUnpinned: errOther,
		},
		// Move keeps the body, as a rename keeps an open file on fs.
		{caseName: "moved", change: func(s *testStorage) error { return s.Move(ctx, "k", "moved") }},
		{
			caseName: "moved and written again",
			change: func(s *testStorage) error {
				if err := s.Move(ctx, "k", "moved"); err != nil {
					return err
				}
				return s.Put(ctx, s2.NewObjectBytes("k", []byte("new")))
			},
		},
	}
	eachDB(t, "", func(t *testing.T, s *testStorage) {
		s = withChunkSize(t, s, 4)
		for _, tc := range testCases {
			t.Run(tc.caseName, func(t *testing.T) {
				require.NoError(t, s.Put(ctx, s2.NewObjectBytes("k", body)))
				o, err := s.Get(ctx, "k")
				require.NoError(t, err)
				pinned, err := o.Open()
				require.NoError(t, err)
				defer func() { _ = pinned.Close() }()

				unpinned, err := s.Open(ctx, "k")
				require.NoError(t, err)
				defer func() { _ = unpinned.Close() }()

				buf := make([]byte, 4)
				for _, rc := range []io.Reader{pinned, unpinned} {
					_, err := io.ReadFull(rc, buf)
					require.NoError(t, err)
				}
				require.NoError(t, tc.change(s))

				for _, r := range []struct {
					rc   io.Reader
					want error
				}{{pinned, tc.wantPinned}, {unpinned, tc.wantUnpinned}} {
					rest, err := io.ReadAll(r.rc)
					if r.want == nil {
						require.NoError(t, err)
						require.Equal(t, body[4:], rest)
						continue
					}
					if r.want == errOther {
						require.Error(t, err)
						require.NotErrorIs(t, err, s2.ErrModified)
						require.NotErrorIs(t, err, s2.ErrNotExist)
						continue
					}
					require.ErrorIs(t, err, r.want)
				}
				_, err = io.ReadAll(unpinned)
				require.NotErrorIs(t, err, s2.ErrModified)
			})
		}
	})
}

func TestObjectAttributes(t *testing.T) {
	ctx := context.Background()
	eachDB(t, "pfx", func(t *testing.T, s *testStorage) {
		before := time.Now().Truncate(time.Microsecond)
		require.NoError(t, s.Put(ctx, s2.NewObjectBytes("d/k", []byte("abc"),
			s2.WithContentType("text/plain"), s2.WithMetadata(s2.Metadata{"a": "1"}))))
		after := time.Now()
		require.NoError(t, s.Put(ctx, s2.NewObjectBytes("d/bare", nil, s2.WithMetadata(nil))))

		got, err := s.Get(ctx, "d/k")
		require.NoError(t, err)
		res, err := s.List(ctx, s2.ListOptions{Prefix: "d/k", Recursive: true})
		require.NoError(t, err)
		require.Len(t, res.Objects, 1)
		for _, o := range []s2.Object{got, res.Objects[0]} {
			require.Equal(t, "d/k", o.Name())
			require.Equal(t, uint64(3), o.Length())
			require.Equal(t, quotedMD5([]byte("abc")), o.ETag())
			require.Equal(t, "text/plain", o.ContentType())
			require.Equal(t, s2.Metadata{"a": "1"}, o.Metadata())
			require.Equal(t, time.UTC, o.LastModified().Location())
			require.False(t, o.LastModified().Before(before) || o.LastModified().After(after), "LastModified %v outside [%v, %v]", o.LastModified(), before, after)
		}

		// No Content-Type and nil metadata read back as "" and a writable empty map.
		bare, err := s.Get(ctx, "d/bare")
		require.NoError(t, err)
		require.Empty(t, bare.ContentType())
		require.NotNil(t, bare.Metadata())
		bare.Metadata().Set("k", "v")
		b, err := readAll(bare)
		require.NoError(t, err)
		require.Empty(t, b)

		// A Content-Type that is not UTF-8 is kept byte for byte; metadata goes through JSON.
		const ct = "text/plain; charset=\xe9"
		require.NoError(t, s.Put(ctx, s2.NewObjectBytes("d/latin1", nil, s2.WithContentType(ct), s2.WithMetadata(s2.Metadata{"a": "\xe9"}))))
		latin1, err := s.Get(ctx, "d/latin1")
		require.NoError(t, err)
		res, err = s.List(ctx, s2.ListOptions{Prefix: "d/latin1", Recursive: true})
		require.NoError(t, err)
		require.Len(t, res.Objects, 1)
		for _, o := range []s2.Object{latin1, res.Objects[0]} {
			require.Equal(t, ct, o.ContentType())
			require.Equal(t, s2.Metadata{"a": "\ufffd"}, o.Metadata())
		}

		// Metadata that cannot be decoded fails Get without an Object.
		_, err = s.db.Exec("UPDATE s2_objects SET metadata = 'x'")
		require.NoError(t, err)
		broken, err := s.Get(ctx, "d/k")
		require.Error(t, err)
		require.True(t, broken == nil, "Get returned a non-nil Object: %#v", broken)
	})
}

func TestOpenEmptyRange(t *testing.T) {
	ctx := context.Background()
	eachDB(t, "", func(t *testing.T, s *testStorage) {
		require.NoError(t, s.Put(ctx, s2.NewObjectBytes("k", []byte("abc"))))
		o, err := s.Get(ctx, "k")
		require.NoError(t, err)
		require.NoError(t, s.Delete(ctx, "k"))
		// The key is checked even when no byte would be read.
		_, err = o.OpenRange(1, 0)
		require.ErrorIs(t, err, s2.ErrNotExist)
	})
}
