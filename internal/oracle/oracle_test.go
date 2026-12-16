//go:build pengoracle

package oracle

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng/sqlite"
)

func TestOracle_UpDownStatus(t *testing.T) { testUpDownStatus(t) }
func TestOracle_Drift(t *testing.T)        { testDrift(t) }
func TestOracle_ExitCodes(t *testing.T)    { testExitCodes(t) }
func TestOracle_Version(t *testing.T)      { testVersion(t) }
func TestOracle_LockTimeout(t *testing.T)  { testLockTimeout(t) }
func TestOracle_StdioBatch(t *testing.T)   { testStdioBatch(t) }

var reAppliedAtOut = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d*[1-9])?Z$`)

func statusRows(t *testing.T, r res) []map[string]any {
	t.Helper()
	if r.exit != ExitOK {
		t.Fatalf("status failed: %s", r.raw)
	}
	var out []map[string]any
	for _, e := range r.obj["migrations"].([]any) {
		out = append(out, e.(map[string]any))
	}
	return out
}

func testUpDownStatus(t *testing.T) {
	p := newProject(t)
	up1 := "CREATE TABLE a (x INTEGER);\n"
	p.mig("1", "a", up1, "DROP TABLE a;\n")
	p.mig("2", "b", "CREATE TABLE b (x INTEGER);\n", "DROP TABLE b;\n")

	// Status on a missing database: everything pending, nothing created.
	rows := statusRows(t, p.run("status"))
	if len(rows) != 2 || rows[0]["applied"] != false || rows[0]["applied_checksum"] != "" {
		t.Fatalf("status before up: %v", rows)
	}
	if rows[0]["current_checksum"] != sqlite.OracleChecksum(up1) {
		t.Errorf("current_checksum = %v, want %s", rows[0]["current_checksum"], sqlite.OracleChecksum(up1))
	}
	if _, err := os.Stat(p.dbPath()); !os.IsNotExist(err) {
		t.Fatalf("status created the database (stat: %v)", err)
	}

	r := p.run("up")
	if r.exit != ExitOK {
		t.Fatalf("up: %s", r.raw)
	}
	wantIDs(t, "applied", r.obj["applied"], "1_a", "2_b")
	if _, ok := r.obj["error"]; ok {
		t.Errorf("successful up has an error: %s", r.raw)
	}

	rows = statusRows(t, p.run("status"))
	for i, row := range rows {
		if row["applied"] != true {
			t.Errorf("row %d not applied: %v", i, row)
		}
		at, _ := row["applied_at"].(string)
		if !reAppliedAtOut.MatchString(at) {
			t.Errorf("row %d applied_at = %q", i, at)
		}
		if row["applied_checksum"] != row["current_checksum"] {
			t.Errorf("row %d checksums differ: %v", i, row)
		}
		for _, k := range []string{"checksum_changed", "out_of_order"} {
			if _, ok := row[k]; ok {
				t.Errorf("row %d has %s: %v", i, k, row)
			}
		}
	}

	// Nothing pending: applied is present and empty.
	r = p.run("up")
	if r.exit != ExitOK {
		t.Fatalf("second up: %s", r.raw)
	}
	wantIDs(t, "applied", r.obj["applied"])

	// An edited file shows checksum_changed.
	p.write("1_a.up.sql", up1+"-- edited\n")
	rows = statusRows(t, p.run("status"))
	if rows[0]["checksum_changed"] != true || rows[1]["checksum_changed"] != nil {
		t.Errorf("checksum_changed after edit: %v", rows)
	}

	// Down reverts the last one, then the next, then nothing.
	for _, want := range []string{"2_b", "1_a"} {
		r = p.run("down")
		if r.exit != ExitOK {
			t.Fatalf("down: %s", r.raw)
		}
		rv := r.obj["reverted"].(map[string]any)
		if rv["version"].(string)+"_"+rv["name"].(string) != want {
			t.Errorf("reverted %v, want %s", rv, want)
		}
	}
	r = p.run("down")
	if r.exit != ExitOK || r.obj["reverted"] != nil {
		t.Errorf("down with nothing applied: %s", r.raw)
	}
	if _, ok := r.obj["reverted"]; !ok {
		t.Errorf("down result has no reverted key: %s", r.raw)
	}

	// Out of order: refused by default, applied with warn, flagged in
	// status before.
	p.write("1_a.up.sql", up1)
	p.mig("3", "c", "CREATE TABLE c (x INTEGER);\n", "DROP TABLE c;\n")
	r = p.run("up")
	wantIDs(t, "applied", r.obj["applied"], "1_a", "2_b", "3_c")
	p.run("down")
	p.run("down")
	p.exec("DELETE FROM peng_migrations WHERE version = '1'")
	p.exec("DROP TABLE a")
	p.exec("CREATE TABLE b (x INTEGER)")
	p.exec("INSERT INTO peng_migrations (version, name, duration_ms, checksum) VALUES ('2', 'b', 7, '')")
	rows = statusRows(t, p.run("status"))
	if rows[0]["out_of_order"] != true || rows[2]["out_of_order"] != nil {
		t.Errorf("out_of_order flags: %v", rows)
	}
	if rows[1]["duration_ms"] != 7.0 || rows[1]["applied_checksum"] != "" || rows[1]["checksum_changed"] != nil {
		t.Errorf("row with an empty recorded checksum: %v", rows[1])
	}
	r = p.run("up")
	wantErr(t, r, CatOutOfOrder, map[string]any{"head": "2", "migrations": []string{"1_a"}})
	wantIDs(t, "applied", r.obj["applied"])
	r = p.run("up", "--out-of-order", "warn")
	if r.exit != ExitOK {
		t.Fatalf("up --out-of-order warn: %s", r.raw)
	}
	wantIDs(t, "applied", r.obj["applied"], "1_a", "3_c")

	// Up stops at a failure and reports what it applied before.
	p.mig("4", "d", "CREATE TABLE d (x INTEGER);\n", "DROP TABLE d;\n")
	p.mig("5", "e", "INSERT INTO nope VALUES (1);\n", "SELECT 1;\n")
	p.mig("6", "f", "CREATE TABLE f (x INTEGER);\n", "DROP TABLE f;\n")
	r = p.run("up", "--out-of-order=error")
	wantErr(t, r, CatSQL, map[string]any{"version": "5", "name": "e", "direction": "up", "sqlite_code": "SQLITE_ERROR", "sqlite_message": "no such table: nope"})
	wantIDs(t, "applied", r.obj["applied"], "4_d")
	if r.message() != "apply 5_e: exec up: SQL logic error: no such table: nope (1)" {
		t.Errorf("message = %q", r.message())
	}

	// A failing down body keeps the row and reports reverted: null.
	p.remove("5_e.up.sql")
	p.remove("5_e.down.sql")
	p.remove("6_f.up.sql")
	p.remove("6_f.down.sql")
	p.write("4_d.down.sql", "DROP TABLE nope;\n")
	r = p.run("down")
	wantErr(t, r, CatSQL, map[string]any{"version": "4", "name": "d", "direction": "down", "sqlite_code": "SQLITE_ERROR", "sqlite_message": "no such table: nope"})
	if v, ok := r.obj["reverted"]; !ok || v != nil {
		t.Errorf("failed down: reverted = %v (present %v)", v, ok)
	}
}

func testDrift(t *testing.T) {
	p := newProject(t)
	// Drift on a missing database: no issues, nothing created.
	p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n", "DROP TABLE a;\n")
	r := p.run("drift")
	if r.exit != ExitOK || r.obj["count"] != 0.0 || len(r.obj["issues"].([]any)) != 0 {
		t.Fatalf("drift on a missing database: %s", r.raw)
	}
	if _, err := os.Stat(p.dbPath()); !os.IsNotExist(err) {
		t.Fatalf("drift created the database (stat: %v)", err)
	}

	p.mig("3", "c", "CREATE TABLE c (x INTEGER);\n", "DROP TABLE c;\n")
	p.mig("4", "d", "CREATE TABLE d (x INTEGER);\n", "DROP TABLE d;\n")
	if r := p.run("up"); r.exit != ExitOK {
		t.Fatalf("up: %s", r.raw)
	}
	// 1: edited (checksum_changed); 2: new and older than head 4
	// (out_of_order); 3: files deleted (orphaned); 4: unchanged.
	oldSum := sqlite.OracleChecksum("CREATE TABLE a (x INTEGER);\n")
	p.write("1_a.up.sql", "CREATE TABLE a (x INTEGER, y INTEGER);\n")
	newSum := sqlite.OracleChecksum("CREATE TABLE a (x INTEGER, y INTEGER);\n")
	p.mig("2", "b", "CREATE TABLE b (x INTEGER);\n", "DROP TABLE b;\n")
	p.remove("3_c.up.sql")
	p.remove("3_c.down.sql")
	r = p.run("drift")
	if r.exit != ExitOK {
		t.Fatalf("drift: %s", r.raw)
	}
	want := []driftIssue{
		{"checksum_changed", "1", "a", "applied checksum " + oldSum[:8] + ", current file " + newSum[:8]},
		{"out_of_order", "2", "b", "version older than current head"},
		{"orphaned", "3", "c", "applied row has no matching .up.sql file on disk"},
	}
	var got []driftIssue
	b, _ := json.Marshal(r.obj["issues"])
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("issues = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("issue %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if r.obj["count"] != float64(len(want)) {
		t.Errorf("count = %v, want %d", r.obj["count"], len(want))
	}

	// A short recorded checksum is shown whole.
	p.exec("UPDATE peng_migrations SET checksum = 'abc' WHERE version = '4'")
	r = p.run("drift")
	found := false
	for _, is := range r.obj["issues"].([]any) {
		m := is.(map[string]any)
		if m["version"] == "4" {
			found = true
			want := "applied checksum abc, current file " + sqlite.OracleChecksum("CREATE TABLE d (x INTEGER);\n")[:8]
			if m["detail"] != want {
				t.Errorf("detail = %v, want %s", m["detail"], want)
			}
		}
	}
	if !found {
		t.Errorf("no issue for the short checksum: %s", r.raw)
	}
}

func testExitCodes(t *testing.T) {
	p := newProject(t)
	p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n", "DROP TABLE a;\n")
	if r := p.run("status"); r.exit != ExitOK {
		t.Errorf("status: exit %d", r.exit)
	}
	if r := run(t, "normalize-dsn", "--dsn", "sqlite:x.db", "--base-dir", p.root); r.exit != ExitOK || r.obj["dsn"] == nil {
		t.Errorf("normalize-dsn: %s", r.raw)
	}
	good := filepath.Join(p.root, "good.sql")
	if err := os.WriteFile(good, []byte("CREATE TABLE x (y INTEGER);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := run(t, "validate", "--label", "m/1_a.up.sql", "--file", good); r.exit != ExitOK {
		t.Errorf("validate good: %s", r.raw)
	}
	bad := filepath.Join(p.root, "bad.sql")
	if err := os.WriteFile(bad, []byte("SELECT 1;\nVACUUM;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := run(t, "validate", "--label", "m/1_a.up.sql", "--file", bad)
	wantErr(t, r, CatValidation, map[string]any{"file": "m/1_a.up.sql", "line": 2, "what": "VACUUM",
		"message": "m/1_a.up.sql:2: VACUUM is not allowed in a migration: VACUUM cannot run inside a transaction"})
	r = run(t, "validate", "--label", "x", "--file", filepath.Join(p.root, "absent.sql"))
	wantErr(t, r, CatMigrationsDir, map[string]any{"path": filepath.Join(p.root, "absent.sql")})

	p.mig("2", "b", "INSERT INTO nope VALUES (1);\n", "SELECT 1;\n")
	if r := p.run("up"); r.exit != ExitFail {
		t.Errorf("failing up: exit %d", r.exit)
	}

	usage := []struct {
		args    []string
		command string
	}{
		{nil, ""},
		{[]string{"bogus"}, "bogus"},
		{[]string{"up"}, "up"},
		{[]string{"up", "--dsn", "x"}, "up"},
		{[]string{"up", "--dsn", "x", "--dir"}, "up"},
		{[]string{"up", "--dsn", "x", "--dir", "m", "--nope", "1"}, "up"},
		{[]string{"up", "--dsn", "x", "--dir", "m", "extra"}, "up"},
		{[]string{"up", "--dsn", "x", "--dir", "m", "--dsn", "y"}, "up"},
		{[]string{"up", "--dsn", "x", "--dir", "m", "--out-of-order", "maybe"}, "up"},
		{[]string{"up", "--dsn", "x", "--dir", "m", "--lock-timeout-ms", "-1"}, "up"},
		{[]string{"down", "--dsn", "x", "--dir", "m", "--out-of-order", "warn"}, "down"},
		{[]string{"status", "--dsn", "x", "--dir", "m", "--lock-timeout-ms", "5"}, "status"},
		{[]string{"drift", "--dir", "m"}, "drift"},
		{[]string{"validate", "--label", "x"}, "validate"},
		{[]string{"normalize-dsn"}, "normalize-dsn"},
		{[]string{"version", "--x", "y"}, "version"},
		{[]string{"vectors"}, "vectors"},
		{[]string{"vectors", "--stdio", "x"}, "vectors"},
	}
	for _, u := range usage {
		r := run(t, u.args...)
		if r.exit != ExitUsage {
			t.Errorf("%v: exit %d, want 2\n%s", u.args, r.exit, r.raw)
		}
		if r.category() != CatUsage || r.obj["command"] != u.command || r.obj["ok"] != false || r.obj["schema"] != 1.0 {
			t.Errorf("%v: usage JSON %s", u.args, r.raw)
		}
	}
}

func testVersion(t *testing.T) {
	r := run(t, "version")
	if r.exit != ExitOK || r.obj["engine"] != "go" {
		t.Fatalf("version: %s", r.raw)
	}
	if v, _ := r.obj["engine_version"].(string); v == "" {
		t.Errorf("engine_version is empty")
	}
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ver string
	if err := db.QueryRow("SELECT sqlite_version()").Scan(&ver); err != nil {
		t.Fatal(err)
	}
	if r.obj["sqlite_version"] != ver {
		t.Errorf("sqlite_version = %v, want %s", r.obj["sqlite_version"], ver)
	}
	rows, err := db.Query("PRAGMA compile_options")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var want []any
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		want = append(want, s)
	}
	got, _ := r.obj["compile_options"].([]any)
	if len(want) == 0 || len(got) != len(want) {
		t.Fatalf("compile_options = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("compile_options[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

func testLockTimeout(t *testing.T) {
	p := newProject(t)
	p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n", "DROP TABLE a;\n")
	if err := os.MkdirAll(filepath.Dir(p.dbPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	lock, err := sqlite.AcquireLock(context.Background(), p.dbPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"up", "down"} {
		start := time.Now()
		r := p.run(cmd, "--lock-timeout-ms", "200")
		if d := time.Since(start); d < 200*time.Millisecond {
			t.Errorf("%s gave up after %v, before the 200ms timeout", cmd, d)
		}
		wantErr(t, r, CatLock, map[string]any{"path": lock.Path(), "cancelled": false})
		if !strings.HasPrefix(r.message(), "acquire lock: peng/sqlite: waiting for lock ") {
			t.Errorf("%s: message = %q", cmd, r.message())
		}
	}
	// Status and drift take no lock.
	if r := p.run("status"); r.exit != ExitOK {
		t.Errorf("status while locked: %s", r.raw)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	r := p.run("up", "--lock-timeout-ms", "200")
	if r.exit != ExitOK {
		t.Fatalf("up after release: %s", r.raw)
	}
	wantIDs(t, "applied", r.obj["applied"], "1_a")
	// A lock-only timeout does not bound the migration itself. The
	// timeout must leave room to take the free lock: an expired timeout
	// fails without trying (as Go's context), and on a slow Windows
	// runner 1ms ran out before the first attempt. The body takes longer
	// than the timeout (about 0.2s without the race detector).
	const timeout = 100 * time.Millisecond
	p.mig("2", "slow", "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 600000) SELECT count(*) FROM c;\n", "SELECT 1;\n")
	start := time.Now()
	r = p.run("up", "--lock-timeout-ms", strconv.Itoa(int(timeout.Milliseconds())))
	if r.exit != ExitOK {
		t.Fatalf("slow up with a %v lock timeout: %s", timeout, r.raw)
	}
	if d := time.Since(start); d <= timeout {
		t.Fatalf("slow up took %v, not longer than its %v lock timeout: the case proves nothing", d, timeout)
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// jsonString is s as a JSON string literal (paths on Windows hold
// backslashes, which must be escaped inside a request line).
func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// unreadableDir returns a --dir (or collect dir) that collect cannot
// read, given a regular file: the file itself on Unix (ReadDir fails
// with "not a directory"). On Windows ReadDir of a regular file fails
// with ERROR_PATH_NOT_FOUND, which matches fs.ErrNotExist, and collect
// treats a missing dir as "no migrations"; there the file name with a
// NUL byte appended stands in, which Go rejects (EINVAL) on every
// platform before the OS is asked.
func unreadableDir(t *testing.T, file string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Log("windows: a regular file reads as a missing migrations dir; using a name with a NUL byte instead")
		return file + "\x00"
	}
	return file
}

// flushCounter counts Flush calls.
type flushCounter struct {
	bytes.Buffer
	flushes int
}

func (f *flushCounter) Flush() error { f.flushes++; return nil }

func testStdioBatch(t *testing.T) {
	p := newProject(t)
	p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n", "DROP TABLE a;\n")
	// collect's dir is relative to the working directory.
	t.Chdir(p.root)
	rel := "m"
	l2dir := unreadableDir(t, filepath.Join(rel, "1_a.up.sql"))
	reqs := []string{
		`{"id":"f1","kind":"filename","input":"1_2_a.up.sql"}`,
		`{"id":"f2","kind":"filename","input":"1_a.sql"}`,
		`{"id":"c1","kind":"checksum","input_b64":"` + b64("abc") + `"}`,
		`{"id":"t1","kind":"applied_at","input":" 2026-01-02 03:04:05.500+02:00 "}`,
		`{"id":"t2","kind":"applied_at","input":"yesterday"}`,
		`{"id":"e1","kind":"empty","input_b64":"` + b64("-- x\n\n  -- y\n") + `"}`,
		`{"id":"e2","kind":"empty","input_b64":"` + b64("/* */") + `"}`,
		`this is not json`,
		``,
		`{"id":"v1","kind":"validator","label":"m/1_a.up.sql","input_b64":"` + b64("CREATE TRIGGER t AFTER INSERT ON a BEGIN SELECT 1; END;") + `"}`,
		`{"id":"v2","kind":"validator","label":"m/1_a.up.sql","input_b64":"` + b64("-- x\nCOMMIT;") + `"}`,
		`{"id":"v3","kind":"validator","label":"weird:1: label","input_b64":"` + b64("SELECT 'x;") + `"}`,
		`{"id":"d1","kind":"directive","label":"m/1_a.up.sql","input_b64":"` + b64("\n-- peng:foreign_keys off\nSELECT 1;") + `"}`,
		`{"id":"d2","kind":"directive","label":"m/1_a.up.sql","input_b64":"` + b64("SELECT 1;\n-- peng:foreign_keys off\n") + `"}`,
		`{"id":"d3","kind":"directive","label":"m/1_a.up.sql","input_b64":"` + b64("-- PENG:foreign_keys maybe\n") + `"}`,
		`{"id":"n1","kind":"dsn","input":"sqlite:db/x.db","base_dir":` + jsonString(p.root) + `}`,
		`{"id":"n2","kind":"dsn","input":"sqlite::memory:"}`,
		`{"id":"k1","kind":"fk_encode","values":[{"type":"null"},{"type":"integer","value":"-42"},{"type":"real","value":"1000000"},{"type":"real","value":"-Inf"},{"type":"text","value_b64":"` + b64("42") + `"},{"type":"text","value_b64":"` + b64("042") + `"},{"type":"blob","value_b64":"` + b64("\x00\xff") + `"}]}`,
		`{"id":"l1","kind":"collect","dir":` + jsonString(rel) + `}`,
		`{"id":"l2","kind":"collect","dir":` + jsonString(l2dir) + `}`,
		`{"id":"u1","kind":"nope"}`,
		`{"id":"u2","kind":"checksum","input_b64":"not base64!"}`,
		`{"id":7,"kind":"checksum"}`,
		`{"kind":"filename","input":"9_z.down.sql"}`,
	}
	in := strings.Join(reqs, "\n") + "\n"
	var out flushCounter
	if err := ServeVectors(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	nonBlank := 0
	for _, r := range reqs {
		if strings.TrimSpace(r) != "" {
			nonBlank++
		}
	}
	if len(lines) != nonBlank || out.flushes != nonBlank {
		t.Fatalf("%d responses, %d flushes for %d requests:\n%s", len(lines), out.flushes, nonBlank, out.String())
	}
	resp := map[string]map[string]any{}
	for i, l := range lines {
		keep("vector", "stdio line "+strconv.Itoa(i), []byte(l))
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("response %d is not JSON: %q", i, l)
		}
		if _, ok := m["ok"].(bool); !ok {
			t.Errorf("response %d has no ok: %s", i, l)
		}
		key := ""
		switch id := m["id"].(type) {
		case string:
			key = id
		case float64:
			key = "#" + strconv.Itoa(int(id))
		case nil:
			key = "line" + strconv.Itoa(i)
		}
		resp[key] = m
	}
	// The bad line in the middle is the 8th request: a usage error
	// without an id, and the stream went on.
	if r := resp["line7"]; r == nil || r["ok"] != false || r["error"].(map[string]any)["category"] != CatUsage {
		t.Errorf("bad line: %v", r)
	}
	expect := func(id string, want map[string]any) {
		t.Helper()
		got := resp[id]
		if got == nil {
			t.Errorf("no response for %s", id)
			return
		}
		for k, w := range want {
			gb, _ := json.Marshal(got[k])
			wb, _ := json.Marshal(w)
			if !bytes.Equal(gb, wb) {
				t.Errorf("%s: %s = %s, want %s", id, k, gb, wb)
			}
		}
	}
	errOf := func(id string) map[string]any {
		e, _ := resp[id]["error"].(map[string]any)
		return e
	}
	expect("f1", map[string]any{"ok": true, "match": true, "version": "1", "name": "2_a", "direction": "up"})
	expect("f2", map[string]any{"ok": true, "match": false})
	expect("c1", map[string]any{"ok": true, "checksum": "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"})
	expect("t1", map[string]any{"ok": true, "value": "2026-01-02T01:04:05.5Z"})
	expect("t2", map[string]any{"ok": false})
	checkErrObj(t, errOf("t2"), CatBookkeeping, map[string]any{"message": `unrecognized applied_at timestamp "yesterday"`}, "t2")
	expect("e1", map[string]any{"ok": true, "empty": true})
	expect("e2", map[string]any{"ok": true, "empty": false})
	expect("v1", map[string]any{"ok": true})
	checkErrObj(t, errOf("v2"), CatValidation, map[string]any{"file": "m/1_a.up.sql", "line": 2, "what": "COMMIT"}, "v2")
	checkErrObj(t, errOf("v3"), CatValidation, map[string]any{"file": "weird:1: label", "line": 1,
		"message": "weird:1: label:1: unterminated string literal"}, "v3")
	expect("d1", map[string]any{"ok": true, "fk_off": true})
	checkErrObj(t, errOf("d2"), CatDirective, map[string]any{"file": "m/1_a.up.sql", "line": 2}, "d2")
	checkErrObj(t, errOf("d3"), CatDirective, map[string]any{"file": "m/1_a.up.sql", "line": 1,
		"message": `m/1_a.up.sql:1: unknown value "maybe" in peng:foreign_keys directive (want off or off-strict)`}, "d3")
	wantDSN, err := sqlite.NormalizeDSN("sqlite:db/x.db", p.root)
	if err != nil {
		t.Fatal(err)
	}
	expect("n1", map[string]any{"ok": true, "dsn": wantDSN})
	checkErrObj(t, errOf("n2"), CatDSNInvalid, nil, "n2")
	expect("k1", map[string]any{"ok": true, "encoded": `(NULL, -42, 1e+06, -Inf, 42, "042", x'00ff')`})
	expect("l1", map[string]any{"ok": true, "migrations": []any{map[string]any{
		"version": "1", "name": "a",
		"up_label": filepath.Join(rel, "1_a.up.sql"), "down_label": filepath.Join(rel, "1_a.down.sql"),
		"up_sha256": sqlite.OracleChecksum("CREATE TABLE a (x INTEGER);\n"), "down_sha256": sqlite.OracleChecksum("DROP TABLE a;\n"),
	}}})
	checkErrObj(t, errOf("l2"), CatMigrationsDir, map[string]any{"path": l2dir}, "l2")
	for _, id := range []string{"u1", "u2", "#7"} {
		checkErrObj(t, errOf(id), CatUsage, nil, id)
	}
	expect("line"+strconv.Itoa(len(lines)-1), map[string]any{"ok": true, "match": true, "direction": "down"})

	// The same through the command line.
	var stdout, stderr bytes.Buffer
	code := RunContext(context.Background(), []string{"vectors", "--stdio"}, strings.NewReader(reqs[0]+"\n"+reqs[7]), &stdout, &stderr)
	if code != ExitOK || strings.Count(stdout.String(), "\n") != 2 {
		t.Errorf("vectors --stdio: exit %d, stdout %q", code, stdout.String())
	}
	for i, l := range strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n") {
		keep("vector", "cli stdio line "+strconv.Itoa(i), []byte(l))
	}
}
