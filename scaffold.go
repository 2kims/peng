package peng

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// MigrationNamePattern is the allowed shape of migration names. Names
// must start with a lowercase letter and contain only lowercase letters,
// digits, and underscores. Mirrors goose / dbmate conventions and lets
// the generated filename be safe across filesystems.
var MigrationNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// ErrInvalidMigrationName is returned when CreateMigration is called
// with a name that doesn't match [MigrationNamePattern].
var ErrInvalidMigrationName = errors.New("invalid migration name")

// CreateMigrationOptions tunes [CreateMigration]'s behavior.
type CreateMigrationOptions struct {
	// UpSQL overrides the empty up.sql template body. Used by the REST
	// API surface to create+populate a migration in one call.
	UpSQL string
	// DownSQL overrides the empty down.sql template body.
	DownSQL string
	// Now lets tests inject a deterministic clock. When nil,
	// time.Now().UTC() is used.
	Now func() time.Time
}

const (
	// CreateMigrationUpTemplate is the default body written to
	// <version>_<name>.up.sql when no UpSQL override is provided.
	CreateMigrationUpTemplate = "-- Migration: %s (up)\n\n\n"
	// CreateMigrationDownTemplate is the default body written to
	// <version>_<name>.down.sql when no DownSQL override is provided.
	CreateMigrationDownTemplate = "-- Migration: %s (down)\n\n\n"
)

const (
	versionTimeLayout   = "20060102150405"
	versionSuffixDigits = 4
)

// randomVersionSuffix returns the digits CreateMigration adds after the
// timestamp. A variable so tests can fix it.
var randomVersionSuffix = func() string {
	return fmt.Sprintf("%0*d", versionSuffixDigits, rand.IntN(10000))
}

// CreateMigration writes a timestamped migration pair under dir and
// returns the resulting [Migration] (with paths + bodies populated).
//
// The version is the current UTC time formatted as "20060102150405",
// then four random digits, so that migrations created in the same second
// on different branches are unlikely to share a version.
// If the down.sql write fails after up.sql succeeded, up.sql is removed
// best-effort so the caller doesn't see a partial pair on disk.
//
// Hoisted from cli/create.go so the REST/IPC server can expose
// `POST /migrations` without shelling out to the CLI binary.
func CreateMigration(dir, name string, opts *CreateMigrationOptions) (Migration, error) {
	if !MigrationNamePattern.MatchString(name) {
		return Migration{}, fmt.Errorf("%w: %q (must match %s)",
			ErrInvalidMigrationName, name, MigrationNamePattern.String())
	}
	if dir == "" {
		dir = DefaultMigrationsDir
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Migration{}, fmt.Errorf("create migrations dir: %w", err)
	}

	now := time.Now
	if opts != nil && opts.Now != nil {
		now = opts.Now
	}
	stamp := now().UTC().Format(versionTimeLayout)
	// Two creates within the same second (or a clock behind the newest
	// migration) could otherwise reuse or precede an existing version;
	// versions in a directory must be unique and increase in creation
	// order, so the timestamp moves past the newest one.
	if latest, err := latestMigrationTimestamp(dir); err != nil {
		return Migration{}, err
	} else if latest != "" && stamp <= latest {
		t, err := time.Parse(versionTimeLayout, latest)
		if err != nil {
			return Migration{}, fmt.Errorf("parse migration version %q: %w", latest, err)
		}
		stamp = t.Add(time.Second).Format(versionTimeLayout)
	}
	version := stamp + randomVersionSuffix()

	upSQL := fmt.Sprintf(CreateMigrationUpTemplate, name)
	downSQL := fmt.Sprintf(CreateMigrationDownTemplate, name)
	if opts != nil {
		if opts.UpSQL != "" {
			upSQL = opts.UpSQL
		}
		if opts.DownSQL != "" {
			downSQL = opts.DownSQL
		}
	}

	upPath := filepath.Join(dir, fmt.Sprintf("%s_%s.up.sql", version, name))
	downPath := filepath.Join(dir, fmt.Sprintf("%s_%s.down.sql", version, name))

	if err := os.WriteFile(upPath, []byte(upSQL), 0o644); err != nil {
		return Migration{}, fmt.Errorf("write up.sql: %w", err)
	}
	if err := os.WriteFile(downPath, []byte(downSQL), 0o644); err != nil {
		// Best-effort cleanup so the caller doesn't see a half-written
		// pair on disk; collectors that pair up/down would otherwise
		// error on the orphan up.sql.
		_ = os.Remove(upPath)
		return Migration{}, fmt.Errorf("write down.sql: %w", err)
	}

	return Migration{
		Version:  version,
		Name:     name,
		UpSQL:    upSQL,
		DownSQL:  downSQL,
		UpPath:   upPath,
		DownPath: downPath,
	}, nil
}

// latestMigrationTimestamp returns the largest timestamp among the
// versions of the migration files in dir ("" when there are none). It
// reads versions with and without the random digits; others, such as
// counters, are skipped.
func latestMigrationTimestamp(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("read migrations dir: %w", err)
	}
	stampLen := len(versionTimeLayout)
	latest := ""
	for _, e := range entries {
		v, _, ok := strings.Cut(e.Name(), "_")
		if e.IsDir() || !ok || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		if len(v) != stampLen && len(v) != stampLen+versionSuffixDigits {
			continue
		}
		if strings.Trim(v, "0123456789") != "" {
			continue
		}
		if stamp := v[:stampLen]; stamp > latest {
			latest = stamp
		}
	}
	return latest, nil
}
