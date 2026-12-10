package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/2kims/peng"
)

// Store implements peng/sqlite's Store interface.
type Store struct{}

// NewStore returns a SQLite Store. The zero value is also usable.
func NewStore() *Store { return &Store{} }

// ensureTablesSQL creates the bookkeeping tables on first run. It
// mirrors schema.sql; the checksum column has been there since the
// first SQLite release, so no upgrade step is needed. Like the queries,
// it names the main schema so a TEMP table of the same name cannot
// shadow the bookkeeping tables.
const ensureTablesSQL = `
CREATE TABLE IF NOT EXISTS main.peng_migrations (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL,
    checksum    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS main.peng_seeds (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL
);
`

// EnsureTables creates the bookkeeping tables if they don't exist.
func (*Store) EnsureTables(ctx context.Context, db DBTX) error {
	_, err := db.ExecContext(ctx, ensureTablesSQL)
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

func (*Store) GetMigration(ctx context.Context, db DBTX, version string) (*peng.MigrationRecord, error) {
	row, err := New(db).GetMigration(ctx, version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec, err := migrationFromRow(row)
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func (*Store) ListMigrations(ctx context.Context, db DBTX) ([]peng.MigrationRecord, error) {
	rows, err := New(db).ListMigrations(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]peng.MigrationRecord, len(rows))
	for i, r := range rows {
		if out[i], err = migrationFromRow(r); err != nil {
			return nil, err
		}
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

func (*Store) GetSeed(ctx context.Context, db DBTX, version string) (*peng.SeedRecord, error) {
	row, err := New(db).GetSeed(ctx, version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec, err := seedFromRow(row)
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func (*Store) ListSeeds(ctx context.Context, db DBTX) ([]peng.SeedRecord, error) {
	rows, err := New(db).ListSeeds(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]peng.SeedRecord, len(rows))
	for i, r := range rows {
		if out[i], err = seedFromRow(r); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func migrationFromRow(r PengMigration) (peng.MigrationRecord, error) {
	at, err := ParseAppliedAt(r.AppliedAt)
	if err != nil {
		return peng.MigrationRecord{}, fmt.Errorf("peng_migrations %s: %w", r.Version, err)
	}
	return peng.MigrationRecord{
		Version:    r.Version,
		Name:       r.Name,
		AppliedAt:  at,
		DurationMs: r.DurationMs,
		Checksum:   r.Checksum,
	}, nil
}

func seedFromRow(r PengSeed) (peng.SeedRecord, error) {
	at, err := ParseAppliedAt(r.AppliedAt)
	if err != nil {
		return peng.SeedRecord{}, fmt.Errorf("peng_seeds %s: %w", r.Version, err)
	}
	return peng.SeedRecord{
		Version:    r.Version,
		Name:       r.Name,
		AppliedAt:  at,
		DurationMs: r.DurationMs,
	}, nil
}

// appliedAtLayouts are the timestamp spellings ParseAppliedAt accepts:
// the one the column DEFAULT writes ('2026-12-10T09:30:00.123Z') and
// the other forms SQLite's date functions and hand-written fixtures
// commonly use. A layout without a zone is read as UTC, as SQLite's
// own date functions do.
var appliedAtLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
	"2006-01-02",
}

// ParseAppliedAt reads an applied_at value and returns it in UTC.
func ParseAppliedAt(s string) (time.Time, error) {
	v := strings.TrimSpace(s)
	for _, layout := range appliedAtLayouts {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized applied_at timestamp %q", s)
}
