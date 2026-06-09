package pg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/2kims/gindog"
	pgstore "github.com/2kims/gindog/internal/queries/postgres"
)

// pgxConn is what the execution helpers (applyMigration,
// revertMigration, runOneSeed) need from a checked-out connection:
// the read/write methods (via DBTX) plus the ability to start a
// transaction. *pgxpool.Conn satisfies both Begin and BeginTx.
type pgxConn interface {
	DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// RetryPolicy configures how the Provider retries transactions that
// fail with a transient Postgres error (serialization failure 40001
// or deadlock 40P01). The default zero value means "no retry".
type RetryPolicy struct {
	MaxAttempts  int
	InitialDelay time.Duration
}

// Provider is the postgres-specific implementation of gindog
// operations. It satisfies cli.Provider but the CLI is the only
// place that uses the interface — direct users construct *Provider
// and call its methods.
type Provider struct {
	mu         sync.Mutex
	cfg        gindog.Config
	pool       *pgxpool.Pool
	store      Store
	locker     SessionLocker
	logger     *slog.Logger
	txOptions  pgx.TxOptions
	retry      RetryPolicy
	outOfOrder gindog.OutOfOrderPolicy
	seedRunner SeedRunner
}

// Option configures a Provider during construction.
type Option func(*Provider) error

// NewProvider constructs a postgres Provider.
func NewProvider(cfg gindog.Config, pool *pgxpool.Pool, opts ...Option) (*Provider, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if pool == nil {
		return nil, fmt.Errorf("gindog/pg: pool must not be nil")
	}
	cfg.ApplyDefaults()
	p := &Provider{
		cfg:    cfg,
		pool:   pool,
		store:  pgstore.NewStore(),
		locker: NewSessionLocker(DefaultLockName),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, opt := range opts {
		if err := opt(p); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// Config returns a copy of the Provider's configuration.
func (p *Provider) Config() gindog.Config { return p.cfg }

// Pool returns the underlying pgxpool.
func (p *Provider) Pool() *pgxpool.Pool { return p.pool }

// Logger returns the Provider's logger (slog by default).
func (p *Provider) Logger() *slog.Logger { return p.logger }

// Store returns the bookkeeping store.
func (p *Provider) Store() Store { return p.store }

// Close closes the underlying pgxpool. Implements cli.Provider.
func (p *Provider) Close() { p.pool.Close() }

// WithLogger overrides the default discard logger.
func WithLogger(l *slog.Logger) Option {
	return func(p *Provider) error {
		if l == nil {
			return fmt.Errorf("gindog/pg: logger must not be nil")
		}
		p.logger = l
		return nil
	}
}

// WithStore injects a Store implementation, bypassing the default.
func WithStore(s Store) Option {
	return func(p *Provider) error {
		if s == nil {
			return fmt.Errorf("gindog/pg: store must not be nil")
		}
		p.store = s
		return nil
	}
}

// WithLocker injects a SessionLocker, overriding the default.
func WithLocker(l SessionLocker) Option {
	return func(p *Provider) error {
		if l == nil {
			return fmt.Errorf("gindog/pg: locker must not be nil (use WithoutLocker to disable)")
		}
		p.locker = l
		return nil
	}
}

// WithoutLocker disables session-level locking.
func WithoutLocker() Option {
	return func(p *Provider) error {
		p.locker = nil
		return nil
	}
}

// WithIsolationLevel sets the transaction isolation level used by
// every per-migration and per-seed transaction.
func WithIsolationLevel(level pgx.TxIsoLevel) Option {
	return func(p *Provider) error {
		p.txOptions.IsoLevel = level
		return nil
	}
}

// WithOutOfOrder selects what Up does when it discovers a pending
// migration whose version is older than the current head. The
// default is gindog.OutOfOrderError — Up refuses to apply such
// migrations until they're rebased. gindog.OutOfOrderWarn relaxes
// that to "apply with a warning" for teams that don't want to
// rebase on every conflict.
func WithOutOfOrder(policy gindog.OutOfOrderPolicy) Option {
	return func(p *Provider) error {
		p.outOfOrder = policy
		return nil
	}
}

// WithRetry configures retries for migrations and seeds that fail
// with a transient Postgres error (serialization failure / deadlock).
func WithRetry(rp RetryPolicy) Option {
	return func(p *Provider) error {
		if rp.MaxAttempts < 0 {
			return fmt.Errorf("gindog/pg: RetryPolicy.MaxAttempts must be >= 0")
		}
		if rp.InitialDelay < 0 {
			return fmt.Errorf("gindog/pg: RetryPolicy.InitialDelay must be >= 0")
		}
		p.retry = rp
		return nil
	}
}

// withConnAndLock checks out a *pgxpool.Conn from the pool, acquires
// the session lock if one is configured, invokes fn, then releases
// both. Unlock errors are logged and do not shadow the primary fn
// error.
//
// Sets search_path = public on every checked-out connection. pg_dump
// 14+ resets search_path to '' inside its output as a hardening
// default, and some pg setups (including newer postgres images) start
// connections with an unexpected empty search_path. Explicitly
// setting it here makes gindog's unqualified SQL (sqlc-generated)
// land in the right schema regardless.
func (p *Provider) withConnAndLock(ctx context.Context, fn func(pgxConn) error) error {
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire conn: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "SET search_path TO public"); err != nil {
		return fmt.Errorf("set search_path: %w", err)
	}

	if p.locker != nil {
		if err := p.locker.Lock(ctx, conn); err != nil {
			return fmt.Errorf("acquire lock: %w", err)
		}
		defer func() {
			if uerr := p.locker.Unlock(ctx, conn); uerr != nil {
				p.logger.Warn("gindog/pg: failed to release lock", "err", uerr)
			}
		}()
	}
	return fn(conn)
}

// beginTx starts a transaction on conn using the Provider's
// configured isolation level.
func (p *Provider) beginTx(ctx context.Context, conn pgxConn) (pgx.Tx, error) {
	if p.txOptions.IsoLevel == "" {
		return conn.Begin(ctx)
	}
	return conn.BeginTx(ctx, p.txOptions)
}

// withRetry runs fn under the Provider's RetryPolicy.
func (p *Provider) withRetry(ctx context.Context, fn func() error) error {
	attempts := p.retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	delay := p.retry.InitialDelay
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		lastErr = fn()
		if lastErr == nil {
			return nil
		}
		if !isRetryablePgError(lastErr) {
			return lastErr
		}
		if attempt == attempts {
			break
		}
		p.logger.Warn("gindog/pg: retrying transient error", "attempt", attempt, "err", lastErr)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay *= 2
	}
	return lastErr
}

func isRetryablePgError(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == "40001" || pgErr.Code == "40P01"
}
