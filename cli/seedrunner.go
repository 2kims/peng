package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/2kims/gindog"
	"github.com/2kims/gindog/pg"
)

// execSeedRunner is the default SeedRunner used by the gindog CLI. It
// exec()s the prebuilt seed-runner binary produced by `gindog build`,
// forwarding GINDOG_DSN so the subprocess can open its own pgx conn.
//
// The runner does not share the gindog process's open Postgres
// connection — Postgres can't pass a transaction across processes, and
// pretending otherwise would require gindog to act as a SQL proxy. The
// seed-runner owns its own tx; gindog records bookkeeping in a
// separate tx after a clean exit.
type execSeedRunner struct {
	binPath string
	dsn     string
	// stdout / stderr are pointed at the parent's by default so users
	// see the runner's output live. Tests override these.
	stdout, stderr *bytes.Buffer
}

func newExecSeedRunner(gindogDir, dsn string) (*execSeedRunner, error) {
	bin, err := findSeedRunnerBinary(gindogDir)
	if err != nil {
		return nil, err
	}
	return &execSeedRunner{binPath: bin, dsn: dsn}, nil
}

// Run implements pg.SeedRunner.
func (r *execSeedRunner) Run(ctx context.Context, seed pg.Seed) error {
	cmd := exec.CommandContext(ctx, r.binPath, "--seed="+seed.Name)
	cmd.Env = append(os.Environ(), "GINDOG_DSN="+r.dsn)
	if r.stdout != nil {
		cmd.Stdout = r.stdout
	} else {
		cmd.Stdout = os.Stdout
	}
	if r.stderr != nil {
		cmd.Stderr = r.stderr
	} else {
		cmd.Stderr = os.Stderr
	}
	return cmd.Run()
}

// findSeedRunnerBinary locates the seed-runner binary inside
// <gindogDir>/bin/. It prefers a host-suffixed binary (so cross-built
// artifacts coexist) and falls back to the plain name.
func findSeedRunnerBinary(gindogDir string) (string, error) {
	binDir := filepath.Join(gindogDir, "bin")
	candidates := []string{
		filepath.Join(binDir, fmt.Sprintf("%s-%s-%s", gindog.SeedRunnerBinName, runtime.GOOS, runtime.GOARCH)),
		filepath.Join(binDir, gindog.SeedRunnerBinName),
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("seed-runner binary not found under %s (tried %v) — run `gindog build`", binDir, candidates)
}

// seedRunnerIsStale returns true when the binary either doesn't exist
// or is older than any .go file in seedsDir. Used by `gindog seed
// apply` to auto-rebuild during development when the user edits a
// seed and forgets to re-run `gindog build`.
func seedRunnerIsStale(gindogDir, seedsDir string) (bool, error) {
	bin, err := findSeedRunnerBinary(gindogDir)
	if err != nil {
		return true, nil // missing counts as stale
	}
	info, err := os.Stat(bin)
	if err != nil {
		return true, nil
	}
	binMtime := info.ModTime()
	stale := false
	walkErr := filepath.WalkDir(seedsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(p) != ".go" {
			return nil
		}
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		if fi.ModTime().After(binMtime) {
			stale = true
			return fs.SkipAll
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, fs.ErrNotExist) {
		return false, walkErr
	}
	return stale, nil
}

// goAvailable reports whether the `go` toolchain is on the host's PATH.
// Used to decide whether `gindog seed apply` can auto-build a stale
// seed-runner or should error with a "run gindog build" hint.
func goAvailable() bool {
	_, err := exec.LookPath("go")
	return err == nil
}
