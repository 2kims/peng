# SQLite acceptance tests

Black-box tests written from docs/sqlite-design-WIP.md by an agent that did not see the implementation, then run against it at the acceptance gate. They drive the built `peng` binary as separate processes and check the database with database/sql.


Run with `go test -count=1 ./internal/acceptance/`. The suite has 17 top-level tests and 22 leaf cases. It builds one CGO-disabled CLI and gives each case its own temporary project and SQLite database. It requires no PostgreSQL instance, Docker, or sqlc executable.

`TestSQLiteGoSeedWritesUnderLock` runs `peng build` with `GOPROXY=off`. It requires the Go toolchain and a populated module cache for the SQLite seed-runner and its dependencies. A missing prerequisite fails the test with the build diagnostic. Each CLI invocation has a timeout.

| Decision | Test | Wrong implementation caught |
| --- | --- | --- |
| D1 | `TestSQLitePureGoDriver` | The CLI cannot build with CGO disabled, omits modernc SQLite, or links a driver version other than the contract pin. |
| D2 | `TestSQLiteConcurrentUp` | Concurrent callers report errors, execute a migration twice, omit a migration, or leave incomplete or duplicate bookkeeping. |
| D2, D5, D6 | `TestSQLiteGoSeedWritesUnderLock` | Peng holds a SQLite write lock across the seed, does not use the required sidecar, fails to serialize a concurrent `up`, hands the subprocess an unnormalized DSN, or applies the DSN pragmas to only one pooled connection. The seed writes through a second connection and must complete before the waiting operation succeeds. |
| D3 | `TestSQLiteDefaultForeignKeysCascade` | Default FK handling skips an `ON DELETE CASCADE` or removes rows unrelated to the deleted parent. |
| D3 | `TestSQLiteRebuildForeignKeyDirective` | FK checks stay enabled during the table rebuild, the directive works only on `up`, or a rebuild loses child rows. |
| D3 | `TestSQLiteRebuildRequiresFirstLineDirective/absent`, `/later_line` | Peng disables FKs without a directive or treats a directive on a later line as an opt-out. |
| D3 | `TestSQLiteDirectiveRejectsNewOrphan` | Peng skips the post-migration FK check or compares only the number of violations. Replacing one existing orphan with a new one must roll back even when the count stays the same. |
| D3 | `TestSQLiteDirectiveAllowsOldOrphanAndRestoresForeignKeys` | An existing orphan blocks an unrelated migration or disabled FK enforcement leaks into the next migration in the same process. |
| D4 | `TestSQLiteRejectsForbiddenStatements/commit`, `/begin_transaction`, `/foreign_keys_pragma`, `/vacuum` | The CLI accepts blocked transaction control or PRAGMAs, or leaves a schema change or a bookkeeping row after rejection. |
| D4 | `TestSQLiteAcceptsTriggerBody` | The validator rejects valid trigger bodies or mistakes keywords in string literals for SQL statements. It also catches statement splitting that leaves the trigger incomplete. |
| D4 | `TestSQLiteRollsBackMidFileFailure` | The runner commits DDL, DML on an existing table, or bookkeeping before a later statement in the same file fails. |
| D6 | `TestSQLiteFreshStatusAndRelativePath` | Status errors or creates a missing database, omits pending migrations, or `up` resolves the relative path against `.peng/` instead of the project root. |
| D6 | `TestSQLiteRejectsInMemoryDSN` | Config loading accepts `sqlite::memory:` or fails without explaining the in-memory restriction. |
| D7 | `TestSQLiteSchemaDumpDeterministicAndFiltered` | Repeated dumps change the SQL bytes, order objects incorrectly, omit user objects, or include `peng_` or `sqlite_` objects. |
| D8 | Conformance suite | Skipped here by the dispatch. |
| D9 | `TestSQLiteSQLSeedStatusAndForce` | SQL seeds run twice without force, fail to rerun with force, report the wrong status, lose or duplicate bookkeeping, or fail to expose a UTC applied timestamp. |
| D10 | `TestSQLiteAdoptRejectsBaseline/baseline`, `/auto` | The CLI allows explicit or automatic baseline adoption for SQLite or fails without explaining the dialect restriction. |
| D11 | Scaffold tests | Skipped here by the dispatch. The suite uses `peng init --dialect=sqlite` as setup. |
| Squash | `TestSQLiteSquashRoundTrip` | Mark-applied fails to replace the prior records with the baseline checksum, produces drift, mutates live data, or creates a baseline that loses schema objects or copies rows into a fresh database. |

## Contract interpretations

- D7 says “Schema dump = the `sql` column of `sqlite_schema` for user objects.” Both byte comparisons cover the SQL payload of the CLI snapshot. The standard snapshot header records the dump time and the migration head, which can differ between the original and squashed databases.
- D3 says a migration opts out “with a first-line directive” and the checker “fails only on violations that were not present before the migration.” The suite treats the first line literally and distinguishes violations by the offending row. The rebuild uses `ON DELETE RESTRICT` so the equivalent migration without the directive has a definite failure mode.
- D6 says “Relative paths resolve against the project root (the parent of `.peng/`).” The suite exercises the dispatch's explicit nested-directory CLI invocation using the default project config.
