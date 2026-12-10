package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	// Pure-Go SQLite driver (no cgo): peng's release binaries and the
	// seed-runner are built with CGO_ENABLED=0.
	_ "modernc.org/sqlite"
)

// DriverName is the database/sql driver name registered by
// modernc.org/sqlite.
const DriverName = "sqlite"

// BusyTimeout is how long a connection waits on a locked database
// before returning SQLITE_BUSY.
const BusyTimeout = 5 * time.Second

// ErrDatabaseNotFound is returned by Open when create is false and
// the database file does not exist. Opening a missing file in
// read-write mode would otherwise silently create an empty database
// at a wrong path.
var ErrDatabaseNotFound = errors.New("peng/sqlite: database file does not exist")

// NormalizeDSN turns a user-supplied SQLite DSN into peng's canonical
// form:
//
//	file:/abs/path/to.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate
//
// Accepted inputs: sqlite:<path>, sqlite://<path>, sqlite3:<path>,
// file:<path>, file://<path> (each optionally followed by ?params),
// or a bare path. A file: path is a SQLite URI and is percent-decoded;
// other forms are taken literally. A '?' always starts the parameters.
// NormalizeDSN is idempotent: normalizing its own output returns it
// unchanged, so a normalized DSN can be passed between processes
// (for example to `peng serve --live-dsn`) safely. A relative path is resolved against baseDir (the
// project root; "" means the current directory), so every process
// (CLI, `peng serve`, the seed-runner) opens the same file no matter
// where it was started.
//
// In-memory databases are rejected: each pooled connection would see
// a different empty database and there is no file to lock. A "mode"
// parameter is dropped; Open sets it. Other parameters are kept, and
// the defaults above are added only when the caller didn't set them.
func NormalizeDSN(dsn, baseDir string) (string, error) {
	raw := strings.TrimSpace(dsn)
	if raw == "" {
		return "", fmt.Errorf("peng/sqlite: empty DSN")
	}
	path, query := raw, ""
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		path, query = raw[:i], raw[i+1:]
	}
	lower := strings.ToLower(path)
	for _, scheme := range []string{"sqlite3://", "sqlite://", "sqlite3:", "sqlite:", "file://", "file:"} {
		if strings.HasPrefix(lower, scheme) {
			path = path[len(scheme):]
			if strings.HasPrefix(scheme, "file:") {
				// file: DSNs are SQLite URIs, whose paths are
				// percent-encoded. Decoding them makes NormalizeDSN
				// idempotent: its own output round-trips unchanged.
				decoded, err := url.PathUnescape(path)
				if err != nil {
					return "", fmt.Errorf("peng/sqlite: decode file: URI path %q: %w", path, err)
				}
				path = decoded
			}
			break
		}
	}
	if path == "" {
		return "", fmt.Errorf("peng/sqlite: DSN %q has no database path", dsn)
	}
	if path == ":memory:" || strings.HasPrefix(path, ":memory:") {
		return "", fmt.Errorf("peng/sqlite: in-memory databases are not supported (each connection would get its own empty database); use a file path")
	}
	params, err := url.ParseQuery(query)
	if err != nil {
		return "", fmt.Errorf("peng/sqlite: parse DSN parameters: %w", err)
	}
	if strings.EqualFold(params.Get("mode"), "memory") || strings.EqualFold(params.Get("vfs"), "memdb") {
		return "", fmt.Errorf("peng/sqlite: in-memory databases are not supported; use a file path")
	}
	params.Del("mode")

	if !filepath.IsAbs(path) {
		if baseDir == "" {
			if baseDir, err = os.Getwd(); err != nil {
				return "", err
			}
		}
		path = filepath.Join(baseDir, path)
	}
	path = filepath.Clean(path)
	// Resolve symlinks in the directory part so the lock sidecar and
	// the database agree on one canonical location. The file itself
	// may not exist yet.
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		path = filepath.Join(dir, filepath.Base(path))
	}

	if !hasPragma(params, "busy_timeout") {
		params.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", BusyTimeout.Milliseconds()))
	}
	if !hasPragma(params, "foreign_keys") {
		params.Add("_pragma", "foreign_keys(1)")
	}
	if params.Get("_txlock") == "" {
		params.Set("_txlock", "immediate")
	}
	return "file:" + escapePath(filepath.ToSlash(path)) + "?" + params.Encode(), nil
}

func hasPragma(params url.Values, name string) bool {
	for _, v := range params["_pragma"] {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(v)), name) {
			return true
		}
	}
	return false
}

// escapePath percent-encodes the characters SQLite's URI parser
// treats specially in the path component.
func escapePath(p string) string {
	r := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")
	return r.Replace(p)
}

// Path returns the absolute database file path of a DSN produced by
// NormalizeDSN.
func Path(normalized string) (string, error) {
	if !strings.HasPrefix(normalized, "file:") {
		return "", fmt.Errorf("peng/sqlite: DSN is not normalized (want file:...): %q", normalized)
	}
	p := strings.TrimPrefix(normalized, "file:")
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	decoded, err := url.PathUnescape(p)
	if err != nil {
		return "", fmt.Errorf("peng/sqlite: decode path: %w", err)
	}
	return filepath.FromSlash(decoded), nil
}

// withMode returns the DSN with SQLite's open mode set.
func withMode(normalized, mode string) string {
	sep := "?"
	if strings.Contains(normalized, "?") {
		sep = "&"
	}
	return normalized + sep + "mode=" + mode
}

// Open opens a DSN produced by NormalizeDSN and verifies it with a
// ping. With create=false the file must already exist (mode=rw);
// with create=true it is created if missing (mode=rwc) — only
// `peng up`-style commands should create. Every pooled connection gets
// the DSN's pragmas (foreign keys on, busy timeout) and immediate
// write transactions. The caller owns the returned *sql.DB.
func Open(ctx context.Context, normalized string, create bool) (*sql.DB, error) {
	path, err := Path(normalized)
	if err != nil {
		return nil, err
	}
	mode := "rw"
	if create {
		mode = "rwc"
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("peng/sqlite: create database directory: %w", err)
		}
	} else if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s (run `peng up` to create it, or check database_url)", ErrDatabaseNotFound, path)
	}
	db, err := sql.Open(DriverName, withMode(normalized, mode))
	if err != nil {
		return nil, fmt.Errorf("peng/sqlite: open %s: %w", path, err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, BusyTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("peng/sqlite: open %s: %w", path, err)
	}
	return db, nil
}
