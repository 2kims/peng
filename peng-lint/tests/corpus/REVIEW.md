# Real-world corpus review

`tests/corpus.rs` runs peng-lint on the public projects in `projects.toml`
at pinned commits and compares the findings with `expected/<name>.txt`. Every
finding in `expected/` has been read against the migration it points at, and
every false positive became a fix plus a regression test. Read the findings
again whenever a change re-blesses `expected/`, and record what changed here.

    PENG_LINT_CORPUS=<cache dir> cargo test --test corpus -- --nocapture
    PENG_LINT_ORACLE_SQL="$(cat <cache dir>/oracle-dirs)" cargo test --bin peng-lint oracle -- --nocapture

The second command runs the grammar oracle (`src/sqlite/oracle_tests.rs`)
over the same SQLite files. On the current pins it compares 1438 statements
and finds no disagreements. It skips 27 statements that SQLite itself rejects,
some of them on purpose in sqlc's test data.

## What the expected findings are

74 findings over 9 projects (memos has none). They fall into these kinds,
all true positives for the rule that reports them:

| Rule | Count | What was checked |
|---|---|---|
| `sqlite-foreign-key-without-index` | 39 | The child column has no index that starts with it in the final schema, so deleting or updating a parent row scans the child table. |
| `ban-drop-table` | 18 | A table that shipped in an earlier migration is dropped. Several are drop-and-recreate (atuin-octavo 0003, vaultwarden `sso_nonce`); the data is lost all the same. Drops of tables created in the same file or in the paired up migration are not reported. |
| `renaming-column` | 11 | A shipped column is renamed, which breaks running code that still reads the old name. |
| `ban-drop-column` | 3 | A shipped column is dropped. |
| `syntax-error` | 1 | atuin-scripts `20250402170430_unique_names.down.sql` uses MySQL's `DROP INDEX … ON …`, which SQLite rejects: this down migration cannot run. |
| `sqlite-table-rebuild-with-foreign-keys-on` | 1 | shiori `0003_uniq_id.up.sql` rebuilds a table that other tables reference while sqlite's foreign keys are on, so `DROP TABLE` cascades or fails. |
| `sqlite-vacuum-in-migration` | 1 | atuin `0012_vacuum.sql` runs `VACUUM` in a migration of its own, outside a transaction (`-- no-transaction`), as it must. It still locks the whole database while it copies it, which is what the rule reports; for a local single-user database that can be the right call, and the project would turn the rule off. |

## False positives found, and how they were fixed

Each one has a regression test in `src/sqlite/tests.rs` or `tests/cli.rs`.

- **Diesel layout** (`<version>_<name>/up.sql` and `down.sql`): read as one
  migration, so each down is paired with its up.
- **A down that undoes its up**: dropping a table or column, or renaming a
  column back, which the paired up (or the goose `Up` section of the same
  file) created or renamed, is not a breaking change. 28 findings in vaultwarden diesel
  downs and 10 in owncast and pocket-id goose `Down` sections.
- **Column swap**: rename `c` to `c_old`, add `c` again with a new type, copy,
  drop `c_old`. uptime-kuma does this in `patch-fix-kafka-producer-booleans`
  and `patch-notification-config`, and atuin in `0011_binary_uuids`. The
  rename keeps the name, and the dropped column never shipped under its new
  name.
- **Rename-away rebuild** (`RENAME x TO x_old`, `CREATE x`, copy,
  `DROP x_old`): treated as a rebuild of a shipped table, not as a new table.
- **Transaction markers**: sqlx `-- no-transaction`, goose
  `-- +goose NO TRANSACTION` and dbmate `transaction:false` mark files that
  run outside a transaction.
- **`DROP TABLE` of a table that does not exist** in the replayed schema is
  not a replay failure.
- **Foreign keys off**: vaultwarden runs migrations with foreign keys off
  (`foreign_keys = "off"` in its config here).
- **sqlc**: unnamed DDL in query files and files with only named queries,
  and queries against attached in-memory databases.

## Kept on purpose

- `DROP TABLE IF EXISTS` of tables that may hold data (uptime-kuma
  `patch-maintenance-table2`) is still a drop.
- Old migrations are reported like new ones, as squawk does. A project lints
  only what changed with `--since`.
