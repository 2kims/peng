package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeDSN_Forms(t *testing.T) {
	base := t.TempDir()
	base, _ = filepath.EvalSymlinks(base)
	abs := filepath.Join(base, "abs.db")
	cases := []struct{ in, wantPath string }{
		{"sqlite:dev.db", filepath.Join(base, "dev.db")},
		{"sqlite://dev.db", filepath.Join(base, "dev.db")},
		{"sqlite3:dev.db", filepath.Join(base, "dev.db")},
		{"file:dev.db", filepath.Join(base, "dev.db")},
		{"dev.db", filepath.Join(base, "dev.db")},
		{"./data/dev.db", filepath.Join(base, "data", "dev.db")},
		{"sqlite://" + filepath.ToSlash(abs), abs},
		{"file:" + filepath.ToSlash(abs), abs},
		{"file://" + filepath.ToSlash(abs), abs},
		{abs, abs},
	}
	for _, c := range cases {
		got, err := NormalizeDSN(c.in, base)
		if err != nil {
			t.Errorf("NormalizeDSN(%q): %v", c.in, err)
			continue
		}
		p, err := Path(got)
		if err != nil {
			t.Errorf("Path(%q): %v", got, err)
			continue
		}
		if p != c.wantPath {
			t.Errorf("NormalizeDSN(%q) path = %q, want %q", c.in, p, c.wantPath)
		}
		for _, want := range []string{"_pragma=foreign_keys%281%29", "_pragma=busy_timeout%285000%29", "_txlock=immediate"} {
			if !strings.Contains(got, want) {
				t.Errorf("NormalizeDSN(%q) = %q, missing %s", c.in, got, want)
			}
		}
	}
}

func TestNormalizeDSN_KeepsUserParams(t *testing.T) {
	got, err := NormalizeDSN("sqlite:dev.db?_pragma=foreign_keys(0)&_txlock=deferred&_time_format=sqlite&mode=ro", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(got, "foreign_keys") != 1 || !strings.Contains(got, "foreign_keys%280%29") {
		t.Errorf("user foreign_keys pragma should win: %s", got)
	}
	if !strings.Contains(got, "_txlock=deferred") || strings.Contains(got, "_txlock=immediate") {
		t.Errorf("user _txlock should win: %s", got)
	}
	if !strings.Contains(got, "_time_format=sqlite") {
		t.Errorf("unrelated params must be kept: %s", got)
	}
	if strings.Contains(got, "mode=") {
		t.Errorf("mode must be dropped (Open sets it): %s", got)
	}
}

func TestNormalizeDSN_Rejects(t *testing.T) {
	for _, in := range []string{"", "  ", "sqlite:", "sqlite::memory:", ":memory:", "file::memory:?cache=shared", "file:x.db?mode=memory", "file:x.db?vfs=memdb"} {
		if got, err := NormalizeDSN(in, t.TempDir()); err == nil {
			t.Errorf("NormalizeDSN(%q) = %q, want error", in, got)
		}
	}
}

func TestNormalizeDSN_EscapesPath(t *testing.T) {
	base := t.TempDir()
	base, _ = filepath.EvalSymlinks(base)
	want := filepath.Join(base, "we ird#na%me.db")
	got, err := NormalizeDSN(want, "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := Path(got)
	if err != nil {
		t.Fatal(err)
	}
	if p != want {
		t.Fatalf("round trip: got %q want %q (dsn %s)", p, want, got)
	}
	db, err := Open(context.Background(), got, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE t (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("database not created at the escaped path: %v", err)
	}
}

func TestOpen_CreateAndMissing(t *testing.T) {
	dir := t.TempDir()
	dsn, err := NormalizeDSN("sub/dev.db", dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), dsn, false); !errors.Is(err, ErrDatabaseNotFound) {
		t.Fatalf("opening a missing file without create: err = %v, want ErrDatabaseNotFound", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "dev.db")); !os.IsNotExist(err) {
		t.Fatal("a failed open must not create the file")
	}
	db, err := Open(context.Background(), dsn, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Pragmas from the DSN apply to every pooled connection.
	db.SetMaxOpenConns(3)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var fk, busy int
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil {
			t.Fatal(err)
		}
		if fk != 1 || busy != 5000 {
			t.Errorf("conn %d: foreign_keys=%d busy_timeout=%d, want 1 and 5000", i, fk, busy)
		}
	}

	db2, err := Open(context.Background(), dsn, false)
	if err != nil {
		t.Fatalf("reopening an existing file without create: %v", err)
	}
	_ = db2.Close()
}

func TestNormalizeDSN_Idempotent(t *testing.T) {
	base := t.TempDir()
	for _, in := range []string{
		"dev.db",
		"sqlite:we ird#na%me.db",
		"file:sub/dir/app.db?_time_format=sqlite",
		"app#dev.db?_pragma=foreign_keys(0)",
	} {
		once, err := NormalizeDSN(in, base)
		if err != nil {
			t.Fatalf("NormalizeDSN(%q): %v", in, err)
		}
		twice, err := NormalizeDSN(once, "/somewhere/else")
		if err != nil {
			t.Fatalf("NormalizeDSN(normalized %q): %v", once, err)
		}
		if once != twice {
			t.Errorf("not idempotent for %q:\n once  %s\n twice %s", in, once, twice)
		}
	}
}

func TestNormalizeDSN_FileURIIsPercentDecoded(t *testing.T) {
	base := t.TempDir()
	base, _ = filepath.EvalSymlinks(base)
	got, err := NormalizeDSN("file:my%20app.db", base)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Path(got)
	if want := filepath.Join(base, "my app.db"); p != want {
		t.Errorf("path = %q, want %q", p, want)
	}
}
