package peng

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SourceFormat identifies the migration tool that produced a folder
// scanned by [ScanSource].
type SourceFormat int

const (
	// FormatUnknown means ScanSource could not recognize the folder as
	// any supported tool's migration layout.
	FormatUnknown SourceFormat = iota
	// FormatGolangMigrate is golang-migrate's layout:
	// <version>_<name>.up.sql + <version>_<name>.down.sql. Identical to
	// peng's own format, so import is a near-verbatim copy.
	FormatGolangMigrate
	// FormatGoose is goose's layout: a single <version>_<name>.sql file
	// per migration with `-- +goose Up` / `-- +goose Down` sections (or
	// a Go-based <version>_<name>.go file, which can't be translated).
	FormatGoose
)

// String returns the tool name, suitable for CLI output.
func (f SourceFormat) String() string {
	switch f {
	case FormatGolangMigrate:
		return "golang-migrate"
	case FormatGoose:
		return "goose"
	default:
		return "unknown"
	}
}

// SkippedFile records a source file ScanSource could not import
// cleanly. Fatal marks an incompatibility that makes the whole folder
// un-importable (the caller should fall back to a schema-dump
// baseline); non-fatal entries are advisory — e.g. a synthesized empty
// down for a golang-migrate migration that shipped without one.
type SkippedFile struct {
	Path   string
	Reason string
	Fatal  bool
}

// AdoptScan is the result of scanning another tool's migration folder.
// Migrations is sorted by version ascending and ready to hand to
// [WriteMigrationPair]; Skipped explains anything that didn't import.
type AdoptScan struct {
	Format     SourceFormat
	Migrations []Migration
	Skipped    []SkippedFile
}

// Importable reports whether the scan can be imported wholesale: the
// format was recognized, at least one migration parsed, and no fatal
// incompatibility was found. When false, callers fall back to a
// baseline snapshot.
func (s *AdoptScan) Importable() bool {
	if s.Format == FormatUnknown || len(s.Migrations) == 0 {
		return false
	}
	for _, sk := range s.Skipped {
		if sk.Fatal {
			return false
		}
	}
	return true
}

// singleSQLPattern matches a goose-style single-file migration:
// <digits>_<name>.sql (i.e. a numeric-versioned .sql file that is NOT
// one half of an up/down pair).
var singleSQLPattern = regexp.MustCompile(`^(\d+)_(.+)\.sql$`)

// versionedGoPattern matches a goose Go migration: <digits>_<name>.go.
var versionedGoPattern = regexp.MustCompile(`^(\d+)_(.+)\.go$`)

// ScanSource reads a source migration directory, detects which tool
// produced it, and parses the migrations into peng's [Migration]
// shape. It never writes anything. A non-existent dir is an error
// (unlike CollectMigrations) because adopting a missing folder is
// always a user mistake worth surfacing.
func ScanSource(dir string) (*AdoptScan, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("adopt: source directory %s does not exist", dir)
		}
		return nil, fmt.Errorf("adopt: read source dir %s: %w", dir, err)
	}

	var upDown, gooseSQL, gooseGo []os.DirEntry
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		switch {
		case migrationFilePattern.MatchString(name):
			upDown = append(upDown, e)
		case singleSQLPattern.MatchString(name):
			gooseSQL = append(gooseSQL, e)
		case versionedGoPattern.MatchString(name):
			gooseGo = append(gooseGo, e)
		}
	}

	switch {
	case len(upDown) > 0 && len(gooseSQL) == 0 && len(gooseGo) == 0:
		return scanGolangMigrate(dir, upDown)
	case len(gooseSQL) > 0 || len(gooseGo) > 0:
		return scanGoose(dir, gooseSQL, gooseGo)
	default:
		return &AdoptScan{Format: FormatUnknown}, nil
	}
}

// scanGolangMigrate pairs <version>_<name>.up.sql / .down.sql files.
// It mirrors CollectMigrations' pairing but is lenient: a missing
// down is synthesized (non-fatal) rather than rejected, while a
// missing up is fatal (nothing to replay).
func scanGolangMigrate(dir string, entries []os.DirEntry) (*AdoptScan, error) {
	type pair struct {
		version, name    string
		upPath, downPath string
	}
	pairs := map[string]*pair{}
	var order []string
	for _, e := range entries {
		m := migrationFilePattern.FindStringSubmatch(e.Name())
		version, name, dir3 := m[1], m[2], m[3]
		key := version + "_" + name
		p := pairs[key]
		if p == nil {
			p = &pair{version: version, name: name}
			pairs[key] = p
			order = append(order, key)
		}
		full := filepath.Join(dir, e.Name())
		if dir3 == "up" {
			p.upPath = full
		} else {
			p.downPath = full
		}
	}

	scan := &AdoptScan{Format: FormatGolangMigrate}
	for _, key := range order {
		p := pairs[key]
		if p.upPath == "" {
			scan.Skipped = append(scan.Skipped, SkippedFile{
				Path:   p.downPath,
				Reason: fmt.Sprintf("%s_%s has a down.sql but no up.sql — nothing to replay", p.version, p.name),
				Fatal:  true,
			})
			continue
		}
		upSQL, err := os.ReadFile(p.upPath)
		if err != nil {
			return nil, fmt.Errorf("adopt: read %s: %w", p.upPath, err)
		}
		var downSQL string
		if p.downPath == "" {
			downSQL = "-- (no down migration provided by source)\n"
			scan.Skipped = append(scan.Skipped, SkippedFile{
				Path:   p.upPath,
				Reason: fmt.Sprintf("%s_%s has no down.sql — synthesized an empty one", p.version, p.name),
				Fatal:  false,
			})
		} else {
			b, err := os.ReadFile(p.downPath)
			if err != nil {
				return nil, fmt.Errorf("adopt: read %s: %w", p.downPath, err)
			}
			downSQL = ensureTrailingNewline(string(b))
		}
		scan.Migrations = append(scan.Migrations, Migration{
			Version: p.version,
			Name:    sanitizeMigrationName(p.name),
			UpSQL:   ensureTrailingNewline(string(upSQL)),
			DownSQL: downSQL,
		})
	}
	sortMigrations(scan.Migrations)
	return scan, nil
}

// scanGoose parses goose single-file SQL migrations and flags any Go
// migrations as fatal (they can't be translated to SQL pairs).
func scanGoose(dir string, sqlEntries, goEntries []os.DirEntry) (*AdoptScan, error) {
	scan := &AdoptScan{Format: FormatGoose}

	for _, e := range goEntries {
		m := versionedGoPattern.FindStringSubmatch(e.Name())
		scan.Skipped = append(scan.Skipped, SkippedFile{
			Path:   filepath.Join(dir, e.Name()),
			Reason: fmt.Sprintf("%s_%s is a Go-based goose migration — peng cannot translate Go to SQL", m[1], m[2]),
			Fatal:  true,
		})
	}

	for _, e := range sqlEntries {
		m := singleSQLPattern.FindStringSubmatch(e.Name())
		version, name := m[1], m[2]
		full := filepath.Join(dir, e.Name())
		body, err := os.ReadFile(full)
		if err != nil {
			return nil, fmt.Errorf("adopt: read %s: %w", full, err)
		}
		up, down, noTx, hasMarkers := parseGooseSQL(string(body))
		if !hasMarkers {
			scan.Skipped = append(scan.Skipped, SkippedFile{
				Path:   full,
				Reason: fmt.Sprintf("%s_%s has no `-- +goose Up` marker — not a recognizable goose migration", version, name),
				Fatal:  true,
			})
			continue
		}
		if noTx {
			scan.Skipped = append(scan.Skipped, SkippedFile{
				Path:   full,
				Reason: fmt.Sprintf("%s_%s declares `-- +goose NO TRANSACTION` — peng applies every migration in a transaction", version, name),
				Fatal:  true,
			})
			continue
		}
		if down == "" {
			down = "-- (no down migration provided by source)\n"
		}
		scan.Migrations = append(scan.Migrations, Migration{
			Version: version,
			Name:    sanitizeMigrationName(name),
			UpSQL:   ensureTrailingNewline(up),
			DownSQL: ensureTrailingNewline(down),
		})
	}
	sortMigrations(scan.Migrations)
	return scan, nil
}

// parseGooseSQL splits a goose single-file migration into its up and
// down bodies. It strips goose's annotation lines (`-- +goose Up`,
// `-- +goose Down`, `-- +goose StatementBegin/End`); peng execs each
// body as one statement batch, so the StatementBegin/End boundaries
// are irrelevant. noTx reports whether a `-- +goose NO TRANSACTION`
// directive was present; hasMarkers is false when the file has no
// goose directives at all (so the caller can reject it).
func parseGooseSQL(content string) (up, down string, noTx, hasMarkers bool) {
	const (
		sectionNone = iota
		sectionUp
		sectionDown
	)
	section := sectionNone
	var ub, db strings.Builder
	for _, line := range strings.Split(content, "\n") {
		if directive, ok := gooseDirective(strings.TrimSpace(line)); ok {
			hasMarkers = true
			switch {
			case strings.EqualFold(directive, "Up"):
				section = sectionUp
			case strings.EqualFold(directive, "Down"):
				section = sectionDown
			case strings.EqualFold(directive, "NO TRANSACTION"):
				noTx = true
			}
			// StatementBegin/StatementEnd and any unknown directive are
			// dropped without changing the section.
			continue
		}
		switch section {
		case sectionUp:
			ub.WriteString(line)
			ub.WriteString("\n")
		case sectionDown:
			db.WriteString(line)
			db.WriteString("\n")
		}
	}
	return strings.TrimSpace(ub.String()), strings.TrimSpace(db.String()), noTx, hasMarkers
}

// gooseDirective returns the text after a `-- +goose` prefix and true
// when line is a goose annotation; ("", false) otherwise.
func gooseDirective(line string) (string, bool) {
	for _, prefix := range []string{"-- +goose", "--+goose"} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

// sanitizeMigrationName coerces a source migration name into peng's
// allowed shape ([a-zA-Z0-9_]+) by replacing every other rune with an
// underscore. Empty input becomes "migration".
func sanitizeMigrationName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "migration"
	}
	return b.String()
}

// ensureTrailingNewline guarantees s ends with exactly one newline
// (and a non-empty body), so written migration files are tidy.
func ensureTrailingNewline(s string) string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return ""
	}
	return s + "\n"
}

func sortMigrations(ms []Migration) {
	sort.Slice(ms, func(i, j int) bool { return ms[i].Version < ms[j].Version })
}

// WriteMigrationPair writes m as <version>_<name>.up.sql and
// .down.sql under dir, preserving m.Version (unlike CreateMigration,
// which stamps a fresh timestamp). It returns m with UpPath/DownPath
// populated. If the down write fails after the up succeeded, the up
// file is removed best-effort so no half-pair is left on disk.
func WriteMigrationPair(dir string, m Migration) (Migration, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Migration{}, fmt.Errorf("create migrations dir: %w", err)
	}
	upPath := filepath.Join(dir, fmt.Sprintf("%s_%s.up.sql", m.Version, m.Name))
	downPath := filepath.Join(dir, fmt.Sprintf("%s_%s.down.sql", m.Version, m.Name))

	if err := os.WriteFile(upPath, []byte(m.UpSQL), 0o644); err != nil {
		return Migration{}, fmt.Errorf("write up.sql: %w", err)
	}
	if err := os.WriteFile(downPath, []byte(m.DownSQL), 0o644); err != nil {
		_ = os.Remove(upPath)
		return Migration{}, fmt.Errorf("write down.sql: %w", err)
	}
	m.UpPath = upPath
	m.DownPath = downPath
	return m, nil
}
