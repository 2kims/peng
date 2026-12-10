package handlers

import (
	"encoding/json"

	"github.com/2kims/peng/server"
)

// RegisterSchema installs the schema endpoints viz uses. Dump/apply/diff
// land in a later PR — viz currently only needs the typed model and
// the pending-migrations preview.
func RegisterSchema(m *server.Mux, d *Deps) {
	m.Handle("GET", "/schema/model", func(req *server.Request) server.Response {
		return handleSchemaModel(req, d)
	},
		server.WithMCP("schema_model", false),
		server.WithSummary("Live schema as typed JSON"),
		server.WithOpID("getSchemaModel"))

	m.Handle("POST", "/schema/preview", func(req *server.Request) server.Response {
		return handleSchemaPreview(req, d)
	},
		server.WithMCP("schema_preview", false),
		server.WithSummary("Preview pending migrations' effect"),
		server.WithOpID("previewSchema"))
}

func handleSchemaModel(req *server.Request, d *Deps) server.Response {
	if d.Provider == nil {
		return server.Problem(503, "provider unavailable", "no database connection")
	}
	schema, err := d.Provider.SchemaModel(req.Ctx)
	if err != nil {
		return server.Problem(500, "schema introspection failed", err.Error())
	}
	return server.JSON(200, schema)
}

type schemaPreviewReq struct {
	LiveDSN    string `json:"live_dsn"`
	ScratchDSN string `json:"scratch_dsn"`
	// IncludeModels asks the server to return typed before/after
	// schema models alongside the textual diff. Used by peng-tui's
	// diagram-diff modal; default false so existing callers don't pay
	// the extra introspection cost.
	IncludeModels bool `json:"include_models"`
}

// schemaPreviewReq accepts both schema_preview's original fields and
// the optional `include_models` flag added in v0.4 for the diagram
// diff modal. Default behavior (no `include_models`) is unchanged.
func handleSchemaPreview(req *server.Request, d *Deps) server.Response {
	if d.Provider == nil {
		return server.Problem(503, "provider unavailable", "no database connection")
	}
	var body schemaPreviewReq
	if len(req.Body) > 0 {
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return server.Problem(400, "invalid body", err.Error())
		}
	}
	live := body.LiveDSN
	if live == "" {
		live = d.LiveDSN
	}
	if live == "" {
		return server.Problem(400, "live_dsn required",
			"no live DSN configured on the server and none provided in the request body")
	}
	scratch := body.ScratchDSN
	if scratch == "" {
		scratch = d.ScratchDSN
	}

	// Inner helper: run against a concrete scratch DSN. Picks
	// SchemaPreviewModels when typed models were requested so a single
	// auto-scratch lifecycle covers both calls.
	doPreview := func(sc string) (any, error) {
		if body.IncludeModels {
			diff, before, after, err := d.Provider.SchemaPreviewModels(req.Ctx, live, sc)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"diff":   diff,
				"before": before,
				"after":  after,
			}, nil
		}
		diff, err := d.Provider.SchemaPreview(req.Ctx, live, sc)
		if err != nil {
			return nil, err
		}
		return map[string]any{"diff": diff}, nil
	}

	// When the caller doesn't provide a scratch DSN (and the server
	// isn't configured with one), ask the Provider for a transient
	// scratch database next to the live one (for Postgres, a temporary
	// database on the same instance) which it removes on completion.
	// Mirrors what `peng schema preview` does in cli/schema.go.
	if scratch == "" {
		var out any
		err := d.Provider.WithScratch(req.Ctx, live, func(sc string) error {
			v, err := doPreview(sc)
			out = v
			return err
		})
		if err != nil {
			return server.Problem(500, "schema preview failed", err.Error())
		}
		return server.JSON(200, out)
	}

	out, err := doPreview(scratch)
	if err != nil {
		return server.Problem(500, "schema preview failed", err.Error())
	}
	return server.JSON(200, out)
}
