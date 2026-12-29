package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func orderInit(t *testing.T) string {
	t.Helper()
	var out bytes.Buffer
	if err := runOrderTo(context.Background(), &out, []string{"init"}); err != nil {
		t.Fatalf("order init: %v\n%s", err, out.String())
	}
	return out.String()
}

func TestOrderInit(t *testing.T) {
	_, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "1000", "a", "CREATE TABLE a (id INTEGER);\n")
	writeSQLiteMigration(t, migDir, "1005", "b", "CREATE TABLE b (id INTEGER);\n")
	before, err := os.ReadFile(defaultConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	// It needs no database.
	t.Setenv("PENG_DATABASE_URL", "")
	orderInit(t)

	after, err := os.ReadFile(defaultConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(after), string(before)) || !strings.Contains(string(after), "\nrequire_order: true\n") {
		t.Fatalf("config = %s", after)
	}
	content, err := os.ReadFile(filepath.Join(migDir, "order"))
	if err != nil {
		t.Fatal(err)
	}
	a, b := strings.Index(string(content), "1000_a sha256:"), strings.Index(string(content), "1005_b sha256:")
	if a < 0 || b < a {
		t.Fatalf("order = %s", content)
	}
	if err := runOrderTo(context.Background(), &bytes.Buffer{}, []string{"init"}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second init: %v", err)
	}
}

func TestRequireOrderInYAML(t *testing.T) {
	for in, want := range map[string]string{
		"dialect: sqlite\nrequire_order: false # why\n": "dialect: sqlite\nrequire_order: true\n",
		"dialect: sqlite\r\nrequire_order: false\r\n":   "dialect: sqlite\r\nrequire_order: true\r\n",
		"dialect: sqlite": "dialect: sqlite\n\n# `peng up` fails if the migration order file is missing.\nrequire_order: true\n",
	} {
		got, err := requireOrderInYAML([]byte(in))
		if err != nil || string(got) != want {
			t.Errorf("%q -> %q, %v", in, got, err)
		}
	}
	if _, err := requireOrderInYAML([]byte("{dialect: sqlite}")); err == nil {
		t.Error("flow-style config: want an error, not a broken file")
	}
}

func TestOrder_UpStrictAndDev(t *testing.T) {
	ctx := context.Background()
	_, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "1005", "b", "CREATE TABLE b (id INTEGER);\n")
	orderInit(t)
	writeSQLiteMigration(t, migDir, "1000", "a", "CREATE TABLE a (id INTEGER);\n")
	if err := os.WriteFile(filepath.Join(migDir, "1000_a.down.sql"), []byte("DROP TABLE a;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Strict up fails before the preview asks anything.
	var out bytes.Buffer
	err := runUpTo(ctx, &out, strings.NewReader("y\n"), nil)
	if err == nil || !strings.Contains(err.Error(), "--dev") || strings.Contains(out.String(), "Apply these") {
		t.Fatalf("strict up: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--dev", "--no-preview"}); err != nil {
		t.Fatal(err)
	}
	if b, a := strings.Index(out.String(), "1005_b"), strings.Index(out.String(), "1000_a"); b < 0 || a < b {
		t.Fatalf("up --dev = %s", out.String())
	}
	out.Reset()
	if err := runStatusTo(ctx, &out, nil); err != nil || !strings.Contains(out.String(), "not in the order file") {
		t.Fatalf("status: %v\n%s", err, out.String())
	}

	// A refused redo reverts nothing.
	if err := runRedoTo(ctx, &out, nil); err == nil {
		t.Fatal("strict redo succeeded")
	}
	out.Reset()
	if err := runStatusTo(ctx, &out, nil); err != nil || !strings.Contains(out.String(), "2 applied, 0 pending") {
		t.Fatalf("status after a refused redo: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := runRedoTo(ctx, &out, []string{"--dev"}); err != nil || !strings.Contains(out.String(), "Reverted 1000_a") {
		t.Fatalf("redo --dev: %v\n%s", err, out.String())
	}
}

func TestOrder_DevWarnsWhenMainMoved(t *testing.T) {
	ctx := context.Background()
	_, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "1000", "a", "CREATE TABLE a (id INTEGER);\n")
	if err := runUpTo(ctx, &bytes.Buffer{}, strings.NewReader(""), []string{"--no-preview"}); err != nil {
		t.Fatal(err)
	}
	writeSQLiteMigration(t, migDir, "0900", "z", "CREATE TABLE z (id INTEGER);\n")
	orderInit(t)
	var out bytes.Buffer
	// Interactive: the warning comes before the question. Decline it.
	if err := runUpTo(ctx, &out, strings.NewReader("n\n"), []string{"--dev"}); err != nil {
		t.Fatal(err)
	}
	if warning, question := strings.Index(out.String(), "0900_z comes before"), strings.Index(out.String(), "Apply these"); warning < 0 || question < warning {
		t.Fatalf("want the warning before the question:\n%s", out.String())
	}

	withProviderForTest(t, func(s *mcpServer) {
		res, _ := s.handleMigrateUp(ctx, callToolReq("migrate_up", nil))
		if !res.IsError {
			t.Fatalf("strict migrate_up succeeded: %s", resultText(res))
		}
		res, _ = s.handleMigrateUp(ctx, callToolReq("migrate_up", map[string]any{"dev": true}))
		if res.IsError || !strings.Contains(resultText(res), "0900_z comes before") {
			t.Fatalf("migrate_up dev = %s", resultText(res))
		}
	})
}

func TestOrder_MissingFileAndUnsupportedCommands(t *testing.T) {
	ctx := context.Background()
	_, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "1000", "a", "CREATE TABLE a (id INTEGER);\n")
	orderInit(t)
	for name, run := range map[string]func() error{
		"squash plan":         func() error { return runSquash(ctx, []string{"plan"}) },
		"squash create":       func() error { return runSquash(ctx, []string{"create", "--confirm"}) },
		"squash mark-applied": func() error { return runSquash(ctx, []string{"mark-applied", "--confirm"}) },
		"adopt": func() error {
			return runAdoptTo(ctx, &bytes.Buffer{}, strings.NewReader(""), []string{"--yes", "--force", migDir})
		},
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "not supported yet") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := os.Remove(filepath.Join(migDir, "order")); err != nil {
		t.Fatal(err)
	}
	err := runUpTo(ctx, &bytes.Buffer{}, strings.NewReader(""), []string{"--no-preview"})
	if err == nil || !strings.Contains(err.Error(), "is missing") {
		t.Fatalf("up without the order file: %v", err)
	}
}

func withProviderForTest(t *testing.T, fn func(*mcpServer)) {
	t.Helper()
	if err := withProvider(context.Background(), func(p Provider) error {
		fn(&mcpServer{provider: p})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// With nothing applied there is nothing to redo: pending migrations stay
// pending.
func TestMCPRedo_NothingApplied(t *testing.T) {
	ctx := context.Background()
	_, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "1000", "a", "CREATE TABLE a (id INTEGER);\n")
	withProviderForTest(t, func(s *mcpServer) {
		res, _ := s.handleMigrateRedo(ctx, callToolReq("migrate_redo", map[string]any{"confirm": true}))
		if res.IsError {
			t.Fatalf("redo: %s", resultText(res))
		}
		if n, err := pendingCount(ctx, s.provider); err != nil || n != 1 {
			t.Fatalf("pending = %d, %v; want 1", n, err)
		}
	})
}

func TestOrderInit_LineEndingsAndMissingDirectory(t *testing.T) {
	_, migDir := initSQLiteProject(t)
	orderInit(t)
	got, err := os.ReadFile(filepath.Join(migDir, ".gitattributes"))
	if err != nil || !strings.Contains(string(got), "*.sql -text\n") {
		t.Fatalf(".gitattributes = %q, %v", got, err)
	}

	_, migDir = initSQLiteProject(t)
	if err := os.RemoveAll(migDir); err != nil {
		t.Fatal(err)
	}
	if err := runOrderTo(context.Background(), &bytes.Buffer{}, []string{"init"}); err == nil {
		t.Fatal("order init without a migrations directory succeeded")
	}
	if _, err := os.Stat(migDir); !os.IsNotExist(err) {
		t.Fatalf("order init created the directory: %v", err)
	}
}

func TestUpDev_WithoutOrderFileHasNoOrderWarning(t *testing.T) {
	ctx := context.Background()
	_, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "1005", "b", "CREATE TABLE b (id INTEGER);\n")
	if err := runUpTo(ctx, &bytes.Buffer{}, strings.NewReader(""), []string{"--no-preview"}); err != nil {
		t.Fatal(err)
	}
	writeSQLiteMigration(t, migDir, "1000", "a", "CREATE TABLE a (id INTEGER);\n")
	var out bytes.Buffer
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--dev", "--no-preview"}); err == nil || strings.Contains(out.String(), "comes before") {
		t.Fatalf("up --dev: %v\n%s", err, out.String())
	}
}

func TestRequireOrderFor(t *testing.T) {
	_, migDir := initSQLiteProject(t)
	if requireOrderFor(defaultConfigPath, migDir) {
		t.Error("true before order init")
	}
	orderInit(t)
	if !requireOrderFor(defaultConfigPath, migDir) {
		t.Error("false after order init")
	}
	if requireOrderFor(defaultConfigPath, t.TempDir()) || requireOrderFor("missing.yaml", migDir) {
		t.Error("applied to another migrations directory or a missing config")
	}
}
