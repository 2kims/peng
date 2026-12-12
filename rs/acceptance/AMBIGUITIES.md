# Ambiguities found while writing the suite from the contract

## Status (feat/rust-engine, after the R2 review)

Both engines pass all 392 tests. Each entry below was settled one of three ways:

- **The contract now says it.** These were revised after this file was written:
  - 7: an empty `--dsn` reaches the engine (`dsn_invalid`); an empty `--dir`/`--file` is a usage error (section 1).
  - 24: the empty check trims with Go `strings.TrimSpace` (5.5).
  - 26: `commit: …` is `sql` (5.5).
  - 30 and 34: the `defer_foreign_keys` WHAT is the remaining tokens concatenated (5.6).
  - 33 and 36: the directive is Go's RE2 regexp, and `off` ends the scan (5.7).
  - 40: `_pragma` order is busy_timeout first, then sorted by value (5.9).
  - 45: every other `_` key is rejected by both engines (5.9).
- **The suite's reading is what Go does.** Every "Tested: A/B" entry passes against the Go engine, which is the reference.
- **Not tested here, covered elsewhere.** The corpus vectors and scenarios pin the exact behavior, and the differential harness (`internal/difftest`) compares the engines byte for byte on generated sequences. This covers 9, 14, 15, 20, 22, 23, 28, 32, 37, 42 and 44.


Each entry: the contract section, the readings, and what the suite tests.
"Not tested" means no test depends on the choice.

## Section 1: command line

1. **`command` for an unknown command.** The usage JSON has `"command":"<cmd or empty>"`. Reading A: echo the unknown word (`"frobnicate"`). Reading B: `""` because there is no valid command. **Tested:** either is accepted. `""` is required when no command is given at all.
2. **Usage error JSON for `up` versus section 2.** Section 2 says `applied` is "present even when empty and even when `ok` is false". Section 1 gives the exit-2 JSON as exactly `{schema, command, ok, error}`. Reading A: section 1 wins, so there is no `applied`. Reading B: `up` always carries `applied: []`. **Tested:** A. Every exit-2 output must have exactly those four keys, and `error` exactly `{category, message}`. Note that the schema accepts both readings.
3. **A flag that belongs to another command** (`down --out-of-order warn`, `status --lock-timeout-ms 10`). Reading A: an unknown flag for this command, so a usage error. Reading B: accepted and ignored. **Tested:** A (exit 2).
4. **Bad flag values** (`--out-of-order sometimes`, `--lock-timeout-ms soon`). Reading A: a usage error (exit 2). Reading B: an operation failure (exit 1) or some default. **Tested:** A.
5. **A value that starts with `-`** (`--dir -mig`). "each flag takes exactly one value, given as the next argument" suggests the next argument is always the value. Reading B: treat it as a flag. **Tested:** A (the value is `-mig`).
6. **`vectors --stdio`.** This contradicts "each flag takes exactly one value", because `--stdio` takes none. **Not tested** beyond `vectors --stdio` itself, with nothing after it.
7. **An empty value (`--dsn ''`).** Reading A: the flag is present, so the DSN is invalid (`dsn_invalid`, `peng/sqlite: empty DSN`). Reading B: treated as a missing required flag (usage). **Tested:** A, on `status` and `normalize-dsn`.
8. **A flag given with no value at the end of the line** (`normalize-dsn --dsn`). The contract only lists unknown command or flag and missing required flag as usage errors. **Tested:** usage error (exit 2).

## Section 2: output envelope

9. **`drift` and `status` fields when `ok` is false.** It is not said whether `issues`/`count`/`migrations` are present. **Not tested.**
10. **`version.compile_options` "as `PRAGMA compile_options` returns them".** **Tested:** each entry has no `SQLITE_` prefix and matches `NAME` or `NAME=value`.

## Section 4: errors

11. **"Extra fields (present when known)".** Reading A: always present when the engine could know them. Reading B: optional. **Tested:** `path` on `lock` must equal the sidecar path. `path` on `migrations_dir` is checked only when present (an engine may not know which file failed). `more` must be `0` when nothing is beyond the 5 listed (reading B would allow it to be absent).
12. **`cancelled` on a lock timeout.** It may be `false` or absent. **Tested:** both are accepted, `true` is rejected.
13. **`internal` "never on the corpus".** **Tested:** no output in this suite may have category `internal`. The suite treats its own cases as corpus-like.
14. **`database_not_found`.** Status and drift treat a missing file as empty, and up/down create it, so no CLI path seems to produce it. **Not tested.**
15. **`cancelled`, `fk_toggle`.** There is no portable way to provoke them from the CLI. **Not tested.**
16. **Wrapping of `dsn_invalid` from status, drift and up.** Section 6 lists no wrapper for opening. Reading A: a bare message. Reading B: something like `open: …`. **Tested:** A, with the exact `peng/sqlite: empty DSN` from `status` and the no-path message from `drift`. Only the category is checked on `up`.
17. **An unreadable migration file.** "the directory or a file in it cannot be read" → `migrations_dir`. **Tested:** the category only, plus `path` ending in the file name if `path` is present.

## 5.1 Bookkeeping

18. **Only one of the two tables is missing** (`peng_seeds` dropped). "treat a missing table as nothing applied" is about each table. **Tested:** status still reads `peng_migrations` and does not recreate `peng_seeds`.
19. **Read-only operations and the lock sidecar.** "Status and drift take no lock" (5.8). **Tested:** they create no `.peng-lock` file.

## 5.2 Discovery

20. **A shared version and a missing file in the same version** (`1_a` with only an up file, and a complete `1_b`). Which error comes first is not defined. **Not tested.** Only clearly ordered combinations are tested.
21. **Does `status` list orphaned rows (applied rows with no files)?** Entries are "in the order of section 5.2", which is file discovery. **Tested:** status lists only migrations found on disk.
22. **`<dir>` in `missing_files` and `migrations_dir` messages: raw or cleaned?** **Tested:** only with a plain `mig`, where the two readings agree.

## 5.5 Running one body

23. **Does `validate` also run the empty check and the directive?** The table in section 3 lists the validator alone. **Not tested** through `validate`. Those checks are tested through `up`/`down` and through vectors.
24. **Which whitespace the empty check trims.** "trimming whitespace" may mean Go `TrimSpace` (including `\v`, `\f`) or ASCII space/tab/CR only. **Tested:** only space, tab and CR.
25. **A body that is only a BOM.** It is "not empty", but would SQLite run it? **Tested:** only that the error, if any, is not `empty_migration`. The same applies to a body that is only a block comment.
26. **The category of a failing `COMMIT` in the FK-off or plain path** (`commit: …`, for example a deferred FK violation). **Not tested.**

## 5.6 Validator

27. **Skipping the schema qualifier: "the second token is `.` and there are at least four tokens".** Reading A: count every token of the statement including `PRAGMA`, so `PRAGMA temp.synchronous` (4 tokens) is qualified and gives `PRAGMA synchronous`. Reading B: count the tokens after `PRAGMA`, so that statement has only 3, the name is `temp`, and it passes. **Tested:** A (`PRAGMA temp.synchronous` is rejected). Longer forms (`PRAGMA main.journal_mode = WAL`) are tested too, and both readings agree on them.
28. **"A word adjacent to `.` is not a keyword" for the first word of a statement** (`commit.x;`). **Not tested** at statement level. It is tested only inside trigger bodies: `t.case` does not open a CASE, and `end.x` does not close the trigger.
29. **A BOM straight after a word** (`COMMIT<BOM>;`). Words continue with bytes ≥ 0x80, so it is part of the word. Reading B: it is at a token boundary, so it is whitespace. **Tested:** A (the statement passes).
30. **Case of the `defer_foreign_keys` value** (`= YES`, `= On`). The table is introduced as "case-insensitively". **Tested:** case-insensitive acceptance. A value with no `= v`, or a quoted value (`= 'on'`), is **not tested**.
31. **Does an unclosed trigger body swallow the rest of the file?** Section 5.6 says "only an `END` at the start of a statement at nesting depth 0 closes the body". **Tested:** yes. A `COMMIT` after an unterminated `CREATE TRIGGER … BEGIN` passes.
32. **Do `:x`, `@x`, `$x` parameter tokens consume the following word?** It makes no difference to the tested outcome, because the first token is not a bare word either way.

## 5.7 Foreign-key directive

33. **Case of the directive value.** The line match is case-insensitive. Is `OFF` the value `off`, and is `ON` the value `on`? **Tested:** yes for both (`OFF` enables FK-off, `ON` is a no-op). Reading B would make them "unknown value" errors.
34. **`-- peng:foreign_keys=off`.** Following the grammar literally (word boundary, optional whitespace, a value of non-space characters), the value is `=off`, which gives `unknown value "=off"`. Reading B: `=` is a separator, so the value is `off`. **Tested:** A.
35. **The line number in directive errors when blank lines are skipped.** Reading A: the physical 1-based line. Reading B: the count of non-blank lines. **Tested:** A (for example line 4 for `SELECT 1;\n\n\n-- peng:foreign_keys off`).
36. **A later `-- peng:foreign_keys on` line** after the first line. Settled by the contract (5.7): `off` ends the scan, so nothing after a first-line `off` is examined (tested: a later `off` after a first-line `off` applies with FK-off); after `on`, scanning continues and a later match is the first-line error. A later line with an unknown value is **not tested** here; the directive vectors pin it.
37. **"Sorted by table, FK id, then encoded values".** Is that a string comparison of the encoded values, or comparison by the values themselves? **Tested:** only with single-digit integers, where the two agree.

## 5.8 Lock

38. **Holding the lock from Node.** Node has no `flock(2)`. **Tested:** the lock is held by a first engine `up` running a slow, calibrated recursive CTE. "Holding" is detected by the database file appearing, because the lock is taken before the database is opened. The contention tests assume SQLite's rollback journal lets `status`/`drift` read while that writer holds RESERVED.
39. **The lower bound of `--lock-timeout-ms`.** **Tested:** with 300 ms, the failing `up` takes at least 280 ms of wall time.

## 5.9 DSN

40. **Order of the added defaults relative to existing `_pragma` values.** Reading A: appended after the user's values (`url.Values.Add`), busy_timeout before foreign_keys. Reading B: prepended. **Tested:** A.
41. **Hex case of the escapes in the output path** (`%3F` vs `%3f`). **Tested:** upper case, as Go does.
42. **`<dsn>` in `DSN "<dsn>" has no database path`: the input verbatim, trimmed, or Go `%q`?** **Tested:** only with inputs where all three agree.
43. **`sqlite3://app.db` and `file://app.db`.** Stripping the prefix leaves the relative path `app.db`. Reading B: URL semantics, where `app.db` is a host. **Tested:** A for the `sqlite3://`/`sqlite://` forms. `file://` is tested only with an absolute path.
44. **The two in-memory messages.** Which DSNs share which message is not given. **Tested:** only that the message does not depend on the rest of the DSN within one kind (`:memory:` path forms; `mode=memory` forms; `vfs=memdb` forms).
45. **`_` parameters the Rust engine rejects.** That behaviour is engine-specific. **Not tested.**
46. **Is `?` inside a parameter value re-encoded as `%3F`?** **Tested:** yes (`x=1?2` → `x=1%3F2`), per `url.Values.Encode`.

## 5.10 Status and drift

47. **Head and orphaned rows.** "Head: the largest applied version" is read as including applied rows whose files are gone. **Tested:** a pending `5` below an orphaned applied `9` is out of order.

## Section 7: vectors

48. **The schema does not cover vector responses.** **Tested:** every line is one JSON object with a boolean `ok`. `ok: true` has no `error`. `ok: false` has an `error` that validates against `#/$defs/error`.
49. **What "cannot parse" covers.** **Tested:** invalid JSON, a JSON array, an unknown `kind` and invalid base64 each give a `usage` error, and the stream continues.
50. **Exit status at EOF.** It is not stated. **Tested:** 0.
51. **`{"match": false}`.** **Tested:** no `version`, `name` or `direction` keys on a non-match.
52. **The `id` echo on error responses** (for a request that parses). **Tested:** echoed, for an `applied_at` error. Not checked for unparseable lines, which have no id.
