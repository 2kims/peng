# Running peng as an install or upgrade step

This page is for apps that run the Rust engine's `peng-migrate` (or peng-node) from an installer, an updater, or at first launch, before the app opens its SQLite database. The [CLI reference](rust-engine.md) and the [contract](rust-compat-contract.md) define each behaviour; this page says which ones matter at install time.

A typical step:

```sh
peng-migrate adopt --dsn "sqlite:$DB" --dir "$MIGRATIONS" --from-user-version --lock-timeout-ms 30000 &&
peng-migrate up    --dsn "sqlite:$DB" --dir "$MIGRATIONS" --lock-timeout-ms 30000 \
  --require-dir --newer error --checksum-changed error --atomic --progress
```

Then read the JSON on stdout. `ok` and the exit status (0 success, 1 failure, 2 usage) are the result. With `--progress`, stderr carries one JSON event per line for a progress display.

## 1. Always pass `--lock-timeout-ms`

With no timeout, `up` waits for the peng lock forever (contract §1). An installer must not hang because another copy of itself, or a stuck earlier run, holds the lock. When the timeout expires, the result is category `lock`.

## 2. The peng lock doesn't cover the app

The lock (a sidecar file, see 4) serializes peng processes only. It doesn't stop the app, or anything else, from writing the database. Run the step **before** the app opens the database, or stop the app first.

If the app holds a write transaction while `up` runs, `up` waits SQLite's 5 s busy timeout, then fails with `sqlite_code` `SQLITE_BUSY`, not category `lock`. The category depends on where it waited: `bookkeeping` (`ensure tables: database is locked`) on a database peng hasn't set up yet, `sql` (`apply <version>_<name>: begin tx: database is locked`) on one it already manages. Treat `lock`, and any error with `sqlite_code` `SQLITE_BUSY`, as "someone else is using the database: retry later".

## 3. Stopping a run

Send **SIGINT or SIGTERM** (on Windows, Ctrl-C or Ctrl-Break). The running migration stops and rolls back, the JSON is still written (`cancelled`), and the exit status is 1. SIGHUP (the terminal closed) does the same, unless the step runs under `nohup`: then it is ignored and the run finishes. Likewise a step a script starts in the background (`… &`) ignores SIGINT, as the shell set it up.

After `kill -9` (SIGKILL), or a power loss, stdout is empty and a hot journal may remain. The next connection rolls it back; the migration that was running is not applied. Rerun the step.

## 4. The sidecar lock file

peng creates `<db>.peng-lock` next to the database, mode 0600, and never deletes it. It's safe to leave.

If an **elevated** installer (root, or an administrator on Windows) runs peng first, that file belongs to the elevated user, and the app's own later runs fail with category `lock`. Run peng as the user who runs the app. If an elevated run can't be avoided, delete `<db>.peng-lock` or change its owner afterwards, while no peng process is running.

## 5. Read-only locations

`status` and `drift` open the database read-write, like `up`. In a read-only directory, `status` on a WAL database fails with `SQLITE_READONLY_DIRECTORY`. On a read-only database file it can leave a 0444 `-shm` file that breaks later writers (contract 5.9). Run peng only where the database and its directory are writable by the user who runs it.

## 6. Moving from `PRAGMA user_version`

A database built by another runner, which kept its version in `PRAGMA user_version`, has no peng bookkeeping, so a plain `up` would replay migration 1 and fail. To switch:

1. Name your migrations as counters matching the old versions: `0001_…` is user_version 1, and so on, without gaps. Migrations added later can be named with timestamps: once it has read counter N, `--from-user-version` stops at the first version too large to be a counter.
2. Run `peng-migrate adopt --from-user-version` before `up` (peng-node: `adopt({ fromUserVersion: true, … })`). It records every migration up to the database's `user_version` as applied, with its checksum, so `drift` works afterwards.
   - It does nothing when the database already has peng bookkeeping, when the file is missing or empty, or when `user_version` is 0. So the installer can run `adopt && up` on every launch, and a crash between the two is safe to retry.
   - Use `--through <version>` instead when the app knows its version some other way: pass the exact version of the last migration the database has (`--through 20260101120000` or `--through 0084`). It works with any version naming, timestamps included, and adopts every migration that sorts at or below it.
3. Add a **fence migration** that sets `PRAGMA user_version` to a value older builds don't know (for example their highest version + 1000). Builds from before the switch then refuse the database instead of running their old migrations over it.
   - `up` applies `PRAGMA user_version = …` inside the migration's transaction. A failure later in the same migration rolls it back (corpus `user_version_set_in_a_migration_rolls_back_with_it`).
   - `user_version` is a 32-bit signed integer. The validator accepts larger literals, but SQLite silently stores `2147483648` as 0 (corpus `user_version_beyond_int32_is_stored_as_zero`). Keep the fence within 1..2147483647.

## 7. Guarding against the unexpected

All of these are opt-in `up` flags (defaults unchanged):

- `--require-dir`: fail with `migrations_dir` when the migrations directory is missing or empty, so a packaging mistake doesn't pass silently. Without it, a missing directory is an empty set: `up` succeeds, applies nothing, and creates the database file and bookkeeping.
- `--newer error`: fail with `newer_database` when the database has a migration applied above the highest one shipped: an older build on a newer database.
- `--checksum-changed error`: fail with `drift` when an applied migration's file changed. Checksums cover exact bytes, so a CRLF rewrite at checkout or packaging counts as a change. Ship the files byte for byte (for git, mark them `-text` or `eol=lf` in `.gitattributes`).
- `--atomic`: apply every pending migration in one transaction, so a failure leaves the database at the old release's version, not halfway. It refuses (`atomic_unsupported`) a run that includes a `-- peng:foreign_keys off` or `off-strict` migration, because that toggle must happen outside a transaction.

Take your own copy of the database before `up` if you want a restore point. `VACUUM INTO` a new file works; restoring it is the app's job, since the peng lock doesn't stop the app's writers.

## 8. Shipping migrations inside an archive

`peng-migrate` reads migrations from `--dir`, or with `--stdin` from JSON on stdin: an array of the same shape as peng-node's `migrations` option, or an object that adds the migration order file's text as `order`. An app that packs its files into an archive (Electron's asar, for example) can read them from the archive and pipe them to `peng-migrate --stdin`, instead of shipping the folder loose. `adopt` takes `--stdin` too, so the `adopt` and `up` of a typical step each get the same array; write it to each process. `adopt` does not support an order file yet. It refuses an `order` whenever there is something to adopt, though not on a fresh or empty database, one peng already manages, or one with `user_version` 0 under `--from-user-version`, so a check on a new install passes and the refusal shows up only on an old database. An app that still has databases to adopt should not start an order file ([details](rust-engine.md#taking-over-a-database-that-predates-peng)).

## 9. Forward-only migrations

Make the down file of a migration that can't be reversed **only `--` line comments**. `down` then refuses it (`empty_migration`) and leaves the database as it is. See [migrations](migrations.md#pairing-rule).
