package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitProject(t *testing.T, root, message string) {
	t.Helper()
	runGit(t, root, "add", "-A", ".peng")
	runGit(t, root, "commit", "-q", "-m", message)
}

// gitOrderProject is a SQLite project on branch main whose one migration,
// 0900_base, is in the order file.
func gitOrderProject(t *testing.T) (root, migDir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	config := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(config, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": config, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid",
		"PENG_SCRATCH_DSN": "",
	} {
		t.Setenv(k, v)
	}
	root, migDir = initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "0900", "base", "CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT);\n")
	orderInit(t)
	runGit(t, root, "init", "-q", "-b", "main")
	commitProject(t, root, "base")
	return root, migDir
}

func runOrderCmd(args ...string) (string, error) {
	var out bytes.Buffer
	err := runOrderTo(context.Background(), &out, args)
	return out.String(), err
}

func readOrder(t *testing.T, migDir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(migDir, "order"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const (
	dropEmail  = "ALTER TABLE users DROP COLUMN email;\n"
	indexEmail = "CREATE INDEX users_email ON users (email);\n"
	addTags    = "CREATE TABLE tags (id INTEGER PRIMARY KEY);\n"
)

func TestOrderVerify(t *testing.T) {
	root, migDir := gitOrderProject(t)
	// The commands need no database.
	t.Setenv("PENG_DATABASE_URL", "")

	out, err := runOrderCmd("verify", "--base", "main")
	if err != nil || !strings.Contains(out, "No new migrations") {
		t.Fatalf("no changes: %v\n%s", err, out)
	}

	// main drops the column that this branch, which is behind it, indexes.
	runGit(t, root, "checkout", "-q", "-b", "feature")
	runGit(t, root, "checkout", "-q", "main")
	writeSQLiteMigration(t, migDir, "1005", "drop_email", dropEmail)
	commitProject(t, root, "drop email")
	runGit(t, root, "checkout", "-q", "feature")
	writeSQLiteMigration(t, migDir, "1000", "index_email", indexEmail)
	before := runGit(t, root, "status", "--porcelain")

	_, err = runOrderCmd("verify", "--base", "main")
	if err == nil || !strings.Contains(err.Error(), "1000_index_email does not work on top of main") || !strings.Contains(err.Error(), "email") {
		t.Fatalf("conflict: %v", err)
	}
	if after := runGit(t, root, "status", "--porcelain"); after != before {
		t.Fatalf("verify changed the worktree:\n%s\nwas:\n%s", after, before)
	}
	if _, err := os.Stat(filepath.Join(root, ".peng", "data", "app.db")); err == nil {
		t.Fatal("verify created the project's database")
	}
	left, err := filepath.Glob(filepath.Join(root, "tmp", "peng-order-*"))
	if err != nil || len(left) != 0 {
		t.Fatalf("temporary files left: %v, %v", left, err)
	}

	writeSQLiteMigration(t, migDir, "1000", "index_email", addTags)
	out, err = runOrderCmd("verify", "--base", "main")
	if err != nil || !strings.Contains(out, "1 migration(s) from this branch") || !strings.Contains(out, "1000_index_email") {
		t.Fatalf("fixed: %v\n%s", err, out)
	}
}

// A broken migration already on main is not blamed on the branch.
func TestOrderVerify_BaseBroken(t *testing.T) {
	root, migDir := gitOrderProject(t)
	writeSQLiteMigration(t, migDir, "1005", "bad", "CREATE TABLE users (id INTEGER);\n")
	commitProject(t, root, "bad")
	runGit(t, root, "checkout", "-q", "-b", "feature")
	writeSQLiteMigration(t, migDir, "1006", "tags", addTags)
	_, err := runOrderCmd("verify", "--base", "main")
	if err == nil || !strings.Contains(err.Error(), "1005_bad, which is already on main, fails") {
		t.Fatalf("err = %v", err)
	}
}

func TestOrderAppend(t *testing.T) {
	root, migDir := gitOrderProject(t)
	t.Setenv("PENG_DATABASE_URL", "")
	original := readOrder(t, migDir)
	out, err := runOrderCmd("append")
	if err != nil || !strings.Contains(out, "Every migration") {
		t.Fatalf("nothing to add: %v\n%s", err, out)
	}

	// 1005 arrives first; 1000 fails because of it and holds up 1006.
	for _, m := range [][3]string{{"1005", "drop_email", dropEmail}, {"1000", "index_email", indexEmail}, {"1006", "tags", addTags}} {
		writeSQLiteMigration(t, migDir, m[0], m[1], m[2])
		commitProject(t, root, m[1])
	}
	out, err = runOrderCmd("append", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "1000_index_email fails (1 migration(s) after it wait)") || !strings.Contains(out, "Would add 1005_drop_email") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if got := readOrder(t, migDir); got != original {
		t.Fatalf("dry run wrote the order file:\n%s", got)
	}
	out, err = runOrderCmd("append")
	if err == nil || !strings.Contains(out, "Added 1005_drop_email") {
		t.Fatalf("append: %v\n%s", err, out)
	}
	if got := readOrder(t, migDir); !strings.HasPrefix(got, original) || !strings.Contains(got, "1005_drop_email sha256:") || strings.Contains(got, "1000_") || strings.Contains(got, "1006_") {
		t.Fatalf("order file:\n%s", got)
	}
	commitProject(t, root, "order")

	// Fixing 1000 lets it and 1006 in, in the order they arrived.
	writeSQLiteMigration(t, migDir, "1000", "index_email", "CREATE TABLE emails (id INTEGER);\n")
	commitProject(t, root, "fix")
	if out, err = runOrderCmd("append"); err != nil {
		t.Fatalf("after the fix: %v\n%s", err, out)
	}
	got := readOrder(t, migDir)
	if a, b := strings.Index(got, "1000_index_email"), strings.Index(got, "1006_tags"); a < 0 || b < a {
		t.Fatalf("order file:\n%s", got)
	}

	// `peng up` accepts the result.
	t.Setenv("PENG_DATABASE_URL", "sqlite:data/app.db")
	if err := os.MkdirAll(filepath.Join(root, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Dispatch(context.Background(), []string{"up", "--no-preview"}); err != nil {
		t.Fatalf("up: %v", err)
	}
}

func TestOrderCI_PostgresNeedsScratch(t *testing.T) {
	root, migDir := gitOrderProject(t)
	config, err := os.ReadFile(defaultConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(defaultConfigPath, bytes.Replace(config, []byte("dialect: sqlite"), []byte("dialect: postgres"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	writeSQLiteMigration(t, migDir, "1000", "tags", addTags)
	commitProject(t, root, "tags")
	if _, err := runOrderCmd("append", "--dry-run"); err == nil || !strings.Contains(err.Error(), "PENG_SCRATCH_DSN") {
		t.Fatalf("err = %v", err)
	}
	// Errors about the DSN do not repeat its password.
	for _, dsn := range []string{"host=localhost password=s3cret", "postgres://ci:s3cret%zz@localhost/x"} {
		if _, err := runOrderCmd("append", "--dry-run", "--scratch-dsn", dsn); err == nil || strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "URL") {
			t.Fatalf("%s: err = %v", dsn, err)
		}
	}
}

// Dropping a waiting migration that a later one needs is checked too.
func TestOrderVerify_DropWaiting(t *testing.T) {
	root, migDir := gitOrderProject(t)
	writeSQLiteMigration(t, migDir, "1000", "tags", addTags)
	writeSQLiteMigration(t, migDir, "1001", "index_tags", "CREATE INDEX tags_id ON tags (id);\n")
	commitProject(t, root, "two")
	runGit(t, root, "checkout", "-q", "-b", "feature")
	for _, suffix := range []string{".up.sql", ".down.sql"} {
		if err := os.Remove(filepath.Join(migDir, "1000_tags"+suffix)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runOrderCmd("verify", "--base", "main"); err == nil || !strings.Contains(err.Error(), "1001_index_tags, which is already on main, fails") {
		t.Fatalf("err = %v", err)
	}
}

// An interrupted replay does not blame a migration, and cleans up.
func TestOrderVerify_Interrupted(t *testing.T) {
	root, migDir := gitOrderProject(t)
	writeSQLiteMigration(t, migDir, "1000", "slow", "CREATE TABLE t AS WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 2000000000) SELECT max(x) AS m FROM c;\n")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := runOrderTo(ctx, &bytes.Buffer{}, []string{"verify", "--base", "main"})
	if err == nil || !strings.Contains(err.Error(), "interrupted") || strings.Contains(err.Error(), "1000_slow") {
		t.Fatalf("err = %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "tmp", "peng-order-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

// A branch whose commits are not in version order must work both ways.
func TestOrderVerify_CommitOrder(t *testing.T) {
	root, migDir := gitOrderProject(t)
	runGit(t, root, "checkout", "-q", "-b", "feature")
	writeSQLiteMigration(t, migDir, "1007", "index_tags", "CREATE INDEX tags_id ON tags (id);\n")
	commitProject(t, root, "index")
	writeSQLiteMigration(t, migDir, "1006", "tags", addTags)
	commitProject(t, root, "tags")
	_, err := runOrderCmd("verify", "--base", "main")
	if err == nil || !strings.Contains(err.Error(), "commit them in version order: 1007_index_tags") {
		t.Fatalf("err = %v", err)
	}
	writeSQLiteMigration(t, migDir, "1007", "index_tags", "CREATE TABLE other (id INTEGER);\n")
	if out, err := runOrderCmd("verify", "--base", "main"); err != nil {
		t.Fatalf("independent migrations: %v\n%s", err, out)
	}
}

// Files that cannot be used stop append like SQL that fails: what arrived
// before them is still added.
func TestOrderAppend_BrokenFiles(t *testing.T) {
	for name, tc := range map[string]struct{ version, err string }{
		"mispaired down": {"1001", "1001_broken is missing its .down.sql"},
		"missing down":   {"1001", "1001_broken is missing its .down.sql"},
		"shared version": {"1000", "1000_broken has the same version as 1000_tags"},
	} {
		t.Run(name, func(t *testing.T) {
			root, migDir := gitOrderProject(t)
			writeSQLiteMigration(t, migDir, "1000", "tags", addTags)
			commitProject(t, root, "tags")
			writeSQLiteMigration(t, migDir, tc.version, "broken", "CREATE TABLE broken (id INTEGER);\n")
			if name == "mispaired down" {
				if err := os.Rename(filepath.Join(migDir, "1001_broken.down.sql"), filepath.Join(migDir, "1001_brokn.down.sql")); err != nil {
					t.Fatal(err)
				}
			}
			if name == "missing down" {
				if err := os.Remove(filepath.Join(migDir, "1001_broken.down.sql")); err != nil {
					t.Fatal(err)
				}
			}
			commitProject(t, root, "broken")
			writeSQLiteMigration(t, migDir, "1002", "later", "CREATE TABLE later (id INTEGER);\n")
			commitProject(t, root, "later")
			for range 2 { // the second time nothing is left to add
				out, err := runOrderCmd("append")
				if err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), "1 migration(s) after it wait") {
					t.Fatalf("append: %v\n%s", err, out)
				}
				got := readOrder(t, migDir)
				if strings.Count(got, "1000_tags sha256:") != 1 || strings.Contains(got, "broken") || strings.Contains(got, "later") {
					t.Fatalf("order file:\n%s", got)
				}
				commitProjectIfChanged(t, root)
			}
		})
	}
}

func TestOrderAppend_DownWithoutUp(t *testing.T) {
	root, migDir := gitOrderProject(t)
	writeSQLiteMigration(t, migDir, "1000", "tags", addTags)
	if err := os.WriteFile(filepath.Join(migDir, "1001_x.down.sql"), []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitProject(t, root, "tags")
	out, err := runOrderCmd("append")
	if err == nil || !strings.HasSuffix(err.Error(), "1001_x is missing its .up.sql file") || !strings.Contains(out, "Added 1000_tags") {
		t.Fatalf("append: %v\n%s", err, out)
	}
}

func commitProjectIfChanged(t *testing.T, root string) {
	t.Helper()
	if runGit(t, root, "status", "--porcelain", ".peng") != "" {
		commitProject(t, root, "order")
	}
}

// The script behind the GitHub Action, against a remote that moves while
// the first attempt runs.
func TestOrderAppendScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the action's append mode is a bash script for Linux and macOS runners")
	}
	script, err := filepath.Abs(filepath.Join("..", "peng-order", "append.sh"))
	if err != nil {
		t.Fatal(err)
	}
	peng := filepath.Join(t.TempDir(), "peng")
	build := exec.Command("go", "build", "-o", peng, "github.com/2kims/peng/cmd/peng")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	root, migDir := gitOrderProject(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	runGit(t, root, "init", "-q", "--bare", "-b", "main", remote)
	runGit(t, root, "remote", "add", "origin", remote)
	writeSQLiteMigration(t, migDir, "1005", "tags", addTags)
	commitProject(t, root, "tags")
	runGit(t, root, "push", "-q", "origin", "main")

	// Another pull request merges after CI checked out main.
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, root, "clone", "-q", remote, other)
	writeSQLiteMigration(t, filepath.Join(other, ".peng", "migrations"), "1000", "more", "CREATE TABLE more (id INTEGER);\n")
	commitProject(t, other, "more")
	runGit(t, other, "push", "-q", "origin", "main")

	ref := "refs/heads/main"
	run := func() (string, string, error) {
		output := filepath.Join(t.TempDir(), "output")
		cmd := exec.Command("bash", script)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GITHUB_ACTIONS=true", "GITHUB_OUTPUT="+output, "REF="+ref, "PENG_BIN="+peng)
		out, err := cmd.CombinedOutput()
		sha, _ := os.ReadFile(output)
		return string(out), strings.TrimSpace(string(sha)), err
	}
	out, sha, err := run()
	if err != nil {
		t.Fatalf("append.sh: %v\n%s", err, out)
	}
	if tip := runGit(t, remote, "rev-parse", "main"); sha != "sha="+tip {
		t.Fatalf("output %q, remote main is %s", sha, tip)
	}
	got := runGit(t, remote, "show", "main:.peng/migrations/order")
	if a, b := strings.Index(got, "1005_tags"), strings.Index(got, "1000_more"); a < 0 || b < a {
		t.Fatalf("order file on the remote:\n%s\noutput:\n%s", got, out)
	}
	if out, _, err = run(); err != nil || !strings.Contains(out, "Every migration") {
		t.Fatalf("second run: %v\n%s", err, out)
	}

	// It pushes only to a branch, and only the order file.
	before := runGit(t, remote, "for-each-ref")
	for _, ref = range []string{"refs/tags/v1.0.0", "refs/pull/12/merge"} {
		if out, _, err = run(); err == nil || !strings.Contains(out, "not for "+ref) {
			t.Fatalf("%s: %v\n%s", ref, err, out)
		}
	}
	ref = "refs/heads/main"
	config, err := os.ReadFile(filepath.Join(root, defaultConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, defaultConfigPath), append(config, "# x\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, _, err = run(); err == nil || !strings.Contains(out, "changed tracked files") {
		t.Fatalf("dirty checkout: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(root, defaultConfigPath), config, 0o644); err != nil {
		t.Fatal(err)
	}
	if after := runGit(t, remote, "for-each-ref"); after != before {
		t.Fatalf("the remote changed:\n%s\nwas:\n%s", after, before)
	}

	// Lines before a failure are pushed, and the job still fails.
	writeSQLiteMigration(t, migDir, "1007", "good", "CREATE TABLE good (id INTEGER);\n")
	writeSQLiteMigration(t, migDir, "1008", "bad", addTags)
	commitProject(t, root, "good and bad")
	runGit(t, root, "push", "-q", "origin", "main")
	if out, _, err = run(); err == nil {
		t.Fatalf("a failing migration passed:\n%s", out)
	}
	got = runGit(t, remote, "show", "main:.peng/migrations/order")
	if !strings.Contains(got, "1007_good") || strings.Contains(got, "1008_bad") {
		t.Fatalf("order file on the remote:\n%s", got)
	}
}
