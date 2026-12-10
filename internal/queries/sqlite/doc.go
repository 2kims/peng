// Package sqlite implements peng's bookkeeping store for SQLite,
// backed by sqlc-generated query code (engine: sqlite, database/sql).
//
// Generated files (db.go, models.go, queries.sql.go) come from running
// sqlc against the repo-root sqlc.yaml — do not edit them by hand. The
// adapter in store.go bridges the generated *Queries type to the Store
// interface of package github.com/2kims/peng/sqlite.
package sqlite
