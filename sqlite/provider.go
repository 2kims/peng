package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"github.com/2kims/peng"
)

// Compile-time checks: *Provider implements the dialect-neutral
// capabilities it supports.
var (
	_ peng.Describer = (*Provider)(nil)
	_ peng.SQLRunner = (*Provider)(nil)
)

// Provider is the SQLite implementation of peng operations, the
// counterpart of pg.Provider. It satisfies cli.Provider and the
// conformance suite's Provider; direct users construct it with
// NewProvider and call its methods.
//
// The database is opened lazily (design decision D6). Read-only
// methods (Status, Drift, SeedStatus, SchemaModel, SchemaDump, RunSQL,
// RunQuery) never create the database file: on a missing file they
// behave as on an empty database. Methods that write (Up, Down,
// ApplySeed, ApplyAllSeeds, MarkApplied, ReplaceAppliedMigrations)
// create it, and hold the cross-process file lock (see AcquireLock)
// for the whole operation. Adopt writes under the lock too, but never
// creates the file: on a missing or empty one it does nothing.
type Provider struct {
	// mu serializes the Provider's own operations, as in pg.Provider.
	mu sync.Mutex

	cfg        peng.Config
	dsn        string
	path       string
	store      Store
	logger     *slog.Logger
	outOfOrder peng.OutOfOrderPolicy
	seedRunner peng.SeedRunner

	// Up's opt-in guards (up_guards.go); nil when none is set. A pointer
	// keeps Provider comparable.
	guards *upGuards

	// dbMu guards rdb, wdb and closed. It is separate from mu so RunSQL
	// and Close never wait behind a long migration.
	dbMu sync.Mutex
	// rdb is the read pool (mode=rw): it can never create the database
	// file, even if the file is removed while the Provider is open. wdb
	// is the write pool (mode=rwc), used only by operations that hold
	// the file lock.
	rdb, wdb *sql.DB
	closed   bool
}

// Option configures a Provider during construction.
type Option func(*Provider) error

// NewProvider constructs a SQLite Provider for dsn. dsn is normally
// already normalized (see NormalizeDSN; peng's config loader does
// that); a raw path or sqlite: URL is normalized here, relative to the
// current directory. NewProvider does not touch the database.
func NewProvider(cfg peng.Config, dsn string, opts ...Option) (*Provider, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Dialect != peng.DialectSQLite {
		return nil, fmt.Errorf("peng/sqlite: config dialect is %q, want %q", cfg.Dialect, peng.DialectSQLite)
	}
	normalized, err := NormalizeDSN(dsn, "")
	if err != nil {
		return nil, err
	}
	path, err := Path(normalized)
	if err != nil {
		return nil, err
	}
	cfg.ApplyDefaults()
	p := &Provider{
		cfg:    cfg,
		dsn:    normalized,
		path:   path,
		store:  NewStore(),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, opt := range opts {
		if err := opt(p); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// WithLogger overrides the default discard logger.
func WithLogger(l *slog.Logger) Option {
	return func(p *Provider) error {
		if l == nil {
			return fmt.Errorf("peng/sqlite: logger must not be nil")
		}
		p.logger = l
		return nil
	}
}

// WithStore injects a Store implementation, bypassing the default.
func WithStore(s Store) Option {
	return func(p *Provider) error {
		if s == nil {
			return fmt.Errorf("peng/sqlite: store must not be nil")
		}
		p.store = s
		return nil
	}
}

// WithOutOfOrder selects what Up does when it finds a pending
// migration older than the current head; see pg.WithOutOfOrder. The
// default is peng.OutOfOrderError.
func WithOutOfOrder(policy peng.OutOfOrderPolicy) Option {
	return func(p *Provider) error {
		p.outOfOrder = policy
		return nil
	}
}

// Config returns a copy of the Provider's configuration.
func (p *Provider) Config() peng.Config { return p.cfg }

// DSN returns the normalized DSN the Provider opens.
func (p *Provider) DSN() string { return p.dsn }

// Path returns the database file path.
func (p *Provider) Path() string { return p.path }

// Logger returns the Provider's logger.
func (p *Provider) Logger() *slog.Logger { return p.logger }

// Store returns the bookkeeping store.
func (p *Provider) Store() Store { return p.store }

// Dialect implements peng.Describer.
func (p *Provider) Dialect() string { return peng.DialectSQLite }

// LockKind implements peng.Describer: an OS file lock on a sidecar
// file.
func (p *Provider) LockKind() string { return "file" }

// Close closes the database handle if one was opened. It is safe to
// call more than once; the Provider is unusable afterwards.
func (p *Provider) Close() {
	p.dbMu.Lock()
	defer p.dbMu.Unlock()
	p.closed = true
	for _, db := range []**sql.DB{&p.rdb, &p.wdb} {
		if *db != nil {
			if err := (*db).Close(); err != nil {
				p.logger.Warn("peng/sqlite: close database", "err", err)
			}
			*db = nil
		}
	}
}

// errClosed is returned by every method called after Close.
var errClosed = errors.New("peng/sqlite: provider is closed")

// openDB returns one of the Provider's two pools, opening it on first
// use: the write pool (mode=rwc) when create is true, else the read
// pool (mode=rw). With create=false a missing database file is not
// created and openDB returns (nil, nil).
func (p *Provider) openDB(ctx context.Context, create bool) (*sql.DB, error) {
	p.dbMu.Lock()
	defer p.dbMu.Unlock()
	if p.closed {
		return nil, errClosed
	}
	slot := &p.rdb
	if create {
		slot = &p.wdb
	}
	if *slot != nil {
		return *slot, nil
	}
	db, err := Open(ctx, p.dsn, create)
	if err != nil {
		if !create && errors.Is(err, ErrDatabaseNotFound) {
			return nil, nil
		}
		return nil, err
	}
	*slot = db
	return db, nil
}

// readDB returns the read pool, or nil when the database file does not
// exist yet.
func (p *Provider) readDB(ctx context.Context) (*sql.DB, error) { return p.openDB(ctx, false) }

// withWriteLock takes the cross-process lock, opens (creating if
// needed) the database and calls fn. The lock is released on every
// path, including a panic in fn.
func (p *Provider) withWriteLock(ctx context.Context, fn func(db *sql.DB) error) (err error) {
	if p.store == nil {
		return fmt.Errorf("peng/sqlite: no store configured")
	}
	if p.isClosed() {
		return errClosed
	}
	lock, err := AcquireLock(ctx, p.path)
	if err != nil {
		return fmt.Errorf("acquire lock: %w", err)
	}
	defer func() {
		if uerr := lock.Release(); uerr != nil {
			p.logger.Warn("peng/sqlite: failed to release lock", "err", uerr)
		}
	}()
	db, err := p.openDB(ctx, true)
	if err != nil {
		return err
	}
	if err := p.store.EnsureTables(ctx, db); err != nil {
		return fmt.Errorf("ensure tables: %w", err)
	}
	return fn(db)
}

func (p *Provider) isClosed() bool {
	p.dbMu.Lock()
	defer p.dbMu.Unlock()
	return p.closed
}

// bookkeepingTablesExist reports whether peng_migrations and
// peng_seeds exist. Read-only operations use it instead of
// EnsureTables, so they never write.
func bookkeepingTablesExist(ctx context.Context, db DBTX) (migrations, seeds bool, err error) {
	rows, err := db.QueryContext(ctx,
		`SELECT name FROM main.sqlite_schema WHERE type = 'table' AND name IN ('peng_migrations', 'peng_seeds')`)
	if err != nil {
		return false, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, false, err
		}
		switch name {
		case "peng_migrations":
			migrations = true
		case "peng_seeds":
			seeds = true
		}
	}
	return migrations, seeds, rows.Err()
}

// withReadTx runs fn in a read-only transaction on the database, or
// with db == nil when the database file does not exist.
func (p *Provider) withReadTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if p.store == nil {
		return fmt.Errorf("peng/sqlite: no store configured")
	}
	db, err := p.readDB(ctx)
	if err != nil {
		return err
	}
	if db == nil {
		return fn(nil)
	}
	// A read-only transaction is a deferred BEGIN in modernc.org/sqlite
	// (the DSN's _txlock=immediate applies to read-write ones), so it
	// takes no write lock.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin read tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}
