//go:build pengoracle

// Package difftest is the differential and interop harness of the Rust
// engine port (plan section 5.1 and 5.3, verification review C1 and
// C6). It runs the same inputs through two programs that implement
// docs/rust-compat-contract.md's command line, normally pengoracle (the
// Go engine) and peng-migrate (the Rust engine), and compares much more
// than their JSON: bookkeeping rows, every sqlite_schema row, the
// database header, user data with typeof() of every value, the
// connection state a migration sees, the files left on disk, and how
// each process ended.
//
// A case is a corpus scenario (corpus/scenarios/*.json, format in
// corpus/README.md) or a sequence generated from a seeded PRNG. Each
// case runs twice, in two fresh case roots; a side is one of the two
// runs. In differential mode side A runs every step with engine A and
// side B with engine B. In interop mode side B alternates engines on
// the same database file as each step says, and side A runs every step
// with engine A, so the mixed run must end exactly where a single
// engine does.
//
// Any difference between the sides must match an entry of the
// divergence ledger (corpus/divergences.yaml); an unlisted difference
// fails, and so does an entry that never fires. Every normalization
// applied before comparing lives in normalize.go.
//
// The Rust engine is stubbed until wave 3, so the default tagged run
// (-tags=pengoracle) proves the harness oracle against oracle and with
// planted divergences. The Go-versus-Rust tests (TestGoVsRust_*) need
// the additional build tag difftest_rust.
//
// Flags (after -args): -difftest.seed, -difftest.sequences,
// -difftest.profile, -difftest.timeout. The environment variable
// PENG_DIFFTEST_PROFILE (debug or release) applies when the flag is unset.
package difftest
