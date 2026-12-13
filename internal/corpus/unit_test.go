//go:build pengoracle

package corpus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustDecode(t *testing.T, s string) any {
	t.Helper()
	v, err := Decode([]byte(s))
	if err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return v
}

// TestCanonicalVectors checks the canonical encoding against
// corpus/schema/canonical-vectors.json, the vectors both runners share.
func TestCanonicalVectors(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(corpusDir(t), "schema", "canonical-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		t.Fatalf("canonical-vectors.json: want a non-empty array")
	}
	for _, raw := range list {
		c := raw.(map[string]any)
		name := c["name"].(string)
		t.Run(name, func(t *testing.T) {
			got, err := Canonical(c["value"])
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c["canonical"].(string) {
				t.Errorf("canonical:\n got  %s\n want %s", got, c["canonical"])
			}
			sum := sha256.Sum256(got)
			if hex.EncodeToString(sum[:]) != c["sha256"].(string) {
				t.Errorf("sha256 %x, want %s", sum, c["sha256"])
			}
		})
	}
}

func TestCanonical_Corners(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`-0`, `0`},
		{`[1, 2 ,3]`, `[1,2,3]`},
		{`{"b":{"d":1,"c":2},"a":[{}]}`, `{"a":[{}],"b":{"c":2,"d":1}}`},
		{`"\u0041\/"`, `"A/"`},
		{`"\ud83d\ude00"`, `"\ud83d\ude00"`},
		{`"~\u007f"`, `"~\u007f"`},
		{`123456789012345678901234567890`, `123456789012345678901234567890`},
	} {
		got, err := Canonical(mustDecode(t, c.in))
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if string(got) != c.want {
			t.Errorf("Canonical(%s) = %s, want %s", c.in, got, c.want)
		}
	}
	for _, in := range []string{`1.5`, `1e3`, `[0.0]`} {
		if _, err := Canonical(mustDecode(t, in)); err == nil {
			t.Errorf("Canonical(%s): want an error for a non-integer number", in)
		}
	}
	// Map key order is byte order, not code point order for surrogates.
	got, _ := Canonical(map[string]any{"\uffff": 1, "\U00010000": 2})
	if string(got) != `{"\uffff":1,"\ud800\udc00":2}` {
		t.Errorf("astral key order: %s", got)
	}
}

func TestProject(t *testing.T) {
	roots := []string{"/private/var/x", "/var/x"}
	in := mustDecode(t, `{
		"schema": 1, "command": "status", "ok": true,
		"migrations": [
			{"version": "1", "applied_at": "2026-12-10T09:30:00.123Z", "duration_ms": 4},
			{"version": "2", "applied_at": "not a time"}
		],
		"error": {"category": "sql", "message": "boom /var/x/db", "sqlite_message": "at /private/var/x/m\\a"},
		"nested": {"error": {"category": "validation", "message": "/var/x/m/1.up.sql:1: x"}}
	}`)
	got := Project(in, roots, false)
	want := mustDecode(t, `{
		"ok": true,
		"migrations": [
			{"version": "1", "applied_at": "$TS"},
			{"version": "2", "applied_at": "not a time"}
		],
		"error": {"category": "sql", "sqlite_message": "at $ROOT/m\\a"},
		"nested": {"error": {"category": "validation", "message": "$ROOT/m/1.up.sql:1: x"}}
	}`)
	if !Equal(got, want) {
		t.Fatalf("Project:\n got  %s\n want %s", show(got), show(want))
	}
	// The input is not modified.
	if in.(map[string]any)["schema"] == nil {
		t.Fatal("Project modified its input")
	}
	// Windows: after root replacement, every backslash in every string
	// becomes a slash (README projection rule 3).
	win := Project(mustDecode(t, `{"a": "C:\\tmp\\r\\m\\1.sql", "b": ["m\\1.sql"]}`), []string{`C:\tmp\r`}, true)
	if w := mustDecode(t, `{"a": "$ROOT/m/1.sql", "b": ["m/1.sql"]}`); !Equal(win, w) {
		t.Fatalf("windows projection: %s", show(win))
	}
	// Elsewhere backslashes stay.
	unix := Project(mustDecode(t, `{"b": "m\\1.sql"}`), nil, false)
	if w := mustDecode(t, `{"b": "m\\1.sql"}`); !Equal(unix, w) {
		t.Fatalf("unix projection: %s", show(unix))
	}
	// Longest root first.
	r := Roots(t.TempDir())
	for i := 1; i < len(r); i++ {
		if len(r[i]) > len(r[i-1]) {
			t.Fatalf("Roots not longest first: %q", r)
		}
	}
}

// TestProjectExpect_WindowsEscapes simulates the Windows projection on
// any-platform cases whose expected text holds backslashes that are not
// path separators: Go %q escapes in an exact message
// (directive/unknown-double-quoted), in an FK key (fk_encode/text-nul),
// and the deliberate C:\ label of validator/label-4. Projecting the
// result alone (rule 3) breaks them; projecting the expectation the same
// way makes them match again.
func TestProjectExpect_WindowsEscapes(t *testing.T) {
	cases := []struct{ name, expect, response string }{
		{
			"percent-q message",
			`{"ok": false, "error": {"category": "directive", "file": "m/1_a.up.sql", "line": 1,
				"message": "m/1_a.up.sql:1: unknown value \"\\\"off\\\"\" in peng:foreign_keys directive (want off or off-strict)"}}`,
			// What Go prints on Windows: the label has a backslash too.
			`{"schema": 1, "command": "vectors", "ok": false, "id": "unknown-double-quoted", "error": {"category": "directive",
				"file": "m\\1_a.up.sql", "line": 1,
				"message": "m\\1_a.up.sql:1: unknown value \"\\\"off\\\"\" in peng:foreign_keys directive (want off or off-strict)"}}`,
		},
		{
			"percent-q fk key",
			`{"ok": true, "encoded": "(\"\\x00\")"}`,
			`{"ok": true, "id": "text-nul", "encoded": "(\"\\x00\")"}`,
		},
		{
			"C: label",
			`{"ok": false, "error": {"category": "validation", "file": "C:\\proj\\m\\1_a.up.sql", "line": 2, "what": "COMMIT",
				"message": "C:\\proj\\m\\1_a.up.sql:2: COMMIT is not allowed in a migration: x"}}`,
			`{"ok": false, "id": "label-4", "error": {"category": "validation", "file": "C:\\proj\\m\\1_a.up.sql", "line": 2, "what": "COMMIT",
				"message": "C:\\proj\\m\\1_a.up.sql:2: COMMIT is not allowed in a migration: x"}}`,
		},
		{
			"root and escape in one string",
			`{"ok": false, "error": {"category": "dsn_invalid", "message": "open $ROOT/db/a.db: \"\\t\""}}`,
			`{"ok": false, "error": {"category": "dsn_invalid", "message": "open C:\\Temp\\case\\db\\a.db: \"\\t\""}}`,
		},
	}
	roots := []string{`C:\Temp\case`}
	for _, c := range cases {
		expect := mustDecode(t, c.expect)
		actual := Project(mustDecode(t, c.response), roots, true)
		if err := SubsetMatch(expect, actual); err == nil {
			t.Errorf("%s: the raw expectation matched the Windows projection; the case no longer shows the bug", c.name)
		}
		if err := SubsetMatch(ProjectExpect(expect, true), actual); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		// Elsewhere expectations are untouched and match the plain projection.
		if got := ProjectExpect(expect, false); !Equal(got, expect) {
			t.Errorf("%s: ProjectExpect without windows changed %s", c.name, show(got))
		}
	}
	// Keys keep their backslashes, as in results; the input is not modified.
	in := mustDecode(t, `{"k\\ey": ["a\\b", 1, null, true]}`)
	if got := ProjectExpect(in, true); !Equal(got, mustDecode(t, `{"k\\ey": ["a/b", 1, null, true]}`)) {
		t.Fatalf("ProjectExpect: %s", show(got))
	}
	if !Equal(in, mustDecode(t, `{"k\\ey": ["a\\b", 1, null, true]}`)) {
		t.Fatal("ProjectExpect modified its input")
	}
}

func TestSubsetMatch(t *testing.T) {
	actual := mustDecode(t, `{"ok": false, "applied": [{"version": "1", "name": "a"}], "error": {"category": "sql", "line": 2, "x": null}}`)
	for _, ok := range []string{
		`{}`,
		`{"ok": false}`,
		`{"applied": [{"version": "1"}]}`,
		`{"error": {"line": 2}}`,
		`{"error": {"x": null}}`,
	} {
		if err := SubsetMatch(mustDecode(t, ok), actual); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		`{"ok": true}`,
		`{"applied": []}`,
		`{"applied": [{"version": "1"}, {"version": "2"}]}`,
		`{"applied": [{"version": "2"}]}`,
		`{"error": {"line": 3}}`,
		`{"error": {"line": "2"}}`,
		`{"missing": 1}`,
		`{"error": {"category": "sql", "what": "X"}}`,
		`{"applied": {"version": "1"}}`,
		`{"error": null}`,
	} {
		if err := SubsetMatch(mustDecode(t, bad), actual); err == nil {
			t.Errorf("%s matched", bad)
		}
	}
}

func TestSchemaValidator(t *testing.T) {
	dir := corpusDir(t)
	vs, err := loadSchema(filepath.Join(dir, "schema", "vectors.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	ss, err := loadSchema(filepath.Join(dir, "schema", "scenario.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	goodVector := `{"kind": "checksum", "cases": [{"id": "a", "request": {"input_b64": ""}, "expect": {"ok": true}}]}`
	if err := vs.Validate(mustDecode(t, goodVector)); err != nil {
		t.Fatalf("valid vector file rejected: %v", err)
	}
	for _, bad := range []string{
		`{"kind": "nope", "cases": [{"id": "a", "request": {}, "expect": {}}]}`,
		`{"kind": "checksum", "cases": []}`,
		`{"kind": "checksum", "cases": [{"id": "A", "request": {}, "expect": {}}]}`,
		`{"kind": "checksum", "cases": [{"id": "a", "request": {}}]}`,
		`{"kind": "checksum", "cases": [{"id": "a", "request": {}, "expect": {}, "extra": 1}]}`,
		`{"kind": "checksum", "cases": [{"id": "a", "platform": "mac", "request": {}, "expect": {}}]}`,
		`{"kind": "collect", "cases": [{"id": "a", "request": {}, "expect": {}, "setup": [{"op": "up", "expect": {}}]}]}`,
		`{"kind": "collect", "cases": [{"id": "a", "request": {}, "expect": {}, "setup": [{"op": "chmod", "path": "x", "mode": "999"}]}]}`,
	} {
		if err := vs.Validate(mustDecode(t, bad)); err == nil {
			t.Errorf("invalid vector file accepted: %s", bad)
		}
	}
	goodScenario := `{"id": "s", "steps": [{"op": "write", "path": "m/1_a.up.sql", "body_b64": ""}, {"op": "up", "expect": {"ok": true}},
		{"op": "assert", "table_exists": "t"}, {"op": "concurrent_up", "n": 2, "expect_total_applied": 1}, {"op": "hold_lock", "ms": 5}]}`
	if err := ss.Validate(mustDecode(t, goodScenario)); err != nil {
		t.Fatalf("valid scenario rejected: %v", err)
	}
	for _, bad := range []string{
		`{"id": "s", "steps": []}`,
		`{"id": "s", "steps": [{"op": "up"}]}`,
		`{"id": "s", "steps": [{"op": "assert", "table_exists": "t", "table_absent": "u"}]}`,
		`{"id": "s", "steps": [{"op": "assert"}]}`,
		`{"id": "s", "steps": [{"op": "assert", "database_absent": false}]}`,
		`{"id": "s", "steps": [{"op": "concurrent_up", "n": 1, "expect_total_applied": 1}]}`,
		`{"id": "s", "steps": [{"op": "hold_lock", "ms": 1.5}]}`,
		`{"id": "s", "steps": [{"op": "status", "out_of_order": "warn", "expect": {}}]}`,
		`{"id": "s", "steps": [{"op": "write", "path": "x"}]}`,
		`{"id": "s", "dir": 3, "steps": [{"op": "status", "expect": {}}]}`,
	} {
		if err := ss.Validate(mustDecode(t, bad)); err == nil {
			t.Errorf("invalid scenario accepted: %s", bad)
		}
	}
	if _, err := CompileSchema([]byte(`{"type": "object", "if": {}}`)); err == nil {
		t.Error("a schema with an unsupported keyword compiled")
	}
}

func TestDigestLine(t *testing.T) {
	r := CaseResult{Kind: "checksum", ID: "a", Results: []any{mustDecode(t, `{"ok": true, "id": "a"}`)}}
	r.finish(false)
	sum := sha256.Sum256([]byte(`[{"id":"a","ok":true}]`))
	if want := "checksum/a ok " + hex.EncodeToString(sum[:]); r.Line() != want {
		t.Fatalf("line %q, want %q", r.Line(), want)
	}
	r.Failures = []string{"x"}
	r.finish(false)
	if !strings.Contains(r.Line(), " mismatch ") {
		t.Fatalf("line %q, want mismatch", r.Line())
	}
	r.finish(true)
	if !strings.Contains(r.Line(), " internal ") {
		t.Fatalf("line %q, want internal", r.Line())
	}
	empty := CaseResult{Kind: "scenario", ID: "s"}
	empty.finish(false)
	if sum := sha256.Sum256([]byte(`[]`)); empty.Hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("empty result list hash %s", empty.Hash)
	}
}

func TestCheckEngineStep(t *testing.T) {
	out := CommandResult{Exit: 1, JSON: mustDecode(t, `{"schema": 1, "command": "up", "ok": false, "applied": []}`).(map[string]any)}
	proj := Project(out.JSON, nil, false)
	if f := checkEngineStep("up", mustDecode(t, `{"ok": false}`).(map[string]any), out, proj); len(f) != 0 {
		t.Fatalf("failures %v", f)
	}
	for _, c := range []struct {
		op, expect string
	}{
		{"down", `{"ok": false}`},               // command differs
		{"up", `{"ok": false, "exit": 0}`},      // exit differs
		{"up", `{"applied": []}`},               // no ok
		{"up", `{"ok": true}`},                  // ok differs, and exit 0 expected
		{"up", `{"ok": false, "applied": [1]}`}, // subset
	} {
		if f := checkEngineStep(c.op, mustDecode(t, c.expect).(map[string]any), out, proj); len(f) == 0 {
			t.Errorf("%s %s: no failure", c.op, c.expect)
		}
	}
	bad := CommandResult{Exit: 1, JSON: mustDecode(t, `{"schema": 2, "command": "up", "ok": false}`).(map[string]any)}
	if f := checkEngineStep("up", mustDecode(t, `{"ok": false}`).(map[string]any), bad, Project(bad.JSON, nil, false)); len(f) == 0 {
		t.Error("schema 2 accepted")
	}
}

func TestManifestFormat(t *testing.T) {
	dir := t.TempDir()
	for p, body := range map[string]string{"b.txt": "b", "a/z.json": "z", "MANIFEST": "stale"} {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckManifest(dir); err == nil {
		t.Fatal("a stale MANIFEST passed the check")
	}
	if err := WriteManifest(dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "MANIFEST"))
	h := func(s string) string { x := sha256.Sum256([]byte(s)); return hex.EncodeToString(x[:]) }
	if want := h("z") + "  a/z.json\n" + h("b") + "  b.txt\n"; string(got) != want {
		t.Fatalf("MANIFEST:\n%s\nwant:\n%s", got, want)
	}
	if err := CheckManifest(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckManifest(dir); err == nil || !strings.Contains(err.Error(), "hash mismatch: b.txt") {
		t.Fatalf("edited file: %v", err)
	}
}

func TestParseKinds(t *testing.T) {
	all, err := ParseKinds("")
	if err != nil || len(all) != len(VectorKinds)+1 {
		t.Fatalf("all kinds: %v %v", all, err)
	}
	sel, err := ParseKinds("validator, scenario")
	if err != nil || !sel["validator"] || !sel["scenario"] || sel["dsn"] {
		t.Fatalf("selection: %v %v", sel, err)
	}
	if _, err := ParseKinds("validator,bogus"); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

func TestDecodeKeepsIntegers(t *testing.T) {
	v := mustDecode(t, `{"n": 9007199254740993}`)
	if v.(map[string]any)["n"] != json.Number("9007199254740993") {
		t.Fatalf("decoded %v", v)
	}
	if _, err := Decode([]byte(`{} {}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
}
