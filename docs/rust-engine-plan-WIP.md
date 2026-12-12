# Plan: Rust port of peng's SQLite migration engine (WIP)

Drafted by a Fable planning agent from a read of the code; reviewed by the coordinator on 2026-12-10. Revised the same day: every human decision is recorded in section 3, the three Go bugs are fixed in PR #6 (task R-G), and the verification review's gaps C1–C7 are folded into sections 4–6 (see "Verification review" at the end). Citations are `file:line`. Claims about rusqlite, napi-rs and cargo tooling are marked **(inferred)**; the wave 0 spike confirms them.

## Coordinator review

Spot-checked against the code; all confirmed:

| Claim | Result |
|---|---|
| Checksum is SHA-256 of the exact `.up.sql` bytes | Confirmed: `sqlite/migrate.go:334-337`, `collect.go:68-80` |
| Duplicate versions with different names give a random order (map iteration plus `sort.Slice`) | Confirmed: `collect.go:44-86` |
| The FK key comment says `42` and `'42'` are the same key; the code quotes text, so they differ | Confirmed: `sqlite/foreign_keys_check.go:207-230`. A Go bug (D-R7). |
| `peng up --json` exits 0 when a migration fails | Confirmed: `cli/migrate.go:86-94`. A Go CLI bug, independent of this plan. |
| modernc.org/sqlite v1.64.0 bundles SQLite 3.54.1 | Confirmed by running `sqlite_version()` |

Review notes:

- **Three items needed fixing in Go first:** D-R6 (duplicate versions), D-R7 (FK key), and the `--json` exit code. Fixed in PR #6 (task R-G), so Go is a deterministic reference before the corpus is blessed.
- **D-R2 and D-R13 pull in opposite directions.** Feature parity with modernc (decided) costs size against the 1.5 MB budget. The wave 0 spike measures it; the budget is revisited at G0.
- **Risk 1 no longer applies.** The app does not open the database with another SQLite library in the same process (D-R16), so the add-on is the only copy.
- **Most of the effort is verification infrastructure:** the oracle, the shared test corpus, the differential tests and the verifier extension. That is the cost of "verifiable like the SQLite slice", and it is the part that makes parallel agents trustworthy.

## 0. Scope

Engine only: migration discovery, checksums, Up/Down/Status/Drift, the bookkeeping store, the validator, foreign-key handling, the lock and DSN normalization. The Go peng CLI stays the developer tool. The Rust engine must work on the same database file as Go, in either order.

| Item | Recommendation | Reason |
|---|---|---|
| `Drift` | Include | It is the same pass as Status (`sqlite/migrate.go:170-245`). |
| `peng_seeds` table | Create it, never use it | Go's `EnsureTables` creates both tables in one batch (`internal/queries/sqlite/store.go:25-40`); `sqlite_schema` must be identical whichever engine touches the file first. |
| RunSQL | Exclude from v1 | Not needed to migrate. Its value typing depends on modernc (`sqlite/sqlrunner.go:52-57`). |
| MarkApplied / ReplaceAppliedMigrations | Exclude | Adopt and squash stay in the Go CLI (`sqlite/adopt.go:17,59`). Revisited 2026-12-12 (issue #8, user decision) for one narrow command: `adopt --from-user-version | --through <v>` for counter-versioned databases is in the Rust engine (contract 5.11); the Go CLI's folder-import adopt and squash stay Go-only. |
| Go test oracle | Add `internal/tools/pengoracle` | Go errors are plain strings and `peng up --json` returns `error` as a string (`cli/migrate.go:88-94`). Differential testing needs both engines to speak one JSON contract. |

Out of scope: Postgres, schema dump/diff/apply/scratch/baseline/seed, adopt other than contract 5.11, server, MCP, TUI, CLI framework.

## 1. Compatibility contract

### 1.1 Bookkeeping

| Item | Rule | Source |
|---|---|---|
| DDL | Execute the exact text of `ensureTablesSQL` (both tables, `IF NOT EXISTS`, `main.` qualified). Copy it byte for byte; SQLite stores the statement text. | `internal/queries/sqlite/store.go:25-40` |
| `version` | `TEXT PRIMARY KEY NOT NULL`: the digit string from the filename, compared as text. | `schema.sql:11` |
| `name` | The filename's name part. | `schema.sql:12` |
| `applied_at` | Written only by the column default `strftime('%Y-%m-%dT%H:%M:%fZ','now')` (UTC, milliseconds). Neither engine passes a value. | `schema.sql:13`, `queries.sql:2-3` |
| `duration_ms` | Wall time of executing the body only, measured before the insert. Non-deterministic; excluded from comparisons. | `sqlite/migrate.go:282-287` |
| `checksum` | Lower-case hex SHA-256 of the `.up.sql` bytes; `''` is legal and means "no drift check". | `sqlite/migrate.go:288,334-337,202` |
| Queries | All name `main.` so a TEMP table cannot shadow; list is `ORDER BY version ASC` (BINARY collation). | `queries.sql:2-16` |
| Reading `applied_at` | Trim, then try 7 layouts in order; no zone means UTC. Failure: `peng_migrations <v>: unrecognized applied_at timestamp "<s>"`. | `store.go:163-182,134` |
| Table check for reads | `SELECT name FROM main.sqlite_schema WHERE type='table' AND name IN (...)`; reads never create tables. | `sqlite/provider.go:238-258` |
| Down | Deletes the row in the same transaction as the down SQL. | `sqlite/migrate.go:293` |

**Underspecified:** Go's `time.Parse` accepts fractional seconds even where a layout omits them, and `RFC3339Nano` has its own leniencies. Treat `ParseAppliedAt` as defined by corpus vectors, not prose.

### 1.2 Discovery, filenames, checksum

| Item | Rule | Source |
|---|---|---|
| Pattern | `^(\d+)_([a-zA-Z0-9_]+)\.(up\|down)\.sql$`. Go `\d` is ASCII only. Greedy: `1_2_a` gives version `1`, name `2_a`. | `collect.go:13` |
| Walk | Top level only; directories skipped; non-matching files ignored; missing directory is an empty list, not an error. | `collect.go:28-43` |
| Pairing | Key is `version_name`; a missing half is an error (two fixed messages). | `collect.go:46,62-66` |
| Bytes | Whole file, no trimming, no newline or BOM normalization; the checksum covers exactly these bytes. | `collect.go:68-80`, `migrate.go:334` |
| Order | Ascending byte-wise string compare of `version`, not numeric: `"10" < "9"`. | `collect.go:86` |
| Head | Largest applied version by string compare. | `migrate.go:36-42` |
| Out of order | Pending and `version < head`. Default policy: Up fails before applying anything. Warn policy: apply everything in version order. | `migrate.go:44-63`, `status.go:97-109` |
| Up | Applies each pending migration in its own transaction; returns those applied before a failure plus the error `apply <v>_<n>: ...`. | `migrate.go:65-76` |
| Down | Reverts the last applied row; nothing applied returns nil; missing files is an error naming the directory. | `migrate.go:91-108` |
| Status | `checksum_changed = applied && recorded != "" && recorded != current`; `out_of_order` for pending below head; a missing database means all pending and no file is created. | `migrate.go:189-207,146-166` |
| Drift | Kinds `checksum_changed`, `orphaned`, `out_of_order`; fixed detail strings; 8-character short hashes. | `migrate.go:211-252`, `status.go:70-81` |
| Empty file | Every line blank or starting `--` after trim: error `<path> is empty — add SQL or \`SELECT 1;\``. A file holding only `/* */` or only a BOM is not empty. | `migrate.go:264-265,321-330` |
| Pre-flight order | Empty check, then validator, then directive, all before a connection is taken. | `migrate.go:264-273` |

**Underspecified in Go (decision D-R6):**
- Two files with the same version and different names produce two migrations. `sort.Slice` is unstable and the pairs come from a map, so order is random and the second insert hits the primary key.
- With several incomplete pairs, which error is reported depends on map iteration order (`collect.go:61`).
- Go reads files into `string` without UTF-8 validation. In Rust, keep `Vec<u8>` for hashing and lexing; do not go through `String`.
- Git `autocrlf` changes the bytes and therefore the checksum; recommend `*.sql -text` in consumers' `.gitattributes`.

### 1.3 Directive `-- peng:foreign_keys off`

| Rule | Source |
|---|---|
| Strip one leading BOM, split on `\n`, trim each line, skip blank lines. | `sqlite/foreign_keys.go:29-33` |
| A line is a directive if it matches `(?i)^--\s*peng:foreign_keys\b\s*(\S*)\s*$`. | `foreign_keys.go:20` |
| It must be the first non-blank line; later is an error `file:line: the "-- peng:foreign_keys off" directive must be the first line of the file`. | `foreign_keys.go:39-40` |
| `off` enables FK-off; `on` is a no-op and scanning continues; anything else is `unknown value "<v>" ... (want off)`. | `foreign_keys.go:43-50` |
| Applies to up and down bodies independently. | `migrate.go:260-273` |

Traps for the port:
- Go regexp `\s` and `\b` are ASCII; the Rust `regex` crate defaults to Unicode. Hand-roll the matcher.
- `-- peng:foreign_keys off please` does not match the regex, so it is silently an ordinary comment and FKs stay on. Preserve this and pin it with a vector.
- The acceptance README reads "first line" literally (`internal/acceptance/README.md`, Contract interpretations); the code means first non-blank line. The contract follows the code.

### 1.4 Validator (`sqlite/validate.go`)

**Lexer (byte-oriented):**

| Input | Behavior | Line |
|---|---|---|
| `\n` | Whitespace; increments line | 299-301 |
| space, `\t`, `\r`, `\f`, `\v` | Whitespace | 302 |
| UTF-8 BOM (`EF BB BF`) at a token boundary | Whitespace. Inside a word it is part of the word, because bytes `>= 0x80` are word characters. | 304-307, 405-407 |
| `--` | Comment to end of line | 308-311 |
| `/* */` | Comment; unterminated runs to end of input without error | 312-322 |
| `'` `"` `` ` `` | Doubled quote is an escape; unterminated is an error `file:line: unterminated string literal` or `quoted identifier` | 323-355, 396-403 |
| `[x]` | No escape | 338 |
| Word | Starts with `_`, a letter, or a byte `>= 0x80`; continues with those, digits, or `$` | 405-409 |
| `x'..'` / `X'..'` | Blob token; unterminated is an error; newlines inside are not counted | 362-369 |
| Digit start | Consumes word characters and `.` | 372-377 |
| `? : @ $` | Parameter token | 378-384 |
| Anything else | One-byte punctuation | 385-387 |

**Statement splitting:**
- Split at `;`, except between a trigger body's `BEGIN` and its `END` (148-208).
- A trigger is recognized only when the first tokens are `CREATE [TEMP|TEMPORARY] TRIGGER`, checked within the first 4 tokens (170, 212-227).
- `CASE` raises depth. The body's `END` counts only at a statement start with depth 0 (186-203).
- A word next to `.` on either side is not a keyword (233-244).

**Rules (first token must be a bare word, else the statement passes, line 59):**

| First word (case-insensitive) | Result | Line |
|---|---|---|
| `BEGIN COMMIT END ROLLBACK SAVEPOINT RELEASE` | Reject | 69-70 |
| `VACUUM` | Reject | 71-72 |
| `ATTACH DETACH` | Reject | 73-74 |
| `PRAGMA` + `foreign_keys journal_mode synchronous locking_mode temp_store legacy_alter_table auto_vacuum page_size writable_schema` | Reject, each with its own reason | 45-55, 77-79 |
| `PRAGMA defer_foreign_keys` | Allowed only with value in `on 1 true yes`, given as `= v` or `(v)` | 80-85, 92, 116-131 |
| Other PRAGMAs | Allowed | — |

- PRAGMA name normalization: lower-cased; unquoted from `'x' "x" [x] `x`` with doubled-quote unescape; schema qualifier skipped when token 2 is `.` and there are at least 4 tokens (98-111, 274-288).
- Message format: `<file>:<line>: <WHAT> is not allowed in a migration: <why>` (66).

### 1.5 Foreign keys off

| Step | Rule | Source |
|---|---|---|
| 1 | Register the restore first, then `PRAGMA foreign_keys = OFF` outside the transaction; read it back and fail if still on. | `foreign_keys.go:75-91` |
| 2 | Begin an immediate transaction; snapshot violations; run body and bookkeeping; snapshot again. | `foreign_keys.go:93-104` |
| 3 | Any key whose count rose: roll back with `<file> ran with foreign keys off and left new foreign key violation(s): ...; the migration was rolled back`. | `foreign_keys.go:105-106` |
| 4 | Always `PRAGMA foreign_keys = ON`, verified, with a 5 s budget that ignores cancellation; on failure discard the connection. | `foreign_keys.go:57,112-126,76-82` |

**Violation comparison:**
- Multiset keyed by (child table, parent table, FK id, encoded FK column values); rowid is excluded (`foreign_keys_check.go:19-27`).
- Rows come from `PRAGMA foreign_key_check`, scanned as (table, rowid, parent, fkid) (47-53).
- With a rowid: read the FK columns by `WHERE rowid = ?` (89-98).
- With NULL rowid (WITHOUT ROWID tables): re-derive with a `NOT EXISTS` join; if the parent table is missing, every non-NULL row counts (81-88, 139-188).
- FK columns come from `pragma_foreign_key_list(?) ORDER BY id, seq`; an empty `to` means the parent's primary key (113, 141-150).
- Value encoding: `NULL`, decimal int, Go `%g` float, Go `strconv.Quote` text, `x'hex'` blob (211-230).
- New violations are sorted by table, fkid, values; at most 5 are listed, then `and N more`; `(N new rows)` when the delta exceeds 1 (234-284).

**Flags:**
1. **Comment and code disagree** (confirmed). The comment says `42` and `'42'` are the same key (`foreign_keys_check.go:208-210`), but an int encodes as `42` and text as `"42"`. A rebuild that changes column affinity would therefore report an old orphan as new. No test covers it. Human gate D-R7.
2. **Driver-dependent value types (inferred).** modernc returns `time.Time` for columns declared DATE/DATETIME/TIMESTAMP, which lands in the `default` branch (225-226); rusqlite returns text. The key is only compared within one engine run, so correctness holds, but message text differs.
3. `strconv.Quote` and `%g` must be ported or the message contract relaxed (D-R5).
4. `foreign_key_check` output is SQLite's own. modernc v1.64.0 embeds SQLite **3.54.1** (confirmed). Pin the rusqlite bundle to the same version or record the difference.

### 1.6 Lock

| Item | Rule | Source |
|---|---|---|
| Name | `<resolved db path>.peng-lock`; never deleted | `sqlite/lock.go:16,23,43-44` |
| Resolution | `EvalSymlinks` on the full path; otherwise follow dangling symlinks by hand (up to 40 hops, relative targets joined to the link's directory); otherwise resolve only the directory; otherwise unchanged | `lock.go:67-100` |
| Creation | `MkdirAll(dir, 0755)`; sidecar created `0600` with `O_CREATE` | `lock.go:47`; gofrs `flock.go:64-77` |
| Primitive | Unix `flock(2)` `LOCK_EX\|LOCK_NB`; Windows `LockFileEx` on 1 byte at offset 0 | gofrs `flock_unix.go:60`, `flock_windows.go:68` |
| Wait | Retry every 50 ms until cancelled | `lock.go:19,51` |
| Order | Lock, then open with create, then EnsureTables, then work; held across all migrations of one Up | `sqlite/provider.go:203-227` |
| Who locks | Writers only; Status and Drift take no lock | `provider.go:262-282` |

Rust must use `flock(2)`, not `fcntl` locks, and on Windows lock a range that includes byte 0. `std::fs::File::try_lock` does both **(inferred; wave 0 proves it against a Go holder on all three OSes)**.

### 1.7 DSN

| Rule | Source |
|---|---|
| Trim; empty is an error | `sqlite/dsn.go:54-57` |
| The first `?` starts the parameters, even in a bare path | `dsn.go:59-61` |
| Schemes, case-insensitive, tried in order: `sqlite3://`, `sqlite://`, `sqlite3:`, `sqlite:`, `file://`, `file:` | `dsn.go:63` |
| Only `file:` forms are percent-decoded | `dsn.go:66-75` |
| Rejected: empty path, `:memory:` prefix, `mode=memory`, `vfs=memdb` | `dsn.go:79-91` |
| `mode` is dropped | `dsn.go:92` |
| Relative path joins `baseDir` (or the working directory); `Clean`; symlinks resolved in the directory part only | `dsn.go:94-108` |
| Defaults added if absent: `_pragma=busy_timeout(5000)`, `_pragma=foreign_keys(1)`, `_txlock=immediate`. Presence is a prefix test on the lower-cased value. | `dsn.go:110-118,122-129` |
| Output: `file:` + path with `%`, `?`, `#` escaped + `?` + Go `url.Values.Encode()` (keys sorted, `(` becomes `%28`) | `dsn.go:119,133-136`; `dsn_test.go:42` |
| Idempotent | `dsn.go:42-44` |
| Open: create mode does `MkdirAll` and `rwc`; otherwise a missing file is `ErrDatabaseNotFound`, else `rw` | `dsn.go:170-183` |

**modernc-specific:** `_pragma`, `_txlock`, `_time_format` and similar are driver parameters. Rust must interpret the ones it supports itself (apply `busy_timeout` first, then the other `_pragma` values in order; map `_txlock` to the BEGIN mode) and decide what to do with the rest (D-R8). Byte-identical `NormalizeDSN` output needs a port of Go's query escaping; Windows path rules (`filepath.IsAbs`, `ToSlash`) need platform-tagged vectors.

### 1.8 Error categories for the JSON contract

Go has no typed errors on the migrate path; these categories are new and derived from the message sites.

| `category` | Go site | Extra fields |
|---|---|---|
| `dsn_invalid` | `dsn.go:56,72,80,83,87,90` | — |
| `database_not_found` | `dsn.go:182` | `path` |
| `migrations_dir` | `collect.go:33,70,74` | `path` |
| `migration_pair` | `collect.go:63,66` | `version`, `name`, `missing` |
| `out_of_order` | `migrate.go:56` | `head`, `migrations[]` |
| `empty_migration` | `migrate.go:265` | `file` |
| `validation` | `validate.go:66,349,365` | `file`, `line`, `what` |
| `directive` | `foreign_keys.go:40,49` | `file`, `line` |
| `lock` | `lock.go:48,55,57,61` | `path`, `cancelled` |
| `sql` | `migrate.go:284` | `version`, `direction`, `sqlite_code`, `sqlite_message` |
| `fk_violation` | `foreign_keys.go:106` | `file`, `violations[]`, `more` |
| `fk_toggle` | `foreign_keys.go:80,85,88,90` | — |
| `bookkeeping` | `migrate.go:33,289,294`; `provider.go:224`; `store.go:134` | `sqlite_code?` |
| `missing_files` | `migrate.go:108` | `version`, `name` |
| `cancelled`, `internal` | — | — |

- `sqlite_code` is the extended result-code name; use the table at `sqlite/errors.go:48-161`.
- `sqlite_message` is `sqlite3_errmsg` text. modernc adds a prefix and a numeric suffix (stripped at `errors.go:32`), so compare code exactly and message after normalization **(the prefix shape is inferred)**.
- **Exit code:** Go's `--json` mode returns exit 0 even when Up failed (`cli/migrate.go:86-94`, confirmed). Rust exits 1 with the JSON still on stdout (D-R4).

### 1.9 Other C-SQLite versus modernc risks

| Risk | Check |
|---|---|
| SQLite version (3.54.1 in Go) | Test asserts `sqlite_version()` equality or an allowlisted pair |
| Compile options (FTS5, JSON, math, DQS, default FK) | Diff `PRAGMA compile_options` from both engines against an allowlist file |
| Multi-statement exec semantics, NUL bytes, trailing garbage | Differential cases |
| Read transactions | Go uses a deferred read-only BEGIN (`provider.go:273-276`); Rust must not take a write lock in Status |
| No pool in Rust | One connection per operation; the Go pooled-connection FK leak cases reduce to "FK is on at the next operation" |

## 2. Architecture

### 2.1 Layout

A new Cargo workspace at `rs/`, separate from `peng-tui/` (which keeps its own lockfile and CI job).

| Crate | Contents | Dependencies |
|---|---|---|
| `peng-core` | Pure and byte-oriented: filename parse, sources, checksum, validator, directive, DSN, `applied_at` parse, error types | `sha2` only; no regex, no chrono |
| `peng-sqlite` | Lock, store, Up/Down/Status/Drift, FK-off | `peng-core`, `rusqlite` (bundled) |
| `peng-embed` | `embed_migrations!("dir")` proc-macro | `peng-core` |
| `peng-migrate` (bin) | JSON CLI | `peng-sqlite`, `serde_json`, hand-rolled args |
| `peng-node` | napi-rs cdylib | `peng-sqlite`, `napi` |
| `xtask` | Corpus runner glue, size check | — |

Reason for the `peng-core` split: the validator and DSN code can be fuzzed and mutation-tested without SQLite, and four agents can work in it without touching the engine.

### 2.2 Public API (frozen in R-0)

```rust
pub struct Migration { pub version: String, pub name: String,
    pub up: Cow<'static,[u8]>, pub down: Cow<'static,[u8]>,
    pub up_label: String, pub down_label: String }
pub trait MigrationSource { fn load(&self) -> Result<Vec<Migration>, Error>; }
pub struct DirSource(pub PathBuf);
pub struct StaticSource(pub &'static [EmbeddedMigration]);
pub struct MemorySource(pub Vec<Migration>);

pub struct Options { pub out_of_order: OutOfOrder, pub lock_timeout: Option<Duration>,
    pub cancel: Option<CancelToken>, pub base_dir: Option<PathBuf> }
pub struct Migrator { /* dsn, source, options */ }
impl Migrator {
    pub fn new(dsn: &str, source: impl MigrationSource + 'static, o: Options) -> Result<Self, Error>;
    pub fn up(&self) -> UpOutcome;            // { applied: Vec<MigrationId>, error: Option<Error> }
    pub fn down(&self) -> Result<Option<MigrationId>, Error>;
    pub fn status(&self) -> Result<Vec<MigrationStatus>, Error>;
    pub fn drift(&self) -> Result<DriftReport, Error>;
}
pub fn validate_migration_sql(label: &str, sql: &[u8]) -> Result<(), Error>;
pub fn normalize_dsn(dsn: &str, base_dir: Option<&Path>) -> Result<String, Error>;
```

`Error` carries `category`, `message` and the typed fields from 1.8. A `Store` trait stays `#[doc(hidden)]` as the seam for planted mutants, as `pg.WithStore` is in Go.

### 2.3 Recommendations

| Topic | Recommendation | Reason |
|---|---|---|
| Sync or async | Synchronous core. napi wraps each call in an `AsyncTask` on the libuv pool and returns a Promise. | SQLite and `flock` are blocking; tokio would cost size for nothing. |
| Cancellation | `CancelToken` checked in the lock retry loop and wired to `sqlite3_interrupt`. | Mirrors Go's `ctx`. |
| Embedded migrations | Three sources: directory; `embed_migrations!` using `include_bytes!` (exact bytes); `MemorySource`. | For Electron, the natural "embedded" form is migrations bundled in JS and passed to the add-on. |
| Labels for embedded files | `<version>_<name>.up.sql` in place of a path. | Go error messages carry file paths. |
| MSRV | Pin one exact stable release in `rs/rust-toolchain.toml`; MSRV equals the pin. At least 1.89 if `std::fs::File::try_lock` is used **(inferred)**. | `peng-tui` floats on `stable`; a pin makes agent runs reproducible. |
| Size discipline | `opt-level="z"`, LTO, `codegen-units=1`, `panic="abort"` for the bin, strip; dependency allowlist checked by the verifier. | The measured 1.2 MB floor is the budget anchor. |

### 2.4 CLI JSON contract (`peng-migrate`)

Usage: `peng-migrate <up|down|status|drift|validate|normalize-dsn|version> --dsn <dsn> --dir <path> [--base-dir <p>] [--out-of-order=error|warn] [--lock-timeout-ms N]`. Exactly one JSON object goes to stdout. Exit codes: 0 ok, 1 operation failed, 2 usage.

```json
{"schema":1,"command":"up","ok":false,
 "applied":[{"version":"001","name":"init"}],
 "error":{"category":"sql","message":"...","version":"002","name":"x",
          "direction":"up","sqlite_code":"SQLITE_ERROR","sqlite_message":"no such table: t"}}
```

- `status`: `migrations[]` with the Go field names `version, name, applied, applied_at, duration_ms, checksum_changed, out_of_order` (`cli/output.go:22-30`), plus `applied_checksum` and `current_checksum`.
- `down`: `reverted` is an object or `null` (`cli/migrate.go:249`).
- `drift`: `issues[]` and `count` (`cli/drift.go:77-86`).
- `version`: engine version, `sqlite_version`, `compile_options`.

A JSON Schema file is frozen in R-0. `pengoracle` (Go) implements the same schema.

### 2.5 napi surface

```ts
export interface MigrationInput { version: string; name: string; up: Buffer | string; down: Buffer | string }
export interface Options { dsn: string; dir?: string; migrations?: MigrationInput[];
  baseDir?: string; outOfOrder?: 'error' | 'warn'; lockTimeoutMs?: number }
export function up(o: Options, signal?: AbortSignal): Promise<UpResult>
export function down(o: Options, signal?: AbortSignal): Promise<DownResult>
export function status(o: Options): Promise<StatusResult>
export function drift(o: Options): Promise<DriftResult>
export function validate(label: string, sql: Buffer | string): ValidateResult
export function engineInfo(): { version: string; sqliteVersion: string; compileOptions: string[] }
```

Results have the same shapes as the CLI JSON. Operation failures resolve with `ok:false`; only misuse rejects. `index.d.ts` is frozen in R-0.

## 3. Decisions

| # | Decision | Recommendation | Human gate |
|---|---|---|---|
| D-R1 | SQLite library | `rusqlite` with `bundled`; pin `libsqlite3-sys` to the bundle closest to Go's 3.54.1 (option A); record both versions in the contract; SQLite upgrades are coordinated with modernc | **Decided 2026-12-10:** option A; wave 0 picks the exact release |
| D-R2 | Compile options | Feature parity: enable exactly what modernc's `PRAGMA compile_options` lists (FTS5, JSON, math, DQS and the rest), nothing more; the allowlist file is coordinator-owned and a test checks it | **Decided 2026-12-10:** parity |
| D-R3 | Lock primitive | `flock(2)` / `LockFileEx` through std, same sidecar, 50 ms retry, 0600 | No, if the wave 0 interop passes |
| D-R4 | CLI contract | Envelope of 2.4; exit 1 on failure, matching Go after PR #6 | **Decided 2026-12-10** |
| D-R5 | Message fidelity | Byte-identical for validator, directive, empty-file and collect messages. Category plus structured fields only for `sql`, `fk_violation`, `lock`. | **Decided 2026-12-10** |
| D-R6 | Go nondeterminism (duplicate versions, error order with several bad pairs) | Reject duplicate versions up front (`migration_pair`: "migrations V_a and V_b share version V …"); walk pairs in (version, name) order so the first error is the lowest key. Go changed in PR #6 | **Decided 2026-12-10; done in Go** |
| D-R7 | `42` versus `'42'` FK key | Same key: text that prints exactly like an integer or finite float encodes as that number (`'042'`, `' 42'`, `'42.0'`, `'1e3'` stay text). Go changed in PR #6 (`numericText`); corpus vectors `fk_encode` come from it | **Decided 2026-12-10; done in Go** |
| D-R8 | DSN parameters | Support `_pragma` and `_txlock`; ignore `_time_*` (the engine never reads time columns); reject other unknown `_` keys | **Decided 2026-12-10** |
| D-R9 | Non-UTF-8 migration bytes | Hash and lex as bytes; execute through the byte-length prepare API so behavior matches Go | No |
| D-R10 | Embedded design | Three sources as in 2.3 | No |
| D-R11 | Sync core, Promise napi | As in 2.3 | No |
| D-R12 | Targets | Linux x64/arm64 gnu, macOS x64/arm64, Windows x64 and arm64. No Linux musl. Go peng has no Windows release today. | **Decided 2026-12-10** |
| D-R13 | Size budgets | CLI at most 1.5 MB, `.node` at most 2.0 MB stripped per target | **Decided 2026-12-10;** revisit after wave 0 |
| D-R14 | Verifier | Extend the Go `verifytask`; do not write a second tool | No |
| D-R15 | Corpus authority | Go blesses the expectations; a corpus change needs a Go run proving it and coordinator ownership | No |
| D-R16 | In-process use next to another SQLite copy | Not needed: the app does not open the database with another SQLite library in the same process, so the add-on is the only copy. Revisit if that changes (risk 1) | **Decided 2026-12-10** |
| D-R17 | Go CLI JSON | Shape unchanged in this slice; only the exit code changed (PR #6). `pengoracle` is test-only | **Decided 2026-12-10** |

## 4. Task DAG

Branch `feat/rust-engine`. Coordinator-only files, enforced by `verifytask` ownership:

- Always: `.agents/**`, `.github/**`, `internal/tools/verifytask/**`, `rs/Cargo.toml`, `rs/Cargo.lock`, `rs/rust-toolchain.toml`, `rs/api/**`, `rs/deny.toml`, `rs/deps.allow`, `rs/mutants.allow`, `rs/size-budgets.toml`, `rs/sqlite-options.allow`, `docs/rust-*.md`, `go.mod`, `go.sum`, `.gitattributes`.
- Every crate's `Cargo.toml` and `build.rs`, `rs/.config/nextest.toml` and `rs/.cargo/mutants.toml` (C3): a worker that needs a dependency or feature asks.
- Every Go engine file (`sqlite/**`, `collect.go`, `internal/queries/**`). The Go engine is the oracle; no Rust task may edit it. Go changes go through a coordinator task like R-G and a G2 decision.
- Once merged: `corpus/**` (after R-c), `rs/peng-conformance/**` (after R-m), `internal/difftest/**` (after R-d), `rs/acceptance/**` (after R-t), `rs/node-shim/**` (after R-0).
- `corpus/divergences.yaml`, the ledger of accepted Go-versus-Rust differences (C1). Each entry: `{id, decision: D-Rn, cases: <glob>, path: <JSON path or surface>, go: <value>, rust: <value>}`. The harness fails on any difference not listed and on any entry that no longer fires. Every normalizer lives in `internal/difftest/normalize.go`, whose hash is in `corpus/MANIFEST`.

Workers implement the `Engine` trait; they never own the runner or the expectations that grade them (C3).

### Contract shape

```yaml
id: R-a3
title: Validator and directive in peng-core
owns:
  - "rs/peng-core/src/validate/**"
  - "rs/peng-core/src/directive.rs"
  - "rs/peng-core/tests/validate_unit_*.rs"   # unit tests only; the corpus runner is in peng-conformance
forbidden:
  - "corpus/**"
  - "rs/api/**"
  - "rs/peng-conformance/**"
  - "rs/**/Cargo.toml"
must_pass:
  - "cd rs && cargo fmt --check"
  - "cd rs && cargo clippy --workspace --all-targets --locked -- -D warnings"
  - "cd rs && cargo deny check"
cargo_test:                     # new: nextest with JUnit output, zero ignored
  - name: core
    dir: rs
    args: ["-p", "peng-core", "--locked"]
required_tests:
  - 'peng-conformance::vectors::validator$'
  - 'peng-conformance::vectors::directive$'
  - 'peng-core::validate::bom_is_whitespace$'
corpus_digest:                  # new: per-case digest of the actual result must equal Go's
  kinds: [validator, directive]
canary_mutants:                 # new: planted mutants for this module must all be caught
  - validator_skipped
  - bom_not_whitespace
  - directive_later_line
rust_api:                       # new: cargo public-api output must equal rs/api/<crate>.txt
  - peng-core
corpus_min:                     # new: counts may not fall
  vectors/validator: 120
mutants:                        # new: cargo-mutants on owned files; slow tier (wave level)
  paths: ["rs/peng-core/src/validate/**"]
  min_caught_pct: 90
fuzz_smoke:                     # new: fixed seed, fixed execution count
  proptest_seed: 0x5eed
  go_fuzz_execs: 200000
size_budget: {}                 # new: used by R-cli and R-n
deps_allow_file: rs/deps.allow  # new: cargo tree must be a subset
```

### Waves

Wave 2 is split (C2): the corpus and harness land first, so every later gate reads blessed expectations from base; `verifytask`'s "up to date with base" check forces the rebase.

| Wave | ID | Goal | Owns | Depends on | Key must_pass and required tests |
|---|---|---|---|---|---|
| 0 | R-G (coordinator) | Fix the three Go bugs that make the oracle wrong or nondeterministic (D-R6, D-R7, exit code). **Done: PR #6** | `collect.go`, `sqlite/foreign_keys_check.go`, `cli/migrate.go` and tests | — | `TestCollectMigrations_DuplicateVersionRejected`, `TestCollectMigrations_FirstErrorIsLowestKey`, `TestEncodeFKValues`, `TestUp_ForeignKeysOffAffinityChangeKeepsOrphanKey`, `TestUpJSON_FailureReturnsError`, `TestDownJSON_FailureReturnsError`; each failed on the old code |
| 0 | R-S0 (coordinator) | Spike: bundled SQLite version and options versus modernc; size per feature set; `flock` interop with a Go holder on Linux, macOS, Windows x64 and arm64; napi hello size | `rs/spike/**` (scripts committed so the numbers can be rerun); results into `docs/rust-engine-design-WIP.md` | — | Done when `rs/spike/run.sh` reproduces the G0 table on each OS; feeds D-R1's release pick and the D-R13 revisit |
| 0 | R-V0 (coordinator) | Extend `verifytask` (section 5.6) with self-tests, including a canary per new check that shows it can fail | `internal/tools/verifytask/**`, `.agents/**` | — | `go test ./internal/tools/verifytask/`; `TestVerify_<check>_Fails` for every new check |
| 1 | R-0 (coordinator) | Freeze: workspace skeleton, API of 2.2 with bodies returning `Error::internal("not implemented")`, JSON Schema, `index.d.ts`, corpus schema, `Engine` trait for runners, `rs/api/*.txt`, compat contract doc, `.gitattributes` (`corpus/** -text`), the Node shim (`rs/node-shim/`, about 30 lines exposing the 2.4 CLI over the add-on) | `rs/**`, `corpus/schema/**`, `docs/rust-*.md` | R-V0, G1 | workspace builds; `rust_api` snapshot exists |
| 1 | R-O | `pengoracle`: the Go engine behind the 2.4 contract, plus `--stdio` batch mode for `validate`, `directive`, `normalize-dsn`, `parse-applied-at`, `collect`, `fk-encode` | `internal/tools/pengoracle/**` | R-0, R-G | `TestOracle_SchemaValid`, `TestOracle_UpDownStatus`, `TestOracle_StdioBatch`; **`TestOracle_MatchesRealCLI`** (same inputs through `peng … --json` and the oracle: `applied`, status rows and error string byte-equal); **`TestOracle_ErrorSitesCovered`** (every error site in 1.8 hit by at least one case); no case may produce category `internal` (C5) |
| 2a | R-c | Corpus: port the in-scope Go conformance cases to data, add vectors (including a DATE-typed FK column, non-UTC `TZ`, DSN `_pragma` steps), write the Go runner, bless | `corpus/**`, `internal/corpus/**` | R-O | `TestCorpusGo/.+` passes with at least 40 scenarios and 400 vectors; scenario bodies base64 |
| 2a | R-d | Differential and interop harness (Go test package); self-checked oracle versus oracle; divergence ledger | `internal/difftest/**` | R-O | `TestDiff_SelfCheck`; `TestDiff_DetectsPlantedDivergence/<surface>` for each of JSON, bookkeeping, schema, header state, data, FK state, files; `TestDiff_LedgerUnlistedFails`, `TestDiff_LedgerStaleEntryFails`; builds the Rust binary at HEAD itself |
| 2a | R-t | Blind acceptance tests written outside the repo from `docs/rust-compat-contract.md` only; they drive any binary that implements 2.4 | delivered at the gate into `rs/acceptance/**` | decisions only | Must pass against `pengoracle` first |
| 2b | R-m | Rust corpus and vector runner (per-case digest output) and planted mutants as a `peng-mutant --mutant X` binary, proven against an oracle-backed `Engine` adapter before the Rust engine exists | `rs/peng-conformance/**` | R-O, R-0, R-c | `mutants_every_mutant_is_caught` with at least 15; Go and Rust digests equal on the oracle adapter |
| 2b | R-a1 | Filename parse, three sources, checksum, `applied_at` parse | `rs/peng-core/src/{source,checksum,timestamp}*` | R-0, R-c, R-m | digest parity for `filename`, `applied_at`, `checksum` |
| 2b | R-a2 | DSN normalize, path, open-mode decision | `rs/peng-core/src/dsn*` | R-0, R-c, R-m | digest parity for `dsn` (platform-tagged); `normalize_is_idempotent` |
| 2b | R-a3 | Validator and directive (Codex review) | see contract above | R-0, R-c, R-m | digest parity for `validator`, `directive`; canary mutants; fixed-seed fuzz smoke |
| 2b | R-a4 | Lock: path resolution, acquire, release | `rs/peng-sqlite/src/lock*`; the Go holder is provided by R-d (`internal/difftest/lockholder`) | R-0, R-d | `lock_cross_process_exclusion` and `lock_interops_with_go_holder` at 200 fixed iterations each; `lock_follows_symlinks` |
| 3 | R-b | Engine: store, Up, Down, Status, Drift, FK-off (Codex review) | `rs/peng-sqlite/src/**` except `lock*` | R-a1..a4 | digest parity on every scenario; `fk_off_rejects_swapped_orphan`, `fk_restored_after_failure`, `status_never_creates_database`, `temp_table_cannot_shadow_bookkeeping`, `fk_affinity_change_keeps_orphan_key` |
| 3 | R-e | `embed_migrations!` | `rs/peng-embed/**` | R-a1 | `embedded_checksum_equals_file_checksum` |
| 3 | R-cli | CLI binary, tested against a fake `Engine` | `rs/peng-migrate/**` | R-0 | schema validation of every output; exit codes; `version` reports the build's commit |
| 3 | R-f | Fuzz targets and the Go-driven differential fuzz | `rs/fuzz/**`, `internal/difftest/fuzz_*` (granted by the coordinator) | R-a3, R-O | fixed-count smoke with zero divergence; planted BOM mutant found within the count; layer D flags a known hole |
| 3 | **W3 gate (coordinator)** | Integration check on the wave 3 merge commit (C6) | — | R-b, R-cli | Differential, interop and blind suites against `peng-migrate` built at HEAD, debug and release; divergence ledger exact |
| 4 | R-n | napi add-on, Node tests, Electron smoke | `rs/peng-node/**` | R-b | Every suite (differential, interop, blind) through the Node shim; Electron smoke runs `up` in the main process, checks `engineInfo().sqliteVersion` equals the pin and `PRAGMA integrity_check`, Go `status` clean afterwards; `Promise.all([up, up])` serialized; AbortSignal cancel leaves no partial migration; at least 40 scenarios replayed (C7) |
| 4 | R-x | Run the full suites and the mutation run against the real engine; triage | read-only; files fix-forward tickets and proposed ledger entries | R-b, R-cli, R-d, R-t, W3 | section 5 thresholds; every proposed ledger entry approved by the coordinator and shown at G3 (C1) |
| 4 | R2 | Independent review (Codex) of the whole diff against the contract | read-only | all | Done when every finding is fixed or recorded as accepted with a reason in the G3 report |
| 5 | Ship (coordinator) | CI, size gates, release matrix, docs, CHANGELOG, final integrated contract | `.github/**`, docs | R2 | all required tests listed, as `.agents/tasks/W3.yaml` did |

## 5. Verification design

### 5.1 Go as the oracle: differential tests

- **Runner:** `internal/difftest` (Go). Engines are `pengoracle` and `peng-migrate`, located by `PENG_RS_BIN`; if unset, the test fails rather than skips.
- **Per case:** build one migrations directory and an optional seed database. Copy to two temp directories. Run the same command sequence on each. Compare.

| Compared | Normalization |
|---|---|
| JSON result | Drop `duration_ms`; `applied_at` must parse and be within the run window; replace temp roots with `$ROOT`; for the categories in D-R5, compare category and fields but not `message` |
| `peng_migrations` rows | `(version, name, checksum)` exact; `applied_at` format matched against the DDL default's shape |
| `sqlite_schema` | All rows `(type, name, tbl_name, sql)` exact, including the bookkeeping tables |
| Header state | `journal_mode`, `page_size`, `auto_vacuum`, `encoding`, `user_version`; `PRAGMA integrity_check` is `ok` |
| User data | Per-table ordered dump hash, with `typeof()` of every value |
| Connection state | A follow-up probe migration that would fail if FKs were left off; a probe that copies the connection pragmas a migration sees (`foreign_keys`, `recursive_triggers`, `trusted_schema`, `legacy_alter_table`, `synchronous`) into a table |
| Files | Directory listing: sidecar present, no stray files, database absent after Status on a fresh path |
| Process | A crash, hang past the deadline or non-JSON stdout is a divergence |

- **Inputs:** every corpus scenario, plus generated sequences (seeded PRNG: random valid migrations, injected failure at statement k, edited files, deleted files, out-of-order inserts, directive variants, orphan rows planted out of band).
- **Self-test:** `TestDiff_DetectsPlantedDivergence/<surface>` plants one divergence per compared row above and must fail on each.
- **Divergences:** any difference must match an entry in `corpus/divergences.yaml` (coordinator-owned); an unlisted difference or a stale entry fails. Normalizers live only in `internal/difftest/normalize.go`, hashed in `MANIFEST`.
- **Binary under test:** the harness builds `peng-migrate` from the worktree, or refuses a `PENG_RS_BIN` whose `version` does not report HEAD. Suites run against both the debug and release builds.
- **Crash recovery:** `Interop_KillMidMigration` SIGKILLs one engine mid-migration; the other must recover the hot journal, take the lock and report the right state.

### 5.2 Language-neutral corpus

```
corpus/
  schema/{vectors,scenario}.schema.json
  vectors/{validator,directive,filename,dsn,applied_at,checksum,fk_encode}/*.json
  scenarios/*.yaml
  MANIFEST            # sha256 of every file; coordinator-owned
```

- **Vector:** `{id, input_b64, platform?, expect:{ok}|{error:{category,line?,what?,message?}}}`.
- **Scenario:** ordered steps `write_migration`, `delete_file`, `edit_file`, `exec_out_of_band`, `up`, `down`, `status`, `drift`, `concurrent_up(n)`. Assertions: `applied`, `error.category`, `table_exists`, `query_int`, `bookkeeping_rows`, `database_absent`.
- **Sources for the cases:**
  - The 13 migration cases (`internal/conformance/cases_migrations.go:12-24`), 3 drift cases (`cases_drift.go:9-11`) and the concurrent-up case.
  - The engine-relevant Go unit and review tests: `sqlite/validate_test.go`, `sqlite/review_test.go:18-168`, `sqlite/foreign_keys_test.go:37-481`, `sqlite/dsn_test.go:12-103`, `sqlite/lock_test.go`.
  - The seven Codex findings in `docs/sqlite-delivery-report.md:65`.
- **Runners:** Go (`internal/corpus`, drives `*sqlite.Provider` in-process) and Rust (`rs/peng-conformance`, drives the `Engine` trait). Both emit a per-case digest: the case ID plus a hash of the actual result (accept or reject, category, line, message where D-R5 requires it, assertions). The verifier compares digests, not just ID sets, with zero exclusions.
- **Blessing:** expectations are only accepted when the Go runner passes on them. Rust tasks have `corpus/**` forbidden.
- **Line endings:** `.gitattributes` sets `corpus/** -text`; scenario bodies are base64 like vectors, so a Windows checkout cannot change bytes or break `MANIFEST`.
- **Promotion:** a minimized fuzz or differential failure becomes a corpus vector, added by the coordinator and blessed by Go.

**Planted mutants on the Rust side** (wrappers around `Engine` and `Store`, each with a `must_catch` case, as in `internal/conformance/mutants_test.go:22-33`):

| Mutant | Must be caught by |
|---|---|
| Store drops the migration insert | `up_again_is_noop` |
| List returns nothing | `status_applied_and_pending` |
| No lock | `concurrent_up` (200 fixed iterations; expected catch rate measured in R-m and recorded) |
| SQL and bookkeeping in separate transactions | the atomicity case |
| Up swallows errors | `failing_migration_leaves_nothing` |
| Validator skipped | `commit_in_migration_rejected` |
| BOM not treated as whitespace | `bom_commit_rejected` |
| FK check compares counts per table pair (the historical bug) | `fk_off_swapped_orphan` |
| FK check skipped | `fk_off_new_orphan` |
| FKs not restored | `fk_restored_for_next_migration` |
| Checksum over trimmed text | `checksum_covers_exact_bytes` |
| Numeric version ordering | `version_order_is_lexicographic` |
| Status creates the database | `status_missing_database` |
| Lock path ignores symlinks | `lock_follows_symlinks` |
| Directive accepted on a later line | `directive_later_line_rejected` |
| FK key quotes numeric text (the pre-PR #6 Go bug) | `fk_affinity_change_keeps_orphan_key` |
| Duplicate versions accepted | `duplicate_version_rejected` |
| CLI exits 0 on failure | `cli_exit_code_on_failure` |

The mutants ship as a `peng-mutant --mutant X` binary, so the blind suite and the interop suite must each kill a listed set too, not only the corpus.

### 5.3 Interop tests (one file, both directions)

| Test | Sequence |
|---|---|
| `Interop_GoThenRust` | Go applies 1..k; Rust `status` equals Go `status`; Rust applies k+1..n; Go `status` and `drift` are clean |
| `Interop_RustThenGo` | The reverse |
| `Interop_AlternatingUpDown` | Up and Down alternate between engines for 20 steps; final schema equals a single-engine run |
| `Interop_RealPengCLI` | The real `peng` binary (not the oracle) runs `status --json` and `up --json` on a Rust-created file |
| `Interop_FreshFileSchemaIdentical` | `sqlite_schema` after first touch is byte-identical whichever engine went first |
| `Interop_MixedConcurrentUp` | 4 Go and 4 Rust processes race on one file; each migration applied exactly once, no errors |
| `Interop_LockExclusion` | Go holds the sidecar, Rust blocks, and the reverse; through a symlinked path too |
| `Interop_ChecksumDrift` | Go applies, the file is edited, Rust reports `checksum_changed`; and the reverse |
| `Interop_FKOffAcrossEngines` | Orphans planted; a Go rebuild migration then a Rust one; both accept old orphans and reject new ones |

They run on Linux, macOS and Windows in CI.

### 5.4 Differential fuzzing of the validator

| Layer | Driver | Check |
|---|---|---|
| A | Go native fuzzing, `FuzzValidateDiff` in `internal/difftest` | In-process Go `ValidateMigrationSQL` versus Rust through a persistent `peng-migrate validate --stdio` child; compare accept/reject, line, `what`, full message. Also directive and `isEffectivelyEmpty`. |
| B | `cargo-fuzz` target on `peng-core` | No panics, no hangs; its corpus is replayed through layer A nightly so both coverage maps contribute |
| C | `proptest` in Rust | Token-soup generator over the dangerous alphabet (keywords, quotes, BOM, `\f`, `\v`, `;`, `.`, `CASE`, `END`, trigger heads); results batch-compared with `pengoracle --stdio` |
| D | Soundness against real SQLite | For each accepted input: run it inside `BEGIN IMMEDIATE` on a scratch database; if autocommit is back on afterwards, the validator has a hole. This tests the Go validator too; findings go to a human gate, are fixed in Go first, then added to the corpus. |

Seeds: every validator vector. Gates count executions, not minutes (process launch stalls on macOS distort time limits): a fixed execution count and fixed seeds per task touching the validator, random logged seeds nightly, zero divergences. Layer A must find a planted BOM mutant within the per-task count; layer D must flag a known hole. Failing inputs (`testdata/fuzz/**`, `proptest-regressions/**`) are copied into the evidence before `verifytask` removes its worktree. The `--stdio` protocol is length-prefixed, and a crash or hang of the child is a divergence.

### 5.5 Mutation testing

- `cargo mutants` per crate.
- Thresholds: `peng-core` at least 90% caught; `peng-sqlite` at least 80%; no surviving mutant in `validate/**`, `directive.rs`, the FK comparison module, or `lock*` without a coordinator-signed entry in `rs/mutants.allow`.
- Timeouts count as caught only if the corpus runner is in the test set.
- Per-task runs cover owned files in the slow tier; the full run is nightly and at the wave 4 gate.
- The percentage measures the agent's own tests, so it is supporting evidence. The gates are the planted mutants and the differential. Every `mutants.allow` entry is listed in the G3 report.

### 5.6 `verifytask` extensions (R-V0)

Keep everything it does now: contract from the base commit, fresh worktree, ownership, forbidden files, `must_pass`, evidence JSON.

| New check | Detail |
|---|---|
| `cargo_test` | `cargo nextest run` with JUnit output; parse test names; ignored count is `cargo nextest list` minus executed, and must be zero; `required_tests` regexes apply to `crate::path::name` |
| Rust weakening, counted base versus head as the Go regexes are (`internal/tools/verifytask/main.go:370-377`) | New `#[ignore`, `#[cfg(` on test items, `cfg_attr(…ignore`, `cfg!(`, `#[allow(`, `#[should_panic`, `#[mutants::skip]`, `todo!(`, `unimplemented!(`, `dbg!(`; nextest `retries` or `default-filter`; fewer `assert*!`, `panic!` or `prop_assert*!` in existing test files; removed `#[test]` functions; a test body starting with `return` |
| `unsafe` | New `unsafe` outside `rs/peng-node/**` and one named FFI module fails |
| `rust_api` | `cargo public-api` output must equal the frozen `rs/api/<crate>.txt` (needs a pinned nightly for rustdoc JSON, **inferred**); `apidiff_allow`-style escape for recorded decisions |
| `corpus_min` and `MANIFEST` | Case counts may not fall; file hashes must match unless the task owns `corpus/**` |
| Runner parity (`corpus_digest`) | The Go and Rust runners report identical per-case digests for the task's kinds; no case has category `internal` |
| `canary_mutants` | The named planted mutants are all caught |
| `fuzz_smoke` | Fixed-seed proptest and a fixed-count Go fuzz run; failing inputs saved to evidence |
| Tiers | Fast tier per task (target under 10 minutes): Go tests run only if a `*.go` file or `go.mod` changed. Slow tier per wave: `mutants`, `cargo deny` advisories (needs the network), full fuzz |
| Evidence | A digest of each merge's evidence JSON is committed under `.agents/evidence-digests/`, since `.agents/evidence/` is gitignored |
| `deps_allow_file` | `cargo tree` must be a subset of the allowlist; `cargo deny check` |
| `size_budget` | Release build of the named artifact for the host target, stripped size at or under budget |
| `mutants` | Threshold from the contract |
| Go side unchanged | Existing defaults still apply (`.agents/verify.yaml:23-53`), so a Rust task cannot break Go |

### 5.7 Blind acceptance tests (R-t)

- Written by an agent that sees only `docs/rust-compat-contract.md` and the JSON Schema; never the Go or Rust code.
- Black box: spawns a binary named by `PENG_ENGINE_BIN`, with a deadline per call.
- Gate: the suite must pass against `pengoracle` before it is pointed at Rust. A failure against the oracle is either a test bug or a contract bug; the coordinator decides which, and a contract bug goes to the human.
- At least one test per contract row in 1.1 to 1.8, with a table mapping each test to the wrong implementation it catches, as `internal/acceptance/README.md` does.
- Where the blind tests and a coordinator approval disagree, the contract wins (the lesson from the SQLite slice).

### 5.8 CI

| Job | Runners | Content |
|---|---|---|
| `rust-engine` | ubuntu | fmt, clippy `-D warnings`, nextest, `cargo deny`, public-api snapshot |
| `rust-engine-cross` | windows-latest, windows-11-arm, macos-latest, ubuntu-24.04-arm | nextest and the Rust corpus runner |
| `corpus-go` | ubuntu | Go corpus runner; runner parity check |
| `difftest` | ubuntu, macos, windows, windows-11-arm | Builds both binaries at HEAD; differential, interop, blind suites, debug and release |
| `fuzz-smoke` | ubuntu | Layers A to D, fixed execution counts and seeds |
| `size` | each release target, native | Stripped CLI and `.node` sizes against `rs/size-budgets.toml`; fail when over; post a table |
| `sqlite-parity` | ubuntu | `sqlite_version()` and `compile_options` diff against the allowlist |
| `napi-build` | Native runner per target, following `build-tui` (`.github/workflows/release.yml:105-135`): ubuntu-latest, ubuntu-24.04-arm, macos-14 (both architectures), windows-latest, windows-11-arm | Build the `.node`; `node --test`; the differential, interop and blind suites through the Node shim; Electron smoke loading the add-on from an unpacked asar path |
| nightly | ubuntu | Long fuzz with random logged seeds, full `cargo mutants`, 1000-case generated differential |

Existing jobs stay as they are. Release: per-target artifacts uploaded and reassembled the way `dist-tui` is (`release.yml:183-200`).

### 5.9 Coordinator checklist

Per task (fast tier, target under 10 minutes):

1. `go run ./internal/tools/verifytask --task <id> --base feat/rust-engine --head <sha>`: ownership, forbidden files, weakening regexes, fmt, clippy, `nextest --locked` with zero ignored, required tests, `rust_api`, the deps allowlist, Go tests only if Go files changed. Evidence digest committed.
2. Corpus: `MANIFEST` hashes unchanged; Go and Rust per-case digests equal for the task's kinds; no `internal` category.
3. Canary: the task's planted mutants are all caught.
4. R-a3 and R-f only: fixed-seed proptest and fixed-count fuzz smoke.
5. Codex review for the tasks listed in section 6; every finding fixed or recorded as accepted with a reason.

Per wave, on the merge commit:

1. Merge in dependency order; integrated `verifytask` with the coordinator contract.
2. Full corpus on both runners, digests equal.
3. From wave 3 (the W3 gate): differential, interop and blind suites against binaries built at HEAD, debug and release; the divergence ledger exact.
4. Slow tier: `cargo mutants` on changed crates, `cargo deny`, `sqlite-parity`, size check.
5. CI green on Linux, macOS, Windows x64 and Windows arm64.
6. All live workers told of any contract change.

At the end (G3):

1. Every suite through the CLI and through the Node shim on every release target.
2. Electron smoke.
3. All canaries green: each gate shown to fail on its planted defect.
4. Nightly fuzz and mutation runs clean for three consecutive nights.
5. The G3 report (section 6).

## 6. Coordination

Same model as the SQLite slice (`docs/sqlite-design-WIP.md:81-91`).

- One Orca run; one task per row in section 4; each worker in its own worktree branched from `feat/rust-engine`.
- Workers read `docs/rust-engine-design-WIP.md`, `docs/rust-compat-contract.md` and their `.agents/tasks/<id>.yaml`. Only the coordinator edits these.
- Progress: `orca orchestration task-update --note`. Questions: `orca orchestration ask`, then end the turn. A worker never changes a frozen interface or a corpus expectation; it asks.
- Finish: `worker_done` with commit SHA, branch, its own verifier output (informational) and anything unfinished.
- R-t runs in a workspace with no repository checkout.

**Human gates:**

| Gate | When | Decides |
|---|---|---|
| G0 | After R-S0 | The exact rusqlite release for D-R1 (option A decided); whether the D-R13 budgets hold under feature parity (D-R2 decided). Shown: the spike's table of SQLite version, compile-option diff and sizes per target |
| G1 | Before R-0 merges | The contract document. Shown as a decision table: each of D-R4 to D-R8 with a before and after example, not prose (all five decided 2026-12-10, so G1 confirms the wording) |
| G2 | Any fuzz layer D finding or oracle-versus-blind-test conflict | Whether Go changes |
| G3 | After wave 4 | Go or no-go. Shown: a generated one-page report with the divergence ledger, diffs of `mutants.allow`, `deps.allow`, `sqlite-options.allow` and `apidiff_allow`, canary results, suite counts per OS and artifact, the SQLite version pair, sizes against budget, and R2 findings |

**Independent Codex reviews:**

| Task | Reason |
|---|---|
| R-V0 | A hole in the verifier weakens every later check |
| R-O | The oracle must not reinterpret Go behavior |
| R-c | Fixtures that fail for the wrong reason (the conformance finding from the SQLite slice) |
| R-a3 | The BOM bug class |
| R-a4 | Symlink and Windows lock semantics |
| R-b | Four blockers were found in the equivalent Go task |
| R-n | `unsafe`, threading, cancellation |
| R2 | Whole diff against the contract |

## 7. Risks, open questions, effort

### Risks, ranked

1. **Two SQLite copies in one process.** *Resolved by D-R16:* the app does not open the database with another SQLite library in the same process. If that changes, POSIX advisory locks can be dropped when either copy closes a descriptor, which SQLite documents as a corruption path; the mitigation would then be "migrate and close first" and the CLI as fallback.
2. **SQLite version and compile-option drift** between modernc 3.54.1 and the rusqlite bundle: a migration valid in one engine fails in the other. Mitigation: D-R1, D-R2, the `sqlite-parity` job.
3. **Validator divergence** in byte-level corners. Mitigation: 5.4, the vectors, the mutation threshold.
4. **FK-off semantics**: the int-versus-text key question is settled and fixed in Go (D-R7, PR #6). Driver value typing remains: a DATE-typed FK column may come back as `time.Time` in Go (unverified). Mitigation: a corpus vector for it in R-c.
5. **Lock interop on Windows** (1-byte range versus whole file, share modes on open). Mitigation: the wave 0 spike and `Interop_LockExclusion` on Windows.
6. **Go behavior that is itself nondeterministic** (duplicate versions, error order). *Fixed in Go (D-R6, PR #6)* before the corpus is blessed.
7. **Size budget versus feature parity**: enabling FTS5 and the rest may push past 1.2 MB. Mitigation: measured at G0.
8. **`cargo public-api` needs nightly**; a toolchain bump can break the gate. Mitigation: pin the nightly used only for that tool.
9. **Local environment noise**: subprocess launch delays on macOS. Mitigation: deadlines on every spawned process; Linux CI as the clean signal.
10. **DSN port**: Go `url` escaping and Windows path rules. Mitigation: platform-tagged vectors generated by Go on each OS.

### Open questions

- Is the Go CLI expected to adopt the 2.4 envelope later? That affects how much of `pengoracle` becomes product code.
- Should the Rust engine expose `OutOfOrderWarn` at all, or only the default?
- Should Rust refuse to run when its SQLite is older than the version that last wrote the file? Go has no such check.

### Effort (rough; agent wall-clock with parallel workers, plus coordinator time)

| Wave | Parallel tasks | Wall-clock | Coordinator and human |
|---|---|---|---|
| 0 | 2 | 0.5–1 day | G0: about 1 hour of human time |
| 1 | 2 (sequential) | 1 day | G1: 1–2 hours; the contract document is the main cost |
| 2 | 8 | 1–1.5 days | 4 Codex reviews; corpus blessing |
| 3 | 4 | 1–1.5 days | R-b review and rework is the likely critical path |
| 4 | 3 | 1–2 days | Divergence triage; G2 as needed; G3 |
| 5 | 1 | 0.5–1 day | CI matrix debugging, especially Windows and napi |

Total: roughly 5–8 working days elapsed. The largest uncertainty is wave 4 triage, which depends on how many divergences the differential and fuzz layers find.

## Verification review (adopted 2026-12-10)

An independent Fable review of the verification design found seven gaps that would let wrong code merge. All are adopted:

| # | Gap | Where it landed |
|---|---|---|
| C1 | The task triaging divergences owned the harness expectations; accepted divergences had no file | `corpus/divergences.yaml` ledger and `normalize.go` are coordinator-owned (section 4); R-x is read-only; harness fails on unlisted or stale entries (5.1) |
| C2 | Wave 2 gates read a corpus written in the same wave | Wave split into 2a (R-c, R-d, R-t) and 2b (R-m, R-a1..a4) |
| C3 | Workers owned the runners grading them; parity compared only case IDs | Runners only in `rs/peng-conformance` (frozen after R-m); per-case digests (5.2, 5.6); crate manifests and tool configs coordinator-only |
| C4 | Go oracle fixes were notes, not tasks; D-R17 contradicted the exit-code fix | Task R-G in wave 0, done in PR #6; R-O depends on it; D-R17 revised |
| C5 | Nothing proved `pengoracle` matched Go | `TestOracle_MatchesRealCLI`, `TestOracle_ErrorSitesCovered`, `internal` category is a hard failure (R-O) |
| C6 | The real engine was first exercised end to end in wave 4 | W3 integration gate on the merge commit; binary built at HEAD; debug and release (5.1, 5.9) |
| C7 | The napi add-on was outside the differential | Node shim in R-0; every suite through it on every target (R-n, `napi-build`). The two-SQLite test was dropped after D-R16 |

The review's smaller improvements are folded in too: header-state and pragma comparison, crash recovery, `.gitattributes`, canaries per surface, extra weakening regexes, execution-count fuzzing with saved failures, fast and slow verifier tiers, committed evidence digests, concrete done-checks for R-S0, R-a4, R-n and R2, and the G1 and G3 formats.

## R-0 freeze notes (2026-12-10)

What R-0 froze differs from the plan text above in these ways; the frozen files win:

- **API freeze by construction instead of `rs/api/*.txt`.** Each crate's `lib.rs` facade (and `error.rs`, `types.rs`, `faults.rs` in `peng-core`) is coordinator-owned and forbidden to tasks; workers implement private modules with fixed `pub(crate)` signatures. A changed public signature cannot compile, so no `cargo public-api` snapshot (and no nightly toolchain) is needed.
- **Crates:** `peng-report` (JSON encoding shared by the CLI, the add-on and the runner) was added; `xtask` was dropped (the runner and the verifier cover it).
- **Formats:** scenarios are JSON, not YAML (`corpus/README.md`), so the Rust runner needs no YAML crate. Digest lines are `<kind>/<id> <ok|mismatch|internal> <sha256>` over a canonical encoding pinned by `corpus/schema/canonical-vectors.json`.
- **Planted mutants on the Rust side** are `peng-migrate --features faults` with `PENG_FAULT=<name>` (`peng_core::faults::Fault`, 19 faults), plus output-level `MutantEngine` wrappers for proving the runner before the engine exists. No separate `peng-mutant` binary.
- **`vectors --stdio`** in `peng-migrate` was written in R-0 (thin glue), so wave 2b is graded on digest parity before R-cli lands.
- **Contracts:** `.agents/tasks/R-*.yaml`; Go baseline required tests moved from the defaults to the Go-touching contracts (R-O, R-c, R-d).
- **API change from 2.2:** `Migrator::down` returns `DownOutcome { reverted, error }` (like `UpOutcome`); `MigrationSource::describe` names the source in messages.
- **Sequencing after the R-V0 Codex review:** R-cli runs in wave 2b (it needs only the facades) and merges before R-b, because R-b's scenario digests go through the CLI. An initial `corpus/MANIFEST` is committed in R-0 so tasks before R-c pass the MANIFEST check. R-n's conformance gate is the coordinator-owned `peng-conformance run --engine node:...`, not a task-owned script. Task `cargo_test` lists append to the defaults.
- **Accepted verifier risks (R-V0 review):** no OS sandbox for task code during verification, weakening counts are textual heuristics, and a task's required tests can be weak; mitigated by coordinator-owned grading (corpus digests against an independent Go runner, planted faults, the blind suite, the differential harness), coordinator review of every diff, and Codex reviews of R-a3, R-b, R-n and the whole PR.
