// Command library-usage shows how to drive gindog's MIGRATIONS purely
// as a Go library — no gindog CLI involved. Useful when you want
// migrations to run as part of your own program's startup, or when
// you want to embed migration management in a custom admin tool.
//
// Seeds are intentionally not shown here. As of v1, seeds are a CLI-
// only concept: SQL seeds and the seed-runner binary that `gindog
// build` compiles. If you need data fixtures from inside your own Go
// program, write SQL inserts directly against the *pgxpool.Pool — no
// gindog API is involved.
//
// Run with:
//
//	DATABASE_URL=postgres://... go run .
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/2kims/gindog"
	"github.com/2kims/gindog/pg"
)

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is required")
	}

	ctx := context.Background()

	// 1. Open a pgxpool. gindog/pg requires *pgxpool.Pool.
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	// 2. Construct a postgres Provider. The pg package owns the
	//    pg-specific options (WithIsolationLevel, WithRetry, ...);
	//    dialect-agnostic types like gindog.Config live in the root.
	p, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: "./migrations",
	}, pool)
	if err != nil {
		log.Fatal(err)
	}

	// 3. Apply migrations.
	applied, err := p.Up(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Applied %d migrations\n", len(applied))
	for _, m := range applied {
		fmt.Printf("  %s_%s\n", m.Version, m.Name)
	}

	// 4. Status.
	statuses, err := p.Status(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("\n%d migrations total\n", len(statuses))
}
