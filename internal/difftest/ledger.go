//go:build pengoracle

package difftest

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// LedgerEntry is one accepted Go/Rust difference of
// corpus/divergences.yaml (format in that file's header comment).
type LedgerEntry struct {
	ID       string `yaml:"id"`
	Decision string `yaml:"decision"`
	// Cases is a glob over case IDs (scenario/<id>, gen/<seed>/<n>,
	// interop/<name>).
	Cases string `yaml:"cases"`
	// Path is a glob over a difference's path (such as error.message or
	// header[journal_mode]), or a surface name, which matches every
	// path of that surface.
	Path string `yaml:"path"`
	// Go and Rust are globs over side A's (Go's) and side B's (Rust's)
	// value; a value one side lacks is "<absent>".
	Go     string `yaml:"go"`
	Rust   string `yaml:"rust"`
	Reason string `yaml:"reason"`
	// Platforms, when set, limits the entry to these GOOS values
	// (linux, darwin, windows): elsewhere it neither matches nor counts
	// as stale.
	Platforms []string `yaml:"platforms,omitempty"`
	// Optional entries are never reported stale: for differences that
	// depend on the build machine rather than the OS (the C compiler that
	// built each engine's SQLite).
	Optional bool `yaml:"optional,omitempty"`
}

// applies reports whether the entry is in force on this platform.
func (e *LedgerEntry) applies() bool {
	return len(e.Platforms) == 0 || slices.Contains(e.Platforms, runtime.GOOS)
}

// Ledger is a loaded divergence ledger.
type Ledger struct {
	Entries []LedgerEntry `yaml:"entries"`
}

var (
	ledgerID       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	ledgerDecision = regexp.MustCompile(`^D-R[0-9]+$`)
)

// LoadLedger reads and validates a ledger file. Unknown keys, missing
// fields and duplicate ids are errors.
func LoadLedger(path string) (*Ledger, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseLedger(path, b)
}

// ParseLedger parses ledger bytes (name is used in messages).
func ParseLedger(name string, b []byte) (*Ledger, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var l Ledger
	if err := dec.Decode(&l); err != nil {
		return nil, fmt.Errorf("difftest: ledger %s: %w", name, err)
	}
	seen := map[string]bool{}
	for i, e := range l.Entries {
		var missing []string
		for _, f := range []struct{ name, v string }{{"id", e.ID}, {"decision", e.Decision}, {"cases", e.Cases}, {"path", e.Path}, {"go", e.Go}, {"rust", e.Rust}, {"reason", e.Reason}} {
			if strings.TrimSpace(f.v) == "" {
				missing = append(missing, f.name)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("difftest: ledger %s: entry %d (%q) lacks %s", name, i, e.ID, strings.Join(missing, ", "))
		}
		if !ledgerID.MatchString(e.ID) {
			return nil, fmt.Errorf("difftest: ledger %s: entry id %q is not short-kebab-case", name, e.ID)
		}
		if !ledgerDecision.MatchString(e.Decision) {
			return nil, fmt.Errorf("difftest: ledger %s: entry %s: decision %q is not D-Rn", name, e.ID, e.Decision)
		}
		if seen[e.ID] {
			return nil, fmt.Errorf("difftest: ledger %s: duplicate entry id %q", name, e.ID)
		}
		seen[e.ID] = true
		for _, p := range e.Platforms {
			if p != "linux" && p != "darwin" && p != "windows" {
				return nil, fmt.Errorf("difftest: ledger %s: entry %s: unknown platform %q", name, e.ID, p)
			}
		}
	}
	return &l, nil
}

// Matches reports whether the entry accepts the difference.
func (e *LedgerEntry) Matches(d Difference) bool {
	if !e.applies() || !Glob(e.Cases, d.Case) {
		return false
	}
	if e.Path != d.Surface && !Glob(e.Path, d.Path) {
		return false
	}
	return Glob(e.Go, d.A) && Glob(e.Rust, d.B)
}

// Tracker applies a ledger over a whole run: it filters each case's
// differences and remembers which entries fired, so entries that never
// fire can be reported as stale at the end.
type Tracker struct {
	mu     sync.Mutex
	ledger *Ledger
	fired  map[string]int
}

// NewTracker starts tracking a run against l (nil means an empty
// ledger).
func NewTracker(l *Ledger) *Tracker {
	if l == nil {
		l = &Ledger{}
	}
	return &Tracker{ledger: l, fired: map[string]int{}}
}

// Unlisted returns the differences no entry accepts, recording every
// entry that accepted one.
func (t *Tracker) Unlisted(diffs []Difference) []Difference {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Difference
	for _, d := range diffs {
		matched := false
		for i := range t.ledger.Entries {
			if t.ledger.Entries[i].Matches(d) {
				t.fired[t.ledger.Entries[i].ID]++
				matched = true
			}
		}
		if !matched {
			out = append(out, d)
		}
	}
	return out
}

// Stale returns the entries that accepted no difference so far.
func (t *Tracker) Stale() []LedgerEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []LedgerEntry
	for _, e := range t.ledger.Entries {
		if e.applies() && !e.Optional && t.fired[e.ID] == 0 {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Glob matches s against pattern: `*` matches any run of characters
// (including none and including `/`), `?` one character, `\` makes the
// next character literal; everything else matches itself.
func Glob(pattern, s string) bool {
	p := []rune(pattern)
	r := []rune(s)
	// Iterative matcher with backtracking on the last star.
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(r) {
		switch {
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, si
			pi++
		case pi < len(p) && p[pi] == '\\' && pi+1 < len(p) && p[pi+1] == r[si]:
			pi += 2
			si++
		case pi < len(p) && p[pi] != '\\' && (p[pi] == '?' || p[pi] == r[si]):
			pi++
			si++
		case star >= 0:
			pi = star + 1
			mark++
			si = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}
