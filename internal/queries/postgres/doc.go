// Package postgres implements gindog's store.Store interface for
// PostgreSQL, backed by sqlc-generated query code.
//
// Generated files (db.go, models.go, queries.sql.go) come from running
// sqlc against the repo-root sqlc.yaml — do not edit them by hand. The
// adapter in store.go bridges the generated *Queries type to the
// store.Store interface gindog operates against.
package postgres
