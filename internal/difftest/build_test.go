//go:build pengoracle

package difftest

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestDiff_BuildsEngineFromWorktree proves the harness builds the
// engines itself from this worktree and never runs a binary the
// environment points at: PENG_RS_BIN, PATH and CARGO_TARGET_DIR all
// name a stale fake here.
func TestDiff_BuildsEngineFromWorktree(t *testing.T) {
	// The fakes are never meant to run; their bytes mark them, so the test
	// can tell if the harness picked one up. On Windows they carry .exe.
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	fakeDir := t.TempDir()
	fake := fakeMarker + "\n"
	for _, name := range []string{"peng-migrate" + ext, "pengoracle" + ext} {
		if err := os.WriteFile(filepath.Join(fakeDir, name), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	staleTarget := filepath.Join(fakeDir, "target")
	for _, p := range []string{"debug", "release"} {
		if err := os.MkdirAll(filepath.Join(staleTarget, p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staleTarget, p, "peng-migrate"+ext), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PENG_RS_BIN", filepath.Join(fakeDir, "peng-migrate"+ext))
	t.Setenv("CARGO_TARGET_DIR", staleTarget)
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	// Rust: cargo builds from rs/ into the worktree's own target dir.
	exe, err := BuildRust(ctx, rustProfile())
	if err != nil {
		t.Fatalf("BuildRust: %v", err)
	}
	wantDir := filepath.Join(root, "rs", "target", string(rustProfile()))
	if r, err := filepath.EvalSymlinks(wantDir); err == nil {
		wantDir = r
	}
	if filepath.Dir(exe) != wantDir {
		t.Fatalf("peng-migrate built at %s, want it in %s", exe, wantDir)
	}
	assertNotFake(t, exe)
	var newest time.Time
	for _, crate := range []string{"peng-core", "peng-sqlite", "peng-report", "peng-migrate"} {
		if n := newestSource(t, filepath.Join(root, "rs", crate)); n.After(newest) {
			newest = n
		}
	}
	st, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	if st.ModTime().Before(newest) {
		t.Fatalf("%s (%v) is older than the newest Rust source (%v): stale", exe, st.ModTime(), newest)
	}
	v, o, err := EngineVersion(ctx, &CmdEngine{EngineName: "rust", Path: exe}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if v.Command != "version" || v.Engine == "stale" {
		t.Fatalf("built peng-migrate answered version with %s", o.Stdout)
	}

	// Go: a fresh build of the oracle into a new file.
	dir := t.TempDir()
	start := time.Now()
	bin, err := BuildGoProgram(ctx, dir, "./internal/tools/pengoracle", "pengoracle")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(bin) != dir {
		t.Fatalf("pengoracle built at %s, want it in %s", bin, dir)
	}
	assertNotFake(t, bin)
	if st, err := os.Stat(bin); err != nil || st.ModTime().Before(start.Add(-time.Second)) {
		t.Fatalf("pengoracle at %s is not a fresh build (%v)", bin, err)
	}
	gv, o, err := EngineVersion(ctx, &CmdEngine{EngineName: "go", Path: bin}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !gv.OK || gv.Engine != "go" {
		t.Fatalf("built pengoracle answered version with %s", o.Stdout)
	}
}

func assertNotFake(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(string(b), fakeMarker) {
		t.Fatalf("%s is the fake script from the environment", path)
	}
}

// newestSource is the latest modification time of what Cargo rebuilds
// a crate's binary from: its Cargo.toml, build.rs and everything under
// src/.
func newestSource(t *testing.T, crateDir string) time.Time {
	t.Helper()
	var newest time.Time
	note := func(p string) {
		if info, err := os.Stat(p); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	note(filepath.Join(crateDir, "Cargo.toml"))
	note(filepath.Join(crateDir, "build.rs"))
	err := filepath.WalkDir(filepath.Join(crateDir, "src"), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			note(p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return newest
}

// fakeMarker starts every stale fake binary the test plants.
const fakeMarker = "DIFFTEST-STALE-FAKE-BINARY"
