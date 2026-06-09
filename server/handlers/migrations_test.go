package handlers

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/2kims/gindog"
	"github.com/2kims/gindog/eventbus"
	"github.com/2kims/gindog/server"
)

// fakeProvider stubs the Provider interface for handler unit tests.
type fakeProvider struct {
	statuses []gindog.MigrationStatus
	drift    gindog.DriftReport
}

func (f *fakeProvider) Status(ctx context.Context) ([]gindog.MigrationStatus, error) {
	return f.statuses, nil
}
func (f *fakeProvider) Drift(ctx context.Context) (gindog.DriftReport, error) {
	return f.drift, nil
}
func (f *fakeProvider) SchemaModel(ctx context.Context) (*gindog.Schema, error) {
	return &gindog.Schema{}, nil
}
func (f *fakeProvider) SchemaPreview(ctx context.Context, _, _ string) (string, error) {
	return "", nil
}
func (f *fakeProvider) SchemaPreviewModels(ctx context.Context, _, _ string) (string, *gindog.Schema, *gindog.Schema, error) {
	return "", &gindog.Schema{}, &gindog.Schema{}, nil
}
func (f *fakeProvider) Pool() *pgxpool.Pool { return nil }
func (f *fakeProvider) Close()              {}

func newTestMux(t *testing.T, d *Deps) *server.Mux {
	t.Helper()
	m := server.NewMux()
	RegisterMeta(m, d)
	RegisterMigrations(m, d)
	RegisterSchema(m, d)
	return m
}

func TestListMigrations(t *testing.T) {
	d := &Deps{
		Provider: &fakeProvider{statuses: []gindog.MigrationStatus{
			{Migration: gindog.Migration{Version: "1", Name: "a"}, Applied: true},
			{Migration: gindog.Migration{Version: "2", Name: "b"}, Applied: false},
		}},
		MigrationsDir: t.TempDir(),
		Bus:           eventbus.New(),
	}
	mux := newTestMux(t, d)
	res := mux.Dispatch(context.Background(), "GET", "/migrations", nil, nil, nil)
	if res.Status != 200 {
		t.Fatalf("status: %d", res.Status)
	}
	body := res.Body.(map[string]any)
	migs := body["migrations"].([]gindog.MigrationStatus)
	if len(migs) != 2 {
		t.Errorf("want 2 entries, got %d", len(migs))
	}
}

func TestCreateMigrationHandler(t *testing.T) {
	dir := t.TempDir()
	d := &Deps{MigrationsDir: dir, Bus: eventbus.New()}
	sub := d.Bus.Subscribe(8)
	defer sub.Close()

	mux := newTestMux(t, d)
	body, _ := json.Marshal(map[string]string{
		"name":    "add_users",
		"up_sql":  "CREATE TABLE users(id int);",
		"down_sql": "DROP TABLE users;",
	})
	res := mux.Dispatch(context.Background(), "POST", "/migrations", nil, nil, body)
	if res.Status != 201 {
		t.Fatalf("status: %d, body: %+v", res.Status, res.Body)
	}
	resp := res.Body.(map[string]any)
	upPath := resp["up_path"].(string)
	if !strings.HasPrefix(filepath.Base(upPath), resp["version"].(string)) {
		t.Errorf("filename doesn't carry version: %s", upPath)
	}
	content, _ := os.ReadFile(upPath)
	if string(content) != "CREATE TABLE users(id int);" {
		t.Errorf("up.sql body: %q", content)
	}
	// Event fires.
	select {
	case ev := <-sub.Ch:
		if ev.Kind != "migration_added" {
			t.Errorf("event kind: %q", ev.Kind)
		}
	default:
		t.Errorf("no event published")
	}
}

func TestCreateMigrationInvalidName(t *testing.T) {
	d := &Deps{MigrationsDir: t.TempDir(), Bus: eventbus.New()}
	mux := newTestMux(t, d)
	body, _ := json.Marshal(map[string]string{"name": "CamelCase"})
	res := mux.Dispatch(context.Background(), "POST", "/migrations", nil, nil, body)
	if res.Status != 400 {
		t.Errorf("status: %d", res.Status)
	}
}

func TestGetAndUpdateMigration(t *testing.T) {
	dir := t.TempDir()
	d := &Deps{MigrationsDir: dir, Bus: eventbus.New()}
	mux := newTestMux(t, d)

	// Create via handler so we have something to read back.
	created, _ := json.Marshal(map[string]string{
		"name":   "foo",
		"up_sql": "CREATE TABLE foo();",
	})
	res := mux.Dispatch(context.Background(), "POST", "/migrations", nil, nil, created)
	version := res.Body.(map[string]any)["version"].(string)

	// GET back.
	res = mux.Dispatch(context.Background(), "GET", "/migrations/"+version, nil, nil, nil)
	if res.Status != 200 {
		t.Fatalf("get status: %d", res.Status)
	}
	got := res.Body.(map[string]any)
	if got["up_sql"].(string) != "CREATE TABLE foo();" {
		t.Errorf("up_sql round-trip: %q", got["up_sql"])
	}

	// PUT new bodies.
	patch, _ := json.Marshal(map[string]string{
		"up_sql": "CREATE TABLE foo(id int);",
	})
	res = mux.Dispatch(context.Background(), "PUT", "/migrations/"+version, nil, nil, patch)
	if res.Status != 200 {
		t.Fatalf("put status: %d, body: %+v", res.Status, res.Body)
	}

	// Re-GET shows the edit.
	res = mux.Dispatch(context.Background(), "GET", "/migrations/"+version, nil, nil, nil)
	if res.Body.(map[string]any)["up_sql"] != "CREATE TABLE foo(id int);" {
		t.Errorf("edit not persisted")
	}
}

func TestDeleteAppliedRefused(t *testing.T) {
	dir := t.TempDir()
	// Pre-create a migration on disk.
	_, err := gindog.CreateMigration(dir, "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Find its version from disk.
	entries, _ := os.ReadDir(dir)
	var version string
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(n, ".up.sql") {
			version = strings.SplitN(n, "_", 2)[0]
			break
		}
	}
	d := &Deps{
		MigrationsDir: dir,
		Bus:           eventbus.New(),
		Provider: &fakeProvider{statuses: []gindog.MigrationStatus{
			{Migration: gindog.Migration{Version: version, Name: "x"}, Applied: true},
		}},
	}
	mux := newTestMux(t, d)
	res := mux.Dispatch(context.Background(), "DELETE", "/migrations/"+version, nil, nil, nil)
	if res.Status != 409 {
		t.Errorf("status: %d, body: %+v", res.Status, res.Body)
	}
}

func TestHeadAndDrift(t *testing.T) {
	d := &Deps{
		Bus:           eventbus.New(),
		MigrationsDir: t.TempDir(),
		Provider: &fakeProvider{
			statuses: []gindog.MigrationStatus{
				{Migration: gindog.Migration{Version: "1", Name: "a"}, Applied: true},
				{Migration: gindog.Migration{Version: "3", Name: "c"}, Applied: true},
				{Migration: gindog.Migration{Version: "2", Name: "b"}, Applied: false},
			},
			drift: gindog.DriftReport{Issues: []gindog.DriftIssue{
				{Kind: gindog.DriftOutOfOrder, Version: "2", Name: "b"},
			}},
		},
	}
	mux := newTestMux(t, d)

	res := mux.Dispatch(context.Background(), "GET", "/migrations/head", nil, nil, nil)
	if res.Status != 200 {
		t.Fatalf("status: %d", res.Status)
	}
	if got := res.Body.(map[string]any)["version"].(string); got != "3" {
		t.Errorf("head version: %q", got)
	}

	res = mux.Dispatch(context.Background(), "GET", "/migrations/drift", nil, nil, nil)
	if res.Status != 200 {
		t.Fatalf("status: %d", res.Status)
	}
	report := res.Body.(gindog.DriftReport)
	if len(report.Issues) != 1 {
		t.Errorf("issues: %d", len(report.Issues))
	}
}
