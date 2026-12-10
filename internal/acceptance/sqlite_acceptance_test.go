package acceptance

import (
	"bytes"
	"context"
	"database/sql"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	commandTimeout = 30 * time.Second
	buildTimeout   = 5 * time.Minute
	dbFile         = "project.db"
	fkOff          = "-- peng:foreign_keys off\n"
)

var pengBinary string

func TestMain(m *testing.M) {
	os.Exit(buildAndTest(m))
}

func buildAndTest(m *testing.M) int {
	dir, err := os.MkdirTemp("", "peng-hidden-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)

	pengBinary = filepath.Join(dir, "peng")
	if runtime.GOOS == "windows" {
		pengBinary += ".exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), buildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", pengBinary, "github.com/2kims/peng/cmd/peng")
	cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "Build peng for SQLite acceptance tests (Go toolchain and modules required): %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

type project struct {
	root string
	db   string
}

func newProject(t *testing.T) project {
	t.Helper()
	p := project{root: t.TempDir(), db: dbFile}
	p.run(t, "init", "--dialect=sqlite")
	return p
}

func (p project) command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, pengBinary, args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(),
		"PENG_DATABASE_URL=sqlite:"+p.db,
		"PENG_ENV=",
		"PENG_DSN=",
		"GOWORK=off",
		"GOOS="+runtime.GOOS,
		"GOARCH="+runtime.GOARCH,
	)
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func (p project) run(t *testing.T, args ...string) []byte {
	t.Helper()
	return p.runIn(t, p.root, args...)
}

func (p project) runIn(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	return runCommand(t, p.command(ctx, dir, args...))
}

func runCommand(t *testing.T, cmd *exec.Cmd) []byte {
	t.Helper()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("peng %v in %s: %v\nstdout:\n%s\nstderr:\n%s", cmd.Args[1:], cmd.Dir, err, out, &stderr)
	}
	return out
}

func (p project) reject(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	var stderr bytes.Buffer
	cmd := p.command(ctx, p.root, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exit) || exit.ExitCode() <= 0 || stderr.Len() == 0 {
		t.Fatalf("peng %v: want nonzero exit with a diagnostic; got %v\nstdout:\n%s\nstderr:\n%s", args, err, out, &stderr)
	}
	return stderr.String()
}

func (p project) path(parts ...string) string {
	return filepath.Join(append([]string{p.root}, parts...)...)
}

func (p project) write(t *testing.T, name, content string) {
	t.Helper()
	path := p.path(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (p project) migration(t *testing.T, number int, name, up, down string) {
	t.Helper()
	stem := fmt.Sprintf(".peng/migrations/200001010000%02d_%s", number, name)
	p.write(t, stem+".up.sql", up+"\n")
	p.write(t, stem+".down.sql", down+"\n")
}

func (p project) up(t *testing.T) {
	t.Helper()
	p.run(t, "up", "--no-preview")
}

func (p project) open(t *testing.T, mode string) *sql.DB {
	t.Helper()
	// Test fixtures can create databases explicitly. Assertions always use
	// mode=rw so a missing project database cannot be created by the test.
	path := filepath.ToSlash(p.path(p.db))
	path = strings.NewReplacer("%", "%25", "#", "%23", "?", "%3F").Replace(path)
	db, err := sql.Open("sqlite", "file:"+path+"?mode="+url.QueryEscape(mode)+"&_pragma=foreign_keys(0)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("open SQLite fixture %s: %v", p.path(p.db), err)
	}
	return db
}

func execSQL(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	if _, err := db.ExecContext(ctx, query); err != nil {
		t.Fatalf("execute %q: %v", query, err)
	}
}

func wantCount(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	var got int
	if err := db.QueryRowContext(ctx, query).Scan(&got); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	if got != want {
		t.Fatalf("query %q: got %d, want %d", query, got, want)
	}
}

func wantMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be absent, stat returned %v", path, err)
	}
}

func onlyMatch(t *testing.T, pattern string) string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) != 1 {
		t.Fatalf("glob %q: want one match, got %v (%v)", pattern, matches, err)
	}
	return matches[0]
}

func decode(t *testing.T, out []byte, dest any) {
	t.Helper()
	if err := json.Unmarshal(out, dest); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, out)
	}
}

func TestSQLitePureGoDriver(t *testing.T) {
	newProject(t)
	info, err := buildinfo.ReadFile(pengBinary)
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range info.Deps {
		if dep.Path == "modernc.org/sqlite" {
			if dep.Version != "v1.64.0" || dep.Replace != nil {
				t.Fatalf("peng links unexpected modernc.org/sqlite version: %v", dep)
			}
			return
		}
	}
	t.Fatal("CGO-disabled peng binary does not link modernc.org/sqlite")
}

func TestSQLiteConcurrentUp(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "migration_1", `
CREATE TABLE migration_log (id INTEGER PRIMARY KEY, result INTEGER NOT NULL);
WITH RECURSIVE series(n) AS (
    SELECT 1 UNION ALL SELECT n + 1 FROM series WHERE n < 250000
)
INSERT INTO migration_log SELECT 1, sum(n) FROM series;`, "DROP TABLE migration_log;")
	for i := 2; i <= 5; i++ {
		p.migration(t, i, fmt.Sprintf("migration_%d", i),
			fmt.Sprintf("INSERT INTO migration_log VALUES (%d, %d);", i, i),
			fmt.Sprintf("DELETE FROM migration_log WHERE id = %d;", i))
	}

	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()
	type result struct {
		process int
		output  []byte
		err     error
	}
	const workers = 8
	results := make(chan result, workers)
	start := make(chan struct{})
	for i := 1; i <= workers; i++ {
		go func(process int) {
			cmd := p.command(ctx, p.root, "up", "--no-preview")
			<-start
			out, err := cmd.CombinedOutput()
			results <- result{process: process, output: out, err: err}
		}(i)
	}
	close(start)
	for range workers {
		r := <-results
		if r.err != nil {
			t.Errorf("concurrent peng up process %d: %v\n%s", r.process, r.err, r.output)
		}
	}
	db := p.open(t, "rw")
	wantCount(t, db, "SELECT count(*) FROM migration_log", 5)
	wantCount(t, db, "SELECT count(*) FROM migration_log WHERE id = 1 AND result = 31250125000 OR id BETWEEN 2 AND 5 AND result = id", 5)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 5)
	wantCount(t, db, `SELECT count(*) FROM peng_migrations
		WHERE name IN ('migration_1','migration_2','migration_3','migration_4','migration_5')
		  AND version = '2000010100000' || substr(name, -1)`, 5)
}

// TestSQLiteGoSeedWritesUnderLock requires Go on PATH and the SQLite
// seed-runner's dependencies in the Go module cache.
func TestSQLiteGoSeedWritesUnderLock(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatalf("Go seed requires the Go toolchain on PATH: %v", err)
	}
	p := newProject(t)
	p.db = "seed % #.db"
	p.migration(t, 1, "seed_log", "CREATE TABLE seed_log (value TEXT NOT NULL);", "DROP TABLE seed_log;")
	p.up(t)
	p.run(t, "seed", "create", "--go", "--skip-generate", "write_seed")
	seedDir := onlyMatch(t, p.path(".peng", "seeds", "*_write_seed"))
	p.write(t, filepath.Join(".peng", "seeds", filepath.Base(seedDir), "seed.go"), goSeedSource)

	buildCtx, cancelBuild := context.WithTimeout(t.Context(), buildTimeout)
	defer cancelBuild()
	build := p.command(buildCtx, p.root, "build")
	build.Env = append(build.Environ(), "GOPROXY=off")
	runCommand(t, build)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	seed := p.command(ctx, p.root, "seed", "apply", "write_seed")
	seed.Env = append(seed.Environ(), "HIDDEN_SEED_LOCK="+p.path(p.db+".peng-lock"),
		"HIDDEN_SEED_READY="+p.path("ready"), "HIDDEN_SEED_RELEASE="+p.path("release"))
	type result struct {
		output []byte
		err    error
	}
	seedDone := make(chan result, 1)
	go func() {
		out, err := seed.CombinedOutput()
		seedDone <- result{out, err}
	}()

	// Hold the Go seed open while a separate peng process tries to run a
	// pending migration. The seed has already written and closed its DB
	// connection by this point, so any contention here must be peng's.
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for waiting := true; waiting; {
		select {
		case r := <-seedDone:
			t.Fatalf("Go seed exited before reaching its gate: %v\n%s", r.err, r.output)
		case <-ctx.Done():
			t.Fatalf("Go seed failed to write while peng held the lock: %v", ctx.Err())
		case <-ticker.C:
			if _, err := os.Stat(p.path("ready")); err == nil {
				waiting = false
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}

	p.migration(t, 2, "after_seed", "CREATE TABLE after_seed (id INTEGER);", "DROP TABLE after_seed;")
	up := p.command(ctx, p.root, "up", "--no-preview")
	var upOutput bytes.Buffer
	up.Stdout, up.Stderr = &upOutput, &upOutput
	if err := up.Start(); err != nil {
		t.Fatal(err)
	}
	upDone := make(chan error, 1)
	go func() { upDone <- up.Wait() }()
	select {
	case err := <-upDone:
		t.Fatalf("concurrent up exited while Go seed was still running: %v\n%s", err, &upOutput)
	case <-time.After(500 * time.Millisecond):
	}
	p.write(t, "release", "continue")
	select {
	case r := <-seedDone:
		if r.err != nil {
			t.Fatalf("Go seed failed or deadlocked while peng held the lock: %v\n%s", r.err, r.output)
		}
	case <-ctx.Done():
		t.Fatalf("Go seed did not finish after release: %v", ctx.Err())
	}
	if err := <-upDone; err != nil {
		t.Fatalf("concurrent up after seed: %v\n%s", err, &upOutput)
	}
	db := p.open(t, "rw")
	wantCount(t, db, "SELECT count(*) FROM seed_log WHERE value = 'from_go'", 1)
	wantCount(t, db, "SELECT count(*) FROM peng_seeds WHERE name = 'write_seed'", 1)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 2)
}

const goSeedSource = `package write_seed

import (
    "context"
    "database/sql"
    "fmt"
    "net/url"
    "os"
    "path/filepath"
    "strings"
    "time"
)

func Run(ctx context.Context, db *sql.DB) error {
    dsn, _, _ := strings.Cut(os.Getenv("PENG_DSN"), "?")
    path, err := url.PathUnescape(strings.TrimPrefix(dsn, "file:"))
    if err != nil || !strings.HasPrefix(dsn, "file:") || !filepath.IsAbs(filepath.FromSlash(path)) {
        return fmt.Errorf("expected normalized file DSN in PENG_DSN, got %q", os.Getenv("PENG_DSN"))
    }
    if _, err := os.Stat(os.Getenv("HIDDEN_SEED_LOCK")); err != nil {
        return fmt.Errorf("expected sidecar file during Go seed: %w", err)
    }
    ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
    defer cancel()
    if err := write(ctx, db); err != nil {
        return err
    }
    if err := os.WriteFile(os.Getenv("HIDDEN_SEED_READY"), nil, 0600); err != nil {
        return err
    }
    ticker := time.NewTicker(20*time.Millisecond)
    defer ticker.Stop()
    for {
        select {
        case <-ctx.Done():
            return ctx.Err()
        case <-ticker.C:
            if _, err := os.Stat(os.Getenv("HIDDEN_SEED_RELEASE")); err == nil {
                return nil
            } else if !os.IsNotExist(err) {
                return err
            }
        }
    }
}

func write(ctx context.Context, db *sql.DB) error {
    first, err := db.Conn(ctx)
    if err != nil {
        return err
    }
    defer first.Close()
    second, err := db.Conn(ctx)
    if err != nil {
        return err
    }
    defer second.Close()
    for _, conn := range []*sql.Conn{first, second} {
        var foreignKeys, busyTimeout int
        if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
            return err
        }
        if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
            return err
        }
        if foreignKeys != 1 || busyTimeout != 5000 {
            return fmt.Errorf("SQLite seed connection pragmas: foreign_keys=%d busy_timeout=%d", foreignKeys, busyTimeout)
        }
    }
    _, err = second.ExecContext(ctx, "INSERT INTO seed_log VALUES ('from_go')")
    return err
}
`

const relationshipSQL = `
CREATE TABLE parent (id INTEGER PRIMARY KEY);
CREATE TABLE child (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL REFERENCES parent(id) ON DELETE CASCADE);
INSERT INTO parent VALUES (1), (2);
INSERT INTO child VALUES (10, 1), (20, 2);
`

func TestSQLiteDefaultForeignKeysCascade(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "relationship", relationshipSQL, "DROP TABLE child; DROP TABLE parent;")
	p.migration(t, 2, "delete_parent", "DELETE FROM parent WHERE id = 1;", "INSERT INTO parent VALUES (1);")
	p.up(t)
	db := p.open(t, "rw")
	wantCount(t, db, "SELECT count(*) FROM child WHERE id = 10", 0)
	wantCount(t, db, "SELECT count(*) FROM child WHERE id = 20", 1)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 2)
}

// Using RESTRICT makes the behavior without the directive unambiguous:
// SQLite's implicit delete during DROP TABLE must fail under FK enforcement.
const rebuildSetup = `
CREATE TABLE parent (id INTEGER PRIMARY KEY);
CREATE TABLE child (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES parent(id) ON DELETE RESTRICT);
INSERT INTO parent VALUES (1);
INSERT INTO child VALUES (10, 1);
`

const rebuildUp = `CREATE TABLE replacement (id INTEGER PRIMARY KEY, label TEXT DEFAULT 'kept');
INSERT INTO replacement (id) SELECT id FROM parent;
DROP TABLE parent;
ALTER TABLE replacement RENAME TO parent;
`

const rebuildDown = `CREATE TABLE replacement (id INTEGER PRIMARY KEY);
INSERT INTO replacement SELECT id FROM parent;
DROP TABLE parent;
ALTER TABLE replacement RENAME TO parent;
`

func TestSQLiteRebuildForeignKeyDirective(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "relationship", rebuildSetup, "DROP TABLE child; DROP TABLE parent;")
	p.migration(t, 2, "rebuild", fkOff+rebuildUp, fkOff+rebuildDown)
	p.up(t)
	db := p.open(t, "rw")
	wantCount(t, db, "SELECT count(*) FROM parent WHERE id = 1 AND label = 'kept'", 1)
	wantCount(t, db, "SELECT count(*) FROM child WHERE id = 10 AND parent_id = 1", 1)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 2)

	p.run(t, "down")
	wantCount(t, db, "SELECT count(*) FROM parent WHERE id = 1", 1)
	wantCount(t, db, "SELECT count(*) FROM pragma_table_info('parent') WHERE name = 'label'", 0)
	wantCount(t, db, "SELECT count(*) FROM child WHERE id = 10 AND parent_id = 1", 1)
	wantCount(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 1)
}

func TestSQLiteRebuildRequiresFirstLineDirective(t *testing.T) {
	for _, tc := range []struct {
		name, prefix string
	}{
		{"absent", ""},
		{"later_line", "-- Ordinary migration comment\n" + fkOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t)
			p.migration(t, 1, "relationship", rebuildSetup, "DROP TABLE child; DROP TABLE parent;")
			p.up(t)
			p.migration(t, 2, "rebuild", tc.prefix+rebuildUp, fkOff+rebuildDown)
			p.reject(t, "up", "--no-preview")
			db := p.open(t, "rw")
			wantCount(t, db, "SELECT count(*) FROM parent WHERE id = 1", 1)
			wantCount(t, db, "SELECT count(*) FROM child WHERE parent_id = 1", 1)
			wantCount(t, db, "SELECT count(*) FROM pragma_table_info('parent') WHERE name = 'label'", 0)
			wantCount(t, db, "SELECT count(*) FROM peng_migrations", 1)
		})
	}
}

func TestSQLiteDirectiveRejectsNewOrphan(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "relationship", relationshipSQL, "DROP TABLE child; DROP TABLE parent;")
	p.up(t)
	db := p.open(t, "rw")
	execSQL(t, db, "INSERT INTO child VALUES (90, 900);")
	wantCount(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 1)

	// Trading one violation for another must fail even though the count
	// of foreign-key violations stays the same.
	p.migration(t, 2, "swap_orphans", fkOff+`
DELETE FROM child WHERE id = 90;
INSERT INTO child VALUES (91, 901);
`, "-- no rollback needed")
	p.reject(t, "up", "--no-preview")
	wantCount(t, db, "SELECT count(*) FROM child WHERE id = 90 AND parent_id = 900", 1)
	wantCount(t, db, "SELECT count(*) FROM child WHERE id = 91", 0)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 1)
}

func TestSQLiteDirectiveAllowsOldOrphanAndRestoresForeignKeys(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "relationship", relationshipSQL, "DROP TABLE child; DROP TABLE parent;")
	p.up(t)
	db := p.open(t, "rw")
	execSQL(t, db, "INSERT INTO child VALUES (90, 900);")
	p.migration(t, 2, "unrelated", fkOff+"CREATE TABLE unrelated (id INTEGER);", "DROP TABLE unrelated;")
	p.migration(t, 3, "delete_parent", "DELETE FROM parent WHERE id = 1;", "INSERT INTO parent VALUES (1);")
	// Both pending migrations run in the same process so leaked FK state
	// can affect the migration immediately after the directive.
	p.up(t)
	wantCount(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'unrelated' AND type = 'table'", 1)
	wantCount(t, db, "SELECT count(*) FROM child WHERE id = 90 AND parent_id = 900", 1)
	wantCount(t, db, "SELECT count(*) FROM child WHERE id = 10", 0)
	wantCount(t, db, "SELECT count(*) FROM child WHERE id = 20", 1)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 3)
}

func TestSQLiteRejectsForbiddenStatements(t *testing.T) {
	for _, tc := range []struct {
		name, statement string
	}{
		{"commit", "COMMIT;"},
		{"begin_transaction", "BEGIN TRANSACTION;"},
		{"foreign_keys_pragma", "PRAGMA foreign_keys=OFF;"},
		{"vacuum", "VACUUM;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t)
			p.migration(t, 1, "kept", "CREATE TABLE kept (id INTEGER);", "DROP TABLE kept;")
			p.up(t)
			p.migration(t, 2, "forbidden", "CREATE TABLE leaked (id INTEGER);\n"+tc.statement, "DROP TABLE leaked;")
			p.reject(t, "up", "--no-preview")
			db := p.open(t, "rw")
			wantCount(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'leaked'", 0)
			wantCount(t, db, "SELECT count(*) FROM peng_migrations", 1)
		})
	}
}

func TestSQLiteAcceptsTriggerBody(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "trigger", `
CREATE TABLE source (id INTEGER);
CREATE TABLE audit (id INTEGER, note TEXT);
CREATE TRIGGER source_insert AFTER INSERT ON source
BEGIN
    INSERT INTO audit VALUES (NEW.id, 'contains COMMIT; and VACUUM; as text');
    UPDATE audit SET id = NEW.id + 10 WHERE id = NEW.id;
END;
INSERT INTO source VALUES (7);`, "DROP TABLE source; DROP TABLE audit;")
	p.up(t)
	db := p.open(t, "rw")
	wantCount(t, db, "SELECT count(*) FROM audit WHERE id = 17 AND note = 'contains COMMIT; and VACUUM; as text'", 1)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 1)
}

func TestSQLiteRollsBackMidFileFailure(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "kept", "CREATE TABLE kept (id INTEGER);", "DROP TABLE kept;")
	p.up(t)
	p.migration(t, 2, "fails", `
CREATE TABLE leaked (id INTEGER PRIMARY KEY);
INSERT INTO leaked VALUES (1);
INSERT INTO kept VALUES (1);
INSERT INTO leaked VALUES (1);
`, "DROP TABLE leaked;")
	p.reject(t, "up", "--no-preview")
	db := p.open(t, "rw")
	wantCount(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'leaked'", 0)
	wantCount(t, db, "SELECT count(*) FROM kept", 0)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 1)
}

type statusEntry struct {
	Version   string    `json:"version"`
	Name      string    `json:"name"`
	Applied   *bool     `json:"applied"`
	AppliedAt time.Time `json:"applied_at"`
}

func wantEntry(t *testing.T, entries []statusEntry, name string, applied bool) statusEntry {
	t.Helper()
	if len(entries) != 1 {
		t.Fatalf("expected one status entry for %s: %+v", name, entries)
	}
	entry := entries[0]
	if entry.Version == "" || entry.Name != name || entry.Applied == nil || *entry.Applied != applied {
		t.Fatalf("unexpected status for %q (want applied=%t): %+v", name, applied, entry)
	}
	return entry
}

func TestSQLiteFreshStatusAndRelativePath(t *testing.T) {
	p := newProject(t)
	p.run(t, "create", "location")
	up := onlyMatch(t, p.path(".peng", "migrations", "*_location.up.sql"))
	if err := os.WriteFile(up, []byte("CREATE TABLE at_root (id INTEGER);\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var status struct {
		Migrations []statusEntry `json:"migrations"`
	}
	decode(t, p.run(t, "status", "--json"), &status)
	wantEntry(t, status.Migrations, "location", false)
	wantMissing(t, p.path(p.db))

	// The CLI always reads .peng/peng.yaml from the working directory
	// (only `serve --config` runs elsewhere), so run from the project
	// root and check the relative path resolved against the project
	// root, not against the .peng/ directory that holds the config.
	// (Coordinator correction: the original brief asked for a run from
	// a subdirectory, which peng has never supported.)
	p.run(t, "up", "--no-preview")
	wantMissing(t, p.path(".peng", p.db))
	db := p.open(t, "rw")
	wantCount(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'at_root' AND type = 'table'", 1)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations WHERE name = 'location'", 1)
	decode(t, p.run(t, "status", "--json"), &status)
	wantEntry(t, status.Migrations, "location", true)
}

func TestSQLiteRejectsInMemoryDSN(t *testing.T) {
	p := newProject(t)
	p.db = ":memory:"
	out := strings.ToLower(p.reject(t, "status", "--json"))
	if !strings.Contains(out, "memory") || !containsAny(out, "not supported", "file path", "unsupported") {
		t.Fatalf("expected a diagnostic explaining in-memory SQLite is unsupported, got %q", out)
	}
}

func TestSQLiteSQLSeedStatusAndForce(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "seed_log", "CREATE TABLE seed_log (value INTEGER);", "DROP TABLE seed_log;")
	p.up(t)
	p.run(t, "seed", "create", "add_value")
	seed := onlyMatch(t, p.path(".peng", "seeds", "*_add_value.sql"))
	if err := os.WriteFile(seed, []byte("INSERT INTO seed_log VALUES (42);\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	readStatus := func(applied bool) statusEntry {
		t.Helper()
		var status struct {
			Seeds []statusEntry `json:"seeds"`
		}
		decode(t, p.run(t, "seed", "status", "--json"), &status)
		return wantEntry(t, status.Seeds, "add_value", applied)
	}
	pending := readStatus(false)
	if !pending.AppliedAt.IsZero() {
		t.Fatalf("pending seed has an applied_at timestamp: %s", pending.AppliedAt)
	}
	db := p.open(t, "rw")
	wantCount(t, db, "SELECT count(*) FROM seed_log", 0)
	for _, tc := range []struct {
		args    []string
		applied bool
		rows    int
	}{
		{[]string{"seed", "apply", "--json", "add_value"}, true, 1},
		{[]string{"seed", "apply", "--json", "add_value"}, false, 1},
		{[]string{"seed", "apply", "--json", "--force", "add_value"}, true, 2},
	} {
		var out struct {
			Results []statusEntry `json:"results"`
		}
		before := time.Now().Add(-time.Second)
		decode(t, p.run(t, tc.args...), &out)
		result := wantEntry(t, out.Results, "add_value", tc.applied)
		current := readStatus(true)
		_, offset := current.AppliedAt.Zone()
		if result.Version != pending.Version || current.Version != pending.Version || offset != 0 ||
			(current.AppliedAt.Before(before) && tc.applied) || current.AppliedAt.After(time.Now()) ||
			current.AppliedAt.IsZero() {
			t.Fatalf("unexpected applied seed status: %+v", current)
		}
		if !tc.applied && !current.AppliedAt.Equal(pending.AppliedAt) {
			t.Fatalf("no-op changed applied_at from %s to %s", pending.AppliedAt, current.AppliedAt)
		}
		pending = current
		wantCount(t, db, "SELECT count(*) FROM seed_log WHERE value = 42", tc.rows)
		wantCount(t, db, "SELECT count(*) FROM peng_seeds WHERE name = 'add_value' AND applied_at IS NOT NULL AND duration_ms >= 0", 1)
		wantCount(t, db, "SELECT count(*) FROM peng_seeds", 1)
	}
}

func (p project) dumpSQL(t *testing.T, file string) []byte {
	t.Helper()
	p.run(t, "schema", "dump", "--output", file)
	out, err := os.ReadFile(p.path(file))
	if err != nil {
		t.Fatal(err)
	}
	// The snapshot envelope carries a timestamp and the migration head.
	// Compare the DDL payload exactly, including its whitespace.
	for len(out) > 0 {
		line, rest, _ := bytes.Cut(out, []byte("\n"))
		if len(bytes.TrimSpace(line)) > 0 && !bytes.HasPrefix(line, []byte("--")) {
			return out
		}
		out = rest
	}
	t.Fatalf("schema dump %s has no DDL", file)
	return nil
}

func TestSQLiteSchemaDumpDeterministicAndFiltered(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "objects", `
CREATE TABLE z_table (id INTEGER PRIMARY KEY AUTOINCREMENT);
CREATE TABLE a_table (id INTEGER);
CREATE TABLE peng_private (id INTEGER);
CREATE INDEX z_index ON z_table (id);
CREATE INDEX a_index ON a_table (id);
CREATE INDEX peng_private_idx ON a_table (id);
CREATE VIEW z_view AS SELECT id FROM z_table;
CREATE VIEW a_view AS SELECT id FROM a_table;
CREATE VIEW peng_private_view AS SELECT id FROM a_table;
CREATE TRIGGER z_trigger AFTER INSERT ON z_table BEGIN INSERT INTO a_table VALUES (NEW.id); END;
CREATE TRIGGER a_trigger AFTER UPDATE ON z_table BEGIN INSERT INTO a_table VALUES (NEW.id); END;
CREATE TRIGGER peng_private_trigger AFTER DELETE ON z_table BEGIN DELETE FROM a_table; END;
`, "-- fixture has no down migration")
	p.up(t)
	db := p.open(t, "rw")
	wantCount(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'sqlite_sequence' AND type = 'table'", 1)
	first := p.dumpSQL(t, "one.sql")
	second := p.dumpSQL(t, "two.sql")
	if !bytes.Equal(first, second) {
		t.Fatalf("schema dump DDL changed between runs:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
	// Capture DDL object names without imposing identifier quoting style.
	re := regexp.MustCompile("(?i)\\bCREATE\\s+(?:TABLE|INDEX|VIEW|TRIGGER)\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?[\"\x60\\[]?([a-z_][a-z_0-9]*)")
	var names []string
	for _, match := range re.FindAllSubmatch(first, -1) {
		names = append(names, string(match[1]))
	}
	const want = "a_table z_table a_index z_index a_view z_view a_trigger z_trigger"
	if strings.Join(names, " ") != want {
		t.Fatalf("unexpected objects or order: %v; want %s\n%s", names, want, first)
	}
}

func TestSQLiteAdoptRejectsBaseline(t *testing.T) {
	for _, mode := range []string{"baseline", "auto"} {
		t.Run(mode, func(t *testing.T) {
			p := newProject(t)
			db := p.open(t, "rwc")
			execSQL(t, db, "CREATE TABLE existing (id INTEGER);")
			args := []string{"adopt", "--mode=" + mode, "--yes"}
			if mode == "auto" {
				p.write(t, "unimportable/001_goose.go", "package migrations\n")
				args = append(args, "unimportable")
			}
			out := strings.ToLower(p.reject(t, args...))
			if !strings.Contains(out, "baseline") ||
				(!strings.Contains(out, "sqlite") && !strings.Contains(out, "postgres")) ||
				!containsAny(out, "only", "not supported", "unsupported", "requires") {
				t.Fatalf("expected a clear dialect restriction for baseline adopt, got %q", out)
			}
			wantCount(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'existing'", 1)
		})
	}
}

func TestSQLiteSquashRoundTrip(t *testing.T) {
	p := newProject(t)
	p.migration(t, 1, "base", `
CREATE TABLE parent (id INTEGER PRIMARY KEY);
CREATE TABLE child (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES parent(id));
CREATE INDEX children_by_parent ON child (parent_id);
`, "DROP TABLE child; DROP TABLE parent;")
	p.migration(t, 2, "add_view_and_trigger", `
CREATE VIEW children AS SELECT id, parent_id FROM child;
CREATE TABLE audit (child_id INTEGER);
CREATE TRIGGER audit_child AFTER INSERT ON child
BEGIN
    INSERT INTO audit VALUES (NEW.id);
END;
`, "DROP TRIGGER audit_child; DROP TABLE audit; DROP VIEW children;")
	p.up(t)
	db := p.open(t, "rw")
	execSQL(t, db, "INSERT INTO parent VALUES (1); INSERT INTO child VALUES (2, 1);")
	original := p.dumpSQL(t, "original.sql")
	p.run(t, "squash", "create", "--confirm")
	p.run(t, "squash", "mark-applied", "--confirm")
	wantCount(t, db, "SELECT count(*) FROM audit WHERE child_id = 2", 1)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations", 1)
	wantCount(t, db, "SELECT count(*) FROM peng_migrations WHERE name = 'squashed' AND length(checksum) = 64", 1)
	p.run(t, "drift")

	fresh := p
	fresh.db = "rebuilt.db"
	wantMissing(t, fresh.path(fresh.db))
	fresh.up(t)
	rebuilt := fresh.dumpSQL(t, "rebuilt.sql")
	if !bytes.Equal(original, rebuilt) {
		t.Fatalf("schema dump DDL changed after squash replay:\noriginal:\n%s\nrebuilt:\n%s", original, rebuilt)
	}
	freshDB := fresh.open(t, "rw")
	wantCount(t, freshDB, "SELECT count(*) FROM peng_migrations WHERE name = 'squashed'", 1)
	wantCount(t, freshDB, "SELECT count(*) FROM peng_migrations", 1)
	wantCount(t, freshDB, "SELECT count(*) FROM audit", 0)
	execSQL(t, freshDB, "INSERT INTO parent VALUES (5); INSERT INTO child VALUES (6, 5);")
	wantCount(t, freshDB, "SELECT count(*) FROM audit WHERE child_id = 6", 1)
}

// containsAny reports whether s contains any of subs.
func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
