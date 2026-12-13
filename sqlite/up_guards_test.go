package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
)

// --- WithRequireMigrations (#13) ---

func TestRequireMigrationsMissingDirFailsBeforeCreatingAnything(t *testing.T) {
	e := newTestEnv(t)
	if err := os.RemoveAll(e.migDir); err != nil {
		t.Fatal(err)
	}
	p := e.provider(WithRequireMigrations())
	_, err := p.Up(testCtx(t))
	var re *MigrationsRequiredError
	if !errors.As(err, &re) || !re.Missing || re.Dir != e.migDir {
		t.Fatalf("Up: %v (%#v), want a missing-directory MigrationsRequiredError", err, re)
	}
	if want := "peng/sqlite: migrations directory " + e.migDir + " does not exist"; err.Error() != want {
		t.Fatalf("message %q, want %q", err.Error(), want)
	}
	for _, f := range []string{e.path, e.path + ".peng-lock"} {
		if _, serr := os.Stat(f); !errors.Is(serr, os.ErrNotExist) {
			t.Fatalf("%s exists after a refused Up (stat: %v)", f, serr)
		}
	}
	if _, err := p.Status(testCtx(t)); !errors.As(err, &re) || !re.Missing {
		t.Fatalf("Status: %v, want a missing-directory MigrationsRequiredError", err)
	}
}

func TestRequireMigrationsEmptyDirFails(t *testing.T) {
	e := newTestEnv(t)
	if err := os.WriteFile(filepath.Join(e.migDir, "README"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := e.provider(WithRequireMigrations())
	_, err := p.Up(testCtx(t))
	var re *MigrationsRequiredError
	if !errors.As(err, &re) || re.Missing {
		t.Fatalf("Up: %v, want an empty-directory MigrationsRequiredError", err)
	}
	if want := "peng/sqlite: migrations directory " + e.migDir + " holds no migrations"; err.Error() != want {
		t.Fatalf("message %q, want %q", err.Error(), want)
	}
	if _, serr := os.Stat(e.path); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("database created after a refused Up (stat: %v)", serr)
	}
	if _, err := p.Status(testCtx(t)); !errors.As(err, &re) || re.Missing {
		t.Fatalf("Status: %v, want an empty-directory MigrationsRequiredError", err)
	}
}

func TestRequireMigrationsOffByDefaultAndPassesWithMigrations(t *testing.T) {
	e := newTestEnv(t)
	if _, err := e.provider().Up(testCtx(t)); err != nil {
		t.Fatalf("default Up on an empty directory: %v", err)
	}
	e.writeMigration("1", "a", "CREATE TABLE a (id INTEGER);", "DROP TABLE a;")
	got, err := e.provider(WithRequireMigrations()).Up(testCtx(t))
	if err != nil || len(got) != 1 {
		t.Fatalf("Up = %v, %v; want one applied", got, err)
	}
}

// --- WithNewer, WithChecksumChanged (#9) ---

func guardsEnv(t *testing.T) *testEnv {
	e := newTestEnv(t)
	e.writeMigration("1", "a", "CREATE TABLE a (id INTEGER);", "DROP TABLE a;")
	e.writeMigration("2", "b", "CREATE TABLE b (id INTEGER);", "DROP TABLE b;")
	if _, err := e.provider().Up(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestNewerDatabaseError(t *testing.T) {
	e := guardsEnv(t)
	for _, f := range []string{"2_b.up.sql", "2_b.down.sql"} {
		if err := os.Remove(filepath.Join(e.migDir, f)); err != nil {
			t.Fatal(err)
		}
	}
	// Off by default: the orphan is drift, not an error.
	if _, err := e.provider().Up(testCtx(t)); err != nil {
		t.Fatalf("default Up: %v", err)
	}
	e.writeMigration("0", "z", "CREATE TABLE z (id INTEGER);", "DROP TABLE z;")
	_, err := e.provider(WithNewer(PolicyError), WithOutOfOrder(peng.OutOfOrderWarn)).Up(testCtx(t))
	var ne *NewerDatabaseError
	if !errors.As(err, &ne) || ne.Head != "2" || ne.Latest != "1_a" {
		t.Fatalf("Up: %v, want NewerDatabaseError head 2 latest 1_a", err)
	}
	want := "peng/sqlite: the database is newer than the migrations: applied version 2 is above the highest migration, 1_a"
	if err.Error() != want {
		t.Fatalf("message %q, want %q", err.Error(), want)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM main.sqlite_schema WHERE name = 'z'"); n != 0 {
		t.Fatal("a pending migration ran after the newer-database refusal")
	}
}

func TestNewerIgnoresOrphansBelowTheHighestFile(t *testing.T) {
	e := guardsEnv(t)
	for _, f := range []string{"1_a.up.sql", "1_a.down.sql"} {
		if err := os.Remove(filepath.Join(e.migDir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.provider(WithNewer(PolicyError)).Up(testCtx(t)); err != nil {
		t.Fatalf("Up with an orphan below the head: %v", err)
	}
}

func TestNewerWithNoMigrationsAtAll(t *testing.T) {
	e := guardsEnv(t)
	if err := os.RemoveAll(e.migDir); err != nil {
		t.Fatal(err)
	}
	_, err := e.provider(WithNewer(PolicyError)).Up(testCtx(t))
	var ne *NewerDatabaseError
	if !errors.As(err, &ne) || ne.Head != "2" || ne.Latest != "" {
		t.Fatalf("Up: %v, want NewerDatabaseError head 2, no latest", err)
	}
	if want := "peng/sqlite: the database is newer than the migrations: applied version 2 is above the highest migration, none"; err.Error() != want {
		t.Fatalf("message %q, want %q", err.Error(), want)
	}
}

func TestNewerWarnProceeds(t *testing.T) {
	e := guardsEnv(t)
	for _, f := range []string{"2_b.up.sql", "2_b.down.sql"} {
		if err := os.Remove(filepath.Join(e.migDir, f)); err != nil {
			t.Fatal(err)
		}
	}
	var warned []error
	_, err := e.provider(WithNewer(PolicyWarn), WithWarnFunc(func(w error) { warned = append(warned, w) })).Up(testCtx(t))
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	var ne *NewerDatabaseError
	if len(warned) != 1 || !errors.As(warned[0], &ne) {
		t.Fatalf("warnings %v, want one NewerDatabaseError", warned)
	}
}

func TestChecksumChangedError(t *testing.T) {
	e := guardsEnv(t)
	e.writeMigration("2", "b", "CREATE TABLE b (id INTEGER); -- edited", "DROP TABLE b;")
	e.writeMigration("3", "c", "CREATE TABLE c (id INTEGER);", "DROP TABLE c;")
	_, err := e.provider(WithChecksumChanged(PolicyError)).Up(testCtx(t))
	var de *DriftError
	if !errors.As(err, &de) || len(de.Issues) != 1 || de.Issues[0].Version != "2" || de.Issues[0].Kind != peng.DriftChecksumChanged {
		t.Fatalf("Up: %v, want a DriftError with one checksum_changed issue for 2", err)
	}
	if want := "peng/sqlite: applied migration(s) changed since they were applied: 2_b"; err.Error() != want {
		t.Fatalf("message %q, want %q", err.Error(), want)
	}
	if !strings.HasPrefix(de.Issues[0].Detail, "applied checksum ") {
		t.Fatalf("detail %q", de.Issues[0].Detail)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM main.sqlite_schema WHERE name = 'c'"); n != 0 {
		t.Fatal("a pending migration ran after the checksum refusal")
	}
	// Warn mode applies 3 and reports the same error as a warning.
	var warned []error
	got, err := e.provider(WithChecksumChanged(PolicyWarn), WithWarnFunc(func(w error) { warned = append(warned, w) })).Up(testCtx(t))
	if err != nil || len(got) != 1 || len(warned) != 1 || !errors.As(warned[0], &de) {
		t.Fatalf("warn Up = %v, %v, warnings %v", got, err, warned)
	}
}

// Checksums cover exact bytes: a CRLF rewrite of an applied file (git
// autocrlf at checkout, a packaging step) is a changed file.
func TestChecksumChangedCRLFRewrite(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration("1", "a", "CREATE TABLE a (id INTEGER);\nCREATE TABLE a2 (id INTEGER);\n", "DROP TABLE a;\n")
	if _, err := e.provider().Up(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	e.writeMigration("1", "a", "CREATE TABLE a (id INTEGER);\r\nCREATE TABLE a2 (id INTEGER);\r\n", "DROP TABLE a;\r\n")
	_, err := e.provider(WithChecksumChanged(PolicyError)).Up(testCtx(t))
	var de *DriftError
	if !errors.As(err, &de) {
		t.Fatalf("Up after a CRLF rewrite: %v, want a DriftError", err)
	}
}

func TestDriftReportError(t *testing.T) {
	if DriftReportError(peng.DriftReport{}) != nil {
		t.Fatal("no issues must be no error")
	}
	err := DriftReportError(peng.DriftReport{Issues: []peng.DriftIssue{{Kind: peng.DriftOrphaned, Version: "1", Name: "a"}, {Kind: peng.DriftOutOfOrder, Version: "0", Name: "z"}}})
	var de *DriftError
	if !errors.As(err, &de) || len(de.Issues) != 2 || err.Error() != "peng/sqlite: drift detected: 2 issue(s)" {
		t.Fatalf("got %v", err)
	}
}

// --- WithAtomic (#10) ---

func atomicEnv(t *testing.T) *testEnv {
	e := newTestEnv(t)
	e.writeMigration("1", "a", "CREATE TABLE a (id INTEGER);", "DROP TABLE a;")
	e.writeMigration("2", "b", "CREATE TABLE b (id INTEGER PRIMARY KEY); INSERT INTO b VALUES (1); INSERT INTO b VALUES (1);", "DROP TABLE b;")
	e.writeMigration("3", "c", "CREATE TABLE c (id INTEGER);", "DROP TABLE c;")
	return e
}

func TestAtomicFailureAppliesNothing(t *testing.T) {
	e := atomicEnv(t)
	got, err := e.provider(WithAtomic()).Up(testCtx(t))
	if err == nil || len(got) != 0 {
		t.Fatalf("Up = %v, %v; want nothing applied and an error", got, err)
	}
	if !strings.HasPrefix(err.Error(), "apply 2_b: exec up: ") {
		t.Fatalf("error %q", err)
	}
	db := e.helperDB()
	if n := e.queryInt(db, "SELECT COUNT(*) FROM main.sqlite_schema WHERE name IN ('a', 'b', 'c')"); n != 0 {
		t.Fatalf("%d user tables left after a failed atomic Up", n)
	}
	if n := e.queryInt(db, "SELECT COUNT(*) FROM main.peng_migrations"); n != 0 {
		t.Fatalf("%d bookkeeping rows left after a failed atomic Up", n)
	}
}

func TestAtomicSuccess(t *testing.T) {
	e := atomicEnv(t)
	e.writeMigration("2", "b", "CREATE TABLE b (id INTEGER);", "DROP TABLE b;")
	got, err := e.provider(WithAtomic()).Up(testCtx(t))
	if err != nil || len(got) != 3 {
		t.Fatalf("Up = %v, %v; want three applied", got, err)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM main.peng_migrations WHERE checksum <> ''"); n != 3 {
		t.Fatalf("%d bookkeeping rows, want 3", n)
	}
	got, err = e.provider(WithAtomic()).Up(testCtx(t))
	if err != nil || len(got) != 0 {
		t.Fatalf("second Up = %v, %v; want a no-op", got, err)
	}
}

func TestAtomicRefusesFKOffMigration(t *testing.T) {
	e := atomicEnv(t)
	e.writeMigration("2", "b", "-- peng:foreign_keys off\nCREATE TABLE b (id INTEGER);", "DROP TABLE b;")
	got, err := e.provider(WithAtomic()).Up(testCtx(t))
	var ae *AtomicUnsupportedError
	if !errors.As(err, &ae) || ae.Version != "2" || ae.Name != "b" || len(got) != 0 {
		t.Fatalf("Up = %v, %v; want AtomicUnsupportedError for 2_b", got, err)
	}
	want := `peng/sqlite: an atomic up cannot apply 2_b: its "-- peng:foreign_keys off" directive turns foreign keys off outside a transaction`
	if err.Error() != want {
		t.Fatalf("message %q, want %q", err.Error(), want)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM main.sqlite_schema WHERE name = 'a'"); n != 0 {
		t.Fatal("1_a ran before the refusal")
	}
}

func TestAtomicCancelRollsBackEverything(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration("1", "a", "CREATE TABLE a (id INTEGER);", "DROP TABLE a;")
	// A long recursive query, so the cancel lands inside the transaction.
	e.writeMigration("2", "slow", "CREATE TABLE s AS WITH RECURSIVE r(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM r) SELECT x FROM r LIMIT 400000000;", "DROP TABLE s;")
	ctx, cancel := context.WithCancel(testCtx(t))
	p := e.provider(WithAtomic())
	done := make(chan error, 1)
	var got []peng.Migration
	go func() {
		var err error
		got, err = p.Up(ctx)
		done <- err
	}()
	waitForTable(t, e, "peng_migrations")
	// 1_a has run by now; per-migration transactions would have
	// committed it.
	time.Sleep(300 * time.Millisecond)
	cancel()
	err := <-done
	if !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Fatalf("Up = %v, %v; want cancelled with nothing applied", got, err)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM main.sqlite_schema WHERE name IN ('a', 's')"); n != 0 {
		t.Fatal("a cancelled atomic Up left tables behind")
	}
}

// waitForTable waits until name exists in the database.
func waitForTable(t *testing.T, e *testEnv, name string) {
	t.Helper()
	for i := 0; i < 2000; i++ {
		db, err := Open(context.Background(), e.dsn, false)
		if err == nil {
			var n int
			qerr := db.QueryRow("SELECT COUNT(*) FROM main.sqlite_schema WHERE name = ?", name).Scan(&n)
			_ = db.Close()
			if qerr == nil && n > 0 {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("table %s never appeared", name)
}

func TestAtomicRefusesFKOffStrictMigration(t *testing.T) {
	e := atomicEnv(t)
	e.writeMigration("2", "b", "-- peng:foreign_keys off-strict\nCREATE TABLE b (id INTEGER);", "DROP TABLE b;")
	_, err := e.provider(WithAtomic()).Up(testCtx(t))
	var ae *AtomicUnsupportedError
	if !errors.As(err, &ae) || ae.Directive != "off-strict" {
		t.Fatalf("Up: %v, want AtomicUnsupportedError for off-strict", err)
	}
	want := `peng/sqlite: an atomic up cannot apply 2_b: its "-- peng:foreign_keys off-strict" directive turns foreign keys off outside a transaction`
	if err.Error() != want {
		t.Fatalf("message %q, want %q", err.Error(), want)
	}
}
