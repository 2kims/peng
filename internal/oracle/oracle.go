//go:build pengoracle

// Package oracle is pengoracle, the Go reference engine of the Rust
// port: it implements the command line, output envelope, errors and
// vectors of docs/rust-compat-contract.md (sections 1, 2, 4 and 7) on
// top of the real Go engine (sqlite.Provider and the engine's pure
// functions), in process. It is test infrastructure: the conformance
// runners (internal/corpus, rs/peng-conformance) and the differential
// harness drive Go and Rust through this one interface.
//
// The API is Run (the CLI), RunContext (the same with a caller's
// context, for cancellation), Classify (Go engine error to contract
// error object), Respond (one vectors request) and the small JSON
// Schema validator (CompileSchema). Everything is built only with the
// pengoracle tag, which exposes the engine's unexported pure functions.
package oracle

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

// Exit statuses (contract section 1).
const (
	ExitOK    = 0
	ExitFail  = 1
	ExitUsage = 2
)

// Run is the pengoracle command line: it runs one command, writes its
// JSON result (or the vectors responses) to stdout and returns the exit
// status. A stop signal (StopSignals) cancels the operation.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals()...)
	defer stop()
	return RunContext(ctx, args, stdin, stdout, stderr)
}

// stopSignals is StopSignals without those ignored when the process
// started: SIGHUP under `nohup`, SIGINT for a job a non-interactive shell
// starts in the background. signal.Notify would un-ignore them.
func stopSignals() []os.Signal {
	var out []os.Signal
	for _, s := range StopSignals {
		if !signal.Ignored(s) {
			out = append(out, s)
		}
	}
	return out
}

// StopSignals cancel a running operation gracefully (contract section 1):
// SIGINT, SIGTERM and SIGHUP (each unless ignored at start). syscall defines all three on every
// platform; on Windows, os.Interrupt is Ctrl-C and Ctrl-Break and SIGTERM
// is closing the console, logoff and shutdown.
var StopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// RunContext is Run with the caller's context: cancelling it cancels
// the running operation (category "cancelled", or "lock" with
// cancelled: true while waiting for the lock).
func RunContext(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "vectors" {
		if len(args) != 2 || args[1] != "--stdio" {
			return emit(stdout, stderr, failure("vectors", usageError("usage: pengoracle vectors --stdio")))
		}
		if err := ServeVectors(stdin, stdout); err != nil {
			fmt.Fprintln(stderr, "pengoracle:", err)
			return ExitFail
		}
		return ExitOK
	}
	return emit(stdout, stderr, command(ctx, args))
}

// emit writes one result object and returns its exit status.
func emit(stdout, stderr io.Writer, r result) int {
	if err := writeLine(stdout, r.obj); err != nil {
		fmt.Fprintln(stderr, "pengoracle:", err)
		return ExitFail
	}
	return r.exit
}

// writeLine writes v as one line of JSON, HTML characters unescaped.
func writeLine(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// result is a command's JSON object and exit status.
type result struct {
	obj  map[string]any
	exit int
}

func envelope(cmd string, e *Error) map[string]any {
	m := map[string]any{"schema": 1, "command": cmd, "ok": e == nil}
	if e != nil {
		m["error"] = *e
	}
	return m
}

func failure(cmd string, e Error) result {
	exit := ExitFail
	if e.Category == CatUsage {
		exit = ExitUsage
	}
	return result{envelope(cmd, &e), exit}
}

func success(cmd string, fields map[string]any) result {
	m := envelope(cmd, nil)
	for k, v := range fields {
		m[k] = v
	}
	return result{m, ExitOK}
}

// commandFlags lists each command's flags and which are required.
var commandFlags = map[string]struct{ allowed, required []string }{
	"up":            {[]string{"dsn", "dir", "base-dir", "out-of-order", "lock-timeout-ms", "require-dir", "newer", "checksum-changed", "atomic", "dev", "require-order"}, []string{"dsn", "dir"}},
	"down":          {[]string{"dsn", "dir", "base-dir", "lock-timeout-ms", "require-order"}, []string{"dsn", "dir"}},
	"adopt":         {[]string{"dsn", "dir", "base-dir", "from-user-version", "through", "lock-timeout-ms"}, []string{"dsn", "dir"}},
	"status":        {[]string{"dsn", "dir", "base-dir", "require-dir", "require-order"}, []string{"dsn", "dir"}},
	"drift":         {[]string{"dsn", "dir", "base-dir", "exit-code", "require-order"}, []string{"dsn", "dir"}},
	"validate":      {[]string{"label", "file"}, []string{"label", "file"}},
	"normalize-dsn": {[]string{"dsn", "base-dir"}, []string{"dsn"}},
	"version":       {nil, nil},
}

// switchFlags take no value (contract section 1): present means on.
var switchFlags = map[string]bool{"from-user-version": true, "require-dir": true, "atomic": true, "exit-code": true, "dev": true, "require-order": true}

// parseFlags reads "--name value" and "--name=value" pairs, and switches.
func parseFlags(cmd string, args []string) (map[string]string, *Error) {
	spec := commandFlags[cmd]
	allowed := map[string]bool{}
	for _, f := range spec.allowed {
		allowed[f] = true
	}
	flags := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, ok := strings.CutPrefix(a, "--")
		if !ok || name == "" {
			return nil, ptr(usageError("%s: unexpected argument %q", cmd, a))
		}
		var value string
		n, v, hasEq := strings.Cut(name, "=")
		switch {
		case hasEq && switchFlags[n]:
			return nil, ptr(usageError("%s: flag --%s takes no value", cmd, n))
		case hasEq:
			name, value = n, v
		case switchFlags[name]:
			// A switch: present, no value.
		default:
			if i+1 >= len(args) {
				return nil, ptr(usageError("%s: flag --%s needs a value", cmd, name))
			}
			i++
			value = args[i]
		}
		if !allowed[name] {
			return nil, ptr(usageError("%s: unknown flag --%s", cmd, name))
		}
		if _, dup := flags[name]; dup {
			return nil, ptr(usageError("%s: flag --%s given twice", cmd, name))
		}
		flags[name] = value
	}
	for _, f := range spec.required {
		// An empty --dsn reaches the engine ("peng/sqlite: empty DSN") and
		// an empty --label is a label; an empty --dir or --file is a usage
		// error (contract 1).
		if v, ok := flags[f]; !ok || (v == "" && f != "dsn" && f != "label") {
			return nil, ptr(usageError("%s: missing required flag --%s", cmd, f))
		}
	}
	return flags, nil
}

func command(ctx context.Context, args []string) result {
	if len(args) == 0 {
		return failure("", usageError("usage: pengoracle <up|down|adopt|status|drift|validate|normalize-dsn|version|vectors> [flags]"))
	}
	cmd := args[0]
	if _, ok := commandFlags[cmd]; !ok {
		// command echoes the first argument even when it is not a
		// known command (contract section 1).
		return failure(cmd, usageError("unknown command %q", cmd))
	}
	flags, err := parseFlags(cmd, args[1:])
	if err != nil {
		return failure(cmd, *err)
	}
	switch cmd {
	case "version":
		return versionCmd(ctx)
	case "validate":
		return validateCmd(flags)
	case "normalize-dsn":
		dsn, err := sqlite.NormalizeDSN(flags["dsn"], flags["base-dir"])
		if err != nil {
			return failure(cmd, Classify(err))
		}
		return success(cmd, map[string]any{"dsn": dsn})
	}

	var opts []sqlite.Option
	if v, ok := flags["out-of-order"]; ok {
		switch v {
		case "error":
			opts = append(opts, sqlite.WithOutOfOrder(peng.OutOfOrderError))
		case "warn":
			opts = append(opts, sqlite.WithOutOfOrder(peng.OutOfOrderWarn))
		default:
			return failure(cmd, usageError("%s: --out-of-order must be error or warn, not %q", cmd, v))
		}
	}
	for _, g := range []struct {
		flag string
		opt  func(sqlite.Policy) sqlite.Option
	}{{"newer", sqlite.WithNewer}, {"checksum-changed", sqlite.WithChecksumChanged}} {
		if v, ok := flags[g.flag]; ok {
			switch v {
			case "error":
				opts = append(opts, g.opt(sqlite.PolicyError))
			case "warn":
				opts = append(opts, g.opt(sqlite.PolicyWarn))
			default:
				return failure(cmd, usageError("%s: --%s must be error or warn, not %q", cmd, g.flag, v))
			}
		}
	}
	if _, ok := flags["require-dir"]; ok {
		opts = append(opts, sqlite.WithRequireMigrations())
	}
	if _, ok := flags["atomic"]; ok {
		opts = append(opts, sqlite.WithAtomic())
	}
	lockTimeout := time.Duration(-1)
	if v, ok := flags["lock-timeout-ms"]; ok {
		ms, err := strconv.ParseUint(v, 10, 31)
		if err != nil {
			return failure(cmd, usageError("%s: --lock-timeout-ms must be a non-negative integer, not %q", cmd, v))
		}
		lockTimeout = time.Duration(ms) * time.Millisecond
	}
	switch cmd {
	case "up":
		return upCmd(ctx, flags, lockTimeout, opts)
	case "down":
		return downCmd(ctx, flags, lockTimeout)
	case "adopt":
		return adoptCmd(ctx, flags, lockTimeout)
	case "status":
		return statusCmd(ctx, flags, opts)
	default:
		return driftCmd(ctx, flags)
	}
}

// provider builds the Go engine's Provider for the command's flags, as
// cli/provider_sqlite.go does. The DSN is normalized against --base-dir
// first (the Go engine would resolve it against the working directory).
func provider(flags map[string]string, opts ...sqlite.Option) (*sqlite.Provider, error) {
	dsn, err := sqlite.NormalizeDSN(flags["dsn"], flags["base-dir"])
	if err != nil {
		return nil, err
	}
	_, requireOrder := flags["require-order"]
	return sqlite.NewProvider(peng.Config{Dialect: peng.DialectSQLite, MigrationsDir: flags["dir"], RequireOrder: requireOrder}, dsn, opts...)
}

// waitForLock bounds the wait for the cross-process lock: it takes the
// lock (sqlite.AcquireLock, as Provider.withWriteLock does) with the
// timeout and releases it again, so the Provider's own acquisition right
// after finds it free. A failure is wrapped as provider.go:212 wraps it.
// The Provider cannot take a lock-only deadline itself: a context
// deadline would also bound the migrations.
func waitForLock(ctx context.Context, p *sqlite.Provider, timeout time.Duration) error {
	if timeout < 0 {
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	l, err := sqlite.AcquireLock(lctx, p.Path())
	if err != nil {
		return fmt.Errorf("acquire lock: %w", err)
	}
	return l.Release()
}

// requireMigrations is sqlite.WithRequireMigrations' check
// (Provider.checkRequired), which the oracle runs before waitForLock.
func requireMigrations(dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return &sqlite.MigrationsRequiredError{Dir: dir, Missing: true}
	}
	all, err := peng.CollectMigrations(dir)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return &sqlite.MigrationsRequiredError{Dir: dir}
	}
	return nil
}

type migrationID struct {
	Version string `json:"version"`
	Name    string `json:"name"`
}

func upCmd(ctx context.Context, flags map[string]string, lockTimeout time.Duration, opts []sqlite.Option) result {
	applied := []migrationID{}
	var warnings []Error
	done := func(err error) result {
		r := success("up", map[string]any{"applied": applied})
		if err != nil {
			e := Classify(err)
			r = failure("up", e)
			r.obj["applied"] = applied
		}
		if len(warnings) > 0 {
			r.obj["warnings"] = warnings
		}
		return r
	}
	opts = append(opts, sqlite.WithWarnFunc(func(w error) { warnings = append(warnings, Classify(w)) }))
	p, err := provider(flags, opts...)
	if err != nil {
		return done(err)
	}
	defer p.Close()
	// --require-dir fails before the lock is taken or anything is
	// created (contract 5.3 step 0), so it is checked before the bounded
	// lock wait, as Provider.Up checks it before its own lock.
	if _, ok := flags["require-dir"]; ok {
		if err := requireMigrations(flags["dir"]); err != nil {
			return done(err)
		}
	}
	if err := waitForLock(ctx, p, lockTimeout); err != nil {
		return done(err)
	}
	apply := p.Up
	if _, ok := flags["dev"]; ok {
		apply = p.UpUnordered
	}
	ms, err := apply(ctx)
	for _, m := range ms {
		applied = append(applied, migrationID{m.Version, m.Name})
	}
	return done(err)
}

func downCmd(ctx context.Context, flags map[string]string, lockTimeout time.Duration) result {
	var reverted *migrationID
	done := func(err error) result {
		r := success("down", map[string]any{"reverted": reverted})
		if err != nil {
			r = failure("down", Classify(err))
			r.obj["reverted"] = reverted
		}
		return r
	}
	p, err := provider(flags)
	if err != nil {
		return done(err)
	}
	defer p.Close()
	if err := waitForLock(ctx, p, lockTimeout); err != nil {
		return done(err)
	}
	m, err := p.Down(ctx)
	if m != nil {
		reverted = &migrationID{m.Version, m.Name}
	}
	return done(err)
}

// adoptCmd runs `adopt` (contract 5.11): exactly one of
// --from-user-version and --through, whose value is a migration version
// (one or more ASCII digits).
func adoptCmd(ctx context.Context, flags map[string]string, lockTimeout time.Duration) result {
	_, fromUV := flags["from-user-version"]
	through, hasThrough := flags["through"]
	switch {
	case fromUV && hasThrough:
		return failure("adopt", usageError("adopt: --from-user-version and --through cannot be used together"))
	case !fromUV && !hasThrough:
		return failure("adopt", usageError("adopt: give --from-user-version or --through <version>"))
	}
	opts := sqlite.AdoptOptions{FromUserVersion: fromUV}
	if hasThrough {
		if through == "" || strings.Trim(through, "0123456789") != "" {
			return failure("adopt", usageError("adopt: --through must be a migration version (one or more ASCII digits), not %q", through))
		}
		opts.Through = through
	}
	adopted := []migrationID{}
	done := func(err error) result {
		r := success("adopt", map[string]any{"adopted": adopted})
		if err != nil {
			r = failure("adopt", Classify(err))
			r.obj["adopted"] = adopted
		}
		return r
	}
	p, err := provider(flags)
	if err != nil {
		return done(err)
	}
	defer p.Close()
	// Bound the lock wait only when Adopt will take the lock: on a
	// missing or empty file it takes none and creates nothing.
	if fi, err := os.Stat(p.Path()); err == nil && fi.Size() > 0 {
		if err := waitForLock(ctx, p, lockTimeout); err != nil {
			return done(err)
		}
	}
	ms, err := p.Adopt(ctx, opts)
	for _, m := range ms {
		adopted = append(adopted, migrationID{m.Version, m.Name})
	}
	return done(err)
}

// statusEntry is one status row (contract section 2).
type statusEntry struct {
	Version         string `json:"version"`
	Name            string `json:"name"`
	Applied         bool   `json:"applied"`
	AppliedAt       string `json:"applied_at,omitempty"`
	DurationMs      int64  `json:"duration_ms,omitempty"`
	ChecksumChanged bool   `json:"checksum_changed,omitempty"`
	OutOfOrder      bool   `json:"out_of_order,omitempty"`
	Unordered       bool   `json:"unordered,omitempty"`
	AppliedChecksum string `json:"applied_checksum"`
	CurrentChecksum string `json:"current_checksum"`
}

func statusCmd(ctx context.Context, flags map[string]string, opts []sqlite.Option) result {
	p, err := provider(flags, opts...)
	if err != nil {
		return failure("status", Classify(err))
	}
	defer p.Close()
	ss, err := p.Status(ctx)
	if err != nil {
		return failure("status", Classify(err))
	}
	out := make([]statusEntry, len(ss))
	for i, s := range ss {
		e := statusEntry{
			Version:         s.Migration.Version,
			Name:            s.Migration.Name,
			Applied:         s.Applied,
			ChecksumChanged: s.ChecksumChanged,
			OutOfOrder:      s.OutOfOrder,
			Unordered:       s.Unordered,
			AppliedChecksum: s.AppliedChecksum,
			CurrentChecksum: s.CurrentChecksum,
		}
		if s.Applied {
			// AppliedAt is ParseAppliedAt's value, already UTC.
			e.AppliedAt = s.AppliedAt.Format(time.RFC3339Nano)
			e.DurationMs = s.DurationMs
		}
		out[i] = e
	}
	return success("status", map[string]any{"migrations": out})
}

type driftIssue struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Name    string `json:"name"`
	Detail  string `json:"detail"`
}

func driftCmd(ctx context.Context, flags map[string]string) result {
	p, err := provider(flags)
	if err != nil {
		return failure("drift", Classify(err))
	}
	defer p.Close()
	rep, err := p.Drift(ctx)
	if err != nil {
		return failure("drift", Classify(err))
	}
	if _, ok := flags["exit-code"]; ok {
		if err := sqlite.DriftReportError(rep); err != nil {
			return failure("drift", Classify(err))
		}
	}
	issues := driftIssues(rep.Issues)
	return success("drift", map[string]any{"issues": issues, "count": len(issues)})
}

func driftIssues(in []peng.DriftIssue) []driftIssue {
	issues := make([]driftIssue, len(in))
	for i, x := range in {
		issues[i] = driftIssue{x.Kind.String(), x.Version, x.Name, x.Detail}
	}
	return issues
}

func validateCmd(flags map[string]string) result {
	body, err := os.ReadFile(flags["file"])
	if err != nil {
		// The contract has no message for this; it is the form
		// peng.CollectMigrations uses for an unreadable file
		// (collect.go:91).
		return failure("validate", Error{Category: CatMigrationsDir, Message: fmt.Sprintf("read %s: %v", flags["file"], err), Path: flags["file"]})
	}
	if err := sqlite.ValidateMigrationSQL(flags["label"], string(body)); err != nil {
		return failure("validate", classifyLabeled(err, flags["label"]))
	}
	return success("validate", nil)
}

// EngineVersion is the oracle's engine_version: the main module's
// version from the build info, or "dev".
func EngineVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

// versionCmd reports the driver's SQLite, as internal/tools/sqliteinfo
// does.
func versionCmd(ctx context.Context) result {
	fail := func(err error) result {
		return failure("version", Error{Category: CatInternal, Message: err.Error()})
	}
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	var ver string
	if err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver); err != nil {
		return fail(err)
	}
	rows, err := db.QueryContext(ctx, "PRAGMA compile_options")
	if err != nil {
		return fail(err)
	}
	defer rows.Close()
	opts := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return fail(err)
		}
		opts = append(opts, s)
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return success("version", map[string]any{
		"engine":          "go",
		"engine_version":  EngineVersion(),
		"sqlite_version":  ver,
		"compile_options": opts,
	})
}
