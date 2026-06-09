package handlers

import (
	"fmt"

	"github.com/2kims/gindog"
	"github.com/2kims/gindog/server"
)

func RegisterQueries(m *server.Mux, d *Deps) {
	m.Handle("GET", "/queries", func(req *server.Request) server.Response {
		return handleListQueries(req, d)
	},
		server.WithSummary("List available named queries"),
		server.WithOpID("listQueries"))

	m.Handle("GET", "/queries/{name}", func(req *server.Request) server.Response {
		return handleGetQuery(req, d)
	},
		server.WithSummary("Get a named query definition with SQL"),
		server.WithOpID("getQuery"))
}

func handleListQueries(_ *server.Request, d *Deps) server.Response {
	dir := d.QueriesDir
	if dir == "" {
		dir = gindog.DefaultQueriesDir
	}
	queries, err := gindog.DiscoverQueries(dir)
	if err != nil {
		return server.Problem(500, "discover queries failed", err.Error())
	}
	out := make([]map[string]any, len(queries))
	for i, q := range queries {
		out[i] = queryToMap(q, false)
	}
	return server.JSON(200, map[string]any{"queries": out})
}

func handleGetQuery(req *server.Request, d *Deps) server.Response {
	name := req.Params["name"]
	dir := d.QueriesDir
	if dir == "" {
		dir = gindog.DefaultQueriesDir
	}
	queries, err := gindog.DiscoverQueries(dir)
	if err != nil {
		return server.Problem(500, "discover queries failed", err.Error())
	}
	for _, q := range queries {
		if q.Name == name {
			return server.JSON(200, queryToMap(q, true))
		}
	}
	return server.Problem(404, "not found", fmt.Sprintf("no query named %q", name))
}

func queryToMap(q *gindog.QueryDef, includeSQL bool) map[string]any {
	params := make([]map[string]any, len(q.Params))
	for i, p := range q.Params {
		params[i] = map[string]any{
			"name":        p.Name,
			"type":        p.Type,
			"description": p.Description,
		}
	}
	m := map[string]any{
		"name":        q.Name,
		"description": q.Description,
		"params":      params,
	}
	if includeSQL {
		m["sql"] = q.SQL
	}
	return m
}
