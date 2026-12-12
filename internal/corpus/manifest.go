//go:build pengoracle

package corpus

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ManifestName is the manifest's file name inside the corpus directory.
const ManifestName = "MANIFEST"

// Manifest returns the MANIFEST text for the corpus at dir: one
// "<sha256>  <path>" line per file except MANIFEST itself, paths
// relative to dir with forward slashes, sorted byte-wise.
func Manifest(dir string) ([]byte, error) {
	type entry struct{ path, sum string }
	var entries []entry
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == ManifestName {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: not a regular file", rel)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		entries = append(entries, entry{rel, hex.EncodeToString(sum[:])})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })
	var b bytes.Buffer
	for _, e := range entries {
		fmt.Fprintf(&b, "%s  %s\n", e.sum, e.path)
	}
	return b.Bytes(), nil
}

// WriteManifest rewrites dir/MANIFEST.
func WriteManifest(dir string) error {
	m, err := Manifest(dir)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ManifestName), m, 0o644)
}

// CheckManifest compares dir/MANIFEST with the files on disk and
// describes every difference.
func CheckManifest(dir string) error {
	want, err := Manifest(dir)
	if err != nil {
		return err
	}
	got, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return err
	}
	if bytes.Equal(got, want) {
		return nil
	}
	parse := func(b []byte) map[string]string {
		m := map[string]string{}
		for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
			if sum, p, ok := strings.Cut(line, "  "); ok {
				m[p] = sum
			}
		}
		return m
	}
	g, w := parse(got), parse(want)
	var diffs []string
	for p, sum := range w {
		switch gs, ok := g[p]; {
		case !ok:
			diffs = append(diffs, "not in MANIFEST: "+p)
		case gs != sum:
			diffs = append(diffs, "hash mismatch: "+p)
		}
	}
	for p := range g {
		if _, ok := w[p]; !ok {
			diffs = append(diffs, "listed but missing: "+p)
		}
	}
	sort.Strings(diffs)
	if len(diffs) == 0 {
		diffs = append(diffs, "MANIFEST is not in canonical form (order, spacing or trailing newline)")
	}
	return fmt.Errorf("corpus MANIFEST is stale (run go run -tags=pengoracle ./internal/tools/corpusmanifest):\n  %s", strings.Join(diffs, "\n  "))
}
