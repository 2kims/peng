# SQLite support: delivery report

SQLite support shipped in [#2](https://github.com/2kims/peng/pull/2), merged as `6f8e011` on 2026-12-10. This report covers what was built, how the work was split across AI agents and verified, what the checks caught, and the decisions still open.

- User docs: [sqlite.md](sqlite.md)
- Design decisions D1–D11: [sqlite-design-WIP.md](sqlite-design-WIP.md)
- Example project: [`examples/05-sqlite`](../examples/05-sqlite)

## What shipped

peng now supports SQLite as a second dialect. Migrations, SQL and Go seeds, drift, squash, schema dump/diff/preview/apply, `peng serve`, MCP and the TUI all work on it. The one exception is `adopt --mode=baseline`, which stays Postgres-only. The driver is pure Go (`modernc.org/sqlite`), so peng and the seed runner still build without cgo and for Windows.

| Area | Behavior |
|---|---|
| Transactions (D4) | Each migration runs in one transaction with its bookkeeping row. Files containing their own transaction control, `VACUUM`, or PRAGMAs that don't work inside a transaction are rejected before they run. |
| Foreign keys (D3) | Foreign keys are on by default. A first-line `-- peng:foreign_keys off` directive permits SQLite's table-rebuild procedure. The migration still fails if it introduces any new violation. |
| Locking (D2) | An OS file lock on `<db>.peng-lock`, resolved through symlinks. Go seeds can write while peng holds it. |
| DSNs (D6) | Normalized once, idempotent, and relative paths resolve against the project root. Read-only commands never create the database. Ad-hoc SQL runs on a throwaway connection. |

Size: 171 files changed, about 20,300 lines added. The SQLite packages account for 8,000 of them, and the test infrastructure (conformance suite, acceptance tests, baseline snapshots, verifier) for 6,100.

Postgres users also get these fixes:
- `schema preview` no longer leaks its scratch database on cancel.
- `schema preview --live-dsn` copies from the right database.
- Two `peng create` runs in the same second no longer collide on a version.
- MCP seed creation respects the project dialect.
- CI now actually runs the sqlc tests, which were silently skipping before.

## How the work was done

The work ran as five waves of parallel agents, coordinated through Orca (run `run_71387c50b6f6`, 18 tasks).

| Wave | Tasks | Content |
|---|---|---|
| 0 | V-0 | A task verifier, and golden snapshots of current Postgres behavior (init and scaffold trees, sqlc config, seed-runner dispatcher, MCP tool list, `/query` and `/info`). |
| 1 | P1-0 | Froze the dialect-neutral interfaces (`SQLRunner`, `Describer`, `Scratcher`, `BaselineWrapper`), the DSN normalizer, and the conformance harness. |
| 2 | P1-a–e, B1 | Server handlers, CLI wiring, the seed toolchain, the conformance suite, TUI rendering, and the SQLite schema model and dump, all built in parallel. |
| 3 | A, T | The SQLite core provider. Separately, acceptance tests written blind from the design by an agent that never saw the code. |
| 4 | B2, C | Schema diff/preview/apply/squash; the example project and end-to-end Go-seed tests. |
| 5 | coordinator | Docs, CI, release check, smoke test, PR, merge. |

Each task had a contract in `.agents/tasks/<id>.yaml` listing:
- the files it owns;
- forbidden files;
- commands that must pass;
- tests that must exist and pass.

Workers reported progress and questions through Orca. The coordinator merged each branch only after it passed both checks below.

## How it was verified

1. **Mechanical verifier** (`internal/tools/verifytask`).
   - It reads the contract from the base commit, so a task can't edit its own rules, and works in a fresh worktree.
   - It runs builds (including `CGO_ENABLED=0` and Windows), vet, golangci-lint, and the unit and integration tests with zero skips allowed.
   - It checks required tests, file ownership and apidiff, and rejects weakened tests: new skips, dropped assertions, removed tests, early returns.
2. **Independent review.** Codex reviewed P1-a, P1-b, P1-d and A, the parts most likely to go wrong.
3. **Conformance suite.** 47 dialect-neutral cases pass on both Postgres and SQLite with no exclusions. Its Postgres run is checked against 8 planted mutants, all caught.
4. **Blind acceptance tests.** 17 black-box tests in `internal/acceptance`, run against the built binary.
5. **Final integrated run.** 1063 tests passed with 0 skips, then all 8 CI jobs passed on the PR and on main. A goreleaser build of all four release targets, plus a smoke test of the macOS binary, also passed.

## What the checks caught

| Source | Findings |
|---|---|
| Codex reviews | More than 30 issues. In the SQLite core: a UTF-8 BOM hiding a `COMMIT` from the validator; `RunSQL` leaking session state (pragmas, open transactions) into the migration pool; `defer_foreign_keys=OFF` letting an orphan through; FK restoration racing cancellation; symlinked database names taking separate locks; a temp table shadowing bookkeeping. In the CLI: Postgres keyword DSNs being routed to SQLite, and double-escaped DSNs. In the conformance suite: rollback fixtures that failed at parse time, so they never exercised rollback. |
| Acceptance tests | The FK-off check compared violation counts per table pair, so swapping one orphan for another passed. It now compares by FK values. The coordinator had approved the shortcut earlier; the blind tests overruled that. |
| Workers | A baseline-snapshot flake, the same-second `peng create` collision, and MCP using the wrong seed template. |
| CI | A Windows-only test that deleted an open file, a flaky substring assertion, and a vuln job that was broken on main by a toolchain change. |

Two findings were accepted rather than fixed. Reading a WAL-mode database may recreate its `-wal` and `-shm` files, which is SQLite's own behavior. And `duration_ms` in `/query` now includes draining the result rows.

## Decisions confirmed after merge

These were made without a human gate and confirmed by the maintainer on 2026-12-10:

1. **Go version.** The minimum moves to Go 1.26, and CI and releases use Go 1.26.12. Go 1.25 is past end of life, and several stdlib vulnerabilities are fixed only in 1.26. This change is a follow-up PR.
2. **Pins.** `modernc.org/sqlite` (v1.59.0) and `gofrs/flock` (v0.13.0) had been held at the last versions supporting Go 1.25. The Go 1.26 change moves them to v1.64.0 and v0.13.2.
3. **API move.** `peng.Seed`, `SeedKind` and `DiscoverSeeds` stay in the root package, with the `pg` names kept as aliases.
4. **Missing database.** Ad-hoc SQL against a database that doesn't exist yet returns an error rather than an empty result.
5. **Command-line paths.** Relative `--live-dsn` and `--scratch-dsn` paths resolve from the working directory, not the project root.

## Lessons for the next multi-agent change

- **Check acceptance against the design, not the coordinator's approvals.** The blind tests found a bug that both the implementer and the coordinator had accepted.
- **Point a separate reviewer at the riskiest code.** The core-provider review found four blockers in code that had passed every mechanical check.
- **Expect local environment noise.** On this machine, macOS XProtect delays the launch of freshly built binaries, which shows up as subprocess timeouts under parallel test load. Every subprocess the tests launch now has a deadline, and the verifier reports package-level timeouts. Linux CI is the clean signal.
