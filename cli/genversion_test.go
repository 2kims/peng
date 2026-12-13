package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
)

// squashVersionNow is the clock of the version tests: its timestamp
// version is 20261211120000.
var squashVersionNow = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// setupSquashVersions writes one applied migration per version and
// points the squash seams at them. It returns the migrations dir.
func setupSquashVersions(t *testing.T, versions ...string) string {
	t.Helper()
	migDir := filepath.Join(t.TempDir(), "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	provider := &fakeSquashProvider{schemaSQL: "CREATE TABLE widgets (id bigint);\n"}
	for i, v := range versions {
		m := writeSquashTestMigration(t, migDir, v, "m"+string(rune('a'+i)))
		provider.statuses = append(provider.statuses, peng.MigrationStatus{Migration: m, Applied: true})
	}
	withSquashTestSeams(t, squashVersionNow, func(ctx context.Context, fn func(*fileConfig, Provider, squashPlan) error) error {
		plan, err := buildSquashPlan(ctx, provider)
		if err != nil {
			return err
		}
		return fn(&fileConfig{Dialect: peng.DialectPostgres, DatabaseURL: "postgres://live", MigrationsDir: migDir}, provider, plan)
	})
	return migDir
}

var planNewMigrationRE = regexp.MustCompile(`new migration:\s+(\S+)`)

// squashPlanVersion runs `squash plan` and returns the version it
// predicts.
func squashPlanVersion(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	if err := runSquashPlanTo(context.Background(), &out, args); err != nil {
		return "", err
	}
	m := planNewMigrationRE.FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("plan printed no new migration:\n%s", out.String())
	}
	return strings.TrimSuffix(m[1], "_squashed"), nil
}

// squashCreateVersion runs `squash create --confirm` and returns the
// version of the one active migration left.
func squashCreateVersion(t *testing.T, migDir string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	if err := runSquashCreateTo(context.Background(), &out, strings.NewReader(""), append([]string{"--confirm"}, args...)); err != nil {
		return "", err
	}
	migs, err := peng.CollectMigrations(migDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) != 1 {
		t.Fatalf("active migrations after squash = %d, want 1", len(migs))
	}
	if _, err := os.Stat(filepath.Join(migDir, "archive", migs[0].Version)); err != nil {
		t.Fatalf("archive dir not named after the generated version: %v", err)
	}
	return migs[0].Version, nil
}

// peng generates timestamps only: counters included (issue #18 as
// decided: a project that keeps counters passes --version).
func TestSquashVersionIsATimestampUnlessGiven(t *testing.T) {
	for _, tc := range []struct {
		name     string
		versions []string
		args     []string
		want     string
	}{
		{"counters of one width", []string{"0001", "0002", "0084"}, nil, "20261211120000"},
		{"single counter", []string{"000007"}, nil, "20261211120000"},
		{"mixed widths", []string{"1", "02", "0003"}, nil, "20261211120000"},
		{"timestamps", []string{"20240101000000", "20240102000000"}, nil, "20261211120000"},
		{"counters and a timestamp", []string{"0001", "20240102000000"}, nil, "20261211120000"},
		{"explicit version", []string{"0001", "0002"}, []string{"--version", "0100"}, "0100"},
		{"explicit next counter", []string{"0001", "0084"}, []string{"--version", "0085"}, "0085"},
		{"explicit version, other width", []string{"0001", "0002"}, []string{"--version", "1"}, "1"},
		{"explicit version, wider, above in byte order", []string{"0001", "0002"}, []string{"--version", "00020"}, "00020"},
		{"explicit version over a timestamp head", []string{"20240101000000"}, []string{"--version", "20240101000001"}, "20240101000001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupSquashVersions(t, tc.versions...)
			planned, err := squashPlanVersion(t, tc.args...)
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			if planned != tc.want {
				t.Fatalf("plan version = %s, want %s", planned, tc.want)
			}
		})
		t.Run(tc.name+"/create", func(t *testing.T) {
			migDir := setupSquashVersions(t, tc.versions...)
			got, err := squashCreateVersion(t, migDir, tc.args...)
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			if got != tc.want {
				t.Fatalf("created version = %s, want %s", got, tc.want)
			}
		})
	}
}

// Plan and create run on the same project and clock name the same
// migration, whatever the format.
func TestSquashPlanAndCreateAgree(t *testing.T) {
	for _, versions := range [][]string{
		{"0001", "0002", "0003"},
		{"1", "02"},
		{"20240101000000"},
	} {
		t.Run(strings.Join(versions, ","), func(t *testing.T) {
			migDir := setupSquashVersions(t, versions...)
			planned, err := squashPlanVersion(t)
			if err != nil {
				t.Fatal(err)
			}
			created, err := squashCreateVersion(t, migDir)
			if err != nil {
				t.Fatal(err)
			}
			if planned != created {
				t.Fatalf("plan said %s, create wrote %s", planned, created)
			}
		})
	}
}

func TestSquashVersionFlagRejected(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
		want    string
	}{
		{"not digits", "12a", `invalid --version "12a" (must be ASCII digits`},
		{"empty-looking", "-1", `invalid --version "-1"`},
		{"non-ASCII digits", "١٢", `invalid --version`},
		{"collides", "0002", "--version 0002 is already used by an existing migration"},
		{"equals head", "0005", "--version 0005 is already used by an existing migration"},
		{"below head", "0004", "--version 0004 is not above the current head 0005"},
		{"numerically above, below in byte order", "00049", "--version 00049 is not above the current head 0005"},
	} {
		for _, cmd := range []string{"plan", "create"} {
			t.Run(tc.name+"/"+cmd, func(t *testing.T) {
				migDir := setupSquashVersions(t, "0001", "0002", "0005")
				var err error
				if cmd == "plan" {
					_, err = squashPlanVersion(t, "--version="+tc.version)
				} else {
					_, err = squashCreateVersion(t, migDir, "--version="+tc.version)
				}
				if err == nil || !strings.Contains(err.Error(), "squash "+cmd+": ") || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want %q, got %v", tc.want, err)
				}
				if migs, _ := peng.CollectMigrations(migDir); len(migs) != 3 {
					t.Fatalf("files changed after rejection: %d active", len(migs))
				}
			})
		}
	}
}

func TestSquashTimestampNotAboveHeadStillFails(t *testing.T) {
	setupSquashVersions(t, "1", "99999999999999999")
	_, err := squashPlanVersion(t)
	if err == nil || !strings.Contains(err.Error(), "generated version 20261211120000 is not greater than current head 99999999999999999") {
		t.Fatalf("want not-greater error, got %v", err)
	}
}

func TestSquashNoMigrations(t *testing.T) {
	setupSquashVersions(t)
	// Plan still predicts a timestamp (and reports the blocker).
	got, err := squashPlanVersion(t)
	if err != nil || got != "20261211120000" {
		t.Fatalf("plan = %s, %v; want the timestamp", got, err)
	}
	// --version is checked against nothing but its shape.
	if got, err := squashPlanVersion(t, "--version", "0001"); err != nil || got != "0001" {
		t.Fatalf("plan --version 0001 = %s, %v", got, err)
	}
	if _, err := squashPlanVersion(t, "--version", "x"); err == nil || !strings.Contains(err.Error(), "invalid --version") {
		t.Fatalf("want invalid --version, got %v", err)
	}
}

// writeAdoptPengMigrations writes peng migrations of the given versions
// into the project's .peng/migrations.
func writeAdoptPengMigrations(t *testing.T, dir string, versions ...string) string {
	t.Helper()
	migDir := filepath.Join(dir, ".peng", "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, v := range versions {
		writeSquashTestMigration(t, migDir, v, "m"+string(rune('a'+i)))
	}
	return migDir
}

// adoptBaselineVersion runs adopt and returns the version of the
// baseline it recorded.
func adoptBaselineVersion(t *testing.T, p *fakeAdoptProvider, args ...string) (string, error) {
	t.Helper()
	if err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), append([]string{"--yes"}, args...)); err != nil {
		return "", err
	}
	if len(p.markApplied) != 1 || len(p.markApplied[0]) != 1 || p.markApplied[0][0].Name != "baseline" {
		t.Fatalf("markApplied = %v, want one baseline", p.markApplied)
	}
	return p.markApplied[0][0].Version, nil
}

var timestampVersionRE = regexp.MustCompile(`^[0-9]{14}$`)

func TestAdoptBaselineVersionIsATimestampUnlessGiven(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing []string
		args     []string
		want     string // "" means a timestamp
	}{
		{"no migrations", nil, []string{"--mode=baseline"}, ""},
		{"counters of one width", []string{"0001", "0002", "0084"}, []string{"--mode=baseline", "--force"}, ""},
		{"explicit next counter", []string{"0001", "0084"}, []string{"--mode=baseline", "--force", "--version", "0085"}, "0085"},
		{"mixed widths", []string{"1", "0002"}, []string{"--mode=baseline", "--force"}, ""},
		{"timestamps", []string{"20240101000000"}, []string{"--mode=baseline", "--force"}, ""},
		{"explicit version", nil, []string{"--mode=baseline", "--version", "0001"}, "0001"},
		{"explicit version above counters", []string{"0001"}, []string{"--mode=baseline", "--force", "--version", "0010"}, "0010"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withTempProject(t, "m")
			if len(tc.existing) > 0 {
				writeAdoptPengMigrations(t, dir, tc.existing...)
			}
			p := &fakeAdoptProvider{dialect: peng.DialectPostgres}
			withAdoptTestSeams(t, peng.DialectPostgres, p)
			got, err := adoptBaselineVersion(t, p, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if !timestampVersionRE.MatchString(got) {
					t.Fatalf("version = %s, want a timestamp", got)
				}
			} else if got != tc.want {
				t.Fatalf("version = %s, want %s", got, tc.want)
			}
			if _, err := os.Stat(filepath.Join(dir, ".peng", "migrations", got+"_baseline.up.sql")); err != nil {
				t.Fatalf("baseline file not written with the version: %v", err)
			}
		})
	}
}

// A source folder that falls back to a baseline is replaced by it: its
// versions (the skipped ones included) bound --version, and without it
// the baseline is a timestamp.
func TestAdoptBaselineFallbackIsATimestamp(t *testing.T) {
	dir := withTempProject(t, "m")
	src := filepath.Join(dir, "legacy")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"000001_a.up.sql":   "CREATE TABLE a (id int);\n",
		"000001_a.down.sql": "DROP TABLE a;\n",
		"000002_b.up.sql":   "CREATE TABLE b (id int);\n",
		"000002_b.down.sql": "DROP TABLE b;\n",
		// A down with no up: not importable, so auto falls back.
		"000003_c.down.sql": "DROP TABLE c;\n",
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := &fakeAdoptProvider{dialect: peng.DialectPostgres}
	withAdoptTestSeams(t, peng.DialectPostgres, p)
	got, err := adoptBaselineVersion(t, p, src)
	if err != nil {
		t.Fatal(err)
	}
	if !timestampVersionRE.MatchString(got) {
		t.Fatalf("version = %s, want a timestamp", got)
	}
}

func TestAdoptVersionFlagRejected(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"not digits", []string{"--version", "v1"}, `adopt: invalid --version "v1" (must be ASCII digits`},
		{"collides", []string{"--version", "0002"}, "adopt: --version 0002 is already used by an existing migration"},
		{"not digits after digits", []string{"--version", "0002x"}, `adopt: invalid --version "0002x"`},
		{"below head", []string{"--version", "0001"}, "adopt: --version 0001 is already used"},
		{"below head in byte order", []string{"--version", "00021"}, "adopt: --version 00021 is not above the current head 0003"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withTempProject(t, "m")
			want := tc.want
			writeAdoptPengMigrations(t, dir, "0001", "0002", "0003")
			p := &fakeAdoptProvider{dialect: peng.DialectPostgres}
			withAdoptTestSeams(t, peng.DialectPostgres, p)
			err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), append([]string{"--yes", "--force", "--mode=baseline"}, tc.args...))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("want %q, got %v", want, err)
			}
			if len(p.markApplied) != 0 || p.dumps != 0 {
				t.Fatalf("provider used after rejection: dumps=%d markApplied=%v", p.dumps, p.markApplied)
			}
		})
	}
}

// --version names the baseline; an import writes the source's own
// versions, so asking for one there is an error, not silently ignored.
func TestAdoptVersionFlagRefusedForImport(t *testing.T) {
	dir := withTempProject(t, "m")
	src := filepath.Join(dir, "legacy")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"000001_a.up.sql":   "CREATE TABLE a (id int);\n",
		"000001_a.down.sql": "DROP TABLE a;\n",
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"--mode=import", "--mode=auto"} {
		t.Run(mode, func(t *testing.T) {
			p := &fakeAdoptProvider{dialect: peng.DialectPostgres}
			withAdoptTestSeams(t, peng.DialectPostgres, p)
			err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--yes", mode, "--version", "0005", src})
			if err == nil || !strings.Contains(err.Error(), "adopt: --version applies only to a baseline") {
				t.Fatalf("want --version refusal, got %v", err)
			}
			if len(p.markApplied) != 0 {
				t.Fatalf("migrations recorded after refusal: %v", p.markApplied)
			}
		})
	}
}

// recordingAdoptProvider records rows the project's files do not show:
// applied ones (Status) and orphaned ones (Drift).
type recordingAdoptProvider struct {
	fakeAdoptProvider
	applied  []string
	orphaned []string
	reads    int
}

func (r *recordingAdoptProvider) Status(context.Context) ([]peng.MigrationStatus, error) {
	r.reads++
	var out []peng.MigrationStatus
	for _, v := range r.applied {
		out = append(out, peng.MigrationStatus{Migration: peng.Migration{Version: v, Name: "r"}, Applied: true})
	}
	return out, nil
}

func (r *recordingAdoptProvider) Drift(context.Context) (peng.DriftReport, error) {
	r.reads++
	var rep peng.DriftReport
	for _, v := range r.orphaned {
		rep.Issues = append(rep.Issues, peng.DriftIssue{Kind: peng.DriftOrphaned, Version: v, Name: "o"})
	}
	return rep, nil
}

// Review of #18: --version must sort above the rows the database already
// records, not only above the files: a database with rows 0001..0010 and
// a folder of 0001..0005 must not get a 0006 baseline, which would be
// below the applied head (up refuses it) or equal a recorded row.
func TestAdoptVersionFlagIsCheckedAgainstRecordedRows(t *testing.T) {
	for _, tc := range []struct {
		name              string
		applied, orphaned []string
		version, want     string
	}{
		{"below an orphaned row", []string{"0001", "0002"}, []string{"0010"}, "0006", "adopt: --version 0006 is not above the current head 0010"},
		{"equal to an orphaned row", nil, []string{"0006"}, "0006", "adopt: --version 0006 is already used by an existing migration"},
		{"below an applied row", []string{"0007"}, nil, "0006", "adopt: --version 0006 is not above the current head 0007"},
		{"above every row", []string{"0001"}, []string{"0010"}, "0011", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withTempProject(t, "m")
			writeAdoptPengMigrations(t, dir, "0001", "0002", "0003", "0004", "0005")
			p := &recordingAdoptProvider{fakeAdoptProvider: fakeAdoptProvider{dialect: peng.DialectPostgres}, applied: tc.applied, orphaned: tc.orphaned}
			withAdoptTestSeams(t, peng.DialectPostgres, p)
			err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--yes", "--force", "--mode=baseline", "--version", tc.version})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if len(p.markApplied) != 1 || p.markApplied[0][0].Version != tc.version {
					t.Fatalf("markApplied = %v", p.markApplied)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
			if len(p.markApplied) != 0 || p.dumps != 0 {
				t.Fatalf("provider used after rejection: dumps=%d markApplied=%v", p.dumps, p.markApplied)
			}
		})
	}
}

// Review: without --force the baseline flow must not read the rows before
// the prompt (on Postgres that creates the bookkeeping tables and takes
// the lock); MarkApplied refuses a database with rows anyway.
func TestAdoptBaselineReadsNoRowsWithoutForce(t *testing.T) {
	withTempProject(t, "m")
	p := &recordingAdoptProvider{fakeAdoptProvider: fakeAdoptProvider{dialect: peng.DialectPostgres}}
	withAdoptTestSeams(t, peng.DialectPostgres, p)
	var out bytes.Buffer
	if err := runAdoptTo(context.Background(), &out, strings.NewReader("n\n"), []string{"--mode=baseline", "--version", "0006"}); err != nil {
		t.Fatalf("adopt answered n: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Aborted.") {
		t.Fatalf("no prompt:\n%s", out.String())
	}
	if p.reads != 0 || len(p.markApplied) != 0 {
		t.Fatalf("declined adopt read the rows %d time(s), markApplied=%v", p.reads, p.markApplied)
	}
}

// Review: without --force, a database that records migrations is refused
// before any file is written, so a rerun does not find a half-adopted
// .peng/migrations.
func TestAdoptRefusesRecordedRowsBeforeWritingFiles(t *testing.T) {
	dir := withTempProject(t, "m")
	p := &recordingAdoptProvider{fakeAdoptProvider: fakeAdoptProvider{dialect: peng.DialectPostgres}, applied: []string{"0001"}}
	withAdoptTestSeams(t, peng.DialectPostgres, p)
	err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader("y\n"), []string{"--mode=baseline"})
	if err == nil || !strings.Contains(err.Error(), "already records 1 migration(s); nothing was written") {
		t.Fatalf("want a refusal before writing, got %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, ".peng", "migrations")); len(entries) != 0 {
		t.Fatalf("files written before the refusal: %v", entries)
	}
	if len(p.markApplied) != 0 {
		t.Fatalf("markApplied = %v", p.markApplied)
	}
}

// Review: a generated baseline version equal to an existing one (adopt
// --force in the same second as a file) is refused, not written over it.
func TestAdoptGeneratedVersionNeverReusesAnExistingOne(t *testing.T) {
	dir := withTempProject(t, "m")
	migDir := writeAdoptPengMigrations(t, dir, "20261212120000")
	p := &recordingAdoptProvider{fakeAdoptProvider: fakeAdoptProvider{dialect: peng.DialectPostgres}}
	withAdoptTestSeams(t, peng.DialectPostgres, p)
	prev := adoptNow
	adoptNow = func() time.Time { return time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { adoptNow = prev })
	err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--yes", "--force", "--mode=baseline"})
	if err == nil || !strings.Contains(err.Error(), "generated version 20261212120000 is already used") {
		t.Fatalf("want a collision refusal, got %v", err)
	}
	if entries, _ := os.ReadDir(migDir); len(entries) != 2 {
		t.Fatalf("migrations dir changed: %v", entries)
	}
}
