// Package cli implements the gindog command-line interface. The same
// dispatcher is used by both the upstream `gindog` binary and the
// user-built cmd/gindog/main.go in each project — the latter brings
// the registered seeds along via a blank import.
package cli
