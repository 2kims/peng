// Package modpath locates the nearest go.mod above a directory and
// extracts its module declaration. Shared by the generator (to build
// import paths in seed registries) and the CLI (to scaffold the
// user's cmd/gindog/main.go with a correct seeds import).
package modpath
