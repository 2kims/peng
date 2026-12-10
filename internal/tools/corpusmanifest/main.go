//go:build pengoracle

// Command corpusmanifest rewrites corpus/MANIFEST (corpus/README.md):
// "<sha256>  <path>" for every file under corpus/ except MANIFEST,
// sorted by path. With -check it only verifies the manifest and exits 1
// when it is stale.
//
//	go run -tags=pengoracle ./internal/tools/corpusmanifest [-check] [-corpus dir]
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/2kims/peng/internal/corpus"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("corpusmanifest", flag.ContinueOnError)
	check := fs.Bool("check", false, "verify corpus/MANIFEST instead of rewriting it")
	dir := fs.String("corpus", "", "corpus directory (default: corpus/ at the module root)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dir == "" {
		root, err := corpus.ModuleRoot(".")
		if err != nil {
			fmt.Fprintln(os.Stderr, "corpusmanifest:", err)
			return 2
		}
		*dir = filepath.Join(root, "corpus")
	}
	if *check {
		if err := corpus.CheckManifest(*dir); err != nil {
			fmt.Fprintln(os.Stderr, "corpusmanifest:", err)
			return 1
		}
		fmt.Println("corpus MANIFEST is up to date")
		return 0
	}
	if err := corpus.WriteManifest(*dir); err != nil {
		fmt.Fprintln(os.Stderr, "corpusmanifest:", err)
		return 1
	}
	return 0
}
