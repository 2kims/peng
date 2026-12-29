//go:build integration

package cli_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng/cli"
	"github.com/2kims/peng/internal/integtest"
)

func TestOrderVerifyAndAppend_Postgres(t *testing.T) {
	pool := integtest.StartPostgres(t)
	defer pool.Close()
	dsn := dsnFromPool(t, pool)
	root := chdirToTempProject(t, "order.example")
	ctx := context.Background()
	mustDispatch(t, ctx, "init")
	t.Setenv("PENG_SCRATCH_DSN", dsn)

	migDir := filepath.Join(root, ".peng", "migrations")
	write := func(id, up string) {
		t.Helper()
		for name, body := range map[string]string{id + ".up.sql": up, id + ".down.sql": "SELECT 1;"} {
			if err := os.WriteFile(filepath.Join(migDir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write("0900_base", "CREATE TABLE users (id BIGINT PRIMARY KEY, email TEXT);")
	mustDispatch(t, ctx, "order", "init")
	git("init", "-q", "-b", "main")
	git("add", "-A")
	git("commit", "-q", "-m", "base")

	write("1005_drop_email", "ALTER TABLE users DROP COLUMN email;")
	mustDispatch(t, ctx, "order", "verify", "--base", "main")
	git("add", "-A")
	git("commit", "-q", "-m", "drop")
	write("1000_index_email", "CREATE INDEX users_email ON users (email);")
	err := cli.Dispatch(ctx, []string{"order", "verify", "--base", "main"})
	if err == nil || !strings.Contains(err.Error(), "1000_index_email does not work on top of main") {
		t.Fatalf("verify: %v", err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "index")
	err = cli.Dispatch(ctx, []string{"order", "append"})
	if err == nil || !strings.Contains(err.Error(), "1000_index_email fails") {
		t.Fatalf("append: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(migDir, "order"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "1005_drop_email") || strings.Contains(string(content), "1000_index_email") {
		t.Fatalf("order file:\n%s", content)
	}

	// A role outlives the replay's database, so the second one explains it.
	git("reset", "-q", "--hard", "HEAD~1")
	write("1001_role", "CREATE ROLE peng_order_test;")
	mustDispatch(t, ctx, "order", "verify", "--base", "main")
	err = cli.Dispatch(ctx, []string{"order", "verify", "--base", "main"})
	if err == nil || !strings.Contains(err.Error(), "Create it only if it is missing") {
		t.Fatalf("role: %v", err)
	}
	write("1001_role", "DO $$ BEGIN\n  CREATE ROLE peng_order_test;\nEXCEPTION WHEN duplicate_object THEN NULL;\nEND $$;")
	mustDispatch(t, ctx, "order", "verify", "--base", "main")

	// The server's own database is untouched and no scratch one is left.
	if tableExists(t, pool, "users") {
		t.Fatal("the replay ran in the database the scratch DSN names")
	}
	var databases int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE NOT datistemplate AND datname NOT IN ('postgres', current_database())").Scan(&databases); err != nil {
		t.Fatal(err)
	}
	if databases != 0 {
		t.Fatalf("%d scratch database(s) left", databases)
	}
}
