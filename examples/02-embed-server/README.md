# embed-server — gindog mux + handlers inside your Go binary

Demonstrates how to build a gindog-tui-style application directly in
your own Go program, without shelling out to the `gindog` CLI.

Specifically:

- Build a `*pg.Provider` from your own `pgxpool` (whose lifetime you
  control).
- Construct a `server.Mux` and register the four handler families
  gindog ships (`RegisterMeta`, `RegisterMigrations`, `RegisterSchema`,
  `RegisterQuery`).
- Add your own application route alongside gindog's, using the same
  `Handler` signature.
- Subscribe to the in-process `eventbus.Bus` so other goroutines in
  your binary (metrics, audit, cache invalidation) react to migration
  events without going through HTTP/IPC.
- Wire two transports — IPC over stdio (for an embedded viz) and HTTP
  (for curl / browser / external tools) — against the same mux.

## Run

```
DATABASE_URL=postgres://user@localhost/your_db?sslmode=disable \
  MIGRATIONS_DIR=.gindog/migrations \
  go run . --http=127.0.0.1:8080
```

Then in another terminal:

```
curl http://127.0.0.1:8080/healthz
curl http://127.0.0.1:8080/migrations
curl http://127.0.0.1:8080/my/about        # your custom route
curl -N http://127.0.0.1:8080/events       # SSE stream of bus events
```

Or run both IPC and HTTP at once and have gindog-tui attach via IPC
while you poke the same handlers from curl:

```
DATABASE_URL=postgres://... go run . --ipc --http=127.0.0.1:8080
```

## What's not in this example (yet)

- **Auth** — the HTTP transport is unauthenticated here. Wrap
  `httpx.Wrap(mux)` in a middleware stack for bearer-token auth,
  CORS, request logging, etc. (it's plain `http.Handler`).
- **Sessions and jobs** — see `docs/openapi-WIP.yaml` for the v2
  surface; not yet exported.
- **MCP transport** — planned; will iterate the mux's routes via
  their `x-mcp` metadata to build a tool list.
