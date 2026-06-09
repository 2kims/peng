// Command gindog is the gindog CLI entry point.
//
// Users who need to register seeds build their own binary in their
// project's cmd/gindog/main.go (scaffolded by `gindog init`) which
// blank-imports their gindog/seeds package. This binary is the
// upstream distribution, useful for bootstrap commands like
// `gindog init` and `gindog create` that don't need any seeds
// registered.
package main

import "github.com/2kims/gindog/cli"

func main() { cli.Run() }
