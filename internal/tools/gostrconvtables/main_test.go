package main

import (
	"path/filepath"
	"testing"
)

// The committed Rust tables and fixtures must be what this Go toolchain
// generates.
func TestGeneratedFilesAreCurrent(t *testing.T) {
	stale, err := run(filepath.Join("..", "..", ".."), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range stale {
		t.Errorf("%s is stale; run `go run ./internal/tools/gostrconvtables`", f)
	}
}

func TestNumericText(t *testing.T) {
	for s, want := range map[string]bool{
		"42": true, "-0": true, "1e+06": true, "1.5": true,
		"042": false, " 42": false, "42.0": false, "1e3": false, "NaN": false, "+Inf": false,
	} {
		if got := numericText(s); got != want {
			t.Errorf("numericText(%q) = %v, want %v", s, got, want)
		}
	}
}
