package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Regression tests for the review of 64bedce: each fails there.

// ── validator ─────────────────────────────────────────────────────

func TestReview_BOMIsWhitespace(t *testing.T) {
	// SQLite skips a byte order mark like a space, so "\uFEFFCOMMIT" is
	// a COMMIT that would end peng's transaction mid-migration.
	for _, sep := range []string{"\uFEFF", "\f", "\v", "\uFEFF\uFEFF", " \uFEFF\f\v"} {
		sql := "CREATE TABLE a(id);\n" + sep + "COMMIT;\nCREATE TABLE b(id);"
		err := ValidateMigrationSQL("m.up.sql", sql)
		if err == nil || !strings.Contains(err.Error(), "COMMIT is not allowed") {
			t.Errorf("%q before COMMIT: err = %v, want COMMIT rejected", sep, err)
		}
	}
	// The BOM separates words, it does not join them: CREATE TABLE
	// still parses, and the statement is allowed.
	if err := ValidateMigrationSQL("m.up.sql", "\uFEFFCREATE\uFEFFTABLE x(id);"); err != nil {
		t.Errorf("BOM-separated CREATE TABLE: %v", err)
	}

	// SQLite agrees: the BOM-prefixed COMMIT runs as a COMMIT.
	e := newTestEnv(t)
	conn, err := e.helperDB().Conn(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range []string{"BEGIN", "CREATE TABLE a(id)", "\uFEFFCOMMIT"} {
		if _, err := conn.ExecContext(testCtx(t), q); err != nil {
			t.Fatalf("%q: %v", q, err)
		}
	}
	if _, err := conn.ExecContext(testCtx(t), "COMMIT"); err == nil {
		t.Fatal("a transaction was still open: SQLite did not run \\uFEFFCOMMIT as COMMIT")
	}
}

func TestReview_DeferForeignKeysOnlyOn(t *testing.T) {
	for _, q := range []string{
		"PRAGMA defer_foreign_keys = ON",
		"PRAGMA defer_foreign_keys=on",
		"PRAGMA defer_foreign_keys = 1",
		"PRAGMA defer_foreign_keys = TRUE",
		"PRAGMA defer_foreign_keys = yes",
		"PRAGMA defer_foreign_keys = 'on'",
		`PRAGMA defer_foreign_keys = "Yes"`,
		"PRAGMA defer_foreign_keys = [true]",
		"PRAGMA defer_foreign_keys(ON)",
		"PRAGMA main.defer_foreign_keys = 'ON'",
		`PRAGMA "defer_foreign_keys" = on`,
	} {
		if err := ValidateMigrationSQL("m.up.sql", q+";"); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
	for _, q := range []string{
		"PRAGMA defer_foreign_keys = OFF",
		"PRAGMA defer_foreign_keys = 0",
		"PRAGMA defer_foreign_keys = false",
		"PRAGMA defer_foreign_keys = no",
		"PRAGMA defer_foreign_keys = 'off'",
		"PRAGMA defer_foreign_keys(0)",
		"PRAGMA defer_foreign_keys = 2",
		"PRAGMA defer_foreign_keys = -1",
		"PRAGMA defer_foreign_keys",
		"PRAGMA main.defer_foreign_keys = off",
		"PRAGMA 'defer_foreign_keys' = no",
		"PRAGMA [defer_foreign_keys] = OFF",
	} {
		err := ValidateMigrationSQL("m.up.sql", q+";")
		if err == nil || !strings.Contains(err.Error(), "defer_foreign_keys") {
			t.Errorf("%s: err = %v, want it rejected", q, err)
		}
	}

	// An allowed spelling really runs, and defers the check to COMMIT.
	e := newTestEnv(t)
	e.writeMigration(v1, "deferred",
		"CREATE TABLE parent (id INTEGER PRIMARY KEY);\n"+
			"CREATE TABLE child (parent_id INTEGER REFERENCES parent (id));\n"+
			"PRAGMA defer_foreign_keys = 'yes';\n"+
			"INSERT INTO child VALUES (1);\n"+
			"INSERT INTO parent VALUES (1);\n",
		"SELECT 1;\n")
	if _, err := e.provider().Up(testCtx(t)); err != nil {
		t.Fatalf("Up with PRAGMA defer_foreign_keys = 'yes': %v", err)
	}
}

func TestReview_TriggerEndOnlyAtStatementStart(t *testing.T) {
	src := `CREATE TABLE t("end" INTEGER); CREATE TABLE dst(v INTEGER); ` +
		`CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO dst SELECT end; SELECT 1; END;`
	if err := ValidateMigrationSQL("m.up.sql", src); err != nil {
		t.Fatalf("trigger selecting a column named end: %v", err)
	}
	// CASE ... END inside a body, and END right after a body statement.
	withCase := "CREATE TRIGGER tr2 AFTER INSERT ON t BEGIN INSERT INTO dst SELECT CASE WHEN 1 THEN 2 END; END;\nCOMMIT;"
	if err := ValidateMigrationSQL("m.up.sql", withCase); err == nil || !strings.Contains(err.Error(), "COMMIT is not allowed") {
		t.Fatalf("COMMIT after a trigger with CASE: err = %v, want COMMIT rejected", err)
	}

	// It really runs on SQLite: the migration applies and the trigger
	// is in the schema.
	e := newTestEnv(t)
	e.writeMigration(v1, "trigger_end", src+"\n", "SELECT 1;\n")
	if _, err := e.provider().Up(testCtx(t)); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM sqlite_schema WHERE type = 'trigger' AND name = 'tr'"); n != 1 {
		t.Fatal("trigger tr was not created")
	}
}

func TestReview_PragmaNamesInAnyQuoting(t *testing.T) {
	for _, q := range []string{
		"PRAGMA 'foreign_keys' = OFF",
		`PRAGMA "journal_mode" = WAL`,
		"PRAGMA [synchronous] = 0",
		"PRAGMA `temp_store` = 1",
		"PRAGMA main.'legacy_alter_table' = 1",
		`PRAGMA "main"."writable_schema" = 1`,
		"PRAGMA [main].[Locking_Mode] = EXCLUSIVE",
		"PRAGMA 'Auto_Vacuum' = FULL",
	} {
		if err := ValidateMigrationSQL("m.up.sql", q+";"); err == nil {
			t.Errorf("%s was allowed", q)
		}
	}
}

// ── foreign keys off ──────────────────────────────────────────────

func TestReview_ForeignKeysOffRejectsRepointedOrphan(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", orphanSchema, "SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up v1: %v", err)
	}
	e.insertOrphans("INSERT INTO notes (author_id, body) VALUES (777, 'orphan')")

	// The same row stays an orphan, but now of a different missing
	// author: same table pair, same count, same rowid, new dangling key.
	e.writeMigration(v2, "repoint",
		ForeignKeysOffDirective+"\nUPDATE notes SET author_id = 888 WHERE author_id = 777;\n", "SELECT 1;\n")
	_, err := p.Up(testCtx(t))
	if err == nil || !strings.Contains(err.Error(), "notes(author_id) = (888) → authors") {
		t.Fatalf("Up repointing an orphan to another missing author: err = %v, want the new violation reported", err)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM notes WHERE author_id = 777"); n != 1 {
		t.Fatal("the failed migration was not rolled back")
	}
}

func TestReview_ForeignKeysRestoredWhenDisableFails(t *testing.T) {
	// A cancellation can land after PRAGMA foreign_keys = OFF took
	// effect but before ExecContext returns. The restore must already be
	// registered then.
	orig := disableForeignKeys
	t.Cleanup(func() { disableForeignKeys = orig })
	disableForeignKeys = func(ctx context.Context, conn *sql.Conn) error {
		if err := orig(ctx, conn); err != nil {
			return err
		}
		return context.Canceled
	}

	e := newTestEnv(t)
	e.writeMigration(v1, "fk_off", ForeignKeysOffDirective+"\nCREATE TABLE a (id INTEGER);\n", "SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Up: err = %v, want the disable failure", err)
	}
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("foreign_keys = %d on the migration's connection after a failed disable, want 1", got)
	}
}

func TestReview_ForeignKeysRestoredOnSameConnection(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "fk_off", ForeignKeysOffDirective+"\nCREATE TABLE a (id INTEGER);\n", "SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up: %v", err)
	}
	// fkOnSameConn fails if the connection (and its TEMP marker) was
	// discarded instead of restored.
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("foreign_keys = %d after the migration, want 1", got)
	}
}

// ── ad-hoc SQL ────────────────────────────────────────────────────

// cascadeSchema is a parent with a child that cascades on delete.
const cascadeSchema = "CREATE TABLE parent (id INTEGER PRIMARY KEY);\n" +
	"CREATE TABLE child (parent_id INTEGER NOT NULL REFERENCES parent (id) ON DELETE CASCADE);\n" +
	"INSERT INTO parent VALUES (1);\n" +
	"INSERT INTO child VALUES (1);\n"

func TestReview_RunSQLSessionStateDoesNotLeak(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", cascadeSchema, "SELECT 1;\n")
	// One connection for migrations, so a leaked session state would
	// certainly be picked up by the next one.
	p := e.singleConnProvider()
	ctx := testCtx(t)
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("Up v1: %v", err)
	}

	if _, err := p.RunSQL(ctx, "PRAGMA foreign_keys = OFF", 0); err != nil {
		t.Fatalf("RunSQL PRAGMA: %v", err)
	}
	if _, err := p.RunQuery(ctx, "PRAGMA foreign_keys = OFF", nil); err != nil {
		t.Fatalf("RunQuery PRAGMA: %v", err)
	}
	e.writeMigration(v2, "delete_parent", "DELETE FROM parent;\n", "SELECT 1;\n")
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("Up v2: %v", err)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM child"); n != 0 {
		t.Fatalf("child has %d rows after deleting its parent: ON DELETE CASCADE did not run (foreign keys were off)", n)
	}
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("foreign_keys = %d on the migration connection, want 1", got)
	}
}

func TestReview_RunSQLOpenTransactionDoesNotLeak(t *testing.T) {
	for _, via := range []string{"RunSQL", "RunQuery"} {
		t.Run(via, func(t *testing.T) {
			e := newTestEnv(t)
			e.writeMigration(v1, "schema", "CREATE TABLE a (id INTEGER);\n", "SELECT 1;\n")
			p := e.singleConnProvider()
			ctx := testCtx(t)
			if _, err := p.Up(ctx); err != nil {
				t.Fatalf("Up v1: %v", err)
			}

			var err error
			if via == "RunSQL" {
				_, err = p.RunSQL(ctx, "BEGIN IMMEDIATE", 0)
			} else {
				_, err = p.RunQuery(ctx, "BEGIN IMMEDIATE", nil)
			}
			if err != nil {
				t.Fatalf("%s BEGIN IMMEDIATE: %v", via, err)
			}

			// The transaction it opened is gone: neither its write lock
			// nor its connection blocks the next migration.
			e.writeMigration(v2, "more", "CREATE TABLE b (id INTEGER);\n", "SELECT 1;\n")
			upCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			applied, err := p.Up(upCtx)
			if err != nil || len(applied) != 1 {
				t.Fatalf("Up after %s BEGIN IMMEDIATE: %+v, %v", via, applied, err)
			}
		})
	}
}

func TestReview_RunSQLOnMissingDatabase(t *testing.T) {
	e := newTestEnv(t)
	p := e.provider()
	ctx := testCtx(t)
	want := "database " + e.path + " does not exist yet; run `peng up` first"
	if _, err := p.RunSQL(ctx, "SELECT 1", 0); !errors.Is(err, ErrDatabaseNotFound) || err.Error() != want {
		t.Errorf("RunSQL: err = %v, want %q", err, want)
	}
	if _, err := p.RunQuery(ctx, "SELECT 1", nil); !errors.Is(err, ErrDatabaseNotFound) || err.Error() != want {
		t.Errorf("RunQuery: err = %v, want %q", err, want)
	}
	if _, err := os.Stat(e.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ad-hoc SQL created the database file (err %v)", err)
	}
}

// ── pools ─────────────────────────────────────────────────────────

func TestReview_ReadsNeverCreateTheDatabase(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", "CREATE TABLE a (id INTEGER);\n", "SELECT 1;\n")
	p := e.provider()
	ctx := testCtx(t)
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if _, err := p.Status(ctx); err != nil {
		t.Fatalf("Status: %v", err)
	}

	// The database disappears while the Provider is open. Reads open new
	// connections (no idle ones are kept), which must not recreate it.
	rdb, err := p.readDB(ctx)
	if err != nil || rdb == nil {
		t.Fatalf("readDB: %v, %v", rdb, err)
	}
	rdb.SetMaxIdleConns(0)
	// Close the write pool's idle connections too: Windows refuses to
	// delete a file that any connection still has open.
	wdb, err := p.openDB(ctx, true)
	if err != nil || wdb == nil {
		t.Fatalf("write pool: %v, %v", wdb, err)
	}
	wdb.SetMaxIdleConns(0)
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := os.Remove(e.path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	_, _ = p.Status(ctx)
	_, _ = p.SeedStatus(ctx)
	_, _ = p.SchemaModel(ctx)
	if _, err := os.Stat(e.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a read recreated the database file (err %v)", err)
	}
}

// ── bookkeeping ───────────────────────────────────────────────────

func TestReview_TempTableCannotShadowBookkeeping(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "shadow",
		"CREATE TEMP TABLE peng_migrations (version TEXT PRIMARY KEY NOT NULL, name TEXT NOT NULL, "+
			"applied_at TEXT NOT NULL DEFAULT '', duration_ms INTEGER NOT NULL, checksum TEXT NOT NULL DEFAULT '');\n"+
			"CREATE TEMP TABLE peng_seeds (version TEXT PRIMARY KEY NOT NULL, name TEXT NOT NULL, "+
			"applied_at TEXT NOT NULL DEFAULT '', duration_ms INTEGER NOT NULL);\n"+
			"CREATE TABLE a (id INTEGER);\n",
		"SELECT 1;\n")
	e.writeMigration(v2, "after", "CREATE TABLE b (id INTEGER);\n", "SELECT 1;\n")
	p := e.singleConnProvider()
	ctx := testCtx(t)
	if applied, err := p.Up(ctx); err != nil || len(applied) != 2 {
		t.Fatalf("Up: %+v, %v", applied, err)
	}
	// A separate connection sees only main: both versions are there.
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM main.peng_migrations WHERE version IN ('"+v1+"', '"+v2+"')"); n != 2 {
		t.Fatalf("main.peng_migrations has %d of the 2 applied versions: the TEMP table shadowed it", n)
	}
	// And the migration connection, which still has the TEMP tables,
	// reads main too: nothing is pending.
	st, err := p.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range st {
		if !s.Applied {
			t.Fatalf("Status reports %s pending", s.Migration.Version)
		}
	}
	if applied, err := p.Up(ctx); err != nil || len(applied) != 0 {
		t.Fatalf("second Up: %+v, %v; want nothing to apply", applied, err)
	}
}

// ── lock ──────────────────────────────────────────────────────────

func TestReview_LockFollowsSymlinks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "app.db")
	if err := os.WriteFile(real, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias.db")
	if err := os.Symlink(real, alias); err != nil {
		// No symlinks here (Windows without the privilege): the plain
		// path must still exclude itself.
		t.Logf("os.Symlink: %v; checking the non-symlink path only", err)
		assertLockExcludes(t, real, real)
		return
	}
	assertLockExcludes(t, real, alias)
	assertLockExcludes(t, alias, real)

	// A relative symlink to a database that does not exist yet: the
	// lock taken while creating it is the one opens of the real path
	// take afterwards.
	future := filepath.Join(dir, "future.db")
	futureAlias := filepath.Join(dir, "future-alias.db")
	if err := os.Symlink("future.db", futureAlias); err != nil {
		t.Fatal(err)
	}
	assertLockExcludes(t, futureAlias, future)

	// A symlinked directory.
	linkDir := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(dir, linkDir); err != nil {
		t.Fatal(err)
	}
	assertLockExcludes(t, filepath.Join(linkDir, "app.db"), real)
}

// assertLockExcludes holds the lock through holderPath and checks that
// taking it through otherPath blocks.
func assertLockExcludes(t *testing.T, holderPath, otherPath string) {
	t.Helper()
	held, err := AcquireLock(testCtx(t), holderPath)
	if err != nil {
		t.Fatalf("AcquireLock(%s): %v", holderPath, err)
	}
	defer func() { _ = held.Release() }()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	other, err := AcquireLock(ctx, otherPath)
	if err == nil {
		otherSidecar := other.Path()
		_ = other.Release()
		t.Fatalf("took the lock through %s while it was held through %s (sidecars %s and %s)",
			otherPath, holderPath, held.Path(), otherSidecar)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("AcquireLock(%s): err = %v, want it blocked until the deadline", otherPath, err)
	}
}
