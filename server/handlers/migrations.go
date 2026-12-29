package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/2kims/peng"
	"github.com/2kims/peng/eventbus"
	"github.com/2kims/peng/internal/order"
	"github.com/2kims/peng/server"
)

// RegisterMigrations installs the migration handlers viz uses. Apply
// ops (up/down/redo/reset) are deferred to a later PR; they require a
// confirmation/diff dance that's separate from the read/edit surface
// viz needs for the migration pane.
func RegisterMigrations(m *server.Mux, d *Deps) {
	m.Handle("GET", "/migrations", func(req *server.Request) server.Response {
		return handleListMigrations(req, d)
	},
		server.WithMCP("migrate_status", false),
		server.WithSummary("List migrations with applied state"),
		server.WithOpID("listMigrations"))

	m.Handle("GET", "/migrations/head", func(req *server.Request) server.Response {
		return handleMigrationsHead(req, d)
	},
		server.WithMCP("migrate_version", false),
		server.WithSummary("Current head version"),
		server.WithOpID("getHead"))

	m.Handle("GET", "/migrations/drift", func(req *server.Request) server.Response {
		return handleDrift(req, d)
	},
		server.WithMCP("drift_check", false),
		server.WithSummary("Detect checksum / orphan / out-of-order drift"),
		server.WithOpID("getDrift"))

	// Specific verbs first; parameterized fallback last so /migrations/up
	// doesn't get captured as `{version}` = "up".
	m.Handle("GET", "/migrations/{version}", func(req *server.Request) server.Response {
		return handleGetMigration(req, d)
	},
		server.WithSummary("Get a migration's bodies + paths"),
		server.WithOpID("getMigration"))

	m.Handle("POST", "/migrations", func(req *server.Request) server.Response {
		return handleCreateMigration(req, d)
	},
		server.WithMCP("migrate_create", false),
		server.WithSummary("Create a migration (with optional SQL bodies)"),
		server.WithOpID("createMigration"))

	m.Handle("PUT", "/migrations/{version}", func(req *server.Request) server.Response {
		return handleUpdateMigration(req, d)
	},
		server.WithSummary("Update migration bodies (drift-guarded)"),
		server.WithOpID("updateMigration"))

	m.Handle("DELETE", "/migrations/{version}", func(req *server.Request) server.Response {
		return handleDeleteMigration(req, d)
	},
		server.WithSummary("Delete an unrun migration"),
		server.WithOpID("deleteMigration"))
}

// --- read ops ----------------------------------------------------------

func handleListMigrations(req *server.Request, d *Deps) server.Response {
	if d.Provider == nil {
		return server.Problem(503, "provider unavailable",
			"peng serve was started without a database connection")
	}
	statuses, err := d.Provider.Status(req.Ctx)
	if err != nil {
		return server.Problem(500, "status query failed", err.Error())
	}
	return server.JSON(200, map[string]any{"migrations": statuses})
}

func handleMigrationsHead(req *server.Request, d *Deps) server.Response {
	if d.Provider == nil {
		return server.Problem(503, "provider unavailable", "no database connection")
	}
	statuses, err := d.Provider.Status(req.Ctx)
	if err != nil {
		return server.Problem(500, "status query failed", err.Error())
	}
	var head *peng.MigrationStatus
	for i := range statuses {
		s := &statuses[i]
		// Status lists migrations in the order Up applies them.
		if s.Applied {
			head = s
		}
	}
	if head == nil {
		return server.JSON(200, map[string]any{"version": nil, "name": ""})
	}
	return server.JSON(200, map[string]any{
		"version": head.Migration.Version,
		"name":    head.Migration.Name,
	})
}

func handleDrift(req *server.Request, d *Deps) server.Response {
	if d.Provider == nil {
		return server.Problem(503, "provider unavailable", "no database connection")
	}
	report, err := d.Provider.Drift(req.Ctx)
	if err != nil {
		return server.Problem(500, "drift query failed", err.Error())
	}
	return server.JSON(200, report)
}

func handleGetMigration(req *server.Request, d *Deps) server.Response {
	version := req.Params["version"]
	migs, err := peng.CollectMigrations(d.MigrationsDir)
	if err != nil {
		return server.Problem(500, "collect migrations", err.Error())
	}
	for _, m := range migs {
		if m.Version != version {
			continue
		}
		applied := false
		if d.Provider != nil {
			statuses, err := d.Provider.Status(req.Ctx)
			if err == nil {
				for _, s := range statuses {
					if s.Migration.Version == version {
						applied = s.Applied
						break
					}
				}
			}
		}
		return server.JSON(200, map[string]any{
			"version":   m.Version,
			"name":      m.Name,
			"up_sql":    m.UpSQL,
			"down_sql":  m.DownSQL,
			"up_path":   m.UpPath,
			"down_path": m.DownPath,
			"applied":   applied,
		})
	}
	return server.Problem(404, "not found",
		fmt.Sprintf("no migration with version %q", version))
}

// --- write ops ---------------------------------------------------------

type createMigrationReq struct {
	Name    string `json:"name"`
	UpSQL   string `json:"up_sql"`
	DownSQL string `json:"down_sql"`
}

func handleCreateMigration(req *server.Request, d *Deps) server.Response {
	var body createMigrationReq
	if len(req.Body) > 0 {
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return server.Problem(400, "invalid body", err.Error())
		}
	}
	if body.Name == "" {
		return server.Problem(400, "name is required",
			"POST /migrations needs a non-empty name")
	}
	m, err := peng.CreateMigration(d.MigrationsDir, body.Name,
		&peng.CreateMigrationOptions{UpSQL: body.UpSQL, DownSQL: body.DownSQL})
	if err != nil {
		if errors.Is(err, peng.ErrInvalidMigrationName) {
			return server.Problem(400, "invalid name", err.Error())
		}
		return server.Problem(500, "create migration failed", err.Error())
	}
	publishMigrationEvent(d, "migration_added", m.Version, m.Name, "api")
	return server.JSON(201, map[string]any{
		"version":   m.Version,
		"name":      m.Name,
		"up_sql":    m.UpSQL,
		"down_sql":  m.DownSQL,
		"up_path":   m.UpPath,
		"down_path": m.DownPath,
	})
}

type updateMigrationReq struct {
	UpSQL   *string `json:"up_sql"`
	DownSQL *string `json:"down_sql"`
}

func handleUpdateMigration(req *server.Request, d *Deps) server.Response {
	version := req.Params["version"]
	if version == "" {
		return server.Problem(400, "version is required", "")
	}
	var body updateMigrationReq
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return server.Problem(400, "invalid body", err.Error())
	}
	if body.UpSQL == nil && body.DownSQL == nil {
		return server.Problem(400, "no fields to update",
			"PUT body must include up_sql and/or down_sql")
	}

	migs, err := peng.CollectMigrations(d.MigrationsDir)
	if err != nil {
		return server.Problem(500, "collect migrations", err.Error())
	}
	var found *peng.Migration
	for i := range migs {
		if migs[i].Version == version {
			found = &migs[i]
			break
		}
	}
	if found == nil {
		return server.Problem(404, "not found",
			fmt.Sprintf("no migration with version %q", version))
	}

	if body.UpSQL != nil {
		if resp, refused := refuseOrdered(d, version, body.UpSQL); refused {
			return resp
		}
	}

	// Drift guard: refuse to update an applied migration whose on-disk
	// content already matches the recorded checksum (i.e. nothing has
	// drifted yet). Editing it would silently create the "checksum
	// changed" drift kind that drift_check warns about.
	applied, recordedChecksum := false, ""
	if d.Provider != nil {
		statuses, err := d.Provider.Status(req.Ctx)
		if err == nil {
			for _, s := range statuses {
				if s.Migration.Version == version {
					applied = s.Applied
					recordedChecksum = s.AppliedChecksum
					break
				}
			}
		}
	}
	if applied {
		currentChecksum := sha256Hex(found.UpSQL)
		if recordedChecksum != "" && currentChecksum == recordedChecksum {
			return server.Problem(409, "applied migration is read-only",
				"this migration has been applied and matches its recorded checksum; "+
					"create a new migration instead of editing it")
		}
	}

	if body.UpSQL != nil {
		if err := os.WriteFile(found.UpPath, []byte(*body.UpSQL), 0o644); err != nil {
			return server.Problem(500, "write up.sql failed", err.Error())
		}
		found.UpSQL = *body.UpSQL
	}
	if body.DownSQL != nil {
		if err := os.WriteFile(found.DownPath, []byte(*body.DownSQL), 0o644); err != nil {
			return server.Problem(500, "write down.sql failed", err.Error())
		}
	}
	publishMigrationEvent(d, "migration_modified", version, found.Name, "api")
	return server.JSON(200, map[string]any{
		"version":          version,
		"current_checksum": sha256Hex(found.UpSQL),
	})
}

func handleDeleteMigration(req *server.Request, d *Deps) server.Response {
	version := req.Params["version"]
	if version == "" {
		return server.Problem(400, "version is required", "")
	}
	if d.Provider != nil {
		statuses, err := d.Provider.Status(req.Ctx)
		if err == nil {
			for _, s := range statuses {
				if s.Migration.Version == version && s.Applied {
					return server.Problem(409, "applied migration is read-only",
						"revert with /migrations/down before deleting, or create a new migration")
				}
			}
		}
	}
	if resp, refused := refuseOrdered(d, version, nil); refused {
		return resp
	}
	migs, err := peng.CollectMigrations(d.MigrationsDir)
	if err != nil {
		return server.Problem(500, "collect migrations", err.Error())
	}
	for _, m := range migs {
		if m.Version != version {
			continue
		}
		if err := os.Remove(m.UpPath); err != nil && !os.IsNotExist(err) {
			return server.Problem(500, "remove up.sql failed", err.Error())
		}
		if err := os.Remove(m.DownPath); err != nil && !os.IsNotExist(err) {
			return server.Problem(500, "remove down.sql failed", err.Error())
		}
		publishMigrationEvent(d, "migration_deleted", version, m.Name, "api")
		return server.NoContent()
	}
	return server.Problem(404, "not found",
		fmt.Sprintf("no migration with version %q", version))
}

// --- helpers -----------------------------------------------------------

// refuseOrdered refuses to change a migration that is in the migration
// order file: shared databases may have applied it, and `peng up` checks
// its file against the line. newUpSQL is the SQL to write, nil for a
// delete; writing back what the line has a checksum of is allowed.
func refuseOrdered(d *Deps, version string, newUpSQL *string) (server.Response, bool) {
	cfg := peng.Config{MigrationsDir: d.MigrationsDir}
	if c, ok := d.Provider.(interface{ Config() peng.Config }); ok {
		cfg.RequireOrder = c.Config().RequireOrder
	}
	set, err := order.LoadEntries(cfg)
	if err != nil {
		return server.Problem(500, "read migrations", err.Error()), true
	}
	for _, e := range set.Entries {
		if e.Version == version && (newUpSQL == nil || sha256Hex(*newUpSQL) != e.Checksum) {
			return server.Problem(409, "migration is in the order file",
				"shared databases may already have applied it; create a new migration instead"), true
		}
	}
	return server.Response{}, false
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func publishMigrationEvent(d *Deps, kind, version, name, source string) {
	if d == nil || d.Bus == nil {
		return
	}
	d.Bus.Publish(eventbus.Event{
		Kind: kind,
		Payload: map[string]string{
			"version": version,
			"name":    name,
			"source":  source,
		},
	})
}
