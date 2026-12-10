package sqlite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolateTempDir points the OS temp directory at a fresh directory of
// the test's own, so a test can check where WithScratch puts its file
// and that nothing is left behind.
func isolateTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, v := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(v, dir)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// fileChecksum returns the SHA-256 of a file's bytes.
func fileChecksum(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// assertDatabaseFilesGone fails if path or any file starting with path
// (the -wal, -shm, -journal and lock siblings) still exists.
func assertDatabaseFilesGone(t *testing.T, path string) {
	t.Helper()
	left, err := filepath.Glob(path + "*")
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Fatalf("scratch files left behind: %v", left)
	}
}

func assertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("%s not empty: %v", dir, names)
	}
}

func scratchPathOf(t *testing.T, dsn string) string {
	t.Helper()
	p, err := Path(dsn)
	if err != nil {
		t.Fatalf("scratch DSN %q: %v", dsn, err)
	}
	return p
}

func TestWithScratch_CopiesLiveAndRemovesFile(t *testing.T) {
	ctx := testCtx(t)
	tmp := isolateTempDir(t)
	e := newTestEnv(t)
	e.writeMigration("20260101000001", "widgets",
		"CREATE TABLE widgets (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\nINSERT INTO widgets (name) VALUES ('w1');\n",
		"DROP TABLE widgets;\n")
	p := e.provider()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	// WAL mode: the newest data may live only in the -wal file, which
	// a byte copy of the main file would miss.
	live := e.helperDB()
	e.exec(live, "PRAGMA journal_mode=WAL")
	e.exec(live, "INSERT INTO widgets (name) VALUES ('w2')")
	before := fileChecksum(t, e.path)

	var scratchPath string
	called := false
	err := p.WithScratch(ctx, e.dsn, func(scratchDSN string) error {
		called = true
		if want, err := NormalizeDSN(scratchDSN, ""); err != nil || want != scratchDSN {
			t.Errorf("scratch DSN %q is not normalized (normalizes to %q, %v)", scratchDSN, want, err)
		}
		scratchPath = scratchPathOf(t, scratchDSN)
		if filepath.Dir(scratchPath) != tmp {
			t.Errorf("scratch %s is not in the OS temp dir %s", scratchPath, tmp)
		}
		if filepath.Dir(scratchPath) == filepath.Dir(e.path) {
			t.Errorf("scratch %s was created next to the live database", scratchPath)
		}

		db, err := Open(ctx, scratchDSN, false)
		if err != nil {
			t.Fatalf("open scratch: %v", err)
		}
		defer db.Close()
		if n := e.queryInt(db, "SELECT count(*) FROM widgets"); n != 2 {
			t.Errorf("scratch has %d widgets, want 2 (schema and data copied, WAL included)", n)
		}
		if n := e.queryInt(db, "SELECT count(*) FROM peng_migrations"); n != 1 {
			t.Errorf("scratch has %d bookkeeping rows, want 1", n)
		}
		// Writing to the scratch leaves live alone.
		e.exec(db, "INSERT INTO widgets (name) VALUES ('scratch-only')")
		e.exec(db, "CREATE TABLE scratch_only (x INTEGER)")
		return nil
	})
	if err != nil {
		t.Fatalf("WithScratch: %v", err)
	}
	if !called {
		t.Fatal("fn was not called")
	}
	assertDatabaseFilesGone(t, scratchPath)
	assertDirEmpty(t, tmp)

	if got := e.queryInt(live, "SELECT count(*) FROM widgets"); got != 2 {
		t.Errorf("live has %d widgets after WithScratch, want 2", got)
	}
	if got := e.queryInt(live, "SELECT count(*) FROM sqlite_schema WHERE name = 'scratch_only'"); got != 0 {
		t.Error("a table created in the scratch appeared in live")
	}
	if after := fileChecksum(t, e.path); after != before {
		t.Error("WithScratch changed the live database file")
	}
}

func TestWithScratch_MissingLiveGivesEmptyScratch(t *testing.T) {
	ctx := testCtx(t)
	tmp := isolateTempDir(t)
	e := newTestEnv(t)
	p := e.provider()

	var scratchPath string
	err := p.WithScratch(ctx, e.dsn, func(scratchDSN string) error {
		scratchPath = scratchPathOf(t, scratchDSN)
		db, err := Open(ctx, scratchDSN, false)
		if err != nil {
			t.Fatalf("open scratch: %v", err)
		}
		defer db.Close()
		if n := e.queryInt(db, "SELECT count(*) FROM sqlite_schema"); n != 0 {
			t.Errorf("scratch has %d schema objects, want an empty database", n)
		}
		// It is a usable database.
		e.exec(db, "CREATE TABLE t (x INTEGER)")
		return nil
	})
	if err != nil {
		t.Fatalf("WithScratch: %v", err)
	}
	assertDatabaseFilesGone(t, scratchPath)
	assertDirEmpty(t, tmp)
	if _, err := os.Stat(e.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("WithScratch created the live database (stat err %v)", err)
	}
	left, _ := filepath.Glob(e.path + "*")
	if len(left) > 0 {
		t.Fatalf("WithScratch created files next to the live database: %v", left)
	}
}

func TestWithScratch_RemovesFileOnError(t *testing.T) {
	ctx := testCtx(t)
	tmp := isolateTempDir(t)
	e := newTestEnv(t)
	e.writeMigration("20260101000001", "widgets", "CREATE TABLE widgets (id INTEGER PRIMARY KEY);\n", "DROP TABLE widgets;\n")
	p := e.provider()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	sentinel := errors.New("callback failed")
	var scratchPath string
	err := p.WithScratch(ctx, e.dsn, func(scratchDSN string) error {
		scratchPath = scratchPathOf(t, scratchDSN)
		// Leave a journal and a lock sidecar behind, as a failed
		// migration run on the scratch would.
		sp, err := NewProvider(e.cfg(), scratchDSN)
		if err != nil {
			t.Fatal(err)
		}
		defer sp.Close()
		if _, err := sp.Up(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(LockPath(scratchPath)); err != nil {
			t.Errorf("expected a lock sidecar next to the scratch: %v", err)
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("WithScratch error = %v, want the callback's error", err)
	}
	if scratchPath == "" {
		t.Fatal("fn was not called")
	}
	assertDatabaseFilesGone(t, scratchPath)
	assertDirEmpty(t, tmp)
}

func TestWithScratch_RemovesFileOnPanic(t *testing.T) {
	ctx := testCtx(t)
	tmp := isolateTempDir(t)
	e := newTestEnv(t)
	p := e.provider()

	var scratchPath string
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v, want the callback's panic", r)
			}
		}()
		_ = p.WithScratch(ctx, e.dsn, func(scratchDSN string) error {
			scratchPath = scratchPathOf(t, scratchDSN)
			panic("boom")
		})
	}()
	if scratchPath == "" {
		t.Fatal("fn was not called")
	}
	assertDatabaseFilesGone(t, scratchPath)
	assertDirEmpty(t, tmp)
}

func TestWithScratch_RejectsBadLiveDSN(t *testing.T) {
	tmp := isolateTempDir(t)
	e := newTestEnv(t)
	p := e.provider()
	err := p.WithScratch(context.Background(), ":memory:", func(string) error {
		t.Fatal("fn called for an invalid live DSN")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "in-memory") {
		t.Fatalf("WithScratch(:memory:) error = %v", err)
	}
	assertDirEmpty(t, tmp)
}
