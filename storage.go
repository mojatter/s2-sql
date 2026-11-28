package s2sql

import (
	"context"
	"crypto/md5" //nolint:gosec // S3-compatible ETag, not a security use
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/mojatter/s2"
)

// MaxKeyLength caps a stored key, Config.Root included, in bytes, as S3 caps its keys.
const MaxKeyLength = 1024

// defaultListLimit is the page size of a List with no Limit.
const defaultListLimit = 1000

// minListBatch is the batch of a non-recursive List after a common prefix.
const minListBatch = 16

// deleteBatch caps the body IDs one chunk DELETE names.
const deleteBatch = 500

// objectColumns are the s2_objects columns scanRow reads, in its order.
const objectColumns = "name, body_id, length, etag, content_type, last_modified, metadata"

type storage struct {
	db        *sql.DB
	d         *dialect
	prefix    string
	chunkSize int
	uri       string
}

var (
	_ s2.Storage  = (*storage)(nil)
	_ s2.Uploader = (*storage)(nil)
	_ s2.Mover    = (*storage)(nil)
	_ s2.Opener   = (*storage)(nil)
	_ s2.Counter  = (*storage)(nil)
)

func (s *storage) Type() s2.Type {
	return Type
}

// URI is "sqlite:///<file>/<prefix>/" or "postgres://<host>:<port>/<db>/<prefix>/"; empty when the DSN does not name the database or sets a search_path.
func (s *storage) URI() string {
	return s.uri
}

// Sub shares the parent's database handle.
func (s *storage) Sub(_ context.Context, prefix string) (s2.Storage, error) {
	if err := s2.ValidatePrefix(prefix); err != nil {
		return nil, err
	}
	sub := *s
	sub.prefix = path.Join(s.prefix, prefix)
	sub.uri = s2.JoinURI(s.uri, prefix)
	return &sub, nil
}

// Close closes the database handle, which every Sub shares.
func (s *storage) Close() error {
	return s.db.Close()
}

// base is what every key of s begins with: "<prefix>/", or "" for the whole table.
func (s *storage) base() string {
	if s.prefix == "" {
		return ""
	}
	return s.prefix + "/"
}

// key validates name and returns its stored key.
func (s *storage) key(name string) (string, error) {
	if err := s2.ValidateName(name); err != nil {
		return "", err
	}
	k := s2.Key(s.prefix, name)
	if len(k) > MaxKeyLength {
		return "", fmt.Errorf("%w: key longer than %d bytes: %s", s2.ErrInvalidName, MaxKeyLength, name)
	}
	return k, nil
}

// rel is the name of a stored key.
func (s *storage) rel(key string) string {
	return key[len(s.base()):]
}

// upper is the least key sorting after every key beginning with prefix; prefix is non-empty UTF-8, whose last byte is never 0xFF.
func upper(prefix string) string {
	b := []byte(prefix)
	b[len(b)-1]++
	return string(b)
}

// rangeCond is the WHERE clause selecting the keys beginning with prefix, and its arguments.
func rangeCond(prefix string) (string, []any) {
	if prefix == "" {
		return "1 = 1", nil
	}
	return "name >= ? AND name < ?", []any{[]byte(prefix), []byte(upper(prefix))}
}

// row is an s2_objects row.
type row struct {
	key          string
	bodyID       []byte
	length       int64
	etag         string
	contentType  string
	lastModified int64
	metadata     string
}

type scanner interface {
	Scan(dest ...any) error
}

func scanRow(sc scanner) (row, error) {
	var r row
	var name []byte
	err := sc.Scan(&name, &r.bodyID, &r.length, &r.etag, &r.contentType, &r.lastModified, &r.metadata)
	r.key = string(name)
	return r, err
}

// object builds the Object for r.
func (s *storage) object(r row) (*object, error) {
	md := make(s2.Metadata)
	if err := json.Unmarshal([]byte(r.metadata), &md); err != nil {
		return nil, fmt.Errorf("s2sql: metadata of %q: %w", r.key, err)
	}
	return &object{
		s:            s,
		name:         s.rel(r.key),
		key:          r.key,
		bodyID:       r.bodyID,
		length:       s2.MustUint64(r.length),
		etag:         `"` + r.etag + `"`,
		contentType:  r.contentType,
		lastModified: time.UnixMicro(r.lastModified).UTC(),
		metadata:     md,
	}, nil
}

func (s *storage) List(ctx context.Context, opts s2.ListOptions) (s2.ListResult, error) {
	if err := s2.ValidatePrefix(opts.Prefix); err != nil {
		return s2.ListResult{}, err
	}
	if err := s2.ValidatePrefix(opts.StartAfter); err != nil {
		return s2.ListResult{}, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	// Each batch asks for limit+1 rows, which must not overflow.
	limit = min(limit, math.MaxInt-1)
	base := s.base()
	p := opts.Prefix
	if !opts.Recursive && p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	full := base + p

	// The scan resumes past lower, or at it when inclusive.
	var lower string
	inclusive := false
	cursor := opts.After
	if cursor == "" {
		cursor = opts.StartAfter
	}
	if cursor != "" {
		lower = base + cursor
		// A cursor at or inside a common prefix skips the whole of it.
		if cp, ok := commonPrefix(full, lower, opts.Recursive); ok {
			lower, inclusive = skipPrefix(cp), true
		}
	}

	out := s2.ListResult{Objects: make([]s2.Object, 0), CommonPrefixes: make([]string, 0)}
	var entries []string // the keys or common prefixes taken, in order
	// A batch ends at its first common prefix, so after one it shrinks, and it grows back while rows are objects.
	batch := limit + 1
	for len(entries) <= limit {
		r, seek, done, err := s.listBatch(ctx, full, lower, inclusive, min(batch, limit+1-len(entries)), opts.Recursive, func(r row) error {
			o, err := s.object(r)
			if err != nil {
				return err
			}
			if len(entries) < limit {
				out.Objects = append(out.Objects, o)
			}
			entries = append(entries, r.key)
			return nil
		})
		if err != nil {
			return s2.ListResult{}, err
		}
		if seek != "" {
			// r folded into a common prefix: take it and skip past it.
			if len(entries) < limit {
				out.CommonPrefixes = append(out.CommonPrefixes, s.rel(seek))
			}
			entries = append(entries, seek)
			lower, inclusive = skipPrefix(seek), true
			batch = min(batch, minListBatch)
			continue
		}
		if done {
			break
		}
		lower, inclusive = r, false
		batch = min(batch*2, limit+1)
	}
	if len(entries) > limit {
		out.NextAfter = s.rel(entries[limit-1])
	}
	return out, nil
}

// commonPrefix returns the common prefix of a non-recursive listing of full that key is or falls under.
func commonPrefix(full, key string, recursive bool) (string, bool) {
	if recursive || !strings.HasPrefix(key, full) {
		return "", false
	}
	i := strings.IndexByte(key[len(full):], '/')
	if i < 0 {
		return "", false
	}
	return key[:len(full)+i+1], true
}

// skipPrefix is the least key past every key under the common prefix cp: its trailing "/" becomes "0".
func skipPrefix(cp string) string {
	return cp[:len(cp)-1] + "0"
}

// listBatch reads up to n rows of full past lower, calling take for each object.
// It stops at the first row that folds into a common prefix and returns that prefix as seek;
// otherwise last is the last key read and done reports that the range is exhausted.
func (s *storage) listBatch(ctx context.Context, full, lower string, inclusive bool, n int, recursive bool, take func(row) error) (last, seek string, done bool, err error) {
	cond, args := rangeCond(full)
	if lower != "" {
		op := ">"
		if inclusive {
			op = ">="
		}
		cond += " AND name " + op + " ?"
		args = append(args, []byte(lower))
	}
	args = append(args, n)
	rows, err := s.db.QueryContext(ctx, s.d.q("SELECT "+objectColumns+" FROM s2_objects WHERE "+cond+" ORDER BY name LIMIT ?"), args...)
	if err != nil {
		return "", "", false, fmt.Errorf("s2sql: list: %w", err)
	}
	defer func() { _ = rows.Close() }()

	read := 0
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return "", "", false, fmt.Errorf("s2sql: list: %w", err)
		}
		read++
		last = r.key
		// The marker of the storage's own prefix would be named "".
		if r.key == s.base() {
			continue
		}
		if cp, ok := commonPrefix(full, r.key, recursive); ok {
			return "", cp, false, nil
		}
		if err := take(r); err != nil {
			return "", "", false, err
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", false, fmt.Errorf("s2sql: list: %w", err)
	}
	return last, "", read < n, nil
}

func (s *storage) Get(ctx context.Context, name string) (s2.Object, error) {
	key, err := s.key(name)
	if err != nil {
		return nil, err
	}
	r, err := scanRow(s.db.QueryRowContext(ctx, s.d.q("SELECT "+objectColumns+" FROM s2_objects WHERE name = ?"), []byte(key)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", s2.ErrNotExist, name)
	}
	if err != nil {
		return nil, fmt.Errorf("s2sql: get %q: %w", name, err)
	}
	o, err := s.object(r)
	if err != nil {
		return nil, err
	}
	return o, nil
}

// Open reads name's body as it is when the read starts.
func (s *storage) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	key, err := s.key(name)
	if err != nil {
		return nil, err
	}
	return s.openBody(ctx, name, key, nil, 0, -1)
}

func (s *storage) Exists(ctx context.Context, name string) (bool, error) {
	if name == "" {
		return true, nil
	}
	key, err := s.key(name)
	if err != nil {
		return false, err
	}
	found, err := s.any(ctx, "name = ?", []byte(key))
	if err != nil || found || strings.HasSuffix(name, "/") {
		return found, err
	}
	cond, args := rangeCond(key + "/")
	return s.any(ctx, cond, args...)
}

// any reports whether a row matches cond.
func (s *storage) any(ctx context.Context, cond string, args ...any) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, s.d.q("SELECT 1 FROM s2_objects WHERE "+cond+" LIMIT 1"), args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("s2sql: exists: %w", err)
	}
	return true, nil
}

func (s *storage) Put(ctx context.Context, obj s2.Object) error {
	_, err := s.Upload(ctx, obj, s2.UploadOptions{})
	return err
}

// Upload writes the body and swaps the row in one transaction, judging opts inside it.
func (s *storage) Upload(ctx context.Context, obj s2.Object, opts s2.UploadOptions) (s2.UploadResult, error) {
	key, err := s.key(obj.Name())
	if err != nil {
		return s2.UploadResult{}, err
	}
	if err := opts.Validate(); err != nil {
		return s2.UploadResult{}, err
	}
	md, err := json.Marshal(nonNil(obj.Metadata()))
	if err != nil {
		return s2.UploadResult{}, fmt.Errorf("s2sql: metadata of %q: %w", obj.Name(), err)
	}
	// A condition that already fails is refused before the body is read.
	if opts.Conditional() {
		etag, found, err := s.currentETag(ctx, key)
		if err != nil {
			return s2.UploadResult{}, fmt.Errorf("s2sql: put %q: %w", obj.Name(), err)
		}
		if err := opts.Check(obj.Name(), etag, found); err != nil {
			return s2.UploadResult{}, err
		}
	}
	rc, err := obj.Open()
	if err != nil {
		return s2.UploadResult{}, err
	}
	defer func() { _ = rc.Close() }()

	tx, err := s.db.BeginTx(ctx, s.d.txOptions)
	if err != nil {
		return s2.UploadResult{}, fmt.Errorf("s2sql: put %q: %w", obj.Name(), err)
	}
	defer func() { _ = tx.Rollback() }()

	// Chunks go first, so SQLite's write lock is held before anything is read.
	bodyID, err := uuid.NewV7()
	if err != nil {
		return s2.UploadResult{}, fmt.Errorf("s2sql: put %q: %w", obj.Name(), err)
	}
	length, sum, err := s.writeChunks(ctx, tx, bodyID[:], rc)
	if err != nil {
		return s2.UploadResult{}, fmt.Errorf("s2sql: put %q: %w", obj.Name(), err)
	}
	r := row{
		key:          key,
		bodyID:       bodyID[:],
		length:       length,
		etag:         sum,
		contentType:  obj.ContentType(),
		lastModified: time.Now().UnixMicro(),
		metadata:     string(md),
	}
	if err := s.swapRow(ctx, tx, obj.Name(), r, opts); err != nil {
		return s2.UploadResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return s2.UploadResult{}, fmt.Errorf("s2sql: put %q: %w", obj.Name(), err)
	}
	return s2.UploadResult{ETag: `"` + sum + `"`}, nil
}

// nonNil returns md, or an empty map for nil, which would encode as null.
func nonNil(md s2.Metadata) s2.Metadata {
	if md == nil {
		return s2.Metadata{}
	}
	return md
}

// currentETag returns the quoted ETag stored at key.
func (s *storage) currentETag(ctx context.Context, key string) (string, bool, error) {
	var etag string
	err := s.db.QueryRowContext(ctx, s.d.q("SELECT etag FROM s2_objects WHERE name = ?"), []byte(key)).Scan(&etag)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return `"` + etag + `"`, true, nil
}

// writeChunks stores r's bytes under bodyID and returns their length and hex MD5.
func (s *storage) writeChunks(ctx context.Context, tx *sql.Tx, bodyID []byte, r io.Reader) (int64, string, error) {
	h := md5.New() //nolint:gosec // S3-compatible ETag
	buf := make([]byte, s.chunkSize)
	stmt, err := tx.PrepareContext(ctx, s.d.q("INSERT INTO s2_chunks (body_id, seq, data) VALUES (?, ?, ?)"))
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = stmt.Close() }()

	var length int64
	for seq := 0; ; seq++ {
		n, err := readChunk(r, buf)
		if n > 0 {
			h.Write(buf[:n])
			length += int64(n)
			if _, err := stmt.ExecContext(ctx, bodyID, seq, buf[:n]); err != nil {
				return 0, "", err
			}
		}
		if errors.Is(err, io.EOF) {
			return length, hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return 0, "", err
		}
	}
}

// readChunk fills buf from r; unlike io.ReadFull it returns r's own io.ErrUnexpectedEOF, so a cut-off body fails.
func readChunk(r io.Reader, buf []byte) (n int, err error) {
	for n < len(buf) && err == nil {
		var m int
		m, err = r.Read(buf[n:])
		n += m
	}
	return n, err
}

// swapRow points key at r's body, judging opts against the row it replaces, and deletes the replaced body.
func (s *storage) swapRow(ctx context.Context, tx *sql.Tx, name string, r row, opts s2.UploadOptions) error {
	// An insert that loses to a concurrent one finds the row on the next pass.
	for range 3 {
		var old []byte
		var etag string
		err := tx.QueryRowContext(ctx, s.d.q("SELECT body_id, etag FROM s2_objects WHERE name = ?"+s.d.forUpdate), []byte(r.key)).Scan(&old, &etag)
		found := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("s2sql: put %q: %w", name, err)
		}
		if err := opts.Check(name, `"`+etag+`"`, found); err != nil {
			return err
		}
		if found {
			_, err := tx.ExecContext(ctx, s.d.q(`UPDATE s2_objects SET body_id = ?, length = ?, etag = ?, content_type = ?, last_modified = ?, metadata = ? WHERE name = ?`),
				r.bodyID, r.length, r.etag, []byte(r.contentType), r.lastModified, r.metadata, []byte(r.key))
			if err != nil {
				return fmt.Errorf("s2sql: put %q: %w", name, err)
			}
			return s.deleteChunks(ctx, tx, [][]byte{old})
		}
		res, err := tx.ExecContext(ctx, s.d.q(`INSERT INTO s2_objects (`+objectColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (name) DO NOTHING`),
			[]byte(r.key), r.bodyID, r.length, r.etag, []byte(r.contentType), r.lastModified, r.metadata)
		if err != nil {
			return fmt.Errorf("s2sql: put %q: %w", name, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 1 {
			return err
		}
	}
	return fmt.Errorf("s2sql: put %q: the key kept changing", name)
}

// deleteChunks deletes the chunks of the given bodies.
func (s *storage) deleteChunks(ctx context.Context, tx *sql.Tx, ids [][]byte) error {
	for len(ids) > 0 {
		batch := ids[:min(len(ids), deleteBatch)]
		ids = ids[len(batch):]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		in := strings.TrimSuffix(strings.Repeat("?, ", len(batch)), ", ")
		if _, err := tx.ExecContext(ctx, s.d.q("DELETE FROM s2_chunks WHERE body_id IN ("+in+")"), args...); err != nil {
			return fmt.Errorf("s2sql: delete chunks: %w", err)
		}
	}
	return nil
}

// deleteRows deletes the rows matching cond and their chunks, returning how many rows went.
func (s *storage) deleteRows(ctx context.Context, tx *sql.Tx, cond string, args ...any) (int, error) {
	rows, err := tx.QueryContext(ctx, s.d.q("DELETE FROM s2_objects WHERE "+cond+" RETURNING body_id"), args...)
	if err != nil {
		return 0, fmt.Errorf("s2sql: delete: %w", err)
	}
	var ids [][]byte
	for rows.Next() {
		var id []byte
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("s2sql: delete: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("s2sql: delete: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("s2sql: delete: %w", err)
	}
	return len(ids), s.deleteChunks(ctx, tx, ids)
}

// inTx runs fn in a transaction and commits it when fn succeeds.
func (s *storage) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, s.d.txOptions)
	if err != nil {
		return fmt.Errorf("s2sql: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("s2sql: commit: %w", err)
	}
	return nil
}

func (s *storage) PutMetadata(ctx context.Context, name string, metadata s2.Metadata) error {
	key, err := s.key(name)
	if err != nil {
		return err
	}
	md, err := json.Marshal(nonNil(metadata))
	if err != nil {
		return fmt.Errorf("s2sql: metadata of %q: %w", name, err)
	}
	res, err := s.db.ExecContext(ctx, s.d.q("UPDATE s2_objects SET metadata = ? WHERE name = ?"), string(md), []byte(key))
	if err != nil {
		return fmt.Errorf("s2sql: put metadata %q: %w", name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("s2sql: put metadata %q: %w", name, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", s2.ErrNotExist, name)
	}
	return nil
}

// Copy copies src's chunks to a new body inside the database, so no body passes through the process.
func (s *storage) Copy(ctx context.Context, src, dst string) error {
	srcKey, err := s.key(src)
	if err != nil {
		return err
	}
	dstKey, err := s.key(dst)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		r, err := scanRow(tx.QueryRowContext(ctx, s.d.q("SELECT "+objectColumns+" FROM s2_objects WHERE name = ?"+s.d.forShare), []byte(srcKey)))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", s2.ErrNotExist, src)
		}
		if err != nil {
			return fmt.Errorf("s2sql: copy %q: %w", src, err)
		}
		bodyID, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("s2sql: copy %q: %w", src, err)
		}
		if _, err := tx.ExecContext(ctx, s.d.q("INSERT INTO s2_chunks (body_id, seq, data) SELECT ?, seq, data FROM s2_chunks WHERE body_id = ?"), bodyID[:], r.bodyID); err != nil {
			return fmt.Errorf("s2sql: copy %q: %w", src, err)
		}
		r.key, r.bodyID, r.lastModified = dstKey, bodyID[:], time.Now().UnixMicro()
		return s.swapRow(ctx, tx, dst, r, s2.UploadOptions{})
	})
}

// Move renames the row, keeping its body, ETag and metadata, and drops what dst held.
func (s *storage) Move(ctx context.Context, src, dst string) error {
	srcKey, err := s.key(src)
	if err != nil {
		return err
	}
	dstKey, err := s.key(dst)
	if err != nil {
		return err
	}
	if src == dst {
		found, err := s.any(ctx, "name = ?", []byte(srcKey))
		if err == nil && !found {
			err = fmt.Errorf("%w: %s", s2.ErrNotExist, src)
		}
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := s.deleteRows(ctx, tx, "name = ?", []byte(dstKey)); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, s.d.q("UPDATE s2_objects SET name = ? WHERE name = ?"), []byte(dstKey), []byte(srcKey))
		if err != nil {
			return fmt.Errorf("s2sql: move %q: %w", src, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("s2sql: move %q: %w", src, err)
		}
		if n == 0 {
			return fmt.Errorf("%w: %s", s2.ErrNotExist, src)
		}
		return nil
	})
}

func (s *storage) Delete(ctx context.Context, name string) error {
	key, err := s.key(name)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := s.deleteRows(ctx, tx, "name = ?", []byte(key))
		return err
	})
}

func (s *storage) DeleteRecursive(ctx context.Context, prefix string) error {
	if err := s2.ValidatePrefix(prefix); err != nil {
		return err
	}
	cond, args := rangeCond(s.base() + prefix)
	return s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := s.deleteRows(ctx, tx, cond, args...)
		return err
	})
}

// Count answers with one COUNT over the prefix's range, stopping one past UpTo.
func (s *storage) Count(ctx context.Context, opts s2.CountOptions) (s2.CountResult, error) {
	if err := s2.ValidatePrefix(opts.Prefix); err != nil {
		return s2.CountResult{}, err
	}
	full := s.base() + opts.Prefix
	cond, args := rangeCond(full)
	if base := s.base(); base != "" {
		// The marker of the storage's own prefix is not listed.
		cond += " AND name <> ?"
		args = append(args, []byte(base))
	}
	stmt := "SELECT COUNT(*) FROM s2_objects WHERE " + cond
	if opts.UpTo > 0 {
		// One past UpTo tells s2.Count there are more; the alias is required before PostgreSQL 16.
		stmt = "SELECT COUNT(*) FROM (SELECT 1 FROM s2_objects WHERE " + cond + " LIMIT ?) AS t"
		args = append(args, min(opts.UpTo, math.MaxInt64-1)+1)
	}
	var n int64
	if err := s.db.QueryRowContext(ctx, s.d.q(stmt), args...).Scan(&n); err != nil {
		return s2.CountResult{}, fmt.Errorf("s2sql: count: %w", err)
	}
	return s2.CountResult{Objects: n}, nil
}

func (s *storage) SignedURL(_ context.Context, opts s2.SignedURLOptions) (string, error) {
	if _, err := s.key(opts.Name); err != nil {
		return "", err
	}
	return "", fmt.Errorf("s2sql: signed URL: %w", errors.ErrUnsupported)
}
