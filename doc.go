// Package peng is a sqlc-powered database migration and seeding tool.
//
// Peng provides SQL migrations with separate up/down files plus two
// shapes of seeds: top-level SQL files that the CLI runs inline, and
// Go packages compiled into a seed-runner binary by `peng build`.
// It also exposes its operations over MCP so language-model agents
// can drive migrations and seeds.
//
// All peng-managed files live under a self-contained .peng/
// directory in a user project:
//
//	.peng/peng.yaml                                  config (dialect, DSN)
//	.peng/go.mod                                       module peng-cli
//	.peng/migrations/<version>_<name>.up.sql
//	.peng/migrations/<version>_<name>.down.sql
//	.peng/seeds/<version>_<name>.sql                   SQL seed
//	.peng/seeds/<version>_<name>/seed.go               Go seed entry point
//	.peng/seeds/<version>_<name>/query.sql             sqlc input
//	.peng/seeds/<version>_<name>/query.sql.go          sqlc-generated
//	.peng/bin/seed-runner                              built by `peng build`
//
// .peng/ is a separate Go module from the parent project — the
// parent never imports from it, so nothing breaks if you rename the
// parent's module path.
package peng
