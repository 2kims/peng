package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/generator"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// mcpServer holds the shared per-process state for the MCP stdio
// server: one Provider (which owns its pool internally), so the
// per-call overhead drops from "open + ping + close ~5ms" to
// "acquire a pooled conn (microseconds)". The Provider here is the
// cli.Provider interface so the MCP server works against any
// dialect.
type mcpServer struct {
	cfg      *fileConfig
	provider Provider
}

func runMCP(ctx context.Context, _ []string) error {
	cfg, err := loadFileConfig(defaultConfigPath)
	if err != nil {
		return err
	}

	provider, err := openProvider(ctx, cfg)
	if err != nil {
		return err
	}
	defer provider.Close()

	s := &mcpServer{cfg: cfg, provider: provider}

	srv := server.NewMCPServer(
		"peng", Version,
		server.WithToolCapabilities(false),
	)
	s.registerTools(srv)
	return server.ServeStdio(srv)
}

func (s *mcpServer) registerTools(srv *server.MCPServer) {
	srv.AddTool(
		mcp.NewTool("migrate_status",
			mcp.WithDescription("List every migration in the migrations directory with its applied state, applied_at timestamp, and duration."),
		),
		s.handleMigrateStatus,
	)
	srv.AddTool(
		mcp.NewTool("migrate_version",
			mcp.WithDescription("Return the version string of the most recently applied migration, or empty if none have been applied."),
		),
		s.handleMigrateVersion,
	)
	srv.AddTool(
		mcp.NewTool("migrate_up",
			mcp.WithDescription("Apply every pending migration in version order or, with a migration order file, in the order of that file. Each migration runs in its own transaction along with its bookkeeping row."),
			mcp.WithBoolean("dev", mcp.Description("Development databases only: also apply migrations that are not in the migration order file yet.")),
		),
		s.handleMigrateUp,
	)
	srv.AddTool(
		mcp.NewTool("migrate_down",
			mcp.WithDescription("DESTRUCTIVE. Revert the most recently applied migration. Requires confirm:true."),
			mcp.WithBoolean("confirm", mcp.Required(), mcp.Description("Must be true. This operation reverts schema changes and may drop data.")),
		),
		s.handleMigrateDown,
	)
	srv.AddTool(
		mcp.NewTool("migrate_redo",
			mcp.WithDescription("DESTRUCTIVE. Revert the most recent migration, then reapply it. Useful when iterating on a migration's SQL. Requires confirm:true."),
			mcp.WithBoolean("confirm", mcp.Required(), mcp.Description("Must be true. The revert step runs the down SQL.")),
			mcp.WithBoolean("dev", mcp.Description("Development databases only: also apply migrations that are not in the migration order file yet.")),
		),
		s.handleMigrateRedo,
	)
	srv.AddTool(
		mcp.NewTool("migrate_reset",
			mcp.WithDescription("DESTRUCTIVE. Revert every applied migration in turn. Leaves the database at version zero. Requires confirm:true."),
			mcp.WithBoolean("confirm", mcp.Required(), mcp.Description("Must be true. This drops every peng-managed schema object.")),
		),
		s.handleMigrateReset,
	)
	srv.AddTool(
		mcp.NewTool("migrate_create",
			mcp.WithDescription("Create a new migration pair (.up.sql + .down.sql) with empty templates. Name must be snake_case."),
			mcp.WithString("name", mcp.Required(), mcp.Description("Snake-case identifier, e.g. add_users_table.")),
		),
		s.handleMigrateCreate,
	)
	srv.AddTool(
		mcp.NewTool("migrate_validate",
			mcp.WithDescription("Validate the user's sqlc queries against the migrated schema by running sqlc compile. Returns sqlc's output verbatim on failure."),
			mcp.WithString("sqlc_config", mcp.Description("Optional path to the project's sqlc.yaml. Defaults to ./sqlc.yaml.")),
		),
		s.handleMigrateValidate,
	)

	srv.AddTool(
		mcp.NewTool("seed_status",
			mcp.WithDescription("List every registered seed with its applied state and applied_at timestamp."),
		),
		s.handleSeedStatus,
	)
	srv.AddTool(
		mcp.NewTool("seed_apply",
			mcp.WithDescription("Run a registered seed. The peng_seeds bookkeeping table prevents re-runs by default; pass force:true to opt out. Either name or all is required."),
			mcp.WithString("name", mcp.Description("Seed name to run. Mutually exclusive with all.")),
			mcp.WithBoolean("all", mcp.Description("Run every registered seed in version order.")),
			mcp.WithBoolean("force", mcp.Description("Re-run a seed even if it has already been applied.")),
		),
		s.handleSeedApply,
	)
	srv.AddTool(
		mcp.NewTool("seed_create",
			mcp.WithDescription("Scaffold a new seed package (query.sql + runner.go + sqlc-generated code). Name must be snake_case."),
			mcp.WithString("name", mcp.Required(), mcp.Description("Snake-case identifier; doubles as the seed's Go package name.")),
		),
		s.handleSeedCreate,
	)
	srv.AddTool(
		mcp.NewTool("generate",
			mcp.WithDescription("Regenerate the peng-managed sqlc config, the seed registry, and per-seed query.sql.go code. Idempotent."),
		),
		s.handleGenerate,
	)
	srv.AddTool(
		mcp.NewTool("drift_check",
			mcp.WithDescription("Detect drift: applied migrations whose .up.sql file was modified after apply (checksum_changed), applied rows whose .up.sql is missing (orphaned), pending migrations older than the current head (out_of_order), or lines of the migration order file that do not match the files (order_mismatch). Returns an issues array."),
		),
		s.handleDriftCheck,
	)
	srv.AddTool(
		mcp.NewTool("schema_dump",
			mcp.WithDescription("Snapshot the current schema to a file. Writes a peng-headered schema.sql containing the cumulative DDL (excluding peng bookkeeping tables). Requires pg_dump on PATH."),
			mcp.WithString("output", mcp.Description("Path to write the snapshot. Defaults to peng/schema.sql.")),
		),
		s.handleSchemaDump,
	)
	srv.AddTool(
		mcp.NewTool("schema_apply",
			mcp.WithDescription("DESTRUCTIVE. Apply a snapshot file to a FRESH database (refuses if peng_migrations has any rows). Backfills bookkeeping for every migration <= head_version. Requires confirm:true."),
			mcp.WithBoolean("confirm", mcp.Required(), mcp.Description("Must be true. This runs schema-level DDL against the target database.")),
			mcp.WithString("file", mcp.Description("Snapshot file path. Defaults to peng/schema.sql.")),
		),
		s.handleSchemaApply,
	)
	srv.AddTool(
		mcp.NewTool("schema_diff",
			mcp.WithDescription("Diff the live database against what migrations declare. Applies migrations to a caller-provided scratch database, pg_dumps both, normalizes pg_dump noise, returns a unified diff. Empty diff = no drift. Requires pg_dump on PATH and a scratch_dsn pointing at an empty database (peng does not create or drop it)."),
			mcp.WithString("scratch_dsn", mcp.Required(), mcp.Description("DSN of an empty scratch database where migrations are applied for comparison.")),
			mcp.WithString("live_dsn", mcp.Description("DSN of the live database. Defaults to peng.yaml's database_url.")),
		),
		s.handleSchemaDiff,
	)
	srv.AddTool(
		mcp.NewTool("schema_preview",
			mcp.WithDescription("Show what `peng up` would change without touching live. Mirrors the live database (schema + applied-migrations bookkeeping) onto a scratch database, captures the pre-state, applies pending migrations on scratch, captures the post-state, and returns a unified diff. Empty diff = no pending migrations or none have schema effects."),
			mcp.WithString("scratch_dsn", mcp.Required(), mcp.Description("DSN of an empty scratch database.")),
			mcp.WithString("live_dsn", mcp.Description("DSN of the live database. Defaults to peng.yaml's database_url.")),
		),
		s.handleSchemaPreview,
	)
}

// ── handlers ─────────────────────────────────────────────────────

func (s *mcpServer) handleMigrateStatus(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	statuses, err := s.provider.Status(ctx)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("status", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{"migrations": statusesToOut(statuses)})
}

func (s *mcpServer) handleMigrateVersion(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	statuses, err := s.provider.Status(ctx)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("status", err), nil
	}
	var current string
	for _, st := range statuses {
		if st.Applied {
			current = st.Migration.Version
		}
	}
	return mcp.NewToolResultJSON(map[string]any{"current_version": current})
}

func (s *mcpServer) handleMigrateUp(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	dev := mcp.ParseBoolean(req, "dev", false)
	var late []string
	if dev {
		var err error
		if late, err = lateWarnings(ctx, s.provider); err != nil {
			return mcp.NewToolResultErrorFromErr("up", err), nil
		}
	}
	applied, err := up(ctx, s.provider, dev)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("up", err), nil
	}
	out := map[string]any{"applied": migrationsToOut(applied), "count": len(applied)}
	if len(late) > 0 {
		out["warnings"] = late
	}
	return mcp.NewToolResultJSON(out)
}

func (s *mcpServer) handleMigrateDown(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if err := requireConfirm(req); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if s.provider == nil {
		return mcp.NewToolResultError("provider not initialized"), nil
	}
	reverted, err := s.provider.Down(ctx)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("down", err), nil
	}
	var out any
	if reverted != nil {
		out = migrationToOut(*reverted)
	}
	return mcp.NewToolResultJSON(map[string]any{"reverted": out})
}

func (s *mcpServer) handleMigrateRedo(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if err := requireConfirm(req); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if s.provider == nil {
		return mcp.NewToolResultError("provider not initialized"), nil
	}
	dev := mcp.ParseBoolean(req, "dev", false)
	if err := checkUp(ctx, s.provider, dev); err != nil {
		return mcp.NewToolResultErrorFromErr("redo", err), nil
	}
	var late []string
	if dev {
		var err error
		if late, err = lateWarnings(ctx, s.provider); err != nil {
			return mcp.NewToolResultErrorFromErr("redo", err), nil
		}
	}
	reverted, err := s.provider.Down(ctx)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("revert step of redo", err), nil
	}
	if reverted == nil {
		// Nothing to redo; Up would apply every pending migration.
		return mcp.NewToolResultJSON(map[string]any{"reapplied": []migrationOut{}})
	}
	reapplied, err := up(ctx, s.provider, dev)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("reapply step of redo", err), nil
	}
	out := map[string]any{"reapplied": migrationsToOut(reapplied), "reverted": migrationToOut(*reverted)}
	if len(late) > 0 {
		out["warnings"] = late
	}
	return mcp.NewToolResultJSON(out)
}

func (s *mcpServer) handleMigrateReset(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if err := requireConfirm(req); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if s.provider == nil {
		return mcp.NewToolResultError("provider not initialized"), nil
	}
	reverted := []migrationOut{}
	for {
		m, err := s.provider.Down(ctx)
		if err != nil {
			return mcp.NewToolResultErrorFromErr("reset", err), nil
		}
		if m == nil {
			break
		}
		reverted = append(reverted, migrationToOut(*m))
	}
	return mcp.NewToolResultJSON(map[string]any{"reverted": reverted, "count": len(reverted)})
}

func (s *mcpServer) handleMigrateCreate(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name := mcp.ParseString(req, "name", "")
	if name == "" {
		return mcp.NewToolResultError("name is required"), nil
	}
	if !peng.MigrationNamePattern.MatchString(name) {
		return mcp.NewToolResultError(fmt.Sprintf("%q is not a valid migration name (snake_case, %s)", name, peng.MigrationNamePattern.String())), nil
	}
	m, err := peng.CreateMigration(resolveMigrationsDir(), name, nil)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("create migration", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{
		"version":   m.Version,
		"name":      m.Name,
		"up_path":   m.UpPath,
		"down_path": m.DownPath,
	})
}

func (s *mcpServer) handleMigrateValidate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cfgPath := mcp.ParseString(req, "sqlc_config", "sqlc.yaml")
	if _, err := os.Stat(cfgPath); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("no sqlc config at %s — pass sqlc_config or create one", cfgPath)), nil
	}
	out, err := runSqlcCompile(ctx, cfgPath)
	if err != nil {
		return mcp.NewToolResultJSON(map[string]any{"ok": false, "output": out, "error": err.Error()})
	}
	return mcp.NewToolResultJSON(map[string]any{"ok": true, "output": out})
}

func (s *mcpServer) handleSeedStatus(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	statuses, err := s.provider.SeedStatus(ctx)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("seed status", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{"seeds": seedStatusesToOut(statuses)})
}

func (s *mcpServer) handleSeedApply(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name := mcp.ParseString(req, "name", "")
	all := mcp.ParseBoolean(req, "all", false)
	force := mcp.ParseBoolean(req, "force", false)

	if !all && name == "" {
		return mcp.NewToolResultError("provide name or set all:true"), nil
	}
	if all && name != "" {
		return mcp.NewToolResultError("name and all are mutually exclusive"), nil
	}

	opts := []peng.ApplySeedOption{}
	if force {
		opts = append(opts, peng.WithForce())
	}

	if all {
		results, err := s.provider.ApplyAllSeeds(ctx, opts...)
		if err != nil {
			return mcp.NewToolResultErrorFromErr("seed apply", err), nil
		}
		return mcp.NewToolResultJSON(map[string]any{"results": seedResultsToOut(results)})
	}
	result, err := s.provider.ApplySeed(ctx, name, opts...)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("seed apply", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{"results": seedResultsToOut([]peng.SeedRunResult{*result})})
}

func (s *mcpServer) handleSeedCreate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name := mcp.ParseString(req, "name", "")
	if name == "" {
		return mcp.NewToolResultError("name is required"), nil
	}
	if !peng.MigrationNamePattern.MatchString(name) {
		return mcp.NewToolResultError(fmt.Sprintf("%q is not a valid seed name (snake_case, also valid Go identifier)", name)), nil
	}

	seedsDir, migrationsDir := resolveSeedsAndMigrationsDirs()
	dialect, err := detectProjectDialect()
	if err != nil {
		return mcp.NewToolResultErrorFromErr("detect dialect", err), nil
	}
	if err := os.MkdirAll(seedsDir, 0o755); err != nil {
		return mcp.NewToolResultErrorFromErr("create seeds dir", err), nil
	}
	version := time.Now().UTC().Format("20060102150405")
	dir := fmt.Sprintf("%s/%s_%s", seedsDir, version, name)
	if _, err := os.Stat(dir); err == nil {
		return mcp.NewToolResultError(fmt.Sprintf("%s already exists", dir)), nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return mcp.NewToolResultErrorFromErr("create seed dir", err), nil
	}
	seedPath := fmt.Sprintf("%s/seed.go", dir)
	queryPath := fmt.Sprintf("%s/query.sql", dir)
	if err := os.WriteFile(seedPath, []byte(fmt.Sprintf(goSeedTemplateFor(dialect), name)), 0o644); err != nil {
		return mcp.NewToolResultErrorFromErr("write seed.go", err), nil
	}
	if err := os.WriteFile(queryPath, []byte(fmt.Sprintf(goSeedQueryTemplate, name)), 0o644); err != nil {
		return mcp.NewToolResultErrorFromErr("write query.sql", err), nil
	}

	g := generator.NewForDialect(seedsDir, migrationsDir, dialect)
	if err := g.Generate(ctx); err != nil {
		return mcp.NewToolResultErrorFromErr("regenerate", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{
		"version": version, "name": name,
		"dir":        dir,
		"seed_path":  seedPath,
		"query_path": queryPath,
	})
}

func (s *mcpServer) handleSchemaPreview(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	pp, ok := s.provider.(schemaPreviewProvider)
	if !ok {
		return mcp.NewToolResultError("schema_preview: this dialect's Provider does not implement SchemaPreview"), nil
	}
	scratchDSN := mcp.ParseString(req, "scratch_dsn", "")
	if scratchDSN == "" {
		return mcp.NewToolResultError("schema_preview: scratch_dsn is required"), nil
	}
	liveDSN := mcp.ParseString(req, "live_dsn", "")
	if liveDSN == "" {
		if s.cfg == nil {
			return mcp.NewToolResultError("schema_preview: server config unavailable; pass live_dsn explicitly"), nil
		}
		liveDSN = s.cfg.DatabaseURL
	}
	diff, err := pp.SchemaPreview(ctx, liveDSN, scratchDSN)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("schema preview", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{
		"will_change": diff != "",
		"diff":        diff,
	})
}

func (s *mcpServer) handleSchemaDiff(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	dp, ok := s.provider.(schemaDiffProvider)
	if !ok {
		return mcp.NewToolResultError("schema_diff: this dialect's Provider does not implement SchemaDiff"), nil
	}
	scratchDSN := mcp.ParseString(req, "scratch_dsn", "")
	if scratchDSN == "" {
		return mcp.NewToolResultError("schema_diff: scratch_dsn is required"), nil
	}
	liveDSN := mcp.ParseString(req, "live_dsn", "")
	if liveDSN == "" {
		if s.cfg == nil {
			return mcp.NewToolResultError("schema_diff: server config unavailable; pass live_dsn explicitly"), nil
		}
		liveDSN = s.cfg.DatabaseURL
	}
	diff, err := dp.SchemaDiff(ctx, liveDSN, scratchDSN)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("schema diff", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{
		"drift": diff != "",
		"diff":  diff,
	})
}

func (s *mcpServer) handleSchemaDump(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	dp, ok := s.provider.(schemaDumpProvider)
	if !ok {
		return mcp.NewToolResultError("schema_dump: this dialect's Provider does not implement SchemaDump"), nil
	}
	output := mcp.ParseString(req, "output", defaultSchemaPath)
	if s.cfg == nil {
		return mcp.NewToolResultError("schema_dump: server config unavailable"), nil
	}
	snap, err := dp.SchemaDump(ctx, s.cfg.DatabaseURL)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("schema dump", err), nil
	}
	if err := os.MkdirAll(filepathDir(output), 0o755); err != nil {
		return mcp.NewToolResultErrorFromErr("create dir", err), nil
	}
	if err := snap.WriteTo(output); err != nil {
		return mcp.NewToolResultErrorFromErr("write snapshot", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{
		"path":         output,
		"dialect":      snap.Dialect,
		"head_version": snap.HeadVersion,
		"size_bytes":   len(snap.SQL),
	})
}

func (s *mcpServer) handleSchemaApply(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if err := requireConfirm(req); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	ap, ok := s.provider.(schemaApplyProvider)
	if !ok {
		return mcp.NewToolResultError("schema_apply: this dialect's Provider does not implement SchemaApply"), nil
	}
	file := mcp.ParseString(req, "file", defaultSchemaPath)
	snap, err := peng.ReadSnapshot(file)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("read snapshot", err), nil
	}
	if err := ap.SchemaApply(ctx, snap); err != nil {
		return mcp.NewToolResultErrorFromErr("schema apply", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{
		"applied":      true,
		"dialect":      snap.Dialect,
		"head_version": snap.HeadVersion,
		"file":         file,
	})
}

// filepathDir is a tiny local alias so this file doesn't need to
// import path/filepath just for one call.
func filepathDir(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' || p[i] == '\\' {
			return p[:i]
		}
	}
	return "."
}

func (s *mcpServer) handleDriftCheck(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	dp, ok := s.provider.(driftProvider)
	if !ok {
		return mcp.NewToolResultError("drift_check: this dialect's Provider does not implement Drift"), nil
	}
	report, err := dp.Drift(ctx)
	if err != nil {
		return mcp.NewToolResultErrorFromErr("drift", err), nil
	}
	return mcp.NewToolResultJSON(driftReportToOut(report))
}

func (s *mcpServer) handleGenerate(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	seedsDir, migrationsDir := resolveSeedsAndMigrationsDirs()
	dialect, err := detectProjectDialect()
	if err != nil {
		return mcp.NewToolResultErrorFromErr("detect dialect", err), nil
	}
	g := generator.NewForDialect(seedsDir, migrationsDir, dialect)
	if err := g.Generate(ctx); err != nil {
		return mcp.NewToolResultErrorFromErr("regenerate", err), nil
	}
	return mcp.NewToolResultJSON(map[string]any{"ok": true})
}

// ── helpers ─────────────────────────────────────────────────────

func requireConfirm(req mcp.CallToolRequest) error {
	if !mcp.ParseBoolean(req, "confirm", false) {
		return fmt.Errorf("destructive operation: pass confirm:true to proceed")
	}
	return nil
}
