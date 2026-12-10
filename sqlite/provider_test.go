package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/2kims/peng"
)

func TestStatus_MissingDatabaseNotCreated(t *testing.T) {
	root := t.TempDir()
	// Work from an empty directory so a stray file (for example from the
	// in-memory stand-in) would show up.
	cwd := filepath.Join(root, "cwd")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)

	dbDir := filepath.Join(root, "not", "yet")
	dsn, err := NormalizeDSN(filepath.Join(dbDir, "app.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	migDir, seedDir := filepath.Join(root, "migrations"), filepath.Join(root, "seeds")
	for _, d := range []string{migDir, seedDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{v1, v2} {
		for _, suffix := range []string{".up.sql", ".down.sql"} {
			if err := os.WriteFile(filepath.Join(migDir, v+"_m"+suffix), []byte("SELECT 1;\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(seedDir, v1+"_fill.sql"), []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p, err := NewProvider(peng.Config{Dialect: peng.DialectSQLite, MigrationsDir: migDir, SeedsDir: seedDir}, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx := testCtx(t)

	st, err := p.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(st) != 2 || st[0].Applied || st[1].Applied || st[0].OutOfOrder {
		t.Fatalf("Status = %+v, want two pending migrations", st)
	}
	rep, err := p.Drift(ctx)
	if err != nil || len(rep.Issues) != 0 {
		t.Fatalf("Drift = %+v, %v; want no issues", rep, err)
	}
	ss, err := p.SeedStatus(ctx)
	if err != nil || len(ss) != 1 || ss[0].Applied {
		t.Fatalf("SeedStatus = %+v, %v; want one unapplied seed", ss, err)
	}
	model, err := p.SchemaModel(ctx)
	if err != nil || model == nil || len(model.Tables) != 0 || model.Tables == nil || model.Dialect != peng.DialectSQLite {
		t.Fatalf("SchemaModel = %+v, %v; want an empty sqlite model", model, err)
	}
	snap, err := p.SchemaDump(ctx, dsn)
	if err != nil || snap.SQL != "" || snap.HeadVersion != "" || snap.Dialect != peng.DialectSQLite || snap.DBVersion == "" {
		t.Fatalf("SchemaDump = %+v, %v; want an empty sqlite snapshot", snap, err)
	}
	// Ad-hoc SQL needs a real database: it fails clearly rather than
	// answering from a stand-in (or creating the file).
	wantMissing := "database " + filepath.Join(dbDir, "app.db") + " does not exist yet; run `peng up` first"
	if _, err := p.RunSQL(ctx, "SELECT 1 AS one", 0); !errors.Is(err, ErrDatabaseNotFound) || err.Error() != wantMissing {
		t.Fatalf("RunSQL SELECT 1 on a missing database: err = %v, want %q", err, wantMissing)
	}
	if _, err := p.RunSQL(ctx, "SELECT * FROM widgets", 0); !errors.Is(err, ErrDatabaseNotFound) || err.Error() != wantMissing {
		t.Fatalf("RunSQL on a missing table of a missing database: err = %v, want %q", err, wantMissing)
	}
	if _, err := p.RunSQL(ctx, "CREATE TABLE widgets (id INTEGER)", 0); !errors.Is(err, ErrDatabaseNotFound) || err.Error() != wantMissing {
		t.Fatalf("RunSQL CREATE TABLE on a missing database: err = %v, want %q (it would have gone nowhere)", err, wantMissing)
	}
	if _, err := p.RunQuery(ctx, "SELECT ?1 AS v", []any{"x"}); !errors.Is(err, ErrDatabaseNotFound) || err.Error() != wantMissing {
		t.Fatalf("RunQuery on a missing database: err = %v, want %q", err, wantMissing)
	}

	if _, err := os.Stat(dbDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only operations created %s (err %v)", dbDir, err)
	}
	if entries, _ := os.ReadDir(cwd); len(entries) != 0 {
		t.Fatalf("read-only operations left files in the working directory: %v", entries)
	}

	// The first write creates the database, and then Status sees it.
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dbDir, "app.db")); err != nil {
		t.Fatalf("Up did not create the database: %v", err)
	}
	st, err = p.Status(ctx)
	if err != nil || len(st) != 2 || !st[0].Applied || !st[1].Applied {
		t.Fatalf("Status after Up = %+v, %v", st, err)
	}
}

// Read-only operations on an existing database without bookkeeping
// tables do not create them.
func TestStatus_DoesNotWriteBookkeeping(t *testing.T) {
	e := newTestEnv(t)
	db := e.helperDB()
	e.exec(db, "CREATE TABLE app (id INTEGER)")
	p := e.provider()
	if _, err := p.Status(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SeedStatus(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	if n := e.queryInt(db, "SELECT COUNT(*) FROM sqlite_schema WHERE name LIKE 'peng_%'"); n != 0 {
		t.Fatalf("read-only operations created %d bookkeeping objects", n)
	}
	if _, err := os.Stat(LockPath(e.path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only operations created the lock sidecar (err %v)", err)
	}
}

// lockProbingRunner is a SeedRunner that, like the real seed-runner
// subprocess, opens its own connection to the database and writes,
// while checking that peng holds the file lock.
type lockProbingRunner struct {
	t           *testing.T
	dsn, path   string
	lockWasHeld atomic.Bool
	calls       atomic.Int32
}

func (r *lockProbingRunner) Run(ctx context.Context, s peng.Seed) error {
	r.calls.Add(1)
	probeCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	l, err := AcquireLock(probeCtx, r.path)
	cancel()
	switch {
	case err == nil:
		_ = l.Release()
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		// Only the probe's own deadline shows the lock is held; any
		// other failure says nothing about it.
		r.lockWasHeld.Store(true)
	default:
		r.t.Errorf("lock probe failed for a reason other than its deadline: %v", err)
	}

	db, err := Open(ctx, r.dsn, false)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, "INSERT INTO seeded (label) VALUES (?)", s.Name)
	return err
}

func TestGoSeed_RunnerCanWriteWhileLockHeld(t *testing.T) {
	e := newTestEnv(t)
	e.exec(e.helperDB(), "CREATE TABLE seeded (label TEXT NOT NULL)")
	if err := os.MkdirAll(filepath.Join(e.seedDir, v1+"_go_fill"), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &lockProbingRunner{t: t, dsn: e.dsn, path: e.path}
	p := e.provider(WithSeedRunner(runner))

	type outcome struct {
		res *peng.SeedRunResult
		err error
	}
	done := make(chan outcome, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go func() {
		res, err := p.ApplySeed(ctx, "go_fill")
		done <- outcome{res, err}
	}()
	var out outcome
	select {
	case out = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("ApplySeed of a Go seed did not finish: the runner's write is blocked by a lock peng holds")
	}
	if out.err != nil {
		t.Fatalf("ApplySeed: %v", out.err)
	}
	if !out.res.Applied {
		t.Fatalf("result = %+v, want applied", *out.res)
	}
	if !runner.lockWasHeld.Load() {
		t.Fatal("the peng file lock was not held while the Go seed ran")
	}
	db := e.helperDB()
	if n := e.queryInt(db, "SELECT COUNT(*) FROM seeded WHERE label = 'go_fill'"); n != 1 {
		t.Fatalf("runner rows = %d, want 1", n)
	}
	if n := e.queryInt(db, "SELECT COUNT(*) FROM peng_seeds WHERE version = '"+v1+"'"); n != 1 {
		t.Fatal("Go seed not recorded")
	}
	// The lock is released afterwards.
	l, err := AcquireLock(testCtx(t), e.path)
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Release()
}

// A forced re-run of a Go seed whose runner fails keeps the previous
// applied record.
func TestGoSeed_FailedForcedRerunKeepsRecord(t *testing.T) {
	e := newTestEnv(t)
	e.exec(e.helperDB(), "CREATE TABLE seeded (label TEXT NOT NULL)")
	if err := os.MkdirAll(filepath.Join(e.seedDir, v1+"_go_fill"), 0o755); err != nil {
		t.Fatal(err)
	}
	var fail atomic.Bool
	runner := seedRunnerFunc(func(ctx context.Context, s peng.Seed) error {
		if fail.Load() {
			return errors.New("boom")
		}
		return nil
	})
	p := e.provider(WithSeedRunner(runner))
	if _, err := p.ApplySeed(testCtx(t), "go_fill"); err != nil {
		t.Fatal(err)
	}
	before, err := p.SeedStatus(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	fail.Store(true)
	if _, err := p.ApplySeed(testCtx(t), "go_fill", peng.WithForce()); err == nil {
		t.Fatal("forced re-run with a failing runner succeeded")
	}
	after, err := p.SeedStatus(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	if !after[0].Applied || !after[0].AppliedAt.Equal(before[0].AppliedAt) {
		t.Fatalf("record after the failed re-run = %+v, want the original %+v", after[0], before[0])
	}
}

type seedRunnerFunc func(ctx context.Context, s peng.Seed) error

func (f seedRunnerFunc) Run(ctx context.Context, s peng.Seed) error { return f(ctx, s) }

// appliedAtFormat is what the column DEFAULT writes.
var appliedAtFormat = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)

func TestBookkeeping_AppliedAtRoundTripsUTC(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "one", "CREATE TABLE one (id INTEGER);\n", "DROP TABLE one;\n")
	if err := os.WriteFile(filepath.Join(e.seedDir, v1+"_fill.sql"), []byte("INSERT INTO one VALUES (1);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	p := e.provider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ApplySeed(testCtx(t), "fill"); err != nil {
		t.Fatal(err)
	}
	first, err := p.Status(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	firstSeeds, err := p.SeedStatus(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	p.Close()

	fresh := e.provider()
	second, err := fresh.Status(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	secondSeeds, err := fresh.SeedStatus(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}

	check := func(what string, a, b time.Time) {
		t.Helper()
		if a.Location() != time.UTC || b.Location() != time.UTC {
			t.Errorf("%s: locations %v / %v, want UTC", what, a.Location(), b.Location())
		}
		if !a.Equal(b) {
			t.Errorf("%s: %s, then %s from a fresh Provider", what, a, b)
		}
		if d := a.Sub(start); d < -time.Second || d > time.Minute {
			t.Errorf("%s: %s is not the time it was applied (%s)", what, a, start.UTC())
		}
	}
	check("migration applied_at", first[0].AppliedAt, second[0].AppliedAt)
	check("seed applied_at", firstSeeds[0].AppliedAt, secondSeeds[0].AppliedAt)

	db := e.helperDB()
	for _, table := range []string{"peng_migrations", "peng_seeds"} {
		var raw string
		if err := db.QueryRowContext(context.Background(), "SELECT applied_at FROM "+table).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if !appliedAtFormat.MatchString(raw) {
			t.Errorf("%s.applied_at stored as %q, want RFC 3339 UTC with milliseconds", table, raw)
		}
	}

	// Rows written by hand in other common spellings are read too.
	for raw, want := range map[string]time.Time{
		"2026-01-01 00:00:00+00:00":      time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		"2026-01-01 02:30:00+02:00":      time.Date(2026, 1, 1, 0, 30, 0, 0, time.UTC),
		"2026-01-01 00:00:00":            time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		"2026-01-01T00:00:00.5Z":         time.Date(2026, 1, 1, 0, 0, 0, 5e8, time.UTC),
		"2026-01-01T00:00:00.123456789Z": time.Date(2026, 1, 1, 0, 0, 0, 123456789, time.UTC),
	} {
		e.exec(db, "DELETE FROM peng_migrations")
		e.exec(db, "INSERT INTO peng_migrations (version, name, applied_at, duration_ms, checksum) VALUES ('"+v1+"', 'one', '"+raw+"', 0, '')")
		st, err := fresh.Status(testCtx(t))
		if err != nil {
			t.Fatalf("Status with applied_at %q: %v", raw, err)
		}
		if got := st[0].AppliedAt; !got.Equal(want) || got.Location() != time.UTC {
			t.Errorf("applied_at %q read as %s, want %s", raw, got, want)
		}
	}
}
