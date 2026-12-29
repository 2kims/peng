package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/order"
)

// SchemaModel introspects the database and returns its structural
// model (see SchemaModelFromDB). A database file that does not exist
// yet has an empty model and is not created.
func (p *Provider) SchemaModel(ctx context.Context) (*peng.Schema, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	db, _, done, err := p.readOrEmptyDB(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	return SchemaModelFromDB(ctx, db)
}

// SchemaDump returns a snapshot of the schema of the database at dsn
// (normally the Provider's own; see DumpSchema for the format).
// HeadVersion is the newest version recorded in the Provider's
// peng_migrations and DBVersion the SQLite library version. Neither
// database is created if missing: a missing database dumps as "".
func (p *Provider) SchemaDump(ctx context.Context, dsn string) (*peng.Snapshot, error) {
	if dsn == "" {
		return nil, fmt.Errorf("peng/sqlite: SchemaDump requires a non-empty dsn")
	}
	target, err := NormalizeDSN(dsn, "")
	if err != nil {
		return nil, err
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	applied, err := p.appliedMigrations(ctx)
	if err != nil {
		return nil, err
	}
	set, err := order.LoadEntries(p.cfg)
	if err != nil {
		return nil, err
	}
	headVersion := ""
	if set.HasFile {
		if headVersion, err = set.SnapshotHead(applied); err != nil {
			return nil, fmt.Errorf("peng/sqlite: %w", err)
		}
	} else {
		for _, r := range applied {
			if r.Version > headVersion {
				headVersion = r.Version
			}
		}
	}

	var db *sql.DB
	if target == p.dsn {
		var done func()
		db, _, done, err = p.readOrEmptyDB(ctx)
		if err != nil {
			return nil, err
		}
		defer done()
	} else {
		db, err = Open(ctx, target, false)
		if errors.Is(err, ErrDatabaseNotFound) {
			db, err = emptyDB(ctx)
		}
		if err != nil {
			return nil, err
		}
		defer db.Close()
	}

	var dbVersion string
	if err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&dbVersion); err != nil {
		return nil, fmt.Errorf("peng/sqlite: sqlite_version: %w", err)
	}
	dump, err := DumpSchema(ctx, db)
	if err != nil {
		return nil, err
	}
	return &peng.Snapshot{
		Dialect:     peng.DialectSQLite,
		HeadVersion: headVersion,
		DumpedAt:    time.Now(),
		DBVersion:   dbVersion,
		SQL:         dump,
	}, nil
}
