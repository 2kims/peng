// Package sqlite is peng's SQLite dialect: the SQLite counterpart of
// package pg, built on the pure-Go modernc.org/sqlite driver so peng
// stays cgo-free.
//
// The connection contract in dsn.go (NormalizeDSN, Path, Open) is
// frozen: the provider, schema and Go-seed work all build on it. See
// docs/sqlite-design-WIP.md for the design decisions.
package sqlite
