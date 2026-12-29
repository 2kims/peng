//go:build pengoracle

package corpus

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ExactMessageCategories are the error categories whose messages both
// engines must produce byte for byte (contract 4.1). Projection drops
// the message of every other category.
var ExactMessageCategories = map[string]bool{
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

// Roots returns the forms of a case or vector root that projection
// replaces with $ROOT: the path as given to the engine and its
// symlink-resolved form, longest first so a resolved path that contains
// the given one (/private/var/... and /var/...) is replaced whole.
func Roots(root string) []string {
	out := []string{root}
	if real, err := filepath.EvalSymlinks(root); err == nil && real != root {
		out = append(out, real)
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// Project applies the projection of corpus/README.md to one engine
// result: drops duration_ms, replaces RFC 3339 applied_at values with
// $TS, replaces the roots with $ROOT (then, with windows, every backslash
// with a slash), drops non-exact error messages and the envelope's
// schema and command.
// The input is not modified.
func Project(v any, roots []string, windows bool) any {
	out := project(v, roots, windows)
	if m, ok := out.(map[string]any); ok {
		delete(m, "schema")
		delete(m, "command")
	}
	return out
}

func project(v any, roots []string, windows bool) any {
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			switch {
			case k == "duration_ms":
				continue
			case k == "applied_at" && isRFC3339(e):
				m[k] = "$TS"
			default:
				m[k] = project(e, roots, windows)
			}
		}
		if e, ok := m["error"].(map[string]any); ok {
			if cat, _ := e["category"].(string); !ExactMessageCategories[cat] {
				delete(e, "message")
			}
		}
		return m
	case []any:
		a := make([]any, len(x))
		for i, e := range x {
			a[i] = project(e, roots, windows)
		}
		return a
	case string:
		return projectString(x, roots, windows)
	default:
		return v
	}
}

func isRFC3339(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

func projectString(s string, roots []string, windows bool) string {
	for _, r := range roots {
		if r != "" && strings.Contains(s, r) {
			s = strings.ReplaceAll(s, r, "$ROOT")
		}
	}
	if windows {
		s = strings.ReplaceAll(s, `\`, "/")
	}
	return s
}

// ProjectExpect applies the Windows half of projection rule 3 to an
// expectation: with windows, every backslash in every string value (not
// in keys, as for results) becomes a slash. Expectations hold no roots
// and no applied_at timestamps to replace. Both sides of a match are then
// projected the same way, so escaped text in exact messages (Go %q
// escapes such as \" or \x00) and deliberate backslash labels (C:\proj)
// still match on Windows. Without windows the value is returned as is.
// The input is not modified.
func ProjectExpect(v any, windows bool) any {
	if !windows {
		return v
	}
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[k] = ProjectExpect(e, true)
		}
		return m
	case []any:
		a := make([]any, len(x))
		for i, e := range x {
			a[i] = ProjectExpect(e, true)
		}
		return a
	case string:
		return strings.ReplaceAll(x, `\`, "/")
	default:
		return v
	}
}

// SubsetMatch reports whether actual matches expect by the subset rule
// of corpus/README.md: every key of an expected object must be present
// in the actual object with a matching value (objects recurse), arrays
// must have the same length and match element by element, anything else
// must be equal. The error names the first difference by its JSON path.
func SubsetMatch(expect, actual any) error {
	return subsetMatch("$", expect, actual)
}

func subsetMatch(path string, expect, actual any) error {
	switch e := expect.(type) {
	case map[string]any:
		a, ok := actual.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want an object, got %s", path, show(actual))
		}
		keys := make([]string, 0, len(e))
		for k := range e {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			av, present := a[k]
			if !present {
				return fmt.Errorf("%s.%s: missing (want %s)", path, k, show(e[k]))
			}
			if err := subsetMatch(path+"."+k, e[k], av); err != nil {
				return err
			}
		}
		return nil
	case []any:
		a, ok := actual.([]any)
		if !ok {
			return fmt.Errorf("%s: want an array, got %s", path, show(actual))
		}
		if len(a) != len(e) {
			return fmt.Errorf("%s: want %d elements, got %d: %s", path, len(e), len(a), show(actual))
		}
		for i := range e {
			if err := subsetMatch(fmt.Sprintf("%s[%d]", path, i), e[i], a[i]); err != nil {
				return err
			}
		}
		return nil
	default:
		if !Equal(expect, actual) {
			return fmt.Errorf("%s: want %s, got %s", path, show(expect), show(actual))
		}
		return nil
	}
}

func show(v any) string {
	b, err := Canonical(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}
