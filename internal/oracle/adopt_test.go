//go:build pengoracle

package oracle

import (
	"os"
	"testing"
)

func TestOracle_Adopt(t *testing.T) { testAdopt(t) }

// testAdopt drives `adopt` (contract 5.11): flags, exit statuses, the
// adopted list and its no-ops.
func testAdopt(t *testing.T) {
	t.Run("usage", func(t *testing.T) {
		p := newProject(t)
		for _, extra := range [][]string{
			nil,
			{"--from-user-version", "--through", "1"},
			{"--from-user-version=true"},
			{"--through", "x"},
			{"--through", "-1"},
			{"--through", "2147483648"},
			{"--through", ""},
			{"--through", "1", "--through", "2"},
		} {
			r := p.run("adopt", extra...)
			if r.exit != ExitUsage || r.category() != CatUsage || r.obj["command"] != "adopt" {
				t.Errorf("adopt %v: exit %d\n%s", extra, r.exit, r.raw)
			}
		}
	})
	t.Run("adopt then up", func(t *testing.T) {
		p := newProject(t)
		p.mig("0001", "a", "CREATE TABLE a (x);", "DROP TABLE a;")
		p.mig("0002", "b", "CREATE TABLE b (x);", "DROP TABLE b;")
		p.mig("0003", "c", "CREATE TABLE c (x);", "DROP TABLE c;")
		r := p.run("adopt", "--from-user-version")
		if r.exit != ExitOK {
			t.Fatalf("adopt on a missing file: %s", r.raw)
		}
		wantIDs(t, "adopted", r.obj["adopted"])
		if _, err := os.Stat(p.dbPath()); !os.IsNotExist(err) {
			t.Fatalf("adopt created the database: %v", err)
		}
		if err := os.MkdirAll(p.root+"/db", 0o755); err != nil {
			t.Fatal(err)
		}
		p.exec("CREATE TABLE a (x); CREATE TABLE b (x); PRAGMA user_version = 2;")
		r = p.run("adopt", "--from-user-version", "--lock-timeout-ms", "5000")
		if r.exit != ExitOK {
			t.Fatalf("adopt: %s", r.raw)
		}
		wantIDs(t, "adopted", r.obj["adopted"], "0001_a", "0002_b")
		r = p.run("adopt", "--through=0003")
		wantIDs(t, "adopted on rerun", r.obj["adopted"])
		r = p.run("up")
		wantIDs(t, "applied", r.obj["applied"], "0003_c")
	})
	t.Run("refused", func(t *testing.T) {
		p := newProject(t)
		p.mig("1", "a", "SELECT 1;", "SELECT 1;")
		p.mig("3", "c", "SELECT 1;", "SELECT 1;")
		if err := os.MkdirAll(p.root+"/db", 0o755); err != nil {
			t.Fatal(err)
		}
		p.exec("CREATE TABLE x (y)")
		for _, c := range []struct{ through, msg string }{
			{"4", "peng/sqlite: adopt: version 4 is beyond the highest migration, 3_c"},
			{"3", "peng/sqlite: adopt: no migration has version 2; adopt needs migrations 1 to 3 without gaps"},
		} {
			r := p.run("adopt", "--through", c.through)
			if r.exit != ExitUsage || r.category() != CatUsage || r.message() != c.msg {
				t.Errorf("adopt --through %s: exit %d\n%s", c.through, r.exit, r.raw)
			}
			if _, ok := r.obj["adopted"]; !ok {
				t.Errorf("adopt --through %s: no adopted list\n%s", c.through, r.raw)
			}
		}
	})
}
