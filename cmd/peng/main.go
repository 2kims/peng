// Command peng is the peng CLI entry point.
//
// Users who need to register seeds build their own binary in their
// project's cmd/peng/main.go (scaffolded by `peng init`) which
// blank-imports their peng/seeds package. This binary is the
// upstream distribution, useful for bootstrap commands like
// `peng init` and `peng create` that don't need any seeds
// registered.
package main

import "github.com/2kims/peng/cli"

func main() { cli.Run() }
