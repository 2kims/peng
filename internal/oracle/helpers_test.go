//go:build pengoracle

package oracle

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/2kims/peng/sqlite"
)

// record keeps every result the tests produce, so TestOracle_SchemaValid
// and TestOracle_NoInternalCategory can check all of them.
type record struct {
	kind string // "cli" (a command's object), "vector" (a vectors response), "error" (a bare error object)
	raw  []byte
	what string
}

var (
	recMu    sync.Mutex
	recorded []record
)

func keep(kind, what string, raw []byte) {
	recMu.Lock()
	defer recMu.Unlock()
	recorded = append(recorded, record{kind, append([]byte(nil), raw...), what})
}

func takeRecorded() []record {
	recMu.Lock()
	defer recMu.Unlock()
	out := recorded
	recorded = nil
	return out
}

// keepError records a classified error that did not go through Run.
func keepError(t *testing.T, what string, e Error) {
	t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	keep("error", what, raw)
}

// res is one oracle run.
type res struct {
	exit int
	raw  string
	obj  map[string]any
}

// errObj returns the result's error object, or nil.
func (r res) errObj() map[string]any {
	e, _ := r.obj["error"].(map[string]any)
	return e
}

func (r res) category() string {
	if e := r.errObj(); e != nil {
		s, _ := e["category"].(string)
		return s
	}
	return ""
}

func (r res) message() string {
	if e := r.errObj(); e != nil {
		s, _ := e["message"].(string)
		return s
	}
	return ""
}

// run runs the oracle CLI in process with a background context.
func run(t *testing.T, args ...string) res {
	t.Helper()
	return runCtx(t, context.Background(), args...)
}

func runCtx(t *testing.T, ctx context.Context, args ...string) res {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := RunContext(ctx, args, strings.NewReader(""), &stdout, &stderr)
	out := stdout.String()
	keep("cli", strings.Join(args, " "), stdout.Bytes())
	if !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") != 1 {
		t.Fatalf("%v: stdout is not one line of JSON: %q (stderr %q)", args, out, stderr.String())
	}
	var obj map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &obj); err != nil {
		t.Fatalf("%v: stdout is not JSON: %v\n%s", args, err, out)
	}
	if ok, _ := obj["ok"].(bool); ok != (code == ExitOK) {
		t.Fatalf("%v: exit %d with ok=%v\n%s", args, code, ok, out)
	}
	return res{exit: code, raw: out, obj: obj}
}

// project is a case root with a migrations dir "m" and a database
// "db/app.db" (relative DSN resolved with --base-dir).
type project struct {
	t    *testing.T
	root string
	dir  string // absolute migrations dir
}

func newProject(t *testing.T) *project {
	t.Helper()
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	dir := filepath.Join(root, "m")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return &project{t: t, root: root, dir: dir}
}

const testDSN = "sqlite:db/app.db"

// args returns the engine flags for a command.
func (p *project) args(cmd string, extra ...string) []string {
	return append([]string{cmd, "--dsn", testDSN, "--dir", p.dir, "--base-dir", p.root}, extra...)
}

func (p *project) run(cmd string, extra ...string) res {
	p.t.Helper()
	return run(p.t, p.args(cmd, extra...)...)
}

func (p *project) write(name, body string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, name), []byte(body), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) remove(name string) {
	p.t.Helper()
	if err := os.Remove(filepath.Join(p.dir, name)); err != nil {
		p.t.Fatal(err)
	}
}

// mig writes a migration pair.
func (p *project) mig(version, name, up, down string) {
	p.t.Helper()
	p.write(version+"_"+name+".up.sql", up)
	p.write(version+"_"+name+".down.sql", down)
}

// label is the engine's label for a migration file.
func (p *project) label(file string) string { return filepath.Join(p.dir, file) }

func (p *project) dbPath() string {
	p.t.Helper()
	dsn, err := sqlite.NormalizeDSN(testDSN, p.root)
	if err != nil {
		p.t.Fatal(err)
	}
	path, err := sqlite.Path(dsn)
	if err != nil {
		p.t.Fatal(err)
	}
	return path
}

// exec runs SQL on the database out of band.
func (p *project) exec(q string) {
	p.t.Helper()
	db, err := sql.Open(sqlite.DriverName, p.dbPath())
	if err != nil {
		p.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(q); err != nil {
		p.t.Fatalf("exec %q: %v", q, err)
	}
}

// ids is the applied list of an up result as "v_n" strings.
func ids(t *testing.T, v any) []string {
	t.Helper()
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("not a list: %#v", v)
	}
	out := []string{}
	for _, e := range list {
		m := e.(map[string]any)
		out = append(out, m["version"].(string)+"_"+m["name"].(string))
	}
	return out
}

func wantIDs(t *testing.T, what string, v any, want ...string) {
	t.Helper()
	got := ids(t, v)
	if want == nil {
		want = []string{}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// wantErr checks an error result's category and fields (a subset).
func wantErr(t *testing.T, r res, category string, fields map[string]any) {
	t.Helper()
	if r.exit != ExitFail {
		t.Errorf("exit = %d, want 1\n%s", r.exit, r.raw)
	}
	checkErrObj(t, r.errObj(), category, fields, r.raw)
}

func checkErrObj(t *testing.T, e map[string]any, category string, fields map[string]any, raw string) {
	t.Helper()
	if e == nil {
		t.Fatalf("no error object in %s", raw)
	}
	if e["category"] != category {
		t.Errorf("category = %v, want %s\n%s", e["category"], category, raw)
	}
	for k, want := range fields {
		got, ok := e[k]
		if !ok {
			t.Errorf("error has no %q, want %v\n%s", k, want, raw)
			continue
		}
		gb, _ := json.Marshal(got)
		wb := normJSON(t, want)
		if !bytes.Equal(gb, wb) {
			t.Errorf("error %s = %s, want %s\n%s", k, gb, wb, raw)
		}
	}
}

// loadSchema compiles rs/schema/peng-migrate.schema.json.
func loadSchema(t *testing.T) *Schema {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "rs", "schema", "peng-migrate.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileSchema(data)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// normJSON encodes v as JSON with object keys sorted, as decoded maps
// encode.
func normJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var a any
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	b, err = json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
