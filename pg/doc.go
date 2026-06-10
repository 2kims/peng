// Package pg provides peng's PostgreSQL dialect. Its Provider is
// backed by a pgxpool.Pool; seed functions receive pgx.Tx; the
// SessionLocker uses pg_advisory_lock for cross-process
// serialization.
//
// This is one of several dialect packages under peng. Users pick
// the one matching their database and use it directly:
//
//	import (
//	    "github.com/jackc/pgx/v5/pgxpool"
//	    "github.com/2kims/peng"
//	    "github.com/2kims/peng/pg"
//	)
//
//	pool, _ := pgxpool.New(ctx, dsn)
//	p, _ := pg.NewProvider(peng.Config{Dialect: peng.DialectPostgres}, pool)
//	p.Up(ctx)
//
// Seed registration is per-dialect because the SeedFunc signature
// depends on the dialect's transaction type. pg.RegisterSeed adds to
// a pg-specific global registry; the auto-generated registry.go in
// peng/seeds/ wires those calls up at import time.
package pg
