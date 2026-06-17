package modpath

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var ErrNotFound = errors.New("go.mod not found")

// Find walks up from startDir looking for go.mod. Returns the
// directory containing it and the module path declared inside.
func Find(startDir string) (root, modulePath string, err error) {
	dir := startDir
	for {
		candidate := filepath.Join(dir, "go.mod")
		if _, statErr := os.Stat(candidate); statErr == nil {
			mp, mErr := ReadPath(candidate)
			if mErr != nil {
				return "", "", mErr
			}
			return dir, mp, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", fmt.Errorf("%w in %s or any parent", ErrNotFound, startDir)
		}
		dir = parent
	}
}

// ReadPath extracts the module declaration from a go.mod file. It
// returns the first non-blank, non-comment line's module value and
// requires that line to begin with `module `.
func ReadPath(goModPath string) (string, error) {
	data, err := os.ReadFile(goModPath)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if mod, ok := strings.CutPrefix(line, "module "); ok {
			return strings.Trim(strings.TrimSpace(mod), `"`), nil
		}
		return "", fmt.Errorf("first declaration in %s was %q, expected module", goModPath, line)
	}
	return "", fmt.Errorf("no module declaration in %s", goModPath)
}
