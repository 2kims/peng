# peng SQLite engine: compatibility contract

Frozen in R-0 (coordinator-owned). Two programs implement this contract:
`pengoracle` (the Go engine) and `peng-migrate` (the Rust engine). Any
program that implements it can be driven by the same tests. Where this
document and an engine disagree, the contract wins; where the contract is
silent, the Go engine's behavior is the reference and a corpus vector pins it.

Decisions referenced as D-Rn are in `docs/rust-engine-plan-WIP.md`, section 3.

## 1. Command line

```
<engine> up            --dsn <dsn> (--dir <path> | --stdin) [--base-dir <p>] [--out-of-order error|warn] [--lock-timeout-ms N] [--progress]
                       [--require-dir] [--newer error|warn] [--checksum-changed error|warn] [--atomic] [--dev] [--require-order]
<engine> down          --dsn <dsn> (--dir <path> | --stdin) [--base-dir <p>] [--lock-timeout-ms N] [--require-order]
<engine> adopt         --dsn <dsn> (--dir <path> | --stdin) [--base-dir <p>] (--from-user-version | --through <version>) [--lock-timeout-ms N]
<engine> status        --dsn <dsn> (--dir <path> | --stdin) [--base-dir <p>] [--require-dir] [--require-order]
<engine> drift         --dsn <dsn> (--dir <path> | --stdin) [--base-dir <p>] [--exit-code] [--require-order]
<engine> validate      --label <label> --file <path>
<engine> normalize-dsn --dsn <dsn> [--base-dir <p>]
<engine> version
<engine> vectors --stdio
```

- Flags may appear in any order after the command; each flag takes exactly
  one value, given as the next argument or after `=` (`--dsn=x`), except
  switch flags.
- Switch flags take no value: present means on, absent off, and the next
  argument is never taken as their value. `--<switch>=<anything>` is a
  usage error, and so is a switch given twice. In the synopsis above a
  switch is a flag shown without a value (`--stdin`, `--progress`,
  `--from-user-version`, `--require-dir`, `--atomic`, `--exit-code`,
  `--dev`, `--require-order`); a
  switch counts only for a command that lists it, and is an unknown flag
  (usage error) elsewhere.
- `--base-dir` is the directory a relative database path is resolved
  against. Absent, the process working directory is used.
- `--dir` is used exactly as given (not resolved against `--base-dir`).
- A required flag that is absent is a usage error, and so is an empty
  `--dir` or `--file`. An empty `--dsn` reaches the engine (`dsn_invalid`,
  `peng/sqlite: empty DSN`); an empty `--label` is a valid label.
- `--lock-timeout-ms` bounds the wait for the cross-process lock. Absent,
  the engine waits indefinitely.
- `--stdin` (Rust engine only, `peng-migrate` and the Node shim; issue
  #17) reads the migrations from standard input instead of a directory.
  It is a switch. `--dir` and
  `--stdin` are exclusive and one of them is required (usage error,
  exit 2). Standard input holds one JSON array, the shape of peng-node's
  `MigrationInput[]`: `[{"version": "...", "name": "...", "up": "...",
  "down": "..."}]`. A string body is its UTF-8 bytes; since bodies are
  bytes (5.5), `"up_b64"` / `"down_b64"` (standard base64, padded) may
  stand in for `"up"` / `"down"`, exactly one of each pair. Other keys
  are refused. Instead of the array, an object `{"migrations": [...],
  "order": "..."}` also gives the content of the migration order file
  (5.12); `order` may be absent. `adopt` does not support an order yet
  and refuses one only when it gets that far (5.11 step 6). Input that cannot be read, is not UTF-8 JSON or has
  another shape fails the operation with category `migrations_dir` (as a
  directory that cannot be read), without `path`, exit 1. It is read
  before the database is opened, so nothing is created; `up` still
  carries `applied: []`, `down` `reverted: null` and `adopt`
  `adopted: []`. Those messages are informational. For `adopt` the read
  comes before the steps of 5.11, so bad input fails even when the
  database file is missing, and good input is read to its end even when
  there is nothing to adopt. The list then goes through the in-memory source rules
  of 5.2: ids are checked in the order given (the same error as
  peng-node), then pairing, order and checksums are those of a directory
  holding the same bytes. Labels (`file` in `empty_migration`,
  `validation`, `directive` and `fk_violation` errors) are
  `<version>_<name>.up.sql` / `.down.sql`, as for peng-node's in-memory
  migrations, and the `missing_files` message names the source
  `in-memory migrations`. The Go engine (`pengoracle`) has no `--stdin`:
  the Go CLI reads its migrations from the directory its config names,
  so the corpus does not cover this flag.
- `--progress` (`up`, Rust engine) writes progress events to stderr
  (section 1.1). It is a switch.
- Stop signals: SIGINT, SIGTERM and SIGHUP (on Windows: Ctrl-C and
  Ctrl-Break) cancel the running operation instead of
  killing the process. The operation stops as section 5.5 says (category
  `cancelled`, or `lock` with `cancelled: true` while waiting for the
  lock), the one JSON object is still written and the exit status is 1.
  Later stop signals are absorbed. A stop signal ignored when the
  process starts stays ignored (SIGHUP under `nohup`, SIGINT for a job a
  non-interactive shell starts in the background). SIGKILL cannot be caught: stdout is
  then empty and a hot journal may remain, which the next open rolls back.
  `--stdin` waiting for its input stops the same way.
- `adopt` (5.11) takes exactly one of `--from-user-version` and `--through`;
  neither or both is a usage error. `--from-user-version` is a switch.
  `--through` is a migration version: one or more ASCII digits, compared
  as a string (`0084` and `84` differ); anything else is a usage error.
- Exactly one JSON object is written to stdout, followed by `\n`, for every
  command except `vectors --stdio` (section 7). Nothing else is written to
  stdout. Diagnostics may go to stderr.
- Exit status: **0** the operation succeeded; **1** the operation failed
  (the JSON has `"ok": false`); **2** usage error (unknown command or flag,
  missing required flag). On exit 2 the JSON is
  `{"schema":1,"command":"<the first argument, or empty>","ok":false,"error":{"category":"usage","message":"..."}}`
  (`command` echoes the first argument even when it is not a known
  command). `adopt` also exits 2 when the engine refuses the migrations'
  versions (category `usage`, 5.11); that JSON carries `adopted: []` as
  well. Usage messages are informational. An argument that is not
  valid UTF-8 is a usage error (command `""`) in the Rust engine.

### 1.1 Progress events

`up --progress` writes one JSON object per line to stderr while `up` runs;
stdout is byte-for-byte what it is without the flag. Each line is a
complete object followed by `\n` and is flushed when written. Every object
has an `event` field; consumers must ignore events and fields they do not
know (later versions may add some). Key order is not significant.

| `event` | Other fields | When |
|---|---|---|
| `lock_wait` | `timeout_ms`: the `--lock-timeout-ms` value, or `null` (waits indefinitely) | before the first attempt to take the cross-process lock (section 5.8), also when it is free |
| `lock_acquired` | — | the lock is held |
| `migration_started` | `version`, `name` | before each pending migration's transaction |
| `migration_applied` | `version`, `name`, `duration_ms` (integer; wall time from `migration_started` to the commit, so it can exceed the `duration_ms` status reports for the row) | after its transaction committed |

The order is `lock_wait`, `lock_acquired`, then `migration_started` and
`migration_applied` for each migration applied. A run that fails stops
emitting where it failed: a lock failure after `lock_wait`, a pre-flight
failure (such as out-of-order) after `lock_acquired`, a failing migration
after its `migration_started`. Then the JSON result follows on stdout as
usual. A single long migration shows nothing between its two events. An
error writing to stderr is ignored. `down`, `status` and `drift` emit no
events and do not accept the flag. Library and Node API: section 1.2.

With `--atomic` (5.3 step 3) all pending migrations share one
transaction: `migration_started` comes before each body as usual, and
every `migration_applied` comes only after the single `COMMIT` succeeded,
all of them then, in version order (`duration_ms` is still each
migration's time from its `migration_started` to the end of its body). A
failed atomic run emits no `migration_applied`; a refusal before the
transaction (`atomic_unsupported`, a pre-flight failure) emits no
`migration_started` either. `--require-dir`'s refusal (5.3 step 0) comes
before the lock, so it emits no events at all.

### 1.2 Progress in the library and in Node

- Rust: `Migrator::up_with_progress(&mut |p: Progress| ...)` calls the
  observer on the calling thread with each event (`peng_sqlite::Progress`;
  `peng_report::progress` encodes the objects above). `Migrator::up` takes
  no observer and does no progress work.
- Node: `up({ ..., onProgress })` calls `onProgress` on the JavaScript
  thread with each object above, in order, all before the promise
  settles. The engine never waits for the callback. What it throws, or a
  promise it returns rejects with, is ignored: the run and its result are
  unchanged. A non-function `onProgress` is a `TypeError`; other
  operations ignore it.

## 2. Output envelope

Every object has `"schema": 1`, `"command"` (the command name) and
`"ok"` (boolean). When `ok` is false there is an `"error"` object
(section 4). Field order is not significant. JSON Schema:
`rs/schema/peng-migrate.schema.json`.

| Command | Fields besides the envelope |
|---|---|
| `up` | `applied`: array of `{version, name}` in the order applied, present even when empty and even when `ok` is false (the migrations applied before the failure; with `--atomic` always empty when `ok` is false, since nothing is applied). `warnings`: array of error objects (section 4), one per guard set to `warn` that found its condition (5.3 step 2), in the order the guards run; present only when non-empty, also when `ok` is false |
| `down` | `reverted`: `{version, name}` or `null` |
| `adopt` | `adopted`: array of `{version, name}` in version order, the same shape as `up`'s `applied`; empty when adopt did nothing (5.11); present even when `ok` is false (then always empty: adopt is one transaction) |
| `status` | `migrations`: array, see below |
| `drift` | `issues`: array of `{kind, version, name, detail}`; `count`: integer. Drift found is still `ok: true`, unless `--exit-code` is given: then any issue makes the operation fail with category `drift` (`issues` in the error, exit 1, no top-level `issues` or `count`), message `peng/sqlite: drift detected: <n> issue(s)`. With no issues `--exit-code` changes nothing |
| `validate` | none; `ok` says whether the file passes. A `--file` that cannot be read fails the operation (`migrations_dir`, `path` = the file, exit 1), as in the Go engine's CLI; it is not a usage error |
| `normalize-dsn` | `dsn`: the normalized DSN string |
| `version` | `engine` (`"go"` or `"rust"`), `engine_version`, `sqlite_version`, `compile_options` (array of strings, as `PRAGMA compile_options` returns them) |

`status` entries, in the order of section 5.2:

| Field | Type | Notes |
|---|---|---|
| `version`, `name` | string | |
| `applied` | bool | |
| `applied_at` | string or absent | Present only when applied. RFC 3339 in UTC with `Z`, fractional seconds with trailing zeros removed and no fraction when zero (Go `time.RFC3339Nano` formatting of the parsed value, section 5.1) |
| `duration_ms` | integer or absent | Present only when applied and non-zero |
| `checksum_changed` | bool or absent | Present only when true |
| `out_of_order` | bool or absent | Present only when true |
| `unordered` | bool or absent | Present only when true: there is an order file and it has no line for this migration (5.12) |
| `applied_checksum` | string | Recorded checksum; `""` when not applied |
| `current_checksum` | string | Checksum of the current up file |

Drift `kind` values: `checksum_changed`, `orphaned`, `out_of_order`,
`order_mismatch`.


Text that comes from bytes (labels, SQL text in `what`, table and column
names, FK values, OS paths) and is not valid UTF-8 is written as Go's
`encoding/json` writes it: each byte that does not start a valid UTF-8
sequence becomes one U+FFFD (`\xe2\x82x` → `\ufffd\ufffdx`), not one
per maximal invalid subsequence. Rust code converts with
`peng_core::go_lossy_utf8`.
## 3. Pure functions (also exposed as vector kinds, section 7)

| Function | Input | Output |
|---|---|---|
| filename parse | a file name | match or no match; version, name, direction |
| checksum | bytes | lower-case hex SHA-256 of exactly those bytes |
| applied_at parse | string | normalized timestamp string, or an error |
| empty check | bytes | whether the file is effectively empty |
| validator | label, bytes | ok, or an error |
| directive | label, bytes | `fk_off` true/false, or an error |
| DSN normalize | DSN, optional base dir | normalized DSN, or an error |
| FK value encoding | list of typed values | the encoded key string |
| collect | a directory | the migrations found, or an error |

## 4. Errors

```json
{"category": "validation", "message": "...", "file": "...", "line": 3, "what": "COMMIT"}
```

`category` is one of:

| Category | Meaning | Extra fields (present when known) |
|---|---|---|
| `usage` | bad command line, or `adopt` refusing its version or the migrations' versions (5.11) | — |
| `dsn_invalid` | the DSN cannot be used | — |
| `database_not_found` | read-only operation on a missing file (only for operations that must not create it and cannot treat it as empty) | `path` |
| `migrations_dir` | the directory or a file in it cannot be read; `--stdin` input that cannot be read or has the wrong shape (section 1); with `--require-dir`, the directory is missing or the source holds no migrations (5.3 step 0) | `path` (absent for `--stdin` and other sources that are not a directory) |
| `migration_pair` | a pair is incomplete, or two migrations share a version | `version`, `name`, `missing` (`"up"`/`"down"`) or `other_name` |
| `out_of_order` | Up refused pending migrations older than the head | `head`, `migrations` (array of `<version>_<name>`) |
| `empty_migration` | a body is effectively empty | `file` |
| `validation` | the validator rejected a body | `file`, `line`, `what` |
| `directive` | a bad `-- peng:foreign_keys` directive | `file`, `line` |
| `lock` | the lock could not be taken (timeout, cancellation, I/O) | `path` (the sidecar; when its directory cannot be created, the directory component Go's `os.MkdirAll` reports, e.g. `<root>/f` when `f` is a file), `cancelled` |
| `sql` | executing a migration body failed | `version`, `name`, `direction`, `sqlite_code`, `sqlite_message` |
| `fk_violation` | an FK-off migration left new violations, or an `off-strict` one left any | `file`, `violations` (array, below), `more` (integer, always present, 0 when every violation is listed) |
| `fk_toggle` | foreign keys could not be turned off or back on | — |
| `bookkeeping` | reading or writing `peng_migrations` failed, including an unparseable `applied_at` | `sqlite_code` when from SQLite |
| `missing_files` | Down: the last applied migration's files are gone | `version`, `name` |
| `cancelled` | the operation was cancelled | — |
| `newer_database` | `--newer error`: an applied version is above the highest migration (5.3 step 2) | `head` (the highest applied version), `migrations` (array of one `<version>_<name>`, the highest migration; absent when the source holds none) |
| `drift` | `--checksum-changed error` (5.3 step 2), or `drift --exit-code` found issues | `issues`: array of `{kind, version, name, detail}` as `drift` reports them (5.10) |
| `atomic_unsupported` | `--atomic` and a pending migration must run outside a transaction (5.3 step 3) | `version`, `name` (the first such pending migration) |
| `migration_order` | the order file is invalid, missing with `--require-order`, or not followed by the migrations or the database (5.12) | `migrations` (array of `<version>_<name>`, the ones concerned; absent for an invalid or missing file) |
| `internal` | anything else. **A conforming engine never produces it on the corpus** | — |

`violations` entries: `{table, columns, values, parent, new_rows}`, plus
`existing_rows` under `off-strict` only (section 5.7);
`columns` is the FK's child columns joined with `", "`; `values` is the
encoded key (section 5.7); `new_rows` is how many more rows have that key
than before (at least 1 under `off`; 0 or more under `off-strict`);
`existing_rows` is how many of its rows were already there (the smaller
of the counts before and after the migration). Under `off` the entry has
no `existing_rows` key at all, so its output is unchanged. At most 5 are
listed, sorted by table, FK id, then encoded values; `more` counts the
rest.

`sqlite_message` is present only on `sql` errors; `sqlite_code` only on `sql` and `bookkeeping` errors. `sqlite_code` is the extended result code name, e.g. `SQLITE_ERROR`,
`SQLITE_CONSTRAINT_UNIQUE`, `SQLITE_BUSY`. `sqlite_message` is the SQLite
error message text without any driver prefix or numeric suffix (for
`no such table: t` both engines report exactly that).

### 4.1 Message fidelity (D-R5)

`message` is the full error text. For categories `migration_pair`,
`out_of_order`, `empty_migration`, `validation`, `directive`,
`missing_files`, `dsn_invalid`, `database_not_found`, `newer_database`,
`drift`, `atomic_unsupported` and `migration_order`, both engines must
produce **byte-identical** messages, including the wrapping prefixes of
section 6. For `migrations_dir` (whose message ends in the operating
system's error text), `sql`, `fk_violation`, `lock`, `fk_toggle`,
`bookkeeping` and `cancelled`, only the category and the extra fields are
compared; the message is informational. (The `--require-dir` messages of
5.3 step 0 contain no operating system text and are the same in both
engines.) Entries of `up`'s `warnings` are compared whole, message
included.

## 5. Behavior

### 5.1 Bookkeeping

On every writing operation (up, down; adopt only when it records rows, inside its transaction, 5.11) the engine executes exactly this SQL
text (byte for byte, including leading and trailing newlines) before
reading or writing bookkeeping, so `sqlite_schema` is identical whichever
engine touched the file first (the text ends with `);` and one newline, as Go's `ensureTablesSQL`; the blank line before the closing fence is not part of it):

```sql

CREATE TABLE IF NOT EXISTS main.peng_migrations (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL,
    checksum    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS main.peng_seeds (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL
);

```

- Insert: `INSERT INTO main.peng_migrations (version, name, duration_ms, checksum) VALUES (?, ?, ?, ?)`; `applied_at` always comes from the column default.
- `duration_ms` is the wall time of executing the body only, in whole milliseconds.
- `checksum` is the checksum of the up body (section 3); `''` recorded by older peng versions means "no drift check".
- Reads list rows `ORDER BY version ASC` (binary collation) from `main.peng_migrations`; every query names `main.` so a TEMP table cannot shadow it.
- Read-only operations (status, drift) never create tables or the file. They check for the tables with `SELECT name FROM main.sqlite_schema WHERE type = 'table' AND name IN ('peng_migrations', 'peng_seeds')` and treat a missing table as "nothing applied".
- `applied_at` parsing: trim ASCII/Unicode space (Go `strings.TrimSpace`), then try, in order, Go layouts `2006-01-02T15:04:05.999999999Z07:00`, `2006-01-02 15:04:05.999999999Z07:00`, `2006-01-02T15:04:05.999999999`, `2006-01-02 15:04:05.999999999`, `2006-01-02T15:04`, `2006-01-02 15:04`, `2006-01-02` with Go `time.Parse` semantics; no zone means UTC; the result is converted to UTC. Failure: `unrecognized applied_at timestamp "<s>"` (Go `%q` quoting of the untrimmed input), wrapped as `peng_migrations <version>: ...` and then `list applied: ...` (category `bookkeeping`). Vectors of kind `applied_at` pin the details.

### 5.2 Discovery and ordering

- Files directly in `--dir` named `^(\d+)_([a-zA-Z0-9_]+)\.(up|down)\.sql$` (`\d` is ASCII 0-9; the version is greedy, so `1_2_a.up.sql` is version `1`, name `2_a`). Subdirectories and other names are ignored. A missing directory is an empty set, not an error. Any other error reading the directory: `read migrations dir <dir>: <os error>` (`migrations_dir`, `path` = `<dir>`).
- Files pair by `<version>_<name>`. Pairs are checked in ascending (version, name) byte order; the first problem found is reported:
  - two pairs with the same version: `migrations <v>_<a> and <v>_<b> share version <v> (every migration needs its own version)` where `a < b` (`migration_pair`, `other_name` = b);
  - missing up: `migration <v>_<n> is missing its .up.sql file`;
  - missing down: `migration <v>_<n> is missing its .down.sql file (every migration must have both files)`.
- Migrations that do not come from a directory (in-memory and embedded sources of the Rust engine) must have an id a directory could hold: the version `\d+` and the name `[a-zA-Z0-9_]+`, so that `<version>_<name>.up.sql` parses back to the same version and name. Each is checked in the order given, before pairing; the first that is not fails collection, so no migration runs: `migration "<version>_<name>" is not a valid migration id: the version must be ASCII digits and the name ASCII letters, digits and underscores, as in <version>_<name>.up.sql` (`migration_pair`, `version`, `name`; the id is quoted with Go `%q`). The Go engine has no such sources.
- Bodies are the exact file bytes: no trimming, no newline or BOM normalization, no UTF-8 validation.
- Labels (used in messages as `<file>`): Go `filepath.Join(dir, filename)`, which cleans the path (`./m//x` becomes `m/x`; a trailing separator is dropped). Embedded migrations use `<version>_<name>.up.sql` / `.down.sql` as labels.
- Order: ascending byte-wise comparison of `version` (`"10" < "9"`).
- Head: the largest applied version by the same comparison.

### 5.3 Up

0. Only with `--require-dir`, before the lock is taken or anything is created: if the source is a directory that does not exist (Go `os.Stat` reports `fs.ErrNotExist`, symlinks followed), fail with `peng/sqlite: migrations directory <dir> does not exist`; otherwise collect migrations (5.2; a collection error is returned as it is, so here it happens before the file exists) and, if there are none, fail with `peng/sqlite: migrations directory <dir> holds no migrations`, or for a source that is not a directory `peng/sqlite: <description> hold no migrations` (`in-memory migrations`, `embedded migrations`; an empty list). Category `migrations_dir`, `path` = `<dir>` as given (absent for a non-directory source). `status --require-dir` runs the same check first.
1. Take the lock (5.8), open the database creating it (5.9), execute the bookkeeping DDL, then collect migrations (5.2) — so a collection error happens after the file and tables exist.
2. List applied rows. Then the opt-in guards, in this order, each before anything is applied; with `error` the first that finds its condition fails Up, with `warn` its error goes to `warnings` and Up goes on:
   - `--newer`: the head (largest applied version) is above the largest migration version (byte order, 5.2), or rows are applied and the source holds no migration: `peng/sqlite: the database is newer than the migrations: applied version <head> is above the highest migration, <v>_<n>` (`none` when there is no migration) (`newer_database`). Applied rows below the largest migration whose files are gone are not newer (they are drift `orphaned`).
   - `--checksum-changed`: every migration, in version order, whose applied row has a non-empty checksum different from the current up file's (as 5.10 `checksum_changed`; checksums cover exact bytes, so a file rewritten with CRLF line endings is changed): `peng/sqlite: applied migration(s) changed since they were applied: <v>_<n>, <v>_<n>` (`drift`, `issues` the `checksum_changed` issues with 5.10's details).

   Out of order = pending and `version < head`. With `--out-of-order error` (default) any out-of-order migration fails the whole Up before anything runs: `peng/sqlite: out-of-order migration(s) rejected (current head: <head>): <v>_<n>, <v>_<n> — rebase them to a version > <head>, or construct the Provider with sqlite.WithOutOfOrder(peng.OutOfOrderWarn) to apply anyway`. With `warn` they are applied in version order like the others.
3. Apply each pending migration in version order (5.5). On failure stop; `applied` lists those applied before; the error is wrapped `apply <v>_<n>: <cause>`.

   With `--atomic`, instead: first run the pre-flight checks of 5.5 (empty, validator, directive) on every pending up body in version order; a failure is wrapped `apply <v>_<n>: <cause>` as usual, and a body with the FK-off directive (5.7, which must toggle foreign keys outside a transaction) fails with `peng/sqlite: an atomic up cannot apply <v>_<n>: its "-- peng:foreign_keys off" directive turns foreign keys off outside a transaction` (`atomic_unsupported`, `version`, `name`). The run is not split. Then one transaction on one connection, begun as 5.5 begins each migration's (`_txlock`, 5.9): for each pending migration in order, its body and its bookkeeping row (5.1, `duration_ms` that body's own time); then `COMMIT`. Any failure rolls everything back and `applied` is `[]`: in atomic mode "applied before the failure" is empty. Errors are wrapped `apply <v>_<n>: …` for the migration that failed; `begin tx: …` is reported against the first pending migration and `commit: …` (or a cancellation found before `COMMIT`) against the last. A cancellation at any point rolls everything back (`cancelled`). With nothing pending nothing is begun.

### 5.4 Down

Take the lock, open/create, DDL, list applied. Nothing applied: `ok: true`, `reverted: null`. Otherwise collect migrations; if the last applied version has no files: `migration <v> (<name>) is recorded as applied but its files are missing from <dir>` (`missing_files`). Otherwise run the down body (5.5) and delete the row in the same transaction; failure is wrapped `revert <v>_<n>: <cause>`.

### 5.5 Running one body (up or down)

Pre-flight, before any connection is used, in this order:
1. Empty check: every line (split on `\n`) is blank or starts with `--` after trimming white space with Go `strings.TrimSpace` (Unicode white space, including `\v`, `\f`, U+0085 and U+00A0): `<file> is empty — add SQL or \`SELECT 1;\` for a deliberate no-op` (`empty_migration`). A file with only a block comment or only a BOM is not empty.
2. Validator (5.6).
3. Directive (5.7).

Bodies are bytes and are executed as bytes, like the Go driver does (a body need not be valid UTF-8); statements run in order and the first error stops the body; a statement with a bound parameter (`?`, `:x`) fails with the driver's text (`missing argument with index 1`, `missing named argument "x"`, category `sql`, no `sqlite_code`). Then, without the directive: `BEGIN IMMEDIATE`; execute the whole body as one multi-statement exec; on up insert the bookkeeping row, on down delete it (`DELETE FROM main.peng_migrations WHERE version = ?`); `COMMIT`. Any failure rolls back everything. `begin tx: …`, `commit: …` (for example a deferred foreign key failing at COMMIT) and the FK-off snapshot errors (`foreign key check before migration: …`, `foreign key check: …`) are category `sql` with `version`, `name`, `direction` and the SQLite fields; any error after the operation was cancelled is `cancelled`. Body failures are wrapped `exec up: <sqlite error>` / `exec down: ...` (`sql`); bookkeeping failures `record applied: ...` / `remove applied row: ...` (`bookkeeping`).

With the directive, see 5.7.

### 5.6 Validator

Rejects statements that cannot run inside peng's transaction. Message:
`<file>:<line>: <WHAT> is not allowed in a migration: <why>`, where
`<WHAT>` is the upper-cased first word (for PRAGMAs, `PRAGMA <name>`) and
`<line>` is the 1-based line of the statement's first token.

Lexing is byte-oriented:
- `\n` ends a line; space, `\t`, `\r`, `\f` (0x0C), `\v` (0x0B) are whitespace; a UTF-8 BOM (EF BB BF) at a token boundary is whitespace, inside a word it is part of the word.
- `--` comment to end of line; `/* */` comment (unterminated runs to the end, no error).
- `'…'`, `"…"`, `` `…` `` with doubling as escape; `[…]` with no escape. Unterminated: `<file>:<line>: unterminated string literal` / `unterminated quoted identifier` (line where it starts).
- `x'…'`/`X'…'` blob; unterminated: `<file>:<line>: unterminated blob literal`.
- Word: starts with `_`, an ASCII letter or any byte ≥ 0x80; continues with those, digits or `$`. A token starting with a digit consumes word characters and `.`. `? : @ $` start parameter tokens. Anything else is one byte of punctuation.

Statements split at `;`, except inside a trigger body (`CREATE [TEMP|TEMPORARY] TRIGGER … BEGIN … END`): there, `CASE … END` nests, and only an `END` at the start of a statement at nesting depth 0 closes the body. A word adjacent to `.` on either side is not a keyword.

Case folding comes in two kinds, chosen by what the comparison decides:
- **Structure: ASCII only.** The words that decide where a statement or trigger body begins or ends (`CREATE`, `TEMP`, `TEMPORARY` and `TRIGGER` in the trigger head; `CASE`, `BEGIN` and `END` in the trigger statement) match when they equal the keyword after upper-casing ASCII letters only; every other byte must match itself. This is how SQLite's tokenizer recognises keywords, so `caſe` (U+017F), `begın` and `trıgger` (U+0131) are identifiers here as in SQLite. Unicode folding there would let `SELECT 1 AS caſe` open a CASE SQLite does not see; the body's `END` would close only that CASE, and every later statement, a `COMMIT` included, would be swallowed into the body unchecked.
- **Rejection: Go's Unicode simple case mapping.** The first-word check below upper-cases with Go `strings.ToUpper` and PRAGMA names and values are lower-cased with `strings.ToLower` (Unicode 15.0.0): `ı` (U+0131) upper-cases to `I`, `ſ` (U+017F) to `S`, `İ` (U+0130) lower-cases to `i` and `K` (U+212A) to `k`; no other non-ASCII rune maps to ASCII, and invalid UTF-8 never matches. So `commıt` is rejected as `COMMIT` and `PRAGMA foreİgn_keys` as `PRAGMA foreign_keys`. This only rejects more than ASCII folding would: a word that is a keyword only under Unicode mapping is an identifier to SQLite, so the statement it starts is not the transaction control or PRAGMA it is rejected as (SQLite would fail it as a syntax error or, for a PRAGMA, ignore an unknown name). The one check that allows rather than rejects, `PRAGMA defer_foreign_keys` with a true value, cannot be widened by it either: a name that matches only under Unicode mapping names a PRAGMA SQLite ignores, and no true value (`on`, `1`, `true`, `yes`) contains `i` or `k`, so Unicode lower-casing accepts no value ASCII would not.

A statement whose first token is not a bare word passes. Otherwise, case-insensitively (Unicode, above):

| First word | Result |
|---|---|
| `BEGIN`, `COMMIT`, `END`, `ROLLBACK`, `SAVEPOINT`, `RELEASE` | reject: `peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control` |
| `VACUUM` | reject: `VACUUM cannot run inside a transaction` |
| `ATTACH`, `DETACH` | reject: `databases cannot be attached or detached inside a transaction` |
| `PRAGMA` + a name below | reject with that name's reason |
| `PRAGMA defer_foreign_keys` | allowed only when the value is `on`, `1`, `true` or `yes` (given as `= v` or `(v)`); otherwise `<WHAT>` is `PRAGMA defer_foreign_keys ` followed by the statement's remaining tokens concatenated without separators (`= OFF` gives `PRAGMA defer_foreign_keys =OFF`, `(false)` gives `PRAGMA defer_foreign_keys (false)`, no value gives `PRAGMA defer_foreign_keys ` with the trailing space) and the reason is ``only `PRAGMA defer_foreign_keys = ON` is allowed (it lasts until the migration's transaction ends)`` |
| any other | pass |

PRAGMA reasons: `foreign_keys`: ``it is a no-op inside a transaction; put `-- peng:foreign_keys off` on the first line instead``; `journal_mode`: `the journal mode cannot be changed inside a transaction`; `synchronous`: `the safety level cannot be changed inside a transaction`; `locking_mode`: `the locking mode cannot be changed safely inside a transaction`; `temp_store`: `temp_store cannot be changed inside a transaction`; `legacy_alter_table`: `it would change ALTER TABLE semantics for the rest of the connection`; `auto_vacuum` and `page_size`: `it only takes effect after VACUUM, which cannot run inside a transaction`; `writable_schema`: `editing sqlite_schema directly is not supported in migrations`. The PRAGMA name is lower-cased, unquoted (`'x'`, `"x"`, `[x]`, `` `x` ``, doubled quotes unescaped), and a `schema.` qualifier is skipped when the second token is `.` and there are at least four tokens. For a rejected PRAGMA, `<WHAT>` is `PRAGMA <normalized name>` and `<line>` is the line of the name token. `validator` vectors pin the corners; the Go engine is the reference.

### 5.7 Foreign-key directive and FK-off runs

Directive: strip one leading BOM, split on `\n`, trim each line, skip blank lines. A line (trimmed with Go `strings.TrimSpace`, Unicode white space) matches Go's regexp `(?i)^--\s*peng:foreign_keys\b\s*(\S*)\s*$` with RE2 semantics: `\s` is `[\t\n\f\r ]` (not `\v`, not U+00A0), `\b` is an ASCII word boundary, and `(?i)` uses Unicode simple folding (U+212A KELVIN SIGN matches `k`, U+017F LONG S matches `s`). Only the first non-blank line may hold it: a later match is `<file>:<line>: the "-- peng:foreign_keys off" directive must be the first line of the file` (`directive`). Value `off` enables FK-off and ends the scan (later lines, even another directive, are not examined); `off-strict` does the same with the strict check below; both are compared after Go `strings.ToLower` (so `OFF-STRICT` and `Off-Strict` are accepted, U+0130 lower-cases to `i`, U+017F stays `ſ`); `on` is a no-op and scanning continues; anything else, including an empty value (`-- peng:foreign_keys` alone), is `<file>:<line>: unknown value "<v>" in peng:foreign_keys directive (want off or off-strict)`. `-- peng:foreign_keys off please` does not match, so it is an ordinary comment, and so is `-- peng:foreign_keys off strict` (two words): `off-strict` is one token on purpose, so an engine that predates it fails the file with `unknown value "off-strict"` (`directive`) instead of running it with foreign keys on. (Engines that predate `off-strict` end that message `(want off)`.) Up and down bodies are checked independently.

FK-off run:
1. `PRAGMA foreign_keys = OFF` outside any transaction; read it back; if still on, fail (`fk_toggle`). Restoring is guaranteed from here on.
2. `BEGIN IMMEDIATE`; snapshot violations; run body and bookkeeping; snapshot again.
3. If any violation key's count rose: roll back; `<file> ran with foreign keys off and left new foreign key violation(s): <list>; the migration was rolled back` (`fk_violation`). Under `off-strict`, instead: if the second snapshot has any key at all, roll back; `<file> ran with foreign keys off-strict and left foreign key violation(s): <list>; the migration was rolled back` (`fk_violation`), where `<list>` has every key of the second snapshot and each item ends ` (existing rows: E, new rows: N)` (both always present, E = min(before, after), N = max(after − before, 0)) in place of the `off` form's optional ` (N new rows)`.
4. Always `PRAGMA foreign_keys = ON` and verify it, even if the operation was cancelled; if that fails the error is `fk_toggle`.

Violations come from `PRAGMA foreign_key_check`, which reports tables of `main` only; every definition the check reads is read from `main` as well (`pragma_foreign_key_list(?, 'main')`, and `pragma_table_info(?, 'main')` for a parent's implicit primary key), so a `TEMP` table of the same name never stands in for it. A key is (child table, parent table, FK id, encoded values of the FK's child columns); rowids are not part of the key, so moving an orphan to another rowid is not new, while a second row with the same orphan value is. For a rowid child table, each reported row's FK values are read with `SELECT +c1, … FROM main."<table>" WHERE <alias> = ?` bound to the reported rowid, where `<alias>` is the first of `rowid`, `_rowid_`, `oid` that the table does not declare as a column: a declared column hides the alias of the same name, compared case-insensitively (ASCII), with hidden and generated columns counted (`pragma_table_xinfo`). Both engines pick it with the same query (Go `rowidNameQuery`). If the table declares all three, the check fails (`sql`) with `read <table> rowid <n>: the table declares columns named rowid, _rowid_ and oid, so its rowid cannot be selected`, wrapped as any snapshot error (`foreign key check before migration: ` or `foreign key check: `). Table, parent and column names are bytes, as SQLite returns them (Go strings): every lookup and every SQL text built from them uses the bytes unchanged (quoted with `"` doubled), so a name that is not UTF-8 works as in Go; only the report (violation fields, messages) converts them as section 2 describes. For WITHOUT ROWID child tables the rows are re-derived with a `NOT EXISTS` join against the parent (every non-NULL row when the parent table does not exist).

Values are read with their stored type (selected as `+col`, so no driver
converts a DATE-typed column's text into a time). Value encoding (the
`values` field): `(v1, v2, …)` where each value is `NULL`; a decimal integer; a REAL in Go `strconv.FormatFloat(f, 'g', -1, 64)` form (`1e+06`, `0.5`); a BLOB as `x'<lower hex>'`; TEXT as the number it prints exactly as, when it is exactly the integer or finite-float form above (so `'42'` and `42` are the same key; `'042'`, `' 42'`, `'42.0'`, `'1e3'` are not), otherwise Go `strconv.Quote` of the text. Vectors of kind `fk_encode` pin it.

### 5.8 Lock

- Sidecar `<resolved database path>.peng-lock`, created with mode 0600 (directories 0755) and never deleted. Resolution: resolve symlinks in the whole path; if that fails (the file does not exist yet), follow a dangling symlink chain by hand (up to 40 hops, relative targets joined to the link's directory); otherwise resolve only the directory; otherwise use the path unchanged.
- Unix: `flock(2)` exclusive, non-blocking, retried every 50 ms. Windows: `LockFileEx` exclusive on a range that includes byte 0, retried every 50 ms. A Go engine and a Rust engine therefore exclude each other.
- Only up, down and adopt take the lock, before opening the database, and hold it for the whole operation (adopt takes none when the file is missing or empty, 5.11). Status and drift take no lock and never wait for it.
- Timeout or cancellation: `lock` with `cancelled: true` for cancellation.

### 5.9 DSN and opening

Normalization (`normalize-dsn`):
- Trim; empty: `peng/sqlite: empty DSN`.
- The first `?` starts the parameters, even in a bare path.
- Schemes, case-insensitive, tried in order: `sqlite3://`, `sqlite://`, `sqlite3:`, `sqlite:`, `file://`, `file:`. Only `file:` forms are percent-decoded (failure: `peng/sqlite: decode file: URI path "<p>": <err>`).
- Empty path: `peng/sqlite: DSN "<dsn>" has no database path`. A path starting `:memory:`, or `mode=memory`, or `vfs=memdb`: in-memory errors (two fixed messages, pinned by vectors).
- `mode` is dropped. A relative path is joined to the base dir (else the working directory) and cleaned; symlinks are resolved in the directory part only, when it exists.
- Defaults added when absent (presence is a prefix test on the lower-cased values): `_pragma=busy_timeout(5000)`, `_pragma=foreign_keys(1)`, `_txlock=immediate`.
- Output: `file:` + the path with `%`, `?`, `#` percent-escaped + `?` + the parameters encoded like Go `url.Values.Encode()` (keys sorted, values in order, `(` → `%28`, `)` → `%29`, space → `+`).
- Normalizing a normalized DSN returns it unchanged, except on Windows for UNC paths (`\\host\share\x.db` → `file://host/share/x.db`, which re-normalizes as a `file://` DSN), as in Go.

Parameters the Rust engine honours (D-R8): `_pragma=<name>(<value>)` applied on every connection as the statement `pragma <value>`, in the modernc driver's order: values whose trimmed, lower-cased text starts with `busy_timeout` first, then the rest sorted by their trimmed, lower-cased text (not DSN order); `_txlock=deferred|immediate|exclusive` (any case; empty means a plain deferred `BEGIN`, as the Go driver does) selects the BEGIN mode; keys starting with `_time_` are accepted and ignored; any other key starting with `_` (including the Go driver's `_timezone`, `_inttotime`, `_texttotime`) fails as `dsn_invalid` in the Rust engine, and so does a `_pragma` value that is not `name(arg)` (for example `foreign_keys=1`, which the Go driver would run verbatim). (The Go engine passes parameters to its driver; the corpus only uses the supported ones.)

Paths that are not UTF-8: on Unix, Go's string keeps a working directory's bytes and a `%XX` escape's byte, and the engine opens, creates and locks that path byte for byte. Only reports (the `normalize-dsn` output, `path` fields, messages) replace such bytes as section 2 describes. On Windows both engines get paths as UTF-16 and convert them the same way.

Opening: up/down create the directory (0755) and the file; status/drift open the existing file read-write without creating it (as Go's `mode=rw` read pool: a hot journal left by a crashed writer is rolled back, and the DSN `_pragma`s run as on any connection), never write bookkeeping, and, if the file does not exist, report every migration pending (drift: no issues) without creating anything.

Errors while opening or setting up the connection (creating the database
directory, `sqlite3_open_v2`, a `_pragma` that fails): category
`bookkeeping` (`sqlite_code` when SQLite reported it), messages
`peng/sqlite: create database directory: <err>` / `peng/sqlite: open <path>: <err>`. Known platform difference: on Windows, opening a directory as the database reports `SQLITE_CANTOPEN_ISDIR` from the Rust engine (SQLite's win32 VFS) and `SQLITE_CANTOPEN` from Go (modernc's VFS); the category and message are the same. `tests/engine_interop.rs` pins both sides.

### 5.10 Status and drift

- `checksum_changed` = applied and recorded checksum non-empty and different from the current file's checksum.
- `out_of_order` = pending and `version < head`.
- `drift --exit-code`: see section 2.
- Drift issues, in this order: for each status entry in order, `checksum_changed` (detail `applied checksum <a>, current file <c>`, each checksum cut to its first 8 characters, or whole when shorter) then `out_of_order` (detail `version older than current head`); then each applied row with no up file on disk, in version order, `orphaned` (detail `applied row has no matching .up.sql file on disk`, `name` the recorded name).

### 5.11 Adopt

For a database another runner built, `adopt` records the migrations it
already has without running them, so `up` applies only the rest. It adopts
through a target version, either given (`--through <version>`, any version
naming, timestamps included) or found from `PRAGMA user_version` for a
project versioned with counters (`--from-user-version`: migrations `1`, `2`,
…, often zero-padded as `0001`). Library and Node API: Go
`AdoptOptions{Through: "0084"}` or `{FromUserVersion: true}`; Rust
`Adopt::Through(String)` or `Adopt::FromUserVersion`; peng-node
`through: '0084'` (a string; any other type is a `TypeError`) or
`fromUserVersion: true`. Steps:

0. A given version that is not one or more ASCII digits is refused before
   anything else (the CLI refuses it as a flag error, section 1). In Go an
   empty `Through` without `FromUserVersion` is neither option:
   `peng/sqlite: adopt: give FromUserVersion or Through`.
1. If the database file does not exist or is empty (0 bytes): success,
   `adopted: []`. Nothing is created, not even the lock sidecar or the
   directory. (A path that cannot be examined goes on, so opening it
   reports the error.)
2. Take the lock (5.8); check the file again as in step 1; open it without
   creating it (as status does, 5.9).
3. `BEGIN IMMEDIATE`. Everything below runs in this one transaction, so an
   interrupted adopt (crash, cancellation) leaves the database as it was and
   a retry starts over.
4. If `main.peng_migrations` exists and has rows: success, `adopted: []`
   (peng already manages the database; so `adopt && up` can run on every
   start).
5. `--from-user-version` only: N is `PRAGMA main.user_version`. A negative
   user_version fails. N = 0: success, `adopted: []`, nothing written (not
   even the bookkeeping tables).
6. If the migrations come with an order (5.12: an order file in the
   directory, or `order` on stdin, even empty), refuse it: adopt does not
   support an order yet. An order that cannot be read or parsed fails as
   it would for up (category `migration_order`, exit 1) instead. So an
   order changes nothing when steps 1, 4 or 5 already ended adopt.
   Otherwise collect the migrations (5.2; collection errors are reported
   as for up). The target version is:
   - `--through`: the given version, which must be exactly the version of
     one of the migrations (byte for byte: `0084` is not `84`). There are no
     other checks on the versions: any naming works. `0` is a version like
     any other.
   - `--from-user-version`: the version of the migration whose counter is
     N. Each version, read as a decimal integer (leading zeros ignored),
     must fit in a 32-bit signed integer, and their byte order (the order up
     applies them in, 5.2) must be their numeric order; N must not be above
     the highest; the migrations whose integer is at most N must be exactly
     1..N, once each. Versions are read in version order, and the first one
     that does not fit in 32 bits after a counter of N or more has been
     read ends the list: it and every later version are above N and are not
     checked (a counter project that moved on to timestamps).
7. Execute the bookkeeping DDL (5.1), then insert one row per migration
   whose version sorts at or below the target in byte order (the order up
   uses, 5.2), in version order, with `duration_ms` 0 and the checksum up
   records (5.1), so drift works afterwards. `COMMIT`.

Refusals are category `usage` (exit 2), checked in this order, with these
messages (both engines produce them byte for byte, though usage messages
are not compared by the corpus):

- `peng/sqlite: adopt: through "<v>" is not a migration version (one or more ASCII digits)` (step 0; the library and Node API only, `<v>` as given, unescaped)
- `peng/sqlite: adopt: PRAGMA user_version is <n>; adopt needs a version of 0 or more` (`--from-user-version`)
- ``peng/sqlite: adopt: a migration order file is not supported yet; adopt the database before running `peng order init` `` (step 6, both options, also for an `order` on stdin)
- `peng/sqlite: adopt: no migration has version <v>` (`--through`)
- `peng/sqlite: adopt: migration <v>_<n> has version <v>, which does not fit in a 32-bit signed integer; adopt needs counter versions 1, 2, 3, …` (the first such migration in version order, unless a counter of N or more comes before it: see step 6)
- `peng/sqlite: adopt: migrations <v>_<a> and <w>_<b> are out of numeric order: up applies them in byte order (<v> sorts before <w>), so counter versions must be zero-padded to one width` (the first adjacent pair in version order whose integer decreases, among the versions read in step 6; for example `10` and `2` among unpadded counters 1..12, or `0003` and `2`). Checked in the same pass as the previous one, migration by migration in version order
- `peng/sqlite: adopt: version <N> is beyond the highest migration, <v>_<n>`, or `… beyond the highest migration: there are no migrations`
- `peng/sqlite: adopt: migration <v>_<n> has version 0; adopt needs counter versions starting at 1`
- `peng/sqlite: adopt: migrations <v>_<a> and <w>_<b> are both version <k>; adopt needs one migration per counter value` (for example `0002` and `2`)
- `peng/sqlite: adopt: no migration has version <k>; adopt needs migrations 1 to <N> without gaps` (the smallest missing k)

The messages from `… does not fit in a 32-bit signed integer …` on apply
to `--from-user-version` only.
Versions are compared as integers only there: up still orders them
byte-wise (5.2), which is why the counter shortcut refuses a set whose byte
order is not its numeric order. Mixed widths that sort correctly (`0002`,
`10`) are accepted. `--through` compares bytes, as up does: among unpadded
`1`..`12`, `--through 2` adopts `1`, `10`, `11`, `12` and `2`.

### 5.12 The migration order file

A regular file named `order` in `--dir` (symlinks followed) fixes the order
in which migrations are applied. Anything else with that name is ignored.
Without the file, everything above applies unchanged. In-memory and
embedded sources of the Rust engine carry the file's content with the
migrations (`--stdin`'s `order`, peng-node's `order`, `OrderedSource`,
`embed_migrations!`). `<order>` in messages is Go
`filepath.Join(dir, "order")`, and `the migration order` for such a source;
`<dir>` is the cleaned directory, or the source's name.

- **Reading.** After collection (5.2). A leading byte order mark is
  skipped. Lines are split on `\n` and trimmed as Go `strings.TrimSpace`
  does. A carriage return left inside a line:
  `<order>:<n>: carriage return inside a line; lines must end with a newline`.
  Blank lines and lines starting with `#` are ignored. Any other line must
  match `^(\d+)_([a-zA-Z0-9_]+) sha256:([0-9a-f]{64})$`:
  ``<order>:<n>: expected `<version>_<name> sha256:<64 hex digits>`, got <line>``
  (Go `%q`). A version twice: `<order>:<n>: version <v> is already on line <m>`.
  All are `migration_order`. A file that cannot be read is `migrations_dir`
  with `path` = `<order>`.
- **`--require-order`.** Without the file: ``the migration order file <order> is missing, and require_order is set: ship it with the migrations, or run `peng order init` if the project never had one``.
  In-memory and embedded sources: `the migration order of the <source name> is missing, and …`.
- **Order.** Migrations with a line come first, in file order, then those
  without one by version. `status`, `up` and `--atomic` use this order.
- **Up.** After the guards of 5.3 step 2, instead of the out-of-order
  check, before anything is applied, the first of these that holds fails
  Up (prefix `peng/sqlite: `, all `migration_order`):
  1. A line whose migration is missing or whose up body has another
     checksum: `the migrations do not match <order>: <v>_<n>: <detail>; …`,
     in file order. Details: `in the order file, but its files are missing`;
     `its .up.sql changed after it was added to the order file`; or, when
     the body matches with `\r\n` replaced by `\n`, the CRLF text of
     scenario `order_mismatch_crlf`.
  2. Without `--dev`, a migration without a line, applied or not:
     ``migration(s) not in <order> yet: <v>_<n>, … — CI adds them when they reach main; on a development database, run `peng up --dev` ``.
  3. Without `--dev` or `--out-of-order warn`, a line that is not applied
     although a migration after it is:
     ``this database did not follow <order>: not applied, although later migrations are: <v>_<n>, … — bring a shared database back to that order by hand; rebuild a development database, or run `peng up --dev` ``.
- **`--newer`.** The condition is instead that a row without a migration was
  applied (`applied_at`) at the same time as every row that has one, or
  later. `head` is the version of the last such row (on equal times the
  higher version) and the migration named is the last in the order above.
- **Down.** An applied line without its migration fails:
  `peng/sqlite: migration <v>_<n> is recorded as applied but its files are missing from <dir>`
  (`missing_files`). Otherwise the target is the applied migration without a
  line that was applied last (on equal times the higher version), else the
  last applied line. An applied row with no migration at all, applied at the
  same time as the target or later, fails:
  `peng/sqlite: migration <v> (<name>) is recorded as applied but its files are missing from <dir>`.
- **Status and drift.** `out_of_order` means rule 3's condition (drift
  detail `not applied, although a later migration in the order file is`).
  Lines that do not match (rule 1) are `order_mismatch` issues after all
  others, in file order.
- **Adopt** reads the file after the no-op checks and before collecting,
  with the errors above, and refuses a source that has a valid one (`usage`).

## 6. Error wrapping summary

| Operation | Wrapping (outermost first) |
|---|---|
| up/down lock | `acquire lock: peng/sqlite: …` |
| up/down DDL | `ensure tables: …` |
| list applied | `list applied: …` |
| up body | `apply <v>_<n>: <cause>` where cause is the empty/validator/directive message, `exec up: …`, `record applied: …`, the FK-off messages, `begin tx: …`, `commit: …` |
| down body | `revert <v>_<n>: …` (same causes, `exec down`, `remove applied row`) |
| adopt | `acquire lock: …`, `list applied: …`, `read user_version: …`, `ensure tables: …`, `record <v>_<n> as applied: …`, and a failed `BEGIN`/`COMMIT` as `begin tx: …` / `commit: …` (all `bookkeeping`, except `lock` and `cancelled`); refusals (5.11) are not wrapped |

Collection, out-of-order, order-file and missing-files errors are not wrapped.

## 7. Vectors over stdio

`<engine> vectors --stdio` reads one JSON request per line from stdin and
writes one JSON response per line to stdout, flushing after each, until
EOF. Inputs are base64 (`input_b64`) so a line never contains raw newlines.

| `kind` | Request fields | Response fields besides `ok` (every response has `"ok"`, `true` unless it carries an `error`) |
|---|---|---|
| `filename` | `input` (string) | `{"match": true, "version", "name", "direction"}` or `{"match": false}`; `direction` is `up` or `down` |
| `checksum` | `input_b64` | `{"checksum": "<hex>"}` |
| `applied_at` | `input` | `{"value": "<RFC3339Nano UTC>"}`, or an error with the unwrapped message `unrecognized applied_at timestamp "<s>"`, category `bookkeeping` |
| `empty` | `input_b64` | `{"empty": true|false}` |
| `validator` | `label`, `input_b64` | nothing, or an error |
| `directive` | `label`, `input_b64` | `{"fk_off": bool}`, or an error |
| `dsn` | `input`, optional `base_dir` | `{"dsn": "..."}`, or an error |
| `fk_encode` | `values`: array of `{"type": "null"|"integer"|"real"|"text"|"blob", "value": ...}` (integer and real as a JSON string in `value`: decimal digits for integers; for reals a decimal number or `Inf`, `+Inf`, `-Inf`, `NaN`; text and blob as base64 in `value_b64`) | `{"encoded": "(…)"}` |
| `collect` | `dir` (relative to the working directory) | `{"migrations": [{version, name, up_label, down_label, up_sha256, down_sha256}]}`, or an error |

Every response also echoes `"id"` from the request when present. A request
the engine cannot parse gets `{"ok": false, "error": {"category": "usage", ...}}`
and the engine continues with the next line.
