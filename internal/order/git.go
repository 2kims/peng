package order

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Plan is what CI would replay: the lines of the order file, then the
// migrations that have none yet, in the order they will be added.
type Plan struct {
	// Files are the migration files, by name.
	Files   map[string][]byte
	Lines   []Entry
	Pending []Entry
	// Branch holds the IDs of the pending migrations the branch adds or
	// changes (PlanBranch only).
	Branch map[string]bool
	// Changed reports whether the branch changes any migration file, a
	// deleted one included (PlanBranch only).
	Changed bool
	// Rebased is Pending as a rebase merge of the branch would add it, by
	// commit. It is nil when that is the same order (PlanBranch only).
	Rebased []Entry
}

// CutBroken shortens Pending to the migrations before the first whose
// files cannot be used, and returns what is wrong with that one. Without
// it, one such migration fails the replay of all.
//
// A .down.sql without an .up.sql is not a migration and has no place: it
// is left out of the replay and reported when nothing else is wrong.
func (p *Plan) CutBroken() error {
	inFile := map[string]bool{}
	for _, e := range p.Lines {
		inFile[e.ID()] = true
	}
	var orphans []string
	for name := range p.Files {
		id, ok := strings.CutSuffix(name, ".down.sql")
		if !ok || inFile[id] || !upFilePattern.MatchString(id+".up.sql") {
			continue
		}
		if _, ok := p.Files[id+".up.sql"]; !ok {
			orphans = append(orphans, id)
		}
	}
	sort.Strings(orphans)
	for _, id := range orphans {
		delete(p.Files, id+".down.sql")
	}
	byVersion := map[string]string{}
	for _, e := range p.Lines {
		byVersion[e.Version] = e.ID()
	}
	for i, e := range p.Pending {
		var err error
		if other, ok := byVersion[e.Version]; ok {
			err = fmt.Errorf("migration %s has the same version as %s (every migration needs its own version)", e.ID(), other)
		} else if _, ok := p.Files[e.ID()+".down.sql"]; !ok {
			err = fmt.Errorf("migration %s is missing its .down.sql file (every migration must have both files)", e.ID())
		}
		if err != nil {
			for _, cut := range p.Pending[i:] {
				delete(p.Files, cut.ID()+".up.sql")
				delete(p.Files, cut.ID()+".down.sql")
			}
			p.Pending = p.Pending[:i]
			return err
		}
		byVersion[e.Version] = e.ID()
	}
	if len(orphans) > 0 {
		return fmt.Errorf("migration %s is missing its .up.sql file", orphans[0])
	}
	return nil
}

var upFilePattern = regexp.MustCompile(`^((\d+)_([a-zA-Z0-9_]+))\.up\.sql$`)

// repo runs git in a migrations directory.
type repo struct{ dir string }

func (r repo) git(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(gitEnv(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS=0", "GIT_NOGLOB_PATHSPECS=0")
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("git is not on PATH")
		}
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// gitEnv is the environment without the variables Git sets for hooks:
// with GIT_DIR set, git would take dir for the root of the worktree.
func gitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		switch key, _, _ := strings.Cut(kv, "="); key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_PREFIX":
		default:
			env = append(env, kv)
		}
	}
	return env
}

func (r repo) line(ctx context.Context, args ...string) (string, error) {
	out, err := r.git(ctx, nil, args...)
	return strings.TrimSpace(string(out)), err
}

func (r repo) commit(ctx context.Context, ref string) (string, error) {
	sha, err := r.line(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		// Tell a missing commit from a directory git cannot use at all.
		if _, err := r.line(ctx, "rev-parse", "--git-dir"); err != nil {
			return "", err
		}
		if ref == "HEAD" {
			return "", fmt.Errorf("this repository has no commits yet")
		}
		return "", fmt.Errorf("%q is not a commit in this repository; fetch it first (`git fetch origin main`)", ref)
	}
	return sha, nil
}

// checkHistory fails in a shallow clone, whose history is incomplete.
func (r repo) checkHistory(ctx context.Context) error {
	shallow, err := r.line(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if shallow == "true" {
		return fmt.Errorf("this is a shallow clone, and the order comes from the history: run `git fetch --unshallow` (in GitHub Actions, check out with `fetch-depth: 0`)")
	}
	return nil
}

// files reads the order file and the .sql files directly in the
// directory, as of a commit. A directory the commit lacks has none.
func (r repo) files(ctx context.Context, commit string) (map[string][]byte, error) {
	prefix, err := r.line(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		return nil, err
	}
	tree := commit + ":" + strings.TrimSuffix(prefix, "/")
	if _, err := r.git(ctx, nil, "rev-parse", "--verify", "--quiet", tree); err != nil {
		return map[string][]byte{}, nil
	}
	// --full-tree: the paths are relative to the tree named, not to dir.
	out, err := r.git(ctx, nil, "ls-tree", "-z", "--full-tree", tree)
	if err != nil {
		return nil, err
	}
	var names []string
	var request strings.Builder
	for entry := range strings.SplitSeq(string(out), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || fields[1] != "blob" || !wanted(name) {
			continue
		}
		names = append(names, name)
		request.WriteString(fields[2] + "\n")
	}
	out, err = r.git(ctx, strings.NewReader(request.String()), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte, len(names))
	br := bufio.NewReader(bytes.NewReader(out))
	for _, name := range names {
		var sha, kind string
		var size int
		if _, err := fmt.Fscanf(br, "%s %s %d\n", &sha, &kind, &size); err != nil {
			return nil, fmt.Errorf("git cat-file: read %s: %w", name, err)
		}
		body := make([]byte, size+1) // the content and a newline
		if _, err := io.ReadFull(br, body); err != nil {
			return nil, fmt.Errorf("git cat-file: read %s: %w", name, err)
		}
		files[name] = body[:size]
	}
	return files, nil
}

func wanted(name string) bool { return name == FileName || strings.HasSuffix(name, ".sql") }

// changes returns the files directly in the directory that differ between
// commit and the worktree, untracked ones included: true when the file
// exists in the worktree, false when it was deleted.
func (r repo) changes(ctx context.Context, commit string) (map[string]bool, error) {
	diff, err := r.git(ctx, nil, "diff", "--no-ext-diff", "--no-renames", "--name-only", "--relative", "-z", commit, "--", ".")
	if err != nil {
		return nil, err
	}
	untracked, err := r.git(ctx, nil, "ls-files", "--others", "--exclude-standard", "-z", "--", ".")
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for name := range strings.SplitSeq(string(diff)+string(untracked), "\x00") {
		if strings.Contains(name, "/") || !wanted(name) {
			continue
		}
		_, err := os.Lstat(filepath.Join(r.dir, name))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		out[name] = err == nil
	}
	return out, nil
}

// arrival returns the place of each migration in the order they reached
// commit's branch: by the first-parent commit that added the .up.sql, then
// by version. A migration removed and added again counts from the last
// time. The options spell out what a user's Git settings (log.diffMerges,
// log.showRoot) could otherwise change.
func (r repo) arrival(ctx context.Context, commit string) (map[string]int, error) {
	return r.additions(ctx, "--first-parent", "--diff-merges=first-parent", commit)
}

// additions returns the place of each migration in the order the commits
// that git log selects added them.
func (r repo) additions(ctx context.Context, selection ...string) (map[string]int, error) {
	args := []string{"log", "--root", "--no-renames", "--no-ext-diff", "--diff-filter=A", "--reverse",
		"--relative", "--format=tformat:commit", "--name-only"}
	args = append(append(args, selection...), "--", "*.up.sql")
	out, err := r.git(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	place := map[string]int{}
	n := 0
	var added []Entry
	flush := func() {
		sortByVersion(added)
		for _, e := range added {
			n++
			place[e.ID()] = n
		}
		added = nil
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if line == "commit" {
			flush()
		} else if m := upFilePattern.FindStringSubmatch(line); m != nil {
			added = append(added, Entry{Version: m[2], Name: m[3]})
		}
	}
	flush()
	return place, nil
}

func sortByVersion(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Version != entries[j].Version {
			return entries[i].Version < entries[j].Version
		}
		return entries[i].Name < entries[j].Name
	})
}

// pending returns the migrations in files that have no line, unsorted.
func pending(files map[string][]byte, lines []Entry) []Entry {
	hasLine := map[string]bool{}
	for _, e := range lines {
		hasLine[e.ID()] = true
	}
	var out []Entry
	for name, body := range files {
		if m := upFilePattern.FindStringSubmatch(name); m != nil && !hasLine[m[1]] {
			out = append(out, Entry{Version: m[2], Name: m[3], Checksum: checksum(string(body))})
		}
	}
	return out
}

func sortByArrival(entries []Entry, place map[string]int) error {
	for _, e := range entries {
		if place[e.ID()] == 0 {
			return fmt.Errorf("cannot tell from the Git history when %s was added", e.ID())
		}
	}
	sort.Slice(entries, func(i, j int) bool { return place[entries[i].ID()] < place[entries[j].ID()] })
	return nil
}

// PlanMain plans `peng order append` for the checked-out commit: the
// migrations without a line, in the order they reached the branch.
func PlanMain(ctx context.Context, dir string) (*Plan, error) {
	r := repo{dir}
	head, err := r.commit(ctx, "HEAD")
	if err != nil {
		return nil, err
	}
	changed, err := r.changes(ctx, head)
	if err != nil {
		return nil, err
	}
	if len(changed) > 0 {
		return nil, fmt.Errorf("%s has uncommitted changes; the order comes from the commits, so commit them first", dir)
	}
	files, err := r.files(ctx, head)
	if err != nil {
		return nil, err
	}
	content, ok := files[FileName]
	if !ok {
		return nil, errNoOrderFile(dir)
	}
	p := &Plan{Files: files}
	if p.Lines, err = Parse(Path(dir), string(content)); err != nil {
		return nil, err
	}
	p.Pending = pending(files, p.Lines)
	if len(p.Pending) == 0 {
		return p, nil
	}
	if err := r.checkHistory(ctx); err != nil {
		return nil, err
	}
	place, err := r.arrival(ctx, head)
	if err != nil {
		return nil, err
	}
	return p, sortByArrival(p.Pending, place)
}

func errNoOrderFile(dir string) error {
	return fmt.Errorf("there is no migration order file %s; start one with `peng order init`", Path(dir))
}

// PlanBranch plans `peng order verify`: base's order file and migrations
// with the worktree's changes since it left base. It fails when a change
// is not allowed whatever the SQL does.
func PlanBranch(ctx context.Context, dir, base string) (*Plan, error) {
	r := repo{dir}
	baseCommit, err := r.commit(ctx, base)
	if err != nil {
		return nil, err
	}
	if err := r.checkHistory(ctx); err != nil {
		return nil, err
	}
	fork, err := r.line(ctx, "merge-base", baseCommit, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("this branch and %s have no common history", base)
	}
	changed, err := r.changes(ctx, fork)
	if err != nil {
		return nil, err
	}
	// What base has too, by another way, is not the branch's change. Git
	// compares, so a checkout with other line endings is not a change.
	fromBase, err := r.changes(ctx, baseCommit)
	if err != nil {
		return nil, err
	}
	for name := range changed {
		if _, ok := fromBase[name]; !ok {
			delete(changed, name)
		}
	}
	files, err := r.files(ctx, baseCommit)
	if err != nil {
		return nil, err
	}

	p := &Plan{Files: files, Branch: map[string]bool{}}
	content, onBase := files[FileName]
	if exists, ok := changed[FileName]; ok {
		if onBase {
			return nil, fmt.Errorf("this branch changes %s, which only CI may do; restore it with `git checkout %s -- %s`", Path(dir), base, Path(dir))
		}
		if exists {
			// `peng order init` on this branch.
			if content, err = os.ReadFile(Path(dir)); err != nil {
				return nil, err
			}
			onBase = true
		}
	}
	if !onBase {
		return nil, errNoOrderFile(dir)
	}
	if p.Lines, err = Parse(Path(dir), string(content)); err != nil {
		return nil, err
	}

	lineOf := map[string]Entry{}
	for _, e := range p.Lines {
		lineOf[e.ID()] = e
	}
	names := make([]string, 0, len(changed))
	for name := range changed {
		if name != FileName {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	p.Changed = len(names) > 0
	onBaseBefore := map[string]bool{}
	for name := range files {
		onBaseBefore[name] = true
	}
	var refused []string
	for _, name := range names {
		migration := strings.TrimSuffix(strings.TrimSuffix(name, ".up.sql"), ".down.sql")
		line, hasLine := lineOf[migration]
		if !changed[name] {
			if hasLine && onBaseBefore[name] {
				refused = append(refused, name+" is deleted")
			}
			delete(files, name)
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if m := upFilePattern.FindStringSubmatch(name); m != nil {
			if hasLine && checksum(string(body)) != line.Checksum {
				refused = append(refused, name+" is changed")
			}
			if !hasLine {
				p.Branch[m[1]] = true
			}
		}
		files[name] = body
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("migrations in the order file cannot change, because shared databases may have run them: %s; put the change in a new migration", strings.Join(refused, ", "))
	}

	// Those already on base come first, then the branch's.
	var waiting, added []Entry
	for _, e := range pending(files, p.Lines) {
		if onBaseBefore[e.ID()+".up.sql"] {
			waiting = append(waiting, e)
		} else {
			added = append(added, e)
		}
	}
	if len(waiting) > 0 {
		place, err := r.arrival(ctx, baseCommit)
		if err != nil {
			return nil, err
		}
		if err := sortByArrival(waiting, place); err != nil {
			return nil, err
		}
	}
	sortByVersion(added)
	p.Pending = append(waiting[:len(waiting):len(waiting)], added...)

	// A rebase drops merge commits. Uncommitted migrations come last.
	place, err := r.additions(ctx, "--no-merges", "--topo-order", baseCommit+"..HEAD")
	if err != nil {
		return nil, err
	}
	// One waiting on base that the branch deleted and added again moves
	// too; one that base got from this branch by a squash does not.
	var stay, moved []Entry
	var atFork map[string][]byte
	for _, e := range waiting {
		if place[e.ID()] != 0 && atFork == nil {
			if atFork, err = r.files(ctx, fork); err != nil {
				return nil, err
			}
		}
		if _, ok := atFork[e.ID()+".up.sql"]; ok && place[e.ID()] != 0 {
			moved = append(moved, e)
		} else {
			stay = append(stay, e)
		}
	}
	rebased := append(moved, added...)
	sort.SliceStable(rebased, func(i, j int) bool {
		a, b := place[rebased[i].ID()], place[rebased[j].ID()]
		return a != 0 && (b == 0 || a < b)
	})
	if rebased = append(stay, rebased...); !slices.Equal(rebased, p.Pending) {
		p.Rebased = rebased
	}
	return p, nil
}

// Append adds lines to dir's order file.
func Append(dir string, entries []Entry) error {
	content, err := os.ReadFile(Path(dir))
	if err != nil {
		return err
	}
	out := string(content)
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return os.WriteFile(Path(dir), []byte(out+formatLines(entries)), 0o644)
}
