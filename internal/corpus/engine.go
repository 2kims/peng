//go:build pengoracle

package corpus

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
	"strings"
	"time"
)

// CommandTimeout bounds one engine process.
const CommandTimeout = 2 * time.Minute

// Engine drives a program that implements the CLI contract.
type Engine struct {
	Bin string // absolute path of the program
}

// CommandResult is what one engine command produced.
type CommandResult struct {
	Exit   int
	JSON   map[string]any
	Stderr string
}

// Command runs the engine with args in cwd. An error means the engine
// could not be driven: it did not start, timed out, was killed, exited
// with a status other than 0, 1 or 2, or did not print exactly one JSON
// object.
func (e *Engine) Command(ctx context.Context, args []string, cwd string) (CommandResult, error) {
	ctx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.Bin, args...)
	cmd.Dir = cwd
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := CommandResult{Stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr) && exitErr.Exited():
		res.Exit = exitErr.ExitCode()
	default:
		return res, fmt.Errorf("%s %s: %w (stderr: %s)", filepath.Base(e.Bin), strings.Join(args, " "), err, res.Stderr)
	}
	if res.Exit > 2 {
		return res, fmt.Errorf("%s %s: exit status %d (stderr: %s)", filepath.Base(e.Bin), strings.Join(args, " "), res.Exit, res.Stderr)
	}
	out := stdout.Bytes()
	if !bytes.HasSuffix(out, []byte("\n")) || bytes.Count(out, []byte("\n")) != 1 {
		return res, fmt.Errorf("%s %s: stdout is not one line ending in a newline: %q", filepath.Base(e.Bin), strings.Join(args, " "), out)
	}
	v, err := Decode(out)
	if err != nil {
		return res, fmt.Errorf("%s %s: stdout is not JSON: %w: %q", filepath.Base(e.Bin), strings.Join(args, " "), err, out)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return res, fmt.Errorf("%s %s: stdout is not a JSON object: %q", filepath.Base(e.Bin), strings.Join(args, " "), out)
	}
	res.JSON = m
	return res, nil
}

// Vectors runs one `vectors --stdio` process in cwd, sends every
// request and returns one response per request, in order.
func (e *Engine) Vectors(ctx context.Context, requests []map[string]any, cwd string) ([]map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()
	var in bytes.Buffer
	for _, r := range requests {
		b, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		in.Write(b)
		in.WriteByte('\n')
	}
	cmd := exec.CommandContext(ctx, e.Bin, "vectors", "--stdio")
	cmd.Dir = cwd
	// The engine reads its input while it writes responses; a buffer
	// as stdin lets exec copy it in a goroutine, so neither side blocks.
	cmd.Stdin = &in
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("vectors --stdio: %w (stderr: %s)", err, stderr.String())
	}
	var out []map[string]any
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		v, err := Decode(sc.Bytes())
		if err != nil {
			return nil, fmt.Errorf("vectors --stdio: response %d is not JSON: %w: %q", len(out)+1, err, sc.Bytes())
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("vectors --stdio: response %d is not an object", len(out)+1)
		}
		out = append(out, m)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) != len(requests) {
		return nil, fmt.Errorf("vectors --stdio: %d responses to %d requests (stderr: %s)", len(out), len(requests), stderr.String())
	}
	return out, nil
}

// BuildOracle builds pengoracle from the module at moduleRoot into dir
// and returns its path.
func BuildOracle(ctx context.Context, moduleRoot, dir string) (string, error) {
	bin := filepath.Join(dir, "pengoracle")
	if isWindows() {
		bin += ".exe"
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-tags=pengoracle", "-o", bin, "./internal/tools/pengoracle")
	cmd.Dir = moduleRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build pengoracle: %w\n%s", err, out)
	}
	return bin, nil
}

// ModuleRoot walks up from dir to the directory holding go.mod.
func ModuleRoot(dir string) (string, error) {
	d, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", fmt.Errorf("no go.mod above %s", dir)
		}
		d = parent
	}
}
