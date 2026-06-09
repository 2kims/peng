package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/2kims/gindog"
)

func TestIndentBlock_AddsIndentToEveryLine(t *testing.T) {
	in := "CREATE TABLE x (id INT);\nALTER TABLE x ADD COLUMN y TEXT;"
	got := indentBlock(in, "  ")
	want := "  CREATE TABLE x (id INT);\n  ALTER TABLE x ADD COLUMN y TEXT;"
	if got != want {
		t.Errorf("indentBlock\ngot:  %q\nwant: %q", got, want)
	}
}

func TestIndentBlock_EmptyReturnsPlaceholder(t *testing.T) {
	got := indentBlock("", "  ")
	if got != "  (empty)" {
		t.Errorf("indentBlock empty = %q, want %q", got, "  (empty)")
	}
}

func TestIndentBlock_TrimsTrailingNewline(t *testing.T) {
	got := indentBlock("SELECT 1;\n", "> ")
	if strings.HasSuffix(got, "\n") {
		t.Errorf("indentBlock should trim trailing newline; got %q", got)
	}
}

func TestPrintMigrationPreview_IncludesVersionNameAndSQL(t *testing.T) {
	var buf bytes.Buffer
	m := gindog.MigrationStatus{
		Migration: gindog.Migration{
			Version: "20260604010000",
			Name:    "add_users",
			UpSQL:   "CREATE TABLE users (id BIGSERIAL PRIMARY KEY);",
		},
	}
	printMigrationPreview(&buf, m)
	s := buf.String()
	for _, want := range []string{"20260604010000_add_users", "CREATE TABLE users"} {
		if !strings.Contains(s, want) {
			t.Errorf("preview missing %q:\n%s", want, s)
		}
	}
}
