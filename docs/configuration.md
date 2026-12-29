# Configuration

peng is configured by two things: a `peng.yaml` file and the process environment. `.env` files extend the second.

## peng.yaml

Scaffolded by `peng init` under `.peng/`:

```yaml
dialect: postgres
database_url: ${PENG_DATABASE_URL}

# Defaults shown; uncomment to override:
# migrations_dir: .peng/migrations
# seeds_dir: .peng/seeds
```

`peng init` writes the peng-namespaced env var rather than the
generic `DATABASE_URL` — see "Env expansion" below.

| Field | Required | Default |
|---|---|---|
| `dialect` | yes | — (`postgres` or `sqlite`; see [sqlite.md](sqlite.md)) |
| `database_url` | yes (after env expansion) | — |
| `migrations_dir` | no | `.peng/migrations` |
| `seeds_dir` | no | `.peng/seeds` |
| `require_order` | no | `false`. When `true`, a missing [order file](migrations.md#the-order-file) is an error; set by `peng order init` |

### Env expansion

`database_url` is run through `os.ExpandEnv`, so `${PENG_DATABASE_URL}` (or any other shell-style reference) is expanded against the process environment **after** `.env` files have been loaded.

`peng init` writes `${PENG_DATABASE_URL}` rather than the generic `${DATABASE_URL}` so a direnv / .envrc / .zshrc that leaves `DATABASE_URL` set for some other project can't quietly hijack peng. Change it to `${DATABASE_URL}` (or any other name) by editing `.peng/peng.yaml` if you'd rather share the var with the rest of your stack.

The expansion happens at config-load time. If the result is an empty string, peng errors with:

```
Error: .peng/peng.yaml: database_url is required (empty after env expansion)
```

This is intentional — a silent default to localhost or similar would mask configuration mistakes.

## .env files

Before every CLI invocation (and every MCP tool call), peng walks a fixed list of `.env` files and loads any that exist. Variables already in the process environment are **never overwritten**; the files only fill in what isn't already set.

### Priority order

Each tier is checked in **two locations**: the project root (cwd) and `.peng/`. Inside a tier, cwd beats `.peng/` — useful when `.env` is shared with your app but you want a `.peng/.env` that only peng sees.

```
1. process environment           ← always wins (CI override path)
2. .env.local                    ← project-root, machine-local (gitignored)
3. .peng/.env.local            ← peng-only, machine-local (gitignored)
4. .env.<env>                    ← project-root, env-specific (--env / PENG_ENV)
5. .peng/.env.<env>            ← peng-only, env-specific
6. .env                          ← project-root, committed defaults
7. .peng/.env                  ← peng-only, committed defaults
```

`godotenv.Load` is "first writer wins" — so peng calls it on each file in priority order, and earlier writes survive later ones. `peng init` writes a `.peng/.gitignore` that excludes `.env.local`.

### Selecting the env-specific file

Either form works:

```sh
peng --env=staging up
peng --env staging up
PENG_ENV=staging peng up
```

`--env` is parsed at the top level *before* the dispatcher routes to a subcommand, so it can appear at any position:

```sh
peng up --env=staging          # also fine
peng seed apply demo --env=prod
```

Subcommand handlers never see `--env` — extraction strips it from the argv before dispatch.

If both `--env=foo` and `PENG_ENV=bar` are set, the flag wins.

## Worked examples

### 1. No `.env`, no `DATABASE_URL` → clear error

```sh
$ peng status
Error: .peng/peng.yaml: database_url is required (empty after env expansion)
```

peng refuses to start with an empty `database_url`. Set it via `export DATABASE_URL=...` or create a `.env`.

### 2. `.env` and `.env.local` together — `.env.local` wins

```sh
$ cat .env
DATABASE_URL=postgres://demo:demo@wrong-host:9999/demo?sslmode=disable

$ cat .env.local
DATABASE_URL=postgres://demo:demo@localhost:55432/demo?sslmode=disable

$ peng status
No migrations.        # connected fine via the .env.local URL
```

This is the standard convention: `.env` holds defaults the team shares (committed), `.env.local` holds machine-specific overrides (gitignored).

### 3. Selecting an environment

```sh
$ cat .env
DATABASE_URL=postgres://demo:demo@localhost:55432/demo?sslmode=disable
APP_LOG_LEVEL=info

$ cat .env.staging
APP_LOG_LEVEL=debug          # staging needs more verbose logs

$ peng --env=staging up
# DATABASE_URL came from .env; APP_LOG_LEVEL came from .env.staging
```

`.env.staging` only needs to declare values that differ from `.env` — anything it omits falls through to `.env`.

### 4. Process environment beats every file

```sh
$ cat .env
DATABASE_URL=postgres://demo:demo@localhost:55432/demo?sslmode=disable

$ DATABASE_URL=postgres://other-host/db peng status
# Connects to other-host, not localhost — process env wins.
```

This is how CI systems should drive peng: set the URL in the job's environment block, and the same `.env` that developers use locally is silently overridden in the CI job.

### 5. `PENG_ENV` env var

```sh
$ PENG_ENV=staging peng status
# Identical to: peng --env=staging status
```

Useful for setting once per shell session:

```sh
export PENG_ENV=staging
peng up
peng seed apply demo_users
peng status
```

## What peng does NOT do

- **No `.env.example` scaffold.** `peng init` doesn't create one. Document required vars in your project's README.
- **No automatic gitignore update.** `peng init` doesn't touch `.gitignore`. You should add `.env.local` (and any env-specific files you don't want committed) yourself.
- **No file lookup outside cwd.** peng loads `.env*` files relative to the working directory. Running `peng up` from a parent directory won't find your project's `.env`.
- **No comment-expansion or variable references inside .env files.** godotenv supports `KEY=value` and `KEY="value with spaces"`; peng doesn't add anything on top.

## Cross-references

- [architecture.md](architecture.md) — where config loading sits in the request flow
- [distribution.md](distribution.md) — the upstream `peng` binary and the per-project binary both run the same env loader
