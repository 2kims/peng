package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/2kims/peng"
)

// SchemaDiff compares the live database to what peng's migrations
// declare: it applies every migration to the scratch database at
// scratchDSN, dumps both (DumpSchema) and returns a unified diff, in
// the same format as pg.Provider.SchemaDiff. `-` lines are in live but
// not in the migrations (possibly manual edits to live); `+` lines are
// in the migrations but not in live (pending migrations, or objects
// dropped by hand). An empty string means the schemas match. peng's
// bookkeeping tables are not part of either dump.
//
// scratchDSN must name a database other than live, and it must be
// empty: a missing file (which is created), an empty file, or a
// database without tables or bookkeeping rows. A scratch database
// made by WithScratch, which starts as a copy of live, is emptied
// first. The live database is only read, and is not created when it
// does not exist (it then dumps as empty).
func (p *Provider) SchemaDiff(ctx context.Context, liveDSN, scratchDSN string) (string, error) {
	live, scratch, err := normalizeLiveAndScratch("SchemaDiff", liveDSN, scratchDSN)
	if err != nil {
		return "", err
	}
	scratchPath, err := Path(scratch)
	if err != nil {
		return "", err
	}

	if _, owned := lookupScratch(scratchPath); owned {
		markScratchUsed(scratchPath)
		if err := emptyScratchFile(scratchPath); err != nil {
			return "", fmt.Errorf("peng/sqlite: empty scratch database: %w", err)
		}
	} else if err := requireEmptyScratch(ctx, scratch); err != nil {
		return "", err
	}

	if err := p.upScratch(ctx, scratch); err != nil {
		return "", fmt.Errorf("apply migrations to scratch: %w", err)
	}

	liveDump, err := dumpReadOnly(ctx, live)
	if err != nil {
		return "", fmt.Errorf("dump live schema: %w", err)
	}
	scratchDump, err := dumpReadOnly(ctx, scratch)
	if err != nil {
		return "", fmt.Errorf("dump scratch schema: %w", err)
	}
	return unifiedDiff(liveDump, scratchDump, "live", "migrations")
}

// SchemaPreview shows what `peng up` would do to the live schema
// without touching live, in the same format as
// pg.Provider.SchemaPreview: it makes the scratch database a copy of
// live, dumps it, applies the pending migrations to it, dumps it again
// and returns the unified diff of the two dumps. An empty string means
// there is nothing pending, or the pending migrations do not change
// the schema.
//
// A scratch database made by WithScratch for the same live database is
// already a copy and is used as it is. Any other scratchDSN must be
// empty (see SchemaDiff): a missing or zero-length file becomes a copy
// of live with VACUUM INTO (schema, data and bookkeeping); otherwise,
// as pg.Provider does, live's schema dump is executed on it and live's
// peng_migrations rows are copied, so the scratch sees the same
// migrations as applied. The live database is only read, through a
// read-only connection, and never created.
func (p *Provider) SchemaPreview(ctx context.Context, liveDSN, scratchDSN string) (string, error) {
	diff, _, _, err := p.schemaPreview(ctx, liveDSN, scratchDSN, false)
	return diff, err
}

// SchemaPreviewModels is SchemaPreview plus the schema models
// (SchemaModelFromDB) of the scratch database before and after the
// pending migrations: before is the live schema, after is the schema
// `peng up` would produce. peng-tui's diagram-diff modal uses them.
func (p *Provider) SchemaPreviewModels(ctx context.Context, liveDSN, scratchDSN string) (diff string, before, after *peng.Schema, err error) {
	return p.schemaPreview(ctx, liveDSN, scratchDSN, true)
}

func (p *Provider) schemaPreview(ctx context.Context, liveDSN, scratchDSN string, withModels bool) (diff string, before, after *peng.Schema, err error) {
	live, scratch, err := normalizeLiveAndScratch("SchemaPreview", liveDSN, scratchDSN)
	if err != nil {
		return "", nil, nil, err
	}
	if err := p.mirrorLiveToScratch(ctx, live, scratch); err != nil {
		return "", nil, nil, fmt.Errorf("mirror live → scratch: %w", err)
	}

	db, err := Open(ctx, scratch, true)
	if err != nil {
		return "", nil, nil, fmt.Errorf("open scratch: %w", err)
	}
	defer db.Close()

	pre, err := DumpSchema(ctx, db)
	if err != nil {
		return "", nil, nil, fmt.Errorf("dump pre: %w", err)
	}
	if withModels {
		if before, err = SchemaModelFromDB(ctx, db); err != nil {
			return "", nil, nil, fmt.Errorf("schema model (before): %w", err)
		}
	}

	if err := p.upScratch(ctx, scratch); err != nil {
		return "", nil, nil, fmt.Errorf("apply pending to scratch: %w", err)
	}

	post, err := DumpSchema(ctx, db)
	if err != nil {
		return "", nil, nil, fmt.Errorf("dump post: %w", err)
	}
	if withModels {
		if after, err = SchemaModelFromDB(ctx, db); err != nil {
			return "", nil, nil, fmt.Errorf("schema model (after): %w", err)
		}
	}

	diff, err = unifiedDiff(pre, post, "before (live)", "after (live + pending)")
	if err != nil {
		return "", nil, nil, err
	}
	return diff, before, after, nil
}

// mirrorLiveToScratch makes the scratch database a copy of live, as
// far as `peng up` is concerned (see SchemaPreview for the cases).
func (p *Provider) mirrorLiveToScratch(ctx context.Context, live, scratch string) error {
	livePath, err := Path(live)
	if err != nil {
		return err
	}
	scratchPath, err := Path(scratch)
	if err != nil {
		return err
	}

	if st, owned := lookupScratch(scratchPath); owned {
		if st.pristine && st.livePath == livePath {
			markScratchUsed(scratchPath)
			return nil
		}
		// Used before, or a copy of another database: start over.
		markScratchUsed(scratchPath)
		if err := emptyScratchFile(scratchPath); err != nil {
			return fmt.Errorf("empty scratch database: %w", err)
		}
		return copyLiveDatabase(ctx, live, scratchPath)
	}

	info, err := os.Stat(scratchPath)
	switch {
	case errors.Is(err, os.ErrNotExist) || (err == nil && info.Size() == 0):
		return copyLiveDatabase(ctx, live, scratchPath)
	case err != nil:
		return err
	}
	if err := requireEmptyScratch(ctx, scratch); err != nil {
		return err
	}
	return p.replayLiveOnScratch(ctx, live, scratch)
}

// replayLiveOnScratch executes live's schema dump on an empty scratch
// database and copies live's peng_migrations rows, in one transaction.
// It is what pg.Provider's mirror does; data is not copied.
func (p *Provider) replayLiveOnScratch(ctx context.Context, live, scratch string) error {
	liveDump, applied, err := p.readLiveForMirror(ctx, live)
	if err != nil {
		return err
	}

	db, err := Open(ctx, scratch, true)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire scratch conn: %w", err)
	}
	defer conn.Close()
	return inTx(ctx, conn, func(tx *sql.Tx) error {
		if liveDump != "" {
			if _, err := tx.ExecContext(ctx, liveDump); err != nil {
				return fmt.Errorf("exec live schema on scratch: %w", err)
			}
		}
		if err := p.store.EnsureTables(ctx, tx); err != nil {
			return fmt.Errorf("ensure scratch tables: %w", err)
		}
		for _, r := range applied {
			if err := p.store.InsertMigration(ctx, tx, r.Version, r.Name, r.DurationMs, r.Checksum); err != nil {
				return fmt.Errorf("copy bookkeeping row %s: %w", r.Version, err)
			}
		}
		return nil
	})
}

// readLiveForMirror reads live's schema dump and peng_migrations rows
// through a read-only connection. A missing live database has neither.
func (p *Provider) readLiveForMirror(ctx context.Context, live string) (string, []peng.MigrationRecord, error) {
	db, err := openReadOnly(ctx, live)
	if errors.Is(err, ErrDatabaseNotFound) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	defer db.Close()

	dump, err := DumpSchema(ctx, db)
	if err != nil {
		return "", nil, fmt.Errorf("dump live schema: %w", err)
	}
	hasMigrations, _, err := bookkeepingTablesExist(ctx, db)
	if err != nil {
		return "", nil, fmt.Errorf("read live bookkeeping: %w", err)
	}
	if !hasMigrations {
		return dump, nil, nil
	}
	applied, err := p.store.ListMigrations(ctx, db)
	if err != nil {
		return "", nil, fmt.Errorf("read live bookkeeping: %w", err)
	}
	return dump, applied, nil
}

// requireEmptyScratch refuses a scratch database that already has a
// user schema or recorded migrations. A missing or zero-length file is
// empty; it is not created here.
func requireEmptyScratch(ctx context.Context, scratch string) error {
	path, err := Path(scratch)
	if err != nil {
		return err
	}
	if info, err := os.Stat(path); errors.Is(err, os.ErrNotExist) || (err == nil && info.Size() == 0) {
		return nil
	}
	db, err := openReadOnly(ctx, scratch)
	if err != nil {
		return err
	}
	defer db.Close()
	dump, err := DumpSchema(ctx, db)
	if err != nil {
		return err
	}
	if dump != "" {
		return fmt.Errorf("peng/sqlite: scratch database %s is not empty (it has a schema); point the scratch DSN at a new or empty database", path)
	}
	hasMigrations, _, err := bookkeepingTablesExist(ctx, db)
	if err != nil {
		return err
	}
	if hasMigrations {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM peng_migrations").Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("peng/sqlite: scratch database %s is not empty (peng_migrations has %d row(s)); point the scratch DSN at a new or empty database", path, n)
		}
	}
	return nil
}

// upScratch applies the pending migrations, those not in the order file
// yet included, to the scratch database
// with a Provider of its own, configured like p. It takes the
// scratch's own file lock, never live's.
func (p *Provider) upScratch(ctx context.Context, scratch string) error {
	sp, err := NewProvider(p.cfg, scratch,
		WithLogger(p.logger),
		WithStore(p.store),
		WithOutOfOrder(p.outOfOrder),
	)
	if err != nil {
		return fmt.Errorf("scratch provider: %w", err)
	}
	defer sp.Close()
	_, err = sp.UpUnordered(ctx)
	return err
}

// dumpReadOnly dumps the schema of the database at a normalized DSN
// through a read-only connection; a missing file dumps as "" and is
// not created.
func dumpReadOnly(ctx context.Context, dsn string) (string, error) {
	db, err := openReadOnly(ctx, dsn)
	if errors.Is(err, ErrDatabaseNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer db.Close()
	return DumpSchema(ctx, db)
}

// normalizeLiveAndScratch normalizes both DSNs (relative paths resolve
// against the current directory; the CLI passes peng.yaml's URL
// already normalized) and refuses a scratch that is the live database.
func normalizeLiveAndScratch(op, liveDSN, scratchDSN string) (live, scratch string, err error) {
	if liveDSN == "" || scratchDSN == "" {
		return "", "", fmt.Errorf("peng/sqlite: %s requires non-empty liveDSN and scratchDSN", op)
	}
	if live, err = NormalizeDSN(liveDSN, ""); err != nil {
		return "", "", fmt.Errorf("peng/sqlite: %s: live DSN: %w", op, err)
	}
	if scratch, err = NormalizeDSN(scratchDSN, ""); err != nil {
		return "", "", fmt.Errorf("peng/sqlite: %s: scratch DSN: %w", op, err)
	}
	livePath, err := Path(live)
	if err != nil {
		return "", "", err
	}
	scratchPath, err := Path(scratch)
	if err != nil {
		return "", "", err
	}
	if livePath == scratchPath || sameExistingFile(livePath, scratchPath) {
		return "", "", fmt.Errorf("peng/sqlite: %s: liveDSN and scratchDSN must be different databases (the scratch is changed by applying migrations)", op)
	}
	return live, scratch, nil
}

// sameExistingFile reports whether a and b both exist and are the same
// file (a hard link, or another spelling on a case-insensitive file
// system).
func sameExistingFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

// unifiedDiff renders a against b the way pg.Provider does (difflib,
// three lines of context); equal inputs give "".
func unifiedDiff(a, b, fromFile, toFile string) (string, error) {
	if a == b {
		return "", nil
	}
	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        difflib.SplitLines(a),
		B:        difflib.SplitLines(b),
		FromFile: fromFile,
		ToFile:   toFile,
		Context:  3,
	})
}
