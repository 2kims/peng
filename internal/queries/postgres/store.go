package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/2kims/gindog"
)

// Store implements gindog/pg's Store interface for PostgreSQL.
type Store struct{}

// NewStore returns a Postgres Store. The zero value is also usable.
func NewStore() *Store { return &Store{} }

// ensureTablesSQL creates the bookkeeping tables on first run and
// adds new columns idempotently on upgrade. ADD COLUMN IF NOT EXISTS
// is Postgres 9.6+. The explicit `public.` qualification + SET LOCAL
// is defense against connections inheriting an empty search_path
// (which can happen after a pg_dump-style hardening reset).
const ensureTablesSQL = `
CREATE TABLE IF NOT EXISTS public.gindog_migrations (
    version     TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    applied_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    duration_ms BIGINT NOT NULL,
    checksum    TEXT NOT NULL DEFAULT ''
);

ALTER TABLE public.gindog_migrations ADD COLUMN IF NOT EXISTS checksum TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS public.gindog_seeds (
    version     TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    applied_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    duration_ms BIGINT NOT NULL
);
`

func (*Store) EnsureTables(ctx context.Context, db DBTX) error {
	_, err := db.Exec(ctx, ensureTablesSQL)
	return err
}

func (*Store) InsertMigration(ctx context.Context, db DBTX, version, name string, durationMs int64, checksum string) error {
	return New(db).InsertMigration(ctx, InsertMigrationParams{
		Version:    version,
		Name:       name,
		DurationMs: durationMs,
		Checksum:   checksum,
	})
}

func (*Store) DeleteMigration(ctx context.Context, db DBTX, version string) error {
	return New(db).DeleteMigration(ctx, version)
}

func (*Store) GetMigration(ctx context.Context, db DBTX, version string) (*gindog.MigrationRecord, error) {
	row, err := New(db).GetMigration(ctx, version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec := migrationFromRow(row)
	return &rec, nil
}

func (*Store) ListMigrations(ctx context.Context, db DBTX) ([]gindog.MigrationRecord, error) {
	rows, err := New(db).ListMigrations(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]gindog.MigrationRecord, len(rows))
	for i, r := range rows {
		out[i] = migrationFromRow(r)
	}
	return out, nil
}

func (*Store) InsertSeed(ctx context.Context, db DBTX, version, name string, durationMs int64) error {
	return New(db).InsertSeed(ctx, InsertSeedParams{
		Version:    version,
		Name:       name,
		DurationMs: durationMs,
	})
}

func (*Store) DeleteSeed(ctx context.Context, db DBTX, version string) error {
	return New(db).DeleteSeed(ctx, version)
}

func (*Store) GetSeed(ctx context.Context, db DBTX, version string) (*gindog.SeedRecord, error) {
	row, err := New(db).GetSeed(ctx, version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec := seedFromRow(row)
	return &rec, nil
}

func (*Store) ListSeeds(ctx context.Context, db DBTX) ([]gindog.SeedRecord, error) {
	rows, err := New(db).ListSeeds(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]gindog.SeedRecord, len(rows))
	for i, r := range rows {
		out[i] = seedFromRow(r)
	}
	return out, nil
}

func migrationFromRow(r GindogMigration) gindog.MigrationRecord {
	return gindog.MigrationRecord{
		Version:    r.Version,
		Name:       r.Name,
		AppliedAt:  r.AppliedAt,
		DurationMs: r.DurationMs,
		Checksum:   r.Checksum,
	}
}

func seedFromRow(r GindogSeed) gindog.SeedRecord {
	return gindog.SeedRecord{
		Version:    r.Version,
		Name:       r.Name,
		AppliedAt:  r.AppliedAt,
		DurationMs: r.DurationMs,
	}
}
