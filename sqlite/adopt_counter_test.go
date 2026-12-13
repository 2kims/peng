package sqlite

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
)

// adoptEnv is a test database built by "another runner": tables t1..tn
// and PRAGMA user_version = n, with migrations 0001_m1..000k_mk on disk.
func adoptEnv(t *testing.T, built, files int) *testEnv {
	t.Helper()
	e := newTestEnv(t)
	for i := 1; i <= files; i++ {
		v := padded(i)
		e.writeMigration(v, "m"+itoa(i), "CREATE TABLE t"+itoa(i)+" (x);\n", "DROP TABLE t"+itoa(i)+";\n")
	}
	if built > 0 {
		db := e.helperDB()
		for i := 1; i <= built; i++ {
			e.exec(db, "CREATE TABLE t"+itoa(i)+" (x)")
		}
		e.exec(db, "PRAGMA user_version = "+itoa(built))
	}
	return e
}

func itoa(i int) string {
	return strings.TrimLeft(padded(i), "0")
}

func padded(i int) string {
	s := ""
	for n := i; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	for len(s) < 4 {
		s = "0" + s
	}
	return s
}

func versions(ms []string) string { return strings.Join(ms, ",") }

func TestAdopt_FromUserVersionThenUpAppliesTheRest(t *testing.T) {
	e := adoptEnv(t, 2, 3)
	p := e.provider()
	ctx := testCtx(t)
	got, err := p.Adopt(ctx, AdoptOptions{FromUserVersion: true})
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	var ids []string
	for _, m := range got {
		ids = append(ids, m.Version+"_"+m.Name)
	}
	if versions(ids) != "0001_m1,0002_m2" {
		t.Fatalf("adopted %v, want 0001_m1,0002_m2", ids)
	}
	st, err := p.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range st {
		if s.Applied != (i < 2) {
			t.Fatalf("status %d applied = %v", i, s.Applied)
		}
		if s.Applied && (s.AppliedChecksum != s.CurrentChecksum || s.DurationMs != 0) {
			t.Fatalf("status %d: checksum %q vs %q, duration %d", i, s.AppliedChecksum, s.CurrentChecksum, s.DurationMs)
		}
	}
	applied, err := p.Up(ctx)
	if err != nil {
		t.Fatalf("Up after Adopt: %v", err)
	}
	if len(applied) != 1 || applied[0].Version != "0003" {
		t.Fatalf("Up applied %+v, want only 0003", applied)
	}
	d, err := p.Drift(ctx)
	if err != nil || len(d.Issues) != 0 {
		t.Fatalf("Drift = %+v, %v", d, err)
	}
}

func TestAdopt_ThroughIgnoresUserVersion(t *testing.T) {
	e := adoptEnv(t, 2, 3)
	got, err := e.provider().Adopt(testCtx(t), AdoptOptions{Through: "0001"})
	if err != nil || len(got) != 1 || got[0].Version != "0001" {
		t.Fatalf("Adopt(Through 0001) = %+v, %v", got, err)
	}
}

func adoptIDs(ms []peng.Migration) string {
	var ids []string
	for _, m := range ms {
		ids = append(ids, m.Version+"_"+m.Name)
	}
	return versions(ids)
}

// Through takes any version naming: a timestamp project adopts through
// the middle migration, and up applies the rest.
func TestAdopt_ThroughTimestampVersions(t *testing.T) {
	e := newTestEnv(t)
	for i, v := range []string{"20260101120000", "20260102120000", "20260103120000"} {
		e.writeMigration(v, "m"+itoa(i+1), "CREATE TABLE t"+itoa(i+1)+" (x);\n", "DROP TABLE t"+itoa(i+1)+";\n")
	}
	db := e.helperDB()
	e.exec(db, "CREATE TABLE t1 (x)")
	e.exec(db, "CREATE TABLE t2 (x)")
	p := e.provider()
	ctx := testCtx(t)
	got, err := p.Adopt(ctx, AdoptOptions{Through: "20260102120000"})
	if err != nil || adoptIDs(got) != "20260101120000_m1,20260102120000_m2" {
		t.Fatalf("Adopt = %s, %v", adoptIDs(got), err)
	}
	applied, err := p.Up(ctx)
	if err != nil || adoptIDs(applied) != "20260103120000_m3" {
		t.Fatalf("Up = %s, %v", adoptIDs(applied), err)
	}
	if d, err := p.Drift(ctx); err != nil || len(d.Issues) != 0 {
		t.Fatalf("Drift = %+v, %v", d, err)
	}
}

// Through selects in byte order, the order up uses, with no counter
// checks: unpadded counters through 2 take 1, 10, 11, 12 and 2.
func TestAdopt_ThroughSelectsInByteOrder(t *testing.T) {
	e := newTestEnv(t)
	for i := 1; i <= 12; i++ {
		e.writeMigration(itoa(i), "m"+itoa(i), "SELECT 1;", "SELECT 1;")
	}
	e.exec(e.helperDB(), "CREATE TABLE other (x)")
	got, err := e.provider().Adopt(testCtx(t), AdoptOptions{Through: "2"})
	if err != nil || adoptIDs(got) != "1_m1,10_m10,11_m11,12_m12,2_m2" {
		t.Fatalf("Adopt = %s, %v", adoptIDs(got), err)
	}
}

// Version 0 is a version like any other: it must exist, and then it is
// adopted.
func TestAdopt_ThroughZeroIsAVersion(t *testing.T) {
	e := adoptEnv(t, 2, 3)
	e.writeMigration("0", "init", "SELECT 1;", "SELECT 1;")
	got, err := e.provider().Adopt(testCtx(t), AdoptOptions{Through: "0"})
	if err != nil || adoptIDs(got) != "0_init" {
		t.Fatalf("Adopt = %s, %v", adoptIDs(got), err)
	}
}

func TestAdopt_NoOps(t *testing.T) {
	ctx := testCtx(t)
	t.Run("missing file is not created", func(t *testing.T) {
		e := adoptEnv(t, 0, 2)
		got, err := e.provider().Adopt(ctx, AdoptOptions{Through: "0002"})
		if err != nil || len(got) != 0 {
			t.Fatalf("Adopt = %+v, %v", got, err)
		}
		for _, p := range []string{e.path, LockPath(e.path)} {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s exists after a no-op adopt (%v)", p, err)
			}
		}
	})
	t.Run("closed provider on a missing file", func(t *testing.T) {
		e := adoptEnv(t, 0, 2)
		p := e.provider()
		p.Close()
		if _, err := p.Adopt(ctx, AdoptOptions{Through: "0002"}); !errors.Is(err, errClosed) {
			t.Fatalf("Adopt after Close = %v, want errClosed", err)
		}
	})
	t.Run("empty file", func(t *testing.T) {
		e := adoptEnv(t, 0, 2)
		if err := os.WriteFile(e.path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := e.provider().Adopt(ctx, AdoptOptions{Through: "0002"})
		if err != nil || len(got) != 0 {
			t.Fatalf("Adopt = %+v, %v", got, err)
		}
		if fi, err := os.Stat(e.path); err != nil || fi.Size() != 0 {
			t.Fatalf("empty file changed: %v %v", fi, err)
		}
	})
	t.Run("user_version 0 writes nothing", func(t *testing.T) {
		e := adoptEnv(t, 0, 2)
		e.exec(e.helperDB(), "CREATE TABLE other (x)")
		got, err := e.provider().Adopt(ctx, AdoptOptions{FromUserVersion: true})
		if err != nil || len(got) != 0 {
			t.Fatalf("Adopt = %+v, %v", got, err)
		}
		if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM sqlite_schema WHERE name = 'peng_migrations'"); n != 0 {
			t.Fatal("a no-op adopt created the bookkeeping tables")
		}
	})
	t.Run("rerun", func(t *testing.T) {
		e := adoptEnv(t, 2, 3)
		p := e.provider()
		if got, err := p.Adopt(ctx, AdoptOptions{FromUserVersion: true}); err != nil || len(got) != 2 {
			t.Fatalf("first Adopt = %+v, %v", got, err)
		}
		if got, err := p.Adopt(ctx, AdoptOptions{Through: "0003"}); err != nil || len(got) != 0 {
			t.Fatalf("second Adopt = %+v, %v", got, err)
		}
	})
}

func TestAdopt_Refusals(t *testing.T) {
	ctx := testCtx(t)
	uv := func(n string) func(*testEnv) {
		return func(e *testEnv) { e.exec(e.helperDB(), "PRAGMA user_version = "+n) }
	}
	removeAll := func(e *testEnv) {
		for i := 1; i <= 3; i++ {
			for _, s := range []string{".up.sql", ".down.sql"} {
				_ = os.Remove(e.migDir + "/" + padded(i) + "_m" + itoa(i) + s)
			}
		}
	}
	fromUV := AdoptOptions{FromUserVersion: true}
	cases := []struct {
		name  string
		setup func(e *testEnv)
		opts  AdoptOptions
		want  string
	}{
		{"beyond", uv("4"), fromUV,
			"peng/sqlite: adopt: version 4 is beyond the highest migration, 0003_m3"},
		{"none", func(e *testEnv) { removeAll(e); uv("1")(e) }, fromUV,
			"peng/sqlite: adopt: version 1 is beyond the highest migration: there are no migrations"},
		{"int32", func(e *testEnv) { e.writeMigration("20260101120000", "ts", "SELECT 1;", "SELECT 1;"); uv("9")(e) },
			fromUV,
			"peng/sqlite: adopt: migration 20260101120000_ts has version 20260101120000, which does not fit in a 32-bit signed integer; adopt needs counter versions 1, 2, 3, …"},
		{"gap", func(e *testEnv) {
			for _, s := range []string{".up.sql", ".down.sql"} {
				_ = os.Remove(e.migDir + "/0002_m2" + s)
			}
			uv("3")(e)
		}, fromUV,
			"peng/sqlite: adopt: no migration has version 2; adopt needs migrations 1 to 3 without gaps"},
		{"zero", func(e *testEnv) { e.writeMigration("0", "init", "SELECT 1;", "SELECT 1;") },
			fromUV,
			"peng/sqlite: adopt: migration 0_init has version 0; adopt needs counter versions starting at 1"},
		{"same counter", func(e *testEnv) { e.writeMigration("2", "again", "SELECT 1;", "SELECT 1;") },
			fromUV,
			"peng/sqlite: adopt: migrations 0003_m3 and 2_again are out of numeric order: up applies them in byte order (0003 sorts before 2), so counter versions must be zero-padded to one width"},
		{"duplicate counter", func(e *testEnv) {
			removeAll(e)
			e.writeMigration("1", "a", "SELECT 1;", "SELECT 1;")
			e.writeMigration("01", "b", "SELECT 1;", "SELECT 1;")
			uv("1")(e)
		}, fromUV,
			"peng/sqlite: adopt: migrations 01_b and 1_a are both version 1; adopt needs one migration per counter value"},
		{"byte order", func(e *testEnv) {
			for i := 4; i <= 10; i++ {
				e.writeMigration(itoa(i), "m"+itoa(i), "SELECT 1;", "SELECT 1;")
			}
			uv("3")(e)
		}, fromUV,
			"peng/sqlite: adopt: migrations 10_m10 and 4_m4 are out of numeric order: up applies them in byte order (10 sorts before 4), so counter versions must be zero-padded to one width"},
		{"negative user_version", uv("-3"), fromUV,
			"peng/sqlite: adopt: PRAGMA user_version is -3; adopt needs a version of 0 or more"},
		{"both", func(*testEnv) {}, AdoptOptions{FromUserVersion: true, Through: "0001"},
			"peng/sqlite: adopt: give FromUserVersion or Through, not both"},
		{"neither", func(*testEnv) {}, AdoptOptions{},
			"peng/sqlite: adopt: give FromUserVersion or Through"},
		{"through not a version", func(*testEnv) {}, AdoptOptions{Through: "-1"},
			`peng/sqlite: adopt: through "-1" is not a migration version (one or more ASCII digits)`},
		{"through unknown", func(*testEnv) {}, AdoptOptions{Through: "0004"},
			"peng/sqlite: adopt: no migration has version 0004"},
		{"through unpadded", func(*testEnv) {}, AdoptOptions{Through: "2"},
			"peng/sqlite: adopt: no migration has version 2"},
		{"through 0 without migration 0", func(*testEnv) {}, AdoptOptions{Through: "0"},
			"peng/sqlite: adopt: no migration has version 0"},
		{"through none", removeAll, AdoptOptions{Through: "0001"},
			"peng/sqlite: adopt: no migration has version 0001"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := adoptEnv(t, 2, 3)
			c.setup(e)
			got, err := e.provider().Adopt(ctx, c.opts)
			var ae *AdoptError
			if !errors.As(err, &ae) || err.Error() != c.want {
				t.Fatalf("Adopt = %+v, %v (%T)\nwant %s", got, err, err, c.want)
			}
			if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM sqlite_schema WHERE name = 'peng_migrations'"); n != 0 {
				t.Fatal("a refused adopt left bookkeeping tables")
			}
		})
	}
}

// An adopt that never commits (a crash, a cancellation) leaves the
// database as it was, so the retry adopts everything.
func TestAdopt_CancelledThenRetried(t *testing.T) {
	e := adoptEnv(t, 2, 3)
	p := e.provider()
	l, err := AcquireLock(testCtx(t), e.path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(testCtx(t), 100*time.Millisecond)
	defer cancel()
	if _, err := p.Adopt(ctx, AdoptOptions{FromUserVersion: true}); err == nil {
		t.Fatal("Adopt succeeded while the lock was held")
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	got, err := p.Adopt(testCtx(t), AdoptOptions{FromUserVersion: true})
	if err != nil || len(got) != 2 {
		t.Fatalf("retry = %+v, %v", got, err)
	}
}

// A large target (a 10-digit counter such as golang-migrate's unix format
// gives can reach 1.7e9) must fail on the gap at once: the selection is
// sized by the migrations, not by the target, so it does not allocate
// for N entries before reporting that version 1 is missing.
func TestAdoptSelect_LargeTargetFailsWithoutAllocating(t *testing.T) {
	all := []peng.Migration{{Version: "5000000", Name: "x"}}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	before := m.TotalAlloc
	_, err := counterVersion(all, 5000000)
	runtime.ReadMemStats(&m)
	if got := m.TotalAlloc - before; got > 1<<20 {
		t.Fatalf("counterVersion allocated %d bytes for one migration", got)
	}
	if err == nil || !strings.Contains(err.Error(), "no migration has version 1;") {
		t.Fatalf("err = %v", err)
	}
}
