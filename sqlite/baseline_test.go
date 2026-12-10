package sqlite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWrapBaseline_Replays(t *testing.T) {
	ctx := testCtx(t)
	src := newTestEnv(t)
	richSchemaMigrations(src)
	sp := src.provider()
	if _, err := sp.Up(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := sp.SchemaDump(ctx, src.dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"CREATE TABLE gadgets", "CREATE INDEX gadgets_widget_idx", "CREATE VIEW widget_counts", "CREATE TRIGGER widgets_touch"} {
		if !strings.Contains(snap.SQL, want) {
			t.Fatalf("source dump lacks %q:\n%s", want, snap.SQL)
		}
	}

	wrapped := sp.WrapBaseline(snap.SQL + "\n\n\n")
	if !strings.HasSuffix(wrapped, ";\n") || strings.HasSuffix(wrapped, "\n\n") {
		t.Fatalf("baseline must end in exactly one newline: %q", wrapped[max(0, len(wrapped)-20):])
	}
	if strings.TrimRight(wrapped, "\n") != strings.TrimRight(snap.SQL, "\n") {
		t.Fatalf("WrapBaseline changed the dump\n--- dump\n%s\n--- wrapped\n%s", snap.SQL, wrapped)
	}
	if got := sp.WrapBaseline(wrapped); got != wrapped {
		t.Fatalf("WrapBaseline is not idempotent:\n%q\n%q", wrapped, got)
	}

	// Replay the baseline as the only migration of a new project, the
	// way `peng up` runs a squashed baseline.
	dst := newTestEnv(t)
	dst.writeMigration("20260201000000", "squashed", wrapped, "-- no down\nSELECT 1;\n")
	dp := dst.provider()
	applied, err := dp.Up(ctx)
	if err != nil {
		t.Fatalf("replaying the baseline: %v", err)
	}
	if len(applied) != 1 {
		t.Fatalf("applied %d migrations, want 1", len(applied))
	}
	if got := dumpOf(t, dst.dsn); got != snap.SQL {
		t.Fatalf("replayed schema differs\n--- original\n%s\n--- replayed\n%s", snap.SQL, got)
	}
	report, err := dp.Drift(ctx)
	if err != nil || len(report.Issues) != 0 {
		t.Fatalf("drift after replay = %+v, %v", report.Issues, err)
	}
}

func TestWrapBaseline_EmptySchemaIsANoOp(t *testing.T) {
	ctx := testCtx(t)
	e := newTestEnv(t)
	p := e.provider()
	wrapped := p.WrapBaseline("")
	if strings.TrimSpace(wrapped) == "" {
		t.Fatal("an empty baseline would be rejected by `peng up`")
	}
	if err := os.WriteFile(filepath.Join(e.migDir, "20260201000000_squashed.up.sql"), []byte(wrapped), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.migDir, "20260201000000_squashed.down.sql"), []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("Up of the empty baseline: %v", err)
	}
	if got := dumpOf(t, e.dsn); got != "" {
		t.Fatalf("empty baseline created schema:\n%s", got)
	}
}
