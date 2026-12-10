package peng

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
)

var migrationFilePattern = regexp.MustCompile(`^(\d+)_([a-zA-Z0-9_]+)\.(up|down)\.sql$`)

type migrationPair struct {
	version  string
	name     string
	upPath   string
	downPath string
}

// CollectMigrations walks dir for files matching <version>_<name>.(up|down).sql,
// pairs them by stem, errors if either half of a pair is missing or if two
// migrations share a version, and returns the loaded migrations sorted by
// version ascending. A non-existent dir returns an empty slice with no
// error so callers can treat it as "no migrations yet" without a
// filesystem precheck.
func CollectMigrations(dir string) ([]Migration, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read migrations dir %s: %w", dir, err)
	}

	pairs := map[string]*migrationPair{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := migrationFilePattern.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		version, name, direction := m[1], m[2], m[3]
		key := version + "_" + name
		p := pairs[key]
		if p == nil {
			p = &migrationPair{version: version, name: name}
			pairs[key] = p
		}
		full := filepath.Join(dir, e.Name())
		if direction == "up" {
			p.upPath = full
		} else {
			p.downPath = full
		}
	}

	// Walk pairs in key order so the first error reported is always the
	// same one, whatever order the directory listing came back in.
	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := pairs[keys[i]], pairs[keys[j]]
		if a.version != b.version {
			return a.version < b.version
		}
		return a.name < b.name
	})

	out := make([]Migration, 0, len(pairs))
	var prev *migrationPair
	for _, k := range keys {
		p := pairs[k]
		if prev != nil && prev.version == p.version {
			return nil, fmt.Errorf("migrations %s_%s and %s_%s share version %s (every migration needs its own version)", prev.version, prev.name, p.version, p.name, p.version)
		}
		prev = p
		if p.upPath == "" {
			return nil, fmt.Errorf("migration %s_%s is missing its .up.sql file", p.version, p.name)
		}
		if p.downPath == "" {
			return nil, fmt.Errorf("migration %s_%s is missing its .down.sql file (every migration must have both files)", p.version, p.name)
		}
		upSQL, err := os.ReadFile(p.upPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p.upPath, err)
		}
		downSQL, err := os.ReadFile(p.downPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p.downPath, err)
		}
		out = append(out, Migration{
			Version:  p.version,
			Name:     p.name,
			UpSQL:    string(upSQL),
			DownSQL:  string(downSQL),
			UpPath:   p.upPath,
			DownPath: p.downPath,
		})
	}

	return out, nil
}
