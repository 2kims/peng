package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/2kims/peng"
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
	m := peng.MigrationStatus{
		Migration: peng.Migration{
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

func TestUpDiff_UsesProviderScratcher(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeTestConfig(t, dir, "dialect: postgres\ndatabase_url: postgres://u@localhost/live\n")

	t.Run("auto scratch comes from the provider", func(t *testing.T) {
		p := &scratchingPreviewProvider{fakePreviewProvider: &fakePreviewProvider{diff: "+ CREATE TABLE widgets"}}
		var out bytes.Buffer
		ok, err := diffPreviewAndConfirm(context.Background(), p, &out, strings.NewReader("y\n"), "")
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Fatalf("expected confirmation; output:\n%s", out.String())
		}
		if len(p.scratchLive) != 1 || p.scratchLive[0] != "postgres://u@localhost/live" {
			t.Fatalf("WithScratch live DSNs = %q", p.scratchLive)
		}
		if len(p.previewCalls) != 1 || p.previewCalls[0][1] != "fake://scratch-from-provider" {
			t.Fatalf("SchemaPreview calls = %q", p.previewCalls)
		}
	})

	t.Run("provider without a scratcher gets a clear error", func(t *testing.T) {
		p := &fakePreviewProvider{diff: "x"}
		var out bytes.Buffer
		_, err := diffPreviewAndConfirm(context.Background(), p, &out, strings.NewReader("y\n"), "")
		if err == nil || !strings.Contains(err.Error(), "--scratch-dsn") {
			t.Fatalf("expected a no-scratcher error, got %v", err)
		}
		if len(p.previewCalls) != 0 {
			t.Fatalf("SchemaPreview should not run, got %q", p.previewCalls)
		}
	})
}
