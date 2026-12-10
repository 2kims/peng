package peng

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SeedKind distinguishes how a discovered seed is executed.
//
// SQL seeds are single .sql files at the top of SeedsDir; the Provider
// runs them inline in a single transaction.
//
// Go seeds are subdirectories of SeedsDir whose contents are compiled
// into a seed-runner binary by `peng build`. Provider.ApplySeed
// delegates execution to a SeedRunner configured via WithSeedRunner —
// without one, applying a Go seed fails with a clear error.
type SeedKind int

const (
	SeedSQL SeedKind = iota
	SeedGo
)

func (k SeedKind) String() string {
	switch k {
	case SeedSQL:
		return "sql"
	case SeedGo:
		return "go"
	default:
		return "unknown"
	}
}

// Seed is one discovered seed under the Provider's SeedsDir.
type Seed struct {
	Version string
	Name    string
	Kind    SeedKind
	// Path is the absolute filesystem path. For SeedSQL it points at
	// the .sql file; for SeedGo it points at the package directory.
	Path string
}

// seedNamePattern matches both the SQL form (<version>_<name>.sql) and
// the directory form (<version>_<name>/). The version is digits — by
// convention a 14-digit timestamp — and the name must be a valid Go
// identifier so Go seeds can derive a package name from it.
var seedNamePattern = regexp.MustCompile(`^(\d+)_([a-zA-Z][a-zA-Z0-9_]*)$`)

// DiscoverSeeds returns the seeds under dir, sorted by version
// ascending. SQL seeds are top-level <version>_<name>.sql files; Go
// seeds are <version>_<name>/ subdirectories. Entries that don't match
// either shape are skipped silently. A non-existent dir returns an
// empty slice with no error so a freshly-init'd project doesn't trip.
func DiscoverSeeds(dir string) ([]Seed, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read seeds dir %s: %w", dir, err)
	}
	var out []Seed
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			m := seedNamePattern.FindStringSubmatch(name)
			if m == nil {
				continue
			}
			out = append(out, Seed{
				Version: m[1],
				Name:    m[2],
				Kind:    SeedGo,
				Path:    filepath.Join(dir, name),
			})
			continue
		}
		stem := strings.TrimSuffix(name, ".sql")
		if stem == name {
			continue
		}
		m := seedNamePattern.FindStringSubmatch(stem)
		if m == nil {
			continue
		}
		out = append(out, Seed{
			Version: m[1],
			Name:    m[2],
			Kind:    SeedSQL,
			Path:    filepath.Join(dir, name),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// SeedRunner executes a Go seed out of process. The CLI's
// implementation exec()s .peng/bin/seed-runner against the
// Provider's DSN. Dialect packages take one through their own
// WithSeedRunner option; without it, applying a Go seed fails.
type SeedRunner interface {
	Run(ctx context.Context, seed Seed) error
}
