package handlers

import (
	"context"

	"github.com/2kims/peng"
	"github.com/2kims/peng/eventbus"
)

// Provider is the slice of a dialect Provider's API (*pg.Provider,
// *sqlite.Provider, ...) that the server handlers actually call. It is
// built from the dialect-neutral capabilities in the root package, so
// the handlers package never imports a dialect package or its driver
// (handlers only need this shape; serve.go wires the concrete provider).
// Keeping it as an interface also lets tests stub it with a fake.
type Provider interface {
	peng.SQLRunner
	peng.Describer
	peng.Scratcher

	Status(ctx context.Context) ([]peng.MigrationStatus, error)
	Drift(ctx context.Context) (peng.DriftReport, error)
	SchemaModel(ctx context.Context) (*peng.Schema, error)
	SchemaPreview(ctx context.Context, liveDSN, scratchDSN string) (string, error)
	// SchemaPreviewModels returns the same diff text as SchemaPreview plus
	// typed before/after schema models. Used by peng-tui's diagram-diff
	// modal (Phase 4); other consumers can keep using SchemaPreview.
	SchemaPreviewModels(ctx context.Context, liveDSN, scratchDSN string) (diff string, before, after *peng.Schema, err error)
	Close()
}

// Deps bundles the runtime services every handler may need. Handlers
// that don't use a field can ignore it; the dispatcher only needs the
// Deps to satisfy any one handler that does.
//
// Phase 2 wires:
//   - Provider for migration / schema / drift handlers.
//   - MigrationsDir for create/read/write of migration files (the
//     hoisted peng.CreateMigration takes a dir; pinning it here keeps
//     handlers from re-reading peng.yaml on every request).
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
