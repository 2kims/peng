# Peng Server — Mux + IPC Frame Format (Design WIP)

> **Status:** Partially implemented. Companion to `docs/openapi-WIP.yaml`
> and `docs/rest-api-design-WIP.md`.
>
> **What shipped** (`peng serve`):
> - The mux (`server/`, with D1's hand-rolled regex matcher living in
>   `server/mux.go` rather than a separate `pattern.go`).
> - The IPC transport (`transport/ipc/`, LSP-style frames per D3) and the
>   HTTP transport (`transport/httpx/`).
> - The event bus (`eventbus/`).
> - Handlers in `server/handlers/` for meta (`/healthz`, `/readyz`,
>   `/version`, `/info`, `/events`), migrations, schema model/preview,
>   named queries, and ad-hoc `/query`.
>
> These live in top-level packages, not under `internal/` as the layout
> below proposes.
>
> **Not yet built:** the `mcptransport` adapter — `peng mcp` still
> registers its own tools directly against the Provider in `cli/mcp.go`
> — and the seeds, sessions and jobs handlers. The remaining open
> decisions (D2, D4–D6) are still open.

## The thesis

One **transport-agnostic mux** holds all business logic. Three transports
wrap it without knowing each other exists:

```
                       ┌─────────────────────────┐
  peng-tui (Rust)  ──┤ IPC (framed JSON-RPC)   │──┐
                       └─────────────────────────┘  │
                       ┌─────────────────────────┐  │       ┌──────────────┐
  curl / browser    ───┤ HTTP (net/http handler) │──┼──>  *server.Mux  ──> handlers
                       └─────────────────────────┘  │       └──────────────┘
                       ┌─────────────────────────┐  │
  LLM (MCP client)  ───┤ MCP (tool list iter)    │──┘
                       └─────────────────────────┘
```

Each transport's job is *only* to translate its on-wire envelope into a
`server.Request` and write the resulting `server.Response` back in the
right shape. The handlers don't know the transport, so they're testable
in isolation and identical across all three.

---

## Core types (`internal/server`)

```go
package server

// Request is what every handler receives, no matter the transport.
// Body is left as json.RawMessage so handlers decode into their own
// argument types — keeps the mux free of generics.
type Request struct {
    Ctx     context.Context
    Method  string             // GET / POST / PUT / DELETE
    Path    string             // canonical: /migrations/{version}
    Params  map[string]string  // path-pattern captures: {"version": "20260605..."}
    Query   url.Values         // ?since=... &kinds=...
    Headers map[string]string  // limited set; transport-relevant ones only
    Body    json.RawMessage    // raw JSON, may be nil
}

// Response is what every handler returns. Exactly one of Body / Stream
// must be set (or Status without either for 204).
type Response struct {
    Status  int
    Headers map[string]string  // optional; transports may ignore
    Body    any                // JSON-encoded by the transport
    Stream  Stream             // for /events + chunked /query
}

// Stream is a unidirectional producer of JSON frames. The transport
// calls Next() until done=true or ctx cancels. Streams are how SSE on
// HTTP, multi-frame responses on IPC, and (future) WS upgrade map to
// the same producer.
type Stream interface {
    Next(ctx context.Context) (frame any, done bool, err error)
    Close() error
}

type Handler func(req *Request) Response
```

### Why `Body any` instead of `[]byte` on the way out

Handlers return Go values; the transport encodes once with its own
encoder (e.g. SSE wraps each frame, HTTP can switch to NDJSON). Saves
a re-encode loop.

---

## The mux

```go
type Mux struct {
    routes []*route
}

type route struct {
    method   string
    pattern  string        // /sessions/{sessionId}/migrations/{version}
    re       *regexp.Regexp // compiled pattern matcher
    params   []string       // ["sessionId", "version"]
    handler  Handler

    // metadata used by transport adapters
    mcp         *mcpMeta   // nil = not exposed via MCP
    streaming   bool       // true = handler returns Response.Stream
    opSummary   string     // for /events, /healthz etc. — short description
}

type mcpMeta struct {
    Name    string
    Confirm bool
}

type RouteOption func(*route)

func WithMCP(name string, confirm bool) RouteOption { ... }
func WithStreaming() RouteOption { ... }
func WithSummary(s string) RouteOption { ... }

func (m *Mux) Handle(method, pattern string, h Handler, opts ...RouteOption) {
    r := compile(method, pattern, h)
    for _, o := range opts { o(r) }
    m.routes = append(m.routes, r)
}

// Dispatch is the single entry point every transport calls.
func (m *Mux) Dispatch(ctx context.Context, method, path string,
                       query url.Values, headers map[string]string,
                       body json.RawMessage) Response {
    for _, r := range m.routes {
        if r.method != method { continue }
        params, ok := r.match(path)
        if !ok { continue }
        return r.handler(&Request{
            Ctx: ctx, Method: method, Path: path,
            Params: params, Query: query, Headers: headers, Body: body,
        })
    }
    return notFound(path)
}
```

### Pattern matching

Stdlib `http.ServeMux` in Go 1.22+ supports `{name}` segments but we want
the mux callable from IPC too, without synthesizing fake `*http.Request`s.
Hand-rolling a tiny matcher is cleaner:

```go
// /sessions/{sessionId}/migrations/{version}
//   → regexp: ^/sessions/([^/]+)/migrations/([^/]+)$
//   → params: ["sessionId", "version"]
func compile(method, pattern string, h Handler) *route {
    var params []string
    parts := strings.Split(strings.Trim(pattern, "/"), "/")
    var b strings.Builder
    b.WriteString("^")
    for _, p := range parts {
        b.WriteString("/")
        if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
            params = append(params, p[1:len(p)-1])
            b.WriteString(`([^/]+)`)
        } else {
            b.WriteString(regexp.QuoteMeta(p))
        }
    }
    b.WriteString("$")
    return &route{
        method: method, pattern: pattern,
        re: regexp.MustCompile(b.String()), params: params, handler: h,
    }
}
```

~50 LOC, no deps, supports everything the OpenAPI spec uses. Routes are
matched in registration order; register specific routes (`/migrations/up`)
before parameterized ones (`/migrations/{version}`).

### Registering a handler

```go
mux := server.NewMux()

mux.Handle("GET", "/migrations", handleListMigrations,
    server.WithMCP("migrate_status", false),
    server.WithSummary("List migrations with applied state"))

mux.Handle("POST", "/migrations/down", handleMigrateDown,
    server.WithMCP("migrate_down", true /* confirm */))

mux.Handle("GET", "/events", handleEvents,
    server.WithStreaming())
```

The same `mux` is then passed to whichever transport(s) `peng serve`
spins up.

---

## IPC frame format

LSP-style framing. Two reasons over NDJSON:

1. Multi-line SQL bodies survive without escaping gymnastics — the byte
   count tells the parser exactly when to stop.
2. The format is battle-tested by every LSP server / DAP debugger in the
   ecosystem. Bugs in framing have been found by other people already.

### On the wire

```
Content-Length: 137\r\n
\r\n
{"id":42,"type":"request","method":"POST","path":"/migrations","body":{"name":"add_users","up_sql":"CREATE TABLE ..."}}
```

Multiple frames can flow in either direction; each is self-delimited.

### Envelope shapes

```jsonc
// client → server: a request
{
  "id":     "req-42",         // string, client-generated, must be unique in-flight
  "type":   "request",
  "method": "POST",
  "path":   "/migrations",
  "query":  {"force": "true"},
  "body":   { /* JSON, may be absent */ }
}

// server → client: a final response
{
  "id":      "req-42",
  "type":    "response",
  "status":  201,
  "body":    { /* JSON, may be absent for 204 */ }
}

// server → client: one chunk of a streaming response
{
  "id":     "req-42",
  "type":   "chunk",
  "frame":  { /* one frame from Stream.Next() */ }
}

// server → client: end of stream
{
  "id":     "req-42",
  "type":   "stream_end"
}

// server → client: unsolicited event (no id correlation)
{
  "type":     "event",
  "event_id": "evt-1029",
  "kind":     "migration_added",
  "payload":  { "version": "...", "name": "..." }
}

// client → server: cancel an in-flight request
{
  "id":   "req-42",
  "type": "cancel"
}

// server → client: error in lieu of a normal response
{
  "id":     "req-42",
  "type":   "error",
  "status": 409,
  "problem": {
    "type":   "about:blank",
    "title":  "applied migration is read-only",
    "status": 409,
    "detail": "..."
  }
}
```

### Lifecycle

- Client opens stdin/stdout pipes when spawning `peng serve --ipc`.
  No handshake message; the first request kicks things off.
- Server keeps a goroutine reading frames and a goroutine pumping events.
  Each request gets its own goroutine so a long-running `/query` doesn't
  block the read loop.
- Writes are serialized through one writer goroutine fed by a bounded
  `chan []byte`; backpressure on the channel slows producers naturally.
- EOF on stdin → graceful shutdown: cancel all in-flight contexts, drain
  the write queue, exit.
- A `cancel` frame for an in-flight `id` triggers `context.Cancel` on the
  matching request goroutine.

### The IPC adapter

```go
package ipc

type Server struct {
    mux *server.Mux
    in  io.Reader
    out io.Writer
    bus *eventbus.Bus

    inflight sync.Map  // id → context.CancelFunc
    writes   chan []byte
}

func (s *Server) Serve(ctx context.Context) error {
    go s.writer(ctx)
    go s.eventLoop(ctx)
    return s.readLoop(ctx)
}

func (s *Server) readLoop(ctx context.Context) error {
    r := bufio.NewReader(s.in)
    for {
        frame, err := readFrame(r)        // parses Content-Length + body
        if err == io.EOF { return nil }
        if err != nil   { return err }

        var env envelope
        if err := json.Unmarshal(frame, &env); err != nil {
            s.writeError("", 400, err)
            continue
        }
        switch env.Type {
        case "request":
            go s.dispatch(ctx, env)
        case "cancel":
            if c, ok := s.inflight.LoadAndDelete(env.ID); ok {
                c.(context.CancelFunc)()
            }
        }
    }
}

func (s *Server) dispatch(parent context.Context, env envelope) {
    ctx, cancel := context.WithCancel(parent)
    s.inflight.Store(env.ID, cancel)
    defer s.inflight.Delete(env.ID)
    defer cancel()

    res := s.mux.Dispatch(ctx, env.Method, env.Path,
                          env.Query, env.Headers, env.Body)
    if res.Stream != nil {
        s.streamOut(ctx, env.ID, res.Stream)
        return
    }
    s.writeResponse(env.ID, res)
}

func (s *Server) streamOut(ctx context.Context, id string, st server.Stream) {
    defer st.Close()
    for {
        frame, done, err := st.Next(ctx)
        if err != nil { s.writeError(id, 500, err); return }
        if done       { s.writeStreamEnd(id); return }
        s.writeChunk(id, frame)
    }
}

func (s *Server) eventLoop(ctx context.Context) {
    sub := s.bus.Subscribe()
    defer sub.Close()
    for {
        select {
        case <-ctx.Done(): return
        case ev := <-sub.Events():
            s.writeEvent(ev)
        }
    }
}
```

`readFrame` is the only non-obvious bit:

```go
func readFrame(r *bufio.Reader) ([]byte, error) {
    var n int
    for {
        line, err := r.ReadString('\n')
        if err != nil { return nil, err }
        line = strings.TrimRight(line, "\r\n")
        if line == "" { break }  // blank line ends headers
        if v, ok := strings.CutPrefix(line, "Content-Length: "); ok {
            n, _ = strconv.Atoi(v)
        }
        // any other header is ignored; reserved for future use
    }
    if n <= 0 { return nil, errBadFrame }
    buf := make([]byte, n)
    if _, err := io.ReadFull(r, buf); err != nil { return nil, err }
    return buf, nil
}
```

---

## HTTP adapter — *and why nothing has to change*

`*Mux` is one line away from being an `http.Handler`:

```go
package httpx

func Wrap(m *server.Mux) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        body, _ := io.ReadAll(r.Body)
        headers := pickRelevantHeaders(r.Header)  // Authorization, etc.

        res := m.Dispatch(r.Context(), r.Method, r.URL.Path,
                          r.URL.Query(), headers, body)

        if res.Stream != nil {
            serveStreamAsSSE(w, r, res)
            return
        }
        for k, v := range res.Headers { w.Header().Set(k, v) }
        w.Header().Set("Content-Type", "application/json")
        w.WriteHeader(res.Status)
        if res.Body != nil { json.NewEncoder(w).Encode(res.Body) }
    })
}

func serveStreamAsSSE(w http.ResponseWriter, r *http.Request, res server.Response) {
    w.Header().Set("Content-Type", "text/event-stream")
    w.Header().Set("Cache-Control", "no-cache")
    flusher := w.(http.Flusher)
    defer res.Stream.Close()
    for {
        frame, done, err := res.Stream.Next(r.Context())
        if err != nil || done { return }
        data, _ := json.Marshal(frame)
        fmt.Fprintf(w, "data: %s\n\n", data)
        flusher.Flush()
    }
}
```

Auth/CORS/logging are normal `http.Handler` middlewares wrapped around
`Wrap(mux)`. **None of the handlers in the mux change.** The same
`/events` handler returns a Stream; the HTTP adapter formats it as SSE,
the IPC adapter formats it as chunk frames.

`peng serve --http :8080` becomes ~15 LOC of `http.Server` setup.

---

## MCP adapter

MCP exposes handlers as tools. Iterating the mux gives us the full list
without a separate registration step:

```go
package mcptransport

func ToolList(m *server.Mux) []mcp.Tool {
    var tools []mcp.Tool
    for _, r := range m.Routes() {           // mux exposes routes for inspection
        if r.MCP == nil { continue }
        tools = append(tools, mcp.Tool{
            Name:        r.MCP.Name,
            Description: r.Summary,
            InputSchema: schemaForRoute(r),  // see below
            Confirm:     r.MCP.Confirm,
        })
    }
    return tools
}

func Invoke(m *server.Mux, ctx context.Context, name string,
            args json.RawMessage) (any, error) {
    r := findRouteByMCPName(m, name)
    if r == nil { return nil, fmt.Errorf("unknown tool %q", name) }
    // MCP args translate to (path params, query, body) per a per-route adapter.
    // For most handlers, args = body. For path-param routes, peel the params
    // out of args first.
    params, query, body := splitMCPArgs(r, args)
    res := m.DispatchByRoute(ctx, r, params, query, body)
    if res.Status >= 400 { return nil, problemFromBody(res.Body) }
    return res.Body, nil
}
```

`schemaForRoute(r)` can be derived two ways, in order of effort vs.
fidelity:

1. **Annotate handlers** with their input/output Go types and reflect a
   JSON Schema. Lightweight, no codegen, but loses OpenAPI's example +
   format precision.
2. **Read `docs/openapi-WIP.yaml`** at build/runtime and look up the
   operation by `operationId` (which matches a per-route `OpID` field).
   The OpenAPI spec is already the source of truth; the MCP adapter is
   a consumer.

Recommend #2 — the spec is going to exist anyway, and `kin-openapi` is a
solid Go lib for reading + extracting per-operation schemas. The MCP
tool list is a function of the spec, not a hand-written second copy.

### What MCP doesn't do

- **Streaming.** MCP has no equivalent. The MCP transport refuses to
  expose `WithStreaming()` routes (`/events`, chunked `/query`). They
  show up only in IPC + HTTP.
- **Unsolicited events.** MCP is request/response. Subscribing to
  `/events` is meaningless; if an LLM needs change notifications, the
  surrounding agent has to poll.

---

## Event bus

Shared by all transports; produced by handlers + an fsnotify watcher.

```go
package eventbus

type Event struct {
    ID      string
    Kind    string
    At      time.Time
    Payload any
}

type Bus struct {
    mu   sync.Mutex
    subs []*Subscription
}

func (b *Bus) Subscribe() *Subscription { ... }
func (b *Bus) Publish(ev Event)         { ... }

// Subscription is a buffered channel + cancel; slow consumers get
// dropped after a high-water mark to keep producers from blocking.
type Subscription struct {
    Ch    <-chan Event
    Close func()
}
```

The `/events` handler is one of the few that uses Stream:

```go
func handleEvents(req *Request) Response {
    sub := bus.Subscribe()
    since := req.Query.Get("since")
    kinds := parseKinds(req.Query["kinds"])
    return Response{
        Status: 200,
        Stream: &eventStream{sub: sub, since: since, kinds: kinds},
    }
}

type eventStream struct {
    sub   *eventbus.Subscription
    since string
    kinds map[string]bool
}

func (s *eventStream) Next(ctx context.Context) (any, bool, error) {
    for {
        select {
        case <-ctx.Done(): return nil, true, nil
        case ev := <-s.sub.Ch:
            if !s.matches(ev) { continue }
            return ev, false, nil
        }
    }
}

func (s *eventStream) Close() error { s.sub.Close(); return nil }
```

Handler-side: post-apply, the migrations handler calls
`bus.Publish(Event{Kind: "migration_applied", ...})`. The fsnotify
watcher in the server publishes `migration_modified` events for
external edits. Every connected client (over any transport that
subscribed) sees them.

---

## Putting it together — `peng serve`

```go
func runServe(args []string) error {
    // Flags:
    //   --ipc                  (default if stdin is a pipe)
    //   --http <addr>          (e.g. :8080 or 127.0.0.1:0 for ephemeral)
    //   --mcp                  (stdio MCP transport, ignores --ipc)
    //   --config <path>        (peng.yaml location)

    p := buildProvider(cfg)
    bus := eventbus.New()
    mux := registerHandlers(p, bus, watcherFor(cfg.MigrationsDir, bus))

    var g errgroup.Group
    if flags.IPC {
        g.Go(func() error { return ipc.New(mux, bus, os.Stdin, os.Stdout).Serve(ctx) })
    }
    if flags.HTTP != "" {
        srv := &http.Server{Addr: flags.HTTP, Handler: httpx.Wrap(mux)}
        g.Go(srv.ListenAndServe)
    }
    if flags.MCP {
        g.Go(func() error { return mcptransport.New(mux).Serve(ctx, os.Stdin, os.Stdout) })
    }
    return g.Wait()
}
```

All three transports can run concurrently in one process (useful for
debugging: spin `--http :0` alongside `--ipc` and curl the same handlers
viz is hitting). In practice, viz spawns with `--ipc`, a dev runs
`peng serve --http :8080`, an LLM runs `peng serve --mcp`.

---

## Project layout

```
peng/
├─ cmd/peng/main.go        # unchanged; passes through to cli.Run
├─ cli/
│   └─ serve.go              # NEW: the `serve` subcommand wiring
├─ internal/server/
│   ├─ mux.go                # Mux, Route, Handler, Request, Response
│   ├─ pattern.go            # compile() + match()
│   ├─ stream.go             # Stream interface + helpers
│   └─ handlers/             # one file per tag from openapi-WIP.yaml
│       ├─ schema.go
│       ├─ migrations.go
│       ├─ seeds.go
│       ├─ query.go
│       ├─ sessions.go
│       ├─ jobs.go
│       ├─ events.go
│       └─ meta.go
├─ internal/eventbus/
│   └─ bus.go
├─ internal/transport/
│   ├─ ipc/
│   │   ├─ frame.go          # Content-Length parser/writer
│   │   └─ server.go         # IPC.Serve()
│   ├─ httpx/
│   │   └─ wrap.go           # Mux → http.Handler
│   └─ mcptransport/
│       └─ adapter.go        # iterates mux routes, builds MCP tool list
```

The existing CLI handlers don't change — they keep calling `*pg.Provider`
directly. The new `internal/server/handlers/*.go` files **are also just
`*pg.Provider` callers**, but wrapped in the `Handler` signature. The
two surfaces (CLI and server) share a `*pg.Provider` per process; no
duplication of business logic, only of input parsing.

---

## Open decisions

### D1 — Path matching strategy

- **(Recommended)** Hand-rolled regex matcher (`pattern.go`, ~50 LOC).
  No deps, lets the mux be transport-agnostic.
- Use `http.ServeMux` (Go 1.22+) internally + synthesize fake
  `*http.Request`s from IPC. Less code we maintain; messy abstraction.
- Adopt `chi` or similar. Pulls in a router framework for what's
  essentially 38 routes.

### D2 — MCP input schema source

- **(Recommended)** Read `docs/openapi-WIP.yaml` at startup, look up
  schemas by `operationId`. Single source of truth.
- Reflection-derived from Go arg types annotated on each route.
  Less spec-coupling, fuzzier output schemas.
- Hand-written per-tool. Worst — two copies to drift.

### D3 — Frame format wire details

- **(Recommended)** LSP-style `Content-Length:` headers exactly as
  written above. Reuses LSP/DAP tooling mental model.
- Roll-our-own length-prefix (4-byte big-endian). Marginally smaller,
  no header parser. Doesn't add value.
- NDJSON. Easier to debug with `tail -f`. Breaks on un-escaped newlines.
  Already argued against.

### D4 — Streaming over MCP

- **(Recommended)** Refuse — MCP routes can't be `WithStreaming()`. If
  an LLM needs `/events`, write a wrapper tool that polls.
- Buffer the stream and return one final list. Memory unbounded.
- Define a custom MCP "subscribe" extension. Off-spec.

### D5 — Cancellation propagation

- **(Recommended)** IPC `cancel` frame cancels the request's context.
  HTTP cancellation comes from `r.Context()` naturally. MCP has no
  cancellation model.
- Add a timeout per request. Mostly orthogonal — can layer on top.

### D6 — Auth boundary

- **(Recommended for v1)** HTTP transport applies bearer-auth
  middleware; IPC and MCP inherit the parent process owner. No
  per-request auth in the mux itself.
- Move auth into the mux as a `RouteOption(WithAuth(scope))`. More
  uniform; complicates the cross-transport story.

---

## Why this extends cleanly to HTTP and MCP — short version

- The mux is just `(method, path, query, headers, body) → (status, body|stream)`.
  Every transport's translation step is mechanical and small (≤ 80 LOC
  each, including streaming).
- Handlers never touch transport details. The same `handleListMigrations`
  function answers an IPC frame, an HTTP GET, and an MCP `migrate_status`
  invocation — and one set of tests covers all three.
- `Stream` handlers degrade gracefully: HTTP exposes them as SSE, IPC as
  chunk frames, MCP refuses to register them. No transport has to fake
  capabilities it doesn't have.
- Events are first-class on the bus, not transport-specific. Adding a
  WebSocket transport later means writing one more adapter — handlers
  stay untouched.
- The OpenAPI spec doubles as the MCP tool-schema source. One spec, three
  transports, zero hand-written duplication.

If we punted on the mux abstraction and wired HTTP straight into
handlers, retrofitting IPC and MCP later would mean rewriting the
handlers. Doing it this way costs ~150 LOC of mux infrastructure up
front and saves doubling the handler surface for every new transport.
