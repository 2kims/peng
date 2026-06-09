package handlers

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/2kims/gindog"
	"github.com/2kims/gindog/eventbus"
)

// Provider is the slice of *pg.Provider's API that the server handlers
// actually call. Keeping it as an interface lets tests stub it with a
// fake and keeps the handlers package free of the pg → pgx dep graph
// (handlers only need this shape; serve.go wires the concrete provider).
type Provider interface {
	Status(ctx context.Context) ([]gindog.MigrationStatus, error)
	Drift(ctx context.Context) (gindog.DriftReport, error)
	SchemaModel(ctx context.Context) (*gindog.Schema, error)
	SchemaPreview(ctx context.Context, liveDSN, scratchDSN string) (string, error)
	// SchemaPreviewModels returns the same diff text as SchemaPreview plus
	// typed before/after schema models. Used by gindog-tui's diagram-diff
	// modal (Phase 4); other consumers can keep using SchemaPreview.
	SchemaPreviewModels(ctx context.Context, liveDSN, scratchDSN string) (diff string, before, after *gindog.Schema, err error)
	Pool() *pgxpool.Pool
	Close()
}

// Deps bundles the runtime services every handler may need. Handlers
// that don't use a field can ignore it; the dispatcher only needs the
// Deps to satisfy any one handler that does.
//
// Phase 2 wires:
//   - Provider for migration / schema / drift handlers.
//   - MigrationsDir for create/read/write of migration files (the
//     hoisted gindog.CreateMigration takes a dir; pinning it here keeps
//     handlers from re-reading gindog.yaml on every request).
//   - LiveDSN/ScratchDSN cached strings so /schema/preview doesn't have
//     to chase the env on every call.
//   - Version + Bus continue to back the meta handlers.
type Deps struct {
	Provider      Provider
	MigrationsDir string
	QueriesDir    string
	LiveDSN       string
	ScratchDSN    string
	Version       string
	Bus           *eventbus.Bus
}
