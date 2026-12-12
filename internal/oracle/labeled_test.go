//go:build pengoracle

package oracle

import (
	"testing"

	"github.com/2kims/peng/sqlite"
)

// Codex review of R-a3: WHAT keeps a delimiter inside a quoted value, and
// a known label is matched first even when it is empty or looks like an
// engine wrapper.
func TestClassifyLabeled_WhatAndOddLabels(t *testing.T) {
	cases := []struct {
		label, body, wantCat, wantWhat string
		directive                      bool
	}{
		{"m.up.sql", "PRAGMA defer_foreign_keys = 'a is not allowed in a migration: b'", CatValidation, "PRAGMA defer_foreign_keys ='a is not allowed in a migration: b'", false},
		{"", "COMMIT", CatValidation, "COMMIT", false},
		{"acquire lock: m.up.sql", "COMMIT", CatValidation, "COMMIT", false},
		{"", "-- peng:foreign_keys x", CatDirective, "", true},
		{"apply 1_x: m.up.sql", "-- peng:foreign_keys x", CatDirective, "", true},
	}
	for _, c := range cases {
		var err error
		if c.directive {
			_, err = sqlite.OracleForeignKeysDirective(c.label, c.body)
		} else {
			err = sqlite.ValidateMigrationSQL(c.label, c.body)
		}
		if err == nil {
			t.Fatalf("%q %q: no error", c.label, c.body)
		}
		e := classifyLabeled(err, c.label)
		if e.Category != c.wantCat || e.File != c.label || e.Line != 1 || e.What != c.wantWhat {
			t.Errorf("%q %q: got %+v", c.label, c.body, e)
		}
	}
}
