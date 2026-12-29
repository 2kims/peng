package order

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// gitRepo is a repository with a migrations directory, on branch main.
type gitRepo struct {
	t         *testing.T
	root, dir string
}

func newGitRepo(t *testing.T) *gitRepo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	config := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(config, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": config, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid",
	} {
		t.Setenv(k, v)
	}
	root := t.TempDir()
	g := &gitRepo{t: t, root: root, dir: filepath.Join(root, "app", "migrations")}
	if err := os.MkdirAll(g.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	g.git("init", "-q", "-b", "main")
	return g
}

func (g *gitRepo) git(args ...string) {
	g.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = g.root
	if out, err := cmd.CombinedOutput(); err != nil {
		g.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// commit writes the migrations and commits everything.
func (g *gitRepo) commit(migrations ...string) {
	g.t.Helper()
	for _, m := range migrations {
		write(g.t, g.dir, m, "up "+m)
	}
	g.git("add", "-A")
	g.git("commit", "-q", "--allow-empty", "--allow-empty-message", "-m", strings.Join(migrations, " "))
}

func (g *gitRepo) order(migrations ...string) {
	g.t.Helper()
	var entries []Entry
	for _, m := range migrations {
		entries = append(entries, entry(m))
	}
	if err := os.WriteFile(Path(g.dir), []byte(Format(entries)), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitRepo) remove(migration string) {
	g.t.Helper()
	for _, suffix := range []string{".up.sql", ".down.sql"} {
		if err := os.Remove(filepath.Join(g.dir, migration+suffix)); err != nil {
			g.t.Fatal(err)
		}
	}
}

func entryIDs(entries []Entry) []string {
	out := []string{}
	for _, e := range entries {
		out = append(out, e.ID())
	}
	return out
}

func wantIDs(t *testing.T, got []Entry, want ...string) {
	t.Helper()
	if ids := entryIDs(got); !reflect.DeepEqual(ids, append([]string{}, want...)) {
		t.Fatalf("got %v, want %v", ids, want)
	}
}

func TestPlanMain_OrderOfArrival(t *testing.T) {
	g := newGitRepo(t)
	g.order("0999_base")
	g.commit("0999_base")
	// a is committed first but merges last; c is squashed in; d and e come
	// from one merge and are ordered by version.
	g.git("checkout", "-q", "-b", "a")
	g.commit("1000_a")
	g.git("checkout", "-q", "-b", "b", "main")
	g.commit("1005_b")
	g.git("checkout", "-q", "-b", "c", "main")
	g.commit("0500_c")
	g.git("checkout", "-q", "-b", "d", "main")
	g.commit("1007_e")
	g.commit("1006_d")
	g.git("checkout", "-q", "main")
	g.git("merge", "-q", "--no-ff", "-m", "b", "b")
	g.git("merge", "-q", "--squash", "c")
	g.git("commit", "-q", "-m", "c")
	g.git("merge", "-q", "--no-ff", "-m", "d", "d")
	g.git("merge", "-q", "--no-ff", "-m", "a", "a")
	// An archived migration is not one.
	if err := os.Mkdir(filepath.Join(g.dir, "archive"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(g.dir, "archive"), "0001_old", "x")
	g.commit()

	p, err := PlanMain(context.Background(), g.dir)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, p.Lines, "0999_base")
	wantIDs(t, p.Pending, "1005_b", "0500_c", "1006_d", "1007_e", "1000_a")
	if want := entry("1005_b"); p.Pending[0] != want {
		t.Fatalf("entry = %+v, want %+v", p.Pending[0], want)
	}

	// Editing a waiting migration keeps its place; removing and adding it
	// again does not.
	write(t, g.dir, "1005_b", "fixed")
	g.commit()
	g.remove("0500_c")
	g.commit()
	g.commit("0500_c")
	if p, err = PlanMain(context.Background(), g.dir); err != nil {
		t.Fatal(err)
	}
	wantIDs(t, p.Pending, "1005_b", "1006_d", "1007_e", "1000_a", "0500_c")
}

func TestPlanMain_Refusals(t *testing.T) {
	ctx := context.Background()
	g := newGitRepo(t)
	g.commit("1000_a")
	if _, err := PlanMain(ctx, g.dir); err == nil || !strings.Contains(err.Error(), "peng order init") {
		t.Fatalf("without an order file: %v", err)
	}
	g.order()
	g.commit()
	write(t, g.dir, "1001_b", "x")
	if _, err := PlanMain(ctx, g.dir); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("with uncommitted migrations: %v", err)
	}
	g.commit()

	shallow := t.TempDir()
	g.git("clone", "-q", "--depth", "1", "file://"+filepath.ToSlash(g.root), shallow)
	if _, err := PlanMain(ctx, filepath.Join(shallow, "app", "migrations")); err == nil || !strings.Contains(err.Error(), "fetch-depth: 0") {
		t.Fatalf("shallow clone: %v", err)
	}
}

func TestPlanBranch_BehindMain(t *testing.T) {
	ctx := context.Background()
	g := newGitRepo(t)
	g.order("0999_base")
	g.commit("0999_base")
	g.git("checkout", "-q", "-b", "feature")
	g.commit("1000_a")
	g.git("checkout", "-q", "main")
	g.commit("1005_b")
	g.order("0999_base", "1005_b")
	g.commit()
	g.commit("1002_waiting")
	g.git("checkout", "-q", "feature")
	write(t, g.dir, "0998_uncommitted", "up 0998_uncommitted")

	// As in a hook run in a linked worktree.
	t.Setenv("GIT_DIR", filepath.Join(g.root, ".git"))
	p, err := PlanBranch(ctx, g.dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, p.Lines, "0999_base", "1005_b")
	wantIDs(t, p.Pending, "1002_waiting", "0998_uncommitted", "1000_a")
	if want := map[string]bool{"0998_uncommitted": true, "1000_a": true}; !reflect.DeepEqual(p.Branch, want) {
		t.Fatalf("branch = %v", p.Branch)
	}
	if string(p.Files["1005_b.up.sql"]) != "up 1005_b" {
		t.Fatalf("main's migration is missing: %q", p.Files["1005_b.up.sql"])
	}
	// The worktree is untouched.
	if _, err := os.Stat(filepath.Join(g.dir, "1005_b.up.sql")); !os.IsNotExist(err) {
		t.Fatalf("PlanBranch wrote to the worktree: %v", err)
	}
}

func TestPlanBranch_Changes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		change  func(g *gitRepo)
		err     string
		pending []string
		branch  []string
	}{
		{name: "nothing", change: func(*gitRepo) {}, pending: []string{"1005_waiting"}},
		{name: "edit an ordered migration", change: func(g *gitRepo) { write(g.t, g.dir, "1000_a", "edited") }, err: "1000_a.up.sql is changed"},
		{name: "delete an ordered migration", change: func(g *gitRepo) { g.remove("1000_a") }, err: "1000_a.up.sql is deleted"},
		{name: "edit an ordered down", pending: []string{"1005_waiting"}, change: func(g *gitRepo) {
			if err := os.WriteFile(filepath.Join(g.dir, "1000_a.down.sql"), []byte("fixed"), 0o644); err != nil {
				g.t.Fatal(err)
			}
		}},
		{name: "edit the order file", change: func(g *gitRepo) { g.order("1000_a", "1005_waiting") }, err: "only CI"},
		{name: "delete the order file", change: func(g *gitRepo) {
			if err := os.Remove(Path(g.dir)); err != nil {
				g.t.Fatal(err)
			}
		}, err: "only CI"},
		{name: "fix a waiting migration", change: func(g *gitRepo) { write(g.t, g.dir, "1005_waiting", "fixed") }, pending: []string{"1005_waiting"}, branch: []string{"1005_waiting"}},
		{name: "drop a waiting migration", change: func(g *gitRepo) { g.remove("1005_waiting") }},
		{name: "staged only", change: func(g *gitRepo) { write(g.t, g.dir, "1001_new", "x"); g.git("add", "-A") }, pending: []string{"1005_waiting", "1001_new"}, branch: []string{"1001_new"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGitRepo(t)
			g.order("1000_a")
			g.commit("1000_a")
			g.commit("1005_waiting")
			g.git("checkout", "-q", "-b", "feature")
			tc.change(g)
			p, err := PlanBranch(ctx, g.dir, "main")
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantIDs(t, p.Pending, tc.pending...)
			if len(p.Branch) != len(tc.branch) || (len(tc.branch) > 0 && !p.Branch[tc.branch[0]]) {
				t.Fatalf("branch = %v, want %v", p.Branch, tc.branch)
			}
		})
	}
}

// The branch was squash-merged, and its migrations wait on main: they keep
// main's place, although the branch's own commits still add them.
func TestPlanBranch_SquashedAndWaiting(t *testing.T) {
	g := newGitRepo(t)
	g.order()
	g.commit()
	g.git("checkout", "-q", "-b", "feature")
	g.commit("1000_a")
	g.git("checkout", "-q", "main")
	g.git("merge", "-q", "--squash", "feature")
	g.git("commit", "-q", "-m", "squash")
	g.commit("1001_b")
	g.git("checkout", "-q", "feature")
	g.commit("1002_c")
	p, err := PlanBranch(context.Background(), g.dir, "main")
	if err != nil || p.Rebased != nil {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	wantIDs(t, p.Pending, "1000_a", "1001_b", "1002_c")
}

// The branch was squash-merged and ordered; it still has its own copy.
func TestPlanBranch_AlreadyMerged(t *testing.T) {
	ctx := context.Background()
	g := newGitRepo(t)
	g.order()
	g.commit()
	g.git("checkout", "-q", "-b", "feature")
	g.commit("1000_a")
	g.git("checkout", "-q", "main")
	g.git("merge", "-q", "--squash", "feature")
	g.git("commit", "-q", "-m", "squash")
	g.order("1000_a")
	g.commit()
	g.git("checkout", "-q", "feature")
	p, err := PlanBranch(ctx, g.dir, "main")
	if err != nil || len(p.Pending) != 0 || len(p.Branch) != 0 {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	write(t, g.dir, "1000_a", "edited after the merge")
	if _, err := PlanBranch(ctx, g.dir, "main"); err == nil || !strings.Contains(err.Error(), "is changed") {
		t.Fatalf("edit after the merge: %v", err)
	}
}

func TestPlanBranch_OrderInit(t *testing.T) {
	ctx := context.Background()
	g := newGitRepo(t)
	g.commit("1000_a")
	g.git("checkout", "-q", "-b", "init")
	if _, err := PlanBranch(ctx, g.dir, "main"); err == nil || !strings.Contains(err.Error(), "peng order init") {
		t.Fatalf("without an order file: %v", err)
	}
	g.order("1000_a")
	p, err := PlanBranch(ctx, g.dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, p.Lines, "1000_a")
	wantIDs(t, p.Pending)
	if _, err := PlanBranch(ctx, g.dir, "--output=x"); err == nil || !strings.Contains(err.Error(), "not a commit") {
		t.Fatalf("option as base: %v", err)
	}
}

func TestAppend(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte("# kept\n"+strings.TrimSuffix(formatLines([]Entry{entry("1_a")}), "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Append(dir, []Entry{entry("2_b")}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if want := "# kept\n" + formatLines([]Entry{entry("1_a"), entry("2_b")}); string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// The user's Git settings must not change the order.
func TestArrival_GitSettings(t *testing.T) {
	g := newGitRepo(t)
	g.order()
	g.commit("0900_root")
	g.commit("1000_x")
	g.remove("1000_x")
	g.commit()
	g.commit("1005_y")
	g.git("checkout", "-q", "-b", "again")
	g.commit("1000_x")
	g.git("checkout", "-q", "main")
	g.git("merge", "-q", "--no-ff", "-m", "again", "again")
	g.git("config", "log.showRoot", "false")
	t.Setenv("GIT_LITERAL_PATHSPECS", "1")
	for _, v := range []string{"off", "combined", "cc", "remerge", "separate"} {
		g.git("config", "log.diffMerges", v)
		p, err := PlanMain(context.Background(), g.dir)
		if err != nil {
			t.Fatalf("log.diffMerges=%s: %v", v, err)
		}
		wantIDs(t, p.Pending, "0900_root", "1005_y", "1000_x")
	}
}

// A checkout with CRLF line endings is not a change; committing them is.
func TestPlanBranch_LineEndings(t *testing.T) {
	ctx := context.Background()
	g := newGitRepo(t)
	g.order()
	g.commit()
	g.git("checkout", "-q", "-b", "feature")
	write(t, g.dir, "1000_a", "SELECT 1;\n")
	g.commit()
	g.git("checkout", "-q", "main")
	g.git("merge", "-q", "--squash", "feature")
	g.git("commit", "-q", "-m", "squash")
	e := Entry{Version: "1000", Name: "a", Checksum: checksum("SELECT 1;\n")}
	if err := os.WriteFile(Path(g.dir), []byte(Format([]Entry{e})), 0o644); err != nil {
		t.Fatal(err)
	}
	g.commit()
	g.git("config", "core.autocrlf", "true")
	g.git("checkout", "-q", "feature")
	g.git("checkout", "main", "--", "app/migrations/order")
	crlf := filepath.Join(g.dir, "1000_a.up.sql")
	if err := os.WriteFile(crlf, []byte("SELECT 1;\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := PlanBranch(ctx, g.dir, "main")
	if err != nil || p.Changed {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	g.git("config", "core.autocrlf", "false")
	if err := os.WriteFile(Path(g.dir), []byte(Format([]Entry{e})), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBranch(ctx, g.dir, "main"); err == nil || !strings.Contains(err.Error(), "1000_a.up.sql is changed") {
		t.Fatalf("real line ending change: %v", err)
	}
}

func TestPlanMain_NotARepository(t *testing.T) {
	newGitRepo(t) // the environment
	if _, err := PlanMain(context.Background(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("err = %v", err)
	}
}

func TestPlanBranch_Rebased(t *testing.T) {
	ctx := context.Background()
	g := newGitRepo(t)
	g.order()
	g.commit("0900_waiting")
	g.git("checkout", "-q", "-b", "feature")
	g.commit("1007_e")
	g.git("checkout", "-q", "main")
	g.commit("1001_main")
	g.git("checkout", "-q", "feature")
	g.git("merge", "-q", "--no-edit", "main")
	g.commit("1006_d")
	write(t, g.dir, "1002_uncommitted", "x")
	p, err := PlanBranch(ctx, g.dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, p.Pending, "0900_waiting", "1001_main", "1002_uncommitted", "1006_d", "1007_e")
	wantIDs(t, p.Rebased, "0900_waiting", "1001_main", "1007_e", "1006_d", "1002_uncommitted")

	// It is the order append finds after a rebase merge.
	g.commit()
	g.git("rebase", "-q", "main")
	g.git("checkout", "-q", "main")
	g.git("merge", "-q", "--ff-only", "feature")
	after, err := PlanMain(ctx, g.dir)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, after.Pending, entryIDs(p.Rebased)...)

	// Deleting a waiting migration and adding it again moves it.
	g.git("checkout", "-q", "-b", "readd")
	g.commit("1010_h")
	g.remove("0900_waiting")
	g.commit()
	g.commit("0900_waiting")
	if p, err = PlanBranch(ctx, g.dir, "main"); err != nil {
		t.Fatal(err)
	}
	if n := len(p.Rebased); n == 0 || p.Rebased[n-1].ID() != "0900_waiting" || p.Pending[0].ID() != "0900_waiting" {
		t.Fatalf("pending = %v, rebased = %v", entryIDs(p.Pending), entryIDs(p.Rebased))
	}
	g.git("checkout", "-q", "main")

	// The usual case has only one order.
	g.git("checkout", "-q", "-b", "usual")
	g.commit("1008_f")
	g.commit("1009_g")
	if p, err = PlanBranch(ctx, g.dir, "main"); err != nil || p.Rebased != nil {
		t.Fatalf("rebased = %v, %v", p.Rebased, err)
	}
}
