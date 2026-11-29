# s2-sql

A SQL backend for [s2](https://github.com/mojatter/s2). It stores objects, their attributes and their bodies in a SQL database through `database/sql`, and implements the `s2.Storage` contract with conditional uploads, `ErrModified` on a replaced body, and `List` and `Count` answered from the primary key. It lives outside the s2 repository and is not one of the bundled backends. The design is recorded in [mojatter/s2#586](https://github.com/mojatter/s2/issues/586).

SQLite and PostgreSQL are supported. The s2 conformance suite runs against both in CI.

## Quick start

```sh
go install github.com/mojatter/s2-sql/cmd/s2-sql@latest

s2-sql server   # s2-server on the SQLite file ./s2.db
```

The S3 API listens on `:9000` and the web console on `:9001`, as with s2-server.

## Usage

### s2-sql server

s2-server picks its backends at build time, so this repository ships its own build of it with the `sql` backend and the SQLite and PostgreSQL drivers added. `s2-sql server` takes s2-server's flags, config file and `S2_SERVER_*` variables, with these defaults:

- The type is `sql`, unless `S2_SERVER_TYPE` or the config file's `type` says otherwise.
- The root is empty, so the storage is the whole table, and each top-level folder in it is a bucket.
- `extra` is `{"driver":"sqlite","dsn":"s2.db"}`, unless `S2_SERVER_EXTRA` or the config file's `extra` sets one.

```sh
S2_SERVER_EXTRA='{"driver":"pgx","dsn":"postgres://s2:secret@db.example/s2"}' \
s2-sql server
```

s2-server's default upload limit for a type other than `memfs` is 5 GiB, and it applies here to each PutObject and each multipart part, not to a multipart object as a whole. Bodies are held in the database: parts stay there until CompleteMultipartUpload or AbortMultipartUpload removes them, so a completing upload holds its body twice. Set `S2_SERVER_MAX_UPLOAD_SIZE` to what the database should take.

### As a library

Importing the package registers the `sql` type. The library imports no driver: import the one you already use.

```go
import (
	"encoding/json"

	"github.com/mojatter/s2"
	_ "github.com/mojatter/s2-sql"
	_ "modernc.org/sqlite"
)

strg, err := s2.NewStorage(ctx, s2.Config{
	Type:  "sql",
	Root:  "optional/prefix",
	Extra: json.RawMessage(`{"driver": "sqlite", "dsn": "/var/lib/s2/s2.db"}`),
})
```

`Root` is a prefix on every stored name, joined as a directory, so Root `a` never selects `ab/x`. Empty is the whole table. Several storages can share one database by using distinct prefixes. The storage has a `Close() error` method that closes the database handle, which its `Sub`s share.

### Settings

These go under `extra`. Unknown keys are rejected, so a misspelt one does not get silently ignored.

| Key | Meaning |
| --- | --- |
| `driver` | The `database/sql` driver name, which also selects the dialect: `sqlite` ([modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite)) for SQLite and `pgx` ([pgx](https://pkg.go.dev/github.com/jackc/pgx/v5/stdlib)) for PostgreSQL. |
| `dsn` | The data source name passed to `sql.Open`. It never appears in `URI()`. |
| `schema_check_only` | `true` only checks the schema version and never creates or changes tables, for a role without DDL rights. |

For the `sqlite` driver, the DSN gets `_pragma=busy_timeout(10000)`, `_pragma=journal_mode(WAL)` and `_txlock=immediate` unless it sets each of them itself. Without them, concurrent writers fail with "database is locked". Keep WAL for a database that is written. In another journal mode, a `Put` whose body is read from the same database fails with "database is locked" once the body outgrows the page cache, and CompleteMultipartUpload and `s2.CopyStorage` between two prefixes are such a `Put`. A read-only database (`mode=ro`) needs `schema_check_only`, since creating the tables is a write. One that is not in WAL already must also name its own journal mode, such as `_pragma=journal_mode(DELETE)`, since the switch to WAL is a write too. Use a file: `:memory:` gives each pooled connection a database of its own. `schema_check_only` does not stop the driver creating a missing file, which is then empty and refused with `ErrSchema`.

## Schema

`NewStorage` creates three tables when they are missing, in one transaction, unless `schema_check_only` is set. These are the statements for PostgreSQL; SQLite has `BLOB` for `BYTEA` and `INTEGER` for `BIGINT`. With `schema_check_only`, run them beforehand.

```sql
CREATE TABLE IF NOT EXISTS s2_schema (
  id         INTEGER NOT NULL PRIMARY KEY,
  version    INTEGER NOT NULL,
  chunk_size INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS s2_objects (
  name          BYTEA NOT NULL PRIMARY KEY,
  body_id       BYTEA NOT NULL UNIQUE,
  length        BIGINT NOT NULL,
  etag          TEXT NOT NULL,
  content_type  BYTEA NOT NULL,
  last_modified BIGINT NOT NULL,
  metadata      TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS s2_chunks (
  body_id BYTEA NOT NULL,
  seq     BIGINT NOT NULL,
  data    BYTEA NOT NULL,
  PRIMARY KEY (body_id, seq)
);
INSERT INTO s2_schema (id, version, chunk_size) VALUES (1, 1, 1048576) ON CONFLICT (id) DO NOTHING;
```

- `s2_schema`: one row holding the schema version and the chunk size. A version other than this build's is refused with `s2sql.ErrSchema`.
- `s2_objects`: one row per key. `name` is the key's bytes, Root included. `body_id` is a 16-byte UUIDv7, `length` is in bytes, `etag` is the hex MD5, `content_type` is the bytes as given, `last_modified` is UTC microseconds since the Unix epoch, and `metadata` is a JSON object.
- `s2_chunks`: the body in pieces of `chunk_size` bytes, with `seq` counting from 0.

Names are stored as bytes (`BLOB`, `BYTEA`), so listings come back in Go string order whatever the database's collation, `A.txt` and `a.txt` are two keys, and a NUL byte in a name is kept.

The chunk size is 1 MiB for a new database and is fixed for its life, since it is read from `s2_schema`.

## How objects map to the database

- **Writing.** `Put` streams the body into chunks under a new UUIDv7 `body_id` while computing the MD5, then points the row at it and deletes the previous body's chunks, all in one transaction. A body that fails part-way leaves nothing behind.
- **Conditional uploads** are judged inside that transaction against the row locked for update, so a failed condition is `ErrPreconditionFailed`, `IfMatch` on a missing key is `ErrNotExist`, and either way the key is left as it was.
- **Reading.** `Object.Open` and `OpenRange` read one chunk per query, starting at the chunk that holds the offset. An object from `Get` or `List` remembers its `body_id`, so what a read reports depends on what happened to the key since:

  | Since then, the key was | Opening the object | A read under way |
  | --- | --- | --- |
  | written again | `ErrModified` | `ErrModified` |
  | deleted | `ErrNotExist` | `ErrNotExist` |
  | moved | `ErrNotExist` | finishes with the body it started |

  `Storage.Open` remembers no body and reads whatever the key holds. Its read fails only once the body it started with is deleted: with an error that is not `ErrModified` when the key was written again, and with `ErrNotExist` when the key was deleted. A `Move` deletes no body, so a read under way finishes, from `Storage.Open` or from an object, even if the key is written again afterwards.
- **`Copy`** copies the chunks inside the database with `INSERT ... SELECT`, so no body passes through the process. **`Move`** renames the row and keeps its body, ETag and metadata.
- **Listing** is a range scan of the primary key. A non-recursive listing folds names into common prefixes in Go and seeks past each one, so a common prefix holding many keys costs one query.
- **Directory markers** (names ending in `/`) are rows like any other: `photos`, `photos/` and `photos/a.jpg` are three keys, as on S3. A marker may carry a body.

## Differences from other backends

- **Key length.** A stored key, Root included, is limited to 1024 bytes, as on S3. A longer name is refused with `s2.ErrInvalidName`.
- **Concurrent `Move` and `Copy` on PostgreSQL.** One racing another write to the same keys can fail with the database's own error, such as a deadlock (SQLSTATE 40P01) or a unique violation (23505). Nothing is left half-done; retry the call.
- **`URI()` on PostgreSQL** is `postgres://<host>:<port>/<dbname>/<Root>/`, taken from the DSN. It is empty when the DSN leaves the host, the port or the database name to the driver or the environment, or when it sets `search_path`, since the URI cannot show a schema. A schema chosen outside the DSN, such as by a role setting, a service file or `PGOPTIONS`, is not seen. Two storages in different schemas of one database then share a URI, and `s2.CopyStorage` between them is refused with `ErrOverlap`.
- **No `SignedURL`.** It returns an error wrapping `errors.ErrUnsupported`.
- **One write at a time on SQLite.** SQLite allows one writer, and a `Put` holds the write lock while it streams the body, so a large upload makes other writes wait, and `NewStorage` is one of them unless `schema_check_only` is set, since it creates the tables. Past the busy timeout, 10 s unless the DSN sets its own, they fail with "database is locked". PostgreSQL locks only the key being written.
- **One transaction per `Put` on PostgreSQL.** It stays open while the body streams in. A slow upload is ended by `transaction_timeout` (PostgreSQL 17 and later), or by `idle_in_transaction_session_timeout` when the wait for the next chunk exceeds it, and until the upload ends `VACUUM` cannot remove rows deleted after it began.
- **UTF-8 database on PostgreSQL.** Metadata is stored as JSON text, so a database in another encoding refuses metadata holding characters it cannot represent.
- **Content-Type.** An object stored without one reads back `""`.

## Testing

The tests that need a database live in the `tests` module, which imports the drivers, so the library's `go.mod` requires neither and a project depending on it does not download them. There, `go test ./...` runs the s2 conformance suite (`s2test`) against a temporary SQLite file, with Root empty, `pfx` and `p/q`. After each case it checks that every chunk belongs to a row and every row has all its body's chunks.

The same suite runs against PostgreSQL when `S2_SQL_TEST_POSTGRES_DSN` names a database whose `s2_*` tables it may empty.

```sh
make test              # SQLite, every module, no Docker
make test-integration  # SQLite and PostgreSQL 17, started and removed with docker compose
make test-cover        # coverage of the library from its own tests and the tests module, on SQLite
make lint              # golangci-lint, every module
```

CI runs `make test-integration` on every pull request.

## License

MIT
