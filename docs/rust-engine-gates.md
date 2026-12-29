# Rust engine: gate reports (G0–G3)

These are the gates of `docs/rust-engine-plan-WIP.md` section 6, for the
single PR that adds `rs/`. CI numbers below come from the PR's CI run on
commit 61b5776, where all 29 jobs passed. The local runs were on macOS x86_64, at the commit each
item names.

## G0: spike (rusqlite release, budgets)

`sh rs/spike/run.sh` reproduces this table; local output below.

| | Go (modernc v1.64.0) | Rust (rusqlite =0.43.0, libsqlite3-sys =0.40.0 bundled) |
|---|---|---|
| SQLite version | 3.54.1 | 3.54.1 |
| Compile options | same set, apart from the 8 build-specific entries in `rs/sqlite-options.allow` | same |
| Minimal binary, stripped (z, LTO) | — | 1,153,848 bytes |
| Sidecar lock interop | Go holds, Rust tries: busy | Rust holds, Go tries: busy |

The flags that bring rusqlite's SQLite to modernc's options are in
`rs/.cargo/config.toml` (`LIBSQLITE3_FLAGS`). The engine also checks
them at run time (`PRAGMA compile_options`). A crate outside `rs/` that
leaves them out fails at open with a message naming the variable
(review B1).

**Size budgets (D-R13): new limits accepted by the user on 2026-12-11.** The plan set 1.5 MB for
the CLI and 2.0 MB for the `.node`. Feature parity with modernc (D-R2)
does not fit in those:

| Artifact | Budget now | Measured in CI |
|---|---|---|
| `peng-migrate` (CLI) | 1,835,008 (1.75 MiB) | Linux x64 1,679,216 |
| `peng-node` | 2,621,440 (2.5 MiB) | Linux x64 2,170,192; Linux arm64 2,127,024; macOS arm64 1,745,008; Windows x64 1,975,296; Windows arm64 1,965,056 |

Locally (macOS x64): the CLI is 1,484,120 bytes and the add-on 1,870,472 bytes.

## G1: contract

The contract is `docs/rust-compat-contract.md`. D-R4 to D-R8 were
decided on 2026-12-10 and are unchanged. Since then the contract has been
clarified, never reversed, wherever the blind suite or a review found
wording that Go's behavior did not match. Each clarification states
what Go does. The list is in `rs/acceptance/AMBIGUITIES.md` ("Status").
The main ones:

- `_pragma` order;
- the bytes-not-text rule for bodies;
- error categories after `begin`, `commit` and cancellation;
- the RE2 semantics of the directive;
- `TrimSpace` in the empty check;
- the Windows backslash projection;
- usage rules for empty flag values;
- the read-write open of status and drift.

## G2: Go changes

The plan routes every Go change through this gate. This PR changes the
Go engine twice. Both are bugs the port found, and each has a test that
fails without the fix and a CHANGELOG entry:

- `d3cb5f7`: FK-off violation keys in DATE-typed columns showed the
  driver's time conversion instead of the stored text.
- `eb63690`: the WITHOUT ROWID FK-off check resolved the parent table's
  name case-sensitively. It also did not count rows when the parent was
  missing. Found by the review of R-b.

The three earlier Go fixes went in separately (#6). These two stay in
this PR: decided by the user on 2026-12-11.

## G3: go or no-go

### Suites, per OS and artifact (CI at 61b5776)

| Suite | Linux x64 | Linux arm64 | macOS arm64 | Windows x64 | Windows arm64 |
|---|---|---|---|---|---|
| Rust workspace (nextest) | 269/269 | 269/269 | 269/269 | 269/269 | 269/269 |
| Node add-on tests | 30/30 | 30/30 | 30/30 | 30/30 | 30/30 |
| Corpus through the CLI (`cmd`) | 615/615 | 615/615 | 615/615 | 542/542 | 542/542 |
| Corpus through the Node shim | 615/615 | 615/615 | 615/615 | 542/542 | 542/542 |
| Corpus, Go and Rust runners agree | 615 cases | — | 615 | 542 (Unix-only cases skipped) | — |
| Differential, debug and release | pass | — | pass | pass | — |
| Blind suite (`rs/acceptance`) | 392/392 | — | — | — | — |
| Go unit and integration, lint, vuln, apidiff | pass | — | — | — | — |

- **Windows case counts:** 542 is the 615 cases less the Unix-only ones.
- **Windows DSN differential:** it found that Go expands 8.3 short names
  (`RUNNER~1`) when it normalizes a DSN, and Rust did not. Fixed in 7952369.
- **macOS x64:** GitHub has no Intel macOS runners left, so it was
  tested locally only. That covers every suite above, plus the Electron
  smoke test.
- **Electron smoke** (`rs/peng-node/electron-smoke`): passes on Electron
  45.7.0 (Node 24.23, darwin-x64). The bundle applied 3 migrations,
  SQLite was 3.54.1, the integrity and quick checks passed, drift was
  clean, and a second `up` applied nothing.

### Canaries: every gate fails on its planted defect

- **18 of 18 planted faults caught** (`peng-conformance mutants --faults all`).
  - 615 cases ran for the baseline, with none failing.
  - Each fault fails at least one case (CI acceptance job).
- **Output mutants:** 7 of 7 caught (`output-mutants`).
- **Verifier canaries:** 9 of 9 (`verifytask --task R-b`).

### Divergence ledger (`corpus/divergences.yaml`)

All 6 entries are compile-option reports from `version`. Each is
decision D-R2: the same SQLite, built by a different compiler.

| Entry | Platforms | Note |
|---|---|---|
| compile-options-compiler | all | optional: same compiler name on some machines |
| compile-options-mutex | darwin, windows | |
| compile-options-disable-intrinsic | all | |
| compile-options-have-isnan | all | |
| compile-options-omit-load-extension | all | |
| compile-options-atomic-intrinsics | all | optional: MSVC only |

There is one known behavior difference on Windows, recorded in contract
5.9. Opening a directory as the database gives
`SQLITE_CANTOPEN_ISDIR` from Rust (the win32 VFS) and `SQLITE_CANTOPEN`
from Go. The category and message are the same.

### Allow-list diffs against main

Every list is new in this PR.

| File | Entries |
|---|---|
| `rs/deps.allow` | 37 |
| `rs/deps-node.allow` | 53 |
| `rs/deps-conformance.allow` | 38 |
| `rs/sqlite-options.allow` | 8 |
| `rs/mutants.allow` | 0 (no accepted survivors) |
| apidiff | no allow file; CI runs apidiff against main with `-incompatible`, and it reports nothing |

### Mutation testing

- The per-task slow tiers passed, for example R-a4 with 16 of 16
  mutants caught.
- **First nightly run** (`rust-nightly.yml` on this PR, at 0d4a0f2;
  `cargo mutants` on `peng-core` and `peng-sqlite`, 1,754 mutants in
  8 shards):
  - 6 shards finished: 1,107 caught, 28 timed out, 48 unviable,
    **131 missed**. The list is in `.agents/mutants-missed-nightly1.txt`.
  - 2 shards were cancelled about 50 minutes in, with no log. A disk-space
    step has since been added.
  - The misses are mostly paths that only other crates' tests or Windows
    exercise:
    - `dsn/gopath.rs`, 49: symlink walking and `toNorm`;
    - `peng-sqlite` `conn.rs` `code_name`, 31: one per extended result code;
    - `ffi.rs`, 15: busy-wait arithmetic and offsets;
    - `source.rs`, 11: the Windows path helpers;
    - `gofmt.rs`, 7, and a few others.
  - Fixed so far: the `error.rs` and `dsn.rs` misses (a targeted rerun
    catches all 16 viable mutants).
  - Task R-mt (14f24c0) wrote tests for the rest, with expected values from
    Go 1.26, Go's resultCodeNames, SQLite and modernc. Targeted
    `cargo mutants` runs confirm they catch every mutant that a test can
    catch.
  - The 41 that remain are in `rs/mutants.allow`, each with a reason:
    - equivalent mutants;
    - `cfg(windows)` code, covered by the Windows differential;
    - paths SQLite's API guarantees cannot be taken.
  - The nightly check matches entries as `verifytask` does, ignoring line
    and column. It treats timeouts as detections, as cargo-mutants does.
- **Fuzz job** of the same run:
  - It failed on proptest's fixed limit of 1,024 rejected cases, at 2M
    cases. That was a test configuration problem, not a validator
    finding. The limit now scales with the case count, and that seed
    passes at 2M cases.
  - Its later steps (30-minute Go-driven fuzz, 2,000 differential
    sequences) did not run in CI. They were run locally on macOS x64 with
    the same seed (202612111), and both passed:
    - the differential: 2,000 release-build sequences in 83 minutes, the
      ledger exact;
    - the Go-driven fuzz: 20 minutes, 9.0 million executions, no
      difference.

- **Runs two and three** (a38968a and 0148968) found the rest:
  - Shards 5 and 6 had been lost to runner shutdowns, not to disk space.
    Some mutants stop a loop advancing while it appends to a buffer, and
    the test then allocates until the runner dies, before cargo-mutants'
    timeout. Test processes are now capped at 8 GiB of address space, so
    the allocation fails and the mutant is caught.
  - Shard 6, now completing, found 11 `peng-sqlite` misses in `lib.rs` and
    `conn.rs`. New tests catch 5. Four are equivalent or `cfg(not(unix))`
    and are allowed. Two are `fmt::Debug` impls, which the exclusion was
    meant to skip.
  - Shard 0 found a mutant of a planted-fault guard in `fkenc.rs`. It is
    excluded with the other `faults::active` mutants.
- **Clean run** at 46bd391 (run 48802782484), every job passing:
  - `cargo mutants`: 1,749 mutants, 1,584 caught, 58 timed out, 62
    unviable. The 45 missed are all in `rs/mutants.allow`.
  - token soup at 2M cases;
  - Go-driven differential fuzz for 30 minutes, 5.15 million executions;
  - 2,000 differential sequences, release build.

### Final review

A whole-PR review on 2026-12-11 found two bugs (f8d2ddb):

- **DSN paths that are not UTF-8:**
  - On Unix, Rust opened and locked a lossily renamed path where Go uses
    the raw bytes. So on the same DSN, the engines could migrate
    different files without excluding each other.
  - The engine now opens, creates and locks the path by its bytes.
    Reports replace bad bytes as Go does (contract 5.9).
  - A Linux run of the new test fails without the fix.
- **In-memory and hand-built embedded migration ids:**
  - These sources accepted ids like `v2`, which no file name can hold.
    Once recorded, such an id sorts above every numeric version and blocks
    later migrations in both engines.
  - They are now rejected (`migration_pair`) before any migration runs
    (contract 5.2).

A second review of the fixes found two more, also fixed:

- lock and open messages converted bad bytes Rust's way;
- Windows did not convert paths as Go does.

The nightly then found mutants of the new public functions that only
`peng-sqlite` exercised (a138dbf adds `peng-core` tests), and one
equivalent mutant (allowed). All 38 checks pass at a138dbf.

A second review pass, which also reported bugs that predate the PR,
found six more, all fixed:

- A cancelled operation reported the version, name, direction and SQLite
  fields of the error it replaced. Go reports only the category and the
  message (contract 4).
- `validate --file` on an unreadable file was a usage error (exit 2). Go
  reports `migrations_dir` with `path` (exit 1). The CLI and the Node shim
  now match Go.
- `embed_migrations!` needs `peng-core` as a direct dependency. This is now
  documented.
- **Validator, Go and Rust (pre-existing):**
  - Unicode case folding let `caſe` open a CASE inside a trigger body, so a
    later `COMMIT` went unchecked. On `up` it ended peng's transaction and
    left a failed migration recorded as applied.
  - Structure keywords now fold ASCII-only, as SQLite does (R-v2).
  - There are 13 new vectors, and Go and Rust agree on all 188 validator
    cases.
- **FK-off check, Go and Rust (pre-existing in Go):**
  - A child table with its own `rowid` column was read by that column
    instead of the real rowid, which failed the migration. The check now
    uses the first of `rowid`, `_rowid_` and `oid` the table leaves free.
  - In Rust, table and column names that are not UTF-8 were mangled. They
    are now kept as bytes, through a small byte-level query wrapper in
    `ffi.rs` (R-fk2).
  - There are two new corpus scenarios.

A third pass found one more, pre-existing in Go and copied into Rust.
The FK-off check read foreign-key and primary-key definitions with an
unqualified `pragma_foreign_key_list`/`pragma_table_info`, which looks
in TEMP first. So a TEMP table named like a main table replaced it. Both
engines now read from `main`. There are tests in both engines and two
corpus scenarios; the Go-vs-Rust digests are equal on all 86 scenarios.

### After merge (accepted by the user on 2026-12-11)

**Three consecutive clean nightly fuzz and mutation runs.** The
workflow is in this PR, but scheduled workflows run only from the
default branch. So the first night can only be after merge. Each night:

- 2M token-soup cases with a new seed;
- 30 minutes of Go-driven differential fuzzing;
- 2,000 generated differential sequences;
- `cargo mutants`.

**Met on 2026-12-14.** Three consecutive scheduled `rust-nightly` runs on
`main` passed every job: fuzzing and all 8 mutation shards, with no
missed mutant outside `rs/mutants.allow`.

| Run | Date (UTC) | Commit on `main` |
|---|---|---|
| 49007497503 | 2026-12-12 | 984c902 (this PR's merge) |
| 49141038072 | 2026-12-13 | 02743c5 (#19's merge) |
| 49367665171 | 2026-12-14 | 02743c5 |

GitHub started each 03:17 UTC run 14 to 16 hours late; none was skipped.

### R2 review findings

| Finding | Resolution |
|---|---|
| B1 crates outside `rs/` get default SQLite flags | Fixed: run-time compile-options check at open and in `Migrator::new`; outside-crate test; docs |
| B2 macos-13/14 runners unavailable | Fixed: `macos-latest`; macOS x64 is tested locally (above) |
| B3 add-on over budget | Budget raised to 2.5 MiB; see G0 (needs your decision) |
| B4 stale mutex ledger entry on Linux | Fixed: ledger `platforms`, plus `optional` entries |
| B5 Windows backslash projection corrupts escapes | Fixed: the projection applies to expectations too, in both runners; tests |
| B6 Rust tests fail on Windows | Fixed: `\\?\` paths, contract kept LF, toolchain pinned in the outside-build test |
| S1 tagged Go not vetted or linted | Fixed: CI lints and vets with `pengoracle,difftest_rust` |
| S2 no Windows DSN cases | Fixed: `TestGoVsRust_NormalizeDSNPaths` compares the engines on drive, UNC, `\\?\`, rooted and drive-relative forms. It found the 8.3 short-name difference, fixed in 7952369 |
| S3 apidiff not in CI | Fixed |
| S4 sed fault scrape | Fixed: `--faults all` |
| N1, N2, N3, N5 | Fixed |
| N4 spike ignores options that the differential compares | Accepted: the spike measures, and the differential is the gate |
| N6 `duration_ms` checked only by the schema | Accepted: timings cannot be compared across engines |

The other reviews were all fixed or ruled on in their task reports:

- Codex on R-a3 and R-n;
- Claude on R-b, because Codex's filter refused the engine diff.

Both differences R-d found are settled. The compile options are in the
ledger. The hot journal was fixed by the read-write open.
