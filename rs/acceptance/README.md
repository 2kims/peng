# peng blind acceptance suite

Black-box tests for any program that implements the command line of
`rust-compat-contract.md` (section 1). They were written from that document
and `peng-migrate.schema.json` only, without looking at any engine.

## Running

Node 22.5 or newer, no npm dependencies (`node:test`, `node:assert/strict`,
`node:sqlite`).

```sh
cd suite
PENG_BIN=/path/to/peng-migrate npm test
# or, without npm:
PENG_BIN=/path/to/peng-migrate node --experimental-sqlite --test
# an engine run through an interpreter:
PENG_BIN=node PENG_BIN_ARGS='["/path/to/cli.js"]' npm test
# one file, or tests whose name matches a pattern:
PENG_BIN=... node --experimental-sqlite --test validator.test.mjs
PENG_BIN=... node --experimental-sqlite --test --test-name-pattern='^5\.7 ' 
```

`--experimental-sqlite` is required on Node 22.5 to 22.12 for `node:sqlite`;
on 22.13+ it is accepted and harmless.

## Environment

| Variable | Meaning |
|---|---|
| `PENG_BIN` | **Required.** The engine executable. If unset, every test fails with a message saying so (none is skipped). |
| `PENG_BIN_ARGS` | Optional JSON array of arguments placed before the command, e.g. `["/path/cli.js"]` when `PENG_BIN` is `node`. |
| `PENG_SCHEMA` | Optional path to the JSON Schema; defaults to `schema/peng-migrate.schema.json` (a copy of the spec's schema). |
| `PENG_TEST_SLOW_ROWS` | Optional row count for the slow migration the lock tests use to hold the lock. By default it is calibrated to take about 6 s in Node's SQLite. Raise it if a lock test reports that the slow migration finished too early. |
| `PENG_KEEP_TMP` | Set to keep each test's temporary directory (default: removed after the test). |

## What every test does

Each test makes a fresh directory with `fs.mkdtempSync` under `os.tmpdir()`
(resolved with `realpath`, so expected paths match the engine's symlink
resolution), writes migration files, and runs the engine with
`child_process.spawnSync` (working directory = that directory, 30 s timeout).
For every command output, `lib/peng.mjs` checks:

- stdout is exactly one JSON object followed by `\n`, nothing else;
- it validates against the JSON Schema (`lib/schema.mjs` is a small validator
  for the keywords the schema uses; unknown keywords throw);
- `schema` is 1; exit 0 ⇔ `ok: true`; exit 1 ⇔ `ok: false` with a category
  other than `usage`; exit 2 ⇔ the usage JSON of section 1, exactly
  `{schema, command, ok, error: {category, message}}`;
- the category is never `internal` (section 4: never produced on the corpus).

`vectors --stdio` responses are not covered by the schema; each line is checked
to be one JSON object with a boolean `ok`, and every `error` object is validated
against the schema's `#/$defs/error`.

The database is inspected with `node:sqlite` (`sqlite_schema`, the
`peng_migrations` rows, user tables). Some tests plant data with it (an
orphan row with foreign keys off, a rewritten `applied_at`, an empty checksum).

## Files

| File | Contract sections |
|---|---|
| `cli.test.mjs` | 1 command line, flag forms, usage errors |
| `envelope.test.mjs` | 2 envelope and per-command fields, status optional fields, `applied_at` rendering |
| `errors.test.mjs` | 4 / 4.1 categories and fields (dsn_invalid, migrations_dir, bookkeeping, sql) |
| `bookkeeping.test.mjs` | 5.1 DDL text, rows, read-only operations, TEMP shadowing |
| `discovery.test.mjs` | 5.2 discovery, ordering, pairing errors, labels, head |
| `updown.test.mjs` | 5.3 up, 5.4 down, 5.5 one body, 6 wrapping |
| `validator.test.mjs` | 5.6 validator through `validate` and `up` |
| `fk.test.mjs` | 5.7 directive and FK-off runs |
| `lock.test.mjs` | 5.8 sidecar file and lock contention |
| `dsn.test.mjs` | 5.9 normalize-dsn and opening |
| `statusdrift.test.mjs` | 5.10 status and drift |
| `vectors.test.mjs` | 7 vectors over stdio (and the pure functions of 3) |
| `lib/peng.mjs` | harness: running the engine, checks, sandbox, expected messages |
| `lib/schema.mjs` | tiny JSON Schema validator |
| `AMBIGUITIES.md` | places where the spec allows more than one reading, and which one is tested |

## Lock tests

Node has no portable `flock(2)`, so the tests cannot hold the lock themselves.
Instead a first `up` runs a slow migration (a recursive CTE) and holds the
lock; the test waits until the database file exists (the lock is taken before
the database is opened, 5.8), then starts a second command. These tests take a
few seconds each. They rely on SQLite's rollback journal letting `status` read
while the slow writer holds a RESERVED lock.

## Limits

Not tested from the CLI, because there is no portable way to provoke them:
`database_not_found`, `cancelled`, `fk_toggle`, and Windows locking. Mode
checks (0600 / 0755) assume POSIX; the suite sets umask 022 for the engine.
Run as a non-root user (one test relies on an unreadable file).
