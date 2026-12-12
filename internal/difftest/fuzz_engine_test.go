//go:build pengoracle

package difftest

// Shared parts of the validator differential fuzzer (task R-f, layer D):
// the Rust CLI as a long-lived `peng-migrate vectors --stdio` child built
// from this worktree, the Go engine in process through internal/oracle,
// the projection both are compared on, seeds, a dictionary mutator and a
// minimizer. Every identifier starts with "fuzz" so the file can live next
// to the rest of the harness (R-d) in this package.

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	pengoracle "github.com/2kims/peng/internal/oracle"
)

// fuzzLabel is the label every body is checked under.
const fuzzLabel = "m/1_fuzz.up.sql"

// fuzzKinds are the vector kinds every body goes through.
var fuzzKinds = []string{"validator", "directive", "empty"}

// fuzzBOM is a UTF-8 byte order mark.
const fuzzBOM = "\xef\xbb\xbf"

// fuzzVerdict is a projected vectors response: what both engines must
// agree on (ok, the result value, and the error's category, line, what
// and message).
type fuzzVerdict struct {
	OK       bool   `json:"ok"`
	Value    *bool  `json:"value,omitempty"`
	Category string `json:"category,omitempty"`
	Line     int    `json:"line,omitempty"`
	What     string `json:"what,omitempty"`
	Message  string `json:"message,omitempty"`
}

func (v fuzzVerdict) equal(o fuzzVerdict) bool {
	if (v.Value == nil) != (o.Value == nil) || (v.Value != nil && *v.Value != *o.Value) {
		return false
	}
	return v.OK == o.OK && v.Category == o.Category && v.Line == o.Line && v.What == o.What && v.Message == o.Message
}

// expectJSON renders the verdict as a corpus vector "expect" object.
func (v fuzzVerdict) expectJSON(kind string) string {
	m := map[string]any{"ok": v.OK}
	if v.Value != nil {
		m[fuzzValueKey(kind)] = *v.Value
	}
	if !v.OK {
		e := map[string]any{"category": v.Category, "message": v.Message}
		if v.Line != 0 {
			e["line"] = v.Line
		}
		if v.What != "" {
			e["what"] = v.What
		}
		m["error"] = e
	}
	return fuzzMarshal(m)
}

func fuzzValueKey(kind string) string {
	switch kind {
	case "directive":
		return "fk_off"
	case "empty":
		return "empty"
	}
	return ""
}

// fuzzMarshal is json.Marshal without HTML escaping.
func fuzzMarshal(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// fuzzRequest is one vectors request line (without the newline).
func fuzzRequest(id, kind string, body []byte) []byte {
	req := map[string]any{"id": id, "kind": kind, "input_b64": base64.StdEncoding.EncodeToString(body)}
	if kind != "empty" {
		req["label"] = fuzzLabel
	}
	return []byte(fuzzMarshal(req))
}

// fuzzProject projects a response line (JSON as an engine writes it).
func fuzzProject(kind string, line []byte) (fuzzVerdict, error) {
	var r struct {
		OK    *bool           `json:"ok"`
		FKOff *bool           `json:"fk_off"`
		Empty *bool           `json:"empty"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(line, &r); err != nil {
		return fuzzVerdict{}, fmt.Errorf("bad response %q: %w", line, err)
	}
	if r.OK == nil {
		return fuzzVerdict{}, fmt.Errorf("response without \"ok\": %q", line)
	}
	v := fuzzVerdict{OK: *r.OK}
	switch kind {
	case "directive":
		v.Value = r.FKOff
	case "empty":
		v.Value = r.Empty
	}
	if len(r.Error) > 0 {
		var e struct {
			Category string `json:"category"`
			Line     int    `json:"line"`
			What     string `json:"what"`
			Message  string `json:"message"`
		}
		if err := json.Unmarshal(r.Error, &e); err != nil {
			return fuzzVerdict{}, fmt.Errorf("bad error object in %q: %w", line, err)
		}
		v.Category, v.Line, v.What, v.Message = e.Category, e.Line, e.What, e.Message
	}
	return v, nil
}

// fuzzGoVerdict asks the Go engine in process. The response goes through
// encoding/json like pengoracle's output, so invalid UTF-8 in a message
// becomes U+FFFD exactly as on the wire.
func fuzzGoVerdict(kind string, body []byte) (fuzzVerdict, error) {
	resp := pengoracle.Respond(fuzzRequest("go", kind, body))
	line, err := json.Marshal(resp)
	if err != nil {
		return fuzzVerdict{}, err
	}
	return fuzzProject(kind, line)
}

// ── the Rust CLI ─────────────────────────────────────────────────

// fuzzRepoRoot is the module root of this worktree.
func fuzzRepoRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("fuzz: cannot locate the source file")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return "", fmt.Errorf("fuzz: %s is not the module root: %w", root, err)
	}
	return root, nil
}

// fuzzCargo finds cargo on PATH or in ~/.cargo/bin.
func fuzzCargo() (string, error) {
	if p, err := exec.LookPath("cargo"); err == nil {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("fuzz: cargo is not on PATH")
	}
	p := filepath.Join(home, ".cargo", "bin", "cargo")
	if runtime.GOOS == "windows" {
		p += ".exe"
	}
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("fuzz: cargo is not on PATH or at %s", p)
	}
	return p, nil
}

var fuzzBuilds struct {
	mu   sync.Mutex
	done map[bool]fuzzBuilt
}

type fuzzBuilt struct {
	path string
	err  error
}

// fuzzWorkerBinEnv passes the peng-migrate that FuzzValidateDiff built
// to its fuzz worker processes.
const fuzzWorkerBinEnv = "PENG_FUZZ_WORKER_RUST_BIN"

// fuzzIsWorker reports whether this process is a `go test -fuzz` worker.
func fuzzIsWorker() bool {
	f := flag.Lookup("test.fuzzworker")
	return f != nil && f.Value.String() == "true"
}

// fuzzBuildRust builds peng-migrate from this worktree (`cargo build
// --locked -p peng-migrate`; with faults, `--features faults` into
// target/faults as the canary runner does) once per process and returns
// the binary. The only binary taken from the environment is the one a
// fuzz worker's coordinating process built.
func fuzzBuildRust(faults bool) (string, error) {
	fuzzBuilds.mu.Lock()
	defer fuzzBuilds.mu.Unlock()
	if b, ok := fuzzBuilds.done[faults]; ok {
		return b.path, b.err
	}
	var path string
	var err error
	if p := os.Getenv(fuzzWorkerBinEnv); p != "" && !faults && fuzzIsWorker() {
		path = p
	} else {
		path, err = fuzzCargoBuild(faults)
	}
	if fuzzBuilds.done == nil {
		fuzzBuilds.done = map[bool]fuzzBuilt{}
	}
	fuzzBuilds.done[faults] = fuzzBuilt{path, err}
	return path, err
}

func fuzzCargoBuild(faults bool) (string, error) {
	root, err := fuzzRepoRoot()
	if err != nil {
		return "", err
	}
	cargo, err := fuzzCargo()
	if err != nil {
		return "", err
	}
	rs := filepath.Join(root, "rs")
	target := filepath.Join(rs, "target")
	args := []string{"build", "-q", "--locked", "-p", "peng-migrate"}
	if faults {
		target = filepath.Join(target, "faults")
		args = append(args, "--features", "faults", "--target-dir", target)
	}
	cmd := exec.Command(cargo, args...)
	cmd.Dir = rs
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k != "CARGO_TARGET_DIR" && k != "CARGO_BUILD_TARGET_DIR" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("fuzz: cargo %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	bin := filepath.Join(target, "debug", "peng-migrate")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if _, err := os.Stat(bin); err != nil {
		return "", fmt.Errorf("fuzz: cargo built no %s: %w", bin, err)
	}
	return bin, nil
}

// fuzzRustCLI is a long-lived `peng-migrate vectors --stdio`.
type fuzzRustCLI struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	stderr fuzzLockedBuffer
	n      int
}

// fuzzLockedBuffer collects the child's stderr; exec's copying goroutine
// writes it while error paths read it.
type fuzzLockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *fuzzLockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *fuzzLockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startFuzzRustCLI starts bin with the environment minus PENG_FAULT, plus
// env.
func startFuzzRustCLI(bin string, env ...string) (*fuzzRustCLI, error) {
	c := &fuzzRustCLI{cmd: exec.Command(bin, "vectors", "--stdio")}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PENG_FAULT=") {
			c.cmd.Env = append(c.cmd.Env, kv)
		}
	}
	c.cmd.Env = append(c.cmd.Env, env...)
	c.cmd.Stderr = &c.stderr
	in, err := c.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.cmd.Start(); err != nil {
		return nil, fmt.Errorf("fuzz: start %s: %w", bin, err)
	}
	c.in, c.out = in, bufio.NewReaderSize(out, 1<<16)
	return c, nil
}

// verdict asks the Rust CLI.
func (c *fuzzRustCLI) verdict(kind string, body []byte) (fuzzVerdict, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	id := fmt.Sprintf("r%d", c.n)
	req := append(fuzzRequest(id, kind, body), '\n')
	if _, err := c.in.Write(req); err != nil {
		return fuzzVerdict{}, fmt.Errorf("fuzz: write to peng-migrate: %w (stderr: %s)", err, c.stderr.String())
	}
	line, err := c.out.ReadBytes('\n')
	if err != nil {
		return fuzzVerdict{}, fmt.Errorf("fuzz: read from peng-migrate after %s: %w (stderr: %s)", req, err, c.stderr.String())
	}
	var echo struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(line, &echo) != nil || echo.ID != id {
		return fuzzVerdict{}, fmt.Errorf("fuzz: peng-migrate answered %q to request %s", line, req)
	}
	return fuzzProject(kind, line)
}

// close ends the child (EOF on stdin) and waits for it.
func (c *fuzzRustCLI) close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.in.Close()
	return c.cmd.Wait()
}

// fuzzStartRust builds peng-migrate (with faults when env names one) and
// starts it, failing the test (never skipping) when either fails.
func fuzzStartRust(tb testing.TB, faults bool, env ...string) *fuzzRustCLI {
	tb.Helper()
	bin, err := fuzzBuildRust(faults)
	if err != nil {
		tb.Fatal(err)
	}
	c, err := startFuzzRustCLI(bin, env...)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = c.close() })
	return c
}

// ── comparing ────────────────────────────────────────────────────

// fuzzDiff is one kind on which the engines disagree.
type fuzzDiff struct {
	Kind     string
	Go, Rust fuzzVerdict
}

// fuzzCompare runs body through every kind in both engines. A Rust
// response with category internal is a difference even if Go agrees.
func fuzzCompare(c *fuzzRustCLI, body []byte) ([]fuzzDiff, error) {
	var diffs []fuzzDiff
	for _, kind := range fuzzKinds {
		g, err := fuzzGoVerdict(kind, body)
		if err != nil {
			return nil, err
		}
		r, err := c.verdict(kind, body)
		if err != nil {
			return nil, err
		}
		if !g.equal(r) || r.Category == "internal" {
			diffs = append(diffs, fuzzDiff{kind, g, r})
		}
	}
	return diffs, nil
}

// fuzzReport describes a differing body: the input, then per differing
// kind a FUZZ-VECTOR line in the corpus vector format (Go's response as
// the expectation, for the coordinator to promote) and Rust's response.
func fuzzReport(body []byte, diffs []fuzzDiff) string {
	h := fnv.New64a()
	_, _ = h.Write(body)
	b64 := base64.StdEncoding.EncodeToString(body)
	var s strings.Builder
	fmt.Fprintf(&s, "input %q (base64 %s)\n", body, b64)
	for _, d := range diffs {
		req := map[string]any{"input_b64": b64}
		if d.Kind != "empty" {
			req["label"] = fuzzLabel
		}
		fmt.Fprintf(&s, "FUZZ-VECTOR {\"kind\":%q,\"case\":{\"id\":\"fuzz-%016x\",\"platform\":\"any\",\"request\":%s,\"expect\":%s}}\n",
			d.Kind, h.Sum64(), fuzzMarshal(req), d.Go.expectJSON(d.Kind))
		fmt.Fprintf(&s, "  rust: %s\n", d.Rust.expectJSON(d.Kind))
	}
	return s.String()
}

// fuzzMinimize removes chunks of body, halving the chunk size down to one
// byte, while the engines still disagree.
func fuzzMinimize(c *fuzzRustCLI, body []byte) ([]byte, error) {
	best := slices.Clone(body)
	for size := max(len(best)/2, 1); size >= 1; size /= 2 {
		for i := 0; i+size <= len(best); {
			cand := slices.Concat(best[:i], best[i+size:])
			diffs, err := fuzzCompare(c, cand)
			if err != nil {
				return nil, err
			}
			if len(diffs) > 0 {
				best = cand
				continue
			}
			i++
		}
	}
	return best, nil
}

// ── seeds ────────────────────────────────────────────────────────

// fuzzBuiltinSeeds are seeds that do not depend on the corpus.
var fuzzBuiltinSeeds = []string{
	"",
	"SELECT 1;",
	"COMMIT;",
	"BEGIN;\nCREATE TABLE t(x);\nCOMMIT;",
	"CREATE TABLE t(x);\nVACUUM;",
	"ATTACH 'x.db' AS x;",
	"PRAGMA foreign_keys = OFF;",
	"PRAGMA main.journal_mode = WAL;",
	"PRAGMA \"synchronous\"(0);",
	"PRAGMA defer_foreign_keys = ON;",
	"PRAGMA defer_foreign_keys = 0;",
	"CREATE TEMP TRIGGER tr AFTER INSERT ON t BEGIN SELECT CASE WHEN 1 THEN 2 END; END;\nEND;",
	"CREATE TRIGGER tr AFTER INSERT ON t BEGIN UPDATE t SET end = 1; SELECT t.end; END;",
	"SELECT 'it''s', \"a\"\"b\", `c`, [d], x'00';",
	"-- peng:foreign_keys off\nCREATE TABLE t(x);",
	"\n\n--PENG:FOREIGN_KEYS   on\n-- peng:foreign_keys off\n",
	"-- peng:foreign_keys maybe\n",
	"-- only a comment\n\n   \t\n",
	"/* block */",
	"SELECT 1; /* unterminated",
	"SELECT 'unterminated",
	"SELECT x'00",
	"SAVEPOINT a; RELEASE a; ROLLBACK;",
	"\f\vDETACH x;\r\n",
	"SELECT ?1, :x, @y, $z, 1.5e3;",
	// Letters whose Go case mapping is ASCII: ı and ſ upper-case to I
	// and S, İ and the Kelvin sign lower-case to i and k.
	"comm\u0131t;\n\u017favepoint a;",
	"PRAGMA fore\u0130gn_keys = 0;\nPRAGMA \u212aocking_mode;",
	// BOMs, Unicode spaces (trimmed by strings.TrimSpace), NEL.
	"\ufeff-- peng:foreign_keys off\n\ufeffCOMMIT;\n\u00a0\n\u0085--x\n",
	"CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT CASE end.x WHEN 1 THEN t.end END; END; END\xff;",
}

// fuzzSeeds returns the bodies of the corpus vectors of kinds validator,
// directive and empty (corpus/vectors/<kind>/*.json) plus the built-in
// seeds. Once the corpus has vectors, each of the three kinds must have
// some.
func fuzzSeeds(tb testing.TB) [][]byte {
	tb.Helper()
	root, err := fuzzRepoRoot()
	if err != nil {
		tb.Fatal(err)
	}
	var seeds [][]byte
	vectors := filepath.Join(root, "corpus", "vectors")
	if _, err := os.Stat(vectors); err == nil {
		for _, kind := range fuzzKinds {
			files, err := filepath.Glob(filepath.Join(vectors, kind, "*.json"))
			if err != nil {
				tb.Fatal(err)
			}
			if len(files) == 0 {
				tb.Fatalf("fuzz: no %s vectors in %s", kind, vectors)
			}
			for _, f := range files {
				bodies, err := fuzzVectorBodies(f)
				if err != nil {
					tb.Fatal(err)
				}
				seeds = append(seeds, bodies...)
			}
		}
	} else {
		tb.Logf("fuzz: %s does not exist yet; using the built-in seeds only", vectors)
	}
	for _, s := range fuzzBuiltinSeeds {
		seeds = append(seeds, []byte(s))
	}
	return seeds
}

// fuzzVectorBodies reads the request bodies of one vector file.
func fuzzVectorBodies(path string) ([][]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file struct {
		Cases []struct {
			ID      string `json:"id"`
			Request struct {
				InputB64 *string `json:"input_b64"`
			} `json:"request"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		return nil, fmt.Errorf("fuzz: %s: %w", path, err)
	}
	var out [][]byte
	for _, c := range file.Cases {
		if c.Request.InputB64 == nil {
			return nil, fmt.Errorf("fuzz: %s: case %s has no input_b64", path, c.ID)
		}
		body, err := base64.StdEncoding.DecodeString(*c.Request.InputB64)
		if err != nil {
			return nil, fmt.Errorf("fuzz: %s: case %s: %w", path, c.ID, err)
		}
		out = append(out, body)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("fuzz: %s has no cases", path)
	}
	return out, nil
}

// ── the dictionary mutator ───────────────────────────────────────

// fuzzDictionary is the dangerous alphabet (the same as the Rust token
// soup's): keywords, PRAGMA names and values, trigger and CASE fragments,
// quotes, brackets, blob prefixes, comments, BOMs, whitespace bytes,
// Unicode spaces, letters whose Go case mapping is ASCII, invalid UTF-8.
var fuzzDictionary = []string{
	"BEGIN", "COMMIT", "END", "ROLLBACK", "SAVEPOINT", "RELEASE", "VACUUM",
	"ATTACH", "DETACH", "PRAGMA", "CASE", "WHEN", "THEN", "CREATE", "TEMP",
	"TEMPORARY", "TRIGGER", "TRANSACTION", "begin", "commit", "end",
	"pragma", "case", "CREATE TEMP TRIGGER tr AFTER INSERT ON t BEGIN ",
	"foreign_keys", "journal_mode", "synchronous", "locking_mode",
	"temp_store", "legacy_alter_table", "auto_vacuum", "page_size",
	"writable_schema", "defer_foreign_keys", "main.", "on", "off", "yes",
	"-- peng:foreign_keys off", "peng:foreign_keys", "=", "(", ")",
	";", ";", ".", ",", "'", "\"", "`", "[", "]", "x'", "X'", "--", "/*",
	"*/", " ", "\n", "\t", "\r", "\f", "\v", fuzzBOM, "\u0085", "\u00a0",
	"\u2028", "\u3000", "\u0131", "\u017f", "\u0130", "\u212a", "\u00df",
	"\xff", "\x80", "\xc3", "\xef\xbb", "\xed\xa0\x80", "?", ":x", "1",
	"1.5",
}

// fuzzMutator derives inputs from seeds with a fixed-seed PRNG, so a run
// with the same seeds and budget is reproducible.
type fuzzMutator struct {
	rng   *rand.Rand
	seeds [][]byte
	dict  []string
}

func newFuzzMutator(seed uint64, seeds [][]byte, dict []string) *fuzzMutator {
	return &fuzzMutator{rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), seeds: seeds, dict: dict}
}

// next returns a seed with one to four mutations.
func (m *fuzzMutator) next() []byte {
	b := slices.Clone(m.seeds[m.rng.IntN(len(m.seeds))])
	for n := 1 + m.rng.IntN(4); n > 0; n-- {
		b = m.mutate(b)
	}
	if len(b) > 4096 {
		b = b[:4096]
	}
	return b
}

func (m *fuzzMutator) pos(b []byte) int { return m.rng.IntN(len(b) + 1) }

func (m *fuzzMutator) mutate(b []byte) []byte {
	switch op := m.rng.IntN(10); {
	case op < 4: // insert a dictionary token
		i := m.pos(b)
		return slices.Concat(b[:i], []byte(m.dict[m.rng.IntN(len(m.dict))]), b[i:])
	case op < 5 && len(b) > 0: // overwrite with a dictionary token
		i := m.rng.IntN(len(b))
		tok := m.dict[m.rng.IntN(len(m.dict))]
		return slices.Concat(b[:i], []byte(tok), b[min(i+len(tok), len(b)):])
	case op < 6 && len(b) > 0: // delete a range
		i := m.rng.IntN(len(b))
		j := min(len(b), i+1+m.rng.IntN(8))
		return slices.Concat(b[:i], b[j:])
	case op < 7 && len(b) > 0: // replace a byte
		b[m.rng.IntN(len(b))] = byte(m.rng.IntN(256))
		return b
	case op < 8 && len(b) > 0: // flip the case of a byte
		b[m.rng.IntN(len(b))] ^= 0x20
		return b
	default: // splice a chunk of another seed
		o := m.seeds[m.rng.IntN(len(m.seeds))]
		if len(o) == 0 {
			return b
		}
		i := m.rng.IntN(len(o))
		j := min(len(o), i+1+m.rng.IntN(32))
		k := m.pos(b)
		return slices.Concat(b[:k], o[i:j], b[k:])
	}
}

// fuzzRunResult is the outcome of a fixed-budget mutation run.
type fuzzRunResult struct {
	Input []byte     // the first differing input, nil if none
	Diffs []fuzzDiff // its differences
	Execs int        // executions until it (or the whole budget)
}

// fuzzRun runs every seed and then mutated inputs until budget executions
// or the first difference.
func fuzzRun(c *fuzzRustCLI, seeds [][]byte, budget int, seed uint64) (fuzzRunResult, error) {
	m := newFuzzMutator(seed, seeds, fuzzDictionary)
	for n := 1; n <= budget; n++ {
		var in []byte
		if n <= len(seeds) {
			in = seeds[n-1]
		} else {
			in = m.next()
		}
		diffs, err := fuzzCompare(c, in)
		if err != nil {
			return fuzzRunResult{}, err
		}
		if len(diffs) > 0 {
			return fuzzRunResult{Input: in, Diffs: diffs, Execs: n}, nil
		}
	}
	return fuzzRunResult{Execs: budget}, nil
}
