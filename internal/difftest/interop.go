//go:build pengoracle

package difftest

import (
	"fmt"
	"strings"
)

// Interop cases (plan 5.3): both engines on the same database file.
// Each engine step names the engine ("a" or "b") that runs it on the
// mixed side; the other side runs every step with engine A. In the
// Go-versus-Rust run A is Go and B is Rust; each case also exists with
// the engines swapped (suffix -swapped), so both directions are
// covered.

type caseBuilder struct{ c *Case }

func newCase(id string) *caseBuilder { return &caseBuilder{c: &Case{ID: id}} }

func (b *caseBuilder) write(path, body string) *caseBuilder {
	b.c.Steps = append(b.c.Steps, Step{Op: "write", Path: path, BodyB64: b64(body)})
	return b
}

func (b *caseBuilder) mig(ver, name, up, down string) *caseBuilder {
	dir := b.c.EffectiveDir()
	return b.write(dir+"/"+ver+"_"+name+".up.sql", up).write(dir+"/"+ver+"_"+name+".down.sql", down)
}

func (b *caseBuilder) run(engine string, ops ...string) *caseBuilder {
	for _, op := range ops {
		b.c.Steps = append(b.c.Steps, Step{Op: op, Engine: engine})
	}
	return b
}

func (b *caseBuilder) step(s Step) *caseBuilder {
	b.c.Steps = append(b.c.Steps, s)
	return b
}

func (b *caseBuilder) sql(q string) *caseBuilder {
	return b.step(Step{Op: "exec_sql", SQLB64: b64(q)})
}

// slowUp is a migration body that runs for many seconds and spills
// uncommitted pages into the database file early.
const slowUp = "CREATE TABLE big (n INTEGER, pad BLOB);\n" +
	"WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < 200000000)\n" +
	"INSERT INTO big SELECT n, zeroblob(200) FROM c;\n"

// InteropCases returns the interop sequences, each in both engine
// orders.
func InteropCases() []*Case {
	var base []*Case

	// Go applies 1..2, Rust reads it and applies 3..4, Go reads it.
	base = append(base, newCase("interop/a-then-b").
		mig("1", "users", "CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT UNIQUE);\nINSERT INTO users (email) VALUES ('a@x'), ('b@x');\n", "DROP TABLE users;\n").
		mig("2", "orders", "CREATE TABLE orders (id INTEGER PRIMARY KEY, uid INTEGER REFERENCES users (id), total REAL);\nINSERT INTO orders (uid, total) VALUES (1, 9.5), (2, 1e3);\n", "DROP TABLE orders;\n").
		run("a", "up").run("b", "status", "drift").
		mig("3", "idx", "CREATE INDEX orders_uid ON orders (uid);\n", "DROP INDEX orders_uid;\n").
		mig("4", "view", "CREATE VIEW totals AS SELECT uid, sum(total) AS t FROM orders GROUP BY uid;\n", "DROP VIEW totals;\n").
		run("b", "up").run("a", "status", "drift").run("b", "status").c)

	// Up and down alternate between the engines for 20 steps.
	alt := newCase("interop/alternating-up-down").
		mig("10", "a", "CREATE TABLE a (x INTEGER);\nINSERT INTO a VALUES (1), ('2'), (3.5);\n", "DROP TABLE a;\n").
		mig("11", "b", "CREATE TABLE b (y TEXT, z BLOB);\nINSERT INTO b VALUES ('t', x'0102');\n", "DROP TABLE b;\n").
		mig("9", "first", "CREATE TABLE first (k TEXT PRIMARY KEY) WITHOUT ROWID;\n", "DROP TABLE first;\n")
	engines := []string{"a", "b"}
	for i := 0; i < 20; i++ {
		e := engines[i%2]
		switch i % 4 {
		case 0, 3:
			alt.run(e, "up")
		default:
			alt.run(e, "down")
		}
		if i%5 == 4 {
			alt.run(engines[(i+1)%2], "status")
		}
	}
	base = append(base, alt.run("a", "status", "drift").c)

	// The first engine to touch a file creates the bookkeeping tables.
	base = append(base, newCase("interop/fresh-file-schema").
		step(Step{Op: "mkdir", Path: "m"}).
		run("b", "status", "up").run("a", "status", "down", "up").c)

	// Processes of both engines race to apply the same migrations.
	conc := newCase("interop/mixed-concurrent-up")
	for i := 1; i <= 6; i++ {
		conc.mig(fmt.Sprintf("%03d", i), "m", fmt.Sprintf("CREATE TABLE m%d (x);\n", i), fmt.Sprintf("DROP TABLE m%d;\n", i))
	}
	base = append(base, conc.step(Step{Op: "concurrent_up", N: 8, Engine: "ab"}).run("a", "status").run("b", "drift").c)

	// The Go lock holder excludes the engine, through a symlinked
	// directory too.
	lock := newCase("interop/lock-exclusion")
	lock.c.DSN = "sqlite:link/app.db"
	lock.step(Step{Op: "mkdir", Path: "real"}).
		step(Step{Op: "symlink", Path: "link", Target: "real"}).
		mig("1", "t", "CREATE TABLE t (x);\n", "DROP TABLE t;\n").
		step(Step{Op: "hold_lock", MS: 60000, ReleaseAfterNext: true}).
		step(Step{Op: "up", Engine: "b", LockTimeoutMS: 200}).
		run("b", "status").
		step(Step{Op: "hold_lock", MS: 300}).
		run("b", "up").
		step(Step{Op: "hold_lock", MS: 60000, ReleaseAfterNext: true}).
		step(Step{Op: "down", Engine: "a", LockTimeoutMS: 200}).
		run("a", "status")
	lock.c.Platform = "unix"
	base = append(base, lock.c)

	// An edited file is drift for the other engine.
	base = append(base, newCase("interop/checksum-drift").
		mig("1", "t", "CREATE TABLE t (x);\n", "DROP TABLE t;\n").
		mig("2", "u", "CREATE TABLE u (y);\n", "DROP TABLE u;\n").
		run("a", "up").
		write("m/1_t.up.sql", "CREATE TABLE t (x);\n-- edited after apply\n").
		run("b", "status", "drift").
		write("m/2_u.up.sql", "CREATE TABLE u (y);\r\n").
		run("a", "drift").
		step(Step{Op: "delete", Path: "m/2_u.up.sql"}).
		step(Step{Op: "delete", Path: "m/2_u.down.sql"}).
		run("b", "drift", "down").
		run("a", "status").c)

	// Old orphans survive FK-off rebuilds by either engine; new ones
	// are rejected by both.
	rebuild := func(n int) string {
		return fmt.Sprintf("-- peng:foreign_keys off\n"+
			"CREATE TABLE child_new (id INTEGER PRIMARY KEY, pid INTEGER REFERENCES parent (id), v%d TEXT);\n"+
			"INSERT INTO child_new (id, pid) SELECT id, pid FROM child;\n"+
			"DROP TABLE child;\n"+
			"ALTER TABLE child_new RENAME TO child;\n", n)
	}
	base = append(base, newCase("interop/fk-off-across-engines").
		mig("1", "parent", "CREATE TABLE parent (id INTEGER PRIMARY KEY);\nINSERT INTO parent VALUES (1), (2);\n", "DROP TABLE parent;\n").
		mig("2", "child", "CREATE TABLE child (id INTEGER PRIMARY KEY, pid INTEGER REFERENCES parent (id));\nINSERT INTO child (pid) VALUES (1), (2);\n", "DROP TABLE child;\n").
		run("a", "up").
		sql("PRAGMA foreign_keys = OFF;\nINSERT INTO child (pid) VALUES (42), ('42');\nPRAGMA foreign_keys = ON;\n").
		mig("3", "rebuild_a", rebuild(3), "SELECT 1;\n").
		run("a", "up").
		mig("4", "rebuild_b", rebuild(4), "SELECT 1;\n").
		run("b", "up").
		mig("5", "new_orphan", "-- peng:foreign_keys off\nINSERT INTO child (pid) VALUES (42), (77);\n", "SELECT 1;\n").
		run("b", "up").run("a", "up", "status").run("b", "status").c)

	// One engine is SIGKILLed mid-migration while it holds the lock;
	// the other is refused the lock meanwhile, then recovers the hot
	// journal and reports the right state.
	base = append(base, newCase("interop/kill-mid-migration").
		mig("1", "small", "CREATE TABLE small (x);\nINSERT INTO small VALUES (1);\n", "DROP TABLE small;\n").
		run("a", "up").
		mig("2", "slow", slowUp, "DROP TABLE big;\n").
		step(Step{Op: "up_kill", Engine: "a", While: []Step{{Op: "up", Engine: "b", LockTimeoutMS: 300}}}).
		run("b", "status", "drift").
		write("m/2_slow.up.sql", "CREATE TABLE big (n INTEGER, pad BLOB);\nINSERT INTO big VALUES (1, zeroblob(10));\n").
		run("b", "up").run("a", "status", "down").run("b", "status").c)

	var out []*Case
	for _, c := range base {
		out = append(out, c, swapped(c))
	}
	return out
}

// KillCases are the interop cases that SIGKILL an engine.
func KillCases(all []*Case) []*Case {
	var out []*Case
	for _, c := range all {
		if strings.HasPrefix(c.ID, "interop/kill-") {
			out = append(out, c)
		}
	}
	return out
}

// swapped returns c with engines a and b exchanged on the mixed side.
func swapped(c *Case) *Case {
	out := *c
	out.ID = c.ID + "-swapped"
	out.Steps = swapSteps(c.Steps)
	return &out
}

func swapSteps(steps []Step) []Step {
	out := make([]Step, len(steps))
	for i, s := range steps {
		switch s.Engine {
		case "a":
			s.Engine = "b"
		case "b":
			s.Engine = "a"
		case "ab":
			s.Engine = "ab"
		}
		s.While = swapSteps(s.While)
		out[i] = s
	}
	return out
}
