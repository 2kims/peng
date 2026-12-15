package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// ExitCodeError asks Run to exit with Code without printing anything: the
// command it ran has already reported its own outcome.
type ExitCodeError struct{ Code int }

func (e *ExitCodeError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// runLint runs peng-lint, the migration linter that ships next to peng,
// with the arguments as given. peng-lint finds the peng project itself
// (.peng/peng.yaml), so `peng lint` in a project lints its migrations.
// peng-lint's exit code becomes peng's: 0 no findings, 1 findings, 2
// usage or configuration errors.
func runLint(ctx context.Context, args []string) error {
	bin, err := findCompanion("peng-lint")
	if err != nil {
		return fmt.Errorf("peng lint runs peng-lint, which was not found next to peng or on PATH; " +
			"it ships in the release archive and the Homebrew cask (or build it: cd peng-lint && cargo build --release)")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return &ExitCodeError{Code: exit.ExitCode()}
	}
	if err != nil {
		return fmt.Errorf("peng lint: %w", err)
	}
	return nil
}

// findCompanion finds one of peng's companion binaries: next to the peng
// executable first (the release archive and the cask put them there),
// then on PATH.
func findCompanion(name string) (string, error) {
	file := name
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(exe), file)
		if info, err := os.Stat(sibling); err == nil && !info.IsDir() {
			return sibling, nil
		}
	}
	return exec.LookPath(name)
}
