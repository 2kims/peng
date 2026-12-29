# Language-neutral conformance corpus

Frozen format (R-0). Coordinator-owned once R-c lands: Rust tasks never edit
`corpus/**`. Behavior is defined by `docs/rust-compat-contract.md`; this
file defines how cases are written down, run and digested.

Two runners read this corpus and must agree case by case:

- Go: `internal/corpus` (R-c), driving the Go engine in process through
  the same classification `pengoracle` uses.
- Rust: `rs/peng-conformance` (R-m), driving any engine that implements
  the CLI contract (`peng-migrate`, `pengoracle`, the Node shim) through
  its `Engine` trait.

## Layout

```
corpus/
  schema/vectors.schema.json     JSON Schema of a vector file
  schema/scenario.schema.json    JSON Schema of a scenario file
  vectors/<kind>/<name>.json     one file per topic; kinds as in contract 7
  scenarios/<id>.json            one scenario per file
  divergences.yaml               accepted Go/Rust differences (coordinator)
  MANIFEST                       sha256 of every other file (coordinator)
```

`.gitattributes` marks `corpus/** -text`: bytes never change on checkout.
All file bodies and SQL inside cases are base64, so no case depends on
line endings or on JSON's handling of invalid UTF-8.

## Vector files

```json
{
  "kind": "validator",
  "cases": [
    {
      "id": "commit-after-comment",
      "platform": "any",
      "request": {"label": "m/1_a.up.sql", "input_b64": "LS0geApDT01NSVQ7"},
      "expect": {"ok": false, "error": {"category": "validation", "line": 2, "what": "COMMIT",
                 "message": "m/1_a.up.sql:2: COMMIT is not allowed in a migration: ..."}}
    }
  ]
}
```

- `id`: unique within the kind, `[a-z0-9][a-z0-9_.-]*`.
- `platform`: `any` (default), `unix` or `windows`. A runner skips cases for
  the other platform and prints them as skipped; they are not in its digest
  list.
- `request`: the request of contract section 7 without `kind` and `id`
  (the runner adds both).
- `setup` (optional): files the case needs, as a list of scenario steps
  restricted to `write`, `mkdir`, `symlink` and `chmod`, with paths
  relative to the **vector root**. Each kind's `vectors --stdio` process
  runs with its working directory set to a fresh empty temporary directory,
  the vector root; before sending the batch the runner performs every
  case's setup there. By convention a case's files live under `<id>/`.
  `setup` is never sent to the engine. Projection replaces the vector root
  with `$ROOT` as it does the case root for scenarios. Cases with `symlink`
  or `chmod` steps set `platform`.
- `expect`: the expected response, compared after projection (below) by
  **subset match**: every key in `expect` must be present in the projected
  actual response with an equal value; objects recurse, arrays must have
  the same length and match element by element. Keys the expectation
  leaves out are not compared but are still in the digest.

## Scenario files

```json
{
  "id": "up-applies-in-version-order",
  "description": "...",
  "platform": "any",
  "dsn": "sqlite:db/app.db",
  "dir": "m",
  "steps": [
    {"op": "write", "path": "m/1_a.up.sql", "body_b64": "Q1JFQVRFIFRBQkxFIHQoeCk7"},
    {"op": "write", "path": "m/1_a.down.sql", "body_b64": "RFJPUCBUQUJMRSB0Ow=="},
    {"op": "up", "expect": {"ok": true, "applied": [{"version": "1", "name": "a"}]}},
    {"op": "assert", "table_exists": "t"}
  ]
}
```

Each scenario runs in a fresh empty directory, the **case root**. Relative
paths in steps are relative to it. `dsn` (default `sqlite:db/app.db`) and
`dir` (default `m`) are passed to every engine step as
`--dsn <dsn> --dir <dir> --base-dir <case root>`, with the working
directory set to the case root.

Steps (`op`):

| op | Fields | Meaning |
|---|---|---|
| `write` | `path`, `body_b64` | create or overwrite a file (parent directories created) |
| `delete` | `path` | remove a file |
| `mkdir` | `path` | create a directory |
| `symlink` | `path`, `target` | create a symlink, parent directories created (unix scenarios only) |
| `chmod` | `path`, `mode` (octal string) | unix scenarios only |
| `exec_sql` | `sql_b64` | run SQL on the database out of band, through the runner's own SQLite connection (foreign keys on, no transaction added) |
| `up` | `out_of_order?` (`error`/`warn`), `require_dir?` (`true`), `newer?` (`error`/`warn`), `checksum_changed?` (`error`/`warn`), `atomic?` (`true`), `dev?` (`true`), `require_order?` (`true`), `expect` | engine command |
| `down` | `require_order?` (`true`), `expect` | engine command |
| `adopt` | `from_user_version?` (`true`), `through?` (string), `expect` | engine command: `adopt` with `--from-user-version` and/or `--through <through>` as given (neither, to test the usage error) |
| `status` | `require_dir?` (`true`), `require_order?` (`true`), `expect` | engine command |
| `drift` | `exit_code?` (`true`), `require_order?` (`true`), `expect` | engine command |

The optional fields of engine steps become flags after
`--base-dir <case root>`: `out_of_order` gives `--out-of-order <v>`, then
the switches `--require-dir`, `--atomic`, `--exit-code`, `--dev`,
`--require-order`, then
`--newer <v>` and `--checksum-changed <v>`, each only when its field is
present.
| `concurrent_up` | `n`, `expect_total_applied` | run `up` from `n` processes at once; the sum of `applied` lengths must equal `expect_total_applied` and every process must exit 0 |
| `hold_lock` | `ms` | start a lock holder on the database for `ms` milliseconds (the Go `lockholder` or the Rust runner's own); the next engine step runs while it is held |
| `assert` | one of the assertions below | |

`expect` on an engine step is matched like a vector's, against the
projected JSON result; `"exit": n` in `expect` also checks the exit status
(default: 0 when `expect.ok` is true, 1 when false).

Assertions:

| Field | Value | Passes when |
|---|---|---|
| `table_exists` | table name | `main.sqlite_schema` has a table of that name |
| `table_absent` | table name | it does not |
| `query_int` | `{"sql_b64", "equals"}` | the single integer the query returns equals `equals` |
| `bookkeeping_rows` | `[[version, name, checksum], …]` | `SELECT version, name, checksum FROM main.peng_migrations ORDER BY version` returns exactly these |
| `database_absent` | `true` | the database file does not exist (a stat failing with not-exist or not-a-directory counts as absent) |
| `file_exists` | path | the file exists |
| `foreign_keys_on_next_connection` | `true` | a fresh connection opened with the normalized DSN has `PRAGMA foreign_keys = 1` |

## Projection

Before matching and digesting, an engine's JSON result is projected:

1. Drop every `duration_ms` key.
2. Replace every `applied_at` value that parses as RFC 3339 with `"$TS"`;
   leave others as they are (so a wrong format still differs).
3. In every string, replace the case root or vector root (as given to the
   engine, and in its symlink-resolved form) with `$ROOT`; then, on
   Windows only, replace every `\` with `/` in every string. On Windows
   the runner applies the same backslash rule to every string value of
   the expectation (not to keys) before matching, so both sides are
   projected alike: escaped text such as Go `%q` escapes (`\"`, `\x00`,
   `\u2028`) and deliberate backslash labels (`C:\proj\...`) match on
   every platform. Raw separator differences between engines, and any `\`
   versus `/` difference on Windows, are left to the differential
   harness, which does not apply this rule.
4. In an `error` object whose category is not in the exact-message list
   (contract 4.1), drop `message`.
5. Drop the envelope's `schema` and `command` keys (checked separately
   against the JSON Schema).

## Runner rules

Both runners follow these, so their digests agree:

- Vectors: the runner sends `kind` and `id` (the case id); the engine echoes
  `id`, and it stays in the projected result. A DSN vector without
  `base_dir` resolves against the vector root.
- Every vector `expect` and every engine step's `expect` must contain `ok`;
  a scenario must contain at least one engine step or assertion. A case
  that breaks these rules fails as `mismatch` (it cannot pass by accident).
- Every engine envelope must have `schema` 1 and `command` equal to the
  step's op (`up`, `down`, `adopt`, `status`, `drift`); otherwise the step fails.
- Results that enter a scenario's digest list, in step order: each engine
  step's projected JSON (not its exit status, which the expectation checks);
  each assertion as `{"assert": <field>, "pass": bool}`; each
  `concurrent_up` as `{"assert": "concurrent_up", "pass": bool}`. Runner-side
  steps (`write`, `delete`, `mkdir`, `symlink`, `chmod`, `exec_sql`,
  `hold_lock`) contribute nothing.
- A failed expectation does not stop the scenario; it stops only when a
  runner-side step itself fails (outcome `mismatch`).
- Assertions open the database without creating it: if the file does not
  exist, `table_absent` and `database_absent` pass and the others fail.
  `exec_sql` opens the database creating the file but not its directory.

## Digests

For each case a runner prints one line:

```
<kind>/<id> <outcome> <sha256-hex>
```

- `<kind>` is the vector kind or `scenario`.
- `<outcome>` is `internal` when any engine response in the case has error
  category `internal` (always a failure, whatever the expectations say),
  else `ok` when every expectation matched, else `mismatch`.
- The hash is SHA-256 of the **canonical encoding** of the list of
  projected results (one per vector, or one per engine step and assertion
  of a scenario, in order; an assertion's result is `{"assert": <field>,
  "pass": bool}`).

Lines are sorted byte-wise. The verifier compares the Go and Rust lists:
same case IDs, same outcomes, same hashes.

Canonical encoding (both runners implement exactly this, not their JSON
library's default):

- `null`, `true`, `false`; integers in decimal without exponent or sign
  for zero; no floats occur.
- Strings in `"`: bytes 0x20–0x7E except `"` and `\` as themselves; `"`
  and `\` as `\"` and `\\`; every other code point as `\uXXXX` with
  lower-case hex (UTF-16 surrogate pairs above U+FFFF).
- Arrays `[a,b]`; objects `{"k":v,…}` with keys sorted by their UTF-8
  bytes. No whitespace anywhere.

## Blessing and promotion

An expectation is accepted only when the Go runner passes on it
(`go test ./internal/corpus -run TestCorpusGo`). New cases from fuzzing or
the differential harness are added by the coordinator and blessed the same
way. `MANIFEST` lists `sha256  path` for every file except itself, sorted
by path; `go run ./internal/tools/corpusmanifest` (R-c) rewrites it and
`-check` verifies it.
