//go:build pengoracle

package difftest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/2kims/peng/sqlite"
)

// The probe migrations, applied with one `up` after a case's final
// snapshot (plan 5.1, "connection state"). Their versions sort after
// any version a case uses, so they are never out of order.
//
//  1. An FK-off migration: the engine must turn foreign keys off for it
//     and back on afterwards.
//  2. A migration that copies the connection pragmas it sees into
//     difftest_probe.
//  3. A migration that fails (NOT NULL) if foreign keys were left off
//     for the next migration.
var probeMigrations = []struct{ name, up, down string }{
	{
		"99999999999999999990_difftest_probe_fk_off",
		"-- peng:foreign_keys off\nSELECT 1;\n",
		"SELECT 1;\n",
	},
	{
		"99999999999999999991_difftest_probe_pragmas",
		"CREATE TABLE difftest_probe (name TEXT NOT NULL, value);\n" +
			"INSERT INTO difftest_probe SELECT 'foreign_keys', foreign_keys FROM pragma_foreign_keys;\n" +
			"INSERT INTO difftest_probe SELECT 'recursive_triggers', recursive_triggers FROM pragma_recursive_triggers;\n" +
			"INSERT INTO difftest_probe SELECT 'trusted_schema', trusted_schema FROM pragma_trusted_schema;\n" +
			"INSERT INTO difftest_probe SELECT 'legacy_alter_table', legacy_alter_table FROM pragma_legacy_alter_table;\n" +
			"INSERT INTO difftest_probe SELECT 'synchronous', synchronous FROM pragma_synchronous;\n",
		"DROP TABLE difftest_probe;\n",
	},
	{
		"99999999999999999992_difftest_probe_fk_restored",
		"CREATE TABLE difftest_probe_fk (fk_on INTEGER NOT NULL);\n" +
			"INSERT INTO difftest_probe_fk SELECT CASE foreign_keys WHEN 1 THEN 1 END FROM pragma_foreign_keys;\n",
		"DROP TABLE difftest_probe_fk;\n",
	},
}

// ProbeResult is the connection state the probe migrations recorded.
type ProbeResult struct {
	Process    any
	JSON       any
	Invariants map[string]string
	// Rows are the difftest_probe tables' rows (or why they could not
	// be read).
	Rows map[string][]string
}

func (r *sideRunner) runProbe(ctx context.Context, e Engine) (*ProbeResult, error) {
	dir := r.abs(probeDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for _, m := range probeMigrations {
		if err := os.WriteFile(filepath.Join(dir, m.name+".up.sql"), []byte(m.up), 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, m.name+".down.sql"), []byte(m.down), 0o644); err != nil {
			return nil, err
		}
	}
	args := []string{"up", "--dsn", r.c.EffectiveDSN(), "--dir", probeDir, "--base-dir", r.root}
	o := e.Run(ctx, Invocation{Args: args, Dir: r.root})
	var sr StepResult
	r.fillEngineResult(&sr, "up", o, false)
	p := &ProbeResult{Process: sr.Process, JSON: sr.JSON, Invariants: sr.Invariants, Rows: map[string][]string{}}
	path, err := dbLocation(r.c.EffectiveDSN(), r.root)
	if err != nil {
		return p, nil
	}
	if _, err := os.Stat(path); err != nil {
		return p, nil
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := openReadOnly(rctx, path)
	if err != nil {
		p.Rows["<open>"] = []string{err.Error()}
		return p, nil
	}
	defer func() { _ = db.Close() }()
	for _, t := range []string{"difftest_probe", "difftest_probe_fk"} {
		rows, err := dumpTable(rctx, db, t)
		if err != nil {
			rows = []string{"<absent>"}
		}
		p.Rows[t] = rows
	}
	return p, nil
}

// evalAssert evaluates a corpus assertion on this side. The result is
// compared between sides like {"assert": field, "pass": bool} of the
// corpus digest, plus the observed value.
func (r *sideRunner) evalAssert(ctx context.Context, s *Step) (map[string]any, error) {
	field := s.AssertField()
	out := map[string]any{"assert": field}
	path, dsnErr := dbLocation(r.c.EffectiveDSN(), r.root)
	exists := false
	if dsnErr == nil {
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
			exists = true
		}
	}
	withDB := func(fn func(db *sql.DB) error) error {
		if !exists {
			return errors.New("database absent")
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		db, err := openReadOnly(cctx, path)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		return fn(db)
	}
	tableExists := func(name string) (bool, error) {
		found := false
		err := withDB(func(db *sql.DB) error {
			var n int
			err := db.QueryRowContext(ctx, `SELECT count(*) FROM main.sqlite_schema WHERE type = 'table' AND name = ?`, name).Scan(&n)
			found = n > 0
			return err
		})
		if !exists {
			return false, nil
		}
		return found, err
	}
	switch field {
	case "table_exists", "table_absent":
		name := ""
		if s.TableExists != nil {
			name = *s.TableExists
		} else {
			name = *s.TableAbsent
		}
		found, err := tableExists(name)
		if err != nil {
			out["error"] = err.Error()
		}
		out["value"] = found
		out["pass"] = err == nil && found == (field == "table_exists")
	case "query_int":
		q, err := base64Decode(s.QueryInt.SQLB64)
		if err != nil {
			return nil, err
		}
		var v int64
		err = withDB(func(db *sql.DB) error { return db.QueryRowContext(ctx, q).Scan(&v) })
		if err != nil {
			out["error"] = err.Error()
		} else {
			out["value"] = v
		}
		out["pass"] = err == nil && v == s.QueryInt.Equals
	case "bookkeeping_rows":
		var got [][]string
		err := withDB(func(db *sql.DB) error {
			rows, err := db.QueryContext(ctx, `SELECT version, name, checksum FROM main.peng_migrations ORDER BY version`)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var a, b, c string
				if err := rows.Scan(&a, &b, &c); err != nil {
					return err
				}
				got = append(got, []string{a, b, c})
			}
			return rows.Err()
		})
		if err != nil {
			out["error"] = err.Error()
		}
		out["value"] = canonical(got)
		out["pass"] = err == nil && canonical(got) == canonical(*s.BookkeepingRows)
	case "database_absent":
		out["value"] = !exists
		out["pass"] = !exists
	case "file_exists":
		_, err := os.Lstat(r.abs(*s.FileExists))
		out["value"] = err == nil
		out["pass"] = err == nil
	case "foreign_keys_on_next_connection":
		normalized, err := sqlite.NormalizeDSN(r.c.EffectiveDSN(), r.root)
		v := int64(-1)
		if err == nil {
			var db *sql.DB
			db, err = sqlite.Open(ctx, normalized, false)
			if err == nil {
				err = db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&v)
				_ = db.Close()
			}
		}
		if err != nil {
			out["error"] = r.roots.Replace(err.Error())
		}
		out["value"] = v
		out["pass"] = err == nil && v == 1
	default:
		return nil, fmt.Errorf("unknown assertion %q", field)
	}
	if e, ok := out["error"].(string); ok {
		out["error"] = r.roots.Replace(strings.TrimSpace(e))
	}
	return out, nil
}
