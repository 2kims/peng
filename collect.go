package gindog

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
// pairs them by stem, errors if either half of a pair is missing, and returns
// the loaded migrations sorted by version ascending. A non-existent dir
// returns an empty slice with no error so callers can treat it as "no
// migrations yet" without a filesystem precheck.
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

	out := make([]Migration, 0, len(pairs))
	for _, p := range pairs {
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

	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}
