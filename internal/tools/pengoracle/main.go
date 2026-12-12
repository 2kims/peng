//go:build pengoracle

// Command pengoracle is the Go reference engine of the Rust port: the
// command line of docs/rust-compat-contract.md on top of the real Go
// engine. See package internal/oracle. Build it with
//
//	go build -tags pengoracle ./internal/tools/pengoracle
package main

import (
	"os"

	"github.com/2kims/peng/internal/oracle"
)

func main() {
	os.Exit(oracle.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
