//go:build pengoracle

package oracle

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"

	msqlite "modernc.org/sqlite"

	"github.com/2kims/peng/internal/order"
	"github.com/2kims/peng/sqlite"
)

// Error categories (docs/rust-compat-contract.md section 4).
const (
	CatUsage            = "usage"
	CatDSNInvalid       = "dsn_invalid"
	CatDatabaseNotFound = "database_not_found"
	CatMigrationsDir    = "migrations_dir"
	CatMigrationPair    = "migration_pair"
	CatOutOfOrder       = "out_of_order"
	CatEmptyMigration   = "empty_migration"
	CatValidation       = "validation"
	CatDirective        = "directive"
	CatLock             = "lock"
	CatSQL              = "sql"
	CatFKViolation      = "fk_violation"
	CatFKToggle         = "fk_toggle"
	CatBookkeeping      = "bookkeeping"
	CatMissingFiles     = "missing_files"
	CatCancelled        = "cancelled"
	CatNewerDatabase    = "newer_database"
	CatDrift            = "drift"
	CatAtomic           = "atomic_unsupported"
	CatOrder            = "migration_order"
	CatInternal         = "internal"
)

// Categories lists every category in contract order.
var Categories = []string{
	CatUsage, CatDSNInvalid, CatDatabaseNotFound, CatMigrationsDir, CatMigrationPair,
	CatOutOfOrder, CatEmptyMigration, CatValidation, CatDirective, CatLock, CatSQL,
	CatFKViolation, CatFKToggle, CatBookkeeping, CatMissingFiles, CatCancelled,
	CatNewerDatabase, CatDrift, CatAtomic, CatOrder, CatInternal,
}

// Error is a classified engine error: the contract's error object
// (section 4). Message is the Go error's full text; the other fields
// are set only when the category defines them and they are known, and
// marshal to the contract's JSON keys.
type Error struct {
	Category      string       `json:"category"`
	Message       string       `json:"message"`
	Path          string       `json:"path,omitempty"`
	File          string       `json:"file,omitempty"`
	Line          int          `json:"line,omitempty"`
	What          string       `json:"what,omitempty"`
	Version       string       `json:"version,omitempty"`
	Name          string       `json:"name,omitempty"`
	OtherName     string       `json:"other_name,omitempty"`
	Missing       string       `json:"missing,omitempty"`
	Direction     string       `json:"direction,omitempty"`
	Head          string       `json:"head,omitempty"`
	Migrations    []string     `json:"migrations,omitempty"`
	SQLiteCode    string       `json:"sqlite_code,omitempty"`
	SQLiteMessage string       `json:"sqlite_message,omitempty"`
	Violations    []Violation  `json:"violations,omitempty"`
	More          *int         `json:"more,omitempty"`
	Cancelled     *bool        `json:"cancelled,omitempty"`
	Issues        []driftIssue `json:"issues,omitempty"`
}

// Violation is one entry of an fk_violation error's violations.
type Violation struct {
	Table   string `json:"table"`
	Columns string `json:"columns"`
	Values  string `json:"values"`
	Parent  string `json:"parent"`
	NewRows int    `json:"new_rows"`
	// ExistingRows is set only for an off-strict failure (contract 5.7).
	ExistingRows *int `json:"existing_rows,omitempty"`
}

func (e Error) Error() string { return e.Message }

// Classify turns an error of the Go engine (sqlite.Provider's Up, Down,
// Status and Drift, sqlite.NormalizeDSN, sqlite.Open,
// sqlite.ValidateMigrationSQL, the foreign-key directive,
// peng.CollectMigrations, ParseAppliedAt) into the contract's error
// object. Go errors are wrapped strings: each error site is recognized
// by unwrapping (context errors, sqlite.ErrDatabaseNotFound,
// *fs.PathError, the driver's *sqlite.Error) and by anchored patterns of
// the engine's fmt.Errorf formats. An error matching no known site is
// category "internal", which a conforming run never produces.
func Classify(err error) Error { return classify(err, "") }

// classifyLabeled classifies a validator or directive error whose file
// label is known (vectors, validate --label): the label, which may be
// empty or look like an engine wrapper ("acquire lock: ..."), is matched
// first, before any other error site.
func classifyLabeled(err error, label string) Error {
	e := Error{Category: CatInternal, Message: err.Error()}
	if classifyFileLine(&e, e.Message, label, true) {
		return e
	}
	return classify(err, label)
}

// classify is Classify with the file label of a validator or directive
// error known in advance (vectors pass their label), so a label that
// itself looks like "x:1: " cannot confuse the parse.
func classify(err error, file string) Error {
	e := Error{Category: CatInternal, Message: err.Error()}
	msg := e.Message

	// Lock: provider.go:212 wraps AcquireLock's errors (lock.go:48-61).
	if rest, ok := strings.CutPrefix(msg, "acquire lock: "); ok {
		classifyLock(&e, errors.Unwrap(err), rest)
		return e
	}
	// Cancellation anywhere else is its own category.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		e.Category = CatCancelled
		return e
	}
	// A migration body: migrate.go:70 (apply) and migrate.go:111 (revert).
	if m := reBodyWrap.FindStringSubmatch(msg); m != nil {
		dir := "up"
		if m[1] == "revert" {
			dir = "down"
		}
		classifyBody(&e, errors.Unwrap(err), msg[len(m[0]):], m[2], m[3], dir, file)
		return e
	}
	classifyTop(&e, err, msg, file)
	return e
}

var (
	// migrate.go:70 "apply %s_%s: %w", migrate.go:111 "revert %s_%s: %w".
	reBodyWrap = regexp.MustCompile(`^(apply|revert) (\d+)_([a-zA-Z0-9_]+): `)
	// migrate.go:265 "%s is empty — add SQL or `SELECT 1;` for a deliberate no-op".
	reEmpty = regexp.MustCompile("^(?s)(.*) is empty — add SQL or `SELECT 1;` for a deliberate no-op$")
	// foreign_keys.go:106 "%s ran with foreign keys off and left %s; the migration was rolled back",
	// where the middle is describeViolations (foreign_keys_check.go, "new foreign key violation(s): ...").
	reFKViolation = regexp.MustCompile(`^(?s)(.*?) ran with foreign keys off and left new foreign key violation\(s\): (.*); the migration was rolled back$`)
	// foreign_keys.go (off-strict).
	reFKStrictViolation = regexp.MustCompile(`^(?s)(.*?) ran with foreign keys off-strict and left foreign key violation\(s\): (.*); the migration was rolled back$`)
	// migrate.go:56.
	reOutOfOrder = regexp.MustCompile(`^peng/sqlite: out-of-order migration\(s\) rejected \(current head: (\d+)\): (.+) — rebase them to a version > (\d+), or construct the Provider with sqlite\.WithOutOfOrder\(peng\.OutOfOrderWarn\) to apply anyway$`)
	// collect.go:80.
	reShareVersion = regexp.MustCompile(`^migrations (\d+)_([a-zA-Z0-9_]+) and (\d+)_([a-zA-Z0-9_]+) share version (\d+) \(every migration needs its own version\)$`)
	// collect.go:84.
	reMissingUp = regexp.MustCompile(`^migration (\d+)_([a-zA-Z0-9_]+) is missing its \.up\.sql file$`)
	// collect.go:87.
	reMissingDown = regexp.MustCompile(`^migration (\d+)_([a-zA-Z0-9_]+) is missing its \.down\.sql file \(every migration must have both files\)$`)
	// migrate.go:108 "migration %s (%s) is recorded as applied but its files are missing from %s".
	reMissingFiles = regexp.MustCompile(`^(?s)migration (\d+) \((.*?)\) is recorded as applied but its files are missing from (.*)$`)
	// dsn.go:182 "%w: %s (run `peng up` to create it, or check database_url)".
	reNotFound = regexp.MustCompile("^(?s)peng/sqlite: database file does not exist: (.*) \\(run `peng up` to create it, or check database_url\\)$")
	// store.go:181 (internal/queries/sqlite) "unrecognized applied_at timestamp %q".
	reAppliedAt = regexp.MustCompile(`^unrecognized applied_at timestamp ".*"$`)
	// dsn.go: NormalizeDSN (56, 72, 80, 83, 87, 90) and Path (142, 150).
	reDSN = regexp.MustCompile(`^(?s)peng/sqlite: (?:empty DSN|decode file: URI path ".*": .*|DSN ".*" has no database path|in-memory databases are not supported \(each connection would get its own empty database\); use a file path|parse DSN parameters: .*|in-memory databases are not supported; use a file path|DSN is not normalized \(want file:\.\.\.\): ".*"|decode path: .*)$`)
	// dsn.go:179 and dsn.go:186/192 (sqlite.Open).
	reOpen = regexp.MustCompile(`^(?s)peng/sqlite: (?:create database directory: .*|open .*)$`)

	// Tails after "<file>:<line>: ": validate.go:66, validate.go:349,
	// validate.go:365, foreign_keys.go:40, foreign_keys.go:49.
	// Greedy: WHAT may itself contain the delimiter (a quoted PRAGMA value);
	// the fixed reasons never do, so the last occurrence is the real one.
	reNotAllowed   = regexp.MustCompile(`^(?s)(.+) is not allowed in a migration: (.+)$`)
	reUnterminated = regexp.MustCompile(`^unterminated (?:string literal|quoted identifier|blob literal)$`)
	reDirFirst     = regexp.MustCompile(`^the "-- peng:foreign_keys off" directive must be the first line of the file$`)
	reDirValue     = regexp.MustCompile(`^(?s)unknown value ".*" in peng:foreign_keys directive \(want off or off-strict\)$`)
	reLineHead     = regexp.MustCompile(`^:(\d+): `)
	// adopt_counter.go "record %s_%s as applied: %w".
	reAdoptRecord = regexp.MustCompile(`^record \d+_[a-zA-Z0-9_]+ as applied: `)
)

// classifyLock handles "acquire lock: <rest>" (provider.go:212).
func classifyLock(e *Error, inner error, rest string) {
	e.Category = CatLock
	cancelled := inner != nil && errors.Is(inner, context.Canceled)
	e.Cancelled = &cancelled
	switch {
	case strings.HasPrefix(rest, "peng/sqlite: waiting for lock "): // lock.go:55
		e.Path, _ = wrappedArg(inner, "peng/sqlite: waiting for lock ")
	case strings.HasPrefix(rest, "peng/sqlite: lock "): // lock.go:57
		e.Path, _ = wrappedArg(inner, "peng/sqlite: lock ")
	case strings.HasPrefix(rest, "peng/sqlite: could not lock "): // lock.go:61
		e.Path = strings.TrimPrefix(rest, "peng/sqlite: could not lock ")
	case strings.HasPrefix(rest, "peng/sqlite: create lock directory: "): // lock.go:48
		var pe *fs.PathError
		if errors.As(inner, &pe) {
			e.Path = pe.Path
		}
	default:
		e.Category = CatInternal
		e.Cancelled = nil
	}
}

// classifyBody handles the cause of "apply <v>_<n>: " / "revert <v>_<n>: "
// (contract section 6).
func classifyBody(e *Error, cause error, msg, version, name, direction, file string) {
	sqlFields := func() {
		e.Version, e.Name, e.Direction = version, name, direction
		setSQLite(e, cause, true)
	}
	switch {
	case reEmpty.MatchString(msg): // migrate.go:265
		e.Category = CatEmptyMigration
		e.File = reEmpty.FindStringSubmatch(msg)[1]
	case strings.HasPrefix(msg, "exec up: ") || strings.HasPrefix(msg, "exec down: "): // migrate.go:284
		e.Category = CatSQL
		sqlFields()
	case strings.HasPrefix(msg, "record applied: ") || strings.HasPrefix(msg, "remove applied row: "): // migrate.go:289, 294
		e.Category = CatBookkeeping
		setSQLite(e, cause, false)
	case strings.HasPrefix(msg, "begin tx: ") || strings.HasPrefix(msg, "commit: "): // migrate.go:309, 316
		// A failed BEGIN IMMEDIATE or COMMIT (a deferred foreign key):
		// sql (contract 5.5).
		e.Category = CatSQL
		sqlFields()
	case strings.HasPrefix(msg, "foreign key check before migration: ") || strings.HasPrefix(msg, "foreign key check: "): // foreign_keys.go:96, 103
		// The FK-off snapshots failed: sql (contract 5.5).
		e.Category = CatSQL
		sqlFields()
	case strings.HasPrefix(msg, "disable foreign keys: ") || strings.HasPrefix(msg, "restore foreign keys: "): // foreign_keys.go:80, 85, 88, 90
		e.Category = CatFKToggle
	case reFKViolation.MatchString(msg):
		classifyFKViolation(e, msg, file)
	case reFKStrictViolation.MatchString(msg):
		classifyFKStrictViolation(e, msg, file)
	default:
		classifyFileLine(e, msg, file, false)
	}
}

// classifyFileLine handles "<file>:<line>: <tail>" (validator and
// directive errors). With file known, only that prefix is accepted;
// otherwise the shortest prefix whose tail is a known message wins.
func classifyFileLine(e *Error, msg, file string, known bool) bool {
	try := func(i int) bool {
		m := reLineHead.FindStringSubmatch(msg[i:])
		if m == nil {
			return false
		}
		line, err := strconv.Atoi(m[1])
		if err != nil || line < 1 {
			return false
		}
		tail := msg[i+len(m[0]):]
		switch {
		case reNotAllowed.MatchString(tail): // validate.go:66
			e.Category = CatValidation
			e.What = reNotAllowed.FindStringSubmatch(tail)[1]
		case reUnterminated.MatchString(tail): // validate.go:349, 365
			e.Category = CatValidation
		case reDirFirst.MatchString(tail), reDirValue.MatchString(tail): // foreign_keys.go:40, 49
			e.Category = CatDirective
		default:
			return false
		}
		e.File, e.Line = msg[:i], line
		return true
	}
	if known || file != "" {
		return strings.HasPrefix(msg, file) && try(len(file))
	}
	for i := 1; i < len(msg); i++ {
		if msg[i] == ':' && try(i) {
			return true
		}
	}
	return false
}

// classifyFKViolation parses the FK-off failure (foreign_keys.go:106)
// and its describeViolations list (foreign_keys_check.go): items
// "table(cols) = (values) → parent[ (N new rows)]" joined by "; ", at
// most five, then "and N more".
func classifyFKViolation(e *Error, msg, file string) {
	m := reFKViolation.FindStringSubmatch(msg)
	f, list := m[1], m[2]
	if file != "" {
		pre := file + " ran with foreign keys off and left new foreign key violation(s): "
		suf := "; the migration was rolled back"
		if !strings.HasPrefix(msg, pre) || !strings.HasSuffix(msg, suf) {
			return
		}
		f, list = file, msg[len(pre):len(msg)-len(suf)]
	}
	vs, more, ok := parseViolations(list)
	if !ok {
		return
	}
	e.Category = CatFKViolation
	e.File = f
	e.Violations = vs
	e.More = &more
}

// classifyFKStrictViolation parses the off-strict failure: items
// "table(cols) = (values) → parent (existing rows: E, new rows: N)"
// joined by "; ", at most five, then "and N more".
func classifyFKStrictViolation(e *Error, msg, file string) {
	m := reFKStrictViolation.FindStringSubmatch(msg)
	f, list := m[1], m[2]
	if file != "" {
		pre := file + " ran with foreign keys off-strict and left foreign key violation(s): "
		suf := "; the migration was rolled back"
		if !strings.HasPrefix(msg, pre) || !strings.HasSuffix(msg, suf) {
			return
		}
		f, list = file, msg[len(pre):len(msg)-len(suf)]
	}
	vs, more, ok := parseStrictViolations(list)
	if !ok {
		return
	}
	e.Category = CatFKViolation
	e.File = f
	e.Violations = vs
	e.More = &more
}

var reStrictRows = regexp.MustCompile(`^ \(existing rows: (\d+), new rows: (\d+)\)(?:; |$)`)

func parseStrictViolations(s string) ([]Violation, int, bool) {
	var out []Violation
	for s != "" {
		if m := reMore.FindStringSubmatch(s); m != nil {
			n, err := strconv.Atoi(m[1])
			return out, n, err == nil
		}
		v, rest, ok := parseViolationHead(s)
		if !ok {
			return nil, 0, false
		}
		// The parent runs to the first " (existing rows: E, new rows: N)"
		// that ends the item.
		k := 0
		for ; k < len(rest) && (rest[k] != ' ' || !reStrictRows.MatchString(rest[k:])); k++ {
		}
		m := reStrictRows.FindStringSubmatch(rest[k:])
		if m == nil {
			return nil, 0, false
		}
		existing, err1 := strconv.Atoi(m[1])
		added, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil {
			return nil, 0, false
		}
		v.Parent, v.NewRows, v.ExistingRows = rest[:k], added, &existing
		s = rest[k+len(m[0]):]
		out = append(out, v)
	}
	return out, 0, len(out) > 0
}

var (
	reMore     = regexp.MustCompile(`^and (\d+) more$`)
	reNewRows  = regexp.MustCompile(`^ \((\d+) new rows\)(?:; |$)`)
	reNumToken = regexp.MustCompile(`^(?:NULL|x'[0-9a-f]*'|[-+0-9.eE]+|[-+]?Inf|NaN)`)
)

func parseViolations(s string) ([]Violation, int, bool) {
	var out []Violation
	for s != "" {
		if m := reMore.FindStringSubmatch(s); m != nil {
			n, err := strconv.Atoi(m[1])
			return out, n, err == nil
		}
		v, rest, ok := parseViolationHead(s)
		if !ok {
			return nil, 0, false
		}
		s = rest
		// The parent runs to " (N new rows)", "; " or the end.
		k := 0
		for ; k < len(s); k++ {
			if s[k] == ';' && strings.HasPrefix(s[k:], "; ") {
				break
			}
			if s[k] == ' ' && reNewRows.MatchString(s[k:]) {
				break
			}
		}
		v.Parent, s = s[:k], s[k:]
		v.NewRows = 1
		if m := reNewRows.FindStringSubmatch(s); m != nil {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				return nil, 0, false
			}
			v.NewRows = n
			s = s[len(m[0]):]
		} else {
			s = strings.TrimPrefix(s, "; ")
		}
		out = append(out, v)
	}
	return out, 0, len(out) > 0
}

// parseViolationHead reads "table(cols) = (values) → " from the start of
// s and returns the rest (the parent onwards).
func parseViolationHead(s string) (Violation, string, bool) {
	var v Violation
	// "table(cols)" ends at the first ") = " followed by an encoded
	// key and " → ".
	j, vals, rest := -1, "", ""
	for k := 0; k < len(s); k++ {
		if !strings.HasPrefix(s[k:], ") = (") {
			continue
		}
		if vv, r, ok := scanValues(s[k+len(") = "):]); ok && strings.HasPrefix(r, " → ") {
			j, vals, rest = k, vv, r
			break
		}
	}
	if j < 0 {
		return Violation{}, "", false
	}
	// The columns start at the last "(" with balanced parentheses
	// before it, so a table named "c (x)" keeps its parentheses.
	i := -1
	depth := 0
	for k := 0; k < j; k++ {
		switch s[k] {
		case '(':
			if depth == 0 {
				i = k
			}
			depth++
		case ')':
			depth--
		}
	}
	if i < 0 {
		return Violation{}, "", false
	}
	v.Table, v.Columns = s[:i], s[i+1:j]
	v.Values = vals
	return v, rest[len(" → "):], true
}

// scanValues reads an encoded key "(v1, v2)" (encodeFKValues: NULL,
// numbers, x'..' blobs and Go-quoted text) from the start of s.
func scanValues(s string) (vals, rest string, ok bool) {
	if !strings.HasPrefix(s, "(") {
		return "", "", false
	}
	i := 1
	for {
		if i < len(s) && s[i] == '"' {
			q, err := strconv.QuotedPrefix(s[i:])
			if err != nil {
				return "", "", false
			}
			i += len(q)
		} else if t := reNumToken.FindString(s[i:]); t != "" {
			i += len(t)
		} else {
			return "", "", false
		}
		switch {
		case strings.HasPrefix(s[i:], ")"):
			return s[:i+1], s[i+1:], true
		case strings.HasPrefix(s[i:], ", "):
			i += 2
		default:
			return "", "", false
		}
	}
}

// classifyTop handles errors not wrapped by apply/revert/acquire lock.
func classifyTop(e *Error, err error, msg, file string) {
	var m []string
	match := func(re *regexp.Regexp) bool {
		m = re.FindStringSubmatch(msg)
		return m != nil
	}
	var (
		adoptErr  *sqlite.AdoptError
		reqErr    *sqlite.MigrationsRequiredError
		newerErr  *sqlite.NewerDatabaseError
		driftErr  *sqlite.DriftError
		atomicErr *sqlite.AtomicUnsupportedError
		orderErr  *order.Error
		pathErr   *fs.PathError
	)
	switch {
	case errors.As(err, &adoptErr): // adopt_counter.go: refused options or versions
		e.Category = CatUsage
	case errors.As(err, &reqErr): // up_guards.go: WithRequireMigrations
		e.Category = CatMigrationsDir
		e.Path = reqErr.Dir
	case errors.As(err, &newerErr): // up_guards.go: WithNewer
		e.Category = CatNewerDatabase
		e.Head = newerErr.Head
		if newerErr.Latest != "" {
			e.Migrations = []string{newerErr.Latest}
		}
	case errors.As(err, &driftErr): // up_guards.go: WithChecksumChanged, DriftReportError
		e.Category = CatDrift
		e.Issues = driftIssues(driftErr.Issues)
	case errors.As(err, &atomicErr): // up_guards.go: WithAtomic
		e.Category = CatAtomic
		e.Version, e.Name = atomicErr.Version, atomicErr.Name
	case errors.As(err, &orderErr) && orderErr.Missing != nil: // internal/order: DownTarget
		e.Category = CatMissingFiles
		e.Version, e.Name = orderErr.Missing.Version, orderErr.Missing.Name
	case errors.As(err, &orderErr): // internal/order: the order file and what must match it
		e.Category = CatOrder
		e.Migrations = orderErr.Migrations
	case strings.HasPrefix(msg, "read migration order file: "): // internal/order: LoadEntries
		e.Category = CatMigrationsDir
		if errors.As(err, &pathErr) {
			e.Path = pathErr.Path
		}
	case errors.Is(err, sqlite.ErrDatabaseNotFound): // dsn.go:182
		e.Category = CatDatabaseNotFound
		if match(reNotFound) {
			e.Path = m[1]
		}
	case strings.HasPrefix(msg, "read migrations dir "): // collect.go:34
		e.Category = CatMigrationsDir
		e.Path, _ = wrappedArg(err, "read migrations dir ")
	case strings.HasPrefix(msg, "read "): // collect.go:91, 95
		e.Category = CatMigrationsDir
		e.Path, _ = wrappedArg(err, "read ")
	case match(reShareVersion): // collect.go:80
		e.Category = CatMigrationPair
		e.Version, e.Name, e.OtherName = m[1], m[2], m[4]
	case match(reMissingUp): // collect.go:84
		e.Category = CatMigrationPair
		e.Version, e.Name, e.Missing = m[1], m[2], "up"
	case match(reMissingDown): // collect.go:87
		e.Category = CatMigrationPair
		e.Version, e.Name, e.Missing = m[1], m[2], "down"
	case match(reOutOfOrder): // migrate.go:56
		e.Category = CatOutOfOrder
		e.Head = m[1]
		e.Migrations = strings.Split(m[2], ", ")
	case match(reMissingFiles): // migrate.go:108
		e.Category = CatMissingFiles
		e.Version, e.Name = m[1], m[2]
	case strings.HasPrefix(msg, "ensure tables: "), // provider.go:224
		strings.HasPrefix(msg, "list applied: "),      // migrate.go:33, 89, 154, 161
		strings.HasPrefix(msg, "begin read tx: "),     // provider.go:278
		reAppliedAt.MatchString(msg),                  // store.go:181
		strings.HasPrefix(msg, "read user_version: "), // adopt_counter.go
		reAdoptRecord.MatchString(msg),                // adopt_counter.go
		strings.HasPrefix(msg, "begin tx: "),          // adopt_counter.go (inTx outside apply/revert)
		strings.HasPrefix(msg, "commit: "):
		e.Category = CatBookkeeping
		setSQLite(e, err, false)
	case match(reDSN): // dsn.go:56-150
		e.Category = CatDSNInvalid
	case match(reOpen): // dsn.go:179, 186, 192
		// Opening or setting up the connection failed (contract 5.9).
		e.Category = CatBookkeeping
		setSQLite(e, err, false)
	default:
		classifyFileLine(e, msg, file, false)
	}
}

// setSQLite fills sqlite_code (and sqlite_message) from the driver's
// structured error, when err wraps one.
func setSQLite(e *Error, err error, withMessage bool) {
	var se *msqlite.Error
	if err == nil || !errors.As(err, &se) {
		return
	}
	e.SQLiteCode = resultCodeName(se.Code())
	if withMessage {
		e.SQLiteMessage = sqliteMessage(se)
	}
}

// sqliteMessage is SQLite's own message text from a driver error.
// modernc formats it as "<errstr(rc)>: <errmsg> (<rc>)", or
// "<errstr(rc)> (<rc>)" when errmsg equals errstr, with " (SQLITE_BUSY)"
// appended for SQLITE_BUSY (modernc.org/sqlite conn.go errstrForDB).
// SQLite's errstr texts contain no ": ", so the first ": " ends it. The
// suffix is the one sqlite/errors.go (trailingCode) strips.
func sqliteMessage(se *msqlite.Error) string {
	s := se.Error()
	s = strings.TrimSuffix(s, " (SQLITE_BUSY)")
	s = strings.TrimSuffix(s, fmt.Sprintf(" (%d)", se.Code()))
	if _, after, ok := strings.Cut(s, ": "); ok {
		return after
	}
	return s
}

// wrappedArg returns the %s of an error made by
// fmt.Errorf(prefix+"%s: %w", arg, inner): the text between prefix and
// ": "+inner's message.
func wrappedArg(err error, prefix string) (string, bool) {
	if err == nil {
		return "", false
	}
	msg := err.Error()
	rest, ok := strings.CutPrefix(msg, prefix)
	if !ok {
		return "", false
	}
	inner := errors.Unwrap(err)
	if inner == nil {
		return "", false
	}
	arg, ok := strings.CutSuffix(rest, ": "+inner.Error())
	if !ok {
		return "", false
	}
	return arg, true
}

// usageError is a usage-category error.
func usageError(format string, args ...any) Error {
	return Error{Category: CatUsage, Message: fmt.Sprintf(format, args...)}
}

// ptr returns a pointer to v.
func ptr[T any](v T) *T { return &v }
