# Migration order: design (WIP)

> **Status:** design agreed 2026-12-28. Steps 1 to 4 of the build
> plan are implemented; the rest is not. Names in later steps are
> provisional.

## Problem

Several people and coding agents write migrations in parallel and merge
quickly. peng uses the version in the file name both to identify a
migration and to order it, so a version goes stale while its branch is open:

1. A branch creates `1000_add_tags`. (Versions are shortened here; peng
   generates UTC timestamps.)
2. `1005_rename_email` merges first and is applied to staging.
3. `1000` merges. `peng up` on staging refuses it as out of order.
4. Production has applied neither. It would run `1000` then `1005`, an
   order staging never ran.

Allowing out-of-order migrations fixes step 3 but not step 4. Renumbering
at merge makes other open branches stale again. Per-migration dependency
comments work only if every author remembers them.

## Goals

- An open branch's migration never needs renaming because main moved.
- Every shared database applies the same migrations in the same order.
- Authors have no ordering rule to remember.
- A migration that no longer works on the latest main is caught before any
  shared database runs it.

Not goals: proving that two data changes are in the order their authors
intended, and changing how seeds are ordered.

## Design

**The order in which migrations reach main is the order, and CI records it
once in a file.** The version remains the migration's unique ID.

### The order file

`.peng/migrations/order`, committed, one migration per line:

```text
# Written by `peng order append` in CI. Do not edit.
1005_rename_email sha256:a81f...
1000_add_tags sha256:c03d...
```

- The checksum is the full SHA-256 of the `.up.sql` bytes, the value
  `peng_migrations.checksum` already stores.
- It lives beside the migrations so that it ships with them. Today's
  collector ignores file names that are not migrations.
- Only CI on main appends to it, so branches do not conflict over it.
- A migration with files but no line is **unordered**.

A project without the file keeps today's behavior. `order init` also sets
`require_order: true` in `peng.yaml`; with it, a missing file is an error,
so a packaging mistake cannot silently bring back version order. Engines
that read no `peng.yaml` get an equivalent flag.

### Rules for `peng up`

When the order file exists, `up` checks all of this under the migration
lock, before applying anything:

1. Every line has its files, and their checksum matches the line.
2. There are no unordered migrations.
3. **The applied migrations are the first N lines, with no gaps.** This
   compares sets: databases that ran old migrations in another order pass.
4. Applied rows the file does not know are not gaps. They keep today's
   handling (`drift`, `--newer`), so an older release can still start
   against a newer database.

It then applies the remaining lines in file order.

### Local development

An author has to run a migration before it has a line. `peng up --dev`
applies the ordered migrations, then the unordered ones by version. If main
gained lines that belong before something already applied locally, it warns,
applies them anyway, and suggests rebuilding the database. Strict is the
default, so forgetting the flag on a laptop gives an error, while a deploy
can never apply an unordered migration by accident.

## CI

Both CI commands are plain `peng` commands with no dependency on the CI
system, so they run the same way on a laptop or in an agent's worktree.

### On a branch: `peng order verify --base <ref>`

Run it locally before pushing, and as a required check on the pull request:

```sh
git fetch origin main
peng order verify --base origin/main
```

It reads the order file and existing migrations from `<ref>` through Git and
adds the branch's new ones, so a branch that is behind main is still checked
against the latest main. It includes uncommitted files, changes nothing in
the worktree, and never touches the project's own database. It fails when:

- the branch edits the order file (except `order init` and `squash`);
- it changes or deletes a migration that already has a line;
- replaying the ordered migrations and then the new ones on an empty
  scratch database fails.

A branch that is behind main has not edited or deleted what main added
since: changes are measured from the merge base.

A pull request can pass and then go stale when another merges first. The
append step repeats the replay, so a merge queue is useful, not required.

### On main: `peng order append`

1. Find unordered migrations and sort them by when they reached main:

   ```sh
   git log --first-parent -m --no-renames --diff-filter=A --reverse \
     --format= --name-only -- '.peng/migrations/*.up.sql'
   ```

   Migrations added by the same commit are sorted by version. This needs
   full history (`fetch-depth: 0`).
2. Replay the existing order on a scratch database, then each new one.
3. Append a line for each success. **Stop at the first failure**, exit
   non-zero, and leave it and everything after it unordered. A migration
   with a missing `.down.sql` or a version already in use counts as a
   failure at its place.
4. Commit and push. If main moved, fetch and start again. The GitHub
   Action does this step (`peng-order/append.sh`); the command itself only
   writes the file.

`peng order append --dry-run` does steps 1 and 2 and prints the lines it
would add, without writing. Use it to reproduce a CI failure locally. Only
CI runs it without `--dry-run`.

No shared database has run an unordered migration, so a failed one is fixed
by editing it in a new pull request. It keeps its place, because the place
comes from when the file was added. Deleting it and adding it again later
gives it a new place, and so does moving the migrations directory.

`verify` replays a branch's new migrations in version order. That is also
the order `append` finds after a merge commit or a squash. A rebase merge
keeps the branch's commits, so there the commit order counts: when it
differs, `verify` replays that order too, and both must work.

Roles and tablespaces belong to the Postgres server, so dropping the
temporary database leaves them behind. A migration that creates one must
check that it does not exist yet, or the next replay on that server fails.
For a role, the error explains this. peng does not drop such roles itself: on a shared
server it could drop one that somebody else just created.

This relies on main moving only by merging pull requests (merge, squash or
rebase) and by CI's own push. Fast-forwarding main to a branch that had
merged main changes main's first-parent history, and unordered migrations
could then be sorted differently. Lines already in the file never move.

SQLite replays in a temporary file, so both commands need no setup.
Postgres needs a server where peng may create and drop a temporary
database (`--scratch-dsn` or `PENG_SCRATCH_DSN`): a service container in
CI, a local container on a laptop.

### Deploys

- Deploy the commit that contains the updated order file. On GitHub, a push
  made with the default `GITHUB_TOKEN` does not start other workflows:
  deploy from the same workflow, or push with a GitHub App token.
- CI needs permission to push to main, including past branch protection.
- Staging and production both deploy from main (confirmed). A hotfix
  migration goes through main too; one cherry-picked past earlier lines is
  a gap, and `up` refuses it.

## Worked examples

**Independent changes.** `1005` merges, then `1000`. The file reads `1005`,
`1000`. Staging and production both run that order. Nobody renames anything.

**A removed column.** `1005` drops `users.email`; `1000` indexes it. After
`1005` merges, the check on `1000` replays `1005` first and fails: the
column does not exist. If `1000` had merged at the same moment, `append`
fails instead and no shared database runs it.

**Data.** `1005` marks old users `legacy`; `1000` sets every remaining user
to `free`. Merged as `1005`, `1000`, every database gets the same result.
Merged the other way round, every database gets the same *wrong* result.

## What the replay does not catch

It runs on an empty database, so it does not see:

- constraints that only existing rows violate;
- a wrong but valid order of data changes, as above;
- a column that still exists but changed meaning;
- what the project's database has beyond its migrations: connection
  parameters in `database_url` (`search_path`, SQLite pragmas), roles and
  extensions created by hand;
- errors inside Postgres function bodies that surface only when called;
- application queries that no longer match the schema.

`peng-lint` covers part of this. A later step has `verify` list the tables a
pull request's migrations share with recently ordered ones, as a comment
for the author. It is advice, not a failure. Steps that must stay together
belong in one migration, which runs in one transaction.

## Effect on existing features

| Feature | Today | With an order file |
|---|---|---|
| `down`, `redo`, `reset` | Revert the highest version | Revert unordered ones first, newest `applied_at` first, then the last applied line |
| `status` | Sorted by version | File order, then unordered ones, marked as such |
| `drift` | `out_of_order` means below the highest applied version | `out_of_order` means a gap |
| `schema dump` / `apply` | Records every migration `<=` the head version as applied, which would skip a late arrival | Records the lines up to and including the head |
| `squash` | Archives files, writes a baseline | Also replaces the order file with the baseline's line |
| `adopt` | Imports or writes a baseline | Run it before `order init` |
| `peng-lint` replay | Version, then name | File order, then unordered ones |
| sqlc schema (`peng generate`) | A `*.up.sql` glob, read in version order | The files listed in file order, then unordered ones |
| MCP, `peng serve`, TUI | Use the version order | Use the shared ordering code |

`peng_migrations` does not change. The file holds the order, so the
database does not need a sequence column.

The Rust engine follows the same rules: section 5.12 of
[rust-compat-contract.md](rust-compat-contract.md) and the `order_*` corpus
scenarios. In-memory sources (`--stdin`, peng-node) get the file's content
from the caller; peng-embed includes the file.

## Version collisions (done)

Two `peng create` runs in the same second on different branches used to
produce the same version, and collection refuses the pair. `peng create`
now appends four random digits to the timestamp:
`20261228120000` becomes `202612281200004821`. It is still all digits and
still sorts after older timestamps. `squash` and `adopt` keep plain
timestamps: one person runs them at a time, and `squash plan` must print the
version `squash create` writes.

## Moving an existing project

`peng order init` writes the file with the current migrations in version
order, which is what `up` does today. Merge it in its own pull request. A
database missing a migration from the middle of the list has a gap; bring
each shared database up to date first.

## Alternatives

| Alternative | Why not |
|---|---|
| Allow out-of-order | Environments can run different orders |
| Renumber at merge | Changes a migration's identity; databases that ran the old version break |
| `after` comments | Depend on authors remembering |
| Copy staging's order to production | An extra artifact per release; new databases still have no order |
| Read Git history during `up` | Deploys often have no history; rewriting it changes the order |
| Declarative schema | Cannot express renames or backfills; a different product |

## Build plan

1. Random digits in versions from `peng create`. **Done.**
2. Order file parsing, `order init`, and the new rules for `up`, `down`,
   `status`, `drift` and snapshots, in Go for both dialects, with corpus
   scenarios. **Done**, except the corpus scenarios, which move to step 4
   because the corpus runs both engines. `squash` and `adopt` refuse a
   project with an order file until step 5.
3. `order verify` and `order append` (with `--dry-run`) for both dialects,
   and the `peng-order` GitHub Action, which does the commit and push.
   **Done.**
4. The Rust engine and in-memory sources, with corpus scenarios. **Done.**
5. `squash`, `adopt`, `peng-lint` and the sqlc schema. (MCP, the server and
   the TUI already use the shared order.)
6. The shared-tables comment.

The Rust engine of earlier releases ignores an order file and uses
version order. Steps 2 to 5 should therefore ship
in one release.

## Decisions (2026-12-28)

1. **A failed append blocks later migrations.** This keeps the order
   predictable; one broken migration holds up the rest until it is fixed.
2. **The CI checks also run locally**, as the same commands.
3. **CI pushes the order file directly to main.** No pull-request mode.
4. **A missing order file is an error** once a project has adopted it.
