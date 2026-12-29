//go:build pengoracle

package difftest

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/2kims/peng/sqlite"
)

var (
	flagTimeout = flag.Duration("difftest.timeout", 60*time.Second, "deadline of one engine command; a command still running past it is a hang")
)

// DefaultTimeout is the deadline of one engine command.
func DefaultTimeout() time.Duration { return *flagTimeout }

// Config says how to run a case.
type Config struct {
	// A and B are the two engines (in differential mode, side A runs
	// A and side B runs B).
	A, B Engine
	// Lockholder is the path of the lockholder program (hold_lock).
	Lockholder string
	// Mixed makes side B honour each step's Engine (interop mode).
	Mixed bool
	// Sequential runs the two sides one after the other instead of in
	// parallel.
	Sequential bool
}

// StepResult is one step's outcome on one side.
type StepResult struct {
	Index  int
	Op     string
	Engine string
	// Process and JSON are set for engine steps.
	Process any
	JSON    any
	Stdout  string
	Stderr  string
	// Assert is set for assert steps.
	Assert map[string]any
	// Invariants are contract violations seen on this side alone.
	Invariants map[string]string
	// Snap is the state after a step that can write.
	Snap *Snapshot
}

// Trace is one side's run of a case.
type Trace struct {
	Side   string
	Root   string
	Roots  Roots
	Steps  []StepResult
	Final  *Snapshot
	Probe  *ProbeResult
	Window Window
	// Err is a harness failure (a step could not be set up); a trace
	// with Err is not compared.
	Err error
}

type sideRunner struct {
	name     string
	cfg      Config
	c        *Case
	root     string
	roots    Roots
	start    time.Time
	pick     func(s *Step) (Engine, string)
	written  map[string]bool
	holders  []*exec.Cmd
	release  []*exec.Cmd // holders to kill when the next engine step ends
	inFlight bool        // an up_kill run is in flight: no snapshots (the database is locked)
}

// probeDir is the case-root-relative directory of the probe
// migrations; it is created after the final snapshot.
const probeDir = "difftest-probe"

// RunSide runs every step of c in a fresh root with the given engine
// choice and returns the trace.
func RunSide(ctx context.Context, cfg Config, c *Case, side string, root string) *Trace {
	resolved, _ := filepath.EvalSymlinks(root)
	r := &sideRunner{name: side, cfg: cfg, c: c, root: root, roots: NewRoots(root, resolved), written: map[string]bool{}}
	r.start = time.Now()
	switch {
	case side == "A":
		r.pick = func(*Step) (Engine, string) { return cfg.A, "a" }
	case !cfg.Mixed:
		r.pick = func(*Step) (Engine, string) { return cfg.B, "b" }
	default:
		r.pick = func(s *Step) (Engine, string) {
			if s.Engine == "a" {
				return cfg.A, "a"
			}
			return cfg.B, "b"
		}
	}
	tr := &Trace{Side: side, Root: root, Roots: r.roots}
	defer r.stopHolders()
	for i := range c.Steps {
		res, err := r.runStep(ctx, i, &c.Steps[i])
		if err != nil {
			tr.Err = fmt.Errorf("side %s step %d (%s): %w", side, i, c.Steps[i].Op, err)
			return tr
		}
		tr.Steps = append(tr.Steps, res)
	}
	r.stopHolders()
	tr.Window = Window{Start: r.start, End: time.Now()}
	tr.Final = TakeSnapshot(ctx, root, c.EffectiveDSN(), tr.Window)
	if !c.NoProbe {
		probeEngine := cfg.A
		if side != "A" {
			probeEngine = cfg.B
		}
		p, err := r.runProbe(ctx, probeEngine)
		if err != nil {
			tr.Err = fmt.Errorf("side %s probe: %w", side, err)
			return tr
		}
		tr.Probe = p
	}
	tr.Window.End = time.Now()
	return tr
}

func (r *sideRunner) window() Window { return Window{Start: r.start, End: time.Now()} }

func (r *sideRunner) snap(ctx context.Context) *Snapshot {
	if r.inFlight {
		return nil
	}
	return TakeSnapshot(ctx, r.root, r.c.EffectiveDSN(), r.window())
}

func (r *sideRunner) abs(p string) string { return filepath.Join(r.root, filepath.FromSlash(p)) }

func (r *sideRunner) engineArgs(op string, s *Step) []string {
	args := []string{op, "--dsn", r.c.EffectiveDSN(), "--dir", r.c.EffectiveDir(), "--base-dir", r.root}
	if s.OutOfOrder != "" && op == "up" {
		args = append(args, "--out-of-order", s.OutOfOrder)
	}
	// The corpus runners' order (corpus/README.md).
	for _, sw := range []struct {
		on   *bool
		flag string
	}{{s.RequireDir, "--require-dir"}, {s.Atomic, "--atomic"}, {s.ExitCode, "--exit-code"}, {s.Dev, "--dev"}, {s.RequireOrder, "--require-order"}} {
		if sw.on != nil && *sw.on {
			args = append(args, sw.flag)
		}
	}
	if s.Newer != "" {
		args = append(args, "--newer", s.Newer)
	}
	if s.ChecksumChanged != "" {
		args = append(args, "--checksum-changed", s.ChecksumChanged)
	}
	if s.LockTimeoutMS > 0 && (op == "up" || op == "down") {
		args = append(args, "--lock-timeout-ms", strconv.Itoa(s.LockTimeoutMS))
	}
	if op == "adopt" {
		if s.FromUserVersion != nil && *s.FromUserVersion {
			args = append(args, "--from-user-version")
		}
		if s.Through != nil {
			args = append(args, "--through", *s.Through)
		}
	}
	return args
}

func (r *sideRunner) runStep(ctx context.Context, i int, s *Step) (StepResult, error) {
	res := StepResult{Index: i, Op: s.Op}
	switch s.Op {
	case "write":
		body, err := s.Body()
		if err != nil {
			return res, err
		}
		p := r.abs(s.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return res, err
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			return res, err
		}
		r.noteWritten(s.Path)
	case "delete":
		if err := os.Remove(r.abs(s.Path)); err != nil {
			return res, err
		}
	case "mkdir":
		if err := os.MkdirAll(r.abs(s.Path), 0o755); err != nil {
			return res, err
		}
		r.noteWritten(s.Path)
	case "symlink":
		p := r.abs(s.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return res, err
		}
		if err := os.Symlink(s.Target, p); err != nil {
			return res, err
		}
		r.noteWritten(s.Path)
	case "chmod":
		mode, err := strconv.ParseUint(s.Mode, 8, 32)
		if err != nil {
			return res, err
		}
		if err := os.Chmod(r.abs(s.Path), os.FileMode(mode)); err != nil {
			return res, err
		}
	case "exec_sql":
		q, err := s.SQL()
		if err != nil {
			return res, err
		}
		// A failing out-of-band statement is a result like any other
		// (generated sequences only model the schema approximately).
		res.Assert = map[string]any{"exec_sql": "ok"}
		if err := r.execSQL(ctx, q); err != nil {
			res.Assert["exec_sql"] = r.roots.Replace(err.Error())
		}
		res.Snap = r.snap(ctx)
	case "hold_lock":
		if err := r.holdLock(ctx, s.MS, s.ReleaseAfterNext); err != nil {
			return res, err
		}
	case "assert":
		a, err := r.evalAssert(ctx, s)
		if err != nil {
			return res, err
		}
		res.Assert = a
	case "up", "down", "status", "drift", "adopt":
		e, which := r.pick(s)
		res.Engine = which
		before := listFiles(r.root, nil)
		o := e.Run(ctx, Invocation{Args: r.engineArgs(s.Op, s), Dir: r.root})
		r.fillEngineResult(&res, s.Op, o, false)
		r.checkFiles(&res, s.Op, s.RequireDir != nil && *s.RequireDir, before)
		if s.Writes() {
			res.Snap = r.snap(ctx)
		}
	case "concurrent_up":
		if err := r.concurrentUp(ctx, s, &res); err != nil {
			return res, err
		}
		res.Snap = r.snap(ctx)
	case "up_kill":
		if err := r.upKill(ctx, s, &res); err != nil {
			return res, err
		}
	default:
		return res, fmt.Errorf("unknown op %q", s.Op)
	}
	if s.IsEngineStep() {
		for _, h := range r.release {
			_ = h.Process.Kill()
		}
		r.release = nil
	}
	return res, nil
}

func (r *sideRunner) noteWritten(rel string) {
	rel = filepath.ToSlash(filepath.Clean(rel))
	for rel != "." && rel != "/" && rel != "" {
		r.written[rel] = true
		rel = filepath.ToSlash(filepath.Dir(rel))
	}
}

// fillEngineResult projects an engine outcome and records the
// invariants every contract-conforming result satisfies.
func (r *sideRunner) fillEngineResult(res *StepResult, op string, o Outcome, killed bool) {
	res.Process = ProjectProcess(o)
	res.Stdout = string(o.Stdout)
	res.Stderr = string(tail(o.Stderr, 2000))
	obj, form := ParseStdout(o.Stdout)
	if obj != nil {
		res.JSON = ProjectJSON(obj, r.roots, r.window())
	}
	inv := map[string]string{}
	if killed {
		res.Invariants = inv
		return
	}
	if o.StartErr != "" {
		inv["process.start"] = o.StartErr
	}
	if o.TimedOut {
		inv["process.hang"] = "still running after " + DefaultTimeout().String()
	}
	if o.Signal != "" {
		inv["process.crash"] = "killed by " + o.Signal
	}
	if form != StdoutJSON {
		inv["process.stdout"] = form
	}
	if obj != nil {
		if fmt.Sprint(obj["schema"]) != "1" {
			inv["json.schema"] = fmt.Sprint(obj["schema"])
		}
		if obj["command"] != op {
			inv["json.command"] = fmt.Sprint(obj["command"])
		}
		ok, isBool := obj["ok"].(bool)
		if !isBool {
			inv["json.ok"] = fmt.Sprint(obj["ok"])
		}
		cat := ""
		if e, isObj := obj["error"].(map[string]any); isObj {
			cat, _ = e["category"].(string)
			if cat == "internal" {
				inv["json.internal"] = "error category internal"
			}
		}
		if isBool && ok == (obj["error"] != nil) {
			inv["json.error"] = fmt.Sprintf("ok=%t but error present=%t", ok, obj["error"] != nil)
		}
		want := 0
		switch {
		case isBool && ok:
		case cat == "usage":
			want = 2
		default:
			want = 1
		}
		if o.Exit != want && o.Signal == "" && !o.TimedOut {
			inv["process.exit"] = fmt.Sprintf("exit %d with ok=%v category=%q (want %d)", o.Exit, obj["ok"], cat, want)
		}
	}
	res.Invariants = inv
}

// checkFiles records file invariants of contract 5.8 and 5.9: status
// and drift never create or remove anything (except rolling back a
// hot journal), up and down leave the lock sidecar, and nothing stray
// appears next to the database.
func (r *sideRunner) checkFiles(res *StepResult, op string, requireDir bool, before map[string]string) {
	after := listFiles(r.root, nil)
	dbPath, dsnErr := dbLocation(r.c.EffectiveDSN(), r.root)
	cat := ""
	if j, ok := res.JSON.(map[string]any); ok {
		if e, ok := j["error"].(map[string]any); ok {
			cat, _ = e["category"].(string)
		}
	}
	switch op {
	case "status", "drift":
		var changed []string
		for p, v := range after {
			if before[p] != v && !sqliteSidecarFile(p) {
				changed = append(changed, p)
			}
		}
		for p := range before {
			if _, ok := after[p]; !ok && !sqliteSidecarFile(p) {
				changed = append(changed, p)
			}
		}
		if len(changed) > 0 {
			sort.Strings(changed)
			res.Invariants["files.readonly"] = op + " changed " + strings.Join(changed, ", ")
		}
	case "up", "down":
		// The sidecar is created first, so only a failure to take the
		// lock (or an unusable DSN or command line) leaves none, and
		// up --require-dir's refusals, which run before the lock (contract
		// 5.3 step 0): the directory check and collecting the migrations,
		// so migrations_dir or migration_pair, whether or not the
		// database file exists.
		refusedEarly := op == "up" && requireDir && (cat == "migrations_dir" || cat == "migration_pair")
		if dsnErr == nil && cat != "dsn_invalid" && cat != "usage" && cat != "lock" && !refusedEarly {
			if _, err := os.Stat(lockSidecar(dbPath)); err != nil {
				res.Invariants["files.sidecar"] = "no lock sidecar after " + op
			}
		}
	}
	if dsnErr != nil {
		return
	}
	dir := filepath.Dir(dbPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	allowed := map[string]bool{}
	for _, p := range []string{dbPath, resolveDBPath(dbPath)} {
		if filepath.Dir(p) != dir && filepath.Dir(p) != resolveDir(dir) {
			continue
		}
		b := filepath.Base(p)
		for _, n := range []string{b, b + sqlite.LockSuffix, b + "-journal", b + "-wal", b + "-shm"} {
			allowed[n] = true
		}
	}
	var stray []string
	for _, e := range entries {
		n := e.Name()
		if allowed[n] {
			continue
		}
		rel := r.rel(filepath.Join(dir, n))
		if r.written[rel] {
			continue
		}
		if _, ok := before[rel]; ok {
			continue
		}
		stray = append(stray, n)
	}
	if len(stray) > 0 {
		sort.Strings(stray)
		res.Invariants["files.stray"] = strings.Join(stray, ", ")
	}
}

// rel returns p relative to the case root (in any of its spellings),
// or p itself when it is outside.
func (r *sideRunner) rel(p string) string {
	for _, root := range r.roots {
		if rel, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return p
}

// execSQL runs SQL out of band through the harness's own connection:
// the case's normalized DSN (foreign keys on), no transaction added.
func (r *sideRunner) execSQL(ctx context.Context, q string) error {
	normalized, err := sqlite.NormalizeDSN(r.c.EffectiveDSN(), r.root)
	if err != nil {
		return err
	}
	db, err := sqlite.Open(ctx, normalized, true)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, q)
	return err
}

// holdLock starts the lockholder on the case database and returns once
// it holds the lock.
func (r *sideRunner) holdLock(ctx context.Context, ms int, releaseAfterNext bool) error {
	if r.cfg.Lockholder == "" {
		return errors.New("no lockholder binary configured")
	}
	path, err := dbLocation(r.c.EffectiveDSN(), r.root)
	if err != nil {
		return err
	}
	cmd, err := StartLockholder(ctx, r.cfg.Lockholder, path, ms)
	if err != nil {
		return err
	}
	r.holders = append(r.holders, cmd)
	if releaseAfterNext {
		r.release = append(r.release, cmd)
	}
	return nil
}

// StartLockholder runs `lockholder <path> <ms>` and waits for it to
// print "held". The caller waits for (or kills) the returned command.
func StartLockholder(ctx context.Context, bin, path string, ms int) (*exec.Cmd, error) {
	cmd := exec.Command(bin, path, strconv.Itoa(ms))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(stdout).ReadString('\n')
		line <- s
		_, _ = io.Copy(io.Discard, stdout)
	}()
	select {
	case s := <-line:
		if strings.TrimSpace(s) != "held" {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, fmt.Errorf("lockholder printed %q, want held", s)
		}
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("lockholder did not take the lock within 60s")
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, ctx.Err()
	}
	return cmd, nil
}

func (r *sideRunner) stopHolders() {
	for _, h := range r.holders {
		done := make(chan struct{})
		go func() { _ = h.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Minute):
			_ = h.Process.Kill()
			<-done
		}
	}
	r.holders = nil
}

func (r *sideRunner) concurrentUp(ctx context.Context, s *Step, res *StepResult) error {
	type one struct {
		o     Outcome
		which string
	}
	outs := make([]one, s.N)
	var wg sync.WaitGroup
	for i := 0; i < s.N; i++ {
		e, which := r.pick(s)
		if s.Engine == "ab" && r.cfg.Mixed && r.name != "A" {
			if i%2 == 0 {
				e, which = r.cfg.A, "a"
			} else {
				e, which = r.cfg.B, "b"
			}
		}
		wg.Add(1)
		go func(i int, e Engine, which string) {
			defer wg.Done()
			outs[i] = one{e.Run(ctx, Invocation{Args: r.engineArgs("up", s), Dir: r.root}), which}
		}(i, e, which)
	}
	wg.Wait()
	total := 0
	allOK := true
	var procs []string
	res.Invariants = map[string]string{}
	var engines []string
	for i, o := range outs {
		var sub StepResult
		r.fillEngineResult(&sub, "up", o.o, false)
		for k, v := range sub.Invariants {
			res.Invariants[fmt.Sprintf("%s[%d]", k, i)] = v
		}
		procs = append(procs, canonical(sub.Process))
		engines = append(engines, o.which)
		obj, _ := sub.JSON.(map[string]any)
		if ok, _ := obj["ok"].(bool); !ok {
			allOK = false
		}
		if applied, ok := obj["applied"].([]any); ok {
			total += len(applied)
		}
		res.Stdout += string(o.o.Stdout)
	}
	sort.Strings(procs)
	res.Engine = strings.Join(engines, "")
	res.Process = procs
	res.JSON = map[string]any{"total_applied": total, "all_ok": allOK}
	return nil
}

// lockSidecar is the sidecar of contract 5.8 for a database path.
func lockSidecar(dbPath string) string { return sqlite.LockPath(resolveDBPath(dbPath)) }

// resolveDBPath resolves a database path as contract 5.8 does for the
// lock: symlinks in the whole path; failing that (the file does not
// exist yet) a dangling symlink chain followed by hand (at most 40
// hops, relative targets joined to the link's directory); failing that
// the directory only; failing that the path unchanged.
func resolveDBPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	cur := p
	for hop := 0; hop < 40; hop++ {
		target, err := os.Readlink(cur)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(cur), target)
		}
		cur = target
		if _, err := os.Lstat(cur); err != nil {
			if dir, err := filepath.EvalSymlinks(filepath.Dir(cur)); err == nil {
				return filepath.Join(dir, filepath.Base(cur))
			}
			return cur
		}
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(dir, filepath.Base(p))
	}
	return p
}

// resolveDir resolves symlinks in a directory path (unchanged on error).
func resolveDir(d string) string {
	if r, err := filepath.EvalSymlinks(d); err == nil {
		return r
	}
	return d
}

// sqliteSidecarFile reports SQLite's own files next to a database:
// reading a WAL database creates -wal and -shm, and a reader rolls back
// (removes) a hot -journal.
func sqliteSidecarFile(p string) bool {
	return strings.HasSuffix(p, "-journal") || strings.HasSuffix(p, "-wal") || strings.HasSuffix(p, "-shm")
}
