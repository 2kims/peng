package server

import (
	"context"
	"encoding/json"
	"testing"
)

func TestPatternMatch(t *testing.T) {
	cases := []struct {
		pattern  string
		path     string
		want     bool
		wantVars map[string]string
	}{
		{"/healthz", "/healthz", true, nil},
		{"/healthz", "/healthz/", true, nil},
		{"/migrations/{version}", "/migrations/20260101120000", true,
			map[string]string{"version": "20260101120000"}},
		{"/migrations/up", "/migrations/up", true, nil},
		{"/migrations/up", "/migrations/20260101", false, nil},
		{"/sessions/{sid}/migrations/{ver}",
			"/sessions/abc/migrations/20260101120000", true,
			map[string]string{"sid": "abc", "ver": "20260101120000"}},
		{"/migrations/{version}", "/migrations/20260101120000/extra", false, nil},
		{"/", "/", true, nil},
		{"/", "", true, nil},
	}
	for _, c := range cases {
		r := compile("GET", c.pattern, func(*Request) Response { return NoContent() })
		got, ok := r.match(c.path)
		if ok != c.want {
			t.Errorf("pattern %q vs %q: want match=%v got %v",
				c.pattern, c.path, c.want, ok)
			continue
		}
		if c.want && c.wantVars != nil {
			for k, v := range c.wantVars {
				if got[k] != v {
					t.Errorf("pattern %q vs %q: var %q = %q, want %q",
						c.pattern, c.path, k, got[k], v)
				}
			}
		}
	}
}

func TestMuxDispatchSpecificityOrder(t *testing.T) {
	m := NewMux()
	// Specific route first; parameterized fallback second. Registration
	// order is the only ordering signal.
	m.Handle("GET", "/migrations/up",
		func(*Request) Response { return JSON(200, "up") })
	m.Handle("GET", "/migrations/{version}",
		func(r *Request) Response { return JSON(200, r.Params["version"]) })

	res := m.Dispatch(context.Background(), "GET", "/migrations/up", nil, nil, nil)
	if got, _ := res.Body.(string); got != "up" {
		t.Errorf("specific route lost to parameterized one: got %q", got)
	}

	res = m.Dispatch(context.Background(), "GET", "/migrations/20260101", nil, nil, nil)
	if got, _ := res.Body.(string); got != "20260101" {
		t.Errorf("path var capture: got %q", got)
	}
}

func TestMuxDispatchNotFoundVsMethodNotAllowed(t *testing.T) {
	m := NewMux()
	m.Handle("GET", "/migrations", func(*Request) Response { return JSON(200, nil) })

	res := m.Dispatch(context.Background(), "GET", "/nope", nil, nil, nil)
	if res.Status != 404 {
		t.Errorf("unknown path: want 404, got %d", res.Status)
	}
	res = m.Dispatch(context.Background(), "POST", "/migrations", nil, nil, nil)
	if res.Status != 405 {
		t.Errorf("wrong verb: want 405, got %d", res.Status)
	}
}

func TestMuxRoutesIterable(t *testing.T) {
	m := NewMux()
	m.Handle("GET", "/a", func(*Request) Response { return NoContent() },
		WithMCP("get_a", false), WithOpID("getA"))
	m.Handle("POST", "/b", func(*Request) Response { return NoContent() },
		WithStreaming(), WithSummary("the b route"))

	routes := m.Routes()
	if len(routes) != 2 {
		t.Fatalf("want 2 routes, got %d", len(routes))
	}
	if routes[0].MCP == nil || routes[0].MCP.Name != "get_a" {
		t.Errorf("MCP metadata missing on route 0")
	}
	if !routes[1].Stream {
		t.Errorf("WithStreaming() not recorded")
	}
	if routes[1].Summary != "the b route" {
		t.Errorf("WithSummary() not recorded")
	}
}

func TestRequestBodyPassthrough(t *testing.T) {
	m := NewMux()
	type payload struct{ Name string }
	m.Handle("POST", "/echo", func(r *Request) Response {
		var p payload
		if err := json.Unmarshal(r.Body, &p); err != nil {
			return Problem(400, "bad body", err.Error())
		}
		return JSON(200, p)
	})
	body := []byte(`{"Name":"gindog"}`)
	res := m.Dispatch(context.Background(), "POST", "/echo", nil, nil, body)
	if res.Status != 200 {
		t.Fatalf("status: got %d, body: %v", res.Status, res.Body)
	}
	if p := res.Body.(payload); p.Name != "gindog" {
		t.Errorf("body roundtrip: %+v", p)
	}
}
