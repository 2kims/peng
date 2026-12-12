package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUp_RequireDirFailsOnEmptyDirectory(t *testing.T) {
	ctx := context.Background()
	initSQLiteProject(t)
	var out bytes.Buffer
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--json"}); err != nil {
		t.Fatalf("default up on an empty directory: %v", err)
	}
	out.Reset()
	err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--json", "--require-dir"})
	if err == nil || !strings.Contains(err.Error(), "holds no migrations") {
		t.Fatalf("up --require-dir: %v\n%s", err, out.String())
	}
	if err := runStatusTo(ctx, &out, []string{"--require-dir"}); err == nil {
		t.Fatal("status --require-dir on an empty directory succeeded")
	}
}

func TestUp_AtomicAndGuards(t *testing.T) {
	ctx := context.Background()
	_, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "20260101000001", "one", "CREATE TABLE one (id INTEGER);\n")
	writeSQLiteMigration(t, migDir, "20260101000002", "bad", "INSERT INTO missing_table VALUES (1);\n")
	var out bytes.Buffer
	err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--json", "--atomic"})
	var res struct {
		Applied  []migrationOut `json:"applied"`
		Warnings []string       `json:"warnings"`
	}
	if jerr := json.Unmarshal(out.Bytes(), &res); jerr != nil || err == nil || len(res.Applied) != 0 {
		t.Fatalf("up --atomic: %v, %v\n%s", err, jerr, out.String())
	}
	writeSQLiteMigration(t, migDir, "20260101000002", "bad", "CREATE TABLE two (id INTEGER);\n")
	out.Reset()
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--json", "--atomic"}); err != nil {
		t.Fatalf("up --atomic: %v\n%s", err, out.String())
	}

	// An edited applied file: warn proceeds and reports it, error refuses.
	if err := os.WriteFile(filepath.Join(migDir, "20260101000001_one.up.sql"), []byte("CREATE TABLE one (id INTEGER);\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--json", "--checksum-changed", "warn"}); err != nil {
		t.Fatalf("up --checksum-changed warn: %v\n%s", err, out.String())
	}
	res.Warnings = nil
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || len(res.Warnings) != 1 {
		t.Fatalf("warnings: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--json", "--checksum-changed", "error"}); err == nil {
		t.Fatalf("up --checksum-changed error succeeded\n%s", out.String())
	}
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--json", "--newer", "bogus"}); err == nil {
		t.Fatal("up --newer bogus succeeded")
	}

	// drift --json exits 0 with issues unless --exit-code.
	out.Reset()
	if err := runDriftTo(ctx, &out, []string{"--json"}); err != nil {
		t.Fatalf("drift --json: %v", err)
	}
	if err := runDriftTo(ctx, &out, []string{"--json", "--exit-code"}); err == nil {
		t.Fatal("drift --json --exit-code with drift succeeded")
	}
}
