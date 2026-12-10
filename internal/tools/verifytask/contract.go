package main

// Changed files, Go-change detection and contract command validation.

import (
	"fmt"
	"path"
	"strconv"
	"strings"
)

// changedFiles lists the files that differ between two commits. With
// --no-renames a move shows as a deletion plus an addition, so a
// protected file moved into an owned path still fails ownership.
func changedFiles(repo, from, to string) ([]string, error) {
	out, err := gitRaw(repo, "diff", "--name-only", "--no-renames", "-z", from, to)
	if err != nil {
		return nil, fmt.Errorf("git diff %s %s: %w", from, to, err)
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// goFilesChanged reports whether a change can affect Go builds or
// tests:
//   - *.go, *.s, *.c, *.h anywhere; go.mod, go.sum, go.work, go.work.sum;
//   - any file in a directory that holds Go files (at the merge base or
//     at HEAD);
//   - any file below such a directory that is under a testdata/
//     directory or matched by one of its //go:embed patterns.
//
// Files below a Go package only by ancestry (rs/** under the root
// package, which embeds nothing) are not Go changes; contracts whose
// Go tests read such files set go_test_always.
func goFilesChanged(repo, base, head string, changed []string) bool {
	g := &goTree{repo: repo, revs: []string{base, head}, embeds: map[string][]string{}}
	for _, f := range changed {
		b := path.Base(f)
		switch path.Ext(f) {
		case ".go", ".s", ".c", ".h":
			return true
		}
		if b == "go.mod" || b == "go.sum" || b == "go.work" || b == "go.work.sum" {
			return true
		}
		if g.affects(f) {
			return true
		}
	}
	return false
}

type goTree struct {
	repo   string
	revs   []string
	files  map[string][]string // dir -> .go files (any rev), loaded lazily
	embeds map[string][]string // dir -> //go:embed patterns
}

func (g *goTree) load() {
	if g.files != nil {
		return
	}
	g.files = map[string][]string{}
	seen := map[string]bool{}
	for _, rev := range g.revs {
		out, err := gitRaw(g.repo, "ls-tree", "-r", "-z", "--name-only", rev)
		if err != nil {
			continue
		}
		for _, f := range strings.Split(string(out), "\x00") {
			if strings.HasSuffix(f, ".go") && !seen[f] {
				seen[f] = true
				g.files[path.Dir(f)] = append(g.files[path.Dir(f)], f)
			}
		}
	}
}

func (g *goTree) affects(f string) bool {
	g.load()
	dir := path.Dir(f)
	if len(g.files[dir]) > 0 {
		return true
	}
	for d := dir; d != "."; {
		d = path.Dir(d)
		if len(g.files[d]) == 0 {
			continue
		}
		rel := strings.TrimPrefix(f, d+"/")
		if d == "." {
			rel = f
		}
		for _, seg := range strings.Split(path.Dir(rel), "/") {
			if seg == "testdata" {
				return true
			}
		}
		if embedMatches(g.embedPatterns(d), rel) {
			return true
		}
	}
	return false
}

// embedPatterns collects the //go:embed patterns of the Go files in dir
// at every rev.
func (g *goTree) embedPatterns(dir string) []string {
	if p, ok := g.embeds[dir]; ok {
		return p
	}
	var pats []string
	for _, f := range g.files[dir] {
		for _, rev := range g.revs {
			for _, line := range strings.Split(showFile(g.repo, rev, f), "\n") {
				line = strings.TrimSpace(line)
				if !strings.HasPrefix(line, "//go:embed ") {
					continue
				}
				pats = append(pats, splitEmbedArgs(strings.TrimPrefix(line, "//go:embed "))...)
			}
		}
	}
	g.embeds[dir] = pats
	return pats
}

// splitEmbedArgs splits //go:embed arguments: space-separated, each
// optionally "quoted" or `quoted`, with an optional all: prefix.
func splitEmbedArgs(s string) []string {
	var out []string
	for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
		var arg string
		switch s[0] {
		case '"', '`':
			end := strings.IndexByte(s[1:], s[0])
			if end < 0 {
				return out
			}
			arg = s[:end+2]
			if uq, err := strconv.Unquote(arg); err == nil {
				arg = uq
			}
			s = s[end+2:]
		default:
			i := strings.IndexAny(s, " \t")
			if i < 0 {
				i = len(s)
			}
			arg, s = s[:i], s[i:]
		}
		out = append(out, strings.TrimPrefix(arg, "all:"))
	}
	return out
}

// embedMatches reports whether rel (relative to the embedding package)
// is matched by a pattern, directly or through a matched directory.
func embedMatches(patterns []string, rel string) bool {
	for _, p := range patterns {
		for cand := rel; cand != "."; cand = path.Dir(cand) {
			if ok, _ := path.Match(p, cand); ok {
				return true
			}
		}
	}
	return false
}

// checkCommands validates the commands a contract configures: none may
// be empty or whitespace, corpus_digest commands must use {kinds} and
// the canary command {names}.
func checkCommands(m *Manifest) Check {
	var bad []string
	blank := func(s string) bool { return strings.TrimSpace(s) == "" }
	for i, c := range m.MustPass {
		if blank(c) {
			bad = append(bad, fmt.Sprintf("must_pass[%d] is empty", i))
		}
	}
	if cd := m.CorpusDigest; cd != nil {
		for _, x := range []struct{ name, cmd string }{{"go_cmd", cd.GoCmd}, {"rust_cmd", cd.RustCmd}} {
			switch {
			case cd.Kinds != nil && blank(x.cmd), x.cmd != "" && blank(x.cmd):
				bad = append(bad, "corpus_digest."+x.name+" is empty")
			case x.cmd != "" && !strings.Contains(x.cmd, "{kinds}"):
				bad = append(bad, "corpus_digest."+x.name+" lacks {kinds}")
			}
		}
	}
	if cm := m.CanaryMutants; cm != nil {
		switch {
		case cm.Names != nil && blank(cm.Cmd), cm.Cmd != "" && blank(cm.Cmd):
			bad = append(bad, "canary_mutants.cmd is empty")
		case cm.Cmd != "" && !strings.Contains(cm.Cmd, "{names}"):
			bad = append(bad, "canary_mutants.cmd lacks {names}")
		}
	}
	for i, f := range m.FuzzSmoke {
		if blank(f.Cmd) {
			bad = append(bad, fmt.Sprintf("fuzz_smoke[%d] (%s) cmd is empty", i, f.Name))
		}
	}
	for i, sb := range m.SizeBudget {
		if blank(sb.Build) {
			bad = append(bad, fmt.Sprintf("size_budget[%d] (%s) build is empty", i, sb.Name))
		}
		if blank(sb.Artifact) {
			bad = append(bad, fmt.Sprintf("size_budget[%d] (%s) artifact is empty", i, sb.Name))
		}
	}
	if len(bad) > 0 {
		return Check{Name: "contract commands valid", Detail: strings.Join(bad, "; ")}
	}
	return Check{Name: "contract commands valid", OK: true}
}
