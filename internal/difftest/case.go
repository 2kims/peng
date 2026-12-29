//go:build pengoracle

package difftest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Case is one input the harness runs on both sides: a corpus scenario,
// a generated sequence or an interop sequence.
type Case struct {
	ID          string `json:"id"`
	Description string `json:"description,omitempty"`
	Platform    string `json:"platform,omitempty"`
	DSN         string `json:"dsn,omitempty"`
	Dir         string `json:"dir,omitempty"`
	Steps       []Step `json:"steps"`
	// Probe runs the connection-state probes after the last step (on by
	// default for every case; see probe.go).
	NoProbe bool `json:"-"`
}

// EffectiveDSN is the case's DSN with the corpus default applied.
func (c *Case) EffectiveDSN() string {
	if c.DSN == "" {
		return "sqlite:db/app.db"
	}
	return c.DSN
}

// EffectiveDir is the case's migrations directory with the corpus
// default applied.
func (c *Case) EffectiveDir() string {
	if c.Dir == "" {
		return "m"
	}
	return c.Dir
}

// Step is one step of a case. The JSON fields are exactly the corpus
// scenario format (corpus/README.md); the fields without JSON names are
// harness extensions used by generated and interop sequences.
type Step struct {
	Op         string `json:"op"`
	Path       string `json:"path,omitempty"`
	BodyB64    string `json:"body_b64,omitempty"`
	Target     string `json:"target,omitempty"`
	Mode       string `json:"mode,omitempty"`
	SQLB64     string `json:"sql_b64,omitempty"`
	OutOfOrder string `json:"out_of_order,omitempty"`
	// Opt-in guards (corpus/README.md): switches, then policies.
	RequireDir      *bool           `json:"require_dir,omitempty"`
	Atomic          *bool           `json:"atomic,omitempty"`
	ExitCode        *bool           `json:"exit_code,omitempty"`
	Dev             *bool           `json:"dev,omitempty"`
	RequireOrder    *bool           `json:"require_order,omitempty"`
	Newer           string          `json:"newer,omitempty"`
	ChecksumChanged string          `json:"checksum_changed,omitempty"`
	Expect          json.RawMessage `json:"expect,omitempty"`
	N               int             `json:"n,omitempty"`
	ExpectSum       *int            `json:"expect_total_applied,omitempty"`
	MS              int             `json:"ms,omitempty"`
	// FromUserVersion and Through are the adopt op's fields.
	FromUserVersion *bool   `json:"from_user_version,omitempty"`
	Through         *string `json:"through,omitempty"`

	TableExists     *string        `json:"table_exists,omitempty"`
	TableAbsent     *string        `json:"table_absent,omitempty"`
	QueryInt        *QueryIntCheck `json:"query_int,omitempty"`
	BookkeepingRows *[][]string    `json:"bookkeeping_rows,omitempty"`
	DatabaseAbsent  *bool          `json:"database_absent,omitempty"`
	FileExists      *string        `json:"file_exists,omitempty"`
	FKOnNext        *bool          `json:"foreign_keys_on_next_connection,omitempty"`

	// Engine selects the engine of an engine step on the mixed side of
	// an interop case: "a", "b", or for concurrent_up "ab" (processes
	// alternate). Empty means the side's default engine.
	Engine string `json:"-"`
	// LockTimeoutMS adds --lock-timeout-ms to up/down.
	LockTimeoutMS int `json:"-"`
	// ReleaseAfterNext (hold_lock) kills the lock holder as soon as the
	// next engine step ends, so a long hold covers that step however
	// slowly the machine starts it, and costs no time afterwards.
	ReleaseAfterNext bool `json:"-"`
	// Kill turns an up into a run that is SIGKILLed mid-migration (op
	// "up_kill"); While runs on the side while that up is in flight.
	While []Step `json:"-"`
}

// QueryIntCheck is the corpus query_int assertion.
type QueryIntCheck struct {
	SQLB64 string `json:"sql_b64"`
	Equals int64  `json:"equals"`
}

// Body decodes BodyB64.
func (s *Step) Body() ([]byte, error) { return base64.StdEncoding.DecodeString(s.BodyB64) }

// SQL decodes SQLB64.
func (s *Step) SQL() (string, error) {
	b, err := base64.StdEncoding.DecodeString(s.SQLB64)
	return string(b), err
}

// IsEngineStep reports whether the step runs an engine.
func (s *Step) IsEngineStep() bool {
	switch s.Op {
	case "up", "down", "status", "drift", "concurrent_up", "up_kill", "adopt":
		return true
	}
	return false
}

// Writes reports whether the step can change the database.
func (s *Step) Writes() bool {
	switch s.Op {
	case "up", "down", "concurrent_up", "up_kill", "exec_sql", "adopt":
		return true
	}
	return false
}

// AssertField names a corpus assertion step's assertion.
func (s *Step) AssertField() string {
	switch {
	case s.TableExists != nil:
		return "table_exists"
	case s.TableAbsent != nil:
		return "table_absent"
	case s.QueryInt != nil:
		return "query_int"
	case s.BookkeepingRows != nil:
		return "bookkeeping_rows"
	case s.DatabaseAbsent != nil:
		return "database_absent"
	case s.FileExists != nil:
		return "file_exists"
	case s.FKOnNext != nil:
		return "foreign_keys_on_next_connection"
	}
	return ""
}

// Applies reports whether the case runs on this platform.
func (c *Case) Applies() bool {
	switch c.Platform {
	case "", "any":
		return true
	case "unix":
		return runtime.GOOS != "windows"
	case "windows":
		return runtime.GOOS == "windows"
	}
	return false
}

// LoadScenarios reads corpus/scenarios/*.json under the repository root
// (sorted by file name). A missing directory is no scenarios: the
// corpus (task R-c) may not have landed yet.
func LoadScenarios(corpusDir string) ([]*Case, error) {
	files, err := filepath.Glob(filepath.Join(corpusDir, "scenarios", "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Case
	seen := map[string]string{}
	for _, f := range files {
		c, err := LoadScenario(f)
		if err != nil {
			return nil, err
		}
		if prev, ok := seen[c.ID]; ok {
			return nil, fmt.Errorf("difftest: scenario id %q in both %s and %s", c.ID, prev, f)
		}
		seen[c.ID] = f
		out = append(out, c)
	}
	return out, nil
}

// LoadScenario reads one scenario file, rejecting unknown fields.
func LoadScenario(path string) (*Case, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	var c Case
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("difftest: %s: %w", path, err)
	}
	if c.ID == "" || len(c.Steps) == 0 {
		return nil, fmt.Errorf("difftest: %s: a scenario needs an id and steps", path)
	}
	for i, s := range c.Steps {
		if err := validateStep(&s); err != nil {
			return nil, fmt.Errorf("difftest: %s: step %d: %w", path, i, err)
		}
	}
	c.ID = "scenario/" + c.ID
	return &c, nil
}

func validateStep(s *Step) error {
	switch s.Op {
	case "write":
		if _, err := s.Body(); err != nil {
			return fmt.Errorf("body_b64: %w", err)
		}
	case "exec_sql":
		if _, err := s.SQL(); err != nil {
			return fmt.Errorf("sql_b64: %w", err)
		}
	case "delete", "mkdir", "symlink", "chmod", "up", "down", "status", "drift", "hold_lock", "adopt":
	case "concurrent_up":
		if s.N < 2 {
			return fmt.Errorf("concurrent_up needs n >= 2")
		}
	case "assert":
		if s.AssertField() == "" {
			return fmt.Errorf("assert step without an assertion")
		}
	default:
		return fmt.Errorf("unknown op %q", s.Op)
	}
	return nil
}

// b64 encodes a body for a Step.
func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
