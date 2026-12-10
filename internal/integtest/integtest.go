//go:build integration

// Package integtest provides a testcontainers-backed Postgres helper
// shared by peng's integration tests. It is build-tagged so it
// (and its testcontainers dependency chain) only compiles under
// `go test -tags=integration`.
package integtest

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

// StartPostgres spins up a fresh Postgres container, opens a
// pgxpool against it, and registers Cleanup hooks so both are torn
// down with the test. Each test gets its own container so state
// never leaks.
func StartPostgres(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	container, err := postgres.Run(ctx,
		"postgres:17-alpine",
		postgres.WithDatabase("peng_test"),
		postgres.WithUsername("peng"),
		postgres.WithPassword("peng"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		if strings.Contains(err.Error(), "Docker not found") ||
			strings.Contains(err.Error(), "Cannot connect to the Docker daemon") ||
			strings.Contains(err.Error(), "failed to create Docker provider") {
			if os.Getenv("PENG_REQUIRE_DB") == "1" {
				t.Fatalf("docker unavailable and PENG_REQUIRE_DB=1: %v", err)
			}
			t.Skipf("docker unavailable for integration test: %v", err)
		}
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() {
		_ = container.Terminate(ctx)
	})

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)

	// The container's "ready" log line can land before the host port
	// forward is live (Colima/Lima forward ports asynchronously), so a
	// single ping races it. Retry until the deadline instead.
	deadline := time.Now().Add(30 * time.Second)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := pool.Ping(pingCtx)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ping pool: %v", err)
		}
		time.Sleep(250 * time.Millisecond)
	}
	return pool
}
