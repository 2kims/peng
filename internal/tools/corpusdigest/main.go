//go:build pengoracle

// Command corpusdigest runs the corpus against the Go engine
// (pengoracle) and prints the sorted digest lines of corpus/README.md,
// one per case: "<kind>/<id> <ok|mismatch|internal> <sha256>". Cases
// for another platform are listed as skipped on stderr.
//
//	go run -tags=pengoracle ./internal/tools/corpusdigest [-kinds a,b] [-oracle path] [-corpus dir]
//
// -v prints why each failing case failed, on stderr. -kinds takes vector kinds and "scenario" (default: all). Without
// -oracle it builds pengoracle from this module into a temporary
// directory. It exits 0 even when cases fail (the lines say so), 1 when
// the engine cannot be driven or the corpus does not load, 2 on usage
// errors.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/2kims/peng/internal/corpus"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("corpusdigest", flag.ContinueOnError)
	kinds := fs.String("kinds", "", "comma-separated vector kinds and scenario (default: all)")
	oracle := fs.String("oracle", "", "pengoracle binary (default: build it)")
	dir := fs.String("corpus", "", "corpus directory (default: corpus/ at the module root)")
	verbose := fs.Bool("v", false, "print why each case that is not ok failed, on stderr")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	sel, err := corpus.ParseKinds(*kinds)
	if err != nil {
		fmt.Fprintln(os.Stderr, "corpusdigest:", err)
		return 2
	}
	ctx := context.Background()
	root, err := corpus.ModuleRoot(".")
	if err != nil && (*dir == "" || *oracle == "") {
		fmt.Fprintln(os.Stderr, "corpusdigest:", err)
		return 2
	}
	if *dir == "" {
		*dir = filepath.Join(root, "corpus")
	}
	bin := *oracle
	if bin == "" {
		tmp, err := os.MkdirTemp("", "corpusdigest-")
		if err != nil {
			fmt.Fprintln(os.Stderr, "corpusdigest:", err)
			return 1
		}
		defer os.RemoveAll(tmp)
		if bin, err = corpus.BuildOracle(ctx, root, tmp); err != nil {
			fmt.Fprintln(os.Stderr, "corpusdigest:", err)
			return 1
		}
	}
	if bin, err = filepath.Abs(bin); err != nil {
		fmt.Fprintln(os.Stderr, "corpusdigest:", err)
		return 1
	}
	c, err := corpus.Load(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "corpusdigest:", err)
		return 1
	}
	r := &corpus.Runner{Engine: &corpus.Engine{Bin: bin}}
	results, skipped, err := r.Run(ctx, c, sel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "corpusdigest:", err)
		return 1
	}
	for _, s := range skipped {
		fmt.Fprintln(os.Stderr, "skipped (platform):", s)
	}
	if *verbose {
		for _, r := range results {
			if r.Outcome != corpus.OutcomeOK {
				fmt.Fprintf(os.Stderr, "%s %s:\n  %s\n", r.Name(), r.Outcome, strings.Join(r.Failures, "\n  "))
			}
		}
	}
	for _, line := range corpus.Lines(results) {
		fmt.Println(line)
	}
	return 0
}
