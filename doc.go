// Package gindog is a sqlc-powered database migration and seeding tool.
//
// Gindog provides SQL migrations with separate up/down files plus two
// shapes of seeds: top-level SQL files that the CLI runs inline, and
// Go packages compiled into a seed-runner binary by `gindog build`.
// It also exposes its operations over MCP so language-model agents
// can drive migrations and seeds.
//
// All gindog-managed files live under a self-contained .gindog/
// directory in a user project:
//
//	.gindog/gindog.yaml                                  config (dialect, DSN)
//	.gindog/go.mod                                       module gindog-cli
//	.gindog/migrations/<version>_<name>.up.sql
//	.gindog/migrations/<version>_<name>.down.sql
//	.gindog/seeds/<version>_<name>.sql                   SQL seed
//	.gindog/seeds/<version>_<name>/seed.go               Go seed entry point
//	.gindog/seeds/<version>_<name>/query.sql             sqlc input
//	.gindog/seeds/<version>_<name>/query.sql.go          sqlc-generated
//	.gindog/bin/seed-runner                              built by `gindog build`
//
// .gindog/ is a separate Go module from the parent project — the
// parent never imports from it, so nothing breaks if you rename the
// parent's module path.
package gindog
