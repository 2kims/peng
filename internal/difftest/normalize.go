//go:build pengoracle

package difftest

// Every normalization the harness applies before comparing two sides
// lives in this file (plan section 4, review C1): anything not removed
// here is compared exactly. The coordinator owns this file once R-d
// merges; it is on the verifier's forbidden list.

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
)

// RootToken replaces a case root in every compared string.
const RootToken = "$ROOT"

// TimestampToken replaces a timestamp that parses and lies in the run
// window. A timestamp outside the window, or one that does not parse,
// is left as it is, so a wrong value or format still differs.
const TimestampToken = "$TS"

// windowSlack widens the run window on both sides: SQLite's clock is
// read with millisecond precision and engines may round.
const windowSlack = 2 * time.Second

// Window is the time span of one side's run of a case.
type Window struct{ Start, End time.Time }

// Contains reports whether t lies in the window (with slack).
func (w Window) Contains(t time.Time) bool {
	return !t.Before(w.Start.Add(-windowSlack)) && !t.After(w.End.Add(windowSlack))
}

// exactMessageCategories are the error categories whose message both
// engines must produce byte for byte (contract 4.1, D-R5). For every
// other category only the category and the extra fields are compared.
var exactMessageCategories = map[string]bool{
	"migration_pair":     true,
	"out_of_order":       true,
	"empty_migration":    true,
	"validation":         true,
	"directive":          true,
	"missing_files":      true,
	"dsn_invalid":        true,
	"database_not_found": true,
	"newer_database":     true,
	"drift":              true,
	"atomic_unsupported": true,
	"migration_order":    true,
}

// Roots is the list of strings that stand for a case root: the root as
// given to the engine and its symlink-resolved form (on macOS
// /var/folders/... is /private/var/folders/...).
type Roots []string

// NewRoots returns the replacement list for root, longest form first so
// a resolved path is not half-replaced by its shorter alias.
func NewRoots(root string, resolved ...string) Roots {
	set := map[string]bool{root: true}
	for _, r := range resolved {
		if r != "" {
			set[r] = true
		}
	}
	var out Roots
	for r := range set {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// Replace substitutes RootToken for every root in s. Unlike the corpus
// projection, separators are never rewritten on Windows: a `\` versus
// `/` difference between engines is a divergence (corpus/README.md,
// projection step 3).
func (r Roots) Replace(s string) string {
	for _, root := range r {
		s = strings.ReplaceAll(s, root, RootToken)
	}
	return s
}

// ProjectJSON projects one engine result for comparison:
//   - every duration_ms key is dropped (wall time);
//   - an applied_at that parses as RFC 3339 and lies in the window
//     becomes TimestampToken;
//   - case roots become RootToken in every string;
//   - an error object whose category is not in the exact-message list
//     loses its message.
//
// Unlike the corpus projection, schema and command are kept: the
// harness compares them too.
func ProjectJSON(v any, roots Roots, w Window) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			switch k {
			case "duration_ms":
				continue
			case "applied_at":
				if s, ok := val.(string); ok {
					out[k] = projectRFC3339(s, w)
					continue
				}
			}
			out[k] = ProjectJSON(val, roots, w)
		}
		if errObj, ok := out["error"].(map[string]any); ok {
			if cat, _ := errObj["category"].(string); !exactMessageCategories[cat] {
				delete(errObj, "message")
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = ProjectJSON(val, roots, w)
		}
		return out
	case string:
		return roots.Replace(t)
	default:
		return v
	}
}

func projectRFC3339(s string, w Window) string {
	ts, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || !w.Contains(ts) {
		return s
	}
	return TimestampToken
}

// sqliteDefaultTimestamp is the shape strftime('%Y-%m-%dT%H:%M:%fZ',
// 'now') produces: the bookkeeping DDL's applied_at default (contract
// 5.1).
var sqliteDefaultTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

// ProjectAppliedAtColumn projects a stored peng_migrations.applied_at:
// TimestampToken when it has the DDL default's exact shape and lies in
// the window, the raw value otherwise.
func ProjectAppliedAtColumn(raw string, w Window) string {
	if !sqliteDefaultTimestamp.MatchString(raw) {
		return raw
	}
	ts, err := time.Parse("2006-01-02T15:04:05.000Z", raw)
	if err != nil || !w.Contains(ts) {
		return raw
	}
	return TimestampToken
}

// Stdout forms of an engine process (contract 1: exactly one JSON
// object followed by a newline).
const (
	StdoutJSON      = "json"
	StdoutEmpty     = "empty"
	StdoutNotJSON   = "not_json"
	StdoutNoNewline = "json_without_newline"
	StdoutTrailing  = "json_with_trailing_output"
)

// ParseStdout classifies stdout and decodes the JSON object when there
// is one.
func ParseStdout(b []byte) (map[string]any, string) {
	if len(b) == 0 {
		return nil, StdoutEmpty
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, StdoutNotJSON
	}
	rest := b[dec.InputOffset():]
	switch {
	case len(rest) == 0:
		return obj, StdoutNoNewline
	case string(rest) == "\n":
		return obj, StdoutJSON
	default:
		return obj, StdoutTrailing
	}
}

// ProjectProcess is the compared view of how a process ended: stderr,
// timing and the JSON itself are not part of it.
func ProjectProcess(o Outcome) map[string]any {
	_, form := ParseStdout(o.Stdout)
	p := map[string]any{"exit": o.Exit, "stdout": form}
	if o.Signal != "" {
		p["signal"] = o.Signal
	}
	if o.TimedOut {
		p["timed_out"] = true
	}
	if o.StartErr != "" {
		p["start_error"] = true
	}
	return p
}
