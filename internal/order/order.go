// Package order implements the migration order file: the committed list
// that fixes the order every shared database applies migrations in. See
// docs/migration-order-design-WIP.md. The pg and sqlite engines and the
// CLI share these rules.
package order

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/2kims/peng"
)

// FileName is the order file's name in the migrations directory.
const FileName = "order"

const header = "# The order every shared database applies migrations in.\n" +
	"# Written by peng in CI. Do not edit.\n"

var linePattern = regexp.MustCompile(`^(\d+)_([a-zA-Z0-9_]+) sha256:([0-9a-f]{64})$`)

// Entry is one line of the order file.
type Entry struct {
	Version  string
	Name     string
	Checksum string // SHA-256 (hex) of the .up.sql bytes
}

// ID returns <version>_<name>.
func (e Entry) ID() string { return e.Version + "_" + e.Name }

// EntryFor returns the line for m.
func EntryFor(m peng.Migration) Entry {
	return Entry{Version: m.Version, Name: m.Name, Checksum: checksum(m.UpSQL)}
}

func checksum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func id(m peng.Migration) string { return m.Version + "_" + m.Name }

// Path returns the order file's path for a migrations directory.
func Path(dir string) string { return filepath.Join(dir, FileName) }

// Exists reports whether dir has an order file. Something else with that
// name, such as a directory, is not one.
func Exists(dir string) (bool, error) {
	info, err := os.Stat(Path(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// Format returns the content of an order file holding entries.
func Format(entries []Entry) string {
	return header + formatLines(entries)
}

func formatLines(entries []Entry) string {
	var sb strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&sb, "%s sha256:%s\n", e.ID(), e.Checksum)
	}
	return sb.String()
}

// Parse reads an order file's content; path is used in errors. Blank
// lines and lines starting with # are ignored. Anything else that is not
// a migration line, merge conflict markers included, is an error.
func Parse(path, content string) ([]Entry, error) {
	var entries []Entry
	seen := map[string]int{}
	n := 0
	content = strings.TrimPrefix(content, "\uFEFF")
	for line := range strings.SplitSeq(content, "\n") {
		n++
		line = strings.TrimSpace(line)
		if strings.Contains(line, "\r") {
			return nil, errorf(nil, "%s:%d: carriage return inside a line; lines must end with a newline", path, n)
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := linePattern.FindStringSubmatch(line)
		if m == nil {
			return nil, errorf(nil, "%s:%d: expected `<version>_<name> sha256:<64 hex digits>`, got %q", path, n, line)
		}
		if first, ok := seen[m[1]]; ok {
			return nil, errorf(nil, "%s:%d: version %s is already on line %d", path, n, m[1], first)
		}
		seen[m[1]] = n
		entries = append(entries, Entry{Version: m[1], Name: m[2], Checksum: m[3]})
	}
	return entries, nil
}

// Error is a problem with the order file, or with a database or directory
// that does not match it.
type Error struct {
	// Migrations are the migrations concerned, as <version>_<name>.
	Migrations []string
	// Missing is set when an applied migration's files are gone.
	Missing *Entry

	msg string
}

func (e *Error) Error() string { return e.msg }

func errorf(migrations []string, format string, args ...any) error {
	return &Error{Migrations: migrations, msg: fmt.Sprintf(format, args...)}
}

// Set is a migrations directory together with its order file.
type Set struct {
	// HasFile is false when there is no order file; Migrations is then in
	// version order and the methods below must not be used.
	HasFile bool
	// Entries are the lines of the order file.
	Entries []Entry
	// Migrations are the migrations on disk: those with a line, in file
	// order, then the unordered ones by version.
	Migrations []peng.Migration

	path    string
	ordered map[string]bool // versions on disk that have a line
}

// Load reads cfg's migrations directory and order file. A missing order
// file is an error when cfg.RequireOrder is set.
func Load(cfg peng.Config) (*Set, error) {
	all, err := peng.CollectMigrations(cfg.MigrationsDir)
	if err != nil {
		return nil, err
	}
	s, err := LoadEntries(cfg)
	if err != nil {
		return nil, err
	}
	if !s.HasFile {
		s.Migrations = all
		return s, nil
	}

	s.ordered = map[string]bool{}
	byID := make(map[string]peng.Migration, len(all))
	for _, m := range all {
		byID[id(m)] = m
	}
	for _, e := range s.Entries {
		if m, ok := byID[e.ID()]; ok {
			s.Migrations = append(s.Migrations, m)
			s.ordered[m.Version] = true
		}
	}
	for _, m := range all {
		if !s.ordered[m.Version] {
			s.Migrations = append(s.Migrations, m)
		}
	}
	return s, nil
}

// LoadEntries reads only the order file, not the migrations: the Set has
// no Migrations, and only HasFile, Entries and SnapshotHead may be used.
func LoadEntries(cfg peng.Config) (*Set, error) {
	path := Path(cfg.MigrationsDir)
	has, err := Exists(cfg.MigrationsDir)
	if err != nil {
		return nil, fmt.Errorf("read migration order file: %w", err)
	}
	if !has {
		if cfg.RequireOrder {
			return nil, errorf(nil, "the migration order file %s is missing, and require_order is set: ship it with the migrations, or run `peng order init` if the project never had one", path)
		}
		return &Set{path: path}, nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read migration order file: %w", err)
	}
	entries, err := Parse(path, string(content))
	if err != nil {
		return nil, err
	}
	return &Set{HasFile: true, Entries: entries, path: path}, nil
}

// Unordered reports whether a migration on disk has no line.
func (s *Set) Unordered(version string) bool { return s.HasFile && !s.ordered[version] }

// Mismatches returns the lines that do not match the files on disk.
func (s *Set) Mismatches() []peng.DriftIssue {
	onDisk := map[string]peng.Migration{}
	for _, m := range s.Migrations {
		onDisk[id(m)] = m
	}
	var issues []peng.DriftIssue
	for _, e := range s.Entries {
		detail := ""
		if m, ok := onDisk[e.ID()]; !ok {
			detail = "in the order file, but its files are missing"
		} else if checksum(m.UpSQL) != e.Checksum {
			detail = "its .up.sql changed after it was added to the order file"
			if checksum(strings.ReplaceAll(m.UpSQL, "\r\n", "\n")) == e.Checksum {
				detail = "its .up.sql has CRLF line endings, but had LF when it was added to the order file; if Git converts line endings at checkout, add `*.sql -text` to .gitattributes and check the files out again"
			}
		}
		if detail != "" {
			issues = append(issues, peng.DriftIssue{Kind: peng.DriftOrderMismatch, Version: e.Version, Name: e.Name, Detail: detail})
		}
	}
	return issues
}

func (s *Set) checkFiles() error {
	issues := s.Mismatches()
	if len(issues) == 0 {
		return nil
	}
	parts := make([]string, len(issues))
	names := make([]string, len(issues))
	for i, x := range issues {
		names[i] = x.Version + "_" + x.Name
		parts[i] = names[i] + ": " + x.Detail
	}
	return errorf(names, "the migrations do not match %s: %s", s.path, strings.Join(parts, "; "))
}

// Late returns the versions of the ordered migrations that are not
// applied although a migration after them is.
func (s *Set) Late(applied []peng.MigrationRecord) map[string]bool {
	isApplied := versions(applied)
	late := map[string]bool{}
	laterApplied := false
	for i := len(s.Migrations) - 1; i >= 0; i-- {
		v := s.Migrations[i].Version
		if isApplied[v] {
			laterApplied = true
		} else if laterApplied && s.ordered[v] {
			late[v] = true
		}
	}
	return late
}

// PlanUp returns the migrations Up applies, in order. It fails when a
// line does not match its files, when a migration has no line (unless
// allowUnordered), and when the applied migrations are not the first
// lines of the file (unless allowUnordered or allowLate). late lists the
// migrations that are applied after ones they should precede.
func (s *Set) PlanUp(applied []peng.MigrationRecord, allowUnordered, allowLate bool) (pending, late []peng.Migration, err error) {
	if err := s.checkFiles(); err != nil {
		return nil, nil, err
	}
	isApplied := versions(applied)
	lateVersions := s.Late(applied)
	var unordered []peng.Migration
	for _, m := range s.Migrations {
		if s.Unordered(m.Version) {
			unordered = append(unordered, m)
		}
		if lateVersions[m.Version] {
			late = append(late, m)
		}
		if !isApplied[m.Version] {
			pending = append(pending, m)
		}
	}
	if len(unordered) > 0 && !allowUnordered {
		return nil, nil, errorf(ids(unordered), "migration(s) not in %s yet: %s — CI adds them when they reach main; on a development database, run `peng up --dev`", s.path, strings.Join(ids(unordered), ", "))
	}
	if len(late) > 0 && !allowUnordered && !allowLate {
		return nil, nil, errorf(ids(late), "this database did not follow %s: not applied, although later migrations are: %s — bring a shared database back to that order by hand; rebuild a development database, or run `peng up --dev`", s.path, strings.Join(ids(late), ", "))
	}
	return pending, late, nil
}

// DownTarget returns the migration Down reverts, or nil when nothing is
// applied: the unordered migration applied last, else the last applied
// line. It fails rather than revert underneath a newer applied migration
// this directory does not have.
func (s *Set) DownTarget(applied []peng.MigrationRecord) (*peng.Migration, error) {
	if len(applied) == 0 {
		return nil, nil
	}
	records := make(map[string]peng.MigrationRecord, len(applied))
	unknown := make(map[string]peng.MigrationRecord)
	for _, r := range applied {
		records[r.Version] = r
		unknown[r.Version] = r
	}

	// An applied line whose files are gone or renamed: the directory does
	// not match the file, so do not guess what to revert.
	onDisk := make(map[string]bool, len(s.Migrations))
	for _, m := range s.Migrations {
		onDisk[id(m)] = true
	}
	for _, e := range s.Entries {
		if _, ok := records[e.Version]; ok && !onDisk[e.ID()] {
			return nil, &Error{Missing: &e, msg: fmt.Sprintf("migration %s is recorded as applied but its files are missing from %s", e.ID(), filepath.Dir(s.path))}
		}
	}

	var target *peng.Migration
	var rec peng.MigrationRecord
	for i := range s.Migrations {
		m := &s.Migrations[i]
		r, ok := records[m.Version]
		if !ok {
			continue
		}
		delete(unknown, m.Version)
		// Unordered migrations come last in s.Migrations, by version, so
		// on equal times the higher version wins.
		if target == nil || !s.Unordered(m.Version) || !s.Unordered(target.Version) || !r.AppliedAt.Before(rec.AppliedAt) {
			target, rec = m, r
		}
	}
	for _, r := range applied {
		if _, ok := unknown[r.Version]; ok && (target == nil || !r.AppliedAt.Before(rec.AppliedAt)) {
			return nil, &Error{
				Missing: &Entry{Version: r.Version, Name: r.Name},
				msg:     fmt.Sprintf("migration %s (%s) is recorded as applied but its files are missing from %s", r.Version, r.Name, filepath.Dir(s.path)),
			}
		}
	}
	return target, nil
}

// Newer returns the applied migration that shows a newer build has used
// this database: the one applied last, when the directory does not have
// it. It returns nil otherwise.
func (s *Set) Newer(applied []peng.MigrationRecord) *peng.MigrationRecord {
	onDisk := map[string]bool{}
	for _, m := range s.Migrations {
		onDisk[m.Version] = true
	}
	var known, unknown *peng.MigrationRecord
	for i := range applied {
		r := &applied[i]
		last := &unknown
		if onDisk[r.Version] {
			last = &known
		}
		if *last == nil || !r.AppliedAt.Before((*last).AppliedAt) {
			*last = r
		}
	}
	if unknown == nil || (known != nil && unknown.AppliedAt.Before(known.AppliedAt)) {
		return nil
	}
	return unknown
}

// SnapshotHead returns the version of the last applied line, "" when
// nothing is applied. A snapshot records only that head, so the applied
// migrations must be exactly the lines up to it.
func (s *Set) SnapshotHead(applied []peng.MigrationRecord) (string, error) {
	isApplied := versions(applied)
	head := ""
	for i, e := range s.Entries {
		if !isApplied[e.Version] {
			break
		}
		if i == len(applied)-1 {
			return e.Version, nil
		}
		head = e.Version
	}
	if len(applied) == 0 {
		return "", nil
	}
	after := "the start"
	if head != "" {
		after = head
	}
	return "", fmt.Errorf("the applied migrations are not the first lines of %s (they differ after %s), so a snapshot cannot describe this database; dump one that only has migrations from the file", s.path, after)
}

// ThroughHead returns the migrations a snapshot with the given head
// contains.
func (s *Set) ThroughHead(head string) ([]peng.Migration, error) {
	if err := s.checkFiles(); err != nil {
		return nil, err
	}
	if head == "" {
		return nil, nil
	}
	for i, e := range s.Entries {
		if e.Version == head {
			// checkFiles passed: every line has its migration, in order.
			return s.Migrations[:i+1], nil
		}
	}
	return nil, fmt.Errorf("the snapshot's head version %s is not in %s", head, s.path)
}

func versions(applied []peng.MigrationRecord) map[string]bool {
	out := make(map[string]bool, len(applied))
	for _, r := range applied {
		out[r.Version] = true
	}
	return out
}

func ids(ms []peng.Migration) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = id(m)
	}
	return out
}
