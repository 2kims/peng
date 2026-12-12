//go:build pengoracle

package difftest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Engine is one program implementing the contract's command line. The
// harness only ever talks to engines through Run, so a test can wrap an
// engine to plant a divergence (see TestDiff_DetectsPlantedDivergence).
type Engine interface {
	// Name identifies the engine in reports ("go", "rust", ...).
	Name() string
	// Run executes one command and reports how the process ended. It
	// never returns a Go error: a failure to start is part of the
	// Outcome, so the harness can compare it like any other ending.
	Run(ctx context.Context, inv Invocation) Outcome
}

// Invocation is one engine command.
type Invocation struct {
	// Args are the arguments after the program name, command first.
	Args []string
	// Dir is the working directory (the case root).
	Dir string
	// Timeout bounds the run; past it the process is killed and the
	// Outcome is marked TimedOut. Zero means DefaultTimeout().
	Timeout time.Duration
	// Started, when set, is called with the running process as soon as
	// it has started (used to SIGKILL an engine mid-migration).
	Started func(p *os.Process)
}

// Command returns the invocation's command name ("" when none).
func (inv Invocation) Command() string {
	if len(inv.Args) == 0 {
		return ""
	}
	return inv.Args[0]
}

// Flag returns the value of --name in the invocation, if present.
func (inv Invocation) Flag(name string) (string, bool) {
	for i, a := range inv.Args {
		if a == "--"+name && i+1 < len(inv.Args) {
			return inv.Args[i+1], true
		}
		if v, ok := strings.CutPrefix(a, "--"+name+"="); ok {
			return v, true
		}
	}
	return "", false
}

// WithFlag returns a copy of inv with --name set to value (replacing an
// existing value).
func (inv Invocation) WithFlag(name, value string) Invocation {
	out := inv
	out.Args = nil
	replaced := false
	for i := 0; i < len(inv.Args); i++ {
		a := inv.Args[i]
		if a == "--"+name && i+1 < len(inv.Args) {
			out.Args = append(out.Args, a, value)
			i++
			replaced = true
			continue
		}
		if strings.HasPrefix(a, "--"+name+"=") {
			out.Args = append(out.Args, "--"+name+"="+value)
			replaced = true
			continue
		}
		out.Args = append(out.Args, a)
	}
	if !replaced {
		out.Args = append(out.Args, "--"+name, value)
	}
	return out
}

// Outcome is how one engine process ended.
type Outcome struct {
	Stdout   []byte
	Stderr   []byte
	Exit     int    // exit status; -1 when killed by a signal or not started
	Signal   string // the signal that ended the process, if any
	TimedOut bool   // killed by the harness after Invocation.Timeout
	StartErr string // the process could not be started
	Elapsed  time.Duration
	// ForkRetries counts runs discarded because the race-instrumented
	// harness crashed in the forked child before exec (not compared).
	ForkRetries int
}

// CmdEngine runs a binary.
type CmdEngine struct {
	EngineName string
	Path       string
	// Env is added to the engine's environment (tests only).
	Env []string
}

// Name implements Engine.
func (e *CmdEngine) Name() string { return e.EngineName }

// Run implements Engine.
//
// Under -race on macOS the race-instrumented harness itself sometimes
// segfaults in the forked child before exec ("crashed on child side of
// fork pre-exec" in the crash report), so the engine never ran. Only in
// a -race build, a run that died of SIGSEGV or SIGBUS within a second
// with no output at all is retried, at most twice; the count is kept in
// Outcome.ForkRetries. Builds without -race (the Go-versus-Rust run in
// CI) never retry: every crash is reported.
func (e *CmdEngine) Run(ctx context.Context, inv Invocation) Outcome {
	o := e.runOnce(ctx, inv)
	for retries := 1; raceEnabled && retries <= 2 && preExecCrash(o); retries++ {
		o = e.runOnce(ctx, inv)
		o.ForkRetries = retries
	}
	return o
}

func preExecCrash(o Outcome) bool {
	crashSignal := o.Signal == syscall.SIGSEGV.String() || o.Signal == syscall.SIGBUS.String()
	return crashSignal && len(o.Stdout) == 0 && len(o.Stderr) == 0 && o.Elapsed < time.Second
}

// runOnce runs the binary once.
func (e *CmdEngine) runOnce(ctx context.Context, inv Invocation) Outcome {
	timeout := inv.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.Command(e.Path, inv.Args...)
	cmd.Dir = inv.Dir
	cmd.Env = append(engineEnv(), e.Env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return Outcome{Exit: -1, StartErr: err.Error()}
	}
	if inv.Started != nil {
		inv.Started(cmd.Process)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var timedOut bool
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		timedOut = true
		_ = cmd.Process.Kill()
		err = <-done
	}
	out := Outcome{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), TimedOut: timedOut, Elapsed: time.Since(start)}
	out.Exit = cmd.ProcessState.ExitCode()
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		out.Signal = ws.Signal().String()
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		out.StartErr = err.Error()
	}
	return out
}

// engineEnv is the environment of every engine process: the test's
// own, minus anything that could select a fault or another binary.
func engineEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "PENG_FAULT", "PENG_RS_BIN":
			continue
		}
		env = append(env, kv)
	}
	return env
}

// RepoRoot is the root of the worktree this package was compiled from.
func RepoRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("difftest: cannot locate the source file")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return "", fmt.Errorf("difftest: %s is not the module root: %w", root, err)
	}
	return root, nil
}

// BuildGoProgram builds a Go main package of this worktree (pkg is
// relative to the repository root, e.g. ./internal/tools/pengoracle)
// with -tags=pengoracle into dir and returns the binary's path. It is
// always a fresh build into a new file, never a binary found in the
// environment.
func BuildGoProgram(ctx context.Context, dir, pkg, name string) (string, error) {
	root, err := RepoRoot()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	out := filepath.Join(dir, name)
	cmd := exec.CommandContext(ctx, "go", "build", "-tags=pengoracle", "-o", out, pkg)
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("difftest: go build %s: %w\n%s", pkg, err, b)
	}
	return out, nil
}

// RustProfile is "debug" or "release".
type RustProfile string

// The Cargo profiles the harness can build.
const (
	ProfileDebug   RustProfile = "debug"
	ProfileRelease RustProfile = "release"
)

// BuildRust builds peng-migrate from this worktree's rs/ with
// `cargo build --locked -p peng-migrate` and returns the executable
// Cargo reports. PENG_RS_BIN, PATH and CARGO_TARGET_DIR are ignored on
// purpose: the binary under test is always built from the worktree's
// sources into the worktree's own target directory.
func BuildRust(ctx context.Context, profile RustProfile) (string, error) {
	root, err := RepoRoot()
	if err != nil {
		return "", err
	}
	args := []string{"build", "--locked", "-p", "peng-migrate", "--message-format=json-render-diagnostics"}
	if profile == ProfileRelease {
		args = append(args, "--release")
	}
	cmd := exec.CommandContext(ctx, "cargo", args...)
	cmd.Dir = filepath.Join(root, "rs")
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "CARGO_TARGET_DIR" || k == "CARGO_BUILD_TARGET_DIR" || k == "PENG_RS_BIN" {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("difftest: cargo %s: %w\n%s", strings.Join(args, " "), err, tail(stderr.Bytes(), 4000))
	}
	exe := ""
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var msg struct {
			Reason string `json:"reason"`
			Target struct {
				Name string   `json:"name"`
				Kind []string `json:"kind"`
			} `json:"target"`
			Executable *string `json:"executable"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil || msg.Reason != "compiler-artifact" {
			continue
		}
		if msg.Target.Name == "peng-migrate" && msg.Executable != nil {
			exe = *msg.Executable
		}
	}
	if exe == "" {
		return "", errors.New("difftest: cargo reported no peng-migrate executable")
	}
	want := filepath.Join(root, "rs", "target")
	// Compare resolved paths: a temp root may be reached through a
	// symlink (/var -> /private/var on macOS).
	if r, err := filepath.EvalSymlinks(want); err == nil {
		want = r
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	if rel, err := filepath.Rel(want, exe); err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("difftest: cargo built %s outside the worktree's target dir %s", exe, want)
	}
	return exe, nil
}

func tail(b []byte, n int) []byte {
	if len(b) > n {
		return b[len(b)-n:]
	}
	return b
}

// VersionInfo is the `version` command's result.
type VersionInfo struct {
	OK             bool     `json:"ok"`
	Command        string   `json:"command"`
	Engine         string   `json:"engine"`
	EngineVersion  string   `json:"engine_version"`
	SQLiteVersion  string   `json:"sqlite_version"`
	CompileOptions []string `json:"compile_options"`
}

// EngineVersion runs `version` and decodes its result.
func EngineVersion(ctx context.Context, e Engine, dir string) (VersionInfo, Outcome, error) {
	o := e.Run(ctx, Invocation{Args: []string{"version"}, Dir: dir})
	var v VersionInfo
	if err := json.Unmarshal(o.Stdout, &v); err != nil {
		return v, o, fmt.Errorf("difftest: %s version: stdout is not JSON (%v): %q stderr %q", e.Name(), err, o.Stdout, tail(o.Stderr, 2000))
	}
	return v, o, nil
}
