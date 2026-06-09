# Configuration

gindog is configured by two things: a `gindog.yaml` file and the process environment. `.env` files extend the second.

## gindog.yaml

Scaffolded by `gindog init` under `.gindog/`:

```yaml
dialect: postgres
database_url: ${GINDOG_DATABASE_URL}

# Defaults shown; uncomment to override:
# migrations_dir: .gindog/migrations
# seeds_dir: .gindog/seeds
```

`gindog init` writes the gindog-namespaced env var rather than the
generic `DATABASE_URL` — see "Env expansion" below.

| Field | Required | Default |
|---|---|---|
| `dialect` | yes | — (only `postgres` in v1) |
| `database_url` | yes (after env expansion) | — |
| `migrations_dir` | no | `.gindog/migrations` |
| `seeds_dir` | no | `.gindog/seeds` |

### Env expansion

`database_url` is run through `os.ExpandEnv`, so `${GINDOG_DATABASE_URL}` (or any other shell-style reference) is expanded against the process environment **after** `.env` files have been loaded.

`gindog init` writes `${GINDOG_DATABASE_URL}` rather than the generic `${DATABASE_URL}` so a direnv / .envrc / .zshrc that leaves `DATABASE_URL` set for some other project can't quietly hijack gindog. Change it to `${DATABASE_URL}` (or any other name) by editing `.gindog/gindog.yaml` if you'd rather share the var with the rest of your stack.

The expansion happens at config-load time. If the result is an empty string, gindog errors with:

```
Error: .gindog/gindog.yaml: database_url is required (empty after env expansion)
```

This is intentional — a silent default to localhost or similar would mask configuration mistakes.

## .env files

Before every CLI invocation (and every MCP tool call), gindog walks a fixed list of `.env` files and loads any that exist. Variables already in the process environment are **never overwritten**; the files only fill in what isn't already set.

### Priority order

Each tier is checked in **two locations**: the project root (cwd) and `.gindog/`. Inside a tier, cwd beats `.gindog/` — useful when `.env` is shared with your app but you want a `.gindog/.env` that only gindog sees.

```
1. process environment           ← always wins (CI override path)
2. .env.local                    ← project-root, machine-local (gitignored)
3. .gindog/.env.local            ← gindog-only, machine-local (gitignored)
4. .env.<env>                    ← project-root, env-specific (--env / GINDOG_ENV)
5. .gindog/.env.<env>            ← gindog-only, env-specific
6. .env                          ← project-root, committed defaults
7. .gindog/.env                  ← gindog-only, committed defaults
```

`godotenv.Load` is "first writer wins" — so gindog calls it on each file in priority order, and earlier writes survive later ones. `gindog init` writes a `.gindog/.gitignore` that excludes `.env.local`.

### Selecting the env-specific file

Either form works:

```sh
gindog --env=staging up
gindog --env staging up
GINDOG_ENV=staging gindog up
```

`--env` is parsed at the top level *before* the dispatcher routes to a subcommand, so it can appear at any position:

```sh
gindog up --env=staging          # also fine
gindog seed apply demo --env=prod
```

Subcommand handlers never see `--env` — extraction strips it from the argv before dispatch.

If both `--env=foo` and `GINDOG_ENV=bar` are set, the flag wins.

## Worked examples

### 1. No `.env`, no `DATABASE_URL` → clear error

```sh
$ gindog status
Error: .gindog/gindog.yaml: database_url is required (empty after env expansion)
```

gindog refuses to start with an empty `database_url`. Set it via `export DATABASE_URL=...` or create a `.env`.

### 2. `.env` and `.env.local` together — `.env.local` wins

```sh
$ cat .env
DATABASE_URL=postgres://demo:demo@wrong-host:9999/demo?sslmode=disable

$ cat .env.local
DATABASE_URL=postgres://demo:demo@localhost:55432/demo?sslmode=disable

$ gindog status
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

$ gindog --env=staging up
# DATABASE_URL came from .env; APP_LOG_LEVEL came from .env.staging
```

`.env.staging` only needs to declare values that differ from `.env` — anything it omits falls through to `.env`.

### 4. Process environment beats every file

```sh
$ cat .env
DATABASE_URL=postgres://demo:demo@localhost:55432/demo?sslmode=disable

$ DATABASE_URL=postgres://other-host/db gindog status
# Connects to other-host, not localhost — process env wins.
```

This is how CI systems should drive gindog: set the URL in the job's environment block, and the same `.env` that developers use locally is silently overridden in the CI job.

### 5. `GINDOG_ENV` env var

```sh
$ GINDOG_ENV=staging gindog status
# Identical to: gindog --env=staging status
```

Useful for setting once per shell session:

```sh
export GINDOG_ENV=staging
gindog up
gindog seed apply demo_users
gindog status
```

## What gindog does NOT do

- **No `.env.example` scaffold.** `gindog init` doesn't create one. Document required vars in your project's README.
- **No automatic gitignore update.** `gindog init` doesn't touch `.gitignore`. You should add `.env.local` (and any env-specific files you don't want committed) yourself.
- **No file lookup outside cwd.** gindog loads `.env*` files relative to the working directory. Running `gindog up` from a parent directory won't find your project's `.env`.
- **No comment-expansion or variable references inside .env files.** godotenv supports `KEY=value` and `KEY="value with spaces"`; gindog doesn't add anything on top.

## Cross-references

- [architecture.md](architecture.md) — where config loading sits in the request flow
- [distribution.md](distribution.md) — the upstream `gindog` binary and the per-project binary both run the same env loader
