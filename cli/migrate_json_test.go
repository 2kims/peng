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

// A failed `up --json` still prints the JSON result, and also returns
// the error so the process exits 1.
func TestUpJSON_FailureReturnsError(t *testing.T) {
	ctx := context.Background()
	_, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "20260101000001", "good", "CREATE TABLE good (id INTEGER);\n")
	writeSQLiteMigration(t, migDir, "20260101000002", "bad", "INSERT INTO missing_table VALUES (1);\n")

	var out bytes.Buffer
	err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--json"})
	if err == nil {
		t.Fatalf("up --json with a failing migration returned nil\n%s", out.String())
	}
	var res struct {
		Applied []migrationOut `json:"applied"`
		Error   string         `json:"error"`
	}
	if jerr := json.Unmarshal(out.Bytes(), &res); jerr != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", jerr, out.String())
	}
	if len(res.Applied) != 1 || res.Applied[0].Name != "good" {
		t.Errorf("applied = %+v, want only good", res.Applied)
	}
	if res.Error == "" || res.Error != err.Error() {
		t.Errorf("JSON error = %q, returned error = %q; want both set and equal", res.Error, err)
	}
}

// The same for `down --json`.
func TestDownJSON_FailureReturnsError(t *testing.T) {
	ctx := context.Background()
	_, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "20260101000001", "one", "CREATE TABLE one (id INTEGER);\n")
	if err := os.WriteFile(filepath.Join(migDir, "20260101000001_one.down.sql"), []byte("DROP TABLE missing_table;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--no-preview"}); err != nil {
		t.Fatalf("up: %v\n%s", err, out.String())
	}

	out.Reset()
	err := runDownTo(ctx, &out, []string{"--json"})
	if err == nil {
		t.Fatalf("down --json with a failing migration returned nil\n%s", out.String())
	}
	var res struct {
		Reverted *migrationOut `json:"reverted"`
		Error    string        `json:"error"`
	}
	if jerr := json.Unmarshal(out.Bytes(), &res); jerr != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", jerr, out.String())
	}
	if res.Error == "" || res.Error != err.Error() {
		t.Errorf("JSON error = %q, returned error = %q; want both set and equal", res.Error, err)
	}
}
