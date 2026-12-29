package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/eventbus"
	"github.com/2kims/peng/internal/order"
	"github.com/2kims/peng/server"
)

// fakeProvider stubs the Provider interface for handler unit tests.
type fakeProvider struct {
	statuses []peng.MigrationStatus
	drift    peng.DriftReport

	// RunSQL stub: returns sqlResult/sqlErr and records its arguments.
	sqlResult       *peng.SQLResult
	sqlNilResult    bool // return (nil, nil), violating the SQLRunner contract
	sqlErr          error
	sqlCalls        int
	lastSQL         string
	lastLimit       int
	lastSQLCtxD     bool      // the ctx passed to RunSQL had a deadline
	lastSQLDeadline time.Time // ...and this was it

	// Describer stub.
	dialect  string
	lockKind string

	// Scratcher stub: hands fn scratchDSN and records the live DSN.
	// scratchAlive is true only while fn runs, i.e. while the scratch
	// database would exist.
	scratchDSN     string
	scratchCalls   int
	scratchLiveDSN string
	scratchAlive   bool
	// When set, SchemaPreview/SchemaPreviewModels fail this test if
	// they run outside a WithScratch callback.
	requireScratchAlive *testing.T

	// SchemaPreview stub: records the DSNs it was called with.
	previewDiff    string
	previewLive    string
	previewScratch string
}

func (f *fakeProvider) Status(ctx context.Context) ([]peng.MigrationStatus, error) {
	return f.statuses, nil
}
func (f *fakeProvider) Drift(ctx context.Context) (peng.DriftReport, error) {
	return f.drift, nil
}
func (f *fakeProvider) SchemaModel(ctx context.Context) (*peng.Schema, error) {
	return &peng.Schema{}, nil
}
func (f *fakeProvider) checkScratchAlive(method string) error {
	if f.requireScratchAlive != nil && !f.scratchAlive {
		f.requireScratchAlive.Errorf("%s called while no scratch database exists", method)
		return errors.New("scratch database not alive")
	}
	return nil
}
func (f *fakeProvider) SchemaPreview(ctx context.Context, live, scratch string) (string, error) {
	f.previewLive, f.previewScratch = live, scratch
	if err := f.checkScratchAlive("SchemaPreview"); err != nil {
		return "", err
	}
	return f.previewDiff, nil
}
func (f *fakeProvider) SchemaPreviewModels(ctx context.Context, live, scratch string) (string, *peng.Schema, *peng.Schema, error) {
	f.previewLive, f.previewScratch = live, scratch
	if err := f.checkScratchAlive("SchemaPreviewModels"); err != nil {
		return "", nil, nil, err
	}
	return f.previewDiff, &peng.Schema{}, &peng.Schema{}, nil
}
func (f *fakeProvider) RunSQL(ctx context.Context, sql string, rowLimit int) (*peng.SQLResult, error) {
	f.sqlCalls++
	f.lastSQL, f.lastLimit = sql, rowLimit
	f.lastSQLDeadline, f.lastSQLCtxD = ctx.Deadline()
	if f.sqlErr != nil {
		return nil, f.sqlErr
	}
	if f.sqlNilResult {
		return nil, nil
	}
	if f.sqlResult != nil {
		return f.sqlResult, nil
	}
	return &peng.SQLResult{}, nil
}
func (f *fakeProvider) Dialect() string  { return f.dialect }
func (f *fakeProvider) LockKind() string { return f.lockKind }
func (f *fakeProvider) WithScratch(ctx context.Context, liveDSN string, fn func(scratchDSN string) error) error {
	f.scratchCalls++
	f.scratchLiveDSN = liveDSN
	f.scratchAlive = true
	defer func() { f.scratchAlive = false }()
	return fn(f.scratchDSN)
}
func (f *fakeProvider) Close() {}

// The fake must keep satisfying the handlers' Provider interface.
var _ Provider = (*fakeProvider)(nil)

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
		Provider: &fakeProvider{statuses: []peng.MigrationStatus{
			{Migration: peng.Migration{Version: "1", Name: "a"}, Applied: true},
			{Migration: peng.Migration{Version: "2", Name: "b"}, Applied: false},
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
	migs := body["migrations"].([]peng.MigrationStatus)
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
		"name":     "add_users",
		"up_sql":   "CREATE TABLE users(id int);",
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
	_, err := peng.CreateMigration(dir, "x", nil)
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
		Provider: &fakeProvider{statuses: []peng.MigrationStatus{
			{Migration: peng.Migration{Version: version, Name: "x"}, Applied: true},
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
			statuses: []peng.MigrationStatus{
				{Migration: peng.Migration{Version: "1", Name: "a"}, Applied: true},
				{Migration: peng.Migration{Version: "3", Name: "c"}, Applied: true},
				{Migration: peng.Migration{Version: "2", Name: "b"}, Applied: false},
			},
			drift: peng.DriftReport{Issues: []peng.DriftIssue{
				{Kind: peng.DriftOutOfOrder, Version: "2", Name: "b"},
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
	report := res.Body.(peng.DriftReport)
	if len(report.Issues) != 1 {
		t.Errorf("issues: %d", len(report.Issues))
	}
}

// A migration in the order file is read-only whether or not this database
// has applied it: a shared one may have.
func TestOrderedMigrationIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	m, err := peng.CreateMigration(dir, "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(order.Path(dir), []byte(order.Format([]order.Entry{order.EntryFor(m)})), 0o644); err != nil {
		t.Fatal(err)
	}
	mux := newTestMux(t, &Deps{MigrationsDir: dir, Bus: eventbus.New(), Provider: &fakeProvider{}})
	patch := []byte(`{"up_sql":"SELECT 1;"}`)
	if res := mux.Dispatch(context.Background(), "PUT", "/migrations/"+m.Version, nil, nil, patch); res.Status != 409 {
		t.Errorf("PUT status: %d, body: %+v", res.Status, res.Body)
	}
	if res := mux.Dispatch(context.Background(), "DELETE", "/migrations/"+m.Version, nil, nil, nil); res.Status != 409 {
		t.Errorf("DELETE status: %d, body: %+v", res.Status, res.Body)
	}
	if _, err := os.Stat(m.UpPath); err != nil {
		t.Errorf("file was removed: %v", err)
	}

	// Writing back the SQL the line was made from repairs an edited file.
	if err := os.WriteFile(m.UpPath, []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	restore, err := json.Marshal(map[string]string{"up_sql": m.UpSQL})
	if err != nil {
		t.Fatal(err)
	}
	if res := mux.Dispatch(context.Background(), "PUT", "/migrations/"+m.Version, nil, nil, restore); res.Status != 200 {
		t.Errorf("restoring PUT status: %d, body: %+v", res.Status, res.Body)
	}
}
