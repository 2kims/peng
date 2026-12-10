package conformance

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/2kims/peng"
)

func seedCases() []caseDef {
	return []caseDef{
		{"sql_seed_runs_once", caseSQLSeedOnce},
		{"sql_seed_force_reruns", caseSQLSeedForce},
		{"failing_sql_seed_leaves_nothing", caseFailingSQLSeed},
		{"apply_all_seeds_stops_at_first_failure", caseApplyAllStops},
		{"apply_all_seeds_skips_applied", caseApplyAllSkipsApplied},
		{"apply_seed_unknown_name_errors", caseApplySeedUnknown},
		{"go_seed_recorded_after_runner_succeeds", caseGoSeedRecordedAfter},
		{"go_seed_force_reruns", caseGoSeedForce},
		{"failing_go_seed_not_recorded", caseFailingGoSeed},
		{"go_seed_without_runner_errors", caseGoSeedNoRunner},
		{"seed_status_reflects_outcomes", caseSeedStatus},
		{seedAtomicityCase, caseSQLSeedBookkeepingAtomic},
		{"failed_forced_sql_seed_keeps_original_record", caseFailedForcedSQLSeed},
		{"failed_forced_go_seed_keeps_original_record", caseFailedForcedGoSeed},
		{"seed_applied_at_round_trips", caseSeedAppliedAtRoundTrips},
	}
}

// seedFixture creates the table seeds write to, directly (not through
// a migration) so seed cases don't depend on Up.
func seedFixture(e *env) {
	e.exec("CREATE TABLE seeded (label TEXT NOT NULL);")
}

// failSeededAtRuntime parses but fails when it executes (NOT NULL
// violation), so a seed using it fails after earlier statements ran.
const failSeededAtRuntime = "INSERT INTO seeded (label) VALUES (NULL);\n"

func insertSeeded(label string) string {
	return "INSERT INTO seeded (label) VALUES ('" + label + "');\n"
}

// fakeRunner is a peng.SeedRunner that stands in for the compiled
// seed-runner binary. It writes a row to seeded (from outside the
// Provider, like the real subprocess) and records what it saw.
type fakeRunner struct {
	e    *env
	fail map[string]bool

	mu    sync.Mutex
	calls []fakeRunnerCall
}

type fakeRunnerCall struct {
	seed peng.Seed
	// recordedBefore: was the seed already in peng_seeds when the
	// runner started?
	recordedBefore bool
}

func newFakeRunner(e *env, failing ...string) *fakeRunner {
	f := &fakeRunner{e: e, fail: map[string]bool{}}
	for _, n := range failing {
		f.fail[n] = true
	}
	return f
}

func (f *fakeRunner) Run(_ context.Context, s peng.Seed) error {
	call := fakeRunnerCall{seed: s, recordedBefore: f.e.seedRecorded(s.Version)}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	failing := f.fail[s.Name]
	f.mu.Unlock()
	if s.Kind != peng.SeedGo {
		return fmt.Errorf("fake runner called with a %s seed %q", s.Kind, s.Name)
	}
	if failing {
		return errBoom
	}
	f.e.exec(insertSeeded(s.Name))
	return nil
}

// failFrom makes later runs of the named seed fail.
func (f *fakeRunner) failFrom(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[name] = true
}

func (f *fakeRunner) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeRunner) call(i int) fakeRunnerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[i]
}

// A SQL seed runs once; applying it again (alone or via ApplyAllSeeds)
// is a no-op.
func caseSQLSeedOnce(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v1, "fill", insertSeeded("a"))
	p := e.open(nil)

	r, err := p.ApplySeed(e.ctx, "fill")
	e.must(err, "ApplySeed")
	if r == nil {
		e.r.Fatalf("ApplySeed returned a nil result")
		return
	}
	e.check(r.Applied && r.Version == v1 && r.Name == "fill", "first ApplySeed result = %+v", *r)
	e.eqInt(e.count("seeded", ""), 1, "seeded rows after first apply")
	e.eqInt(e.seedRows(), 1, "peng_seeds rows")
	e.check(e.seedRecorded(v1), "seed not recorded")

	r, err = p.ApplySeed(e.ctx, "fill")
	e.must(err, "second ApplySeed")
	if r == nil {
		e.r.Fatalf("second ApplySeed returned a nil result")
		return
	}
	e.check(!r.Applied, "second ApplySeed ran the seed again: %+v", *r)

	rs, err := p.ApplyAllSeeds(e.ctx)
	e.must(err, "ApplyAllSeeds")
	e.check(len(rs) == 1 && !rs[0].Applied, "ApplyAllSeeds re-ran an applied seed: %+v", rs)
	e.eqInt(e.count("seeded", ""), 1, "seeded rows after re-applying")
	e.eqInt(e.seedRows(), 1, "peng_seeds rows after re-applying")
}

// WithForce re-runs an applied SQL seed and keeps one bookkeeping row.
func caseSQLSeedForce(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v1, "fill", insertSeeded("a"))
	p := e.open(nil)
	_, err := p.ApplySeed(e.ctx, "fill")
	e.must(err, "ApplySeed")

	r, err := p.ApplySeed(e.ctx, "fill", peng.WithForce())
	e.must(err, "forced ApplySeed")
	if r == nil {
		e.r.Fatalf("forced ApplySeed returned a nil result")
		return
	}
	e.check(r.Applied, "forced ApplySeed did not run the seed: %+v", *r)
	e.eqInt(e.count("seeded", ""), 2, "seeded rows after forced apply")
	e.eqInt(e.seedRows(), 1, "peng_seeds rows after forced apply")

	rs, err := p.ApplyAllSeeds(e.ctx, peng.WithForce())
	e.must(err, "forced ApplyAllSeeds")
	e.check(len(rs) == 1 && rs[0].Applied, "forced ApplyAllSeeds did not run the seed: %+v", rs)
	e.eqInt(e.count("seeded", ""), 3, "seeded rows after forced ApplyAllSeeds")
	e.eqInt(e.seedRows(), 1, "peng_seeds rows after forced ApplyAllSeeds")
}

// A SQL seed that fails partway leaves no data and no bookkeeping row.
func caseFailingSQLSeed(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v1, "broken", insertSeeded("partial")+failSeededAtRuntime)
	p := e.open(nil)
	_, err := p.ApplySeed(e.ctx, "broken")
	e.mustFail(err, "ApplySeed of a failing seed")
	e.eqInt(e.count("seeded", ""), 0, "seeded rows (partial data)")
	e.eqInt(e.seedRows(), 0, "peng_seeds rows")

	st, err := p.SeedStatus(e.ctx)
	e.must(err, "SeedStatus")
	e.check(len(st) == 1 && !st[0].Applied, "SeedStatus after a failed seed = %+v", st)
}

// ApplyAllSeeds runs seeds in version order and stops at the first
// failure: earlier seeds stay applied, the failing and later ones are
// not run or recorded. After a fix it resumes.
func caseApplyAllStops(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v3, "third", insertSeeded("third"))
	e.writeSQLSeed(v2, "second", insertSeeded("before the failure")+failSeededAtRuntime)
	e.writeSQLSeed(v1, "first", insertSeeded("first"))
	p := e.open(nil)

	rs, err := p.ApplyAllSeeds(e.ctx)
	e.mustFail(err, "ApplyAllSeeds with a failing second seed")
	e.check(len(rs) == 1 && rs[0].Version == v1 && rs[0].Applied, "ApplyAllSeeds results before the failure = %+v", rs)
	e.check(e.seedRecorded(v1), "first seed not recorded")
	e.check(!e.seedRecorded(v2), "failing seed recorded")
	e.check(!e.seedRecorded(v3), "seed after the failure recorded")
	e.eqInt(e.count("seeded", "label = 'first'"), 1, "rows from the first seed")
	e.eqInt(e.count("seeded", "label = 'third'"), 0, "rows from the seed after the failure")
	e.eqInt(e.count("seeded", "label = 'before the failure'"), 0, "rows from the failing seed (rolled back)")

	e.writeSQLSeed(v2, "second", insertSeeded("second"))
	rs, err = p.ApplyAllSeeds(e.ctx)
	e.must(err, "ApplyAllSeeds after fixing the seed")
	if len(rs) != 3 {
		e.r.Fatalf("ApplyAllSeeds after the fix returned %d results, want 3: %+v", len(rs), rs)
	}
	e.check(rs[0].Version == v1 && !rs[0].Applied, "result[0] = %+v, want v1 skipped", rs[0])
	e.check(rs[1].Version == v2 && rs[1].Applied, "result[1] = %+v, want v2 applied", rs[1])
	e.check(rs[2].Version == v3 && rs[2].Applied, "result[2] = %+v, want v3 applied", rs[2])
	e.eqInt(e.count("seeded", ""), 3, "seeded rows after the fix")
	e.eqInt(e.seedRows(), 3, "peng_seeds rows after the fix")
}

// ApplyAllSeeds applies every seed in version order once; a second
// call skips them all.
func caseApplyAllSkipsApplied(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v2, "later", insertSeeded("later"))
	e.writeSQLSeed(v1, "earlier", insertSeeded("earlier"))
	p := e.open(nil)

	rs, err := p.ApplyAllSeeds(e.ctx)
	e.must(err, "ApplyAllSeeds")
	if len(rs) != 2 {
		e.r.Fatalf("ApplyAllSeeds returned %d results, want 2", len(rs))
	}
	e.check(rs[0].Version == v1 && rs[0].Name == "earlier" && rs[0].Applied, "result[0] = %+v", rs[0])
	e.check(rs[1].Version == v2 && rs[1].Name == "later" && rs[1].Applied, "result[1] = %+v", rs[1])

	rs, err = p.ApplyAllSeeds(e.ctx)
	e.must(err, "second ApplyAllSeeds")
	e.check(len(rs) == 2 && !rs[0].Applied && !rs[1].Applied, "second ApplyAllSeeds re-ran seeds: %+v", rs)
	e.eqInt(e.count("seeded", ""), 2, "seeded rows")
	e.eqInt(e.seedRows(), 2, "peng_seeds rows")
}

func caseApplySeedUnknown(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v1, "fill", insertSeeded("a"))
	p := e.open(nil)
	_, err := p.ApplySeed(e.ctx, "does_not_exist")
	e.mustFail(err, "ApplySeed of an unknown seed")
	e.eqInt(e.seedRows(), 0, "peng_seeds rows")
	e.eqInt(e.count("seeded", ""), 0, "seeded rows")
}

// A Go seed is handed to the SeedRunner and recorded only after the
// runner returns successfully; applying it again does not call the
// runner.
func caseGoSeedRecordedAfter(e *env) {
	seedFixture(e)
	e.writeGoSeed(v1, "go_fill")
	runner := newFakeRunner(e)
	p := e.open(runner)

	r, err := p.ApplySeed(e.ctx, "go_fill")
	e.must(err, "ApplySeed of a Go seed")
	if r == nil {
		e.r.Fatalf("ApplySeed returned a nil result")
		return
	}
	e.check(r.Applied && r.Version == v1 && r.Name == "go_fill", "ApplySeed result = %+v", *r)
	if runner.callCount() != 1 {
		e.r.Fatalf("runner called %d times, want 1", runner.callCount())
	}
	c := runner.call(0)
	e.check(c.seed.Name == "go_fill" && c.seed.Version == v1 && c.seed.Kind == peng.SeedGo,
		"runner got seed %+v", c.seed)
	e.check(!c.recordedBefore, "Go seed was recorded before its runner ran")
	e.check(e.seedRecorded(v1), "Go seed not recorded after the runner succeeded")
	e.eqInt(e.count("seeded", ""), 1, "rows written by the runner")

	r, err = p.ApplySeed(e.ctx, "go_fill")
	e.must(err, "second ApplySeed of a Go seed")
	if r != nil {
		e.check(!r.Applied, "second ApplySeed re-ran the Go seed: %+v", *r)
	}
	e.eqInt(int64(runner.callCount()), 1, "runner calls after re-applying")
	e.eqInt(e.seedRows(), 1, "peng_seeds rows")
}

// WithForce re-runs an applied Go seed through the runner and keeps
// one bookkeeping row.
func caseGoSeedForce(e *env) {
	seedFixture(e)
	e.writeGoSeed(v1, "go_fill")
	runner := newFakeRunner(e)
	p := e.open(runner)
	_, err := p.ApplySeed(e.ctx, "go_fill")
	e.must(err, "ApplySeed")
	r, err := p.ApplySeed(e.ctx, "go_fill", peng.WithForce())
	e.must(err, "forced ApplySeed")
	if r != nil {
		e.check(r.Applied, "forced ApplySeed did not run the Go seed: %+v", *r)
	}
	e.eqInt(int64(runner.callCount()), 2, "runner calls")
	e.eqInt(e.count("seeded", ""), 2, "rows written by the runner")
	e.eqInt(e.seedRows(), 1, "peng_seeds rows")
}

// A Go seed whose runner fails is not recorded, and the runner's error
// is returned (wrapped).
func caseFailingGoSeed(e *env) {
	seedFixture(e)
	e.writeGoSeed(v1, "go_broken")
	runner := newFakeRunner(e, "go_broken")
	p := e.open(runner)

	_, err := p.ApplySeed(e.ctx, "go_broken")
	e.mustFail(err, "ApplySeed of a failing Go seed")
	e.check(errors.Is(err, errBoom), "ApplySeed error %v does not wrap the runner's error", err)
	e.eqInt(int64(runner.callCount()), 1, "runner calls")
	e.check(!e.seedRecorded(v1), "failing Go seed was recorded")
	e.eqInt(e.seedRows(), 0, "peng_seeds rows")

	// It is retried on the next apply, since it never succeeded.
	_, err = p.ApplySeed(e.ctx, "go_broken")
	e.mustFail(err, "second ApplySeed of a failing Go seed")
	e.eqInt(int64(runner.callCount()), 2, "runner calls after retry")
}

// Applying a Go seed with no SeedRunner configured is an error and
// records nothing; ApplyAllSeeds keeps the SQL seeds before it.
func caseGoSeedNoRunner(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v1, "sql_first", insertSeeded("sql_first"))
	e.writeGoSeed(v2, "go_second")
	p := e.open(nil)

	_, err := p.ApplySeed(e.ctx, "go_second")
	e.mustFail(err, "ApplySeed of a Go seed with no runner")
	e.check(!e.seedRecorded(v2), "Go seed recorded without a runner")

	_, err = p.ApplyAllSeeds(e.ctx)
	e.mustFail(err, "ApplyAllSeeds reaching a Go seed with no runner")
	e.check(e.seedRecorded(v1), "SQL seed before the Go seed not recorded")
	e.check(!e.seedRecorded(v2), "Go seed recorded without a runner")
	e.eqInt(e.seedRows(), 1, "peng_seeds rows")
}

// SeedStatus lists every seed on disk in version order with the
// outcome of applying it.
func caseSeedStatus(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v1, "sql_ok", insertSeeded("sql_ok"))
	e.writeSQLSeed(v2, "sql_bad", insertSeeded("before the failure")+failSeededAtRuntime)
	e.writeGoSeed(v3, "go_ok")
	e.writeGoSeed(v4, "go_bad")
	e.writeSQLSeed(v5, "never_applied", insertSeeded("never"))
	p := e.open(newFakeRunner(e, "go_bad"))

	st, err := p.SeedStatus(e.ctx)
	e.must(err, "SeedStatus before applying")
	e.check(len(st) == 5, "SeedStatus before applying returned %d entries, want 5", len(st))
	for _, s := range st {
		e.check(!s.Applied && s.AppliedAt.IsZero(), "SeedStatus before applying: %+v", s)
	}

	_, err = p.ApplySeed(e.ctx, "sql_ok")
	e.must(err, "ApplySeed sql_ok")
	_, err = p.ApplySeed(e.ctx, "sql_bad")
	e.mustFail(err, "ApplySeed sql_bad")
	_, err = p.ApplySeed(e.ctx, "go_ok")
	e.must(err, "ApplySeed go_ok")
	_, err = p.ApplySeed(e.ctx, "go_bad")
	e.mustFail(err, "ApplySeed go_bad")

	st, err = p.SeedStatus(e.ctx)
	e.must(err, "SeedStatus")
	if len(st) != 5 {
		e.r.Fatalf("SeedStatus returned %d entries, want 5: %+v", len(st), st)
	}
	want := []struct {
		version, name string
		applied       bool
	}{
		{v1, "sql_ok", true},
		{v2, "sql_bad", false},
		{v3, "go_ok", true},
		{v4, "go_bad", false},
		{v5, "never_applied", false},
	}
	for i, w := range want {
		s := st[i]
		e.check(s.Version == w.version && s.Name == w.name, "SeedStatus[%d] = %s_%s, want %s_%s", i, s.Version, s.Name, w.version, w.name)
		e.check(s.Applied == w.applied, "SeedStatus[%d] (%s) Applied = %v, want %v", i, w.name, s.Applied, w.applied)
		if w.applied {
			e.recentTime(s.AppliedAt, "SeedStatus "+w.name+" AppliedAt")
			e.check(s.DurationMs >= 0, "SeedStatus %s: negative DurationMs", w.name)
		} else {
			e.check(s.AppliedAt.IsZero(), "SeedStatus %s: unapplied seed has AppliedAt %s", w.name, s.AppliedAt)
		}
	}
	e.eqInt(e.seedRows(), 2, "peng_seeds rows")
	e.eqInt(e.count("seeded", "label = 'before the failure'"), 0, "rows from the failing SQL seed (rolled back)")
}

// seedAtomicityCase proves a SQL seed's data and its bookkeeping row
// commit together; the mutant test requires it to catch a Provider
// that commits them separately.
const seedAtomicityCase = "sql_seed_bookkeeping_failure_rolls_back_data"

// When a SQL seed's body succeeds but recording it fails, its data is
// rolled back too. The seed forces the failure portably: it inserts
// its own peng_seeds row, so peng's bookkeeping insert hits the
// primary key.
func caseSQLSeedBookkeepingAtomic(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v1, "self_recording",
		insertSeeded("atomic")+
			"INSERT INTO peng_seeds (version, name, applied_at, duration_ms) "+
			"VALUES ('"+v1+"', 'self_recording', '"+fixedAppliedAt+"', 0);\n")
	p := e.open(nil)
	// Bookkeeping tables exist before the seed body runs.
	_, err := p.SeedStatus(e.ctx)
	e.must(err, "SeedStatus")

	_, err = p.ApplySeed(e.ctx, "self_recording")
	e.mustFail(err, "ApplySeed where recording the seed fails")
	e.eqInt(e.count("seeded", ""), 0, "rows written by the unrecorded seed")
	e.check(!e.seedRecorded(v1), "seed has a bookkeeping row although it failed")
	e.eqInt(e.seedRows(), 0, "peng_seeds rows")

	st, err := p.SeedStatus(e.ctx)
	e.must(err, "SeedStatus after the failure")
	e.check(len(st) == 1 && !st[0].Applied, "SeedStatus after the failure = %+v", st)
}

// seedAppliedAt returns the seed's SeedStatus entry, failing the case
// if it is missing or not applied.
func (e *env) seedAppliedAt(p Provider, version string) peng.SeedStatus {
	e.r.Helper()
	st, err := p.SeedStatus(e.ctx)
	e.must(err, "SeedStatus")
	for _, s := range st {
		if s.Version == version {
			if !s.Applied {
				e.r.Fatalf("seed %s is not applied: %+v", version, s)
			}
			return s
		}
	}
	e.r.Fatalf("seed %s missing from SeedStatus %+v", version, st)
	return peng.SeedStatus{}
}

// A forced re-run of an applied SQL seed that fails leaves the
// original record (and its applied_at) and the original data alone.
func caseFailedForcedSQLSeed(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v1, "fill", insertSeeded("original"))
	p := e.open(nil)
	_, err := p.ApplySeed(e.ctx, "fill")
	e.must(err, "ApplySeed")
	before := e.seedAppliedAt(p, v1)

	waitNextSecond()
	e.writeSQLSeed(v1, "fill", insertSeeded("rerun")+failSeededAtRuntime)
	_, err = p.ApplySeed(e.ctx, "fill", peng.WithForce())
	e.mustFail(err, "forced re-run of a seed that now fails")

	e.check(e.seedRecorded(v1), "the failed re-run removed the seed's bookkeeping row")
	after := e.seedAppliedAt(p, v1)
	e.check(storedTime(after.AppliedAt).Equal(storedTime(before.AppliedAt)),
		"applied_at changed from %s to %s after a failed re-run", before.AppliedAt, after.AppliedAt)
	e.eqInt(e.count("seeded", "label = 'original'"), 1, "rows from the original run")
	e.eqInt(e.count("seeded", ""), 1, "seeded rows after the failed re-run")
}

// A forced re-run of an applied Go seed whose runner now fails leaves
// the original record and its applied_at alone.
func caseFailedForcedGoSeed(e *env) {
	seedFixture(e)
	e.writeGoSeed(v1, "go_fill")
	runner := newFakeRunner(e)
	p := e.open(runner)
	_, err := p.ApplySeed(e.ctx, "go_fill")
	e.must(err, "ApplySeed")
	before := e.seedAppliedAt(p, v1)

	waitNextSecond()
	runner.failFrom("go_fill")
	_, err = p.ApplySeed(e.ctx, "go_fill", peng.WithForce())
	e.mustFail(err, "forced re-run of a Go seed whose runner now fails")
	e.eqInt(int64(runner.callCount()), 2, "runner calls")

	e.check(e.seedRecorded(v1), "the failed re-run removed the seed's bookkeeping row")
	after := e.seedAppliedAt(p, v1)
	e.check(storedTime(after.AppliedAt).Equal(storedTime(before.AppliedAt)),
		"applied_at changed from %s to %s after a failed re-run", before.AppliedAt, after.AppliedAt)
	e.eqInt(e.seedRows(), 1, "peng_seeds rows")
}

// A seed's applied_at round-trips through storage: a fresh Provider
// (after the first is closed) reads the same times, in apply order.
func caseSeedAppliedAtRoundTrips(e *env) {
	seedFixture(e)
	e.writeSQLSeed(v1, "first", insertSeeded("first"))
	e.writeSQLSeed(v2, "second", insertSeeded("second"))
	p := e.open(nil)
	_, err := p.ApplySeed(e.ctx, "first")
	e.must(err, "ApplySeed first")
	waitNextSecond()
	_, err = p.ApplySeed(e.ctx, "second")
	e.must(err, "ApplySeed second")

	first, err := p.SeedStatus(e.ctx)
	e.must(err, "SeedStatus")
	p.Close()
	second, err := e.open(nil).SeedStatus(e.ctx)
	e.must(err, "SeedStatus from a fresh Provider")
	if len(first) != 2 || len(second) != 2 {
		e.r.Fatalf("SeedStatus entries: first read %d, second read %d, want 2", len(first), len(second))
		return
	}
	for i := range first {
		e.check(first[i].Applied && second[i].Applied, "seed %s not applied", first[i].Name)
		e.recentTime(first[i].AppliedAt, "AppliedAt of seed "+first[i].Name)
		a, b := storedTime(first[i].AppliedAt), storedTime(second[i].AppliedAt)
		e.check(a.Equal(b), "seed %s AppliedAt: %s, then %s from a fresh Provider", first[i].Name, a, b)
	}
	e.check(storedTime(second[0].AppliedAt).Before(storedTime(second[1].AppliedAt)),
		"AppliedAt order: first %s is not before second %s (applied over a second later)", second[0].AppliedAt, second[1].AppliedAt)
}
