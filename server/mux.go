// Package server is gindog's transport-agnostic request mux.
//
// Handlers receive a [Request] and return a [Response]. The mux maps
// (method, path) tuples to handlers and exposes a single [Mux.Dispatch]
// entry point that every transport adapter (IPC, HTTP, MCP) calls into.
// See docs/server-design-WIP.md for the why.
package server

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// Request is the transport-agnostic input to every handler.
//
// Body is left as raw JSON so each handler decodes into its own argument
// type — keeps the mux free of generics. Params holds path-pattern
// captures (e.g. for "/migrations/{version}", Params["version"] is the
// matched segment). Headers carries only transport-relevant entries
// (Authorization, Idempotency-Key) — bulk request metadata stays out.
type Request struct {
	Ctx     context.Context
	Method  string
	Path    string
	Params  map[string]string
	Query   url.Values
	Headers map[string]string
	Body    json.RawMessage
}

// Response is the transport-agnostic output of every handler.
//
// Exactly one of Body or Stream should be set. Status without either
// signals a no-body response (typically 204). Headers are optional;
// transports may ignore them (MCP, for instance, has no header concept).
type Response struct {
	Status  int
	Headers map[string]string
	Body    any
	Stream  Stream
}

// Handler is the signature every gindog operation implements. Handlers
// are pure functions of their [Request]; they don't know which transport
// invoked them.
type Handler func(req *Request) Response

// MCPMeta marks a route for inclusion in the MCP tool list.
type MCPMeta struct {
	Name    string // tool name as exposed to MCP clients
	Confirm bool   // require confirm:true argument before invocation
}

// Mux maps (method, path) tuples to handlers. Routes are matched in
// registration order, so register specific routes ("/migrations/up")
// before parameterized ones ("/migrations/{version}").
type Mux struct {
	routes []*Route
}

// Route is the registered handler entry. Exported so transport adapters
// can iterate routes (e.g. the MCP adapter builds its tool list this way).
type Route struct {
	Method  string
	Pattern string
	Handler Handler
	MCP     *MCPMeta
	Stream  bool
	Summary string
	OpID    string // matches operationId in docs/openapi-WIP.yaml

	re     *regexp.Regexp
	params []string
}

// RouteOption configures a route at registration time.
type RouteOption func(*Route)

// WithMCP exposes the route as an MCP tool.
func WithMCP(name string, confirm bool) RouteOption {
	return func(r *Route) { r.MCP = &MCPMeta{Name: name, Confirm: confirm} }
}

// WithStreaming marks the route as producing a [Stream] response.
// Transports without a streaming model (MCP) refuse to register it.
func WithStreaming() RouteOption {
	return func(r *Route) { r.Stream = true }
}

// WithSummary attaches a short description (used by MCP tool descriptions
// and HTTP discovery endpoints).
func WithSummary(s string) RouteOption {
	return func(r *Route) { r.Summary = s }
}

// WithOpID ties the route to an OpenAPI operationId so other tooling
// (MCP schema lookup, doc generation) can correlate.
func WithOpID(id string) RouteOption {
	return func(r *Route) { r.OpID = id }
}

// NewMux returns an empty mux.
func NewMux() *Mux { return &Mux{} }

// Handle registers a route. The pattern uses "{name}" segments for path
// captures; everything else is matched literally. Method is matched
// case-sensitively (use upper-case verbs).
func (m *Mux) Handle(method, pattern string, h Handler, opts ...RouteOption) {
	r := compile(method, pattern, h)
	for _, o := range opts {
		o(r)
	}
	m.routes = append(m.routes, r)
}

// Routes returns the registered routes. Slice is shared; do not mutate.
func (m *Mux) Routes() []*Route { return m.routes }

// Dispatch is the single entry point every transport calls. It runs the
// matched handler synchronously and returns its [Response]. Transports
// handle concurrency (one goroutine per request) and stream pumping
// around this call.
func (m *Mux) Dispatch(ctx context.Context, method, path string,
	query url.Values, headers map[string]string, body json.RawMessage) Response {

	for _, r := range m.routes {
		if r.Method != method {
			continue
		}
		params, ok := r.match(path)
		if !ok {
			continue
		}
		return r.Handler(&Request{
			Ctx:     ctx,
			Method:  method,
			Path:    path,
			Params:  params,
			Query:   query,
			Headers: headers,
			Body:    body,
		})
	}
	// Method-not-allowed vs not-found: walk again to see if the path
	// would match under a different verb, so clients get a more
	// actionable error.
	for _, r := range m.routes {
		if _, ok := r.match(path); ok {
			return Problem(405, "method not allowed",
				"path "+path+" exists, but not for method "+method)
		}
	}
	return Problem(404, "not found", "no route matches "+method+" "+path)
}

// compile turns "/sessions/{sessionId}/migrations/{version}" into a
// regex matcher plus the ordered list of param names. Patterns are
// anchored; trailing slashes are not significant on input but the
// compiled regex requires the exact shape.
func compile(method, pattern string, h Handler) *Route {
	trimmed := strings.Trim(pattern, "/")
	var (
		params []string
		buf    strings.Builder
	)
	buf.WriteString("^")
	if trimmed == "" {
		buf.WriteString("/?")
	} else {
		for _, seg := range strings.Split(trimmed, "/") {
			buf.WriteString("/")
			if len(seg) > 1 && seg[0] == '{' && seg[len(seg)-1] == '}' {
				params = append(params, seg[1:len(seg)-1])
				buf.WriteString(`([^/]+)`)
			} else {
				buf.WriteString(regexp.QuoteMeta(seg))
			}
		}
	}
	buf.WriteString("/?$")
	return &Route{
		Method:  method,
		Pattern: pattern,
		Handler: h,
		re:      regexp.MustCompile(buf.String()),
		params:  params,
	}
}

func (r *Route) match(path string) (map[string]string, bool) {
	m := r.re.FindStringSubmatch(path)
	if m == nil {
		return nil, false
	}
	if len(r.params) == 0 {
		return nil, true
	}
	out := make(map[string]string, len(r.params))
	for i, name := range r.params {
		out[name] = m[i+1]
	}
	return out, true
}
