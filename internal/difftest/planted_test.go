//go:build pengoracle

package difftest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng/sqlite"
)

// plantEngine wraps an engine and perturbs one surface.
type plantEngine struct {
	inner Engine
	pre   func(inv Invocation) Invocation
	post  func(t *testing.T, inv Invocation, o Outcome) Outcome
	t     *testing.T
}

func (p *plantEngine) Name() string { return p.inner.Name() + "+planted" }

func (p *plantEngine) Run(ctx context.Context, inv Invocation) Outcome {
	if p.pre != nil {
		inv = p.pre(inv)
	}
	o := p.inner.Run(ctx, inv)
	if p.post != nil {
		o = p.post(p.t, inv, o)
	}
	return o
}

// execOnCaseDB runs SQL on the database of an engine invocation.
func execOnCaseDB(t *testing.T, inv Invocation, q string) {
	t.Helper()
	dsn, _ := inv.Flag("dsn")
	base, _ := inv.Flag("base-dir")
	normalized, err := sqlite.NormalizeDSN(dsn, base)
	if err != nil {
		t.Errorf("planted: %v", err)
		return
	}
	db, err := sqlite.Open(context.Background(), normalized, false)
	if err != nil {
		t.Errorf("planted: %v", err)
		return
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(q); err != nil {
		t.Errorf("planted: %s: %v", q, err)
	}
}

func okUp(inv Invocation, o Outcome) bool {
	obj, _ := ParseStdout(o.Stdout)
	ok, _ := obj["ok"].(bool)
	return inv.Command() == "up" && ok
}

// plantedCase touches every surface: tables with typed data, an FK
// child, an FK-off rebuild, status, drift, down and up again.
func plantedCase() *Case {
	return newCase("planted/all-surfaces").
		mig("1", "parent", "CREATE TABLE parent (id INTEGER PRIMARY KEY, v);\nINSERT INTO parent VALUES (1, 'a'), (2, 2.5), (3, x'ff');\n", "DROP TABLE parent;\n").
		mig("2", "child", "CREATE TABLE child (id INTEGER PRIMARY KEY, pid INTEGER REFERENCES parent (id));\nINSERT INTO child (pid) VALUES (1), (3);\n", "DROP TABLE child;\n").
		run("", "status", "up", "status").
		mig("3", "rebuild", "-- peng:foreign_keys off\nCREATE TABLE child2 (id INTEGER PRIMARY KEY, pid INTEGER REFERENCES parent (id), n TEXT);\nINSERT INTO child2 (id, pid) SELECT id, pid FROM child;\nDROP TABLE child;\nALTER TABLE child2 RENAME TO child;\n", "SELECT 1;\n").
		run("", "up", "drift", "down", "up", "status").c
}

var plantedSurfaces = map[string]func(t *testing.T) *plantEngine{
	SurfaceJSON: func(t *testing.T) *plantEngine {
		return &plantEngine{post: func(t *testing.T, inv Invocation, o Outcome) Outcome {
			if inv.Command() != "status" {
				return o
			}
			var obj map[string]any
			if err := json.Unmarshal(o.Stdout, &obj); err != nil {
				return o
			}
			if ms, _ := obj["migrations"].([]any); len(ms) > 0 {
				m := ms[0].(map[string]any)
				m["name"] = m["name"].(string) + "_planted"
			}
			b, _ := json.Marshal(obj)
			o.Stdout = append(b, '\n')
			return o
		}}
	},
	SurfaceBookkeeping: func(t *testing.T) *plantEngine {
		// Same instant, another layout: the status JSON is unchanged,
		// the stored column is not the DDL default's shape.
		return &plantEngine{post: func(t *testing.T, inv Invocation, o Outcome) Outcome {
			if okUp(inv, o) {
				execOnCaseDB(t, inv, "UPDATE main.peng_migrations SET applied_at = replace(applied_at, 'T', ' ')")
			}
			return o
		}}
	},
	SurfaceSchema: func(t *testing.T) *plantEngine {
		return &plantEngine{post: func(t *testing.T, inv Invocation, o Outcome) Outcome {
			if okUp(inv, o) {
				execOnCaseDB(t, inv, "CREATE INDEX IF NOT EXISTS difftest_planted ON peng_migrations (name)")
			}
			return o
		}}
	},
	SurfaceHeader: func(t *testing.T) *plantEngine {
		return &plantEngine{post: func(t *testing.T, inv Invocation, o Outcome) Outcome {
			if okUp(inv, o) {
				execOnCaseDB(t, inv, "PRAGMA user_version = 77")
			}
			return o
		}}
	},
	SurfaceData: func(t *testing.T) *plantEngine {
		return &plantEngine{post: func(t *testing.T, inv Invocation, o Outcome) Outcome {
			if okUp(inv, o) {
				execOnCaseDB(t, inv, "INSERT OR IGNORE INTO main.peng_seeds (version, name, duration_ms) VALUES ('1', 'planted', 0)")
			}
			return o
		}}
	},
	SurfaceFKState: func(t *testing.T) *plantEngine {
		// The connection the probe migrations run on has
		// recursive_triggers on: only the probe can see it.
		return &plantEngine{pre: func(inv Invocation) Invocation {
			if dir, _ := inv.Flag("dir"); dir != probeDir {
				return inv
			}
			dsn, _ := inv.Flag("dsn")
			sep := "?"
			if strings.Contains(dsn, "?") {
				sep = "&"
			}
			return inv.WithFlag("dsn", dsn+sep+"_pragma=recursive_triggers(1)")
		}}
	},
	SurfaceFiles: func(t *testing.T) *plantEngine {
		return &plantEngine{post: func(t *testing.T, inv Invocation, o Outcome) Outcome {
			if inv.Command() == "down" {
				if err := os.WriteFile(filepath.Join(inv.Dir, "planted.txt"), nil, 0o644); err != nil {
					t.Error(err)
				}
			}
			return o
		}}
	},
	SurfaceProcess: func(t *testing.T) *plantEngine {
		return &plantEngine{post: func(t *testing.T, inv Invocation, o Outcome) Outcome {
			if inv.Command() == "drift" {
				o.Stdout = append(o.Stdout, []byte("debug: planted\n")...)
			}
			return o
		}}
	},
}

// TestDiff_DetectsPlantedDivergence wraps the second engine so it
// perturbs exactly one surface and requires the harness to report a
// difference on that surface and on no other.
func TestDiff_DetectsPlantedDivergence(t *testing.T) {
	c := plantedCase()
	base := oracle(t, "go")
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		res := RunCase(context.Background(), Config{A: base, B: oracle(t, "go")}, c, t.TempDir())
		if res.Err != nil {
			t.Fatal(res.Err)
		}
		if len(res.Diffs) > 0 {
			t.Fatal(Report(res, res.Diffs, " (control: oracle against oracle)"))
		}
	})
	for _, surface := range []string{SurfaceJSON, SurfaceBookkeeping, SurfaceSchema, SurfaceHeader, SurfaceData, SurfaceFKState, SurfaceFiles, SurfaceProcess} {
		t.Run(surface, func(t *testing.T) {
			t.Parallel()
			p := plantedSurfaces[surface](t)
			p.inner, p.t = oracle(t, "go"), t
			res := RunCase(context.Background(), Config{A: base, B: p}, c, t.TempDir())
			if res.Err != nil {
				t.Fatal(res.Err)
			}
			if got := res.Surfaces(); !reflect.DeepEqual(got, []string{surface}) {
				t.Fatalf("planted a %s divergence; harness reported surfaces %v\n%s", surface, got, Report(res, res.Diffs, ""))
			}
			t.Logf("reported:\n%s", Report(res, res.Diffs, ""))
		})
	}
	// A crash and a hang are process divergences too: drift runs the test
	// binary itself in a helper mode that panics or never returns (the
	// JSON is missing as well, so only the process surface is required).
	helper := func(mode string, timeout time.Duration) func(inner Engine) Engine {
		return func(inner Engine) Engine {
			return &divertEngine{inner: inner, op: "drift", timeout: timeout,
				alt: &CmdEngine{EngineName: mode, Path: os.Args[0], Env: []string{"DIFFTEST_HELPER=" + mode}}}
		}
	}
	for name, wrap := range map[string]func(inner Engine) Engine{
		"process_crash": helper("crash", 0),
		"process_hang":  helper("hang", 2*time.Second),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := wrap(oracle(t, "go"))
			res := RunCase(context.Background(), Config{A: base, B: e}, c, t.TempDir())
			if res.Err != nil {
				t.Fatal(res.Err)
			}
			found := false
			for _, d := range res.Diffs {
				if d.Surface == SurfaceProcess && d.Op == "drift" {
					found = true
				}
			}
			if !found {
				t.Fatalf("planted %s; harness reported no process difference\n%s", name, Report(res, res.Diffs, ""))
			}
			t.Logf("reported:\n%s", Report(res, res.Diffs, ""))
		})
	}
}

// divertEngine runs one command with another engine (and an optional
// deadline) and every other command with inner.
type divertEngine struct {
	inner, alt Engine
	op         string
	timeout    time.Duration
}

func (d *divertEngine) Name() string { return d.inner.Name() + "+divert" }

func (d *divertEngine) Run(ctx context.Context, inv Invocation) Outcome {
	if inv.Command() != d.op {
		return d.inner.Run(ctx, inv)
	}
	if d.timeout > 0 {
		inv.Timeout = d.timeout
	}
	return d.alt.Run(ctx, inv)
}
