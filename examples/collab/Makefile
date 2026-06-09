# Makefile for the collab gindog example.
#
# Common workflows:
#   make demo        # one-shot: start pg, migrate, build, seed
#   make viz         # open gindog schema viz against the running db
#   make reset       # truncate everything; re-apply demo_content
#   make psql        # interactive psql shell
#   make clean       # stop and remove the demo container
#
# Override the connection target by passing CONTAINER / PORT / DB on
# the command line, e.g.: `make demo PORT=5433`.

CONTAINER ?= gindog-collab-demo
IMAGE     ?= postgres:16-alpine
# Default to 55432 (not 5432) so the demo container doesn't fight a
# locally-installed Postgres or an SSH tunnel for the standard port.
# Override with `make demo PORT=5432` if you actually want it there.
PORT      ?= 55432
DB        ?= collab
# NB: don't name this just USER — that's set in the environment by every
# shell and would override anything we set here.
PG_USER   ?= postgres
PASSWORD  ?= demo

# GINDOG_DATABASE_URL is the namespaced env var gindog.yaml expands.
# Using a gindog-specific name (instead of the generic DATABASE_URL)
# means a direnv / .envrc / .zshrc for another project can't shadow
# the demo container's DSN.
#
# `=` (not `?=`) is intentional — `make demo GINDOG_DATABASE_URL=...`
# still overrides (command-line wins over makefile-defined vars),
# but a stale value in the user's shell env will not.
GINDOG_DATABASE_URL = postgres://$(PG_USER):$(PASSWORD)@localhost:$(PORT)/$(DB)?sslmode=disable
export GINDOG_DATABASE_URL

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*##"; printf "Usage: make \033[36m<target>\033[0m\n\nTargets:\n"} \
		/^[a-zA-Z_-]+:.*?##/ { printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

## ── lifecycle ────────────────────────────────────────────────────

.PHONY: demo
demo: up wait env-local migrate build seed status ## Full demo: start pg, migrate, build, seed.
	@echo
	@echo "Demo ready. Try:  make viz   |   make psql   |   make reset"
	@echo "  …or run gindog commands directly: gindog status, gindog seed status, …"
	@echo "  (.gindog/.env.local provides GINDOG_DATABASE_URL when not invoked via make)"

.PHONY: env-local
env-local: ## Create .gindog/.env.local from .env.example if missing (so plain `gindog status` works here).
	@if [ ! -f .gindog/.env.local ]; then \
		echo "GINDOG_DATABASE_URL=$(GINDOG_DATABASE_URL)" > .gindog/.env.local; \
		echo "  ✓  Wrote .gindog/.env.local (gitignored) so plain \`gindog\` commands pick up the demo DSN."; \
	fi

.PHONY: up
up: ## Start the demo Postgres container (no-op if already running).
	@if [ -n "$$(docker ps -q -f name=^/$(CONTAINER)$$)" ]; then \
		echo "$(CONTAINER) already running on port $(PORT)"; \
		exit 0; \
	fi; \
	docker rm -f $(CONTAINER) >/dev/null 2>&1 || true; \
	if ! docker run --rm -d --name $(CONTAINER) \
		-p $(PORT):5432 \
		-e POSTGRES_PASSWORD=$(PASSWORD) \
		-e POSTGRES_DB=$(DB) \
		$(IMAGE) >/dev/null; then \
		echo; \
		echo "  ✗ docker run failed for $(CONTAINER) on port $(PORT)."; \
		echo "    If port $(PORT) is already in use, retry on another port:"; \
		echo "        make $(MAKECMDGOALS) PORT=55435"; \
		exit 1; \
	fi; \
	echo "Started $(CONTAINER) on localhost:$(PORT)"

.PHONY: down
down: ## Stop the demo Postgres container.
	@docker rm -f $(CONTAINER) >/dev/null 2>&1 && echo "Stopped $(CONTAINER)" || echo "$(CONTAINER) was not running"

.PHONY: clean
clean: down ## Alias for `down`.

.PHONY: wait
wait: ## Block until Postgres accepts connections (timeout 30s).
	@printf "Waiting for Postgres "
	@for i in $$(seq 1 30); do \
		if docker exec $(CONTAINER) pg_isready -U $(PG_USER) -d $(DB) -q 2>/dev/null; then \
			printf "ok.\n"; exit 0; \
		fi; \
		printf "."; sleep 1; \
	done; \
	printf "timeout\n"; exit 1

## ── gindog operations ───────────────────────────────────────────

.PHONY: migrate
migrate: ## Apply pending migrations.
	gindog up --no-preview

.PHONY: rollback
rollback: ## Revert the most recent migration.
	gindog down

.PHONY: build
build: ## Compile the seed-runner binary.
	gindog build

.PHONY: seed
seed: ## Apply the demo_content seed (idempotent — re-run with --force to refresh).
	gindog seed apply demo_content

.PHONY: reseed
reseed: ## Reset everything and re-apply the demo seed.
	gindog seed apply reset_demo --force
	gindog seed apply demo_content --force

.PHONY: reset
reset: reseed ## Alias for `reseed`.

.PHONY: status
status: ## Show migration + seed state.
	@echo "── migrations ──"
	@gindog status
	@echo
	@echo "── seeds ──"
	@gindog seed status

.PHONY: viz
viz: ## Launch gindog schema viz (TUI if gindog-viz is installed, else ASCII).
	gindog schema viz

.PHONY: viz-ascii
viz-ascii: ## Force the ASCII viz output (pipeable; great for snapshots).
	gindog schema viz --format=ascii

.PHONY: viz-json
viz-json: ## Print the schema wire payload as JSON.
	gindog schema viz --format=json

## ── inspection ──────────────────────────────────────────────────

.PHONY: env
env: ## Print the GINDOG_DATABASE_URL the Makefile would use.
	@echo $(GINDOG_DATABASE_URL)

.PHONY: env-clean
env-clean: ## Remove .gindog/.env.local (forces plain `gindog` to rely on the shell again).
	@rm -f .gindog/.env.local && echo "Removed .gindog/.env.local"

.PHONY: psql
psql: ## Open an interactive psql shell against the demo db.
	PGPASSWORD=$(PASSWORD) psql -h localhost -p $(PORT) -U $(PG_USER) -d $(DB)

.PHONY: counts
counts: ## Print row counts for every seeded table.
	@PGPASSWORD=$(PASSWORD) psql -h localhost -p $(PORT) -U $(PG_USER) -d $(DB) -At -c "\
		SELECT format('%-22s %s', n, c) FROM ( \
			SELECT 'organizations' n, COUNT(*)::text c FROM organizations UNION ALL \
			SELECT 'users',              COUNT(*)::text FROM users UNION ALL \
			SELECT 'org_members',        COUNT(*)::text FROM org_members UNION ALL \
			SELECT 'teams',              COUNT(*)::text FROM teams UNION ALL \
			SELECT 'team_members',       COUNT(*)::text FROM team_members UNION ALL \
			SELECT 'projects',           COUNT(*)::text FROM projects UNION ALL \
			SELECT 'project_members',    COUNT(*)::text FROM project_members UNION ALL \
			SELECT 'labels',             COUNT(*)::text FROM labels UNION ALL \
			SELECT 'issues',             COUNT(*)::text FROM issues UNION ALL \
			SELECT 'issue_labels',       COUNT(*)::text FROM issue_labels UNION ALL \
			SELECT 'issue_comments',     COUNT(*)::text FROM issue_comments UNION ALL \
			SELECT 'issue_attachments',  COUNT(*)::text FROM issue_attachments UNION ALL \
			SELECT 'channels',           COUNT(*)::text FROM channels UNION ALL \
			SELECT 'channel_members',    COUNT(*)::text FROM channel_members UNION ALL \
			SELECT 'messages',           COUNT(*)::text FROM messages UNION ALL \
			SELECT 'message_reactions',  COUNT(*)::text FROM message_reactions UNION ALL \
			SELECT 'api_tokens',         COUNT(*)::text FROM api_tokens UNION ALL \
			SELECT 'audit_logs',         COUNT(*)::text FROM audit_logs \
		) t ORDER BY n;"
