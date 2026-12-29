//go:build pengoracle

package corpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/2kims/peng/sqlite"
)

// RunScenario runs one scenario in a fresh case root. Engine steps and
// assertions add their results to the digest list; a failed
// expectation does not stop the scenario, a failed runner-side step
// does (corpus/README.md, runner rules).
func (r *Runner) RunScenario(ctx context.Context, sc Scenario) (res CaseResult) {
	res = CaseResult{Kind: "scenario", ID: sc.ID}
	internal := false
	defer func() { res.finish(internal) }()

	root, cleanup, err := r.newRoot("scenario")
	if err != nil {
		res.fail("create case root: %v", err)
		return res
	}
	defer cleanup()
	s := &scenarioRun{r: r, sc: sc, root: root, roots: Roots(root)}
	defer s.releaseLocks()

	checked := 0
	for i, st := range sc.Steps {
		op := st["op"].(string)
		step := fmt.Sprintf("step %d (%s)", i+1, op)
		switch op {
		case "write", "delete", "mkdir", "symlink", "chmod":
			if err := fileStep(root, st); err != nil {
				res.fail("%s: %v", step, err)
				return res
			}
		case "exec_sql":
			if err := s.execSQL(ctx, mustB64(st["sql_b64"].(string))); err != nil {
				res.fail("%s: %v", step, err)
				return res
			}
		case "hold_lock":
			ms, _ := st["ms"].(json.Number).Int64()
			if err := s.holdLock(ctx, time.Duration(ms)*time.Millisecond); err != nil {
				res.fail("%s: %v", step, err)
				return res
			}
		case "up", "down", "status", "drift":
			checked++
			args := []string{op, "--dsn", sc.DSN, "--dir", sc.Dir, "--base-dir", root}
			if o, ok := st["out_of_order"].(string); ok {
				args = append(args, "--out-of-order", o)
			}
			args = append(args, guardFlags(st)...)
			out, err := r.Engine.Command(ctx, args, root)
			if err != nil {
				res.fail("%s: %v", step, err)
				return res
			}
			if isInternal(out.JSON) {
				internal = true
			}
			projected := Project(out.JSON, s.roots, r.windows())
			res.Results = append(res.Results, projected)
			for _, f := range checkEngineStep(op, ProjectExpect(st["expect"], r.windows()).(map[string]any), out, projected) {
				res.fail("%s: %s", step, f)
			}
		case "adopt":
			checked++
			args := []string{op, "--dsn", sc.DSN, "--dir", sc.Dir, "--base-dir", root}
			if st["from_user_version"] == true {
				args = append(args, "--from-user-version")
			}
			if v, ok := st["through"].(string); ok {
				args = append(args, "--through", v)
			}
			out, err := r.Engine.Command(ctx, args, root)
			if err != nil {
				res.fail("%s: %v", step, err)
				return res
			}
			if isInternal(out.JSON) {
				internal = true
			}
			projected := Project(out.JSON, s.roots, r.windows())
			res.Results = append(res.Results, projected)
			for _, f := range checkEngineStep(op, ProjectExpect(st["expect"], r.windows()).(map[string]any), out, projected) {
				res.fail("%s: %s", step, f)
			}
		case "concurrent_up":
			checked++
			n, _ := st["n"].(json.Number).Int64()
			want, _ := st["expect_total_applied"].(json.Number).Int64()
			pass, isInt, why := s.concurrentUp(ctx, int(n), want)
			internal = internal || isInt
			res.Results = append(res.Results, map[string]any{"assert": "concurrent_up", "pass": pass})
			if !pass {
				res.fail("%s: %s", step, why)
			}
		case "assert":
			checked++
			field, pass, why := s.assert(ctx, st)
			res.Results = append(res.Results, map[string]any{"assert": field, "pass": pass})
			if !pass {
				res.fail("%s %s: %s", step, field, why)
			}
		default:
			res.fail("%s: unknown op", step)
			return res
		}
	}
	if checked == 0 {
		res.fail("the scenario has no engine step or assertion (corpus/README.md, runner rules)")
	}
	return res
}

// guardFlags returns the flags of an engine step's opt-in fields, in
// this order: the switches require_dir, atomic, exit_code, dev and
// require_order (each true), then newer and checksum_changed (error or warn). The scenario
// schema says which op takes which field.
func guardFlags(st map[string]any) []string {
	var flags []string
	for _, f := range [][2]string{{"require_dir", "--require-dir"}, {"atomic", "--atomic"}, {"exit_code", "--exit-code"}, {"dev", "--dev"}, {"require_order", "--require-order"}} {
		if v, _ := st[f[0]].(bool); v {
			flags = append(flags, f[1])
		}
	}
	for _, f := range [][2]string{{"newer", "--newer"}, {"checksum_changed", "--checksum-changed"}} {
		if v, ok := st[f[0]].(string); ok {
			flags = append(flags, f[1], v)
		}
	}
	return flags
}

// checkEngineStep checks an engine step's envelope, exit status and
// expectation.
func checkEngineStep(op string, expect map[string]any, out CommandResult, projected any) []string {
	var fails []string
	if !Equal(out.JSON["schema"], json.Number("1")) {
		fails = append(fails, fmt.Sprintf("envelope schema is %s, want 1", show(out.JSON["schema"])))
	}
	if out.JSON["command"] != op {
		fails = append(fails, fmt.Sprintf("envelope command is %s, want %q", show(out.JSON["command"]), op))
	}
	e := make(map[string]any, len(expect))
	for k, v := range expect {
		e[k] = v
	}
	wantExit := -1
	if x, ok := e["exit"]; ok {
		delete(e, "exit")
		n, err := x.(json.Number).Int64()
		if err != nil {
			fails = append(fails, fmt.Sprintf("bad expect.exit %v", x))
		}
		wantExit = int(n)
	}
	ok, hasOK := e["ok"].(bool)
	if !hasOK {
		fails = append(fails, "expect has no \"ok\" (corpus/README.md, runner rules)")
	} else if wantExit < 0 {
		wantExit = 1
		if ok {
			wantExit = 0
		}
	}
	if wantExit >= 0 && out.Exit != wantExit {
		fails = append(fails, fmt.Sprintf("exit status %d, want %d", out.Exit, wantExit))
	}
	if err := SubsetMatch(e, projected); err != nil {
		fails = append(fails, fmt.Sprintf("%v (actual %s)", err, show(projected)))
	}
	return fails
}

// scenarioRun is the state of one running scenario.
type scenarioRun struct {
	r     *Runner
	sc    Scenario
	root  string
	roots []string
	locks sync.WaitGroup
}

// database returns the scenario DSN normalized against the case root
// and the database file's path.
func (s *scenarioRun) database() (dsn, path string, err error) {
	dsn, err = sqlite.NormalizeDSN(s.sc.DSN, s.root)
	if err != nil {
		return "", "", err
	}
	path, err = sqlite.Path(dsn)
	return dsn, path, err
}

// execSQL runs sql on one connection of the database, creating the file
// but not its directory; the DSN turns foreign keys on and no
// transaction is added.
func (s *scenarioRun) execSQL(ctx context.Context, body []byte) error {
	dsn, _, err := s.database()
	if err != nil {
		return err
	}
	db, err := sql.Open(sqlite.DriverName, dsn+"&mode=rwc")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, string(body))
	return err
}

// holdLock takes the engine's cross-process lock on the database and
// releases it after d, in the background.
func (s *scenarioRun) holdLock(ctx context.Context, d time.Duration) error {
	_, path, err := s.database()
	if err != nil {
		return err
	}
	lock, err := sqlite.AcquireLock(ctx, path)
	if err != nil {
		return err
	}
	s.locks.Add(1)
	go func() {
		defer s.locks.Done()
		time.Sleep(d)
		_ = lock.Release()
	}()
	return nil
}

func (s *scenarioRun) releaseLocks() { s.locks.Wait() }

// concurrentUp runs `up` from n processes at once.
func (s *scenarioRun) concurrentUp(ctx context.Context, n int, want int64) (pass, internal bool, why string) {
	type outcome struct {
		res CommandResult
		err error
	}
	outs := make([]outcome, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range outs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			outs[i].res, outs[i].err = s.r.Engine.Command(ctx,
				[]string{"up", "--dsn", s.sc.DSN, "--dir", s.sc.Dir, "--base-dir", s.root}, s.root)
		}()
	}
	close(start)
	wg.Wait()
	var total int64
	var fails []string
	for i, o := range outs {
		if o.err != nil {
			fails = append(fails, fmt.Sprintf("process %d: %v", i, o.err))
			continue
		}
		if isInternal(o.res.JSON) {
			internal = true
		}
		if o.res.Exit != 0 {
			fails = append(fails, fmt.Sprintf("process %d: exit %d: %s", i, o.res.Exit, show(o.res.JSON)))
		}
		if a, ok := o.res.JSON["applied"].([]any); ok {
			total += int64(len(a))
		}
	}
	if total != want {
		fails = append(fails, fmt.Sprintf("%d migrations applied in total, want %d", total, want))
	}
	if len(fails) > 0 {
		return false, internal, fmt.Sprint(fails)
	}
	return true, internal, ""
}

// assertionFields are the assertion keys of a scenario assert step.
var assertionFields = []string{"table_exists", "table_absent", "query_int", "bookkeeping_rows", "database_absent", "file_exists", "foreign_keys_on_next_connection"}

// assert evaluates an assert step. The database is opened read-only and
// never created: when it does not exist, table_absent and
// database_absent pass and the other database assertions fail.
func (s *scenarioRun) assert(ctx context.Context, st map[string]any) (field string, pass bool, why string) {
	for _, f := range assertionFields {
		if _, ok := st[f]; ok {
			field = f
		}
	}
	value := st[field]
	if field == "file_exists" {
		_, err := os.Lstat(filepath.Join(s.root, filepath.FromSlash(value.(string))))
		if err != nil {
			return field, false, err.Error()
		}
		return field, true, ""
	}
	dsn, path, err := s.database()
	if err != nil {
		return field, false, err.Error()
	}
	// A path through a regular file (ENOTDIR) names no database either.
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		switch field {
		case "table_absent", "database_absent":
			return field, true, ""
		}
		return field, false, "the database file does not exist"
	} else if err != nil {
		return field, false, err.Error()
	}
	if field == "database_absent" {
		return field, false, "the database file exists"
	}
	db, err := sql.Open(sqlite.DriverName, dsn+"&mode=ro")
	if err != nil {
		return field, false, err.Error()
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	switch field {
	case "table_exists", "table_absent":
		var n int64
		err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM main.sqlite_schema WHERE type = 'table' AND name = ?", value).Scan(&n)
		if err != nil {
			return field, false, err.Error()
		}
		if (n > 0) != (field == "table_exists") {
			return field, false, fmt.Sprintf("table %v: %d in sqlite_schema", value, n)
		}
		return field, true, ""
	case "query_int":
		q := value.(map[string]any)
		want, _ := q["equals"].(json.Number).Int64()
		got, err := queryInt(ctx, db, string(mustB64(q["sql_b64"].(string))))
		if err != nil {
			return field, false, err.Error()
		}
		if got != want {
			return field, false, fmt.Sprintf("got %d, want %d", got, want)
		}
		return field, true, ""
	case "bookkeeping_rows":
		got, err := bookkeepingRows(ctx, db)
		if err != nil {
			return field, false, err.Error()
		}
		want := append([]any{}, value.([]any)...)
		if !Equal(got, want) {
			return field, false, fmt.Sprintf("got %s, want %s", show(got), show(want))
		}
		return field, true, ""
	case "foreign_keys_on_next_connection":
		got, err := queryInt(ctx, db, "PRAGMA foreign_keys")
		if err != nil {
			return field, false, err.Error()
		}
		if got != 1 {
			return field, false, fmt.Sprintf("PRAGMA foreign_keys = %d", got)
		}
		return field, true, ""
	}
	return field, false, "unknown assertion"
}

// queryInt runs a query that must return exactly one row with one
// integer column.
func queryInt(ctx context.Context, db *sql.DB, q string) (int64, error) {
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	if len(cols) != 1 {
		return 0, fmt.Errorf("query returns %d columns, want 1", len(cols))
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, err
		}
		return 0, fmt.Errorf("query returns no row")
	}
	var v any
	if err := rows.Scan(&v); err != nil {
		return 0, err
	}
	if rows.Next() {
		return 0, fmt.Errorf("query returns more than one row")
	}
	n, ok := v.(int64)
	if !ok {
		return 0, fmt.Errorf("query returns %T %v, want an integer", v, v)
	}
	return n, rows.Err()
}

func bookkeepingRows(ctx context.Context, db *sql.DB) ([]any, error) {
	rows, err := db.QueryContext(ctx, "SELECT version, name, checksum FROM main.peng_migrations ORDER BY version")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []any{}
	for rows.Next() {
		var v, n, c string
		if err := rows.Scan(&v, &n, &c); err != nil {
			return nil, err
		}
		out = append(out, []any{v, n, c})
	}
	return out, rows.Err()
}
