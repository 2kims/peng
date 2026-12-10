package conformance

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
)

//go:embed exclusions.txt
var exclusionsFile string

// caseTimeout bounds one case, so a hung Provider fails the case
// instead of the whole test binary.
const caseTimeout = 2 * time.Minute

// reporter is what a case reports through. In the conformance run it
// is the case's *testing.T; the mutant test passes a recorder instead,
// so a mutant's failures are counted without failing the parent test.
//
// Fatalf must stop the case: *testing.T does that with
// runtime.Goexit, a recorder panics with stopCase{} (runCase recovers
// it).
type reporter interface {
	Helper()
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
	Logf(format string, args ...any)
}

// stopCase is the panic value a recording reporter's Fatalf uses to
// end the current case.
type stopCase struct{}

// panicRecorder is implemented by recording reporters that want a
// panic inside a case (e.g. a nil dereference in a broken Provider)
// recorded as a failure rather than crashing the test binary.
type panicRecorder interface {
	recordPanic(v any, stack []byte)
}

// caseDef is one conformance case.
type caseDef struct {
	name string
	fn   func(e *env)
}

// allCases is the full, ordered case list. Names are stable: they
// appear in subtest names and in exclusions.txt.
func allCases() []caseDef {
	var cs []caseDef
	cs = append(cs, migrationCases()...)
	cs = append(cs, driftCases()...)
	cs = append(cs, bookkeepingCases()...)
	cs = append(cs, seedCases()...)
	cs = append(cs, concurrencyCases()...)
	cs = append(cs, schemaCases()...)
	cs = append(cs, runSQLCases()...)
	cs = append(cs, describerCases()...)
	return cs
}

// runCases runs every case not excluded for d as a subtest
// "<d.Name>/<case>".
func runCases(t *testing.T, d Dialect) {
	t.Helper()
	dispatch(tSuite{t}, d, allCases(), exclusionsFile)
}

// suite is the part of *testing.T that dispatch uses. tSuite adapts
// the real *testing.T; TestExclusions_DispatchPath passes a fake so it
// can see which cases ran and what was logged.
type suite interface {
	Logf(format string, args ...any)
	Fatalf(format string, args ...any)
	// Run runs f as a subtest called name.
	Run(name string, f func(s suite)) bool
	// caseTB is used for database setup in a case; caseReporter
	// receives the case's assertions.
	caseTB() testing.TB
	caseReporter() reporter
}

type tSuite struct{ t *testing.T }

func (s tSuite) Logf(format string, args ...any)   { s.t.Logf(format, args...) }
func (s tSuite) Fatalf(format string, args ...any) { s.t.Fatalf(format, args...) }
func (s tSuite) caseTB() testing.TB                { return s.t }
func (s tSuite) caseReporter() reporter            { return s.t }
func (s tSuite) Run(name string, f func(s suite)) bool {
	return s.t.Run(name, func(t *testing.T) { f(tSuite{t}) })
}

// dispatch parses exclusionsText, checks it names only known cases,
// logs the cases it excludes for d and runs the rest under a d.Name
// subtest.
func dispatch(s suite, d Dialect, cases []caseDef, exclusionsText string) {
	excl, err := parseExclusions(strings.NewReader(exclusionsText))
	if err != nil {
		s.Fatalf("exclusions.txt: %v", err)
		return
	}
	if err := excl.validate(cases); err != nil {
		s.Fatalf("exclusions.txt: %v", err)
		return
	}
	run, excluded := excl.apply(d.Name, cases)
	s.Run(d.Name, func(s suite) {
		for _, x := range excluded {
			s.Logf("excluded %s/%s: %s", d.Name, x.name, x.reason)
		}
		for _, c := range run {
			s.Run(c.name, func(s suite) {
				runCase(s.caseTB(), s.caseReporter(), d, c)
			})
		}
	})
}

// runCase runs one case. tb is used for database setup through the
// Dialect funcs (its failures are real infrastructure failures); r
// receives the case's assertions.
func runCase(tb testing.TB, r reporter, d Dialect, c caseDef) {
	ctx, cancel := context.WithTimeout(context.Background(), caseTimeout)
	defer cancel()
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		if _, ok := v.(stopCase); ok {
			return
		}
		if pr, ok := r.(panicRecorder); ok {
			pr.recordPanic(v, debug.Stack())
			return
		}
		panic(v)
	}()
	e := &env{
		r:       r,
		tb:      tb,
		d:       d,
		ctx:     ctx,
		dsn:     d.NewDatabase(tb),
		migDir:  tb.TempDir(),
		seedDir: tb.TempDir(),
	}
	c.fn(e)
}

// ── exclusions ────────────────────────────────────────────────────

// exclusion is one parsed exclusions.txt line.
type exclusion struct {
	dialect string
	name    string
	reason  string
	line    int
}

// exclusions is the parsed exclusions file.
type exclusions []exclusion

// excludedCase is a case left out of a run, with the recorded reason.
type excludedCase struct {
	name   string
	reason string
}

// parseExclusions reads lines of the form
//
//	<dialect>/<case>  # reason
//
// Blank lines and lines that are only a comment are ignored. Every
// other line must hold exactly one "<dialect>/<case>" token and a
// non-empty reason; duplicates are rejected.
func parseExclusions(r io.Reader) (exclusions, error) {
	var out exclusions
	seen := map[string]int{}
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		reason := ""
		if i := strings.IndexByte(line, '#'); i >= 0 {
			reason = strings.TrimSpace(line[i+1:])
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 1 {
			return nil, fmt.Errorf("line %d: want \"<dialect>/<case>  # reason\", got %q", n, sc.Text())
		}
		dialect, name, ok := strings.Cut(fields[0], "/")
		if !ok || dialect == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("line %d: %q is not <dialect>/<case>", n, fields[0])
		}
		if reason == "" {
			return nil, fmt.Errorf("line %d: %s has no reason (add \"# why\")", n, fields[0])
		}
		if prev, dup := seen[fields[0]]; dup {
			return nil, fmt.Errorf("line %d: %s already excluded on line %d", n, fields[0], prev)
		}
		seen[fields[0]] = n
		out = append(out, exclusion{dialect: dialect, name: name, reason: reason, line: n})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// validate rejects exclusions that name no known case, so a typo or a
// renamed case cannot silently keep excluding nothing.
func (x exclusions) validate(cases []caseDef) error {
	known := make(map[string]bool, len(cases))
	for _, c := range cases {
		known[c.name] = true
	}
	var unknown []string
	for _, ex := range x {
		if !known[ex.name] {
			unknown = append(unknown, fmt.Sprintf("line %d: %s/%s", ex.line, ex.dialect, ex.name))
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("unknown case(s): %s", strings.Join(unknown, "; "))
	}
	return nil
}

// apply splits cases into those to run for dialect and those excluded
// for it, keeping the case order.
func (x exclusions) apply(dialect string, cases []caseDef) (run []caseDef, excluded []excludedCase) {
	reasons := map[string]string{}
	for _, ex := range x {
		if ex.dialect == dialect {
			reasons[ex.name] = ex.reason
		}
	}
	for _, c := range cases {
		if reason, ok := reasons[c.name]; ok {
			excluded = append(excluded, excludedCase{name: c.name, reason: reason})
			continue
		}
		run = append(run, c)
	}
	return run, excluded
}

// ── case environment ─────────────────────────────────────────────

// env is what a case works with: a fresh database, its own
// migrations and seeds directories, and the reporter.
type env struct {
	r       reporter
	tb      testing.TB
	d       Dialect
	ctx     context.Context
	dsn     string
	migDir  string
	seedDir string
}

func (e *env) cfg() peng.Config {
	return peng.Config{Dialect: e.d.Name, MigrationsDir: e.migDir, SeedsDir: e.seedDir}
}

// open builds a Provider for the case's database. runner may be nil.
func (e *env) open(runner peng.SeedRunner) Provider {
	return e.d.Open(e.tb, e.dsn, e.cfg(), runner)
}

// exec runs setup SQL outside peng.
func (e *env) exec(sql string) { e.d.Exec(e.tb, e.dsn, sql) }

func (e *env) tableExists(name string) bool { return e.d.TableExists(e.tb, e.dsn, name) }

// count returns the number of rows in table matching where (may be
// empty). A table that does not exist has no rows, so a broken
// Provider that never created it fails the case's assertion instead
// of the database setup.
func (e *env) count(table, where string) int64 {
	if !e.tableExists(table) {
		return 0
	}
	q := "SELECT COUNT(*) FROM " + table
	if where != "" {
		q += " WHERE " + where
	}
	return e.d.QueryInt(e.tb, e.dsn, q)
}

func (e *env) migrationRows() int64 { return e.count("peng_migrations", "") }

func (e *env) migrationRecorded(version string) bool {
	return e.count("peng_migrations", "version = '"+version+"'") == 1
}

func (e *env) seedRows() int64 { return e.count("peng_seeds", "") }

func (e *env) seedRecorded(version string) bool {
	return e.count("peng_seeds", "version = '"+version+"'") == 1
}

// writeMigration writes <version>_<name>.{up,down}.sql.
func (e *env) writeMigration(version, name, up, down string) {
	e.writeFile(filepath.Join(e.migDir, version+"_"+name+".up.sql"), up)
	e.writeFile(filepath.Join(e.migDir, version+"_"+name+".down.sql"), down)
}

// removeMigration deletes both files of a migration.
func (e *env) removeMigration(version, name string) {
	for _, dir := range []string{"up", "down"} {
		p := filepath.Join(e.migDir, version+"_"+name+"."+dir+".sql")
		if err := os.Remove(p); err != nil {
			e.tb.Fatalf("remove %s: %v", p, err)
		}
	}
}

// writeSQLSeed writes <version>_<name>.sql.
func (e *env) writeSQLSeed(version, name, body string) {
	e.writeFile(filepath.Join(e.seedDir, version+"_"+name+".sql"), body)
}

// writeGoSeed creates the <version>_<name>/ directory a Go seed lives
// in. The fake runner never compiles it; the file only makes the
// directory look like a real seed package.
func (e *env) writeGoSeed(version, name string) {
	dir := filepath.Join(e.seedDir, version+"_"+name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		e.tb.Fatalf("mkdir %s: %v", dir, err)
	}
	e.writeFile(filepath.Join(dir, "seed.go"), "package "+name+"\n")
}

func (e *env) writeFile(path, body string) {
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		e.tb.Fatalf("write %s: %v", path, err)
	}
}

// collect loads the case's migrations from disk.
func (e *env) collect() []peng.Migration {
	migs, err := peng.CollectMigrations(e.migDir)
	if err != nil {
		e.tb.Fatalf("collect migrations: %v", err)
	}
	return migs
}

// ── assertion helpers (all report through e.r) ───────────────────

func (e *env) must(err error, what string) {
	e.r.Helper()
	if err != nil {
		e.r.Fatalf("%s: unexpected error: %v", what, err)
	}
}

func (e *env) mustFail(err error, what string) {
	e.r.Helper()
	if err == nil {
		e.r.Fatalf("%s: expected an error, got nil", what)
	}
}

func (e *env) check(ok bool, format string, args ...any) {
	e.r.Helper()
	if !ok {
		e.r.Errorf(format, args...)
	}
}

func (e *env) eqInt(got, want int64, what string) {
	e.r.Helper()
	if got != want {
		e.r.Errorf("%s: got %d, want %d", what, got, want)
	}
}

func (e *env) eqStrings(got, want []string, what string) {
	e.r.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") || len(got) != len(want) {
		e.r.Errorf("%s: got %q, want %q", what, got, want)
	}
}

func (e *env) tablePresent(name string, want bool) {
	e.r.Helper()
	if got := e.tableExists(name); got != want {
		e.r.Errorf("table %s exists = %v, want %v", name, got, want)
	}
}

// recentTime asserts ts is a real timestamp near now. The window is
// wide because the database clock (e.g. inside a container) and the
// host clock can disagree a little; it still catches zero values and
// timestamps shifted by a time zone.
func (e *env) recentTime(ts time.Time, what string) {
	e.r.Helper()
	if ts.IsZero() {
		e.r.Errorf("%s: timestamp is zero", what)
		return
	}
	if d := time.Since(ts); d > 10*time.Minute || d < -10*time.Minute {
		e.r.Errorf("%s: timestamp %s is %s away from now", what, ts.UTC().Format(time.RFC3339), d)
	}
}

func migVersions(ms []peng.Migration) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Version
	}
	return out
}

func statusByVersion(ss []peng.MigrationStatus) map[string]peng.MigrationStatus {
	out := make(map[string]peng.MigrationStatus, len(ss))
	for _, s := range ss {
		out[s.Migration.Version] = s
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// errBoom is what the fake seed runner fails with.
var errBoom = errors.New("conformance: seed runner failed on purpose")

// Fixture versions, in ascending order.
const (
	v1 = "20260101000001"
	v2 = "20260101000002"
	v3 = "20260101000003"
	v4 = "20260101000004"
	v5 = "20260101000005"
)
