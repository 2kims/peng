# Collab example — 18 tables, 8K rows, viz-ready

A team-collaboration platform schema (orgs, users, teams, projects,
issue tracking, chat, audit log) that exercises every gindog v1
surface: migrations, both seed shapes (SQL + Go), `gindog build`, and
`gindog schema viz`.

Designed to give the viz TUI something interesting to draw — multiple
M:N joins, self-referencing FKs (comment and message threading), and
a hub-and-spoke shape around `organizations` and `users`.

## What's in the schema

18 tables across 6 migrations:

| Migration | Tables |
|---|---|
| `create_core` | `organizations`, `users` |
| `create_org_membership` | `org_members`, `teams`, `team_members` |
| `create_projects` | `projects`, `project_members` |
| `create_issue_tracking` | `labels`, `issues`, `issue_labels`, `issue_comments` (self-ref), `issue_attachments` |
| `create_chat` | `channels`, `channel_members`, `messages` (self-ref), `message_reactions` |
| `create_auth_audit` | `api_tokens`, `audit_logs` |

The relationships you'll see in `gindog schema viz`:

- **Hub-and-spoke**: nearly every table FKs back to `organizations` or
  `users`, so those two cards are the visual anchors.
- **Composite-PK join tables**: `team_members`, `project_members`,
  `issue_labels`, `channel_members`, `message_reactions`.
- **Self-referencing FKs**: `issue_comments.parent_id` and
  `messages.parent_id` (both for threading).
- **Optional FKs**: `issues.assignee_id`, `audit_logs.actor_id`.

## Run it

### The fast path: `make demo`

```sh
make demo            # start pg, migrate, build, seed (~10s including first go build)
make viz             # open gindog schema viz against the running db
make reset           # truncate everything; re-apply demo_content
make psql            # interactive shell
make clean           # tear down the container
```

`make help` lists every target. The default Postgres port is **55432**
(not 5432) so the demo container doesn't fight a locally-installed
Postgres for the standard port. Override with `make demo PORT=5432` if
you want it there, or pass a complete `GINDOG_DATABASE_URL=postgres://...`
to point at an existing database instead of the docker one.

### Why `GINDOG_DATABASE_URL` and not `DATABASE_URL`?

This example's `.gindog/gindog.yaml` expands `${GINDOG_DATABASE_URL}`
on purpose. The generic `DATABASE_URL` is commonly already set in
dev shells by direnv / .envrc / .zshrc for some other project — if
gindog read that, you'd see baffling "connection refused to
<other-project>" errors. Namespacing the env var dodges the
collision entirely.

### The manual path

```sh
# Bring up Postgres (any Postgres works; this is just a quick demo):
docker run --rm -d --name gindog-collab-demo \
  -p 55432:5432 -e POSTGRES_PASSWORD=demo -e POSTGRES_DB=collab \
  postgres:16-alpine

export GINDOG_DATABASE_URL=postgres://postgres:demo@localhost:55432/collab?sslmode=disable

# 1. Apply migrations
gindog up

# 2. Build the seed-runner binary
gindog build

# 3. Populate ~8000 rows of fake data
gindog seed apply demo_content

# 4. Visualize the schema (TUI if gindog-viz is installed; ASCII fallback otherwise)
gindog schema viz

# Re-running: reset_demo TRUNCATEs every table, then demo_content re-seeds.
gindog seed apply reset_demo --force
gindog seed apply demo_content --force
```

The Go seed uses [gofakeit](https://github.com/brianvoe/gofakeit) and
is **deterministic** — same RNG seed every run, same data. Useful for
comparable screenshots and stable demos.

## Approximate row counts after `demo_content`

| Table | Rows |
|---|---|
| organizations | 4 |
| users | 60 |
| org_members | ~50 |
| teams | ~14 |
| team_members | ~70 |
| projects | ~21 |
| project_members | ~140 |
| labels | ~40 |
| issues | ~400 |
| issue_labels | ~600 |
| issue_comments | ~2100 (threaded) |
| issue_attachments | ~100 |
| channels | ~18 |
| channel_members | ~200 |
| messages | ~1400 (threaded) |
| message_reactions | ~2100 |
| api_tokens | ~120 |
| audit_logs | ~200 |

Total ~8000 rows. Seed completes in well under a second.

## Layout

```
collab/
├─ README.md
├─ .env.example
└─ .gindog/
   ├─ gindog.yaml
   ├─ go.mod                  module gindog-cli, requires pgx + gofakeit
   ├─ .gitignore              hides bin/ and the generated dispatcher
   ├─ migrations/
   │   ├─ 20260608120000_create_core.{up,down}.sql
   │   ├─ 20260608120100_create_org_membership.{up,down}.sql
   │   ├─ 20260608120200_create_projects.{up,down}.sql
   │   ├─ 20260608120300_create_issue_tracking.{up,down}.sql
   │   ├─ 20260608120400_create_chat.{up,down}.sql
   │   └─ 20260608120500_create_auth_audit.{up,down}.sql
   └─ seeds/
       ├─ 20260608121000_reset_demo.sql               SQL seed (TRUNCATE all)
       └─ 20260608121100_demo_content/                Go seed
           └─ seed.go         Run(ctx, *pgx.Conn) — bulk insert via gofakeit
```

There is no top-level `go.mod` and no application code; this example
is *just* the gindog parts. In a real project you'd have your app
sitting next to `.gindog/` and pointing `sqlc.yaml` at
`.gindog/migrations` for shared schema definitions.

## Things to try in `gindog schema viz`

- **Pan around** with the arrow keys (no selection change).
- **Select** a card and watch its outgoing FKs highlight in yellow.
- **Press `+`/`-`** to switch detail levels (Pill / Medium / Full).
- **Find the `messages` self-ref** — `parent_id` loops back to the same card.
- **Find the `issue_comments` self-ref** — same shape, different table.
- **Trace a path**: `users → org_members → organizations` vs.
  `users → issues.author_id → projects → organizations`.
- **Change a migration** and run `gindog schema viz` again to see the
  diff modal (`d` from inside the TUI) light up the changed tables.

## Cleanup

```sh
docker rm -f gindog-collab-demo
```
