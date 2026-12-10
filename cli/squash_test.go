package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/pg"
)

type fakeSquashProvider struct {
	statuses  []peng.MigrationStatus
	drift     peng.DriftReport
	schemaSQL string
	diff      string
	replaced  []peng.Migration
}

func (f fakeSquashProvider) Up(context.Context) ([]peng.Migration, error)  { return nil, nil }
func (f fakeSquashProvider) Down(context.Context) (*peng.Migration, error) { return nil, nil }
func (f fakeSquashProvider) Status(context.Context) ([]peng.MigrationStatus, error) {
	return f.statuses, nil
}
func (f fakeSquashProvider) ApplySeed(context.Context, string, ...peng.ApplySeedOption) (*peng.SeedRunResult, error) {
	return nil, nil
}
func (f fakeSquashProvider) ApplyAllSeeds(context.Context, ...peng.ApplySeedOption) ([]peng.SeedRunResult, error) {
	return nil, nil
}
func (f fakeSquashProvider) SeedStatus(context.Context) ([]peng.SeedStatus, error) { return nil, nil }
func (f fakeSquashProvider) Close()                                                {}
func (f fakeSquashProvider) Drift(context.Context) (peng.DriftReport, error) {
	return f.drift, nil
}
func (f fakeSquashProvider) SchemaDump(context.Context, string) (*peng.Snapshot, error) {
	return &peng.Snapshot{Dialect: peng.DialectPostgres, SQL: f.schemaSQL}, nil
}
func (f fakeSquashProvider) SchemaDiff(context.Context, string, string) (string, error) {
	return f.diff, nil
}

// WrapBaseline delegates to the real Postgres wrapper, so tests that
// check the generated baseline see exactly what Postgres users get.
func (f fakeSquashProvider) WrapBaseline(dump string) string {
	return (&pg.Provider{}).WrapBaseline(dump)
}
func (f *fakeSquashProvider) ReplaceAppliedMigrations(_ context.Context, migs []peng.Migration) error {
	f.replaced = append([]peng.Migration(nil), migs...)
	return nil
}

func withSquashTestSeams(t *testing.T, now time.Time, ctxFn func(context.Context, func(*fileConfig, Provider, squashPlan) error) error) {
	t.Helper()
	oldNow := squashNow
	oldContext := squashContext
	t.Cleanup(func() {
		squashNow = oldNow
		squashContext = oldContext
	})
	squashNow = func() time.Time { return now }
	squashContext = ctxFn
}

func TestBuildSquashPlan(t *testing.T) {
	p := fakeSquashProvider{statuses: []peng.MigrationStatus{
		{Migration: peng.Migration{Version: "20240101000000", Name: "first"}, Applied: true},
		{Migration: peng.Migration{Version: "20240102000000", Name: "second"}, Applied: true},
		{Migration: peng.Migration{Version: "20240103000000", Name: "third"}, Applied: false},
	}}

	plan, err := buildSquashPlan(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if plan.HeadVersion != "20240102000000" {
		t.Fatalf("head = %q, want 20240102000000", plan.HeadVersion)
	}
	if plan.Pending != 1 {
		t.Fatalf("pending = %d, want 1", plan.Pending)
	}
	if len(plan.Migrations) != 3 {
		t.Fatalf("migrations = %d, want 3", len(plan.Migrations))
	}
}

func TestDispatchSquashRoutes(t *testing.T) {
	err := Dispatch(context.Background(), []string{"squash"})
	if err == nil || !strings.Contains(err.Error(), "subcommand required") {
		t.Fatalf("expected squash subcommand error, got %v", err)
	}
}

func TestRunSquashPlanInvalidName(t *testing.T) {
	err := runSquashPlanTo(context.Background(), &bytes.Buffer{}, []string{"--name", "BadName"})
	if err == nil || !strings.Contains(err.Error(), "invalid --name") {
		t.Fatalf("expected invalid name error, got %v", err)
	}
}

func TestCheckSquashSafetyBlocksPending(t *testing.T) {
	p := fakeSquashProvider{}
	err := checkSquashSafety(context.Background(), p, &fileConfig{}, squashPlan{
		Migrations: []peng.Migration{{Version: "1", Name: "one"}},
		Pending:    1,
	}, "", false)
	if err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("expected pending error, got %v", err)
	}
}

func TestCheckSquashSafetyBlocksDrift(t *testing.T) {
	p := fakeSquashProvider{drift: peng.DriftReport{Issues: []peng.DriftIssue{{
		Kind:    peng.DriftChecksumChanged,
		Version: "1",
		Name:    "one",
	}}}}
	err := checkSquashSafety(context.Background(), p, &fileConfig{}, squashPlan{
		Migrations: []peng.Migration{{Version: "1", Name: "one"}},
	}, "", false)
	if err == nil || !strings.Contains(err.Error(), "drift") {
		t.Fatalf("expected drift error, got %v", err)
	}
}

func TestCheckSquashSafetySkipDriftAllowsIssues(t *testing.T) {
	p := fakeSquashProvider{drift: peng.DriftReport{Issues: []peng.DriftIssue{{
		Kind:    peng.DriftChecksumChanged,
		Version: "1",
		Name:    "one",
	}}}}
	err := checkSquashSafety(context.Background(), p, &fileConfig{}, squashPlan{
		Migrations: []peng.Migration{{Version: "1", Name: "one"}},
	}, "", true)
	if err != nil {
		t.Fatalf("skip drift check should allow issues, got %v", err)
	}
}

func TestCheckSquashSafetyBlocksSchemaDiff(t *testing.T) {
	p := fakeSquashProvider{diff: "--- live\n+++ migrations\n"}
	err := checkSquashSafety(context.Background(), p, &fileConfig{DatabaseURL: "postgres://live"}, squashPlan{
		Migrations: []peng.Migration{{Version: "1", Name: "one"}},
	}, "postgres://scratch", false)
	if err == nil || !strings.Contains(err.Error(), "live schema differs") {
		t.Fatalf("expected schema diff error, got %v", err)
	}
}

func TestPromptForSquash(t *testing.T) {
	var out bytes.Buffer
	ok, err := promptForSquash(&out, strings.NewReader("squash\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected confirmation")
	}

	out.Reset()
	ok, err = promptForSquash(&out, strings.NewReader("yes\n"))
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected non-matching input to abort")
	}
}

func TestRunSquashCreateConfirmWritesBaselineAndArchives(t *testing.T) {
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := writeSquashTestMigration(t, migDir, "20240101000000", "first")
	now := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	provider := &fakeSquashProvider{
		statuses:  []peng.MigrationStatus{{Migration: old, Applied: true}},
		schemaSQL: "CREATE TABLE widgets (id bigint);\n",
	}
	withSquashTestSeams(t, now, func(ctx context.Context, fn func(*fileConfig, Provider, squashPlan) error) error {
		plan, err := buildSquashPlan(ctx, provider)
		if err != nil {
			return err
		}
		return fn(&fileConfig{Dialect: peng.DialectPostgres, DatabaseURL: "postgres://live", MigrationsDir: migDir}, provider, plan)
	})

	var out bytes.Buffer
	if err := runSquashCreateTo(context.Background(), &out, strings.NewReader(""), []string{"--confirm"}); err != nil {
		t.Fatal(err)
	}

	version := "20240102030405"
	upPath := filepath.Join(migDir, version+"_squashed.up.sql")
	downPath := filepath.Join(migDir, version+"_squashed.down.sql")
	up, err := os.ReadFile(upPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(up), "CREATE TABLE widgets") {
		t.Fatalf("baseline missing schema SQL:\n%s", up)
	}
	if !strings.Contains(string(up), "SET search_path TO public") {
		t.Fatalf("baseline missing search_path reset:\n%s", up)
	}
	down, err := os.ReadFile(downPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(down), "intentionally not generated") {
		t.Fatalf("down file should be manual placeholder:\n%s", down)
	}
	archiveDir := filepath.Join(migDir, "archive", version)
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.Base(old.UpPath))); err != nil {
		t.Fatalf("old up not archived: %v", err)
	}
	if _, err := os.Stat(old.UpPath); !os.IsNotExist(err) {
		t.Fatalf("old up should be moved, got %v", err)
	}
}

func TestRunSquashCreatePromptDeclineDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := writeSquashTestMigration(t, migDir, "20240101000000", "first")
	now := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	provider := &fakeSquashProvider{
		statuses:  []peng.MigrationStatus{{Migration: old, Applied: true}},
		schemaSQL: "CREATE TABLE widgets (id bigint);\n",
	}
	withSquashTestSeams(t, now, func(ctx context.Context, fn func(*fileConfig, Provider, squashPlan) error) error {
		plan, err := buildSquashPlan(ctx, provider)
		if err != nil {
			return err
		}
		return fn(&fileConfig{Dialect: peng.DialectPostgres, DatabaseURL: "postgres://live", MigrationsDir: migDir}, provider, plan)
	})

	var out bytes.Buffer
	if err := runSquashCreateTo(context.Background(), &out, strings.NewReader("no\n"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(migDir, "20240102030405_squashed.up.sql")); !os.IsNotExist(err) {
		t.Fatalf("baseline should not be written after declined prompt, stat err = %v", err)
	}
	if _, err := os.Stat(old.UpPath); err != nil {
		t.Fatalf("old migration should remain active after declined prompt: %v", err)
	}
}

func TestRunSquashCreateArchiveCollisionDoesNotWriteBaseline(t *testing.T) {
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := writeSquashTestMigration(t, migDir, "20240101000000", "first")
	now := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	archiveDir := filepath.Join(migDir, "archive", "20240102030405")
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archiveDir, filepath.Base(old.UpPath)), []byte("collision"), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := &fakeSquashProvider{
		statuses:  []peng.MigrationStatus{{Migration: old, Applied: true}},
		schemaSQL: "CREATE TABLE widgets (id bigint);\n",
	}
	withSquashTestSeams(t, now, func(ctx context.Context, fn func(*fileConfig, Provider, squashPlan) error) error {
		plan, err := buildSquashPlan(ctx, provider)
		if err != nil {
			return err
		}
		return fn(&fileConfig{Dialect: peng.DialectPostgres, DatabaseURL: "postgres://live", MigrationsDir: migDir}, provider, plan)
	})

	err := runSquashCreateTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--confirm"})
	if err == nil || !strings.Contains(err.Error(), "archive preflight") {
		t.Fatalf("expected archive preflight error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(migDir, "20240102030405_squashed.up.sql")); !os.IsNotExist(err) {
		t.Fatalf("baseline should not be written after archive preflight failure, stat err = %v", err)
	}
	if _, err := os.Stat(old.UpPath); err != nil {
		t.Fatalf("old migration should remain active after archive preflight failure: %v", err)
	}
}

func TestRunSquashCreateInvalidName(t *testing.T) {
	err := runSquashCreateTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--name", "BadName"})
	if err == nil || !strings.Contains(err.Error(), "invalid --name") {
		t.Fatalf("expected invalid name error, got %v", err)
	}
}

func TestRunSquashCreateRejectsVersionNotGreaterThanHead(t *testing.T) {
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := writeSquashTestMigration(t, migDir, "20240102030405", "first")
	now := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	provider := &fakeSquashProvider{
		statuses: []peng.MigrationStatus{{Migration: old, Applied: true}},
	}
	withSquashTestSeams(t, now, func(ctx context.Context, fn func(*fileConfig, Provider, squashPlan) error) error {
		plan, err := buildSquashPlan(ctx, provider)
		if err != nil {
			return err
		}
		return fn(&fileConfig{Dialect: peng.DialectPostgres, DatabaseURL: "postgres://live", MigrationsDir: migDir}, provider, plan)
	})

	err := runSquashCreateTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--confirm", "--skip-drift-check"})
	if err == nil || !strings.Contains(err.Error(), "not greater than current head") {
		t.Fatalf("expected version ordering error, got %v", err)
	}
}

func TestArchiveMigrations(t *testing.T) {
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	m := peng.Migration{
		Version:  "20240101000000",
		Name:     "first",
		UpPath:   filepath.Join(migDir, "20240101000000_first.up.sql"),
		DownPath: filepath.Join(migDir, "20240101000000_first.down.sql"),
	}
	if err := os.WriteFile(m.UpPath, []byte("create table t();\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.DownPath, []byte("drop table t;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	archiveDir := filepath.Join(migDir, "archive", time.Now().UTC().Format("20060102150405"))
	if err := archiveMigrations(archiveDir, []peng.Migration{m}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.UpPath); !os.IsNotExist(err) {
		t.Fatalf("expected original up migration to move, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.Base(m.UpPath))); err != nil {
		t.Fatalf("expected archived up migration: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.Base(m.DownPath))); err != nil {
		t.Fatalf("expected archived down migration: %v", err)
	}
}

func TestSelectSquashedMigration(t *testing.T) {
	migs := []peng.Migration{
		{Version: "1", Name: "one"},
		{Version: "2", Name: "two"},
	}
	got, err := selectSquashedMigration(migs, "2")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "two" {
		t.Fatalf("got %q, want two", got.Name)
	}
	if _, err := selectSquashedMigration(migs, ""); err == nil {
		t.Fatal("expected ambiguity error without version")
	}
	only, err := selectSquashedMigration([]peng.Migration{{Version: "1", Name: "one"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if only.Name != "one" {
		t.Fatalf("got %q, want one", only.Name)
	}
	if _, err := selectSquashedMigration(nil, ""); err == nil {
		t.Fatal("expected empty migration error")
	}
}

func TestRunSquashMarkAppliedConfirmReplacesBookkeeping(t *testing.T) {
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSquashTestMigration(t, migDir, "20240102030405", "squashed")
	provider := &fakeSquashProvider{}
	withSquashMarkAppliedSeams(t, migDir, provider)

	if err := runSquashMarkAppliedTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--confirm"}); err != nil {
		t.Fatal(err)
	}
	if len(provider.replaced) != 1 {
		t.Fatalf("replaced %d migration(s), want 1", len(provider.replaced))
	}
	if provider.replaced[0].Version != "20240102030405" {
		t.Fatalf("recorded version %q", provider.replaced[0].Version)
	}
}

func TestRunSquashMarkAppliedPromptDeclineDoesNotOpenProvider(t *testing.T) {
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSquashTestMigration(t, migDir, "20240102030405", "squashed")
	provider := &fakeSquashProvider{}
	opened := false
	withSquashMarkAppliedSeams(t, migDir, provider)
	oldOpen := squashOpen
	squashOpen = func(ctx context.Context, cfg *fileConfig) (Provider, error) {
		opened = true
		return oldOpen(ctx, cfg)
	}

	if err := runSquashMarkAppliedTo(context.Background(), &bytes.Buffer{}, strings.NewReader("no\n"), nil); err != nil {
		t.Fatal(err)
	}
	if opened {
		t.Fatal("provider should not open after declined prompt")
	}
	if len(provider.replaced) != 0 {
		t.Fatalf("replaced %d migration(s), want 0", len(provider.replaced))
	}
}

func withSquashMarkAppliedSeams(t *testing.T, migrationsDir string, provider Provider) {
	t.Helper()
	oldLoad := squashLoadConfig
	oldOpen := squashOpen
	t.Cleanup(func() {
		squashLoadConfig = oldLoad
		squashOpen = oldOpen
	})
	squashLoadConfig = func(string) (*fileConfig, error) {
		return &fileConfig{
			Dialect:       peng.DialectPostgres,
			DatabaseURL:   "postgres://live",
			MigrationsDir: migrationsDir,
		}, nil
	}
	squashOpen = func(context.Context, *fileConfig) (Provider, error) {
		return provider, nil
	}
}

func writeSquashTestMigration(t *testing.T, dir, version, name string) peng.Migration {
	t.Helper()
	upPath := filepath.Join(dir, version+"_"+name+".up.sql")
	downPath := filepath.Join(dir, version+"_"+name+".down.sql")
	up := "CREATE TABLE " + name + " (id bigint);\n"
	down := "DROP TABLE " + name + ";\n"
	if err := os.WriteFile(upPath, []byte(up), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(downPath, []byte(down), 0o644); err != nil {
		t.Fatal(err)
	}
	return peng.Migration{
		Version:  version,
		Name:     name,
		UpSQL:    up,
		DownSQL:  down,
		UpPath:   upPath,
		DownPath: downPath,
	}
}

// customWrapSquashProvider overrides the fake's baseline wrapper with
// a recognisable one, to prove squash uses the provider's wrapper.
type customWrapSquashProvider struct {
	*fakeSquashProvider
	wrapped []string
}

func (p *customWrapSquashProvider) WrapBaseline(dump string) string {
	p.wrapped = append(p.wrapped, dump)
	return "-- wrapped by test provider\n" + dump + "-- end of test wrapper\n"
}

// noWrapSquashProvider can dump and check drift but has no
// peng.BaselineWrapper.
type noWrapSquashProvider struct {
	Provider
	inner *fakeSquashProvider
}

func (p noWrapSquashProvider) Drift(ctx context.Context) (peng.DriftReport, error) {
	return p.inner.Drift(ctx)
}
func (p noWrapSquashProvider) SchemaDump(ctx context.Context, dsn string) (*peng.Snapshot, error) {
	return p.inner.SchemaDump(ctx, dsn)
}

func TestSquash_UsesProviderBaselineWrapper(t *testing.T) {
	setup := func(t *testing.T, mk func(*fakeSquashProvider) Provider) (string, peng.Migration) {
		t.Helper()
		migDir := filepath.Join(t.TempDir(), "migrations")
		if err := os.MkdirAll(migDir, 0o755); err != nil {
			t.Fatal(err)
		}
		old := writeSquashTestMigration(t, migDir, "20240101000000", "first")
		base := &fakeSquashProvider{
			statuses:  []peng.MigrationStatus{{Migration: old, Applied: true}},
			schemaSQL: "CREATE TABLE widgets (id bigint);\n",
		}
		p := mk(base)
		withSquashTestSeams(t, time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC), func(ctx context.Context, fn func(*fileConfig, Provider, squashPlan) error) error {
			plan, err := buildSquashPlan(ctx, p)
			if err != nil {
				return err
			}
			return fn(&fileConfig{Dialect: peng.DialectPostgres, DatabaseURL: "postgres://live", MigrationsDir: migDir}, p, plan)
		})
		return migDir, old
	}
	upPath := func(migDir string) string {
		return filepath.Join(migDir, "20240102030405_squashed.up.sql")
	}

	t.Run("custom wrapper output is written verbatim", func(t *testing.T) {
		var custom *customWrapSquashProvider
		migDir, _ := setup(t, func(f *fakeSquashProvider) Provider {
			custom = &customWrapSquashProvider{fakeSquashProvider: f}
			return custom
		})
		if err := runSquashCreateTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--confirm"}); err != nil {
			t.Fatal(err)
		}
		if len(custom.wrapped) != 1 || custom.wrapped[0] != "CREATE TABLE widgets (id bigint);\n" {
			t.Fatalf("WrapBaseline calls = %q, want one call with the schema dump", custom.wrapped)
		}
		up, err := os.ReadFile(upPath(migDir))
		if err != nil {
			t.Fatal(err)
		}
		want := "-- wrapped by test provider\nCREATE TABLE widgets (id bigint);\n-- end of test wrapper\n"
		if string(up) != want {
			t.Fatalf("up.sql =\n%q\nwant\n%q", up, want)
		}
		if strings.Contains(string(up), "search_path") {
			t.Fatalf("up.sql contains the Postgres wrapper, not the provider's:\n%s", up)
		}
	})

	t.Run("postgres wrapper output is byte-identical", func(t *testing.T) {
		migDir, _ := setup(t, func(f *fakeSquashProvider) Provider { return f })
		if err := runSquashCreateTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--confirm"}); err != nil {
			t.Fatal(err)
		}
		up, err := os.ReadFile(upPath(migDir))
		if err != nil {
			t.Fatal(err)
		}
		want := "CREATE TABLE widgets (id bigint);\n\n-- peng: restore search_path so replay bookkeeping resolves.\nSET search_path TO public;\n"
		if string(up) != want {
			t.Fatalf("up.sql =\n%q\nwant\n%q", up, want)
		}
	})

	t.Run("provider without a wrapper fails before writing", func(t *testing.T) {
		migDir, old := setup(t, func(f *fakeSquashProvider) Provider {
			return noWrapSquashProvider{Provider: f, inner: f}
		})
		err := runSquashCreateTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--confirm"})
		if err == nil || !strings.Contains(err.Error(), "BaselineWrapper") {
			t.Fatalf("expected BaselineWrapper error, got %v", err)
		}
		if _, err := os.Stat(upPath(migDir)); !os.IsNotExist(err) {
			t.Fatalf("baseline should not be written, stat err = %v", err)
		}
		if _, err := os.Stat(old.UpPath); err != nil {
			t.Fatalf("old migration should not be archived: %v", err)
		}
	})
}
