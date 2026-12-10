package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng"
)

// writePengYAML drops a minimal .peng/peng.yaml into the cwd so
// loadFileConfig succeeds. The database_url is never connected to in
// these tests (they assert on the pre-DB code paths).
func writePengYAML(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(".peng", 0o755); err != nil {
		t.Fatal(err)
	}
	body := "dialect: postgres\ndatabase_url: postgres://localhost:5432/unused\n"
	if err := os.WriteFile(filepath.Join(".peng", "peng.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunAdopt_InvalidMode(t *testing.T) {
	withTempProject(t, "m")
	writePengYAML(t)

	err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--mode=bogus"})
	if err == nil || !strings.Contains(err.Error(), "invalid --mode") {
		t.Fatalf("want invalid-mode error, got %v", err)
	}
}

func TestRunAdopt_RequiresSource(t *testing.T) {
	withTempProject(t, "m")
	writePengYAML(t)

	err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), nil)
	if err == nil || !strings.Contains(err.Error(), "source migrations directory is required") {
		t.Fatalf("want source-required error, got %v", err)
	}
}

func TestRunAdopt_RefusesNonEmptyMigrationsDir(t *testing.T) {
	dir := withTempProject(t, "m")
	writePengYAML(t)
	// An existing peng migration makes the project non-fresh.
	migDir := filepath.Join(dir, ".peng", "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "0001_x.up.sql"), []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "0001_x.down.sql"), []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"./somewhere"})
	if err == nil || !strings.Contains(err.Error(), "already contains") {
		t.Fatalf("want non-fresh guard error, got %v", err)
	}
}

func TestRunAdopt_ImportModeRejectsIncompatibleSource(t *testing.T) {
	dir := withTempProject(t, "m")
	writePengYAML(t)

	// A source folder peng can't recognize.
	src := filepath.Join(dir, "legacy")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "notes.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	err := runAdoptTo(context.Background(), &buf, strings.NewReader(""), []string{"--mode=import", src})
	if err == nil || !strings.Contains(err.Error(), "not cleanly importable") {
		t.Fatalf("want import-mode rejection, got %v", err)
	}
	// The scan report should have been printed before failing.
	if !strings.Contains(buf.String(), "format:") {
		t.Fatalf("expected scan report in output, got:\n%s", buf.String())
	}
}

// fakeAdoptProvider records what `peng adopt` asks of it. Its
// Dialect() is configurable to exercise the D10 baseline gate.
type fakeAdoptProvider struct {
	fakePreviewProvider
	dialect     string
	dumps       int
	markApplied [][]peng.Migration
}

func (f *fakeAdoptProvider) Dialect() string  { return f.dialect }
func (f *fakeAdoptProvider) LockKind() string { return "test" }
func (f *fakeAdoptProvider) SchemaDump(context.Context, string) (*peng.Snapshot, error) {
	f.dumps++
	return &peng.Snapshot{Dialect: f.dialect, SQL: "CREATE TABLE widgets (id bigint);\n"}, nil
}
func (f *fakeAdoptProvider) WrapBaseline(dump string) string { return "-- wrapped\n" + dump }
func (f *fakeAdoptProvider) MarkApplied(_ context.Context, migs []peng.Migration, _ bool) error {
	f.markApplied = append(f.markApplied, migs)
	return nil
}

func withAdoptTestSeams(t *testing.T, dialect string, p Provider) {
	t.Helper()
	oldLoad, oldOpen := adoptLoadConfig, adoptOpen
	t.Cleanup(func() { adoptLoadConfig, adoptOpen = oldLoad, oldOpen })
	adoptLoadConfig = func(string) (*fileConfig, error) {
		return &fileConfig{Dialect: dialect, DatabaseURL: "fake://live"}, nil
	}
	adoptOpen = func(context.Context, *fileConfig) (Provider, error) { return p, nil }
}

// writeUnimportableSource makes a folder ScanSource can't import, so
// --mode=auto falls back to a baseline.
func writeUnimportableSource(t *testing.T, dir string) string {
	t.Helper()
	src := filepath.Join(dir, "legacy")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "notes.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return src
}

func TestRunAdopt_BaselineRejectedForNonPostgres(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    func(dir string) []string
		wantMsg string
	}{
		{"--mode=baseline", func(string) []string { return []string{"--mode=baseline", "--yes"} }, "--mode=baseline is only supported for postgres"},
		{"--mode=auto fallback", func(dir string) []string { return []string{"--yes", writeUnimportableSource(t, dir)} }, "baseline fallback is only supported for postgres"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withTempProject(t, "m")
			p := &fakeAdoptProvider{dialect: peng.DialectSQLite}
			withAdoptTestSeams(t, peng.DialectSQLite, p)

			err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), tc.args(dir))
			if err == nil || !strings.Contains(err.Error(), tc.wantMsg) || !strings.Contains(err.Error(), "sqlite") {
				t.Fatalf("want %q error naming sqlite, got %v", tc.wantMsg, err)
			}
			if p.dumps != 0 || len(p.markApplied) != 0 {
				t.Fatalf("provider used after rejection: dumps=%d markApplied=%d", p.dumps, len(p.markApplied))
			}
			if migs, _ := peng.CollectMigrations(filepath.Join(dir, ".peng", "migrations")); len(migs) != 0 {
				t.Fatalf("migrations written after rejection: %d", len(migs))
			}
			if !p.closed {
				t.Fatal("provider not closed")
			}
		})
	}
}

func TestRunAdopt_BaselineUsesDescriberDialect(t *testing.T) {
	t.Run("postgres provider adopts a baseline", func(t *testing.T) {
		dir := withTempProject(t, "m")
		p := &fakeAdoptProvider{dialect: peng.DialectPostgres}
		withAdoptTestSeams(t, peng.DialectPostgres, p)

		if err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--yes", writeUnimportableSource(t, dir)}); err != nil {
			t.Fatal(err)
		}
		if p.dumps != 1 || len(p.markApplied) != 1 || len(p.markApplied[0]) != 1 {
			t.Fatalf("dumps=%d markApplied=%v", p.dumps, p.markApplied)
		}
		if got := p.markApplied[0][0].UpSQL; got != "-- wrapped\nCREATE TABLE widgets (id bigint);\n" {
			t.Fatalf("baseline UpSQL = %q", got)
		}
	})

	t.Run("provider dialect wins over the configured one", func(t *testing.T) {
		withTempProject(t, "m")
		p := &fakeAdoptProvider{dialect: peng.DialectSQLite}
		withAdoptTestSeams(t, peng.DialectPostgres, p)

		err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--mode=baseline", "--yes"})
		if err == nil || !strings.Contains(err.Error(), "only supported for postgres") {
			t.Fatalf("want rejection from the provider's Dialect(), got %v", err)
		}
	})
}
