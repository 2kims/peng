//go:build pengoracle

package oracle

import (
	"testing"
)

func TestOracle_SwitchFlagsTakeNoValue(t *testing.T) {
	p := newProject(t)
	for _, a := range [][]string{
		p.args("up", "--atomic=true"),
		p.args("up", "--require-dir=1"),
		p.args("status", "--require-dir="),
		p.args("drift", "--exit-code=yes"),
		p.args("down", "--atomic"),
		p.args("status", "--atomic"),
		p.args("up", "--newer", "Error"),
		p.args("up", "--checksum-changed", "off"),
	} {
		r := run(t, a...)
		if r.exit != ExitUsage || r.category() != CatUsage {
			t.Errorf("%v: exit %d, %s", a, r.exit, r.raw)
		}
	}
	// A switch followed by another flag does not take it as its value.
	p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n", "DROP TABLE a;\n")
	if r := p.run("up", "--atomic", "--require-dir"); r.exit != ExitOK {
		t.Fatalf("up --atomic --require-dir: %s", r.raw)
	}
}

func TestOracle_UpWarnings(t *testing.T) {
	p := newProject(t)
	p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n", "DROP TABLE a;\n")
	if r := p.run("up"); r.exit != ExitOK {
		t.Fatalf("up: %s", r.raw)
	}
	if r := p.run("up", "--newer", "warn", "--checksum-changed", "warn"); r.obj["warnings"] != nil {
		t.Fatalf("warnings without a condition: %s", r.raw)
	}
	p.write("1_a.up.sql", "CREATE TABLE a (x INTEGER);\r\n")
	p.mig("2", "b", "CREATE TABLE b (x INTEGER);\n", "DROP TABLE b;\n")
	r := p.run("up", "--checksum-changed", "warn")
	if r.exit != ExitOK {
		t.Fatalf("up: %s", r.raw)
	}
	ws, _ := r.obj["warnings"].([]any)
	if len(ws) != 1 || ws[0].(map[string]any)["category"] != CatDrift {
		t.Fatalf("warnings: %s", r.raw)
	}
	if a, _ := r.obj["applied"].([]any); len(a) != 1 {
		t.Fatalf("applied: %s", r.raw)
	}
}

func TestOracle_DriftExitCode(t *testing.T) {
	p := newProject(t)
	p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n", "DROP TABLE a;\n")
	if r := p.run("up"); r.exit != ExitOK {
		t.Fatalf("up: %s", r.raw)
	}
	if r := p.run("drift", "--exit-code"); r.exit != ExitOK || r.obj["ok"] != true {
		t.Fatalf("clean drift --exit-code: %s", r.raw)
	}
	p.remove("1_a.up.sql")
	p.remove("1_a.down.sql")
	if r := p.run("drift"); r.exit != ExitOK {
		t.Fatalf("drift without --exit-code: %s", r.raw)
	}
	r := p.run("drift", "--exit-code")
	if r.exit != ExitFail || r.category() != CatDrift || r.message() != "peng/sqlite: drift detected: 1 issue(s)" {
		t.Fatalf("drift --exit-code: %s", r.raw)
	}
	if is, _ := r.errObj()["issues"].([]any); len(is) != 1 {
		t.Fatalf("issues: %s", r.raw)
	}
}
