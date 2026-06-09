package pg

import (
	"context"

	"github.com/2kims/gindog"
	pgstore "github.com/2kims/gindog/internal/queries/postgres"
)

// DBTX is the subset of pgx types that the postgres Store
// implementation uses. Defined as a type alias to the sqlc-generated
// interface so the *postgres.Store adapter satisfies pg.Store
// without method-signature gymnastics.
//
// Satisfied by *pgxpool.Pool, *pgxpool.Conn, *pgx.Conn, pgx.Tx.
type DBTX = pgstore.DBTX

// Store reads and writes gindog's bookkeeping tables for the
// postgres dialect.
type Store interface {
	EnsureTables(ctx context.Context, db DBTX) error

	InsertMigration(ctx context.Context, db DBTX, version, name string, durationMs int64, checksum string) error
	DeleteMigration(ctx context.Context, db DBTX, version string) error
	GetMigration(ctx context.Context, db DBTX, version string) (*gindog.MigrationRecord, error)
	ListMigrations(ctx context.Context, db DBTX) ([]gindog.MigrationRecord, error)

	InsertSeed(ctx context.Context, db DBTX, version, name string, durationMs int64) error
	DeleteSeed(ctx context.Context, db DBTX, version string) error
	GetSeed(ctx context.Context, db DBTX, version string) (*gindog.SeedRecord, error)
	ListSeeds(ctx context.Context, db DBTX) ([]gindog.SeedRecord, error)
}
