package sqlite

import (
	"context"

	"github.com/2kims/peng"
	sqlitestore "github.com/2kims/peng/internal/queries/sqlite"
)

// DBTX is what the Store needs from a database handle: the
// database/sql read/write methods. *sql.DB, *sql.Conn and *sql.Tx all
// satisfy it.
type DBTX = sqlitestore.DBTX

// Store reads and writes peng's bookkeeping tables (peng_migrations,
// peng_seeds) for the SQLite dialect. It mirrors pg.Store.
type Store interface {
	EnsureTables(ctx context.Context, db DBTX) error

	InsertMigration(ctx context.Context, db DBTX, version, name string, durationMs int64, checksum string) error
	DeleteMigration(ctx context.Context, db DBTX, version string) error
	GetMigration(ctx context.Context, db DBTX, version string) (*peng.MigrationRecord, error)
	ListMigrations(ctx context.Context, db DBTX) ([]peng.MigrationRecord, error)

	InsertSeed(ctx context.Context, db DBTX, version, name string, durationMs int64) error
	DeleteSeed(ctx context.Context, db DBTX, version string) error
	GetSeed(ctx context.Context, db DBTX, version string) (*peng.SeedRecord, error)
	ListSeeds(ctx context.Context, db DBTX) ([]peng.SeedRecord, error)
}

// NewStore returns the default sqlc-backed Store.
func NewStore() Store { return sqlitestore.NewStore() }
