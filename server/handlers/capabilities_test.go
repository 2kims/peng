package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/server"
)

// Tests for the handlers that program against the dialect-neutral
// capabilities (peng.SQLRunner, peng.Describer, peng.Scratcher).

func newQueryMux(d *Deps) *server.Mux {
	m := server.NewMux()
	RegisterMeta(m, d)
	RegisterQuery(m, d)
	RegisterSchema(m, d)
	return m
}

// bodyJSON round-trips a response body through JSON, as the transports
// do, so assertions see exactly what a client sees.
func bodyJSON(t *testing.T, res server.Response) map[string]any {
	t.Helper()
	raw, err := json.Marshal(res.Body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal body %s: %v", raw, err)
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestQuery_SQLErrorReturns400WithCode(t *testing.T) {
	sqlErr := &peng.SQLError{
		Message:  `syntax error at or near "SELEC"`,
		Code:     "42601",
		Where:    "PL/pgSQL function f() line 3",
		Line:     1244,
		Position: 7,
		Err:      errors.New("driver error"),
	}
	cases := map[string]error{
		"bare":    sqlErr,
		"wrapped": fmt.Errorf("run: %w", sqlErr),
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			fp := &fakeProvider{sqlErr: err}
			m := newQueryMux(&Deps{Provider: fp})
			res := m.Dispatch(context.Background(), "POST", "/query", nil, nil,
				json.RawMessage(`{"sql":"SELEC 1"}`))
			if res.Status != 400 {
				t.Fatalf("status = %d, want 400 (body %+v)", res.Status, res.Body)
			}
			body := bodyJSON(t, res)
			wantKeys := []string{"detail", "line", "position", "sqlstate", "status", "title", "type", "where"}
			if got := sortedKeys(body); !reflect.DeepEqual(got, wantKeys) {
				t.Errorf("body keys = %v, want %v", got, wantKeys)
			}
			want := map[string]any{
				"type":     "about:blank",
				"title":    "sql error",
				"status":   float64(400),
				"detail":   `syntax error at or near "SELEC"`,
				"sqlstate": "42601",
				"where":    "PL/pgSQL function f() line 3",
				"line":     float64(1244),
				"position": float64(7),
			}
			for k, v := range want {
				if body[k] != v {
					t.Errorf("body[%q] = %#v, want %#v", k, body[k], v)
				}
			}
			if fp.sqlCalls != 1 || fp.lastSQL != "SELEC 1" {
				t.Errorf("RunSQL calls = %d, sql = %q", fp.sqlCalls, fp.lastSQL)
			}
		})
	}
}

func TestQuery_OtherErrorReturns500(t *testing.T) {
	cases := map[string]struct {
		err        error
		wantDetail string
	}{
		"plain":    {errors.New("connection refused"), "connection refused"},
		"deadline": {fmt.Errorf("timeout: %w", context.DeadlineExceeded), "timeout: context deadline exceeded"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			m := newQueryMux(&Deps{Provider: &fakeProvider{sqlErr: c.err}})
			res := m.Dispatch(context.Background(), "POST", "/query", nil, nil,
				json.RawMessage(`{"sql":"SELECT 1"}`))
			if res.Status != 500 {
				t.Fatalf("status = %d, want 500 (body %+v)", res.Status, res.Body)
			}
			body := bodyJSON(t, res)
			wantKeys := []string{"detail", "status", "title", "type"}
			if got := sortedKeys(body); !reflect.DeepEqual(got, wantKeys) {
				t.Errorf("body keys = %v, want %v", got, wantKeys)
			}
			if body["title"] != "query failed" {
				t.Errorf("title = %#v, want %q", body["title"], "query failed")
			}
			if body["detail"] != c.wantDetail {
				t.Errorf("detail = %#v, want %q", body["detail"], c.wantDetail)
			}
			if body["status"] != float64(500) {
				t.Errorf("status field = %#v, want 500", body["status"])
			}
		})
	}
}

func TestQuery_PassesRowLimitAndDefaults(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantLimit int
		wantTmo   time.Duration
	}{
		{"omitted", `{"sql":"SELECT 1"}`, 1000, 30 * time.Second},
		{"zero", `{"sql":"SELECT 1","row_limit":0,"timeout_ms":0}`, 1000, 30 * time.Second},
		{"negative", `{"sql":"SELECT 1","row_limit":-5,"timeout_ms":-1}`, 1000, 30 * time.Second},
		{"explicit", `{"sql":"SELECT 1","row_limit":50,"timeout_ms":5000}`, 50, 5 * time.Second},
		{"at_max", `{"sql":"SELECT 1","row_limit":100000}`, 100000, 30 * time.Second},
		{"over_max", `{"sql":"SELECT 1","row_limit":100001}`, 1000, 30 * time.Second},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fp := &fakeProvider{}
			m := newQueryMux(&Deps{Provider: fp})
			before := time.Now()
			res := m.Dispatch(context.Background(), "POST", "/query", nil, nil, json.RawMessage(c.body))
			if res.Status != 200 {
				t.Fatalf("status = %d (body %+v)", res.Status, res.Body)
			}
			if fp.sqlCalls != 1 {
				t.Fatalf("RunSQL calls = %d, want 1", fp.sqlCalls)
			}
			if fp.lastSQL != "SELECT 1" {
				t.Errorf("sql = %q", fp.lastSQL)
			}
			if fp.lastLimit != c.wantLimit {
				t.Errorf("rowLimit = %d, want %d", fp.lastLimit, c.wantLimit)
			}
			if !fp.lastSQLCtxD {
				t.Fatalf("RunSQL ctx has no deadline")
			}
			// The deadline should be ~timeout after the request started.
			got := fp.lastSQLDeadline.Sub(before)
			if got < c.wantTmo-time.Second || got > c.wantTmo+time.Second {
				t.Errorf("deadline in %v, want ~%v", got, c.wantTmo)
			}
		})
	}

	t.Run("result_passthrough", func(t *testing.T) {
		fp := &fakeProvider{sqlResult: &peng.SQLResult{
			Columns:      []peng.SQLColumn{{Name: "id", DBType: "int4"}},
			Rows:         [][]any{{1}, {2}},
			RowsAffected: 7,
			Truncated:    true,
		}}
		m := newQueryMux(&Deps{Provider: fp})
		res := m.Dispatch(context.Background(), "POST", "/query", nil, nil,
			json.RawMessage(`{"sql":"SELECT id FROM t","row_limit":2}`))
		if res.Status != 200 {
			t.Fatalf("status = %d (body %+v)", res.Status, res.Body)
		}
		body := bodyJSON(t, res)
		wantKeys := []string{"columns", "duration_ms", "rows", "rows_affected", "truncated"}
		if got := sortedKeys(body); !reflect.DeepEqual(got, wantKeys) {
			t.Errorf("body keys = %v, want %v", got, wantKeys)
		}
		raw, _ := json.Marshal(map[string]any{"columns": body["columns"], "rows": body["rows"]})
		if want := `{"columns":[{"db_type":"int4","name":"id"}],"rows":[[1],[2]]}`; string(raw) != want {
			t.Errorf("columns/rows = %s, want %s", raw, want)
		}
		if body["rows_affected"] != float64(7) || body["truncated"] != true {
			t.Errorf("rows_affected/truncated = %#v/%#v", body["rows_affected"], body["truncated"])
		}
	})

	t.Run("nil_slices_render_as_arrays", func(t *testing.T) {
		fp := &fakeProvider{sqlResult: &peng.SQLResult{}}
		m := newQueryMux(&Deps{Provider: fp})
		res := m.Dispatch(context.Background(), "POST", "/query", nil, nil,
			json.RawMessage(`{"sql":"CREATE TABLE t (id int)"}`))
		raw, err := json.Marshal(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"columns":[]`) || !strings.Contains(string(raw), `"rows":[]`) {
			t.Errorf("body = %s, want empty arrays for columns and rows", raw)
		}
	})

	t.Run("nil_result_is_500", func(t *testing.T) {
		fp := &fakeProvider{sqlNilResult: true}
		m := newQueryMux(&Deps{Provider: fp})
		res := m.Dispatch(context.Background(), "POST", "/query", nil, nil,
			json.RawMessage(`{"sql":"SELECT 1"}`))
		if res.Status != 500 {
			t.Fatalf("status = %d, want 500 (body %+v)", res.Status, res.Body)
		}
		if body := bodyJSON(t, res); body["title"] != "query failed" {
			t.Errorf("title = %#v, want %q", body["title"], "query failed")
		}
	})

	t.Run("bad_requests_do_not_run_sql", func(t *testing.T) {
		fp := &fakeProvider{}
		m := newQueryMux(&Deps{Provider: fp})
		for _, b := range []string{`{"sql":""}`, `{"sql":`} {
			res := m.Dispatch(context.Background(), "POST", "/query", nil, nil, json.RawMessage(b))
			if res.Status != 400 {
				t.Errorf("%s: status = %d, want 400", b, res.Status)
			}
		}
		if fp.sqlCalls != 0 {
			t.Errorf("RunSQL called %d times for invalid requests", fp.sqlCalls)
		}
	})
}

func TestInfo_ReportsProviderDialectAndLock(t *testing.T) {
	cases := []struct {
		name               string
		provider           Provider
		wantDialect, wantL string
	}{
		// Values no dialect uses, so a hardcoded dialect→lock mapping
		// (or a hardcoded "postgres"/"advisory") would fail.
		{"fake", &fakeProvider{dialect: "fakedb", lockKind: "fake-lock"}, "fakedb", "fake-lock"},
		{"fake_mismatched", &fakeProvider{dialect: peng.DialectPostgres, lockKind: "fake-lock"}, "postgres", "fake-lock"},
		{"no_provider", nil, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newQueryMux(&Deps{Provider: c.provider})
			res := m.Dispatch(context.Background(), "GET", "/info", nil, nil, nil)
			if res.Status != 200 {
				t.Fatalf("status = %d", res.Status)
			}
			body := bodyJSON(t, res)
			if body["dialect"] != c.wantDialect {
				t.Errorf("dialect = %#v, want %q", body["dialect"], c.wantDialect)
			}
			if body["locker"] != c.wantL {
				t.Errorf("locker = %#v, want %q", body["locker"], c.wantL)
			}
			wantKeys := []string{"dialect", "has_scratch", "live_dsn_summary", "locker", "migrations_dir", "seeds_dir"}
			if got := sortedKeys(body); !reflect.DeepEqual(got, wantKeys) {
				t.Errorf("body keys = %v, want %v", got, wantKeys)
			}
		})
	}
}

func TestSchemaPreview_UsesProviderScratcher(t *testing.T) {
	for _, includeModels := range []bool{false, true} {
		t.Run(fmt.Sprintf("include_models=%v", includeModels), func(t *testing.T) {
			fp := &fakeProvider{scratchDSN: "scratch://from-provider", previewDiff: "+ table t", requireScratchAlive: t}
			m := newQueryMux(&Deps{Provider: fp, LiveDSN: "live://configured"})
			reqBody, _ := json.Marshal(map[string]any{"include_models": includeModels})
			res := m.Dispatch(context.Background(), "POST", "/schema/preview", nil, nil, reqBody)
			if res.Status != 200 {
				t.Fatalf("status = %d (body %+v)", res.Status, res.Body)
			}
			if fp.scratchCalls != 1 {
				t.Fatalf("WithScratch calls = %d, want 1", fp.scratchCalls)
			}
			if fp.scratchAlive {
				t.Errorf("scratch still alive after the request")
			}
			if fp.scratchLiveDSN != "live://configured" {
				t.Errorf("WithScratch liveDSN = %q", fp.scratchLiveDSN)
			}
			if fp.previewLive != "live://configured" || fp.previewScratch != "scratch://from-provider" {
				t.Errorf("preview called with live=%q scratch=%q", fp.previewLive, fp.previewScratch)
			}
			body := bodyJSON(t, res)
			if body["diff"] != "+ table t" {
				t.Errorf("diff = %#v", body["diff"])
			}
			_, hasBefore := body["before"]
			if hasBefore != includeModels {
				t.Errorf("before present = %v, want %v", hasBefore, includeModels)
			}
		})
	}

	t.Run("configured_scratch_skips_scratcher", func(t *testing.T) {
		fp := &fakeProvider{scratchDSN: "scratch://from-provider"}
		m := newQueryMux(&Deps{Provider: fp, LiveDSN: "live://configured", ScratchDSN: "scratch://configured"})
		res := m.Dispatch(context.Background(), "POST", "/schema/preview", nil, nil, nil)
		if res.Status != 200 {
			t.Fatalf("status = %d (body %+v)", res.Status, res.Body)
		}
		if fp.scratchCalls != 0 {
			t.Errorf("WithScratch called %d times despite a configured scratch DSN", fp.scratchCalls)
		}
		if fp.previewScratch != "scratch://configured" {
			t.Errorf("preview scratch = %q", fp.previewScratch)
		}
	})

	t.Run("scratcher_error_is_500", func(t *testing.T) {
		fp := &failingScratcher{fakeProvider: &fakeProvider{}}
		m := newQueryMux(&Deps{Provider: fp, LiveDSN: "live://configured"})
		res := m.Dispatch(context.Background(), "POST", "/schema/preview", nil, nil, nil)
		if res.Status != 500 {
			t.Fatalf("status = %d, want 500", res.Status)
		}
		if body := bodyJSON(t, res); !strings.Contains(fmt.Sprint(body["detail"]), "no scratch for you") {
			t.Errorf("detail = %#v", body["detail"])
		}
	})
}

// failingScratcher is a fakeProvider whose WithScratch fails before
// calling fn.
type failingScratcher struct{ *fakeProvider }

func (f *failingScratcher) WithScratch(context.Context, string, func(string) error) error {
	return errors.New("no scratch for you")
}
