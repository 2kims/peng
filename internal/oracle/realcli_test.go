//go:build pengoracle

package oracle

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestOracle_MatchesRealCLI(t *testing.T) { testMatchesRealCLI(t) }

var (
	pengOnce sync.Once
	pengBin  string
	pengErr  error
	pengOut  []byte
)

// realPeng builds the real peng CLI (cmd/peng) once per test process.
func realPeng(t *testing.T) string {
	t.Helper()
	pengOnce.Do(func() {
		goBin, err := exec.LookPath("go")
		if err != nil {
			pengErr = err
			return
		}
		dir, err := os.MkdirTemp("", "pengoracle-cli-")
		if err != nil {
			pengErr = err
			return
		}
		pengBin = filepath.Join(dir, "peng")
		if runtime.GOOS == "windows" {
			pengBin += ".exe"
		}
		cmd := exec.Command(goBin, "build", "-o", pengBin, "github.com/2kims/peng/cmd/peng")
		pengOut, pengErr = cmd.CombinedOutput()
	})
	if pengErr != nil {
		t.Fatalf("build peng: %v\n%s", pengErr, pengOut)
	}
	return pengBin
}

// cliProject is a peng project for the real CLI whose migrations_dir is
// another project's (absolute) migrations dir, so file labels in
// messages are the same for both engines; each has its own database.
type cliProject struct {
	t    *testing.T
	root string
}

func newCLIProject(t *testing.T, migDir string) *cliProject {
	t.Helper()
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	if err := os.MkdirAll(filepath.Join(root, ".peng"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "dialect: sqlite\ndatabase_url: " + testDSN + "\nmigrations_dir: " + migDir + "\n"
	if err := os.WriteFile(filepath.Join(root, ".peng", "peng.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return &cliProject{t: t, root: root}
}

// run runs `peng <cmd> --json` and returns the decoded stdout (nil when
// stdout is empty), the error text from stderr ("Error: ..."), and the
// exit status.
func (c *cliProject) run(cmd string) (map[string]any, string, int) {
	c.t.Helper()
	ex := exec.Command(realPeng(c.t), cmd, "--json")
	ex.Dir = c.root
	var stdout, stderr bytes.Buffer
	ex.Stdout, ex.Stderr = &stdout, &stderr
	err := ex.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		c.t.Fatalf("peng %s: %v", cmd, err)
	}
	var obj map[string]any
	if stdout.Len() > 0 {
		if err := json.Unmarshal(stdout.Bytes(), &obj); err != nil {
			c.t.Fatalf("peng %s --json: stdout is not JSON: %v\n%s", cmd, err, stdout.String())
		}
	}
	msg := strings.TrimSuffix(strings.TrimPrefix(stderr.String(), "Error: "), "\n")
	return obj, msg, code
}

func testMatchesRealCLI(t *testing.T) {
	p := newProject(t) // the oracle's project; its m/ is shared
	c := newCLIProject(t, p.dir)
	cliDB := func(q string) {
		t.Helper()
		(&project{t: t, root: c.root, dir: p.dir}).exec(q)
	}

	// compare runs one command through both engines.
	compare := func(step, cmd string, wantExit int) {
		t.Helper()
		obj, stderrMsg, code := c.run(cmd)
		r := p.run(cmd)
		if r.exit != wantExit {
			t.Errorf("%s: oracle exit %d, want %d\n%s", step, r.exit, wantExit, r.raw)
		}
		if code != r.exit {
			t.Errorf("%s: peng exit %d, oracle exit %d\npeng: %v %s\noracle: %s", step, code, r.exit, obj, stderrMsg, r.raw)
		}
		// The CLI's error text: the JSON "error" for up/down, stderr
		// for status/drift (which print no JSON on failure).
		cliErr := stderrMsg
		if obj != nil {
			cliErr, _ = obj["error"].(string)
		}
		if cliErr != r.message() {
			t.Errorf("%s: error strings differ\npeng:   %q\noracle: %q", step, cliErr, r.message())
		}
		switch cmd {
		case "up":
			if obj == nil {
				t.Errorf("%s: peng up printed no JSON", step)
				return
			}
			if g, w := ids(t, r.obj["applied"]), ids(t, obj["applied"]); strings.Join(g, ",") != strings.Join(w, ",") {
				t.Errorf("%s: applied: oracle %v, peng %v", step, g, w)
			}
		case "down":
			if obj == nil {
				t.Errorf("%s: peng down printed no JSON", step)
				return
			}
			if g, w := normJSON(t, r.obj["reverted"]), normJSON(t, obj["reverted"]); !bytes.Equal(g, w) {
				t.Errorf("%s: reverted: oracle %s, peng %s", step, g, w)
			}
		case "status":
			if r.exit != ExitOK {
				return
			}
			var want, got []string
			for _, e := range obj["migrations"].([]any) {
				m := e.(map[string]any)
				want = append(want, statusKey(m))
			}
			for _, e := range r.obj["migrations"].([]any) {
				got = append(got, statusKey(e.(map[string]any)))
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("%s: status rows differ\npeng:\n%s\noracle:\n%s", step, strings.Join(want, "\n"), strings.Join(got, "\n"))
			}
			if len(want) == 0 {
				t.Errorf("%s: no status rows to compare", step)
			}
		}
	}

	p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n", "DROP TABLE a;\n")
	p.mig("2", "b", "CREATE TABLE b (x INTEGER);\n", "DROP TABLE b;\n")
	p.mig("3", "c", "INSERT INTO nope VALUES (1);\n", "DROP TABLE c;\n")
	compare("status on a missing database", "status", ExitOK)
	compare("up with a failing third", "up", ExitFail)
	compare("status after partial up", "status", ExitOK)
	p.write("3_c.up.sql", "CREATE TABLE c (x INTEGER);\n")
	compare("up the rest", "up", ExitOK)
	compare("up with nothing pending", "up", ExitOK)
	p.write("1_a.up.sql", "CREATE TABLE a (x INTEGER); -- edited\n")
	compare("status with checksum_changed", "status", ExitOK)
	compare("down", "down", ExitOK)
	compare("down again", "down", ExitOK)
	p.mig("0", "z", "SELECT 1;\n", "SELECT 1;\n")
	compare("status with out_of_order", "status", ExitOK)
	compare("up refuses out of order", "up", ExitFail)
	p.remove("0_z.up.sql")
	compare("up with a missing up file", "up", ExitFail)
	compare("status with a missing up file", "status", ExitFail)
	p.remove("0_z.down.sql")

	for _, body := range []struct{ step, up string }{
		{"validation", "CREATE TABLE d (x INTEGER);\nCOMMIT;\n"},
		{"validation pragma", "PRAGMA main.foreign_keys = OFF;\n"},
		{"unterminated", "SELECT \"x;\n"},
		{"empty", "-- todo\n"},
		{"directive", "-- peng:foreign_keys of\nSELECT 1;\n"},
		{"directive not first", "SELECT 1;\n-- peng:foreign_keys off\n"},
		{"fk violation", "-- peng:foreign_keys off\nCREATE TABLE fp (id INTEGER PRIMARY KEY);\nCREATE TABLE fc (pid INTEGER REFERENCES fp(id));\nINSERT INTO fc VALUES (1), (1), ('x'), (2), (3), (4), (5);\n"},
		{"sql", "CREATE TABLE a (x INTEGER);\n"},
		{"deferred fk at commit", "PRAGMA defer_foreign_keys = ON;\nCREATE TABLE dp (id INTEGER PRIMARY KEY);\nCREATE TABLE dc (pid INTEGER REFERENCES dp(id));\nINSERT INTO dc VALUES (7);\n"},
	} {
		p.mig("4", "d", body.up, "SELECT 1;\n")
		compare(body.step, "up", ExitFail)
	}
	p.write("4_d.up.sql", "CREATE TABLE d (x INTEGER);\n")
	p.write("4_d.down.sql", "DROP TABLE nope;\n")
	compare("up before failing down", "up", ExitOK)
	compare("failing down", "down", ExitFail)
	p.remove("4_d.up.sql")
	p.remove("4_d.down.sql")
	compare("down with missing files", "down", ExitFail)
	p.mig("5", "e", "SELECT 1;\n", "SELECT 1;\n")
	p.mig("5", "f", "SELECT 1;\n", "SELECT 1;\n")
	compare("shared version", "up", ExitFail)
	p.remove("5_e.up.sql")
	p.remove("5_e.down.sql")
	p.remove("5_f.up.sql")
	p.remove("5_f.down.sql")

	p.exec("UPDATE peng_migrations SET applied_at = 'soon' WHERE version = '1'")
	cliDB("UPDATE peng_migrations SET applied_at = 'soon' WHERE version = '1'")
	compare("unparseable applied_at in status", "status", ExitFail)
	compare("unparseable applied_at in up", "up", ExitFail)
	p.exec("UPDATE peng_migrations SET applied_at = '2026-01-02 03:04' WHERE version = '1'")
	cliDB("UPDATE peng_migrations SET applied_at = '2026-01-02 03:04' WHERE version = '1'")
	compare("status after repair", "status", ExitOK)
}

// statusKey is the compared part of a status row.
func statusKey(m map[string]any) string {
	b, _ := json.Marshal([]any{m["version"], m["name"], m["applied"], m["checksum_changed"] == true, m["out_of_order"] == true})
	return string(b)
}
