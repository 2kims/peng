package pg

import (
	"context"

	"github.com/2kims/peng"
	pgstore "github.com/2kims/peng/internal/queries/postgres"
)

// DBTX is the subset of pgx types that the postgres Store
// implementation uses. Defined as a type alias to the sqlc-generated
// interface so the *postgres.Store adapter satisfies pg.Store
// without method-signature gymnastics.
//
// Satisfied by *pgxpool.Pool, *pgxpool.Conn, *pgx.Conn, pgx.Tx.
type DBTX = pgstore.DBTX

// Store reads and writes peng's bookkeeping tables for the
// postgres dialect.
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
