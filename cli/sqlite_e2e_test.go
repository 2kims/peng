package cli

// End-to-end tests of the user-facing SQLite flow. They build the peng
// binary once and drive it as separate processes, the way a user
// would: init, create, up, seed create --go, generate, build, seed
// apply, status, schema dump. `peng build` compiles a real seed-runner,
// so these tests need the Go toolchain, sqlc and the module cache
// (modernc.org/sqlite and its dependencies); they fail, never skip,
// when one is missing.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/2kims/peng/sqlite"
)

var (
	// e2eRepoRoot is the module root, recorded before any test can
	// chdir (withTempProject does).
	e2eRepoRoot string
	// e2eBinDir holds the peng binary; TestMain removes it.
	e2eBinDir string

	e2ePengOnce sync.Once
	e2ePengBin  string
	e2ePengErr  error
)

// TestMain records the repository root and removes the peng binary
// that the SQLite end-to-end tests build. The binary is built once, by
// the first test that needs it, so `go test -run` on other tests does
// not pay for the build.
func TestMain(m *testing.M) {
	if wd, err := os.Getwd(); err == nil {
		e2eRepoRoot = filepath.Dir(wd) // this package is <root>/cli
	}
	code := m.Run()
	if e2eBinDir != "" {
		_ = os.RemoveAll(e2eBinDir)
	}
	os.Exit(code)
}

// pengBinary builds github.com/2kims/peng/cmd/peng once per test
// binary and returns its path.
func pengBinary(t *testing.T) string {
	t.Helper()
	e2ePengOnce.Do(func() {
		dir, err := os.MkdirTemp("", "peng-sqlite-e2e-bin-")
		if err != nil {
			e2ePengErr = err
			return
		}
		e2eBinDir = dir
		bin := filepath.Join(dir, "peng")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", bin, "github.com/2kims/peng/cmd/peng")
		cmd.Dir = e2eRepoRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			e2ePengErr = fmt.Errorf("go build peng: %w\n%s", err, out)
			return
		}
		e2ePengBin = bin
	})
	if e2ePengErr != nil {
		t.Fatal(e2ePengErr)
	}
	return e2ePengBin
}

// requireE2ETools fails the test with a clear message when a tool the
// SQLite Go-seed flow shells out to is missing.
func requireE2ETools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"go", "sqlc"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: the SQLite Go-seed end-to-end tests need it (`peng generate` runs sqlc, `peng build` runs go)", tool)
		}
	}
}

// e2eEnv is the environment for a peng subprocess: the test's own,
// minus anything that could point peng at another database or env
// file, plus extra.
func e2eEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "PENG_DATABASE_URL", "DATABASE_URL", "PENG_DSN", "PENG_ENV":
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

// e2eProject is a project directory and the database it points at.
type e2eProject struct {
	dir   string
	dbURL string // the PENG_DATABASE_URL value
	env   []string
}

func newE2EProject(t *testing.T, dir, dbURL string) *e2eProject {
	t.Helper()
	return &e2eProject{dir: dir, dbURL: dbURL, env: e2eEnv("PENG_DATABASE_URL=" + dbURL)}
}

// run runs the peng binary in the project directory and returns its
// combined output and exit code. It fails the test if peng cannot be
// started or runs for more than three minutes.
func (p *e2eProject) run(t *testing.T, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, pengBinary(t), args...)
	cmd.Dir = p.dir
	cmd.Env = p.env
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("peng %s: timed out after 3m\n%s", strings.Join(args, " "), out)
	}
	if err == nil {
		return string(out), 0
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("peng %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out), ee.ExitCode()
}

// must runs peng and fails the test unless it exits 0.
func (p *e2eProject) must(t *testing.T, args ...string) string {
	t.Helper()
	out, code := p.run(t, args...)
	if code != 0 {
		t.Fatalf("peng %s: exit %d\n%s", strings.Join(args, " "), code, out)
	}
	return out
}

// build runs `peng build`. A failure here is usually the module cache:
// go mod tidy inside .peng/ resolves modernc.org/sqlite and its
// dependencies, from the cache or the network.
func (p *e2eProject) build(t *testing.T) {
	t.Helper()
	out, code := p.run(t, "build")
	if code != 0 {
		t.Fatalf("peng build: exit %d. It compiles the seed-runner with the Go toolchain; "+
			"`go mod tidy` in .peng/ needs modernc.org/sqlite and its dependencies in the module cache "+
			"(GOMODCACHE) or network access to GOPROXY.\n%s", code, out)
	}
	if !strings.Contains(out, "Built") {
		t.Fatalf("peng build: no binary reported:\n%s", out)
	}
}

// db opens the project's database the way peng does (normalized DSN:
// foreign keys on), without creating it.
func (p *e2eProject) db(t *testing.T) *sql.DB {
	t.Helper()
	dsn, err := sqlite.NormalizeDSN(p.dbURL, p.dir)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(context.Background(), dsn, false)
	if err != nil {
		t.Fatalf("open %s: %v", dsn, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func (p *e2eProject) path(rel string) string {
	return filepath.Join(p.dir, filepath.FromSlash(rel))
}

// glob returns the single path under the project matching pattern.
func (p *e2eProject) glob(t *testing.T, pattern string) string {
	t.Helper()
	matches, err := filepath.Glob(p.path(pattern))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("want exactly one match for %s, got %v", pattern, matches)
	}
	return matches[0]
}

func writeE2EFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func mustContain(t *testing.T, what, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("%s: output does not contain %q:\n%s", what, want, out)
		}
	}
}

// waitForNextVersion blocks until `peng create` would stamp a version
// other than prev. Versions have one-second resolution, and two
// migrations created in the same second get the same version.
func waitForNextVersion(prev string) {
	for time.Now().UTC().Format("20060102150405") == prev {
		time.Sleep(50 * time.Millisecond)
	}
}

// newMigratedSQLiteProject runs the scaffold steps a user runs on a
// new SQLite project: `peng init --dialect=sqlite`, two `peng create`
// migrations (widgets, and widget_parts with a foreign key to it), and
// `peng up`.
func newMigratedSQLiteProject(t *testing.T) *e2eProject {
	t.Helper()
	requireE2ETools(t)
	dir := t.TempDir()
	// A Go application's root, so init puts .peng/ here.
	writeE2EFile(t, filepath.Join(dir, "go.mod"), "module example.com/widgets\n\ngo 1.25\n")
	p := newE2EProject(t, dir, "sqlite:app.db")

	out := p.must(t, "init", "--dialect=sqlite")
	mustContain(t, "peng init", out, "Created .peng/peng.yaml", "Created .peng/go.mod")
	mustContain(t, ".peng/peng.yaml", readFile(t, p.path(".peng/peng.yaml")), "dialect: sqlite")
	mustContain(t, ".peng/go.mod", readFile(t, p.path(".peng/go.mod")), "modernc.org/sqlite")

	p.must(t, "create", "create_widgets")
	widgetsUp := p.glob(t, ".peng/migrations/*_create_widgets.up.sql")
	waitForNextVersion(strings.SplitN(filepath.Base(widgetsUp), "_", 2)[0])
	p.must(t, "create", "create_widget_parts")
	partsUp := p.glob(t, ".peng/migrations/*_create_widget_parts.up.sql")

	writeE2EFile(t, widgetsUp, "CREATE TABLE widgets (\n    id   INTEGER PRIMARY KEY,\n    name TEXT NOT NULL UNIQUE\n);\n")
	writeE2EFile(t, strings.Replace(widgetsUp, ".up.sql", ".down.sql", 1), "DROP TABLE widgets;\n")
	writeE2EFile(t, partsUp, "CREATE TABLE widget_parts (\n"+
		"    id        INTEGER PRIMARY KEY,\n"+
		"    widget_id INTEGER NOT NULL REFERENCES widgets (id) ON DELETE CASCADE,\n"+
		"    label     TEXT NOT NULL\n"+
		");\n")
	writeE2EFile(t, strings.Replace(partsUp, ".up.sql", ".down.sql", 1), "DROP TABLE widget_parts;\n")

	out = p.must(t, "up", "--no-preview")
	mustContain(t, "peng up", out, "create_widgets", "create_widget_parts", "Applied 2 migration(s).")
	if _, err := os.Stat(p.path("app.db")); err != nil {
		t.Fatalf("peng up did not create app.db in the project root: %v", err)
	}
	return p
}

// e2eScaffoldGoSeed runs `peng seed create --go name`, replaces the
// package's query.sql and seed.go, and regenerates the sqlc code with
// `peng generate`. It returns the seed's directory.
func e2eScaffoldGoSeed(t *testing.T, p *e2eProject, name, querySQL, seedGo, wantGenerated string) string {
	t.Helper()
	out := p.must(t, "seed", "create", "--go", name)
	mustContain(t, "peng seed create --go", out, "seed.go", "query.sql")
	seedDir := p.glob(t, ".peng/seeds/*_"+name)
	mustContain(t, "scaffolded seed.go", readFile(t, filepath.Join(seedDir, "seed.go")), "func Run(ctx context.Context, db *sql.DB) error")

	writeE2EFile(t, filepath.Join(seedDir, "query.sql"), querySQL)
	writeE2EFile(t, filepath.Join(seedDir, "seed.go"), seedGo)
	p.must(t, "generate")
	mustContain(t, "sqlc-generated query.sql.go", readFile(t, filepath.Join(seedDir, "query.sql.go")), wantGenerated)
	return seedDir
}

func TestSQLiteE2E_InitMigrateGoSeed(t *testing.T) {
	p := newMigratedSQLiteProject(t)

	e2eScaffoldGoSeed(t, p, "add_widget",
		"-- name: CreateWidget :one\nINSERT INTO widgets (name) VALUES (?) RETURNING id, name;\n",
		`package add_widget

import (
	"context"
	"database/sql"
	"fmt"
)

func Run(ctx context.Context, db *sql.DB) error {
	w, err := New(db).CreateWidget(ctx, "from-go-seed")
	if err != nil {
		return err
	}
	if w.ID == 0 {
		return fmt.Errorf("CreateWidget returned no id")
	}
	return nil
}
`, "func (q *Queries) CreateWidget(ctx context.Context, name string)")

	p.build(t)
	out := p.must(t, "seed", "apply", "add_widget")
	mustContain(t, "peng seed apply", out, "✓  add_widget", "Applied 1, skipped 0.")

	db := p.db(t)
	if n := countRows(t, db, "SELECT count(*) FROM widgets WHERE name = 'from-go-seed'"); n != 1 {
		t.Fatalf("widgets rows from the Go seed: got %d, want 1", n)
	}
	if n := countRows(t, db, "SELECT count(*) FROM peng_seeds WHERE name = 'add_widget'"); n != 1 {
		t.Fatalf("peng_seeds rows for add_widget: got %d, want 1", n)
	}

	out = p.must(t, "seed", "status")
	mustContain(t, "peng seed status", out, "add_widget", "1 seed(s) — 1 applied, 0 pending.")
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "add_widget") && !strings.Contains(line, "✓") {
			t.Errorf("peng seed status: add_widget is not marked applied: %q", line)
		}
	}

	// Re-applying is a no-op: exit 0, skipped, no second row anywhere.
	out = p.must(t, "seed", "apply", "add_widget")
	mustContain(t, "peng seed apply (again)", out, "add_widget  already applied (skipped)", "Applied 0, skipped 1.")
	if n := countRows(t, db, "SELECT count(*) FROM widgets"); n != 1 {
		t.Errorf("widgets rows after re-apply: got %d, want 1", n)
	}
	if n := countRows(t, db, "SELECT count(*) FROM peng_seeds"); n != 1 {
		t.Errorf("peng_seeds rows after re-apply: got %d, want 1", n)
	}

	out = p.must(t, "status")
	mustContain(t, "peng status", out, "2 migration(s) — 2 applied, 0 pending.")
}

// TestSQLiteE2E_GoSeedSeesForeignKeysOn checks design decision D5: the
// seed-runner opens the database with peng's normalized DSN, which
// carries foreign_keys(1), so a Go seed cannot insert a dangling
// reference. SQLite's own default is foreign keys off, so without the
// pragma the same INSERT succeeds (checked below).
func TestSQLiteE2E_GoSeedSeesForeignKeysOn(t *testing.T) {
	p := newMigratedSQLiteProject(t)

	e2eScaffoldGoSeed(t, p, "dangling_part",
		"-- name: CreatePart :exec\nINSERT INTO widget_parts (widget_id, label) VALUES (?, ?);\n",
		`package dangling_part

import (
	"context"
	"database/sql"
)

// Run inserts a part for widget 999, which does not exist.
func Run(ctx context.Context, db *sql.DB) error {
	return New(db).CreatePart(ctx, CreatePartParams{WidgetID: 999, Label: "orphan"})
}
`, "func (q *Queries) CreatePart(ctx context.Context, arg CreatePartParams) error")

	// Control: on a connection without peng's pragmas, SQLite does not
	// enforce the foreign key, so the failure below comes from the DSN
	// peng hands the seed-runner, not from the schema alone.
	raw, err := sql.Open(sqlite.DriverName, "file:"+filepath.ToSlash(p.path("app.db"))+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO widget_parts (widget_id, label) VALUES (999, 'control')"); err != nil {
		t.Fatalf("control insert without foreign_keys pragma failed; the test cannot tell the DSN's pragma apart: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	p.build(t)
	out, code := p.run(t, "seed", "apply", "dangling_part")
	if code == 0 {
		t.Fatalf("peng seed apply dangling_part: exit 0, want a failure (foreign keys must be on in the seed-runner):\n%s", out)
	}
	mustContain(t, "peng seed apply dangling_part", out, "FOREIGN KEY constraint failed")

	db := p.db(t)
	if n := countRows(t, db, "SELECT count(*) FROM widget_parts"); n != 0 {
		t.Errorf("widget_parts rows: got %d, want 0 (the dangling row must not land)", n)
	}
	if n := countRows(t, db, "SELECT count(*) FROM peng_seeds WHERE name = 'dangling_part'"); n != 0 {
		t.Errorf("peng_seeds recorded the failed seed (%d rows)", n)
	}
	out = p.must(t, "seed", "status")
	mustContain(t, "peng seed status", out, "dangling_part", "1 seed(s) — 0 applied, 1 pending.")
}

// example05Steps is the walkthrough in examples/05-sqlite/README.md,
// in order. The test checks that each command appears in the README,
// so the README and this test cannot drift apart silently.
var example05Steps = []string{
	"peng status",
	"peng up --no-preview",
	"peng generate",
	"peng build",
	"peng seed apply --all",
	"peng seed status",
	"peng query books_by_author --slug=ted-chiang",
	"peng schema dump",
	"peng tui --format=ascii",
	"peng down",
	"peng query books_by_author --slug=ursula-k-le-guin",
}

// TestSQLiteE2E_Example05 copies examples/05-sqlite to a temporary
// directory and runs its README walkthrough with the real binary.
func TestSQLiteE2E_Example05(t *testing.T) {
	requireE2ETools(t)
	src := filepath.Join(e2eRepoRoot, "examples", "05-sqlite")
	readme := readFile(t, filepath.Join(src, "README.md"))
	for _, step := range example05Steps {
		if !strings.Contains(readme, step) {
			t.Errorf("examples/05-sqlite/README.md no longer shows %q; update the README or this test", step)
		}
	}

	dir := t.TempDir()
	copyExampleTree(t, src, dir)
	p := newE2EProject(t, dir, "sqlite:bookshelf.db")

	// 1. Status on a fresh checkout: everything pending, no file created.
	out := p.must(t, "status")
	mustContain(t, "peng status", out, "create_authors", "create_books", "add_author_slug", "3 migration(s) — 0 applied, 3 pending.")
	if _, err := os.Stat(p.path("bookshelf.db")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("peng status created or touched bookshelf.db (stat err %v); read-only commands must not create the database", err)
	}

	// 2. Migrations, including the foreign_keys-off table rebuild.
	out = p.must(t, "up", "--no-preview")
	mustContain(t, "peng up", out, "20260801000300_add_author_slug", "Applied 3 migration(s).")

	// 3. sqlc + seed-runner.
	p.must(t, "generate")
	p.build(t)

	// 4. Seeds: SQL (authors) then Go (books), then a no-op re-run.
	out = p.must(t, "seed", "apply", "--all")
	mustContain(t, "peng seed apply --all", out, "✓  authors", "✓  books", "Applied 2, skipped 0.")
	out = p.must(t, "seed", "apply", "--all")
	mustContain(t, "peng seed apply --all (again)", out, "Applied 0, skipped 2.")

	db := p.db(t)
	if n := countRows(t, db, "SELECT count(*) FROM authors"); n != 3 {
		t.Errorf("authors: got %d rows, want 3", n)
	}
	if n := countRows(t, db, "SELECT count(*) FROM books"); n != 7 {
		t.Errorf("books: got %d rows, want 7", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM books b JOIN authors a ON a.id = b.author_id
		WHERE a.slug = 'octavia-e-butler' AND b.title = 'Kindred' AND b.published = 1979`); n != 1 {
		t.Errorf("the Go seed did not link Kindred to Octavia E. Butler (%d rows)", n)
	}
	if n := countRows(t, db, "SELECT count(*) FROM peng_seeds WHERE name IN ('authors', 'books')"); n != 2 {
		t.Errorf("peng_seeds: got %d rows for authors+books, want 2", n)
	}

	// 5. Status and the named query.
	out = p.must(t, "seed", "status")
	mustContain(t, "peng seed status", out, "2 seed(s) — 2 applied, 0 pending.")
	out = p.must(t, "status")
	mustContain(t, "peng status", out, "3 migration(s) — 3 applied, 0 pending.")
	out = p.must(t, "query", "books_by_author", "--slug=ted-chiang")
	mustContain(t, "peng query books_by_author", out, "Stories of Your Life and Others", "Exhalation", "(2 row(s))")

	// 6. Schema dump: user objects only, rebuilt table included.
	out = p.must(t, "schema", "dump")
	mustContain(t, "peng schema dump", out, "dialect: sqlite", "head:    20260801000300")
	dump := readFile(t, p.path("peng/schema.sql"))
	mustContain(t, "peng/schema.sql", dump,
		"slug TEXT    NOT NULL UNIQUE",
		"REFERENCES authors (id) ON DELETE CASCADE",
		"CREATE INDEX books_author_id_idx ON books (author_id);")
	if strings.Contains(dump, "peng_migrations") || strings.Contains(dump, "peng_seeds") {
		t.Errorf("peng/schema.sql includes peng's bookkeeping tables:\n%s", dump)
	}

	// 7. The TUI's ASCII rendering shows the foreign key.
	out = p.must(t, "tui", "--format=ascii")
	mustContain(t, "peng tui --format=ascii", out,
		"main.books(author_id)  →  main.authors(id)   ON DELETE CASCADE",
		"2 table(s), 1 foreign key(s)")

	// The table rebuild on real data: reverting and reapplying
	// add_author_slug drops and recreates authors. With foreign keys
	// on, the DROP would cascade to books; the directive prevents it.
	out = p.must(t, "down")
	mustContain(t, "peng down", out, "Reverted 20260801000300_add_author_slug")
	if n := countRows(t, db, "SELECT count(*) FROM books"); n != 7 {
		t.Fatalf("books after reverting the rebuild: got %d rows, want 7 (did DROP TABLE authors cascade?)", n)
	}
	p.must(t, "up", "--no-preview")
	if n := countRows(t, db, "SELECT count(*) FROM books"); n != 7 {
		t.Fatalf("books after reapplying the rebuild: got %d rows, want 7", n)
	}
	out = p.must(t, "query", "books_by_author", "--slug=ursula-k-le-guin")
	mustContain(t, "peng query after the rebuild", out, "A Wizard of Earthsea", "The Dispossessed", "(3 row(s))")
	out = p.must(t, "drift")
	mustContain(t, "peng drift", out, "No drift detected.")

	// ON DELETE CASCADE works on a connection opened the way peng
	// opens it.
	if _, err := db.ExecContext(context.Background(), "DELETE FROM authors WHERE slug = 'ted-chiang'"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, "SELECT count(*) FROM books"); n != 5 {
		t.Errorf("books after deleting an author: got %d rows, want 5 (ON DELETE CASCADE)", n)
	}
}

// copyExampleTree copies the example project from src to dst, leaving
// out what a local run of the walkthrough may have produced (the
// database, build output, generated code) so the test always starts
// from what is committed.
func copyExampleTree(t *testing.T, src, dst string) {
	t.Helper()
	skip := func(rel string, d fs.DirEntry) bool {
		base := d.Name()
		switch {
		case d.IsDir():
			return rel == "peng" || rel == ".peng/bin" || rel == ".peng/cmd"
		case strings.Contains(base, ".db"), strings.HasSuffix(base, ".peng-lock"):
			return true
		case rel == ".peng/go.sum":
			return true
		case strings.HasPrefix(rel, ".peng/seeds/") && (base == "query.sql.go" || base == "db.go" || base == "models.go"):
			return true
		}
		return false
	}
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if skip(rel, d) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy %s: %v", src, err)
	}
}
