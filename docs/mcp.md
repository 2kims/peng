# MCP server

`peng mcp` exposes 12 tools over the Model Context Protocol's stdio transport. Every Provider method becomes a tool; the CLI and the MCP server are sibling wrappers over the same library.

## Tool surface

| Tool | Mutates DB? | Gate |
|---|---|---|
| `migrate_status` | no | — |
| `migrate_version` | no | — |
| `seed_status` | no | — |
| `migrate_validate` | no | — |
| `drift_check` | no | — |
| `migrate_up` | yes | `dev:true` also applies migrations not in the [order file](migrations.md#the-order-file) yet (development databases) |
| `migrate_create` | no (filesystem) | — |
| `seed_apply` | yes | `force:true` to bypass run-once |
| `seed_create` | no (filesystem + sqlc) | — |
| `generate` | no (filesystem + sqlc) | — |
| `migrate_down` | **destructive** | `confirm:true` required |
| `migrate_redo` | **destructive** | `confirm:true` required; `dev:true` as for `migrate_up` |
| `migrate_reset` | **destructive** | `confirm:true` required |

## Destructive-op gating

The three destructive tools require `confirm:true`. The schema declares it as `mcp.Required()`, and the handler also checks at runtime — the client could omit it and we'd refuse:

```go
func requireConfirm(req mcp.CallToolRequest) error {
    if !mcp.ParseBoolean(req, "confirm", false) {
        return fmt.Errorf("destructive operation: pass confirm:true to proceed")
    }
    return nil
}
```

The handler returns this as an `mcp.NewToolResultError` (not a transport-level error), so the LLM sees an actionable message rather than a protocol failure. The intent: the LLM should be allowed to **try** these tools (it's how it discovers the gate) but never **execute** them without the gate satisfied.

This is one of the few places peng does protocol-aware UX. Everywhere else, the LLM is treated like any other client.

## JSON-shaped results

Every result goes through `mcp.NewToolResultJSON(map[string]any{...})`:

```go
return mcp.NewToolResultJSON(map[string]any{
    "applied": migrationsToOut(applied),
    "count":   len(applied),
})
```

mark3labs/mcp-go serializes that into both a structured-content block (for clients speaking the newer MCP structured-content protocol) and a JSON-encoded text fallback. LLMs that can read structured outputs get typed data; older clients still get something usable.

The output struct types are intentionally narrow — they don't expose Provider internals or runtime fields like `pgx.Tx`. They mirror the CLI's `--json` shapes, so LLM-generated client code can be reused as scripts.

## Why mark3labs/mcp-go

Two viable Go SDKs at the time of writing: `mark3labs/mcp-go` (community, mature) and `modelcontextprotocol/go-sdk` (official, newer). The community SDK was chosen because:

- Stable API at v0.54+; documented patterns for tool registration with input schemas
- Built-in helpers for `ParseString` / `ParseBoolean` from arguments, matching how MCP clients typically send them
- Active maintenance, frequent releases

If the official SDK matures and gains feature parity, swapping it is a tool-by-tool migration; the Provider/tool boundary is the stable layer.

## How a tool call flows

```
LLM ──(stdio JSON-RPC)──▶ mark3labs server loop
                                  │
                                  ▼
                          tool handler in mcp.go
                                  │
                                  ▼
                          method on the cached *mcpServer
                                  │ (s.provider was constructed
                                  │  once at server start)
                                  ▼
                          s.provider.Up(ctx) / ApplySeed / ...
                                  │
                                  ▼
                          mcp.NewToolResultJSON(result)
                                  │
                                  ▼
                          stdio JSON-RPC ──▶ LLM
```

The MCP server caches one Provider (with its pgxpool inside) across every tool call. `runMCP` constructs the provider at startup, defers `Close`, and every handler reuses it via the `mcpServer` receiver. Acquiring a checked-out conn from the warm pool costs microseconds — no per-call open/ping/close.

## Filesystem-only tools

`migrate_create`, `seed_create`, and `generate` do not go through `callWithProvider` — they don't need a DB connection. They invoke the same helpers the CLI uses (`generator.New(...).Generate(ctx)` etc.) directly and return JSON describing what was written.

`migrate_validate` is similar but shells out to the user's `sqlc compile`:

```json
{"ok": false, "output": "<sqlc's stderr verbatim>", "error": "..."}
```

This lets the LLM read the actual sqlc error and propose a fix.

## Wiring it up

The user's MCP client config:

```json
{
  "mcpServers": {
    "myapp-db": {
      "command": "/path/to/my-project/bin/peng",
      "args": ["mcp"]
    }
  }
}
```

The binary path is **the user's own** built peng (with the seed registry blank-imported), not the upstream `peng` from `go install`. See [distribution.md](distribution.md) for why.

## Cross-references

- [distribution.md](distribution.md) — why the MCP server binary is per-project
- [seeds.md](seeds.md) — `seed_apply` and the run-once / force semantics
- [migrations.md](migrations.md) — what `migrate_*` tools actually do to the database
