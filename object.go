package s2sql

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/mojatter/s2"
)

// object is a row as Get or List read it; it remembers the body it pointed at.
type object struct {
	s            *storage
	name, key    string
	bodyID       []byte
	length       uint64
	etag         string
	contentType  string
	lastModified time.Time
	metadata     s2.Metadata
}

var _ s2.Object = (*object)(nil)

func (o *object) Name() string            { return o.name }
func (o *object) Length() uint64          { return o.length }
func (o *object) LastModified() time.Time { return o.lastModified }
func (o *object) Metadata() s2.Metadata   { return o.metadata }
func (o *object) ContentType() string     { return o.contentType }
func (o *object) ETag() string            { return o.etag }

// Open fails with s2.ErrModified if the key now has another body, and with s2.ErrNotExist if the key is gone.
// A read under way fails the same way, but only once its body is deleted, so it survives a Move.
func (o *object) Open() (io.ReadCloser, error) {
	return o.s.openBody(context.Background(), o.name, o.key, o.bodyID, 0, -1)
}

// OpenRange is Open from offset for length bytes, clamped to the body.
func (o *object) OpenRange(offset, length uint64) (io.ReadCloser, error) {
	return o.s.openBody(context.Background(), o.name, o.key, o.bodyID, s2.MustInt64(min(offset, o.length)), s2.MustInt64(min(length, o.length)))
}

// errReplaced is what an unpinned read reports when the body is replaced part-way; Opener never answers s2.ErrModified.
var errReplaced = errors.New("s2sql: body replaced during the read")

// openBody reads length bytes (-1 for all) of key's body from offset, one chunk per query.
// With pin, the key must still point at that body, or the read fails with s2.ErrModified.
func (s *storage) openBody(ctx context.Context, name, key string, pin []byte, offset, length int64) (io.ReadCloser, error) {
	seq := offset / int64(s.chunkSize)
	var bodyID, data []byte
	var total int64
	err := s.db.QueryRowContext(ctx, s.d.q(`SELECT o.body_id, o.length, c.data FROM s2_objects o
LEFT JOIN s2_chunks c ON c.body_id = o.body_id AND c.seq = ? WHERE o.name = ?`), seq, []byte(key)).Scan(&bodyID, &total, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", s2.ErrNotExist, name)
	}
	if err != nil {
		return nil, fmt.Errorf("s2sql: open %q: %w", name, err)
	}
	if pin != nil && !bytes.Equal(bodyID, pin) {
		return nil, fmt.Errorf("%w: %s", s2.ErrModified, name)
	}
	end := total
	if length >= 0 {
		end = min(total, offset+length)
	}
	r := &chunkReader{ctx: ctx, s: s, name: name, key: key, bodyID: bodyID, pinned: pin != nil, seq: seq, remaining: max(0, end-offset)}
	if r.remaining > 0 {
		skip := offset - seq*int64(s.chunkSize)
		if data == nil || int64(len(data)) <= skip {
			return nil, r.replaced()
		}
		r.buf = data[skip:]
	}
	return r, nil
}

// chunkReader reads a body chunk by chunk.
type chunkReader struct {
	ctx       context.Context
	s         *storage
	name, key string
	bodyID    []byte
	pinned    bool
	seq       int64
	buf       []byte
	remaining int64
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if len(r.buf) == 0 {
		// seq moves only once the chunk is read, so a Read after a failed one asks for it again.
		err := r.s.db.QueryRowContext(r.ctx, r.s.d.q("SELECT data FROM s2_chunks WHERE body_id = ? AND seq = ?"), r.bodyID, r.seq+1).Scan(&r.buf)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && len(r.buf) == 0) {
			return 0, r.replaced()
		}
		if err != nil {
			return 0, fmt.Errorf("s2sql: read %q: %w", r.name, err)
		}
		r.seq++
	}
	n := copy(p, r.buf[:min(int64(len(r.buf)), r.remaining)])
	r.buf = r.buf[n:]
	r.remaining -= int64(n)
	return n, nil
}

// replaced is the error for a body whose chunks are gone: s2.ErrNotExist when the key went with them.
func (r *chunkReader) replaced() error {
	found, err := r.s.any(r.ctx, "name = ?", []byte(r.key))
	switch {
	case err != nil:
		return fmt.Errorf("s2sql: read %q: %w", r.name, err)
	case !found:
		return fmt.Errorf("%w: %s", s2.ErrNotExist, r.name)
	case r.pinned:
		return fmt.Errorf("%w: %s", s2.ErrModified, r.name)
	}
	return fmt.Errorf("%w: %s", errReplaced, r.name)
}

func (r *chunkReader) Close() error {
	r.buf, r.remaining = nil, 0
	return nil
}
