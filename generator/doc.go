// Package generator handles code generation for gindog-managed
// artifacts: the per-seed sqlc.yaml that drives query.sql.go
// generation, the sqlc subprocess invocation, and (in a later
// milestone) the auto-generated seed registry.go.
//
// All output is rooted at the parent of the seeds directory — for the
// default layout that means files land under gindog/.
package generator
