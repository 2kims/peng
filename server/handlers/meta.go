// Package handlers wires up route registrations for the peng server.
//
// Each function in this package is a [server.Handler]. They take a
// [*server.Request] and return a [server.Response] without knowing
// whether the request arrived over IPC, HTTP, or MCP. RegisterMeta
// (below) groups the always-on housekeeping routes; further files in
// this package will register migration / schema / seed / session
// handlers as those land.
package handlers

import (
	"github.com/2kims/peng/server"
)

// RegisterMeta installs /healthz, /readyz, /version, /info, /events
// against the mux. These work without a database connection and are
// the right smoke-test surface for verifying the transport stack.
func RegisterMeta(m *server.Mux, d *Deps) {
	m.Handle("GET", "/healthz", handleHealthz,
		server.WithSummary("Liveness probe"),
		server.WithOpID("getHealth"))

	m.Handle("GET", "/readyz", func(req *server.Request) server.Response {
		return handleReadyz(req, d)
	},
		server.WithSummary("Readiness probe"),
		server.WithOpID("getReady"))

	m.Handle("GET", "/version", func(req *server.Request) server.Response {
		return handleVersion(req, d)
	},
		server.WithSummary("Server + API versions"),
		server.WithOpID("getVersion"))

	m.Handle("GET", "/info", func(req *server.Request) server.Response {
		return handleInfo(req, d)
	},
		server.WithSummary("Effective configuration summary"),
		server.WithOpID("getInfo"))

	m.Handle("GET", "/events", func(req *server.Request) server.Response {
		return handleEvents(req, d)
	},
		server.WithStreaming(),
		server.WithSummary("Subscribe to change events"),
		server.WithOpID("subscribeEvents"))
}

func handleHealthz(req *server.Request) server.Response {
	return server.JSON(200, map[string]any{"ok": true})
}

func handleReadyz(_ *server.Request, d *Deps) server.Response {
	// Phase-1 smoke: no DB hook yet. /readyz reports always-ready and
	// the bus's dropped-event counter so basic /readyz wiring is in
	// place for later checks.
	checks := []map[string]any{{"name": "process", "ok": true}}
	if d != nil && d.Bus != nil {
		checks = append(checks, map[string]any{
			"name":   "eventbus",
			"ok":     true,
			"detail": d.Bus.Dropped(),
		})
	}
	return server.JSON(200, map[string]any{
		"ready":  true,
		"checks": checks,
	})
}

func handleVersion(_ *server.Request, d *Deps) server.Response {
	v := "0.0.0-unknown"
	if d != nil && d.Version != "" {
		v = d.Version
	}
	return server.JSON(200, map[string]any{
		"peng_version": v,
		"api_version":  1,
	})
}

func handleInfo(_ *server.Request, d *Deps) server.Response {
	// dialect and locker come from the Provider's Describer; with no
	// provider wired both are empty. Dirs/dsn-summary are still the
	// Phase-1 shell values.
	var dialect, locker string
	if d != nil && d.Provider != nil {
		dialect = d.Provider.Dialect()
		locker = d.Provider.LockKind()
	}
	return server.JSON(200, map[string]any{
		"dialect":          dialect,
		"migrations_dir":   ".peng/migrations",
		"seeds_dir":        ".peng/seeds",
		"live_dsn_summary": "",
		"has_scratch":      false,
		"locker":           locker,
	})
}

// handleEvents subscribes to the bus and streams events as SSE/IPC
// chunks. Closing the client connection cancels the request context,
// which ends the stream and unsubscribes from the bus.
func handleEvents(req *server.Request, d *Deps) server.Response {
	if d == nil || d.Bus == nil {
		return server.Problem(503, "events unavailable", "no event bus configured")
	}
	sub := d.Bus.Subscribe(128)

	// Adapt eventbus.Subscription's typed channel onto a chan any for
	// the generic ChannelStream — frames are JSON-encoded by the
	// transport, so 'any' is the right type at the seam.
	out := make(chan any, 128)
	go func() {
		defer close(out)
		for ev := range sub.Ch {
			select {
			case <-req.Ctx.Done():
				return
			case out <- ev:
			}
		}
	}()
	return server.Streaming(&server.ChannelStream{
		Ch:      out,
		OnClose: sub.Close,
	})
}
