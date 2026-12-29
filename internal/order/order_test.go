package order

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
)

func write(t *testing.T, dir, id, up string) {
	t.Helper()
	for suffix, body := range map[string]string{".up.sql": up, ".down.sql": "SELECT 1;\n"} {
		if err := os.WriteFile(filepath.Join(dir, id+suffix), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func entry(id string) Entry {
	v, n, _ := strings.Cut(id, "_")
	return Entry{Version: v, Name: n, Checksum: checksum("up " + id)}
}

// load writes the ordered migrations (with a line) and the others, and
// loads the set.
func load(t *testing.T, ordered, others []string) *Set {
	t.Helper()
	dir := t.TempDir()
	var entries []Entry
	for _, x := range ordered {
		write(t, dir, x, "up "+x)
		entries = append(entries, entry(x))
	}
	for _, x := range others {
		write(t, dir, x, "up "+x)
	}
	if err := os.WriteFile(Path(dir), []byte(Format(entries)), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(peng.Config{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// records returns applied rows, applied one second apart in the order given.
func records(versions ...string) []peng.MigrationRecord {
	out := make([]peng.MigrationRecord, len(versions))
	for i, v := range versions {
		out[i] = peng.MigrationRecord{Version: v, Name: "x", AppliedAt: time.Unix(int64(i), 0)}
	}
	return out
}

func versionsOf(ms []peng.Migration) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m.Version)
	}
	return out
}

func TestParse(t *testing.T) {
	want := []Entry{entry("1005_b"), entry("1000_a")}
	got, err := Parse("order", strings.ReplaceAll(Format(want), "\n", "\r\n"))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip = %v, %v", got, err)
	}
	if got, err := Parse("order", "\uFEFF"+Format(want)); err != nil || len(got) != 2 {
		t.Fatalf("with a byte order mark = %v, %v", got, err)
	}
	line := strings.TrimPrefix(Format(want[:1]), header)
	for name, content := range map[string]string{
		"conflict marker": "<<<<<<< HEAD\n" + line,
		"no checksum":     "1005_b\n",
		"short checksum":  "1005_b sha256:abc\n",
		"duplicate":       line + line,
		"CR-only lines":   strings.ReplaceAll(Format(want), "\n", "\r"),
	} {
		if _, err := Parse("order", content); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestLoad_MissingFile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "2_b", "x")
	write(t, dir, "1_a", "x")
	s, err := Load(peng.Config{MigrationsDir: dir})
	if err != nil || s.HasFile || !reflect.DeepEqual(versionsOf(s.Migrations), []string{"1", "2"}) {
		t.Fatalf("set = %+v, %v", s, err)
	}
	if _, err := Load(peng.Config{MigrationsDir: dir, RequireOrder: true}); err == nil || !strings.Contains(err.Error(), "is missing") {
		t.Fatalf("RequireOrder: %v", err)
	}
}

func TestPlanUp(t *testing.T) {
	for _, tc := range []struct {
		name            string
		ordered, others []string
		applied         []string
		dev, allowLate  bool
		pending, late   []string
		err             string
	}{
		{name: "fresh database follows the file", ordered: []string{"1005_b", "1000_a"}, pending: []string{"1005", "1000"}},
		{name: "late merge", ordered: []string{"1005_b", "1000_a"}, applied: []string{"1005"}, pending: []string{"1000"}},
		{name: "up to date, applied in another order", ordered: []string{"1005_b", "1000_a"}, applied: []string{"1000", "1005"}},
		{name: "gap", ordered: []string{"1005_b", "1000_a"}, applied: []string{"1000"}, err: "1005_b"},
		{name: "gap allowed", ordered: []string{"1005_b", "1000_a"}, applied: []string{"1000"}, allowLate: true, pending: []string{"1005"}, late: []string{"1005"}},
		{name: "unordered refused", ordered: []string{"1005_b"}, others: []string{"1000_a"}, err: "1000_a"},
		{name: "unordered refused although applied", ordered: []string{"1005_b"}, others: []string{"1000_a"}, applied: []string{"1005", "1000"}, err: "1000_a"},
		{name: "allowLate does not allow unordered", ordered: []string{"1005_b"}, others: []string{"1000_a"}, allowLate: true, err: "1000_a"},
		{name: "dev", ordered: []string{"1005_b"}, others: []string{"1010_c", "1000_a"}, dev: true, pending: []string{"1005", "1000", "1010"}},
		{name: "dev, main moved", ordered: []string{"1001_x", "1005_b"}, others: []string{"1000_a"}, applied: []string{"1001", "1000"}, dev: true, pending: []string{"1005"}, late: []string{"1005"}},
		{name: "newer build's rows are not a gap", ordered: []string{"1000_a", "1005_b"}, applied: []string{"1000", "1005", "2000"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pending, late, err := load(t, tc.ordered, tc.others).PlanUp(records(tc.applied...), tc.dev, tc.allowLate)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one naming %s", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := versionsOf(pending); !reflect.DeepEqual(got, append([]string{}, tc.pending...)) {
				t.Errorf("pending = %v, want %v", got, tc.pending)
			}
			if got := versionsOf(late); !reflect.DeepEqual(got, append([]string{}, tc.late...)) {
				t.Errorf("late = %v, want %v", got, tc.late)
			}
		})
	}
}

// Even a development database refuses files that do not match their lines.
func TestPlanUp_Mismatch(t *testing.T) {
	for name, breakIt := range map[string]func(dir string) error{
		"edited": func(d string) error { return os.WriteFile(filepath.Join(d, "1000_a.up.sql"), []byte("other"), 0o644) },
		"missing": func(d string) error {
			return os.Rename(filepath.Join(d, "1000_a.up.sql"), filepath.Join(d, "1000_z.up.sql"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := load(t, []string{"1000_a"}, nil)
			dir := filepath.Dir(s.path)
			if err := breakIt(dir); err != nil {
				t.Fatal(err)
			}
			if name == "missing" {
				if err := os.Rename(filepath.Join(dir, "1000_a.down.sql"), filepath.Join(dir, "1000_z.down.sql")); err != nil {
					t.Fatal(err)
				}
			}
			s, err := Load(peng.Config{MigrationsDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.PlanUp(nil, true, true); err == nil || !strings.Contains(err.Error(), "1000_a") {
				t.Fatalf("err = %v", err)
			}
			if got := s.Mismatches(); len(got) != 1 || got[0].Kind != peng.DriftOrderMismatch {
				t.Fatalf("mismatches = %+v", got)
			}
		})
	}
}

func TestDownTarget(t *testing.T) {
	for _, tc := range []struct {
		name            string
		ordered, others []string
		applied         []string
		want, err       string
	}{
		{name: "nothing applied", ordered: []string{"1000_a"}},
		{name: "last line, not highest version", ordered: []string{"1005_b", "1000_a"}, applied: []string{"1005", "1000"}, want: "1000"},
		{name: "unordered first, newest first", ordered: []string{"1005_b"}, others: []string{"1000_a", "1010_c"}, applied: []string{"1005", "1010", "1000"}, want: "1000"},
		{name: "files of the newest are gone", ordered: []string{"1005_b"}, applied: []string{"1005", "1000"}, err: "1000"},
		{name: "older unknown row", ordered: []string{"1005_b"}, applied: []string{"1000", "1005"}, want: "1005"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := load(t, tc.ordered, tc.others).DownTarget(records(tc.applied...))
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			version := ""
			if got != nil {
				version = got.Version
			}
			if version != tc.want {
				t.Fatalf("target = %q, want %q", version, tc.want)
			}
		})
	}
}

func TestSnapshot(t *testing.T) {
	s := load(t, []string{"1005_b", "1000_a", "1010_c"}, []string{"1001_d"})
	for _, tc := range []struct {
		applied []string
		head    string
		ok      bool
	}{
		{nil, "", true},
		{[]string{"1005"}, "1005", true},
		{[]string{"1000", "1005"}, "1000", true},
		{[]string{"1000"}, "", false},
		{[]string{"1005", "1010"}, "", false},
		{[]string{"1005", "1001"}, "", false},
		{[]string{"1005", "1000", "1010", "1001"}, "", false},
	} {
		head, err := s.SnapshotHead(records(tc.applied...))
		if head != tc.head || (err == nil) != tc.ok {
			t.Errorf("SnapshotHead(%v) = %q, %v", tc.applied, head, err)
		}
	}
	// A late arrival (1000, below the head's version but after it in the
	// file) is not recorded as part of the snapshot.
	got, err := s.ThroughHead("1005")
	if err != nil || !reflect.DeepEqual(versionsOf(got), []string{"1005"}) {
		t.Errorf("ThroughHead(1005) = %v, %v", versionsOf(got), err)
	}
	if _, err := s.ThroughHead("1001"); err == nil {
		t.Error("ThroughHead accepted a head that is not in the file")
	}
}

func TestNewer(t *testing.T) {
	s := load(t, []string{"1005_b", "1000_a"}, nil)
	if got := s.Newer(records("1005", "1000", "900")); got == nil || got.Version != "900" {
		t.Errorf("newer = %+v, want 900", got)
	}
	if got := s.Newer(records("2000")); got == nil || got.Version != "2000" {
		t.Errorf("nothing known applied: newer = %+v, want 2000", got)
	}
	tie := records("1005", "900")
	tie[1].AppliedAt = tie[0].AppliedAt
	if got := s.Newer(tie); got == nil || got.Version != "900" {
		t.Errorf("equal times: newer = %+v, want 900", got)
	}
	if got := s.Newer(records("2000", "1005")); got != nil {
		t.Errorf("newer = %+v, want none", got)
	}
}

// Down does not guess when an applied line's files are renamed or gone.
func TestDownTarget_LineWithoutFiles(t *testing.T) {
	for name, rename := range map[string]string{"renamed": "1000_renamed", "gone": ""} {
		t.Run(name, func(t *testing.T) {
			s := load(t, []string{"1000_a", "1005_b"}, nil)
			dir := filepath.Dir(s.path)
			for _, suffix := range []string{".up.sql", ".down.sql"} {
				if err := os.Remove(filepath.Join(dir, "1000_a"+suffix)); err != nil {
					t.Fatal(err)
				}
			}
			if rename != "" {
				write(t, dir, rename, "up 1000_a")
			}
			s, err := Load(peng.Config{MigrationsDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			if m, err := s.DownTarget(records("1000", "1005")); err == nil || !strings.Contains(err.Error(), "1000_a") {
				t.Fatalf("target = %+v, %v; want an error naming 1000_a", m, err)
			}
			// A line that is not applied does not matter.
			if m, err := s.DownTarget(records("1005")); err != nil || m == nil || m.Version != "1005" {
				t.Fatalf("target = %+v, %v; want 1005", m, err)
			}
		})
	}
}

func TestMismatches_CRLF(t *testing.T) {
	dir := t.TempDir()
	e := Entry{Version: "1", Name: "a", Checksum: checksum("SELECT 1;\n")}
	write(t, dir, "1_a", "SELECT 1;\r\n")
	if err := os.WriteFile(Path(dir), []byte(Format([]Entry{e})), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(peng.Config{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Mismatches(); len(got) != 1 || !strings.Contains(got[0].Detail, "CRLF") {
		t.Fatalf("mismatches = %+v", got)
	}
}

// A directory named order is not an order file.
func TestLoad_OrderDirectory(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "1_a", "x")
	if err := os.Mkdir(Path(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if s, err := Load(peng.Config{MigrationsDir: dir}); err != nil || s.HasFile || len(s.Migrations) != 1 {
		t.Fatalf("set = %+v, %v", s, err)
	}
}
