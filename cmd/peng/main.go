// Command peng is the peng CLI entry point.
//
// This one binary covers every command. Seeds need no custom build of
// peng: SQL seeds run inline, and Go seeds under .peng/seeds/ are
// compiled into a separate .peng/bin/seed-runner by `peng build`.
package main

import "github.com/2kims/peng/cli"

func main() { cli.Run() }
