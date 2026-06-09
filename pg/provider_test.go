package pg

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/2kims/gindog"
)

// newFakePool returns a pgxpool that's been constructed (so it's
// non-nil) but never connects to anything real. pgxpool.New is lazy
// when MinConns=0 (the default), so no actual TCP attempt is made
// at construction; tests that don't call Acquire never trip the
// bogus DSN.
func newFakePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://bogus:bogus@127.0.0.1:1/bogus")
	if err != nil {
		t.Fatalf("construct fake pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type fakeStore struct{ Store }

var errSentinel = errors.New("sentinel non-retryable error")

func TestNewProvider_RequiresDialect(t *testing.T) {
	_, err := NewProvider(gindog.Config{}, newFakePool(t))
	if err == nil {
		t.Fatal("expected error for missing dialect, got nil")
	}
}

func TestNewProvider_RejectsUnknownDialect(t *testing.T) {
	_, err := NewProvider(gindog.Config{Dialect: "oracle"}, newFakePool(t))
	if err == nil {
		t.Fatal("expected error for unknown dialect, got nil")
	}
}

func TestNewProvider_RequiresPool(t *testing.T) {
	_, err := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, nil)
	if err == nil {
		t.Fatal("expected error for nil pool, got nil")
	}
}

func TestNewProvider_AcceptsPostgres(t *testing.T) {
	p, err := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p == nil {
		t.Fatal("provider is nil")
	}
}

func TestNewProvider_AppliesDefaults(t *testing.T) {
	p, err := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg := p.Config()
	if cfg.MigrationsDir != gindog.DefaultMigrationsDir {
		t.Errorf("MigrationsDir = %q, want %q", cfg.MigrationsDir, gindog.DefaultMigrationsDir)
	}
	if cfg.SeedsDir != gindog.DefaultSeedsDir {
		t.Errorf("SeedsDir = %q, want %q", cfg.SeedsDir, gindog.DefaultSeedsDir)
	}
}

func TestNewProvider_PreservesUserConfig(t *testing.T) {
	cfg := gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: "custom/m",
		SeedsDir:      "custom/s",
	}
	p, err := NewProvider(cfg, newFakePool(t))
	if err != nil {
		t.Fatal(err)
	}
	got := p.Config()
	if got.MigrationsDir != "custom/m" || got.SeedsDir != "custom/s" {
		t.Errorf("user config not preserved: %+v", got)
	}
}

func TestWithLogger(t *testing.T) {
	custom := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p, err := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t), WithLogger(custom))
	if err != nil {
		t.Fatal(err)
	}
	if p.Logger() != custom {
		t.Error("logger not applied")
	}
}

func TestWithLogger_RejectsNil(t *testing.T) {
	_, err := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t), WithLogger(nil))
	if err == nil {
		t.Fatal("expected error for nil logger")
	}
}

func TestWithStore(t *testing.T) {
	s := &fakeStore{}
	p, err := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t), WithStore(s))
	if err != nil {
		t.Fatal(err)
	}
	if p.Store() != s {
		t.Error("store not applied")
	}
}

func TestWithStore_RejectsNil(t *testing.T) {
	_, err := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t), WithStore(nil))
	if err == nil {
		t.Fatal("expected error for nil store")
	}
}

func TestWithIsolationLevel(t *testing.T) {
	p, err := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t),
		WithIsolationLevel("serializable"))
	if err != nil {
		t.Fatal(err)
	}
	if p.txOptions.IsoLevel != "serializable" {
		t.Errorf("IsoLevel = %q, want serializable", p.txOptions.IsoLevel)
	}
}

func TestWithRetry_RejectsNegative(t *testing.T) {
	_, err := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t),
		WithRetry(RetryPolicy{MaxAttempts: -1}))
	if err == nil {
		t.Fatal("expected error for negative MaxAttempts")
	}
}

func TestWithRetry_RunsOnceWhenNoError(t *testing.T) {
	p, _ := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t),
		WithRetry(RetryPolicy{MaxAttempts: 5, InitialDelay: 0}))
	calls := 0
	err := p.withRetry(context.Background(), func() error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}

func TestWithRetry_DoesNotRetryPermanentErrors(t *testing.T) {
	p, _ := NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, newFakePool(t),
		WithRetry(RetryPolicy{MaxAttempts: 5, InitialDelay: 0}))
	calls := 0
	err := p.withRetry(context.Background(), func() error {
		calls++
		return errSentinel
	})
	if err != errSentinel {
		t.Errorf("err = %v, want %v", err, errSentinel)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1 (non-retryable)", calls)
	}
}
